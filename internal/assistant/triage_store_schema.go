package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/google/uuid"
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
	metaKeySchemaV3TriageSplit                 = "schema_v3_triage_briefing_split"
	metaKeyClearBuiltinTriageRules             = "clear_builtin_triage_rules_v1"
	metaKeySchemaV5BriefingTracks              = "schema_v5_briefing_tracks"
	metaKeySchemaV6StreamProfiles              = "schema_v6_stream_profiles"
	metaKeySchemaV7RemoveNoiseAndSanitizeCards = "schema_v7_remove_noise_and_sanitize_briefings"
	metaKeySchemaV8TriageWorkflowCutover       = "schema_v8_triage_workflow_cutover"
	metaKeySchemaV9BriefingGenerativeRework    = "schema_v9_briefing_generative_rework"
)

const triageAndBriefingSchema = `
CREATE TABLE IF NOT EXISTS assistant_digests (
  id                  TEXT PRIMARY KEY,
  trace_key           TEXT NOT NULL DEFAULT '',
  category            TEXT NOT NULL DEFAULT 'other',
  archetype           TEXT NOT NULL DEFAULT '',
  card_kind           TEXT NOT NULL DEFAULT '',
  workstream_key      TEXT NOT NULL DEFAULT '',
  workstream_label    TEXT NOT NULL DEFAULT '',
  goal_title          TEXT NOT NULL DEFAULT '',
  due_at              TEXT NOT NULL DEFAULT '',
  rolling_key         TEXT NOT NULL DEFAULT '',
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
  worker_status       TEXT NOT NULL DEFAULT '',
  worker_run_id       TEXT NOT NULL DEFAULT '',
  worker_step         TEXT NOT NULL DEFAULT '',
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
  evidence_json     TEXT NOT NULL DEFAULT '',
  payload_excerpt   TEXT NOT NULL DEFAULT '',
  items_json        TEXT NOT NULL DEFAULT '[]',
  triage_hints_json TEXT NOT NULL DEFAULT '{}',
  created_at        TEXT NOT NULL,
  PRIMARY KEY (digest_id, raw_event_id)
);
CREATE INDEX IF NOT EXISTS idx_digest_events_raw
  ON assistant_digest_events(raw_event_id);

CREATE TABLE IF NOT EXISTS assistant_briefing_items (
  id                  TEXT PRIMARY KEY,
  channel_id          TEXT NOT NULL DEFAULT 'general',
  trace_key           TEXT NOT NULL DEFAULT '',
  category            TEXT NOT NULL DEFAULT 'other',
  archetype           TEXT NOT NULL DEFAULT '',
  card_kind           TEXT NOT NULL DEFAULT '',
  attention_kind      TEXT NOT NULL DEFAULT '',
  workstream_key      TEXT NOT NULL DEFAULT '',
  workstream_label    TEXT NOT NULL DEFAULT '',
  goal_title          TEXT NOT NULL DEFAULT '',
  due_at              TEXT NOT NULL DEFAULT '',
  rolling_key         TEXT NOT NULL DEFAULT '',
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
  card_blocks_json    TEXT NOT NULL DEFAULT '[]',
  ui_surface_json     TEXT NOT NULL DEFAULT '',
  ui_surface_rev      TEXT NOT NULL DEFAULT '',
  pinned_fields_json  TEXT NOT NULL DEFAULT '[]',
  acknowledged_at     TEXT NOT NULL DEFAULT '',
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
  worker_status       TEXT NOT NULL DEFAULT 'idle',
  worker_step         TEXT NOT NULL DEFAULT '',
  worker_run_id       TEXT NOT NULL DEFAULT '',
  worker_updated_at   TEXT NOT NULL DEFAULT '',
  actions_taken_json  TEXT NOT NULL DEFAULT '[]',
  suggested_actions_json TEXT NOT NULL DEFAULT '[]',
  created_at          TEXT NOT NULL,
  updated_at          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_briefing_items_state
  ON assistant_briefing_items(state, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_briefing_items_trace
  ON assistant_briefing_items(trace_key, state, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_briefing_items_watch
  ON assistant_briefing_items(state, next_check_at);

CREATE TABLE IF NOT EXISTS assistant_workstreams (
  key              TEXT PRIMARY KEY,
  label            TEXT NOT NULL,
  description      TEXT NOT NULL DEFAULT '',
  match_rules_json TEXT NOT NULL DEFAULT '{}',
  priority_bias    TEXT NOT NULL DEFAULT 'normal',
  pinned           INTEGER NOT NULL DEFAULT 0,
  position         INTEGER NOT NULL DEFAULT 0,
  origin           TEXT NOT NULL DEFAULT 'user',
  status           TEXT NOT NULL DEFAULT 'active',
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_workstreams_order
  ON assistant_workstreams(status, pinned DESC, position ASC);

CREATE TABLE IF NOT EXISTS assistant_briefing_digests (
  briefing_id TEXT NOT NULL,
  digest_id   TEXT NOT NULL,
  role        TEXT NOT NULL,
  linked_at   TEXT NOT NULL,
  track_id    TEXT NOT NULL DEFAULT '',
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

CREATE TABLE IF NOT EXISTS assistant_briefing_tracks (
  id                  TEXT PRIMARY KEY,
  briefing_id         TEXT NOT NULL,
  trace_key           TEXT NOT NULL DEFAULT '',
  kind                TEXT NOT NULL DEFAULT 'other',
  label               TEXT NOT NULL DEFAULT '',
  status              TEXT NOT NULL DEFAULT 'active',
  status_line         TEXT NOT NULL DEFAULT '',
  session_id          TEXT NOT NULL DEFAULT '',
  repo                TEXT NOT NULL DEFAULT '',
  branch              TEXT NOT NULL DEFAULT '',
  trusted             INTEGER NOT NULL DEFAULT 1,
  link_source         TEXT NOT NULL DEFAULT 'deterministic',
  link_confidence     REAL NOT NULL DEFAULT 1.0,
  external_links_json TEXT NOT NULL DEFAULT '[]',
  created_at          TEXT NOT NULL,
  updated_at          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_briefing_tracks_briefing
  ON assistant_briefing_tracks(briefing_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_briefing_tracks_trace
  ON assistant_briefing_tracks(trace_key, updated_at DESC);

CREATE TABLE IF NOT EXISTS assistant_briefing_keys (
  briefing_id TEXT NOT NULL,
  track_id    TEXT NOT NULL DEFAULT '',
  entity_key  TEXT NOT NULL,
  kind        TEXT NOT NULL DEFAULT 'custom',
  source      TEXT NOT NULL DEFAULT 'deterministic',
  created_at  TEXT NOT NULL,
  updated_at  TEXT NOT NULL,
  PRIMARY KEY (briefing_id, entity_key)
);
CREATE INDEX IF NOT EXISTS idx_briefing_keys_lookup
  ON assistant_briefing_keys(entity_key, updated_at DESC);

CREATE TABLE IF NOT EXISTS assistant_briefing_exclusions (
  key_a      TEXT NOT NULL,
  key_b      TEXT NOT NULL,
  reason     TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  PRIMARY KEY (key_a, key_b)
);

CREATE TABLE IF NOT EXISTS assistant_briefing_link_suggestions (
  id                 TEXT PRIMARY KEY,
  source_briefing_id TEXT NOT NULL,
  target_briefing_id TEXT NOT NULL,
  source_track_id    TEXT NOT NULL DEFAULT '',
  confidence         REAL NOT NULL DEFAULT 0.0,
  reason             TEXT NOT NULL DEFAULT '',
  status             TEXT NOT NULL DEFAULT 'pending',
  created_at         TEXT NOT NULL,
  updated_at         TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_briefing_link_suggestions_src
  ON assistant_briefing_link_suggestions(source_briefing_id, status);

CREATE TABLE IF NOT EXISTS assistant_briefing_link_events (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  event_kind         TEXT NOT NULL,
  briefing_id        TEXT NOT NULL,
  target_briefing_id TEXT NOT NULL DEFAULT '',
  track_id           TEXT NOT NULL DEFAULT '',
  digest_id          TEXT NOT NULL DEFAULT '',
  track_kind         TEXT NOT NULL DEFAULT '',
  peer_track_kinds   TEXT NOT NULL DEFAULT '[]',
  link_source        TEXT NOT NULL DEFAULT '',
  jev_prob           REAL NOT NULL DEFAULT 0.0,
  jev_margin         REAL NOT NULL DEFAULT 0.0,
  matched_keys_json  TEXT NOT NULL DEFAULT '[]',
  repo               TEXT NOT NULL DEFAULT '',
  channel_id         TEXT NOT NULL DEFAULT '',
  reason             TEXT NOT NULL DEFAULT '',
  created_at         TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_briefing_link_events_created
  ON assistant_briefing_link_events(created_at DESC);

CREATE TABLE IF NOT EXISTS assistant_correlation_rules (
  id            TEXT PRIMARY KEY,
  position      INTEGER NOT NULL,
  name          TEXT NOT NULL,
  enabled       INTEGER NOT NULL DEFAULT 1,
  origin        TEXT NOT NULL DEFAULT 'user',
  match_expr    TEXT NOT NULL,
  action        TEXT NOT NULL,
  key_prefix    TEXT NOT NULL DEFAULT '',
  extract_regex TEXT NOT NULL DEFAULT '',
  target_kind   TEXT NOT NULL DEFAULT '',
  reason        TEXT NOT NULL DEFAULT '',
  hit_count     INTEGER NOT NULL DEFAULT 0,
  last_hit_at   TEXT NOT NULL DEFAULT '',
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_correlation_rules_pos
  ON assistant_correlation_rules(position ASC, id ASC);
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
	if err := runOnceMetaMigration(db, metaKeySchemaV5BriefingTracks, func() error {
		return migrateV5BriefingTracksTx(db)
	}); err != nil {
		return err
	}
	if err := runOnceMetaMigration(db, metaKeySchemaV6StreamProfiles, func() error {
		return migrateV6StreamProfilesTx(db)
	}); err != nil {
		return err
	}
	if err := runOnceMetaMigration(db, metaKeySchemaV7RemoveNoiseAndSanitizeCards, func() error {
		return migrateV7RemoveNoiseAndSanitizeBriefings(db)
	}); err != nil {
		return err
	}
	if err := runOnceMetaMigration(db, metaKeySchemaV8TriageWorkflowCutover, func() error {
		return migrateV8TriageWorkflowCutover(db)
	}); err != nil {
		return err
	}
	if err := runOnceMetaMigration(db, metaKeySchemaV9BriefingGenerativeRework, func() error {
		return migrateV9BriefingGenerativeRework(db)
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

func columnExistsInTable(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(strings.TrimSpace(name), column) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func migrateV6StreamProfilesTx(db *sql.DB) error {
	for _, spec := range []struct{ table, col, def string }{
		{"assistant_digests", "archetype", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digests", "rolling_key", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digest_events", "items_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"assistant_digest_events", "triage_hints_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"assistant_briefing_items", "archetype", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "rolling_key", "TEXT NOT NULL DEFAULT ''"},
	} {
		hasCol, err := columnExistsInTable(db, spec.table, spec.col)
		if err != nil {
			return err
		}
		if hasCol {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + spec.table + ` ADD COLUMN ` + spec.col + ` ` + spec.def); err != nil {
			return err
		}
	}
	return nil
}

func migrateV8TriageWorkflowCutover(db *sql.DB) error {
	for _, spec := range []struct{ table, col, def string }{
		{"assistant_digests", "worker_status", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digests", "worker_run_id", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digests", "worker_step", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "worker_status", "TEXT NOT NULL DEFAULT 'idle'"},
		{"assistant_briefing_items", "worker_step", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "worker_run_id", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "worker_updated_at", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "actions_taken_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"assistant_briefing_items", "suggested_actions_json", "TEXT NOT NULL DEFAULT '[]'"},
	} {
		hasCol, err := columnExistsInTable(db, spec.table, spec.col)
		if err != nil {
			return err
		}
		if hasCol {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + spec.table + ` ADD COLUMN ` + spec.col + ` ` + spec.def); err != nil {
			return err
		}
	}
	// Clean cutover: drop transient digest/briefing rows while preserving user rules & correlation rules.
	clears := []string{
		"DELETE FROM assistant_briefing_link_suggestions",
		"DELETE FROM assistant_briefing_keys",
		"DELETE FROM assistant_briefing_tracks",
		"DELETE FROM assistant_briefing_topics",
		"DELETE FROM assistant_briefing_digests",
		"DELETE FROM assistant_briefing_items",
		"DELETE FROM assistant_digest_events",
		"DELETE FROM assistant_digests",
	}
	for _, stmt := range clears {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func migrateV9BriefingGenerativeRework(db *sql.DB) error {
	for _, spec := range []struct{ table, col, def string }{
		{"assistant_digests", "card_kind", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digests", "workstream_key", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digests", "workstream_label", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digests", "goal_title", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_digests", "due_at", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "card_kind", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "attention_kind", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "workstream_key", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "workstream_label", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "goal_title", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "due_at", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "card_blocks_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"assistant_briefing_items", "ui_surface_json", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "ui_surface_rev", "TEXT NOT NULL DEFAULT ''"},
		{"assistant_briefing_items", "pinned_fields_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"assistant_briefing_items", "acknowledged_at", "TEXT NOT NULL DEFAULT ''"},
	} {
		hasCol, err := columnExistsInTable(db, spec.table, spec.col)
		if err != nil {
			return err
		}
		if hasCol {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + spec.table + ` ADD COLUMN ` + spec.col + ` ` + spec.def); err != nil {
			return err
		}
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS assistant_workstreams (
		key              TEXT PRIMARY KEY,
		label            TEXT NOT NULL,
		description      TEXT NOT NULL DEFAULT '',
		match_rules_json TEXT NOT NULL DEFAULT '{}',
		priority_bias    TEXT NOT NULL DEFAULT 'normal',
		pinned           INTEGER NOT NULL DEFAULT 0,
		position         INTEGER NOT NULL DEFAULT 0,
		origin           TEXT NOT NULL DEFAULT 'user',
		status           TEXT NOT NULL DEFAULT 'active',
		created_at       TEXT NOT NULL,
		updated_at       TEXT NOT NULL
	)`); err != nil {
		return err
	}
	return backfillV9BriefingFields(db)
}

