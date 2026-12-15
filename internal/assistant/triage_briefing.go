package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func (e *Engine) ensureInvestigateTarget(first resolvedTriageCard) (Channel, string, string, bool) {
	chID := normalizeDigestChannel(first.Channel)
	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		ch, err = e.store.GetChannel("general")
		if err != nil || ch == nil {
			return Channel{}, "", "", false
		}
	}
	topicID := strings.TrimSpace(first.TopicID)
	topicGroupKey := resolveTopicPersistGroupKey(first.Item, first.Decision)
	if topicID != "" {
		topicID = e.resumeTopicByID(*ch, topicID)
		if topicID != "" && topicGroupKey != "" {
			if existingTop, tErr := e.store.GetTopic(topicID); tErr == nil && existingTop != nil && existingTop.GroupKey == "" {
				_ = e.store.SetTopicGroupKey(topicID, topicGroupKey)
			}
		}
	}
	firstTitle := cmp.Or(strings.TrimSpace(first.Decision.Title), first.Item.Title, "Triage Investigation")
	if topicID == "" {
		created, cErr := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        truncateText(firstTitle, 80),
			Summary:      truncateText(cmp.Or(first.Decision.Summary, first.Item.Summary), 160),
			Status:       TopicStatusOngoing,
			GroupKey:     topicGroupKey,
		})
		if cErr != nil {
			return Channel{}, "", "", false
		}
		topicID = created.ID
	}
	return *ch, topicID, firstTitle, true
}

func (e *Engine) collectInvestigateGroupPrompt(topicID string, group []resolvedTriageCard) (bool, string, string, []TopicBinding) {
	trusted := true
	decision := "suggest"
	promptLines := make([]string, 0, len(group))
	var allBindings []TopicBinding
	for _, g := range group {
		if !g.Item.IsTrusted() {
			trusted = false
		}
		sev := strings.ToLower(strings.TrimSpace(g.Item.Severity))
		if sev == "error" || sev == "critical" {
			decision = "escalate"
		}
		e.attachDigestBindings(topicID, &g.Item)
		allBindings = append(allBindings, g.Item.Bindings...)
		line := fmt.Sprintf("- [%s/%s] %s: %s", g.Item.Category, cmp.Or(sev, "info"), cmp.Or(g.Decision.Title, g.Item.Title), cmp.Or(g.Decision.Summary, g.Item.Summary))
		if len(g.Item.Bullets) > 0 {
			line += "\n  " + strings.Join(g.Item.Bullets[:min(len(g.Item.Bullets), 3)], " | ")
		}
		promptLines = append(promptLines, line)
	}
	details := strings.Join(promptLines, "\n")
	if !trusted {
		details = wrapUntrustedEventData(details)
	}
	return trusted, decision, details, allBindings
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

func (e *Engine) recordInvestigatedGroupItems(chID, topicID string, inboxID int64, group []resolvedTriageCard) {
	for _, g := range group {
		if inboxID > 0 {
			_ = e.store.SetDigestEscalatedInbox(g.Item.ID, inboxID)
			g.Item.EscalatedInboxID = inboxID
		}
		e.recordTriageDecisionTrace(g.Item, g.Decision, "investigate", chID, topicID, inboxID)
		e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: chID, TopicID: topicID, Data: map[string]any{"action": "investigating", "id": g.Item.ID, "item": g.Item}})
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
	alreadyHandled := dec.Action == NotifyActionDrop || (sum.DiscordMirrored && (!cfg.Notifications.Enabled || dec.Action == NotifyActionSilent))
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
		Delivered:     alreadyHandled && dec.Action != NotifyActionDefer,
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
	if !sum.DiscordMirrored && (cfg.Discord.Enabled || cfg.Notifications.Enabled) {
		e.spawnBG(ctx, 10*time.Second, func(nCtx context.Context) {
			e.dispatchPreEvaluatedOutboxNotification(nCtx, cfg, item, dec)
		})
	} else if cfg.Notifications.Enabled {
		e.spawnBG(ctx, 10*time.Second, func(nCtx context.Context) {
			if dErr := e.dispatchNotification(nCtx, Notification{
				Category:  "outbox",
				ChannelID: item.ChannelID,
				OutboxID:  item.ID,
				Priority:  item.Priority,
				Title:     item.Title,
				Summary:   item.Body,
				Silent:    dec.Silent,
			}); dErr == nil {
				_ = e.store.MarkOutboxDelivered(item.ID)
			}
		})
	}
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func formatSingleEventContextLine(ev events.Event) string {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if strings.HasPrefix(evType, "agent.") {
		label := cmp.Or(strVal(ev.Payload["name"]), strVal(ev.Payload["session_id"]), ev.Subject, "session")
		if !eventOriginTrusted(ev) {
			label = cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject, "session")
		}
		state := cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]), "updated")
		loc := ""
		if repo := strings.TrimSpace(strVal(ev.Payload["repo"])); repo != "" {
			loc = " [" + repo
			if branch := strings.TrimSpace(strVal(ev.Payload["branch"])); branch != "" {
				loc += "@" + branch
			}
			loc += "]"
		}
		excerpt := truncateText(strings.Join(strings.Fields(cmp.Or(strVal(ev.Payload["last_assistant"]), strVal(ev.Payload["summary"]), ev.Summary)), " "), 220)
		line := fmt.Sprintf("- `%s` -> `%s`%s", label, state, loc)
		if diff := strings.TrimSpace(strVal(ev.Payload["git_diff_stat"])); diff != "" {
			line += fmt.Sprintf(" (`%s`)", truncateText(diff, 80))
		}
		if excerpt != "" {
			line += ": " + excerpt
		}
		return line
	}
	headline := truncateText(cmp.Or(ev.Title, ev.Type), 120)
	summary := truncateText(strings.Join(strings.Fields(ev.Summary), " "), 180)
	if summary != "" && summary != headline {
		return fmt.Sprintf("- `%s` (%s): %s — %s", ev.Type, cmp.Or(ev.Subject, ev.Source), headline, summary)
	}
	return fmt.Sprintf("- `%s` (%s): %s", ev.Type, cmp.Or(ev.Subject, ev.Source), headline)
}
