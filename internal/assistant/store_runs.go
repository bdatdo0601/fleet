package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	// RunStatusRunning indicates an active or interrupted in-flight assistant turn.
	RunStatusRunning = "running"
	// RunStatusWaitingApproval indicates a turn paused on a pending HITL approval card.
	RunStatusWaitingApproval = "waiting_approval"
	// RunStatusPausedLimit indicates a turn that stopped after hitting maxToolRounds.
	RunStatusPausedLimit = "paused_limit"
	// RunStatusCompleted indicates a finished assistant turn.
	RunStatusCompleted = "completed"
	// RunStatusFailed indicates a turn terminated by error or crash-loop circuit breaker.
	RunStatusFailed = "failed"
	// RunStatusCancelled indicates a turn cancelled by the user or channel reset.
	RunStatusCancelled = "cancelled"

	// RunStepAssistantCalls records the assistant tool_calls message committed before execution.
	RunStepAssistantCalls = "assistant_calls"
	// RunStepToolIntent records validated tool arguments and replay policy prior to execution.
	RunStepToolIntent = "tool_intent"
	// RunStepToolResult records a completed or interrupted tool outcome for a call_id.
	RunStepToolResult = "tool_result"
	// RunStepCodeCallIntent records a bridged code_exec tool intent prior to execution.
	RunStepCodeCallIntent = "code_call_intent"
	// RunStepCodeCallResult records a completed bridged code_exec tool result for cache hits.
	RunStepCodeCallResult = "code_call_result"
	// RunStepUserSteer records a mid-turn user steering message drained at a round boundary.
	RunStepUserSteer = "user_steer"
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
  payload_json    TEXT NOT NULL DEFAULT '{}',
  idempotency_key TEXT NOT NULL DEFAULT '',
  created_at      TEXT NOT NULL,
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
		{"visibility", `ALTER TABLE assistant_runs ADD COLUMN visibility TEXT NOT NULL DEFAULT 'chat'`},
		{"lane", `ALTER TABLE assistant_runs ADD COLUMN lane TEXT NOT NULL DEFAULT ''`},
		{"approval_policy", `ALTER TABLE assistant_runs ADD COLUMN approval_policy TEXT NOT NULL DEFAULT ''`},
		{"result_summary", `ALTER TABLE assistant_runs ADD COLUMN result_summary TEXT NOT NULL DEFAULT ''`},
		{"result_json", `ALTER TABLE assistant_runs ADD COLUMN result_json TEXT NOT NULL DEFAULT '{}'`},
		{"escalated_topic_id", `ALTER TABLE assistant_runs ADD COLUMN escalated_topic_id TEXT NOT NULL DEFAULT ''`},
	}
	var out []string
	for _, s := range specs {
		if !cols[s.col] {
			out = append(out, s.alter)
		}
	}
	return out
}

// AssistantRun persists durable turn metadata and accumulated state across crashes/restarts.
type AssistantRun struct {
	ID               string          `json:"id"`
	InboxEventID     int64           `json:"inbox_event_id"`
	OriginSource     string          `json:"origin_source,omitempty"`
	ChannelID        string          `json:"channel_id"`
	TopicID          string          `json:"topic_id,omitempty"`
	ContextEpoch     int             `json:"context_epoch"`
	Status           string          `json:"status"`
	Model            string          `json:"model,omitempty"`
	Round            int             `json:"round"`
	PausedLimitRound int             `json:"paused_limit_round,omitempty"`
	RestartCount     int             `json:"restart_count"`
	Usage            StreamUsage     `json:"usage"`
	Notes            []string        `json:"notes,omitempty"`
	Reasoning        string          `json:"reasoning,omitempty"`
	Widgets          []WidgetPayload `json:"widgets,omitempty"`
	LastUIText       string          `json:"last_ui_text,omitempty"`
	TopicResolved    bool            `json:"topic_resolved,omitempty"`
	Visibility       string          `json:"visibility,omitempty"`
	Lane             string          `json:"lane,omitempty"`
	ApprovalPolicy   string          `json:"approval_policy,omitempty"`
	ResultSummary    string          `json:"result_summary,omitempty"`
	ResultJSON       string          `json:"result_json,omitempty"`
	EscalatedTopicID string          `json:"escalated_topic_id,omitempty"`
	CreatedAt        string          `json:"created_at"`
	UpdatedAt        string          `json:"updated_at"`
}

