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
	slackResolveMinProb              = 0.70
	slackStillNeedsMinProb           = 0.65
	slackAmbiguousProb               = 0.30
	slackMinTopProb                  = 0.65
	slackAmbiguityEscalationCooldown = 5 * time.Minute
	slackReadClearMinAge             = 30 * time.Minute
)

type slackReadReaction struct {
	Name  string   `json:"name"`
	Count int      `json:"count"`
	Users []string `json:"users,omitempty"`
}

type slackReadMessage struct {
	ChannelID   string              `json:"channel_id,omitempty"`
	ChannelName string              `json:"channel_name,omitempty"`
	User        string              `json:"user,omitempty"`
	AuthorName  string              `json:"author_name,omitempty"`
	TS          string              `json:"ts"`
	ThreadTS    string              `json:"thread_ts,omitempty"`
	Text        string              `json:"text"`
	Permalink   string              `json:"permalink,omitempty"`
	Reactions   []slackReadReaction `json:"reactions,omitempty"`
	ReplyCount  int                 `json:"reply_count,omitempty"`
	LatestReply string              `json:"latest_reply,omitempty"`
}

type slackReadSnapshot struct {
	Account     string             `json:"account"`
	ChannelID   string             `json:"channel_id,omitempty"`
	ChannelName string             `json:"channel_name,omitempty"`
	ThreadTS    string             `json:"thread_ts,omitempty"`
	LastRead    string             `json:"last_read,omitempty"`
	Mode        string             `json:"mode"`
	Messages    []slackReadMessage `json:"messages"`
}

// ActiveSlackBindings returns active Slack conversation bindings for ongoing topics.
func (e *Engine) ActiveSlackBindings() []TopicBinding {
	if e == nil || e.store == nil {
		return nil
	}
	list, err := e.store.ListActiveSlackBindings()
	if err != nil {
		return nil
	}
	return list
}

func isSlackEventType(evType string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(evType)), "slack.")
}

func isSlackResolutionFollowUpType(evType string) bool {
	switch strings.ToLower(strings.TrimSpace(evType)) {
	case "slack.self", "slack.reply", "slack.reaction", "slack.message_deleted":
		return true
	default:
		return false
	}
}

func isSlackResolutionEmojiName(raw string) bool {
	clean := strings.Trim(strings.ToLower(strings.TrimSpace(raw)), ":")
	switch clean {
	case "white_check_mark", "heavy_check_mark", "ballot_box_with_check", "done", "check", "+1", "thumbsup", "ok_hand":
		return true
	default:
		return false
	}
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

func extractSlackBindingFromEvent(ev events.Event) (TopicBinding, bool) {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	evSrc := strings.ToLower(strings.TrimSpace(ev.Source))
	if !strings.HasPrefix(evType, "slack.") && !strings.HasPrefix(evSrc, "slack:") {
		return TopicBinding{}, false
	}

	acct := strings.TrimSpace(strVal(ev.Payload["account"]))
	if acct == "" && strings.HasPrefix(evSrc, "slack:socket:") {
		acct = strings.TrimSpace(strings.TrimPrefix(evSrc, "slack:socket:"))
	}
	acct = cmp.Or(strings.ToLower(acct), "default")

	channelID := strings.TrimSpace(cmp.Or(strVal(ev.Payload["channel_id"]), strVal(ev.Payload["channel"])))
	channelType := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["channel_type"])))
	threadTS := strings.TrimSpace(strVal(ev.Payload["thread_ts"]))
	msgTS := strings.TrimSpace(cmp.Or(strVal(ev.Payload["ts"]), strVal(ev.Payload["deleted_ts"])))

	if subj := strings.TrimSpace(ev.Subject); strings.HasPrefix(subj, "slack:") {
		parts := strings.Split(subj, ":")
		switch len(parts) {
		case 4:
			// slack:<account>:<channel_id>:<thread_or_ts>
			if acct == "default" && parts[1] != "" {
				acct = strings.ToLower(strings.TrimSpace(parts[1]))
			}
			channelID = cmp.Or(channelID, strings.TrimSpace(parts[2]))
			msgTS = cmp.Or(msgTS, strings.TrimSpace(parts[3]))
		case 3:
			// slack:<channel_id>:<thread_or_ts>
			channelID = cmp.Or(channelID, strings.TrimSpace(parts[1]))
			msgTS = cmp.Or(msgTS, strings.TrimSpace(parts[2]))
		case 2:
			// slack:<channel_id>
			channelID = cmp.Or(channelID, strings.TrimSpace(parts[1]))
		}
	}

	if channelID == "" {
		return TopicBinding{}, false
	}
	rootTS := cmp.Or(threadTS, msgTS)
	lastTS := cmp.Or(msgTS, threadTS)
	return TopicBinding{
		Provider:    "slack",
		Account:     acct,
		ChannelID:   channelID,
		ChannelType: channelType,
		ThreadTS:    threadTS,
		RootTS:      rootTS,
		LastTS:      lastTS,
		Subject:     strings.TrimSpace(ev.Subject),
	}, true
}

