package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func (e *Engine) tryDeterministicConversationClose(ctx context.Context, top Topic, binding TopicBinding, _ events.Event, conv conversationPayload, evTS string) bool {
	isRootOrThread := evTS != "" && (evTS == binding.RootTS || (binding.ThreadTS != "" && evTS == binding.ThreadTS))
	if !isRootOrThread {
		return false
	}
	provLabel := cmp.Or(strings.TrimSpace(binding.Provider), "external")
	var note string
	switch {
	case conv.Signal == "message_deleted":
		note = fmt.Sprintf("Auto-resolved: triggering %s message was deleted.", provLabel)
	case conv.Signal == "reaction" && conv.IsResolution && conv.IsSelf:
		emoji := cmp.Or(conv.Reaction, "white_check_mark")
		note = fmt.Sprintf("Auto-resolved from %s `:%s:` reaction.", provLabel, emoji)
	default:
		return false
	}
	done := TopicStatusDone
	if _, err := e.UpdateChannelTopic(ctx, top.ID, TopicPatch{Status: &done}); err == nil {
		e.appendSilentTopicResolutionNote(top, note)
	}
	return true
}

func convSplitMatch(val, target string, pTarget, pNoUser, pStill, pAmbig float64) bool {
	if val != target || pAmbig >= convAmbiguousProb {
		return false
	}
	return pTarget >= convResolveMinProb || (pTarget >= 0.45 && pNoUser >= 0.72 && pStill < 0.20)
}

func (e *Engine) clearConversationSelfAttention(ctx context.Context, top Topic, note string) {
	if top.NeedsUser {
		cleared := false
		if _, err := e.UpdateChannelTopic(ctx, top.ID, TopicPatch{NeedsUser: &cleared}); err == nil {
			e.appendSilentTopicResolutionNote(top, note)
			e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "topic", "topic_id": top.ID}})
		}
	}
}

func (e *Engine) applyConversationSystem1Decision(
	ctx context.Context,
	top Topic,
	binding TopicBinding,
	ev events.Event,
	conv conversationPayload,
	snap conversationReadSnapshot,
	ans DecisionAnswer,
) string {
	val := strings.ToLower(strings.TrimSpace(ans.Value))
	pResolved := ans.Prob("resolved")
	pWaiting := ans.Prob("waiting_other")
	pStill := ans.Prob("still_needs_user")
	pAmbig := ans.Prob("ambiguous")
	pNoUser := pResolved + pWaiting
	topProb := max(pResolved, pWaiting, pStill, pAmbig)
	provLabel := cmp.Or(binding.Provider, "external")

	switch {
	case convSplitMatch(val, "resolved", pResolved, pNoUser, pStill, pAmbig):
		done := TopicStatusDone
		if _, err := e.UpdateChannelTopic(ctx, top.ID, TopicPatch{Status: &done}); err == nil {
			e.appendSilentTopicResolutionNote(top, fmt.Sprintf("Auto-resolved from %s: %s", provLabel, cmp.Or(truncateText(ev.Summary, 140), "thread activity")))
			e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "topic", "topic_id": top.ID}})
		}
		return "resolved"

	case convSplitMatch(val, "waiting_other", pWaiting, pNoUser, pStill, pAmbig):
		e.clearConversationSelfAttention(ctx, top, fmt.Sprintf("Auto-cleared attention — waiting on reply in %s.", provLabel))
		return "waiting_other"

	case val == "still_needs_user" && pStill >= convStillNeedsMinProb && pAmbig < convAmbiguousProb:
		if !top.NeedsUser && !conv.IsSelf {
			needsUser := true
			_, _ = e.UpdateChannelTopic(ctx, top.ID, TopicPatch{NeedsUser: &needsUser})
		}
		return "still_needs_user"

	default:
		if conv.IsSelf {
			e.clearConversationSelfAttention(ctx, top, fmt.Sprintf("Auto-cleared attention after your reply in %s.", provLabel))
			return "waiting_other"
		}
		if !top.NeedsUser {
			needsUser := true
			_, _ = e.UpdateChannelTopic(ctx, top.ID, TopicPatch{NeedsUser: &needsUser})
		}
		if ev.Source == "conversation_reconcile" {
			e.emitConversationReconcileAmbiguityEvent(ctx, top, binding, ev, snap, val, pAmbig, topProb)
		} else {
			e.enqueueConversationAmbiguityEscalation(ctx, top, binding, ev, snap, val, pAmbig, topProb)
		}
		return "escalated"
	}
}

