package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

type resolvedTriageCard struct {
	Item     DigestItem
	Decision triageDecisionItem
	Channel  string
	TopicID  string
}

type triageExecutionBatches struct {
	now                      time.Time
	nowISO                   string
	mode                     string
	force                    bool
	tCfg                     EventTriageConfig
	candMap                  map[string]Topic
	directBatches            map[string][]resolvedTriageCard
	directBatchOrder         []string
	investigateBatches       map[string][]resolvedTriageCard
	investigateOrder         []string
	notifiedSummaryByChannel map[string][]string
	discordMirroredByChannel map[string]bool
	loudByChannel            map[string]bool
}

func (e *Engine) executeTriageDecisions(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	due []DigestItem,
	decisions map[string]triageDecisionItem,
	candMap map[string]Topic,
	mode string,
	force bool,
	now time.Time,
	st *TriageStatus,
) {
	b := triageExecutionBatches{
		now:                      now,
		nowISO:                   formatTimerUTC(now.UTC()),
		mode:                     mode,
		force:                    force,
		tCfg:                     tCfg,
		candMap:                  candMap,
		directBatches:            make(map[string][]resolvedTriageCard),
		investigateBatches:       make(map[string][]resolvedTriageCard),
		notifiedSummaryByChannel: make(map[string][]string),
		discordMirroredByChannel: make(map[string]bool),
		loudByChannel:            make(map[string]bool),
	}
	for _, it := range due {
		e.applyTriageDecisionCard(ctx, &b, it, decisions[it.ID], st)
	}
	e.flushTriageDirectBatches(ctx, &b, st)
	e.flushTriageInvestigateBatches(ctx, &b, st)
	e.emitRolledUpTriageNotifications(ctx, cfg, b.notifiedSummaryByChannel, b.discordMirroredByChannel, b.loudByChannel)
}

func (e *Engine) applyTriageDecisionCard(ctx context.Context, b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, st *TriageStatus) {
	st.ReviewedCount++
	if dec.ID == "" {
		dec = triageDecisionItem{ID: it.ID, Action: "hold", TriageNote: "Held pending review"}
	}
	chID := normalizeDigestChannel(cmp.Or(dec.Channel, it.SuggestedChannel))
	matchedTopicID := e.validateMatchedTriageTopic(dec.MatchedTopicID, b.candMap, it)
	dec.Title = cmp.Or(strings.TrimSpace(dec.Title), it.Title)
	dec.Summary = cmp.Or(strings.TrimSpace(dec.Summary), it.Summary)

	switch dec.Action {
	case "handled", "noise":
		e.markTriageCardResolved(it, dec, chID, b.nowISO, st)
	case "hold":
		e.holdTriageCard(it, dec, chID, b.now, b.nowISO, st)
	case "direct_notify":
		e.stageDirectTriageCard(ctx, b, it, dec, chID, matchedTopicID, st)
	case "investigate":
		e.stageInvestigateTriageCard(b, it, dec, chID, matchedTopicID, st)
	}
}

func (e *Engine) markTriageCardResolved(it DigestItem, dec triageDecisionItem, chID, nowISO string, st *TriageStatus) {
	targetStatus := DigestStatusHandled
	if dec.Action == "noise" {
		targetStatus = DigestStatusNoise
		st.NoiseCount++
	} else {
		st.HandledCount++
	}
	if _, err := e.store.UpdateDigestItemTriage(it.ID, TriageDigestUpdate{
		Status:             targetStatus,
		SuggestedChannel:   chID,
		Title:              dec.Title,
		Summary:            dec.Summary,
		TriageNote:         cmp.Or(dec.TriageNote, "Resolved during triage"),
		ReviewedEventCount: it.EventCount,
		ReadSource:         "triage",
		DispositionReason:  "triage_" + dec.Action,
		NowISO:             nowISO,
	}); err == nil {
		e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": dec.Action, "id": it.ID}})
	}
}

func (e *Engine) holdTriageCard(it DigestItem, dec triageDecisionItem, chID string, now time.Time, nowISO string, st *TriageStatus) {
	st.HeldCount++
	holdUntil := ""
	if dec.HoldMinutes > 0 {
		holdUntil = formatTimerUTC(now.UTC().Add(time.Duration(min(dec.HoldMinutes, 7*24*60)) * time.Minute))
	}
	_, _ = e.store.UpdateDigestItemTriage(it.ID, TriageDigestUpdate{
		Status:             DigestStatusUnread,
		SuggestedChannel:   chID,
		Title:              dec.Title,
		Summary:            dec.Summary,
		TriageNote:         cmp.Or(dec.TriageNote, "Held for later review"),
		HoldUntil:          holdUntil,
		ReviewedEventCount: it.EventCount,
		NowISO:             nowISO,
	})
}