func extractSlackBindingsFromEvents(evs []events.Event) []TopicBinding {
	byKey := make(map[string]TopicBinding)
	var keys []string
	for _, ev := range evs {
		b, ok := extractSlackBindingFromEvent(ev)
		if !ok {
			continue
		}
		k := b.Account + ":" + b.ChannelID + ":" + b.ThreadTS
		if cur, exists := byKey[k]; exists {
			cur.ChannelType = cmp.Or(cur.ChannelType, b.ChannelType)
			cur.RootTS = cmp.Or(cur.RootTS, b.RootTS)
			cur.Subject = cmp.Or(cur.Subject, b.Subject)
			if compareSlackTS(b.LastTS, cur.LastTS) > 0 {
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

func (e *Engine) bindTopicSlackContexts(topicID string, bindings []TopicBinding) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" || len(bindings) == 0 {
		return
	}
	for _, b := range bindings {
		b.TopicID = topicID
		_ = e.store.UpsertTopicBinding(b)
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

func (e *Engine) bindTopicSlackContextsFromPayload(topicID string, payload map[string]any) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	if bindings := decodeTopicBindingsFromPayload(payload, "slack_bindings"); len(bindings) > 0 {
		e.bindTopicSlackContexts(topicID, bindings)
	}
}

func (e *Engine) resolveSlackEventTopicID(ch Channel, ev events.Event) string {
	if e == nil || e.store == nil || ch.ID == "events" {
		return ""
	}
	b, ok := extractSlackBindingFromEvent(ev)
	if !ok {
		return ""
	}
	matches, err := e.store.FindOngoingTopicsBySlackBinding(b.Account, b.ChannelID, b.ThreadTS, b.LastTS)
	if err != nil || len(matches) == 0 {
		return ""
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	for _, m := range matches {
		isExact := (b.ThreadTS != "" && (m.ThreadTS == b.ThreadTS || m.RootTS == b.ThreadTS)) ||
			(b.LastTS != "" && (m.RootTS == b.LastTS || (m.ThreadTS != "" && m.ThreadTS == b.LastTS)))
		if isExact {
			if tid := e.resumeTopicByID(ch, m.TopicID); tid != "" {
				return tid
			}
		}
	}
	if evType == "slack.dm" || b.ChannelType == "im" || b.ChannelType == "mpim" {
		return e.resumeTopicByID(ch, matches[0].TopicID)
	}
	return ""
}

func slackEventsMatch(buffered, incoming TopicBinding) bool {
	if buffered.Account != incoming.Account || buffered.ChannelID != incoming.ChannelID {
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

func findPendingSlackMatchTrust(batch []pendingBatchItem, incoming TopicBinding) (trusted, matched bool) {
	for _, item := range batch {
		if bb, ok := extractSlackBindingFromEvent(item.Event); ok && slackEventsMatch(bb, incoming) {
			return item.Trusted, true
		}
	}
	return false, false
}

func (e *Engine) cancelPendingBatchSlackLocked(ev events.Event, evType string, incoming TopicBinding) (handledIDs []int64, maxRemovedID int64, ok bool) {
	kept := make([]pendingBatchItem, 0, len(e.pendingBatch))
	for _, item := range e.pendingBatch {
		bev := item.Event
		bb, bOK := extractSlackBindingFromEvent(bev)
		if bOK && slackEventsMatch(bb, incoming) {
			keepDiffMsg := evType == "slack.message_deleted" && incoming.LastTS != "" && bb.LastTS != "" && incoming.LastTS != bb.LastTS && incoming.ThreadTS == ""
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
	if ev.ID > 0 {
		handledIDs = append(handledIDs, ev.ID)
		maxRemovedID = max(maxRemovedID, ev.ID)
	}
	return handledIDs, maxRemovedID, true
}

func (e *Engine) handlePendingBatchSlackUpdate(ev events.Event, now time.Time) bool {
	if e == nil || !isSlackEventType(ev.Type) {
		return false
	}
	incoming, ok := extractSlackBindingFromEvent(ev)
	if !ok {
		return false
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	isCancel := evType == "slack.message_deleted" ||
		(evType == "slack.reaction" && boolVal(ev.Payload["self"]) && boolVal(ev.Payload["is_resolution"]))
	isAttach := evType == "slack.self" || evType == "slack.reply" || evType == "slack.reaction"
	if !isCancel && !isAttach {
		return false
	}

	e.routerMu.Lock()
	matchedTrusted, matched := findPendingSlackMatchTrust(e.pendingBatch, incoming)
	if !matched {
		e.routerMu.Unlock()
		return false
	}
	if isCancel {
		handledIDs, maxRemovedID, cancelled := e.cancelPendingBatchSlackLocked(ev, evType, incoming)
		e.routerMu.Unlock()
		if cancelled {
			e.advanceProactiveCursor(maxRemovedID)
			e.markEventsHandled(handledIDs...)
		}
		return cancelled
	}
	// Attach follow-up reply/reaction into the buffered batch so System-1 sees full context.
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

func (e *Engine) handleIncomingSlackContextEvent(ctx context.Context, ev events.Event, now time.Time) (consumed bool) {
	if e == nil || e.store == nil || !isSlackEventType(ev.Type) {
		return false
	}
	if e.handlePendingBatchSlackUpdate(ev, now) {
		return true
	}

	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	isFollowUp := isSlackResolutionFollowUpType(evType)
	if !isFollowUp && evType != "slack.message" {
		return false
	}

	incoming, ok := extractSlackBindingFromEvent(ev)
	if !ok {
		return isFollowUp
	}
	matches, err := e.store.FindOngoingTopicsBySlackBinding(incoming.Account, incoming.ChannelID, incoming.ThreadTS, incoming.LastTS)
	if err != nil || len(matches) == 0 {
		if isFollowUp {
			_ = e.recordNoiseDigest("general", "slack_followup_unmatched", []events.Event{ev}, now)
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
		outcome := e.evaluateSlackTopicResolution(ctx, binding, ev, slackReadSnapshot{})
		switch outcome {
		case "resolved", "waiting_other":
			resolvedOrActed = true
			if !recordedLedger {
				_ = e.recordSilentActionDigest(binding.ChannelID, binding.TopicID, "slack_"+outcome, []events.Event{ev})
				recordedLedger = true
			}
		case "escalated":
			resolvedOrActed = true
			recordedLedger = true
		}
	}
	if isFollowUp && !recordedLedger {
		_ = e.recordNoiseDigest("general", "slack_followup_ignored", []events.Event{ev}, now)
	}
	if isFollowUp || resolvedOrActed {
		e.markEventsHandled(ev.ID)
		return true
	}
	return false
}

func (e *Engine) fetchSlackContextMessages(ctx context.Context, binding TopicBinding) slackReadSnapshot {
	if e == nil || e.deps == nil || strings.TrimSpace(binding.ChannelID) == "" {
		return slackReadSnapshot{}
	}
	rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	oldest := ""
	if binding.ThreadTS == "" && binding.RootTS != "" {
		oldest = binding.RootTS
	}
	raw, err := e.deps.SlackRead(rCtx, binding.Account, binding.ChannelID, binding.ThreadTS, "", oldest, 10)
	if err != nil || raw == nil {
		return slackReadSnapshot{}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return slackReadSnapshot{}
	}
	var snap slackReadSnapshot
	if json.Unmarshal(b, &snap) != nil {
		return slackReadSnapshot{}
	}
	return snap
}

func (e *Engine) appendSilentTopicNote(top Topic, source, content string) {
	cleanContent := strings.TrimSpace(content)
	if e == nil || e.store == nil || cleanContent == "" {
		return
	}
	cleanSource := cmp.Or(strings.TrimSpace(source), "slack_resolution")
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
	e.appendSilentTopicNote(top, "slack_resolution", content)
}

func (e *Engine) updateSlackBindingLastTS(binding TopicBinding, latestTS string) {
	if e == nil || e.store == nil || strings.TrimSpace(latestTS) == "" {
		return
	}
	binding.LastTS = latestTS
	_ = e.store.UpsertTopicBinding(binding)
}

func latestSlackMessageTS(snap slackReadSnapshot, seedTS string) string {
	latest := seedTS
	for _, m := range snap.Messages {
		if compareSlackTS(m.TS, latest) > 0 {
			latest = m.TS
		}
	}
	return latest
}

func (e *Engine) tryDeterministicSlackClose(ctx context.Context, top Topic, binding TopicBinding, ev events.Event, evTS string) bool {
	isRootOrThread := evTS != "" && (evTS == binding.RootTS || (binding.ThreadTS != "" && evTS == binding.ThreadTS))
	if !isRootOrThread {
		return false
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	var note string
	switch {
	case evType == "slack.message_deleted":
		note = "Auto-resolved: triggering Slack message was deleted."
	case evType == "slack.reaction" && boolVal(ev.Payload["is_resolution"]) && boolVal(ev.Payload["self"]):
		emoji := cmp.Or(strVal(ev.Payload["reaction"]), "white_check_mark")
		note = fmt.Sprintf("Auto-resolved from Slack `:%s:` reaction.", emoji)
	default:
		return false
	}
	done := TopicStatusDone
	if _, err := e.UpdateChannelTopic(ctx, top.ID, TopicPatch{Status: &done}); err == nil {
		e.appendSilentTopicResolutionNote(top, note)
	}
	return true
}

func slackSplitMatch(val, target string, pTarget, pNoUser, pStill, pAmbig float64) bool {
	if val != target || pAmbig >= slackAmbiguousProb {
		return false
	}
	return pTarget >= slackResolveMinProb || (pTarget >= 0.45 && pNoUser >= 0.72 && pStill < 0.20)
}

func (e *Engine) clearSlackSelfAttention(ctx context.Context, top Topic, note string) {
	if top.NeedsUser {
		cleared := false
		if _, err := e.UpdateChannelTopic(ctx, top.ID, TopicPatch{NeedsUser: &cleared}); err == nil {
			e.appendSilentTopicResolutionNote(top, note)
			e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "topic", "topic_id": top.ID}})
		}
	}
}

func (e *Engine) applySlackSystem1Decision(
	ctx context.Context,
	top Topic,
	binding TopicBinding,
	ev events.Event,
	snap slackReadSnapshot,
	ans DecisionAnswer,
) string {
	val := strings.ToLower(strings.TrimSpace(ans.Value))
	pResolved := ans.Prob("resolved")
	pWaiting := ans.Prob("waiting_other")
	pStill := ans.Prob("still_needs_user")
	pAmbig := ans.Prob("ambiguous")
	pNoUser := pResolved + pWaiting
	topProb := max(pResolved, pWaiting, pStill, pAmbig)

	switch {
	case slackSplitMatch(val, "resolved", pResolved, pNoUser, pStill, pAmbig):
		done := TopicStatusDone
		if _, err := e.UpdateChannelTopic(ctx, top.ID, TopicPatch{Status: &done}); err == nil {
			e.appendSilentTopicResolutionNote(top, "Auto-resolved from Slack: "+cmp.Or(truncateText(ev.Summary, 140), "thread activity"))
			e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "topic", "topic_id": top.ID}})
		}
		return "resolved"

	case slackSplitMatch(val, "waiting_other", pWaiting, pNoUser, pStill, pAmbig):
		e.clearSlackSelfAttention(ctx, top, "Auto-cleared attention — waiting on reply in Slack.")
		return "waiting_other"

	case val == "still_needs_user" && pStill >= slackStillNeedsMinProb && pAmbig < slackAmbiguousProb:
		if !top.NeedsUser && !boolVal(ev.Payload["self"]) {
			needsUser := true
			_, _ = e.UpdateChannelTopic(ctx, top.ID, TopicPatch{NeedsUser: &needsUser})
		}
		return "still_needs_user"

	default:
		if boolVal(ev.Payload["self"]) {
			e.clearSlackSelfAttention(ctx, top, "Auto-cleared attention after your reply in Slack.")
			return "waiting_other"
		}
		if !top.NeedsUser {
			needsUser := true
			_, _ = e.UpdateChannelTopic(ctx, top.ID, TopicPatch{NeedsUser: &needsUser})
		}
		if ev.Source == "slack_reconcile" {
			e.emitSlackReconcileAmbiguityEvent(ctx, top, binding, ev, snap, val, pAmbig, topProb)
		} else {
			e.enqueueSlackAmbiguityEscalation(ctx, top, binding, ev, snap, val, pAmbig, topProb)
		}
		return "escalated"
	}
}

func (e *Engine) evaluateSlackTopicResolution(ctx context.Context, binding TopicBinding, ev events.Event, snap slackReadSnapshot) string {
	if e == nil || e.store == nil || strings.TrimSpace(binding.TopicID) == "" {
		return "ignored"
	}
	top, err := e.store.GetTopic(binding.TopicID)
	if err != nil || top == nil || top.Status != TopicStatusOngoing {
		return "ignored"
	}

	evTS := strings.TrimSpace(cmp.Or(strVal(ev.Payload["ts"]), strVal(ev.Payload["deleted_ts"])))
	latestTS := latestSlackMessageTS(snap, evTS)
	if e.tryDeterministicSlackClose(ctx, *top, binding, ev, evTS) {
		e.updateSlackBindingLastTS(binding, latestTS)
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "topic", "topic_id": top.ID}})
		return "resolved"
	}

	if len(snap.Messages) == 0 {
		snap = e.fetchSlackContextMessages(ctx, binding)
		latestTS = latestSlackMessageTS(snap, latestTS)
	}

	isSelf := boolVal(ev.Payload["self"])
	rtCfg, rErr := e.resolveRuntimeConfig(ctx)
	if rErr != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) {
		e.updateSlackBindingLastTS(binding, latestTS)
		if isSelf {
			e.clearSlackSelfAttention(ctx, *top, "Auto-cleared attention after your reply in Slack.")
			return "waiting_other"
		}
		return "skipped"
	}

	state := e.buildSlackResolutionState(*top, binding, ev, snap)
	questions := []DecisionQuestion{{
		ID:   "resolution",
		Type: "choice",
		Instructions: "Decide the status of this Slack-tracked assistant topic given the latest Slack activity and thread/DM messages. " +
			"Pick one: resolved (handled, answered, confirmed done, or completed in Slack), " +
			"waiting_other (the user replied or handed off and is now waiting on someone else in Slack), " +
			"still_needs_user (the user's action or reply is still needed), " +
			"or ambiguous (unclear whether resolved, mixed signals, or unsure if an unthreaded channel message refers to this topic).",
		Criteria: map[string]string{
			"resolved":         "Issue or request in Slack is clearly answered, completed, merged, or closed (including confirmation or checkmark reactions)",
			"waiting_other":    "User replied asking a question or delegating and is now waiting on another person in Slack",
			"still_needs_user": "User action, decision, or reply is still clearly needed in Slack",
			"ambiguous":        "Unclear whether resolved, conflicting signals, or unsure if an unthreaded message matches this topic",
		},
	}}
	tCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	tCtx = telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
		Lane:      "background",
		Module:    "slack_context",
		Stream:    "slack_context.thread_status",
		ChannelID: top.ChannelID,
		TopicID:   top.ID,
	})
	ansMap, dErr := e.llm.DecideState(tCtx, rtCfg, state, questions)
	if dErr != nil {
		e.updateSlackBindingLastTS(binding, latestTS)
		if isSelf {
			e.clearSlackSelfAttention(ctx, *top, "Auto-cleared attention after your reply in Slack.")
			return "waiting_other"
		}
		return "skipped"
	}

	outcome := e.applySlackSystem1Decision(ctx, *top, binding, ev, snap, ansMap["resolution"])
	e.updateSlackBindingLastTS(binding, latestTS)
	return outcome
}

