package assistant

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"
)

const (
	defaultWatchMaxChecks   = 6
	maxWatchMaxChecks       = 12
	briefingRecheckMinTick  = 15 * time.Second
	briefingClearedMaxItems = 12
)

// LiveBriefingClearedItem summarizes a recently auto-resolved or expired briefing card.
type LiveBriefingClearedItem struct {
	DigestID         string `json:"digest_id"`
	Category         string `json:"category"`
	ChannelID        string `json:"channel_id"`
	Title            string `json:"title"`
	BriefLine        string `json:"brief_line,omitempty"`
	ResolutionReason string `json:"resolution_reason,omitempty"`
	ResolvedAt       string `json:"resolved_at"`
}

func (d DigestItem) effectiveWatchMaxChecks() int {
	if d.WatchMaxChecks > 0 {
		return min(d.WatchMaxChecks, maxWatchMaxChecks)
	}
	return defaultWatchMaxChecks
}

func clampWatchMaxChecks(raw int) int {
	if raw <= 0 {
		return defaultWatchMaxChecks
	}
	return min(raw, maxWatchMaxChecks)
}

func bumpCoalescedWatchBudget(it *DigestItem) {
	if it == nil || it.Status != DigestStatusNotified {
		return
	}
	curMax := it.effectiveWatchMaxChecks()
	it.WatchMaxChecks = curMax
	if it.BriefingCheckCount >= curMax && curMax < maxWatchMaxChecks {
		it.WatchMaxChecks = curMax + 1
	}
}

func applyDigestBriefingPriorityMeta(cur *DigestItem, upd TriageDigestUpdate) {
	if upd.PriorityScore != nil {
		cur.PriorityScore = min(max(*upd.PriorityScore, 0), 100)
	}
	if pr := strings.TrimSpace(upd.PriorityReason); pr != "" {
		cur.PriorityReason = truncateText(pr, 80)
	}
	if ls := strings.TrimSpace(upd.LiveStatus); ls != "" {
		cur.LiveStatus = truncateText(ls, 60)
	}
	if wc := strings.TrimSpace(upd.WatchCondition); wc != "" {
		cur.WatchCondition = truncateText(wc, 120)
	}
	if upd.WatchMaxChecks > 0 {
		cur.WatchMaxChecks = clampWatchMaxChecks(upd.WatchMaxChecks)
	} else if cur.WatchMaxChecks <= 0 {
		cur.WatchMaxChecks = defaultWatchMaxChecks
	}
}

func customNextCheckAtOrDefault(now time.Time, checkCount int, briefingState string, nextCheckMins int) string {
	if nextCheckMins > 0 {
		clamped := min(max(nextCheckMins, 15), 24*60)
		return formatTimerUTC(now.UTC().Add(time.Duration(clamped) * time.Minute))
	}
	return computeBriefingNextCheckAt(now, checkCount, briefingState)
}

// UpdateDigestPriority updates priority_score (and priority_reason when non-empty) without altering digest revision.
func (s *Store) UpdateDigestPriority(id string, score int, reason string) error {
	if s == nil || s.db == nil {
		return nil
	}
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return nil
	}
	clamped := min(max(score, 0), 100)
	cleanReason := truncateText(strings.TrimSpace(reason), 80)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	if cleanReason != "" {
		_, err := s.db.Exec(
			`UPDATE assistant_digest_items SET priority_score = ?, priority_reason = ? WHERE id = ?`,
			clamped, cleanReason, cleanID,
		)
		return err
	}
	_, err := s.db.Exec(`UPDATE assistant_digest_items SET priority_score = ? WHERE id = ?`, clamped, cleanID)
	return err
}