func (e *Engine) deferTriageBudgetCard(it DigestItem, chID, nowISO string, st *TriageStatus) {
	st.DeferredCount++
	_, _ = e.store.UpdateDigestItemTriage(it.ID, TriageDigestUpdate{
		Status:             DigestStatusUnread,
		SuggestedChannel:   chID,
		TriageNote:         "Deferred — hourly escalation budget reached",
		ReviewedEventCount: it.EventCount,
		NowISO:             nowISO,
	})
}

func (e *Engine) stageDirectTriageCard(ctx context.Context, b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, chID, matchedTopicID string, st *TriageStatus) {
	if !e.allowHourlySlot(&e.proactiveWakes, b.tCfg.MaxEscalationsPerHour, b.now) {
		e.deferTriageBudgetCard(it, chID, b.nowISO, st)
		return
	}
	if matchedTopicID != "" && e.appendDirectTriageToTopic(ctx, it, dec, matchedTopicID, b.nowISO) {
		st.DirectNotifiedCount++
		b.notifiedSummaryByChannel[chID] = append(b.notifiedSummaryByChannel[chID], dec.Title)
		sev := strings.ToLower(strings.TrimSpace(it.Severity))
		hasUrgent := sev == "error" || sev == "critical"
		alertDec := e.resolveTriageBriefingDelivery(e.Config(), chID, b.mode, hasUrgent, b.now)
		if alertDec.Action != NotifyActionDrop && !alertDec.Silent {
			b.loudByChannel[chID] = true
		}
		return
	}
	pk := chID + "|" + triageTrustKey(it)
	if _, exists := b.directBatches[pk]; !exists {
		b.directBatchOrder = append(b.directBatchOrder, pk)
	}
	b.directBatches[pk] = append(b.directBatches[pk], resolvedTriageCard{Item: it, Decision: dec, Channel: chID})
}

func (e *Engine) stageInvestigateTriageCard(b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, chID, matchedTopicID string, st *TriageStatus) {
	if !e.allowHourlySlot(&e.proactiveWakes, b.tCfg.MaxEscalationsPerHour, b.now) {
		e.deferTriageBudgetCard(it, chID, b.nowISO, st)
		return
	}
	gk := cmp.Or(matchedTopicID, strings.TrimSpace(dec.GroupKey), it.ID)
	pk := chID + "|" + triageTrustKey(it) + "|" + gk
	if _, exists := b.investigateBatches[pk]; !exists {
		b.investigateOrder = append(b.investigateOrder, pk)
	}
	b.investigateBatches[pk] = append(b.investigateBatches[pk], resolvedTriageCard{
		Item:     it,
		Decision: dec,
		Channel:  chID,
		TopicID:  matchedTopicID,
	})
}

func triageTrustKey(it DigestItem) string {
	if it.IsTrusted() {
		return "trusted"
	}
	return "untrusted"
}

func (e *Engine) flushTriageDirectBatches(ctx context.Context, b *triageExecutionBatches, st *TriageStatus) {
	for _, pk := range b.directBatchOrder {
		group := b.directBatches[pk]
		postedCount, mirroredDiscord, loud := e.emitDirectTriageBriefing(ctx, group, b.mode, b.force, b.now, b.nowISO)
		if postedCount <= 0 {
			continue
		}
		st.DirectNotifiedCount += postedCount
		chID := group[0].Channel
		if mirroredDiscord {
			b.discordMirroredByChannel[chID] = true
		}
		if loud {
			b.loudByChannel[chID] = true
		}
		for _, g := range group {
			b.notifiedSummaryByChannel[chID] = append(b.notifiedSummaryByChannel[chID], g.Decision.Title)
		}
	}
}

func (e *Engine) flushTriageInvestigateBatches(ctx context.Context, b *triageExecutionBatches, st *TriageStatus) {
	enqueuedAny := false
	for _, pk := range b.investigateOrder {
		if invCount := e.enqueueInvestigateTriageGroup(ctx, b.investigateBatches[pk], b.now, b.nowISO); invCount > 0 {
			st.InvestigatedCount += invCount
			enqueuedAny = true
		}
	}
	if enqueuedAny {
		e.notify()
	}
}

