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

func effectiveAutoApproveForTurn(cfg Config, turnAutoApprove, slashAutoApprove bool, triggerSource string, untrustedEvent, untrustedEventSet bool) bool {
	if isUntrustedTurn(triggerSource, untrustedEvent, untrustedEventSet) {
		return false
	}
	if cfg.AutoApprove || turnAutoApprove || slashAutoApprove {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(triggerSource), "discord") && cfg.Discord.AutoApprove
}

func (e *Engine) isAgentPermissionAutoApprovable(argsJSON string, tctx *toolExecContext) bool {
	if isUntrustedEventTurn(tctx) {
		return false
	}
	if e == nil || e.deps == nil {
		return false
	}
	var args map[string]any
	if json.Unmarshal([]byte(argsJSON), &args) != nil {
		return false
	}
	target := cmp.Or(strArg(args, "agent_id"), strArg(args, "to"), strArg(args, "session_id"))
	if target == "" {
		return false
	}
	meta, err := inspectAgentMeta(e.deps, target)
	if err != nil {
		return false
	}
	return e.resolveRespondOriginTrust(meta, tctx)
}

func (e *Engine) canAutoApprovePendingChallenge(cfg Config, aprErr *approvalRequiredError, turnAutoApprove bool, triggerSource string) bool {
	return e.canAutoApprovePendingChallengeInScope(cfg, aprErr, turnAutoApprove, triggerSource, "", "", false, false)
}

func (e *Engine) canAutoApprovePendingChallengeInScope(cfg Config, aprErr *approvalRequiredError, turnAutoApprove bool, triggerSource, channelID, topicID string, untrustedEvent, untrustedEventSet bool) bool {
	if aprErr == nil {
		return false
	}
	src := strings.TrimSpace(triggerSource)
	if src == "" || strings.EqualFold(src, "approval") {
		src = "chat"
	}
	evalCtx := &toolExecContext{
		ChannelID:         channelID,
		TopicID:           topicID,
		Source:            src,
		TriggerSource:     triggerSource,
		BypassHITL:        turnAutoApprove,
		UntrustedEvent:    untrustedEvent,
		UntrustedEventSet: untrustedEventSet,
		Config:            cfg,
	}
	dec := e.EvaluateHITL(cfg, evalCtx, aprErr.RiskLevel, aprErr.ToolName)
	if dec.Action != hitlActionAllow {
		return false
	}
	if aprErr.ToolName == MCPElicitationApprovalTool {
		var challenge MCPElicitationChallenge
		if json.Unmarshal([]byte(aprErr.ArgsJSON), &challenge) != nil {
			return false
		}
		return PickAutoAllowElicitationChoice(challenge.Options) != ""
	}
	if strings.EqualFold(strings.TrimSpace(aprErr.RiskLevel), "agent_permission") && dec.Reason == "auto_approve" {
		return e.isAgentPermissionAutoApprovable(aprErr.ArgsJSON, evalCtx)
	}
	return true
}

func (e *Engine) effectiveCtxAutoApprove(cfg Config, tctx *toolExecContext) bool {
	if tctx == nil {
		return cfg.AutoApprove
	}
	if isUntrustedEventTurn(tctx) {
		return false
	}
	return effectiveAutoApproveForTurn(cfg, tctx.BypassHITL, false, cmp.Or(tctx.TriggerSource, tctx.Source), tctx.UntrustedEvent, tctx.UntrustedEventSet)
}

func mergeOriginPayloadHints(payload map[string]any, aliases map[string]string, triggerSource *string, autoApprove *bool) {
	if payload == nil {
		return
	}
	if aa, ok := payload["auto_approve"].(bool); ok && aa {
		*autoApprove = true
	}
	if *triggerSource == "" {
		*triggerSource = cmp.Or(strings.TrimSpace(strArg(payload, "trigger_source")), strings.TrimSpace(strArg(payload, "source")))
	}
	if !*autoApprove {
		content := cmp.Or(strArg(payload, "content"), strArg(payload, "prompt"))
		_, slashAA, _ := parseTurnDirectives(content, aliases)
		*autoApprove = slashAA
	}
}

func (e *Engine) lookupOriginUserMessage(msgID int64) *Message {
	if e == nil || e.store == nil || msgID <= 0 {
		return nil
	}
	msg, err := e.store.GetMessageByID(msgID)
	if err != nil || msg == nil {
		return nil
	}
	if msg.Role == "user" {
		return msg
	}
	if msg.ReplyToID <= 0 {
		return nil
	}
	orig, oErr := e.store.GetMessageByID(msg.ReplyToID)
	if oErr != nil {
		return nil
	}
	return orig
}

