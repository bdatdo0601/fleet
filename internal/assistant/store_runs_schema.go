package assistant

import (
	"database/sql"
	"strings"
)

const runsSchema = `
CREATE TABLE IF NOT EXISTS assistant_runs (
  id                 TEXT PRIMARY KEY,
  inbox_event_id     INTEGER NOT NULL UNIQUE,
  origin_source      TEXT NOT NULL DEFAULT '',
  channel_id         TEXT NOT NULL,
  topic_id           TEXT NOT NULL DEFAULT '',
  context_epoch      INTEGER NOT NULL DEFAULT 1,
  status             TEXT NOT NULL DEFAULT 'running',
  model              TEXT NOT NULL DEFAULT '',
  round              INTEGER NOT NULL DEFAULT 0,
  paused_limit_round INTEGER NOT NULL DEFAULT 0,
  restart_count      INTEGER NOT NULL DEFAULT 0,
  stalled_restarts   INTEGER NOT NULL DEFAULT 0,
  restart_round      INTEGER NOT NULL DEFAULT 0,
  usage_json         TEXT NOT NULL DEFAULT '{}',
  notes_json         TEXT NOT NULL DEFAULT '[]',
  reasoning          TEXT NOT NULL DEFAULT '',
  widgets_json       TEXT NOT NULL DEFAULT '[]',
  last_ui_text       TEXT NOT NULL DEFAULT '',
  topic_resolved     INTEGER NOT NULL DEFAULT 0,
  visibility         TEXT NOT NULL DEFAULT 'chat',
  lane               TEXT NOT NULL DEFAULT '',
  approval_policy    TEXT NOT NULL DEFAULT '',
  result_summary     TEXT NOT NULL DEFAULT '',
  result_json        TEXT NOT NULL DEFAULT '{}',
  escalated_topic_id TEXT NOT NULL DEFAULT '',
  created_at         TEXT NOT NULL,
  updated_at         TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assistant_runs_status
  ON assistant_runs(status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_assistant_runs_channel_topic
  ON assistant_runs(channel_id, context_epoch, topic_id, status, updated_at DESC);

CREATE TABLE IF NOT EXISTS assistant_run_steps (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id          TEXT NOT NULL,
  round           INTEGER NOT NULL,
  seq             INTEGER NOT NULL DEFAULT 0,
  kind            TEXT NOT NULL,
  call_id         TEXT NOT NULL DEFAULT '',
  tool_name       TEXT NOT NULL DEFAULT '',
  replay_policy   TEXT NOT NULL DEFAULT 'unsafe',
  payload_json       TEXT NOT NULL DEFAULT '{}',
  idempotency_key    TEXT NOT NULL DEFAULT '',
  outcome            TEXT NOT NULL DEFAULT '',
  cleanup_status     TEXT NOT NULL DEFAULT 'confirmed',
  cleanup_ref_json   TEXT NOT NULL DEFAULT '{}',
  cleanup_not_before TEXT NOT NULL DEFAULT '',
  evidence_pinned    INTEGER NOT NULL DEFAULT 0,
  created_at         TEXT NOT NULL,
  UNIQUE(run_id, round, kind, call_id)
);
CREATE INDEX IF NOT EXISTS idx_assistant_run_steps_run
  ON assistant_run_steps(run_id, round ASC, id ASC);
`

func migrateRunsSchema(db *sql.DB) error {
	var runTables int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('assistant_runs', 'assistant_run_steps')`,
	).Scan(&runTables); err != nil {
		return err
	}
	aprCols, err := listTableColumns(db, "assistant_approvals")
	if err != nil {
		return err
	}
	missingCols := missingApprovalRunColumns(aprCols)
	if runTables == 2 {
		runCols, err := listTableColumns(db, "assistant_runs")
		if err != nil {
			return err
		}
		missingCols = append(missingCols, missingAssistantRunColumns(runCols)...)
		stepCols, err := listTableColumns(db, "assistant_run_steps")
		if err != nil {
			return err
		}
		missingCols = append(missingCols, missingRunStepColumns(stepCols)...)
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if runTables < 2 {
		if _, err := tx.Exec(runsSchema); err != nil {
			return err
		}
	}
	for _, alter := range missingCols {
		if _, err := tx.Exec(alter); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs
		 SET origin_source = COALESCE((SELECT source FROM assistant_inbox WHERE id = assistant_runs.inbox_event_id), '')
		 WHERE origin_source = ''`,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func listTableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid, notnull, pk int
			name, ctype      string
			dflt             sql.NullString
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[strings.ToLower(name)] = true
	}
	return cols, rows.Err()
}