// RunStep persists one durable round or tool checkpoint inside an AssistantRun.
type RunStep struct {
	ID             int64  `json:"id"`
	RunID          string `json:"run_id"`
	Round          int    `json:"round"`
	Seq            int    `json:"seq"`
	Kind           string `json:"kind"`
	CallID         string `json:"call_id,omitempty"`
	ToolName       string `json:"tool_name,omitempty"`
	ReplayPolicy   string `json:"replay_policy,omitempty"`
	PayloadJSON    string `json:"payload_json"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	CreatedAt      string `json:"created_at"`
}

const runSelectCols = `id, inbox_event_id, origin_source, channel_id, topic_id, context_epoch, status, model,
	round, paused_limit_round, restart_count, usage_json, notes_json, reasoning, widgets_json, last_ui_text,
	topic_resolved, visibility, lane, approval_policy, result_summary, result_json, escalated_topic_id, created_at, updated_at`

func scanAssistantRun(scanner interface{ Scan(...any) error }) (AssistantRun, error) {
	var r AssistantRun
	var usageRaw, notesRaw, widgetsRaw string
	var topicRes int
	if err := scanner.Scan(
		&r.ID, &r.InboxEventID, &r.OriginSource, &r.ChannelID, &r.TopicID, &r.ContextEpoch, &r.Status, &r.Model,
		&r.Round, &r.PausedLimitRound, &r.RestartCount, &usageRaw, &notesRaw, &r.Reasoning, &widgetsRaw, &r.LastUIText,
		&topicRes, &r.Visibility, &r.Lane, &r.ApprovalPolicy, &r.ResultSummary, &r.ResultJSON, &r.EscalatedTopicID, &r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return AssistantRun{}, err
	}
	r.TopicResolved = topicRes != 0
	if strings.TrimSpace(usageRaw) != "" {
		_ = json.Unmarshal([]byte(usageRaw), &r.Usage)
	}
	if strings.TrimSpace(notesRaw) != "" {
		_ = json.Unmarshal([]byte(notesRaw), &r.Notes)
	}
	if strings.TrimSpace(widgetsRaw) != "" {
		_ = json.Unmarshal([]byte(widgetsRaw), &r.Widgets)
	}
	return r, nil
}

func marshalRunStateFields(r AssistantRun) (usageRaw, notesRaw, widgetsRaw string, topicRes int, err error) {
	ub, err := json.Marshal(r.Usage)
	if err != nil {
		return "", "", "", 0, err
	}
	usageRaw = string(ub)
	if len(r.Notes) == 0 {
		notesRaw = "[]"
	} else {
		nb, nErr := json.Marshal(r.Notes)
		if nErr != nil {
			return "", "", "", 0, nErr
		}
		notesRaw = string(nb)
	}
	if len(r.Widgets) == 0 {
		widgetsRaw = "[]"
	} else {
		wb, wErr := json.Marshal(r.Widgets)
		if wErr != nil {
			return "", "", "", 0, wErr
		}
		widgetsRaw = string(wb)
	}
	if r.TopicResolved {
		topicRes = 1
	}
	return usageRaw, notesRaw, widgetsRaw, topicRes, nil
}

func lookupInboxSource(q interface{ QueryRow(string, ...any) *sql.Row }, inboxEventID int64) string {
	if inboxEventID <= 0 {
		return ""
	}
	var src string
	if err := q.QueryRow(`SELECT source FROM assistant_inbox WHERE id = ?`, inboxEventID).Scan(&src); err != nil {
		return ""
	}
	return strings.TrimSpace(src)
}

// CreateOrResumeRun creates a new AssistantRun for inboxEventID or increments restart_count when resuming an interrupted one.
func (s *Store) CreateOrResumeRun(inboxEventID int64, channelID, topicID string, epoch int, model string) (AssistantRun, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return AssistantRun{}, false, errors.New("assistant store is closed")
	}
	now := registry.NowISO()
	existing, err := scanAssistantRun(s.db.QueryRow(
		`SELECT `+runSelectCols+` FROM assistant_runs WHERE inbox_event_id = ?`, inboxEventID,
	))
	if err == nil {
		if existing.Status == RunStatusCompleted {
			return existing, true, nil
		}
		if existing.OriginSource == "" {
			existing.OriginSource = lookupInboxSource(s.db, inboxEventID)
		}
		existing.RestartCount++
		existing.Status = RunStatusRunning
		if existing.TopicID == "" && strings.TrimSpace(topicID) != "" {
			existing.TopicID = strings.TrimSpace(topicID)
		}
		if existing.Model == "" && strings.TrimSpace(model) != "" {
			existing.Model = strings.TrimSpace(model)
		}
		existing.UpdatedAt = now
		if _, uErr := s.db.Exec(
			`UPDATE assistant_runs SET origin_source = ?, restart_count = ?, status = ?, topic_id = ?, model = ?, updated_at = ? WHERE id = ?`,
			existing.OriginSource, existing.RestartCount, existing.Status, existing.TopicID, existing.Model, now, existing.ID,
		); uErr != nil {
			return AssistantRun{}, false, uErr
		}
		return existing, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AssistantRun{}, false, err
	}
	run := AssistantRun{
		ID:           randomHexID("run"),
		InboxEventID: inboxEventID,
		OriginSource: lookupInboxSource(s.db, inboxEventID),
		ChannelID:    cmp.Or(strings.TrimSpace(channelID), "general"),
		TopicID:      strings.TrimSpace(topicID),
		ContextEpoch: max(epoch, 1),
		Status:       RunStatusRunning,
		Model:        strings.TrimSpace(model),
		Visibility:   WorkerVisibilityChat,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if _, err := s.db.Exec(
		`INSERT INTO assistant_runs(
			id, inbox_event_id, origin_source, channel_id, topic_id, context_epoch, status, model,
			round, paused_limit_round, restart_count, usage_json, notes_json, reasoning, widgets_json, last_ui_text,
			topic_resolved, visibility, lane, approval_policy, result_summary, result_json, escalated_topic_id, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, 0, '{}', '[]', '', '[]', '', 0, ?, '', '', '', '{}', '', ?, ?)`,
		run.ID, run.InboxEventID, run.OriginSource, run.ChannelID, run.TopicID, run.ContextEpoch, run.Status, run.Model, run.Visibility, run.CreatedAt, run.UpdatedAt,
	); err != nil {
		return AssistantRun{}, false, err
	}
	return run, false, nil
}

// ReopenRunForResume attaches newInboxEventID to an existing run (for approval or maxToolRounds continue resume).
func (s *Store) ReopenRunForResume(runID string, newInboxEventID int64) (AssistantRun, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return AssistantRun{}, false, errors.New("assistant store is closed")
	}
	cleanID := strings.TrimSpace(runID)
	run, err := scanAssistantRun(s.db.QueryRow(
		`SELECT `+runSelectCols+` FROM assistant_runs WHERE id = ?`, cleanID,
	))
	if err != nil {
		return AssistantRun{}, false, err
	}
	now := registry.NowISO()
	if run.InboxEventID == newInboxEventID {
		if run.Status == RunStatusCompleted {
			return run, true, nil
		}
		if run.OriginSource == "" {
			run.OriginSource = lookupInboxSource(s.db, run.InboxEventID)
		}
		run.RestartCount++
		run.Status = RunStatusRunning
		run.UpdatedAt = now
		if _, err := s.db.Exec(
			`UPDATE assistant_runs SET origin_source = ?, restart_count = ?, status = ?, updated_at = ? WHERE id = ?`,
			run.OriginSource, run.RestartCount, run.Status, now, run.ID,
		); err != nil {
			return AssistantRun{}, false, err
		}
		return run, true, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return AssistantRun{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if run.OriginSource == "" {
		run.OriginSource = lookupInboxSource(tx, run.InboxEventID)
	}
	if run.Status == RunStatusPausedLimit && run.Round > run.PausedLimitRound {
		run.PausedLimitRound = run.Round
	}
	if newInboxEventID > 0 {
		if _, err := tx.Exec(`DELETE FROM assistant_runs WHERE inbox_event_id = ? AND id != ?`, newInboxEventID, run.ID); err != nil {
			return AssistantRun{}, false, err
		}
	}
	run.InboxEventID = newInboxEventID
	run.Status = RunStatusRunning
	run.RestartCount = 0
	run.UpdatedAt = now
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET origin_source = ?, inbox_event_id = ?, status = ?, paused_limit_round = ?, restart_count = 0, updated_at = ? WHERE id = ?`,
		run.OriginSource, run.InboxEventID, run.Status, run.PausedLimitRound, now, run.ID,
	); err != nil {
		return AssistantRun{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return AssistantRun{}, false, err
	}
	return run, false, nil
}

