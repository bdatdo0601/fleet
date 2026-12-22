package node

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

const (
	rexTestBlock   = "block:01961111-1234-7000-8000-000000000001"
	rexTestSession = "session:01961111-1234-7000-8000-000000000002"
)

func TestCodexRexCloseReachesHub(t *testing.T) {
	d := newOutboxTestDaemon(t)
	d.opts.StateDir = t.TempDir()
	d.opts.CodexBin = "/bin/echo"
	d.opts.PIDAliveFn = func(int) bool { return true }
	d.opts.KillAgentFn = func(session.KillTarget, io.Writer, io.Writer) error {
		t.Error("Rex close must not kill another terminal")
		return nil
	}
	pid := 123
	ts := &trackedSession{
		rawID: archiveTestID, harness: "codex", backend: "rex", state: "waiting_permission",
		pendingAction: map[string]string{"kind": "permission"}, pid: &pid, rexBlock: rexTestBlock,
	}
	d.sessions[archiveTestID] = ts
	d.persistSessions()
	d.openOutbox()
	h, err := agents.Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if _, err := h.ApplyNodeEvent(d.device, agents.NodeEventPush{Session: d.toSnapshot(ts), EventKind: agents.EventStateUpdate}); err != nil {
		t.Fatal(err)
	}
	var published []agents.Session
	h.SetOnProgress(func(s agents.Session) { published = append(published, s) })

	d.codexAS.handleThreadLifecycleNotification(t.Context(), "thread/closed", archiveTestID, nil)
	listing := rexTestBlock
	d.opts.RunCaptureCmdFn = func(_ context.Context, cmd []string) (string, string, int) {
		if strings.Join(cmd, " ") != "rex block ls --all --quiet --short=false --autostart=false" {
			t.Fatalf("unexpected command %v", cmd)
		}
		return listing, "", 0
	}
	d.Reconcile(t.Context())
	if !d.hasSession(archiveTestID) {
		t.Fatal("thread unload closed an existing block")
	}
	listing = ""
	d.Reconcile(t.Context())
	d.Reconcile(t.Context())
	if d.hasSession(archiveTestID) {
		t.Fatal("missing Rex block with live PID left Codex tracked")
	}
	for _, f := range d.out {
		if f.Event != nil {
			if _, err := h.ApplyNodeEvent(d.device, *f.Event); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(published) != 1 || published[0].Live || published[0].State != "closed" ||
		published[0].CloseReason != "rex_closed" || len(published[0].PendingAction) != 0 {
		t.Fatalf("unexpected session progress: %+v", published)
	}
	d.loadPersistedSessions()
	if d.hasSession(archiveTestID) {
		t.Fatal("closed session reappeared after reload")
	}
}

func TestCodexRexReconcileIDs(t *testing.T) {
	for _, tc := range []struct {
		name, block, session, output string
		rc                           int
		closed                       bool
	}{
		{"session only", "", rexTestSession, "session:" + archiveTestID, 0, true},
		{"block gone", rexTestBlock, rexTestSession, "block:" + archiveTestID, 0, true},
		{"session present", "", rexTestSession, rexTestSession, 0, false},
		{"failed list", rexTestBlock, "", "", 1, false},
		{"partial IDs", rexTestBlock, "", "block:" + archiveTestID + "\nblock:short", 0, false},
		{"label only", "", "codex-test", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newOutboxTestDaemon(t)
			d.opts.RunCaptureCmdFn = func(_ context.Context, cmd []string) (string, string, int) {
				if tc.block == "" && strings.Join(cmd, " ") != "rex session ls --quiet --short=false --autostart=false" {
					t.Fatalf("unexpected command %v", cmd)
				}
				return tc.output, "", tc.rc
			}
			d.sessions[archiveTestID] = &trackedSession{rawID: archiveTestID, harness: "codex", backend: "rex", state: "idle", rexBlock: tc.block, rexSession: tc.session}
			d.Reconcile(t.Context())
			if d.hasSession(archiveTestID) == tc.closed {
				t.Fatalf("expected closed=%v", tc.closed)
			}
		})
	}
}

func TestCodexRexReconcileRechecksBinding(t *testing.T) {
	d := newOutboxTestDaemon(t)
	for _, id := range []string{"rebound", "gone"} {
		d.sessions[id] = &trackedSession{rawID: id, harness: "codex", backend: "rex", state: "idle", rexBlock: rexTestBlock}
	}
	d.sessions["app"] = &trackedSession{rawID: "app", harness: "codex", backend: "app", state: "idle", rexBlock: rexTestBlock}
	calls := 0
	d.opts.RunCaptureCmdFn = func(_ context.Context, _ []string) (string, string, int) {
		calls++
		d.mu.Lock()
		d.sessions["rebound"].rexBlock = "block:" + archiveTestID
		d.mu.Unlock()
		return "", "", 0
	}
	d.Reconcile(t.Context())
	if calls != 1 || !d.hasSession("rebound") || !d.hasSession("app") || d.hasSession("gone") {
		t.Fatalf("unexpected sessions after %d Rex listings: %v", calls, d.sessions)
	}
}
