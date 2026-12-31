package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

func (e *Engine) effectiveMaxRunRestarts() int {
	if e != nil && e.maxRunRestartsOverride > 0 {
		return e.maxRunRestartsOverride
	}
	return defaultMaxRunRestarts
}

// runRestartsExhausted reports whether run stopped advancing across restarts or hit the total restart cap.
func (e *Engine) runRestartsExhausted(run *AssistantRun) bool {
	return run.StalledRestarts >= e.effectiveMaxRunRestarts() || run.RestartCount >= maxTotalRunRestarts
}

func (e *Engine) acquireTurnRun(ch Channel, opts turnOptions) (*AssistantRun, bool, error) {
	if e == nil || e.store == nil || (opts.EventID <= 0 && opts.ResumeRunID == "") {
		return nil, false, nil
	}
	var run AssistantRun
	var resumed bool
	var err error
	if opts.ResumeRunID != "" {
		run, resumed, err = e.store.ReopenRunForResume(opts.ResumeRunID, opts.EventID)
	} else {
		run, resumed, err = e.store.CreateOrResumeRun(opts.EventID, ch.ID, opts.TopicID, ch.ContextEpoch, "")
	}
	if err != nil {
		return nil, false, err
	}
	changed := false
	if vis := cmp.Or(opts.Visibility, ""); vis != "" && run.Visibility != vis {
		run.Visibility = vis
		changed = true
	}
	if lane := cmp.Or(opts.Lane, ""); lane != "" && run.Lane != lane {
		run.Lane = lane
		changed = true
	}
	if pol := cmp.Or(opts.ApprovalPolicy, ""); pol != "" && run.ApprovalPolicy != pol {
		run.ApprovalPolicy = pol
		changed = true
	}
	if changed {
		_ = e.store.UpdateRunState(run)
	}
	return &run, resumed, nil
}

func (e *Engine) recordCodeApprovalOutcome(apr *Approval, ephemeral *ephemeralToolResult, toolSummary string) string {
	if apr == nil || apr.RunID == "" || !strings.Contains(apr.CallID, ":") {
		return apr.CallID
	}
	parentCallID, _, _ := strings.Cut(apr.CallID, ":")
	if e != nil && e.store != nil {
		var shaped, errCode, errMsg string
		var statusCode int
		stepStatus := "ok"
		if ephemeral != nil {
			shaped = ephemeral.Content
		} else {
			stepStatus = "denied"
			if apr.Status == "approved" || apr.Status == "failed" {
				stepStatus = "error"
				errCode = "tool_error"
			} else {
				errCode = "approval_denied"
			}
			errMsg = toolSummary
			statusCode = http.StatusForbidden
		}
		if b, err := json.Marshal(codeCallResultPayload{
			ToolName:   apr.ToolName,
			Arguments:  apr.ArgsJSON,
			Shaped:     shaped,
			Step:       ToolStep{CallID: apr.CallID, Name: apr.ToolName, Status: stepStatus, Round: apr.RunRound},
			ErrCode:    errCode,
			ErrMessage: errMsg,
			ErrStatus:  statusCode,
			ApprovalID: apr.ID,
		}); err == nil {
			e.warnErr("record code approval run step failed", e.store.RecordRunStep(RunStep{
				RunID:        apr.RunID,
				Round:        apr.RunRound,
				Kind:         RunStepCodeCallResult,
				CallID:       apr.CallID,
				ToolName:     apr.ToolName,
				ReplayPolicy: ReplayPolicyUnsafe,
				PayloadJSON:  string(b),
			}), "run_id", apr.RunID, "call_id", apr.CallID)
		}
	}
	return parentCallID
}

func (e *Engine) checkpointRoundIntents(run *AssistantRun, roundNum int, model, topicID string, turn ChatTurnResult, totalUsage StreamUsage, turnNotes []string, reasoning string, widgets []WidgetPayload, lastUIText string, topicResolved bool) {
	if run == nil || run.ID == "" || e.store == nil {
		return
	}
	run.Model = model
	run.TopicID = topicID
	run.Round = roundNum
	run.Usage = totalUsage
	run.Notes = append([]string(nil), turnNotes...)
	run.Reasoning = reasoning
	run.Widgets = append([]WidgetPayload(nil), widgets...)
	run.LastUIText = lastUIText
	run.TopicResolved = topicResolved

	normCalls := make([]ToolCall, len(turn.ToolCalls))
	intents := make([]RunStep, len(turn.ToolCalls))
	for i, tc := range turn.ToolCalls {
		cid := effectiveToolCallID(roundNum, i, tc.ID)
		tc.ID = cid
		scrubbedArgs := scrubToolArgsJSONForStorage(tc.Function.Name, tc.Function.Arguments)
		tc.Function.Arguments = scrubbedArgs
		normCalls[i] = tc
		argBytes, _ := json.Marshal(toolIntentStepPayload{Arguments: scrubbedArgs})
		intents[i] = RunStep{
			CallID:         cid,
			ToolName:       tc.Function.Name,
			ReplayPolicy:   toolReplayPolicy(tc.Function.Name, tc.Function.Arguments),
			PayloadJSON:    string(argBytes),
			IdempotencyKey: fmt.Sprintf("%s:%d:%s", run.ID, roundNum, cid),
		}
	}
	callsBytes, err := json.Marshal(assistantCallsStepPayload{Content: turn.Content, ToolCalls: normCalls})
	if err != nil {
		return
	}
	e.warnErr("checkpoint round intents failed", e.store.RecordRoundIntents(run.ID, roundNum, string(callsBytes), intents, *run), "run_id", run.ID, "round", roundNum)
}

