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
			c.handleThreadLifecycleNotification("serverRequest/resolved", "thread", map[string]any{"requestId": id})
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
