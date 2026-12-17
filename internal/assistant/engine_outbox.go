package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

func (e *Engine) activeNotifier(cfg NotificationsConfig) Notifier {
	e.notifyMu.RLock()
	custom := e.notifier
	e.notifyMu.RUnlock()
	if custom != nil {
		return custom
	}
	return NewDiscordWebhookNotifier(cfg, e.getOPReader(), nil)
}

func (e *Engine) dispatchNotification(ctx context.Context, n Notification) error {
	if e.IsNotificationRead(n) {
		return nil
	}
	cfg := e.Config()
	if !cfg.Notifications.Enabled {
		return nil
	}
	return e.activeNotifier(cfg.Notifications).Send(ctx, n)
}

func canDeliverOutboxExternally(cfg Config, item OutboxItem) bool {
	if cfg.Discord.Enabled && item.ChannelID != "events" && resolveDiscordTargetChannelID(cfg.Discord, item.ChannelID, true) != "" {
		return true
	}
	return cfg.Notifications.Enabled && priorityMeetsMin(item.Priority, cfg.Notifications.MinPriority)
}

func (e *Engine) claimOutboxInFlight(id int64) bool {
	if id <= 0 {
		return true
	}
	e.outboxMu.Lock()
	defer e.outboxMu.Unlock()
	if e.outboxInFlight == nil {
		e.outboxInFlight = make(map[int64]bool)
	}
	if e.outboxInFlight[id] {
		return false
	}
	e.outboxInFlight[id] = true
	return true
}

func (e *Engine) releaseOutboxInFlight(id int64) {
	if id <= 0 {
		return
	}
	e.outboxMu.Lock()
	delete(e.outboxInFlight, id)
	e.outboxMu.Unlock()
}

func (e *Engine) clearOutboxTracking(id int64) {
	if id <= 0 {
		return
	}
	e.outboxMu.Lock()
	delete(e.outboxRetryAfter, id)
	delete(e.outboxDeferredLogged, id)
	e.outboxMu.Unlock()
}

func (e *Engine) setOutboxRetryAfter(id int64, until time.Time) {
	if id <= 0 {
		return
	}
	e.outboxMu.Lock()
	if e.outboxRetryAfter == nil {
		e.outboxRetryAfter = make(map[int64]time.Time)
	}
	e.outboxRetryAfter[id] = until
	e.outboxMu.Unlock()
}

func (e *Engine) logOutboxDeferredOnce(item OutboxItem) {
	if e == nil || item.ID <= 0 {
		return
	}
	e.outboxMu.Lock()
	if e.outboxDeferredLogged == nil {
		e.outboxDeferredLogged = make(map[int64]bool)
	}
	if e.outboxDeferredLogged[item.ID] {
		e.outboxMu.Unlock()
		return
	}
	e.outboxDeferredLogged[item.ID] = true
	e.outboxMu.Unlock()
	headline := cmp.Or(strings.TrimSpace(item.Title), truncateText(strings.TrimSpace(item.Body), 80), "Notification")
	e.appendSystemChannelNotice("events", "event:outbox",
		fmt.Sprintf("[OUTBOX] deferred #%s (%s) until quiet hours end: %s", item.ChannelID, cmp.Or(item.Priority, "normal"), headline))
}

func (e *Engine) dispatchOutboxNotification(ctx context.Context, item OutboxItem) {
	e.dispatchOutboxNotificationAt(ctx, item, time.Now())
}

