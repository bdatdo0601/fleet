package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Inbox dedupe keys survive completion. Identify a particular check, including
// its deadline, so a new revision or a later watch can reuse the same batch.
func briefingJobKey(kind string, items []DigestItem) string {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, fmt.Sprintf("%s:%d:%d:%s", it.ID, it.Revision, it.BriefingCheckCount, it.BriefingNextCheckAt))
	}
	slices.Sort(keys)
	return "briefing:" + kind + ":" + strings.Join(keys, ",")
}

// The inbox also covers jobs recovered across a restart. Read it before
// selecting due items so a finishing worker cannot leave us with a stale batch.
func (s *Store) busyBriefingTargets() (map[string]bool, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, false, errors.New("assistant store is closed")
	}
	rows, err := s.db.Query(`SELECT i.source, t.value
		FROM assistant_inbox i, json_each(i.payload_json, '$.target_digest_ids') t
		WHERE i.status IN ('queued','running') AND i.source IN (?, ?)`,
		briefingRecheckSource, briefingSynthesizeSource)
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

// EnqueueBriefingWorkerJob queues a silent background synthesis or resolution check.
func (e *Engine) EnqueueBriefingWorkerJob(ctx context.Context, items []DigestItem, jobKind, reason string) (int64, error) {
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
	var available []DigestItem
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
	// A concurrent enqueue leaves new revisions due for the scheduler.
	if !e.briefingQueueMu.TryLock() {
		return
	}
	defer e.briefingQueueMu.Unlock()
	busy, rechecking, err := e.store.busyBriefingTargets()
	e.warnErr("list active briefing jobs", err)
	if err != nil || rechecking {
		return
	}
	due, err := e.store.ListDueBriefingRecheckItems(nowISO, 50)
	if err != nil {
		return
	}
	now := parseStoreTimestampUTC(nowISO, e.nowUTC())
	var batch []DigestItem
	reason := "scheduled active resolution check"
	for _, it := range due {
		if busy[it.ID] || resolveDigestItemNextCheckAt(it, now) > nowISO {
			continue
		}
		if it.Revision > it.ReviewedRevision && it.ReviewedRevision > 0 {
			reason = "new activity on active briefing"
		}
		batch = append(batch, it)
		if len(batch) == 8 {
			break
		}
	}
	_, err = e.queueBriefingJob(ctx, batch, briefingRecheckSource, reason)
	e.warnErr("queue briefing recheck", err)
}