func (e *Engine) buildSlackResolutionState(top Topic, binding TopicBinding, ev events.Event, snap slackReadSnapshot) map[string]any {
	msgs, _ := e.store.ListMessagesByTopic(top.ChannelID, top.ID, 4)
	topicMsgs := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == "user" || m.Role == "assistant" {
			topicMsgs = append(topicMsgs, m.Role+": "+truncateText(formatMessageContentForLLM(m), 200))
		}
	}

	slackMsgs := make([]map[string]any, 0, min(len(snap.Messages), 10))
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
		slackMsgs = append(slackMsgs, entry)
	}

	return map[string]any{
		"topic_id":              top.ID,
		"topic_slug":            top.Slug,
		"topic_title":           top.Title,
		"topic_summary":         truncateText(top.Summary, 240),
		"topic_needs_user":      top.NeedsUser,
		"topic_recent_messages": topicMsgs,
		"binding": map[string]any{
			"account":      binding.Account,
			"channel_id":   binding.ChannelID,
			"channel_type": binding.ChannelType,
			"thread_ts":    binding.ThreadTS,
			"root_ts":      binding.RootTS,
		},
		"latest_slack_event": map[string]any{
			"type":     ev.Type,
			"actor":    ev.Actor,
			"self":     boolVal(ev.Payload["self"]),
			"reaction": strVal(ev.Payload["reaction"]),
			"ts":       cmp.Or(strVal(ev.Payload["ts"]), strVal(ev.Payload["deleted_ts"])),
			"summary":  truncateText(ev.Summary, 240),
		},
		"slack_messages": slackMsgs,
	}
}

