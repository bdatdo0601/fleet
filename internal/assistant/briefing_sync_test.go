package assistant

import (
	"errors"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

type cursorFakeDeps struct {
	*fakeDeps
	cursorErr error
	cursorID  int64
	cursorSet bool
}

func (c *cursorFakeDeps) RecordDeadEvent(ev events.DeadEvent) (events.DeadEvent, error) {
	return ev, nil
}

func (c *cursorFakeDeps) ListDeadEvents(_ events.DeadEventFilter) ([]events.DeadEvent, error) {
	return nil, nil
}

func (c *cursorFakeDeps) GetDeadEvent(_ int64) (*events.DeadEvent, error) {
	return nil, errors.New("not found")
}

func (c *cursorFakeDeps) MarkDeadEventStatus(_ int64, _, _ string) (events.DeadEvent, error) {
	return events.DeadEvent{}, nil
}

func (c *cursorFakeDeps) GetConsumerCursor(_ string) (int64, bool, error) {
	if c.cursorErr != nil {
		return 0, false, c.cursorErr
	}
	return c.cursorID, c.cursorSet, nil
}

func (c *cursorFakeDeps) SetConsumerCursor(_ string, lastEventID int64) error {
	c.cursorID = lastEventID
	c.cursorSet = true
	return nil
}

func TestBriefingTopicBidirectionalSyncAndMultiTopicSpawning(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	nowISO := formatTimerUTC(time.Now().UTC())

	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-sync-1",
		Category:  "github",
		ChannelID: "general",
		Subject:   "bdatdo0601/fleet#217",
		Headline:  "PR #217 CI failed on lint",
		Summary:   "Review lint logs",
		Severity:  "warn",
		State:     BriefingStateActive,
		Urgency:   "action",
		Trusted:   true,
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}

	// 1. Spawn first topic from briefing card.
	res1, err := eng.ExecuteDigestActionWithOptions(t.Context(), "br-sync-1", DigestActionOptions{
		Action:    "open_thread",
		ChannelID: "general",
	})
	if err != nil {
		t.Fatalf("first open_thread failed: %v", err)
	}
	top1, _ := res1["topic_id"].(string)
	if top1 == "" {
		t.Fatalf("expected non-empty top1 in %+v", res1)
	}

	// 2. Spawn a second independent topic with ForceNewTopic: true (1:N).
	res2, err := eng.ExecuteDigestActionWithOptions(t.Context(), "br-sync-1", DigestActionOptions{
		Action:        "open_thread",
		ChannelID:     "general",
		ForceNewTopic: true,
	})
	if err != nil {
		t.Fatalf("second ForceNewTopic open_thread failed: %v", err)
	}
	top2, _ := res2["topic_id"].(string)
	if top2 == "" || top2 == top1 {
		t.Fatalf("expected distinct second topic, got top1=%q top2=%q", top1, top2)
	}

	// Both linked ongoing topics should surface on GetLiveBriefingBoard.
	board1, err := eng.GetLiveBriefingBoard(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(board1.Items) != 1 || len(board1.Items[0].LinkedTopics) != 2 {
		t.Fatalf("expected 1 briefing item with 2 linked topics, got %+v", board1.Items)
	}

	// 3. Closing 1 of 2 linked topics keeps the briefing active.
	doneStatus := TopicStatusDone
	closedAt := formatTimerUTC(time.Now().UTC())
	if _, err := eng.UpdateChannelTopic(t.Context(), top1, TopicPatch{Status: &doneStatus, ClosedAt: &closedAt}); err != nil {
		t.Fatal(err)
	}
	brAfterOne, err := eng.store.GetBriefingItem("br-sync-1")
	if err != nil || brAfterOne.State == BriefingStateResolved {
		t.Fatalf("expected briefing to remain live while second topic ongoing, got state=%q err=%v", brAfterOne.State, err)
	}

	// 4. Closing the remaining ongoing linked topic keeps the briefing live (does not auto-resolve).
	if _, err := eng.UpdateChannelTopic(t.Context(), top2, TopicPatch{Status: &doneStatus, ClosedAt: &closedAt}); err != nil {
		t.Fatal(err)
	}
	brAfterTwo, err := eng.store.GetBriefingItem("br-sync-1")
	if err != nil || brAfterTwo.State == BriefingStateResolved {
		t.Fatalf("expected briefing to remain live when last linked topic closed, got state=%q err=%v", brAfterTwo.State, err)
	}

	// 5. Reverse direction: ClearLiveBriefingBoard closes all linked ongoing topics.
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-sync-clear",
		Category:  "slack",
		ChannelID: "general",
		Subject:   "slack:T1:C1:t1",
		Headline:  "Alice asked about deploy",
		Severity:  "info",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Trusted:   true,
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	rA, err := eng.ExecuteDigestActionWithOptions(t.Context(), "br-sync-clear", DigestActionOptions{Action: "open_thread", ChannelID: "general"})
	if err != nil {
		t.Fatal(err)
	}
	rB, err := eng.ExecuteDigestActionWithOptions(t.Context(), "br-sync-clear", DigestActionOptions{Action: "open_thread", ChannelID: "general", ForceNewTopic: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.ClearLiveBriefingBoard("all", ""); err != nil {
		t.Fatal(err)
	}
	for _, tid := range []string{strVal(rA["topic_id"]), strVal(rB["topic_id"])} {
		tp, tErr := eng.store.GetTopic(tid)
		if tErr != nil || tp.Status != TopicStatusOngoing {
			t.Fatalf("expected topic %s to remain ongoing after non-destructive ClearLiveBriefingBoard ack, got %+v err=%v", tid, tp, tErr)
		}
	}
	brClear, bErr := eng.store.GetBriefingItem("br-sync-clear")
	if bErr != nil || brClear == nil || brClear.State != BriefingStateAcknowledged {
		t.Fatalf("expected br-sync-clear acknowledged after board clear, got %+v err=%v", brClear, bErr)
	}
}

func TestDeployCursorSafetyReopenWindowAndClosedMessageFilter(t *testing.T) {
	t.Parallel()
	oldISO := formatTimerUTC(time.Now().UTC().Add(-48 * time.Hour))
	freshISO := formatTimerUTC(time.Now().UTC().Add(-5 * time.Minute))

	cDeps := &cursorFakeDeps{
		fakeDeps: &fakeDeps{
			events: []events.Event{
				{ID: 10, Type: "github.pr.opened", CreatedAt: oldISO, OccurredAt: oldISO},
				{ID: 20, Type: "github.pr.merged", CreatedAt: freshISO, OccurredAt: freshISO},
			},
		},
		cursorErr: errors.New("rpc unavailable"),
	}
	eng := openInboxTestEngine(t, cDeps)
	src := &assistantConsumerSource{eng: eng, deps: cDeps}

	// 1. Transient RPC error must propagate instead of silently returning (0, false, nil).
	if _, _, err := src.GetConsumerCursor(filterConsumerName); err == nil {
		t.Fatal("expected GetConsumerCursor to propagate transient RPC error")
	}

	// 2. Fresh DB with no persisted cursor skips events older than 1h while keeping <1h events.
	cDeps.cursorErr = nil
	id, found, err := src.GetConsumerCursor(filterConsumerName)
	if err != nil || !found || id != 10 {
		t.Fatalf("expected cursor initialized past old event 10 (leaving fresh 20), got id=%d found=%v err=%v", id, found, err)
	}

	// 3. Reopen guard: RouteDigestPacketToOngoingTopic never matches or reopens closed (done/archived) topics.
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatal("missing general channel")
	}
	oldDone, err := eng.store.CreateTopic(Topic{
		ChannelID:      ch.ID,
		ContextEpoch:   ch.ContextEpoch,
		Title:          "Old completed work",
		Status:         TopicStatusDone,
		ActiveSessions: []string{"laptop:codex:old-sess"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, oldDone.ID)
	if res := eng.RouteDigestPacketToOngoingTopic(DigestPacket{SessionID: "laptop:codex:old-sess"}, ""); res.Topic != nil {
		t.Fatalf("expected done topic NOT to match by session, got %+v", res.Topic)
	}
	if res := eng.RouteDigestPacketToOngoingTopic(DigestPacket{}, oldDone.ID); res.Topic != nil {
		t.Fatalf("expected RouteDigestPacketToOngoingTopic not to match closed topic, got %+v", res.Topic)
	}

	// 4. ListMessagesByTopicWithOptions filters closed topics in All-messages view.
	openTop, err := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Open", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.AppendMessage(Message{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: "", Role: "user", Content: "untopiced-msg"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.AppendMessage(Message{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: openTop.ID, Role: "user", Content: "ongoing-msg"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.AppendMessage(Message{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: oldDone.ID, Role: "user", Content: "closed-msg"}); err != nil {
		t.Fatal(err)
	}

	allFiltered, err := eng.store.ListMessagesByTopicWithOptions(ch.ID, "", 50, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range allFiltered {
		if m.Content == "closed-msg" {
			t.Fatalf("expected done topic message filtered from All messages, got %+v", allFiltered)
		}
	}
	if len(allFiltered) != 2 {
		t.Fatalf("expected 2 visible messages in All view, got %d (%+v)", len(allFiltered), allFiltered)
	}
	focusedClosed, err := eng.store.ListMessagesByTopicWithOptions(ch.ID, oldDone.ID, 50, true)
	if err != nil || len(focusedClosed) != 1 || focusedClosed[0].Content != "closed-msg" {
		t.Fatalf("expected focused topic view to still include closed topic message, got %+v err=%v", focusedClosed, err)
	}
}
