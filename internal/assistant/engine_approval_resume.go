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

type codeApprovalDecision struct {
	Approved        bool
	Scope           string
	Choice          string
	Note            string
	ApprovalTicket  string
	TrustEvent      bool
	TrustEventScope string
}

func (e *Engine) rememberPendingOPArgs(aprID, rawArgs string) {
	if e == nil || strings.TrimSpace(aprID) == "" || strings.TrimSpace(rawArgs) == "" {
		return
	}
	e.opMu.Lock()
	if e.pendingOPArgs == nil {
		e.pendingOPArgs = make(map[string]string)
	}
	if len(e.pendingOPArgs) >= 64 {
		clear(e.pendingOPArgs)
	}
	e.pendingOPArgs[aprID] = rawArgs
	e.opMu.Unlock()
}

func (e *Engine) takePendingOPArgs(aprID string) string {
	if e == nil || strings.TrimSpace(aprID) == "" {
		return ""
	}
	e.opMu.Lock()
	raw := e.pendingOPArgs[aprID]
	delete(e.pendingOPArgs, aprID)
	e.opMu.Unlock()
	return raw
}

func (e *Engine) registerCodeApprovalWaiter(approvalID string) <-chan codeApprovalDecision {
	ch := make(chan codeApprovalDecision, 1)
	e.codeAprMu.Lock()
	if e.codeAprWaiters == nil {
		e.codeAprWaiters = make(map[string]chan codeApprovalDecision)
	}
	e.codeAprWaiters[approvalID] = ch
	e.codeAprMu.Unlock()
	return ch
}

func (e *Engine) unregisterCodeApprovalWaiter(approvalID string) {
	e.codeAprMu.Lock()
	delete(e.codeAprWaiters, approvalID)
	e.codeAprMu.Unlock()
}

func (e *Engine) deliverCodeApprovalDecision(approvalID string, dec codeApprovalDecision) bool {
	e.codeAprMu.Lock()
	ch, ok := e.codeAprWaiters[approvalID]
	if ok {
		delete(e.codeAprWaiters, approvalID)
	}
	e.codeAprMu.Unlock()
	if !ok {
		return false
	}
	select {
	case ch <- dec:
	default:
	}
	return true
}

func (e *Engine) cancelPendingApprovals(aprs []Approval, note string) {
	if e == nil || len(aprs) == 0 {
		return
	}
	for _, apr := range aprs {
		e.deliverCodeApprovalDecision(apr.ID, codeApprovalDecision{
			Approved: false,
			Note:     note,
		})
		e.publishEvent(StreamEvent{Type: "approval_decided", ChannelID: apr.ChannelID, TopicID: apr.TopicID, Data: apr})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: apr.ChannelID, TopicID: apr.TopicID})
	}
	e.PublishAttentionUpdated("approval", "", "")
}

