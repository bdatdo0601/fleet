package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
)

func (e *Engine) execGoalCreateTool(args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("goal_create is forbidden during untrusted event turns", http.StatusForbidden)
	}
	title := strings.TrimSpace(strArg(args, "title"))
	objective := strings.TrimSpace(strArg(args, "objective"))
	if title == "" || objective == "" {
		return nil, newErr("title and objective are required", http.StatusBadRequest)
	}
	summary := fmt.Sprintf("Create recurring goal %q (budget: %d tokens, $%.2f)", title, intArg(args, "token_budget", 100000), floatArg(args, "cost_budget_usd", 1.0))
	if err := e.checkToolHITL(tctx, "goal_create", "goal_create", summary, cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	g, err := e.store.CreateGoal(Goal{
		ChannelID:       cmp.Or(strArg(args, "channel_id"), tctx.ChannelID, "general"),
		TopicID:         tctx.TopicID,
		Title:           title,
		Objective:       objective,
		SuccessCriteria: strArg(args, "success_criteria"),
		State:           cmp.Or(strArg(args, "state"), GoalStateActive),
		CadenceSeconds:  intArg(args, "cadence_seconds", 3600),
		TokenBudget:     intArg(args, "token_budget", 100000),
		CostBudgetUSD:   floatArg(args, "cost_budget_usd", 1.0),
		MaxRuns:         intArg(args, "max_runs", 20),
	})
	if err != nil {
		return nil, err
	}
	e.publishEvent(StreamEvent{Type: "goals_updated", ChannelID: g.ChannelID, Data: g})
	return map[string]any{"goal": g}, nil
}

func (e *Engine) execGoalListTool(args map[string]any) (any, error) {
	goals, err := e.store.ListGoals(strArg(args, "state"), intArg(args, "limit", 50))
	if err != nil {
		return nil, err
	}
	return map[string]any{"goals": goals}, nil
}

func (e *Engine) execGoalControlTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("goal_control is forbidden during untrusted event turns", http.StatusForbidden)
	}
	g, err := e.ControlGoal(
		ctx,
		strArg(args, "goal_id"),
		strArg(args, "action"),
		intArg(args, "add_tokens", 0),
		floatArg(args, "add_cost_usd", 0),
		intArg(args, "add_runs", 0),
	)
	if err != nil {
		return nil, err
	}
	return map[string]any{"goal": g}, nil
}

func (e *Engine) execGoalReportTool(args map[string]any, tctx *toolExecContext) (any, error) {
	goalID := cmp.Or(strArg(args, "goal_id"), strArg(tctx.InboxPayload, "goal_id"))
	g, err := e.store.GetGoal(goalID)
	if err != nil {
		return nil, err
	}
	status := strings.ToLower(strings.TrimSpace(cmp.Or(strArg(args, "status"), "progress")))
	g.LastReport = truncateText(strings.TrimSpace(strArg(args, "summary")), 1500)
	switch status {
	case "achieved":
		g.State = GoalStateAchieved
	case "blocked":
		g.State = GoalStateBlocked
		g.LastError = truncateText(strings.TrimSpace(strArg(args, "reason")), 400)
	case "progress":
		// Keep active unless budget already paused it.
	default:
		return nil, newErr("status must be progress, blocked, or achieved", http.StatusBadRequest)
	}
	saved, err := e.store.UpdateGoal(*g)
	if err != nil {
		return nil, err
	}
	e.publishEvent(StreamEvent{Type: "goals_updated", ChannelID: saved.ChannelID, Data: saved})
	return map[string]any{"goal": saved}, nil
}

func floatArg(m map[string]any, key string, def float64) float64 {
	if m == nil {
		return def
	}
	if v, ok := m[key].(float64); ok && v > 0 {
		return v
	}
	return def
}
