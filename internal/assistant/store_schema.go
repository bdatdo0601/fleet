package assistant

import (
	"database/sql"
	"errors"
	"strings"
)

const assistantSchema = `
CREATE TABLE IF NOT EXISTS assistant_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_channels (
  id            TEXT PRIMARY KEY,
  title         TEXT NOT NULL,
  description   TEXT NOT NULL DEFAULT '',
  model         TEXT NOT NULL DEFAULT '',
  context_epoch INTEGER NOT NULL DEFAULT 1,
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_messages (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id        TEXT NOT NULL,
  context_epoch     INTEGER NOT NULL DEFAULT 1,
  role              TEXT NOT NULL,
  content           TEXT NOT NULL DEFAULT '',
  model             TEXT NOT NULL DEFAULT '',
  prompt_tokens     INTEGER NOT NULL DEFAULT 0,
  cached_tokens     INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd          REAL NOT NULL DEFAULT 0,
  tool_calls_json   TEXT NOT NULL DEFAULT '',
  tool_call_id      TEXT NOT NULL DEFAULT '',
  widgets_json      TEXT NOT NULL DEFAULT '',
  source            TEXT NOT NULL DEFAULT '',
  external_id       TEXT NOT NULL DEFAULT '',
  observed          INTEGER NOT NULL DEFAULT 0,
  created_at        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_messages_channel
  ON assistant_messages(channel_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_assistant_messages_unobserved
  ON assistant_messages(channel_id, context_epoch, observed, id DESC);
CREATE INDEX IF NOT EXISTS idx_assistant_messages_created
  ON assistant_messages(created_at);

CREATE TABLE IF NOT EXISTS assistant_inbox (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id     TEXT NOT NULL,
  source         TEXT NOT NULL,
  dedupe_key     TEXT NOT NULL UNIQUE,
  payload_json   TEXT NOT NULL DEFAULT '{}',
  model_override TEXT NOT NULL DEFAULT '',
  status         TEXT NOT NULL DEFAULT 'queued',
  error          TEXT NOT NULL DEFAULT '',
  attempts       INTEGER NOT NULL DEFAULT 0,
  created_at     TEXT NOT NULL,
  updated_at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_inbox_status
  ON assistant_inbox(status, id ASC);

CREATE TABLE IF NOT EXISTS assistant_timers (
  id               TEXT PRIMARY KEY,
  channel_id       TEXT NOT NULL,
  topic_id         TEXT NOT NULL DEFAULT '',
  name             TEXT NOT NULL,
  prompt           TEXT NOT NULL,
  model            TEXT NOT NULL DEFAULT '',
  schedule_kind    TEXT NOT NULL,
  fire_at          TEXT NOT NULL DEFAULT '',
  interval_seconds INTEGER NOT NULL DEFAULT 0,
  cron_expr        TEXT NOT NULL DEFAULT '',
  max_runs         INTEGER NOT NULL DEFAULT 0,
  run_count        INTEGER NOT NULL DEFAULT 0,
  expires_at       TEXT NOT NULL DEFAULT '',
  enabled          INTEGER NOT NULL DEFAULT 1,
  last_run_at      TEXT NOT NULL DEFAULT '',
  next_run_at      TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_timers_due
  ON assistant_timers(enabled, next_run_at);

CREATE TABLE IF NOT EXISTS assistant_approvals (
  id                     TEXT PRIMARY KEY,
  channel_id             TEXT NOT NULL,
  message_id             INTEGER NOT NULL DEFAULT 0,
  tool_name              TEXT NOT NULL,
  server_name            TEXT NOT NULL DEFAULT '',
  args_json              TEXT NOT NULL DEFAULT '{}',
  summary                TEXT NOT NULL DEFAULT '',
  risk_level             TEXT NOT NULL DEFAULT 'write',
  status                 TEXT NOT NULL DEFAULT 'pending',
  decision_note          TEXT NOT NULL DEFAULT '',
  result_json            TEXT NOT NULL DEFAULT '',
  run_id                 TEXT NOT NULL DEFAULT '',
  run_round              INTEGER NOT NULL DEFAULT 0,
  call_id                TEXT NOT NULL DEFAULT '',
  hitl_reason            TEXT NOT NULL DEFAULT '',
  hitl_rule              TEXT NOT NULL DEFAULT '',
  hitl_effect_class      TEXT NOT NULL DEFAULT '',
  hitl_scorecard_json    TEXT NOT NULL DEFAULT '',
  trigger_source         TEXT NOT NULL DEFAULT '',
  trigger_actor          TEXT NOT NULL DEFAULT '',
  trigger_digest_id      TEXT NOT NULL DEFAULT '',
  trigger_event_ids_json TEXT NOT NULL DEFAULT '[]',
  created_at             TEXT NOT NULL,
  decided_at             TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_assistant_approvals_status
  ON assistant_approvals(status, created_at DESC);

CREATE TABLE IF NOT EXISTS assistant_outbox (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id     TEXT NOT NULL,
  priority       TEXT NOT NULL DEFAULT 'normal',
  title          TEXT NOT NULL DEFAULT '',
  body           TEXT NOT NULL,
  actionable     INTEGER NOT NULL DEFAULT 0,
  time_sensitive INTEGER NOT NULL DEFAULT 0,
  expires_at     TEXT NOT NULL DEFAULT '',
  notify_action  TEXT NOT NULL DEFAULT '',
  notify_actor   TEXT NOT NULL DEFAULT '',
  notify_reason  TEXT NOT NULL DEFAULT '',
  delivered      INTEGER NOT NULL DEFAULT 0,
  created_at     TEXT NOT NULL,
  delivered_at   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS assistant_frontier_grants (
  channel_id    TEXT NOT NULL,
  topic_id      TEXT NOT NULL DEFAULT '',
  context_epoch INTEGER NOT NULL,
  topic_summary TEXT NOT NULL DEFAULT '',
  turns_used    INTEGER NOT NULL DEFAULT 0,
  max_turns     INTEGER NOT NULL DEFAULT 5,
  cost_usd      REAL NOT NULL DEFAULT 0,
  max_cost_usd  REAL NOT NULL DEFAULT 0.25,
  expires_at    TEXT NOT NULL,
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL,
  PRIMARY KEY (channel_id, topic_id)
);

CREATE TABLE IF NOT EXISTS assistant_auth_grants (
  channel_id    TEXT NOT NULL,
  topic_id      TEXT NOT NULL DEFAULT '',
  domain        TEXT NOT NULL DEFAULT '',
  context_epoch INTEGER NOT NULL,
  mode          TEXT NOT NULL,
  scope         TEXT NOT NULL DEFAULT 'domain',
  purpose       TEXT NOT NULL DEFAULT '',
  approval_id   TEXT NOT NULL DEFAULT '',
  granted_by    TEXT NOT NULL DEFAULT '',
  expires_at    TEXT NOT NULL DEFAULT '',
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL,
  PRIMARY KEY (channel_id, topic_id, domain)
);

CREATE TABLE IF NOT EXISTS assistant_topics (
  id                    TEXT PRIMARY KEY,
  channel_id            TEXT NOT NULL,
  context_epoch         INTEGER NOT NULL DEFAULT 1,
  slug                  TEXT NOT NULL,
  title                 TEXT NOT NULL,
  status                TEXT NOT NULL DEFAULT 'ongoing',
  summary               TEXT NOT NULL DEFAULT '',
  model                 TEXT NOT NULL DEFAULT '',
  pinned                INTEGER NOT NULL DEFAULT 0,
  title_refined         INTEGER NOT NULL DEFAULT 0,
  needs_user            INTEGER NOT NULL DEFAULT 0,
  archive_check_count   INTEGER NOT NULL DEFAULT 0,
  next_archive_check_at TEXT NOT NULL DEFAULT '',
  active_mcp_servers    TEXT NOT NULL DEFAULT '[]',
  created_at            TEXT NOT NULL,
  updated_at            TEXT NOT NULL,
  closed_at             TEXT NOT NULL DEFAULT '',
  UNIQUE(channel_id, context_epoch, slug)
);
CREATE INDEX IF NOT EXISTS idx_assistant_topics_lookup
  ON assistant_topics(channel_id, context_epoch, status, updated_at DESC);

CREATE TABLE IF NOT EXISTS assistant_files (
  id           TEXT PRIMARY KEY,
  channel_id   TEXT NOT NULL,
  message_id   INTEGER NOT NULL DEFAULT 0,
  direction    TEXT NOT NULL,
  name         TEXT NOT NULL,
  mime_type    TEXT NOT NULL DEFAULT 'application/octet-stream',
  size_bytes   INTEGER NOT NULL DEFAULT 0,
  storage_path TEXT NOT NULL,
  created_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_files_channel
  ON assistant_files(channel_id, created_at DESC);

CREATE TABLE IF NOT EXISTS assistant_sandbox_files (
  channel_id TEXT NOT NULL,
  rel_path   TEXT NOT NULL,
  topic_id   TEXT NOT NULL DEFAULT '',
  source     TEXT NOT NULL DEFAULT '',
  file_id    TEXT NOT NULL DEFAULT '',
  label      TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (channel_id, rel_path)
);
CREATE INDEX IF NOT EXISTS idx_assistant_sandbox_files_topic
  ON assistant_sandbox_files(channel_id, topic_id);
CREATE INDEX IF NOT EXISTS idx_assistant_sandbox_files_file
  ON assistant_sandbox_files(channel_id, file_id);

CREATE TABLE IF NOT EXISTS assistant_discord_state (
  channel_id         TEXT PRIMARY KEY,
  discord_channel_id TEXT NOT NULL,
  last_message_id    TEXT NOT NULL DEFAULT '',
  updated_at         TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_mcp_oauth_tokens (
  server_name   TEXT PRIMARY KEY,
  access_token  TEXT NOT NULL DEFAULT '',
  refresh_token TEXT NOT NULL DEFAULT '',
  token_type    TEXT NOT NULL DEFAULT 'Bearer',
  scope         TEXT NOT NULL DEFAULT '',
  expires_at    TEXT NOT NULL DEFAULT '',
  token_url     TEXT NOT NULL DEFAULT '',
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_vault_chunks (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  vault_name      TEXT NOT NULL,
  rel_path        TEXT NOT NULL,
  mtime_ns        INTEGER NOT NULL,
  size_bytes      INTEGER NOT NULL,
  heading         TEXT NOT NULL DEFAULT '',
  chunk_idx       INTEGER NOT NULL,
  text            TEXT NOT NULL,
  embedding       BLOB,
  embedding_model TEXT NOT NULL DEFAULT '',
  updated_at      TEXT NOT NULL,
  UNIQUE(vault_name, rel_path, chunk_idx)
);
CREATE INDEX IF NOT EXISTS idx_vault_chunks_lookup
  ON assistant_vault_chunks(vault_name, rel_path);

CREATE VIRTUAL TABLE IF NOT EXISTS assistant_vault_chunks_fts USING fts5(
  vault_name,
  rel_path,
  heading,
  text,
  content='assistant_vault_chunks',
  content_rowid='id',
  tokenize='porter unicode61'
);

CREATE TRIGGER IF NOT EXISTS vault_chunks_ai AFTER INSERT ON assistant_vault_chunks BEGIN
  INSERT INTO assistant_vault_chunks_fts(rowid, vault_name, rel_path, heading, text)
  VALUES (new.id, new.vault_name, new.rel_path, new.heading, new.text);
END;

CREATE TRIGGER IF NOT EXISTS vault_chunks_ad AFTER DELETE ON assistant_vault_chunks BEGIN
  INSERT INTO assistant_vault_chunks_fts(assistant_vault_chunks_fts, rowid, vault_name, rel_path, heading, text)
  VALUES ('delete', old.id, old.vault_name, old.rel_path, old.heading, old.text);
END;

CREATE TRIGGER IF NOT EXISTS vault_chunks_au AFTER UPDATE OF vault_name, rel_path, heading, text ON assistant_vault_chunks BEGIN
  INSERT INTO assistant_vault_chunks_fts(assistant_vault_chunks_fts, rowid, vault_name, rel_path, heading, text)
  VALUES ('delete', old.id, old.vault_name, old.rel_path, old.heading, old.text);
  INSERT INTO assistant_vault_chunks_fts(rowid, vault_name, rel_path, heading, text)
  VALUES (new.id, new.vault_name, new.rel_path, new.heading, new.text);
END;

CREATE TABLE IF NOT EXISTS assistant_digest_items (
  id                 TEXT PRIMARY KEY,
  category           TEXT NOT NULL DEFAULT 'other',
  suggested_channel  TEXT NOT NULL DEFAULT 'general',
  subject            TEXT NOT NULL DEFAULT '',
  title              TEXT NOT NULL,
  summary            TEXT NOT NULL DEFAULT '',
  bullets_json       TEXT NOT NULL DEFAULT '[]',
  event_ids_json     TEXT NOT NULL DEFAULT '[]',
  event_count        INTEGER NOT NULL DEFAULT 1,
  session_id         TEXT NOT NULL DEFAULT '',
  repo               TEXT NOT NULL DEFAULT '',
  severity               TEXT NOT NULL DEFAULT 'info',
  status                 TEXT NOT NULL DEFAULT 'open',
  revision               INTEGER NOT NULL DEFAULT 1,
  reviewed_revision      INTEGER NOT NULL DEFAULT 0,
  hold_count             INTEGER NOT NULL DEFAULT 0,
  read_at                TEXT NOT NULL DEFAULT '',
  read_source        TEXT NOT NULL DEFAULT '',
  escalated_channel  TEXT NOT NULL DEFAULT '',
  escalated_topic_id TEXT NOT NULL DEFAULT '',
  escalated_inbox_id INTEGER NOT NULL DEFAULT 0,
  disposition_reason   TEXT NOT NULL DEFAULT '',
  trusted              INTEGER NOT NULL DEFAULT 1,
  reviewed_event_count INTEGER NOT NULL DEFAULT 0,
  last_reviewed_at     TEXT NOT NULL DEFAULT '',
  hold_until           TEXT NOT NULL DEFAULT '',
  defer_wait_for       TEXT NOT NULL DEFAULT '',
  defer_on_timeout     TEXT NOT NULL DEFAULT '',
  triage_note          TEXT NOT NULL DEFAULT '',
  briefing_message_id  INTEGER NOT NULL DEFAULT 0,
  briefing_group_key   TEXT NOT NULL DEFAULT '',
  briefing_group_label TEXT NOT NULL DEFAULT '',
  briefing_urgency         TEXT NOT NULL DEFAULT '',
  briefing_expires_at      TEXT NOT NULL DEFAULT '',
  briefing_expiry_condition TEXT NOT NULL DEFAULT '',
  briefing_line            TEXT NOT NULL DEFAULT '',
  briefing_suggested_action TEXT NOT NULL DEFAULT '',
  briefing_next_check_at   TEXT NOT NULL DEFAULT '',
  briefing_check_count     INTEGER NOT NULL DEFAULT 0,
  briefing_state           TEXT NOT NULL DEFAULT '',
  priority_score           INTEGER NOT NULL DEFAULT 0,
  priority_reason          TEXT NOT NULL DEFAULT '',
  live_status              TEXT NOT NULL DEFAULT '',
  watch_condition          TEXT NOT NULL DEFAULT '',
  watch_max_checks         INTEGER NOT NULL DEFAULT 6,
  bindings_json            TEXT NOT NULL DEFAULT '[]',
  untrusted_events_json TEXT NOT NULL DEFAULT '[]',
  external_links_json   TEXT NOT NULL DEFAULT '[]',
  brief_json           TEXT NOT NULL DEFAULT '',
  brief_revision       INTEGER NOT NULL DEFAULT 0,
  triage_tier          TEXT NOT NULL DEFAULT 'fast',
  first_unreviewed_at  TEXT NOT NULL DEFAULT '',
  settle_until         TEXT NOT NULL DEFAULT '',
  created_at           TEXT NOT NULL,
  updated_at           TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_digest_status
  ON assistant_digest_items(status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_assistant_digest_subject
  ON assistant_digest_items(status, category, subject);

CREATE TABLE IF NOT EXISTS assistant_stream_feedback (
  pattern_key         TEXT PRIMARY KEY,
  category            TEXT NOT NULL DEFAULT '',
  event_type          TEXT NOT NULL DEFAULT '',
  escalated_count     INTEGER NOT NULL DEFAULT 0,
  dismissed_count     INTEGER NOT NULL DEFAULT 0,
  muted_count         INTEGER NOT NULL DEFAULT 0,
  preferred_channel   TEXT NOT NULL DEFAULT '',
  sample_prompts_json TEXT NOT NULL DEFAULT '[]',
  last_action_at      TEXT NOT NULL,
  distilled_at        TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS assistant_custom_tools (
  name             TEXT PRIMARY KEY,
  content_sha256   TEXT NOT NULL,
  lang             TEXT NOT NULL DEFAULT 'python',
  internet         INTEGER NOT NULL DEFAULT 0,
  require_approval INTEGER NOT NULL DEFAULT 0,
  allow_background INTEGER NOT NULL DEFAULT 0,
  approved_by      TEXT NOT NULL DEFAULT 'chat',
  approved_at      TEXT NOT NULL,
  updated_at       TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS assistant_read_receipts (
  kind       TEXT NOT NULL,
  item_id    TEXT NOT NULL,
  channel_id TEXT NOT NULL DEFAULT '',
  message_id INTEGER NOT NULL DEFAULT 0,
  source     TEXT NOT NULL DEFAULT 'web',
  read_at    TEXT NOT NULL,
  PRIMARY KEY (kind, item_id)
);
CREATE INDEX IF NOT EXISTS idx_assistant_read_receipts_channel
  ON assistant_read_receipts(channel_id, read_at DESC);

CREATE TABLE IF NOT EXISTS assistant_actions (
  seq                 INTEGER PRIMARY KEY AUTOINCREMENT,
  id                  TEXT NOT NULL UNIQUE,
  source              TEXT NOT NULL DEFAULT 'custom',
  plugin_name         TEXT NOT NULL DEFAULT '',
  enabled             INTEGER NOT NULL DEFAULT 1,
  label               TEXT NOT NULL,
  description         TEXT NOT NULL DEFAULT '',
  trigger_text        TEXT NOT NULL,
  examples_json       TEXT NOT NULL DEFAULT '[]',
  examples_text       TEXT NOT NULL DEFAULT '',
  when_json           TEXT NOT NULL DEFAULT '{}',
  input_schema_json   TEXT NOT NULL DEFAULT '{}',
  extract_fields_json TEXT NOT NULL DEFAULT '{}',
  ui_dsl              TEXT NOT NULL DEFAULT '',
  target_kind         TEXT NOT NULL,
  target_ref          TEXT NOT NULL,
  execution_policy    TEXT NOT NULL DEFAULT 'confirm',
  transcript_mode     TEXT NOT NULL DEFAULT 'compact_log',
  content_sha256      TEXT NOT NULL DEFAULT '',
  approved_by         TEXT NOT NULL DEFAULT '',
  embedding           BLOB,
  embedding_model     TEXT NOT NULL DEFAULT '',
  created_at          TEXT NOT NULL,
  updated_at          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_actions_source
  ON assistant_actions(source, plugin_name, enabled);

CREATE VIRTUAL TABLE IF NOT EXISTS assistant_actions_fts USING fts5(
  id,
  label,
  description,
  trigger_text,
  examples_text,
  content='assistant_actions',
  content_rowid='seq',
  tokenize='porter unicode61'
);

CREATE TRIGGER IF NOT EXISTS actions_ai AFTER INSERT ON assistant_actions BEGIN
  INSERT INTO assistant_actions_fts(rowid, id, label, description, trigger_text, examples_text)
  VALUES (new.seq, new.id, new.label, new.description, new.trigger_text, new.examples_text);
END;

CREATE TRIGGER IF NOT EXISTS actions_ad AFTER DELETE ON assistant_actions BEGIN
  INSERT INTO assistant_actions_fts(assistant_actions_fts, rowid, id, label, description, trigger_text, examples_text)
  VALUES ('delete', old.seq, old.id, old.label, old.description, old.trigger_text, old.examples_text);
END;

CREATE TRIGGER IF NOT EXISTS actions_au AFTER UPDATE OF id, label, description, trigger_text, examples_text ON assistant_actions BEGIN
  INSERT INTO assistant_actions_fts(assistant_actions_fts, rowid, id, label, description, trigger_text, examples_text)
  VALUES ('delete', old.seq, old.id, old.label, old.description, old.trigger_text, old.examples_text);
  INSERT INTO assistant_actions_fts(rowid, id, label, description, trigger_text, examples_text)
  VALUES (new.seq, new.id, new.label, new.description, new.trigger_text, new.examples_text);
END;
`

