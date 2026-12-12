package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	convResolveMinProb              = 0.70
	convStillNeedsMinProb           = 0.65
	convAmbiguousProb               = 0.30
	convMinTopProb                  = 0.65
	convAmbiguityEscalationCooldown = 5 * time.Minute
	convReadClearMinAge             = 30 * time.Minute
)

type conversationReadReaction struct {
	Name  string   `json:"name"`
	Count int      `json:"count"`
	Users []string `json:"users,omitempty"`
}

type conversationReadMessage struct {
	ChannelID   string                     `json:"channel_id,omitempty"`
	ChannelName string                     `json:"channel_name,omitempty"`
	User        string                     `json:"user,omitempty"`
	AuthorName  string                     `json:"author_name,omitempty"`
	TS          string                     `json:"ts"`
	ThreadTS    string                     `json:"thread_ts,omitempty"`
	Text        string                     `json:"text"`
	Permalink   string                     `json:"permalink,omitempty"`
	Reactions   []conversationReadReaction `json:"reactions,omitempty"`
	ReplyCount  int                        `json:"reply_count,omitempty"`
	LatestReply string                     `json:"latest_reply,omitempty"`
}

type conversationReadSnapshot struct {
	Account     string                    `json:"account"`
	ChannelID   string                    `json:"channel_id,omitempty"`
	ChannelName string                    `json:"channel_name,omitempty"`
	ThreadTS    string                    `json:"thread_ts,omitempty"`
	LastRead    string                    `json:"last_read,omitempty"`
	Mode        string                    `json:"mode"`
	Messages    []conversationReadMessage `json:"messages"`
}

