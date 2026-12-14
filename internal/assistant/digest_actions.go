package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func buildDigestSeedMessage(item *DigestItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**\n", cmp.Or(strings.TrimSpace(item.Title), "Briefing Item"))
	meta := []string{fmt.Sprintf("Category: %s", cmp.Or(item.Category, "other"))}
	if item.Severity != "" {
		meta = append(meta, "Severity: "+item.Severity)
	}
	if item.Subject != "" {
		meta = append(meta, "Subject: "+item.Subject)
	}
	if item.Repo != "" {
		meta = append(meta, "Repo: "+item.Repo)
	}
	b.WriteString(strings.Join(meta, " | "))
	if sum := strings.TrimSpace(item.Summary); sum != "" {
		b.WriteString("\n\n")
		b.WriteString(sum)
	}
	if len(item.Bullets) > 0 {
		b.WriteString("\n")
		for _, bullet := range item.Bullets[:min(len(item.Bullets), 5)] {
			b.WriteString("\n- " + bullet)
		}
	}
	out := strings.TrimSpace(b.String())
	if !item.IsTrusted() {
		out = wrapUntrustedEventData(out)
	}
	return out
}

func (e *Engine) seedDigestContextOnTopic(ch Channel, topicID string, item *DigestItem) error {
	if e == nil || e.store == nil || item == nil || strings.TrimSpace(topicID) == "" {
		return nil
	}
	e.attachDigestBindings(topicID, item)
	msg, err := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      topicID,
		Role:         "assistant",
		Content:      buildDigestSeedMessage(item),
		Source:       "triage_seed",
	})
	if err == nil {
		e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, TopicID: topicID, Data: msg})
	}
	return err
}

func (e *Engine) updateBriefingWidgetItemState(msgID int64, digestID, status, channelID, topicID, topicSlug, holdUntil string) *Message {
	if e == nil || e.store == nil || msgID <= 0 || strings.TrimSpace(digestID) == "" {
		return nil
	}
	e.widgetActionMu.Lock()
	msg, err := e.store.GetMessageByID(msgID)
	if err != nil || msg == nil {
		e.widgetActionMu.Unlock()
		return nil
	}
	changed := applyBriefingWidgetItemPatch(msg.Widgets, digestID, status, channelID, topicID, topicSlug, holdUntil)
	if changed {
		if uErr := e.store.UpdateMessageWidgets(msg.ID, msg.Widgets); uErr != nil {
			changed = false
		}
	}
	e.widgetActionMu.Unlock()
	if changed {
		e.publishMessageWidgetsUpdated(*msg)
		return msg
	}
	return nil
}

func applyBriefingWidgetItemPatch(widgets []WidgetPayload, digestID, status, channelID, topicID, topicSlug, holdUntil string) bool {
	changed := false
	for wi := range widgets {
		if widgets[wi].Kind != "triage_briefing" {
			continue
		}
		dataMap, ok := widgets[wi].Data.(map[string]any)
		if !ok {
			continue
		}
		rawItems, ok := dataMap["items"].([]any)
		if !ok {
			continue
		}
		for ii := range rawItems {
			entry, ok := rawItems[ii].(map[string]any)
			if !ok || !strings.EqualFold(strVal(entry["digest_id"]), digestID) {
				continue
			}
			entry["status"] = status
			if channelID != "" {
				entry["channel_id"] = channelID
			}
			if topicID != "" {
				entry["topic_id"] = topicID
			}
			if topicSlug != "" {
				entry["topic_slug"] = topicSlug
			}
			if holdUntil != "" {
				entry["hold_until"] = holdUntil
			}
			changed = true
		}
	}
	return changed
}

// ExecuteDigestAction performs a per-item briefing or ledger action (done, snooze, open_thread, investigate) without disturbing sibling items.
func (e *Engine) ExecuteDigestAction(
	ctx context.Context,
	id, action, targetChannel, note string,
	messageID int64,
	snoozeHours int,
) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, err := e.store.GetDigestItem(id)
	if err != nil {
		return nil, err
	}
	cleanAction := strings.ToLower(strings.TrimSpace(action))
	if cleanAction == "dismiss" {
		cleanAction = "done"
	}
	now := time.Now()
	nowISO := formatTimerUTC(now.UTC())
	cleanNote := strings.TrimSpace(note)
	chID := normalizeDigestChannel(cmp.Or(strings.TrimSpace(targetChannel), item.SuggestedChannel))
	if messageID <= 0 && item.BriefingMessageID > 0 {
		messageID = item.BriefingMessageID
	}

	switch cleanAction {
	case "done":
		return e.execDigestDone(ctx, item, chID, cleanNote, messageID, nowISO)
	case "snooze":
		return e.execDigestSnooze(ctx, item, snoozeHours, cleanNote, messageID, now, nowISO)
	case "open_thread":
		return e.execDigestOpenThread(ctx, item, chID, cleanNote, messageID, nowISO)
	case "investigate":
		return e.execDigestInvestigate(ctx, item, chID, cleanNote, messageID)
	default:
		return nil, newErr(fmt.Sprintf("unsupported digest action %q (expected done, snooze, open_thread, or investigate)", action), http.StatusBadRequest)
	}
}