func missingApprovalRunColumns(cols map[string]bool) []string {
	specs := []struct {
		col   string
		alter string
	}{
		{"run_id", `ALTER TABLE assistant_approvals ADD COLUMN run_id TEXT NOT NULL DEFAULT ''`},
		{"run_round", `ALTER TABLE assistant_approvals ADD COLUMN run_round INTEGER NOT NULL DEFAULT 0`},
		{"call_id", `ALTER TABLE assistant_approvals ADD COLUMN call_id TEXT NOT NULL DEFAULT ''`},
	}
	var out []string
	for _, s := range specs {
		if !cols[s.col] {
			out = append(out, s.alter)
		}
	}
	return out
}

func missingAssistantRunColumns(cols map[string]bool) []string {
	specs := []struct {
		col   string
		alter string
	}{
		{"origin_source", `ALTER TABLE assistant_runs ADD COLUMN origin_source TEXT NOT NULL DEFAULT ''`},
		{"paused_limit_round", `ALTER TABLE assistant_runs ADD COLUMN paused_limit_round INTEGER NOT NULL DEFAULT 0`},
		{"stalled_restarts", `ALTER TABLE assistant_runs ADD COLUMN stalled_restarts INTEGER NOT NULL DEFAULT 0`},
		{"restart_round", `ALTER TABLE assistant_runs ADD COLUMN restart_round INTEGER NOT NULL DEFAULT 0`},
		{"visibility", `ALTER TABLE assistant_runs ADD COLUMN visibility TEXT NOT NULL DEFAULT 'chat'`},
		{"lane", `ALTER TABLE assistant_runs ADD COLUMN lane TEXT NOT NULL DEFAULT ''`},
		{"approval_policy", `ALTER TABLE assistant_runs ADD COLUMN approval_policy TEXT NOT NULL DEFAULT ''`},
		{"result_summary", `ALTER TABLE assistant_runs ADD COLUMN result_summary TEXT NOT NULL DEFAULT ''`},
		{"result_json", `ALTER TABLE assistant_runs ADD COLUMN result_json TEXT NOT NULL DEFAULT '{}'`},
		{"escalated_topic_id", `ALTER TABLE assistant_runs ADD COLUMN escalated_topic_id TEXT NOT NULL DEFAULT ''`},
		{"applied_role_json", `ALTER TABLE assistant_runs ADD COLUMN applied_role_json TEXT NOT NULL DEFAULT ''`},
	}
	var out []string
	for _, s := range specs {
		if !cols[s.col] {
			out = append(out, s.alter)
		}
	}
	return out
}

func missingRunStepColumns(cols map[string]bool) []string {
	specs := []struct {
		col   string
		alter string
	}{
		{"outcome", `ALTER TABLE assistant_run_steps ADD COLUMN outcome TEXT NOT NULL DEFAULT ''`},
		{"cleanup_status", `ALTER TABLE assistant_run_steps ADD COLUMN cleanup_status TEXT NOT NULL DEFAULT 'confirmed'`},
		{"cleanup_ref_json", `ALTER TABLE assistant_run_steps ADD COLUMN cleanup_ref_json TEXT NOT NULL DEFAULT '{}'`},
		{"cleanup_not_before", `ALTER TABLE assistant_run_steps ADD COLUMN cleanup_not_before TEXT NOT NULL DEFAULT ''`},
		{"evidence_pinned", `ALTER TABLE assistant_run_steps ADD COLUMN evidence_pinned INTEGER NOT NULL DEFAULT 0`},
	}
	var out []string
	for _, s := range specs {
		if !cols[s.col] {
			out = append(out, s.alter)
		}
	}
	return out
}
