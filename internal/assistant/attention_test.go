package assistant

import (
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

type attentionTestDeps struct {
	*fakeDeps
	listAgentsFn func(device, repo, harness, state string, includeStale bool) (any, error)
}

func (d *attentionTestDeps) ListAgents(device, repo, harness, state string, includeStale bool) (any, error) {
	if d.listAgentsFn != nil {
		return d.listAgentsFn(device, repo, harness, state, includeStale)
	}
	return d.fakeDeps.ListAgents(device, repo, harness, state, includeStale)
}

func TestAttentionFeedLiveSessionsAckAndResurface(t *testing.T) {
	now := time.Now().UTC()
	recent := now.Add(-10 * time.Minute).Format(time.RFC3339)
	olderWait := now.Add(-3 * time.Minute).Format(time.RFC3339)
	staleIdle := now.Add(-30 * time.Hour).Format(time.RFC3339)

	snaps := []attentionAgentSnapshot{
		{
			SessionID:      "laptop:codex:wait1",
			Device:         "laptop",
			Harness:        "codex",
			Name:           "deploy-fix",
			Repo:           "fleet",
			Branch:         "main",
			State:          "waiting_permission",
			StateChangedAt: olderWait,
			UpdatedAt:      olderWait,
			PendingAction:  map[string]string{"kind": "command", "tool": "bash", "detail": "git push"},
			TurnCount:      3,
		},
		{
			SessionID:      "laptop:claude:idle-done",
			Device:         "laptop",
			Harness:        "claude",
			Name:           "review-pr",
			State:          "idle",
			StateChangedAt: recent,
			UpdatedAt:      recent,
			GitDiffStat:    "2 files changed",
			TurnCount:      2,
			LastDigest: &struct {
				FinalAssistant string `json:"final_assistant"`
			}{FinalAssistant: "Finished auditing PR #42 and wrote tests."},
		},
		{
			SessionID:      "laptop:codex:proc",
			Device:         "laptop",
			Harness:        "codex",
			Name:           "dev-server",
			State:          "waiting_process",
			StateChangedAt: recent,
			UpdatedAt:      recent,
			TurnCount:      4,
		},
		{
			SessionID:      "laptop:codex:empty-idle",
			Device:         "laptop",
			Harness:        "codex",
			Name:           "unused",
			State:          "idle",
			StateChangedAt: recent,
			UpdatedAt:      recent,
			TurnCount:      0,
		},
		{
			SessionID:      "laptop:codex:old-idle",
			Device:         "laptop",
			Harness:        "codex",
			Name:           "yesterday",
			State:          "idle",
			StateChangedAt: staleIdle,
			UpdatedAt:      staleIdle,
			TurnCount:      5,
		},
		{
			SessionID:      "laptop:codex:working",
			Device:         "laptop",
			Harness:        "codex",
			Name:           "active",
			State:          "working",
			StateChangedAt: recent,
			UpdatedAt:      recent,
			TurnCount:      2,
		},
	}

	deps := &attentionTestDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			return snaps, nil
		},
	}
	eng := openInboxTestEngine(t, deps)

	feed, err := eng.BuildAttentionFeed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if feed.Counts.WaitingAgents != 1 || feed.Counts.IdleAgents != 1 || feed.Counts.Total != 2 {
		t.Fatalf("unexpected counts: %+v (agents=%+v)", feed.Counts, feed.Agents)
	}
	if len(feed.Agents) != 2 || feed.Agents[0].SessionID != "laptop:codex:wait1" || feed.Agents[1].SessionID != "laptop:claude:idle-done" {
		t.Fatalf("unexpected agent ordering/filtering: %+v", feed.Agents)
	}
	if feed.Agents[1].LastAssistant == "" || feed.Agents[1].Reason != "idle_finished" {
		t.Fatalf("expected idle session last_assistant and reason, got %+v", feed.Agents[1])
	}

	// Acking idle session hides it for that state_changed_at stamp.
	if err := eng.AckAttentionSession("laptop:claude:idle-done", recent); err != nil {
		t.Fatal(err)
	}
	feed2, err := eng.BuildAttentionFeed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if feed2.Counts.IdleAgents != 0 || feed2.Counts.WaitingAgents != 1 {
		t.Fatalf("expected acked idle session hidden, got %+v", feed2.Counts)
	}

	// New state_changed_at re-surfaces the session automatically.
	newer := now.Add(-1 * time.Minute).Format(time.RFC3339)
	snaps[1].StateChangedAt = newer
	snaps[1].UpdatedAt = newer
	feed3, err := eng.BuildAttentionFeed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if feed3.Counts.IdleAgents != 1 {
		t.Fatalf("expected session with newer state_changed_at to re-surface, got %+v", feed3.Counts)
	}

	// Acking waiting session then receiving a waiting transition clears the ack.
	if err := eng.AckAttentionSession("laptop:codex:wait1", olderWait); err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:      77,
		Type:    "agent.transition",
		Subject: "laptop:codex:wait1",
		Title:   "Waiting permission",
		Payload: map[string]any{"session_id": "laptop:codex:wait1", "new_state": "waiting_permission"},
	})
	feed4, err := eng.BuildAttentionFeed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if feed4.Counts.WaitingAgents != 1 {
		t.Fatalf("expected waiting transition to clear ack and re-surface waiting session, got %+v", feed4.Counts)
	}
}

