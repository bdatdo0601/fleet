package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

func (e *Engine) resolveOrCreateTriageTopic(
	chID string,
	pkt DigestPacket,
	dec triageDecisionItem,
	explicitTopicID string,
) (Channel, Topic, error) {
	routeRes := e.RouteDigestPacketToOngoingTopic(pkt, explicitTopicID)
	if routeRes.Topic != nil {
		if ch, cErr := e.store.GetChannel(routeRes.Topic.ChannelID); cErr == nil && ch != nil {
			_ = e.store.TouchTopic(routeRes.Topic.ID, "")
			e.bindNarrowKeysToTopic(routeRes.Topic.ID, []string{pkt.TraceKey, pkt.Subject}, pkt.Bindings)
			return *ch, *routeRes.Topic, nil
		}
	}

	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		chID = "general"
		ch, err = e.store.GetChannel(chID)
		if err != nil || ch == nil {
			return Channel{}, Topic{}, fmt.Errorf("target channel unavailable")
		}
	}
	title := cmp.Or(strings.TrimSpace(dec.Headline), pkt.Title, "Event Escalation")
	summary := cmp.Or(strings.TrimSpace(dec.Summary), pkt.Summary, pkt.Title)
	predID := ""
	if routeRes.Predecessor != nil {
		predID = routeRes.Predecessor.ID
	}
	top, cErr := e.store.CreateTopic(Topic{
		ChannelID:            ch.ID,
		ContextEpoch:         ch.ContextEpoch,
		Title:                truncateText(title, 80),
		Summary:              truncateText(summary, 160),
		Origin:               "event",
		ContinuedFromTopicID: predID,
		Status:               TopicStatusOngoing,
	})
	if cErr != nil {
		return Channel{}, Topic{}, cErr
	}
	e.bindNarrowKeysToTopic(top.ID, []string{pkt.TraceKey, pkt.Subject}, pkt.Bindings)
	return *ch, top, nil
}

func (e *Engine) attachPacketBindingsToTopic(topicID string, pkt DigestPacket) {
	if e == nil || e.store == nil || topicID == "" {
		return
	}
	var convBindings, opsBindings []TopicBinding
	for _, b := range pkt.Bindings {
		b.TopicID = topicID
		switch strings.ToLower(strings.TrimSpace(b.Provider)) {
		case "github", "agent", "infra", "ops":
			opsBindings = append(opsBindings, b)
		default:
			convBindings = append(convBindings, b)
		}
	}
	if len(convBindings) > 0 {
		e.bindTopicConversationContexts(topicID, convBindings)
	}
	if len(opsBindings) > 0 {
		e.bindTopicOpsContexts(topicID, opsBindings)
	}
}

func attachSplitBindingsToPayload(payload map[string]any, allBindings []TopicBinding) {
	var convBindings, opsBindings []TopicBinding
	for _, b := range allBindings {
		switch strings.ToLower(strings.TrimSpace(b.Provider)) {
		case "github", "agent", "infra", "ops":
			opsBindings = append(opsBindings, b)
		default:
			convBindings = append(convBindings, b)
		}
	}
	if len(convBindings) > 0 {
		payload["conversation_bindings"] = convBindings
	}
	if len(opsBindings) > 0 {
		payload["ops_bindings"] = opsBindings
	}
}

func (e *Engine) emitRolledUpTriageNotifications(ctx context.Context, cfg Config, byChannel map[string]*triageChannelNotifySummary, now time.Time) {
	if len(byChannel) == 0 {
		return
	}
	channels := make([]string, 0, len(byChannel))
	for chID := range byChannel {
		channels = append(channels, chID)
	}
	slices.Sort(channels)
	for _, chID := range channels {
		if sum := byChannel[chID]; sum != nil && len(sum.Titles) > 0 {
			e.emitChannelOutboxRollup(ctx, cfg, chID, sum, now)
		}
	}
}

func (e *Engine) emitChannelOutboxRollup(ctx context.Context, cfg Config, chID string, sum *triageChannelNotifySummary, now time.Time) {
	dec := sum.Decision
	if dec.Action == NotifyActionDrop {
		return
	}
	loud := dec.Action == NotifyActionNotify || dec.Action == NotifyActionUrgent
	summaryTitle := fmt.Sprintf("Triage Briefing in #%s (%d item%s)", chID, len(sum.Titles), pluralS(len(sum.Titles)))
	body := "- " + strings.Join(sum.Titles[:min(len(sum.Titles), 5)], "\n- ")
	prio := "normal"
	if dec.Action == NotifyActionUrgent {
		prio = "urgent"
	} else if !loud {
		prio = "low"
	}
	actorLabel := cmp.Or(sum.ActorType, ActorTypePolicy)
	if sum.ActorID != "" {
		actorLabel += ":" + sum.ActorID
	}
	item, oErr := e.store.AddOutboxWithOptions(OutboxInput{
		ChannelID:     chID,
		Priority:      prio,
		Title:         summaryTitle,
		Body:          body,
		Actionable:    loud,
		TimeSensitive: dec.Action == NotifyActionUrgent,
		NotifyAction:  string(dec.Action),
		NotifyActor:   actorLabel,
		NotifyReason:  dec.Reason,
		Delivered:     dec.Action == NotifyActionSilent && !cfg.Discord.Enabled,
	})
	if oErr != nil {
		return
	}
	e.publishEvent(StreamEvent{Type: "outbox", ChannelID: chID, Data: item})
	if loud && (sum.DiscordMirrored || cfg.Notifications.Enabled) {
		e.recordLoudPing(now)
	}
	if item.Delivered || dec.Action == NotifyActionDefer || !priorityMeetsMin(item.Priority, cfg.Notifications.MinPriority) {
		return
	}
	if cfg.Discord.Enabled || cfg.Notifications.Enabled {
		e.spawnBG(ctx, 10*time.Second, func(nCtx context.Context) {
			e.dispatchPreEvaluatedOutboxNotification(nCtx, cfg, item, dec)
		})
	}
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
