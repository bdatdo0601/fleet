package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func (b *codeToolBridge) codeApprovalTimeout() time.Duration {
	if b.eng != nil && b.eng.codeApprovalTimeoutOverride > 0 {
		return b.eng.codeApprovalTimeoutOverride
	}
	sec := normalizeSandboxConfig(b.tctx.Config.Sandbox).CodeApprovalTimeoutSec
	return time.Duration(sec) * time.Second
}

func (b *codeToolBridge) emitApprovalPrompt(ctx context.Context, apr Approval, _ time.Duration) {
	activeKey := b.tctx.activeRunKey(b.tctx.ChannelID, b.tctx.TopicID)
	b.eng.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.Phase = "approval"
		r.ToolName = apr.ToolName
		r.ApprovalID = apr.ID
	})
	b.eng.publishEvent(StreamEvent{Type: "approval", ChannelID: b.tctx.ChannelID, TopicID: b.tctx.TopicID, Data: apr})
	b.eng.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: b.tctx.ChannelID, TopicID: b.tctx.TopicID})
	snap, ok := b.eng.activeRunSnapshot(activeKey)
	if !ok {
		snap = ActiveRun{
			RunID:      cmp.Or(runIDOfEvent(b.tctx.eventID()), activeKey),
			ChannelID:  b.tctx.ChannelID,
			TopicID:    b.tctx.TopicID,
			Phase:      "approval",
			ToolName:   apr.ToolName,
			ApprovalID: apr.ID,
		}
	}
	b.eng.publishEvent(StreamEvent{
		Type:      "run.updated",
		RunID:     cmp.Or(snap.RunID, runIDOfEvent(b.tctx.eventID()), activeKey),
		ChannelID: b.tctx.ChannelID,
		TopicID:   b.tctx.TopicID,
		Data:      snap,
	})
	chPtr, err := b.eng.store.GetChannel(b.tctx.ChannelID)
	var ch Channel
	if err != nil || chPtr == nil {
		ch = Channel{ID: b.tctx.ChannelID}
	} else {
		ch = *chPtr
	}
	b.eng.dispatchApprovalNotification(ctx, ch, apr, b.tctx.TriggerSource, true)
}

func (b *codeToolBridge) restoreActiveRunAfterApproval() {
	activeKey := b.tctx.activeRunKey(b.tctx.ChannelID, b.tctx.TopicID)
	b.eng.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.ApprovalID = ""
		if len(r.ActiveTools) > 0 {
			r.Phase = "tool"
			r.ToolName = r.ActiveTools[0].Name
		} else {
			r.Phase = "thinking"
			r.ToolName = ""
		}
	})
	snap, ok := b.eng.activeRunSnapshot(activeKey)
	if !ok {
		snap = ActiveRun{
			RunID:     cmp.Or(runIDOfEvent(b.tctx.eventID()), activeKey),
			ChannelID: b.tctx.ChannelID,
			TopicID:   b.tctx.TopicID,
			Phase:     "thinking",
		}
	}
	b.eng.publishEvent(StreamEvent{
		Type:      "run.updated",
		RunID:     cmp.Or(snap.RunID, runIDOfEvent(b.tctx.eventID()), activeKey),
		ChannelID: b.tctx.ChannelID,
		TopicID:   b.tctx.TopicID,
		Data:      snap,
	})
}

