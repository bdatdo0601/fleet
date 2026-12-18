package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func briefingJobKey(kind string, items []BriefingItem) string {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, fmt.Sprintf("%s:%d:%s", it.ID, it.CheckCount, it.NextCheckAt))
	}
	slices.Sort(keys)
	return "briefing:" + kind + ":" + strings.Join(keys, ",")
}

func (s *Store) busyBriefingTargets() (map[string]bool, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, false, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(
		`SELECT i.source, t.value
		 FROM assistant_inbox i, json_each(i.payload_json, '$.target_digest_ids') t
		 WHERE i.status IN ('queued','running') AND i.source IN (?, ?)`,
		briefingRecheckSource, briefingSynthesizeSource,
	)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	busy := make(map[string]bool)
	rechecking := false
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			return nil, false, err
		}
		busy[id] = true
		rechecking = rechecking || kind == briefingRecheckSource
	}
	return busy, rechecking, rows.Err()
}

// EnqueueBriefingWorkerJob queues a read-only Triage Evidence Worker job for the given Briefing items.
func (e *Engine) EnqueueBriefingWorkerJob(ctx context.Context, items []BriefingItem, jobKind, reason string) (int64, error) {
	if e == nil || e.store == nil || len(items) == 0 {
		return 0, nil
	}
	kind := cmp.Or(strings.TrimSpace(jobKind), briefingRecheckSource)
	e.briefingQueueMu.Lock()
	defer e.briefingQueueMu.Unlock()
	busy, rechecking, err := e.store.busyBriefingTargets()
	if err != nil || (kind == briefingRecheckSource && rechecking) {
		return 0, err
	}
	var available []BriefingItem
	for _, it := range items {
		if !busy[it.ID] {
			available = append(available, it)
		}
	}
	return e.queueBriefingJob(ctx, available, kind, reason)
}

func (e *Engine) enqueueDueBriefingRechecks(ctx context.Context, nowISO string) {
	if e == nil || e.store == nil || e.llm == nil {
		return
	}
	cfg := e.Config()
	if (cfg.Events.Enabled != nil && !*cfg.Events.Enabled) || !triageEnabled(cfg.Events) {
		return
	}
	if !e.briefingQueueMu.TryLock() {
		return
	}
	defer e.briefingQueueMu.Unlock()
	busy, rechecking, err := e.store.busyBriefingTargets()
	e.warnErr("list active briefing jobs", err)
	if err != nil || rechecking {
		return
	}
	now := parseStoreTimestampUTC(nowISO, e.nowUTC())
	due, err := e.store.ListDueWatchingBriefings(now, 20)
	if err != nil {
		return
	}
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	var batch []BriefingItem
	for _, it := range due {
		if busy[it.ID] {
			continue
		}
		maxChecks := it.WatchMaxChecks
		if maxChecks <= 0 {
			maxChecks = tCfg.WatchMaxChecks
		}
		if it.CheckCount >= maxChecks {
			_ = e.store.AdvanceBriefingWatchCheck(it.ID, "", nowISO, true)
			continue
		}
		backoffMins := 60
		if len(tCfg.WatchBackoffMinutes) > 0 {
			idx := min(it.CheckCount, len(tCfg.WatchBackoffMinutes)-1)
			backoffMins = tCfg.WatchBackoffMinutes[idx]
		}
		nextAt := formatTimerUTC(now.UTC().Add(parseMinutesDuration(backoffMins)))
		_ = e.store.AdvanceBriefingWatchCheck(it.ID, nextAt, nowISO, false)
		batch = append(batch, it)
		if len(batch) == 8 {
			break
		}
	}
	if len(batch) > 0 {
		_, err = e.queueBriefingJob(ctx, batch, briefingRecheckSource, "scheduled watch verification")
		e.warnErr("queue briefing recheck", err)
	}
}
