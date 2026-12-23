package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type toolBatchOutcome struct {
	outStr        string
	formattedOut  string
	execErr       error
	widgets       []WidgetPayload
	media         []ContentPart
	bridgedSteps  []ToolStep
	step          ToolStep
	topicResolved bool
	turnAlert     *TurnAlertOverride
	reboundTopic  *Topic
}

func (e *Engine) executeSingleToolCall(
	ctx context.Context,
	channelID, topicID, model string,
	roundNum, batchSize, idx int,
	tc ToolCall,
	tctx *toolExecContext,
) toolBatchOutcome {
	activeKey := tctx.activeRunKey(channelID, topicID)
	startedAt := time.Now()
	startedISO := formatTimerUTC(startedAt)
	callID := effectiveToolCallID(roundNum, idx, tc.ID)
	summary := summarizeToolCallArgs(tc.Function.Name, tc.Function.Arguments)
	argsPreview := formatToolArgsPreviewForTool(tc.Function.Name, tc.Function.Arguments)
	var toolCount, innerCount int
	e.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.Phase = "tool"
		r.ToolName = tc.Function.Name
		r.Round = roundNum
		r.ToolCalls++
		toolCount = r.ToolCalls
		innerCount = r.InnerToolCalls
		r.ActiveTools = append(r.ActiveTools, ActiveToolCall{
			CallID:      callID,
			Name:        tc.Function.Name,
			Summary:     summary,
			ArgsPreview: argsPreview,
			StartedAt:   startedISO,
		})
	})
	runID := e.activeRunID(activeKey, tctx.eventID())
	if !tctx.isSilentVisibility() {
		e.publishEvent(StreamEvent{
			Type:      "run.tool",
			RunID:     runID,
			ChannelID: channelID,
			TopicID:   topicID,
			Data: map[string]any{
				"state":            "start",
				"call_id":          callID,
				"name":             tc.Function.Name,
				"summary":          summary,
				"args_preview":     argsPreview,
				"model":            model,
				"round":            roundNum,
				"max_rounds":       e.effectiveMaxToolRounds(),
				"tool_calls":       toolCount,
				"inner_tool_calls": innerCount,
				"batch_size":       batchSize,
				"started_at":       startedISO,
			},
		})
	}
	var localWidgets []WidgetPayload
	var localMedia []ContentPart
	var localSteps []ToolStep
	var localStepsMu sync.Mutex
	var localTopicResolved bool
	var localTurnAlert *TurnAlertOverride
	var localReboundTopic *Topic
	localCtx := *tctx
	localCtx.ApprovedReplay = false
	localCtx.Model = model
	localCtx.Round = roundNum
	localCtx.RunRound = roundNum
	localCtx.ParentCallID = callID
	localCtx.Widgets = &localWidgets
	localCtx.PendingMedia = &localMedia
	localCtx.Steps = &localSteps
	localCtx.StepsMu = &localStepsMu
	localCtx.TopicResolved = &localTopicResolved
	localCtx.TurnAlert = &localTurnAlert
	localCtx.ReboundTopic = &localReboundTopic
	isUnsafe := toolReplayPolicy(tc.Function.Name, tc.Function.Arguments) == ReplayPolicyUnsafe
	if isUnsafe && tctx.RunID != "" {
		e.markStepInFlight(tctx.RunID, roundNum, callID)
		defer e.unmarkStepInFlight(tctx.RunID, roundNum, callID)
		if e.store != nil {
			_ = e.store.MarkStepInFlight(tctx.RunID, roundNum, callID, CleanupRef{})
		}
	}
	outStr, execErr := e.executeTool(ctx, tc, &localCtx)
	if isUnsafe && tctx.RunID != "" && e.store != nil && ctx.Err() == nil {
		_ = e.store.MarkStepReturned(tctx.RunID, roundNum, callID, true)
	}
	if aprErr, ok := errors.AsType[*approvalRequiredError](execErr); ok {
		if autoOut, handled, autoErr := e.tryAutoApproveToolError(ctx, tc, &localCtx, aprErr); handled {
			outStr, execErr = autoOut, autoErr
		}
	}
	if reasErr, isReassign := errors.AsType[*topicReassignedError](execErr); isReassign {
		durMs := time.Since(startedAt).Milliseconds()
		step, errPreview := buildCompletedToolStep(callID, tc, roundNum, summary, argsPreview, reasErr.Error(), durMs, nil)
		e.finishToolRunMetrics(activeKey, channelID, topicID, callID, tc.Function.Name, summary, argsPreview, step, errPreview, roundNum, toolCount, tctx)
		return toolBatchOutcome{
			outStr:  reasErr.Error(),
			execErr: reasErr,
			step:    step,
		}
	}
	if execErr == nil && tctx.HasSideEffects != nil && tc.Function.Name != "topic_reassign" && toolReplayPolicy(tc.Function.Name, tc.Function.Arguments) == ReplayPolicyUnsafe {
		tctx.HasSideEffects.Store(true)
	}
	durMs := time.Since(startedAt).Milliseconds()
	step, errPreview := buildCompletedToolStep(callID, tc, roundNum, summary, argsPreview, outStr, durMs, execErr)
	var formattedOut string
	if step.Status != "approval" && ctx.Err() == nil {
		formattedOut = e.persistToolStepOutcome(channelID, topicID, roundNum, idx, callID, tc, step, outStr, execErr, localWidgets, &localMedia, tctx)
	}
	e.finishToolRunMetrics(activeKey, channelID, topicID, callID, tc.Function.Name, summary, argsPreview, step, errPreview, roundNum, toolCount, tctx)
	return toolBatchOutcome{
		outStr:        outStr,
		formattedOut:  formattedOut,
		execErr:       execErr,
		widgets:       localWidgets,
		media:         localMedia,
		bridgedSteps:  localSteps,
		step:          step,
		topicResolved: localTopicResolved,
		turnAlert:     localTurnAlert,
		reboundTopic:  localReboundTopic,
	}
}