func (e *Engine) resolveApprovalOriginContext(apr *Approval, payload map[string]any, cfg Config) (triggerSource string, autoApprove bool) {
	if apr == nil {
		return "", false
	}
	mergeOriginPayloadHints(payload, cfg.Models.Aliases, &triggerSource, &autoApprove)
	if e != nil && e.store != nil && apr.RunID != "" {
		if origPayload, ok := e.store.GetRunOriginPayload(apr.RunID); ok {
			mergeOriginPayloadHints(origPayload, cfg.Models.Aliases, &triggerSource, &autoApprove)
		}
	}
	if triggerSource == "" || !autoApprove {
		if userMsg := e.lookupOriginUserMessage(apr.MessageID); userMsg != nil {
			if triggerSource == "" {
				triggerSource = strings.TrimSpace(userMsg.Source)
			}
			if !autoApprove {
				_, slashAA, _ := parseTurnDirectives(userMsg.Content, cfg.Models.Aliases)
				autoApprove = slashAA
			}
		}
	}
	return triggerSource, autoApprove
}

func (e *Engine) completeMCPElicitationChallenge(ctx context.Context, cfg Config, rawArgs string, bypassHITL bool) (string, error) {
	if e.mcp == nil {
		return "", newErr("MCP manager unavailable", http.StatusServiceUnavailable)
	}
	var challenge MCPElicitationChallenge
	if err := json.Unmarshal([]byte(rawArgs), &challenge); err != nil {
		return "", err
	}
	res, err := e.completeMCPElicitationApproval(ctx, cfg, challenge, "", bypassHITL)
	if err != nil {
		if eligErr, ok := errors.AsType[*MCPElicitationRequiredError](err); ok {
			rawCh, mErr := json.Marshal(eligErr.Challenge)
			if mErr == nil {
				return "", &approvalRequiredError{
					ToolName:    MCPElicitationApprovalTool,
					ServerName:  eligErr.Challenge.ServerName,
					Summary:     cmp.Or(eligErr.Challenge.Title, "Confirm "+eligErr.Challenge.FullToolName),
					RiskLevel:   "mcp_elicitation",
					ArgsJSON:    string(rawCh),
					HITLReason:  "mcp_elicitation",
					HITLRule:    "policy:mcp_elicitation=ask",
					EffectClass: HITLClassExternalEffect,
				}
			}
		}
		return "", err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (e *Engine) tryAutoApproveToolError(ctx context.Context, tc ToolCall, localCtx *toolExecContext, aprErr *approvalRequiredError) (string, bool, error) {
	if e == nil || localCtx == nil || aprErr == nil {
		return "", false, nil
	}
	liveCfg := e.Config()
	if !e.canAutoApprovePendingChallengeInScope(liveCfg, aprErr, localCtx.BypassHITL, cmp.Or(localCtx.TriggerSource, localCtx.Source), localCtx.ChannelID, localCtx.TopicID, localCtx.UntrustedEvent, localCtx.UntrustedEventSet) {
		return "", false, nil
	}
	localCtx.Config = liveCfg
	localCtx.ApprovedReplay = true
	if aprErr.ToolName == MCPElicitationApprovalTool {
		outStr, err := e.completeMCPElicitationChallenge(ctx, liveCfg, aprErr.ArgsJSON, true)
		return outStr, true, err
	}
	outStr, err := e.executeTool(ctx, tc, localCtx)
	return outStr, true, err
}

func (e *Engine) executeAutoApprovedPause(ctx context.Context, liveCfg Config, ch Channel, model string, widgets []WidgetPayload, aprErr *approvalRequiredError, opts turnOptions) error {
	var extraWidgets []WidgetPayload
	extraWidgets = append(extraWidgets, widgets...)
	var res string
	var execErr error
	resumeSource := resolveApprovalResumeSource(opts.TriggerSource)
	toolName := aprErr.ToolName
	argsJSON := cmp.Or(aprErr.ArgsJSON, "{}")
	if aprErr.ToolName == MCPElicitationApprovalTool {
		var challenge MCPElicitationChallenge
		_ = json.Unmarshal([]byte(argsJSON), &challenge)
		if challenge.FullToolName != "" {
			toolName = challenge.FullToolName
			if b, mErr := json.Marshal(cmp.Or[any](challenge.Arguments, map[string]any{})); mErr == nil {
				argsJSON = string(b)
			}
		}
		res, execErr = e.completeMCPElicitationChallenge(ctx, liveCfg, aprErr.ArgsJSON, true)
	} else {
		execArgs := cmp.Or(aprErr.rawArgsJSON, aprErr.ArgsJSON)
		res, execErr = e.executeTool(ctx, ToolCall{
			ID:       cmp.Or(aprErr.CallID, randomHexID("auto")),
			Type:     "function",
			Function: ToolCallFunction{Name: aprErr.ToolName, Arguments: execArgs},
		}, &toolExecContext{
			ChannelID:         ch.ID,
			TopicID:           opts.TopicID,
			Source:            resumeSource,
			TriggerSource:     opts.TriggerSource,
			TriggerActor:      opts.TriggerActor,
			TriggerDigestID:   opts.TriggerDigestID,
			TriggerEventIDs:   opts.TriggerEventIDs,
			Config:            liveCfg,
			BypassHITL:        opts.AutoApprove,
			ApprovedReplay:    true,
			UntrustedEvent:    opts.UntrustedEvent,
			UntrustedEventSet: opts.UntrustedEventSet,
			UntrustedEvents:   opts.UntrustedEvents,
			DisableHostTools:  opts.DisableHostTools,
			Widgets:           &extraWidgets,
		})
	}
	if nestedApr, ok := errors.AsType[*approvalRequiredError](execErr); ok {
		return e.pauseForApprovalLockedFallback(ctx, ch, model, StreamUsage{}, extraWidgets, nestedApr, opts)
	}
	var toolSummary string
	var ephemeral *ephemeralToolResult
	callID := cmp.Or(aprErr.CallID, randomHexID("auto"))
	if execErr != nil {
		toolSummary = fmt.Sprintf("Auto-approved action `%s` failed: %s", toolName, truncateText(execErr.Error(), 600))
	} else {
		shaped := e.formatToolResultForLLM(ch.ID, opts.TopicID, toolName, res)
		toolSummary = fmt.Sprintf("Auto-approved action `%s` executed (%s).", toolName, formatByteSize(int64(len(res))))
		ephemeral = &ephemeralToolResult{
			CallID:   callID,
			ToolName: toolName,
			ArgsJSON: argsJSON,
			Content:  shaped,
		}
	}
	if aprErr.ServerName != "" {
		e.activateMCPServers(ch.ID, opts.TopicID, []string{aprErr.ServerName})
	}
	resumeSkipCallID := cmp.Or(opts.ResumeSkipCallID, aprErr.CallID)
	if opts.ResumeRunID != "" && e.store != nil {
		e.warnErr("resume auto-approved run state failed", e.store.FinishRun(opts.ResumeRunID, RunStatusRunning), "run_id", opts.ResumeRunID)
	}
	return e.runAgentTurn(ctx, liveCfg, ch, resumeSource, toolSummary, model, turnOptions{
		EventID:             opts.EventID,
		TopicID:             opts.TopicID,
		ReplyToID:           opts.ReplyToID,
		AutoApprove:         opts.AutoApprove,
		TriggerSource:       "approval",
		ReplyToDiscord:      opts.ReplyToDiscord || strings.EqualFold(opts.TriggerSource, "discord"),
		TriggerActor:        opts.TriggerActor,
		TriggerDigestID:     opts.TriggerDigestID,
		TriggerEventIDs:     opts.TriggerEventIDs,
		TriggerUserText:     toolSummary,
		EphemeralToolResult: ephemeral,
		InitialWidgets:      extraWidgets,
		ResumeRunID:         opts.ResumeRunID,
		ResumeRunRound:      opts.ResumeRunRound,
		ResumeSkipCallID:    resumeSkipCallID,
		UntrustedEvent:      opts.UntrustedEvent,
		UntrustedEventSet:   opts.UntrustedEventSet,
		UntrustedEvents:     opts.UntrustedEvents,
		DisableHostTools:    opts.DisableHostTools,
	})
}

func (e *Engine) pauseForApproval(ctx context.Context, ch Channel, model string, usage StreamUsage, widgets []WidgetPayload, aprErr *approvalRequiredError, opts turnOptions) error {
	liveCfg := e.Config()
	if opts.ApprovalPolicy != ApprovalPolicyRequireApproval &&
		e.canAutoApprovePendingChallengeInScope(liveCfg, aprErr, opts.AutoApprove, opts.TriggerSource, ch.ID, opts.TopicID, opts.UntrustedEvent, opts.UntrustedEventSet) {
		return e.executeAutoApprovedPause(ctx, liveCfg, ch, model, widgets, aprErr, opts)
	}
	return e.pauseForApprovalLockedFallback(ctx, ch, model, usage, widgets, aprErr, opts)
}

func (e *Engine) pauseForApprovalLockedFallback(ctx context.Context, ch Channel, model string, usage StreamUsage, widgets []WidgetPayload, aprErr *approvalRequiredError, opts turnOptions) error {
	if opts.Visibility == WorkerVisibilitySilent && strings.TrimSpace(opts.TopicID) == "" && e.store != nil {
		title := cmp.Or(strings.TrimSpace(strArg(opts.InboxPayload, "title")), fmt.Sprintf("Worker #%d (%s)", opts.EventID, cmp.Or(opts.TriggerSource, "worker")))
		if created, cErr := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        truncateText(title, 90),
			Status:       TopicStatusOngoing,
			NeedsUser:    true,
		}); cErr == nil {
			opts.TopicID = created.ID
			if opts.PauseRunState != nil {
				opts.PauseRunState.TopicID = created.ID
				opts.PauseRunState.EscalatedTopicID = created.ID
				_ = e.store.SetRunEscalatedTopic(opts.PauseRunState.ID, created.ID)
			}
		}
	}
	msg, apr, err := e.store.PauseRunWithApproval(opts.PauseRunState, Message{
		ChannelID:        ch.ID,
		ContextEpoch:     ch.ContextEpoch,
		TopicID:          opts.TopicID,
		ReplyToID:        opts.ReplyToID,
		Role:             "assistant",
		Content:          "Paused awaiting your approval: " + aprErr.Summary,
		Model:            model,
		PromptTokens:     usage.PromptTokens,
		CachedTokens:     usage.CachedTokens,
		CompletionTokens: usage.CompletionTokens,
		CostUSD:          usage.CostUSD,
		Widgets:          widgets,
	}, Approval{
		ChannelID:       ch.ID,
		TopicID:         opts.TopicID,
		RunID:           opts.ResumeRunID,
		RunRound:        opts.ResumeRunRound,
		CallID:          aprErr.CallID,
		ToolName:        aprErr.ToolName,
		ServerName:      aprErr.ServerName,
		ArgsJSON:        aprErr.ArgsJSON,
		Summary:         aprErr.Summary,
		RiskLevel:       aprErr.RiskLevel,
		HITLReason:      aprErr.HITLReason,
		HITLRule:        aprErr.HITLRule,
		HITLEffectClass: cmp.Or(aprErr.EffectClass, hitlEffectClassForRisk(aprErr.RiskLevel, aprErr.ToolName)),
		Scorecard:       aprErr.Scorecard,
		TriggerSource:   opts.TriggerSource,
		TriggerActor:    opts.TriggerActor,
		TriggerDigestID: opts.TriggerDigestID,
		TriggerEventIDs: opts.TriggerEventIDs,
		UntrustedTurn:   opts.UntrustedEvent,
		UntrustedEvents: approvalUntrustedEventsForTurn(opts),
	})
	if err != nil {
		return err
	}
	trustVerdict := TrustVerdictTrusted
	if opts.UntrustedEvent {
		trustVerdict = TrustVerdictUntrusted
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		Stage:        DecisionStageHITL,
		Outcome:      "hitl_ask",
		ActorType:    ActorTypePolicy,
		ActorID:      apr.HITLRule,
		Reason:       cmp.Or(apr.HITLReason, "approval_required"),
		ApprovalID:   apr.ID,
		DigestID:     apr.TriggerDigestID,
		RawEventID:   firstPositiveInt64(apr.TriggerEventIDs),
		TopicID:      apr.TopicID,
		ChannelID:    apr.ChannelID,
		TrustVerdict: trustVerdict,
		Metadata: map[string]any{
			"tool_name":      apr.ToolName,
			"risk_level":     apr.RiskLevel,
			"effect_class":   apr.HITLEffectClass,
			"trigger_source": apr.TriggerSource,
			"trigger_actor":  apr.TriggerActor,
		},
	})
	if aprErr.rawArgsJSON != "" {
		e.rememberPendingOPArgs(apr.ID, aprErr.rawArgsJSON)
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
			"status":  "paused_approval",
			"message": msg,
		},
	})
	e.publishEvent(StreamEvent{Type: "approval", ChannelID: ch.ID, TopicID: opts.TopicID, Data: apr})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: opts.TopicID})
	e.dispatchApprovalNotification(ctx, ch, apr, opts.TriggerSource, true)
	return nil
}
