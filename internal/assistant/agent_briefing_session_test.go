package assistant

import (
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

func seedLiveAgentBriefing(t *testing.T, eng *Engine, id, sid string, bindings []TopicBinding) BriefingItem {
	t.Helper()
	nowISO := formatTimerUTC(time.Now().UTC())
	saved, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: id, Category: "agent", ChannelID: "general", Subject: sid, TraceKey: "agent:" + sid,
		Headline: "V3 not ready as upload default", Summary: "V2 gates block V3.",
		Severity: "info", State: BriefingStateActive, Urgency: "fyi", Bindings: bindings,
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestUserResumeKeepsLiveAgentCardAndNextResultUpdatesIt(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	sid := "mbp:antigravity:card-1"
	card := seedLiveAgentBriefing(t, eng, "br-agent-card", sid, nil)

	eng.HandleBusEvent(t.Context(), agentTransition(701, sid, "idle", "working", "V3 not ready"))
	got, err := eng.store.GetBriefingItem(card.ID)
	if err != nil || got.State != BriefingStateActive {
		t.Fatalf("user follow-up must keep the live agent briefing card active, got %+v err=%v", got, err)
	}

	eng.HandleBusEvent(t.Context(), agentTransition(702, sid, "working", "idle", "Both tracks can run in parallel"))
	st := eng.RunTriageSweep(t.Context(), time.Now().UTC().Add(time.Minute), TriageSweepOptions{Force: true})
	if st.LastError != "" {
		t.Fatalf("unexpected triage error: %s", st.LastError)
	}
	got, err = eng.store.GetBriefingItem(card.ID)
	if err != nil || got.State != BriefingStateActive {
		t.Fatalf("expected live agent card preserved and updated, got %+v err=%v", got, err)
	}
}

func TestBackgroundWorkDoesNotClearWaitingAlert(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	sid := "mbp:antigravity:bg-1"

	eng.routerMu.Lock()
	eng.waitingAlerted[sid] = "2026-12-17T18:00:00Z"
	eng.routerMu.Unlock()

	eng.HandleBusEvent(t.Context(), agentTransition(722, sid, "idle", "waiting_process", ""))
	eng.routerMu.Lock()
	_, keptAfterWaitProc := eng.waitingAlerted[sid]
	eng.routerMu.Unlock()
	if !keptAfterWaitProc {
		t.Fatal("background waiting_process transition must not clear waiting alert state")
	}

	eng.HandleBusEvent(t.Context(), agentTransition(724, sid, "waiting_question", "working", ""))
	eng.routerMu.Lock()
	_, keptAfterWorking := eng.waitingAlerted[sid]
	eng.routerMu.Unlock()
	if keptAfterWorking {
		t.Fatal("user resume to working must clear waiting alert state")
	}
}

func TestWaitingDwellAlertCreatesFreshDigestPacket(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	sid := "laptop:codex:dwell-1"
	card := seedLiveAgentBriefing(t, eng, "br-agent-dwell", sid, nil)

	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 731, Type: "agent.transition", Severity: "error", Source: "assistant_sweep", Subject: sid,
		Title:   "Agent waiting 7m+: dwell-1",
		Payload: map[string]any{"session_id": sid, "state": "waiting_permission"},
	})
	page, err := eng.store.ListDigestPacketsPage(DigestListOptions{PacketState: PacketStateCollecting, Limit: 10})
	if err != nil || len(page.Items) == 0 {
		t.Fatalf("expected collecting digest packet for dwell alert, got %+v err=%v", page.Items, err)
	}
	if page.Items[0].ID == card.ID {
		t.Fatal("waiting dwell alert must create a distinct Digest packet rather than mutating the live Briefing row")
	}
}