func buildSlackAmbiguityPrompt(
	top Topic,
	binding TopicBinding,
	ev events.Event,
	snap slackReadSnapshot,
	decision string,
	pAmbig, topProb float64,
) (prompt, latestTS string) {
	latestTS = strings.TrimSpace(cmp.Or(strVal(ev.Payload["ts"]), strVal(ev.Payload["deleted_ts"]), binding.LastTS))
	for _, m := range snap.Messages {
		if compareSlackTS(m.TS, latestTS) > 0 {
			latestTS = m.TS
		}
	}

	var dataBuf strings.Builder
	fmt.Fprintf(&dataBuf, "Topic: $%s (%s)\n", top.Slug, top.Title)
	fmt.Fprintf(&dataBuf, "Slack context: account=%s channel=%s thread_ts=%s root_ts=%s\n", binding.Account, binding.ChannelID, binding.ThreadTS, binding.RootTS)
	fmt.Fprintf(&dataBuf, "Latest event: [%s] %s — %s", ev.Type, ev.Title, truncateText(ev.Summary, 240))
	if len(snap.Messages) > 0 {
		dataBuf.WriteString("\nRecent Slack messages:")
		start := max(0, len(snap.Messages)-6)
		for _, m := range snap.Messages[start:] {
			fmt.Fprintf(&dataBuf, "\n- %s (%s): %s", cmp.Or(m.AuthorName, m.User, "user"), m.TS, truncateText(m.Text, 200))
		}
	}
	var b strings.Builder
	b.WriteString(wrapUntrustedEventData(dataBuf.String()))
	b.WriteByte('\n')
	fmt.Fprintf(&b, "System-1 flagged this Slack update as ambiguous (choice=%s, p_ambiguous=%.2f, top_prob=%.2f). "+
		"Inspect the Slack thread/channel with `fleet_slack_read` if needed. "+
		"If the issue is resolved or no longer needs user action, call `topic_resolve(status=\"done\", reason=\"...\")` (or `status=\"ongoing\", needs_user=false` if waiting on someone else) and report in 1 short line in #%s. "+
		"If user confirmation or action is still needed, summarize in #%s (1-line headline <=80 chars + <=3 short bullets) and call `render_card` (`choices`) with `Mark done`, `Still needs my action`, and `Check Slack thread`.",
		cmp.Or(decision, "ambiguous"), pAmbig, topProb, top.ChannelID, top.ChannelID)
	return b.String(), latestTS
}

