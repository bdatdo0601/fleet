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
		dec = triageDecisionItem{ID: it.ID, Action: "hold", TriageNote: "Held pending review", ActorType: ActorTypeSystem, ActorID: "triage_default"}
	}
	if dec.Action == "hold" && isHoldExhausted(it, b.tCfg, b.now) {
		dec.Action = "direct_notify"
		dec.TriageNote = cmp.Or(dec.TriageNote, "Hold limit reached — surfacing notification")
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

func (e *Engine) recordTriageDecisionTrace(it DigestItem, dec triageDecisionItem, outcome, chID, topicID string, inboxID int64) {
	if e == nil || e.store == nil {
		return
	}
	rawID := firstPositiveInt64(it.EventIDs)
	if rawEvs, err := e.store.ListDigestRawEvents(it.ID); err == nil && len(rawEvs) > 0 {
		rawID = rawEvs[0].RawEventID
	}
	trustVerdict := TrustVerdictTrusted
	if !it.IsTrusted() {
		trustVerdict = TrustVerdictUntrusted
	}
	actorType := cmp.Or(dec.ActorType, ActorTypeJev)
	actorID := cmp.Or(dec.ActorID, "triage")
	if outcome == "stale_rearm" {
		actorType = ActorTypeSystem
		actorID = "revision_cas"
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		RawEventID:   rawID,
		DigestID:     it.ID,
		InboxID:      inboxID,
		TopicID:      topicID,
		Stage:        DecisionStageTriage,
		Outcome:      outcome,
		ActorType:    actorType,
		ActorID:      actorID,
		Reason:       dec.TriageNote,
		TrustVerdict: trustVerdict,
		ChannelID:    chID,
	})
}

func (e *Engine) markTriageCardResolved(it DigestItem, dec triageDecisionItem, chID, nowISO string, st *TriageStatus) {
	targetStatus := DigestStatusHandled
	if dec.Action == "noise" {
		targetStatus = DigestStatusNoise
	}
	updated, committed, err := e.store.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
		Status:             targetStatus,
		SuggestedChannel:   chID,
		Title:              dec.Title,
		Summary:            dec.Summary,
		TriageNote:         cmp.Or(dec.TriageNote, "Resolved during triage"),
		ReviewedEventCount: it.EventCount,
		ReadSource:         "triage",
		DispositionReason:  "triage_" + dec.Action,
		NowISO:             nowISO,
	})
	if err != nil {
		return
	}
	if !committed {
		st.StaleConflictsCount++
		e.recordTriageDecisionTrace(it, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", chID, "", 0)
		return
	}
	if dec.Action == "noise" {
		st.NoiseCount++
	} else {
		st.HandledCount++
	}
	e.recordTriageDecisionTrace(updated, dec, dec.Action, chID, "", 0)
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": dec.Action, "id": it.ID, "item": updated}})
}

func (e *Engine) holdTriageCard(it DigestItem, dec triageDecisionItem, chID string, now time.Time, nowISO string, st *TriageStatus) {
	holdMinutes := dec.HoldMinutes
	if holdMinutes <= 0 {
		holdMinutes = DefaultTriageHoldMinutes
	}
	maxHoldMinutes := max(e.Config().Events.Triage.MaxHoldHours, 1) * 60
	holdUntil := formatTimerUTC(now.UTC().Add(time.Duration(min(holdMinutes, maxHoldMinutes)) * time.Minute))
	updated, committed, err := e.store.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
		Status:             DigestStatusOpen,
		SuggestedChannel:   chID,
		Title:              dec.Title,
		Summary:            dec.Summary,
		TriageNote:         cmp.Or(dec.TriageNote, "Held for later review"),
		HoldUntil:          holdUntil,
		IncrementHoldCount: true,
		ReviewedEventCount: it.EventCount,
		NowISO:             nowISO,
	})
	if err != nil {
		return
	}
	if !committed {
		st.StaleConflictsCount++
		e.recordTriageDecisionTrace(it, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", chID, "", 0)
		return
	}
	st.HeldCount++
	e.recordTriageDecisionTrace(updated, dec, "hold", chID, "", 0)
}

func (e *Engine) deferTriageBudgetCard(it DigestItem, chID, nowISO string, st *TriageStatus) {
	updated, committed, err := e.store.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
		Status:             DigestStatusOpen,
		SuggestedChannel:   chID,
		TriageNote:         "Deferred — hourly escalation budget reached",
		ReviewedEventCount: it.EventCount,
		NowISO:             nowISO,
	})
	if err != nil {
		return
	}
	if !committed {
		st.StaleConflictsCount++
		e.recordTriageDecisionTrace(it, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", chID, "", 0)
		return
	}
	st.DeferredCount++
	e.recordTriageDecisionTrace(updated, triageDecisionItem{TriageNote: "Hourly escalation budget reached", ActorType: ActorTypeSystem, ActorID: "budget"}, "deferred", chID, "", 0)
}