func (e *Engine) execDigestDone(ctx context.Context, item *DigestItem, chID, cleanNote string, messageID int64, nowISO string) (map[string]any, error) {
	updated, err := e.store.UpdateDigestItemTriage(item.ID, TriageDigestUpdate{
		Status:             DigestStatusHandled,
		TriageNote:         cmp.Or(cleanNote, "Marked done"),
		ReviewedEventCount: item.EventCount,
		ReadSource:         "user_done",
		DispositionReason:  "user_done",
		NowISO:             nowISO,
	})
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		DigestID:  updated.ID,
		Stage:     DecisionStageUser,
		Outcome:   "handled",
		ActorType: ActorTypeUser,
		ActorID:   "user",
		Reason:    cmp.Or(cleanNote, "Marked done"),
		ChannelID: chID,
		CreatedAt: nowISO,
	})
	patKey := streamPatternKey(item.Category, "", item.Repo, item.Subject)
	_ = e.store.RecordStreamFeedback(patKey, item.Category, "", "dismiss", chID, cleanNote, nowISO)
	e.signalReceiptKeys(receiptKey("digest", updated.ID))
	if updatedMsg := e.updateBriefingWidgetItemState(messageID, item.ID, "done", "", "", "", ""); updatedMsg != nil {
		e.syncDiscordWidgetActionsAsync(ctx, []Message{*updatedMsg}, "")
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": updated.ID, "action": "done"}})
	return map[string]any{"ok": true, "action": "done", "digest_id": updated.ID, "item": updated}, nil
}

func (e *Engine) execDigestSnooze(ctx context.Context, item *DigestItem, snoozeHours int, cleanNote string, messageID int64, now time.Time, nowISO string) (map[string]any, error) {
	if snoozeHours <= 0 {
		snoozeHours = 4
	}
	snoozeHours = min(snoozeHours, 168)
	holdUntil := formatTimerUTC(now.UTC().Add(time.Duration(snoozeHours) * time.Hour))
	updated, err := e.store.UpdateDigestItemTriage(item.ID, TriageDigestUpdate{
		Status:             DigestStatusOpen,
		TriageNote:         cmp.Or(cleanNote, fmt.Sprintf("Snoozed for %dh", snoozeHours)),
		HoldUntil:          holdUntil,
		ReviewedEventCount: item.EventCount,
		DispositionReason:  "user_snooze",
		NowISO:             nowISO,
	})
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		DigestID:  updated.ID,
		Stage:     DecisionStageUser,
		Outcome:   "hold",
		ActorType: ActorTypeUser,
		ActorID:   "user",
		Reason:    cmp.Or(cleanNote, fmt.Sprintf("Snoozed for %dh", snoozeHours)),
		ChannelID: updated.SuggestedChannel,
		CreatedAt: nowISO,
	})
	if updatedMsg := e.updateBriefingWidgetItemState(messageID, item.ID, "snoozed", "", "", "", holdUntil); updatedMsg != nil {
		e.syncDiscordWidgetActionsAsync(ctx, []Message{*updatedMsg}, "")
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "snoozed", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": updated.ID, "action": "snoozed"}})
	return map[string]any{"ok": true, "action": "snooze", "digest_id": updated.ID, "hold_until": holdUntil, "item": updated}, nil
}

