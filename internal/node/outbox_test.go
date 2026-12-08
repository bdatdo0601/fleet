package node

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func newOutboxTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	d, err := New(Opts{
		Device:             "lighthouse",
		APIURL:             "http://127.0.0.1:1",
		ListAgyAppFn:       func() []session.AgyAppSessionInfo { return nil },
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
	gen, _ := d.openOutboxWithSnapshot()
	return gen
}

func TestToSnapshotDeepClonesPendingActionUnderConcurrentHooks(t *testing.T) {
	d := newOutboxTestDaemon(t)
	cwd := t.TempDir()

	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:       "claude",
		RawID:         "race-pa-1",
		CWD:           cwd,
		State:         "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash"},
	})

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			d.mu.Lock()
			ts := d.sessions["race-pa-1"]
			snap := d.toSnapshot(ts)
			d.mu.Unlock()
			if _, err := json.Marshal(snap); err != nil {
				t.Errorf("marshal snapshot: %v", err)
			}
		})
		wg.Go(func() {
			d.mu.Lock()
			ts := d.sessions["race-pa-1"]
			mergePendingActionMissing(ts.pendingAction, map[string]string{
				"detail":  "git status",
				"command": "git status",
			})
			d.mu.Unlock()
		})
	}
	wg.Wait()
}

func TestReconcileDoesNotHoldMutexDuringAgyGitCollection(t *testing.T) {
	d := newOutboxTestDaemon(t)
	dir := t.TempDir()
	d.opts.ListAgyAppFn = func() []session.AgyAppSessionInfo {
		return []session.AgyAppSessionInfo{{
			Name:           "agy-reconcile",
			ConversationID: "conv-rec-1",
			Directory:      dir,
		}}
	}
	d.opts.CheckAgyStatusFn = func(string) (session.AgyConversationStatus, error) {
		return session.AgyConversationStatus{}, nil
	}

	d.Reconcile(t.Context())

	d.mu.Lock()
	ts, ok := d.sessions["conv-rec-1"]
	d.mu.Unlock()
	if !ok || ts.cwd != dir || ts.backend != agents.BackendApp {
		t.Fatalf("expected seeded agy session, got ok=%v ts=%+v", ok, ts)
	}
}

func TestOutboxOverflowPreservesRPCResponses(t *testing.T) {
	d := newOutboxTestDaemon(t)
	gen := d.openOutbox()
	defer d.closeOutbox(gen)

	d.mu.Lock()
	d.enqueueLocked(agents.NodeFrame{Type: "rpc_resp", RPCResp: &agents.RPCResponse{ID: "rpc-1"}})
	for range maxOutboxFrames {
		d.enqueueLocked(agents.NodeFrame{Type: "heartbeat", Heartbeat: &agents.NodeHeartbeat{RawIDs: []string{"r1"}}})
	}
	d.enqueueLocked(agents.NodeFrame{Type: "rpc_resp", RPCResp: &agents.RPCResponse{ID: "rpc-2"}})

	var respIDs []string
	var snapCount int
	for _, f := range d.out {
		switch f.Type {
		case "snapshot":
			snapCount++
		case "rpc_resp":
			if f.RPCResp != nil {
				respIDs = append(respIDs, f.RPCResp.ID)
			}
		}
	}
	d.mu.Unlock()

	if snapCount != 1 {
		t.Fatalf("expected 1 collapsed FullSync snapshot, got %d", snapCount)
	}
	if strings.Join(respIDs, ",") != "rpc-1,rpc-2" {
		t.Fatalf("expected rpc_resp frames preserved in order, got %v", respIDs)
	}
}

func TestRunWSConnectionAtomicInitialSnapshotAndCleanShutdown(t *testing.T) {
	framesCh := make(chan agents.NodeFrame, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := ws.Upgrade(w, r)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			raw, err := conn.ReadText(r.Context())
			if err != nil {
				return
			}
			var f agents.NodeFrame
			if json.Unmarshal(raw, &f) == nil {
				framesCh <- f
			}
		}
	}))
	defer srv.Close()

	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              srv.URL,
		SocketPath:          testNodeSocketPath(t),
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		ListAgyAppFn:        func() []session.AgyAppSessionInfo { return nil },
		ReconcileInterval:   time.Hour,
		HeartbeatInterval:   time.Hour,
		DisableStreamTailer: true,
		DisableCodexAppSrv:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		RawID:   "pre-1",
		CWD:     t.TempDir(),
		State:   "working",
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	var gotTypes []string
	for len(gotTypes) < 2 {
		select {
		case f := <-framesCh:
			gotTypes = append(gotTypes, f.Type)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for hello+snapshot, got %v", gotTypes)
		}
	}
	if gotTypes[0] != "hello" || gotTypes[1] != "snapshot" {
		t.Fatalf("expected hello then snapshot, got %v", gotTypes)
	}

	cancel()
	select {
	case runErr := <-done:
		if runErr != nil {
			t.Fatalf("Daemon.Run returned error on cancel: %v", runErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Daemon.Run did not shut down cleanly")
	}
}

func TestNextReconnectBackoffResetsAfterHealthyConn(t *testing.T) {
	delay, next := nextReconnectBackoff(15*time.Second, 5*time.Second)
	if delay < 15*time.Second || delay > 15*time.Second+250*time.Millisecond {
		t.Fatalf("short disconnect delay = %v, want [15s, 15.25s]", delay)
	}
	if next != 15*time.Second {
		t.Fatalf("short disconnect next = %v, want 15s", next)
	}

	delay, next = nextReconnectBackoff(15*time.Second, 31*time.Second)
	if delay < 1*time.Second || delay > 1250*time.Millisecond {
		t.Fatalf("healthy disconnect delay = %v, want [1s, 1.25s]", delay)
	}
	if next != 2*time.Second {
		t.Fatalf("healthy disconnect next = %v, want 2s", next)
	}
}
