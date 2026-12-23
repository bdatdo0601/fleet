package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const inboxSelectCols = `id, channel_id, topic_id, source, dedupe_key, payload_json, model_override, status, error, attempts, created_at, updated_at`

func scanInboxEvent(scanner interface{ Scan(...any) error }) (InboxEvent, error) {
	var ev InboxEvent
	err := scanner.Scan(
		&ev.ID, &ev.ChannelID, &ev.TopicID, &ev.Source, &ev.DedupeKey, &ev.PayloadJSON,
		&ev.ModelOverride, &ev.Status, &ev.Error, &ev.Attempts, &ev.CreatedAt, &ev.UpdatedAt,
	)
	return ev, err
}

// IsInteractiveInboxSource reports whether an inbox source defaults to the foreground lane.
func IsInteractiveInboxSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "chat", "approval":
		return true
	default:
		return false
	}
}

// RequeueInboxForRetry re-queues a failed running inbox item when attempts < maxRetries.
func (s *Store) RequeueInboxForRetry(id int64, errMsg string, maxRetries int) (int, bool, error) {
	return s.RequeueInboxForRetryWithPayload(id, errMsg, maxRetries, "")
}

// RequeueInboxForRetryWithPayload re-queues a running inbox item while optionally narrowing its payload JSON for partial retries.
func (s *Store) RequeueInboxForRetryWithPayload(id int64, errMsg string, maxRetries int, nextPayloadJSON string) (int, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, false, errors.New("assistant store is closed")
	}
	var attempts int
	if err := s.db.QueryRow(`SELECT attempts FROM assistant_inbox WHERE id = ?`, id).Scan(&attempts); err != nil {
		return 0, false, err
	}
	if attempts >= maxRetries {
		return attempts, false, nil
	}
	nextAttempts := attempts + 1
	var res sql.Result
	var err error
	if strings.TrimSpace(nextPayloadJSON) != "" {
		res, err = s.db.Exec(
			`UPDATE assistant_inbox SET status = 'queued', error = ?, attempts = ?, payload_json = ?, updated_at = ? WHERE id = ? AND status = 'running'`,
			truncateText(strings.TrimSpace(errMsg), 400), nextAttempts, nextPayloadJSON, registry.NowISO(), id,
		)
	} else {
		res, err = s.db.Exec(
			`UPDATE assistant_inbox SET status = 'queued', error = ?, attempts = ?, updated_at = ? WHERE id = ? AND status = 'running'`,
			truncateText(strings.TrimSpace(errMsg), 400), nextAttempts, registry.NowISO(), id,
		)
	}
	if err != nil {
		return attempts, false, err
	}
	n, _ := res.RowsAffected()
	return nextAttempts, n > 0, nil
}

// RetryInboxItem resets a failed or cancelled inbox item back to queued for manual retry.
func (s *Store) RetryInboxItem(id int64) (InboxEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return InboxEvent{}, errors.New("assistant store is closed")
	}
	now := registry.NowISO()
	res, err := s.db.Exec(
		`UPDATE assistant_inbox SET status = 'queued', error = '', attempts = 0, updated_at = ? WHERE id = ? AND status IN ('failed', 'cancelled')`,
		now, id,
	)
	if err != nil {
		return InboxEvent{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		ev, qErr := scanInboxEvent(s.db.QueryRow(`SELECT `+inboxSelectCols+` FROM assistant_inbox WHERE id = ?`, id))
		if qErr != nil {
			if errors.Is(qErr, sql.ErrNoRows) {
				return InboxEvent{}, newErr("inbox item not found", http.StatusNotFound)
			}
			return InboxEvent{}, qErr
		}
		return InboxEvent{}, newErr(fmt.Sprintf("inbox item %d cannot be retried in status %q", ev.ID, ev.Status), http.StatusConflict)
	}
	return scanInboxEvent(s.db.QueryRow(`SELECT `+inboxSelectCols+` FROM assistant_inbox WHERE id = ?`, id))
}

