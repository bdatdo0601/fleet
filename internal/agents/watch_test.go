package agents

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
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

func TestRecordSessionHandoffAndPendingWatchBinding(t *testing.T) {
	hub := openTestHub(t)

	fired := make(chan StateTransition, 4)
	hub.SetOnWatchTriggered(func(_ Watch, ev StateTransition) {
		fired <- ev
	})

	// Create pending assistant watch before session reports.
	w, err := hub.CreateWatch(CreateWatchParams{
		WatcherDevice:  AssistantDevice,
		WatcherSession: AssistantSessionID("general"),
		TopicID:        "topic-handoff-1",
		Target:         "office/worker-handoff",
		Events:         []string{"idle", "note", "closed"},
		AllowPending:   true,
		PendingOnly:    true,
	})
	if err != nil || w.TargetSession != "" {
		t.Fatalf("CreateWatch pending failed: %+v err=%v", w, err)
	}

	sess, err := hub.ApplyNodeEvent("office", NodeEventPush{
		Session: SessionSnapshot{
			Harness:      "codex",
			Backend:      BackendRex,
			RawID:        "raw-handoff-1",
			Name:         "worker-handoff",
			ExplicitName: true,
			State:        "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	gotSess, note, matchedWatch, err := hub.RecordSessionHandoff(sess.SessionID, "ready", "PR #99 opened", "Review and merge PR #99")
	if err != nil {
		t.Fatalf("RecordSessionHandoff failed: %v", err)
	}
	if gotSess.SessionID != sess.SessionID {
		t.Fatalf("expected session %s, got %s", sess.SessionID, gotSess.SessionID)
	}
	if note.Author != "handoff:codex" || !strings.Contains(note.Body, "[handoff:ready] PR #99 opened") || !strings.Contains(note.Body, "Next step: Review and merge PR #99") {
		t.Fatalf("unexpected handoff note: %+v", note)
	}
	if matchedWatch == nil || matchedWatch.ID != w.ID || matchedWatch.TopicID != "topic-handoff-1" || matchedWatch.TargetSession != sess.SessionID {
		t.Fatalf("expected pending watch bound and returned, got %+v", matchedWatch)
	}

	// Verify note + EventHandoff persisted and NO note watch trigger fired.
	select {
	case ev := <-fired:
		t.Fatalf("expected RecordSessionHandoff not to fire note watch trigger, got %+v", ev)
	case <-time.After(60 * time.Millisecond):
	}
	_, evts, err := hub.ListSessionEvents(sess.SessionID, []string{EventHandoff}, 10)
	if err != nil || len(evts) != 1 || evts[0].Kind != EventHandoff {
		t.Fatalf("expected EventHandoff persisted, got %+v err=%v", evts, err)
	}
}

func TestWatchesIgnoreWaitingProcessByDefaultAndFireOnExplicitOrIdle(t *testing.T) {
	hub := openTestHub(t)

	defaultFired := make(chan StateTransition, 4)
	hub.SetOnWatchTriggered(func(w Watch, ev StateTransition) {
		if w.WatcherSession == AssistantSessionID("general") {
			defaultFired <- ev
		}
	})

	// Default watch (events omitted -> idle, waiting_permission, waiting_question) has ExplicitEvents=false.
	defWatch, err := hub.CreateWatch(CreateWatchParams{
		WatcherDevice:  AssistantDevice,
		WatcherSession: AssistantSessionID("general"),
		Target:         "laptop/bg-worker",
		AllowPending:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if defWatch.ExplicitEvents {
		t.Fatalf("expected default watch ExplicitEvents=false, got %+v", defWatch)
	}

	// Explicit watch for waiting_process.
	explicitFired := make(chan StateTransition, 4)
	hub.SetOnWatchTriggered(func(w Watch, ev StateTransition) {
		switch w.WatcherSession {
		case AssistantSessionID("general"):
			defaultFired <- ev
		case AssistantSessionID("ops"):
			explicitFired <- ev
		}
	})
	if _, err := hub.CreateWatch(CreateWatchParams{
		WatcherDevice:  AssistantDevice,
		WatcherSession: AssistantSessionID("ops"),
		Target:         "laptop/bg-worker",
		Events:         []string{"waiting_process"},
		AllowPending:   true,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness:       "claude",
			Backend:       BackendRex,
			RawID:         "raw-bg-1",
			Name:          "bg-worker",
			ExplicitName:  true,
			State:         "waiting_process",
			PendingAction: map[string]string{"kind": "process", "detail": "1 background subagent"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-explicitFired:
		if ev.NewState != "waiting_process" {
			t.Fatalf("expected explicit watch waiting_process, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("explicit waiting_process watch did not fire")
	}
	select {
	case ev := <-defaultFired:
		t.Fatalf("default watch must not fire on waiting_process, got %+v", ev)
	case <-time.After(60 * time.Millisecond):
	}

	// Transitioning waiting_process -> idle fires the default watch.
	if _, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness:      "claude",
			Backend:      BackendRex,
			RawID:        "raw-bg-1",
			Name:         "bg-worker",
			ExplicitName: true,
			State:        "idle",
		},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-defaultFired:
		if ev.OldState != "waiting_process" || ev.NewState != "idle" {
			t.Fatalf("expected waiting_process -> idle watch event, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("default watch did not fire on waiting_process -> idle")
	}

	// Closing does NOT fire the default watch, while an explicit closed watch DOES fire.
	explicitCloseFired := make(chan StateTransition, 4)
	hub.SetOnWatchTriggered(func(w Watch, ev StateTransition) {
		switch w.WatcherSession {
		case AssistantSessionID("general"):
			defaultFired <- ev
		case AssistantSessionID("explicit-close"):
			explicitCloseFired <- ev
		}
	})
	if _, err := hub.CreateWatch(CreateWatchParams{
		WatcherDevice:  AssistantDevice,
		WatcherSession: AssistantSessionID("explicit-close"),
		Target:         "laptop/bg-worker",
		Events:         []string{"closed"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := hub.MarkSessionClosed("laptop:claude:raw-bg-1", "session_end_hook"); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-explicitCloseFired:
		if ev.NewState != "closed" || ev.CloseReason != "session_end_hook" {
			t.Fatalf("expected explicit closed watch event, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("explicit closed watch did not fire")
	}
	select {
	case ev := <-defaultFired:
		t.Fatalf("default watch must not fire on closed, got %+v", ev)
	case <-time.After(60 * time.Millisecond):
	}
	if remaining, err := hub.ListWatches(AssistantDevice, AssistantSessionID("general"), ""); err != nil || len(remaining) != 0 {
		t.Fatalf("expected default watch cleaned up on permanent close, got %+v err=%v", remaining, err)
	}
}

func TestAddSessionNoteBroadcastsToWatchSubsAndLiveTTLAndSnapshotPartialFailure(t *testing.T) {
	t.Parallel()
	hub := openTestHub(t)

	sess, err := hub.ApplyNodeEvent("mac-online", NodeEventPush{
		Session: SessionSnapshot{
			Harness: "claude", Backend: BackendRex, RawID: "note-1", Name: "note-watch", ExplicitName: true, State: "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. AddSessionNote wakes WaitForSessionEvent waiting on "note".
	waitDone := make(chan WatchWaitResult, 1)
	go func() {
		res, wErr := hub.WaitForSessionEvent(context.Background(), WatchWaitParams{
			Target:  sess.SessionID,
			Events:  []string{"note"},
			Timeout: 3.0,
		})
		if wErr == nil {
			waitDone <- res
		}
	}()
	time.Sleep(40 * time.Millisecond)
	if _, err := hub.AddSessionNote(sess.SessionID, "ops", "checkpoint reached"); err != nil {
		t.Fatalf("AddSessionNote: %v", err)
	}
	select {
	case res := <-waitDone:
		if !res.Matched || res.Event == nil || res.Event.NewState != "note" {
			t.Fatalf("expected WaitForSessionEvent to match note transition, got %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("AddSessionNote did not broadcast note transition to watchSubs")
	}

	// 2. Online device unifies Live=true between ListSessions and SweepStaleSessions up to AgentOnlineActiveSeconds.
	hub.SetOnlineDevicesFn(func() map[string]bool { return map[string]bool{"mac-online": true} })
	staleBeyondOffline := time.Now().UTC().Add(-time.Duration(paths.AgentIdleActiveSeconds+120) * time.Second).Format("2006-01-02T15:04:05+00:00")
	if _, err := hub.db.Exec(`UPDATE sessions SET state = 'idle', updated_at = ? WHERE session_id = ?`, staleBeyondOffline, sess.SessionID); err != nil {
		t.Fatal(err)
	}
	hub.SweepStaleSessions(time.Now().UTC())
	gotSess, err := hub.GetSession(sess.SessionID)
	if err != nil || !gotSess.Live || gotSess.State != "idle" {
		t.Fatalf("expected online session to stay Live=true matching SweepStaleSessions, got %+v err=%v", gotSess, err)
	}

	// 3. ApplyNodeSnapshot FullSync preserves seen[sid] even when upsertSnapshotLocked fails for that session.
	if _, err := hub.db.Exec(`
		CREATE TRIGGER fail_upsert_note1 BEFORE UPDATE ON sessions
		WHEN NEW.session_id = '` + sess.SessionID + `' AND NEW.state = 'idle' AND NEW.title = 'trigger-fail'
		BEGIN
			SELECT RAISE(ABORT, 'simulated partial upsert failure');
		END
	`); err != nil {
		t.Fatal(err)
	}
	if err := hub.ApplyNodeSnapshot("mac-online", NodeSnapshot{
		FullSync: true,
		Sessions: []SessionSnapshot{
			{
				Harness: "claude",
				Backend: BackendRex,
				RawID:   "note-1",
				Title:   "trigger-fail",
				State:   "idle",
			},
		},
	}); err != nil {
		t.Fatalf("ApplyNodeSnapshot: %v", err)
	}
	stillOpen, err := hub.GetSession(sess.SessionID)
	if err != nil || stillOpen.State == "closed" {
		t.Fatalf("expected partial upsert failure not to drop seen[sid] and falsely close session, got %+v err=%v", stillOpen, err)
	}
}