type conversationPayload struct {
	Provider             string
	Account              string
	ChannelID            string
	ChannelName          string
	ChannelType          string
	ThreadID             string
	RootID               string
	MessageID            string
	Signal               string
	IsSelf               bool
	IsMention            bool
	IsDM                 bool
	IsDelegation         bool
	AuthorizedDelegation bool
	IsBroadcast          bool
	IsBot                bool
	IsResolution         bool
	Reaction             string
	Unmapped             bool
	MuteScope            string
	ReadTool             string
	SendTool             string
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

func extractConversationPayload(ev events.Event) (conversationPayload, bool) {
	if len(ev.Payload) == 0 {
		return conversationPayload{}, false
	}
	rawConv, ok := ev.Payload["conversation"].(map[string]any)
	if !ok || len(rawConv) == 0 {
		return conversationPayload{}, false
	}
	prov := strings.ToLower(strings.TrimSpace(strVal(rawConv["provider"])))
	chID := strings.TrimSpace(cmp.Or(strVal(rawConv["channel_id"]), strVal(rawConv["channel"])))
	if prov == "" && chID == "" {
		return conversationPayload{}, false
	}
	threadID := strings.TrimSpace(cmp.Or(strVal(rawConv["thread_id"]), strVal(rawConv["thread_ts"])))
	msgID := strings.TrimSpace(cmp.Or(strVal(rawConv["message_id"]), strVal(rawConv["ts"]), strVal(rawConv["deleted_ts"])))
	rootID := strings.TrimSpace(cmp.Or(strVal(rawConv["root_id"]), strVal(rawConv["root_ts"]), threadID, msgID))
	signal := strings.ToLower(strings.TrimSpace(strVal(rawConv["signal"])))
	return conversationPayload{
		Provider:             cmp.Or(prov, "external"),
		Account:              cmp.Or(strings.ToLower(strings.TrimSpace(strVal(rawConv["account"]))), "default"),
		ChannelID:            chID,
		ChannelName:          strings.TrimSpace(strVal(rawConv["channel_name"])),
		ChannelType:          strings.ToLower(strings.TrimSpace(strVal(rawConv["channel_type"]))),
		ThreadID:             threadID,
		RootID:               rootID,
		MessageID:            msgID,
		Signal:               signal,
		IsSelf:               boolVal(rawConv["is_self"]),
		IsMention:            boolVal(rawConv["is_mention"]),
		IsDM:                 boolVal(rawConv["is_dm"]),
		IsDelegation:         boolVal(rawConv["is_delegation"]) || signal == "delegation",
		AuthorizedDelegation: boolVal(rawConv["authorized_delegation"]),
		IsBroadcast:          boolVal(rawConv["is_broadcast"]),
		IsBot:                boolVal(rawConv["is_bot"]),
		IsResolution:         boolVal(rawConv["is_resolution"]),
		Reaction:             strings.TrimSpace(strVal(rawConv["reaction"])),
		Unmapped:             boolVal(rawConv["unmapped"]) || signal == "reaction_unmapped",
		MuteScope:            strings.TrimSpace(strVal(rawConv["mute_scope"])),
		ReadTool:             strings.TrimSpace(strVal(rawConv["read_tool"])),
		SendTool:             strings.TrimSpace(strVal(rawConv["send_tool"])),
	}, true
}

func isConversationFollowUpSignal(signal string) bool {
	switch strings.ToLower(strings.TrimSpace(signal)) {
	case "self", "reply", "reaction", "message_deleted":
		return true
	default:
		return false
	}
}

func isResolutionEmojiName(raw string) bool {
	clean := strings.Trim(strings.ToLower(strings.TrimSpace(raw)), ":")
	switch clean {
	case "white_check_mark", "heavy_check_mark", "ballot_box_with_check", "done", "check", "+1", "thumbsup", "ok_hand":
		return true
	default:
		return false
	}
}

func extractConversationBindingFromEvent(ev events.Event) (TopicBinding, bool) {
	conv, ok := extractConversationPayload(ev)
	if !ok || conv.ChannelID == "" {
		return TopicBinding{}, false
	}
	return TopicBinding{
		Provider:    conv.Provider,
		Account:     conv.Account,
		ChannelID:   conv.ChannelID,
		ChannelType: conv.ChannelType,
		ThreadTS:    conv.ThreadID,
		RootTS:      conv.RootID,
		LastTS:      cmp.Or(conv.MessageID, conv.ThreadID),
		Subject:     strings.TrimSpace(ev.Subject),
		ReadTool:    conv.ReadTool,
	}, true
}

func extractConversationBindingsFromEvents(evs []events.Event) []TopicBinding {
	byKey := make(map[string]TopicBinding)
	var keys []string
	for _, ev := range evs {
		b, ok := extractConversationBindingFromEvent(ev)
		if !ok {
			continue
		}
		k := b.Provider + ":" + b.Account + ":" + b.ChannelID + ":" + b.ThreadTS
		if cur, exists := byKey[k]; exists {
			cur.ChannelType = cmp.Or(cur.ChannelType, b.ChannelType)
			cur.RootTS = cmp.Or(cur.RootTS, b.RootTS)
			cur.Subject = cmp.Or(cur.Subject, b.Subject)
			cur.ReadTool = cmp.Or(b.ReadTool, cur.ReadTool)
			if compareConversationTS(b.LastTS, cur.LastTS) > 0 {
				cur.LastTS = b.LastTS
			}
			byKey[k] = cur
			continue
		}
		byKey[k] = b
		keys = append(keys, k)
	}
	out := make([]TopicBinding, 0, len(keys))
	for _, k := range keys {
		out = append(out, byKey[k])
	}
	return out
}

func (e *Engine) pluginConversationReadTool(provider string) string {
	clean := strings.ToLower(strings.TrimSpace(provider))
	if e == nil || clean == "" {
		return ""
	}
	snap := e.currentPluginSnapshot()
	for _, mf := range snap.Plugins {
		if mf.Conversation != nil && strings.EqualFold(mf.Conversation.Provider, clean) {
			if rt := strings.TrimSpace(mf.Conversation.ReadTool); rt != "" {
				return rt
			}
		}
	}
	return ""
}

func (e *Engine) emitTopicBindingEvent(evType string, b TopicBinding) {
	if e == nil || e.deps == nil || b.ChannelID == "" || b.TopicID == "" {
		return
	}
	subj := cmp.Or(strings.TrimSpace(b.Subject), fmt.Sprintf("%s:%s:%s", b.Provider, b.Account, b.ChannelID))
	_, _, _ = e.deps.PublishEvent(events.Event{
		Type:      evType,
		Severity:  "info",
		Source:    "assistant",
		Actor:     "assistant",
		Subject:   subj,
		DedupeKey: fmt.Sprintf("%s:%s:%s:%s:%s:%s:%d", evType, b.TopicID, b.Provider, b.Account, b.ChannelID, b.ThreadTS, time.Now().UnixNano()),
		Title:     fmt.Sprintf("%s (%s %s/%s)", evType, b.Provider, b.Account, b.ChannelID),
		Payload: map[string]any{
			"topic_id":     b.TopicID,
			"provider":     b.Provider,
			"account":      b.Account,
			"channel_id":   b.ChannelID,
			"channel_type": b.ChannelType,
			"thread_id":    b.ThreadTS,
			"root_id":      b.RootTS,
		},
	})
}

func (e *Engine) emitTopicBindingsClosed(topicID string) {
	if e == nil || e.store == nil || e.deps == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	bindings, err := e.store.ListTopicBindings(topicID)
	if err != nil || len(bindings) == 0 {
		return
	}
	for _, b := range bindings {
		switch b.Provider {
		case "agent", "github", "infra":
			continue
		}
		e.emitTopicBindingEvent("topic.binding.closed", b)
	}
}

func (e *Engine) bindTopicConversationContexts(topicID string, bindings []TopicBinding) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" || len(bindings) == 0 {
		return
	}
	for _, b := range bindings {
		b.TopicID = topicID
		if b.ReadTool == "" {
			b.ReadTool = e.pluginConversationReadTool(b.Provider)
		}
		if created, err := e.store.UpsertTopicBindingWithStatus(b); err == nil && created {
			e.emitTopicBindingEvent("topic.binding.upserted", b)
		}
	}
}

