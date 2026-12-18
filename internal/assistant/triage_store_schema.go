package assistant

import (
	"database/sql"
	"errors"

	"github.com/bdatdo0601/fleet/internal/registry"
)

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

const (
	metaKeySchemaV3TriageSplit     = "schema_v3_triage_briefing_split"
	metaKeyClearBuiltinTriageRules = "clear_builtin_triage_rules_v1"
)

const triageAndBriefingSchema = `
CREATE TABLE IF NOT EXISTS assistant_digests (
  id                  TEXT PRIMARY KEY,
  trace_key           TEXT NOT NULL DEFAULT '',
  category            TEXT NOT NULL DEFAULT 'other',
  subject             TEXT NOT NULL DEFAULT '',
  suggested_channel   TEXT NOT NULL DEFAULT 'general',
  title               TEXT NOT NULL DEFAULT '',
  summary             TEXT NOT NULL DEFAULT '',
  severity            TEXT NOT NULL DEFAULT 'info',
  session_id          TEXT NOT NULL DEFAULT '',
  repo                TEXT NOT NULL DEFAULT '',
  event_count         INTEGER NOT NULL DEFAULT 1,
  latest_event_id     INTEGER NOT NULL DEFAULT 0,
  trusted             INTEGER NOT NULL DEFAULT 1,
  untrusted_events_json TEXT NOT NULL DEFAULT '[]',
  bindings_json       TEXT NOT NULL DEFAULT '[]',
  external_links_json TEXT NOT NULL DEFAULT '[]',
  settle_tier         TEXT NOT NULL DEFAULT 'default',
  first_event_at      TEXT NOT NULL DEFAULT '',
  settle_until        TEXT NOT NULL DEFAULT '',
  packet_state        TEXT NOT NULL DEFAULT 'collecting',
  sealed_at           TEXT NOT NULL DEFAULT '',
  packet_summary_json TEXT NOT NULL DEFAULT '',
  triage_outcome      TEXT NOT NULL DEFAULT '',
  triage_rule_id      TEXT NOT NULL DEFAULT '',
  triage_actor        TEXT NOT NULL DEFAULT '',
  triage_reason       TEXT NOT NULL DEFAULT '',
  defer_until         TEXT NOT NULL DEFAULT '',
  defer_count         INTEGER NOT NULL DEFAULT 0,
  defer_wait_for      TEXT NOT NULL DEFAULT '',
  defer_on_timeout    TEXT NOT NULL DEFAULT '',
  triaged_at          TEXT NOT NULL DEFAULT '',
  created_at          TEXT NOT NULL,
  updated_at          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_digests_collecting_trace
  ON assistant_digests(packet_state, trace_key, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_digests_collecting_subj
  ON assistant_digests(packet_state, category, subject, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_digests_due
  ON assistant_digests(packet_state, settle_until, defer_until);
CREATE INDEX IF NOT EXISTS idx_digests_updated
  ON assistant_digests(updated_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS assistant_digest_events (
  digest_id       TEXT NOT NULL,
  raw_event_id    INTEGER NOT NULL,
  event_type      TEXT NOT NULL DEFAULT '',
  source          TEXT NOT NULL DEFAULT '',
  actor           TEXT NOT NULL DEFAULT '',
  title           TEXT NOT NULL DEFAULT '',
  summary         TEXT NOT NULL DEFAULT '',
  url             TEXT NOT NULL DEFAULT '',
  severity        TEXT NOT NULL DEFAULT 'info',
  trusted         INTEGER NOT NULL DEFAULT 1,
  trust_source    TEXT NOT NULL DEFAULT '',
  evidence_json   TEXT NOT NULL DEFAULT '',
  payload_excerpt TEXT NOT NULL DEFAULT '',
  created_at      TEXT NOT NULL,
  PRIMARY KEY (digest_id, raw_event_id)
);
CREATE INDEX IF NOT EXISTS idx_digest_events_raw
  ON assistant_digest_events(raw_event_id);

CREATE TABLE IF NOT EXISTS assistant_briefing_items (
  id                  TEXT PRIMARY KEY,
  channel_id          TEXT NOT NULL DEFAULT 'general',
  trace_key           TEXT NOT NULL DEFAULT '',
  category            TEXT NOT NULL DEFAULT 'other',
  subject             TEXT NOT NULL DEFAULT '',
  severity            TEXT NOT NULL DEFAULT 'info',
  trusted             INTEGER NOT NULL DEFAULT 1,
  group_key           TEXT NOT NULL DEFAULT '',
  group_label         TEXT NOT NULL DEFAULT '',
  state               TEXT NOT NULL DEFAULT 'active',
  urgency             TEXT NOT NULL DEFAULT 'fyi',
  priority_score      INTEGER NOT NULL DEFAULT 0,
  priority_reason     TEXT NOT NULL DEFAULT '',
  headline            TEXT NOT NULL DEFAULT '',
  summary             TEXT NOT NULL DEFAULT '',
  live_status         TEXT NOT NULL DEFAULT '',
  suggested_action    TEXT NOT NULL DEFAULT '',
  facts_json          TEXT NOT NULL DEFAULT '[]',
  open_loops_json     TEXT NOT NULL DEFAULT '[]',
  external_links_json TEXT NOT NULL DEFAULT '[]',
  bindings_json       TEXT NOT NULL DEFAULT '[]',
  untrusted_events_json TEXT NOT NULL DEFAULT '[]',
  watch_condition     TEXT NOT NULL DEFAULT '',
  next_check_at       TEXT NOT NULL DEFAULT '',
  check_count         INTEGER NOT NULL DEFAULT 0,
  watch_max_checks    INTEGER NOT NULL DEFAULT 6,
  snoozed_until       TEXT NOT NULL DEFAULT '',
  expires_at          TEXT NOT NULL DEFAULT '',
  expiry_reason       TEXT NOT NULL DEFAULT '',
  resolved_by         TEXT NOT NULL DEFAULT '',
  resolution_reason   TEXT NOT NULL DEFAULT '',
  resolved_at         TEXT NOT NULL DEFAULT '',
  briefing_message_id INTEGER NOT NULL DEFAULT 0,
  created_at          TEXT NOT NULL,
  updated_at          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_briefing_items_state
  ON assistant_briefing_items(state, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_briefing_items_trace
  ON assistant_briefing_items(trace_key, state, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_briefing_items_watch
  ON assistant_briefing_items(state, next_check_at);

CREATE TABLE IF NOT EXISTS assistant_briefing_digests (
  briefing_id TEXT NOT NULL,
  digest_id   TEXT NOT NULL,
  role        TEXT NOT NULL,
  linked_at   TEXT NOT NULL,
  PRIMARY KEY (briefing_id, digest_id, role)
);
CREATE INDEX IF NOT EXISTS idx_briefing_digests_digest
  ON assistant_briefing_digests(digest_id);

CREATE TABLE IF NOT EXISTS assistant_briefing_topics (
  briefing_id TEXT NOT NULL,
  topic_id    TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  PRIMARY KEY (briefing_id, topic_id)
);
CREATE INDEX IF NOT EXISTS idx_briefing_topics_topic
  ON assistant_briefing_topics(topic_id);

CREATE TABLE IF NOT EXISTS assistant_triage_rules (
  id                 TEXT PRIMARY KEY,
  position           INTEGER NOT NULL,
  name               TEXT NOT NULL,
  enabled            INTEGER NOT NULL DEFAULT 1,
  origin             TEXT NOT NULL DEFAULT 'user',
  match_expr         TEXT NOT NULL,
  action             TEXT NOT NULL,
  action_params_json TEXT NOT NULL DEFAULT '{}',
  reason             TEXT NOT NULL DEFAULT '',
  expires_at         TEXT NOT NULL DEFAULT '',
  hit_count          INTEGER NOT NULL DEFAULT 0,
  last_hit_at        TEXT NOT NULL DEFAULT '',
  created_at         TEXT NOT NULL,
  updated_at         TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_triage_rules_pos
  ON assistant_triage_rules(position ASC, id ASC);

CREATE TABLE IF NOT EXISTS assistant_triage_suggestions (
  id                 TEXT PRIMARY KEY,
  digest_id          TEXT NOT NULL DEFAULT '',
  name               TEXT NOT NULL,
  match_expr         TEXT NOT NULL,
  action             TEXT NOT NULL,
  action_params_json TEXT NOT NULL DEFAULT '{}',
  reason             TEXT NOT NULL DEFAULT '',
  status             TEXT NOT NULL DEFAULT 'pending',
  created_at         TEXT NOT NULL,
  updated_at         TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_triage_suggestions_status
  ON assistant_triage_suggestions(status, created_at DESC);
`

