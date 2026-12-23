package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func conversationBindingMatchesEvent(b TopicBinding, conv conversationPayload) bool {
	if !strings.EqualFold(b.Provider, conv.Provider) {
		return false
	}
	if b.Account != "" && conv.Account != "" && !strings.EqualFold(b.Account, conv.Account) {
		return false
	}
	if b.ChannelID == "" || conv.ChannelID == "" || !strings.EqualFold(b.ChannelID, conv.ChannelID) {
		return false
	}
	prov := strings.ToLower(strings.TrimSpace(conv.Provider))
	if prov == "signal" || prov == "imessage" {
		return true
	}
	if conv.ThreadID != "" && b.ThreadTS != "" {
		return conv.ThreadID == b.ThreadTS
	}
	return conv.ThreadID == "" || b.ThreadTS == ""
}

func (e *Engine) findLiveConversationBriefings(ev events.Event, conv conversationPayload) []BriefingItem {
	if e == nil || e.store == nil {
		return nil
	}
	traceKey := strings.ToLower(strings.TrimSpace(deriveEventTraceKey(ev)))
	items, err := e.store.ListLiveBriefingItems("")
	if err != nil || len(items) == 0 {
		return nil
	}
	var matches []BriefingItem
	for _, it := range items {
		if traceKey != "" && strings.EqualFold(it.TraceKey, traceKey) {
			matches = append(matches, it)
			continue
		}
		for _, b := range it.Bindings {
			if conversationBindingMatchesEvent(b, conv) {
				matches = append(matches, it)
				break
			}
		}
	}
	return matches
}

func removeUserOwnedOpenLoops(loops []PacketOpenLoop) []PacketOpenLoop {
	if len(loops) == 0 {
		return nil
	}
	var out []PacketOpenLoop
	for _, ol := range loops {
		if strings.EqualFold(strings.TrimSpace(ol.Owner), "user") {
			continue
		}
		out = append(out, ol)
	}
	return out
}

func updateConversationBlockSelfReply(blocks []BriefingBlock, conv conversationPayload, replyText, nowISO string) []BriefingBlock {
	data := map[string]any{
		"provider":        cmp.Or(conv.Provider, "message"),
		"room":            cmp.Or(conv.ChannelName, conv.ChannelID),
		"sender":          "You",
		"preview":         truncateText(strings.TrimSpace(replyText), 200),
		"awaiting_from":   "other",
		"user_replied_at": nowISO,
	}
	for _, b := range blocks {
		if b.Kind == BlockKindConversation {
			merged := make(map[string]any, len(b.Data)+3)
			maps.Copy(merged, b.Data)
			merged["awaiting_from"] = "other"
			merged["user_replied_at"] = nowISO
			if strings.TrimSpace(replyText) != "" {
				merged["last_reply"] = truncateText(strings.TrimSpace(replyText), 160)
			}
			data = merged
			break
		}
	}
	return UpsertBriefingBlock(blocks, BriefingBlock{
		Kind: BlockKindConversation,
		Tone: "info",
		Data: data,
	})
}

// reconcileConversationBriefingOnEvent synchronously reconciles live conversation Briefings
// when the user sends a reply (conv.IsSelf=true), bypassing settle windows and LLM latency.
func (e *Engine) reconcileConversationBriefingOnEvent(_ context.Context, ev events.Event) bool {
	if e == nil || e.store == nil {
		return false
	}
	conv, ok := extractConversationPayload(ev)
	if !ok || !conv.IsSelf || conv.IsResolution || conv.IsDelegation || conv.AuthorizedDelegation {
		return false
	}
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(ev.Type)), ".delegation") {
		return false
	}
	matches := e.findLiveConversationBriefings(ev, conv)
	if len(matches) == 0 {
		return false
	}
	now := e.nowUTC()
	nowISO := formatTimerUTC(now.UTC())
	reconciledAny := false
	for _, br := range matches {
		newState := br.State
		if newState == BriefingStateNeedsInput || newState == BriefingStateActive {
			newState = BriefingStateWatching
		}
		loops := removeUserOwnedOpenLoops(br.OpenLoops)
		blocks := updateConversationBlockSelfReply(br.CardBlocks, conv, cmp.Or(ev.Summary, ev.Title), nowISO)
		updated, err := e.store.UpdateBriefingFromTriage(br.ID, BriefingUpdatePatch{
			State:          newState,
			Urgency:        "fyi",
			AttentionKind:  AttentionWaitingOther,
			LiveStatus:     "You replied · waiting on reply",
			OpenLoops:      loops,
			ReplaceLoops:   true,
			CardBlocks:     blocks,
			WatchCondition: cmp.Or(br.WatchCondition, "Waiting on reply in "+cmp.Or(conv.ChannelName, conv.Provider)),
			NextCheckAt:    formatTimerUTC(now.UTC().Add(30 * time.Minute)),
			ExpiresAt:      formatTimerUTC(now.UTC().Add(24 * time.Hour)),
		}, "", "")
		if err != nil {
			continue
		}
		reconciledAny = true
		_, _ = e.store.RecordEventDecision(EventDecision{
			BriefingID: updated.ID,
			Stage:      "reconcile",
			Outcome:    "user_replied",
			ActorType:  ActorTypeSystem,
			ActorID:    "conv_reconcile",
			Reason:     "User replied in " + cmp.Or(conv.Provider, "conversation"),
			ChannelID:  updated.ChannelID,
			CreatedAt:  nowISO,
		})
		e.publishEvent(StreamEvent{
			Type: "briefing_updated",
			Data: map[string]any{"action": "reconciled", "id": updated.ID, "item": updated},
		})
	}
	if reconciledAny {
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "briefing", "action": "user_replied"},
		})
	}
	return reconciledAny
}

func isNestedSelfEchoPayload(evType, payloadExcerpt string) bool {
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(evType)), ".delegation") {
		return false
	}
	if strings.TrimSpace(payloadExcerpt) == "" {
		return false
	}
	var payload map[string]any
	if json.Unmarshal([]byte(payloadExcerpt), &payload) != nil {
		return false
	}
	if b, _ := payload["is_delegation"].(bool); b {
		return false
	}
	if b, _ := payload["authorized_delegation"].(bool); b {
		return false
	}
	if conv, ok := payload["conversation"].(map[string]any); ok {
		if b, _ := conv["is_resolution"].(bool); b {
			return false
		}
		if b, _ := conv["is_delegation"].(bool); b {
			return false
		}
		if b, _ := conv["authorized_delegation"].(bool); b {
			return false
		}
		if b, _ := conv["is_self"].(bool); b {
			return true
		}
	}
	return false
}