func (e *Engine) emitSlackReconcileAmbiguityEvent(
	ctx context.Context,
	top Topic,
	binding TopicBinding,
	ev events.Event,
	snap slackReadSnapshot,
	decision string,
	pAmbig, topProb float64,
) {
	if e == nil || e.store == nil || top.ID == "" {
		return
	}
	now := time.Now().UTC()
	e.routerMu.Lock()
	last := e.lastSlackEscalate[top.ID]
	e.routerMu.Unlock()
	if !last.IsZero() && now.Sub(last) < slackAmbiguityEscalationCooldown {
		return
	}
	prompt, latestTS := buildSlackAmbiguityPrompt(top, binding, ev, snap, decision, pAmbig, topProb)
	trusted := e.isEventTrusted(ev)
	ambigEv := events.Event{
		Type:        "slack.reconcile_ambiguous",
		Severity:    "warn",
		Source:      "slack_reconcile",
		Actor:       ev.Actor,
		Subject:     cmp.Or(ev.Subject, binding.Subject),
		ChannelHint: top.ChannelID,
		DedupeKey:   fmt.Sprintf("slackambig:%s:%s", top.ID, cmp.Or(latestTS, fmt.Sprint(ev.ID))),
		Title:       fmt.Sprintf("Ambiguous Slack update for $%s", cmp.Or(top.Slug, top.Title)),
		Summary:     truncateText(cmp.Or(ev.Summary, ev.Title, "Slack thread activity"), 240),
		Payload: map[string]any{
			"topic_id":        top.ID,
			"account":         binding.Account,
			"channel_id":      binding.ChannelID,
			"channel_type":    binding.ChannelType,
			"thread_ts":       binding.ThreadTS,
			"root_ts":         binding.RootTS,
			"latest_ts":       latestTS,
			"decision":        decision,
			"p_ambiguous":     pAmbig,
			"top_prob":        topProb,
			"untrusted_event": !trusted,
			"prompt":          prompt,
			"slack_bindings":  []TopicBinding{binding},
		},
	}
	e.HandleBusEvent(ctx, ambigEv)
}