// ListRecentlyAutoClearedBriefings returns recently auto-cleared briefing cards ordered newest resolved first.
func (s *Store) ListRecentlyAutoClearedBriefings(sinceISO string, limit int) ([]LiveBriefingClearedItem, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 || limit > briefingClearedMaxItems {
		limit = 8
	}
	cleanSince := cmp.Or(strings.TrimSpace(sinceISO), formatTimerUTC(time.Now().UTC().Add(-24*time.Hour)))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT id, category, escalated_channel, suggested_channel, title, briefing_line, triage_note, disposition_reason, read_at, updated_at
		 FROM assistant_digest_items
		 WHERE status = 'handled'
		   AND updated_at >= ?
		   AND read_source IN ('briefing_auto_resolved', 'triage_auto_clear', 'briefing_expired', 'briefing_overflow')
		 ORDER BY updated_at DESC, id DESC
		 LIMIT ?`,
		cleanSince, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []LiveBriefingClearedItem
	for rows.Next() {
		var id, cat, escCh, sugCh, title, briefLine, note, dispReason, readAt, updatedAt string
		if sErr := rows.Scan(&id, &cat, &escCh, &sugCh, &title, &briefLine, &note, &dispReason, &readAt, &updatedAt); sErr != nil {
			return nil, sErr
		}
		reason := cmp.Or(strings.TrimSpace(note), strings.TrimSpace(dispReason))
		out = append(out, LiveBriefingClearedItem{
			DigestID:         id,
			Category:         cmp.Or(cat, "other"),
			ChannelID:        normalizeDigestChannel(cmp.Or(escCh, sugCh)),
			Title:            cmp.Or(title, id),
			BriefLine:        strings.TrimSpace(briefLine),
			ResolutionReason: reason,
			ResolvedAt:       cmp.Or(readAt, updatedAt),
		})
	}
	if out == nil {
		out = []LiveBriefingClearedItem{}
	}
	return out, rows.Err()
}

func (e *Engine) applyMergedBriefingDecision(
	ctx context.Context,
	mergeTarget string,
	it DigestItem,
	dec triageDecisionItem,
	chID string,
	now time.Time,
	nowISO string,
	st *TriageStatus,
) bool {
	if e == nil || e.store == nil || mergeTarget == "" || mergeTarget == it.ID {
		return false
	}
	merged, mErr := e.store.MergeDigestItems(it.ID, mergeTarget, nowISO)
	if mErr != nil {
		return false
	}
	st.HandledCount++
	nextCheck := merged.BriefingNextCheckAt
	if dec.NextCheckMinutes > 0 {
		nextCheck = customNextCheckAtOrDefault(now, merged.BriefingCheckCount, merged.BriefingState, dec.NextCheckMinutes)
	} else if dec.Action == "research_brief" {
		nextCheck = nowISO
	}
	liveStatus := strings.TrimSpace(dec.LiveStatus)
	briefState := ""
	if dec.Action == "research_brief" {
		briefState = "researching"
		liveStatus = cmp.Or(liveStatus, "Researching…")
	} else if strings.TrimSpace(dec.SuggestedAction) != "" {
		briefState = "proactive_ready"
	}
	scorePtr := (*int)(nil)
	if dec.PriorityScore > 0 || merged.PriorityScore > 0 {
		combined := max(merged.PriorityScore, dec.PriorityScore)
		scorePtr = &combined
	}
	urg := cmp.Or(strings.ToLower(strings.TrimSpace(dec.Urgency)), strings.ToLower(strings.TrimSpace(merged.BriefingUrgency)))
	isAction := urg == "action" || isDigestItemBriefingAction(DigestItem{Severity: merged.Severity, BriefingUrgency: urg})
	updated, committed, uErr := e.store.CommitDigestTriageDecision(merged.ID, merged.Revision, TriageDigestUpdate{
		Title:                   dec.Title,
		Summary:                 dec.Summary,
		TriageNote:              cmp.Or(dec.TriageNote, merged.TriageNote),
		BriefingLine:            dec.BriefLine,
		BriefingSuggestedAction: dec.SuggestedAction,
		BriefingGroupKey:        normalizeLLMGroupKey(dec.GroupKey),
		BriefingUrgency:         urg,
		ClearBriefingExpiry:     isAction,
		BriefingNextCheckAt:     nextCheck,
		BriefingState:           briefState,
		PriorityScore:           scorePtr,
		PriorityReason:          dec.PriorityReason,
		LiveStatus:              liveStatus,
		WatchCondition:          dec.WatchCondition,
		WatchMaxChecks:          dec.WatchMaxChecks,
		ReviewedEventCount:      merged.EventCount,
		DispositionReason:       cmp.Or(merged.DispositionReason, "triage_merged_update"),
		NowISO:                  nowISO,
	})
	if uErr == nil && committed {
		merged = updated
	}
	if dec.Action == "research_brief" && merged.Status == DigestStatusNotified {
		_, _ = e.EnqueueBriefingWorkerJob(ctx, []DigestItem{merged}, briefingSynthesizeSource, cmp.Or(dec.WatchCondition, dec.TriageNote, "live briefing update research"))
	}
	dec.TriageNote = cmp.Or(dec.TriageNote, "Merged into "+mergeTarget)
	e.recordTriageDecisionTrace(it, dec, "merged", chID, merged.EscalatedTopicID, 0)
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "merged", "id": merged.ID, "item": merged}})
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "id": it.ID}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "action": "merged_updated", "id": merged.ID}})
	return true
}

func (e *Engine) applySemanticBriefingResolution(ctx context.Context, targetID, reason string, srcItem DigestItem, chID, nowISO string) {
	if e == nil || e.store == nil {
		return
	}
	cleanTarget := strings.TrimSpace(targetID)
	if cleanTarget == "" || cleanTarget == srcItem.ID {
		return
	}
	target, err := e.store.GetDigestItem(cleanTarget)
	if err != nil {
		return
	}
	if target.Status != DigestStatusNotified && target.Status != DigestStatusInvestigating {
		return
	}
	note := truncateText(cmp.Or(strings.TrimSpace(reason), "Resolved by newer update ("+srcItem.ID+")"), 200)
	updated, committed, cErr := e.store.CommitDigestTriageDecision(target.ID, target.Revision, TriageDigestUpdate{
		Status:             DigestStatusHandled,
		TriageNote:         note,
		LiveStatus:         "Resolved",
		ReviewedEventCount: target.EventCount,
		ReadSource:         "triage_auto_clear",
		DispositionReason:  "semantic_auto_resolved",
		NowISO:             nowISO,
	})
	if cErr != nil || !committed {
		return
	}
	e.closeLinkedTopicsForDigest(ctx, target.ID)
	e.recordTriageDecisionTrace(updated, triageDecisionItem{
		Action:     "handled",
		TriageNote: note,
		ActorType:  ActorTypeJev,
		ActorID:    "triage_semantic_clear",
	}, "semantic_resolved", normalizeDigestChannel(cmp.Or(chID, target.SuggestedChannel)), target.EscalatedTopicID, 0)
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "id": target.ID, "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "action": "auto_resolved", "id": target.ID}})
}

func (e *Engine) stageOrDispatchResearchBriefCard(ctx context.Context, b *triageExecutionBatches, it DigestItem, dec triageDecisionItem, chID string, st *TriageStatus) {
	if e == nil || e.store == nil {
		return
	}
	groupKey, groupLabel, urgency := deriveBriefingGroupMeta(it, dec)
	briefLine := cmp.Or(strings.TrimSpace(dec.BriefLine), strings.TrimSpace(dec.Title), it.Title)
	suggestedAction := strings.TrimSpace(dec.SuggestedAction)
	liveStatus := cmp.Or(strings.TrimSpace(dec.LiveStatus), "Researching…")
	nextCheckAt := customNextCheckAtOrDefault(b.now, it.BriefingCheckCount, "researching", dec.NextCheckMinutes)
	isAction := urgency == "action" || isDigestItemBriefingAction(DigestItem{Severity: it.Severity, BriefingUrgency: urgency})
	var expiresAt, expiryCond string
	if !isAction {
		expiresAt = resolveNewBriefingFYIExpiry(normalizeBriefingCategory(it), b.now, "", dec.TTLHours)
		expiryCond = truncateText(strings.TrimSpace(dec.ExpiryCondition), 120)
	}
	score := dec.PriorityScore
	if score <= 0 {
		score = fallbackPriorityScoreForItem(it, urgency)
	}
	updated, committed, cErr := e.store.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
		Status:                  DigestStatusNotified,
		SuggestedChannel:        chID,
		EscalatedChannel:        chID,
		Title:                   dec.Title,
		Summary:                 dec.Summary,
		TriageNote:              cmp.Or(dec.TriageNote, "Researching live briefing update"),
		BriefingGroupKey:        groupKey,
		BriefingGroupLabel:      groupLabel,
		BriefingUrgency:         urgency,
		BriefingExpiresAt:       expiresAt,
		BriefingExpiryCondition: expiryCond,
		ClearBriefingExpiry:     isAction,
		BriefingLine:            briefLine,
		BriefingSuggestedAction: suggestedAction,
		BriefingNextCheckAt:     nextCheckAt,
		BriefingState:           "researching",
		PriorityScore:           &score,
		PriorityReason:          dec.PriorityReason,
		LiveStatus:              liveStatus,
		WatchCondition:          dec.WatchCondition,
		WatchMaxChecks:          dec.WatchMaxChecks,
		ReviewedEventCount:      it.EventCount,
		ReadSource:              "triage",
		DispositionReason:       "triage_research_brief",
		NowISO:                  b.nowISO,
	})
	if cErr != nil {
		return
	}
	if !committed {
		st.StaleConflictsCount++
		e.recordTriageDecisionTrace(it, triageDecisionItem{TriageNote: "Concurrent digest update invalidated triage revision"}, "stale_rearm", chID, "", 0)
		return
	}
	st.DirectNotifiedCount++
	_, _ = e.store.SupersedeBriefingBySubject(updated.Category, updated.Subject, updated.ID, b.nowISO)
	e.PruneLiveBriefingBoard(b.now)
	e.recordTriageDecisionTrace(updated, dec, "research_brief", chID, "", 0)
	e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: chID, Data: map[string]any{"action": "notified", "id": updated.ID, "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", ChannelID: chID, Data: map[string]any{"kind": "briefing", "action": "research_started", "id": updated.ID}})
	_, _ = e.EnqueueBriefingWorkerJob(ctx, []DigestItem{updated}, briefingSynthesizeSource, cmp.Or(dec.WatchCondition, dec.TriageNote, "proactive briefing research"))
}

// Coalescing arms the stored deadline atomically with the new revision.
// Open items belong to triage. Never wake sibling cards on a shared subject.
func (e *Engine) onDigestUpserted(ctx context.Context, saved DigestItem, ts time.Time) {
	if saved.Status != DigestStatusNotified || saved.Revision <= saved.ReviewedRevision ||
		saved.BriefingNextCheckAt != formatTimerUTC(ts) {
		return
	}
	e.enqueueDueBriefingRechecks(ctx, saved.BriefingNextCheckAt)
}

func (e *Engine) maybeRunDueBriefingRechecks(ctx context.Context, now time.Time) {
	if e == nil || e.store == nil || e.llm == nil {
		return
	}
	cfg := e.Config()
	if (cfg.Events.Enabled != nil && !*cfg.Events.Enabled) || !triageEnabled(cfg.Events) {
		return
	}
	e.routerMu.Lock()
	if !e.briefingRecheckLastAt.IsZero() && now.Sub(e.briefingRecheckLastAt) < briefingRecheckMinTick {
		e.routerMu.Unlock()
		return
	}
	e.briefingRecheckLastAt = now
	e.routerMu.Unlock()

	e.enqueueDueBriefingRechecks(ctx, formatTimerUTC(now.UTC()))
}