func decodeTopicBindingsFromPayload(payload map[string]any, key string) []TopicBinding {
	if len(payload) == 0 {
		return nil
	}
	raw, ok := payload[key]
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var bindings []TopicBinding
	if json.Unmarshal(b, &bindings) != nil || len(bindings) == 0 {
		return nil
	}
	return bindings
}

func (e *Engine) bindTopicConversationContextsFromPayload(topicID string, payload map[string]any) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	if bindings := decodeTopicBindingsFromPayload(payload, "conversation_bindings"); len(bindings) > 0 {
		e.bindTopicConversationContexts(topicID, bindings)
	}
}

func (e *Engine) resolveConversationEventTopicID(ch Channel, ev events.Event) string {
	if e == nil || e.store == nil || ch.ID == "events" {
		return ""
	}
	b, ok := extractConversationBindingFromEvent(ev)
	if !ok {
		return ""
	}
	conv, _ := extractConversationPayload(ev)
	matches, err := e.store.FindOngoingTopicsByConversation(b.Provider, b.Account, b.ChannelID, b.ThreadTS, b.LastTS)
	if err != nil || len(matches) == 0 {
		return ""
	}
	for _, m := range matches {
		isExact := (b.ThreadTS != "" && (m.ThreadTS == b.ThreadTS || m.RootTS == b.ThreadTS)) ||
			(b.LastTS != "" && (m.RootTS == b.LastTS || (m.ThreadTS != "" && m.ThreadTS == b.LastTS)))
		if isExact {
			if tid := e.resumeTopicByID(ch, m.TopicID); tid != "" {
				return tid
			}
		}
	}
	if conv.IsDM || b.ChannelType == "im" || b.ChannelType == "mpim" {
		return e.resumeTopicByID(ch, matches[0].TopicID)
	}
	return ""
}

func conversationEventsMatch(buffered, incoming TopicBinding) bool {
	if buffered.Provider != incoming.Provider || buffered.Account != incoming.Account || buffered.ChannelID != incoming.ChannelID {
		return false
	}
	if incoming.ThreadTS != "" && (buffered.ThreadTS == incoming.ThreadTS || buffered.RootTS == incoming.ThreadTS) {
		return true
	}
	if incoming.LastTS != "" && (buffered.RootTS == incoming.LastTS || (buffered.ThreadTS != "" && buffered.ThreadTS == incoming.LastTS)) {
		return true
	}
	if buffered.ChannelType == "im" || buffered.ChannelType == "mpim" || incoming.ChannelType == "im" || incoming.ChannelType == "mpim" {
		return true
	}
	return buffered.ThreadTS == "" && incoming.ThreadTS == ""
}

