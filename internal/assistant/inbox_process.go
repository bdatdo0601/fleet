package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"
)

func resolveInboxTriggerActor(source string, payload map[string]any) string {
	if trigActor := strArg(payload, "trigger_actor"); trigActor != "" {
		return trigActor
	}
	switch {
	case strArg(payload, "triage_seed_digest_id") != "":
		return ActorTypeUser
	case source == "chat":
		return ActorTypeUser
	default:
		return ActorTypeSystem
	}
}

func (e *Engine) resolveInboxPromptAndMessage(
	ctx context.Context,
	cfg Config,
	ch Channel,
	ev InboxEvent,
	payload map[string]any,
) (topicID, userText, ephemeralUserPrompt string, msgID int64, referencedIDs []string, precomputedFrontierProb *float64, err error) {
	userText = cmp.Or(strArg(payload, "content"), strArg(payload, "prompt"))
	spec := ParseInboxWorkerSpec(ev, payload)
	if ev.Source == "chat" {
		userText = e.autoTranscribeAttachments(ctx, cfg, ch, payload, userText)
	}
	msgID = int64Arg(payload, "message_id")
	referencedIDs = extractFileIDsFromPayloadKey(payload, "referenced_topic_ids")

	if spec.Visibility == WorkerVisibilitySilent {
		topicID = strings.TrimSpace(ev.TopicID)
		if strings.TrimSpace(userText) != "" {
			ephemeralUserPrompt = userText
		}
		return topicID, userText, ephemeralUserPrompt, msgID, referencedIDs, nil, nil
	}

	topicID, err = e.resolveTurnTopicAndLock(ctx, cfg, ch, ev, payload, userText, msgID)
	if err != nil {
		return "", "", "", 0, nil, nil, err
	}
	if raw, ok := payload["precomputed_frontier_prob"].(float64); ok && raw >= 0 && raw <= 1 {
		p := raw
		precomputedFrontierProb = &p
	}
	if topicID != "" {
		e.bindTopicConversationContextsFromPayload(topicID, payload)
		e.bindTopicOpsContextsFromPayload(topicID, payload)
	}
	if ev.Source == "chat" && msgID > 0 && len(referencedIDs) > 0 {
		e.attachTopicRefsWidget(ch.ID, msgID, referencedIDs)
	}
	if isSilentTurnSource(ev.Source) {
		if strings.TrimSpace(userText) != "" {
			ephemeralUserPrompt = fmt.Sprintf("[%s] %s", ev.Source, userText)
		}
	} else if nonChatID := e.appendNonChatInboxMessage(ch, topicID, ev.Source, userText, ev.ID); nonChatID > 0 {
		msgID = nonChatID
	}
	return topicID, userText, ephemeralUserPrompt, msgID, referencedIDs, precomputedFrontierProb, nil
}

func (e *Engine) lookupInboxResumeRunID(source string, ch Channel, topicID, userText string) string {
	if source != "chat" || !isContinueAfterLimitPrompt(userText) || e.store == nil {
		return ""
	}
	paused, err := e.store.GetLatestPausedLimitRun(ch.ID, topicID, ch.ContextEpoch)
	if err != nil || paused == nil {
		return ""
	}
	return paused.ID
}

func (e *Engine) processInboxEvent(ctx context.Context, ev InboxEvent) error {
	cfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cfg.APIKey) == "" && !cfg.LocalLLM.Enabled {
		return newErr("assistant API key is not configured", http.StatusBadRequest)
	}
	ch, err := e.store.GetChannel(ev.ChannelID)
	if err != nil {
		return err
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(ev.PayloadJSON), &payload)
	if payload == nil {
		payload = make(map[string]any)
	}
	if ev.Source == "approval" {
		return e.handleApprovalResume(ctx, cfg, *ch, ev.ID, payload)
	}
	spec := ParseInboxWorkerSpec(ev, payload)
	topicID, userText, ephemeralUserPrompt, msgID, referencedIDs, precomputedFrontierProb, err := e.resolveInboxPromptAndMessage(ctx, cfg, *ch, ev, payload)
	if err != nil {
		return err
	}
	replyToID := int64Arg(payload, "reply_to_id")
	sandboxMode, _ := normalizeSandboxMode(strArg(payload, "sandbox_mode"))
	useGrant, _ := payload["use_grant"].(bool)
	autoApprove, _ := payload["auto_approve"].(bool)
	notifyOnDone, _ := payload["notify_on_done"].(bool)
	criticalAlert, _ := payload["critical_system_alert"].(bool)
	clientCtx := extractClientContextFromPayload(payload)
	if ev.Source == "chat" {
		clientCtx = e.enrichClientContext(ctx, clientCtx)
	}
	untrustedEv, untrustedEvSet := payload["untrusted_event"].(bool)
	effectivePolicy := spec.ApprovalPolicy
	if topicID != "" && e.store != nil {
		if top, tErr := e.store.GetTopic(topicID); tErr == nil && top != nil && top.ApprovalPolicy != "" {
			effectivePolicy = NormalizeApprovalPolicy(top.ApprovalPolicy)
		}
	}
	if effectivePolicy == ApprovalPolicyAuto && (!untrustedEvSet || !untrustedEv) {
		autoApprove = true
	} else if effectivePolicy == ApprovalPolicyRequireApproval {
		autoApprove = false
	}
	return e.runAgentTurn(ctx, cfg, *ch, ev.Source, userText, ev.ModelOverride, turnOptions{
		EventID:                 ev.ID,
		TopicID:                 topicID,
		ReplyToID:               cmp.Or(replyToID, msgID),
		UserMessageID:           msgID,
		ReferencedTopicIDs:      referencedIDs,
		PrecomputedFrontierProb: precomputedFrontierProb,
		RetryReplaceMsgID:       int64Arg(payload, "retry_replace_msg_id"),
		TrackGrant:              useGrant,
		AutoApprove:             autoApprove,
		SandboxMode:             sandboxMode,
		NotifyOnDone:            notifyOnDone,
		TriggerSource:           cmp.Or(strArg(payload, "trigger_source"), strArg(payload, "source"), ev.Source),
		TriggerActor:            resolveInboxTriggerActor(ev.Source, payload),
		TriggerDigestID:         cmp.Or(strArg(payload, "trigger_digest_id"), strArg(payload, "triage_seed_digest_id")),
		TriggerEventIDs:         extractTriggerEventIDsFromPayload(payload),
		EventType:               strArg(payload, "event_type"),
		TriggerUserText:         userText,
		ProactiveDecision:       strArg(payload, "decision"),
		CriticalSystemAlert:     criticalAlert,
		ReassignCount:           intArg(payload, "reassign_count", 0),
		InboxPayload:            maps.Clone(payload),
		TurnStartedAt:           time.Now(),
		ReplyToExternalID:       strArg(payload, "external_id"),
		EphemeralUserPrompt:     ephemeralUserPrompt,
		ClientContext:           clientCtx,
		ResumeRunID:             e.lookupInboxResumeRunID(ev.Source, *ch, topicID, userText),
		UntrustedEvent:          untrustedEv,
		UntrustedEventSet:       untrustedEvSet,
		UntrustedEvents:         extractUntrustedEventRefsFromPayload(payload),
		Lane:                    spec.Lane,
		Visibility:              spec.Visibility,
		ApprovalPolicy:          effectivePolicy,
		RequiredTool:            spec.RequiredTool,
		TargetDigestIDs:         spec.TargetDigestIDs,
		EscalateOnBlock:         spec.EscalateOnBlock,
	})
}
