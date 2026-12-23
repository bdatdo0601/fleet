package assistant

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func assertHTTPConflict(t *testing.T, err error, context string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected 409 conflict error, got nil", context)
	}
	ae, ok := errors.AsType[*AssistantError](err)
	if !ok || ae.Status != http.StatusConflict {
		t.Fatalf("%s: expected HTTP 409 AssistantError, got %T (%v)", context, err, err)
	}
}

func TestZeroDeadTopicRevivalAndContinuationTopics(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	nowISO := formatTimerUTC(time.Now().UTC())

	closedDone, err := eng.store.CreateTopic(Topic{
		ChannelID:      ch.ID,
		ContextEpoch:   ch.ContextEpoch,
		Title:          "Fix Auth PR",
		Slug:           "fix-auth-pr",
		Status:         TopicStatusDone,
		Summary:        "Initial fix",
		ClosingSummary: "PR #123 merged safely",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertTopicKey(closedDone.ID, "github:org/repo#123"); err != nil {
		t.Fatal(err)
	}
	closedArchived, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Old Thread",
		Slug:         "old-thread",
		Status:       TopicStatusArchived,
		Summary:      "Archived context",
	})
	if err != nil {
		t.Fatal(err)
	}
	oldMsg, err := eng.store.AppendMessage(Message{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: closedArchived.ID, Role: "assistant", Content: "Final archived answer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-cont", Category: "github", ChannelID: ch.ID, Subject: "org/repo#123",
		Headline: "PR #123 follow-up", Severity: "info", State: BriefingStateActive, Urgency: "fyi",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.LinkBriefingTopic("br-cont", closedDone.ID)

	// 1. Router never selects closed topics as Topic, but exposes read-only Predecessor within 7 days.
	evRes := eng.RouteEventToOngoingTopic(events.Event{
		Type: "github.pr.comment", Subject: "github:org/repo#123",
	})
	if evRes.Topic != nil || evRes.Predecessor == nil || evRes.Predecessor.ID != closedDone.ID {
		t.Fatalf("expected nil Topic and Predecessor=%s from RouteEventToOngoingTopic, got %+v", closedDone.ID, evRes)
	}
	pktRes := eng.RouteDigestPacketToOngoingTopic(DigestPacket{
		Subject: "github:org/repo#123", TraceKey: "github:org/repo#123",
	}, "")
	if pktRes.Topic != nil || pktRes.Predecessor == nil || pktRes.Predecessor.ID != closedDone.ID {
		t.Fatalf("expected nil Topic and Predecessor=%s from RouteDigestPacketToOngoingTopic, got %+v", closedDone.ID, pktRes)
	}

	// 2. TouchTopic never reopens closed topics.
	if err := eng.store.TouchTopic(closedDone.ID, "ignored touch"); err != nil {
		t.Fatal(err)
	}
	if got, _ := eng.store.GetTopic(closedDone.ID); got.Status != TopicStatusDone {
		t.Fatalf("expected TouchTopic not to reopen done topic, got %+v", got)
	}

	// 3. UpdateTopic, ReassignMessageTopic, and MergeTopics return 409 on closed targets.
	ongoingStatus := TopicStatusOngoing
	_, updErr := eng.store.UpdateTopic(closedDone.ID, TopicPatch{Status: &ongoingStatus})
	assertHTTPConflict(t, updErr, "UpdateTopic closed->ongoing")

	openSrc, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Open Src", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	srcMsg, err := eng.store.AppendMessage(Message{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: openSrc.ID, Role: "user", Content: "move me",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, reasErr := eng.ReassignMessageTopic(srcMsg.ID, closedDone.ID, false)
	assertHTTPConflict(t, reasErr, "ReassignMessageTopic onto closed topic")

	_, mergeErr := eng.store.MergeTopics(openSrc.ID, closedDone.ID)
	assertHTTPConflict(t, mergeErr, "MergeTopics into closed dst")

	// 4. Follow-ups targeting closed TopicID, $slug, or ReplyToID create continuation topics cleanly.
	_, evByID, err := eng.EnqueueUserMessageWithTopic(ch.ID, "recheck edge case", UserMessageOptions{TopicID: closedDone.ID})
	if err != nil {
		t.Fatal(err)
	}
	if evByID.TopicID == "" || evByID.TopicID == closedDone.ID {
		t.Fatalf("expected new continuation topic instead of closed %s, got %q", closedDone.ID, evByID.TopicID)
	}
	cont1, err := eng.store.GetTopic(evByID.TopicID)
	if err != nil || cont1.Status != TopicStatusOngoing || cont1.ContinuedFromTopicID != closedDone.ID {
		t.Fatalf("expected ongoing continuation topic from %s, got %+v err=%v", closedDone.ID, cont1, err)
	}
	if stillDone, _ := eng.store.GetTopic(closedDone.ID); stillDone.Status != TopicStatusDone {
		t.Fatalf("expected predecessor %s to remain done, got %+v", closedDone.ID, stillDone)
	}
	activeBriefs, _ := eng.store.ListActiveBriefingIDsForTopic(cont1.ID)
	if len(activeBriefs) != 1 || activeBriefs[0] != "br-cont" {
		t.Fatalf("expected continuation topic to inherit active briefing br-cont, got %+v", activeBriefs)
	}
	ctxBlock := eng.buildTurnContextBlock(*ch, "chat", turnOptions{TopicID: cont1.ID})
	if !strings.Contains(ctxBlock, `[Continued from closed topic "Fix Auth PR" ($fix-auth-pr`) || !strings.Contains(ctxBlock, "PR #123 merged safely") {
		t.Fatalf("expected read-only predecessor context injected, got %q", ctxBlock)
	}

	_, evBySlug, err := eng.EnqueueUserMessage(ch.ID, "$old-thread follow up via slug", "")
	if err != nil {
		t.Fatal(err)
	}
	cont2, _ := eng.store.GetTopic(evBySlug.TopicID)
	if cont2 == nil || cont2.ID == closedArchived.ID || cont2.ContinuedFromTopicID != closedArchived.ID {
		t.Fatalf("expected $old-thread follow-up to create continuation topic, got %+v", cont2)
	}
	_, evByReply, err := eng.EnqueueUserMessageWithTopic(ch.ID, "reply follow up", UserMessageOptions{ReplyToID: oldMsg.ID})
	if err != nil {
		t.Fatal(err)
	}
	cont3, _ := eng.store.GetTopic(evByReply.TopicID)
	if cont3 == nil || cont3.ID == closedArchived.ID || cont3.ContinuedFromTopicID != closedArchived.ID {
		t.Fatalf("expected reply_to_id follow-up to create continuation topic, got %+v", cont3)
	}
	if stillArch, _ := eng.store.GetTopic(closedArchived.ID); stillArch.Status != TopicStatusArchived {
		t.Fatalf("expected %s to remain archived, got %+v", closedArchived.ID, stillArch)
	}
}

func TestExplicitReopenChannelTopic(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	nowISO := formatTimerUTC(time.Now().UTC())

	doneTop, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Done Work", Slug: "done-work", Status: TopicStatusDone, ClosedAt: nowISO,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-reopen", Category: "github", ChannelID: ch.ID, Subject: "org/repo#9",
		Headline: "Linked item", Severity: "info", State: BriefingStateActive, Urgency: "fyi",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.LinkBriefingTopic("br-reopen", doneTop.ID)

	reopened, err := eng.ReopenChannelTopic(t.Context(), doneTop.ID)
	if err != nil {
		t.Fatalf("ReopenChannelTopic failed: %v", err)
	}
	if reopened.Status != TopicStatusOngoing || reopened.ClosedAt != "" {
		t.Fatalf("expected ongoing topic with empty closed_at, got %+v", reopened)
	}
	brief, err := eng.store.GetBriefingItem("br-reopen")
	if err != nil || brief.State != BriefingStateActive {
		t.Fatalf("expected linked active briefing moved to active, got %+v err=%v", brief, err)
	}

	evMsgs, err := eng.store.ListMessagesByTopic("events", "", 20)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	var sawNotice bool
	for _, m := range evMsgs {
		if strings.Contains(m.Content, "topic.reopened") && strings.Contains(m.Content, "$done-work") {
			sawNotice = true
			break
		}
	}
	if !sawNotice {
		t.Fatalf("expected topic.reopened notice in #events, got %+v", evMsgs)
	}

	archTop, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Archived Work", Slug: "archived-work", Status: TopicStatusArchived, ClosedAt: nowISO,
	})
	if err != nil {
		t.Fatal(err)
	}
	reopenedArch, err := eng.ReopenChannelTopic(t.Context(), archTop.ID)
	if err != nil || reopenedArch.Status != TopicStatusOngoing {
		t.Fatalf("expected archived topic explicitly reopened to ongoing, got %+v err=%v", reopenedArch, err)
	}
}
