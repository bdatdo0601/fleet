package assistant

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestBriefingFYIExpiryBoardCapAndLinkedTopicProtection(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.Events.Triage.BoardMaxItems = 15
	cfg.Events.Triage.OverflowMode = BoardOverflowCollapseFYI
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	baseISO := formatTimerUTC(base)
	ch, _ := eng.store.GetChannel("general")
	top, err := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Linked ongoing topic", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}

	// Action card stays forever without expiry.
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "exp-action", Category: "github", ChannelID: "general", Subject: "github:org/repo#1",
		Headline: "Action Required", Severity: "warn", State: BriefingStateActive,
		Urgency: "action", PriorityScore: 80, CreatedAt: baseISO, UpdatedAt: baseISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}

	// Linked FYI card stays alive even past expires_at because linked topic is ongoing.
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "cap-linked-fyi", Category: "slack", ChannelID: "general", Subject: "slack:T1:C1:linked",
		Headline: "Linked FYI", Severity: "info", State: BriefingStateActive,
		Urgency: "fyi", PriorityScore: 20, ExpiresAt: formatTimerUTC(base.Add(-1 * time.Hour)),
		CreatedAt: baseISO, UpdatedAt: baseISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := eng.store.LinkBriefingTopic("cap-linked-fyi", top.ID); err != nil {
		t.Fatal(err)
	}

	// 2 expired unlinked FYI cards + 15 fresh unlinked FYI cards.
	for i := range 2 {
		ts := formatTimerUTC(base.Add(time.Duration(10+i) * time.Minute))
		if _, err := eng.store.CreateBriefingItem(BriefingItem{
			ID: fmt.Sprintf("cap-exp-%d", i), Category: "slack", ChannelID: "general",
			Subject: fmt.Sprintf("slack:T1:C1:exp%d", i), Headline: fmt.Sprintf("Expired %d", i),
			Severity: "info", State: BriefingStateActive, Urgency: "fyi", PriorityScore: 30,
			ExpiresAt: formatTimerUTC(base.Add(1 * time.Hour)), CreatedAt: ts, UpdatedAt: ts,
		}, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 15 {
		ts := formatTimerUTC(base.Add(time.Duration(20+i) * time.Minute))
		if _, err := eng.store.CreateBriefingItem(BriefingItem{
			ID: fmt.Sprintf("cap-fresh-%02d", i), Category: "slack", ChannelID: "general",
			Subject: fmt.Sprintf("slack:T1:C1:f%02d", i), Headline: fmt.Sprintf("Fresh %02d", i),
			Severity: "info", State: BriefingStateActive, Urgency: "fyi", PriorityScore: 40 + i,
			ExpiresAt: formatTimerUTC(base.Add(24 * time.Hour)), CreatedAt: ts, UpdatedAt: ts,
		}, "", ""); err != nil {
			t.Fatal(err)
		}
	}

	// At +2h: 2 expired prune first, leaving 17 live -> 2 lowest-priority fresh overflow to reach cap 15.
	pruned := eng.PruneLiveBriefingBoard(base.Add(2 * time.Hour))
	if pruned != 4 {
		t.Fatalf("expected 4 pruned (2 expired + 2 overflow), got %d", pruned)
	}

	board, err := eng.GetLiveBriefingBoard(base.Add(2 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if board.Counts.Total != 15 || board.Counts.Action != 1 {
		t.Fatalf("expected 15 live items with 1 action card preserved, got %+v", board.Counts)
	}
	if !slices.ContainsFunc(board.Items, func(it BriefingItem) bool { return it.ID == "cap-linked-fyi" }) {
		t.Fatalf("expected topic-linked FYI card preserved across expiry and overflow")
	}
	exp0, _ := eng.store.GetBriefingItem("cap-exp-0")
	ovf0, _ := eng.store.GetBriefingItem("cap-fresh-00")
	if exp0.ExpiryReason != "fyi_ttl_expired" || ovf0.ExpiryReason != "board_overflow_collapsed" {
		t.Fatalf("expected expiry reasons fyi_ttl_expired / board_overflow_collapsed, got exp=%q ovf=%q", exp0.ExpiryReason, ovf0.ExpiryReason)
	}
}
