package node

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
)

func attachMockCodexClient(t *testing.T, d *Daemon) (*mockCodexTransport, context.Context) {
	t.Helper()
	mt := newMockCodexTransport()
	c := d.codexAS
	c.conn = mt
	c.connected = true
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	c.runCtx = ctx
	go func() { _ = c.readLoop(ctx, mt) }()
	return mt, ctx
}

func waitForArchiveRPC(ctx context.Context, t *testing.T, mt *mockCodexTransport, wantID string) {
	t.Helper()
	select {
	case raw := <-mt.outCh:
		var req codexRPCMsg
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatalf("invalid rpc: %v (%s)", err, raw)
		}
		var params map[string]string
		if json.Unmarshal(req.Params, &params) != nil || req.Method != "thread/archive" || params["threadId"] != wantID {
			t.Fatalf("expected thread/archive for %s, got %s", wantID, raw)
		}
		mt.inCh <- []byte(`{"id":` + string(req.ID) + `,"result":{}}`)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for thread/archive %s", wantID)
	}
}

func TestSessionEndHookClosesAndArchivesCodexRex(t *testing.T) {
	t.Run("by_raw_id", func(t *testing.T) {
		const id = "01961111-1234-7000-8000-000000000101"
		d := newOutboxTestDaemon(t)
		mt, ctx := attachMockCodexClient(t, d)
		pid := 4242
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendRex, rawID: id, name: "cx-1", pid: &pid, rexSession: "rex-1", rexBlock: "blk-1", state: "idle"}
		d.codexAS.loadedThreads[id] = true
		d.codexAS.subscribedThreads[id] = true
		d.openOutbox()

		d.ProcessHook(ctx, HookEnvelope{
			Harness:    "codex",
			Backend:    agents.BackendRex,
			Event:      "SessionEnd",
			RawID:      id,
			State:      "closed",
			StopReason: "rex_session_exited",
		})
		if d.hasSession(id) {
			t.Fatal("expected session closed on SessionEnd")
		}
		if d.codexAS.isThreadLoaded(id) {
			t.Fatal("expected thread removed from codexAS loadedThreads")
		}
		waitForArchiveRPC(ctx, t, mt, id)
	})

	t.Run("matched_by_name_when_raw_id_empty", func(t *testing.T) {
		const id = "01961111-1234-7000-8000-000000000102"
		d := newOutboxTestDaemon(t)
		mt, ctx := attachMockCodexClient(t, d)
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendRex, rawID: id, name: "cx-name", state: "idle"}
		d.codexAS.loadedThreads[id] = true
		d.openOutbox()

		d.ProcessHook(ctx, HookEnvelope{
			Harness:    "codex",
			Backend:    agents.BackendRex,
			Event:      "SessionEnd",
			RawID:      "",
			Name:       "cx-name",
			State:      "closed",
			StopReason: "rex_session_exited",
		})
		if d.hasSession(id) {
			t.Fatal("expected session matched by Name and closed")
		}
		waitForArchiveRPC(ctx, t, mt, id)
	})

	t.Run("codex_app_does_not_archive", func(t *testing.T) {
		const id = "01961111-1234-7000-8000-000000000103"
		d := newOutboxTestDaemon(t)
		mt, ctx := attachMockCodexClient(t, d)
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendApp, rawID: id, name: "cx-app", state: "idle"}
		d.ProcessHook(ctx, HookEnvelope{
			Harness: "codex",
			Backend: agents.BackendApp,
			Event:   "SessionEnd",
			RawID:   id,
			State:   "closed",
		})
		if d.hasSession(id) {
			t.Fatal("expected codex:app session closed")
		}
		time.Sleep(40 * time.Millisecond)
		if len(mt.outCh) != 0 {
			t.Fatalf("expected no thread/archive for codex:app, got %d requests", len(mt.outCh))
		}
	})
}