// PruneOldInboxItems removes terminal inbox items updated strictly before cutoffISO.
func (s *Store) PruneOldInboxItems(cutoffISO string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, nil
	}
	res, err := s.db.Exec(
		`DELETE FROM assistant_inbox WHERE status IN ('done', 'failed', 'cancelled') AND updated_at < ?`,
		cutoffISO,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ListInbox returns queued/running/recent inbox wakeup items for diagnostics.
func (s *Store) ListInbox(status string, limit int) ([]InboxEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := `SELECT ` + inboxSelectCols + ` FROM assistant_inbox`
	var args []any
	if clean := strings.TrimSpace(status); clean != "" {
		query += ` WHERE status = ?`
		args = append(args, clean)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	return queryStoreRows(s, scanInboxEvent, query, args...)
}

// WorkerPoolSnapshot reports live utilization of the bounded assistant worker pool.
type WorkerPoolSnapshot struct {
	MaxWorkers           int         `json:"max_workers"`
	MaxBackgroundWorkers int         `json:"max_background_workers"`
	ActiveTotal          int         `json:"active_total"`
	ActiveInteractive    int         `json:"active_interactive"`
	ActiveBackground     int         `json:"active_background"`
	Workers              []ActiveRun `json:"workers"`
}

func (e *Engine) busyRunKeysAndPoolSnapshot() (map[string]struct{}, WorkerPoolSnapshot) {
	snap := WorkerPoolSnapshot{
		MaxWorkers:           maxConcurrentWorkers,
		MaxBackgroundWorkers: maxBackgroundWorkers,
		Workers:              []ActiveRun{},
	}
	if e == nil {
		return map[string]struct{}{}, snap
	}
	e.runMu.Lock()
	busy := make(map[string]struct{}, len(e.activeRuns))
	snap.Workers = make([]ActiveRun, 0, len(e.activeRuns))
	for k, entry := range e.activeRuns {
		busy[k] = struct{}{}
		snap.Workers = append(snap.Workers, cloneActiveRun(entry.ActiveRun))
		isFG := entry.Lane == WorkerLaneForeground
		if entry.Lane == "" {
			isFG = IsInteractiveInboxSource(entry.Source)
		}
		if isFG {
			snap.ActiveInteractive++
		} else {
			snap.ActiveBackground++
		}
	}
	e.runMu.Unlock()
	snap.ActiveTotal = len(snap.Workers)
	slices.SortFunc(snap.Workers, func(a, b ActiveRun) int {
		return cmp.Compare(a.EventID, b.EventID)
	})
	return busy, snap
}

// WorkerPoolState returns a live snapshot of all active inbox workers and pool utilization.
func (e *Engine) WorkerPoolState() WorkerPoolSnapshot {
	_, snap := e.busyRunKeysAndPoolSnapshot()
	return snap
}

// StopRunningInboxItem cancels a currently active worker turn for inbox event id, or cancels it if queued.
func (e *Engine) StopRunningInboxItem(id int64) (ActiveRun, bool, error) {
	if e == nil || e.store == nil {
		return ActiveRun{}, false, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	var cancelFn context.CancelFunc
	var found ActiveRun
	e.runMu.Lock()
	for _, entry := range e.activeRuns {
		if entry.EventID == id {
			found = cloneActiveRun(entry.ActiveRun)
			cancelFn = entry.cancel
			break
		}
	}
	e.runMu.Unlock()
	if cancelFn != nil {
		cancelFn()
		return found, true, nil
	}
	_, cancelled, err := e.CancelInboxItem(id, "stopped from Wakeup Queue")
	return ActiveRun{}, cancelled, err
}

// RetryInboxItem resets a failed or cancelled inbox item back to queued and wakes workers.
func (e *Engine) RetryInboxItem(id int64) (InboxEvent, error) {
	if e == nil || e.store == nil {
		return InboxEvent{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	ev, err := e.store.RetryInboxItem(id)
	if err != nil {
		return InboxEvent{}, err
	}
	e.publishEvent(StreamEvent{
		Type:      "inbox_updated",
		ChannelID: ev.ChannelID,
		TopicID:   ev.TopicID,
		Data:      map[string]any{"action": "retried", "id": ev.ID, "status": "queued"},
	})
	e.notify()
	return ev, nil
}

func narrowedRetryPayloadJSON(triggerPayload map[string]any, missErr *missingCommitError) string {
	if missErr == nil || len(missErr.MissingIDs) == 0 || len(triggerPayload) == 0 {
		return ""
	}
	cloned := maps.Clone(triggerPayload)
	cloned["target_digest_ids"] = append([]string(nil), missErr.MissingIDs...)
	b, err := json.Marshal(cloned)
	if err != nil {
		return ""
	}
	return string(b)
}

func (e *Engine) handleInboxTurnError(ev InboxEvent, runID string, triggerPayload map[string]any, runErr error) string {
	if missErr, ok := errors.AsType[*missingCommitError](runErr); ok {
		narrowed := narrowedRetryPayloadJSON(triggerPayload, missErr)
		if attempts, requeued, rErr := e.store.RequeueInboxForRetryWithPayload(ev.ID, runErr.Error(), maxInboxTransientRetries, narrowed); rErr == nil && requeued {
			e.log().Warn("requeueing dropped structured worker for remaining targets", "event_id", ev.ID, "attempts", attempts, "missing", missErr.MissingIDs)
			e.publishEvent(StreamEvent{
				Type:      "inbox_updated",
				ChannelID: ev.ChannelID,
				TopicID:   ev.TopicID,
				Data:      map[string]any{"id": ev.ID, "status": "queued", "attempts": attempts, "missing_ids": missErr.MissingIDs},
			})
			return "requeued"
		}
		if len(missErr.MissingIDs) > 0 && e.store != nil {
			nowISO := formatTimerUTC(e.nowUTC())
			cooldownAt := formatTimerUTC(e.nowUTC().Add(15 * time.Minute))
			for _, bid := range missErr.MissingIDs {
				_ = e.store.AdvanceBriefingWatchCheck(bid, cooldownAt, nowISO, false)
			}
		}
	} else if isTransientInboxError(runErr) {
		if attempts, requeued, rErr := e.store.RequeueInboxForRetry(ev.ID, runErr.Error(), maxInboxTransientRetries); rErr == nil && requeued {
			e.log().Warn("requeueing transient inbox failure", "event_id", ev.ID, "attempts", attempts, "err", runErr)
			e.publishEvent(StreamEvent{
				Type:      "inbox_updated",
				ChannelID: ev.ChannelID,
				TopicID:   ev.TopicID,
				Data:      map[string]any{"id": ev.ID, "status": "queued", "attempts": attempts},
			})
			return "requeued"
		}
	}
	e.warnErr("finish inbox failed", e.store.FinishInbox(ev.ID, "failed", runErr.Error()), "event_id", ev.ID)
	e.warnErr("finish run failed", e.store.FinishRunByInboxEvent(ev.ID, RunStatusFailed), "event_id", ev.ID)
	removedRun, _ := e.clearActiveRunByEvent(ev.ID)
	finalTopic := cmp.Or(removedRun.TopicID, ev.TopicID)
	e.recordInboxFailureTrace(ev, triggerPayload, finalTopic, runErr)
	endedData := map[string]any{"status": "error", "error": runErr.Error(), "event_id": ev.ID}
	if vis := cmp.Or(removedRun.Visibility, ParseInboxWorkerSpec(ev, triggerPayload).Visibility); vis != "" {
		endedData["visibility"] = vis
	}
	e.publishEvent(StreamEvent{
		Type:      "run.ended",
		RunID:     cmp.Or(removedRun.RunID, runID),
		ChannelID: ev.ChannelID,
		TopicID:   finalTopic,
		Data:      endedData,
	})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ev.ChannelID, TopicID: finalTopic})
	e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID, Data: map[string]any{"id": ev.ID, "status": "failed"}})
	return "error"
}

func isTransientInboxError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"429", "502", "503", "504", "timeout", "timed out", "temporarily unavailable",
		"connection reset", "connection refused", "unexpected eof", "eof", "rate limit",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func (e *Engine) recordInboxFailureTrace(ev InboxEvent, payload map[string]any, topicID string, runErr error) {
	if e == nil || e.store == nil || runErr == nil {
		return
	}
	digestID := strings.TrimSpace(strArg(payload, "trigger_digest_id"))
	var rawID int64
	if rawList, ok := payload["trigger_event_ids"].([]any); ok && len(rawList) > 0 {
		switch v := rawList[0].(type) {
		case float64:
			rawID = int64(v)
		case int64:
			rawID = v
		}
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		RawEventID:   rawID,
		DigestID:     digestID,
		InboxID:      ev.ID,
		TopicID:      topicID,
		Stage:        DecisionStageInbox,
		Outcome:      "failed",
		ActorType:    ActorTypeSystem,
		ActorID:      "inbox_worker",
		Reason:       truncateText(runErr.Error(), 240),
		TrustVerdict: TrustVerdictTrusted,
		ChannelID:    ev.ChannelID,
	})
}
