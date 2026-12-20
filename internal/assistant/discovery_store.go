package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// DiscoveryPlan configures a bounded proactive background discovery sweep.
type DiscoveryPlan struct {
	ID              string   `json:"id"`
	ChannelID       string   `json:"channel_id"`
	Title           string   `json:"title"`
	QueryPrompt     string   `json:"query_prompt"`
	ScheduleSeconds int      `json:"schedule_seconds"`
	AllowedTools    []string `json:"allowed_tools"`
	Mode            string   `json:"mode"`
	Enabled         bool     `json:"enabled"`
	NextRunAt       string   `json:"next_run_at,omitempty"`
	LastRunAt       string   `json:"last_run_at,omitempty"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
}

// DiscoveryRun records one execution of a DiscoveryPlan and its verdict/feedback.
type DiscoveryRun struct {
	ID         string   `json:"id"`
	PlanID     string   `json:"plan_id"`
	RunID      string   `json:"run_id,omitempty"`
	Status     string   `json:"status"`
	Verdict    string   `json:"verdict,omitempty"`
	Summary    string   `json:"summary,omitempty"`
	Findings   []string `json:"findings,omitempty"`
	Feedback   string   `json:"feedback,omitempty"`
	BriefingID string   `json:"briefing_id,omitempty"`
	StartedAt  string   `json:"started_at"`
	FinishedAt string   `json:"finished_at,omitempty"`
}

func migrateDiscoverySchema(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS assistant_discovery_plans (
		id                 TEXT PRIMARY KEY,
		channel_id         TEXT NOT NULL,
		title              TEXT NOT NULL,
		query_prompt       TEXT NOT NULL,
		schedule_seconds   INTEGER NOT NULL DEFAULT 21600,
		allowed_tools_json TEXT NOT NULL DEFAULT '[]',
		mode               TEXT NOT NULL DEFAULT 'read_only',
		enabled            INTEGER NOT NULL DEFAULT 1,
		next_run_at        TEXT NOT NULL DEFAULT '',
		last_run_at        TEXT NOT NULL DEFAULT '',
		created_at         TEXT NOT NULL,
		updated_at         TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS assistant_discovery_runs (
		id            TEXT PRIMARY KEY,
		plan_id       TEXT NOT NULL,
		run_id        TEXT NOT NULL DEFAULT '',
		status        TEXT NOT NULL,
		verdict       TEXT NOT NULL DEFAULT '',
		summary       TEXT NOT NULL DEFAULT '',
		findings_json TEXT NOT NULL DEFAULT '[]',
		feedback      TEXT NOT NULL DEFAULT '',
		briefing_id   TEXT NOT NULL DEFAULT '',
		started_at    TEXT NOT NULL,
		finished_at   TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX IF NOT EXISTS idx_discovery_plans_due ON assistant_discovery_plans(enabled, next_run_at);
	CREATE INDEX IF NOT EXISTS idx_discovery_runs_status ON assistant_discovery_runs(status, started_at DESC);`)
	return err
}

const (
	discoveryPlanCols = `id, channel_id, title, query_prompt, schedule_seconds, allowed_tools_json, mode, enabled, next_run_at, last_run_at, created_at, updated_at`
	discoveryRunCols  = `id, plan_id, run_id, status, verdict, summary, findings_json, feedback, briefing_id, started_at, finished_at`
)

func scanDiscoveryPlan(scanner interface{ Scan(...any) error }) (DiscoveryPlan, error) {
	var p DiscoveryPlan
	var toolsRaw string
	var enabled int
	if err := scanner.Scan(&p.ID, &p.ChannelID, &p.Title, &p.QueryPrompt, &p.ScheduleSeconds, &toolsRaw, &p.Mode, &enabled, &p.NextRunAt, &p.LastRunAt, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return DiscoveryPlan{}, err
	}
	p.Enabled = enabled != 0
	if strings.TrimSpace(toolsRaw) != "" {
		_ = json.Unmarshal([]byte(toolsRaw), &p.AllowedTools)
	}
	return p, nil
}

