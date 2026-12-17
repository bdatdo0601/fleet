package assistant

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func (e *Engine) resolveOpenDigestsAsHandled(
	items []DigestItem,
	match func(DigestItem) bool,
	note, defaultNote, readSource, reason string,
	now time.Time,
) int {
	nowISO := formatTimerUTC(now.UTC())
	resolved := 0
	reasonText := cmp.Or(strings.TrimSpace(note), defaultNote)
	for _, it := range items {
		if !match(it) {
			continue
		}
		if _, committed, uErr := e.store.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
			Status:             DigestStatusHandled,
			TriageNote:         reasonText,
			ReviewedEventCount: it.EventCount,
			ReadSource:         readSource,
			DispositionReason:  reason,
			NowISO:             nowISO,
		}); uErr == nil && committed {
			resolved++
			_, _ = e.store.RecordEventDecision(EventDecision{
				DigestID:  it.ID,
				Stage:     DecisionStageUser,
				Outcome:   DigestStatusHandled,
				ActorType: ActorTypeSystem,
				ActorID:   reason,
				Reason:    reasonText,
				ChannelID: it.SuggestedChannel,
				CreatedAt: nowISO,
			})
			e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "id": it.ID}})
		}
	}
	if resolved > 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "action": "handled"}})
	}
	return resolved
}

func (e *Engine) resolveOpenDigestBySession(ctx context.Context, sid, note string, now time.Time) {
	cleanSID := strings.TrimSpace(sid)
	if e == nil || e.store == nil || cleanSID == "" {
		return
	}
	nowISO := formatTimerUTC(now.UTC())
	resolvedBriefingIDs, _ := e.store.AutoResolveActiveBriefingItemsReturningIDs(
		func(it DigestItem) bool {
			return !needsFollowUp(it) && (strings.EqualFold(strings.TrimSpace(it.SessionID), cleanSID) ||
				strings.EqualFold(strings.TrimSpace(it.Subject), cleanSID))
		},
		"agent_transition",
		cmp.Or(strings.TrimSpace(note), "Agent session transitioned"),
		nowISO,
	)
	for _, id := range resolvedBriefingIDs {
		e.closeLinkedTopicsForDigest(ctx, id)
	}
	resolvedBriefing := len(resolvedBriefingIDs)
	items, err := e.store.ListDigestItems(DigestStatusOpen, "agent", "", 100)
	if err != nil {
		if resolvedBriefing > 0 {
			e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "action": "auto_resolved"}})
		}
		return
	}
	n := e.resolveOpenDigestsAsHandled(
		items,
		func(it DigestItem) bool {
			return !needsFollowUp(it) && (strings.EqualFold(strings.TrimSpace(it.SessionID), cleanSID) ||
				strings.EqualFold(strings.TrimSpace(it.Subject), cleanSID))
		},
		note,
		"Agent session transitioned",
		"agent_resolved",
		"agent_transition",
		now,
	)
	if resolvedBriefing > 0 && n == 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "action": "auto_resolved"}})
	}
}

func (e *Engine) resolveUnreadDigestBySubject(ctx context.Context, subject, note string, now time.Time) int {
	cleanSubj := strings.TrimSpace(subject)
	if e == nil || e.store == nil || cleanSubj == "" {
		return 0
	}
	nowISO := formatTimerUTC(now.UTC())
	resolvedBriefingIDs, _ := e.store.AutoResolveActiveBriefingItemsReturningIDs(
		func(it DigestItem) bool {
			return strings.EqualFold(strings.TrimSpace(it.Subject), cleanSubj)
		},
		"ops_resolution",
		cmp.Or(strings.TrimSpace(note), "Resolved by incoming completion/merge"),
		nowISO,
	)
	for _, id := range resolvedBriefingIDs {
		e.closeLinkedTopicsForDigest(ctx, id)
	}
	resolvedBriefing := len(resolvedBriefingIDs)
	items, err := e.store.ListDigestItems(DigestStatusOpen, "", "", 100)
	if err != nil {
		if resolvedBriefing > 0 {
			e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "action": "auto_resolved"}})
		}
		return resolvedBriefing
	}
	openResolved := e.resolveOpenDigestsAsHandled(
		items,
		func(it DigestItem) bool {
			return strings.EqualFold(strings.TrimSpace(it.Subject), cleanSubj)
		},
		note,
		"Resolved by incoming completion/merge",
		"ops_resolved",
		"ops_resolution",
		now,
	)
	if resolvedBriefing > 0 && openResolved == 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "action": "auto_resolved"}})
	}
	return openResolved + resolvedBriefing
}