func buildCompletedToolStep(
	callID string,
	tc ToolCall,
	roundNum int,
	summary, argsPreview, outStr string,
	durMs int64,
	execErr error,
) (ToolStep, string) {
	status := "ok"
	errPreview := ""
	if aprErr, isApr := errors.AsType[*approvalRequiredError](execErr); isApr {
		status = "approval"
		aprErr.CallID = callID
	} else if execErr != nil {
		status = "error"
		errPreview = truncateText(strings.Join(strings.Fields(execErr.Error()), " "), 120)
	}
	step := ToolStep{
		CallID:        callID,
		Name:          tc.Function.Name,
		Summary:       summary,
		ArgsPreview:   argsPreview,
		OutputPreview: formatToolOutputPreview(outStr),
		Status:        status,
		DurationMs:    durMs,
		Error:         errPreview,
		Round:         roundNum,
	}
	return step, errPreview
}

func (e *Engine) persistToolStepOutcome(
	channelID, topicID string,
	roundNum, idx int,
	callID string,
	tc ToolCall,
	step ToolStep,
	outStr string,
	execErr error,
	localWidgets []WidgetPayload,
	localMedia *[]ContentPart,
	tctx *toolExecContext,
) string {
	var formattedOut string
	if execErr != nil {
		formattedOut = fmt.Sprintf(`{"error":%q}`, execErr.Error())
	} else {
		formattedOut = e.formatToolResultForLLMWithMedia(channelID, topicID, tc.Function.Name, outStr, localMedia)
	}
	if tctx != nil && tctx.RunID != "" && e.store != nil {
		if resPayload, mErr := json.Marshal(toolResultStepPayload{
			Content: formattedOut,
			Step:    step,
			Widgets: localWidgets,
			IsError: execErr != nil,
		}); mErr == nil {
			e.warnErr("record tool result run step failed", e.store.RecordRunStep(RunStep{
				RunID:        tctx.RunID,
				Round:        roundNum,
				Seq:          idx + 1,
				Kind:         RunStepToolResult,
				CallID:       callID,
				ToolName:     tc.Function.Name,
				ReplayPolicy: toolReplayPolicy(tc.Function.Name, tc.Function.Arguments),
				PayloadJSON:  string(resPayload),
			}), "run_id", tctx.RunID, "call_id", callID)
		}
	}
	return formattedOut
}

func (e *Engine) completeActiveToolRun(activeKey, callID string, step ToolStep) (toolCount, innerCount int) {
	e.updateActiveRun(activeKey, func(r *ActiveRun) {
		nextActive := make([]ActiveToolCall, 0, len(r.ActiveTools))
		for _, at := range r.ActiveTools {
			if at.CallID != callID {
				nextActive = append(nextActive, at)
			}
		}
		r.ActiveTools = nextActive
		if len(nextActive) > 0 {
			r.Phase = "tool"
			r.ToolName = nextActive[0].Name
		} else {
			r.Phase = "thinking"
			r.ToolName = ""
		}
		r.Steps = append(r.Steps, step)
		if len(r.Steps) > maxRunStepsTracked {
			r.Steps = r.Steps[len(r.Steps)-maxRunStepsTracked:]
		}
		toolCount = r.ToolCalls
		innerCount = r.InnerToolCalls
	})
	return toolCount, innerCount
}

