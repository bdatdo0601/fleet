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
	t.Parallel()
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
	t.Parallel()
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
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
	}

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

	allRules, _ := eng.store.ListTriageRules()
	var userRules []TriageRule
	for _, r := range allRules {
		if r.Origin == TriageRuleOriginUser {
			userRules = append(userRules, r)
		}
	}
	if len(userRules) != 2 {
		t.Fatalf("expected 2 user triage rules created, got %+v", userRules)
	}
	termRule, _ := EvaluateTriageRulesForPacketWithContext(allRules, DigestPacket{
		Subject:  "slack:work:C999*",
		Severity: "info",
	}, nil, nil, nil, TriageRuleEvalContext{}, time.Now().UTC())
	_ = termRule
	if err := eng.store.DeleteTriageRule(userRules[0].ID); err != nil {
		t.Fatalf("DeleteTriageRule failed: %v", err)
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

func TestAttentionStalenessAndApprovalCancellation(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	staleChangedAt := now.Add(-30 * time.Hour).Format(time.RFC3339)
	freshHeartbeat := now.Add(-1 * time.Minute).Format(time.RFC3339)

	deps := &attentionTestDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			return []attentionAgentSnapshot{{
				SessionID:      "laptop:codex:heartbeat-idle",
				Device:         "laptop",
				Harness:        "codex",
				Name:           "old-idle",
				State:          "idle",
				StateChangedAt: staleChangedAt,
				UpdatedAt:      freshHeartbeat,
				TurnCount:      4,
			}}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)

	// 1. Idle lookback uses StateChangedAt so heartbeat UpdatedAt refreshes do not resurrect old idle sessions.
	feed, err := eng.BuildAttentionFeed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if feed.Counts.IdleAgents != 0 {
		t.Fatalf("expected stale StateChangedAt idle session excluded despite fresh UpdatedAt, got %+v", feed.Agents)
	}

	// 2. Closing a topic cancels its pending approvals and clears feed + Summary() counts.
	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	top, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Approval topic",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateApproval(Approval{
		ID:        "apr-topic-close",
		ChannelID: ch.ID,
		TopicID:   top.ID,
		ToolName:  "write_file",
		Summary:   "Write file",
	}); err != nil {
		t.Fatal(err)
	}
	feedBefore, err := eng.BuildAttentionFeed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if feedBefore.Counts.Approvals != 1 || eng.store.Summary().PendingApprovals != 1 {
		t.Fatalf("expected 1 active pending approval before topic close, got feed=%+v summary=%+v", feedBefore.Counts, eng.store.Summary())
	}
	doneStatus := TopicStatusDone
	if _, err := eng.UpdateChannelTopic(t.Context(), top.ID, TopicPatch{Status: &doneStatus}); err != nil {
		t.Fatal(err)
	}
	gotApr, err := eng.store.GetApproval("apr-topic-close")
	if err != nil || gotApr.Status != "cancelled" {
		t.Fatalf("expected topic close to cancel approval, got %+v err=%v", gotApr, err)
	}
	feedAfterClose, _ := eng.BuildAttentionFeed(t.Context())
	if feedAfterClose.Counts.Approvals != 0 || eng.store.Summary().PendingApprovals != 0 {
		t.Fatalf("expected 0 pending approvals after topic close, got feed=%+v summary=%+v", feedAfterClose.Counts, eng.store.Summary())
	}

	// 3. ResetChannel(id, false) cancels pending approvals even when clearHistory is false.
	if _, err := eng.store.CreateApproval(Approval{
		ID:        "apr-reset-preserve",
		ChannelID: ch.ID,
		ToolName:  "bash",
		Summary:   "Run command",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ResetChannel(ch.ID, false); err != nil {
		t.Fatal(err)
	}
	gotResetApr, err := eng.store.GetApproval("apr-reset-preserve")
	if err != nil || gotResetApr.Status != "cancelled" {
		t.Fatalf("expected ResetChannel(false) to cancel approval, got %+v err=%v", gotResetApr, err)
	}

	// 4. Agent transition waiting_permission -> working cancels matching pending fleet_respond_agent approval.
	if _, err := eng.store.CreateApproval(Approval{
		ID:        "apr-agent-resp",
		ChannelID: "fleet-ops",
		ToolName:  "fleet_respond_agent",
		ArgsJSON:  `{"agent_id":"laptop:claude:sess1","decision":"approve"}`,
		Summary:   "Approve Bash",
	}); err != nil {
		t.Fatal(err)
	}
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	eng.HandleBusEvent(t.Context(), events.Event{
		ID:      90,
		Type:    "agent.transition",
		Subject: "laptop:claude:sess1",
		Payload: map[string]any{
			"session_id": "laptop:claude:sess1",
			"device":     "laptop",
			"name":       "worker",
			"old_state":  "waiting_permission",
			"new_state":  "working",
		},
	})
	gotRespApr, err := eng.store.GetApproval("apr-agent-resp")
	if err != nil || gotRespApr.Status != "cancelled" {
		t.Fatalf("expected agent transition to cancel fleet_respond_agent approval, got %+v err=%v", gotRespApr, err)
	}

	// 5. PublishAttentionUpdated emits attention_updated SSE event.
	eng.PublishAttentionUpdated("agent", "laptop:claude:sess2", "working")
	foundSSE := false
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) && !foundSSE {
		select {
		case ev := <-sub:
			if ev.Type == "attention_updated" {
				if data, ok := ev.Data.(map[string]any); ok && data["session_id"] == "laptop:claude:sess2" && data["state"] == "working" {
					foundSSE = true
				}
			}
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !foundSSE {
		t.Fatal("expected PublishAttentionUpdated to emit attention_updated SSE event")
	}
}
