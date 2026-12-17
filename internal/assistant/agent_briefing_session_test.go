package assistant

import (
	"slices"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func agentTransition(id int64, sid, oldState, newState, summary string) events.Event {
	return events.Event{
		ID: id, Type: "agent.transition", Severity: "info", Source: "agents", Subject: sid,
		Title: "Agent " + sid + ": " + newState, Summary: summary,
		Payload: map[string]any{"session_id": sid, "device": "laptop", "harness": "antigravity", "old_state": oldState, "new_state": newState, "summary": summary},
	}
}

func seedLiveAgentCard(t *testing.T, eng *Engine, id, sid string, bindings []TopicBinding) DigestItem {
	t.Helper()
	nowISO := formatTimerUTC(time.Now().UTC())
	saved, err := eng.store.UpsertDigestItem(DigestItem{
		ID: id, Category: "agent", SuggestedChannel: "general", Subject: sid, TraceKey: "agent:" + sid, SessionID: sid,
		Title: "V3 readiness review", BriefingLine: "V3 not ready as upload default", Summary: "V2 gates block V3.",
		Severity: "info", Status: DigestStatusNotified, BriefingUrgency: "fyi", Bindings: bindings,
		ReadAt: nowISO, UpdatedAt: nowISO,
	})
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestUserResumeKeepsLiveAgentCardAndNextResultUpdatesIt(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	sid := "mbp:antigravity:card-1"
	card := seedLiveAgentCard(t, eng, "dg-agent-card", sid, nil)

	eng.HandleBusEvent(t.Context(), agentTransition(701, sid, "idle", "working", "V3 not ready"))
	got, err := eng.store.GetDigestItem(card.ID)
	if err != nil || got.Status != DigestStatusNotified {
		t.Fatalf("user follow-up must keep the live card, got %+v err=%v", got, err)
	}

	eng.HandleBusEvent(t.Context(), agentTransition(702, sid, "working", "idle", "Both tracks can run in parallel"))
	got, err = eng.store.GetDigestItem(card.ID)
	if err != nil || got.Status != DigestStatusNotified {
		t.Fatalf("expected live card to stay notified, got %+v err=%v", got, err)
	}
	if got.Revision <= card.Revision || !slices.Contains(got.EventIDs, int64(702)) {
		t.Fatalf("expected new session result coalesced into live card, got revision=%d event_ids=%v", got.Revision, got.EventIDs)
	}
	if got.BriefingNextCheckAt == "" || got.BriefingNextCheckAt > formatTimerUTC(time.Now().UTC()) {
		t.Fatalf("expected immediate silent recheck, got next_check_at=%q", got.BriefingNextCheckAt)
	}
	if n := eng.store.CountOpenDigestItems(); n != 0 {
		t.Fatalf("expected no separate open digest for the session, got %d", n)
	}
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		for _, it := range inbox {
			if it.Source != briefingRecheckSource {
				t.Fatalf("expected only a silent briefing recheck, got %+v", it)
			}
		}
	}
}

func TestUserResumeResolvesWaitingOnlyAgentCard(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	sid := "laptop:claude:waiting-card"
	card := seedLiveAgentCard(t, eng, "dg-agent-waiting", sid, []TopicBinding{{
		Provider: "agent", Account: "laptop", ChannelID: sid, ChannelType: "waiting", Subject: sid,
	}})

	eng.HandleBusEvent(t.Context(), agentTransition(711, sid, "waiting_question", "working", ""))
	got, err := eng.store.GetDigestItem(card.ID)
	if err != nil || got.Status != DigestStatusHandled {
		t.Fatalf("expected waiting-only card resolved once the user answered, got %+v err=%v", got, err)
	}
}

func TestBackgroundWorkKeepsUntriagedAgentResult(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	sid := "mbp:antigravity:bg-1"
	if _, err := eng.recordOpenDigest(t.Context(), "general", sid, "", "", "default_digest",
		[]events.Event{agentTransition(721, sid, "working", "idle", "Approve how to clear the pre-push gate")}, "info"); err != nil {
		t.Fatal(err)
	}

	eng.HandleBusEvent(t.Context(), agentTransition(722, sid, "idle", "waiting_process", ""))
	eng.HandleBusEvent(t.Context(), agentTransition(723, sid, "waiting_process", "working", ""))
	if n := eng.store.CountOpenDigestItems(); n != 1 {
		t.Fatalf("background work must not close the untriaged result, got %d open", n)
	}

	eng.HandleBusEvent(t.Context(), agentTransition(724, sid, "idle", "working", ""))
	if n := eng.store.CountOpenDigestItems(); n != 0 {
		t.Fatalf("user follow-up supersedes the untriaged result, got %d open", n)
	}
}

func TestWaitingDwellAlertDoesNotCoalesceIntoLiveAgentCard(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	sid := "laptop:codex:dwell-1"
	card := seedLiveAgentCard(t, eng, "dg-agent-dwell", sid, nil)
	saved, err := eng.recordOpenDigest(t.Context(), "general", sid, "", "", "default_digest", []events.Event{{
		ID: 731, Type: "agent.transition", Severity: "error", Source: "assistant_sweep", Subject: sid,
		Title:   "Agent waiting 7m+: dwell-1",
		Payload: map[string]any{"session_id": sid, "state": "waiting_permission"},
	}}, "error")
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID == card.ID {
		t.Fatal("waiting dwell alert must stay a separate digest for fresh triage")
	}
}