func migrateV3TriageBriefingReset(db *sql.DB) error {
	if err := runOnceMetaMigration(db, metaKeySchemaV3TriageSplit, func() error {
		drops := []string{
			"DROP TABLE IF EXISTS assistant_digest_items",
			"DROP TABLE IF EXISTS assistant_digest_events",
			"DROP TABLE IF EXISTS assistant_briefing_topics",
			"DROP TABLE IF EXISTS assistant_trace_state",
			"DROP TABLE IF EXISTS assistant_stream_feedback",
			"DROP TABLE IF EXISTS assistant_digests",
			"DROP TABLE IF EXISTS assistant_briefing_items",
			"DROP TABLE IF EXISTS assistant_briefing_digests",
			"DROP TABLE IF EXISTS assistant_triage_rules",
			"DROP TABLE IF EXISTS assistant_triage_suggestions",
			"DELETE FROM assistant_read_receipts WHERE kind = 'digest'",
			"DELETE FROM assistant_meta WHERE key = 'events_proactive_mutes'",
		}
		for _, stmt := range drops {
			if _, err := db.Exec(stmt); err != nil {
				return err
			}
		}
		if _, err := db.Exec(triageAndBriefingSchema); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := db.Exec(triageAndBriefingSchema); err != nil {
		return err
	}
	if err := runOnceMetaMigration(db, metaKeyClearBuiltinTriageRules, func() error {
		_, err := db.Exec(`DELETE FROM assistant_triage_rules WHERE origin = 'builtin' OR id LIKE 'builtin-%'`)
		return err
	}); err != nil {
		return err
	}
	return runOnceMetaMigration(db, metaKeyCleanHarnessTopicModels, func() error {
		if _, err := db.Exec(`UPDATE assistant_topics SET model = '' WHERE LOWER(TRIM(model)) IN ('claude', 'codex', 'agy', 'antigravity')`); err != nil {
			return err
		}
		_, err := db.Exec(`UPDATE assistant_inbox SET model_override = '' WHERE status = 'queued' AND LOWER(TRIM(model_override)) IN ('claude', 'codex', 'agy', 'antigravity')`)
		return err
	})
}