func scanDiscoveryRun(scanner interface{ Scan(...any) error }) (DiscoveryRun, error) {
	var r DiscoveryRun
	var findingsRaw string
	if err := scanner.Scan(&r.ID, &r.PlanID, &r.RunID, &r.Status, &r.Verdict, &r.Summary, &findingsRaw, &r.Feedback, &r.BriefingID, &r.StartedAt, &r.FinishedAt); err != nil {
		return DiscoveryRun{}, err
	}
	if strings.TrimSpace(findingsRaw) != "" {
		_ = json.Unmarshal([]byte(findingsRaw), &r.Findings)
	}
	return r, nil
}

// CreateDiscoveryPlan inserts a proactive discovery plan (defaults to read_only mode).
func (s *Store) CreateDiscoveryPlan(p DiscoveryPlan) (DiscoveryPlan, error) {
	if strings.TrimSpace(p.Title) == "" || strings.TrimSpace(p.QueryPrompt) == "" {
		return DiscoveryPlan{}, newErr("discovery title and query_prompt are required", http.StatusBadRequest)
	}
	now := registry.NowISO()
	p.ID = cmp.Or(strings.TrimSpace(p.ID), randomHexID("disc"))
	p.ChannelID = cmp.Or(strings.TrimSpace(p.ChannelID), "general")
	p.Title = strings.TrimSpace(p.Title)
	p.QueryPrompt = strings.TrimSpace(p.QueryPrompt)
	if p.ScheduleSeconds <= 0 {
		p.ScheduleSeconds = 21600
	}
	p.Mode = cmp.Or(strings.ToLower(strings.TrimSpace(p.Mode)), "read_only")
	p.AllowedTools = normalizeStringSlice(p.AllowedTools)
	if p.NextRunAt == "" {
		p.NextRunAt = now
	}
	p.CreatedAt = now
	p.UpdatedAt = now
	toolsJSON := marshalStringSliceJSON(p.AllowedTools)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return DiscoveryPlan{}, errStoreClosed()
	}
	if _, err := s.db.Exec(
		`INSERT INTO assistant_discovery_plans(`+discoveryPlanCols+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.ChannelID, p.Title, p.QueryPrompt, p.ScheduleSeconds, toolsJSON, p.Mode, boolToInt(p.Enabled), p.NextRunAt, p.LastRunAt, p.CreatedAt, p.UpdatedAt,
	); err != nil {
		return DiscoveryPlan{}, err
	}
	return p, nil
}

func getDiscoveryRowByID[T any](s *Store, table, cols, label, id string, scan func(interface{ Scan(...any) error }) (T, error)) (*T, error) {
	cleanID := strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errStoreClosed()
	}
	item, err := scan(s.db.QueryRow(`SELECT `+cols+` FROM `+table+` WHERE id = ?`, cleanID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("%s %q not found", label, cleanID), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// GetDiscoveryPlan retrieves one discovery plan.
func (s *Store) GetDiscoveryPlan(id string) (*DiscoveryPlan, error) {
	return getDiscoveryRowByID(s, "assistant_discovery_plans", discoveryPlanCols, "discovery plan", id, scanDiscoveryPlan)
}

// ListDiscoveryPlans returns all configured discovery plans.
func (s *Store) ListDiscoveryPlans() ([]DiscoveryPlan, error) {
	return queryStoreRows(s, scanDiscoveryPlan, `SELECT `+discoveryPlanCols+` FROM assistant_discovery_plans ORDER BY updated_at DESC`)
}

// ListDueDiscoveryPlans returns enabled plans with next_run_at <= nowISO.
func (s *Store) ListDueDiscoveryPlans(nowISO string, limit int) ([]DiscoveryPlan, error) {
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	return queryStoreRows(s, scanDiscoveryPlan,
		`SELECT `+discoveryPlanCols+` FROM assistant_discovery_plans
		 WHERE enabled = 1 AND (next_run_at = '' OR next_run_at <= ?)
		 ORDER BY next_run_at ASC LIMIT ?`,
		normalizeUTCISO(nowISO), limit,
	)
}

// UpdateDiscoveryPlan updates an existing discovery plan.
func (s *Store) UpdateDiscoveryPlan(p DiscoveryPlan) (DiscoveryPlan, error) {
	p.AllowedTools = normalizeStringSlice(p.AllowedTools)
	p.UpdatedAt = registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return DiscoveryPlan{}, errStoreClosed()
	}
	if _, err := s.db.Exec(
		`UPDATE assistant_discovery_plans SET
		   channel_id = ?, title = ?, query_prompt = ?, schedule_seconds = ?,
		   allowed_tools_json = ?, mode = ?, enabled = ?, next_run_at = ?, last_run_at = ?, updated_at = ?
		 WHERE id = ?`,
		p.ChannelID, p.Title, p.QueryPrompt, p.ScheduleSeconds,
		marshalStringSliceJSON(p.AllowedTools), p.Mode, boolToInt(p.Enabled), p.NextRunAt, p.LastRunAt, p.UpdatedAt, p.ID,
	); err != nil {
		return DiscoveryPlan{}, err
	}
	return p, nil
}

// DeleteDiscoveryPlan deletes a discovery plan and its run history.
func (s *Store) DeleteDiscoveryPlan(id string) error {
	cleanID := strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, _ = s.db.Exec(`DELETE FROM assistant_discovery_runs WHERE plan_id = ?`, cleanID)
	_, err := s.db.Exec(`DELETE FROM assistant_discovery_plans WHERE id = ?`, cleanID)
	return err
}

// CreateDiscoveryRun records the start of a discovery run.
func (s *Store) CreateDiscoveryRun(r DiscoveryRun) (DiscoveryRun, error) {
	r.ID = cmp.Or(strings.TrimSpace(r.ID), randomHexID("drun"))
	r.Status = cmp.Or(strings.TrimSpace(r.Status), "running")
	r.StartedAt = cmp.Or(strings.TrimSpace(r.StartedAt), registry.NowISO())
	findingsJSON := marshalStringSliceJSON(r.Findings)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return DiscoveryRun{}, errStoreClosed()
	}
	if _, err := s.db.Exec(
		`INSERT INTO assistant_discovery_runs(`+discoveryRunCols+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.PlanID, r.RunID, r.Status, r.Verdict, r.Summary, findingsJSON, r.Feedback, r.BriefingID, r.StartedAt, r.FinishedAt,
	); err != nil {
		return DiscoveryRun{}, err
	}
	return r, nil
}

