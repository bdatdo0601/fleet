package assistant

import (
	"cmp"
	"context"
	"strings"
	"time"
)

const briefingRecheckTickInterval = 5 * time.Minute

// GetLiveBriefingBoard returns the durable split Briefing board snapshot.
func (e *Engine) GetLiveBriefingBoard(now time.Time) (LiveBriefingBoard, error) {
	return e.getLiveBriefingBoard(context.Background(), now)
}

func (e *Engine) getLiveBriefingBoard(ctx context.Context, now time.Time) (LiveBriefingBoard, error) {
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
	workstreams, _ := e.store.ListWorkstreams(false)
	var counts LiveBriefingCounts
	counts.Total = len(items)
	upgraded := 0
	cfg := e.Config()
	for i := range items {
		items[i].ExternalLinks = dedupeBriefingExternalLinks(items[i].ExternalLinks, maxDigestExternalLinks)
		items[i].WatchCondition = polishBriefingWatchCondition(items[i].WatchCondition)
		items[i].CardKind = cmp.Or(items[i].CardKind, DeriveCardKind(items[i].Category, items[i].Archetype, items[i].RollingKey))
		items[i].AttentionKind = DeriveAttentionKind(items[i])
		if items[i].WorkstreamKey == "" {
			items[i].WorkstreamKey, items[i].WorkstreamLabel = fallbackWorkstreamForCategory(items[i].Category, "")
		}
		staleUnpinned := !isCurrentBriefingSurfaceRev(items[i].UISurfaceRev) && !briefingHasPinnedField(items[i].PinnedFields, "ui_surface")
		if !isValidBriefingA2UISurface(items[i].UISurface) || staleUnpinned {
			sctx := e.hydrateBriefingSurfaceContext(ctx, cfg, items[i])
			surf := buildDefaultBriefingA2UISurfaceWithContext(sctx)
			rev := briefingSurfacePrefixAuto + computeBriefingSurfaceRev(surf, items[i].UpdatedAt+"|default")
			items[i].UISurface = surf
			items[i].UISurfaceRev = rev
			_, _ = e.store.SetBriefingUISurface(items[i].ID, surf, rev, false)
			if upgraded < 3 {
				e.scheduleBriefingSurfaceUpgrade(ctx, items[i])
				upgraded++
			}
		}
		switch items[i].AttentionKind {
		case AttentionNeedsYou:
			counts.NeedsYou++
			counts.Action++
		case AttentionUpcoming:
			counts.Upcoming++
		case AttentionInProgress, AttentionWaitingOther:
			counts.Active++
		case AttentionLow:
			counts.Low++
		default:
			counts.FYI++
		}
	}
	counts.Deferred = e.store.CountPendingDigests()
	cleared, _ := e.store.ListRecentlyClearedBriefings(20)
	deferred, _ := e.store.ListDeferredDigests(20)
	autoHandled, _ := e.store.ListRecentAutoHandledDigests(20)
	activeWorkers := e.collectActiveWorkerBriefs(items)
	tCfg := normalizeEventTriageConfig(e.Config().Events.Triage)
	return LiveBriefingBoard{
		Items:           items,
		Workstreams:     workstreams,
		RecentlyCleared: cleared,
		ActiveWorkers:   activeWorkers,
		DeferredDigests: deferred,
		AutoHandled:     autoHandled,
		Counts:          counts,
		MaxItems:        tCfg.BoardMaxItems,
		LastSweepAt:     e.GetTriageStatus().LastRunAt,
	}, nil
}

func (e *Engine) collectActiveWorkerBriefs(items []BriefingItem) []ActiveWorkerBrief {
	var out []ActiveWorkerBrief
	for _, it := range items {
		if it.WorkerStatus == WorkerStatusQueued || it.WorkerStatus == WorkerStatusRunning {
			out = append(out, ActiveWorkerBrief{
				Kind:       "recheck",
				TargetID:   it.ID,
				TargetType: "briefing",
				Title:      it.Headline,
				Status:     it.WorkerStatus,
				Step:       it.WorkerStep,
				RunID:      it.WorkerRunID,
				UpdatedAt:  it.WorkerUpdatedAt,
			})
		}
	}
	if enriching, err := e.store.ListEnrichingDigests(20); err == nil {
		for _, d := range enriching {
			out = append(out, ActiveWorkerBrief{
				Kind:       "enrich",
				TargetID:   d.ID,
				TargetType: "digest",
				Title:      d.Title,
				Status:     d.WorkerStatus,
				Step:       d.WorkerStep,
				RunID:      d.WorkerRunID,
				UpdatedAt:  d.UpdatedAt,
			})
		}
	}
	return out
}

// GetLiveBriefingCounts returns active action, FYI, total, and deferred counts for badges.
func (e *Engine) GetLiveBriefingCounts(now time.Time) LiveBriefingCounts {
	board, err := e.GetLiveBriefingBoard(now)
	if err != nil {
		return LiveBriefingCounts{}
	}
	return board.Counts
}

// ClearLiveBriefingBoard acknowledges (catches up) items matching scope (all | fyi | low | group | workstream)
// without closing linked topics or penalizing future triage ranking.
func (e *Engine) ClearLiveBriefingBoard(scope, groupKey string) (int, LiveBriefingBoard, error) {
	if e == nil || e.store == nil {
		return 0, LiveBriefingBoard{}, nil
	}
	items, err := e.store.ListLiveBriefingItems("")
	if err != nil {
		return 0, LiveBriefingBoard{}, err
	}
	nowISO := formatTimerUTC(e.nowUTC())
	cleared := 0
	for _, it := range items {
		ak := DeriveAttentionKind(it)
		match := false
		switch scope {
		case "fyi":
			match = ak == AttentionFYI || (it.Urgency == "fyi" && ak != AttentionNeedsYou && ak != AttentionLow)
		case "low":
			match = ak == AttentionLow || it.Urgency == "low"
		case "workstream":
			match = strings.EqualFold(it.WorkstreamKey, strings.TrimSpace(groupKey))
		case "group":
			match = it.GroupKey == groupKey || strings.EqualFold(it.WorkstreamKey, strings.TrimSpace(groupKey))
		default:
			match = true
		}
		if !match {
			continue
		}
		if _, rErr := e.store.AcknowledgeBriefingItem(it.ID, "cleared_from_board", nowISO); rErr == nil {
			cleared++
		}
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