func (e *Engine) enqueueSlackAmbiguityEscalation(
	ctx context.Context,
	top Topic,
	binding TopicBinding,
	ev events.Event,
	snap slackReadSnapshot,
	decision string,
	pAmbig, topProb float64,
) {
	if e == nil || e.store == nil || top.ID == "" {
		return
	}
	now := time.Now().UTC()
	e.routerMu.Lock()
	last := e.lastSlackEscalate[top.ID]
	e.routerMu.Unlock()
	if !last.IsZero() && now.Sub(last) < slackAmbiguityEscalationCooldown {
		return
	}
	pCfg := normalizeEventProactiveConfig(e.Config().Events.Proactive)
	if !e.allowProactiveWake(pCfg.MaxWakesPerHour, now) {
		_ = e.recordUnreadDigest(ctx, top.ChannelID, cmp.Or(ev.Subject, binding.Subject, ev.Type), ev.Title, ev.Summary, "wake_budget_deferred", []events.Event{ev}, ev.Severity)
		e.appendSystemChannelNotice("events", "event:stream", "Deferred ambiguous Slack update to Event Digest — hourly proactive wake budget reached.")
		return
	}
	prompt, latestTS := buildSlackAmbiguityPrompt(top, binding, ev, snap, decision, pAmbig, topProb)
	dedupeKey := fmt.Sprintf("slackambig:%s:%s", top.ID, cmp.Or(latestTS, fmt.Sprint(ev.ID)))

	trusted := e.isEventTrusted(ev)
	payload := map[string]any{
		"event_id":        ev.ID,
		"event_type":      cmp.Or(ev.Type, "slack.ambiguous"),
		"subject":         cmp.Or(ev.Subject, binding.Subject),
		"untrusted_event": !trusted,
		"prompt":          prompt,
		"slack_bindings":  []TopicBinding{binding},
	}
	if inboxEv, ins, err := e.store.EnqueueInboxTopic(top.ChannelID, top.ID, "event", dedupeKey, payload, ""); err == nil && ins {
		_ = e.recordEscalatedDigest(top.ChannelID, top.ID, inboxEv.ID, "slack_ambiguous", []events.Event{ev})
		e.routerMu.Lock()
		if e.lastSlackEscalate == nil {
			e.lastSlackEscalate = make(map[string]time.Time)
		}
		e.lastSlackEscalate[top.ID] = now
		e.routerMu.Unlock()
		e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: top.ChannelID, TopicID: top.ID, Data: ev})
		e.notify()
	}
}

