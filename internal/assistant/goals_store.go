package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	GoalStateArmed         = "armed"
	GoalStateActive        = "active"
	GoalStatePaused        = "paused"
	GoalStateBudgetLimited = "budget_limited"
	GoalStateBlocked       = "blocked"
	GoalStateAchieved      = "achieved"
	GoalStateCancelled     = "cancelled"
)

// Goal tracks a recurring, token/cost-budgeted assistant objective.
type Goal struct {
	ID              string  `json:"id"`
	ChannelID       string  `json:"channel_id"`
	TopicID         string  `json:"topic_id,omitempty"`
	Title           string  `json:"title"`
	Objective       string  `json:"objective"`
	SuccessCriteria string  `json:"success_criteria,omitempty"`
	State           string  `json:"state"`
	CadenceSeconds  int     `json:"cadence_seconds"`
	NextRunAt       string  `json:"next_run_at,omitempty"`
	LastRunAt       string  `json:"last_run_at,omitempty"`
	TokenBudget     int     `json:"token_budget"`
	TokensUsed      int     `json:"tokens_used"`
	TokensMissing   int     `json:"tokens_missing"`
	CostBudgetUSD   float64 `json:"cost_budget_usd"`
	CostUsedUSD     float64 `json:"cost_used_usd"`
	MaxRuns         int     `json:"max_runs"`
	RunCount        int     `json:"run_count"`
	LastReport      string  `json:"last_report,omitempty"`
	LastError       string  `json:"last_error,omitempty"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`
}