func findPendingConversationMatchTrust(batch []pendingBatchItem, incoming TopicBinding) (trusted, matched bool) {
	for _, item := range batch {
		if bb, ok := extractConversationBindingFromEvent(item.Event); ok && conversationEventsMatch(bb, incoming) {
			return item.Trusted, true
		}
	}
	return false, false
}

func (e *Engine) cancelPendingBatchConversationLocked(conv conversationPayload, incoming TopicBinding) (handledIDs []int64, maxRemovedID int64, ok bool) {
	kept := make([]pendingBatchItem, 0, len(e.pendingBatch))
	for _, item := range e.pendingBatch {
		bev := item.Event
		bb, bOK := extractConversationBindingFromEvent(bev)
		if bOK && conversationEventsMatch(bb, incoming) {
			keepDiffMsg := conv.Signal == "message_deleted" && incoming.LastTS != "" && bb.LastTS != "" && incoming.LastTS != bb.LastTS && incoming.ThreadTS == ""
			if !keepDiffMsg {
				if bev.ID > 0 {
					handledIDs = append(handledIDs, bev.ID)
					maxRemovedID = max(maxRemovedID, bev.ID)
				}
				continue
			}
		}
		kept = append(kept, item)
	}
	if len(kept) == len(e.pendingBatch) {
		return nil, 0, false
	}
	e.syncPendingBatchStatsLocked(kept)
	return handledIDs, maxRemovedID, true
}

func (e *Engine) handlePendingBatchConversationUpdate(ev events.Event, now time.Time) bool {
	if e == nil {
		return false
	}
	conv, ok := extractConversationPayload(ev)
	if !ok {
		return false
	}
	incoming, bOK := extractConversationBindingFromEvent(ev)
	if !bOK {
		return false
	}
	isCancel := conv.Signal == "message_deleted" ||
		(conv.Signal == "reaction" && conv.IsSelf && conv.IsResolution)
	isAttach := conv.Signal == "self" || conv.Signal == "reply" || conv.Signal == "reaction"
	if !isCancel && !isAttach {
		return false
	}

	e.routerMu.Lock()
	matchedTrusted, matched := findPendingConversationMatchTrust(e.pendingBatch, incoming)
	if !matched {
		e.routerMu.Unlock()
		return false
	}
	if isCancel {
		handledIDs, maxRemovedID, cancelled := e.cancelPendingBatchConversationLocked(conv, incoming)
		if cancelled && ev.ID > 0 {
			handledIDs = append(handledIDs, ev.ID)
			maxRemovedID = max(maxRemovedID, ev.ID)
		}
		e.routerMu.Unlock()
		if cancelled {
			e.advanceProactiveCursor(maxRemovedID)
			e.markEventsHandled(handledIDs...)
		}
		return cancelled
	}
	e.pendingBatch = append(e.pendingBatch, pendingBatchItem{
		Event:      ev,
		Weight:     0,
		Trusted:    matchedTrusted,
		ReceivedAt: now,
	})
	e.batchLastAt = now
	e.routerMu.Unlock()
	return true
}

func (e *Engine) handleIncomingConversationEvent(ctx context.Context, ev events.Event, now time.Time) (consumed bool) {
	if e == nil || e.store == nil {
		return false
	}
	conv, ok := extractConversationPayload(ev)
	if !ok {
		return false
	}
	if e.handlePendingBatchConversationUpdate(ev, now) {
		return true
	}

	isFollowUp := isConversationFollowUpSignal(conv.Signal)
	if !isFollowUp && conv.Signal != "message" {
		return false
	}

	incoming, bOK := extractConversationBindingFromEvent(ev)
	if !bOK {
		return isFollowUp
	}
	matches, err := e.store.FindOngoingTopicsByConversation(incoming.Provider, incoming.Account, incoming.ChannelID, incoming.ThreadTS, incoming.LastTS)
	if err != nil || len(matches) == 0 {
		if isFollowUp {
			_ = e.recordNoiseDigest("general", "conversation_followup_unmatched", []events.Event{ev}, now)
			e.markEventsHandled(ev.ID)
		}
		return isFollowUp
	}

	seenTopics := make(map[string]bool, len(matches))
	resolvedOrActed := false
	recordedLedger := false
	for _, binding := range matches {
		if seenTopics[binding.TopicID] {
			continue
		}
		seenTopics[binding.TopicID] = true
		outcome := e.evaluateConversationTopicResolution(ctx, binding, ev, conversationReadSnapshot{})
		switch outcome {
		case "resolved", "waiting_other":
			resolvedOrActed = true
			if !recordedLedger {
				_ = e.recordSilentActionDigest(binding.ChannelID, binding.TopicID, conv.Provider+"_"+outcome, []events.Event{ev})
				recordedLedger = true
			}
		case "escalated":
			resolvedOrActed = true
			recordedLedger = true
		}
	}
	if isFollowUp && !recordedLedger {
		_ = e.recordNoiseDigest("general", "conversation_followup_ignored", []events.Event{ev}, now)
	}
	if isFollowUp || resolvedOrActed {
		e.markEventsHandled(ev.ID)
		return true
	}
	return false
}

