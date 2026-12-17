package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	metaKeyDigestLegacyStatusMigrated = "digest_legacy_status_migrated_v1"
	metaKeyTopicsLegacyDigestMigrated = "topics_legacy_digest_migrated_v1"
	metaKeyBriefingTopicsBackfilled   = "briefing_topics_backfilled_v1"
	metaKeyCleanupStaleDeployState    = "cleanup_stale_deploy_state_v1"
	metaKeyCleanHarnessTopicModels    = "clean_harness_topic_models_v1"
)

// BriefingLinkedTopic summarizes one topic spawned from or linked to a live briefing card.
type BriefingLinkedTopic struct {
	TopicID   string `json:"topic_id"`
	ChannelID string `json:"channel_id"`
	Slug      string `json:"slug"`
	Title     string `json:"title"`
	Status    string `json:"status"`
}

func runOnceMetaMigration(db *sql.DB, metaKey string, fn func() error) error {
	var existing string
	err := db.QueryRow(`SELECT value FROM assistant_meta WHERE key = ?`, metaKey).Scan(&existing)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	_, err = db.Exec(
		`INSERT OR REPLACE INTO assistant_meta(key, value) VALUES (?, ?)`,
		metaKey, registry.NowISO(),
	)
	return err
}

func migrateBriefingLinksAndCleanup(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS assistant_briefing_topics (
			digest_id  TEXT NOT NULL,
			topic_id   TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (digest_id, topic_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_briefing_topics_topic
			ON assistant_briefing_topics(topic_id)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	if err := ensureColumn(db, "assistant_digest_items", "trace_key", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_digest_trace_history ON assistant_digest_items(trace_key, trusted, id)`); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_assistant_digest_trace ON assistant_digest_items(status, trace_key, updated_at DESC)`); err != nil {
		return err
	}
	if err := runOnceMetaMigration(db, metaKeyBriefingTopicsBackfilled, func() error {
		_, err := db.Exec(
			`INSERT OR IGNORE INTO assistant_briefing_topics(digest_id, topic_id, created_at)
			 SELECT id, escalated_topic_id, COALESCE(NULLIF(updated_at, ''), created_at)
			 FROM assistant_digest_items
			 WHERE escalated_topic_id != ''`,
		)
		return err
	}); err != nil {
		return err
	}
	if err := runOnceMetaMigration(db, metaKeyCleanHarnessTopicModels, func() error {
		if _, err := db.Exec(`UPDATE assistant_topics SET model = '' WHERE LOWER(TRIM(model)) IN ('claude', 'codex', 'agy', 'antigravity')`); err != nil {
			return err
		}
		_, err := db.Exec(`UPDATE assistant_inbox SET model_override = '' WHERE status = 'queued' AND LOWER(TRIM(model_override)) IN ('claude', 'codex', 'agy', 'antigravity')`)
		return err
	}); err != nil {
		return err
	}
	return runOnceMetaMigration(db, metaKeyCleanupStaleDeployState, func() error {
		now := time.Now().UTC()
		nowISO := formatTimerUTC(now)
		cutoff24h := formatTimerUTC(now.Add(-24 * time.Hour))
		cutoff48h := formatTimerUTC(now.Add(-48 * time.Hour))
		if _, err := db.Exec(
			`UPDATE assistant_digest_items
			 SET status = 'handled',
			     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
			     read_source = 'deploy_cleanup',
			     disposition_reason = 'legacy_briefing_cleanup',
			     updated_at = ?
			 WHERE status = 'notified'
			   AND ((briefing_expires_at != '' AND briefing_expires_at < ?)
			     OR (briefing_line = '' AND briefing_next_check_at = '' AND updated_at < ?))
			   AND NOT EXISTS (
			     SELECT 1 FROM assistant_briefing_topics bt
			     JOIN assistant_topics t ON t.id = bt.topic_id
			     WHERE bt.digest_id = assistant_digest_items.id AND t.status = 'ongoing'
			   )`,
			nowISO, nowISO, nowISO, cutoff24h,
		); err != nil {
			return err
		}
		if _, err := db.Exec(
			`UPDATE assistant_digest_items
			 SET status = 'handled',
			     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
			     read_source = 'deploy_cleanup',
			     disposition_reason = 'linked_topic_closed',
			     updated_at = ?
			 WHERE status = 'investigating'
			   AND NOT EXISTS (
			     SELECT 1 FROM assistant_briefing_topics bt
			     JOIN assistant_topics t ON t.id = bt.topic_id
			     WHERE bt.digest_id = assistant_digest_items.id AND t.status = 'ongoing'
			   )
			   AND (escalated_topic_id = '' OR NOT EXISTS (
			     SELECT 1 FROM assistant_topics t
			     WHERE t.id = assistant_digest_items.escalated_topic_id AND t.status = 'ongoing'
			   ))`,
			nowISO, nowISO,
		); err != nil {
			return err
		}
		_, err := db.Exec(
			`UPDATE assistant_digest_items
			 SET status = 'handled',
			     read_at = ?,
			     read_source = 'deploy_cleanup',
			     disposition_reason = 'stale_open_cleanup',
			     updated_at = ?
			 WHERE status = 'open' AND read_at = '' AND hold_until = '' AND updated_at < ?`,
			nowISO, nowISO, cutoff48h,
		)
		return err
	})
}

// LinkBriefingTopic records a 1:N link between a digest briefing item and a spawned/associated topic.
func (s *Store) LinkBriefingTopic(digestID, topicID string) error {
	cleanDigest := strings.TrimSpace(digestID)
	cleanTopic := strings.TrimSpace(topicID)
	if s == nil || cleanDigest == "" || cleanTopic == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	_, err := s.db.Exec(
		`INSERT OR IGNORE INTO assistant_briefing_topics(digest_id, topic_id, created_at) VALUES (?, ?, ?)`,
		cleanDigest, cleanTopic, registry.NowISO(),
	)
	return err
}

func (s *Store) queryIDList(query string, args ...any) ([]string, error) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if sErr := rows.Scan(&id); sErr == nil && id != "" {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// ListOngoingTopicIDsForBriefing returns all ongoing topic IDs linked to digestID.
func (s *Store) ListOngoingTopicIDsForBriefing(digestID string) ([]string, error) {
	cleanDigest := strings.TrimSpace(digestID)
	if cleanDigest == "" {
		return nil, nil
	}
	return s.queryIDList(
		`SELECT DISTINCT t.id
		 FROM assistant_topics t
		 WHERE t.status = 'ongoing'
		   AND (
		     EXISTS (SELECT 1 FROM assistant_briefing_topics bt WHERE bt.digest_id = ? AND bt.topic_id = t.id)
		     OR EXISTS (SELECT 1 FROM assistant_digest_items d WHERE d.id = ? AND d.escalated_topic_id = t.id)
		   )
		 ORDER BY t.updated_at DESC, t.id ASC`,
		cleanDigest, cleanDigest,
	)
}

// ListActiveBriefingIDsForTopic returns digest IDs linked to topicID that are still active (open/notified/investigating).
func (s *Store) ListActiveBriefingIDsForTopic(topicID string) ([]string, error) {
	cleanTopic := strings.TrimSpace(topicID)
	if cleanTopic == "" {
		return nil, nil
	}
	return s.queryIDList(
		`SELECT DISTINCT d.id
		 FROM assistant_digest_items d
		 WHERE d.status IN ('open', 'notified', 'investigating')
		   AND (
		     d.escalated_topic_id = ?
		     OR EXISTS (SELECT 1 FROM assistant_briefing_topics bt WHERE bt.digest_id = d.id AND bt.topic_id = ?)
		   )`,
		cleanTopic, cleanTopic,
	)
}

// ListLinkedTopicsForBriefings loads linked topic metadata for a batch of digest IDs.
func (s *Store) ListLinkedTopicsForBriefings(digestIDs []string) (map[string][]BriefingLinkedTopic, error) {
	out := make(map[string][]BriefingLinkedTopic)
	if s == nil || len(digestIDs) == 0 {
		return out, nil
	}
	clean := make([]string, 0, len(digestIDs))
	seenArg := make(map[string]bool, len(digestIDs))
	for _, id := range digestIDs {
		cid := strings.TrimSpace(id)
		if cid != "" && !seenArg[cid] {
			seenArg[cid] = true
			clean = append(clean, cid)
		}
	}
	if len(clean) == 0 {
		return out, nil
	}
	placeholders := strings.Repeat(",?", len(clean))[1:]
	args := make([]any, 0, len(clean)*2)
	for _, id := range clean {
		args = append(args, id)
	}
	for _, id := range clean {
		args = append(args, id)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return out, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT link_id, t.id, t.channel_id, t.slug, t.title, t.status, t.updated_at
		 FROM (
		   SELECT bt.digest_id AS link_id, bt.topic_id AS topic_id
		   FROM assistant_briefing_topics bt
		   WHERE bt.digest_id IN (`+placeholders+`)
		   UNION
		   SELECT d.id AS link_id, d.escalated_topic_id AS topic_id
		   FROM assistant_digest_items d
		   WHERE d.id IN (`+placeholders+`) AND d.escalated_topic_id != ''
		 ) links
		 JOIN assistant_topics t ON t.id = links.topic_id
		 ORDER BY CASE WHEN t.status = 'ongoing' THEN 0 ELSE 1 END ASC, t.updated_at DESC, t.id ASC`,
		args...,
	)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	seenPair := make(map[string]bool)
	for rows.Next() {
		var did, updatedAt string
		var lt BriefingLinkedTopic
		if sErr := rows.Scan(&did, &lt.TopicID, &lt.ChannelID, &lt.Slug, &lt.Title, &lt.Status, &updatedAt); sErr != nil {
			return out, sErr
		}
		k := did + "|" + lt.TopicID
		if seenPair[k] {
			continue
		}
		seenPair[k] = true
		lt.Title = cmp.Or(lt.Title, lt.Slug, lt.TopicID)
		out[did] = append(out[did], lt)
	}
	return out, rows.Err()
}

// MigrateBriefingTopicsOnMergeTx re-points briefing-topic links from srcTopicID to dstTopicID inside an open merge transaction.
func MigrateBriefingTopicsOnMergeTx(tx *sql.Tx, srcTopicID, dstTopicID string) error {
	cleanSrc := strings.TrimSpace(srcTopicID)
	cleanDst := strings.TrimSpace(dstTopicID)
	if tx == nil || cleanSrc == "" || cleanDst == "" || cleanSrc == cleanDst {
		return nil
	}
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO assistant_briefing_topics(digest_id, topic_id, created_at)
		 SELECT digest_id, ?, created_at FROM assistant_briefing_topics WHERE topic_id = ?`,
		cleanDst, cleanSrc,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_briefing_topics WHERE topic_id = ?`, cleanSrc); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE assistant_digest_items SET escalated_topic_id = ? WHERE escalated_topic_id = ?`, cleanDst, cleanSrc)
	return err
}
