package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"
)

func (e *Engine) recordNotifyDecisionTrace(rawIDs []int64, digestIDs []string, topicID, channelID, action, actorType, actorID, reason string) {
	if e == nil || e.store == nil {
		return
	}
	cleanAct := cmp.Or(strings.TrimSpace(actorType), ActorTypePolicy)
	cleanActorID := cmp.Or(strings.TrimSpace(actorID), "flowchart")
	cleanReason := cmp.Or(strings.TrimSpace(reason), action)
	if len(digestIDs) > 0 {
		for idx, did := range digestIDs {
			var rawID int64
			if idx < len(rawIDs) {
				rawID = rawIDs[idx]
			} else if len(rawIDs) > 0 {
				rawID = rawIDs[0]
			}
			if rawID == 0 {
				if rawEvs, err := e.store.ListDigestRawEvents(did); err == nil && len(rawEvs) > 0 {
					rawID = rawEvs[0].RawEventID
				}
			}
			_, _ = e.store.RecordEventDecision(EventDecision{
				RawEventID:   rawID,
				DigestID:     did,
				TopicID:      topicID,
				Stage:        DecisionStageNotify,
				Outcome:      action,
				ActorType:    cleanAct,
				ActorID:      cleanActorID,
				Reason:       cleanReason,
				TrustVerdict: TrustVerdictTrusted,
				ChannelID:    channelID,
			})
		}
		return
	}
	var firstRaw int64
	if len(rawIDs) > 0 {
		firstRaw = rawIDs[0]
	}
	if firstRaw == 0 && strings.TrimSpace(topicID) == "" {
		return
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		RawEventID:   firstRaw,
		TopicID:      topicID,
		Stage:        DecisionStageNotify,
		Outcome:      action,
		ActorType:    cleanAct,
		ActorID:      cleanActorID,
		Reason:       cleanReason,
		TrustVerdict: TrustVerdictTrusted,
		ChannelID:    channelID,
	})
}

func (e *Engine) recordLoudPing(now time.Time) {
	if e == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := now.UTC().Add(-15 * time.Minute)
	e.loudPingMu.Lock()
	defer e.loudPingMu.Unlock()
	kept := make([]time.Time, 0, len(e.recentLoudPings)+1)
	for _, ts := range e.recentLoudPings {
		if !ts.Before(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now.UTC())
	e.recentLoudPings = kept
}

func (e *Engine) dispatchPreEvaluatedOutboxNotification(ctx context.Context, cfg Config, item OutboxItem, dec NotificationDecision) {
	if e == nil || e.store == nil || !e.claimOutboxInFlight(item.ID) {
		return
	}
	defer e.releaseOutboxInFlight(item.ID)
	if item.ID > 0 && e.store.IsOutboxDelivered(item.ID) {
		e.clearOutboxTracking(item.ID)
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, e.readReceiptGraceDuration(cfg)+15*time.Second)
	defer cancel()
	if e.waitForOutboxReadReceipt(reqCtx, cfg, item) {
		e.warnErr("mark outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
		e.clearOutboxTracking(item.ID)
		return
	}
	e.deliverEvaluatedOutboxNotification(reqCtx, cfg, item, dec, time.Now())
}

func (e *Engine) deliverEvaluatedOutboxNotification(reqCtx context.Context, cfg Config, item OutboxItem, dec NotificationDecision, now time.Time) {
	switch dec.Action {
	case NotifyActionDrop:
		if dec.Expired {
			e.expireOutboxItem(item)
		} else {
			e.warnErr("mark dropped outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
			e.clearOutboxTracking(item.ID)
		}
		return
	case NotifyActionDefer:
		e.logOutboxDeferredOnce(item)
		return
	}
	loud := dec.Action == NotifyActionNotify || dec.Action == NotifyActionUrgent

	if cfg.Discord.Enabled && e.sendOutboxToDiscord(reqCtx, cfg, item, dec) {
		if loud {
			e.recordLoudPing(now)
		}
		e.warnErr("mark outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
		e.clearOutboxTracking(item.ID)
		return
	}
	if !cfg.Notifications.Enabled {
		if canDeliverOutboxExternally(cfg, item) {
			e.setOutboxRetryAfter(item.ID, now.Add(5*time.Minute))
		}
		return
	}
	if err := e.dispatchNotification(reqCtx, Notification{
		Category:  "outbox",
		ChannelID: item.ChannelID,
		OutboxID:  item.ID,
		Priority:  item.Priority,
		Title:     cmp.Or(item.Title, "Assistant Notification"),
		Summary:   item.Body,
		Silent:    dec.Silent,
	}); err == nil {
		if loud {
			e.recordLoudPing(now)
		}
		e.warnErr("mark outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
		e.clearOutboxTracking(item.ID)
	} else {
		e.log().Warn("dispatch outbox notification failed", "outbox_id", item.ID, "channel_id", item.ChannelID, "err", err)
		e.setOutboxRetryAfter(item.ID, now.Add(5*time.Minute))
	}
}

// UpdateOutboxNotifyDecision records the evaluated notification gate action, actor, and rationale on an outbox entry.
func (s *Store) UpdateOutboxNotifyDecision(id int64, action, actor, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id <= 0 {
		return nil
	}
	_, err := s.db.Exec(
		`UPDATE assistant_outbox SET notify_action = ?, notify_actor = ?, notify_reason = ? WHERE id = ?`,
		strings.TrimSpace(action), strings.TrimSpace(actor), truncateText(strings.TrimSpace(reason), 240), id,
	)
	return err
}

func formatOutboxActorLabel(actorType, actorID string) string {
	label := cmp.Or(actorType, ActorTypePolicy)
	if actorID != "" {
		return label + ":" + actorID
	}
	return fmt.Sprintf("%s:flowchart", label)
}