// UpdateDiscoveryRun saves outcome fields for a discovery run.
func (s *Store) UpdateDiscoveryRun(r DiscoveryRun) (DiscoveryRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return DiscoveryRun{}, errStoreClosed()
	}
	_, err := s.db.Exec(
		`UPDATE assistant_discovery_runs SET
		   run_id = ?, status = ?, verdict = ?, summary = ?, findings_json = ?, feedback = ?, briefing_id = ?, finished_at = ?
		 WHERE id = ?`,
		r.RunID, r.Status, r.Verdict, r.Summary, marshalStringSliceJSON(r.Findings), r.Feedback, r.BriefingID, r.FinishedAt, r.ID,
	)
	return r, err
}

// GetDiscoveryRun fetches one discovery run row.
func (s *Store) GetDiscoveryRun(id string) (*DiscoveryRun, error) {
	return getDiscoveryRowByID(s, "assistant_discovery_runs", discoveryRunCols, "discovery run", id, scanDiscoveryRun)
}

// ListDiscoveryRuns lists recent discovery runs, optionally scoped to one plan.
func (s *Store) ListDiscoveryRuns(planID string, limit int) ([]DiscoveryRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + discoveryRunCols + ` FROM assistant_discovery_runs`
	var args []any
	if pid := strings.TrimSpace(planID); pid != "" {
		q += ` WHERE plan_id = ?`
		args = append(args, pid)
	}
	q += ` ORDER BY started_at DESC LIMIT ?`
	args = append(args, limit)
	return queryStoreRows(s, scanDiscoveryRun, q, args...)
}

// HasActiveOrUnconfirmedDiscoveryRun enforces the global single-slot lock until both run completion
// and linked step cleanup confirmation finish.
func (s *Store) HasActiveOrUnconfirmedDiscoveryRun() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false
	}
	var cnt int
	_ = s.db.QueryRow(
		`SELECT COUNT(*) FROM assistant_discovery_runs dr
		 WHERE dr.status = 'running'
		    OR (dr.run_id != '' AND EXISTS (
		      SELECT 1 FROM assistant_run_steps st
		      WHERE st.run_id = dr.run_id AND st.cleanup_status != 'confirmed'
		    ))`,
	).Scan(&cnt)
	return cnt > 0
}