func (e *Engine) validateMatchedTriageTopic(rawTopicID string, candMap map[string]Topic, it DigestItem) string {
	tid := strings.TrimSpace(rawTopicID)
	if tid != "" {
		if top, ok := candMap[tid]; ok && top.Status == TopicStatusOngoing {
			return top.ID
		}
		if top, err := e.store.GetTopic(tid); err == nil && top != nil && top.Status == TopicStatusOngoing {
			return top.ID
		}
	}
	if it.SessionID != "" {
		if matches, err := e.store.FindOngoingTopicsBySession(it.SessionID); err == nil && len(matches) > 0 {
			return matches[0].ID
		}
	}
	for _, b := range it.Bindings {
		if b.Provider == "" || b.ChannelID == "" {
			continue
		}
		if matches, err := e.store.FindOngoingTopicsByConversation(b.Provider, b.Account, b.ChannelID, b.ThreadTS, b.LastTS); err == nil && len(matches) > 0 {
			return matches[0].TopicID
		}
	}
	return ""
}

func (e *Engine) appendDirectTriageToTopic(_ context.Context, it DigestItem, dec triageDecisionItem, topicID, nowISO string) bool {
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil || top.Status != TopicStatusOngoing {
		return false
	}
	ch, err := e.store.GetChannel(top.ChannelID)
	if err != nil || ch == nil {
		return false
	}
	e.attachDigestBindings(top.ID, &it)
	body := strings.TrimSpace(dec.Summary)
	if !it.IsTrusted() && body != "" {
		body = wrapUntrustedEventData(body)
	}
	content := fmt.Sprintf("**%s**\n%s", cmp.Or(dec.Title, it.Title), body)
	msg, aErr := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      top.ID,
		Role:         "assistant",
		Content:      strings.TrimSpace(content),
		Source:       "triage",
	})
	if aErr != nil {
		return false
	}
	e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, TopicID: top.ID, Data: msg})
	_, _ = e.store.UpdateDigestItemTriage(it.ID, TriageDigestUpdate{
		Status:             DigestStatusEscalated,
		SuggestedChannel:   ch.ID,
		EscalatedChannel:   ch.ID,
		EscalatedTopicID:   top.ID,
		Title:              dec.Title,
		Summary:            dec.Summary,
		TriageNote:         cmp.Or(dec.TriageNote, "Posted direct update to open topic"),
		ReviewedEventCount: it.EventCount,
		ReadSource:         "triage",
		DispositionReason:  "triage_direct_notify",
		NowISO:             nowISO,
	})
	e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: ch.ID, TopicID: top.ID, Data: map[string]any{"action": "escalated", "id": it.ID}})
	return true
}

func triageGroupHasUrgentCard(group []resolvedTriageCard) bool {
	for _, g := range group {
		sev := strings.ToLower(strings.TrimSpace(g.Item.Severity))
		if sev == "error" || sev == "critical" {
			return true
		}
	}
	return false
}

const maxMergedBriefingItems = 12

func buildTriageBriefingItemsAndContent(group []resolvedTriageCard, chID, mode string, trusted bool) (header, body string, widgetItems []map[string]any) {
	widgetItems = make([]map[string]any, 0, len(group))
	for _, g := range group {
		title := cmp.Or(strings.TrimSpace(g.Decision.Title), g.Item.Title)
		summary := cmp.Or(strings.TrimSpace(g.Decision.Summary), g.Item.Summary)
		widgetItems = append(widgetItems, map[string]any{
			"digest_id":  g.Item.ID,
			"category":   g.Item.Category,
			"severity":   g.Item.Severity,
			"subject":    g.Item.Subject,
			"title":      title,
			"summary":    summary,
			"status":     "open",
			"channel_id": chID,
			"topic_id":   "",
		})
	}
	header, body = formatTriageBriefingText(widgetItems, mode, trusted)
	return header, body, widgetItems
}

