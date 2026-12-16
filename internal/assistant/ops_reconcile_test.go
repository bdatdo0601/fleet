package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestOpsEventAutoResolutionForAgentsGitHubAndInfra(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("work")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Waiting agent topic resolves when agent.transition -> working arrives and clears waitingAlerted.
	topAgent, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Agent waiting: ag-grid", Status: TopicStatusOngoing, NeedsUser: true,
	})
	sid := "laptop:antigravity:ag-1"
	eng.bindTopicOpsContexts(topAgent.ID, extractOpsBindingsFromEvents([]events.Event{{
		Type: "agent.transition", Source: "assistant_sweep", Subject: sid,
		Payload: map[string]any{"session_id": sid, "device": "laptop", "state": "waiting_question"},
	}}))
	eng.routerMu.Lock()
	eng.waitingAlerted[sid] = "2026-12-01T19:00:00Z"
	eng.routerMu.Unlock()

	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 301, Type: "agent.transition", Severity: "info", Source: "agents", Subject: sid,
		Payload: map[string]any{"session_id": sid, "name": "ag-grid", "old_state": "waiting_question", "new_state": "working"},
	})
	gotAgent, _ := eng.store.GetTopic(topAgent.ID)
	if gotAgent.Status != TopicStatusDone || gotAgent.NeedsUser {
		t.Fatalf("expected waiting agent topic resolved to done on working transition, got %+v", gotAgent)
	}
	eng.routerMu.Lock()
	_, stillAlerted := eng.waitingAlerted[sid]
	eng.routerMu.Unlock()
	if stillAlerted {
		t.Fatal("expected waitingAlerted cleared on working transition")
	}

	// 2. GitHub CI failure topic resolves on github.ci.succeeded and cancels pending unread CI digest item.
	topCI, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "CI failing on main", Status: TopicStatusOngoing, NeedsUser: true,
	})
	eng.bindTopicOpsContexts(topCI.ID, extractOpsBindingsFromEvents([]events.Event{{
		Type: "github.ci.failed", Subject: "github:org/repo@main",
		Payload: map[string]any{"repo": "org/repo"},
	}}))
	if _, err := eng.recordOpenDigest(t.Context(), "work", "github:org/repo@main", "CI failing on main", "", "ci", []events.Event{{
		ID: 302, Type: "github.ci.failed", Severity: "error", Subject: "github:org/repo@main", Title: "CI failed again",
	}}, "error"); err != nil {
		t.Fatal(err)
	}

	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 303, Type: "github.ci.succeeded", Severity: "info", Subject: "github:org/repo@main", Title: "CI success: check (org/repo)",
	})
	gotCI, _ := eng.store.GetTopic(topCI.ID)
	if gotCI.Status != TopicStatusDone || gotCI.NeedsUser {
		t.Fatalf("expected CI topic resolved on github.ci.succeeded, got %+v", gotCI)
	}
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected open CI failure digest resolved on ci.succeeded, got %d remaining", openCnt)
	}

	// 3. GitHub PR topic resolves on github.pr.merged.
	topPR, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "PR #11 Review", Status: TopicStatusOngoing, NeedsUser: true,
	})
	eng.bindTopicOpsContexts(topPR.ID, extractOpsBindingsFromEvents([]events.Event{{
		Type: "github.pr.changes_requested", Subject: "github:org/repo#11",
		Payload: map[string]any{"repo": "org/repo"},
	}}))
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 304, Type: "github.pr.merged", Severity: "info", Subject: "github:org/repo#11", Title: "PR #11 merged (org/repo)",
	})
	gotPR, _ := eng.store.GetTopic(topPR.ID)
	if gotPR.Status != TopicStatusDone || gotPR.NeedsUser {
		t.Fatalf("expected PR topic resolved on github.pr.merged, got %+v", gotPR)
	}

	// 4. Infra device_degraded topic resolves on infra.device_recovered.
	topDev, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "laptop degraded", Status: TopicStatusOngoing, NeedsUser: true,
	})
	eng.bindTopicOpsContexts(topDev.ID, extractOpsBindingsFromEvents([]events.Event{{
		Type: "infra.device_degraded", Subject: "device:laptop",
	}}))
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 305, Type: "infra.device_recovered", Severity: "info", Subject: "device:laptop", Title: "laptop health recovered",
	})
	gotDev, _ := eng.store.GetTopic(topDev.ID)
	if gotDev.Status != TopicStatusDone || gotDev.NeedsUser {
		t.Fatalf("expected degraded device topic resolved on infra.device_recovered, got %+v", gotDev)
	}
}

