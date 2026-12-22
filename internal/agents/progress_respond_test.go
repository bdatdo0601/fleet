package agents

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestLiveProgressMigrationZeroEventBloatAndRespondCapability(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "agents.db")

	// Simulate a pre-existing v2 SQLite DB without live_progress_json.
	db, err := registry.OpenSQLite(dbPath, "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		PRAGMA user_version = 2;
		CREATE TABLE sessions (
			session_id TEXT PRIMARY KEY,
			device TEXT NOT NULL,
			harness TEXT NOT NULL,
			backend TEXT NOT NULL DEFAULT '',
			raw_id TEXT NOT NULL,
			full_raw_id TEXT NOT NULL DEFAULT '',
			pid INTEGER,
			cwd TEXT NOT NULL DEFAULT '',
			repo TEXT NOT NULL DEFAULT '',
			branch TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT 'working',
			stop_reason TEXT NOT NULL DEFAULT '',
			close_reason TEXT NOT NULL DEFAULT '',
			state_changed_at TEXT NOT NULL DEFAULT '',
			pending_action_json TEXT NOT NULL DEFAULT '',
			capabilities_json TEXT NOT NULL DEFAULT '{}',
			title TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL DEFAULT '',
			custom_name INTEGER NOT NULL DEFAULT 0,
			summary TEXT NOT NULL DEFAULT '',
			git_status TEXT NOT NULL DEFAULT '',
			git_diff_stat TEXT NOT NULL DEFAULT '',
			transcript_path TEXT NOT NULL DEFAULT '',
			last_digest_json TEXT NOT NULL DEFAULT '',
			turn_count INTEGER NOT NULL DEFAULT 0,
			started_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
	`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	h, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open existing v2 DB failed: %v", err)
	}
	defer func() { _ = h.Close() }()

	var mu sync.Mutex
	var progressCallbacks []Session
	h.SetOnProgress(func(s Session) {
		mu.Lock()
		progressCallbacks = append(progressCallbacks, s)
		mu.Unlock()
	})

	caps := ComputeEffectiveCapabilities(ProfileFor("codex", BackendRex), true, "")
	if _, err := h.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness:      "codex",
			Backend:      BackendRex,
			RawID:        "cdx-1",
			State:        "working",
			Capabilities: caps,
		},
	}); err != nil {
		t.Fatalf("ApplyNodeEvent seed working failed: %v", err)
	}
	if _, err := h.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventProgressUpdate,
		Summary:   "Editing driver",
		Session: SessionSnapshot{
			Harness:      "codex",
			Backend:      BackendRex,
			RawID:        "cdx-1",
			State:        "working",
			Capabilities: caps,
			LiveProgress: &LiveProgress{
				Phase:        "Editing driver",
				FilesTouched: []string{"driver.go"},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyNodeEvent progress_update failed: %v", err)
	}

	mu.Lock()
	cbCount := len(progressCallbacks)
	mu.Unlock()
	if cbCount != 2 {
		t.Fatalf("expected 2 SetOnProgress callbacks, got %d", cbCount)
	}

	detail, err := h.GetSessionDetail("laptop:codex:cdx-1", 30)
	if err != nil {
		t.Fatal(err)
	}
	if detail.LiveProgress == nil || detail.LiveProgress.Phase != "Editing driver" {
		t.Fatalf("expected persisted LiveProgress on session, got %+v", detail.LiveProgress)
	}
	if len(detail.Events) != 1 || detail.Events[0].Kind != EventStateUpdate {
		t.Fatalf("expected progress_update NOT to insert extra event into session_events, got %+v", detail.Events)
	}

	// EvaluateRespondPendingCapability enforces waiting state & matching action_id.
	if capErr := EvaluateRespondPendingCapability(detail.Session, ""); capErr == nil || capErr.Code != ErrCodeActionResolved {
		t.Fatalf("expected action_already_resolved on working session, got %+v", capErr)
	}

	waitingSess, err := h.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness:       "codex",
			Backend:       BackendRex,
			RawID:         "cdx-1",
			State:         "waiting_permission",
			Capabilities:  caps,
			PendingAction: map[string]string{"kind": "permission", "tool": "commandExecution", "detail": "go test", "action_id": "codex-as:7"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if capErr := EvaluateRespondPendingCapability(waitingSess, "codex-as:7"); capErr != nil {
		t.Fatalf("expected matching action_id allowed, got %+v", capErr)
	}
	if capErr := EvaluateRespondPendingCapability(waitingSess, "codex-as:stale"); capErr == nil || capErr.Code != ErrCodeActionResolved {
		t.Fatalf("expected action_already_resolved for stale action_id, got %+v", capErr)
	}

	// Transitioning to idle clears stale LiveProgress even without a new digest.
	idleSess, err := h.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness:      "codex",
			Backend:      BackendRex,
			RawID:        "cdx-1",
			State:        "idle",
			Capabilities: caps,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if idleSess.LiveProgress != nil {
		t.Fatalf("expected LiveProgress cleared on idle transition, got %+v", idleSess.LiveProgress)
	}

	// State transitions also trigger SetOnProgress so open drawers receive rich snapshots.
	mu.Lock()
	totalCB := len(progressCallbacks)
	mu.Unlock()
	if totalCB < 3 {
		t.Fatalf("expected SetOnProgress called on progress + waiting + idle transitions (>=3), got %d", totalCB)
	}
}

func TestRemoteMetadataMigrationAndSanitizeRemoteURL(t *testing.T) {
	if got := sanitizeRemoteURL("https://claude.ai/code/session_abc123"); got != "https://claude.ai/code/session_abc123" {
		t.Fatalf("expected valid https remote URL preserved, got %q", got)
	}
	agyConvURL := "https://antigravity.google.com/r/48240b1a-v2?p=c%2F74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc"
	if got := sanitizeRemoteURL(agyConvURL); got != agyConvURL {
		t.Fatalf("expected Antigravity remote URL preserved, got %q", got)
	}
	if got := sanitizeRemoteURL("https://antigravity.google/r/48240b1a-v2?p=c%2F74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc"); got != agyConvURL {
		t.Fatalf("expected antigravity.google remote URL normalized to antigravity.google.com, got %q", got)
	}
	if got := ProfileFor("antigravity", BackendRex).RemoteUI; got != "antigravity_remote_control" {
		t.Fatalf("expected antigravity:rex remote_ui antigravity_remote_control, got %q", got)
	}
	if got := ProfileFor("antigravity", BackendTmux).RemoteUI; got != "antigravity_remote_control" {
		t.Fatalf("expected antigravity:tmux remote_ui antigravity_remote_control, got %q", got)
	}
	for _, bad := range []string{
		"",
		"http://claude.ai/code/session_abc",
		"javascript:alert(1)",
		"data:text/html,hi",
		"https:///missing-host",
	} {
		if got := sanitizeRemoteURL(bad); got != "" {
			t.Fatalf("expected unsafe/invalid remote URL %q rejected, got %q", bad, got)
		}
	}

	dbPath := filepath.Join(t.TempDir(), "agents.db")
	h, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()

	sess, err := h.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness:    "claude",
			Backend:    BackendRex,
			RawID:      "cl-meta-1",
			State:      "working",
			RemoteURL:  "https://claude.ai/code/session_xyz789",
			RexSession: "claude-fix",
			RexBlock:   "blk-1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sess.RemoteURL != "https://claude.ai/code/session_xyz789" || sess.RexSession != "claude-fix" || sess.RexBlock != "blk-1" {
		t.Fatalf("unexpected persisted remote metadata: %+v", sess)
	}

	// Subsequent snapshot omitting remote metadata preserves existing values.
	updated, err := h.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness:   "claude",
			Backend:   BackendRex,
			RawID:     "cl-meta-1",
			State:     "idle",
			RemoteURL: "javascript:evil()",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.RemoteURL != "https://claude.ai/code/session_xyz789" || updated.RexSession != "claude-fix" || updated.RexBlock != "blk-1" {
		t.Fatalf("expected existing remote metadata preserved and unsafe URL ignored, got %+v", updated)
	}
}