func (e *Engine) handleActiveBriefingConversationEvent(
	ctx context.Context,
	ev events.Event,
	conv conversationPayload,
	isCancel, isOwnerReply bool,
	nowISO string,
) {
	if isCancel || isOwnerReply {
		reason := "owner_replied_in_conversation"
		note := "Owner replied in conversation"
		if isCancel {
			reason = "conversation_cancelled"
			note = "Cancelled or resolved by self action"
		}
		subj := conversationDigestSubject(conv, ev)
		if resolvedIDs, _ := e.store.AutoResolveActiveBriefingItemsReturningIDs(
			func(it DigestItem) bool {
				if subj != "" && strings.EqualFold(strings.TrimSpace(it.Subject), subj) {
					return true
				}
				return matchActiveBriefingConversation(it, conv.Provider, conv.ChannelID, conv.ThreadID)
			},
			reason, note, nowISO,
		); len(resolvedIDs) > 0 {
			for _, id := range resolvedIDs {
				e.closeLinkedTopicsForDigest(ctx, id)
			}
			e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "action": "auto_resolved", "count": len(resolvedIDs)}})
		}
		return
	}
	if conv.ChannelID != "" || ev.Subject != "" {
		if bumped := e.store.BumpActiveBriefingRecheckByMatch(conv.Provider, ev.Subject, conv.Provider, conv.ChannelID, conv.ThreadID, nowISO); bumped > 0 {
			e.enqueueDueBriefingRechecks(ctx, nowISO)
			e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "action": "recheck_due", "count": bumped}})
		}
	}
}

func (e *Engine) cancelMatchedDigestForConversation(ev events.Event, matched *DigestItem, nowISO string) bool {
	if matched == nil {
		return false
	}
	_, _ = e.store.UpdateDigestItemTriage(matched.ID, TriageDigestUpdate{
		Status:             DigestStatusHandled,
		TriageNote:         "Cancelled or resolved by self action",
		ReviewedEventCount: matched.EventCount,
		ReadSource:         "self_cancel",
		DispositionReason:  "conversation_cancelled",
		NowISO:             nowISO,
	})
	_, _ = e.store.RecordEventDecision(EventDecision{
		RawEventID: ev.ID,
		DigestID:   matched.ID,
		Stage:      DecisionStageUser,
		Outcome:    DigestStatusHandled,
		ActorType:  ActorTypeUser,
		ActorID:    "self_cancel",
		Reason:     "Cancelled or resolved by self action",
		ChannelID:  matched.SuggestedChannel,
		CreatedAt:  nowISO,
	})
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "id": matched.ID}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": matched.ID}})
	return true
}

func briefingItemMatchesClosedTopic(it DigestItem, top *Topic, bindings []TopicBinding) bool {
	if top == nil || strings.TrimSpace(it.EscalatedTopicID) != "" || isDigestItemBriefingAction(it) || needsFollowUp(it) {
		return false
	}
	if sid := strings.TrimSpace(it.SessionID); sid != "" {
		for _, activeSID := range top.ActiveSessions {
			if strings.EqualFold(strings.TrimSpace(activeSID), sid) {
				return true
			}
		}
	}
	if gk := strings.TrimSpace(top.GroupKey); gk != "" && strings.Contains(gk, ":") {
		if detGK := deriveDeterministicGroupKey(it); detGK != "" && strings.EqualFold(detGK, gk) {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(it.BriefingGroupKey), gk) {
			return true
		}
	}
	for _, tb := range bindings {
		if tb.Subject != "" && strings.EqualFold(strings.TrimSpace(tb.Subject), strings.TrimSpace(it.Subject)) {
			return true
		}
		hasThreadOrDM := tb.ThreadTS != "" || strings.EqualFold(strings.TrimSpace(tb.ChannelType), "im")
		if tb.ChannelID != "" && hasThreadOrDM && matchActiveBriefingConversation(it, tb.Provider, tb.ChannelID, tb.ThreadTS) {
			return true
		}
	}
	return false
}

func (e *Engine) autoResolveBriefingForClosedTopic(topicID, closedStatus, nowISO string) {
	cleanTopicID := strings.TrimSpace(topicID)
	if e == nil || e.store == nil || cleanTopicID == "" {
		return
	}
	top, err := e.store.GetTopic(cleanTopicID)
	if err != nil || top == nil {
		return
	}
	bindings, _ := e.store.ListTopicBindings(top.ID)
	note := "Linked topic closed"
	if st := strings.TrimSpace(closedStatus); st != "" {
		note = "Linked topic marked " + st
	}
	resolvedIDs, rErr := e.store.AutoResolveActiveBriefingItemsReturningIDs(
		func(it DigestItem) bool {
			if !briefingItemMatchesClosedTopic(it, top, bindings) {
				return false
			}
			ongoing, oErr := e.store.ListOngoingTopicIDsForBriefing(it.ID)
			return oErr == nil && len(ongoing) == 0
		},
		"topic_closed",
		note,
		nowISO,
	)
	if rErr != nil || len(resolvedIDs) == 0 {
		return
	}
	e.publishEvent(StreamEvent{
		Type:      "digest_updated",
		ChannelID: top.ChannelID,
		TopicID:   top.ID,
		Data:      map[string]any{"action": "topic_closed", "topic_id": top.ID, "count": len(resolvedIDs)},
	})
	e.publishEvent(StreamEvent{
		Type: "attention_updated",
		Data: map[string]any{"kind": "briefing", "action": "auto_resolved", "topic_id": top.ID, "count": len(resolvedIDs)},
	})
}
