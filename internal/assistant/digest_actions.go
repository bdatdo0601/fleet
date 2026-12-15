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

// DigestActionOptions configures a per-item digest/briefing action.
type DigestActionOptions struct {
	Action        string
	ChannelID     string
	Note          string
	MessageID     int64
	Hours         int
	Scope         string // item | source | briefing_only (for ignore_events)
	WaitFor       string
	OnTimeout     string // re_evaluate | briefing | handled
	ForceNewTopic bool
}

// ExecuteDigestAction performs a per-item briefing or ledger action (done, defer, ignore_events, open_thread, investigate) without disturbing sibling items.
func (e *Engine) ExecuteDigestAction(
	ctx context.Context,
	id, action, targetChannel, note string,
	messageID int64,
	hours int,
) (map[string]any, error) {
	return e.ExecuteDigestActionWithOptions(ctx, id, DigestActionOptions{
		Action:    action,
		ChannelID: targetChannel,
		Note:      note,
		MessageID: messageID,
		Hours:     hours,
	})
}

// ExecuteDigestActionWithOptions performs a per-item briefing or ledger action with optional defer/ignore parameters.
func (e *Engine) ExecuteDigestActionWithOptions(ctx context.Context, id string, opts DigestActionOptions) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, err := e.store.GetDigestItem(id)
	if err != nil {
		return nil, err
	}
	cleanAction := strings.ToLower(strings.TrimSpace(opts.Action))
	if cleanAction == "dismiss" {
		cleanAction = "done"
	}
	if cleanAction == "snooze" {
		cleanAction = "defer"
	}
	now := time.Now()
	nowISO := formatTimerUTC(now.UTC())
	cleanNote := strings.TrimSpace(opts.Note)
	chID := normalizeDigestChannel(cmp.Or(strings.TrimSpace(opts.ChannelID), item.SuggestedChannel))
	messageID := opts.MessageID
	if messageID <= 0 && item.BriefingMessageID > 0 {
		messageID = item.BriefingMessageID
	}

	switch cleanAction {
	case "done":
		return e.execDigestDone(ctx, item, chID, cleanNote, messageID, nowISO)
	case "defer":
		return e.execDigestDefer(ctx, item, chID, opts, cleanNote, messageID, now, nowISO)
	case "ignore_events":
		return e.execDigestIgnoreEvents(ctx, item, opts.Hours, opts.Scope, cleanNote, messageID, nowISO)
	case "open_thread":
		return e.execDigestOpenThread(ctx, item, chID, cleanNote, messageID, opts.ForceNewTopic, nowISO)
	case "investigate":
		return e.execDigestInvestigate(ctx, item, chID, cleanNote, messageID)
	default:
		return nil, newErr(fmt.Sprintf("unsupported digest action %q (expected done, defer, ignore_events, open_thread, or investigate)", opts.Action), http.StatusBadRequest)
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
	e.closeLinkedTopicsForDigest(ctx, updated.ID)
	e.signalReceiptKeys(receiptKey("digest", updated.ID))
	if updatedMsg := e.updateBriefingWidgetItemState(messageID, item.ID, "done", "", "", "", ""); updatedMsg != nil {
		e.syncDiscordWidgetActionsAsync(ctx, []Message{*updatedMsg}, "")
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": updated.ID, "action": "done"}})
	return map[string]any{"ok": true, "action": "done", "digest_id": updated.ID, "item": updated}, nil
}

func (e *Engine) execDigestDefer(ctx context.Context, item *DigestItem, chID string, opts DigestActionOptions, cleanNote string, messageID int64, now time.Time, nowISO string) (map[string]any, error) {
	onTimeout := normalizeDeferOnTimeout(opts.OnTimeout)
	waitFor := strings.TrimSpace(opts.WaitFor)
	var holdUntil, triageNote string
	if onTimeout == "briefing" {
		holdUntil = formatTimerUTC(now.UTC().Add(24 * time.Hour))
		if waitFor == "" {
			waitFor = "next_briefing"
		}
		triageNote = cmp.Or(cleanNote, "Deferred to next scheduled briefing")
	} else {
		hours := opts.Hours
		if hours <= 0 {
			hours = 4
		}
		hours = min(hours, 168)
		holdUntil = formatTimerUTC(now.UTC().Add(time.Duration(hours) * time.Hour))
		triageNote = cmp.Or(cleanNote, fmt.Sprintf("Deferred for %dh", hours))
	}
	updated, err := e.store.UpdateDigestItemTriage(item.ID, TriageDigestUpdate{
		Status:             DigestStatusOpen,
		TriageNote:         triageNote,
		HoldUntil:          &holdUntil,
		DeferWaitFor:       &waitFor,
		DeferOnTimeout:     &onTimeout,
		ReviewedEventCount: item.EventCount,
		DispositionReason:  "user_defer",
		NowISO:             nowISO,
	})
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		DigestID:  updated.ID,
		Stage:     DecisionStageUser,
		Outcome:   "defer",
		ActorType: ActorTypeUser,
		ActorID:   "user",
		Reason:    triageNote,
		ChannelID: chID,
		CreatedAt: nowISO,
	})
	if updatedMsg := e.updateBriefingWidgetItemState(messageID, item.ID, "deferred", "", "", "", holdUntil); updatedMsg != nil {
		e.syncDiscordWidgetActionsAsync(ctx, []Message{*updatedMsg}, "")
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "deferred", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": updated.ID, "action": "defer"}})
	return map[string]any{
		"ok":         true,
		"action":     "defer",
		"digest_id":  updated.ID,
		"hold_until": holdUntil,
		"on_timeout": onTimeout,
		"item":       updated,
	}, nil
}