func (e *Engine) hasVerifiedConversationSource(ev events.Event, conv conversationPayload) bool {
	if strings.TrimSpace(strVal(ev.Payload["origin_plugin"])) == "" ||
		strings.TrimSpace(strVal(ev.Payload["stream_source"])) == "" {
		return false
	}
	return e.pluginConversationReadTool(conv.Provider) != ""
}

func (e *Engine) reconcileConversationTopicOnEvent(ctx context.Context, ev events.Event) {
	if e == nil || e.store == nil || ev.Type == "conversation.reconcile_ambiguous" {
		return
	}
	conv, ok := extractConversationPayload(ev)
	if !ok || conv.ChannelID == "" || conv.IsDelegation || conv.Unmapped || conv.Signal == "reconcile_ambiguous" {
		return
	}
	if !e.hasVerifiedConversationSource(ev, conv) {
		return
	}
	matches, err := e.store.FindOngoingTopicsByConversation(conv.Provider, conv.Account, conv.ChannelID, conv.ThreadID, conv.RootID)
	if err != nil || len(matches) == 0 {
		return
	}
	for _, b := range matches {
		e.evaluateConversationTopicResolution(ctx, b, ev, conversationReadSnapshot{})
	}
}

func (e *Engine) evaluateConversationTopicResolution(ctx context.Context, binding TopicBinding, ev events.Event, snap conversationReadSnapshot) {
	if e == nil || e.store == nil || strings.TrimSpace(binding.TopicID) == "" {
		return
	}
	top, err := e.store.GetTopic(binding.TopicID)
	if err != nil || top == nil || top.Status != TopicStatusOngoing {
		return
	}

	conv, _ := extractConversationPayload(ev)
	evTS := strings.TrimSpace(conv.MessageID)
	latestTS := latestConversationMessageTS(snap, evTS)
	if e.tryDeterministicConversationClose(ctx, *top, binding, ev, conv, evTS) {
		e.updateConversationBindingLastTS(binding, latestTS)
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "topic", "topic_id": top.ID}})
		return
	}

	if len(snap.Messages) == 0 {
		snap = e.fetchConversationSnapshot(ctx, binding)
		latestTS = latestConversationMessageTS(snap, latestTS)
	}

	isSelf := conv.IsSelf
	provLabel := cmp.Or(binding.Provider, "external")
	rtCfg, rErr := e.resolveRuntimeConfig(ctx)
	if rErr != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) {
		e.updateConversationBindingLastTS(binding, latestTS)
		if isSelf {
			e.clearConversationSelfAttention(ctx, *top, fmt.Sprintf("Auto-cleared attention after your reply in %s.", provLabel))
		}
		return
	}

	state := e.buildConversationResolutionState(*top, binding, ev, conv, snap)
	questions := []DecisionQuestion{{
		ID:   "resolution",
		Type: "choice",
		Instructions: "Decide the status of this tracked assistant topic given the latest external conversation activity and messages. " +
			"Pick one: resolved (handled, answered, confirmed done, or completed), " +
			"waiting_other (the user replied or handed off and is now waiting on someone else), " +
			"still_needs_user (the user's action or reply is still needed), " +
			"or ambiguous (unclear whether resolved, mixed signals, or unsure if an unthreaded channel message refers to this topic).",
		Criteria: map[string]string{
			"resolved":         "Issue or request is clearly answered, completed, merged, or closed (including confirmation or checkmark reactions)",
			"waiting_other":    "User replied asking a question or delegating and is now waiting on another person",
			"still_needs_user": "User action, decision, or reply is still clearly needed",
			"ambiguous":        "Unclear whether resolved, conflicting signals, or unsure if an unthreaded message matches this topic",
		},
	}}
	tCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
		Lane:      "background",
		Module:    "conversation_context",
		Stream:    "conversation_context.thread_status",
		ChannelID: top.ChannelID,
		TopicID:   top.ID,
	})
	ansMap, dErr := e.llm.DecideState(tCtx, rtCfg, state, questions)
	if dErr != nil {
		e.updateConversationBindingLastTS(binding, latestTS)
		if isSelf {
			e.clearConversationSelfAttention(ctx, *top, fmt.Sprintf("Auto-cleared attention after your reply in %s.", provLabel))
		}
		return
	}

	_ = e.applyConversationSystem1Decision(ctx, *top, binding, ev, conv, snap, ansMap["resolution"])
	e.updateConversationBindingLastTS(binding, latestTS)
}

