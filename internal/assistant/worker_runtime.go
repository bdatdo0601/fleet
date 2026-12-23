package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func isReadOnlyWorkerTurn(policy, visibility string, untrusted bool) bool {
	if policy == ApprovalPolicyReadOnly {
		return true
	}
	return policy == ApprovalPolicyAuto && visibility == WorkerVisibilitySilent && untrusted
}

func isReadOnlyMCPToolName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if !strings.HasPrefix(low, "mcp__") {
		return false
	}
	for _, ro := range []string{"__read_", "__list_", "__get_", "__search_", "__resolve_", "__inspect_", "__status", "__history", "__info"} {
		if strings.Contains(low, ro) {
			return true
		}
	}
	return false
}

func isReadOnlyWorkerTool(name, requiredTool string) bool {
	clean := strings.TrimSpace(name)
	if requiredTool != "" && strings.EqualFold(clean, strings.TrimSpace(requiredTool)) {
		return true
	}
	switch strings.ToLower(clean) {
	case "tools_search", "tools_info", "code_exec", "sandbox_exec",
		"ask_form", "render_table", "render_dashboard", "render_ui", "render_a2ui", "render_card":
		return false
	}
	if def, ok := builtInToolIndex[clean]; ok {
		return def.ReplayPolicy == ReplayPolicySafe
	}
	return isReadOnlyMCPToolName(clean)
}

func (e *Engine) isAllowedReadOnlyTool(ctx context.Context, name, requiredTool string) bool {
	clean := strings.TrimSpace(name)
	if requiredTool != "" && strings.EqualFold(clean, strings.TrimSpace(requiredTool)) {
		return true
	}
	if strings.HasPrefix(strings.ToLower(clean), "mcp__") {
		if e != nil && e.mcp != nil {
			if ext, ok := e.mcp.FindTool(ctx, clean); ok {
				return !ext.Destructive && !ext.RequireApproval && (ext.ReadOnly || isReadOnlyMCPToolName(clean))
			}
		}
		return isReadOnlyMCPToolName(clean)
	}
	return isReadOnlyWorkerTool(clean, requiredTool)
}

func (e *Engine) filterReadOnlyToolSpecs(ctx context.Context, specs []ToolSpec, requiredTool string) []ToolSpec {
	out := make([]ToolSpec, 0, len(specs))
	for _, sp := range specs {
		if e.isAllowedReadOnlyTool(ctx, sp.Function.Name, requiredTool) {
			out = append(out, sp)
		}
	}
	return out
}

func (e *Engine) handleRoundNoToolCalls(
	ctx context.Context,
	ts *turnExecState,
	roundNum, offset int,
	content string,
) (cont bool, err error) {
	if offset+1 < ts.toolLimit && e.drainTopicSteerMessages(ctx, ts, roundNum, content) {
		return true, nil
	}
	if missing := missingRequiredDigestIDs(ts); len(missing) > 0 {
		if offset+1 < ts.toolLimit && !ts.repairNudged {
			ts.repairNudged = true
			nudge := fmt.Sprintf("You stopped without calling %s for these remaining item ID(s): %s. Call %s now with an explicit outcome (keep, update, resolved, defer, or needs_input) for every listed digest_id.",
				ts.opts.RequiredTool, strings.Join(missing, ", "), ts.opts.RequiredTool)
			if ts.opts.RequiredTool == reportTriageEvidenceToolName {
				nudge = fmt.Sprintf("You stopped without calling %s for these remaining briefing_id(s): %s. Call %s now with a concise `findings` entry per listed `briefing_id` (include `briefing_id`, `headline`, `facts`, and `recommended_outcome`: update_briefing, resolve_briefing, needs_input, or escalate_topic). Do NOT include `trace_key`.",
					ts.opts.RequiredTool, strings.Join(missing, ", "), ts.opts.RequiredTool)
			}
			ts.msgs = append(ts.msgs,
				ChatMessage{Role: "assistant", Content: content},
				ChatMessage{
					Role:    "user",
					Content: nudge,
				},
			)
			return true, nil
		}
		return false, e.failMissingRequiredCommitTurn(ts, roundNum, content, missing)
	}
	ts.resultJSON = buildWorkerCommitResultJSON(ts, nil)
	return false, e.finishTurnResponse(ctx, ts, content)
}

func missingRequiredDigestIDs(ts *turnExecState) []string {
	if ts == nil || strings.TrimSpace(ts.opts.RequiredTool) == "" || len(ts.opts.TargetDigestIDs) == 0 {
		return nil
	}
	ts.committedMu.Lock()
	defer ts.committedMu.Unlock()
	var missing []string
	for _, id := range ts.opts.TargetDigestIDs {
		clean := strings.TrimSpace(id)
		if clean == "" {
			continue
		}
		if _, ok := ts.committedDigestIDs[clean]; !ok {
			missing = append(missing, clean)
		}
	}
	return missing
}