func migrateOutboxSchema(db *sql.DB) error {
	for _, spec := range []struct {
		col, def string
	}{
		{"actionable", "INTEGER NOT NULL DEFAULT 0"},
		{"time_sensitive", "INTEGER NOT NULL DEFAULT 0"},
		{"expires_at", "TEXT NOT NULL DEFAULT ''"},
		{"notify_action", "TEXT NOT NULL DEFAULT ''"},
		{"notify_actor", "TEXT NOT NULL DEFAULT ''"},
		{"notify_reason", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(db, "assistant_outbox", spec.col, spec.def); err != nil {
			return err
		}
	}
	return nil
}

func migrateVaultChunksTrigger(db *sql.DB) error {
	var triggerSQL string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = 'vault_chunks_au'`).Scan(&triggerSQL)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && strings.Contains(strings.ToUpper(triggerSQL), "UPDATE OF ") {
		return nil
	}
	if _, err := db.Exec(`DROP TRIGGER IF EXISTS vault_chunks_au`); err != nil {
		return err
	}
	_, err = db.Exec(`CREATE TRIGGER IF NOT EXISTS vault_chunks_au AFTER UPDATE OF vault_name, rel_path, heading, text ON assistant_vault_chunks BEGIN
  INSERT INTO assistant_vault_chunks_fts(assistant_vault_chunks_fts, rowid, vault_name, rel_path, heading, text)
  VALUES ('delete', old.id, old.vault_name, old.rel_path, old.heading, old.text);
  INSERT INTO assistant_vault_chunks_fts(rowid, vault_name, rel_path, heading, text)
  VALUES (new.id, new.vault_name, new.rel_path, new.heading, new.text);
END`)
	return err
}

func isMissingMetaForReset(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, sql.ErrNoRows) || strings.Contains(strings.ToLower(err.Error()), "no such table")
}

func runV2SchemaMigrations(db *sql.DB) error {
	for _, fn := range []func(*sql.DB) error{
		migrateTopicsSchema,
		migrateDigestSchema,
		migrateBriefingLinksAndCleanup,
		migrateOutboxSchema,
		migrateRunsSchema,
		migrateEventDecisionsSchema,
		migrateVaultChunksTrigger,
	} {
		if err := fn(db); err != nil {
			return err
		}
	}
	return nil
}

func ensureV2Schema(db *sql.DB) error {
	var ver string
	err := db.QueryRow(`SELECT value FROM assistant_meta WHERE key = 'schema_version'`).Scan(&ver)
	if err == nil && ver == "2" {
		if _, err = db.Exec(assistantSchema); err != nil {
			return err
		}
		return runV2SchemaMigrations(db)
	}
	if err != nil && !isMissingMetaForReset(err) {
		return err
	}
	// Clean v2 reset: drop v1 conversation/delegation/inbox/outbox tables while preserving OAuth tokens & vault index.
	drops := []string{
		"DROP TABLE IF EXISTS assistant_delegations",
		"DROP TABLE IF EXISTS assistant_inbox",
		"DROP TABLE IF EXISTS assistant_outbox",
		"DROP TABLE IF EXISTS assistant_messages",
		"DROP TABLE IF EXISTS assistant_channels",
		"DROP TABLE IF EXISTS assistant_approvals",
		"DROP TABLE IF EXISTS assistant_timers",
		"DROP TABLE IF EXISTS assistant_frontier_grants",
		"DROP TABLE IF EXISTS assistant_host_exec_grants",
		"DROP TABLE IF EXISTS assistant_files",
		"DROP TABLE IF EXISTS assistant_sandbox_files",
		"DROP TABLE IF EXISTS assistant_discord_state",
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range drops {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(assistantSchema); err != nil {
		return err
	}
	if _, err := tx.Exec(runsSchema); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO assistant_meta(key, value) VALUES ('schema_version', '2')`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return runV2SchemaMigrations(db)
}