func formatTriageBriefingText(items []map[string]any, mode string, trusted bool) (header, body string) {
	lines := make([]string, 0, len(items))
	for _, entry := range items {
		cat := cmp.Or(strings.TrimSpace(strVal(entry["category"])), "other")
		title := cmp.Or(strings.TrimSpace(strVal(entry["title"])), "Event Update")
		summary := strings.TrimSpace(strVal(entry["summary"]))
		lines = append(lines, fmt.Sprintf("- **[%s]** %s — %s", cat, title, truncateText(summary, 180)))
	}
	body = strings.Join(lines, "\n")
	if !trusted {
		body = wrapUntrustedEventData(body)
	}
	header = fmt.Sprintf("Triage Briefing (%d item%s)", len(items), pluralS(len(items)))
	if mode == "briefing" {
		header = fmt.Sprintf("Scheduled Triage Briefing (%d item%s)", len(items), pluralS(len(items)))
	}
	return header, body
}

func extractTriageBriefingItems(dataMap map[string]any) []map[string]any {
	switch raw := dataMap["items"].(type) {
	case []map[string]any:
		return slices.Clone(raw)
	case []any:
		out := make([]map[string]any, 0, len(raw))
		for _, el := range raw {
			if m, ok := el.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func (e *Engine) findRecentMergeableBriefingID(chID string, now time.Time) (int64, bool) {
	mergeMins := effectiveBriefingMergeMinutes(e.Config().Events.Triage)
	if mergeMins <= 0 {
		return 0, false
	}
	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		return 0, false
	}
	latest, err := e.store.GetLatestChannelMessage(ch.ID, ch.ContextEpoch)
	if err != nil || latest == nil || latest.TopicID != "" || latest.Role != "assistant" || latest.Source != "triage" {
		return 0, false
	}
	createdAt := parseStoreTimestampUTC(latest.CreatedAt, time.Time{})
	if createdAt.IsZero() {
		return 0, false
	}
	age := now.UTC().Sub(createdAt)
	if age < -5*time.Second || age > time.Duration(mergeMins)*time.Minute {
		return 0, false
	}
	return latest.ID, true
}

func mergeBriefingWidgetItems(existing, newItems []map[string]any) ([]map[string]any, bool) {
	seen := make(map[string]bool, len(existing))
	for _, it := range existing {
		if did := strings.ToLower(strings.TrimSpace(strVal(it["digest_id"]))); did != "" {
			seen[did] = true
		}
	}
	merged := slices.Clone(existing)
	for _, ni := range newItems {
		did := strings.ToLower(strings.TrimSpace(strVal(ni["digest_id"])))
		if did != "" && seen[did] {
			continue
		}
		if did != "" {
			seen[did] = true
		}
		merged = append(merged, ni)
	}
	if len(merged) == 0 || len(merged) > maxMergedBriefingItems {
		return nil, false
	}
	return merged, true
}

func (e *Engine) tryMergeIntoRecentTriageBriefing(
	chID string,
	newItems []map[string]any,
	mode string,
	trusted bool,
	now time.Time,
) (Message, bool) {
	if e == nil || e.store == nil || len(newItems) == 0 {
		return Message{}, false
	}
	msgID, ok := e.findRecentMergeableBriefingID(chID, now)
	if !ok {
		return Message{}, false
	}

	e.widgetActionMu.Lock()
	defer e.widgetActionMu.Unlock()

	msg, err := e.store.GetMessageByID(msgID)
	if err != nil || msg == nil || msg.TopicID != "" || msg.Source != "triage" {
		return Message{}, false
	}
	for wi := range msg.Widgets {
		if msg.Widgets[wi].Kind != "triage_briefing" {
			continue
		}
		dataMap, ok := msg.Widgets[wi].Data.(map[string]any)
		if !ok || strVal(dataMap["mode"]) != mode || boolVal(dataMap["trusted"]) != trusted {
			continue
		}
		merged, fit := mergeBriefingWidgetItems(extractTriageBriefingItems(dataMap), newItems)
		if !fit {
			return Message{}, false
		}
		header, body := formatTriageBriefingText(merged, mode, trusted)
		content := header
		if body != "" {
			content = fmt.Sprintf("**%s**\n%s", header, body)
		}
		msg.Widgets[wi].Title = header
		dataMap["items"] = merged
		if e.store.UpdateMessageContent(msg.ID, content) != nil || e.store.UpdateMessageWidgets(msg.ID, msg.Widgets) != nil {
			return Message{}, false
		}
		msg.Content = content
		e.publishEvent(StreamEvent{
			Type:      "message.updated",
			ChannelID: msg.ChannelID,
			TopicID:   msg.TopicID,
			Data: map[string]any{
				"id":       msg.ID,
				"topic_id": msg.TopicID,
				"content":  msg.Content,
				"widgets":  msg.Widgets,
			},
		})
		return *msg, true
	}
	return Message{}, false
}

func (e *Engine) emitDirectTriageBriefing(ctx context.Context, group []resolvedTriageCard, mode string, force bool, now time.Time, nowISO string) (int, bool, bool) {
	if len(group) == 0 {
		return 0, false, false
	}
	chID := normalizeDigestChannel(group[0].Channel)
	trusted := group[0].Item.IsTrusted()
	hasUrgent := triageGroupHasUrgentCard(group)

	header, body, widgetItems := buildTriageBriefingItemsAndContent(group, chID, mode, trusted)

	var posted Message
	mergedExisting := false
	if !force && mode == "sweep" && !hasUrgent {
		posted, mergedExisting = e.tryMergeIntoRecentTriageBriefing(chID, widgetItems, mode, trusted, now)
	}
	if !mergedExisting {
		widget := WidgetPayload{
			Kind:  "triage_briefing",
			Title: header,
			Data: map[string]any{
				"trusted":    trusted,
				"mode":       mode,
				"channel_id": chID,
				"items":      widgetItems,
			},
		}
		var err error
		posted, _, err = e.PostDirectChannelNotice(ctx, DirectChannelNoticeInput{
			ChannelID:  chID,
			Title:      header,
			Body:       body,
			Source:     "triage",
			Widgets:    []WidgetPayload{widget},
			SkipOutbox: true,
		})
		if err != nil {
			return 0, false, false
		}
	}
	for _, g := range group {
		_, _ = e.store.UpdateDigestItemTriage(g.Item.ID, TriageDigestUpdate{
			Status:             DigestStatusEscalated,
			SuggestedChannel:   chID,
			EscalatedChannel:   chID,
			Title:              g.Decision.Title,
			Summary:            g.Decision.Summary,
			TriageNote:         cmp.Or(g.Decision.TriageNote, "Surfaced in Triage Briefing"),
			ReviewedEventCount: g.Item.EventCount,
			BriefingMessageID:  posted.ID,
			ReadSource:         "triage",
			DispositionReason:  "triage_direct_notify",
			NowISO:             nowISO,
		})
		e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: chID, Data: map[string]any{"action": "escalated", "id": g.Item.ID}})
	}
	e.publishEvent(StreamEvent{Type: "attention_updated", ChannelID: chID, Data: map[string]any{"kind": "triage_briefing", "count": len(group)}})
	var mirrored, loud bool
	if mergedExisting {
		mirrored, loud = e.syncMergedTriageBriefingToDiscord(ctx, posted, mode, hasUrgent, now)
	} else {
		mirrored, loud = e.mirrorTriageBriefingToDiscord(ctx, posted, mode, hasUrgent, now)
	}
	return len(group), mirrored, loud
}