func buildWorkerCommitResultJSON(ts *turnExecState, missing []string) string {
	if ts == nil {
		return "{}"
	}
	ts.committedMu.Lock()
	committed := make([]string, 0, len(ts.committedDigestIDs))
	for id := range ts.committedDigestIDs {
		committed = append(committed, id)
	}
	ts.committedMu.Unlock()
	slices.Sort(committed)
	res := map[string]any{
		"committed_ids": committed,
		"missing_ids":   missing,
	}
	if len(missing) > 0 {
		res["failure_reason"] = "missing_required_commit"
	}
	b, err := json.Marshal(res)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func (e *Engine) failMissingRequiredCommitTurn(ts *turnExecState, roundNum int, summary string, missing []string) error {
	resultJSON := buildWorkerCommitResultJSON(ts, missing)
	ts.resultJSON = resultJSON
	if ts.run != nil && e.store != nil {
		syncTurnRunSnapshot(ts, RunStatusFailed, roundNum)
		ts.run.ResultSummary = strings.TrimSpace(summary)
		ts.run.ResultJSON = resultJSON
		if ts.opts.Visibility == WorkerVisibilitySilent {
			_, _ = e.store.CompleteSilentRun(ts.run, RunStatusFailed, summary, resultJSON)
		} else {
			_ = e.store.UpdateRunState(*ts.run)
		}
	}
	ts.committedMu.Lock()
	committed := make([]string, 0, len(ts.committedDigestIDs))
	for id := range ts.committedDigestIDs {
		committed = append(committed, id)
	}
	ts.committedMu.Unlock()
	slices.Sort(committed)
	return &missingCommitError{
		RequiredTool:  ts.opts.RequiredTool,
		CommittedIDs:  committed,
		MissingIDs:    missing,
		ResultSummary: strings.TrimSpace(summary),
	}
}

func syncTurnRunSnapshot(ts *turnExecState, status string, roundNum int) {
	if ts == nil || ts.run == nil {
		return
	}
	ts.run.Status = status
	ts.run.Model = ts.model
	ts.run.TopicID = ts.opts.TopicID
	if roundNum > 0 {
		ts.run.Round = roundNum
	}
	ts.run.Usage = ts.totalUsage
	ts.run.Notes = append([]string(nil), ts.notes...)
	ts.run.Reasoning = ts.reasoning.String()
	ts.run.Widgets = append([]WidgetPayload(nil), ts.widgets...)
	ts.run.LastUIText = ts.lastUIToolRoundText
	ts.run.TopicResolved = ts.topicResolved
}

func (e *Engine) finishBackgroundTurnAtRoundLimit(ctx context.Context, ts *turnExecState, canBeSilent bool) error {
	roundNum := ts.startRound + ts.toolLimit + 1
	synthMsgs := append(slices.Clone(ts.msgs), ChatMessage{
		Role:    "user",
		Content: "Tool-call budget reached. Do not invoke any more tools. Provide your concise final summary now using the findings already gathered, or reply exact `NO_REPLY` if no user attention is needed.",
	})
	roundCtx := telemetry.WithInferenceMeta(ctx, turnInferenceMeta(ts.source, ts.opts.TriggerSource, ts.ch.ID, ts.opts.TopicID, roundNum))
	turn, err := e.streamTurnRound(roundCtx, ts.cfg, ts.ch.ID, ts.opts.TopicID, ts.activeKey, ts.model, ts.opts.EventID, roundNum, synthMsgs, nil, canBeSilent, ts.opts.Visibility == WorkerVisibilitySilent)
	if err != nil {
		return err
	}
	ts.totalUsage.PromptTokens += turn.Usage.PromptTokens
	ts.totalUsage.CachedTokens += turn.Usage.CachedTokens
	ts.totalUsage.CompletionTokens += turn.Usage.CompletionTokens
	ts.totalUsage.CostUSD += turn.Usage.CostUSD
	appendBoundedReasoning(&ts.reasoning, turn.Reasoning)
	return e.finishTurnResponse(ctx, ts, turn.Content)
}

func (e *Engine) buildTurnToolsForDecision(ctx context.Context, chID string, opts turnOptions, disableHostTools bool) []ToolSpec {
	if opts.ProactiveDecision == "fyi" && opts.RequiredTool == "" {
		return nil
	}
	untrusted := isUntrustedTurn(opts.TriggerSource, opts.UntrustedEvent, opts.UntrustedEventSet)
	var specs []ToolSpec
	if isReadOnlyWorkerTurn(opts.ApprovalPolicy, opts.Visibility, untrusted) {
		specs = e.filterReadOnlyToolSpecs(ctx, e.buildDirectToolSpecsForTurn(ctx, chID, opts.TopicID, opts.SandboxMode, disableHostTools), opts.RequiredTool)
	} else {
		specs = e.buildToolSpecsForTurn(ctx, chID, opts.TopicID, opts.SandboxMode, disableHostTools)
	}
	if opts.RequiredTool == reportTriageEvidenceToolName {
		hasCommitTool := false
		hasActionTool := false
		for _, sp := range specs {
			if sp.Function.Name == reportTriageEvidenceToolName {
				hasCommitTool = true
			}
			if sp.Function.Name == executeBriefingActionToolName {
				hasActionTool = true
			}
		}
		if !hasCommitTool {
			specs = append(specs, reportTriageEvidenceToolSpec())
		}
		if !untrusted && opts.ApprovalPolicy == ApprovalPolicyAuto && !hasActionTool {
			specs = append(specs, executeBriefingActionToolSpec())
		}
	}
	return specs
}

func (e *Engine) finalizeSilentWorkerTurn(
	ctx context.Context,
	ch Channel,
	model, content string,
	totalUsage StreamUsage,
	turnReasoning string,
	turnNotes []string,
	opts turnOptions,
	topicResolved bool,
	run *AssistantRun,
	targetStatus, resultJSON string,
	needsInputBlocked bool,
) error {
	displayText, _ := ExtractSpokenText(content)
	trimmed := strings.TrimSpace(displayText)
	if run != nil && e.store != nil {
		run.Model = model
		run.TopicID = opts.TopicID
		run.Usage = totalUsage
		run.Notes = append([]string(nil), turnNotes...)
		run.Reasoning = turnReasoning
		run.TopicResolved = topicResolved
		dup, err := e.store.CompleteSilentRun(run, cmp.Or(targetStatus, RunStatusCompleted), trimmed, resultJSON)
		if err != nil {
			return err
		}
		if dup {
			return nil
		}
	}
	runID := runIDOfEvent(opts.EventID)
	if opts.EventID > 0 {
		if cleared, removed := e.clearActiveRunByEvent(opts.EventID); removed && cleared.RunID != "" {
			runID = cleared.RunID
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.ended",
		RunID:     cmp.Or(runID, runKey(ch.ID, opts.TopicID)),
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
		Data: map[string]any{
			"status":     cmp.Or(targetStatus, "completed"),
			"visibility": WorkerVisibilitySilent,
		},
	})
	if opts.TriggerSource == briefingEnrichSource || opts.TriggerSource == briefingRecheckSource {
		steps := e.loadWorkerToolSteps(opts.EventID)
		e.appendCollapsedBGWorkerMessage(opts.TriggerSource, trimmed, opts.TargetDigestIDs, steps, totalUsage)
		for _, tid := range opts.TargetDigestIDs {
			if strings.HasPrefix(tid, "br-") {
				_ = e.store.ClearBriefingWorkerOverlay(tid)
			}
		}
		e.publishEvent(StreamEvent{
			Type: "worker_activity",
			Data: map[string]any{"kind": opts.TriggerSource, "status": WorkerStatusIdle, "targets": opts.TargetDigestIDs},
		})
	}
	if opts.EscalateOnBlock && needsInputBlocked && opts.EventID > 0 {
		_, _ = e.EscalateInboxRunToChat(ctx, opts.EventID, ch.ID)
	}
	return nil
}

func (e *Engine) dispatchDomainTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch {
	case strings.HasPrefix(name, "topic_"):
		return e.dispatchTopicTool(ctx, name, args, tctx)
	case strings.HasPrefix(name, "fleet_"):
		return e.dispatchFleetTool(ctx, name, args, rawArgs, tctx)
	case strings.HasPrefix(name, "skill_"):
		return e.dispatchSkillTool(ctx, name, args, rawArgs, tctx)
	case isVaultOrWikiTool(name):
		return e.dispatchVaultTool(ctx, name, args, rawArgs, tctx)
	case strings.HasPrefix(name, "timer_") || name == "outbox_notify":
		return e.dispatchAutomationTool(ctx, name, args, tctx)
	case isUITool(name):
		return e.dispatchUITool(ctx, name, args, tctx)
	case isCredentialTool(name):
		return e.dispatchCredentialTool(ctx, name, args, rawArgs, tctx)
	case isMCPManageTool(name):
		return e.dispatchMCPManageTool(ctx, name, args, rawArgs, tctx)
	case strings.HasPrefix(name, "assistant_config_") || name == "assistant_hitl_policy":
		return e.dispatchConfigTool(ctx, name, args, rawArgs, tctx)
	case strings.HasPrefix(name, "sandbox_"):
		return e.dispatchSandboxTool(ctx, name, args, rawArgs, tctx)
	case strings.HasPrefix(name, "host_"):
		return e.dispatchHostTool(ctx, name, args, rawArgs, tctx)
	case strings.HasPrefix(name, "custom_tool_"):
		return e.dispatchCustomToolAdmin(ctx, name, args, rawArgs, tctx)
	case strings.HasPrefix(name, "action_"):
		return e.dispatchActionAdmin(ctx, name, args, rawArgs, tctx)
	case strings.HasPrefix(name, "custom__"):
		return e.dispatchCustomToolExec(ctx, name, args, rawArgs, tctx)
	case strings.HasPrefix(name, "mcp__") && e.mcp != nil:
		return e.dispatchExternalMCPTool(ctx, name, args, rawArgs, tctx)
	default:
		return nil, newErr(fmt.Sprintf("unknown tool %q", name), http.StatusBadRequest)
	}
}