func decodeConversationReadSnapshot(raw any) conversationReadSnapshot {
	if raw == nil {
		return conversationReadSnapshot{}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return conversationReadSnapshot{}
	}
	var direct conversationReadSnapshot
	if json.Unmarshal(b, &direct) == nil && (len(direct.Messages) > 0 || direct.LastRead != "" || direct.ChannelID != "") {
		return direct
	}
	var env struct {
		StructuredContent json.RawMessage `json:"structuredContent"`
		Content           []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(b, &env) != nil {
		return conversationReadSnapshot{}
	}
	if len(env.StructuredContent) > 0 {
		var snap conversationReadSnapshot
		if json.Unmarshal(env.StructuredContent, &snap) == nil && (len(snap.Messages) > 0 || snap.LastRead != "" || snap.ChannelID != "") {
			return snap
		}
	}
	for _, item := range env.Content {
		if strings.TrimSpace(item.Text) == "" {
			continue
		}
		var snap conversationReadSnapshot
		if json.Unmarshal([]byte(item.Text), &snap) == nil && (len(snap.Messages) > 0 || snap.LastRead != "" || snap.ChannelID != "") {
			return snap
		}
	}
	return conversationReadSnapshot{}
}

func (e *Engine) fetchConversationSnapshot(ctx context.Context, binding TopicBinding) conversationReadSnapshot {
	if e == nil || e.mcp == nil || strings.TrimSpace(binding.ChannelID) == "" {
		return conversationReadSnapshot{}
	}
	readTool := cmp.Or(strings.TrimSpace(binding.ReadTool), e.pluginConversationReadTool(binding.Provider))
	if readTool == "" {
		return conversationReadSnapshot{}
	}
	rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rCtx = WithFleetCaller(rCtx, FleetCaller{
		Name:    "assistant",
		Group:   "admin",
		Kind:    "lighthouse",
		Profile: "personal",
	})
	oldest := ""
	if binding.ThreadTS == "" && binding.RootTS != "" {
		oldest = binding.RootTS
	}
	args := map[string]any{
		"account":   binding.Account,
		"channel":   binding.ChannelID,
		"thread_ts": binding.ThreadTS,
		"oldest":    oldest,
		"limit":     10,
	}
	raw, err := e.mcp.CallTool(rCtx, readTool, args)
	if err != nil {
		return conversationReadSnapshot{}
	}
	return decodeConversationReadSnapshot(raw)
}

func (e *Engine) appendSilentTopicNote(top Topic, source, content string) {
	cleanContent := strings.TrimSpace(content)
	if e == nil || e.store == nil || cleanContent == "" {
		return
	}
	cleanSource := cmp.Or(strings.TrimSpace(source), "conversation_resolution")
	if recent, err := e.store.ListMessagesByTopic(top.ChannelID, top.ID, 3); err == nil {
		for _, m := range recent {
			if m.Source == cleanSource && strings.TrimSpace(m.Content) == cleanContent {
				return
			}
		}
	}
	msg, err := e.store.AppendMessage(Message{
		ChannelID:    top.ChannelID,
		ContextEpoch: top.ContextEpoch,
		TopicID:      top.ID,
		Role:         "assistant",
		Content:      content,
		Source:       cleanSource,
		Observed:     true,
	})
	if err == nil {
		e.publishEvent(StreamEvent{Type: "message.created", ChannelID: top.ChannelID, TopicID: top.ID, Data: msg})
	}
}

func (e *Engine) appendSilentTopicResolutionNote(top Topic, content string) {
	e.appendSilentTopicNote(top, "conversation_resolution", content)
}

func (e *Engine) updateConversationBindingLastTS(binding TopicBinding, latestTS string) {
	if e == nil || e.store == nil || strings.TrimSpace(latestTS) == "" {
		return
	}
	binding.LastTS = latestTS
	_ = e.store.UpsertTopicBinding(binding)
}

func latestConversationMessageTS(snap conversationReadSnapshot, seedTS string) string {
	latest := seedTS
	for _, m := range snap.Messages {
		if compareConversationTS(m.TS, latest) > 0 {
			latest = m.TS
		}
	}
	return latest
}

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

func (e *Engine) evaluateConversationTopicResolution(ctx context.Context, binding TopicBinding, ev events.Event, snap conversationReadSnapshot) string {
	if e == nil || e.store == nil || strings.TrimSpace(binding.TopicID) == "" {
		return "ignored"
	}
	top, err := e.store.GetTopic(binding.TopicID)
	if err != nil || top == nil || top.Status != TopicStatusOngoing {
		return "ignored"
	}

	conv, _ := extractConversationPayload(ev)
	evTS := strings.TrimSpace(conv.MessageID)
	latestTS := latestConversationMessageTS(snap, evTS)
	if e.tryDeterministicConversationClose(ctx, *top, binding, ev, conv, evTS) {
		e.updateConversationBindingLastTS(binding, latestTS)
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "topic", "topic_id": top.ID}})
		return "resolved"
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
			return "waiting_other"
		}
		return "skipped"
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
			return "waiting_other"
		}
		return "skipped"
	}

	outcome := e.applyConversationSystem1Decision(ctx, *top, binding, ev, conv, snap, ansMap["resolution"])
	e.updateConversationBindingLastTS(binding, latestTS)
	return outcome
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

	return map[string]any{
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
	readTool := cmp.Or(binding.ReadTool, e.pluginConversationReadTool(binding.Provider))
	prompt, latestTS := buildConversationAmbiguityPrompt(top, binding, ev, snap, decision, pAmbig, topProb, readTool)
	trusted := e.isEventTrusted(ev)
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
	setPayloadEventTrust(ambigEv.Payload, trusted, untrustedEventRefsForEvent(ev))
	e.HandleBusEvent(ctx, ambigEv)
}