type opsReconcileDeps struct {
	*fakeDeps
	listAgentsFn func(string, string, string, string, bool) (any, error)
}

func (d *opsReconcileDeps) ListAgents(device, repo, harness, state string, includeClosed bool) (any, error) {
	if d.listAgentsFn != nil {
		return d.listAgentsFn(device, repo, harness, state, includeClosed)
	}
	return d.fakeDeps.ListAgents(device, repo, harness, state, includeClosed)
}

func TestOpsReconcileOpenAgentTopicsOnDigestAndPeriodicSweep(t *testing.T) {
	t.Parallel()
	deps := &opsReconcileDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			return []opsAgentSnapshot{
				{SessionID: "laptop:agy:a1", Device: "laptop", Name: "ag-grid", State: "idle"},
				{SessionID: "laptop:agy:a2", Device: "laptop", Name: "still-stuck", State: "waiting_question"},
			}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	ch, err := eng.store.GetChannel("work")
	if err != nil || ch == nil {
		t.Fatalf("expected #work channel: %v", err)
	}

	// Stale waiting topic whose session is now idle -> should auto-resolve and be excluded from briefing.
	topStale, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Stale waiting ag-grid", Status: TopicStatusOngoing, NeedsUser: true,
	})
	eng.bindTopicOpsContexts(topStale.ID, []TopicBinding{{
		Provider: "agent", Account: "laptop", ChannelID: "laptop:agy:a1", ChannelType: "waiting", Subject: "laptop:agy:a1",
	}})

	// Still-waiting topic -> must remain ongoing and needs_user=true.
	topLive, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Live waiting still-stuck", Status: TopicStatusOngoing, NeedsUser: true,
	})
	eng.bindTopicOpsContexts(topLive.ID, []TopicBinding{{
		Provider: "agent", Account: "laptop", ChannelID: "laptop:agy:a2", ChannelType: "waiting", Subject: "laptop:agy:a2",
	}})

	// Test payload binding path (simulating processInboxEvent storing ops_bindings).
	topPayload, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Payload bound stale", Status: TopicStatusOngoing, NeedsUser: true,
	})
	rawPayload, _ := json.Marshal(map[string]any{
		"ops_bindings": extractOpsBindingsFromEvents([]events.Event{{
			Type: "agent.transition", Source: "assistant_sweep", Subject: "laptop:agy:missing",
			Payload: map[string]any{"session_id": "laptop:agy:missing", "device": "laptop", "state": "waiting_permission"},
		}}),
	})
	var parsed map[string]any
	_ = json.Unmarshal(rawPayload, &parsed)
	eng.bindTopicOpsContextsFromPayload(topPayload.ID, parsed)

	prompt, _, ok := eng.buildBriefingDigestPromptWithContext(context.Background(), eng.Config(), time.Now())
	if !ok {
		t.Fatal("expected briefing prompt with still-waiting topic")
	}
	if strings.Contains(prompt, "Stale waiting ag-grid") || strings.Contains(prompt, "Payload bound stale") {
		t.Fatalf("expected stale waiting topics excluded from briefing prompt, got %q", prompt)
	}
	if !strings.Contains(prompt, "Live waiting still-stuck") {
		t.Fatalf("expected live waiting topic in briefing prompt, got %q", prompt)
	}

	gotStale, _ := eng.store.GetTopic(topStale.ID)
	gotPayload, _ := eng.store.GetTopic(topPayload.ID)
	gotLive, _ := eng.store.GetTopic(topLive.ID)
	if gotStale.Status != TopicStatusDone || gotStale.NeedsUser {
		t.Fatalf("expected topStale resolved, got %+v", gotStale)
	}
	if gotPayload.Status != TopicStatusDone || gotPayload.NeedsUser {
		t.Fatalf("expected topPayload resolved, got %+v", gotPayload)
	}
	if gotLive.Status != TopicStatusOngoing || !gotLive.NeedsUser {
		t.Fatalf("expected topLive kept ongoing/needs_user, got %+v", gotLive)
	}

	// Periodic sweep resolves topLive once its session transitions to closed (and obeys 5m rate limit).
	deps.listAgentsFn = func(_, _, _, _ string, _ bool) (any, error) {
		return []opsAgentSnapshot{
			{SessionID: "laptop:agy:a2", Device: "laptop", Name: "still-stuck", State: "closed"},
		}, nil
	}
	now := time.Now().UTC()
	_ = eng.reconcileOpenOpsTopicsForLifecycle(t.Context(), now, false)
	gotLive2, _ := eng.store.GetTopic(topLive.ID)
	if gotLive2.Status != TopicStatusDone || gotLive2.NeedsUser {
		t.Fatalf("expected periodic ops reconcile to resolve closed session topic, got %+v", gotLive2)
	}
}