func (e *Engine) execDigestIgnoreEvents(ctx context.Context, item *DigestItem, hours int, scope, cleanNote string, messageID int64, nowISO string) (map[string]any, error) {
	if hours < 0 {
		hours = 0
	}
	if hours > 720 {
		hours = 720
	}
	normScope := normalizeDigestIgnoreScope(scope)
	muteRes, err := e.muteDigestItemWithScopeCtx(ctx, item.ID, hours, normScope)
	if err != nil {
		return nil, err
	}
	durLabel := "forever"
	if hours > 0 {
		durLabel = fmt.Sprintf("for %dh", hours)
	}
	var reason string
	switch normScope {
	case "item":
		reason = cmp.Or(cleanNote, fmt.Sprintf("Muted this subject (%s)", durLabel))
	case "briefing_only":
		reason = cmp.Or(cleanNote, fmt.Sprintf("Routed matching source to scheduled briefings (%s)", durLabel))
	default:
		reason = cmp.Or(cleanNote, fmt.Sprintf("Muted all matching events (%s)", durLabel))
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		DigestID:  item.ID,
		Stage:     DecisionStageUser,
		Outcome:   "ignore_events",
		ActorType: ActorTypeUser,
		ActorID:   "user",
		Reason:    reason,
		ChannelID: item.SuggestedChannel,
		CreatedAt: nowISO,
	})
	if updatedMsg := e.updateBriefingWidgetItemState(messageID, item.ID, "ignored", "", "", "", ""); updatedMsg != nil {
		e.syncDiscordWidgetActionsAsync(ctx, []Message{*updatedMsg}, "")
	}
	return map[string]any{
		"ok":        true,
		"action":    "ignore_events",
		"scope":     normScope,
		"digest_id": item.ID,
		"hours":     hours,
		"item":      muteRes["item"],
		"rule":      muteRes["rule"],
	}, nil
}