func TestAttentionTopicsInvestigateAndMutes(t *testing.T) {
	deps := &attentionTestDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			return []attentionAgentSnapshot{{
				SessionID: "laptop:codex:s9",
				Device:    "laptop",
				Harness:   "codex",
				Name:      "api-refactor",
				State:     "waiting_question",
			}}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	ch, _ := eng.store.GetChannel("fleet-ops")

	topSlack, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Slack DM in #eng",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:   topSlack.ID,
		Provider:  "slack",
		Account:   "work",
		ChannelID: "C999",
		RootTS:    "100.1",
		LastTS:    "100.1",
	})

	topGH, _ := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "PR #55 CI failed",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:   topGH.ID,
		Provider:  "github",
		Account:   "org/repo",
		ChannelID: "github:org/repo#55",
		Subject:   "github:org/repo#55",
	})

	feed, err := eng.BuildAttentionFeed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if feed.Counts.Topics != 2 {
		t.Fatalf("expected 2 topics in feed, got %+v", feed.Counts)
	}

	// Snooze Slack topic for 4h -> clears needs_user and adds wildcard channel mute.
	if _, err := eng.ActOnAttentionTopic(t.Context(), topSlack.ID, "snooze", 4); err != nil {
		t.Fatal(err)
	}
	gotSlack, _ := eng.store.GetTopic(topSlack.ID)
	if gotSlack.NeedsUser || gotSlack.Status != TopicStatusOngoing {
		t.Fatalf("expected snooze to clear needs_user while keeping topic ongoing, got %+v", gotSlack)
	}

	// Mute GitHub topic -> marks done and adds exact subject mute.
	if _, err := eng.ActOnAttentionTopic(t.Context(), topGH.ID, "mute", 0); err != nil {
		t.Fatal(err)
	}
	gotGH, _ := eng.store.GetTopic(topGH.ID)
	if gotGH.Status != TopicStatusDone || gotGH.NeedsUser {
		t.Fatalf("expected mute to close topic, got %+v", gotGH)
	}

	mutes := eng.ListEventMutes(time.Now().UTC())
	if len(mutes) != 2 {
		t.Fatalf("expected 2 active mutes, got %+v", mutes)
	}
	if !eventMatchesMutes(events.Event{Type: "slack.dm", Subject: "slack:work:C999:999.1"}, mutes) {
		t.Fatal("expected wildcard Slack channel snooze to match future messages in C999")
	}

	// Remove one mute via RemoveEventMute.
	removed, total, err := eng.RemoveEventMute(mutes[0].ID, "", "", "")
	if err != nil || removed != 1 || total != 1 {
		t.Fatalf("unexpected RemoveEventMute result: removed=%d total=%d err=%v", removed, total, err)
	}

	// InvestigateAttentionSession creates a #fleet-ops topic and queues an inbox turn.
	res, err := eng.InvestigateAttentionSession(t.Context(), "laptop:codex:s9")
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := res["topic_id"].(string)
	if res["queued"] != true || tid == "" {
		t.Fatalf("unexpected InvestigateAttentionSession response: %+v", res)
	}
	queued, _ := eng.store.ListInbox("queued", 10)
	found := false
	for _, q := range queued {
		if q.TopicID == tid {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected queued inbox item for investigated topic %s, got %+v", tid, queued)
	}
}
