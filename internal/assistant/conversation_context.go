package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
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
	Attachments []evidenceFile             `json:"attachments,omitempty"`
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
		ChannelName: conv.ChannelName,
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
			cur.ChannelName = cmp.Or(b.ChannelName, cur.ChannelName)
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

func (e *Engine) handleIncomingConversationEvent(ctx context.Context, ev events.Event, now time.Time) (consumed bool) {
	if e == nil || e.store == nil {
		return false
	}
	conv, ok := extractConversationPayload(ev)
	if !ok {
		return false
	}

	isFollowUp := isConversationFollowUpSignal(conv.Signal)
	if !isFollowUp && conv.Signal != "message" {
		return false
	}

	incoming, bOK := extractConversationBindingFromEvent(ev)
	if !bOK {
		if e.handlePendingDigestConversationUpdate(ctx, ev, conv, now) {
			return true
		}
		return isFollowUp
	}
	matches, err := e.store.FindOngoingTopicsByConversation(incoming.Provider, incoming.Account, incoming.ChannelID, incoming.ThreadTS, incoming.LastTS)
	if err != nil || len(matches) == 0 {
		return e.handleUnboundConversation(ctx, ev, conv, now)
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
		if e.handlePendingDigestConversationUpdate(ctx, ev, conv, now) {
			return true
		}
		_, _ = e.store.RecordEventDecision(EventDecision{
			RawEventID: ev.ID,
			Stage:      DecisionStageIngress,
			Outcome:    IngressSinkNoise,
			ActorType:  ActorTypeSystem,
			ActorID:    "conversation_reconcile",
			Reason:     "conversation_followup_ignored",
			ChannelID:  "general",
		})
	}
	if isFollowUp || resolvedOrActed {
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

func (e *Engine) handleUnboundConversation(ctx context.Context, ev events.Event, conv conversationPayload, now time.Time) bool {
	isFollowUp := isConversationFollowUpSignal(conv.Signal)
	if e.handlePendingDigestConversationUpdate(ctx, ev, conv, now) {
		return true
	}
	if conv.Signal == "reply" && e.store.hasClosedConversation(deriveEventTraceKey(ev)) {
		return false
	}
	if isFollowUp {
		_, _ = e.store.RecordEventDecision(EventDecision{
			RawEventID: ev.ID,
			Stage:      DecisionStageIngress,
			Outcome:    IngressSinkNoise,
			ActorType:  ActorTypeSystem,
			ActorID:    "conversation_reconcile",
			Reason:     "conversation_followup_unmatched",
			ChannelID:  "general",
		})
	}
	return isFollowUp
}
