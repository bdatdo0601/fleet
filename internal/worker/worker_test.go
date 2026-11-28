package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/session"
)

func openTestHubAndWorkerServer(t *testing.T, devFn func() string) (*agents.Hub, *httptest.Server) {
	t.Helper()
	hub, err := agents.Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dev := "laptop"
		if devFn != nil {
			dev = devFn()
		}
		switch r.URL.Path {
		case "/v1/agents/worker/poll":
			var req struct {
				Timeout float64 `json:"timeout"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			j, err := hub.WaitForJob(r.Context(), dev, time.Duration(req.Timeout*float64(time.Second)), 90*time.Second)
			if err != nil && !errors.Is(err, context.Canceled) {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"job": j, "device": dev})
		case "/v1/agents/worker/receipt":
			var rec agents.JobReceipt
			_ = json.NewDecoder(r.Body).Decode(&rec)
			j, err := hub.RecordJobReceiptContext(r.Context(), dev, rec)
			if err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"job": j})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return hub, srv
}

func TestWorkerCrossDeviceRoutingSleepingMacRecoveryAndReplay(t *testing.T) {
	mu := sync.Mutex{}
	activeDev := "office"
	hub, srv := openTestHubAndWorkerServer(t, func() string {
		mu.Lock()
		defer mu.Unlock()
		return activeDev
	})
	tmp := t.TempDir()

	_, laptopJob, err := hub.EnqueueJobContext(context.Background(), agents.Job{
		Source: "slack", DedupeKey: "EvLap", MessageKey: "slack:default:C1:100.1",
		TargetDevice: "laptop", RepoPath: tmp, Harness: "claude", SessionName: "slack-c1-100-1", Prompt: "Laptop task",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, officeJob, err := hub.EnqueueJobContext(context.Background(), agents.Job{
		Source: "slack", DedupeKey: "EvOff", MessageKey: "slack:default:C2:200.1",
		TargetDevice: "office", RepoPath: tmp, Harness: "agy", SessionName: "slack-c2-200-1", Prompt: "Office task",
	})
	if err != nil {
		t.Fatal(err)
	}

	officeDir := filepath.Join(tmp, "office-state")
	var launched []string
	if err := RunWorker(context.Background(), Opts{
		APIURL:        srv.URL,
		LocalStateDir: officeDir,
		Once:          true,
		SessionExists: func(string, string) (bool, string) { return false, "" },
		LaunchFn: func(job agents.Job, _ bool, _, _ io.Writer) (string, error) {
			launched = append(launched, job.TargetDevice+":"+job.SessionName)
			return "tmux", nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(launched, []string{"office:slack-c2-200-1"}) {
		t.Fatalf("expected office to pull only office job, got %v", launched)
	}
	gotLap, _ := hub.GetJob(laptopJob.ID)
	gotOff, _ := hub.GetJob(officeJob.ID)
	if gotLap.Status != "queued" || gotOff.Status != "launched" {
		t.Fatalf("unexpected statuses: laptop=%s office=%s", gotLap.Status, gotOff.Status)
	}

	// Interrupted Slack launch on laptop: existing session reconciles idempotently without re-launching.
	mu.Lock()
	activeDev = "laptop"
	mu.Unlock()
	laptopDir := filepath.Join(tmp, "laptop-state")
	reLaunchCount := 0
	if err := RunWorker(context.Background(), Opts{
		APIURL:        srv.URL,
		LocalStateDir: laptopDir,
		Once:          true,
		SessionExists: func(harness, name string) (bool, string) {
			return harness == "claude" && name == "slack-c1-100-1", "tmux"
		},
		LaunchFn: func(agents.Job, bool, io.Writer, io.Writer) (string, error) {
			reLaunchCount++
			return "tmux", nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if reLaunchCount != 0 {
		t.Fatalf("expected Slack reconciliation without re-launching existing session, got %d", reLaunchCount)
	}
	gotLap, _ = hub.GetJob(laptopJob.ID)
	if gotLap.Status != "launched" || gotLap.Backend != "tmux" {
		t.Fatalf("expected reconciled laptop job launched, got %+v", gotLap)
	}

	// Simulate crash after saving local receipt (Acked=false) -> replay succeeds on worker restart.
	_, replayJob, _ := hub.EnqueueJobContext(context.Background(), agents.Job{
		Source: "slack", DedupeKey: "EvReplay", TargetDevice: "laptop", RepoPath: tmp,
		Harness: "codex", SessionName: "slack-c3-300-1", Prompt: "Replay task",
	})
	rPath := receiptPath(laptopDir, replayJob.ID)
	if err := saveLocalReceipt(rPath, LocalReceipt{
		JobID: replayJob.ID, ReceiptID: "rcpt-local", SessionName: replayJob.SessionName,
		Harness: "codex", Backend: "rex", Status: "launched", Acked: false, CreatedAt: registry.NowISO(),
	}); err != nil {
		t.Fatal(err)
	}
	replayPendingReceipts(context.Background(), srv.URL, laptopDir, io.Discard)
	gotReplay, _ := hub.GetJob(replayJob.ID)
	if gotReplay.Status != "launched" || gotReplay.ReceiptID != "rcpt-local" {
		t.Fatalf("expected replayed receipt, got %+v", gotReplay)
	}
}

func TestWorkerRejectsDuplicateSessionOnFreshNonSlackSpawn(t *testing.T) {
	hub, srv := openTestHubAndWorkerServer(t, nil)
	tmp := t.TempDir()

	// Fresh UI spawn targeting a name that already exists MUST fail cleanly instead of silently returning "launched".
	_, uiJob, err := hub.EnqueueJobContext(context.Background(), agents.Job{
		Source:       "ui",
		TargetDevice: "laptop",
		RepoPath:     tmp,
		Harness:      "claude",
		SessionName:  "existing-name",
		Prompt:       "fresh spawn",
	})
	if err != nil {
		t.Fatal(err)
	}

	launchCalled := false
	if err := RunWorker(context.Background(), Opts{
		APIURL:        srv.URL,
		LocalStateDir: filepath.Join(tmp, "worker"),
		Once:          true,
		SessionExists: func(harness, name string) (bool, string) {
			return harness == "claude" && name == "existing-name", "rex"
		},
		LaunchFn: func(agents.Job, bool, io.Writer, io.Writer) (string, error) {
			launchCalled = true
			return "rex", nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if launchCalled {
		t.Fatal("expected LaunchFn not called when session already exists")
	}
	got, _ := hub.GetJob(uiJob.ID)
	if got.Status != "failed" || !strings.Contains(got.Error, "already exists") {
		t.Fatalf("expected failed status with 'already exists' error for fresh UI spawn, got %+v", got)
	}

	// Retry of that same UI job (attempt_count > 1) reconciles idempotently if SessionExists becomes true.
	if _, err := hub.RetryJob(uiJob.ID); err != nil {
		t.Fatal(err)
	}
	if err := RunWorker(context.Background(), Opts{
		APIURL:        srv.URL,
		LocalStateDir: filepath.Join(tmp, "worker"),
		Once:          true,
		SessionExists: func(string, string) (bool, string) { return true, "rex" },
		LaunchFn: func(agents.Job, bool, io.Writer, io.Writer) (string, error) {
			return "rex", nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = hub.GetJob(uiJob.ID)
	if got.Status != "launched" || got.Backend != "rex" || got.AttemptCount != 2 {
		t.Fatalf("expected retry attempt=2 to reconcile launched, got %+v", got)
	}
}

func TestWorkerProcessesKillAndKillAllAndAppRawID(t *testing.T) {
	hub, srv := openTestHubAndWorkerServer(t, nil)
	tmp := t.TempDir()

	// App raw session ID propagation on launched receipt.
	xdgState := filepath.Join(tmp, "xdg-state")
	t.Setenv("XDG_STATE_HOME", xdgState)
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "")
	appDir := filepath.Join(xdgState, "fleet-session", "agy", "app")
	_ = os.MkdirAll(appDir, 0o755)
	_ = os.WriteFile(filepath.Join(appDir, "ui-agy-app2.json"), []byte(`{"name":"ui-agy-app2","conversation_id":"conv-uuid-1234"}`), 0o644)

	_, jApp, _ := hub.EnqueueJobContext(context.Background(), agents.Job{
		Source: "ui", TargetDevice: "laptop", RepoPath: tmp, Harness: "agy", SessionName: "ui-agy-app2", Prompt: "run task",
	})
	_, jKill, _ := hub.EnqueueJobContext(context.Background(), agents.Job{
		Source: "ui", Action: "kill", TargetDevice: "laptop", Harness: "codex", SessionName: "s1", Prompt: `{"harness":"codex","name":"s1"}`,
	})
	_, jAll, _ := hub.EnqueueJobContext(context.Background(), agents.Job{
		Source: "ui", Action: "kill-all", TargetDevice: "laptop", Harness: "all", SessionName: "kill-all-all", Prompt: `[]`,
	})

	var killCalls []string
	workerDir := filepath.Join(tmp, "worker-state")
	for range 3 {
		if err := RunWorker(context.Background(), Opts{
			APIURL:        srv.URL,
			LocalStateDir: workerDir,
			Once:          true,
			SessionExists: func(string, string) (bool, string) { return false, "" },
			LaunchFn: func(agents.Job, bool, io.Writer, io.Writer) (string, error) {
				return "app", nil
			},
			KillFn: func(job agents.Job, _, _ io.Writer) (string, error) {
				killCalls = append(killCalls, job.Action+":"+job.Harness+":"+job.SessionName)
				return job.Action, nil
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if gotApp, _ := hub.GetJob(jApp.ID); gotApp.RawSessionID != "conv-uuid-1234" || gotApp.Backend != "app" {
		t.Fatalf("expected raw_session_id=conv-uuid-1234, got %+v", gotApp)
	}
	if !slices.Equal(killCalls, []string{"kill:codex:s1", "kill-all:all:kill-all-all"}) {
		t.Fatalf("unexpected KillFn calls: %v", killCalls)
	}
	gotKill, _ := hub.GetJob(jKill.ID)
	gotAll, _ := hub.GetJob(jAll.ID)
	if gotKill.Status != "launched" || gotKill.Backend != "kill" || gotAll.Status != "launched" || gotAll.Backend != "kill-all" {
		t.Fatalf("unexpected kill receipts: kill=%+v all=%+v", gotKill, gotAll)
	}
}

func TestWorkerReexecutesAfterRetryJobSanitizesReceiptAndRefreshesPath(t *testing.T) {
	home := t.TempDir()
	customBin := filepath.Join(home, "custom-tools", "bin")
	if err := os.MkdirAll(customBin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", "")
	t.Setenv("PATH", paths.StandardPathEnv)
	if _, err := os.Stat("/bin/zsh"); err == nil {
		t.Setenv("SHELL", "/bin/zsh")
		_ = os.WriteFile(filepath.Join(home, ".zshrc"), []byte("export PATH=\""+customBin+":$PATH\"\n"), 0o644)
	} else {
		fakeShell := filepath.Join(home, "fake-shell")
		script := "#!/bin/sh\nprintf '\\n__FLEET_SHELL_PATH_START__" + customBin + ":/usr/bin__FLEET_SHELL_PATH_END__\\n'\n"
		_ = os.WriteFile(fakeShell, []byte(script), 0o755)
		t.Setenv("SHELL", fakeShell)
	}

	hub, srv := openTestHubAndWorkerServer(t, nil)
	_, job, err := hub.EnqueueJobContext(context.Background(), agents.Job{
		Source: "slack", DedupeKey: "EvRetry", TargetDevice: "laptop", RepoPath: home,
		Harness: "claude", SessionName: "slack-c1-99-1", Prompt: "retry me",
	})
	if err != nil {
		t.Fatal(err)
	}

	workerDir := filepath.Join(home, "worker-state")
	attempts := 0
	var launchedPath string
	runOnce := func() error {
		return RunWorker(context.Background(), Opts{
			APIURL:           srv.URL,
			LocalStateDir:    workerDir,
			Once:             true,
			RefreshShellPath: true,
			SessionExists:    func(string, string) (bool, string) { return false, "" },
			LaunchFn: func(agents.Job, bool, io.Writer, io.Writer) (string, error) {
				attempts++
				launchedPath = os.Getenv("PATH")
				if attempts == 1 {
					return "", errors.New("transient launch failure")
				}
				return "tmux", nil
			},
		})
	}
	if err := runOnce(); err != nil {
		t.Fatal(err)
	}
	if got, _ := hub.GetJob(job.ID); got.Status != "failed" || got.AttemptCount != 1 {
		t.Fatalf("expected failed attempt 1, got %+v", got)
	}
	if _, err := hub.RetryJob(job.ID); err != nil {
		t.Fatal(err)
	}
	if err := runOnce(); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts)
	}
	parts := strings.Split(launchedPath, string(os.PathListSeparator))
	if !slices.Contains(parts, customBin) {
		t.Fatalf("expected refreshed PATH to contain %q, got %q", customBin, launchedPath)
	}
	rp := receiptPath(workerDir, "../../evil/job-1")
	if !strings.HasPrefix(rp, receiptsDir(workerDir)+string(filepath.Separator)) || strings.Contains(rp, "..") {
		t.Fatalf("unsanitized receipt path: %q", rp)
	}
}

func TestWorkerRealGoLauncherEndToEndBothHarnesses(t *testing.T) {
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(base, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	repoDir := filepath.Join(base, "myrepo")
	_ = os.MkdirAll(repoDir, 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("keep me"), 0o644)

	fleetBin := filepath.Join(binDir, "fleet")
	if out, err := exec.Command("go", "build", "-o", fleetBin, "../../cmd/fleet").CombinedOutput(); err != nil {
		t.Fatalf("go build fleet: %v\n%s", err, string(out))
	}

	socket := fmt.Sprintf("fleet-wrk-e2e-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() {
		_ = exec.Command(realTmux, "-L", socket, "kill-server").Run()
	})
	var filteredPath []string
	for p := range strings.SplitSeq(os.Getenv("PATH"), string(os.PathListSeparator)) {
		if p == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(p, "rex")); err == nil {
			continue
		}
		filteredPath = append(filteredPath, p)
	}
	t.Setenv("HOME", base)
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+strings.Join(filteredPath, string(os.PathListSeparator)))
	t.Setenv("FLEET_SESSION_SELF_BIN", fleetBin)
	t.Setenv("AGY_HOOKS_FILE", filepath.Join(base, ".gemini", "config", "hooks.json"))

	tmuxWrapper := fmt.Sprintf("#!/bin/bash\nexec %q -L %q -f /dev/null \"$@\"\n", realTmux, socket)
	_ = os.WriteFile(filepath.Join(binDir, "tmux"), []byte(tmuxWrapper), 0o755)

	writeFake := func(name, script string) {
		_ = os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755)
	}
	writeFake("claude", fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, subprocess, sys
from pathlib import Path
args = sys.argv[1:]
name = args[args.index("--remote-control") + 1]
Path(%q, name + ".json").write_text(json.dumps({"cwd": os.getcwd(), "args": args}))
subprocess.run(["tmux", "wait-for", "-S", "ready-" + name], check=True)
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
while True:
    signal.pause()
`, base))
	writeFake("agy", fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, subprocess, sys
from pathlib import Path
name = os.environ["FLEET_SESSION_NAME"]
Path(%q, name + ".json").write_text(json.dumps({"cwd": os.getcwd(), "args": sys.argv[1:]}))
subprocess.run(["tmux", "wait-for", "-S", "ready-" + name], check=True)
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
while True:
    signal.pause()
`, base))

	hub, srv := openTestHubAndWorkerServer(t, nil)
	_, _, _ = hub.EnqueueJobContext(context.Background(), agents.Job{
		Source: "slack", DedupeKey: "EvC", TargetDevice: "laptop", RepoPath: repoDir, Harness: "claude",
		SessionName: "slack-c1-10-1", Prompt: "Claude multiline\n'task'",
	})
	_, _, _ = hub.EnqueueJobContext(context.Background(), agents.Job{
		Source: "slack", DedupeKey: "EvA", TargetDevice: "laptop", RepoPath: repoDir, Policy: "auto", Harness: "agy", UseTmux: true,
		SessionName: "slack-c1-10-2", Prompt: "Agy multiline\n\"task\"",
	})

	workerState := filepath.Join(base, "worker-local")
	for range 2 {
		if err := RunWorker(context.Background(), Opts{APIURL: srv.URL, LocalStateDir: workerState, Once: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{"slack-c1-10-1", "slack-c1-10-2"} {
		if out, err := exec.Command(filepath.Join(binDir, "tmux"), "wait-for", "ready-"+s).CombinedOutput(); err != nil {
			t.Fatalf("wait %s: %v (%s)", s, err, string(out))
		}
	}

	var claudeRec, agyRec struct {
		CWD  string   `json:"cwd"`
		Args []string `json:"args"`
	}
	b1, _ := os.ReadFile(filepath.Join(base, "slack-c1-10-1.json"))
	_ = json.Unmarshal(b1, &claudeRec)
	b2, _ := os.ReadFile(filepath.Join(base, "slack-c1-10-2.json"))
	_ = json.Unmarshal(b2, &agyRec)

	if !slices.Contains(claudeRec.Args, "--permission-mode") || !slices.Contains(claudeRec.Args, "auto") || slices.Contains(claudeRec.Args, "--dangerously-skip-permissions") {
		t.Fatalf("expected claude default auto mode: %v", claudeRec.Args)
	}
	if !slices.Contains(agyRec.Args, "--mode") || !slices.Contains(agyRec.Args, "auto") || slices.Contains(agyRec.Args, "--sandbox") {
		t.Fatalf("expected agy auto mode: %v", agyRec.Args)
	}
	if exists, _ := session.SessionExists("claude", "slack-c1-10-1"); !exists {
		t.Fatal("expected claude session alive")
	}
	if exists, _ := session.SessionExists("agy", "slack-c1-10-2"); !exists {
		t.Fatal("expected agy session alive")
	}
}
