package node

import (
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func newOutboxTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	d, err := New(Opts{
		Device:             "lighthouse",
		APIURL:             "http://127.0.0.1:1",
		CollectArtifactsFn: func(string, string, string) []agents.ArtifactInfo { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func frameState(f agents.NodeFrame) string {
	if f.Event != nil {
		return f.Event.Session.State
	}
	return f.Type
}

// F2/F3 (specs/tla/SessionSync.tla): frames leave in d.mu order, so the last frame for a
// session always carries its latest state, and nothing follows its close.
func TestOutboxKeepsCriticalSectionOrder(t *testing.T) {
	d := newOutboxTestDaemon(t)
	cwd := t.TempDir()

	d.ProcessHook(t.Context(), HookEnvelope{Harness: "claude", RawID: "r1", CWD: cwd, State: "working"})
	d.mu.Lock()
	queuedOffline := len(d.out)
	d.mu.Unlock()
	if queuedOffline != 0 {
		t.Fatalf("offline daemon queued %d frames, want 0", queuedOffline)
	}

	gen := d.openOutbox()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", RawID: "r1", CWD: cwd, State: "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash"},
	})
	d.Reconcile(t.Context())
	d.closeTrackedSession("r1", "session_end_hook")
	d.reconcileOne(t.Context(), "r1") // after close: must not emit
	d.enqueueForGen(gen+1, agents.NodeFrame{Type: "rpc_resp"})

	d.mu.Lock()
	got := make([]string, 0, len(d.out))
	for _, f := range d.out {
		got = append(got, frameState(f))
	}
	d.mu.Unlock()
	want := []string{"snapshot", "waiting_permission", "closed"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("outbox order = %v, want %v", got, want)
	}

	d.closeOutbox(gen)
	d.ProcessHook(t.Context(), HookEnvelope{Harness: "claude", RawID: "r2", CWD: cwd, State: "working"})
	d.mu.Lock()
	n := len(d.out)
	d.mu.Unlock()
	if n != 0 {
		t.Fatalf("closed outbox still queued %d frames", n)
	}
}

// F6 (specs/tla/NodePidLock.tla): the node lock is exclusive and released on close.
func TestAcquirePIDLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquirePIDLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquirePIDLock(dir); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second acquire: err = %v, want already running", err)
	}
	release()
	release2, err := AcquirePIDLock(dir)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	release2()
}

func (d *Daemon) openOutbox() uint64 {
	gen, _ := d.beginOutbox()
	d.prependFullSnapshot(gen)
	return gen
}