func (e *Engine) handleApprovalResume(ctx context.Context, cfg Config, ch Channel, eventID int64, payload map[string]any) error {
	aprID, _ := payload["approval_id"].(string)
	apr, err := e.store.GetApproval(aprID)
	if err != nil {
		return err
	}
	originTrigger, originAA := e.resolveApprovalOriginContext(apr, payload, cfg)
	resumeAutoApprove := originAA || (strings.EqualFold(originTrigger, "discord") && cfg.Discord.AutoApprove)
	topicTitle := ""
	if apr.TopicID != "" {
		if t, err := e.store.GetTopic(apr.TopicID); err == nil && t != nil {
			topicTitle = t.Title
		}
	}
	if updatedRun, ok := e.rekeyActiveRunByEvent(eventID, ch.ID, apr.TopicID, topicTitle, "Approval: "+apr.ToolName, "thinking"); ok {
		e.publishEvent(StreamEvent{
			Type:      "run.updated",
			RunID:     cmp.Or(updatedRun.RunID, runIDOfEvent(eventID)),
			ChannelID: ch.ID,
			TopicID:   apr.TopicID,
			Data:      updatedRun,
		})
	}
	if apr.ToolName == FrontierEscalationTool {
		return e.handleFrontierEscalationResume(ctx, cfg, ch, eventID, apr, payload, resumeAutoApprove)
	}
	if apr.ToolName == MCPElicitationApprovalTool {
		return e.handleMCPElicitationResume(ctx, cfg, ch, eventID, apr, payload, resumeAutoApprove)
	}
	originRunSource := ""
	if apr.RunID != "" && e.store != nil {
		originRunSource = e.store.GetRunOriginSource(apr.RunID)
	}
	bgOrigin := isBackgroundTurnSource(originRunSource)
	resumeSource := resolveApprovalResumeSource(originRunSource)
	approvalTicket, _ := payload["approval_ticket"].(string)
	execArgs := cmp.Or(e.takePendingOPArgs(apr.ID), apr.ArgsJSON)
	toolSummary, widgets, ephemeral := e.resolveStandardApprovalOutcome(ctx, cfg, ch, apr, execArgs, approvalTicket, resumeSource, resumeAutoApprove, bgOrigin)
	e.appendApprovalResultMessage(ch, apr, toolSummary)
	if apr.ServerName != "" {
		e.activateMCPServers(ch.ID, apr.TopicID, []string{apr.ServerName})
	}
	resumeSkipCallID := e.recordCodeApprovalOutcome(apr, ephemeral, toolSummary)
	resumeModel := e.store.GetMessageModel(apr.MessageID)
	resumeUntrusted, resumeUntrustedEvents := approvalResumeUntrustedState(apr, payload)
	return e.runAgentTurn(ctx, cfg, ch, resumeSource, toolSummary, resumeModel, turnOptions{
		EventID:             eventID,
		TopicID:             apr.TopicID,
		ReplyToID:           apr.MessageID,
		AutoApprove:         resumeAutoApprove,
		TriggerSource:       "approval",
		ReplyToDiscord:      strings.EqualFold(originTrigger, "discord"),
		TriggerActor:        ActorTypeUser,
		TriggerDigestID:     apr.TriggerDigestID,
		TriggerEventIDs:     apr.TriggerEventIDs,
		TriggerUserText:     toolSummary,
		EphemeralToolResult: ephemeral,
		InitialWidgets:      widgets,
		ResumeRunID:         apr.RunID,
		ResumeRunRound:      apr.RunRound,
		ResumeSkipCallID:    resumeSkipCallID,
		UntrustedEvent:      resumeUntrusted,
		UntrustedEventSet:   true,
		UntrustedEvents:     resumeUntrustedEvents,
		DisableHostTools:    bgOrigin,
	})
}

func (e *Engine) appendApprovalResultMessage(ch Channel, apr *Approval, toolSummary string) {
	if e == nil || e.store == nil || apr == nil {
		return
	}
	extID := "approval_result:" + apr.ID
	if e.store.HasExternalMessage("approval", extID) {
		return
	}
	_, appErr := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      apr.TopicID,
		ReplyToID:    apr.MessageID,
		Role:         "user",
		Source:       "approval",
		ExternalID:   extID,
		Content:      "[approval_result] " + toolSummary,
	})
	e.warnErr("append approval result message failed", appErr, "channel_id", ch.ID, "approval_id", apr.ID)
}

func (e *Engine) buildExecutedApprovalResult(chID, topicID, callID, toolName, argsJSON, resultJSON string) *ephemeralToolResult {
	shaped := e.formatToolResultForLLM(chID, topicID, toolName, resultJSON)
	return &ephemeralToolResult{
		CallID:   callID,
		ToolName: toolName,
		ArgsJSON: cmp.Or(argsJSON, "{}"),
		Content:  shaped,
	}
}