func (e *Engine) execDigestOpenThread(ctx context.Context, item *DigestItem, chID, cleanNote string, messageID int64, nowISO string) (map[string]any, error) {
	ch, cErr := e.store.GetChannel(chID)
	if cErr != nil || ch == nil {
		ch, cErr = e.store.GetChannel("general")
		if cErr != nil || ch == nil {
			return nil, newErr("target channel unavailable", http.StatusServiceUnavailable)
		}
	}
	var topicID string
	if item.EscalatedTopicID != "" {
		topicID = e.resumeTopicByID(*ch, item.EscalatedTopicID)
	}
	if topicID == "" {
		var tErr error
		topicID, tErr = e.resolveOrCreateDigestTopic(*ch, item)
		if tErr != nil {
			return nil, tErr
		}
		_ = e.seedDigestContextOnTopic(*ch, topicID, item)
	} else {
		e.attachDigestBindings(topicID, item)
	}
	updated, err := e.store.UpdateDigestItemTriage(item.ID, TriageDigestUpdate{
		Status:             DigestStatusInvestigating,
		SuggestedChannel:   ch.ID,
		EscalatedChannel:   ch.ID,
		EscalatedTopicID:   topicID,
		TriageNote:         cmp.Or(cleanNote, "Opened dedicated thread"),
		ReviewedEventCount: item.EventCount,
		ReadSource:         "open_thread",
		DispositionReason:  "user_open_thread",
		NowISO:             nowISO,
	})
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		DigestID:  updated.ID,
		TopicID:   topicID,
		Stage:     DecisionStageUser,
		Outcome:   "open_thread",
		ActorType: ActorTypeUser,
		ActorID:   "user",
		Reason:    cmp.Or(cleanNote, "Opened dedicated thread"),
		ChannelID: ch.ID,
		CreatedAt: nowISO,
	})
	slug := e.lookupTopicSlug(topicID)
	patKey := streamPatternKey(item.Category, "", item.Repo, item.Subject)
	_ = e.store.RecordStreamFeedback(patKey, item.Category, "", "escalate", ch.ID, cleanNote, nowISO)
	if updatedMsg := e.updateBriefingWidgetItemState(messageID, item.ID, "opened", ch.ID, topicID, slug, ""); updatedMsg != nil {
		e.syncDiscordWidgetActionsAsync(ctx, []Message{*updatedMsg}, "")
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: topicID})
	e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: ch.ID, TopicID: topicID, Data: map[string]any{"action": "escalated", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", ChannelID: ch.ID, TopicID: topicID, Data: map[string]any{"kind": "digest", "id": updated.ID}})
	return map[string]any{
		"ok":         true,
		"action":     "open_thread",
		"digest_id":  updated.ID,
		"channel_id": ch.ID,
		"topic_id":   topicID,
		"topic_slug": slug,
		"item":       updated,
	}, nil
}

func (e *Engine) execDigestInvestigate(ctx context.Context, item *DigestItem, chID, cleanNote string, messageID int64) (map[string]any, error) {
	res, err := e.EscalateDigestItem(ctx, item.ID, chID, cleanNote)
	if err != nil {
		return nil, err
	}
	resCh, _ := res["channel_id"].(string)
	resTopic, _ := res["topic_id"].(string)
	slug := e.lookupTopicSlug(resTopic)
	if updatedMsg := e.updateBriefingWidgetItemState(messageID, item.ID, "investigating", resCh, resTopic, slug, ""); updatedMsg != nil {
		e.syncDiscordWidgetActionsAsync(ctx, []Message{*updatedMsg}, "")
	}
	res["action"] = "investigate"
	if slug != "" {
		res["topic_slug"] = slug
	}
	return res, nil
}

func (e *Engine) lookupTopicSlug(topicID string) string {
	if topicID == "" || e == nil || e.store == nil {
		return ""
	}
	if top, err := e.store.GetTopic(topicID); err == nil && top != nil {
		return top.Slug
	}
	return ""
}

// MarkDigestItemRead marks a digest ledger item as read with a read receipt.
func (e *Engine) MarkDigestItemRead(id, source string) (DigestItem, error) {
	if e == nil || e.store == nil {
		return DigestItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	nowISO := registry.NowISO()
	updated, err := e.store.MarkDigestItemRead(id, source, nowISO)
	if err != nil {
		return DigestItem{}, err
	}
	e.signalReceiptKeys(receiptKey("digest", updated.ID))
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "read", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": updated.ID, "action": "read"}})
	return updated, nil
}

// MarkAllDigestItemsRead marks all unread digest ledger items read with read receipts.
func (e *Engine) MarkAllDigestItemsRead(source string) (int, error) {
	if e == nil || e.store == nil {
		return 0, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	count, ids, err := e.store.MarkAllDigestItemsRead(source, registry.NowISO())
	if err != nil {
		return 0, err
	}
	if count > 0 {
		keys := make([]string, 0, len(ids))
		for _, id := range ids {
			keys = append(keys, receiptKey("digest", id))
		}
		e.signalReceiptKeys(keys...)
		e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "read_all", "count": count}})
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "action": "read_all", "count": count}})
	}
	return count, nil
}

