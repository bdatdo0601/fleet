package node

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
)

func TestCodexAppThreadSpawnCreatesFleetSessionAndOpensRex(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")

	d := newOutboxTestDaemon(t)
	d.opts.CodexBin = "/bin/echo"
	repoDir := t.TempDir()

	var startMu sync.Mutex
	var starts []session.StartOpts
	d.opts.StartSessionFn = func(opts session.StartOpts) (string, error) {
		startMu.Lock()
		starts = append(starts, opts)
		startMu.Unlock()
		bindingsDir := filepath.Join(paths.SessionStateDir(session.HarnessCodex), "bindings")
		if err := os.MkdirAll(bindingsDir, 0o700); err != nil {
			return "", err
		}
		b, _ := json.Marshal(session.CodexManagedBinding{
			Name:       opts.Name,
			Backend:    "rex",
			Directory:  opts.Directory,
			Policy:     string(opts.Policy),
			RexSession: "rex-app-1",
			RexBlock:   "blk-app-1",
			PID:        os.Getpid(),
			RawID:      opts.ResumeID,
			CreatedAt:  100,
		})
		if err := os.WriteFile(filepath.Join(bindingsDir, opts.Name+".json"), b, 0o600); err != nil {
			return "", err
		}
		return agents.BackendRex, nil
	}

	killedCh := make(chan session.KillTarget, 2)
	d.opts.KillAgentFn = func(target session.KillTarget, _, _ io.Writer) error {
		killedCh <- target
		return nil
	}
	d.openOutbox()

	mt := newMockCodexTransport()
	c := d.codexAS
	c.conn = mt
	c.connected = true
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c.runCtx = ctx
	go func() { _ = c.readLoop(ctx, mt) }()

	const threadID = "01961111-1234-7000-8000-0000000000aa"
	startParams, _ := json.Marshal(map[string]any{
		"thread": map[string]any{
			"id":         threadID,
			"cwd":        repoDir,
			"originator": "codex_chatgpt_android_remote",
			"source":     "vscode",
			"preview":    "Fix mobile sync",
			"status":     map[string]any{"type": "active"},
		},
	})
	c.handleNotification(ctx, codexRPCMsg{Method: "thread/started", Params: startParams})

	// Answer the thread/resume subscription request triggered by thread/started.
	select {
	case raw := <-mt.outCh:
		var req codexRPCMsg
		if err := json.Unmarshal(raw, &req); err != nil || req.Method != "thread/resume" {
			t.Fatalf("expected thread/resume request, got %s", raw)
		}
		mt.inCh <- []byte(`{"id":` + string(req.ID) + `,"result":{"thread":{"id":"` + threadID + `","cwd":"` + repoDir + `","originator":"codex_chatgpt_android_remote","source":"vscode","turns":[]}}}`)
	case <-ctx.Done():
		t.Fatal("timed out waiting for thread/resume")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		ts := d.sessions[threadID]
		ready := ts != nil && ts.backend == agents.BackendRex && ts.rexSession == "rex-app-1"
		d.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	d.mu.Lock()
	ts := d.sessions[threadID]
	if ts == nil {
		d.mu.Unlock()
		t.Fatal("expected Fleet session created from ChatGPT app thread/started")
	}
	if ts.backend != agents.BackendRex || ts.rexSession != "rex-app-1" || ts.rexBlock != "blk-app-1" || ts.title != "Fix mobile sync" {
		d.mu.Unlock()
		t.Fatalf("unexpected tracked session after Rex attach: %+v", *ts)
	}
	d.mu.Unlock()

	startMu.Lock()
	if len(starts) != 1 || !starts[0].UseRex || !starts[0].NoWorktree || starts[0].ResumeID != threadID || starts[0].Directory != repoDir {
		startMu.Unlock()
		t.Fatalf("unexpected StartSessionFn calls: %+v", starts)
	}
	startMu.Unlock()

	// Duplicate thread/started must not spawn a second Rex session.
	c.handleNotification(ctx, codexRPCMsg{Method: "thread/started", Params: startParams})
	time.Sleep(30 * time.Millisecond)
	startMu.Lock()
	if len(starts) != 1 {
		startMu.Unlock()
		t.Fatalf("expected 1 StartSessionFn call after duplicate thread/started, got %d", len(starts))
	}
	startMu.Unlock()

	// Unmanaged hook without Rex metadata must not downgrade BackendRex back to standalone.
	d.ProcessHook(ctx, HookEnvelope{
		Harness: "codex",
		Backend: agents.BackendStandalone,
		Event:   "UserPromptSubmit",
		RawID:   threadID,
		CWD:     repoDir,
		State:   "working",
	})
	d.mu.Lock()
	if d.sessions[threadID].backend != agents.BackendRex {
		d.mu.Unlock()
		t.Fatalf("expected BackendRex preserved after hook, got %q", d.sessions[threadID].backend)
	}
	d.mu.Unlock()

	// thread/name/updated updates the Fleet session title.
	c.handleNotification(ctx, codexRPCMsg{
		Method: "thread/name/updated",
		Params: json.RawMessage(`{"threadId":"` + threadID + `","threadName":"Renamed in ChatGPT"}`),
	})
	d.mu.Lock()
	if d.sessions[threadID].title != "Renamed in ChatGPT" {
		d.mu.Unlock()
		t.Fatalf("expected updated title, got %q", d.sessions[threadID].title)
	}
	d.mu.Unlock()

	// thread/deleted closes the Fleet session and kills its attached Rex terminal.
	c.handleNotification(ctx, codexRPCMsg{
		Method: "thread/deleted",
		Params: json.RawMessage(`{"threadId":"` + threadID + `"}`),
	})
	select {
	case tgt := <-killedCh:
		if tgt.Harness != session.HarnessCodex || tgt.FullRawID != threadID {
			t.Fatalf("unexpected kill target: %+v", tgt)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for Rex terminal kill on thread/deleted")
	}
	if d.hasSession(threadID) {
		t.Fatal("expected Fleet session closed after thread/deleted")
	}
}

func TestCodexAppThreadSkipsSubagentEphemeralAndExistingBinding(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")

	d := newOutboxTestDaemon(t)
	repoDir := t.TempDir()

	var startMu sync.Mutex
	var starts int
	d.opts.StartSessionFn = func(_ session.StartOpts) (string, error) {
		startMu.Lock()
		starts++
		startMu.Unlock()
		return agents.BackendRex, nil
	}

	c := d.codexAS
	for _, raw := range []string{
		`{"thread":{"id":"01961111-1234-7000-8000-0000000000b1","cwd":` + jsonString(t, repoDir) + `,"ephemeral":true,"source":"vscode","originator":"Codex Desktop"}}`,
		`{"thread":{"id":"01961111-1234-7000-8000-0000000000b2","cwd":` + jsonString(t, repoDir) + `,"source":{"subAgent":{"other":"guardian"}},"originator":"Codex Desktop"}}`,
		`{"thread":{"id":"01961111-1234-7000-8000-0000000000b3","cwd":` + jsonString(t, repoDir) + `,"parentThreadId":"01961111-1234-7000-8000-0000000000b0","source":"vscode","originator":"Codex Desktop"}}`,
		`{"thread":{"id":"01961111-1234-7000-8000-0000000000b4","cwd":` + jsonString(t, repoDir) + `,"source":"exec","originator":"codex_exec"}}`,
	} {
		c.handleNotification(t.Context(), codexRPCMsg{Method: "thread/started", Params: json.RawMessage(raw)})
	}
	time.Sleep(40 * time.Millisecond)
	d.mu.Lock()
	if len(d.sessions) != 0 {
		d.mu.Unlock()
		t.Fatalf("expected no sessions for ephemeral/subagent/exec threads, got %d", len(d.sessions))
	}
	d.mu.Unlock()

	// Unclaimed Fleet Rex binding in repoDir must prevent spawning a duplicate Rex session.
	bindingsDir := filepath.Join(paths.SessionStateDir(session.HarnessCodex), "bindings")
	if err := os.MkdirAll(bindingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(session.CodexManagedBinding{
		Name:      "already-rex",
		Backend:   "rex",
		Directory: repoDir,
		PID:       os.Getpid(),
		CreatedAt: 100,
	})
	if err := os.WriteFile(filepath.Join(bindingsDir, "already-rex.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	const boundID = "01961111-1234-7000-8000-0000000000b5"
	c.handleNotification(t.Context(), codexRPCMsg{
		Method: "thread/started",
		Params: json.RawMessage(`{"thread":{"id":"` + boundID + `","cwd":` + jsonString(t, repoDir) + `,"source":"vscode","originator":"Codex Desktop"}}`),
	})
	time.Sleep(40 * time.Millisecond)
	if !d.hasSession(boundID) {
		t.Fatal("expected thread tracked in daemon")
	}
	startMu.Lock()
	if starts != 0 {
		startMu.Unlock()
		t.Fatalf("expected 0 Rex auto-spawns when binding or non-interactive thread present, got %d", starts)
	}
	startMu.Unlock()
}

func TestClaudeAppDriverAndArchiveSync(t *testing.T) {
	claudeCfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeCfg)
	t.Setenv("FLEET_CLAUDE_DESKTOP_DIR", t.TempDir())

	d := newOutboxTestDaemon(t)
	d.openOutbox()

	const appID = "11111111-2222-4333-8444-555555555551"
	const rexID = "11111111-2222-4333-8444-555555555552"
	const closeID = "11111111-2222-4333-8444-555555555553"
	projDir := filepath.Join(claudeCfg, "projects", "-tmp-repo")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{appID, rexID, closeID} {
		if err := os.WriteFile(filepath.Join(projDir, id+".jsonl"), []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendApp,
		Event:      "SessionStart",
		RawID:      appID,
		CWD:        "/tmp/repo",
		Transcript: filepath.Join(projDir, appID+".jsonl"),
		State:      "idle",
	})
	d.mu.Lock()
	appCaps := d.toSnapshot(d.sessions[appID]).Capabilities
	d.mu.Unlock()
	if !appCaps.LiveStream.OK || appCaps.LiveStream.Via != "jsonl_tail" {
		t.Fatalf("expected Claude app LiveStream.OK via jsonl_tail, got %+v", appCaps.LiveStream)
	}
	if appCaps.RemoteApprove.OK || appCaps.RemoteApprove.Via != "claude_app" {
		t.Fatalf("expected Claude app RemoteApprove via claude_app, got %+v", appCaps.RemoteApprove)
	}

	// Archiving app session via archived.json closes it on reconcile without KillAgent.
	if err := os.MkdirAll(filepath.Join(projDir, appID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, appID, "archived.json"), []byte(`{"archived":true,"at":"2026-12-19T12:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d.reconcileOne(t.Context(), appID)
	if d.hasSession(appID) {
		t.Fatal("expected Claude app session closed after archived.json marked archived")
	}

	// Archiving a Fleet-managed Rex Claude session closes it AND kills the Rex terminal.
	killed := make(chan session.KillTarget, 1)
	d.opts.KillAgentFn = func(target session.KillTarget, _, _ io.Writer) error {
		killed <- target
		return nil
	}
	d.sessions[rexID] = &trackedSession{
		harness:        session.HarnessClaude,
		backend:        agents.BackendRex,
		rawID:          rexID,
		rexSession:     "rex-cl-1",
		transcriptPath: filepath.Join(projDir, rexID+".jsonl"),
		state:          "idle",
	}
	if err := os.MkdirAll(filepath.Join(projDir, rexID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, rexID, "archived.json"), []byte(`{"archived":true,"at":"2026-12-19T12:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d.reconcileOne(t.Context(), rexID)
	select {
	case tgt := <-killed:
		if tgt.Harness != session.HarnessClaude || tgt.FullRawID != rexID {
			t.Fatalf("unexpected kill target: %+v", tgt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected Rex terminal killed when Claude archived.json set")
	}
	if d.hasSession(rexID) {
		t.Fatal("expected Claude Rex session closed after archived.json set")
	}

	// Closing a Claude session from Fleet writes archived.json so Claude.app archives it too.
	d.sessions[closeID] = &trackedSession{
		harness:        session.HarnessClaude,
		backend:        agents.BackendRex,
		rawID:          closeID,
		transcriptPath: filepath.Join(projDir, closeID+".jsonl"),
		state:          "idle",
	}
	if err := d.execClose(t.Context(), agents.NodeCloseParams{
		Harness:   "claude",
		FullRawID: closeID,
	}); err != nil {
		t.Fatalf("execClose: %v", err)
	}
	if !session.ClaudeTranscriptArchived(closeID, filepath.Join(projDir, closeID+".jsonl")) {
		t.Fatal("expected execClose to write archived.json for Claude session")
	}
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