// GetRunOriginSource returns the immutable origin inbox source attached to runID, if present.
func (s *Store) GetRunOriginSource(runID string) string {
	cleanID := strings.TrimSpace(runID)
	if cleanID == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return ""
	}
	var src string
	err := s.db.QueryRow(
		`SELECT COALESCE(NULLIF(r.origin_source, ''), COALESCE(i.source, ''))
		 FROM assistant_runs r
		 LEFT JOIN assistant_inbox i ON i.id = r.inbox_event_id
		 WHERE r.id = ?`,
		cleanID,
	).Scan(&src)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(src)
}

// GetRunOriginPayload returns the JSON payload of the inbox event attached to runID, if present.
func (s *Store) GetRunOriginPayload(runID string) (map[string]any, bool) {
	cleanID := strings.TrimSpace(runID)
	if cleanID == "" {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, false
	}
	var raw string
	err := s.db.QueryRow(
		`SELECT i.payload_json FROM assistant_runs r
		 JOIN assistant_inbox i ON i.id = r.inbox_event_id
		 WHERE r.id = ?`,
		cleanID,
	).Scan(&raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil, false
	}
	var payload map[string]any
	if json.Unmarshal([]byte(raw), &payload) != nil || payload == nil {
		return nil, false
	}
	return payload, true
}