func TestReconcileCodexRexLivenessAndUpgradeGuard(t *testing.T) {
	t.Run("dead_pid_closes_and_archives", func(t *testing.T) {
		const id = "01961111-1234-7000-8000-000000000201"
		d := newOutboxTestDaemon(t)
		mt, ctx := attachMockCodexClient(t, d)
		deadPID := 999999
		d.opts.PIDAliveFn = func(int) bool { return false }
		d.opts.IsUpgradeActiveFn = func(string) bool { return false }
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendRex, rawID: id, pid: &deadPID, state: "idle"}
		d.codexAS.loadedThreads[id] = true

		d.reconcileOne(ctx, id)
		if d.hasSession(id) || d.codexAS.isThreadLoaded(id) {
			t.Fatal("expected dead codex:rex session closed and forgotten")
		}
		waitForArchiveRPC(ctx, t, mt, id)
	})

	t.Run("upgrade_active_skips_close_and_archive", func(t *testing.T) {
		const id = "01961111-1234-7000-8000-000000000202"
		d := newOutboxTestDaemon(t)
		mt, ctx := attachMockCodexClient(t, d)
		deadPID := 999999
		d.opts.PIDAliveFn = func(int) bool { return false }
		d.opts.IsUpgradeActiveFn = func(h string) bool { return h == session.HarnessCodex }
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendRex, rawID: id, name: "upg-1", pid: &deadPID, state: "idle"}

		d.reconcileOne(ctx, id)
		if !d.hasSession(id) {
			t.Fatal("expected upgrade-active codex:rex session preserved")
		}
		if len(mt.outCh) != 0 {
			t.Fatal("unexpected archive during active upgrade")
		}
	})

	t.Run("restart_marker_skips_close", func(t *testing.T) {
		d := newOutboxTestDaemon(t)
		t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")
		const id = "01961111-1234-7000-8000-000000000203"
		rexDir := filepath.Join(paths.SessionStateDir(session.HarnessCodex), "rex")
		if err := os.MkdirAll(rexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rexDir, "rm-1.restart"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		d.opts.PIDAliveFn = func(int) bool { return false }
		d.opts.IsUpgradeActiveFn = func(string) bool { return false }
		deadPID := 999999
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendRex, rawID: id, name: "rm-1", pid: &deadPID, state: "idle"}

		d.reconcileOne(t.Context(), id)
		if !d.hasSession(id) {
			t.Fatal("expected session with .restart marker preserved")
		}
	})

	t.Run("adopts_refreshed_pid_from_binding", func(t *testing.T) {
		d := newOutboxTestDaemon(t)
		t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")
		const id = "01961111-1234-7000-8000-000000000204"
		bindingsDir := filepath.Join(paths.SessionStateDir(session.HarnessCodex), "bindings")
		if err := os.MkdirAll(bindingsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		newPID := os.Getpid()
		rawB, _ := json.Marshal(session.CodexManagedBinding{
			Name:       "refreshed-1",
			Backend:    "rex",
			RexSession: "rex-new",
			RexBlock:   "blk-new",
			PID:        newPID,
			RawID:      id,
		})
		if err := os.WriteFile(filepath.Join(bindingsDir, "refreshed-1.json"), rawB, 0o600); err != nil {
			t.Fatal(err)
		}
		oldPID := 999999
		d.opts.PIDAliveFn = func(p int) bool { return p == newPID }
		d.opts.IsUpgradeActiveFn = func(string) bool { return false }
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendRex, rawID: id, name: "refreshed-1", pid: &oldPID, state: "idle"}

		d.reconcileOne(t.Context(), id)
		d.mu.Lock()
		ts := d.sessions[id]
		d.mu.Unlock()
		if ts == nil || ts.pid == nil || *ts.pid != newPID || ts.rexBlock != "blk-new" {
			t.Fatalf("expected refreshed binding adopted, got %+v", ts)
		}
	})

	t.Run("reconcile_codex_rex_archives_and_respects_upgrade", func(t *testing.T) {
		const id = "01961111-1234-7000-8000-000000000205"
		d := newOutboxTestDaemon(t)
		mt, ctx := attachMockCodexClient(t, d)
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendRex, rawID: id, name: "cx-rex", rexBlock: "block:01961111-1234-7000-8000-000000000299", state: "idle"}
		d.codexAS.loadedThreads[id] = true
		d.opts.RunCaptureCmdFn = func(_ context.Context, _ []string) (string, string, int) {
			return "", "", 0
		}

		d.opts.IsUpgradeActiveFn = func(h string) bool { return h == session.HarnessCodex }
		d.reconcileCodexRex(ctx)
		if !d.hasSession(id) {
			t.Fatal("expected codex:rex session preserved while upgrade active")
		}

		d.opts.IsUpgradeActiveFn = func(string) bool { return false }
		d.reconcileCodexRex(ctx)
		if d.hasSession(id) || d.codexAS.isThreadLoaded(id) {
			t.Fatal("expected codex:rex session closed and forgotten when Rex block disappears")
		}
		waitForArchiveRPC(ctx, t, mt, id)
	})
}

