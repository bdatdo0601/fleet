package assistant

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type outboxBatchEntry struct {
	item        OutboxItem
	dec         NotificationDecision
	wasDeferred bool
}

type outboxDigestLine struct {
	channelID string
	text      string
	count     int
}

var triageRollupHeaderRE = regexp.MustCompile(`^#[a-z0-9._-]+:\s+\d+\s+triage\s+updates?$`)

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
	case NotifyActionSilent:
		e.warnErr("mark silent outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
		e.clearOutboxTracking(item.ID)
		return
	}
	loud := dec.Action == NotifyActionNotify || dec.Action == NotifyActionUrgent

	if !cfg.Notifications.Enabled {
		if canDeliverOutboxExternally(cfg, item) {
			e.setOutboxRetryAfter(item.ID, now.Add(5*time.Minute))
		}
		return
	}
	tag := ""
	if !isImmediateOutboxItem(item) {
		tag = "outbox-batch:" + cmp.Or(strings.TrimSpace(item.ChannelID), "general")
	}
	if err := e.dispatchNotification(reqCtx, Notification{
		Category:  "outbox",
		ChannelID: item.ChannelID,
		OutboxID:  item.ID,
		Tag:       tag,
		Priority:  item.Priority,
		Title:     cmp.Or(item.Title, "Assistant Notification"),
		Summary:   item.Body,
		DeepLink:  buildFleetRelativeDeepLink(item.ChannelID, "", 0),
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

func (e *Engine) claimOutboxBatch(entries []outboxBatchEntry) []outboxBatchEntry {
	claimed := make([]outboxBatchEntry, 0, len(entries))
	for _, entry := range entries {
		if !e.claimOutboxInFlight(entry.item.ID) {
			continue
		}
		if entry.item.ID > 0 && e.store.IsOutboxDelivered(entry.item.ID) {
			e.clearOutboxTracking(entry.item.ID)
			e.releaseOutboxInFlight(entry.item.ID)
			continue
		}
		if e.IsOutboxRead(entry.item.ID) {
			e.warnErr("mark read outbox delivered failed", e.store.MarkOutboxDelivered(entry.item.ID), "outbox_id", entry.item.ID)
			e.clearOutboxTracking(entry.item.ID)
			e.releaseOutboxInFlight(entry.item.ID)
			continue
		}
		claimed = append(claimed, entry)
	}
	return claimed
}

func (e *Engine) deliverBatchedOutboxNotifications(ctx context.Context, cfg Config, entries []outboxBatchEntry, now time.Time) int {
	if e == nil || e.store == nil || len(entries) == 0 {
		return 0
	}
	claimed := e.claimOutboxBatch(entries)
	if len(claimed) == 0 {
		return 0
	}
	defer func() {
		for _, entry := range claimed {
			e.releaseOutboxInFlight(entry.item.ID)
		}
	}()

	reqCtx, cancel := context.WithTimeout(ctx, e.readReceiptGraceDuration(cfg)+15*time.Second)
	defer cancel()

	// Wait for one read-receipt grace window if any item in the batch triggers it.
	if len(claimed) > 0 && e.waitForOutboxBatchReadReceipt(reqCtx, cfg, claimed) {
		filtered := make([]outboxBatchEntry, 0, len(claimed))
		for _, entry := range claimed {
			if e.IsOutboxRead(entry.item.ID) {
				e.warnErr("mark read outbox delivered failed", e.store.MarkOutboxDelivered(entry.item.ID), "outbox_id", entry.item.ID)
				e.clearOutboxTracking(entry.item.ID)
				continue
			}
			filtered = append(filtered, entry)
		}
		claimed = filtered
	}
	if len(claimed) == 0 {
		return 0
	}
	if !cfg.Notifications.Enabled {
		for _, entry := range claimed {
			if canDeliverOutboxExternally(cfg, entry.item) {
				e.setOutboxRetryAfter(entry.item.ID, now.Add(5*time.Minute))
			}
		}
		return 0
	}

	for _, entry := range claimed {
		e.persistOutboxDecisionIfMissing(entry.item, entry.dec)
	}
	notif, loud := buildBatchedOutboxNotification(claimed)
	if err := e.dispatchNotification(reqCtx, notif); err != nil {
		e.log().Warn("dispatch batched outbox notification failed", "count", len(claimed), "err", err)
		for _, entry := range claimed {
			e.setOutboxRetryAfter(entry.item.ID, now.Add(5*time.Minute))
		}
		return 0
	}
	if loud {
		e.recordLoudPing(now)
	}
	for _, entry := range claimed {
		e.warnErr("mark outbox delivered failed", e.store.MarkOutboxDelivered(entry.item.ID), "outbox_id", entry.item.ID)
		e.clearOutboxTracking(entry.item.ID)
	}
	return len(claimed)
}

func (e *Engine) waitForOutboxBatchReadReceipt(ctx context.Context, cfg Config, claimed []outboxBatchEntry) bool {
	if grace := e.readReceiptGraceDuration(cfg); grace <= 0 {
		return false
	}
	anyActive := false
	for _, entry := range claimed {
		if e.waitForOutboxReadReceipt(ctx, cfg, entry.item) {
			anyActive = true
		}
	}
	return anyActive
}

func isTriageRollupTitle(title string) bool {
	clean := strings.TrimSpace(title)
	return strings.HasPrefix(clean, "Triage Briefing in #") ||
		triageRollupHeaderRE.MatchString(strings.ToLower(clean))
}

func extractOutboxDigestTexts(item OutboxItem) (texts []string, flattened bool) {
	title := strings.TrimSpace(item.Title)
	body := strings.TrimSpace(item.Body)
	if isTriageRollupTitle(title) && body != "" {
		for line := range strings.SplitSeq(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if rest, ok := strings.CutPrefix(trimmed, "- "); ok {
				if clean := strings.TrimSpace(rest); clean != "" {
					texts = append(texts, clean)
				}
			}
		}
		if len(texts) > 0 {
			return texts, true
		}
	}
	single := cmp.Or(title, truncateText(body, 80), "Assistant Notification")
	return []string{single}, false
}

func normalizeDigestKey(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(text)), " "))
}

