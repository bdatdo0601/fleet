// Package worker implements the pull-based per-Mac agent task worker.
package worker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/transcript"
	"github.com/bdatdo0601/fleet/internal/usage"
)

const receiptTTL = 24 * time.Hour

var (
	safeReceiptIDRE = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
	pidLockMu       sync.Mutex
)

// LocalReceipt persists worker-side launch state for crash/restart reconciliation.
type LocalReceipt struct {
	JobID        string `json:"job_id"`
	ReceiptID    string `json:"receipt_id"`
	AttemptCount int    `json:"attempt_count,omitempty"`
	SessionName  string `json:"session_name"`
	RawSessionID string `json:"raw_session_id,omitempty"`
	Harness      string `json:"harness"`
	Backend      string `json:"backend"`
	Status       string `json:"status"`
	ResultJSON   string `json:"result_json,omitempty"`
	Error        string `json:"error,omitempty"`
	Acked        bool   `json:"acked"`
	CreatedAt    string `json:"created_at"`
}

// Opts configures RunWorker.
type Opts struct {
	APIURL           string
	LocalStateDir    string
	PollTimeout      float64
	UseRex           bool
	UseTmux          bool
	Policy           session.Policy
	Once             bool
	RefreshShellPath bool
	Stderr           io.Writer
	Stdout           io.Writer
	SessionExists    func(harness, name string) (bool, string)
	LaunchFn         func(job agents.Job, useTmux bool, stdout, stderr io.Writer) (string, error)
	KillFn           func(job agents.Job, stdout, stderr io.Writer) (string, error)
	TranscriptFn     func(req agents.TranscriptRequest) (agents.TranscriptResult, error)
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func acquirePIDLock(path, role string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	pidLockMu.Lock()
	defer pidLockMu.Unlock()

	guardPath := path + ".guard"
	guardFile, err := os.OpenFile(guardPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = guardFile.Close() }()
	if err := syscall.Flock(int(guardFile.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(guardFile.Fd()), syscall.LOCK_UN) }()

	for range 2 {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			if errors.Is(rErr, os.ErrNotExist) {
				continue
			}
			return err
		}
		pid, pErr := strconv.Atoi(strings.TrimSpace(string(raw)))
		if pErr == nil && pid != os.Getpid() && pidAlive(pid) {
			return fmt.Errorf("another %s is already running (pid %d)", role, pid)
		}
		_ = os.Remove(path)
	}
	return fmt.Errorf("could not acquire %s lock %s", role, path)
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func expandHomePath(p string) (string, error) {
	if p == "~" {
		return os.UserHomeDir()
	}
	if strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}

func defaultLaunchJob(job agents.Job, useTmux bool, stdout, stderr io.Writer) (string, error) {
	return launchJobWithRex(job, false, useTmux, stdout, stderr)
}

func defaultLaunchJobRex(job agents.Job, useTmux bool, stdout, stderr io.Writer) (string, error) {
	return launchJobWithRex(job, true, useTmux, stdout, stderr)
}

func launchJobWithRex(job agents.Job, useRex, useTmux bool, stdout, stderr io.Writer) (string, error) {
	dir, err := expandHomePath(job.RepoPath)
	if err != nil {
		return "", err
	}
	pol, err := session.ParsePolicy(job.Policy, session.PolicyAuto)
	if err != nil {
		pol = session.PolicyAuto
	}
	effectiveTmux := useTmux || job.UseTmux
	effectiveRex := useRex && !effectiveTmux
	return session.Start(session.StartOpts{
		Harness:   job.Harness,
		Name:      job.SessionName,
		Directory: dir,
		UseRex:    effectiveRex,
		UseTmux:   effectiveTmux,
		Model:     job.Model,
		Policy:    pol,
		Prompt:    job.Prompt,
		Stdout:    stdout,
		Stderr:    stderr,
	})
}

func defaultKillJob(job agents.Job, stdout, stderr io.Writer) (string, error) {
	switch job.Action {
	case "kill":
		var target session.KillTarget
		if strings.TrimSpace(job.Prompt) == "" || json.Unmarshal([]byte(job.Prompt), &target) != nil {
			target = session.KillTarget{Harness: job.Harness, Name: job.SessionName}
		}
		if target.Harness == "" {
			target.Harness = job.Harness
		}
		return "kill", session.KillAgent(target, stdout, stderr)
	case "kill-all":
		var targets []session.KillTarget
		if strings.TrimSpace(job.Prompt) != "" {
			_ = json.Unmarshal([]byte(job.Prompt), &targets)
		}
		return "kill-all", session.KillAllAgents(job.Harness, targets, stdout, stderr)
	default:
		return "", fmt.Errorf("unsupported kill action %q", job.Action)
	}
}

func receiptsDir(localStateDir string) string {
	return filepath.Join(localStateDir, "receipts")
}

func sanitizeReceiptJobID(jobID string) string {
	s := safeReceiptIDRE.ReplaceAllString(strings.TrimSpace(jobID), "_")
	s = strings.Trim(s, "._-")
	if s == "" {
		return "job"
	}
	return s
}

func receiptPath(localStateDir, jobID string) string {
	return filepath.Join(receiptsDir(localStateDir), sanitizeReceiptJobID(jobID)+".json")
}

func loadLocalReceipt(path string) (LocalReceipt, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return LocalReceipt{}, false
	}
	var r LocalReceipt
	if json.Unmarshal(raw, &r) != nil {
		return LocalReceipt{}, false
	}
	return r, r.JobID != ""
}

