package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func evaluateIngressRules(cfg EventsConfig, ev events.Event) (*EventIngressRule, bool) {
	for i := range cfg.IngressRules {
		r := cfg.IngressRules[i]
		if r.Enabled != nil && !*r.Enabled {
			continue
		}
		if strings.TrimSpace(r.MatchQuery) == "" {
			continue
		}
		terms, err := parseStreamQuery(r.MatchQuery)
		if err != nil || len(terms) == 0 {
			continue
		}
		if matchStreamQueryTerms(terms, ev) {
			rCopy := r
			return &rCopy, true
		}
	}
	return nil, false
}

// TestIngressRule validates matchQuery and evaluates it against recent bus events without mutating state.
func (e *Engine) TestIngressRule(matchQuery string, limit int) (map[string]any, error) {
	clean := strings.TrimSpace(matchQuery)
	if clean == "" {
		return nil, newErr("match_query is required", 400)
	}
	terms, err := parseStreamQuery(clean)
	if err != nil {
		return nil, newErr("invalid match_query: "+err.Error(), 400)
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var evList []events.Event
	if e != nil && e.deps != nil {
		evList, _ = e.deps.ListEvents(events.Filter{Limit: limit})
	}
	samples := make([]map[string]any, 0, min(len(evList), 10))
	matched := 0
	for _, ev := range evList {
		if matchStreamQueryTerms(terms, ev) {
			matched++
			if len(samples) < 10 {
				samples = append(samples, map[string]any{
					"id":         ev.ID,
					"type":       ev.Type,
					"severity":   ev.Severity,
					"source":     ev.Source,
					"subject":    ev.Subject,
					"title":      ev.Title,
					"created_at": ev.CreatedAt,
				})
			}
		}
	}
	return map[string]any{
		"ok":            true,
		"total_checked": len(evList),
		"matched_count": matched,
		"samples":       samples,
	}, nil
}

func (e *Engine) stageEventToDigestForTriage(ctx context.Context, cfg EventsConfig, ev events.Event, targetChannel, reason string, now time.Time) {
	if eventMatchesMutes(ev, e.loadEventMutes(now)) {
		_ = e.recordNoiseDigest(resolveEventTargetChannel(cfg, ev), "muted", []events.Event{ev}, now)
		e.markEventsHandled(ev.ID)
		return
	}
	weight := eventSalienceWeight(cfg.Proactive, ev)
	if bias, _ := e.streamSalienceBias(ev); bias != 0 {
		weight += bias
	}
	if weight <= 0 {
		_ = e.recordNoiseDigest(resolveEventTargetChannel(cfg, ev), "low_salience", []events.Event{ev}, now)
		e.markEventsHandled(ev.ID)
		return
	}
	ch := cmp.Or(strings.TrimSpace(targetChannel), resolveEventTargetChannel(cfg, ev))
	_ = e.recordUnreadDigestWithPriorityAt(ctx, ch, cmp.Or(strings.TrimSpace(ev.Subject), ev.Type), ev.Title, ev.Summary, cmp.Or(reason, "triage_staged"), "", []events.Event{ev}, ev.Severity, now)
	e.markEventsHandled(ev.ID)
}

func (e *Engine) executeIngressRuleMatch(ctx context.Context, cfg Config, ev events.Event, rule *EventIngressRule, now time.Time) {
	ch := cmp.Or(rule.ChannelID, resolveEventTargetChannel(cfg.Events, ev))
	reason := "ingress_rule:" + rule.ID
	switch rule.Sink {
	case "noise":
		_ = e.recordNoiseDigest(ch, reason, []events.Event{ev}, now)
		e.markEventsHandled(ev.ID)
	case "digest":
		_ = e.recordUnreadDigestWithPriorityAt(ctx, ch, cmp.Or(strings.TrimSpace(ev.Subject), ev.Type), ev.Title, ev.Summary, reason, rule.Priority, []events.Event{ev}, ev.Severity, now)
		e.markEventsHandled(ev.ID)
	case "immediate":
		if rule.Priority == "urgent" {
			e.executeRoutedEventWithTopic(ctx, cfg, ev, routeEscalateGeneral, cmp.Or(rule.ChannelID, "general"), "")
			return
		}
		e.executeRoutedEventWithTopic(ctx, cfg, ev, routeWakeOps, ch, "")
	}
}

// DirectChannelNoticeInput describes a zero-turn direct notice posted into an assistant channel.
type DirectChannelNoticeInput struct {
	ChannelID   string
	Title       string
	Body        string
	Priority    string
	CooldownKey string
	Source      string
	Widgets     []WidgetPayload
	SkipOutbox  bool
}

// PostDirectChannelNotice posts a direct topicless notice in ChannelID (#general or #work), optionally recording outbox/Discord delivery.
func (e *Engine) PostDirectChannelNotice(ctx context.Context, in DirectChannelNoticeInput) (Message, map[string]any, error) {
	if e == nil || e.store == nil {
		return Message{}, nil, newErr("assistant store unavailable", 503)
	}
	cfg := e.Config()
	cleanPriority := strings.ToLower(cmp.Or(strings.TrimSpace(in.Priority), "normal"))
	if cleanPriority != "low" && cleanPriority != "urgent" {
		cleanPriority = "normal"
	}
	cleanKey := strings.TrimSpace(in.CooldownKey)
	if cleanKey != "" && cleanPriority != "urgent" {
		cooldown := time.Duration(cfg.Events.EscalationCooldownMinutes) * time.Minute
		e.routerMu.Lock()
		last := e.lastEscalate[cleanKey]
		if !last.IsZero() && time.Now().UTC().Sub(last) < cooldown {
			e.routerMu.Unlock()
			return Message{}, map[string]any{"escalated": false, "suppressed": "cooldown", "cooldown_key": cleanKey}, nil
		}
		e.lastEscalate[cleanKey] = time.Now().UTC()
		e.routerMu.Unlock()
	} else if cleanKey != "" {
		e.routerMu.Lock()
		e.lastEscalate[cleanKey] = time.Now().UTC()
		e.routerMu.Unlock()
	}

	chID := normalizeDigestChannel(in.ChannelID)
	title := cmp.Or(strings.TrimSpace(in.Title), "Fleet Alert")
	body := strings.TrimSpace(in.Body)
	content := title
	if body != "" {
		content = fmt.Sprintf("**%s**\n%s", title, body)
	}
	source := cmp.Or(strings.TrimSpace(in.Source), "escalation")

	var posted Message
	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		chID = "general"
		ch, err = e.store.GetChannel(chID)
	}
	if err == nil && ch != nil {
		msg, aErr := e.store.AppendMessage(Message{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Role:         "assistant",
			Content:      content,
			Widgets:      in.Widgets,
			Source:       source,
		})
		if aErr == nil {
			posted = msg
			e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, Data: msg})
		}
	}
	if in.SkipOutbox {
		return posted, map[string]any{"escalated": true, "channel_id": chID, "priority": cleanPriority, "message_id": posted.ID}, nil
	}
	item, oErr := e.store.AddOutboxWithOptions(OutboxInput{
		ChannelID:     chID,
		Priority:      cleanPriority,
		Title:         title,
		Body:          body,
		Actionable:    true,
		TimeSensitive: cleanPriority == "urgent",
	})
	if oErr != nil {
		return posted, nil, oErr
	}
	e.publishEvent(StreamEvent{Type: "outbox", ChannelID: chID, Data: item})
	if (cfg.Discord.Enabled || cfg.Notifications.Enabled) && priorityMeetsMin(item.Priority, cfg.Notifications.MinPriority) {
		e.spawnBG(ctx, 10*time.Second, func(nCtx context.Context) {
			e.dispatchOutboxNotification(nCtx, item)
		})
	}
	return posted, map[string]any{"escalated": true, "outbox_id": item.ID, "channel_id": chID, "priority": cleanPriority, "message_id": posted.ID}, nil
}

// EscalateToGeneral posts a high-signal alert in #general, records outbox delivery, and dispatches external notifications.
func (e *Engine) EscalateToGeneral(ctx context.Context, title, body, priority, cooldownKey string) (map[string]any, error) {
	_, res, err := e.PostDirectChannelNotice(ctx, DirectChannelNoticeInput{
		ChannelID:   "general",
		Title:       title,
		Body:        body,
		Priority:    priority,
		CooldownKey: cooldownKey,
		Source:      "escalation",
	})
	return res, err
}

func idleEvalDigestKey(key string, hasWatch bool) string {
	if hasWatch && key != "" {
		return key + "|watch"
	}
	return key
}

func recordEvaluatedIdleDigest(m map[string]string, key, digestKey string, hasWatch bool) {
	if m == nil || key == "" || digestKey == "" {
		return
	}
	m[key] = digestKey
	if hasWatch {
		m[key+"|watch"] = digestKey
	}
}

func clearEvaluatedIdleKeys(m map[string]string, key string) bool {
	if m == nil || key == "" {
		return false
	}
	_, hasBase := m[key]
	_, hasWatch := m[key+"|watch"]
	delete(m, key)
	delete(m, key+"|watch")
	return hasBase || hasWatch
}