// GetLatestPausedLimitRun returns the newest paused_limit run for (channelID, topicID, epoch), if any.
func (s *Store) GetLatestPausedLimitRun(channelID, topicID string, epoch int) (*AssistantRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	r, err := scanAssistantRun(s.db.QueryRow(
		`SELECT `+runSelectCols+` FROM assistant_runs
		 WHERE channel_id = ? AND context_epoch = ? AND topic_id = ? AND status = ?
		 ORDER BY updated_at DESC LIMIT 1`,
		cmp.Or(strings.TrimSpace(channelID), "general"), max(epoch, 1), strings.TrimSpace(topicID), RunStatusPausedLimit,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// RecordRoundIntents atomically commits assistant tool_calls, pre-execution tool_intent rows, and updated run state.
func (s *Store) RecordRoundIntents(runID string, round int, assistantPayload string, intents []RunStep, state AssistantRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	usageRaw, notesRaw, widgetsRaw, topicRes, err := marshalRunStateFields(state)
	if err != nil {
		return err
	}
	now := registry.NowISO()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO assistant_run_steps(
			run_id, round, seq, kind, call_id, tool_name, replay_policy, payload_json, idempotency_key, created_at
		) VALUES (?, ?, 0, ?, '', '', '', ?, '', ?)`,
		runID, round, RunStepAssistantCalls, assistantPayload, now,
	); err != nil {
		return err
	}
	for i, intent := range intents {
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO assistant_run_steps(
				run_id, round, seq, kind, call_id, tool_name, replay_policy, payload_json, idempotency_key, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			runID, round, i+1, RunStepToolIntent, intent.CallID, intent.ToolName,
			cmp.Or(intent.ReplayPolicy, ReplayPolicyUnsafe), cmp.Or(intent.PayloadJSON, "{}"), intent.IdempotencyKey, now,
		); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET model = ?, topic_id = ?, round = ?, usage_json = ?, notes_json = ?,
		 reasoning = ?, widgets_json = ?, last_ui_text = ?, topic_resolved = ?, updated_at = ? WHERE id = ?`,
		state.Model, strings.TrimSpace(state.TopicID), round, usageRaw, notesRaw,
		state.Reasoning, widgetsRaw, state.LastUIText, topicRes, now, runID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordRunStep upserts a single durable step checkpoint (e.g., tool_result or code_call_result).
func (s *Store) RecordRunStep(step RunStep) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	now := cmp.Or(step.CreatedAt, registry.NowISO())
	_, err := s.db.Exec(
		`INSERT INTO assistant_run_steps(
			run_id, round, seq, kind, call_id, tool_name, replay_policy, payload_json, idempotency_key, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(run_id, round, kind, call_id) DO UPDATE SET
			tool_name = excluded.tool_name,
			replay_policy = excluded.replay_policy,
			payload_json = excluded.payload_json,
			idempotency_key = excluded.idempotency_key,
			created_at = excluded.created_at`,
		step.RunID, step.Round, step.Seq, step.Kind, step.CallID, step.ToolName,
		cmp.Or(step.ReplayPolicy, ReplayPolicyUnsafe), cmp.Or(step.PayloadJSON, "{}"), step.IdempotencyKey, now,
	)
	return err
}

func updateRunStateExec(exec sqlExecer, run AssistantRun, now string) error {
	usageRaw, notesRaw, widgetsRaw, topicRes, err := marshalRunStateFields(run)
	if err != nil {
		return err
	}
	_, err = exec.Exec(
		`UPDATE assistant_runs SET status = ?, model = ?, topic_id = ?, round = ?, paused_limit_round = ?, usage_json = ?, notes_json = ?,
		 reasoning = ?, widgets_json = ?, last_ui_text = ?, topic_resolved = ?, visibility = ?, lane = ?, approval_policy = ?,
		 result_summary = ?, result_json = ?, escalated_topic_id = ?, updated_at = ? WHERE id = ?`,
		cmp.Or(run.Status, RunStatusRunning), run.Model, strings.TrimSpace(run.TopicID), run.Round, run.PausedLimitRound,
		usageRaw, notesRaw, run.Reasoning, widgetsRaw, run.LastUIText, topicRes,
		cmp.Or(run.Visibility, WorkerVisibilityChat), run.Lane, run.ApprovalPolicy,
		run.ResultSummary, cmp.Or(strings.TrimSpace(run.ResultJSON), "{}"), run.EscalatedTopicID, now, run.ID,
	)
	return err
}

// UpdateRunState persists updated run status and accumulated metadata for an active/paused run.
func (s *Store) UpdateRunState(run AssistantRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	return updateRunStateExec(s.db, run, registry.NowISO())
}

// CompleteRunWithMessage atomically appends the final assistant message and transitions run state in one SQLite transaction.
func (s *Store) CompleteRunWithMessage(run *AssistantRun, targetStatus string, m Message) (Message, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return Message{}, false, errors.New("assistant store is closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Message{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if run != nil && strings.TrimSpace(run.ID) != "" {
		var curStatus string
		if err := tx.QueryRow(`SELECT status FROM assistant_runs WHERE id = ?`, run.ID).Scan(&curStatus); err == nil {
			if curStatus == RunStatusCompleted && targetStatus == RunStatusCompleted {
				return Message{}, true, nil
			}
		}
	}
	saved, err := appendMessageExec(tx, m)
	if err != nil {
		return Message{}, false, err
	}
	if run != nil && strings.TrimSpace(run.ID) != "" {
		run.Status = targetStatus
		if targetStatus == RunStatusPausedLimit {
			run.PausedLimitRound = run.Round
		}
		if err := updateRunStateExec(tx, *run, registry.NowISO()); err != nil {
			return Message{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Message{}, false, err
	}
	return saved, false, nil
}

// PauseRunWithApproval atomically transitions run state to waiting_approval, appends the pause prompt, and records the approval card.
func (s *Store) PauseRunWithApproval(run *AssistantRun, msg Message, apr Approval) (Message, Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return Message{}, Approval{}, errors.New("assistant store is closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Message{}, Approval{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if run != nil && strings.TrimSpace(run.ID) != "" {
		run.Status = RunStatusWaitingApproval
		if err := updateRunStateExec(tx, *run, registry.NowISO()); err != nil {
			return Message{}, Approval{}, err
		}
	}
	savedMsg, err := appendMessageExec(tx, msg)
	if err != nil {
		return Message{}, Approval{}, err
	}
	apr.MessageID = savedMsg.ID
	savedApr, err := createApprovalExec(tx, apr)
	if err != nil {
		return Message{}, Approval{}, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, Approval{}, err
	}
	return savedMsg, savedApr, nil
}

// GetCodeCallResultsForRound loads cached code_call_result payloads for (runID, round) keyed by call_id.
func (s *Store) GetCodeCallResultsForRound(runID string, round int) (map[string]codeCallResultPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT call_id, payload_json FROM assistant_run_steps WHERE run_id = ? AND round = ? AND kind = ? ORDER BY seq ASC, id ASC`,
		strings.TrimSpace(runID), round, RunStepCodeCallResult,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]codeCallResultPayload)
	for rows.Next() {
		var callID, raw string
		if err := rows.Scan(&callID, &raw); err != nil {
			return nil, err
		}
		var res codeCallResultPayload
		if json.Unmarshal([]byte(raw), &res) == nil {
			out[callID] = res
		}
	}
	return out, rows.Err()
}

// FinishRun marks runID with a terminal status.
func (s *Store) FinishRun(runID, status string) error {
	if strings.TrimSpace(runID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	_, err := s.db.Exec(`UPDATE assistant_runs SET status = ?, updated_at = ? WHERE id = ?`, status, registry.NowISO(), runID)
	return err
}

// FinishRunByInboxEvent marks any non-terminal run linked to inboxEventID with status.
func (s *Store) FinishRunByInboxEvent(inboxEventID int64, status string) error {
	if inboxEventID <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	_, err := s.db.Exec(
		`UPDATE assistant_runs SET status = ?, updated_at = ? WHERE inbox_event_id = ? AND status IN (?, ?, ?)`,
		status, registry.NowISO(), inboxEventID, RunStatusRunning, RunStatusWaitingApproval, RunStatusPausedLimit,
	)
	return err
}

// ListRunSteps returns all checkpoint steps for runID in deterministic replay order.
func (s *Store) ListRunSteps(runID string) ([]RunStep, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT id, run_id, round, seq, kind, call_id, tool_name, replay_policy, payload_json, idempotency_key, created_at
		 FROM assistant_run_steps WHERE run_id = ? ORDER BY round ASC, seq ASC, id ASC`,
		strings.TrimSpace(runID),
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RunStep
	for rows.Next() {
		var st RunStep
		if scanErr := rows.Scan(
			&st.ID, &st.RunID, &st.Round, &st.Seq, &st.Kind, &st.CallID, &st.ToolName,
			&st.ReplayPolicy, &st.PayloadJSON, &st.IdempotencyKey, &st.CreatedAt,
		); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ListPendingApprovalsForRun returns pending HITL approvals attached to runID (and optionally round).
func (s *Store) ListPendingApprovalsForRun(runID string, round int) ([]Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	query := `SELECT ` + approvalSelectCols + ` FROM assistant_approvals WHERE run_id = ? AND status = 'pending'`
	args := []any{strings.TrimSpace(runID)}
	if round > 0 {
		query += ` AND run_round = ?`
		args = append(args, round)
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Approval
	for rows.Next() {
		a, scanErr := scanApproval(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PruneOldRuns deletes step payloads for finished runs older than stepCutoffISO and removes terminal run rows older than runCutoffISO.
func (s *Store) PruneOldRuns(stepCutoffISO, runCutoffISO string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	stepCut := normalizeUTCISO(stepCutoffISO)
	runCut := normalizeUTCISO(runCutoffISO)
	resSteps, err := tx.Exec(
		`DELETE FROM assistant_run_steps WHERE run_id IN (
			SELECT id FROM assistant_runs WHERE status IN (?, ?, ?) AND updated_at < ?
		)`,
		RunStatusCompleted, RunStatusCancelled, RunStatusFailed, stepCut,
	)
	if err != nil {
		return 0, err
	}
	resRuns, err := tx.Exec(
		`DELETE FROM assistant_runs WHERE status IN (?, ?, ?) AND updated_at < ?`,
		RunStatusCompleted, RunStatusCancelled, RunStatusFailed, runCut,
	)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	n1, _ := resSteps.RowsAffected()
	n2, _ := resRuns.RowsAffected()
	return n1 + n2, nil
}
