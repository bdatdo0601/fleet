package agents

import (
	"context"
	"testing"
	"time"
)

func TestWatchesFireOnTransitionAndArchiveClose(t *testing.T) {
	hub := openTestHub(t)

	fired := make(chan StateTransition, 4)
	hub.SetOnWatchTriggered(func(_ Watch, ev StateTransition) {
		fired <- ev
	})

	w, err := hub.CreateWatch(CreateWatchParams{
		WatcherDevice:  AssistantDevice,
		WatcherSession: AssistantSessionID("general"),
		Target:         "lighthouse/agy-task",
		Events:         []string{"idle", "closed"},
		AllowPending:   true,
	})
	if err != nil {
		t.Fatalf("CreateWatch: %v", err)
	}
	if w.TargetName != "agy-task" {
		t.Fatalf("unexpected watch target: %+v", w)
	}

	_, err = hub.ApplyNodeEvent("lighthouse", NodeEventPush{
		Session: SessionSnapshot{
			Harness:      "agy",
			Backend:      BackendApp,
			RawID:        "conv-watch-1",
			Name:         "agy-task",
			ExplicitName: true,
			State:        "idle",
			LastDigest:   &TurnDigest{FinalAssistant: "Done"},
		},
		EventKind: EventTurnDigest,
	})
	if err != nil {
		t.Fatalf("ApplyNodeEvent idle: %v", err)
	}

	select {
	case ev := <-fired:
		if ev.NewState != "idle" || ev.LastAssistant != "Done" {
			t.Fatalf("unexpected watch event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not fire on idle")
	}

	// WaitForSessionEvent catches archived_in_ui close.
	waitDone := make(chan WatchWaitResult, 1)
	go func() {
		res, _ := hub.WaitForSessionEvent(context.Background(), WatchWaitParams{
			Target:  "lighthouse/agy-task",
			Events:  []string{"closed"},
			Timeout: 3,
		})
		waitDone <- res
	}()
	time.Sleep(30 * time.Millisecond)

	if err := hub.MarkSessionClosed("lighthouse:antigravity:conv-watch-1", "archived_in_ui"); err != nil {
		t.Fatalf("MarkSessionClosed: %v", err)
	}

	select {
	case res := <-waitDone:
		if !res.Matched || res.Event == nil || res.Event.CloseReason != "archived_in_ui" {
			t.Fatalf("unexpected wait result: %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitForSessionEvent timed out")
	}
}

func TestWatchDedupPreserveStaleAndNotes(t *testing.T) {
	hub := openTestHub(t)

	fired := make(chan StateTransition, 8)
	hub.SetOnWatchTriggered(func(_ Watch, ev StateTransition) {
		fired <- ev
	})

	sess, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		Session: SessionSnapshot{
			Harness:      "claude",
			Backend:      BackendRex,
			RawID:        "raw-watch-dur",
			Name:         "watch-dur",
			ExplicitName: true,
			State:        "working",
		},
		EventKind: EventStateUpdate,
	})
	if err != nil {
		t.Fatal(err)
	}

	// CreateWatch deduplicates repeated watches on the same (watcher_session, target_session).
	w1, err := hub.CreateWatch(CreateWatchParams{
		WatcherDevice:  AssistantDevice,
		WatcherSession: AssistantSessionID("general"),
		TopicID:        "top-1",
		Target:         "laptop/watch-dur",
		Events:         []string{"idle", "closed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	w2, err := hub.CreateWatch(CreateWatchParams{
		WatcherDevice:  AssistantDevice,
		WatcherSession: AssistantSessionID("general"),
		Target:         sess.SessionID,
		Events:         []string{"idle", "note", "closed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if w1.ID != w2.ID {
		t.Fatalf("expected deduplicated watch ID %q, got %q", w1.ID, w2.ID)
	}
	watches, err := hub.ListWatches(AssistantDevice, AssistantSessionID("general"), "")
	if err != nil || len(watches) != 1 || len(watches[0].Events) != 3 {
		t.Fatalf("expected 1 merged watch with 3 events, got %+v err=%v", watches, err)
	}

	// Assistant-authored notes must NOT trigger watch wakeup; session-authored notes MUST trigger "note".
	if _, err := hub.AddSessionNote(sess.SessionID, "assistant:general", "internal check"); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-fired:
		t.Fatalf("assistant-authored note should not wake watcher, got %+v", ev)
	case <-time.After(60 * time.Millisecond):
	}

	if _, err := hub.AddSessionNote(sess.SessionID, "claude", "PR #15155 merged"); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-fired:
		if ev.NewState != "note" || ev.LastAssistant != "PR #15155 merged" {
			t.Fatalf("unexpected note watch event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session note did not trigger watch")
	}

	// stale_timeout fires the watch but preserves it so later completions still deliver.
	oldTS := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05+00:00")
	if _, err := hub.db.Exec("UPDATE sessions SET updated_at = ? WHERE session_id = ?", oldTS, sess.SessionID); err != nil {
		t.Fatal(err)
	}
	hub.SweepStaleSessions(time.Now().UTC())
	select {
	case ev := <-fired:
		if ev.NewState != "closed" || ev.CloseReason != "stale_timeout" {
			t.Fatalf("expected stale_timeout close event, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stale_timeout did not fire watch")
	}
	afterStale, _ := hub.ListWatches(AssistantDevice, AssistantSessionID("general"), "")
	if len(afterStale) != 1 {
		t.Fatalf("expected watch preserved across stale_timeout, got %+v", afterStale)
	}

	// Session resumes and finishes a turn -> preserved watch still fires!
	if err := hub.ApplyNodeSnapshot("laptop", NodeSnapshot{
		FullSync: true,
		Sessions: []SessionSnapshot{{
			Harness:    "claude",
			Backend:    BackendRex,
			RawID:      "raw-watch-dur",
			State:      "idle",
			LastDigest: &TurnDigest{TurnNumber: 2, FinalAssistant: "Merged PR #15157."},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-fired:
		if ev.NewState != "idle" || ev.LastAssistant != "Merged PR #15157." {
			t.Fatalf("expected resumed idle event on preserved watch, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("preserved watch did not fire after session resumed")
	}

	// Real close deletes the watch.
	if err := hub.MarkSessionClosed(sess.SessionID, "session_end_hook"); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-fired:
		if ev.NewState != "closed" || ev.CloseReason != "session_end_hook" {
			t.Fatalf("expected session_end_hook close event, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("real close did not fire watch")
	}
	afterRealClose, _ := hub.ListWatches(AssistantDevice, AssistantSessionID("general"), "")
	if len(afterRealClose) != 0 {
		t.Fatalf("expected watch deleted after real close, got %+v", afterRealClose)
	}
}