func (e *Engine) stageDirectTriageCard(ctx context.Context, b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, chID, matchedTopicID string, st *TriageStatus) {
	if !e.allowTriageEscalation(b.tCfg.MaxEscalationsPerHour, b.now) {
		e.deferTriageBudgetCard(it, chID, b.nowISO, st)
		return
	}
	if matchedTopicID != "" {
		appended, stale := e.appendDirectTriageToTopic(ctx, it, dec, matchedTopicID, b.nowISO)
		if stale {
			st.StaleConflictsCount++
			return
		}
		if appended {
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
	}
	pk := chID + "|" + triageTrustKey(it)
	if _, exists := b.directBatches[pk]; !exists {
		b.directBatchOrder = append(b.directBatchOrder, pk)
	}
	b.directBatches[pk] = append(b.directBatches[pk], resolvedTriageCard{Item: it, Decision: dec, Channel: chID})
}

func (e *Engine) stageInvestigateTriageCard(b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, chID, matchedTopicID string, st *TriageStatus) {
	if !e.allowTriageEscalation(b.tCfg.MaxEscalationsPerHour, b.now) {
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
		postedCount, mirroredDiscord, loud := e.emitDirectTriageBriefing(ctx, group, b.mode, b.force, b.now, b.nowISO, st)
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
		if invCount := e.enqueueInvestigateTriageGroup(ctx, b.investigateBatches[pk], b.now, b.nowISO, st); invCount > 0 {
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

func (e *Engine) appendDirectTriageToTopic(_ context.Context, it DigestItem, dec triageDecisionItem, topicID, nowISO string) (appended, stale bool) {
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil || top.Status != TopicStatusOngoing {
		return false, false
	}
	ch, err := e.store.GetChannel(top.ChannelID)
	if err != nil || ch == nil {
		return false, false
	}
	updated, committed, cErr := e.store.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
		Status:             DigestStatusNotified,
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
	if cErr != nil {
		return false, false
	}
	if !committed {
		e.recordTriageDecisionTrace(it, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", ch.ID, top.ID, 0)
		return false, true
	}
	e.attachDigestBindings(top.ID, &updated)
	body := strings.TrimSpace(dec.Summary)
	if !updated.IsTrusted() && body != "" {
		body = wrapUntrustedEventData(body)
	}
	content := fmt.Sprintf("**%s**\n%s", cmp.Or(dec.Title, updated.Title), body)
	msg, aErr := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      top.ID,
		Role:         "assistant",
		Content:      strings.TrimSpace(content),
		Source:       "triage",
	})
	if aErr == nil {
		e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, TopicID: top.ID, Data: msg})
	}
	e.recordTriageDecisionTrace(updated, dec, "direct_notify", ch.ID, top.ID, 0)
	e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: ch.ID, TopicID: top.ID, Data: map[string]any{"action": "notified", "id": updated.ID, "item": updated}})
	return true, false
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

func (e *Engine) emitDirectTriageBriefing(ctx context.Context, group []resolvedTriageCard, mode string, force bool, now time.Time, nowISO string, st *TriageStatus) (int, bool, bool) {
	if len(group) == 0 {
		return 0, false, false
	}
	chID := normalizeDigestChannel(group[0].Channel)
	var committedGroup []resolvedTriageCard
	for _, g := range group {
		updated, committed, cErr := e.store.CommitDigestTriageDecision(g.Item.ID, g.Item.Revision, TriageDigestUpdate{
			Status:             DigestStatusNotified,
			SuggestedChannel:   chID,
			EscalatedChannel:   chID,
			Title:              g.Decision.Title,
			Summary:            g.Decision.Summary,
			TriageNote:         cmp.Or(g.Decision.TriageNote, "Surfaced in Triage Briefing"),
			ReviewedEventCount: g.Item.EventCount,
			ReadSource:         "triage",
			DispositionReason:  "triage_direct_notify",
			NowISO:             nowISO,
		})
		if cErr != nil {
			continue
		}
		if !committed {
			st.StaleConflictsCount++
			e.recordTriageDecisionTrace(g.Item, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", chID, "", 0)
			continue
		}
		g.Item = updated
		committedGroup = append(committedGroup, g)
	}
	if len(committedGroup) == 0 {
		return 0, false, false
	}
	trusted := committedGroup[0].Item.IsTrusted()
	hasUrgent := triageGroupHasUrgentCard(committedGroup)

	header, body, widgetItems := buildTriageBriefingItemsAndContent(committedGroup, chID, mode, trusted)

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
	for _, g := range committedGroup {
		if posted.ID > 0 {
			_, _ = e.store.UpdateDigestItemTriage(g.Item.ID, TriageDigestUpdate{
				Status:            DigestStatusNotified,
				SuggestedChannel:  chID,
				EscalatedChannel:  chID,
				BriefingMessageID: posted.ID,
				NowISO:            nowISO,
			})
		}
		e.recordTriageDecisionTrace(g.Item, g.Decision, "direct_notify", chID, "", 0)
		e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: chID, Data: map[string]any{"action": "notified", "id": g.Item.ID, "item": g.Item}})
	}
	e.publishEvent(StreamEvent{Type: "attention_updated", ChannelID: chID, Data: map[string]any{"kind": "triage_briefing", "count": len(committedGroup)}})
	var mirrored, loud bool
	if mergedExisting {
		mirrored, loud = e.syncMergedTriageBriefingToDiscord(ctx, posted, mode, hasUrgent, now)
	} else {
		mirrored, loud = e.mirrorTriageBriefingToDiscord(ctx, posted, mode, hasUrgent, now)
	}
	return len(committedGroup), mirrored, loud
}

