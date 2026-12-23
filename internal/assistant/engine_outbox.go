package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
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
	return NewWebPushNotifier(e.store, cfg, nil)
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
	return cfg.Notifications.Enabled && priorityMeetsMin(item.Priority, cfg.Notifications.MinPriority)
}

const outboxBatchMaxItems = 10

func isImmediateOutboxItem(item OutboxItem) bool {
	return strings.EqualFold(strings.TrimSpace(item.Priority), "urgent") ||
		item.TimeSensitive ||
		strings.EqualFold(strings.TrimSpace(item.NotifyAction), string(NotifyActionUrgent))
}

func (e *Engine) isOutboxInFlight(id int64) bool {
	if id <= 0 {
		return false
	}
	e.outboxMu.Lock()
	defer e.outboxMu.Unlock()
	return e.outboxInFlight[id]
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

func (e *Engine) evaluateOutboxItemDecision(cfg Config, item OutboxItem, now time.Time) NotificationDecision {
	var expiresAt time.Time
	if strings.TrimSpace(item.ExpiresAt) != "" {
		if exp, ok := parseMessageTime(item.ExpiresAt); ok {
			expiresAt = exp
		}
	}
	prio := strings.ToLower(cmp.Or(strings.TrimSpace(item.Priority), "normal"))
	pol := effectiveChannelAlertPolicy(cfg.Events.Alerting, item.ChannelID)
	viewingTarget, activeOther := e.webPresenceState(now, "outbox", item.ChannelID, "")
	quietNow := inQuietHours(cfg.Events, now)

	return evaluateNotificationFlowchart(NotificationEvalInput{
		Kind:             NotifyKindOutbox,
		ChannelID:        item.ChannelID,
		TriggerSource:    "outbox",
		Priority:         prio,
		Actionable:       item.Actionable,
		TimeSensitive:    item.TimeSensitive,
		Urgent:           prio == "urgent",
		FYI:              prio == "low",
		WebViewingTarget: viewingTarget,
		WebActiveOther:   activeOther,
		QuietHours:       quietNow,
		ChannelPolicy:    pol,
		Now:              now,
		ExpiresAt:        expiresAt,
		BaseReason:       "outbox",
	})
}

func (e *Engine) persistOutboxDecisionIfMissing(item OutboxItem, dec NotificationDecision) {
	if e == nil || e.store == nil || item.NotifyActor != "" {
		return
	}
	actorLabel := formatOutboxActorLabel(ActorTypePolicy, "flowchart")
	_ = e.store.UpdateOutboxNotifyDecision(item.ID, string(dec.Action), actorLabel, dec.Reason)
	e.recordNotifyDecisionTrace(nil, nil, "", item.ChannelID, string(dec.Action), ActorTypePolicy, "flowchart", dec.Reason)
}

func (e *Engine) dispatchOutboxNotificationAt(ctx context.Context, item OutboxItem, now time.Time) {
	if strings.TrimSpace(item.ExpiresAt) != "" {
		if exp, ok := parseMessageTime(item.ExpiresAt); ok && !now.Before(exp) {
			e.expireOutboxItem(item)
			return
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

	dec := e.evaluateOutboxItemDecision(cfg, item, now)
	e.persistOutboxDecisionIfMissing(item, dec)
	e.deliverEvaluatedOutboxNotification(reqCtx, cfg, item, dec, now)
}

// FlushDeferredOutboxNotifications coalesces and delivers pending outbox notifications once quiet hours end
// and the batch window elapses (or immediately when an urgent or previously deferred item is waiting).
func (e *Engine) FlushDeferredOutboxNotifications(ctx context.Context, now time.Time) int {
	if e == nil || e.store == nil {
		return 0
	}
	cfg := e.Config()
	if inQuietHours(cfg.Events, now) || !cfg.Notifications.Enabled {
		return 0
	}
	items, err := e.store.ListOutbox(100, true)
	if err != nil || len(items) == 0 {
		return 0
	}
	slices.Reverse(items)

	ready := e.collectReadyOutboxEntries(cfg, items, now)
	if len(ready) == 0 || shouldHoldOutboxBatch(cfg.Notifications, ready, now) {
		return 0
	}
	return e.deliverBatchedOutboxNotifications(ctx, cfg, ready, now)
}

func (e *Engine) shouldDispatchOutboxImmediately(cfg NotificationsConfig, item OutboxItem) bool {
	return cfg.Enabled &&
		priorityMeetsMin(item.Priority, cfg.MinPriority) &&
		(isImmediateOutboxItem(item) || effectiveOutboxBatchWindow(cfg) == 0)
}

func (e *Engine) publishAndMaybeDispatchOutbox(ctx context.Context, cfg NotificationsConfig, item OutboxItem) {
	if item.Priority != "low" {
		e.publishEvent(StreamEvent{Type: "outbox", ChannelID: item.ChannelID, Data: item})
	}
	if e.shouldDispatchOutboxImmediately(cfg, item) {
		e.spawnBG(ctx, 10*time.Second, func(nCtx context.Context) {
			e.dispatchOutboxNotification(nCtx, item)
		})
	}
}

func (e *Engine) collectReadyOutboxEntries(cfg Config, items []OutboxItem, now time.Time) []outboxBatchEntry {
	ready := make([]outboxBatchEntry, 0, len(items))
	for _, item := range items {
		if e.isOutboxInFlight(item.ID) || e.shouldSkipExpiredOutbox(item, now) {
			continue
		}
		if e.IsOutboxRead(item.ID) ||
			!canDeliverOutboxExternally(cfg, item) ||
			item.NotifyAction == string(NotifyActionDrop) ||
			item.NotifyAction == string(NotifyActionSilent) {
			e.warnErr("mark filtered outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
			e.clearOutboxTracking(item.ID)
			continue
		}
		e.outboxMu.Lock()
		retryAfter := e.outboxRetryAfter[item.ID]
		e.outboxMu.Unlock()
		if !retryAfter.IsZero() && now.Before(retryAfter) {
			continue
		}
		if entry, ok := e.classifyPendingOutboxItem(cfg, item, now); ok {
			ready = append(ready, entry)
		}
	}
	return ready
}

func (e *Engine) classifyPendingOutboxItem(cfg Config, item OutboxItem, now time.Time) (outboxBatchEntry, bool) {
	dec := e.evaluateOutboxItemDecision(cfg, item, now)
	switch dec.Action {
	case NotifyActionDrop:
		e.persistOutboxDecisionIfMissing(item, dec)
		if dec.Expired {
			e.expireOutboxItem(item)
		} else {
			e.warnErr("mark dropped outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
			e.clearOutboxTracking(item.ID)
		}
		return outboxBatchEntry{}, false
	case NotifyActionSilent:
		e.persistOutboxDecisionIfMissing(item, dec)
		e.warnErr("mark silent outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
		e.clearOutboxTracking(item.ID)
		return outboxBatchEntry{}, false
	case NotifyActionDefer:
		e.persistOutboxDecisionIfMissing(item, dec)
		e.logOutboxDeferredOnce(item)
		return outboxBatchEntry{}, false
	default:
		return outboxBatchEntry{
			item:        item,
			dec:         dec,
			wasDeferred: item.NotifyAction == string(NotifyActionDefer),
		}, true
	}
}

func (e *Engine) shouldSkipExpiredOutbox(item OutboxItem, now time.Time) bool {
	if strings.TrimSpace(item.ExpiresAt) != "" {
		if exp, ok := parseMessageTime(item.ExpiresAt); ok && !now.Before(exp) {
			e.expireOutboxItem(item)
			return true
		}
	}
	if createdAt, ok := parseMessageTime(item.CreatedAt); ok && now.Sub(createdAt) > 24*time.Hour {
		e.expireOutboxItem(item)
		return true
	}
	return false
}

func shouldHoldOutboxBatch(cfg NotificationsConfig, ready []outboxBatchEntry, now time.Time) bool {
	batchWindow := effectiveOutboxBatchWindow(cfg)
	if batchWindow <= 0 || len(ready) >= outboxBatchMaxItems {
		return false
	}
	var oldest time.Time
	for _, entry := range ready {
		if isImmediateOutboxItem(entry.item) || entry.dec.Action == NotifyActionUrgent || entry.wasDeferred {
			return false
		}
		if createdAt, ok := parseMessageTime(entry.item.CreatedAt); ok && (oldest.IsZero() || createdAt.Before(oldest)) {
			oldest = createdAt
		}
	}
	if oldest.IsZero() {
		return false
	}
	age := now.Sub(oldest)
	return age >= 0 && age < batchWindow
}

// TestNotification sends a synthetic Web Push notification to all subscribed browsers.
func (e *Engine) TestNotification(ctx context.Context) error {
	e.notifyMu.RLock()
	hasCustom := e.notifier != nil
	e.notifyMu.RUnlock()
	if !hasCustom && (e.store == nil || e.store.CountPushSubscriptions() == 0) {
		return newErr("no Web Push subscriptions registered; enable alerts on a device first", http.StatusBadRequest)
	}
	cfg := e.Config()
	return e.activeNotifier(cfg.Notifications).Send(ctx, Notification{
		Category:  "test",
		ChannelID: "general",
		Priority:  "normal",
		Title:     "Fleet Assistant Test Alert",
		Summary:   "Web Push notifications are connected and working.",
		DeepLink:  buildFleetRelativeDeepLink("general", "", 0),
		Fields: []NotificationField{
			{Name: "Status", Value: "OK", Inline: true},
		},
	})
}
