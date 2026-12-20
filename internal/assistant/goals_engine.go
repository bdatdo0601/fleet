package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ControlGoal transitions a goal state or increases its budget.
func (e *Engine) ControlGoal(ctx context.Context, id, action string, addTokens int, addCostUSD float64, addRuns int) (Goal, error) {
	if e == nil || e.store == nil {
		return Goal{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	g, err := e.store.GetGoal(id)
	if err != nil {
		return Goal{}, err
	}
	now := e.nowUTC()
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "activate", "resume":
		if g.State == GoalStateAchieved || g.State == GoalStateCancelled {
			return Goal{}, newErr(fmt.Sprintf("cannot %s goal in state %s", action, g.State), http.StatusConflict)
		}
		if g.budgetExceeded() {
			return Goal{}, newErr("goal budget is exhausted; use add_budget first", http.StatusConflict)
		}
		g.State = GoalStateActive
		g.NextRunAt = formatTimerUTC(now)
	case "pause":
		if g.State != GoalStateActive && g.State != GoalStateArmed && g.State != GoalStateBlocked {
			return Goal{}, newErr(fmt.Sprintf("cannot pause goal in state %s", g.State), http.StatusConflict)
		}
		g.State = GoalStatePaused
	case "add_budget":
		if addTokens <= 0 && addCostUSD <= 0 && addRuns <= 0 {
			addTokens = 50000
			addCostUSD = 0.50
			addRuns = 10
		}
		g.TokenBudget += max(addTokens, 0)
		g.CostBudgetUSD += max(addCostUSD, 0)
		g.MaxRuns += max(addRuns, 0)
		if g.State == GoalStateBudgetLimited {
			g.State = GoalStateActive
			g.NextRunAt = formatTimerUTC(now)
		}
	case "cancel":
		g.State = GoalStateCancelled
	default:
		return Goal{}, newErr("invalid goal action (use activate, pause, resume, add_budget, or cancel)", http.StatusBadRequest)
	}
	updated, err := e.store.UpdateGoal(*g)
	if err == nil {
		e.publishEvent(StreamEvent{Type: "goals_updated", ChannelID: updated.ChannelID, Data: updated})
	}
	_ = ctx
	return updated, err
}

func (e *Engine) dispatchDueGoals(ctx context.Context, now time.Time) int {
	if e == nil || e.store == nil || ctx.Err() != nil {
		return 0
	}
	due, err := e.store.ListDueGoals(formatTimerUTC(now.UTC()), 10)
	if err != nil || len(due) == 0 {
		return 0
	}
	dispatched := 0
	for _, g := range due {
		if ctx.Err() != nil {
			break
		}
		if g.budgetExceeded() {
			e.parkGoalBudgetLimited(ctx, g, "budget exhausted before scheduled run")
			continue
		}
		updated, uErr := e.store.RecordGoalRunDispatched(g.ID, now)
		if uErr != nil {
			continue
		}
		if updated.State == GoalStateBudgetLimited {
			e.parkGoalBudgetLimited(ctx, updated, "max runs reached before scheduled run")
			continue
		}
		prompt := fmt.Sprintf("Recurring goal check (%s): %s\nObjective: %s\nSuccess criteria: %s\nProgress: run %d/%d, tokens %d/%d, cost $%.4f/$%.4f.\nYou MUST call `goal_report` with goal_id=%q and status=progress|blocked|achieved.",
			g.ID, g.Title, g.Objective, cmp.Or(g.SuccessCriteria, "(none)"),
			updated.RunCount, updated.MaxRuns, updated.TokensUsed, updated.TokenBudget, updated.CostUsedUSD, updated.CostBudgetUSD, g.ID)
		payload := map[string]any{
			"lane":          WorkerLaneBackground,
			"required_tool": "goal_report",
			"goal_id":       g.ID,
			"prompt":        prompt,
			"topic_title":   "Goal: " + truncateText(g.Title, 60),
		}
		dedupe := fmt.Sprintf("goal:%s:%d", g.ID, updated.RunCount)
		if _, ins, qErr := e.store.EnqueueInboxTopic(g.ChannelID, g.TopicID, "goal", dedupe, payload, ""); qErr == nil && ins {
			dispatched++
		}
	}
	if dispatched > 0 {
		e.notify()
	}
	return dispatched
}

func (e *Engine) accountGoalRoundUsage(ctx context.Context, ch Channel, topicID, goalID string, usage StreamUsage) (budgetHit bool, updated *Goal) {
	if e == nil || e.store == nil || strings.TrimSpace(goalID) == "" {
		return false, nil
	}
	g, err := e.store.GetGoal(goalID)
	if err != nil || g == nil {
		return false, nil
	}
	toks := usage.PromptTokens + usage.CompletionTokens
	if toks > 0 {
		g.TokensUsed += toks
	} else {
		g.TokensMissing++
	}
	g.CostUsedUSD += usage.CostUSD
	hit := g.budgetExceeded()
	if hit && g.State != GoalStateAchieved && g.State != GoalStateCancelled {
		g.State = GoalStateBudgetLimited
		g.LastError = "budget exceeded during run"
	}
	saved, sErr := e.store.UpdateGoal(*g)
	if sErr != nil {
		return hit, g
	}
	if hit {
		e.postGoalBudgetCard(ctx, ch, topicID, saved)
	}
	return hit, &saved
}

func (e *Engine) parkGoalBudgetLimited(ctx context.Context, g Goal, reason string) {
	g.State = GoalStateBudgetLimited
	g.LastError = reason
	saved, err := e.store.UpdateGoal(g)
	if err != nil {
		return
	}
	ch, cErr := e.store.GetChannel(saved.ChannelID)
	if cErr != nil || ch == nil {
		ch = &Channel{ID: saved.ChannelID, ContextEpoch: 1}
	}
	e.postGoalBudgetCard(ctx, *ch, saved.TopicID, saved)
	e.publishEvent(StreamEvent{Type: "goals_updated", ChannelID: saved.ChannelID, Data: saved})
}

func (e *Engine) postGoalBudgetCard(ctx context.Context, ch Channel, topicID string, g Goal) {
	if e == nil || e.store == nil {
		return
	}
	content := fmt.Sprintf("Goal **%s** (`%s`) paused in `budget_limited` (%d/%d tokens, $%.4f/$%.4f, runs %d/%d).",
		g.Title, g.ID, g.TokensUsed, g.TokenBudget, g.CostUsedUSD, g.CostBudgetUSD, g.RunCount, g.MaxRuns)
	widgets := []WidgetPayload{{
		Kind:  "choices",
		Title: "Goal Budget Reached",
		Data: map[string]any{
			"goal_id": g.ID,
			"options": []map[string]any{
				{"label": "Add Budget", "prompt": fmt.Sprintf("Add budget to goal %s (+50000 tokens, +$0.50, +10 runs)", g.ID), "action": "goal_add_budget"},
				{"label": "Cancel", "prompt": fmt.Sprintf("Cancel goal %s", g.ID), "action": "goal_cancel"},
			},
		},
	}}
	msg, err := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: max(ch.ContextEpoch, 1),
		TopicID:      topicID,
		Role:         "assistant",
		Content:      content,
		Widgets:      widgets,
		Source:       "goal_budget",
		Observed:     true,
	})
	if err == nil {
		e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, TopicID: topicID, Data: msg})
		_ = e.mirrorTurnToDiscord(ctx, e.Config(), ch, turnOptions{TopicID: topicID}, msg.ID, msg.Content, widgets)
	}
	e.publishEvent(StreamEvent{Type: "goals_updated", ChannelID: ch.ID, Data: g})
}