func (e *Engine) execDigestOpenThread(ctx context.Context, item *DigestItem, chID, cleanNote string, messageID int64, forceNewTopic bool, nowISO string) (map[string]any, error) {
	ch, cErr := e.store.GetChannel(chID)
	if cErr != nil || ch == nil {
		ch, cErr = e.store.GetChannel("general")
		if cErr != nil || ch == nil {
			return nil, newErr("target channel unavailable", http.StatusServiceUnavailable)
		}
	}
	var topicID string
	if !forceNewTopic && item.EscalatedTopicID != "" {
		topicID = e.resumeTopicByID(*ch, item.EscalatedTopicID)
	}
	if topicID == "" {
		if forceNewTopic {
			created, tErr := e.store.CreateTopic(Topic{
				ChannelID:    ch.ID,
				ContextEpoch: ch.ContextEpoch,
				Title:        truncateText(cmp.Or(item.Title, item.Subject), 80),
				Summary:      truncateText(item.Summary, 200),
				GroupKey:     item.BriefingGroupKey,
				Status:       TopicStatusOngoing,
			})
			if tErr != nil {
				return nil, tErr
			}
			topicID = created.ID
		} else {
			var tErr error
			topicID, tErr = e.resolveOrCreateDigestTopic(*ch, item)
			if tErr != nil {
				return nil, tErr
			}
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
	_ = e.store.LinkBriefingTopic(updated.ID, topicID)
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

func normalizeDigestIgnoreScope(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "item":
		return "item"
	case "briefing_only":
		return "briefing_only"
	default:
		return "source"
	}
}

func deriveDigestIgnorePreviewTargets(item DigestItem) (itemTarget, sourceTarget string) {
	base := deriveDigestMuteRule(item, 0)
	switch {
	case base.Subject != "":
		sourceTarget = base.Subject
	case base.Pattern != "":
		sourceTarget = base.Pattern + "*"
	default:
		sourceTarget = cmp.Or(strings.ToLower(strings.TrimSpace(item.Category)), "other") + ".*"
	}
	subj := strings.TrimSpace(item.Subject)
	if subj != "" && !strings.EqualFold(subj, sourceTarget) {
		itemTarget = subj
	}
	return itemTarget, sourceTarget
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

func deriveDigestScopedRules(item DigestItem, hours int, scope string) (isIngress bool, ingressRule EventIngressRule, muteRule EventMuteRule) {
	normScope := normalizeDigestIgnoreScope(scope)
	if normScope == "item" {
		if subj := strings.TrimSpace(item.Subject); subj != "" {
			rule := EventMuteRule{
				Subject: subj,
				Reason:  fmt.Sprintf("Muted item from digest: %s", truncateText(item.Title, 80)),
			}
			if hours > 0 {
				rule.Until = time.Now().UTC().Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
			}
			return false, EventIngressRule{}, rule
		}
	}
	base := deriveDigestMuteRule(item, hours)
	if normScope == "briefing_only" {
		on := true
		ing := EventIngressRule{
			Name:       truncateText("Briefing only: "+cmp.Or(item.Title, item.Subject, item.Category), 60),
			Enabled:    &on,
			MatchQuery: buildMuteMatchQuery(base.Pattern, base.Subject, base.Actor),
			Sink:       IngressSinkDigest,
			Priority:   TriageTierLow,
			ExpiresAt:  base.Until,
			Reason:     fmt.Sprintf("Routed to scheduled briefings: %s", truncateText(item.Title, 80)),
		}
		return true, ing, EventMuteRule{}
	}
	return false, EventIngressRule{}, base
}

// MuteDigestItem creates a global mute/snooze rule from a digest item, records negative stream feedback, and marks the item read.
func (e *Engine) MuteDigestItem(id string, hours int) (map[string]any, error) {
	return e.MuteDigestItemWithScope(id, hours, "source")
}

// MuteDigestItemWithScope creates a scoped mute/briefing-only rule from a digest item, records stream feedback, and marks the item read.
func (e *Engine) MuteDigestItemWithScope(id string, hours int, scope string) (map[string]any, error) {
	return e.muteDigestItemWithScopeCtx(context.Background(), id, hours, scope)
}

func (e *Engine) muteDigestItemWithScopeCtx(ctx context.Context, id string, hours int, scope string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, err := e.store.GetDigestItem(id)
	if err != nil {
		return nil, err
	}
	normScope := normalizeDigestIgnoreScope(scope)
	isIngress, ingRule, muteRule := deriveDigestScopedRules(*item, hours, normScope)
	var savedRule any
	if isIngress {
		added, addErr := e.AddIngressRule(ingRule)
		if addErr != nil {
			return nil, addErr
		}
		savedRule = added
	} else {
		added, addErr := e.AddEventMute(muteRule)
		if addErr != nil {
			return nil, addErr
		}
		savedRule = added
	}
	nowISO := registry.NowISO()
	patKey := streamPatternKey(item.Category, "", item.Repo, item.Subject)
	_ = e.store.RecordStreamFeedback(patKey, item.Category, "", "mute", item.SuggestedChannel, normScope, nowISO)
	updated, err := e.store.MarkDigestItemRead(item.ID, "mute", nowISO)
	if err != nil {
		return nil, err
	}
	e.closeLinkedTopicsForDigest(ctx, updated.ID)
	e.signalReceiptKeys(receiptKey("digest", updated.ID))
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "muted", "item": updated, "rule": savedRule, "scope": normScope}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": updated.ID, "action": "muted"}})
	return map[string]any{
		"ok":    true,
		"scope": normScope,
		"item":  updated,
		"rule":  savedRule,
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
		return e.muteDigestItemWithScopeCtx(ctx, id, intArg(args, "hours", 0), "source")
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