func (e *Engine) buildConversationResolutionState(top Topic, binding TopicBinding, ev events.Event, conv conversationPayload, snap conversationReadSnapshot) map[string]any {
	msgs, _ := e.store.ListMessagesByTopic(top.ChannelID, top.ID, 4)
	topicMsgs := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == "user" || m.Role == "assistant" {
			topicMsgs = append(topicMsgs, m.Role+": "+truncateText(formatMessageContentForLLM(m), 200))
		}
	}

	extMsgs := make([]map[string]any, 0, min(len(snap.Messages), 10))
	start := max(0, len(snap.Messages)-10)
	for _, m := range snap.Messages[start:] {
		entry := map[string]any{
			"author": cmp.Or(m.AuthorName, m.User),
			"ts":     m.TS,
			"text":   truncateText(m.Text, 240),
		}
		if m.ThreadTS != "" {
			entry["thread_ts"] = m.ThreadTS
		}
		if len(m.Reactions) > 0 {
			var reacts []string
			for _, r := range m.Reactions {
				reacts = append(reacts, fmt.Sprintf("%s(%d)", r.Name, r.Count))
			}
			entry["reactions"] = reacts
		}
		extMsgs = append(extMsgs, entry)
	}

	state := map[string]any{
		"topic_id":              top.ID,
		"topic_slug":            top.Slug,
		"topic_title":           top.Title,
		"topic_summary":         truncateText(top.Summary, 240),
		"topic_needs_user":      top.NeedsUser,
		"topic_recent_messages": topicMsgs,
		"binding": map[string]any{
			"provider":     binding.Provider,
			"account":      binding.Account,
			"channel_id":   binding.ChannelID,
			"channel_type": binding.ChannelType,
			"thread_ts":    binding.ThreadTS,
			"root_ts":      binding.RootTS,
		},
		"latest_conversation_event": map[string]any{
			"type":     ev.Type,
			"actor":    ev.Actor,
			"signal":   conv.Signal,
			"self":     conv.IsSelf,
			"reaction": conv.Reaction,
			"ts":       conv.MessageID,
			"summary":  truncateText(ev.Summary, 240),
		},
		"conversation_messages": extMsgs,
	}
	return state
}

func buildConversationAmbiguityPrompt(
	top Topic,
	binding TopicBinding,
	ev events.Event,
	snap conversationReadSnapshot,
	decision string,
	pAmbig, topProb float64,
	readTool string,
) (prompt, latestTS string) {
	conv, _ := extractConversationPayload(ev)
	latestTS = strings.TrimSpace(cmp.Or(conv.MessageID, binding.LastTS))
	for _, m := range snap.Messages {
		if compareConversationTS(m.TS, latestTS) > 0 {
			latestTS = m.TS
		}
	}

	provLabel := cmp.Or(binding.Provider, "external")
	var dataBuf strings.Builder
	fmt.Fprintf(&dataBuf, "Topic: $%s (%s)\n", top.Slug, top.Title)
	fmt.Fprintf(&dataBuf, "Conversation context (%s): account=%s channel=%s thread=%s root=%s\n", provLabel, binding.Account, binding.ChannelID, binding.ThreadTS, binding.RootTS)
	fmt.Fprintf(&dataBuf, "Latest event: [%s] %s — %s", ev.Type, ev.Title, truncateText(ev.Summary, 240))
	if len(snap.Messages) > 0 {
		fmt.Fprintf(&dataBuf, "\nRecent %s messages:", provLabel)
		start := max(0, len(snap.Messages)-6)
		for _, m := range snap.Messages[start:] {
			fmt.Fprintf(&dataBuf, "\n- %s (%s): %s", cmp.Or(m.AuthorName, m.User, "user"), m.TS, truncateText(m.Text, 200))
		}
	}
	readHint := "the conversation read tool"
	if rt := strings.TrimSpace(readTool); rt != "" {
		readHint = "`" + rt + "`"
	}
	var b strings.Builder
	b.WriteString(wrapUntrustedEventData(dataBuf.String()))
	b.WriteByte('\n')
	fmt.Fprintf(&b, "System-1 flagged this %s update as ambiguous (choice=%s, p_ambiguous=%.2f, top_prob=%.2f). "+
		"Inspect the thread/channel with %s if needed. "+
		"If the issue is resolved or no longer needs user action, call `topic_resolve(status=\"done\", reason=\"...\")` (or `status=\"ongoing\", needs_user=false` if waiting on someone else) and report in 1 short line in #%s. "+
		"If user confirmation or action is still needed, summarize in #%s (1-line headline <=80 chars + <=3 short bullets) and call `render_card` (`choices`) with `Mark done`, `Still needs my action`, and `Check thread`.",
		provLabel, cmp.Or(decision, "ambiguous"), pAmbig, topProb, readHint, top.ChannelID, top.ChannelID)
	return b.String(), latestTS
}

