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

type triageChannelNotifySummary struct {
	Titles          []string
	DigestIDs       []string
	Decision        NotificationDecision
	ActorType       string
	ActorID         string
	DiscordMirrored bool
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
	directTopicBatches       map[string][]resolvedTriageCard
	directTopicOrder         []string
	investigateBatches       map[string][]resolvedTriageCard
	investigateOrder         []string
	channelNotifyByChannel   map[string]*triageChannelNotifySummary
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
		directTopicBatches:       make(map[string][]resolvedTriageCard),
		investigateBatches:       make(map[string][]resolvedTriageCard),
		channelNotifyByChannel:   make(map[string]*triageChannelNotifySummary),
		notifiedSummaryByChannel: make(map[string][]string),
		discordMirroredByChannel: make(map[string]bool),
		loudByChannel:            make(map[string]bool),
	}
	for _, it := range due {
		e.applyTriageDecisionCard(ctx, &b, it, decisions[it.ID], st)
	}
	e.flushTriageDirectBatches(ctx, &b, st)
	e.flushTriageInvestigateBatches(ctx, &b, st)
	e.emitRolledUpTriageNotifications(ctx, cfg, b.channelNotifyByChannel, b.now)
}

func defaultActionForDigestSeverity(it DigestItem) string {
	switch strings.ToLower(strings.TrimSpace(it.Severity)) {
	case "error", "critical":
		return "investigate"
	case "warn":
		return "direct_notify"
	default:
		return "review"
	}
}

func normalizeDeferOnTimeout(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "briefing":
		return "briefing"
	case "handled":
		return "handled"
	default:
		return "re_evaluate"
	}
}

func (e *Engine) applyTriageDecisionCard(ctx context.Context, b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, st *TriageStatus) {
	st.ReviewedCount++
	if dec.ID == "" {
		dec = fallbackTriageDecisions([]DigestItem{it})[it.ID]
	}
	if dec.Action == "review" || (importantNotice(it) && (dec.Action == "handled" || dec.Action == "noise")) {
		e.surfaceReviewCard(it, dec, b.now, st)
		return
	}
	earlyCh := normalizeDigestChannel(cmp.Or(dec.Channel, it.SuggestedChannel))
	if resolveID := strings.TrimSpace(dec.ResolveBriefingID); resolveID != "" {
		e.applySemanticBriefingResolution(ctx, resolveID, cmp.Or(dec.ResolutionReason, dec.TriageNote), it, earlyCh, b.nowISO)
	}
	if mergeTarget := strings.TrimSpace(dec.MergeIntoDigestID); mergeTarget != "" && mergeTarget != it.ID {
		if e.applyMergedBriefingDecision(ctx, mergeTarget, it, dec, earlyCh, b.now, b.nowISO, st) {
			return
		}
	}
	matchedTopicID, matchedTopicCh := e.validateMatchedTriageTopic(dec.MatchedTopicID, b.candMap, it, dec.GroupKey, b.now)
	chID := normalizeDigestChannel(cmp.Or(matchedTopicCh, dec.Channel, it.SuggestedChannel))
	dec.Title = cmp.Or(strings.TrimSpace(dec.Title), it.Title)
	dec.Summary = cmp.Or(strings.TrimSpace(dec.Summary), it.Summary)

	switch dec.Action {
	case "handled", "noise":
		e.markTriageCardResolved(it, dec, chID, b.nowISO, st)
	case "defer":
		if b.mode == "briefing" || it.HoldCount >= maxTriageDefers {
			if b.mode == "briefing" && it.DeferOnTimeout == "briefing" {
				dec.Action = "direct_notify"
				dec.Urgency = cmp.Or(dec.Urgency, "fyi")
				e.stageDirectTriageCard(b, it, dec, chID, matchedTopicID)
				return
			}
			dec.Action = defaultActionForDigestSeverity(it)
			e.applyFallbackTriageAction(b, it, dec, chID, matchedTopicID, st)
			return
		}
		e.deferTriageCard(it, dec, chID, b.now, b.nowISO, st)
	case "direct_notify":
		e.stageDirectTriageCard(b, it, dec, chID, matchedTopicID)
	case "research_brief":
		e.stageOrDispatchResearchBriefCard(ctx, b, it, dec, chID, st)
	case "investigate":
		e.stageInvestigateTriageCard(b, it, dec, chID, matchedTopicID)
	default:
		dec.Action = defaultActionForDigestSeverity(it)
		e.applyFallbackTriageAction(b, it, dec, chID, matchedTopicID, st)
	}
}