func (e *Engine) resolveStandardApprovalOutcome(
	ctx context.Context,
	cfg Config,
	ch Channel,
	apr *Approval,
	execArgs, approvalTicket, resumeSource string,
	resumeAutoApprove, bgOrigin bool,
) (string, []WidgetPayload, *ephemeralToolResult) {
	var widgets []WidgetPayload
	switch apr.Status {
	case "approved":
		res, execErr := e.executeTool(ctx, ToolCall{
			ID:       apr.ID,
			Type:     "function",
			Function: ToolCallFunction{Name: apr.ToolName, Arguments: execArgs},
		}, &toolExecContext{
			ChannelID:        ch.ID,
			TopicID:          apr.TopicID,
			Source:           resumeSource,
			TriggerSource:    "approval",
			TriggerActor:     ActorTypeUser,
			TriggerDigestID:  apr.TriggerDigestID,
			TriggerEventIDs:  apr.TriggerEventIDs,
			Config:           cfg,
			BypassHITL:       resumeAutoApprove,
			ApprovedReplay:   true,
			DisableHostTools: bgOrigin,
			ApprovalID:       apr.ID,
			ApprovalTicket:   approvalTicket,
			ApprovalArgsJSON: execArgs,
			Widgets:          &widgets,
		})
		if execErr != nil {
			e.warnErr("set approval result failed", e.store.SetApprovalResult(apr.ID, "failed", execErr.Error()), "approval_id", apr.ID)
			return fmt.Sprintf("Approved action `%s` failed: %s", apr.ToolName, truncateText(execErr.Error(), 600)), widgets, nil
		}
		e.warnErr("set approval result executed failed", e.store.SetApprovalResult(apr.ID, "executed", res), "approval_id", apr.ID)
		eph := e.buildExecutedApprovalResult(ch.ID, apr.TopicID, apr.ID, apr.ToolName, apr.ArgsJSON, res)
		return fmt.Sprintf("Approved action `%s` executed (%s; approval %s).", apr.ToolName, formatByteSize(int64(len(res))), apr.ID), widgets, eph
	case "executed":
		eph := e.buildExecutedApprovalResult(ch.ID, apr.TopicID, apr.ID, apr.ToolName, apr.ArgsJSON, apr.ResultJSON)
		return fmt.Sprintf("Approved action `%s` executed (%s; approval %s).", apr.ToolName, formatByteSize(int64(len(apr.ResultJSON))), apr.ID), nil, eph
	case "failed":
		return fmt.Sprintf("Approved action `%s` failed: %s", apr.ToolName, truncateText(apr.ResultJSON, 600)), nil, nil
	default:
		return fmt.Sprintf("Action `%s` was denied by user (%s).", apr.ToolName, cmp.Or(apr.DecisionNote, "no note")), nil, nil
	}
}

func (e *Engine) completeMCPElicitationApproval(ctx context.Context, cfg Config, challenge MCPElicitationChallenge, choice string, bypassHITL bool) (any, error) {
	selected := cmp.Or(choice, PickAutoAllowElicitationChoice(challenge.Options))
	if selected == "" {
		return nil, newErr(fmt.Sprintf("no allow choice available for %s", challenge.FullToolName), http.StatusBadRequest)
	}
	res, err := e.mcp.CallToolWithElicitation(ctx, challenge.FullToolName, challenge.Arguments, challenge.RequestState, BuildMCPElicitationResponses(challenge.RequestKey, challenge.FieldName, "accept", selected))
	if cfg.AutoApprove || bypassHITL {
		for range maxMCPElicitationAutoRound - 1 {
			eligErr, ok := errors.AsType[*MCPElicitationRequiredError](err)
			if !ok {
				break
			}
			next := PickAutoAllowElicitationChoice(eligErr.Challenge.Options)
			if next == "" {
				break
			}
			res, err = e.mcp.CallToolWithElicitation(ctx, eligErr.Challenge.FullToolName, eligErr.Challenge.Arguments, eligErr.Challenge.RequestState, BuildMCPElicitationResponses(eligErr.Challenge.RequestKey, eligErr.Challenge.FieldName, "accept", next))
		}
	}
	return res, err
}