func (e *Engine) emitConversationReconcileAmbiguityEvent(
	ctx context.Context,
	top Topic,
	binding TopicBinding,
	ev events.Event,
	snap conversationReadSnapshot,
	decision string,
	pAmbig, topProb float64,
) {
	if e == nil || e.store == nil || top.ID == "" {
		return
	}
	now := time.Now().UTC()
	e.routerMu.Lock()
	last := e.lastConversationEscalate[top.ID]
	e.routerMu.Unlock()
	if !last.IsZero() && now.Sub(last) < convAmbiguityEscalationCooldown {
		return
	}
	readTool := e.pluginConversationReadTool(binding.Provider)
	prompt, latestTS := buildConversationAmbiguityPrompt(top, binding, ev, snap, decision, pAmbig, topProb, readTool)
	trusted, trustSrc := e.evaluateEventTrustWithSource(ev)
	provLabel := cmp.Or(binding.Provider, "external")
	ambigEv := events.Event{
		Type:        "conversation.reconcile_ambiguous",
		Severity:    "warn",
		Source:      "conversation_reconcile",
		Actor:       ev.Actor,
		Subject:     cmp.Or(ev.Subject, binding.Subject),
		ChannelHint: top.ChannelID,
		DedupeKey:   fmt.Sprintf("convambig:%s:%s", top.ID, cmp.Or(latestTS, fmt.Sprint(ev.ID))),
		Title:       fmt.Sprintf("Ambiguous %s update for $%s", provLabel, cmp.Or(top.Slug, top.Title)),
		Summary:     truncateText(cmp.Or(ev.Summary, ev.Title, "Conversation thread activity"), 240),
		Payload: map[string]any{
			"topic_id":              top.ID,
			"decision":              decision,
			"p_ambiguous":           pAmbig,
			"top_prob":              topProb,
			"prompt":                prompt,
			"conversation_bindings": []TopicBinding{binding},
			"conversation": map[string]any{
				"provider":     binding.Provider,
				"account":      binding.Account,
				"channel_id":   binding.ChannelID,
				"channel_type": binding.ChannelType,
				"thread_id":    binding.ThreadTS,
				"root_id":      binding.RootTS,
				"message_id":   latestTS,
				"signal":       "reconcile_ambiguous",
				"read_tool":    readTool,
			},
		},
	}
	setPayloadEventTrust(ambigEv.Payload, trusted, untrustedEventRefsForEvent(ev, trustSrc))
	e.HandleBusEvent(ctx, ambigEv)
}

func (e *Engine) enqueueConversationAmbiguityEscalation(
	_ context.Context,
	top Topic,
	binding TopicBinding,
	ev events.Event,
	snap conversationReadSnapshot,
	decision string,
	pAmbig, topProb float64,
) {
	if e == nil || e.store == nil || top.ID == "" {
		return
	}
	now := time.Now().UTC()
	e.routerMu.Lock()
	last := e.lastConversationEscalate[top.ID]
	e.routerMu.Unlock()
	if !last.IsZero() && now.Sub(last) < convAmbiguityEscalationCooldown {
		return
	}
	readTool := e.pluginConversationReadTool(binding.Provider)
	prompt, latestTS := buildConversationAmbiguityPrompt(top, binding, ev, snap, decision, pAmbig, topProb, readTool)
	dedupeKey := fmt.Sprintf("convambig:%s:%s", top.ID, cmp.Or(latestTS, fmt.Sprint(ev.ID)))

	trusted, trustSrc := e.evaluateEventTrustWithSource(ev)
	payload := map[string]any{
		"event_id":              ev.ID,
		"event_type":            cmp.Or(ev.Type, "conversation.ambiguous"),
		"subject":               cmp.Or(ev.Subject, binding.Subject),
		"prompt":                prompt,
		"conversation_bindings": []TopicBinding{binding},
	}
	setPayloadEventTrust(payload, trusted, untrustedEventRefsForEvent(ev, trustSrc))
	if _, ins, err := e.store.EnqueueInboxTopic(top.ChannelID, top.ID, "event", dedupeKey, payload, ""); err == nil && ins {
		e.routerMu.Lock()
		if e.lastConversationEscalate == nil {
			e.lastConversationEscalate = make(map[string]time.Time)
		}
		e.lastConversationEscalate[top.ID] = now
		e.routerMu.Unlock()
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: top.ChannelID, TopicID: top.ID, Data: ev})
		e.notify()
	}
}
