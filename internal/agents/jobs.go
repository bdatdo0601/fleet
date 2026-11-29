package agents

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// WorkerOnlineWindow is the heartbeat recency threshold used to prefer online agent workers.
const WorkerOnlineWindow = 90 * time.Second

// Job represents a persisted agent spawn or kill job in agents.db.
type Job struct {
	ID             string            `json:"id"`
	Source         string            `json:"source"`
	Action         string            `json:"action"`
	DedupeKey      string            `json:"dedupe_key,omitempty"`
	MessageKey     string            `json:"message_key,omitempty"`
	RequestedBy    string            `json:"requested_by,omitempty"`
	TargetDevice   string            `json:"target_device"`
	RepoPath       string            `json:"repo_path"`
	UseTmux        bool              `json:"use_tmux"`
	Policy         string            `json:"policy,omitempty"`
	Model          string            `json:"model,omitempty"`
	Harness        string            `json:"harness"`
	SessionName    string            `json:"session_name"`
	Prompt         string            `json:"prompt"`
	Meta           map[string]string `json:"meta,omitempty"`
	Status         string            `json:"status"`
	AttemptCount   int               `json:"attempt_count"`
	ClaimedBy      string            `json:"claimed_by,omitempty"`
	ClaimedAt      string            `json:"claimed_at,omitempty"`
	LeaseExpiresAt string            `json:"lease_expires_at,omitempty"`
	ReceiptID      string            `json:"receipt_id,omitempty"`
	Backend        string            `json:"backend,omitempty"`
	RawSessionID   string            `json:"raw_session_id,omitempty"`
	ResultJSON     string            `json:"result_json,omitempty"`
	Error          string            `json:"error,omitempty"`
	CreatedAt      string            `json:"created_at"`
	UpdatedAt      string            `json:"updated_at"`
}

// JobReceipt is reported by a target Mac worker back to the lighthouse after executing a job.
type JobReceipt struct {
	JobID        string `json:"job_id"`
	ReceiptID    string `json:"receipt_id"`
	SessionName  string `json:"session_name"`
	RawSessionID string `json:"raw_session_id,omitempty"`
	Backend      string `json:"backend"`
	Status       string `json:"status"`
	ResultJSON   string `json:"result_json,omitempty"`
	Error        string `json:"error,omitempty"`
}

// WorkerStatus tracks per-device agent worker liveness in agents.db.
type WorkerStatus struct {
	Device     string `json:"device"`
	PID        int    `json:"pid"`
	Connected  bool   `json:"connected"`
	Online     bool   `json:"online"`
	LastPollAt string `json:"last_poll_at,omitempty"`
	LastError  string `json:"last_error,omitempty"`
	UpdatedAt  string `json:"updated_at"`
}

const jobSelectCols = `id, source, action, dedupe_key, message_key, requested_by,
  target_device, repo_path, use_tmux, policy, model, harness, session_name, prompt, meta_json,
  status, attempt_count, claimed_by, claimed_at, lease_expires_at, receipt_id, backend, raw_session_id, result_json, error,
  created_at, updated_at`

func newJobID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "job-" + hex.EncodeToString(b[:])
}

func isoAfter(d time.Duration) string {
	return time.Now().UTC().Add(d).Truncate(time.Second).Format("2006-01-02T15:04:05+00:00")
}