func saveLocalReceipt(path string, r LocalReceipt) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	_, err = paths.WriteFileAtomic(path, append(b, '\n'), 0o600, nil, nil)
	return err
}

func postReceipt(ctx context.Context, api string, r LocalReceipt) error {
	return client.CallContext(ctx, api, http.MethodPost, "/v1/agents/worker/receipt", agents.JobReceipt{
		JobID:        r.JobID,
		ReceiptID:    r.ReceiptID,
		SessionName:  r.SessionName,
		RawSessionID: r.RawSessionID,
		Backend:      r.Backend,
		Status:       r.Status,
		ResultJSON:   r.ResultJSON,
		Error:        r.Error,
	}, 15*time.Second, nil, nil)
}

func receiptExpired(ent os.DirEntry, r LocalReceipt, now time.Time) bool {
	if ts, err := time.Parse(time.RFC3339, r.CreatedAt); err == nil {
		return now.Sub(ts) > receiptTTL
	}
	if fi, err := ent.Info(); err == nil {
		return now.Sub(fi.ModTime()) > receiptTTL
	}
	return false
}

func replayPendingReceipts(ctx context.Context, api, localStateDir string, stderr io.Writer) {
	dir := receiptsDir(localStateDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := time.Now()
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		p := filepath.Join(dir, ent.Name())
		r, ok := loadLocalReceipt(p)
		if !ok {
			continue
		}
		if r.Acked {
			if receiptExpired(ent, r, now) {
				_ = os.Remove(p)
			}
			continue
		}
		if err := postReceipt(ctx, api, r); err != nil {
			_, _ = fmt.Fprintf(stderr, "agent worker receipt replay failed for %s: %v\n", r.JobID, err)
			continue
		}
		r.Acked = true
		_ = saveLocalReceipt(p, r)
	}
}

func shouldShortCircuitReceipt(existing LocalReceipt, job agents.Job) bool {
	if existing.Status == "launched" {
		return true
	}
	return existing.Status == "failed" && existing.AttemptCount >= job.AttemptCount
}

func processKillJob(ctx context.Context, api, rPath string, job agents.Job, rec LocalReceipt, opts Opts) error {
	killFn := opts.KillFn
	if killFn == nil {
		killFn = defaultKillJob
	}
	backend, err := killFn(job, opts.Stdout, opts.Stderr)
	if err != nil {
		rec.Status = "failed"
		rec.Error = err.Error()
	} else {
		rec.Status = "launched"
		rec.Backend = cmp.Or(backend, job.Action)
	}
	if err := saveLocalReceipt(rPath, rec); err != nil {
		return err
	}
	if err := postReceipt(ctx, api, rec); err != nil {
		return err
	}
	rec.Acked = true
	return saveLocalReceipt(rPath, rec)
}

func processTranscriptJob(ctx context.Context, api string, job agents.Job, rec LocalReceipt, opts Opts) error {
	var req agents.TranscriptRequest
	if err := json.Unmarshal([]byte(job.Prompt), &req); err != nil {
		rec.Status = "failed"
		rec.Error = fmt.Sprintf("invalid transcript request payload: %v", err)
		return postReceipt(ctx, api, rec)
	}
	if req.Harness == "" {
		req.Harness = job.Harness
	}
	readFn := opts.TranscriptFn
	if readFn == nil {
		readFn = transcript.ReadFull
	}
	res, err := readFn(req)
	if err != nil {
		rec.Status = "failed"
		rec.Error = err.Error()
		return postReceipt(ctx, api, rec)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		rec.Status = "failed"
		rec.Error = err.Error()
		return postReceipt(ctx, api, rec)
	}
	rec.Status = "launched"
	rec.Backend = "transcript"
	rec.ResultJSON = string(raw)
	return postReceipt(ctx, api, rec)
}