func (e *Engine) handleMCPElicitationResume(ctx context.Context, cfg Config, ch Channel, eventID int64, apr *Approval, payload map[string]any, resumeAutoApprove bool) error {
	var challenge MCPElicitationChallenge
	_ = json.Unmarshal([]byte(apr.ArgsJSON), &challenge)
	choice := strings.TrimSpace(strArg(payload, "choice"))
	if choice == "" {
		if after, ok := strings.CutPrefix(strings.TrimSpace(apr.DecisionNote), "choice:"); ok {
			choice = strings.TrimSpace(after)
		}
	}
	resumeModel := e.store.GetMessageModel(apr.MessageID)
	originRunSource := ""
	if apr.RunID != "" && e.store != nil {
		originRunSource = e.store.GetRunOriginSource(apr.RunID)
	}
	bgOrigin := isBackgroundTurnSource(originRunSource)
	resumeSource := resolveApprovalResumeSource(originRunSource)
	toolLabel := cmp.Or(challenge.FullToolName, apr.ToolName)
	var toolSummary string
	var ephemeral *ephemeralToolResult

	resumeUntrusted, resumeUntrustedEvents := approvalResumeUntrustedState(apr, payload)
	switch {
	case apr.Status == "executed":
		if apr.ResultJSON == "chained confirmation" && apr.RunID != "" && e.store != nil {
			if pendingAprs, pErr := e.store.ListPendingApprovalsForRun(apr.RunID, apr.RunRound); pErr == nil && len(pendingAprs) > 0 {
				return nil
			}
		}
		argsJSON, _ := json.Marshal(cmp.Or[any](challenge.Arguments, map[string]any{}))
		ephemeral = e.buildExecutedApprovalResult(ch.ID, apr.TopicID, apr.ID, toolLabel, string(argsJSON), apr.ResultJSON)
		toolSummary = fmt.Sprintf("Confirmed action `%s` executed (%s; approval %s).", toolLabel, formatByteSize(int64(len(apr.ResultJSON))), apr.ID)
	case apr.Status == "failed":
		toolSummary = fmt.Sprintf("Confirmed action `%s` failed: %s", toolLabel, truncateText(apr.ResultJSON, 600))
	case apr.Status == "approved" && !strings.HasPrefix(strings.ToUpper(choice), "DENY_"):
		chainedPause, summary, eph, chainErr := e.executeApprovedMCPElicitationResume(ctx, cfg, ch, eventID, apr, challenge, choice, resumeModel, resumeAutoApprove, bgOrigin, resumeUntrusted, resumeUntrustedEvents)
		if chainedPause {
			return chainErr
		}
		toolSummary, ephemeral = summary, eph
	default:
		e.cancelDeniedMCPElicitation(ctx, challenge, choice)
		toolSummary = fmt.Sprintf("Action `%s` was denied by user (%s).", toolLabel, cmp.Or(apr.DecisionNote, choice, "declined"))
	}

	e.appendApprovalResultMessage(ch, apr, toolSummary)
	if srvName := cmp.Or(challenge.ServerName, apr.ServerName); srvName != "" {
		e.activateMCPServers(ch.ID, apr.TopicID, []string{srvName})
	}
	resumeSkipCallID := e.recordCodeApprovalOutcome(apr, ephemeral, toolSummary)
	return e.runAgentTurn(ctx, cfg, ch, resumeSource, toolSummary, resumeModel, turnOptions{
		EventID:             eventID,
		TopicID:             apr.TopicID,
		ReplyToID:           apr.MessageID,
		AutoApprove:         resumeAutoApprove,
		TriggerSource:       "approval",
		ReplyToDiscord:      strings.EqualFold(originRunSource, "discord") || strings.EqualFold(apr.TriggerSource, "discord"),
		TriggerActor:        ActorTypeUser,
		TriggerDigestID:     apr.TriggerDigestID,
		TriggerEventIDs:     apr.TriggerEventIDs,
		TriggerUserText:     toolSummary,
		EphemeralToolResult: ephemeral,
		ResumeRunID:         apr.RunID,
		ResumeRunRound:      apr.RunRound,
		ResumeSkipCallID:    resumeSkipCallID,
		UntrustedEvent:      resumeUntrusted,
		UntrustedEventSet:   true,
		UntrustedEvents:     resumeUntrustedEvents,
		DisableHostTools:    bgOrigin,
	})
}