func (e *Engine) saveRunState(run *AssistantRun, status, model, topicID string, roundNum int, totalUsage StreamUsage, turnNotes []string, reasoning string, widgets []WidgetPayload, lastUIText string, topicResolved bool) {
	if run == nil || run.ID == "" || e.store == nil {
		return
	}
	run.Status = status
	run.Model = model
	run.TopicID = topicID
	run.Round = roundNum
	run.Usage = totalUsage
	run.Notes = append([]string(nil), turnNotes...)
	run.Reasoning = reasoning
	run.Widgets = append([]WidgetPayload(nil), widgets...)
	run.LastUIText = lastUIText
	run.TopicResolved = topicResolved
	e.warnErr("update run state failed", e.store.UpdateRunState(*run), "run_id", run.ID, "status", status)
}

func mergeToolBatchOutcomeCtx(tctx *toolExecContext, res toolBatchOutcome) {
	if tctx == nil {
		return
	}
	if res.topicResolved && tctx.TopicResolved != nil {
		*tctx.TopicResolved = true
	}
	if res.turnAlert != nil && tctx.TurnAlert != nil {
		*tctx.TurnAlert = res.turnAlert
	}
	if res.reboundTopic != nil && tctx.ReboundTopic != nil {
		*tctx.ReboundTopic = res.reboundTopic
	}
}

func (e *Engine) resolveInterruptedRound(
	ctx context.Context,
	chID, topicID, model, runID string,
	roundNum int,
	calls assistantCallsStepPayload,
	completedByCallID map[string]toolResultStepPayload,
	intentsByCallID map[string]RunStep,
	existingSteps []RunStep,
	tctx *toolExecContext,
) ([]ChatMessage, []ToolStep, []WidgetPayload, *approvalRequiredError, error) {
	toolMsgs := make([]ChatMessage, 0, len(calls.ToolCalls)+1)
	var batchSteps []ToolStep
	var addedWidgets []WidgetPayload
	var batchMedia []ContentPart

	for idx, tc := range calls.ToolCalls {
		cid := effectiveToolCallID(roundNum, idx, tc.ID)
		tc.ID = cid
		if cached, ok := completedByCallID[cid]; ok {
			batchSteps = append(batchSteps, cached.Step)
			if len(cached.Widgets) > 0 {
				addedWidgets = append(addedWidgets, cached.Widgets...)
			}
			toolMsgs = append(toolMsgs, ChatMessage{Role: "tool", ToolCallID: cid, Content: cached.Content})
			continue
		}
		intent, hasIntent := intentsByCallID[cid]
		storedPolicy := ReplayPolicyUnsafe
		if hasIntent && intent.ReplayPolicy != "" {
			storedPolicy = intent.ReplayPolicy
		}
		currentPolicy := toolReplayPolicy(tc.Function.Name, tc.Function.Arguments)
		if storedPolicy == ReplayPolicySafe && currentPolicy == ReplayPolicySafe {
			res := e.executeSingleToolCall(ctx, chID, topicID, model, roundNum, len(calls.ToolCalls), idx, tc, tctx)
			if ctx.Err() != nil {
				return nil, nil, nil, nil, ctx.Err()
			}
			mergeToolBatchOutcomeCtx(tctx, res)
			if len(res.bridgedSteps) > 0 {
				batchSteps = append(batchSteps, res.bridgedSteps...)
			}
			batchSteps = append(batchSteps, res.step)
			if len(res.widgets) > 0 {
				addedWidgets = append(addedWidgets, res.widgets...)
			}
			if len(res.media) > 0 {
				appendVisionMediaParts(&batchMedia, res.media)
			}
			if aprErr, ok := errors.AsType[*approvalRequiredError](res.execErr); ok {
				return nil, batchSteps, addedWidgets, aprErr, nil
			}
			toolMsgs = append(toolMsgs, ChatMessage{Role: "tool", ToolCallID: cid, Content: res.formattedOut})
			continue
		}

		// Unsafe tool cut off mid-execution: settle as outcome_unknown without re-executing side effects.
		interruptedOut := fmt.Sprintf(`{"status":"outcome_unknown","error":"tool %s was interrupted by a daemon restart before completion and may have partially run"}`, tc.Function.Name)
		if tc.Function.Name == "code_exec" {
			interruptedOut = buildInterruptedCodeExecSummary(existingSteps, roundNum, cid)
		}
		step := ToolStep{
			CallID:      cid,
			Name:        tc.Function.Name,
			Summary:     summarizeToolCallArgs(tc.Function.Name, tc.Function.Arguments),
			ArgsPreview: formatToolArgsPreviewForTool(tc.Function.Name, tc.Function.Arguments),
			Status:      "error",
			Error:       "interrupted by daemon restart",
			Round:       roundNum,
		}
		if resPayload, mErr := json.Marshal(toolResultStepPayload{
			Content:     interruptedOut,
			Step:        step,
			IsError:     true,
			Interrupted: true,
		}); mErr == nil && e.store != nil {
			e.warnErr("record interrupted run step failed", e.store.RecordRunStep(RunStep{
				RunID:        runID,
				Round:        roundNum,
				Seq:          idx + 1,
				Kind:         RunStepToolResult,
				CallID:       cid,
				ToolName:     tc.Function.Name,
				ReplayPolicy: ReplayPolicyUnsafe,
				PayloadJSON:  string(resPayload),
			}), "run_id", runID, "call_id", cid)
		}
		batchSteps = append(batchSteps, step)
		toolMsgs = append(toolMsgs, ChatMessage{Role: "tool", ToolCallID: cid, Content: interruptedOut})
	}
	if len(batchMedia) > 0 {
		parts := make([]ContentPart, 0, 1+len(batchMedia))
		parts = append(parts, ContentPart{Type: "text", Text: "[Visual media loaded from tools/sandbox for inspection:]"})
		parts = append(parts, batchMedia...)
		toolMsgs = append(toolMsgs, ChatMessage{Role: "user", Content: parts})
	}
	return toolMsgs, batchSteps, addedWidgets, nil, nil
}