func TestOpsReconcileSupportsWorkChannel(t *testing.T) {
	t.Parallel()
	deps := &opsReconcileDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			return []opsAgentSnapshot{
				{SessionID: "mbpppf2:codex:work-1", Device: "mbpppf2", Name: "work-1", State: "idle"},
			}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	workCh, err := eng.store.UpsertChannel("work", "#work", "Work Slack and iron-fillet", "")
	if err != nil {
		t.Fatal(err)
	}

	topAgent, _ := eng.store.CreateTopic(Topic{
		ChannelID: workCh.ID, ContextEpoch: workCh.ContextEpoch,
		Title: "Work Codex Session", Status: TopicStatusOngoing, NeedsUser: true,
		ActiveSessions: []string{"mbpppf2:codex:work-1"},
	})
	topCI, _ := eng.store.CreateTopic(Topic{
		ChannelID: workCh.ID, ContextEpoch: workCh.ContextEpoch,
		Title: "iron-fillet PR #15801 CI", Status: TopicStatusOngoing, NeedsUser: true,
	})
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: topCI.ID, Provider: "github", Account: "purplefish-ai/iron-fillet",
		ChannelID: "github:purplefish-ai/iron-fillet#15801", ChannelType: "ci",
		Subject: "github:purplefish-ai/iron-fillet#15801",
	})

	// 1. Periodic sweep picks up #work waiting/session topics, not only #fleet-ops.
	_ = eng.reconcileOpenOpsTopicsForLifecycle(t.Context(), time.Now().UTC(), false)
	gotAgent, _ := eng.store.GetTopic(topAgent.ID)
	if gotAgent.Status != TopicStatusDone || gotAgent.NeedsUser {
		t.Fatalf("expected #work agent topic resolved by periodic sweep, got %+v", gotAgent)
	}

	// 2. github.ci.succeeded resolves #work CI topic.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 501, Type: "github.ci.succeeded", Severity: "info", Source: "github",
		Subject: "github:purplefish-ai/iron-fillet#15801", Title: "CI green",
	})
	gotCI, _ := eng.store.GetTopic(topCI.ID)
	if gotCI.Status != TopicStatusDone || gotCI.NeedsUser {
		t.Fatalf("expected #work CI topic resolved on github.ci.succeeded, got %+v", gotCI)
	}
}

func TestOpsReconcileDirectFollowUpClearsNeedsUserAndDigest(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
	}

	sid := "laptop:claude:direct-followup"
	top, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Direct follow-up session", Status: TopicStatusOngoing, NeedsUser: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Include an earlier waiting binding to verify idle->working clears NeedsUser without closing the ongoing topic.
	eng.bindTopicOpsContexts(top.ID, []TopicBinding{{
		Provider: "agent", Account: "laptop", ChannelID: sid, ChannelType: "waiting", Subject: sid,
	}})

	if _, err := eng.recordOpenDigest(t.Context(), ch.ID, sid, "Agent finished turn", "Waiting on user", "default_digest", []events.Event{{
		ID: 601, Type: "agent.transition", Severity: "info", Source: "agents", Subject: sid,
		Payload: map[string]any{"session_id": sid, "old_state": "working", "new_state": "idle"},
	}}, "info"); err != nil {
		t.Fatal(err)
	}

	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 602, Type: "agent.transition", Severity: "info", Source: "agents", Subject: sid,
		Payload: map[string]any{"session_id": sid, "name": "direct-worker", "old_state": "idle", "new_state": "working"},
	})

	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected open digest item resolved on idle->working transition, got %d", openCnt)
	}
	gotTop, _ := eng.store.GetTopic(top.ID)
	if gotTop.Status != TopicStatusOngoing || gotTop.NeedsUser {
		t.Fatalf("expected topic to stay ongoing with NeedsUser=false on idle->working, got %+v", gotTop)
	}
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected 0 inbox wakeups for idle->working transition, got %+v", inbox)
	}
}