func (e *Engine) executeApprovedMCPElicitationResume(
	ctx context.Context,
	cfg Config,
	ch Channel,
	eventID int64,
	apr *Approval,
	challenge MCPElicitationChallenge,
	choice, resumeModel string,
	resumeAutoApprove, bgOrigin, resumeUntrusted bool,
	resumeUntrustedEvents []UntrustedEventRef,
) (bool, string, *ephemeralToolResult, error) {
	toolLabel := cmp.Or(challenge.FullToolName, apr.ToolName)
	if e.mcp == nil {
		err := errors.New("MCP manager unavailable")
		e.warnErr("set approval result failed", e.store.SetApprovalResult(apr.ID, "failed", err.Error()), "approval_id", apr.ID)
		return false, fmt.Sprintf("Confirmed action `%s` failed: %s", toolLabel, err.Error()), nil, nil
	}
	res, execErr := e.completeMCPElicitationApproval(ctx, cfg, challenge, choice, resumeAutoApprove)
	if eligErr, ok := errors.AsType[*MCPElicitationRequiredError](execErr); ok {
		rawCh, mErr := json.Marshal(eligErr.Challenge)
		if mErr == nil {
			e.warnErr("set approval result chained failed", e.store.SetApprovalResult(apr.ID, "executed", "chained confirmation"), "approval_id", apr.ID)
			return true, "", nil, e.pauseForApproval(ctx, ch, resumeModel, StreamUsage{}, nil, &approvalRequiredError{
				ToolName:    MCPElicitationApprovalTool,
				ServerName:  eligErr.Challenge.ServerName,
				Summary:     cmp.Or(eligErr.Challenge.Title, "Confirm "+eligErr.Challenge.FullToolName),
				RiskLevel:   "mcp_elicitation",
				ArgsJSON:    string(rawCh),
				CallID:      apr.CallID,
				HITLReason:  "mcp_elicitation",
				HITLRule:    "policy:mcp_elicitation=ask",
				EffectClass: HITLClassExternalEffect,
			}, turnOptions{
				EventID:           eventID,
				TopicID:           apr.TopicID,
				ReplyToID:         apr.MessageID,
				AutoApprove:       resumeAutoApprove,
				TriggerSource:     "approval",
				TriggerActor:      ActorTypeUser,
				TriggerDigestID:   apr.TriggerDigestID,
				TriggerEventIDs:   apr.TriggerEventIDs,
				ResumeRunID:       apr.RunID,
				ResumeRunRound:    apr.RunRound,
				ResumeSkipCallID:  apr.CallID,
				UntrustedEvent:    resumeUntrusted,
				UntrustedEventSet: true,
				UntrustedEvents:   resumeUntrustedEvents,
				DisableHostTools:  bgOrigin,
			})
		}
	}
	if execErr != nil {
		e.warnErr("set approval result failed", e.store.SetApprovalResult(apr.ID, "failed", execErr.Error()), "approval_id", apr.ID)
		return false, fmt.Sprintf("Confirmed action `%s` failed: %s", toolLabel, truncateText(execErr.Error(), 600)), nil, nil
	}
	resJSON, _ := json.Marshal(res)
	resStr := string(resJSON)
	e.warnErr("set approval result executed failed", e.store.SetApprovalResult(apr.ID, "executed", resStr), "approval_id", apr.ID)
	argsJSON, _ := json.Marshal(cmp.Or[any](challenge.Arguments, map[string]any{}))
	eph := e.buildExecutedApprovalResult(ch.ID, apr.TopicID, apr.ID, challenge.FullToolName, string(argsJSON), resStr)
	summary := fmt.Sprintf("Confirmed action `%s` executed (%s; approval %s).", toolLabel, formatByteSize(int64(len(resStr))), apr.ID)
	return false, summary, eph, nil
}