func (e *Engine) restoreDurableRunState(
	ctx context.Context,
	ts *turnExecState,
	tctx *toolExecContext,
	existingSteps []RunStep,
	crashRequeued, directCrashResume bool,
) (bool, error) {
	if ts.run == nil || e.store == nil {
		return false, nil
	}
	if len(existingSteps) == 0 {
		existingSteps, _ = e.store.ListRunSteps(ts.run.ID)
	}
	isFreshPausedLimit := !crashRequeued && ts.opts.ResumeRunRound == 0 && len(existingSteps) > 0
	if !isFreshPausedLimit && (directCrashResume || ts.opts.ResumeRunRound > 0) {
		restoreTurnRunMetadata(ts)
	}

	switch {
	case ts.opts.ResumeRunRound > 0:
		preSteps, postSteps := partitionStepsByMaxRound(existingSteps, ts.opts.ResumeRunRound)
		e.replayPreApprovalSteps(ts, preSteps)
		if len(postSteps) > 0 {
			return e.restoreDirectCrashRun(ctx, ts, tctx, postSteps)
		}
		ts.startRound = ts.run.Round
	case isFreshPausedLimit || (directCrashResume && ts.run.PausedLimitRound > 0):
		boundary := cmp.Or(ts.run.PausedLimitRound, ts.run.Round)
		limitSteps, postSteps := partitionStepsByMaxRound(existingSteps, boundary)
		replayBoundedLimitPrefix(ts, limitSteps, boundary)
		if len(postSteps) > 0 {
			return e.restoreDirectCrashRun(ctx, ts, tctx, postSteps)
		}
		ts.startRound = max(ts.run.Round, boundary)
	case directCrashResume && len(existingSteps) > 0:
		return e.restoreDirectCrashRun(ctx, ts, tctx, existingSteps)
	}
	return false, nil
}

func restoreTurnRunMetadata(ts *turnExecState) {
	ts.totalUsage = ts.run.Usage
	ts.notes = append([]string(nil), ts.run.Notes...)
	if ts.run.Reasoning != "" {
		ts.reasoning.WriteString(ts.run.Reasoning)
	}
	for _, w := range ts.run.Widgets {
		appendWidget(&ts.widgets, w)
	}
	ts.lastUIToolRoundText = ts.run.LastUIText
	ts.topicResolved = ts.run.TopicResolved
}