func (e *Engine) finishToolRunMetrics(
	activeKey, channelID, topicID, callID, toolName, summary, argsPreview string,
	step ToolStep,
	errPreview string,
	roundNum, toolCount int,
	tctx *toolExecContext,
) {
	runTools, innerCount := e.completeActiveToolRun(activeKey, callID, step)
	if tctx.isSilentVisibility() {
		return
	}
	if runTools > 0 {
		toolCount = runTools
	}
	runID := e.activeRunID(activeKey, tctx.eventID())
	e.publishEvent(StreamEvent{
		Type:      "run.tool",
		RunID:     runID,
		ChannelID: channelID,
		TopicID:   topicID,
		Data: map[string]any{
			"state":            "done",
			"call_id":          callID,
			"name":             toolName,
			"summary":          summary,
			"args_preview":     argsPreview,
			"output_preview":   step.OutputPreview,
			"status":           step.Status,
			"duration_ms":      step.DurationMs,
			"error":            errPreview,
			"round":            roundNum,
			"max_rounds":       e.effectiveMaxToolRounds(),
			"tool_calls":       toolCount,
			"inner_tool_calls": innerCount,
		},
	})
}

func (e *Engine) executeToolBatch(
	ctx context.Context,
	channelID, topicID, model string,
	roundNum int,
	calls []ToolCall,
	tctx *toolExecContext,
) ([]ChatMessage, []ToolStep, *approvalRequiredError, error) {
	outcomes := make([]toolBatchOutcome, len(calls))
	if len(calls) == 1 {
		outcomes[0] = e.executeSingleToolCall(ctx, channelID, topicID, model, roundNum, 1, 0, calls[0], tctx)
	} else {
		sem := make(chan struct{}, min(maxParallelToolCalls, len(calls)))
		var wg sync.WaitGroup
		for i, tc := range calls {
			if ctx.Err() != nil {
				break
			}
			sem <- struct{}{}
			wg.Add(1)
			go func(idx int, call ToolCall) {
				defer wg.Done()
				defer func() { <-sem }()
				outcomes[idx] = e.executeSingleToolCall(ctx, channelID, topicID, model, roundNum, len(calls), idx, call, tctx)
			}(i, tc)
		}
		wg.Wait()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}

	toolMsgs := make([]ChatMessage, 0, len(calls)+1)
	batchSteps := make([]ToolStep, 0, len(calls))
	var batchMedia []ContentPart
	for i, tc := range calls {
		res := outcomes[i]
		mergeToolBatchOutcomeCtx(tctx, res)
		if len(res.bridgedSteps) > 0 {
			batchSteps = append(batchSteps, res.bridgedSteps...)
		}
		batchSteps = append(batchSteps, res.step)
		if len(res.widgets) > 0 && tctx.Widgets != nil {
			*tctx.Widgets = append(*tctx.Widgets, res.widgets...)
		}
		if len(res.media) > 0 {
			appendVisionMediaParts(&batchMedia, res.media)
		}
		if reasErr, ok := errors.AsType[*topicReassignedError](res.execErr); ok {
			return nil, batchSteps, nil, reasErr
		}
		if aprErr, ok := errors.AsType[*approvalRequiredError](res.execErr); ok {
			return nil, batchSteps, aprErr, nil
		}
		outStr := res.formattedOut
		if outStr == "" {
			if res.execErr != nil {
				outStr = fmt.Sprintf(`{"error":%q}`, res.execErr.Error())
			} else {
				outStr = e.formatToolResultForLLMWithMedia(channelID, topicID, tc.Function.Name, res.outStr, &batchMedia)
			}
		}
		toolMsgs = append(toolMsgs, ChatMessage{Role: "tool", ToolCallID: effectiveToolCallID(roundNum, i, tc.ID), Content: outStr})
	}
	if len(batchMedia) > 0 {
		parts := make([]ContentPart, 0, 1+len(batchMedia))
		parts = append(parts, ContentPart{Type: "text", Text: "[Visual media loaded from tools/sandbox for inspection:]"})
		parts = append(parts, batchMedia...)
		toolMsgs = append(toolMsgs, ChatMessage{Role: "user", Content: parts})
	}
	return toolMsgs, batchSteps, nil, nil
}