func (e *Engine) enqueueInvestigateTriageGroup(_ context.Context, group []resolvedTriageCard, now time.Time, nowISO string) int {
	if len(group) == 0 {
		return 0
	}
	ch, topicID, firstTitle, ok := e.ensureInvestigateTarget(group[0])
	if !ok {
		return 0
	}
	trusted, decision, details, allBindings := e.collectInvestigateGroupPrompt(topicID, group)
	prompt := fmt.Sprintf(
		"Triage Investigation (%d item%s):\n%s\n\nComplete brief read-only checks (1-2 targeted calls max; use conversation read tools for messaging events) to verify current status and root cause. "+
			"If already resolved or answered, call `topic_resolve(status=\"done\", reason=\"...\")` and give a 1-line summary. Otherwise summarize findings in #%s (1-line headline <=80 chars + <=3 short bullets) and offer 1-tap next actions via `render_card` (`choices`) or `render_a2ui`.",
		len(group), pluralS(len(group)), details, ch.ID,
	)

	dedupe := fmt.Sprintf("triage:%s:%d", group[0].Item.ID, now.UTC().UnixNano())
	payload := map[string]any{
		"event_count":        len(group),
		"decision":           decision,
		"triage_investigate": true,
		"prompt":             prompt,
		"topic_title":        truncateText(firstTitle, 64),
		"topic_summary":      truncateText(cmp.Or(group[0].Decision.Summary, group[0].Item.Summary), 160),
	}
	var untrustedRefs []UntrustedEventRef
	if !trusted {
		for _, g := range group {
			if !g.Item.IsTrusted() {
				untrustedRefs = append(untrustedRefs, g.Item.EffectiveUntrustedEvents()...)
			}
		}
	}
	setPayloadEventTrust(payload, trusted, untrustedRefs)
	attachSplitBindingsToPayload(payload, allBindings)
	inboxEv, ins, qErr := e.store.EnqueueInboxTopic(ch.ID, topicID, "event_batch", dedupe, payload, "")
	if qErr != nil || !ins {
		return 0
	}
	e.recordInvestigatedGroupItems(ch.ID, topicID, inboxEv.ID, nowISO, group)
	return len(group)
}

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
	if topicID != "" {
		topicID = e.resumeTopicByID(*ch, topicID)
	}
	firstTitle := cmp.Or(strings.TrimSpace(first.Decision.Title), first.Item.Title, "Triage Investigation")
	if topicID == "" {
		created, cErr := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        truncateText(firstTitle, 80),
			Summary:      truncateText(cmp.Or(first.Decision.Summary, first.Item.Summary), 160),
			Status:       TopicStatusOngoing,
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

func (e *Engine) recordInvestigatedGroupItems(chID, topicID string, inboxID int64, nowISO string, group []resolvedTriageCard) {
	for _, g := range group {
		_, _ = e.store.UpdateDigestItemTriage(g.Item.ID, TriageDigestUpdate{
			Status:             DigestStatusEscalated,
			SuggestedChannel:   chID,
			EscalatedChannel:   chID,
			EscalatedTopicID:   topicID,
			EscalatedInboxID:   inboxID,
			Title:              g.Decision.Title,
			Summary:            g.Decision.Summary,
			TriageNote:         cmp.Or(g.Decision.TriageNote, "Escalated for investigation"),
			ReviewedEventCount: g.Item.EventCount,
			ReadSource:         "triage",
			DispositionReason:  "triage_investigate",
			NowISO:             nowISO,
		})
		e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: chID, TopicID: topicID, Data: map[string]any{"action": "escalated", "id": g.Item.ID}})
	}
}

