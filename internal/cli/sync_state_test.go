package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
)

func TestSyncStateCollectAndHousekeeping(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	statePath := filepath.Join(t.TempDir(), "sync-state.json")

	st := loadSyncState(statePath)
	if !isHousekeepingDue(st, time.Now()) {
		t.Fatal("expected housekeeping due when LastFullSyncAt is empty")
	}

	// Two pending requests with config + release merge to full.
	if err := core.RequestSyncNowScoped(dirA, "tls_changed", core.SyncScopeConfig); err != nil {
		t.Fatal(err)
	}
	if err := core.RequestSyncNowScoped(dirB, "welcome_release", core.SyncScopeRelease); err != nil {
		t.Fatal(err)
	}
	scope, reasons, found := collectPendingSyncReqs([]string{dirA, dirB}, &st)
	if !found || scope != core.SyncScopeFull || len(reasons) != 2 {
		t.Fatalf("collectPendingSyncReqs = scope=%q reasons=%v found=%v", scope, reasons, found)
	}
	if err := saveSyncState(statePath, st); err != nil {
		t.Fatal(err)
	}

	// Reloaded state remembers handled IDs.
	reloaded := loadSyncState(statePath)
	if _, _, foundAgain := collectPendingSyncReqs([]string{dirA, dirB}, &reloaded); foundAgain {
		t.Fatal("expected already-handled IDs not to re-trigger")
	}

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	reloaded.LastFullSyncAt = now.Add(-5 * time.Minute).Format(time.RFC3339)
	if isHousekeepingDue(reloaded, now) {
		t.Fatal("expected housekeeping NOT due after 5m")
	}
	reloaded.LastFullSyncAt = now.Add(-paths.FullHousekeepingInterval).Format(time.RFC3339)
	if !isHousekeepingDue(reloaded, now) {
		t.Fatal("expected housekeeping due at FullHousekeepingInterval")
	}
}

func TestExecuteScheduledSyncCoalescingAndLightProbes(t *testing.T) {
	reqDir := t.TempDir()
	statePath := filepath.Join(t.TempDir(), "sync-state.json")
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	// 1. Seed a config request; during its pass, write a release request -> coalesced into a 2nd pass.
	if err := core.RequestSyncNowScoped(reqDir, "set_group:office", core.SyncScopeConfig); err != nil {
		t.Fatal(err)
	}
	var passes []string
	err := executeScheduledSync(scheduledSyncDeps{
		statePath:      statePath,
		reqDirs:        []string{reqDir},
		isLighthouse:   true,
		updatesEnabled: true,
		nowFn:          func() time.Time { return now },
		runPass: func(scope, _ string, _ *syncState) (bool, error) {
			passes = append(passes, scope)
			if len(passes) == 1 {
				time.Sleep(2 * time.Millisecond)
				if err := core.RequestSyncNowScoped(reqDir, "release_check", core.SyncScopeRelease); err != nil {
					return false, err
				}
			}
			return false, nil
		},
	})
	if err != nil {
		t.Fatalf("executeScheduledSync(coalesce): %v", err)
	}
	if !slices.Equal(passes, []string{core.SyncScopeConfig, core.SyncScopeRelease}) {
		t.Fatalf("passes = %v, want [config release]", passes)
	}

	// 2. When no pending requests and housekeeping not due:
	//    - Lighthouse runs lightweight probeRelease with saved ReleaseETag.
	//    - Peer runs neither probe nor full pass.
	st := loadSyncState(statePath)
	st.LastFullSyncAt = now.Add(-2 * time.Minute).Format(time.RFC3339)
	st.ReleaseETag = `"etag-555"`
	if err := saveSyncState(statePath, st); err != nil {
		t.Fatal(err)
	}

	var probedETag string
	var fullRan bool
	err = executeScheduledSync(scheduledSyncDeps{
		statePath:      statePath,
		reqDirs:        []string{reqDir},
		isLighthouse:   true,
		updatesEnabled: true,
		nowFn:          func() time.Time { return now },
		runPass: func(string, string, *syncState) (bool, error) {
			fullRan = true
			return false, nil
		},
		probeRelease: func(ifNoneMatch string, _ *syncState) error {
			probedETag = ifNoneMatch
			return nil
		},
	})
	if err != nil {
		t.Fatalf("executeScheduledSync(lighthouse probe): %v", err)
	}
	if fullRan || probedETag != `"etag-555"` {
		t.Fatalf("expected lightweight probe with etag-555 (no full pass), fullRan=%v probedETag=%q", fullRan, probedETag)
	}

	probedETag = ""
	err = executeScheduledSync(scheduledSyncDeps{
		statePath:      statePath,
		reqDirs:        []string{reqDir},
		isLighthouse:   false,
		updatesEnabled: true,
		nowFn:          func() time.Time { return now },
		runPass: func(string, string, *syncState) (bool, error) {
			fullRan = true
			return false, nil
		},
		probeRelease: func(ifNoneMatch string, _ *syncState) error {
			probedETag = ifNoneMatch
			return nil
		},
	})
	if err != nil {
		t.Fatalf("executeScheduledSync(peer idle): %v", err)
	}
	if fullRan || probedETag != "" {
		t.Fatalf("expected peer idle tick to be a no-op, fullRan=%v probedETag=%q", fullRan, probedETag)
	}
}

func TestCLIReleaseCheck(t *testing.T) {
	etc := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etc)

	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/release/check" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		calls++
		if calls == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "triggered": true, "cooldown_seconds": 0})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "triggered": false, "cooldown_seconds": 12})
	}))
	defer srv.Close()

	nodeBytes, _ := json.Marshal(map[string]string{"name": "laptop", "api": srv.URL})
	if err := os.WriteFile(filepath.Join(etc, "fleet.json"), nodeBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	var out1, err1 bytes.Buffer
	if code := Run([]string{"release", "check"}, &IO{Stdin: strings.NewReader(""), Stdout: &out1, Stderr: &err1}); code != 0 {
		t.Fatalf("release check (1) code=%d stderr=%s", code, err1.String())
	}
	if !strings.Contains(out1.String(), "triggered") {
		t.Fatalf("expected triggered output, got %q", out1.String())
	}

	var out2, err2 bytes.Buffer
	if code := Run([]string{"release", "check"}, &IO{Stdin: strings.NewReader(""), Stdout: &out2, Stderr: &err2}); code != 0 {
		t.Fatalf("release check (2) code=%d stderr=%s", code, err2.String())
	}
	if !strings.Contains(out2.String(), "cooldown 12s") {
		t.Fatalf("expected cooldown output, got %q", out2.String())
	}
}
