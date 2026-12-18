package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func compareConversationTS(a, b string) int {
	ca := strings.TrimSpace(a)
	cb := strings.TrimSpace(b)
	if ca == cb {
		return 0
	}
	if ca == "" {
		return -1
	}
	if cb == "" {
		return 1
	}
	secStrA, fracA, _ := strings.Cut(ca, ".")
	secStrB, fracB, _ := strings.Cut(cb, ".")
	secA, errA := strconv.ParseInt(secStrA, 10, 64)
	secB, errB := strconv.ParseInt(secStrB, 10, 64)
	if errA == nil && errB == nil {
		if secA != secB {
			return cmp.Compare(secA, secB)
		}
		maxFrac := max(len(fracA), len(fracB))
		if maxFrac > 0 {
			pa := fracA + strings.Repeat("0", maxFrac-len(fracA))
			pb := fracB + strings.Repeat("0", maxFrac-len(fracB))
			return cmp.Compare(pa, pb)
		}
		return 0
	}
	return cmp.Compare(ca, cb)
}

func normalizeTopicBinding(b TopicBinding) TopicBinding {
	b.TopicID = strings.TrimSpace(b.TopicID)
	b.Provider = cmp.Or(strings.ToLower(strings.TrimSpace(b.Provider)), "external")
	b.Account = cmp.Or(strings.ToLower(strings.TrimSpace(b.Account)), "default")
	b.ChannelID = strings.TrimSpace(b.ChannelID)
	b.ChannelType = strings.ToLower(strings.TrimSpace(b.ChannelType))
	b.ThreadTS = strings.TrimSpace(b.ThreadTS)
	b.RootTS = cmp.Or(strings.TrimSpace(b.RootTS), b.ThreadTS)
	b.LastTS = cmp.Or(strings.TrimSpace(b.LastTS), b.RootTS)
	b.Subject = strings.TrimSpace(b.Subject)
	b.ReadTool = strings.TrimSpace(b.ReadTool)
	return b
}