func collectBatchDigestLines(claimed []outboxBatchEntry) (lines []outboxDigestLine, channels []string, highestPrio string, maxID int64, anyUrgent bool, anyLoud bool, anyFlattened bool) {
	highestPrio = "low"
	seenLines := make(map[string]int, len(claimed))
	seenCh := make(map[string]bool, len(claimed))

	for _, entry := range claimed {
		ch := cmp.Or(strings.TrimSpace(entry.item.ChannelID), "general")
		if !seenCh[ch] {
			seenCh[ch] = true
			channels = append(channels, ch)
		}
		if priorityRank(entry.item.Priority) > priorityRank(highestPrio) {
			highestPrio = strings.ToLower(cmp.Or(strings.TrimSpace(entry.item.Priority), "normal"))
		}
		if entry.item.ID > maxID {
			maxID = entry.item.ID
		}
		if entry.dec.Action == NotifyActionUrgent || isImmediateOutboxItem(entry.item) {
			anyUrgent = true
		}
		if entry.dec.Action == NotifyActionNotify || entry.dec.Action == NotifyActionUrgent {
			anyLoud = true
		}
		texts, flat := extractOutboxDigestTexts(entry.item)
		if flat {
			anyFlattened = true
		}
		for _, text := range texts {
			key := ch + "\x00" + normalizeDigestKey(text)
			if idx, exists := seenLines[key]; exists {
				lines[idx].count++
				continue
			}
			seenLines[key] = len(lines)
			lines = append(lines, outboxDigestLine{channelID: ch, text: text, count: 1})
		}
	}
	return lines, channels, highestPrio, maxID, anyUrgent, anyLoud, anyFlattened
}

func formatDigestBullets(lines []outboxDigestLine, includeChannel bool) string {
	limit := min(len(lines), 5)
	parts := make([]string, 0, limit+1)
	for _, ln := range lines[:limit] {
		prefix := ""
		if includeChannel {
			prefix = "#" + ln.channelID + ": "
		}
		suffix := ""
		if ln.count > 1 {
			suffix = fmt.Sprintf(" (×%d)", ln.count)
		}
		parts = append(parts, "- "+prefix+ln.text+suffix)
	}
	if len(lines) > limit {
		parts = append(parts, fmt.Sprintf("… and %d more", len(lines)-limit))
	}
	return strings.Join(parts, "\n")
}

func buildBatchedOutboxNotification(claimed []outboxBatchEntry) (Notification, bool) {
	lines, channels, highestPrio, maxID, anyUrgent, anyLoud, anyFlattened := collectBatchDigestLines(claimed)
	primaryCh := cmp.Or(channels[0], "general")
	if anyUrgent {
		highestPrio = "urgent"
	}

	if len(claimed) == 1 && !anyFlattened {
		it := claimed[0].item
		tag := "outbox-batch:" + primaryCh
		if anyUrgent {
			tag = fmt.Sprintf("outbox:%d", it.ID)
		}
		return Notification{
			Category:  "outbox",
			ChannelID: primaryCh,
			OutboxID:  it.ID,
			Tag:       tag,
			Priority:  highestPrio,
			Title:     cmp.Or(strings.TrimSpace(it.Title), "Assistant Notification"),
			Summary:   strings.TrimSpace(it.Body),
			DeepLink:  buildFleetRelativeDeepLink(primaryCh, "", 0),
		}, anyLoud
	}

	if len(channels) == 1 {
		tag := "outbox-batch:" + primaryCh
		if anyUrgent {
			tag = fmt.Sprintf("outbox-batch:%s:%d", primaryCh, maxID)
		}
		title := fmt.Sprintf("#%s: %d updates", primaryCh, len(lines))
		if len(lines) == 1 {
			title = lines[0].text
			if lines[0].count > 1 {
				title = fmt.Sprintf("%s (×%d)", title, lines[0].count)
			}
		}
		return Notification{
			Category:  "outbox",
			ChannelID: primaryCh,
			OutboxID:  maxID,
			Tag:       tag,
			Priority:  highestPrio,
			Title:     title,
			Summary:   formatDigestBullets(lines, false),
			DeepLink:  buildFleetRelativeDeepLink(primaryCh, "", 0),
		}, anyLoud
	}

	tag := "outbox-batch:all"
	if anyUrgent {
		tag = fmt.Sprintf("outbox-batch:all:%d", maxID)
	}
	return Notification{
		Category:  "outbox",
		ChannelID: primaryCh,
		OutboxID:  maxID,
		Tag:       tag,
		Priority:  highestPrio,
		Title:     fmt.Sprintf("%d assistant updates", len(lines)),
		Summary:   formatDigestBullets(lines, true),
		DeepLink:  buildFleetRelativeDeepLink(primaryCh, "", 0),
	}, anyLoud
}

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
