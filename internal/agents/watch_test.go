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
		Target:         "mini/agy-task",
		Events:         []string{"idle", "closed"},
		AllowPending:   true,
	})
	if err != nil {
		t.Fatalf("CreateWatch: %v", err)
	}
	if w.TargetName != "agy-task" {
		t.Fatalf("unexpected watch target: %+v", w)
	}

	_, err = hub.ApplyNodeEvent("mini", NodeEventPush{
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
			Target:  "mini/agy-task",
			Events:  []string{"closed"},
			Timeout: 3,
		})
		waitDone <- res
	}()
	time.Sleep(30 * time.Millisecond)

	if err := hub.MarkSessionClosed("mini:antigravity:conv-watch-1", "archived_in_ui"); err != nil {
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