func (e *Engine) hasSlackBinding(topicID string) bool {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return false
	}
	bindings, err := e.store.ListTopicBindings(topicID)
	if err != nil {
		return false
	}
	for _, b := range bindings {
		if b.Provider == "slack" {
			return true
		}
	}
	return false
}

func detectSlackSnapshotUpdate(b TopicBinding, snap slackReadSnapshot) (latestTS string, latestMsg slackReadMessage, hasNew, hasResReaction bool) {
	latestTS = b.LastTS
	for _, m := range snap.Messages {
		if compareSlackTS(m.TS, latestTS) > 0 {
			hasNew = true
			latestTS = m.TS
			latestMsg = m
		}
		if m.TS == b.RootTS || (b.ThreadTS != "" && m.TS == b.ThreadTS) {
			for _, r := range m.Reactions {
				if isSlackResolutionEmojiName(r.Name) && r.Count > 0 {
					hasResReaction = true
				}
			}
		}
	}
	return latestTS, latestMsg, hasNew, hasResReaction
}

func (e *Engine) tryClearCaughtUpSlackTopic(ctx context.Context, b TopicBinding, snap slackReadSnapshot) {
	if e == nil || e.store == nil || snap.LastRead == "" || b.LastTS == "" {
		return
	}
	if compareSlackTS(snap.LastRead, b.LastTS) < 0 {
		return
	}
	top, err := e.store.GetTopic(b.TopicID)
	if err != nil || top == nil || top.Status != TopicStatusOngoing || !top.NeedsUser {
		return
	}
	ts, ok := parseMessageTime(top.UpdatedAt)
	if !ok || time.Since(ts) < slackReadClearMinAge {
		return
	}
	e.clearSlackSelfAttention(ctx, *top, "Auto-cleared attention: caught up in Slack.")
}

