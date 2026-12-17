package assistant

import (
	"cmp"
	"strings"
	"time"
)

const reviewGroup = "triage-review"

// Keep one model call per sweep. A failed batch gets more output budget
// per card on retry, without multiplying requests during an outage.
func (e *Engine) limitTriageRetryBatch(due []DigestItem) []DigestItem {
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	for _, it := range due {
		if e.triageRetryCounts[it.ID] > 0 {
			return due[:min(5, len(due))]
		}
	}
	return due
}

func importantNotice(it DigestItem) bool {
	return strings.HasPrefix(it.TraceKey, "calendar:") || it.Category == "calendar" ||
		((it.Category == "email" || strings.HasPrefix(it.TraceKey, "email:")) && protectedMailTitle(it.Title))
}

// Keep the original trust, text, and per-item actions. A failed model call
// must not dispatch a worker, send a push, or mark the underlying work done.
func (e *Engine) surfaceReviewCard(it DigestItem, dec triageDecisionItem, now time.Time, st *TriageStatus) {
	urgency := "fyi"
	if importantNotice(it) || isDigestItemBriefingAction(it) {
		urgency = "action"
	}
	if dec.Action != "review" {
		dec.ActorType = ActorTypeSystem
		dec.ActorID = "notice_review"
		dec.TriageNote = "Review this calendar or account notice."
	}
	score := dec.PriorityScore
	if score <= 0 {
		score = fallbackPriorityScoreForItem(it, urgency)
	}
	updated, ok, err := e.store.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
		Status: DigestStatusNotified, ReadSource: "triage", ClearDefer: true,
		BriefingGroupKey: reviewGroup, BriefingGroupLabel: "Needs review", BriefingUrgency: urgency,
		BriefingLine: cmp.Or(it.Title, it.Summary, it.ID), BriefingSuggestedAction: dec.TriageNote,
		BriefingNextCheckAt: computeBriefingNextCheckAt(now, 0, "active"),
		PriorityScore:       &score, PriorityReason: dec.PriorityReason, LiveStatus: strings.TrimSpace(dec.LiveStatus),
		TriageNote: dec.TriageNote, DispositionReason: "triage_review", NowISO: formatTimerUTC(now),
	})
	if err != nil {
		st.LastError = err.Error()
		return
	}
	if !ok {
		st.StaleConflictsCount++
		return
	}
	st.DirectNotifiedCount++
	e.recordTriageDecisionTrace(updated, dec, "review", it.SuggestedChannel, "", 0)
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "review", "item": updated, "id": it.ID}})
}

// The catch-up is a view of still-active cards from the last quiet period.
// It has no separate read receipt and disappears when its cards are cleared.
func morningCatchUp(cfg EventsConfig, items []LiveBriefingItem, now time.Time) []string {
	start, ok := parseHHMM(cfg.QuietHoursStart)
	end, valid := parseHHMM(cfg.QuietHoursEnd)
	local := now.In(resolveEventsTimezone(cfg.Timezone))
	if !ok || !valid || start <= end || local.Hour() >= 12 || local.Hour()*60+local.Minute() < end {
		return nil
	}
	yesterday := local.AddDate(0, 0, -1)
	from := time.Date(yesterday.Year(), yesterday.Month(), yesterday.Day(), start/60, start%60, 0, 0, local.Location())
	until := time.Date(local.Year(), local.Month(), local.Day(), end/60, end%60, 0, 0, local.Location())
	var ids []string
	for _, item := range items {
		created, err := time.Parse(time.RFC3339, item.CreatedAt)
		if err == nil && !created.Before(from) && created.Before(until) && (item.Urgency == "action" || item.GroupKey == reviewGroup || strings.HasPrefix(item.TraceKey, "calendar:")) {
			ids = append(ids, item.DigestID)
		}
	}
	return ids
}
