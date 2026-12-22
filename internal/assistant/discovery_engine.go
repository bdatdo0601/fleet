package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func (e *Engine) dispatchDueDiscoveryPlans(ctx context.Context, now time.Time) int {
	if e == nil || e.store == nil || ctx.Err() != nil {
		return 0
	}
	if e.store.HasActiveOrUnconfirmedDiscoveryRun() {
		return 0
	}
	due, err := e.store.ListDueDiscoveryPlans(formatTimerUTC(now.UTC()), 5)
	if err != nil || len(due) == 0 {
		return 0
	}
	// Strictly single-slot: dispatch at most one plan per cycle.
	plan := due[0]
	run, err := e.enqueueDiscoveryPlanRun(plan, now)
	if err != nil || run == nil {
		return 0
	}
	e.notify()
	return 1
}

func (e *Engine) enqueueDiscoveryPlanRun(plan DiscoveryPlan, now time.Time) (*DiscoveryRun, error) {
	if e.store.HasActiveOrUnconfirmedDiscoveryRun() {
		return nil, newErr("another discovery run is still active or awaiting cleanup confirmation", http.StatusConflict)
	}
	drun, err := e.store.CreateDiscoveryRun(DiscoveryRun{
		PlanID:    plan.ID,
		Status:    "running",
		StartedAt: formatTimerUTC(now.UTC()),
	})
	if err != nil {
		return nil, err
	}
	plan.LastRunAt = formatTimerUTC(now.UTC())
	plan.NextRunAt = formatTimerUTC(now.UTC().Add(time.Duration(max(plan.ScheduleSeconds, 300)) * time.Second))
	_, _ = e.store.UpdateDiscoveryPlan(plan)

	prompt := fmt.Sprintf("Proactive Discovery sweep (%s): %s\nQuery: %s\nMode: %s\nAllowed tools: %s\nYou MUST finish by calling `discovery_complete` with discovery_run_id=%q and verdict=\"quiet\" or \"handoff\".",
		plan.ID, plan.Title, plan.QueryPrompt, plan.Mode, strings.Join(plan.AllowedTools, ", "), drun.ID)
	payload := map[string]any{
		"lane":              WorkerLaneBackground,
		"required_tool":     "discovery_complete",
		"discovery_plan_id": plan.ID,
		"discovery_run_id":  drun.ID,
		"allowed_tools":     plan.AllowedTools,
		"approval_policy":   cmp.Or(plan.Mode, "read_only"),
		"prompt":            prompt,
		"topic_title":       "Discovery: " + truncateText(plan.Title, 55),
	}
	if _, _, qErr := e.store.EnqueueInboxTopic(plan.ChannelID, "", "discovery", "disc:"+drun.ID, payload, ""); qErr != nil {
		drun.Status = "failed"
		drun.Summary = qErr.Error()
		drun.FinishedAt = formatTimerUTC(now.UTC())
		_, _ = e.store.UpdateDiscoveryRun(drun)
		return nil, qErr
	}
	e.publishEvent(StreamEvent{Type: "discovery_updated", ChannelID: plan.ChannelID, Data: drun})
	return &drun, nil
}

// CompleteDiscoveryRun finalizes a discovery run and routes "handoff" verdicts to the Briefing board.
func (e *Engine) CompleteDiscoveryRun(runID, verdict, summary string, findings []string) (DiscoveryRun, error) {
	drun, err := e.store.GetDiscoveryRun(runID)
	if err != nil {
		return DiscoveryRun{}, err
	}
	plan, _ := e.store.GetDiscoveryPlan(drun.PlanID)
	v := strings.ToLower(strings.TrimSpace(verdict))
	if v != "quiet" && v != "handoff" {
		return DiscoveryRun{}, newErr("verdict must be quiet or handoff", http.StatusBadRequest)
	}
	drun.Status = "completed"
	drun.Verdict = v
	drun.Summary = truncateText(strings.TrimSpace(summary), 2000)
	drun.Findings = findings
	drun.FinishedAt = formatTimerUTC(e.nowUTC())
	if v == "handoff" && plan != nil {
		nowISO := drun.FinishedAt
		item, bErr := e.store.CreateBriefingItem(BriefingItem{
			ID:        randomHexID("br"),
			Category:  "discovery",
			ChannelID: cmp.Or(plan.ChannelID, "general"),
			Subject:   "discovery:" + plan.ID,
			TraceKey:  "discovery:" + plan.ID + ":" + drun.ID,
			Headline:  truncateText("Discovery: "+plan.Title, 140),
			Summary:   truncateText(drun.Summary, 400),
			Severity:  "info",
			State:     BriefingStateActive,
			Urgency:   "fyi",
			Trusted:   false,
			CreatedAt: nowISO,
			UpdatedAt: nowISO,
		}, "", "discovery")
		if bErr == nil {
			drun.BriefingID = item.ID
			e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "discovery_handoff", "id": item.ID, "item": item}})
		}
	}
	saved, err := e.store.UpdateDiscoveryRun(*drun)
	if err == nil {
		chID := "general"
		if plan != nil {
			chID = plan.ChannelID
		}
		e.publishEvent(StreamEvent{Type: "discovery_updated", ChannelID: chID, Data: saved})
	}
	return saved, err
}

// RecordDiscoveryFeedback stores human feedback ("useful" or "noise") on a completed discovery run.
func (e *Engine) RecordDiscoveryFeedback(runID, feedback string) (DiscoveryRun, error) {
	fb := strings.ToLower(strings.TrimSpace(feedback))
	if fb != "useful" && fb != "noise" {
		return DiscoveryRun{}, newErr("feedback must be useful or noise", http.StatusBadRequest)
	}
	drun, err := e.store.GetDiscoveryRun(runID)
	if err != nil {
		return DiscoveryRun{}, err
	}
	drun.Feedback = fb
	return e.store.UpdateDiscoveryRun(*drun)
}