// MarkDigestItemUnread clears a digest item's read receipt so it surfaces again as unread.
func (e *Engine) MarkDigestItemUnread(id string) (DigestItem, error) {
	if e == nil || e.store == nil {
		return DigestItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	updated, err := e.store.MarkDigestItemUnread(id)
	if err != nil {
		return DigestItem{}, err
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "unread", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": updated.ID, "action": "unread"}})
	return updated, nil
}

func deriveDigestMuteRule(item DigestItem, hours int) EventMuteRule {
	rule := EventMuteRule{
		Reason: fmt.Sprintf("Muted from digest: %s", truncateText(item.Title, 80)),
	}
	if hours > 0 {
		rule.Until = time.Now().UTC().Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
	}
	subj := strings.TrimSpace(item.Subject)
	cat := strings.ToLower(strings.TrimSpace(item.Category))
	if parts := strings.Split(subj, ":"); len(parts) >= 3 && cat != "" && strings.EqualFold(parts[0], cat) {
		rule.Subject = parts[0] + ":" + parts[1] + ":" + parts[2] + "*"
		return rule
	}
	if subj != "" && !strings.EqualFold(subj, cat) {
		rule.Subject = subj
		return rule
	}
	rule.Pattern = cmp.Or(cat, "other") + "."
	return rule
}

// MuteDigestItem creates a mute/snooze rule from a digest item, records negative stream feedback, and marks the item read.
func (e *Engine) MuteDigestItem(id string, hours int) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, err := e.store.GetDigestItem(id)
	if err != nil {
		return nil, err
	}
	rule, err := e.AddEventMute(deriveDigestMuteRule(*item, hours))
	if err != nil {
		return nil, err
	}
	nowISO := registry.NowISO()
	patKey := streamPatternKey(item.Category, "", item.Repo, item.Subject)
	_ = e.store.RecordStreamFeedback(patKey, item.Category, "", "mute", item.SuggestedChannel, "", nowISO)
	updated, err := e.store.MarkDigestItemRead(item.ID, "mute", nowISO)
	if err != nil {
		return nil, err
	}
	e.signalReceiptKeys(receiptKey("digest", updated.ID))
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "muted", "item": updated, "rule": rule}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": updated.ID, "action": "muted"}})
	return map[string]any{
		"ok":   true,
		"item": updated,
		"rule": rule,
	}, nil
}

// DismissDigestItem is a backward-compatible alias that marks a digest item read.
func (e *Engine) DismissDigestItem(id string) (DigestItem, error) {
	return e.MarkDigestItemRead(id, "dismiss")
}

func (e *Engine) execFleetDigestListTool(args map[string]any) (any, error) {
	page, err := e.ListDigestItemsPage(DigestListOptions{
		Status:   strArg(args, "status"),
		Category: strArg(args, "category"),
		Channel:  strArg(args, "channel"),
		Before:   strArg(args, "before"),
		Limit:    intArg(args, "limit", 25),
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"items":               page.Items,
		"count":               len(page.Items),
		"open_count":          page.OpenCount,
		"notified_count":      page.NotifiedCount,
		"investigating_count": page.InvestigatingCount,
		"handled_count":       page.HandledCount,
		"noise_count":         page.NoiseCount,
		"has_more":            page.HasMore,
		"next_cursor":         page.NextCursor,
	}, nil
}

func (e *Engine) execFleetDigestActTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("fleet_digest_act is forbidden during untrusted event turns", http.StatusForbidden)
	}
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "escalate"))
	id := strings.TrimSpace(strArg(args, "id"))
	if id == "" {
		return nil, newErr("id is required", http.StatusBadRequest)
	}
	switch action {
	case "mark_read", "dismiss":
		item, err := e.MarkDigestItemRead(id, action)
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "read", "item": item}, nil
	case "mark_unread":
		item, err := e.MarkDigestItemUnread(id)
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "unread", "item": item}, nil
	case "mute":
		return e.MuteDigestItem(id, intArg(args, "hours", 0))
	case "escalate":
		chID := strings.TrimSpace(strArg(args, "channel_id"))
		if chID == "" && tctx != nil && (tctx.ChannelID == "general" || tctx.ChannelID == "work") {
			chID = tctx.ChannelID
		}
		return e.EscalateDigestItem(ctx, id, chID, strArg(args, "note"))
	default:
		return nil, newErr(fmt.Sprintf("unsupported fleet_digest_act action %q (expected escalate, mark_read, mark_unread, or mute)", action), http.StatusBadRequest)
	}
}
