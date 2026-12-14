package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func (e *Engine) resolveEscalationTargetChannel(ev events.Event, requested string) (Channel, error) {
	candidates := []string{
		normalizeChannelIDValue(requested),
		resolveEventTargetChannel(e.Config().Events, ev),
		"general",
	}
	for _, chID := range candidates {
		if chID == "" || chID == "events" || !isValidAssistantChannelID(chID) {
			continue
		}
		if ch, err := e.store.GetChannel(chID); err == nil && ch != nil {
			return *ch, nil
		}
	}
	return Channel{}, newErr("target channel unavailable", http.StatusServiceUnavailable)
}

func (e *Engine) resolveOrCreateEventTopic(ch Channel, ev events.Event, sessionID string) (string, error) {
	if sessionID != "" {
		if matches, err := e.store.FindOngoingTopicsBySession(sessionID); err == nil {
			for _, m := range matches {
				if m.ChannelID == ch.ID && m.ContextEpoch == ch.ContextEpoch {
					return m.ID, nil
				}
			}
		}
	}
	title := truncateText(cmp.Or(strings.TrimSpace(ev.Title), strings.TrimSpace(ev.Type), fmt.Sprintf("Event #%d", ev.ID)), 80)
	created, err := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        title,
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		return "", err
	}
	return created.ID, nil
}

func buildBusEventEscalationMessage(ev events.Event, category, repo, sessionID, cleanNote string) string {
	focusPrompt := cleanNote
	if focusPrompt == "" {
		focusPrompt = "Review this escalated event, check current status with read-only tools if helpful, and recommend next actions."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Escalated from Event Stream]\nEvent #%d | Type: %s | Severity: %s | Source: %s",
		ev.ID, ev.Type, cmp.Or(ev.Severity, "info"), cmp.Or(ev.Source, "fleet"))
	for _, kv := range [][2]string{
		{"Category", category},
		{"Actor", ev.Actor},
		{"Subject", ev.Subject},
		{"Repo", repo},
		{"Session", sessionID},
		{"Created", ev.CreatedAt},
	} {
		if kv[1] != "" {
			fmt.Fprintf(&b, " | %s: %s", kv[0], kv[1])
		}
	}
	if title := strings.TrimSpace(ev.Title); title != "" {
		fmt.Fprintf(&b, "\nTitle: %s\n", title)
	} else {
		b.WriteByte('\n')
	}
	if sum := strings.TrimSpace(ev.Summary); sum != "" && sum != ev.Title {
		fmt.Fprintf(&b, "Summary: %s\n", truncateText(sum, 600))
	}
	if last := strings.TrimSpace(strVal(ev.Payload["last_assistant"])); last != "" {
		fmt.Fprintf(&b, "Latest output excerpt: %s\n", truncateText(strings.Join(strings.Fields(last), " "), 400))
	}
	if len(ev.Payload) > 0 {
		if raw, err := json.Marshal(ev.Payload); err == nil && len(raw) > 2 {
			fmt.Fprintf(&b, "Payload: %s\n", truncateText(string(raw), 700))
		}
	}
	fmt.Fprintf(&b, "\nUser prompt / focus:\n%s", focusPrompt)
	return b.String()
}

// EscalateBusEvent promotes a structured Event Bus entry into an assistant topic in targetChannel.
func (e *Engine) EscalateBusEvent(ctx context.Context, eventID int64, targetChannel, userNote string) (map[string]any, error) {
	if e == nil || e.store == nil || e.deps == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if eventID <= 0 {
		return nil, newErr("event id is required", http.StatusBadRequest)
	}
	list, err := e.deps.ListEvents(events.Filter{ID: eventID, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, newErr(fmt.Sprintf("event %d not found", eventID), http.StatusNotFound)
	}
	ev := list[0]
	ch, err := e.resolveEscalationTargetChannel(ev, targetChannel)
	if err != nil {
		return nil, err
	}
	category, repo, sessionID, _ := inferDigestCategoryAndMeta([]events.Event{ev})
	topicID, err := e.resolveOrCreateEventTopic(ch, ev, sessionID)
	if err != nil {
		return nil, err
	}
	if sessionID != "" {
		e.bindTopicSession(topicID, sessionID)
	}

	cleanNote := strings.TrimSpace(userNote)
	trusted, trustSrc := e.evaluateEventTrustWithSource(ev)
	var untrustedRefs []UntrustedEventRef
	if !trusted {
		untrustedRefs = resolveEventUntrustedRefs(ev, trustSrc)
	}
	msg, inboxEv, _, qErr := e.enqueueMessageWithContext(ctx, ch.ID, buildBusEventEscalationMessage(ev, category, repo, sessionID, cleanNote), UserMessageOptions{
		TopicID:           topicID,
		Source:            "web",
		TriggerSource:     "user_escalate_event",
		TriggerActor:      ActorTypeUser,
		TriggerEventIDs:   []int64{ev.ID},
		UntrustedEvent:    !trusted,
		UntrustedEventSet: true,
		UntrustedEvents:   untrustedRefs,
	})
	if qErr != nil {
		return nil, qErr
	}

	nowISO := registry.NowISO()
	_, _ = e.store.RecordEventDecision(EventDecision{
		RawEventID:   ev.ID,
		InboxID:      inboxEv.ID,
		TopicID:      topicID,
		Stage:        DecisionStageUser,
		Outcome:      "escalate",
		ActorType:    ActorTypeUser,
		ActorID:      "user",
		Reason:       cmp.Or(cleanNote, "Escalated event from console"),
		TrustVerdict: map[bool]string{true: TrustVerdictTrusted, false: TrustVerdictUntrusted}[trusted],
		TrustSource:  trustSrc,
		ChannelID:    ch.ID,
		CreatedAt:    nowISO,
	})
	patKey := streamPatternKey(category, ev.Type, repo, ev.Subject)
	_ = e.store.RecordStreamFeedback(patKey, category, ev.Type, "escalate", ch.ID, cleanNote, nowISO)
	e.publishEvent(StreamEvent{
		Type:      "attention_updated",
		ChannelID: ch.ID,
		TopicID:   topicID,
		Data:      map[string]any{"kind": "event", "event_id": ev.ID, "action": "escalated"},
	})

	return map[string]any{
		"ok":         true,
		"event_id":   ev.ID,
		"channel_id": ch.ID,
		"topic_id":   topicID,
		"message_id": msg.ID,
	}, nil
}
