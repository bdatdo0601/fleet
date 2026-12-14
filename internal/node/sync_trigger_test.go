package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
)

func TestDispatchSyncNebulaWritesTriggerFile(t *testing.T) {
	stateDir := t.TempDir()
	d, err := New(Opts{
		Device:   "office",
		APIURL:   "http://127.0.0.1:7443",
		StateDir: stateDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotReason string
	var gotEpoch uint64
	syncNebulaHookMu.Lock()
	prevHook := syncNebulaHook
	syncNebulaHook = func(_ string, msg agents.NodeSyncNebula) {
		gotReason = msg.Reason
		gotEpoch = msg.RevocationEpoch
	}
	syncNebulaHookMu.Unlock()
	defer func() {
		syncNebulaHookMu.Lock()
		syncNebulaHook = prevHook
		syncNebulaHookMu.Unlock()
	}()

	var wg sync.WaitGroup
	err = d.dispatchIncomingWSFrame(context.Background(), 1, agents.NodeFrame{
		Type: "sync_nebula",
		SyncNebula: &agents.NodeSyncNebula{
			Reason:          "revoke:bad-mac",
			RevocationEpoch: 7,
		},
	}, make(chan struct{}, 1), &wg)
	wg.Wait()
	if err != nil {
		t.Fatalf("dispatchIncomingWSFrame: %v", err)
	}
	if gotReason != "revoke:bad-mac" || gotEpoch != 7 {
		t.Fatalf("unexpected hook args: %q epoch=%d", gotReason, gotEpoch)
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, core.SyncNowReqFile))
	if err != nil {
		t.Fatalf("expected sync-now.req written: %v", err)
	}
	var req core.SyncNowRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("unmarshal sync-now.req: %v", err)
	}
	if req.Reason != "revoke:bad-mac" || req.Scope != core.SyncScopeConfig {
		t.Fatalf("expected reason revoke:bad-mac with config scope, got %+v", req)
	}
}

func TestHandleSyncNebulaPersistsEpochAndScope(t *testing.T) {
	stateDir := t.TempDir()
	d, err := New(Opts{
		Device:   "office",
		APIURL:   "http://127.0.0.1:7443",
		StateDir: stateDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	d.handleSyncNebula(&agents.NodeSyncNebula{
		Reason:    "release_published",
		Scope:     core.SyncScopeRelease,
		SyncEpoch: 12,
	})
	req, err := core.ReadSyncNow(stateDir)
	if err != nil || req == nil || req.Scope != core.SyncScopeRelease || req.Reason != "release_published" {
		t.Fatalf("unexpected sync-now.req: %+v err=%v", req, err)
	}

	d2, err := New(Opts{
		Device:   "office",
		APIURL:   "http://127.0.0.1:7443",
		StateDir: stateDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	d2.loadGatewayCache()
	if d2.lastSyncEpoch != 12 {
		t.Fatalf("expected persisted lastSyncEpoch=12, got %d", d2.lastSyncEpoch)
	}
}

func TestApplyWelcomeTriggersScopedCatchupSync(t *testing.T) {
	prevSeqFn := nodeCurrentReleaseSeqFn
	prevEnabledFn := nodeReleaseUpdatesEnabledFn
	defer func() {
		nodeCurrentReleaseSeqFn = prevSeqFn
		nodeReleaseUpdatesEnabledFn = prevEnabledFn
	}()
	nodeReleaseUpdatesEnabledFn = func() bool { return true }
	nodeCurrentReleaseSeqFn = func() int64 { return 100 }

	newTestDaemon := func(t *testing.T, initialEpoch uint64) (*Daemon, string) {
		t.Helper()
		dir := t.TempDir()
		d, err := New(Opts{
			Device:   "office",
			APIURL:   "http://127.0.0.1:7443",
			StateDir: dir,
		})
		if err != nil {
			t.Fatal(err)
		}
		d.lastSyncEpoch = initialEpoch
		return d, dir
	}

	// Unchanged epoch & current release -> no sync-now.req.
	d0, dir0 := newTestDaemon(t, 5)
	d0.applyWelcome(&agents.NodeWelcome{Device: "office", Profile: "work", SyncEpoch: 5, ReleaseSeq: 100})
	if req, err := core.ReadSyncNow(dir0); err != nil || req != nil {
		t.Fatalf("expected no trigger when unchanged, got %+v err=%v", req, err)
	}

	// Advanced sync_epoch while offline -> config scope.
	d1, dir1 := newTestDaemon(t, 5)
	d1.applyWelcome(&agents.NodeWelcome{Device: "office", Profile: "work", SyncEpoch: 6, ReleaseSeq: 100})
	if req, err := core.ReadSyncNow(dir1); err != nil || req == nil || req.Scope != core.SyncScopeConfig {
		t.Fatalf("expected config trigger, got %+v err=%v", req, err)
	}

	// Newer release_seq only -> release scope (even on first connect with prevSyncEpoch=0).
	d2, dir2 := newTestDaemon(t, 0)
	d2.applyWelcome(&agents.NodeWelcome{Device: "office", Profile: "work", SyncEpoch: 6, ReleaseSeq: 200})
	if req, err := core.ReadSyncNow(dir2); err != nil || req == nil || req.Scope != core.SyncScopeRelease {
		t.Fatalf("expected release trigger, got %+v err=%v", req, err)
	}

	// Both advanced -> full scope.
	d3, dir3 := newTestDaemon(t, 5)
	d3.applyWelcome(&agents.NodeWelcome{Device: "office", Profile: "work", SyncEpoch: 7, ReleaseSeq: 200})
	if req, err := core.ReadSyncNow(dir3); err != nil || req == nil || req.Scope != core.SyncScopeFull {
		t.Fatalf("expected full trigger, got %+v err=%v", req, err)
	}
}