func (e *Engine) emitRolledUpTriageNotifications(ctx context.Context, cfg Config, byChannel map[string][]string, discordMirrored, loudByChannel map[string]bool) {
	if len(byChannel) == 0 {
		return
	}
	channels := make([]string, 0, len(byChannel))
	for chID := range byChannel {
		channels = append(channels, chID)
	}
	slices.Sort(channels)
	for _, chID := range channels {
		titles := byChannel[chID]
		loud := loudByChannel[chID]
		if len(titles) == 0 || (discordMirrored[chID] && (!cfg.Notifications.Enabled || !loud)) {
			continue
		}
		summaryTitle := fmt.Sprintf("Triage Briefing in #%s (%d item%s)", chID, len(titles), pluralS(len(titles)))
		body := "- " + strings.Join(titles[:min(len(titles), 5)], "\n- ")
		prio := "normal"
		if !loud {
			prio = "low"
		}
		item, oErr := e.store.AddOutboxWithOptions(OutboxInput{
			ChannelID:  chID,
			Priority:   prio,
			Title:      summaryTitle,
			Body:       body,
			Actionable: loud,
		})
		if oErr != nil {
			continue
		}
		e.publishEvent(StreamEvent{Type: "outbox", ChannelID: chID, Data: item})
		if !discordMirrored[chID] && (cfg.Discord.Enabled || cfg.Notifications.Enabled) && priorityMeetsMin(item.Priority, cfg.Notifications.MinPriority) {
			e.spawnBG(ctx, 10*time.Second, func(nCtx context.Context) {
				e.dispatchOutboxNotification(nCtx, item)
			})
		} else if cfg.Notifications.Enabled && priorityMeetsMin(item.Priority, cfg.Notifications.MinPriority) {
			e.spawnBG(ctx, 10*time.Second, func(nCtx context.Context) {
				if dErr := e.dispatchNotification(nCtx, Notification{
					Category:  "outbox",
					ChannelID: item.ChannelID,
					OutboxID:  item.ID,
					Priority:  item.Priority,
					Title:     item.Title,
					Summary:   item.Body,
				}); dErr == nil {
					_ = e.store.MarkOutboxDelivered(item.ID)
				}
			})
		}
	}
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
