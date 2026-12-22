package assistant

import (
	"context"
	"strings"
	"time"
)

const briefingRecheckTickInterval = 5 * time.Minute

// GetLiveBriefingBoard returns the durable split Briefing board snapshot.
func (e *Engine) GetLiveBriefingBoard(now time.Time) (LiveBriefingBoard, error) {
	if e == nil || e.store == nil {
		return LiveBriefingBoard{}, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, _ = e.store.UnsnoozeDueBriefingItems(now)
	items, err := e.store.ListLiveBriefingItems("")
	if err != nil {
		return LiveBriefingBoard{}, err
	}
	if items == nil {
		items = []BriefingItem{}
	}
	hydrateBriefingCanonicalFields(items, e.ResolveStreamProfiles())
	e.hydrateBriefingAttachedSessions(items)
	var counts LiveBriefingCounts
	counts.Total = len(items)
	for i := range items {
		items[i].ExternalLinks = dedupeBriefingExternalLinks(items[i].ExternalLinks, maxDigestExternalLinks)
		items[i].WatchCondition = polishBriefingWatchCondition(items[i].WatchCondition)
		switch strings.ToLower(strings.TrimSpace(items[i].Urgency)) {
		case "action":
			counts.Action++
		case "low":
			counts.Low++
		default:
			counts.FYI++
		}
	}
	counts.Deferred = e.store.CountPendingDigests()
	cleared, _ := e.store.ListRecentlyClearedBriefings(20)
	tCfg := normalizeEventTriageConfig(e.Config().Events.Triage)
	return LiveBriefingBoard{
		Items:           items,
		RecentlyCleared: cleared,
		Counts:          counts,
		MaxItems:        tCfg.BoardMaxItems,
		LastSweepAt:     e.GetTriageStatus().LastRunAt,
	}, nil
}

// GetLiveBriefingCounts returns active action, FYI, total, and deferred counts for badges.
func (e *Engine) GetLiveBriefingCounts(now time.Time) LiveBriefingCounts {
	board, err := e.GetLiveBriefingBoard(now)
	if err != nil {
		return LiveBriefingCounts{}
	}
	return board.Counts
}

// ClearLiveBriefingBoard resolves (read-acknowledges) items matching scope (all | fyi | group) and returns the updated board.
func (e *Engine) ClearLiveBriefingBoard(scope, groupKey string) (int, LiveBriefingBoard, error) {
	if e == nil || e.store == nil {
		return 0, LiveBriefingBoard{}, nil
	}
	items, err := e.store.ListLiveBriefingItems("")
	if err != nil {
		return 0, LiveBriefingBoard{}, err
	}
	cleared := 0
	for _, it := range items {
		match := false
		switch scope {
		case "fyi":
			match = it.Urgency == "fyi"
		case "low":
			match = it.Urgency == "low"
		case "group":
			match = it.GroupKey == groupKey
		default:
			match = true
		}
		if !match {
			continue
		}
		if _, rErr := e.store.ResolveBriefingItem(it.ID, BriefingStateResolved, "user", "cleared_from_board", ""); rErr == nil {
			cleared++
			e.refreshBriefingSeedMessages(it.ID)
			e.closeLinkedTopicsForBriefing(context.Background(), it.ID)
		}
	}
	if cleared > 0 {
		e.publishEvent(StreamEvent{Type: "session_owners_updated", Data: map[string]any{"action": "briefing_cleared", "count": cleared}})
	}
	e.publishEvent(StreamEvent{
		Type: "attention_updated",
		Data: map[string]any{"kind": "briefing", "action": "cleared", "count": cleared},
	})
	board, _ := e.GetLiveBriefingBoard(time.Now().UTC())
	return cleared, board, nil
}

func (e *Engine) maybeRunDueBriefingRechecks(ctx context.Context, now time.Time) {
	if e == nil || e.store == nil {
		return
	}
	e.triageMu.Lock()
	if !e.briefingRecheckLastAt.IsZero() && now.Sub(e.briefingRecheckLastAt) < briefingRecheckTickInterval {
		e.triageMu.Unlock()
		return
	}
	e.briefingRecheckLastAt = now
	e.triageMu.Unlock()
	e.enqueueDueBriefingRechecks(ctx, formatTimerUTC(now.UTC()))
}
