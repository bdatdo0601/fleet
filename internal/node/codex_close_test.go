package node

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
)

const archiveTestID = "01961111-1234-7000-8000-000000000000"

func TestCloseArchivesOnlyTargetCodexThreads(t *testing.T) {
	d := newOutboxTestDaemon(t)
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")
	var stderr bytes.Buffer
	d.opts.Stderr = &stderr
	d.opts.KillAgentFn = func(session.KillTarget, io.Writer, io.Writer) error { return nil }
	d.opts.KillAllAgentsFn = func(string, []session.KillTarget, io.Writer, io.Writer) error { return nil }
	target := agents.NodeCloseParams{Harness: "codex", FullRawID: archiveTestID}
	other := agents.NodeCloseParams{Harness: "claude", FullRawID: "01961111-1234-7000-8000-000000000001"}
	placeholder := agents.NodeCloseParams{Harness: "codex", FullRawID: "pid-123"}
	duplicate := target
	duplicate.DuplicateSpawn = true
	mt := newMockCodexTransport()
	c := d.codexAS
	c.conn = mt
	c.connected = true
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() { _ = c.readLoop(ctx, mt) }()
	for _, p := range []agents.NodeCloseParams{other, placeholder, duplicate} {
		if err := d.execClose(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if len(mt.outCh) != 0 {
		t.Fatal("unexpected archive for another harness, placeholder or duplicate cleanup")
	}
	assertArchive := func(id string, fail bool) {
		t.Helper()
		var raw []byte
		select {
		case raw = <-mt.outCh:
		case <-ctx.Done():
			t.Fatal("missing archive request")
		}
		var req codexRPCMsg
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		var params map[string]string
		if json.Unmarshal(req.Params, &params) != nil || req.Method != "thread/archive" || params["threadId"] != id {
			t.Fatalf("unexpected archive: %s", raw)
		}
		result := `"result":{}`
		if fail {
			result = `"error":{"code":-1,"message":"archive unavailable"}`
		}
		mt.inCh <- []byte(`{"id":` + string(req.ID) + `,` + result + `}`)
	}
	d.sessions[archiveTestID] = &trackedSession{harness: "codex", rawID: archiveTestID}
	done := make(chan error, 1)
	go func() { done <- d.execClose(ctx, target) }()
	assertArchive(archiveTestID, true)
	if err := <-done; err != nil || d.hasSession(archiveTestID) || !strings.Contains(stderr.String(), "archive unavailable") {
		t.Fatalf("failed archive blocked close or lost warning: %v %s", err, stderr.String())
	}
	dir := filepath.Join(paths.SessionStateDir("codex"), "bindings")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const localID = "01961111-1234-7000-8000-000000000002"
	b, _ := json.Marshal(session.CodexManagedBinding{Name: "local", PID: os.Getpid(), RawID: localID})
	if err := os.WriteFile(filepath.Join(dir, "local.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		done <- d.execCloseAll(ctx, agents.NodeCloseAllParams{Harness: "all", Targets: []agents.NodeCloseParams{target, other, target, placeholder}})
	}()
	assertArchive(archiveTestID, false)
	assertArchive(localID, false)
	if err := <-done; err != nil || len(mt.outCh) != 0 {
		t.Fatalf("bulk close: %v, extra requests %d", err, len(mt.outCh))
	}
}

func TestCodexAppServerPermissionGrace(t *testing.T) {
	d := newOutboxTestDaemon(t)
	d.opts.CodexBin = "/bin/echo"
	ts := &trackedSession{rawID: "thread", harness: "codex", state: "working"}
	d.sessions[ts.rawID] = ts
	d.openOutbox()
	c := d.codexAS
	synctest.Test(t, func(t *testing.T) {
		request := func(id, method string) {
			c.handleServerRequest(codexRPCMsg{ID: json.RawMessage(id), Method: method, Params: json.RawMessage(`{"threadId":"thread","command":"go test"}`)})
		}
		resolve := func(id int) {
			c.handleThreadLifecycleNotification(t.Context(), "serverRequest/resolved", "thread", map[string]any{"requestId": id})
		}
		check := func(state, action string, want int) {
			t.Helper()
			synctest.Wait()
			n := 0
			for _, frame := range d.out {
				if frameState(frame) == "waiting_permission" {
					n++
				}
			}
			if ts.state != state || ts.pendingAction["action_id"] != action || n != want {
				t.Fatalf("got %s %+v and %d permission events, want %s %q and %d", ts.state, ts.pendingAction, n, state, action, want)
			}
		}
		hook := HookEnvelope{Harness: "codex", RawID: "thread", Event: "PermissionRequest", State: "waiting_permission", PendingAction: map[string]string{"tool": "Bash"}}
		d.ProcessHook(t.Context(), hook)
		request("1", "item/commandExecution/requestApproval")
		time.Sleep(d.opts.CodexPermissionGrace - time.Second)
		check("working", "", 0)
		resolve(1)
		time.Sleep(d.opts.CodexPermissionGrace)
		check("working", "", 0)
		request("2", "item/permissions/requestApproval")
		c.handleTurnAndDeltaNotification("turn/completed", "thread", nil)
		time.Sleep(d.opts.CodexPermissionGrace)
		check("working", "", 0)
		request("3", "item/fileChange/requestApproval")
		d.ProcessHook(t.Context(), hook)
		d.ProcessHook(t.Context(), HookEnvelope{Harness: "codex", RawID: "thread", Event: "PostToolUse", State: "working"})
		request("5", "item/commandExecution/requestApproval")
		resolve(5)
		resolve(1)
		time.Sleep(d.opts.CodexPermissionGrace)
		check("waiting_permission", "codex-as:3", 1)
		resolve(3)
		check("working", "", 1)
		request("4", "item/tool/requestUserInput")
		check("waiting_question", "codex-as:4", 1)
		request("6", "item/permissions/requestApproval")
		time.Sleep(d.opts.CodexPermissionGrace)
		check("waiting_question", "codex-as:4", 1)
		resolve(4)
		time.Sleep(time.Second)
		check("waiting_permission", "codex-as:6", 2)
	})
}

func TestCodexHookChecksLiveApprovalStatus(t *testing.T) {
	d := newOutboxTestDaemon(t)
	ts := &trackedSession{harness: "codex", rawID: "thread", state: "working", permDebounceSeq: 1}
	d.sessions[ts.rawID] = ts
	c := d.codexAS
	mt := newMockCodexTransport()
	c.conn = mt
	c.connected = true
	c.loadedThreads["thread"] = true
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() { _ = c.readLoop(ctx, mt) }()
	done := make(chan struct{})
	go func() {
		d.fireCodexPermissionDebounce(ctx, "thread", 1, HookEnvelope{Harness: "codex", RawID: "thread", Event: "PermissionRequest", State: "waiting_permission"})
		close(done)
	}()
	select {
	case raw := <-mt.outCh:
		if !bytes.Contains(raw, []byte("thread/read")) {
			t.Fatalf("unexpected request: %s", raw)
		}
		mt.inCh <- []byte(`{"id":1,"result":{"thread":{"status":{"type":"active","activeFlags":[]}}}}`)
	case <-ctx.Done():
		t.Fatal("missing status request")
	}
	<-done
	if ts.state != "working" {
		t.Fatal("running command reported as an approval")
	}
}

func TestCodexArchiveClosesManagedTerminalOnce(t *testing.T) {
	for _, withAppServerReq := range []bool{false, true} {
		name := "rex_hook_only"
		if withAppServerReq {
			name = "rex_with_app_server_approval"
		}
		t.Run(name, func(t *testing.T) {
			backend := agents.BackendRex
			d := newOutboxTestDaemon(t)
			d.opts.CodexBin = "/bin/echo"
			d.opts.StateDir = t.TempDir()
			pid := 123
			ts := &trackedSession{rawID: archiveTestID, harness: "codex", backend: backend, pid: &pid, name: "shared", state: "working"}
			d.sessions[archiveTestID] = ts
			d.sessions["other"] = &trackedSession{rawID: "other", harness: "codex", backend: backend, name: "shared", state: "working"}
			d.openOutbox()
			mt := newMockCodexTransport()
			d.codexAS.conn = mt
			d.codexAS.connected = true
			d.codexAS.loadedThreads[archiveTestID] = true
			synctest.Test(t, func(t *testing.T) {
				var targets []session.KillTarget
				d.opts.KillAgentFn = func(target session.KillTarget, _, _ io.Writer) error {
					if d.hasSession(target.FullRawID) {
						t.Error("terminal cleanup ran before closing the session")
					}
					targets = append(targets, target)
					return nil
				}
				notify := func(method, id string) {
					params, _ := json.Marshal(map[string]string{"threadId": id})
					d.codexAS.handleNotification(t.Context(), codexRPCMsg{Method: method, Params: params})
					synctest.Wait()
				}
				notify("thread/closed", archiveTestID)
				if !d.hasSession(archiveTestID) || len(targets) != 0 {
					t.Fatal("unload closed the terminal")
				}
				d.ProcessHook(t.Context(), HookEnvelope{Harness: "codex", RawID: archiveTestID, State: "waiting_permission", Event: "PermissionRequest"})
				if withAppServerReq {
					params, _ := json.Marshal(map[string]string{"threadId": archiveTestID})
					d.codexAS.handleServerRequest(codexRPCMsg{ID: json.RawMessage("42"), Method: "item/commandExecution/requestApproval", Params: params})
					time.Sleep(d.opts.CodexPermissionGrace + time.Second)
					synctest.Wait()
					if ts.state != "waiting_permission" {
						t.Fatalf("expected pending permission, got %s", ts.state)
					}
					d.out = nil
				}
				notify("thread/archived", archiveTestID)
				notify("thread/archived", archiveTestID)
				notify("thread/closed", archiveTestID)
				notify("thread/archived", "unknown")
				time.Sleep(d.opts.CodexPermissionGrace + time.Second)
				synctest.Wait()
				if len(targets) != 1 || targets[0] != (session.KillTarget{Harness: "codex", FullRawID: archiveTestID}) {
					t.Fatalf("unexpected terminal targets: %+v", targets)
				}
				if d.hasSession(archiveTestID) || !d.hasSession("other") || len(mt.outCh) > 0 || ts.permDebounceTimer != nil {
					t.Fatal("archive changed another session, echoed RPC or retained pending work")
				}
				var closed int
				for _, frame := range d.out {
					if frame.Event == nil {
						continue
					}
					snap := frame.Event.Session
					if snap.RawID != archiveTestID || snap.State != "closed" || snap.CloseReason != "codex_thread_archived" {
						t.Fatalf("unexpected event: %+v", frame.Event)
					}
					closed++
				}
				if closed != 1 || d.codexAS.hasPendingAction("codex-as:42") {
					t.Fatalf("got %d close events", closed)
				}
			})
			d.sessions = map[string]*trackedSession{}
			d.loadPersistedSessions()
			if d.hasSession(archiveTestID) || !d.hasSession("other") {
				t.Fatal("unexpected sessions after reload")
			}
		})
	}
}

func TestCodexArchiveAppOnlyAndOtherHarness(t *testing.T) {
	d := newOutboxTestDaemon(t)
	d.opts.KillAgentFn = func(session.KillTarget, io.Writer, io.Writer) error {
		t.Error("unexpected terminal cleanup")
		return nil
	}
	d.sessions["app"] = &trackedSession{rawID: "app", harness: "codex", backend: agents.BackendApp, state: "idle"}
	d.sessions["claude"] = &trackedSession{rawID: "claude", harness: "claude", backend: agents.BackendRex, state: "working"}
	d.codexAS.handleThreadLifecycleNotification(t.Context(), "thread/archived", "app", nil)
	d.codexAS.handleThreadLifecycleNotification(t.Context(), "thread/archived", "claude", nil)
	if d.hasSession("app") || !d.hasSession("claude") {
		t.Fatal("unexpected archive targets")
	}
}

func TestCodexReconcileConfirmsArchivedTranscript(t *testing.T) {
	d := newOutboxTestDaemon(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	name := "rollout-2026-12-17T11-00-00-" + archiveTestID + ".jsonl"
	path := filepath.Join(home, "sessions", "2026", "12", "17", name)
	archive := filepath.Join(home, "archived_sessions", name)
	for _, file := range []string{path, archive} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	d.sessions[archiveTestID] = &trackedSession{rawID: archiveTestID, harness: "codex", backend: agents.BackendRex, rexSession: "rex-a", state: "idle", transcriptPath: path}
	killed := make(chan string, 1)
	d.opts.KillAgentFn = func(target session.KillTarget, _, _ io.Writer) error { killed <- target.FullRawID; return nil }
	d.reconcileOne(t.Context(), archiveTestID)
	if !d.hasSession(archiveTestID) {
		t.Fatal("missing transcript was treated as an archive")
	}
	for _, file := range []string{archive, path} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d.reconcileOne(t.Context(), archiveTestID)
	if !d.hasSession(archiveTestID) {
		t.Fatal("active transcript was treated as an archive")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	d.reconcileOne(t.Context(), archiveTestID)
	select {
	case id := <-killed:
		if id != archiveTestID || d.hasSession(id) {
			t.Fatal("wrong session closed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missed archive did not close terminal")
	}
}
