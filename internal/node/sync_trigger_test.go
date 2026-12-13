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
	if req.Reason != "revoke:bad-mac" {
		t.Fatalf("expected reason revoke:bad-mac, got %+v", req)
	}
}
