package agents

import (
	"testing"
	"time"
)

// Regression tests for counterexamples found by specs/tla (see specs/tla/REPORT.md).

func pushState(t *testing.T, h *Hub, kind, rawID, state string, pending map[string]string) Session {
	t.Helper()
	s, err := h.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: kind,
		Session:   SessionSnapshot{Harness: "claude", RawID: rawID, State: state, PendingAction: pending},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fullSync(t *testing.T, h *Hub, sessions ...SessionSnapshot) {
	t.Helper()
	if err := h.ApplyNodeSnapshot("laptop", NodeSnapshot{Sessions: sessions, FullSync: true}); err != nil {
		t.Fatal(err)
	}
}

// F1: a row closed by the stale sweep reopens on the node's next snapshot; a deliberate close does not.
func TestSnapshotReopensOnlyStaleClosedRows(t *testing.T) {
	h := openTestHub(t)
	pushState(t, h, EventTurnDigest, "stale1", "idle", nil)
	pushState(t, h, EventStateUpdate, "kill1", "idle", nil)
	if err := h.MarkSessionClosed("laptop:claude:kill1", "killed"); err != nil {
		t.Fatal(err)
	}
	h.SweepStaleSessions(time.Now().Add(2 * time.Hour)) // past every offline TTL (paths.Agent*ActiveSeconds)
	if s, _ := h.GetSession("laptop:claude:stale1"); s.State != "closed" || s.CloseReason != closeReasonStale {
		t.Fatalf("sweep: got %s/%s, want closed/%s", s.State, s.CloseReason, closeReasonStale)
	}

	fullSync(t, h,
		SessionSnapshot{Harness: "claude", RawID: "stale1", State: "idle"},
		SessionSnapshot{Harness: "claude", RawID: "kill1", State: "idle"},
	)
	if s, _ := h.GetSession("laptop:claude:stale1"); s.State != "idle" {
		t.Fatalf("stale-closed row after snapshot: got %s, want idle", s.State)
	}
	if s, _ := h.GetSession("laptop:claude:kill1"); s.State != "closed" {
		t.Fatalf("killed row after snapshot: got %s, want closed", s.State)
	}
}

// F4: two transitions into the same watched state within one second each fire the watch.
func TestWatchFiresForEachTransitionInSameSecond(t *testing.T) {
	h := openTestHub(t)
	var fired []StateTransition
	h.SetOnWatchTriggered(func(_ Watch, ev StateTransition) { fired = append(fired, ev) })
	pushState(t, h, EventStateUpdate, "w1", "working", nil)
	if _, err := h.CreateWatch(CreateWatchParams{WatcherDevice: "laptop", WatcherSession: "assistant:general", Target: "laptop:claude:w1"}); err != nil {
		t.Fatal(err)
	}
	for time.Now().Nanosecond() > 200_000_000 { // stay inside one wall-clock second
		time.Sleep(10 * time.Millisecond)
	}
	pushState(t, h, EventStateUpdate, "w1", "waiting_permission", map[string]string{"kind": "permission", "tool": "Bash", "detail": "rm a"})
	pushState(t, h, EventStateUpdate, "w1", "working", nil)
	pushState(t, h, EventStateUpdate, "w1", "waiting_permission", map[string]string{"kind": "permission", "tool": "Bash", "detail": "rm b"})
	pushState(t, h, EventStateUpdate, "w1", "waiting_permission", map[string]string{"kind": "permission", "tool": "Bash", "detail": "rm c"})

	if len(fired) != 3 {
		t.Fatalf("watch fired %d times, want 3: %+v", len(fired), fired)
	}
	if fired[0].ChangedAt != fired[2].ChangedAt {
		t.Skipf("transitions crossed a second boundary (%s vs %s)", fired[0].ChangedAt, fired[2].ChangedAt)
	}
}

// F2/F3 (spawn path): a spawn RPC snapshot never overwrites a row the ordered node stream already wrote.
func TestApplySpawnSnapshotKeepsNewerRow(t *testing.T) {
	h := openTestHub(t)
	pushState(t, h, EventTurnDigest, "sp1", "idle", nil)
	s, err := h.ApplySpawnSnapshot("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session:   SessionSnapshot{Harness: "claude", RawID: "sp1", State: "working"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.State != "idle" {
		t.Fatalf("existing row: got %s, want idle", s.State)
	}

	s, err = h.ApplySpawnSnapshot("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session:   SessionSnapshot{Harness: "claude", RawID: "sp2", State: "working"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.State != "working" || s.SessionID != "laptop:claude:sp2" {
		t.Fatalf("missing row: got %s %s, want laptop:claude:sp2 working", s.SessionID, s.State)
	}
}

// F4 (progress_update state transitions): state-changing progress updates emit a session_events
// row so EventID > 0 and watch keys do not collide on e0, while non-transition progress updates
// still avoid bloating session_events.
func TestProgressUpdateStateTransitionEmitsUniqueEventIDForWatches(t *testing.T) {
	h := openTestHub(t)
	var fired []StateTransition
	h.SetOnWatchTriggered(func(_ Watch, ev StateTransition) { fired = append(fired, ev) })

	pushState(t, h, EventStateUpdate, "pw1", "idle", nil)
	if _, err := h.CreateWatch(CreateWatchParams{
		WatcherDevice:  "laptop",
		WatcherSession: "assistant:general",
		Target:         "laptop:claude:pw1",
		Events:         []string{"working"},
	}); err != nil {
		t.Fatal(err)
	}

	for time.Now().Nanosecond() > 200_000_000 {
		time.Sleep(10 * time.Millisecond)
	}
	// First idle -> working transition via EventProgressUpdate.
	pushState(t, h, EventProgressUpdate, "pw1", "working", nil)
	// Same-state progress update must NOT emit a session_events row.
	if _, err := h.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventProgressUpdate,
		Session: SessionSnapshot{
			Harness:      "claude",
			RawID:        "pw1",
			State:        "working",
			LiveProgress: &LiveProgress{Phase: "still working"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	pushState(t, h, EventStateUpdate, "pw1", "idle", nil)
	// Second idle -> working transition via EventProgressUpdate within the same second.
	pushState(t, h, EventProgressUpdate, "pw1", "working", nil)

	if len(fired) != 2 {
		t.Fatalf("expected watch to fire twice across progress_update transitions, got %d: %+v", len(fired), fired)
	}
	if fired[0].EventID <= 0 || fired[1].EventID <= 0 || fired[0].EventID == fired[1].EventID {
		t.Fatalf("expected distinct positive EventIDs, got %d and %d", fired[0].EventID, fired[1].EventID)
	}

	detail, err := h.GetSessionDetail("laptop:claude:pw1", 20)
	if err != nil {
		t.Fatal(err)
	}
	// Expect 4 state_update events (initial seed + two idle->working from progress_update + one working->idle) and 0 progress_update bloat rows.
	if len(detail.Events) != 4 {
		t.Fatalf("expected 4 transition events (no non-transition progress bloat), got %+v", detail.Events)
	}
}