func migrateGoalsSchema(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS assistant_goals (
		id               TEXT PRIMARY KEY,
		channel_id       TEXT NOT NULL,
		topic_id         TEXT NOT NULL DEFAULT '',
		title            TEXT NOT NULL,
		objective        TEXT NOT NULL,
		success_criteria TEXT NOT NULL DEFAULT '',
		state            TEXT NOT NULL DEFAULT 'armed',
		cadence_seconds  INTEGER NOT NULL DEFAULT 3600,
		next_run_at      TEXT NOT NULL DEFAULT '',
		last_run_at      TEXT NOT NULL DEFAULT '',
		token_budget     INTEGER NOT NULL DEFAULT 100000,
		tokens_used      INTEGER NOT NULL DEFAULT 0,
		tokens_missing   INTEGER NOT NULL DEFAULT 0,
		cost_budget_usd  REAL NOT NULL DEFAULT 1.0,
		cost_used_usd    REAL NOT NULL DEFAULT 0,
		max_runs         INTEGER NOT NULL DEFAULT 20,
		run_count        INTEGER NOT NULL DEFAULT 0,
		last_report      TEXT NOT NULL DEFAULT '',
		last_error       TEXT NOT NULL DEFAULT '',
		created_at       TEXT NOT NULL,
		updated_at       TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_assistant_goals_due ON assistant_goals(state, next_run_at);`)
	return err
}

const goalSelectCols = `id, channel_id, topic_id, title, objective, success_criteria, state, cadence_seconds, next_run_at, last_run_at, token_budget, tokens_used, tokens_missing, cost_budget_usd, cost_used_usd, max_runs, run_count, last_report, last_error, created_at, updated_at`

func scanGoal(scanner interface{ Scan(...any) error }) (Goal, error) {
	var g Goal
	err := scanner.Scan(
		&g.ID, &g.ChannelID, &g.TopicID, &g.Title, &g.Objective, &g.SuccessCriteria, &g.State,
		&g.CadenceSeconds, &g.NextRunAt, &g.LastRunAt, &g.TokenBudget, &g.TokensUsed, &g.TokensMissing,
		&g.CostBudgetUSD, &g.CostUsedUSD, &g.MaxRuns, &g.RunCount, &g.LastReport, &g.LastError,
		&g.CreatedAt, &g.UpdatedAt,
	)
	return g, err
}

func normalizeGoalState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case GoalStateArmed, GoalStateActive, GoalStatePaused, GoalStateBudgetLimited, GoalStateBlocked, GoalStateAchieved, GoalStateCancelled:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return GoalStateArmed
	}
}

func (g Goal) budgetExceeded() bool {
	if g.TokenBudget > 0 && g.TokensUsed >= g.TokenBudget {
		return true
	}
	if g.CostBudgetUSD > 0 && g.CostUsedUSD >= g.CostBudgetUSD {
		return true
	}
	if g.MaxRuns > 0 && g.RunCount >= g.MaxRuns {
		return true
	}
	return false
}

// CreateGoal validates and inserts a new assistant goal.
func (s *Store) CreateGoal(g Goal) (Goal, error) {
	if strings.TrimSpace(g.Title) == "" || strings.TrimSpace(g.Objective) == "" {
		return Goal{}, newErr("goal title and objective are required", http.StatusBadRequest)
	}
	now := registry.NowISO()
	g.ID = cmp.Or(strings.TrimSpace(g.ID), randomHexID("goal"))
	g.ChannelID = cmp.Or(strings.TrimSpace(g.ChannelID), "general")
	g.Title = strings.TrimSpace(g.Title)
	g.Objective = strings.TrimSpace(g.Objective)
	g.SuccessCriteria = strings.TrimSpace(g.SuccessCriteria)
	g.State = normalizeGoalState(cmp.Or(g.State, GoalStateArmed))
	if g.CadenceSeconds <= 0 {
		g.CadenceSeconds = 3600
	}
	if g.TokenBudget <= 0 {
		g.TokenBudget = 100000
	}
	if g.CostBudgetUSD <= 0 {
		g.CostBudgetUSD = 1.0
	}
	if g.MaxRuns <= 0 {
		g.MaxRuns = 20
	}
	if g.State == GoalStateActive && strings.TrimSpace(g.NextRunAt) == "" {
		g.NextRunAt = now
	}
	g.CreatedAt = now
	g.UpdatedAt = now
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return Goal{}, errStoreClosed()
	}
	if _, err := s.db.Exec(
		`INSERT INTO assistant_goals(`+goalSelectCols+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		g.ID, g.ChannelID, g.TopicID, g.Title, g.Objective, g.SuccessCriteria, g.State,
		g.CadenceSeconds, g.NextRunAt, g.LastRunAt, g.TokenBudget, g.TokensUsed, g.TokensMissing,
		g.CostBudgetUSD, g.CostUsedUSD, g.MaxRuns, g.RunCount, g.LastReport, g.LastError,
		g.CreatedAt, g.UpdatedAt,
	); err != nil {
		return Goal{}, err
	}
	return g, nil
}

// GetGoal retrieves a single goal by ID.
func (s *Store) GetGoal(id string) (*Goal, error) {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return nil, newErr("goal id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errStoreClosed()
	}
	g, err := scanGoal(s.db.QueryRow(`SELECT `+goalSelectCols+` FROM assistant_goals WHERE id = ?`, cleanID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("goal %q not found", cleanID), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// ListGoals returns goals filtered optionally by state.
func (s *Store) ListGoals(state string, limit int) ([]Goal, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	q := `SELECT ` + goalSelectCols + ` FROM assistant_goals`
	var args []any
	if st := strings.TrimSpace(state); st != "" && st != "all" {
		q += ` WHERE state = ?`
		args = append(args, normalizeGoalState(st))
	}
	q += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)
	return queryStoreRows(s, scanGoal, q, args...)
}

// ListDueGoals returns active goals whose next_run_at <= nowISO.
func (s *Store) ListDueGoals(nowISO string, limit int) ([]Goal, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	return queryStoreRows(s, scanGoal,
		`SELECT `+goalSelectCols+` FROM assistant_goals
		 WHERE state = 'active' AND (next_run_at = '' OR next_run_at <= ?)
		 ORDER BY next_run_at ASC LIMIT ?`,
		normalizeUTCISO(nowISO), limit,
	)
}

// UpdateGoal persists all mutable fields of an existing goal.
func (s *Store) UpdateGoal(g Goal) (Goal, error) {
	g.UpdatedAt = registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return Goal{}, errStoreClosed()
	}
	res, err := s.db.Exec(
		`UPDATE assistant_goals SET
		   channel_id = ?, topic_id = ?, title = ?, objective = ?, success_criteria = ?,
		   state = ?, cadence_seconds = ?, next_run_at = ?, last_run_at = ?,
		   token_budget = ?, tokens_used = ?, tokens_missing = ?,
		   cost_budget_usd = ?, cost_used_usd = ?, max_runs = ?, run_count = ?,
		   last_report = ?, last_error = ?, updated_at = ?
		 WHERE id = ?`,
		g.ChannelID, g.TopicID, g.Title, g.Objective, g.SuccessCriteria,
		g.State, g.CadenceSeconds, g.NextRunAt, g.LastRunAt,
		g.TokenBudget, g.TokensUsed, g.TokensMissing,
		g.CostBudgetUSD, g.CostUsedUSD, g.MaxRuns, g.RunCount,
		g.LastReport, g.LastError, g.UpdatedAt, g.ID,
	)
	if err != nil {
		return Goal{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Goal{}, newErr(fmt.Sprintf("goal %q not found", g.ID), http.StatusNotFound)
	}
	return g, nil
}

// DeleteGoal permanently deletes a goal row.
func (s *Store) DeleteGoal(id string) error {
	cleanID := strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errStoreClosed()
	}
	_, err := s.db.Exec(`DELETE FROM assistant_goals WHERE id = ?`, cleanID)
	return err
}

// RecordGoalRunDispatched advances run_count, last_run_at, and next_run_at when dispatching a due goal.
func (s *Store) RecordGoalRunDispatched(id string, now time.Time) (Goal, error) {
	g, err := s.GetGoal(id)
	if err != nil {
		return Goal{}, err
	}
	g.RunCount++
	g.LastRunAt = formatTimerUTC(now.UTC())
	g.NextRunAt = formatTimerUTC(now.UTC().Add(time.Duration(max(g.CadenceSeconds, 60)) * time.Second))
	if g.budgetExceeded() && g.State == GoalStateActive {
		g.State = GoalStateBudgetLimited
	}
	return s.UpdateGoal(*g)
}