func (e *Engine) enqueueConversationAmbiguityEscalation(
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
	pCfg := normalizeEventProactiveConfig(e.Config().Events.Proactive)
	if !e.allowProactiveWake(pCfg.MaxWakesPerHour, now) {
		_ = e.recordUnreadDigest(ctx, top.ChannelID, cmp.Or(ev.Subject, binding.Subject, ev.Type), ev.Title, ev.Summary, "wake_budget_deferred", []events.Event{ev}, ev.Severity)
		e.appendSystemChannelNotice("events", "event:stream", "Deferred ambiguous conversation update to Event Digest — hourly proactive wake budget reached.")
		return
	}
	readTool := cmp.Or(binding.ReadTool, e.pluginConversationReadTool(binding.Provider))
	prompt, latestTS := buildConversationAmbiguityPrompt(top, binding, ev, snap, decision, pAmbig, topProb, readTool)
	dedupeKey := fmt.Sprintf("convambig:%s:%s", top.ID, cmp.Or(latestTS, fmt.Sprint(ev.ID)))

	trusted := e.isEventTrusted(ev)
	payload := map[string]any{
		"event_id":              ev.ID,
		"event_type":            cmp.Or(ev.Type, "conversation.ambiguous"),
		"subject":               cmp.Or(ev.Subject, binding.Subject),
		"prompt":                prompt,
		"conversation_bindings": []TopicBinding{binding},
	}
	setPayloadEventTrust(payload, trusted, untrustedEventRefsForEvent(ev))
	if inboxEv, ins, err := e.store.EnqueueInboxTopic(top.ChannelID, top.ID, "event", dedupeKey, payload, ""); err == nil && ins {
		_ = e.recordEscalatedDigest(top.ChannelID, top.ID, inboxEv.ID, "conversation_ambiguous", []events.Event{ev})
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

func (e *Engine) hasConversationBinding(topicID string) bool {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return false
	}
	bindings, err := e.store.ListTopicBindings(topicID)
	if err != nil {
		return false
	}
	for _, b := range bindings {
		switch b.Provider {
		case "agent", "github", "infra":
			continue
		default:
			if b.ChannelID != "" {
				return true
			}
		}
	}
	return false
}

func detectConversationSnapshotUpdate(b TopicBinding, snap conversationReadSnapshot) (latestTS string, latestMsg conversationReadMessage, hasNew, hasResReaction bool) {
	latestTS = b.LastTS
	for _, m := range snap.Messages {
		if compareConversationTS(m.TS, latestTS) > 0 {
			hasNew = true
			latestTS = m.TS
			latestMsg = m
		}
		if m.TS == b.RootTS || (b.ThreadTS != "" && m.TS == b.ThreadTS) {
			for _, r := range m.Reactions {
				if isResolutionEmojiName(r.Name) && r.Count > 0 {
					hasResReaction = true
				}
			}
		}
	}
	return latestTS, latestMsg, hasNew, hasResReaction
}

func (e *Engine) tryClearCaughtUpConversationTopic(ctx context.Context, b TopicBinding, snap conversationReadSnapshot) {
	if e == nil || e.store == nil || snap.LastRead == "" || b.LastTS == "" {
		return
	}
	if compareConversationTS(snap.LastRead, b.LastTS) < 0 {
		return
	}
	top, err := e.store.GetTopic(b.TopicID)
	if err != nil || top == nil || top.Status != TopicStatusOngoing || !top.NeedsUser {
		return
	}
	ts, ok := parseMessageTime(top.UpdatedAt)
	if !ok || time.Since(ts) < convReadClearMinAge {
		return
	}
	provLabel := cmp.Or(b.Provider, "external")
	e.clearConversationSelfAttention(ctx, *top, fmt.Sprintf("Auto-cleared attention: caught up in %s.", provLabel))
}

func (e *Engine) reconcileConversationTopicBinding(ctx context.Context, b TopicBinding) {
	switch b.Provider {
	case "", "agent", "github", "infra":
		return
	}
	snap := e.fetchConversationSnapshot(ctx, b)
	latestTS, latestMsg, hasNew, hasResReaction := detectConversationSnapshotUpdate(b, snap)
	if !hasNew && !hasResReaction {
		e.tryClearCaughtUpConversationTopic(ctx, b, snap)
		return
	}
	signal := "reply"
	if hasResReaction && !hasNew {
		signal = "reaction"
	}
	synth := events.Event{
		Type:    b.Provider + "." + signal,
		Source:  "conversation_reconcile",
		Subject: b.Subject,
		Title:   fmt.Sprintf("Conversation update in %s", b.ChannelID),
		Summary: truncateText(cmp.Or(latestMsg.Text, "New activity or reaction in conversation"), 240),
		Actor:   cmp.Or(latestMsg.AuthorName, latestMsg.User),
		Payload: map[string]any{
			"conversation": map[string]any{
				"provider":      b.Provider,
				"account":       b.Account,
				"channel_id":    b.ChannelID,
				"channel_type":  b.ChannelType,
				"thread_id":     b.ThreadTS,
				"root_id":       b.RootTS,
				"message_id":    latestTS,
				"signal":        signal,
				"is_resolution": hasResReaction && !hasNew,
				"read_tool":     b.ReadTool,
			},
		},
	}
	_ = e.evaluateConversationTopicResolution(ctx, b, synth, snap)
}

func (e *Engine) reconcileOpenConversationTopics(ctx context.Context, topics []Topic) []Topic {
	if e == nil || e.store == nil || len(topics) == 0 {
		return topics
	}
	rCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	kept := make([]Topic, 0, len(topics))
	for _, t := range topics {
		if rCtx.Err() != nil {
			kept = append(kept, t)
			continue
		}
		bindings, err := e.store.ListTopicBindings(t.ID)
		if err != nil || len(bindings) == 0 {
			kept = append(kept, t)
			continue
		}
		for _, b := range bindings {
			e.reconcileConversationTopicBinding(rCtx, b)
		}
		updated, gErr := e.store.GetTopic(t.ID)
		if gErr == nil && updated != nil && updated.Status == TopicStatusOngoing && updated.NeedsUser {
			kept = append(kept, *updated)
		}
	}
	return kept
}