func marshalJobMeta(meta map[string]string) string {
	if len(meta) == 0 {
		return "{}"
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalJobMeta(raw string) map[string]string {
	if strings.TrimSpace(raw) == "" || raw == "{}" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil || len(m) == 0 {
		return nil
	}
	return m
}

func scanJobRow(sc interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var useTmux int
	var metaRaw string
	err := sc.Scan(
		&j.ID, &j.Source, &j.Action, &j.DedupeKey, &j.MessageKey, &j.RequestedBy,
		&j.TargetDevice, &j.RepoPath, &useTmux, &j.Policy, &j.Model, &j.Harness, &j.SessionName, &j.Prompt, &metaRaw,
		&j.Status, &j.AttemptCount, &j.ClaimedBy, &j.ClaimedAt, &j.LeaseExpiresAt, &j.ReceiptID, &j.Backend, &j.RawSessionID, &j.ResultJSON, &j.Error,
		&j.CreatedAt, &j.UpdatedAt,
	)
	j.UseTmux = useTmux != 0
	j.Meta = unmarshalJobMeta(metaRaw)
	return j, err
}

type immediateTx struct {
	ctx  context.Context
	conn *sql.Conn
	done bool
}

func (h *Hub) beginImmediateLocked(ctx context.Context) (*immediateTx, error) {
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	conn, err := h.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &immediateTx{ctx: ctx, conn: conn}, nil
}

func (t *immediateTx) QueryRow(q string, args ...any) *sql.Row {
	return t.conn.QueryRowContext(t.ctx, q, args...)
}

func (t *immediateTx) Exec(q string, args ...any) (sql.Result, error) {
	return t.conn.ExecContext(t.ctx, q, args...)
}

func (t *immediateTx) Commit() error {
	if t.done {
		return nil
	}
	t.done = true
	_, err := t.conn.ExecContext(t.ctx, "COMMIT")
	cErr := t.conn.Close()
	if err != nil {
		return err
	}
	return cErr
}

func (t *immediateTx) Rollback(ctx context.Context) {
	if t.done {
		return
	}
	t.done = true
	_, _ = t.conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
	_ = t.conn.Close()
}

// NotifyWorker wakes any active long-poll worker waiters for device.
func (h *Hub) NotifyWorker(device string) {
	h.workerWaitMu.Lock()
	chans := h.workerWaiters[device]
	delete(h.workerWaiters, device)
	h.workerWaitMu.Unlock()
	for _, ch := range chans {
		close(ch)
	}
}

// NotifyAllWorkers wakes all active worker long-poll waiters.
func (h *Hub) NotifyAllWorkers() {
	h.workerWaitMu.Lock()
	all := h.workerWaiters
	h.workerWaiters = map[string][]chan struct{}{}
	h.workerWaitMu.Unlock()
	for _, chans := range all {
		for _, ch := range chans {
			close(ch)
		}
	}
}

func (h *Hub) registerWorkerWaiter(device string) chan struct{} {
	ch := make(chan struct{})
	h.workerWaitMu.Lock()
	h.workerWaiters[device] = append(h.workerWaiters[device], ch)
	h.workerWaitMu.Unlock()
	return ch
}

func (h *Hub) unregisterWorkerWaiter(device string, target chan struct{}) {
	h.workerWaitMu.Lock()
	defer h.workerWaitMu.Unlock()
	list := h.workerWaiters[device]
	for i, ch := range list {
		if ch == target {
			h.workerWaiters[device] = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(h.workerWaiters[device]) == 0 {
		delete(h.workerWaiters, device)
	}
}

// EnqueueJobContext inserts a job deduplicated by dedupe_key and active/launched message_key.
// Returns (true, insertedJob, nil) on insert, or (false, existingJob, nil) when a matching job already exists.
func (h *Hub) EnqueueJobContext(ctx context.Context, job Job) (bool, Job, error) {
	now := registry.NowISO()
	job.ID = cmp.Or(job.ID, newJobID())
	job.Source = cmp.Or(strings.TrimSpace(job.Source), "api")
	job.Action = cmp.Or(strings.TrimSpace(job.Action), "spawn")
	job.Status = cmp.Or(job.Status, "queued")
	job.CreatedAt = cmp.Or(job.CreatedAt, now)
	job.UpdatedAt = cmp.Or(job.UpdatedAt, now)
	useTmuxInt := 0
	if job.UseTmux {
		useTmuxInt = 1
	}

	inserted, resJob, err := h.enqueueJobTx(ctx, job, useTmuxInt)
	if err != nil || !inserted {
		return false, resJob, err
	}
	h.NotifyWorker(resJob.TargetDevice)
	return true, resJob, nil
}

func (h *Hub) enqueueJobTx(ctx context.Context, job Job, useTmuxInt int) (bool, Job, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	tx, err := h.beginImmediateLocked(ctx)
	if err != nil {
		return false, Job{}, err
	}
	defer tx.Rollback(ctx)

	if job.DedupeKey != "" {
		existing, err := scanJobRow(tx.QueryRow(`SELECT `+jobSelectCols+` FROM agent_jobs WHERE dedupe_key = ?`, job.DedupeKey))
		if err == nil {
			return false, existing, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, Job{}, err
		}
	}

	if job.MessageKey != "" {
		existingMsg, mErr := scanJobRow(tx.QueryRow(
			`SELECT `+jobSelectCols+` FROM agent_jobs
			 WHERE message_key = ? AND status IN ('queued', 'claimed', 'launched')
			 ORDER BY created_at ASC, rowid ASC LIMIT 1`,
			job.MessageKey,
		))
		if mErr == nil {
			return false, existingMsg, nil
		}
		if !errors.Is(mErr, sql.ErrNoRows) {
			return false, Job{}, mErr
		}
	}

	metaJSON := marshalJobMeta(job.Meta)
	if _, err := tx.Exec(
		`INSERT INTO agent_jobs(
			id, source, action, dedupe_key, message_key, requested_by,
			target_device, repo_path, use_tmux, policy, model, harness, session_name, prompt, meta_json,
			status, attempt_count, claimed_by, claimed_at, lease_expires_at, receipt_id, backend, raw_session_id, error,
			created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', '', '', '', '', '', '', ?, ?)`,
		job.ID, job.Source, job.Action, job.DedupeKey, job.MessageKey, job.RequestedBy,
		job.TargetDevice, job.RepoPath, useTmuxInt, job.Policy, job.Model, job.Harness, job.SessionName, job.Prompt, metaJSON,
		job.Status, job.CreatedAt, job.UpdatedAt,
	); err != nil {
		return false, Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return false, Job{}, err
	}
	return true, job, nil
}

// MigrateLegacyJob inserts a historical Slacker job row if its ID/dedupe_key does not already exist.
func (h *Hub) MigrateLegacyJob(job Job) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	useTmuxInt := 0
	if job.UseTmux {
		useTmuxInt = 1
	}
	_, err := h.db.Exec(
		`INSERT OR IGNORE INTO agent_jobs(
			id, source, action, dedupe_key, message_key, requested_by,
			target_device, repo_path, use_tmux, policy, model, harness, session_name, prompt, meta_json,
			status, attempt_count, claimed_by, claimed_at, lease_expires_at, receipt_id, backend, raw_session_id, error,
			created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		job.ID, cmp.Or(job.Source, "api"), cmp.Or(job.Action, "spawn"), job.DedupeKey, job.MessageKey, job.RequestedBy,
		job.TargetDevice, job.RepoPath, useTmuxInt, job.Policy, job.Model, job.Harness, job.SessionName, job.Prompt, marshalJobMeta(job.Meta),
		cmp.Or(job.Status, "queued"), job.AttemptCount, job.ClaimedBy, job.ClaimedAt, job.LeaseExpiresAt, job.ReceiptID, job.Backend, job.RawSessionID, job.Error,
		job.CreatedAt, job.UpdatedAt,
	)
	return err
}

func (h *Hub) claimNextJobCtx(ctx context.Context, device string, lease time.Duration) (*Job, error) {
	if lease <= 0 {
		lease = 90 * time.Second
	}
	now := registry.NowISO()
	leaseExp := isoAfter(lease)

	h.mu.Lock()
	defer h.mu.Unlock()

	tx, err := h.beginImmediateLocked(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	row := tx.QueryRow(
		`SELECT `+jobSelectCols+` FROM agent_jobs
		 WHERE target_device = ?
		   AND (status = 'queued' OR (status = 'claimed' AND lease_expires_at != '' AND lease_expires_at <= ?))
		 ORDER BY created_at ASC, rowid ASC
		 LIMIT 1`,
		device, now,
	)
	j, err := scanJobRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(
		`UPDATE agent_jobs
		 SET status = 'claimed',
		     attempt_count = attempt_count + 1,
		     claimed_by = ?,
		     claimed_at = ?,
		     lease_expires_at = ?,
		     updated_at = ?
		 WHERE id = ?`,
		device, now, leaseExp, now, j.ID,
	); err != nil {
		return nil, err
	}
	j.Status = "claimed"
	j.AttemptCount++
	j.ClaimedBy = device
	j.ClaimedAt = now
	j.LeaseExpiresAt = leaseExp
	j.UpdatedAt = now
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &j, nil
}

// WaitForJob records worker presence and blocks until a job for device is available or timeout/ctx expires.
func (h *Hub) WaitForJob(ctx context.Context, device string, timeout, lease time.Duration) (*Job, error) {
	if device == "" {
		return nil, newAgentErr("device is required", 400)
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	_ = h.UpsertWorker(device, 0, true, "")

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		ch := h.registerWorkerWaiter(device)
		job, err := h.claimNextJobCtx(ctx, device, lease)
		if err != nil || job != nil {
			h.unregisterWorkerWaiter(device, ch)
			return job, err
		}
		select {
		case <-ch:
		case <-ticker.C:
			h.unregisterWorkerWaiter(device, ch)
		case <-deadline.C:
			h.unregisterWorkerWaiter(device, ch)
			_ = h.UpsertWorker(device, 0, true, "")
			return nil, nil
		case <-ctx.Done():
			h.unregisterWorkerWaiter(device, ch)
			return nil, ctx.Err()
		}
	}
}

func bindSpawnReceiptWatchLocked(tx *immediateTx, j Job, rawSessionID, now string) {
	if j.Action != "spawn" || strings.TrimSpace(rawSessionID) == "" || j.SessionName == "" {
		return
	}
	canonHarness := j.Harness
	if strings.EqualFold(canonHarness, "agy") {
		canonHarness = "antigravity"
	}
	if sid, _, mErr := MakeSessionID(j.TargetDevice, canonHarness, rawSessionID); mErr == nil {
		_, _ = tx.Exec(
			"UPDATE agent_watches SET target_session = ?, updated_at = ? "+
				"WHERE target_session = '' AND (target_device = '' OR target_device = ?) AND LOWER(target_name) = LOWER(?)",
			sid, now, j.TargetDevice, j.SessionName,
		)
	}
}

// RecordJobReceipt persists a target Mac worker's execution/reconciliation receipt for a job.
func (h *Hub) RecordJobReceipt(device string, r JobReceipt) (Job, error) {
	return h.RecordJobReceiptContext(context.Background(), device, r)
}

// RecordJobReceiptContext persists a target Mac worker's receipt with caller context.
func (h *Hub) RecordJobReceiptContext(ctx context.Context, device string, r JobReceipt) (Job, error) {
	if r.JobID == "" {
		return Job{}, newAgentErr("job_id is required", 400)
	}
	if r.Status != "launched" && r.Status != "failed" {
		return Job{}, newAgentErr("status must be launched or failed", 400)
	}
	now := registry.NowISO()

	h.mu.Lock()
	defer h.mu.Unlock()

	tx, err := h.beginImmediateLocked(ctx)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback(ctx)

	j, err := scanJobRow(tx.QueryRow(`SELECT `+jobSelectCols+` FROM agent_jobs WHERE id = ?`, r.JobID))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, newAgentErr("job not found", 404)
	}
	if err != nil {
		return Job{}, err
	}
	if j.TargetDevice != device {
		return Job{}, newAgentErr(fmt.Sprintf("job %s belongs to %s, not %s", j.ID, j.TargetDevice, device), 403)
	}
	if j.Status == "launched" && r.Status == "launched" {
		return j, nil
	}

	if _, err := tx.Exec(
		`UPDATE agent_jobs
		 SET status = ?, receipt_id = ?, backend = ?, raw_session_id = ?, result_json = ?, error = ?, lease_expires_at = '', updated_at = ?
		 WHERE id = ?`,
		r.Status, r.ReceiptID, r.Backend, r.RawSessionID, r.ResultJSON, r.Error, now, r.JobID,
	); err != nil {
		return Job{}, err
	}
	if r.Status == "launched" {
		bindSpawnReceiptWatchLocked(tx, j, r.RawSessionID, now)
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	j.Status = r.Status
	j.ReceiptID = r.ReceiptID
	j.Backend = r.Backend
	j.RawSessionID = r.RawSessionID
	j.ResultJSON = r.ResultJSON
	j.Error = r.Error
	j.LeaseExpiresAt = ""
	j.UpdatedAt = now
	h.jobSubs.notify(j.ID)
	return j, nil
}

// WaitForJobResult blocks until jobID reaches a terminal state (launched, failed, cancelled) or timeout/ctx expires.
func (h *Hub) WaitForJobResult(ctx context.Context, jobID string, timeout time.Duration) (Job, bool, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		h.mu.Lock()
		if err := h.checkOpenLocked(); err != nil {
			h.mu.Unlock()
			return Job{}, false, err
		}
		j, err := scanJobRow(h.db.QueryRow(`SELECT `+jobSelectCols+` FROM agent_jobs WHERE id = ?`, jobID))
		if errors.Is(err, sql.ErrNoRows) {
			h.mu.Unlock()
			return Job{}, false, newAgentErr("job not found", 404)
		}
		if err != nil {
			h.mu.Unlock()
			return Job{}, false, err
		}
		if j.Status == "launched" || j.Status == "failed" || j.Status == "cancelled" {
			h.mu.Unlock()
			return j, true, nil
		}
		ch := h.jobSubs.subscribe(jobID)
		doneCh := h.doneCh
		h.mu.Unlock()

		select {
		case <-ch:
		case <-timer.C:
			h.mu.Lock()
			h.jobSubs.unsubscribe(jobID, ch)
			h.mu.Unlock()
			return j, false, nil
		case <-ctx.Done():
			h.mu.Lock()
			h.jobSubs.unsubscribe(jobID, ch)
			h.mu.Unlock()
			return Job{}, false, ctx.Err()
		case <-doneCh:
			h.mu.Lock()
			h.jobSubs.unsubscribe(jobID, ch)
			h.mu.Unlock()
			return Job{}, false, newAgentErr("agent hub closed", 503)
		}
		h.mu.Lock()
		h.jobSubs.unsubscribe(jobID, ch)
		h.mu.Unlock()
	}
}

// DeleteJob removes one job row by ID (used to clean up transient RPC jobs like transcript fetches).
func (h *Hub) DeleteJob(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	_, err := h.db.Exec(`DELETE FROM agent_jobs WHERE id = ?`, id)
	return err
}

// GetJob returns one job by id, or nil if absent.
func (h *Hub) GetJob(id string) (*Job, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	j, err := scanJobRow(h.db.QueryRow(`SELECT `+jobSelectCols+` FROM agent_jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// ListJobs returns recent jobs filtered optionally by device, status, and source.
func (h *Hub) ListJobs(device, status, source string, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 500)
	where := []string{"action != 'transcript'"}
	var args []any
	if device != "" {
		where = append(where, "target_device = ?")
		args = append(args, device)
	}
	if status != "" {
		where = append(where, "status = ?")
		args = append(args, status)
	}
	if source != "" {
		where = append(where, "source = ?")
		args = append(args, source)
	}
	q := `SELECT ` + jobSelectCols + ` FROM agent_jobs`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY created_at DESC, rowid DESC LIMIT ?`
	args = append(args, limit)

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	rows, err := h.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Job{}
	for rows.Next() {
		j, err := scanJobRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// RetryJob resets a failed, cancelled, or claimed job back to queued and wakes target device waiters.
func (h *Hub) RetryJob(id string) (Job, error) {
	now := registry.NowISO()
	var retried Job

	err := func() error {
		h.mu.Lock()
		defer h.mu.Unlock()

		tx, err := h.beginImmediateLocked(context.Background())
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())

		cur, err := scanJobRow(tx.QueryRow(`SELECT `+jobSelectCols+` FROM agent_jobs WHERE id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return newAgentErr("job not found", 404)
		}
		if err != nil {
			return err
		}
		if cur.Status != "failed" && cur.Status != "cancelled" && cur.Status != "claimed" {
			return newAgentErr(fmt.Sprintf("job %s is %s and cannot be retried", id, cur.Status), 409)
		}
		if cur.MessageKey != "" {
			var otherID string
			oErr := tx.QueryRow(
				`SELECT id FROM agent_jobs
				 WHERE id != ? AND message_key = ? AND status IN ('queued', 'claimed', 'launched')
				 LIMIT 1`,
				cur.ID, cur.MessageKey,
			).Scan(&otherID)
			if oErr == nil {
				return newAgentErr(fmt.Sprintf("message already has an active or launched job %s", otherID), 409)
			}
			if !errors.Is(oErr, sql.ErrNoRows) {
				return oErr
			}
		}

		res, err := tx.Exec(
			`UPDATE agent_jobs
			 SET status = 'queued', claimed_by = '', claimed_at = '', lease_expires_at = '', error = '', updated_at = ?
			 WHERE id = ? AND status IN ('failed', 'cancelled', 'claimed')`,
			now, id,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return newAgentErr(fmt.Sprintf("job %s is %s and cannot be retried", id, cur.Status), 409)
		}
		j, gErr := scanJobRow(tx.QueryRow(`SELECT `+jobSelectCols+` FROM agent_jobs WHERE id = ?`, id))
		if gErr != nil {
			return gErr
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		retried = j
		return nil
	}()
	if err != nil {
		return Job{}, err
	}
	h.NotifyWorker(retried.TargetDevice)
	return retried, nil
}

// CancelJob marks a queued or claimed job as cancelled.
func (h *Hub) CancelJob(id string) (Job, error) {
	now := registry.NowISO()
	h.mu.Lock()
	defer h.mu.Unlock()

	tx, err := h.beginImmediateLocked(context.Background())
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback(context.Background())

	res, err := tx.Exec(
		`UPDATE agent_jobs
		 SET status = 'cancelled', lease_expires_at = '', updated_at = ?
		 WHERE id = ? AND status IN ('queued', 'claimed')`,
		now, id,
	)
	if err != nil {
		return Job{}, err
	}
	n, _ := res.RowsAffected()
	j, gErr := scanJobRow(tx.QueryRow(`SELECT `+jobSelectCols+` FROM agent_jobs WHERE id = ?`, id))
	if errors.Is(gErr, sql.ErrNoRows) {
		return Job{}, newAgentErr("job not found", 404)
	}
	if gErr != nil {
		return Job{}, gErr
	}
	if n == 0 {
		return Job{}, newAgentErr(fmt.Sprintf("job %s is %s and cannot be cancelled", id, j.Status), 409)
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	return j, nil
}

// JobCounts returns counts grouped by status, optionally filtered by source.
func (h *Hub) JobCounts(source string) (map[string]int, error) {
	counts := map[string]int{
		"total":     0,
		"queued":    0,
		"claimed":   0,
		"launched":  0,
		"failed":    0,
		"cancelled": 0,
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	var rows *sql.Rows
	var err error
	if source != "" {
		rows, err = h.db.Query(`SELECT status, COUNT(*) FROM agent_jobs WHERE action != 'transcript' AND source = ? GROUP BY status`, source)
	} else {
		rows, err = h.db.Query(`SELECT status, COUNT(*) FROM agent_jobs WHERE action != 'transcript' GROUP BY status`)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		counts[st] = n
		counts["total"] += n
	}
	return counts, rows.Err()
}

// PendingJobCounts returns the count of queued or claimed jobs per target device.
func (h *Hub) PendingJobCounts() (map[string]int, error) {
	counts := map[string]int{}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	rows, err := h.db.Query(
		`SELECT target_device, COUNT(*) FROM agent_jobs WHERE action != 'transcript' AND status IN ('queued', 'claimed') GROUP BY target_device`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var dev string
		var n int
		if err := rows.Scan(&dev, &n); err != nil {
			return nil, err
		}
		counts[dev] = n
	}
	return counts, rows.Err()
}

// CleanupJobs deletes terminal jobs older than olderThan (or all terminal if allTerminal is true)
// and stale worker heartbeats. Queued and claimed jobs are never deleted.
func (h *Hub) CleanupJobs(olderThan time.Duration, allTerminal bool) (int64, int64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return 0, 0, err
	}

	var jobRes sql.Result
	var err error
	if allTerminal || olderThan <= 0 {
		jobRes, err = h.db.Exec(`DELETE FROM agent_jobs WHERE status IN ('launched', 'failed', 'cancelled')`)
	} else {
		cutoff := time.Now().UTC().Add(-olderThan).Truncate(time.Second).Format("2006-01-02T15:04:05+00:00")
		jobRes, err = h.db.Exec(
			`DELETE FROM agent_jobs WHERE status IN ('launched', 'failed', 'cancelled') AND updated_at <= ?`,
			cutoff,
		)
	}
	if err != nil {
		return 0, 0, err
	}
	prunedJobs, _ := jobRes.RowsAffected()

	var prunedWorkers int64
	if olderThan > 0 {
		cutoff := time.Now().UTC().Add(-olderThan).Truncate(time.Second).Format("2006-01-02T15:04:05+00:00")
		wRes, wErr := h.db.Exec(`DELETE FROM agent_workers WHERE updated_at <= ?`, cutoff)
		if wErr != nil {
			return prunedJobs, 0, wErr
		}
		prunedWorkers, _ = wRes.RowsAffected()
	}
	return prunedJobs, prunedWorkers, nil
}

// UpsertWorker records a target Mac worker poll heartbeat in agent_workers.
func (h *Hub) UpsertWorker(device string, pid int, connected bool, lastErr string) error {
	now := registry.NowISO()
	connInt := 0
	if connected {
		connInt = 1
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	_, err := h.db.Exec(
		`INSERT INTO agent_workers(device, pid, connected, last_poll_at, last_error, updated_at)
		 VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(device) DO UPDATE SET
		   pid = CASE WHEN excluded.pid > 0 THEN excluded.pid ELSE agent_workers.pid END,
		   connected = excluded.connected,
		   last_poll_at = excluded.last_poll_at,
		   last_error = excluded.last_error,
		   updated_at = excluded.updated_at`,
		device, pid, connInt, now, lastErr, now,
	)
	return err
}

// MigrateLegacyWorker inserts a historical worker status row preserving its last_poll_at/updated_at timestamps.
func (h *Hub) MigrateLegacyWorker(w WorkerStatus) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	connInt := 0
	if w.Connected {
		connInt = 1
	}
	_, err := h.db.Exec(
		`INSERT OR IGNORE INTO agent_workers(device, pid, connected, last_poll_at, last_error, updated_at)
		 VALUES(?, ?, ?, ?, ?, ?)`,
		w.Device, w.PID, connInt, w.LastPollAt, w.LastError, cmp.Or(w.UpdatedAt, w.LastPollAt, registry.NowISO()),
	)
	return err
}

func isWorkerStatusOnline(connected bool, lastPoll, updatedAt string, now time.Time, window time.Duration) bool {
	if !connected {
		return false
	}
	rawTS := cmp.Or(lastPoll, updatedAt)
	if rawTS == "" {
		return false
	}
	ts, err := time.Parse(time.RFC3339, rawTS)
	if err != nil {
		return false
	}
	return now.UTC().Sub(ts.UTC()) <= window
}

// ListWorkers returns all recorded device workers ordered by device name.
func (h *Hub) ListWorkers() ([]WorkerStatus, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	rows, err := h.db.Query(
		`SELECT device, pid, connected, last_poll_at, last_error, updated_at
		 FROM agent_workers ORDER BY device ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	now := time.Now()
	out := []WorkerStatus{}
	for rows.Next() {
		var w WorkerStatus
		var conn int
		if err := rows.Scan(&w.Device, &w.PID, &conn, &w.LastPollAt, &w.LastError, &w.UpdatedAt); err != nil {
			return nil, err
		}
		w.Connected = conn != 0
		w.Online = isWorkerStatusOnline(w.Connected, w.LastPollAt, w.UpdatedAt, now, WorkerOnlineWindow)
		out = append(out, w)
	}
	return out, rows.Err()
}

// OnlineWorkers returns devices whose agent worker reported connected within window of now.
func (h *Hub) OnlineWorkers(now time.Time, window time.Duration) (map[string]bool, error) {
	online := map[string]bool{}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	rows, err := h.db.Query(
		`SELECT device, last_poll_at, updated_at FROM agent_workers WHERE connected = 1`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var dev, lastPoll, updatedAt string
		if err := rows.Scan(&dev, &lastPoll, &updatedAt); err != nil {
			return nil, err
		}
		if isWorkerStatusOnline(true, lastPoll, updatedAt, now, window) {
			online[dev] = true
		}
	}
	return online, rows.Err()
}

// GetLastDevice returns the last dispatched target device for scope, or empty if unset.
func (h *Hub) GetLastDevice(scope string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return "", err
	}
	var dev string
	err := h.db.QueryRow(`SELECT last_device FROM agent_dispatch_state WHERE scope = ?`, scope).Scan(&dev)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return dev, err
}

// SetLastDevice persists the last dispatched target device for scope.
func (h *Hub) SetLastDevice(scope, device string) error {
	now := registry.NowISO()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	_, err := h.db.Exec(
		`INSERT INTO agent_dispatch_state(scope, last_device, updated_at)
		 VALUES(?, ?, ?)
		 ON CONFLICT(scope) DO UPDATE SET
		   last_device = excluded.last_device,
		   updated_at = excluded.updated_at`,
		scope, device, now,
	)
	return err
}