func (b *codeToolBridge) waitForLiveApproval(ctx context.Context, aprErr *approvalRequiredError, localCtx *toolExecContext, stepKey string) (string, *codeBridgeErr) {
	var pausedTimers []*pausableTimer
	if b.timer != nil {
		b.timer.Pause()
		pausedTimers = append(pausedTimers, b.timer)
	}
	if b.tctx != nil {
		for _, pt := range b.tctx.CodeTimers {
			if pt != nil && pt != b.timer {
				pt.Pause()
				pausedTimers = append(pausedTimers, pt)
			}
		}
	}
	if len(pausedTimers) > 0 {
		defer func() {
			for _, pt := range pausedTimers {
				pt.Resume()
			}
		}()
	}
	curApr := aprErr
	for range maxMCPElicitationAutoRound {
		liveCfg := b.eng.Config()
		if b.eng.canAutoApprovePendingChallengeInScope(liveCfg, curApr, localCtx.BypassHITL, cmp.Or(localCtx.TriggerSource, localCtx.Source), localCtx.ChannelID, localCtx.TopicID, localCtx.UntrustedEvent, localCtx.UntrustedEventSet) {
			autoCtx := *localCtx
			autoCtx.Config = liveCfg
			autoChoice := ""
			if curApr.ToolName == MCPElicitationApprovalTool {
				var ch MCPElicitationChallenge
				if json.Unmarshal([]byte(curApr.ArgsJSON), &ch) == nil {
					autoChoice = PickAutoAllowElicitationChoice(ch.Options)
				}
			}
			resStr, nextApr, execErr := b.executeApprovedChallenge(ctx, Approval{
				ToolName:   curApr.ToolName,
				ServerName: curApr.ServerName,
				ArgsJSON:   cmp.Or(curApr.rawArgsJSON, curApr.ArgsJSON),
			}, codeApprovalDecision{
				Approved: true,
				Choice:   autoChoice,
				Note:     "auto-approved",
			}, &autoCtx)
			if nextApr != nil {
				curApr = nextApr
				continue
			}
			if execErr != nil {
				return "", execErr
			}
			return resStr, nil
		}
		apr, err := b.eng.store.CreateApproval(Approval{
			ChannelID:       b.tctx.ChannelID,
			TopicID:         b.tctx.TopicID,
			RunID:           b.tctx.RunID,
			RunRound:        b.tctx.RunRound,
			CallID:          stepKey,
			ToolName:        curApr.ToolName,
			ServerName:      curApr.ServerName,
			ArgsJSON:        curApr.ArgsJSON,
			Summary:         curApr.Summary,
			RiskLevel:       curApr.RiskLevel,
			HITLReason:      curApr.HITLReason,
			HITLRule:        curApr.HITLRule,
			HITLEffectClass: curApr.EffectClass,
			Scorecard:       curApr.Scorecard,
			UntrustedTurn:   isUntrustedEventTurn(localCtx),
			UntrustedEvents: approvalUntrustedEventsForCtx(localCtx),
		})
		if err != nil {
			return "", &codeBridgeErr{status: http.StatusInternalServerError, code: "approval_error", message: err.Error()}
		}
		if curApr.rawArgsJSON != "" {
			b.eng.rememberPendingOPArgs(apr.ID, curApr.rawArgsJSON)
		}
		dec, wErr := b.awaitSingleApproval(ctx, apr)
		if wErr != nil {
			return "", wErr
		}
		b.recordTrustedApprovalDecision(dec, localCtx)
		resStr, nextApr, execErr := b.executeApprovedChallenge(ctx, apr, dec, localCtx)
		if nextApr != nil {
			curApr = nextApr
			continue
		}
		if execErr != nil {
			return "", execErr
		}
		return resStr, nil
	}
	return "", &codeBridgeErr{status: http.StatusBadGateway, code: "approval_error", message: "too many chained confirmations"}
}

func (b *codeToolBridge) awaitSingleApproval(ctx context.Context, apr Approval) (codeApprovalDecision, *codeBridgeErr) {
	wCh := b.eng.registerCodeApprovalWaiter(apr.ID)
	defer b.eng.unregisterCodeApprovalWaiter(apr.ID)

	timeout := b.codeApprovalTimeout()
	b.emitApprovalPrompt(ctx, apr, timeout)
	defer b.restoreActiveRunAfterApproval()

	aprTimer := time.NewTimer(timeout)
	defer aprTimer.Stop()

	select {
	case dec := <-wCh:
		return dec, nil
	case <-aprTimer.C:
		if updated, err := b.eng.store.DecideApproval(apr.ID, false, "timed out waiting for approval"); err == nil {
			b.eng.publishEvent(StreamEvent{Type: "approval_decided", ChannelID: updated.ChannelID, TopicID: updated.TopicID, Data: updated})
			b.eng.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: updated.ChannelID, TopicID: updated.TopicID})
			b.eng.PublishAttentionUpdated("approval", "", "")
			return codeApprovalDecision{}, &codeBridgeErr{
				status:     http.StatusForbidden,
				code:       "approval_timeout",
				approvalID: apr.ID,
				message:    fmt.Sprintf("approval %s for %s timed out after %ds", apr.ID, apr.ToolName, int(timeout.Seconds())),
			}
		}
		select {
		case dec := <-wCh:
			return dec, nil
		case <-time.After(50 * time.Millisecond):
			return codeApprovalDecision{}, &codeBridgeErr{
				status:     http.StatusForbidden,
				code:       "approval_timeout",
				approvalID: apr.ID,
				message:    fmt.Sprintf("approval %s for %s timed out", apr.ID, apr.ToolName),
			}
		}
	case <-ctx.Done():
		if b.eng != nil && b.eng.isStopping() {
			return codeApprovalDecision{}, &codeBridgeErr{
				status:     http.StatusRequestTimeout,
				code:       "interrupted",
				approvalID: apr.ID,
				message:    fmt.Sprintf("approval %s interrupted by daemon shutdown", apr.ID),
			}
		}
		if updated, err := b.eng.store.DecideApproval(apr.ID, false, "cancelled"); err == nil {
			b.eng.publishEvent(StreamEvent{Type: "approval_decided", ChannelID: updated.ChannelID, TopicID: updated.TopicID, Data: updated})
			b.eng.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: updated.ChannelID, TopicID: updated.TopicID})
			b.eng.PublishAttentionUpdated("approval", "", "")
		}
		return codeApprovalDecision{}, &codeBridgeErr{
			status:     http.StatusRequestTimeout,
			code:       "cancelled",
			approvalID: apr.ID,
			message:    fmt.Sprintf("approval %s cancelled: %v", apr.ID, ctx.Err()),
		}
	}
}