func TestCodexArchiveSyncRaces(t *testing.T) {
	writeCodexBinding := func(t *testing.T, name, rawID, transcript string) {
		t.Helper()
		bindingsDir := filepath.Join(paths.SessionStateDir(session.HarnessCodex), "bindings")
		if err := os.MkdirAll(bindingsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		stateFile := ""
		if transcript != "" {
			stateFile = filepath.Join(t.TempDir(), name+".json")
			rawS, _ := json.Marshal(map[string]any{"id": rawID, "transcript": transcript, "pid": os.Getpid()})
			if err := os.WriteFile(stateFile, rawS, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		rawB, _ := json.Marshal(session.CodexManagedBinding{
			Name:      name,
			Backend:   "rex",
			StateFile: stateFile,
			PID:       os.Getpid(),
			RawID:     rawID,
		})
		if err := os.WriteFile(filepath.Join(bindingsDir, name+".json"), rawB, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeArchivedRollout := func(t *testing.T, rawID string) (codexHome, activePath string) {
		t.Helper()
		codexHome = t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		name := "rollout-2026-12-22T16-00-00-" + rawID + ".jsonl"
		activePath = filepath.Join(codexHome, "sessions", "2026", "12", "22", name)
		archPath := filepath.Join(codexHome, "archived_sessions", name)
		if err := os.MkdirAll(filepath.Dir(archPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(archPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return codexHome, activePath
	}

	t.Run("session_end_before_thread_archived_still_kills_rex", func(t *testing.T) {
		d := newOutboxTestDaemon(t)
		t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")
		const id = "01961111-1234-7000-8000-000000000501"
		writeCodexBinding(t, "race-1", id, "")
		killed := make(chan session.KillTarget, 1)
		d.opts.KillAgentFn = func(tgt session.KillTarget, _, _ io.Writer) error {
			killed <- tgt
			return nil
		}
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendRex, rawID: id, name: "race-1", state: "idle"}
		mt, ctx := attachMockCodexClient(t, d)

		d.ProcessHook(ctx, HookEnvelope{Harness: "codex", Backend: agents.BackendRex, Event: "SessionEnd", RawID: id, State: "closed"})
		if d.hasSession(id) {
			t.Fatal("expected Fleet session closed by SessionEnd")
		}
		// Now thread/archived arrives after d.sessions[id] was already removed.
		d.codexAS.handleThreadLifecycleNotification(ctx, "thread/archived", id, nil)
		select {
		case tgt := <-killed:
			if tgt.Harness != session.HarnessCodex || tgt.FullRawID != id {
				t.Fatalf("unexpected kill target: %+v", tgt)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for Rex terminal kill on late thread/archived")
		}
		if len(mt.outCh) != 0 {
			t.Fatalf("expected no redundant thread/archive RPC, got %d", len(mt.outCh))
		}
	})

	t.Run("session_end_when_archived_on_disk_kills_rex_without_archiving", func(t *testing.T) {
		d := newOutboxTestDaemon(t)
		t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")
		const id = "01961111-1234-7000-8000-000000000502"
		_, activePath := writeArchivedRollout(t, id)
		writeCodexBinding(t, "race-2", id, activePath)
		killed := make(chan session.KillTarget, 1)
		d.opts.KillAgentFn = func(tgt session.KillTarget, _, _ io.Writer) error {
			killed <- tgt
			return nil
		}
		d.sessions[id] = &trackedSession{harness: "codex", backend: agents.BackendRex, rawID: id, name: "race-2", transcriptPath: activePath, state: "idle"}
		mt, ctx := attachMockCodexClient(t, d)
		d.codexAS.loadedThreads[id] = true

		d.ProcessHook(ctx, HookEnvelope{Harness: "codex", Backend: agents.BackendRex, Event: "SessionEnd", RawID: id, Transcript: activePath, State: "closed"})
		if d.hasSession(id) || d.codexAS.isThreadLoaded(id) {
			t.Fatal("expected session closed and forgotten on archived SessionEnd")
		}
		select {
		case tgt := <-killed:
			if tgt.Harness != session.HarnessCodex || tgt.FullRawID != id {
				t.Fatalf("unexpected kill target: %+v", tgt)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for Rex terminal kill on archived SessionEnd")
		}
		if len(mt.outCh) != 0 {
			t.Fatalf("expected no redundant thread/archive RPC, got %d", len(mt.outCh))
		}
	})

	t.Run("reconcile_archived_codex_terminals_sweeps_orphan_terminal", func(t *testing.T) {
		d := newOutboxTestDaemon(t)
		t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")
		const id = "01961111-1234-7000-8000-000000000503"
		_, activePath := writeArchivedRollout(t, id)
		writeCodexBinding(t, "orphan-1", id, activePath)
		killed := make(chan session.KillTarget, 1)
		d.opts.KillAgentFn = func(tgt session.KillTarget, _, _ io.Writer) error {
			killed <- tgt
			return nil
		}
		d.codexAS.loadedThreads[id] = true

		d.reconcileArchivedCodexTerminals(t.Context())
		if d.codexAS.isThreadLoaded(id) {
			t.Fatal("expected orphan archived thread forgotten in codexAS")
		}
		select {
		case tgt := <-killed:
			if tgt.Harness != session.HarnessCodex || tgt.FullRawID != id {
				t.Fatalf("unexpected kill target: %+v", tgt)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for orphan Rex terminal kill")
		}
	})
}

func TestEnsureAppThreadSessionAdoptsExistingBinding(t *testing.T) {
	d := newOutboxTestDaemon(t)
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")
	const id = "01961111-1234-7000-8000-000000000301"
	workDir := t.TempDir()
	bindingsDir := filepath.Join(paths.SessionStateDir(session.HarnessCodex), "bindings")
	if err := os.MkdirAll(bindingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rawB, _ := json.Marshal(session.CodexManagedBinding{
		Name:       "existing-rex",
		Backend:    "rex",
		Directory:  workDir,
		RexSession: "rex-existing",
		RexBlock:   "blk-existing",
		PID:        os.Getpid(),
		RawID:      id,
	})
	if err := os.WriteFile(filepath.Join(bindingsDir, "existing-rex.json"), rawB, 0o600); err != nil {
		t.Fatal(err)
	}

	var startCalls int
	d.opts.StartSessionFn = func(session.StartOpts) (string, error) {
		startCalls++
		return agents.BackendRex, nil
	}
	d.codexAS.ensureAppThreadSession(t.Context(), map[string]any{
		"id":         id,
		"cwd":        workDir,
		"originator": "codex_chatgpt_android_remote",
		"source":     "vscode",
		"status":     map[string]any{"type": "idle"},
	}, true)
	time.Sleep(30 * time.Millisecond)

	d.mu.Lock()
	ts := d.sessions[id]
	d.mu.Unlock()
	if ts == nil || ts.backend != agents.BackendRex || ts.name != "existing-rex" || ts.rexBlock != "blk-existing" || ts.pid == nil || *ts.pid != os.Getpid() {
		t.Fatalf("expected existing binding adopted, got %+v", ts)
	}
	if startCalls != 0 {
		t.Fatalf("expected no duplicate Rex spawn, got %d", startCalls)
	}
}

func TestNotifyLocalRexSessionExitedUDSAndFallback(t *testing.T) {
	const id = "01961111-1234-7000-8000-000000000401"
	sockDir, err := os.MkdirTemp("/tmp", "flt-rex-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "node.sock")

	var mu sync.Mutex
	var gotEnv HookEnvelope
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&gotEnv)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	var fallbackCalled []string
	var stderr bytes.Buffer
	notifyLocalRexSessionExited(sockPath, session.HarnessCodex, "cx-exit", id, 1234, "rex-s", "rex-b", &stderr, func(ids []string, _ io.Writer) {
		fallbackCalled = append(fallbackCalled, ids...)
	})
	mu.Lock()
	env := gotEnv
	mu.Unlock()
	if env.Event != "SessionEnd" || env.State != "closed" || env.StopReason != "rex_session_exited" ||
		env.RawID != id || env.Name != "cx-exit" || env.RexSession != "rex-s" || env.RexBlock != "rex-b" || env.PID == nil || *env.PID != 1234 {
		t.Fatalf("unexpected posted HookEnvelope: %+v", env)
	}
	if len(fallbackCalled) != 0 {
		t.Fatalf("expected no archive fallback when UDS succeeded, got %+v", fallbackCalled)
	}

	_ = srv.Close()
	missingSock := filepath.Join(sockDir, "missing.sock")
	notifyLocalRexSessionExited(missingSock, session.HarnessCodex, "cx-exit", id, 1234, "rex-s", "rex-b", &stderr, func(ids []string, _ io.Writer) {
		fallbackCalled = append(fallbackCalled, ids...)
	})
	if len(fallbackCalled) != 1 || fallbackCalled[0] != id {
		t.Fatalf("expected archive fallback on UDS failure, got %+v", fallbackCalled)
	}
}