func (e *Engine) enqueueInvestigateTriageGroup(_ context.Context, group []resolvedTriageCard, now time.Time, nowISO string, st *TriageStatus) int {
	if len(group) == 0 {
		return 0
	}
	ch, topicID, firstTitle, ok := e.ensureInvestigateTarget(group[0])
	if !ok {
		return 0
	}
	var committedGroup []resolvedTriageCard
	for _, g := range group {
		updated, committed, cErr := e.store.CommitDigestTriageDecision(g.Item.ID, g.Item.Revision, TriageDigestUpdate{
			Status:             DigestStatusInvestigating,
			SuggestedChannel:   ch.ID,
			EscalatedChannel:   ch.ID,
			EscalatedTopicID:   topicID,
			Title:              g.Decision.Title,
			Summary:            g.Decision.Summary,
			TriageNote:         cmp.Or(g.Decision.TriageNote, "Escalated for investigation"),
			ReviewedEventCount: g.Item.EventCount,
			ReadSource:         "triage",
			DispositionReason:  "triage_investigate",
			NowISO:             nowISO,
		})
		if cErr != nil {
			continue
		}
		if !committed {
			st.StaleConflictsCount++
			e.recordTriageDecisionTrace(g.Item, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", ch.ID, topicID, 0)
			continue
		}
		g.Item = updated
		committedGroup = append(committedGroup, g)
	}
	if len(committedGroup) == 0 {
		return 0
	}
	trusted, decision, details, allBindings := e.collectInvestigateGroupPrompt(topicID, committedGroup)
	prompt := fmt.Sprintf(
		"Triage Investigation (%d item%s):\n%s\n\nComplete brief read-only checks (1-2 targeted calls max; use conversation read tools for messaging events) to verify current status and root cause. "+
			"If already resolved or answered, call `topic_resolve(status=\"done\", reason=\"...\")` and give a 1-line summary. Otherwise summarize findings in #%s (1-line headline <=80 chars + <=3 short bullets) and offer 1-tap next actions via `render_card` (`choices`) or `render_a2ui`.",
		len(committedGroup), pluralS(len(committedGroup)), details, ch.ID,
	)

	var triggerEventIDs []int64
	seenEvIDs := make(map[int64]bool)
	for _, g := range committedGroup {
		if rawEvs, rErr := e.store.ListDigestRawEvents(g.Item.ID); rErr == nil && len(rawEvs) > 0 {
			for _, re := range rawEvs {
				if re.RawEventID > 0 && !seenEvIDs[re.RawEventID] {
					seenEvIDs[re.RawEventID] = true
					triggerEventIDs = append(triggerEventIDs, re.RawEventID)
				}
			}
		} else {
			for _, id := range g.Item.EventIDs {
				if id > 0 && !seenEvIDs[id] {
					seenEvIDs[id] = true
					triggerEventIDs = append(triggerEventIDs, id)
				}
			}
		}
	}

	dedupe := fmt.Sprintf("triage:%s:%d", committedGroup[0].Item.ID, now.UTC().UnixNano())
	payload := map[string]any{
		"event_count":        len(committedGroup),
		"decision":           decision,
		"triage_investigate": true,
		"trigger_source":     "digest_triage",
		"trigger_actor":      cmp.Or(committedGroup[0].Decision.ActorType, ActorTypeJev),
		"trigger_digest_id":  committedGroup[0].Item.ID,
		"prompt":             prompt,
		"topic_title":        truncateText(firstTitle, 64),
		"topic_summary":      truncateText(cmp.Or(committedGroup[0].Decision.Summary, committedGroup[0].Item.Summary), 160),
	}
	if len(triggerEventIDs) > 0 {
		payload["trigger_event_ids"] = triggerEventIDs
	}
	var untrustedRefs []UntrustedEventRef
	if !trusted {
		for _, g := range committedGroup {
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
	e.recordInvestigatedGroupItems(ch.ID, topicID, inboxEv.ID, committedGroup)
	return len(committedGroup)
}