func (e *Engine) expireOutboxItem(item OutboxItem) {
	if e == nil || e.store == nil || item.ID <= 0 {
		return
	}
	e.warnErr("mark expired outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
	e.clearOutboxTracking(item.ID)
	headline := cmp.Or(strings.TrimSpace(item.Title), truncateText(strings.TrimSpace(item.Body), 80), "Notification")
	e.appendSystemChannelNotice("events", "event:outbox",
		fmt.Sprintf("[OUTBOX] expired #%s (%s): %s", item.ChannelID, cmp.Or(item.Priority, "normal"), headline))
}

func (e *Engine) dispatchOutboxNotificationAt(ctx context.Context, item OutboxItem, now time.Time) {
	var expiresAt time.Time
	if strings.TrimSpace(item.ExpiresAt) != "" {
		if exp, ok := parseMessageTime(item.ExpiresAt); ok {
			expiresAt = exp
			if !now.Before(expiresAt) {
				e.expireOutboxItem(item)
				return
			}
		}
	}
	if !e.claimOutboxInFlight(item.ID) {
		return
	}
	defer e.releaseOutboxInFlight(item.ID)
	if item.ID > 0 && e.store != nil && e.store.IsOutboxDelivered(item.ID) {
		e.clearOutboxTracking(item.ID)
		return
	}

	cfg := e.Config()
	reqCtx, cancel := context.WithTimeout(ctx, e.readReceiptGraceDuration(cfg)+15*time.Second)
	defer cancel()
	if e.waitForOutboxReadReceipt(reqCtx, cfg, item) {
		e.warnErr("mark outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
		e.clearOutboxTracking(item.ID)
		return
	}

	prio := strings.ToLower(cmp.Or(strings.TrimSpace(item.Priority), "normal"))
	pol := effectiveChannelAlertPolicy(cfg.Events.Alerting, item.ChannelID)
	viewingTarget, activeOther := e.webPresenceState(now, "outbox", item.ChannelID, "")
	quietNow := inQuietHours(cfg.Events, now)

	var turnAlert *TurnAlertOverride
	actorType := ActorTypePolicy
	actorID := "flowchart"
	if item.NotifyActor == "" && shouldRunUnifiedNotifyGate(cfg, pol, "outbox", "", false, prio == "urgent") {
		gate := e.evaluateNotificationGateWithJev(ctx, pol, notificationGateInput{
			Kind:          NotifyKindOutbox,
			ChannelID:     item.ChannelID,
			ChannelNotes:  pol.Notes,
			TriggerSource: "outbox",
			Priority:      prio,
			Title:         item.Title,
			Preview:       item.Body,
			Actionable:    item.Actionable,
			TimeSensitive: item.TimeSensitive,
			QuietHours:    quietNow,
			WebViewing:    viewingTarget || activeOther,
		}, now)
		if gate.Choice != "" {
			turnAlert = mapSystem1ChoiceToTurnAlert(gate.Choice, gate.Reason)
			actorType = gate.ActorType
			actorID = gate.ActorID
		}
	}

	dec := evaluateNotificationFlowchart(NotificationEvalInput{
		Kind:             NotifyKindOutbox,
		ChannelID:        item.ChannelID,
		TriggerSource:    "outbox",
		Priority:         prio,
		Actionable:       item.Actionable,
		TimeSensitive:    item.TimeSensitive,
		Urgent:           prio == "urgent",
		FYI:              prio == "low",
		TurnAlert:        turnAlert,
		HasDiscordCh:     resolveDiscordTargetChannelID(cfg.Discord, item.ChannelID, true) != "",
		MirrorAllowed:    true,
		WebViewingTarget: viewingTarget,
		WebActiveOther:   activeOther,
		QuietHours:       quietNow,
		ChannelPolicy:    pol,
		Now:              now,
		ExpiresAt:        expiresAt,
		BaseReason:       "outbox",
	}, cfg.Discord.AuthorizedUserID)

	if item.NotifyActor == "" {
		actorLabel := formatOutboxActorLabel(actorType, actorID)
		_ = e.store.UpdateOutboxNotifyDecision(item.ID, string(dec.Action), actorLabel, dec.Reason)
		e.recordNotifyDecisionTrace(nil, nil, "", item.ChannelID, string(dec.Action), actorType, actorID, dec.Reason)
	}
	e.deliverEvaluatedOutboxNotification(reqCtx, cfg, item, dec, now)
}

// FlushDeferredOutboxNotifications delivers undelivered outbox notifications once quiet hours end.
func (e *Engine) FlushDeferredOutboxNotifications(ctx context.Context, now time.Time) int {
	if e == nil || e.store == nil {
		return 0
	}
	cfg := e.Config()
	if inQuietHours(cfg.Events, now) || (!cfg.Discord.Enabled && !cfg.Notifications.Enabled) {
		return 0
	}
	items, err := e.store.ListOutbox(50, true)
	if err != nil || len(items) == 0 {
		return 0
	}
	slices.Reverse(items)

	sent := 0
	for _, item := range items {
		if strings.TrimSpace(item.ExpiresAt) != "" {
			if exp, ok := parseMessageTime(item.ExpiresAt); ok && !now.Before(exp) {
				e.expireOutboxItem(item)
				continue
			}
		}
		if createdAt, ok := parseMessageTime(item.CreatedAt); ok && now.Sub(createdAt) > 24*time.Hour {
			e.expireOutboxItem(item)
			continue
		}
		if sent >= 10 {
			break
		}
		if !canDeliverOutboxExternally(cfg, item) {
			continue
		}
		e.outboxMu.Lock()
		retryAfter := e.outboxRetryAfter[item.ID]
		e.outboxMu.Unlock()
		if !retryAfter.IsZero() && now.Before(retryAfter) {
			continue
		}
		e.dispatchOutboxNotificationAt(ctx, item, now)
		sent++
	}
	return sent
}

// TestNotification verifies that configured Discord Webhook notifications resolve and deliver cleanly.
func (e *Engine) TestNotification(ctx context.Context) error {
	cfg := e.Config()
	return e.activeNotifier(cfg.Notifications).Send(ctx, Notification{
		Category:  "test",
		ChannelID: "general",
		Priority:  "normal",
		Title:     "Fleet Assistant Test Alert",
		Summary:   "Outbound-only Discord webhook notifications are connected and working.",
		Fields: []NotificationField{
			{Name: "Status", Value: "OK", Inline: true},
		},
	})
}
