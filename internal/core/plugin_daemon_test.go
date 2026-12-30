package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestPluginDaemonRequestRoundTripAndAllowlist(t *testing.T) {
	dir := t.TempDir()

	// Non-core plugins are rejected.
	if _, err := RequestPluginDaemonSync(dir, "big-boi", PluginDaemonActionRestart, "test"); err == nil {
		t.Fatal("expected error requesting daemon sync for non-core plugin")
	}

	// Core plugin request writes both plugin-daemon.req and sync-now.req.
	req, err := RequestPluginDaemonSync(dir, plugins.PocketIDPluginName, PluginDaemonActionRestart, "manual")
	if err != nil {
		t.Fatalf("RequestPluginDaemonSync: %v", err)
	}
	if req.ID == "" || req.Plugin != plugins.PocketIDPluginName || req.Action != PluginDaemonActionRestart {
		t.Fatalf("unexpected request: %+v", req)
	}
	if syncReq, err := ReadSyncNow(dir); err != nil || syncReq == nil {
		t.Fatalf("expected sync-now.req to be written, got req=%+v err=%v", syncReq, err)
	}

	pending, err := PendingPluginDaemonRequest(dir)
	if err != nil || pending == nil || pending.ID != req.ID {
		t.Fatalf("expected pending request %s, got %+v err=%v", req.ID, pending, err)
	}

	// Recording matching status clears pending state and unblocks WaitForPluginDaemonStatus.
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = RecordPluginDaemonStatus(dir, PluginDaemonStatus{
			HandledID: req.ID,
			HandledAt: registry.NowISO(),
			Plugin:    req.Plugin,
			Action:    req.Action,
			OK:        true,
		}, nil, nil)
	}()

	st, err := WaitForPluginDaemonStatus(context.Background(), dir, req.ID, 3*time.Second)
	if err != nil || st == nil || !st.OK || st.HandledID != req.ID {
		t.Fatalf("WaitForPluginDaemonStatus = (%+v, %v), want OK", st, err)
	}

	pending, err = PendingPluginDaemonRequest(dir)
	if err != nil || pending != nil {
		t.Fatalf("expected no pending request after status recorded, got %+v err=%v", pending, err)
	}

	// Symlink at plugin-daemon.req is rejected.
	symDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "fake.json")
	if err := os.WriteFile(target, []byte(`{"id":"1","plugin":"pocket-id","action":"restart"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(symDir, PluginDaemonReqFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := PendingPluginDaemonRequest(symDir); err == nil || !strings.Contains(strings.ToLower(err.Error()), "too many") && !strings.Contains(strings.ToLower(err.Error()), "symlink") {
		if err == nil {
			t.Fatal("expected PendingPluginDaemonRequest to reject symlink")
		}
	}
}
