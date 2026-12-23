package cli

import (
	"path/filepath"
	"slices"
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
