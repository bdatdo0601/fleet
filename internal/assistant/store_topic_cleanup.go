package assistant

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// DeleteEmptyTopic removes topicID when it has zero messages, approvals, timers, bindings, or active runs.
func (s *Store) DeleteEmptyTopic(topicID string) (bool, error) {
	cleanID := strings.TrimSpace(topicID)
	if cleanID == "" || s == nil || s.db == nil {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	for _, q := range []string{
		`SELECT COUNT(*) FROM assistant_messages WHERE topic_id = ?`,
		`SELECT COUNT(*) FROM assistant_approvals WHERE topic_id = ? AND status = 'pending'`,
		`SELECT COUNT(*) FROM assistant_timers WHERE topic_id = ? AND enabled = 1`,
		`SELECT COUNT(*) FROM assistant_topic_bindings WHERE topic_id = ?`,
		`SELECT COUNT(*) FROM assistant_runs WHERE topic_id = ? AND status IN ('running', 'waiting_approval')`,
	} {
		var cnt int
		if err := tx.QueryRow(q, cleanID).Scan(&cnt); err != nil {
			return false, err
		}
		if cnt > 0 {
			return false, nil
		}
	}
	if _, err := tx.Exec(`DELETE FROM assistant_topic_aliases WHERE topic_id = ?`, cleanID); err != nil {
		return false, err
	}
	res, err := tx.Exec(`DELETE FROM assistant_topics WHERE id = ?`, cleanID)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// FindTopicByRefAnyChannel resolves a topic by exact ID, slug, alias, or unambiguous slug prefix across all writable channels.
func (s *Store) FindTopicByRefAnyChannel(ref string) (*Topic, error) {
	clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ref), "$"))
	if clean == "" || s == nil || s.db == nil {
		return nil, newErr("topic reference is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if top, err := scanTopic(s.db.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, clean)); err == nil {
		s.hydrateTopicSessionsLocked(&top)
		return &top, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	all, err := s.listTopicsForAnyChannelLookup()
	if err != nil {
		return nil, err
	}

	lower := strings.ToLower(clean)
	for i := range all {
		if strings.EqualFold(all[i].Slug, lower) {
			cp := all[i]
			return &cp, nil
		}
	}

	aliases := s.loadAliasesForAnyChannelLookup()
	if matched := resolveTopicByTokenWithAliases(all, aliases, lower); matched != nil {
		cp := *matched
		return &cp, nil
	}
	return nil, newErr(fmt.Sprintf("topic %q not found", ref), http.StatusNotFound)
}

func (s *Store) listTopicsForAnyChannelLookup() ([]Topic, error) {
	rows, err := s.db.Query(
		`SELECT t.` + strings.ReplaceAll(topicSelectCols, ", ", ", t.") + `
		 FROM assistant_topics t
		 WHERE t.channel_id != 'events'
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		 ORDER BY CASE WHEN t.status = 'ongoing' THEN 0 ELSE 1 END, t.updated_at DESC, t.rowid DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var all []Topic
	for rows.Next() {
		t, sErr := scanTopic(rows)
		if sErr != nil {
			return nil, sErr
		}
		all = append(all, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.hydrateTopicsSessionsLocked(all)
	return all, nil
}

func (s *Store) loadAliasesForAnyChannelLookup() map[string]string {
	aliasRows, err := s.db.Query(
		`SELECT a.alias_slug, a.topic_id
		 FROM assistant_topic_aliases a
		 JOIN assistant_topics t ON t.id = a.topic_id
		 WHERE t.channel_id != 'events'
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)`,
	)
	if err != nil {
		return nil
	}
	defer func() { _ = aliasRows.Close() }()
	aliases := make(map[string]string)
	for aliasRows.Next() {
		var slug, tid string
		if aliasRows.Scan(&slug, &tid) == nil && slug != "" && tid != "" {
			aliases[slug] = tid
		}
	}
	if aliasRows.Err() != nil {
		return nil
	}
	return aliases
}

// FindEmptyOrphanTopics returns unpinned ongoing topics created before olderThanISO with zero messages/approvals/timers/bindings.
func (s *Store) FindEmptyOrphanTopics(olderThanISO string, limit int) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 WHERE EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND t.channel_id != 'events'
		   AND t.status = 'ongoing'
		   AND t.pinned = 0
		   AND t.created_at <= ?
		   AND NOT EXISTS (SELECT 1 FROM assistant_messages m WHERE m.topic_id = t.id)
		   AND NOT EXISTS (SELECT 1 FROM assistant_approvals a WHERE a.topic_id = t.id AND a.status = 'pending')
		   AND NOT EXISTS (SELECT 1 FROM assistant_timers tm WHERE tm.topic_id = t.id AND tm.enabled = 1)
		   AND NOT EXISTS (SELECT 1 FROM assistant_topic_bindings b WHERE b.topic_id = t.id)
		   AND NOT EXISTS (SELECT 1 FROM assistant_inbox q WHERE q.topic_id = t.id AND q.status IN ('queued', 'running'))
		   AND NOT EXISTS (SELECT 1 FROM assistant_session_owners so WHERE so.owner_kind = 'topic' AND so.owner_id = t.id)
		 ORDER BY t.created_at ASC
		 LIMIT ?`,
		normalizeUTCISO(olderThanISO), limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, sErr := scanTopic(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.hydrateTopicsSessionsLocked(out)
	return out, nil
}

// FindStaleNeedsUserTopics returns unpinned ongoing topics with needs_user=1 idle since idleCutoffISO whose next check is due and without pending approvals.
func (s *Store) FindStaleNeedsUserTopics(nowISO, idleCutoffISO string, limit int) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 WHERE EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND t.channel_id != 'events'
		   AND t.status = 'ongoing'
		   AND t.pinned = 0
		   AND t.needs_user = 1
		   AND t.updated_at <= ?
		   AND (t.deferred_until = '' OR t.deferred_until <= ?)
		   AND (t.next_archive_check_at = '' OR t.next_archive_check_at <= ?)
		   AND NOT EXISTS (SELECT 1 FROM assistant_approvals a WHERE a.topic_id = t.id AND a.status = 'pending')
		 ORDER BY t.updated_at ASC
		 LIMIT ?`,
		normalizeUTCISO(idleCutoffISO), normalizeUTCISO(nowISO), normalizeUTCISO(nowISO), limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Topic
	for rows.Next() {
		t, sErr := scanTopic(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.hydrateTopicsSessionsLocked(out)
	return out, nil
}

// TopicHasUserMessage reports whether topicID contains at least one user-authored message.
func (s *Store) TopicHasUserMessage(topicID string) bool {
	if s == nil || s.db == nil || strings.TrimSpace(topicID) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var exists int
	err := s.db.QueryRow(
		`SELECT 1 FROM assistant_messages WHERE topic_id = ? AND role = 'user' LIMIT 1`,
		strings.TrimSpace(topicID),
	).Scan(&exists)
	return err == nil && exists == 1
}
