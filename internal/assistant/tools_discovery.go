package assistant

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

func hasNonReadOnlyDiscoveryTools(tools []string) []string {
	var widened []string
	for _, raw := range tools {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if toolReplayPolicy(name, "{}") != ReplayPolicySafe {
			widened = append(widened, name)
		}
	}
	return widened
}

func (e *Engine) execDiscoveryProposeTool(args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("discovery_propose is forbidden during untrusted event turns", http.StatusForbidden)
	}
	title := strings.TrimSpace(strArg(args, "title"))
	queryPrompt := strings.TrimSpace(strArg(args, "query_prompt"))
	if title == "" || queryPrompt == "" {
		return nil, newErr("title and query_prompt are required", http.StatusBadRequest)
	}
	allowed := normalizeStringSlice(strSliceArg(args, "allowed_tools"))
	mode := cmp.Or(strings.ToLower(strings.TrimSpace(strArg(args, "mode"))), "read_only")
	summary := fmt.Sprintf("Create proactive discovery plan %q (mode=%s", title, mode)
	if len(allowed) > 0 {
		summary += ", tools=[" + strings.Join(allowed, ", ") + "]"
	}
	summary += ")"
	if err := e.checkToolHITL(tctx, "discovery_propose", "discovery_propose", summary, cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	plan, err := e.store.CreateDiscoveryPlan(DiscoveryPlan{
		ChannelID:       cmp.Or(strArg(args, "channel_id"), tctx.ChannelID, "general"),
		Title:           title,
		QueryPrompt:     queryPrompt,
		ScheduleSeconds: intArg(args, "schedule_seconds", 21600),
		AllowedTools:    allowed,
		Mode:            mode,
		Enabled:         true,
	})
	if err != nil {
		return nil, err
	}
	e.publishEvent(StreamEvent{Type: "discovery_updated", ChannelID: plan.ChannelID, Data: plan})
	return map[string]any{"plan": plan}, nil
}

func (e *Engine) execDiscoveryListTool(args map[string]any) (any, error) {
	plans, err := e.store.ListDiscoveryPlans()
	if err != nil {
		return nil, err
	}
	runs, _ := e.store.ListDiscoveryRuns(strArg(args, "plan_id"), intArg(args, "limit", 25))
	return map[string]any{"plans": plans, "runs": runs}, nil
}

func (e *Engine) execDiscoveryControlTool(args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("discovery_control is forbidden during untrusted event turns", http.StatusForbidden)
	}
	planID := strArg(args, "plan_id")
	plan, err := e.store.GetDiscoveryPlan(planID)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
	switch action {
	case "enable":
		plan.Enabled = true
	case "disable":
		plan.Enabled = false
	case "run_now":
		drun, rErr := e.enqueueDiscoveryPlanRun(*plan, e.nowUTC())
		if rErr != nil {
			return nil, rErr
		}
		e.notify()
		return map[string]any{"run": drun}, nil
	case "update_tools":
		nextTools := normalizeStringSlice(strSliceArg(args, "allowed_tools"))
		var newlyAdded []string
		for _, t := range nextTools {
			if !slices.Contains(plan.AllowedTools, t) {
				newlyAdded = append(newlyAdded, t)
			}
		}
		widened := hasNonReadOnlyDiscoveryTools(newlyAdded)
		if len(widened) > 0 {
			summary := fmt.Sprintf("Widen discovery plan %q tools to grant: %s", plan.Title, strings.Join(widened, ", "))
			if err := e.checkToolHITL(tctx, "discovery_widen_tools", "discovery_control", summary, cmp.Or(rawArgs, "{}")); err != nil {
				return nil, err
			}
		}
		plan.AllowedTools = nextTools
	default:
		return nil, newErr("action must be enable, disable, run_now, or update_tools", http.StatusBadRequest)
	}
	saved, err := e.store.UpdateDiscoveryPlan(*plan)
	if err != nil {
		return nil, err
	}
	e.publishEvent(StreamEvent{Type: "discovery_updated", ChannelID: saved.ChannelID, Data: saved})
	return map[string]any{"plan": saved}, nil
}

func (e *Engine) execDiscoveryCompleteTool(args map[string]any, tctx *toolExecContext) (any, error) {
	runID := cmp.Or(strArg(args, "discovery_run_id"), strArg(tctx.InboxPayload, "discovery_run_id"))
	drun, err := e.CompleteDiscoveryRun(runID, strArg(args, "verdict"), strArg(args, "summary"), strSliceArg(args, "findings"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"run": drun}, nil
}