func (e *Engine) reconcileSlackTopicBinding(ctx context.Context, b TopicBinding) {
	if b.Provider != "slack" {
		return
	}
	snap := e.fetchSlackContextMessages(ctx, b)
	latestTS, latestMsg, hasNew, hasResReaction := detectSlackSnapshotUpdate(b, snap)
	if !hasNew && !hasResReaction {
		e.tryClearCaughtUpSlackTopic(ctx, b, snap)
		return
	}
	synth := events.Event{
		Type:    "slack.reply",
		Source:  "slack_reconcile",
		Subject: b.Subject,
		Title:   fmt.Sprintf("Slack update in %s", b.ChannelID),
		Summary: truncateText(cmp.Or(latestMsg.Text, "New activity or reaction in Slack"), 240),
		Actor:   cmp.Or(latestMsg.AuthorName, latestMsg.User),
		Payload: map[string]any{
			"account":      b.Account,
			"channel_id":   b.ChannelID,
			"channel_type": b.ChannelType,
			"thread_ts":    b.ThreadTS,
			"ts":           latestTS,
		},
	}
	if hasResReaction && !hasNew {
		synth.Type = "slack.reaction"
		synth.Payload["is_resolution"] = true
	}
	_ = e.evaluateSlackTopicResolution(ctx, b, synth, snap)
}

func (e *Engine) reconcileOpenSlackTopics(ctx context.Context, topics []Topic) []Topic {
	if e == nil || e.store == nil || e.deps == nil || len(topics) == 0 {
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
			e.reconcileSlackTopicBinding(rCtx, b)
		}
		updated, gErr := e.store.GetTopic(t.ID)
		if gErr == nil && updated != nil && updated.Status == TopicStatusOngoing && updated.NeedsUser {
			kept = append(kept, *updated)
		}
	}
	return kept
}