func upsertTopicBindingSQL(execer interface {
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}, b TopicBinding, now string,
) (bool, error) {
	b = normalizeTopicBinding(b)
	if b.TopicID == "" || b.ChannelID == "" {
		return false, nil
	}
	var curType, curName, curRoot, curLast, curSubj, curReadTool string
	err := execer.QueryRow(
		`SELECT channel_type, channel_name, root_ts, last_ts, subject, read_tool
		 FROM assistant_topic_bindings
		 WHERE topic_id = ? AND provider = ? AND account = ? AND channel_id = ? AND thread_ts = ?`,
		b.TopicID, b.Provider, b.Account, b.ChannelID, b.ThreadTS,
	).Scan(&curType, &curName, &curRoot, &curLast, &curSubj, &curReadTool)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if errors.Is(err, sql.ErrNoRows) {
		createdAt := cmp.Or(b.CreatedAt, now)
		updatedAt := cmp.Or(b.UpdatedAt, now)
		_, execErr := execer.Exec(
			`INSERT INTO assistant_topic_bindings(
				topic_id, provider, account, channel_id, channel_name, channel_type, thread_ts, root_ts, last_ts, subject, read_tool, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			b.TopicID, b.Provider, b.Account, b.ChannelID, strings.TrimSpace(b.ChannelName), b.ChannelType, b.ThreadTS, b.RootTS, b.LastTS, b.Subject, b.ReadTool, createdAt, updatedAt,
		)
		if execErr != nil {
			return false, execErr
		}
		if kErr := mirrorBindingNarrowKeySQL(execer, b, now); kErr != nil {
			return false, kErr
		}
		return true, nil
	}
	nextType := cmp.Or(curType, b.ChannelType)
	nextName := cmp.Or(strings.TrimSpace(b.ChannelName), curName)
	nextRoot := cmp.Or(curRoot, b.RootTS)
	nextLast := curLast
	if compareConversationTS(b.LastTS, curLast) > 0 {
		nextLast = b.LastTS
	}
	nextSubj := cmp.Or(curSubj, b.Subject)
	nextReadTool := cmp.Or(b.ReadTool, curReadTool)
	_, execErr := execer.Exec(
		`UPDATE assistant_topic_bindings
		 SET channel_type = ?, channel_name = ?, root_ts = ?, last_ts = ?, subject = ?, read_tool = ?, updated_at = ?
		 WHERE topic_id = ? AND provider = ? AND account = ? AND channel_id = ? AND thread_ts = ?`,
		nextType, nextName, nextRoot, nextLast, nextSubj, nextReadTool, now,
		b.TopicID, b.Provider, b.Account, b.ChannelID, b.ThreadTS,
	)
	if execErr != nil {
		return false, execErr
	}
	if kErr := mirrorBindingNarrowKeySQL(execer, b, now); kErr != nil {
		return false, kErr
	}
	return false, nil
}

func mirrorBindingNarrowKeySQL(execer interface {
	Exec(string, ...any) (sql.Result, error)
}, b TopicBinding, now string,
) error {
	ek, kind, ok := topicBindingToNarrowKey(b)
	if !ok || b.TopicID == "" {
		return nil
	}
	_, err := execer.Exec(
		`INSERT INTO assistant_topic_keys(topic_id, entity_key, kind, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(topic_id, entity_key) DO UPDATE SET updated_at = excluded.updated_at`,
		b.TopicID, ek, kind, now, now,
	)
	return err
}

func readTopicBindingsForMergeTx(tx *sql.Tx, srcID, dstID string) ([]TopicBinding, error) {
	rows, err := tx.Query(
		`SELECT provider, account, channel_id, channel_name, channel_type, thread_ts, root_ts, last_ts, subject, read_tool, created_at, updated_at
		 FROM assistant_topic_bindings WHERE topic_id = ?`,
		srcID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []TopicBinding
	for rows.Next() {
		var b TopicBinding
		b.TopicID = dstID
		if sErr := rows.Scan(&b.Provider, &b.Account, &b.ChannelID, &b.ChannelName, &b.ChannelType, &b.ThreadTS, &b.RootTS, &b.LastTS, &b.Subject, &b.ReadTool, &b.CreatedAt, &b.UpdatedAt); sErr != nil {
			return nil, sErr
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func mergeTopicBindingsTx(tx *sql.Tx, srcID, dstID string) error {
	srcBindings, err := readTopicBindingsForMergeTx(tx, srcID, dstID)
	if err != nil {
		return err
	}
	now := registry.NowISO()
	for _, b := range srcBindings {
		if _, err := upsertTopicBindingSQL(tx, b, now); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`DELETE FROM assistant_topic_bindings WHERE topic_id = ?`, srcID)
	return err
}

func scanTopicBindings(rows *sql.Rows) ([]TopicBinding, error) {
	var out []TopicBinding
	for rows.Next() {
		var b TopicBinding
		if err := rows.Scan(
			&b.TopicID, &b.Provider, &b.Account, &b.ChannelID, &b.ChannelName, &b.ChannelType,
			&b.ThreadTS, &b.RootTS, &b.LastTS, &b.Subject, &b.ReadTool, &b.CreatedAt, &b.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// UpsertTopicBinding inserts or updates an external conversation binding for a topic.
func (s *Store) UpsertTopicBinding(b TopicBinding) error {
	_, err := s.UpsertTopicBindingWithStatus(b)
	return err
}

// UpsertTopicBindingWithStatus inserts or updates a topic binding and reports whether a new row was created.
func (s *Store) UpsertTopicBindingWithStatus(b TopicBinding) (bool, error) {
	if s == nil || s.db == nil {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return upsertTopicBindingSQL(s.db, b, registry.NowISO())
}

// ListTopicBindings returns all external conversation bindings for topicID.
func (s *Store) ListTopicBindings(topicID string) ([]TopicBinding, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	clean := strings.TrimSpace(topicID)
	if clean == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT topic_id, provider, account, channel_id, channel_name, channel_type, thread_ts, root_ts, last_ts, subject, read_tool, created_at, updated_at
		 FROM assistant_topic_bindings
		 WHERE topic_id = ?
		 ORDER BY updated_at DESC`,
		clean,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanTopicBindings(rows)
}

// ListActiveBindings returns external conversation bindings attached to ongoing topics in active channel epochs.
// When provider is non-empty, results are filtered to that provider; otherwise all non-ops/non-agent bindings or all matching bindings are returned.
func (s *Store) ListActiveBindings(provider string) ([]TopicBinding, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	cleanProv := strings.ToLower(strings.TrimSpace(provider))
	s.mu.Lock()
	defer s.mu.Unlock()
	query := `SELECT b.topic_id, b.provider, b.account, b.channel_id, b.channel_name, b.channel_type, b.thread_ts, b.root_ts, b.last_ts, b.subject, b.read_tool, b.created_at, b.updated_at
		 FROM assistant_topic_bindings b
		 JOIN assistant_topics t ON t.id = b.topic_id
		 WHERE t.status = 'ongoing'
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)`
	var args []any
	if cleanProv != "" {
		query += ` AND LOWER(TRIM(b.provider)) = ?`
		args = append(args, cleanProv)
	} else {
		query += ` AND LOWER(TRIM(b.provider)) NOT IN ('agent', 'github', 'infra')`
	}
	query += ` ORDER BY b.updated_at DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanTopicBindings(rows)
}

// FindOngoingTopicsByBinding returns ongoing topics in active channel epochs bound to (provider, subject).
func (s *Store) FindOngoingTopicsByBinding(provider, subject string) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	cleanProv := strings.ToLower(strings.TrimSpace(provider))
	cleanSubj := strings.ToLower(strings.TrimSpace(subject))
	if cleanProv == "" || cleanSubj == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT DISTINCT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 JOIN assistant_topic_bindings b ON b.topic_id = t.id
		 WHERE t.status = 'ongoing'
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND LOWER(TRIM(b.provider)) = ?
		   AND (LOWER(TRIM(b.subject)) = ? OR LOWER(TRIM(b.channel_id)) = ?)
		 ORDER BY t.updated_at DESC, t.rowid DESC`,
		cleanProv, cleanSubj, cleanSubj,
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

// FindOngoingTopicsBySession returns ongoing topics in active channel epochs owning sessionRef
// via assistant_session_owners, assistant_topic_keys, or an agent binding.
func (s *Store) FindOngoingTopicsBySession(sessionRef string) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	cleanRef := strings.ToLower(strings.TrimSpace(sessionRef))
	if cleanRef == "" {
		return nil, nil
	}
	agentKey := "agent:" + cleanRef
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT DISTINCT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 LEFT JOIN assistant_topic_bindings b ON b.topic_id = t.id AND LOWER(TRIM(b.provider)) = 'agent'
		 LEFT JOIN assistant_session_owners so ON so.owner_kind = 'topic' AND so.owner_id = t.id
		 LEFT JOIN assistant_topic_keys tk ON tk.topic_id = t.id AND tk.kind = 'agent'
		 WHERE t.status = 'ongoing'
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		   AND (
		     LOWER(TRIM(so.session_id)) = ?
		     OR LOWER(TRIM(tk.entity_key)) = ?
		     OR LOWER(TRIM(b.subject)) = ?
		     OR LOWER(TRIM(b.channel_id)) = ?
		   )
		 ORDER BY CASE WHEN LOWER(TRIM(so.session_id)) = ? THEN 0 ELSE 1 END, t.updated_at DESC, t.rowid DESC`,
		cleanRef, agentKey, cleanRef, cleanRef, cleanRef,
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

// ListOngoingTopicsAllChannels returns ongoing topics in active channel epochs across channels
// (excluding system #events and #briefing), ordered by updated_at DESC.
func (s *Store) ListOngoingTopicsAllChannels(limit int) ([]Topic, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 12
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT t.`+strings.ReplaceAll(topicSelectCols, ", ", ", t.")+`
		 FROM assistant_topics t
		 WHERE t.status = 'ongoing'
		   AND t.channel_id NOT IN ('events', 'briefing')
		   AND EXISTS (SELECT 1 FROM assistant_channels c WHERE c.id = t.channel_id AND c.context_epoch = t.context_epoch)
		 ORDER BY t.updated_at DESC, t.rowid DESC
		 LIMIT ?`,
		limit,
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