func (e *Engine) cancelDeniedMCPElicitation(ctx context.Context, challenge MCPElicitationChallenge, choice string) {
	if e.mcp == nil || challenge.FullToolName == "" || challenge.RequestState == "" {
		return
	}
	denyAction, denyVal := "cancel", ""
	if strings.HasPrefix(strings.ToUpper(choice), "DENY_") {
		denyAction, denyVal = "accept", choice
	} else {
		for _, opt := range challenge.Options {
			if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(opt.Value)), "DENY_") {
				denyAction, denyVal = "accept", opt.Value
				break
			}
		}
	}
	dCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, _ = e.mcp.CallToolWithElicitation(dCtx, challenge.FullToolName, challenge.Arguments, challenge.RequestState, BuildMCPElicitationResponses(challenge.RequestKey, challenge.FieldName, denyAction, denyVal))
	cancel()
}

func (e *Engine) handleFrontierEscalationResume(ctx context.Context, cfg Config, ch Channel, eventID int64, apr *Approval, payload map[string]any, resumeAutoApprove bool) error {
	var args frontierEscalationArgs
	_ = json.Unmarshal([]byte(apr.ArgsJSON), &args)
	fallback := cmp.Or(args.FallbackModel, concreteDefaultChat(cfg))
	scope, _ := payload["scope"].(string)
	isTopic := strings.EqualFold(scope, "topic") || strings.Contains(apr.DecisionNote, "scope:topic")
	frontierModel := cmp.Or(args.FrontierModel, cfg.Models.Frontier)
	resumeUntrusted, resumeUntrustedEvents := approvalResumeUntrustedState(apr, payload)

	switch apr.Status {
	case "approved":
		if isTopic {
			exp := formatTimerUTC(time.Now().Add(time.Duration(cfg.Routing.GrantIdleMinutes) * time.Minute))
			_, grantErr := e.store.UpsertFrontierGrant(FrontierGrant{
				ChannelID:    ch.ID,
				TopicID:      apr.TopicID,
				ContextEpoch: ch.ContextEpoch,
				TopicSummary: cmp.Or(args.TopicHint, truncateText(args.OriginalPrompt, 160)),
				TurnsUsed:    0,
				MaxTurns:     cfg.Routing.GrantMaxTurns,
				CostUSD:      0,
				MaxCostUSD:   cfg.Routing.GrantMaxCostUSD,
				ExpiresAt:    exp,
			})
			e.warnErr("upsert frontier grant failed", grantErr, "channel_id", ch.ID, "topic_id", apr.TopicID)
			e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: ch.ID, TopicID: apr.TopicID})
		}
		e.warnErr("set frontier approval result failed", e.store.SetApprovalResult(apr.ID, "executed", "Approved model: "+frontierModel), "approval_id", apr.ID)
	case "executed":
		// Already activated before crash; resume directly on the approved frontier model.
	default:
		return e.runAgentTurn(ctx, cfg, ch, "chat", args.OriginalPrompt, fallback, turnOptions{
			EventID:           eventID,
			TopicID:           apr.TopicID,
			ReplyToID:         apr.MessageID,
			AutoApprove:       resumeAutoApprove,
			TriggerSource:     "approval",
			TriggerUserText:   args.OriginalPrompt,
			UntrustedEvent:    resumeUntrusted,
			UntrustedEventSet: true,
			UntrustedEvents:   resumeUntrustedEvents,
		})
	}
	return e.runAgentTurn(ctx, cfg, ch, "chat", args.OriginalPrompt, frontierModel, turnOptions{
		EventID:           eventID,
		TopicID:           apr.TopicID,
		ReplyToID:         apr.MessageID,
		TrackGrant:        isTopic,
		AutoApprove:       resumeAutoApprove,
		TriggerSource:     "approval",
		TriggerActor:      ActorTypeUser,
		TriggerDigestID:   apr.TriggerDigestID,
		TriggerEventIDs:   apr.TriggerEventIDs,
		TriggerUserText:   args.OriginalPrompt,
		UntrustedEvent:    resumeUntrusted,
		UntrustedEventSet: true,
		UntrustedEvents:   resumeUntrustedEvents,
	})
}