func replayBoundedLimitPrefix(ts *turnExecState, limitSteps []RunStep, boundary int) {
	if len(limitSteps) == 0 || boundary <= 0 {
		return
	}
	rec := reconstructRunHistory(limitSteps, boundary, "")
	bounded := boundHistoryForReplay(rec.Msgs, maxReplayRoundsOnContinue, maxReplayPayloadBytes)
	ts.msgs = insertHistoryBeforeMarker(ts.msgs, bounded, "Stopped after reaching max tool rounds")
}

func (e *Engine) replayPreApprovalSteps(ts *turnExecState, preSteps []RunStep) {
	if limitBoundary := ts.run.PausedLimitRound; limitBoundary > 0 && limitBoundary < ts.opts.ResumeRunRound {
		limitPrefix, midSteps := partitionStepsByMaxRound(preSteps, limitBoundary)
		replayBoundedLimitPrefix(ts, limitPrefix, limitBoundary)
		pre := reconstructRunHistory(midSteps, ts.opts.ResumeRunRound, ts.opts.ResumeSkipCallID)
		ts.appendRecoveredParts(pre)
		ts.msgs = insertHistoryBeforeMarker(ts.msgs, pre.Msgs, "Paused awaiting your approval:")
		return
	}
	rec := reconstructRunHistory(preSteps, ts.opts.ResumeRunRound, ts.opts.ResumeSkipCallID)
	ts.appendRecoveredParts(rec)
	ts.msgs = insertHistoryBeforeMarker(ts.msgs, rec.Msgs, "Paused awaiting your approval:")
}

func (ts *turnExecState) appendRecoveredParts(rec reconstructedRun) {
	ts.steps = append(ts.steps, rec.Steps...)
	for _, w := range rec.Widgets {
		appendWidget(&ts.widgets, w)
	}
}

func (e *Engine) restoreDirectCrashRun(
	ctx context.Context,
	ts *turnExecState,
	tctx *toolExecContext,
	existingSteps []RunStep,
) (bool, error) {
	rec := reconstructRunHistory(existingSteps, 0, "")
	ts.appendRecoveredParts(rec)
	ts.msgs = append(ts.msgs, rec.Msgs...)
	if rec.IncompleteRound <= 0 {
		ts.startRound = ts.run.Round
		return false, nil
	}
	pendingAprs, _ := e.store.ListPendingApprovalsForRun(ts.run.ID, rec.IncompleteRound)
	if len(pendingAprs) > 0 {
		e.warnErr("finish restored run waiting approval failed", e.store.FinishRun(ts.run.ID, RunStatusWaitingApproval), "run_id", ts.run.ID)
		return true, nil
	}
	tctx.RunRound = rec.IncompleteRound
	rMsgs, rSteps, rWidgets, aprErr, rErr := e.resolveInterruptedRound(
		ctx, ts.ch.ID, ts.opts.TopicID, ts.model, ts.run.ID,
		rec.IncompleteRound, rec.IncompleteCalls, rec.CompletedByCallID, rec.IntentsByCallID,
		existingSteps, tctx,
	)
	if rErr != nil {
		return false, rErr
	}
	ts.steps = append(ts.steps, rSteps...)
	for _, w := range rWidgets {
		appendWidget(&ts.widgets, w)
	}
	if aprErr != nil {
		ts.widgets = appendTurnWorkWidgets(ts.widgets, ts.steps, ts.reasoning.String(), ts.notes)
		ts.opts.ResumeRunRound = rec.IncompleteRound
		syncTurnRunSnapshot(ts, RunStatusWaitingApproval, rec.IncompleteRound)
		ts.opts.PauseRunState = ts.run
		e.saveRunState(ts.run, RunStatusWaitingApproval, ts.model, ts.opts.TopicID, rec.IncompleteRound, ts.totalUsage, ts.notes, ts.reasoning.String(), ts.widgets, ts.lastUIToolRoundText, ts.topicResolved)
		return true, e.pauseForApproval(ctx, ts.ch, ts.model, ts.totalUsage, ts.widgets, aprErr, ts.opts)
	}
	normCalls := make([]ToolCall, len(rec.IncompleteCalls.ToolCalls))
	for idx, tc := range rec.IncompleteCalls.ToolCalls {
		tc.ID = effectiveToolCallID(rec.IncompleteRound, idx, tc.ID)
		normCalls[idx] = tc
	}
	ts.msgs = append(ts.msgs, ChatMessage{Role: "assistant", Content: rec.IncompleteCalls.Content, ToolCalls: normCalls})
	ts.msgs = append(ts.msgs, rMsgs...)
	ts.startRound = rec.IncompleteRound
	e.saveRunState(ts.run, RunStatusRunning, ts.model, ts.opts.TopicID, ts.startRound, ts.totalUsage, ts.notes, ts.reasoning.String(), ts.widgets, ts.lastUIToolRoundText, ts.topicResolved)
	return false, nil
}
