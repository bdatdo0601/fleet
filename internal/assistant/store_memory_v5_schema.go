package assistant

import (
	"database/sql"
	"fmt"
)

const memoryV5Schema = `
CREATE TABLE IF NOT EXISTS assistant_topic_compactions (
  id                 TEXT PRIMARY KEY,
  channel_id         TEXT NOT NULL,
  topic_id           TEXT NOT NULL,
  context_epoch      INTEGER NOT NULL DEFAULT 1,
  origin             TEXT NOT NULL,
  status             TEXT NOT NULL,
  from_msg_id        INTEGER NOT NULL DEFAULT 0,
  through_msg_id     INTEGER NOT NULL DEFAULT 0,
  through_run_id     TEXT NOT NULL DEFAULT '',
  through_run_round  INTEGER NOT NULL DEFAULT 0,
  parent_id          TEXT NOT NULL DEFAULT '',
  summary_markdown   TEXT NOT NULL DEFAULT '',
  open_loops_json    TEXT NOT NULL DEFAULT '[]',
  key_artifacts_json TEXT NOT NULL DEFAULT '[]',
  source_tokens      INTEGER NOT NULL DEFAULT 0,
  summary_tokens     INTEGER NOT NULL DEFAULT 0,
  model              TEXT NOT NULL DEFAULT '',
  target_model       TEXT NOT NULL DEFAULT '',
  created_at         TEXT NOT NULL,
  adopted_at         TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_topic_compactions_lookup
  ON assistant_topic_compactions(topic_id, status, through_msg_id DESC);

CREATE TABLE IF NOT EXISTS assistant_model_calibration (
  model               TEXT NOT NULL,
  route_key           TEXT NOT NULL,
  checkpoint_id       TEXT NOT NULL DEFAULT '',
  actual_input_tokens INTEGER NOT NULL DEFAULT 0,
  estimated_tokens    INTEGER NOT NULL DEFAULT 0,
  updated_at          TEXT NOT NULL,
  PRIMARY KEY (model, route_key)
);

CREATE TABLE IF NOT EXISTS assistant_memory_extractions (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id      TEXT NOT NULL,
  topic_id        TEXT NOT NULL,
  after_msg_id    INTEGER NOT NULL DEFAULT 0,
  through_msg_id  INTEGER NOT NULL DEFAULT 0,
  trigger_kind    TEXT NOT NULL,
  intent          TEXT NOT NULL DEFAULT 'extract',
  instruction     TEXT NOT NULL DEFAULT '',
  status          TEXT NOT NULL DEFAULT 'queued',
  attempts        INTEGER NOT NULL DEFAULT 0,
  last_error      TEXT NOT NULL DEFAULT '',
  extracted_count INTEGER NOT NULL DEFAULT 0,
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL,
  UNIQUE(topic_id, after_msg_id, through_msg_id, trigger_kind)
);
CREATE INDEX IF NOT EXISTS idx_memory_extractions_status
  ON assistant_memory_extractions(status, id ASC);

CREATE VIRTUAL TABLE IF NOT EXISTS assistant_messages_fts USING fts5(
  content,
  channel_id UNINDEXED,
  topic_id UNINDEXED,
  role UNINDEXED,
  content='assistant_messages',
  content_rowid='id',
  tokenize='porter unicode61'
);

CREATE TRIGGER IF NOT EXISTS assistant_messages_ai AFTER INSERT ON assistant_messages BEGIN
  INSERT INTO assistant_messages_fts(rowid, content, channel_id, topic_id, role)
  VALUES (new.id, new.content, new.channel_id, new.topic_id, new.role);
END;

CREATE TRIGGER IF NOT EXISTS assistant_messages_ad AFTER DELETE ON assistant_messages BEGIN
  INSERT INTO assistant_messages_fts(assistant_messages_fts, rowid, content, channel_id, topic_id, role)
  VALUES ('delete', old.id, old.content, old.channel_id, old.topic_id, old.role);
END;

CREATE TRIGGER IF NOT EXISTS assistant_messages_au AFTER UPDATE ON assistant_messages BEGIN
  INSERT INTO assistant_messages_fts(assistant_messages_fts, rowid, content, channel_id, topic_id, role)
  VALUES ('delete', old.id, old.content, old.channel_id, old.topic_id, old.role);
  INSERT INTO assistant_messages_fts(rowid, content, channel_id, topic_id, role)
  VALUES (new.id, new.content, new.channel_id, new.topic_id, new.role);
END;
`

func migrateMemoryV5Schema(db *sql.DB) error {
	hasIncog, err := hasTableColumn(db, "assistant_topics", "incognito")
	if err != nil {
		return err
	}
	if !hasIncog {
		if _, err := db.Exec(`ALTER TABLE assistant_topics ADD COLUMN incognito INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add assistant_topics.incognito: %w", err)
		}
	}
	if _, err := db.Exec(memoryV5Schema); err != nil {
		return fmt.Errorf("apply memory v5 schema: %w", err)
	}
	_, _ = db.Exec(`DROP INDEX IF EXISTS idx_assistant_messages_unobserved`)
	// Backfill FTS once if assistant_messages has rows and FTS index is empty.
	var msgCount, ftsCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM assistant_messages`).Scan(&msgCount); err == nil && msgCount > 0 {
		if err := db.QueryRow(`SELECT COUNT(*) FROM assistant_messages_fts`).Scan(&ftsCount); err == nil && ftsCount == 0 {
			if _, err := db.Exec(`INSERT INTO assistant_messages_fts(assistant_messages_fts) VALUES('rebuild')`); err != nil {
				return fmt.Errorf("backfill assistant_messages_fts: %w", err)
			}
		}
	}
	return nil
}

// RebuildMessagesFTS rebuilds the disposable transcript FTS5 index from assistant_messages.
func (s *Store) RebuildMessagesFTS() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(`INSERT INTO assistant_messages_fts(assistant_messages_fts) VALUES('rebuild')`)
	return err
}

func errStoreClosed() error {
	return newErr("assistant store is closed", 503)
}
