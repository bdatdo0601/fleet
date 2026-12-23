package assistant

import (
	"cmp"
	"context"
	"errors"
	"strings"
)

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
		briefingRecheckSource, briefingEnrichSource,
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

// EnqueueBriefingWorkerJob batches trusted and untrusted Briefing items into separate silent background worker jobs.
func (e *Engine) EnqueueBriefingWorkerJob(ctx context.Context, items []BriefingItem, jobKind, reason string) (int64, error) {
	return e.EnqueueBriefingWorkerJobWithGoals(ctx, items, jobKind, reason, nil)
}

// EnqueueBriefingWorkerJobWithGoals queues trust-isolated batched Briefing worker jobs with per-item goals.
func (e *Engine) EnqueueBriefingWorkerJobWithGoals(ctx context.Context, items []BriefingItem, jobKind, reason string, goals map[string]string) (int64, error) {
	if e == nil || e.store == nil || len(items) == 0 {
		return 0, nil
	}
	kind := cmp.Or(strings.TrimSpace(jobKind), briefingRecheckSource)
	batchSize := normalizeEventTriageConfig(e.Config().Events.Triage).WorkerBatchSize
	if batchSize <= 0 {
		batchSize = DefaultTriageWorkerBatchSize
	}

	e.briefingQueueMu.Lock()
	defer e.briefingQueueMu.Unlock()
	busy, _, err := e.store.busyBriefingTargets()
	if err != nil {
		return 0, err
	}
	var trusted, untrusted []BriefingItem
	for _, it := range items {
		if busy[it.ID] {
			continue
		}
		if it.Trusted {
			trusted = append(trusted, it)
		} else {
			untrusted = append(untrusted, it)
		}
	}
	var lastID int64
	for _, group := range []struct {
		list    []BriefingItem
		trusted bool
	}{
		{trusted, true},
		{untrusted, false},
	} {
		for start := 0; start < len(group.list); start += batchSize {
			end := min(start+batchSize, len(group.list))
			id, qErr := e.queueWorkerBatchJob(ctx, group.list[start:end], nil, kind, group.trusted, reason, goals)
			if qErr != nil {
				return lastID, qErr
			}
			if id > 0 {
				lastID = id
			}
		}
	}
	return lastID, nil
}

// EnqueueDigestEnrichJobs batches trust-isolated Digest packets for pre-surface enrichment via silent background workers.
func (e *Engine) EnqueueDigestEnrichJobs(ctx context.Context, packets []DigestPacket, goals map[string]string, reason string) (int64, error) {
	if e == nil || e.store == nil || len(packets) == 0 {
		return 0, nil
	}
	batchSize := normalizeEventTriageConfig(e.Config().Events.Triage).WorkerBatchSize
	if batchSize <= 0 {
		batchSize = DefaultTriageWorkerBatchSize
	}

	e.briefingQueueMu.Lock()
	defer e.briefingQueueMu.Unlock()
	busy, _, err := e.store.busyBriefingTargets()
	if err != nil {
		return 0, err
	}
	var trusted, untrusted []DigestPacket
	for _, pkt := range packets {
		if busy[pkt.ID] {
			continue
		}
		if pkt.Trusted {
			trusted = append(trusted, pkt)
		} else {
			untrusted = append(untrusted, pkt)
		}
	}
	var lastID int64
	for _, group := range []struct {
		list    []DigestPacket
		trusted bool
	}{
		{trusted, true},
		{untrusted, false},
	} {
		for start := 0; start < len(group.list); start += batchSize {
			end := min(start+batchSize, len(group.list))
			id, qErr := e.queueWorkerBatchJob(ctx, nil, group.list[start:end], briefingEnrichSource, group.trusted, reason, goals)
			if qErr != nil {
				return lastID, qErr
			}
			if id > 0 {
				lastID = id
			}
		}
	}
	return lastID, nil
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
	batchSize := max(tCfg.WorkerBatchSize, 1)
	var trusted, untrusted []BriefingItem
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
		if it.Trusted {
			trusted = append(trusted, it)
		} else {
			untrusted = append(untrusted, it)
		}
	}
	for _, group := range []struct {
		list    []BriefingItem
		trusted bool
	}{
		{trusted, true},
		{untrusted, false},
	} {
		for start := 0; start < len(group.list); start += batchSize {
			end := min(start+batchSize, len(group.list))
			_, err = e.queueWorkerBatchJob(ctx, group.list[start:end], nil, briefingRecheckSource, group.trusted, "scheduled watch verification", nil)
			e.warnErr("queue briefing recheck", err)
		}
	}
}
