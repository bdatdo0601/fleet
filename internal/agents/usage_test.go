package agents

import (
	"path/filepath"
	"testing"
	"time"
)

func TestUsageUpsertAntiWedgeAndOrdering(t *testing.T) {
	t.Parallel()
	hub, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	if _, err := hub.UpsertUsage(HarnessUsage{Harness: "bad harness!"}); err == nil {
		t.Fatal("expected invalid harness slug error")
	}

	// 1. Fresh ok with quota windows stays protected against transient error or empty ok within 24h.
	freshTS := time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339)
	if _, err := hub.UpsertUsage(HarnessUsage{
		Harness:   "codex",
		Device:    "laptop",
		Source:    "codex-app-server",
		Plan:      "pro",
		Status:    "ok",
		Windows:   []UsageWindow{{Label: "5h", UsedPercent: 42, WindowMins: 300}},
		UpdatedAt: freshTS,
	}); err != nil {
		t.Fatal(err)
	}
	keptErr, err := hub.UpsertUsage(HarnessUsage{
		Harness: "codex",
		Device:  "laptop",
		Status:  "error",
		Detail:  "transient timeout",
	})
	if err != nil || keptErr.Status != "ok" || len(keptErr.Windows) != 1 || keptErr.Windows[0].UsedPercent != 42 {
		t.Fatalf("expected fresh ok with windows preserved on transient error, got %+v err=%v", keptErr, err)
	}
	keptEmpty, err := hub.UpsertUsage(HarnessUsage{
		Harness: "codex",
		Device:  "laptop",
		Status:  "ok",
	})
	if err != nil || len(keptEmpty.Windows) != 1 {
		t.Fatalf("expected fresh ok windows preserved against empty ok, got %+v err=%v", keptEmpty, err)
	}

	// 2. Stale (>24h) ok snapshot must NOT stay permanently wedged when a new error arrives.
	staleTS := time.Now().UTC().Add(-25 * time.Hour).Format(time.RFC3339)
	if _, err := hub.db.Exec(`UPDATE harness_usage SET updated_at = ? WHERE harness = 'codex'`, staleTS); err != nil {
		t.Fatal(err)
	}
	unwedged, err := hub.UpsertUsage(HarnessUsage{
		Harness: "codex",
		Device:  "laptop",
		Status:  "error",
		Detail:  "auth token expired",
	})
	if err != nil || unwedged.Status != "error" || unwedged.Detail != "auth token expired" {
		t.Fatalf("expected stale ok row to allow error update, got %+v err=%v", unwedged, err)
	}

	// 3. Empty ok (0 windows) must also allow error transition immediately without wedging.
	if _, err := hub.UpsertUsage(HarnessUsage{
		Harness:   "claude",
		Device:    "laptop",
		Status:    "ok",
		UpdatedAt: freshTS,
	}); err != nil {
		t.Fatal(err)
	}
	claudeErr, err := hub.UpsertUsage(HarnessUsage{
		Harness: "claude",
		Device:  "laptop",
		Status:  "unavailable",
		Detail:  "cli missing",
	})
	if err != nil || claudeErr.Status != "unavailable" {
		t.Fatalf("expected empty-window ok to transition to unavailable, got %+v err=%v", claudeErr, err)
	}

	if _, err := hub.UpsertUsage(HarnessUsage{Harness: "antigravity", Device: "laptop", Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	list, err := hub.ListUsage()
	if err != nil || len(list) != 3 {
		t.Fatalf("ListUsage = %+v, err=%v", list, err)
	}
	if list[0].Harness != "claude" || list[1].Harness != "codex" || list[2].Harness != "antigravity" {
		t.Fatalf("unexpected canonical usage order: %+v", list)
	}
}