func (e *Engine) applyFallbackTriageAction(b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, chID, matchedTopicID string, st *TriageStatus) {
	switch dec.Action {
	case "investigate":
		e.stageInvestigateTriageCard(b, it, dec, chID, matchedTopicID)
	case "direct_notify":
		e.stageDirectTriageCard(b, it, dec, chID, matchedTopicID)
	default:
		dec.TriageNote = "Triage could not resolve this update. Review it in Briefing."
		e.surfaceReviewCard(it, dec, b.now, st)
	}
}

func (e *Engine) deferTriageCard(it DigestItem, dec triageDecisionItem, chID string, now time.Time, nowISO string, st *TriageStatus) {
	deferMins := dec.DeferMinutes
	if deferMins <= 0 {
		deferMins = 30
	}
	deferMins = min(max(deferMins, 5), 240)
	onTimeout := normalizeDeferOnTimeout(dec.OnTimeout)
	holdUntil := formatTimerUTC(now.UTC().Add(time.Duration(deferMins) * time.Minute))
	if onTimeout == "briefing" {
		holdUntil = formatTimerUTC(now.UTC().Add(24 * time.Hour))
	}
	waitFor := strings.TrimSpace(dec.WaitFor)
	note := cmp.Or(strings.TrimSpace(dec.TriageNote), waitFor, fmt.Sprintf("Deferred %dm pending more context", deferMins))
	updated, committed, err := e.store.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
		Status:             DigestStatusOpen,
		SuggestedChannel:   chID,
		Title:              dec.Title,
		Summary:            dec.Summary,
		TriageNote:         note,
		HoldUntil:          &holdUntil,
		DeferWaitFor:       &waitFor,
		DeferOnTimeout:     &onTimeout,
		IncrementHoldCount: true,
		ReviewedEventCount: it.EventCount,
		DispositionReason:  "triage_defer",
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
	dec.TriageNote = note
	e.recordTriageDecisionTrace(updated, dec, "defer", chID, "", 0)
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "deferred", "id": it.ID, "item": updated}})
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
	actorType := cmp.Or(dec.ActorType, ActorTypeLLM)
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
	_, _ = e.store.SupersedeBriefingBySubject(updated.Category, updated.Subject, updated.ID, nowISO)
	if dec.Action == "noise" {
		st.NoiseCount++
	} else {
		st.HandledCount++
	}
	e.recordTriageDecisionTrace(updated, dec, dec.Action, chID, "", 0)
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": dec.Action, "id": it.ID, "item": updated}})
}

func (e *Engine) stageDirectTriageCard(b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, chID, matchedTopicID string) {
	if matchedTopicID != "" {
		pk := chID + "|" + triageTrustKey(it) + "|" + matchedTopicID
		if _, exists := b.directTopicBatches[pk]; !exists {
			b.directTopicOrder = append(b.directTopicOrder, pk)
		}
		b.directTopicBatches[pk] = append(b.directTopicBatches[pk], resolvedTriageCard{
			Item:     it,
			Decision: dec,
			Channel:  chID,
			TopicID:  matchedTopicID,
		})
		return
	}
	pk := chID + "|" + triageTrustKey(it)
	if _, exists := b.directBatches[pk]; !exists {
		b.directBatchOrder = append(b.directBatchOrder, pk)
	}
	b.directBatches[pk] = append(b.directBatches[pk], resolvedTriageCard{Item: it, Decision: dec, Channel: chID})
}