func processJob(ctx context.Context, api, localStateDir string, job agents.Job, opts Opts) error {
	if job.Action == "transcript" {
		rec := LocalReceipt{
			JobID:        job.ID,
			ReceiptID:    fmt.Sprintf("rcpt-%s-%d", job.ID, time.Now().UnixNano()),
			AttemptCount: job.AttemptCount,
			SessionName:  job.SessionName,
			Harness:      job.Harness,
			CreatedAt:    registry.NowISO(),
		}
		return processTranscriptJob(ctx, api, job, rec, opts)
	}
	rPath := receiptPath(localStateDir, job.ID)
	if existing, ok := loadLocalReceipt(rPath); ok && shouldShortCircuitReceipt(existing, job) {
		if !existing.Acked {
			if err := postReceipt(ctx, api, existing); err != nil {
				return err
			}
			existing.Acked = true
			_ = saveLocalReceipt(rPath, existing)
		}
		return nil
	}

	rec := LocalReceipt{
		JobID:        job.ID,
		ReceiptID:    fmt.Sprintf("rcpt-%s-%d", job.ID, time.Now().UnixNano()),
		AttemptCount: job.AttemptCount,
		SessionName:  job.SessionName,
		Harness:      job.Harness,
		CreatedAt:    registry.NowISO(),
	}

	if job.Action == "kill" || job.Action == "kill-all" {
		return processKillJob(ctx, api, rPath, job, rec, opts)
	}
	if job.Action != "" && job.Action != "spawn" {
		rec.Status = "failed"
		rec.Error = fmt.Sprintf("unsupported worker job action %q", job.Action)
		return postReceipt(ctx, api, rec)
	}

	existsFn := opts.SessionExists
	if existsFn == nil {
		existsFn = session.SessionExists
	}
	launchFn := opts.LaunchFn
	if launchFn == nil {
		if opts.UseRex {
			launchFn = defaultLaunchJobRex
		} else {
			launchFn = defaultLaunchJob
		}
	}

	if exists, backend := existsFn(job.Harness, job.SessionName); exists {
		if job.Source == "slack" || job.AttemptCount > 1 {
			rec.Status = "launched"
			rec.Backend = cmp.Or(backend, "existing")
		} else {
			rec.Status = "failed"
			rec.Error = fmt.Sprintf("session %q (%s) already exists (%s); choose a different name or kill the existing session first", job.SessionName, job.Harness, cmp.Or(backend, "active"))
		}
	} else {
		if job.Policy == "" && opts.Policy != "" {
			job.Policy = string(opts.Policy)
		}
		if opts.RefreshShellPath {
			paths.RefreshProcessPathFromLoginShell(ctx)
		}
		backend, err := launchFn(job, opts.UseTmux, opts.Stdout, opts.Stderr)
		if err != nil {
			rec.Status = "failed"
			rec.Error = err.Error()
		} else {
			rec.Status = "launched"
			rec.Backend = backend
		}
	}
	if rec.Status == "launched" && rec.Backend == "app" && rec.RawSessionID == "" {
		rec.RawSessionID = session.AppSessionConversationID(job.Harness, job.SessionName)
	}

	if err := saveLocalReceipt(rPath, rec); err != nil {
		return err
	}
	if err := postReceipt(ctx, api, rec); err != nil {
		return err
	}
	rec.Acked = true
	return saveLocalReceipt(rPath, rec)
}

// RunWorker runs the target Mac pull worker over Fleet's Nebula API as the logged-in user.
func RunWorker(ctx context.Context, opts Opts) error {
	api, err := client.ResolveAPI(opts.APIURL)
	if err != nil {
		return err
	}
	localDir := cmp.Or(opts.LocalStateDir, paths.AgentWorkerLocalStateDir())
	stdout := cmp.Or(opts.Stdout, io.Writer(os.Stdout))
	stderr := cmp.Or(opts.Stderr, io.Writer(os.Stderr))
	opts.Stdout = stdout
	opts.Stderr = stderr

	lockPath := filepath.Join(localDir, "worker.lock")
	if err := acquirePIDLock(lockPath, "agent worker"); err != nil {
		return err
	}
	defer func() { _ = os.Remove(lockPath) }()

	if opts.RefreshShellPath {
		paths.RefreshProcessPathFromLoginShell(ctx)
	}

	pollTimeout := opts.PollTimeout
	if pollTimeout <= 0 {
		pollTimeout = 30.0
	}
	if pollTimeout > 55.0 {
		pollTimeout = 55.0
	}
	if opts.Once && opts.PollTimeout == 0 {
		pollTimeout = 0.2
	}

	if !opts.Once && opts.LaunchFn == nil && os.Getenv("FLEET_DISABLE_USAGE_REPORTER") != "1" {
		usage.StartPeriodicReporter(ctx, 10*time.Minute, api)
	}

	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		replayPendingReceipts(ctx, api, localDir, stderr)

		var pollResp struct {
			Job *agents.Job `json:"job"`
		}
		callTimeout := time.Duration((pollTimeout+15.0)*float64(time.Second)) + 5*time.Second
		if err := client.CallContext(ctx, api, http.MethodPost, "/v1/agents/worker/poll", map[string]any{
			"timeout": pollTimeout,
		}, callTimeout, nil, &pollResp); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			_, _ = fmt.Fprintf(stderr, "agent worker poll error: %v\n", err)
			if opts.Once {
				return err
			}
			if !sleepContext(ctx, backoff) {
				return nil
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = 2 * time.Second
		if pollResp.Job != nil {
			if err := processJob(ctx, api, localDir, *pollResp.Job, opts); err != nil {
				_, _ = fmt.Fprintf(stderr, "agent worker job %s error: %v\n", pollResp.Job.ID, err)
			}
		}
		if opts.Once {
			return nil
		}
	}
}