func (b *codeToolBridge) executeApprovedChallenge(
	ctx context.Context,
	apr Approval,
	dec codeApprovalDecision,
	localCtx *toolExecContext,
) (string, *approvalRequiredError, *codeBridgeErr) {
	if !dec.Approved || strings.HasPrefix(strings.ToUpper(dec.Choice), "DENY_") {
		return "", nil, &codeBridgeErr{
			status:     http.StatusForbidden,
			code:       "approval_denied",
			approvalID: apr.ID,
			note:       dec.Note,
			message:    fmt.Sprintf("approval denied by user for %s (%s)", apr.ToolName, cmp.Or(dec.Note, "no note")),
		}
	}
	if apr.ToolName == MCPElicitationApprovalTool {
		return b.executeApprovedMCPElicitation(ctx, apr, dec)
	}
	approvedCtx := *localCtx
	approvedCtx.ApprovedReplay = true
	approvedCtx.ApprovalID = apr.ID
	approvedCtx.ApprovalTicket = dec.ApprovalTicket
	approvedCtx.ApprovalArgsJSON = apr.ArgsJSON
	execArgs := cmp.Or(b.eng.takePendingOPArgs(apr.ID), apr.ArgsJSON)
	res, err := b.eng.executeTool(ctx, ToolCall{
		ID:       apr.ID,
		Type:     "function",
		Function: ToolCallFunction{Name: apr.ToolName, Arguments: execArgs},
	}, &approvedCtx)
	if err != nil {
		if apr.ID != "" {
			b.eng.warnErr("set code approval failed result failed", b.eng.store.SetApprovalResult(apr.ID, "failed", err.Error()), "approval_id", apr.ID)
		}
		return "", nil, &codeBridgeErr{
			status:     http.StatusBadRequest,
			code:       "tool_error",
			approvalID: apr.ID,
			message:    err.Error(),
		}
	}
	if apr.ID != "" {
		b.eng.warnErr("set code approval executed result failed", b.eng.store.SetApprovalResult(apr.ID, "executed", res), "approval_id", apr.ID)
	}
	if apr.ServerName != "" {
		b.eng.activateMCPServers(b.tctx.ChannelID, b.tctx.TopicID, []string{apr.ServerName})
	}
	return res, nil, nil
}

func (b *codeToolBridge) executeApprovedMCPElicitation(ctx context.Context, apr Approval, dec codeApprovalDecision) (string, *approvalRequiredError, *codeBridgeErr) {
	if b.eng.mcp == nil {
		err := errors.New("MCP manager unavailable")
		b.eng.warnErr("set code elicitation failed result failed", b.eng.store.SetApprovalResult(apr.ID, "failed", err.Error()), "approval_id", apr.ID)
		return "", nil, &codeBridgeErr{status: http.StatusServiceUnavailable, code: "tool_error", approvalID: apr.ID, message: err.Error()}
	}
	var challenge MCPElicitationChallenge
	_ = json.Unmarshal([]byte(apr.ArgsJSON), &challenge)
	liveCfg := b.eng.Config()
	res, err := b.eng.completeMCPElicitationApproval(ctx, liveCfg, challenge, dec.Choice, b.eng.effectiveCtxAutoApprove(liveCfg, b.tctx))
	if eligErr, ok := errors.AsType[*MCPElicitationRequiredError](err); ok {
		rawCh, mErr := json.Marshal(eligErr.Challenge)
		if mErr == nil {
			if apr.ID != "" {
				b.eng.warnErr("set code elicitation chained result failed", b.eng.store.SetApprovalResult(apr.ID, "executed", "chained confirmation"), "approval_id", apr.ID)
			}
			return "", newMCPElicitationApprovalError(eligErr.Challenge, rawCh), nil
		}
	}
	if err != nil {
		if apr.ID != "" {
			b.eng.warnErr("set code elicitation failed result failed", b.eng.store.SetApprovalResult(apr.ID, "failed", err.Error()), "approval_id", apr.ID)
		}
		return "", nil, &codeBridgeErr{status: http.StatusBadRequest, code: "tool_error", approvalID: apr.ID, message: err.Error()}
	}
	resJSON, _ := json.Marshal(res)
	resStr := string(resJSON)
	if apr.ID != "" {
		b.eng.warnErr("set code elicitation executed result failed", b.eng.store.SetApprovalResult(apr.ID, "executed", resStr), "approval_id", apr.ID)
	}
	if apr.ServerName != "" {
		b.eng.activateMCPServers(b.tctx.ChannelID, b.tctx.TopicID, []string{apr.ServerName})
	}
	return resStr, nil, nil
}