func (e *Engine) stageInvestigateTriageCard(b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, chID, matchedTopicID string) {
	gk := resolveTriageGroupKey(it, dec, matchedTopicID)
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

func (e *Engine) recordChannelNotifySummary(b *triageExecutionBatches, chID string, group []resolvedTriageCard, dec NotificationDecision, actorType, actorID string, mirrored bool) {
	sum, ok := b.channelNotifyByChannel[chID]
	if !ok {
		sum = &triageChannelNotifySummary{Decision: dec, ActorType: actorType, ActorID: actorID}
		b.channelNotifyByChannel[chID] = sum
	}
	if mirrored {
		sum.DiscordMirrored = true
	}
	if len(dec.Reason) > 0 && sum.Decision.Action == NotifyActionSilent && dec.Action != NotifyActionSilent {
		sum.Decision = dec
		sum.ActorType = actorType
		sum.ActorID = actorID
	}
	for _, g := range group {
		sum.Titles = append(sum.Titles, g.Decision.Title)
		sum.DigestIDs = append(sum.DigestIDs, g.Item.ID)
	}
}

func (e *Engine) flushTriageDirectBatches(ctx context.Context, b *triageExecutionBatches, st *TriageStatus) {
	for _, pk := range b.directTopicOrder {
		group := b.directTopicBatches[pk]
		appendedCount, alertDec, actorType, actorID, titles := e.flushDirectTriageTopicBatch(ctx, group, b.mode, b.now, b.nowISO, st)
		if appendedCount <= 0 {
			continue
		}
		st.DirectNotifiedCount += appendedCount
		chID := group[0].Channel
		loud := alertDec.Action != NotifyActionDrop && !alertDec.Silent
		if loud {
			b.loudByChannel[chID] = true
		}
		b.notifiedSummaryByChannel[chID] = append(b.notifiedSummaryByChannel[chID], titles...)
		e.recordChannelNotifySummary(b, chID, group[:min(appendedCount, len(group))], alertDec, actorType, actorID, false)
	}
	for _, pk := range b.directBatchOrder {
		group := b.directBatches[pk]
		postedCount, mirroredDiscord, alertDec, actorType, actorID := e.emitDirectTriageBriefing(ctx, group, b.mode, b.now, b.nowISO, st)
		if postedCount <= 0 {
			continue
		}
		st.DirectNotifiedCount += postedCount
		chID := group[0].Channel
		if mirroredDiscord {
			b.discordMirroredByChannel[chID] = true
		}
		loud := alertDec.Action != NotifyActionDrop && !alertDec.Silent
		if loud {
			b.loudByChannel[chID] = true
		}
		for _, g := range group {
			b.notifiedSummaryByChannel[chID] = append(b.notifiedSummaryByChannel[chID], g.Decision.Title)
		}
		e.recordChannelNotifySummary(b, chID, group[:min(postedCount, len(group))], alertDec, actorType, actorID, mirroredDiscord)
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

func triageGroupHasUrgentCard(group []resolvedTriageCard) bool {
	for _, g := range group {
		sev := strings.ToLower(strings.TrimSpace(g.Item.Severity))
		if sev == "error" || sev == "critical" {
			return true
		}
	}
	return false
}

func buildTriageBriefingItemsAndContent(group []resolvedTriageCard, chID, mode string, trusted bool) (header, body string, widgetItems []map[string]any) {
	widgetItems = make([]map[string]any, 0, len(group))
	for _, g := range group {
		title := cmp.Or(strings.TrimSpace(g.Decision.Title), g.Item.Title)
		summary := cmp.Or(strings.TrimSpace(g.Decision.Summary), g.Item.Summary)
		groupKey, groupLabel, urgency := deriveBriefingGroupMeta(g.Item, g.Decision)
		itemTarget, sourceTarget := deriveDigestIgnorePreviewTargets(g.Item)
		entry := map[string]any{
			"digest_id":            g.Item.ID,
			"category":             g.Item.Category,
			"severity":             g.Item.Severity,
			"subject":              g.Item.Subject,
			"title":                title,
			"summary":              summary,
			"status":               "open",
			"channel_id":           chID,
			"topic_id":             "",
			"group_key":            groupKey,
			"group_label":          groupLabel,
			"urgency":              urgency,
			"priority_score":       g.Item.PriorityScore,
			"priority_reason":      g.Item.PriorityReason,
			"live_status":          g.Item.LiveStatus,
			"ignore_source_target": sourceTarget,
			"ignore_stream_target": g.Item.IgnoreStreamTarget,
		}
		if itemTarget != "" {
			entry["ignore_item_target"] = itemTarget
		}
		if extLinks := fallbackDigestLinks(g.Item); len(extLinks) > 0 {
			entry["external_links"] = extLinks
		}
		widgetItems = append(widgetItems, entry)
	}
	header, body = formatTriageBriefingText(widgetItems, mode, trusted)
	return header, body, widgetItems
}

func formatTriageBriefingText(items []map[string]any, mode string, trusted bool) (header, body string) {
	var actionLines []string
	groupOrder := make([]string, 0, len(items))
	groupLabels := make(map[string]string)
	groupLines := make(map[string][]string)
	for _, entry := range items {
		cat := cmp.Or(strings.TrimSpace(strVal(entry["category"])), "other")
		title := cmp.Or(strings.TrimSpace(strVal(entry["title"])), "Event Update")
		summary := strings.TrimSpace(strVal(entry["summary"]))
		line := fmt.Sprintf("- **[%s]** %s — %s", cat, title, truncateText(summary, 180))
		urgency := strings.ToLower(strings.TrimSpace(strVal(entry["urgency"])))
		sev := strings.ToLower(strings.TrimSpace(strVal(entry["severity"])))
		if len(items) <= 2 || urgency == "action" || sev == "warn" || sev == "error" || sev == "critical" {
			actionLines = append(actionLines, line)
			continue
		}
		gk := cmp.Or(strings.TrimSpace(strVal(entry["group_key"])), cat)
		gl := cmp.Or(strings.TrimSpace(strVal(entry["group_label"])), cat)
		if _, ok := groupLines[gk]; !ok {
			groupOrder = append(groupOrder, gk)
			groupLabels[gk] = gl
		}
		groupLines[gk] = append(groupLines[gk], line)
	}
	var sections []string
	if len(actionLines) > 0 {
		if len(groupOrder) > 0 {
			sections = append(sections, "**Action Needed**\n"+strings.Join(actionLines, "\n"))
		} else {
			sections = append(sections, strings.Join(actionLines, "\n"))
		}
	}
	for _, gk := range groupOrder {
		sections = append(sections, fmt.Sprintf("**%s (%d)**\n%s", groupLabels[gk], len(groupLines[gk]), strings.Join(groupLines[gk], "\n")))
	}
	body = strings.Join(sections, "\n\n")
	if !trusted {
		body = wrapUntrustedEventData(body)
	}
	header = "Triage Briefing"
	if mode == "briefing" {
		header = "Scheduled Triage Briefing"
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

func (e *Engine) commitDirectTriageGroup(group []resolvedTriageCard, chID string, now time.Time, nowISO string, st *TriageStatus) []resolvedTriageCard {
	var committedGroup []resolvedTriageCard
	for _, g := range group {
		groupKey, groupLabel, urgency := deriveBriefingGroupMeta(g.Item, g.Decision)
		briefLine := cmp.Or(strings.TrimSpace(g.Decision.BriefLine), strings.TrimSpace(g.Decision.Title), g.Item.Title)
		suggestedAction := strings.TrimSpace(g.Decision.SuggestedAction)
		briefState := "active"
		if suggestedAction != "" {
			briefState = "proactive_ready"
		}
		nextCheckAt := customNextCheckAtOrDefault(now, 0, briefState, g.Decision.NextCheckMinutes)
		isAction := urgency == "action" || isDigestItemBriefingAction(DigestItem{Severity: g.Item.Severity, BriefingUrgency: urgency})
		var expiresAt, expiryCond string
		if !isAction {
			expiresAt = resolveNewBriefingFYIExpiry(normalizeBriefingCategory(g.Item), now, "", g.Decision.TTLHours)
			expiryCond = truncateText(strings.TrimSpace(g.Decision.ExpiryCondition), 120)
		}
		liveStatus := strings.TrimSpace(g.Decision.LiveStatus)
		if liveStatus == "" && isAction {
			liveStatus = "Needs decision"
		}
		score := g.Decision.PriorityScore
		if score <= 0 {
			score = fallbackPriorityScoreForItem(g.Item, urgency)
		}
		updated, committed, cErr := e.store.CommitDigestTriageDecision(g.Item.ID, g.Item.Revision, TriageDigestUpdate{
			Status:                  DigestStatusNotified,
			SuggestedChannel:        chID,
			EscalatedChannel:        chID,
			Title:                   g.Decision.Title,
			Summary:                 g.Decision.Summary,
			TriageNote:              cmp.Or(g.Decision.TriageNote, "Surfaced in Triage Briefing"),
			BriefingGroupKey:        groupKey,
			BriefingGroupLabel:      groupLabel,
			BriefingUrgency:         urgency,
			BriefingExpiresAt:       expiresAt,
			BriefingExpiryCondition: expiryCond,
			ClearBriefingExpiry:     isAction,
			BriefingLine:            briefLine,
			BriefingSuggestedAction: suggestedAction,
			BriefingNextCheckAt:     nextCheckAt,
			BriefingState:           briefState,
			PriorityScore:           &score,
			PriorityReason:          g.Decision.PriorityReason,
			LiveStatus:              liveStatus,
			WatchCondition:          g.Decision.WatchCondition,
			WatchMaxChecks:          g.Decision.WatchMaxChecks,
			ReviewedEventCount:      g.Item.EventCount,
			ReadSource:              "triage",
			DispositionReason:       "triage_direct_notify",
			NowISO:                  nowISO,
		})
		if cErr != nil {
			continue
		}
		if !committed {
			st.StaleConflictsCount++
			e.recordTriageDecisionTrace(g.Item, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", chID, "", 0)
			continue
		}
		_, _ = e.store.SupersedeBriefingBySubject(updated.Category, updated.Subject, updated.ID, nowISO)
		g.Item = updated
		committedGroup = append(committedGroup, g)
	}
	return committedGroup
}

func (e *Engine) emitDirectTriageBriefing(ctx context.Context, group []resolvedTriageCard, mode string, now time.Time, nowISO string, st *TriageStatus) (int, bool, NotificationDecision, string, string) {
	if len(group) == 0 {
		return 0, false, NotificationDecision{}, "", ""
	}
	chID := normalizeDigestChannel(group[0].Channel)
	committedGroup := e.commitDirectTriageGroup(group, chID, now, nowISO, st)
	if len(committedGroup) == 0 {
		return 0, false, NotificationDecision{}, "", ""
	}
	e.PruneLiveBriefingBoard(now)
	trusted := committedGroup[0].Item.IsTrusted()
	hasUrgent := triageGroupHasUrgentCard(committedGroup)

	header, body, widgetItems := buildTriageBriefingItemsAndContent(committedGroup, chID, mode, trusted)

	var posted Message
	if hasUrgent {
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
			return 0, false, NotificationDecision{}, "", ""
		}
	}
	digestIDs := make([]string, 0, len(committedGroup))
	for _, g := range committedGroup {
		digestIDs = append(digestIDs, g.Item.ID)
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

	cfg := e.Config()
	alertDec, actorType, actorID := e.resolveTriageBriefingDeliveryWithGate(ctx, cfg, chID, mode, header, body, hasUrgent, now, committedGroup)
	e.recordNotifyDecisionTrace(nil, digestIDs, "", chID, string(alertDec.Action), actorType, actorID, alertDec.Reason)

	var mirrored bool
	if posted.ID > 0 {
		mirrored, _ = e.mirrorTriageBriefingToDiscordWithDecision(ctx, cfg, posted, alertDec)
	} else {
		mirrored, _ = e.deliverTriageBriefingToDiscordDirect(ctx, cfg, chID, header, body, widgetItems, alertDec)
	}
	return len(committedGroup), mirrored, alertDec, actorType, actorID
}

func (e *Engine) collectGroupTriggerEventIDs(group []resolvedTriageCard) []int64 {
	var triggerEventIDs []int64
	seenEvIDs := make(map[int64]bool)
	for _, g := range group {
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
	return triggerEventIDs
}

func resolveInvestigateDecisionAndPrompt(group []resolvedTriageCard, baseDecision, details, chID string) (string, string) {
	allSilent := baseDecision != "escalate"
	for _, g := range group {
		if !g.Decision.Silent {
			allSilent = false
			break
		}
	}
	if allSilent {
		prompt := fmt.Sprintf(
			"Silent Triage Pre-Check (%d item%s):\n%s\n\nComplete 1-2 read-only checks silently. "+
				"If nothing requires user awareness or action, call `topic_resolve(status=\"done\", reason=\"...\")` and reply exact `NO_REPLY`. Otherwise summarize findings in #%s (1-line headline <=80 chars + <=3 short bullets) and offer 1-tap next actions via `render_card` (`choices`) or `render_a2ui`.",
			len(group), pluralS(len(group)), details, chID,
		)
		return "quiet_prep", prompt
	}
	prompt := fmt.Sprintf(
		"Triage Investigation (%d item%s):\n%s\n\nComplete brief read-only checks (1-2 targeted calls max; use conversation read tools for messaging events) to verify current status and root cause. "+
			"If already resolved or answered, call `topic_resolve(status=\"done\", reason=\"...\")` and give a 1-line summary. Otherwise summarize findings in #%s (1-line headline <=80 chars + <=3 short bullets) and offer 1-tap next actions via `render_card` (`choices`) or `render_a2ui`.",
		len(group), pluralS(len(group)), details, chID,
	)
	return baseDecision, prompt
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
		invScore := g.Decision.PriorityScore
		if invScore <= 0 {
			invScore = fallbackPriorityScoreForItem(g.Item, "action")
		}
		updated, committed, cErr := e.store.CommitDigestTriageDecision(g.Item.ID, g.Item.Revision, TriageDigestUpdate{
			Status:             DigestStatusInvestigating,
			SuggestedChannel:   ch.ID,
			EscalatedChannel:   ch.ID,
			EscalatedTopicID:   topicID,
			Title:              g.Decision.Title,
			Summary:            g.Decision.Summary,
			TriageNote:         cmp.Or(g.Decision.TriageNote, "Escalated for investigation"),
			PriorityScore:      &invScore,
			PriorityReason:     g.Decision.PriorityReason,
			LiveStatus:         cmp.Or(strings.TrimSpace(g.Decision.LiveStatus), "Investigating"),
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
		_, _ = e.store.SupersedeBriefingBySubject(updated.Category, updated.Subject, updated.ID, nowISO)
		_ = e.store.LinkBriefingTopic(updated.ID, topicID)
		g.Item = updated
		committedGroup = append(committedGroup, g)
	}
	if len(committedGroup) == 0 {
		return 0
	}
	trusted, baseDecision, details, allBindings := e.collectInvestigateGroupPrompt(topicID, committedGroup)
	decision, prompt := resolveInvestigateDecisionAndPrompt(committedGroup, baseDecision, details, ch.ID)
	triggerEventIDs := e.collectGroupTriggerEventIDs(committedGroup)

	dedupe := fmt.Sprintf("triage:%s:%d", committedGroup[0].Item.ID, now.UTC().UnixNano())
	payload := map[string]any{
		"event_count":        len(committedGroup),
		"decision":           decision,
		"triage_investigate": true,
		"trigger_source":     "digest_triage",
		"trigger_actor":      cmp.Or(committedGroup[0].Decision.ActorType, ActorTypeLLM),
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