func backfillV9BriefingFields(db *sql.DB) error {
	rows, err := db.Query(
		`SELECT id, category, archetype, rolling_key, group_key, group_label, state, urgency, priority_score, headline, live_status
		 FROM assistant_briefing_items`,
	)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type v9Row struct {
		id, cat, arch, rk, gk, gl, state, urg, headline, liveStatus string
		score                                                       int
	}
	var list []v9Row
	for rows.Next() {
		var r v9Row
		if sErr := rows.Scan(&r.id, &r.cat, &r.arch, &r.rk, &r.gk, &r.gl, &r.state, &r.urg, &r.score, &r.headline, &r.liveStatus); sErr != nil {
			return sErr
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	nowISO := registry.NowISO()
	for _, r := range list {
		ck := DeriveCardKind(r.cat, r.arch, r.rk)
		ak := DeriveAttentionKind(BriefingItem{
			Category: r.cat, CardKind: ck, State: r.state, Urgency: r.urg, PriorityScore: r.score, LiveStatus: r.liveStatus,
		})
		wsKey, wsLabel := fallbackWorkstreamForCategory(r.cat, "")
		if after, ok := strings.CutPrefix(strings.ToLower(r.gk), "repo:"); ok {
			repo := after
			wsKey, wsLabel = fallbackWorkstreamForCategory(r.cat, repo)
			_, _ = db.Exec(
				`INSERT OR IGNORE INTO assistant_workstreams(key, label, description, match_rules_json, priority_bias, pinned, position, origin, status, created_at, updated_at)
				 VALUES (?, ?, ?, ?, 'normal', 0, 10, 'repo', 'active', ?, ?)`,
				wsKey, wsLabel, "Repository workstream for "+repo, `{"repos":["`+repo+`"]}`, nowISO, nowISO,
			)
		}
		goalTitle := ""
		if ck == "agent_work" {
			goalTitle = truncateText(strings.TrimSpace(r.headline), 120)
		}
		_, _ = db.Exec(
			`UPDATE assistant_briefing_items
			 SET card_kind = ?, attention_kind = ?, workstream_key = ?, workstream_label = ?, goal_title = ?
			 WHERE id = ?`,
			ck, ak, wsKey, wsLabel, goalTitle, r.id,
		)
	}
	return nil
}

func migrateV7RemoveNoiseAndSanitizeBriefings(db *sql.DB) error {
	if _, err := db.Exec(`DELETE FROM assistant_triage_rules WHERE LOWER(TRIM(action)) = 'noise'`); err != nil {
		return err
	}
	if _, err := db.Exec(`DELETE FROM assistant_triage_suggestions WHERE LOWER(TRIM(action)) = 'noise' AND status = 'pending'`); err != nil {
		return err
	}
	rows, err := db.Query(
		`SELECT id, state, headline, summary, live_status, suggested_action, priority_reason, watch_condition, external_links_json
		 FROM assistant_briefing_items`,
	)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type cleanRow struct {
		id, state, summary, liveStatus, suggestedAction, priorityReason, watchCondition, linksJSON string
		changed                                                                                    bool
	}
	var updates []cleanRow
	for rows.Next() {
		var r cleanRow
		var headline, origSummary, origStatus, origAction, origPrioReason, origWatch, origLinks string
		if sErr := rows.Scan(&r.id, &r.state, &headline, &origSummary, &origStatus, &origAction, &origPrioReason, &origWatch, &origLinks); sErr != nil {
			return sErr
		}
		r.summary = origSummary
		if origSummary != "" && (hasLeakedLLMReasoning(origSummary) || len([]rune(origSummary)) > maxBriefingSummaryRunes) {
			r.summary = polishBriefingSummary(origSummary, headline)
			r.changed = r.changed || r.summary != origSummary
		}
		r.liveStatus = polishBriefingLiveStatus(origStatus)
		r.suggestedAction = polishBriefingSuggestedAction(origAction)
		r.priorityReason = polishBriefingPriorityReason(origPrioReason)
		if strings.EqualFold(r.state, BriefingStateWatching) || strings.EqualFold(r.state, "investigating") {
			r.watchCondition = polishBriefingWatchCondition(origWatch)
		} else {
			r.watchCondition = ""
		}
		parsedLinks := unmarshalExternalLinksJSON(origLinks)
		dedupedLinks := dedupeBriefingExternalLinks(parsedLinks, maxDigestExternalLinks)
		r.linksJSON = marshalExternalLinksJSON(dedupedLinks)
		if r.liveStatus != origStatus || r.suggestedAction != origAction || r.priorityReason != origPrioReason || r.watchCondition != origWatch || r.linksJSON != origLinks {
			r.changed = true
		}
		if r.changed {
			updates = append(updates, r)
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return rErr
	}
	_ = rows.Close()
	for _, u := range updates {
		if _, err := db.Exec(
			`UPDATE assistant_briefing_items
			 SET summary = ?, live_status = ?, suggested_action = ?, priority_reason = ?, watch_condition = ?, external_links_json = ?
			 WHERE id = ?`,
			u.summary, u.liveStatus, u.suggestedAction, u.priorityReason, u.watchCondition, u.linksJSON, u.id,
		); err != nil {
			return err
		}
	}
	return nil
}

func inferBackfillTrackKind(cat, traceKey string) string {
	lowCat := strings.ToLower(strings.TrimSpace(cat))
	lowTrace := strings.ToLower(strings.TrimSpace(traceKey))
	switch {
	case strings.HasPrefix(lowTrace, "gh:pr:"):
		return "pr"
	case strings.HasPrefix(lowTrace, "gh:release:"):
		return "release"
	case strings.HasPrefix(lowTrace, "gh:"):
		return "ci"
	case lowCat == "agent" || strings.HasPrefix(lowTrace, "agent:"):
		return "agent"
	case lowCat == "slack" || lowCat == "mail" || lowCat == "calendar" || lowCat == "rss" || lowCat == "vault":
		return lowCat
	case lowCat == "infra":
		return "incident"
	default:
		return "other"
	}
}

func inferBackfillTrackStatus(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case BriefingStateResolved, BriefingStateDismissed, BriefingStateExpired:
		return TrackStatusDone
	case BriefingStateNeedsInput:
		return TrackStatusWaiting
	default:
		return TrackStatusActive
	}
}

type v5BackfillRow struct {
	id         string
	traceKey   string
	cat        string
	subj       string
	state      string
	headline   string
	liveStatus string
	trusted    int
	linksJSON  string
	createdAt  string
	updatedAt  string
}

func queryV5BackfillRows(db *sql.DB) ([]v5BackfillRow, error) {
	rows, err := db.Query(
		`SELECT b.id, b.trace_key, b.category, b.subject, b.state, b.headline, b.live_status, b.trusted, b.external_links_json, b.created_at, b.updated_at
		 FROM assistant_briefing_items b
		 WHERE NOT EXISTS (SELECT 1 FROM assistant_briefing_tracks t WHERE t.briefing_id = b.id)`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var list []v5BackfillRow
	for rows.Next() {
		var r v5BackfillRow
		if sErr := rows.Scan(&r.id, &r.traceKey, &r.cat, &r.subj, &r.state, &r.headline, &r.liveStatus, &r.trusted, &r.linksJSON, &r.createdAt, &r.updatedAt); sErr != nil {
			return nil, sErr
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func migrateV5BriefingTracksTx(db *sql.DB) error {
	hasCol, err := columnExistsInTable(db, "assistant_briefing_digests", "track_id")
	if err != nil {
		return err
	}
	if !hasCol {
		if _, err := db.Exec(`ALTER TABLE assistant_briefing_digests ADD COLUMN track_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_briefing_digests_track ON assistant_briefing_digests(track_id)`); err != nil {
		return err
	}
	list, err := queryV5BackfillRows(db)
	if err != nil {
		return err
	}
	for _, r := range list {
		trackID := "trk-" + uuid.NewString()[:8]
		traceKey := cmp.Or(strings.TrimSpace(r.traceKey), strings.TrimSpace(r.subj), "brief:"+r.id)
		kind := inferBackfillTrackKind(r.cat, traceKey)
		status := inferBackfillTrackStatus(r.state)
		label := truncateText(cmp.Or(strings.TrimSpace(r.headline), traceKey), 80)
		sessionID := ""
		if rest, ok := strings.CutPrefix(strings.ToLower(traceKey), "agent:"); ok {
			sessionID = strings.TrimSpace(rest)
		}
		if _, err := db.Exec(
			`INSERT INTO assistant_briefing_tracks(
				id, briefing_id, trace_key, kind, label, status, status_line, session_id,
				repo, branch, trusted, link_source, link_confidence, external_links_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', '', ?, 'deterministic', 1.0, ?, ?, ?)`,
			trackID, r.id, traceKey, kind, label, status, truncateText(r.liveStatus, 140),
			sessionID, r.trusted, cmp.Or(r.linksJSON, "[]"), r.createdAt, r.updatedAt,
		); err != nil {
			return err
		}
		if _, err := db.Exec(
			`UPDATE assistant_briefing_digests SET track_id = ? WHERE briefing_id = ? AND track_id = ''`,
			trackID, r.id,
		); err != nil {
			return err
		}
		if strings.TrimSpace(r.traceKey) != "" {
			if ek, eKind, ok := normalizeBriefingEntityKey(r.traceKey, ""); ok {
				_, _ = db.Exec(
					`INSERT OR IGNORE INTO assistant_briefing_keys(briefing_id, track_id, entity_key, kind, source, created_at, updated_at)
					 VALUES (?, ?, ?, ?, 'deterministic', ?, ?)`,
					r.id, trackID, ek, eKind, r.createdAt, r.updatedAt,
				)
			}
		}
	}
	return nil
}
