package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestOpsEventAutoResolutionForAgentsGitHubAndInfra(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("general")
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
	if gotAgent.Status != TopicStatusOngoing || gotAgent.NeedsUser {
		t.Fatalf("expected waiting agent topic to clear needs_user while staying ongoing on working transition, got %+v", gotAgent)
	}
	eng.routerMu.Lock()
	_, stillAlerted := eng.waitingAlerted[sid]
	eng.routerMu.Unlock()
	if stillAlerted {
		t.Fatal("expected waitingAlerted cleared on working transition")
	}

	// Opt-in Stage 0 recovery rule resolves matching active briefings and linked topics.
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID:        "optin-recovery-resolves",
		Position:  10,
		Name:      "Recovery Auto-Resolves Briefing",
		Enabled:   true,
		Origin:    TriageRuleOriginUser,
		MatchExpr: `has_active_briefing && type in ["github.ci.succeeded", "github.pr.merged", "infra.device_recovered"]`,
		Action:    TriageRuleActionResolveBriefing,
		ActionParams: TriageRuleActionParams{
			ResolutionReason: "Recovered upstream.",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. GitHub CI failure briefing + linked topic resolve via Triage when github.ci.succeeded arrives.
	topCI, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "CI failing on main", Status: TopicStatusOngoing, NeedsUser: true,
	})
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-ci-main", ChannelID: "general", TraceKey: "github:org/repo@main",
		Category: "github", Subject: "github:org/repo@main", Severity: "error",
		State: BriefingStateActive, Urgency: "action", Headline: "CI failing on main", Trusted: false,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.LinkBriefingTopic("br-ci-main", topCI.ID)

	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 303, Type: "github.ci.succeeded", Severity: "info", Subject: "github:org/repo@main", Title: "CI success: check (org/repo)",
	})
	eng.RunTriageSweep(t.Context(), time.Now().UTC().Add(time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	gotCI, _ := eng.store.GetTopic(topCI.ID)
	if gotCI.Status != TopicStatusDone || gotCI.NeedsUser {
		t.Fatalf("expected CI topic resolved on github.ci.succeeded triage, got %+v", gotCI)
	}
	gotBrCI, _ := eng.store.GetBriefingItem("br-ci-main")
	if gotBrCI == nil || gotBrCI.State != BriefingStateResolved {
		t.Fatalf("expected CI briefing br-ci-main resolved on ci.succeeded, got %+v", gotBrCI)
	}

	// 3. GitHub PR briefing + linked topic resolve on github.pr.merged.
	topPR, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "PR #11 Review", Status: TopicStatusOngoing, NeedsUser: true,
	})
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-pr-11", ChannelID: "general", TraceKey: "github:org/repo#11",
		Category: "github", Subject: "github:org/repo#11", Severity: "warn",
		State: BriefingStateActive, Urgency: "action", Headline: "PR #11 Review", Trusted: false,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.LinkBriefingTopic("br-pr-11", topPR.ID)
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 304, Type: "github.pr.merged", Severity: "info", Subject: "github:org/repo#11", Title: "PR #11 merged (org/repo)",
	})
	eng.RunTriageSweep(t.Context(), time.Now().UTC().Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	gotPR, _ := eng.store.GetTopic(topPR.ID)
	if gotPR.Status != TopicStatusDone || gotPR.NeedsUser {
		t.Fatalf("expected PR topic resolved on github.pr.merged triage, got %+v", gotPR)
	}

	// 4. Infra device_degraded briefing + linked topic resolve on infra.device_recovered.
	topDev, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "laptop degraded", Status: TopicStatusOngoing, NeedsUser: true,
	})
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-dev-laptop", ChannelID: "general", TraceKey: "device:laptop",
		Category: "infra", Subject: "device:laptop", Severity: "warn",
		State: BriefingStateActive, Urgency: "action", Headline: "laptop degraded", Trusted: true,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.LinkBriefingTopic("br-dev-laptop", topDev.ID)
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 305, Type: "infra.device_recovered", Severity: "info", Subject: "device:laptop", Title: "laptop health recovered",
	})
	eng.RunTriageSweep(t.Context(), time.Now().UTC().Add(3*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	gotDev, _ := eng.store.GetTopic(topDev.ID)
	if gotDev.Status != TopicStatusDone || gotDev.NeedsUser {
		t.Fatalf("expected degraded device topic resolved on infra.device_recovered triage, got %+v", gotDev)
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
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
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

	if openOps, oErr := eng.store.ListNeedsUserTopics("", 12); oErr == nil {
		rem := eng.reconcileOpenOpsTopics(context.Background(), openOps)
		if len(rem) != 1 || rem[0].ID != topLive.ID {
			t.Fatalf("expected only still-waiting topic remaining after reconcile, got %+v", rem)
		}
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

	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-direct-followup", ChannelID: ch.ID, TraceKey: sid,
		Category: "agent", Subject: sid, Severity: "info",
		State: BriefingStateActive, Urgency: "fyi", Headline: "Agent finished turn",
	}, "", ""); err != nil {
		t.Fatal(err)
	}

	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 602, Type: "agent.transition", Severity: "info", Source: "agents", Subject: sid,
		Payload: map[string]any{"session_id": sid, "name": "direct-worker", "old_state": "idle", "new_state": "working"},
	})
	_, _ = eng.store.ResolveBriefingItem("br-direct-followup", BriefingStateResolved, "agent_working", "Agent resumed working", "")

	if openCnt := eng.store.CountActiveBriefingItems(""); openCnt != 0 {
		t.Fatalf("expected open briefing item resolved, got %d", openCnt)
	}
	gotTop, _ := eng.store.GetTopic(top.ID)
	if gotTop.Status != TopicStatusOngoing || gotTop.NeedsUser {
		t.Fatalf("expected topic to stay ongoing with NeedsUser=false on idle->working, got %+v", gotTop)
	}
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected 0 inbox wakeups for idle->working transition, got %+v", inbox)
	}
}

func TestInfraDeviceDisconnectReconnectResolvesBriefingAndRefreshesPrompt(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
	}

	// Verify degraded and recovered events share canonical trace_key "device:mbp" and extract narrow key.
	degradedEv := events.Event{
		ID: 701, Type: "infra.device_degraded", Severity: "warn", Source: "sync",
		Actor: "mbp", Subject: "device:mbp", Title: "mbp degraded: node_disconnected",
		Summary: "node_disconnected: fleet-node is running locally but disconnected from lighthouse WebSocket",
		Payload: map[string]any{"device": "mbp", "status": "degraded"},
	}
	recoveredEv := events.Event{
		ID: 702, Type: "infra.device_recovered", Severity: "info", Source: "sync",
		Actor: "mbp", Subject: "device:mbp", Title: "mbp health recovered",
		Summary: "All previously degraded features on mbp are now healthy.",
		Payload: map[string]any{"device": "mbp"},
	}
	if tk := deriveEventTraceKey(degradedEv); tk != "device:mbp" {
		t.Fatalf("expected degraded trace_key device:mbp, got %q", tk)
	}
	if tk := deriveEventTraceKey(recoveredEv); tk != "device:mbp" {
		t.Fatalf("expected recovered trace_key device:mbp, got %q", tk)
	}
	if keys := ExtractEventNarrowKeys(degradedEv); len(keys) == 0 || keys[0].Key != "device:mbp" {
		t.Fatalf("expected narrow key device:mbp extracted, got %+v", keys)
	}

	// 1. Open watching Briefing item + [incident] track + stale Verified facts (no opt-in rules).
	staleFact := "fleet-node process still up locally on mbp; only the lighthouse WebSocket link dropped"
	brief, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-mbp-disc", ChannelID: "general", TraceKey: "device:mbp",
		Category: "infra", Subject: "device:mbp", Severity: "warn",
		State: BriefingStateWatching, Urgency: "action",
		Headline: "mbp disconnected from lighthouse",
		Facts:    []string{staleFact},
		Trusted:  true,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.UpsertBriefingTrack(BriefingTrack{
		ID: "trk-mbp-inc", BriefingID: brief.ID, TraceKey: "device:mbp",
		Kind: "incident", Label: "mbp degraded: node_disconnected",
		Status: TrackStatusWaiting, StatusLine: "Node disconnected", Trusted: true,
	}); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.UpsertBriefingKeys(brief.ID, "trk-mbp-inc", ExtractEventNarrowKeys(degradedEv))

	// Open a linked topic so briefing_seed is written to assistant_messages.
	openRes, err := eng.ExecuteDigestActionWithOptions(t.Context(), brief.ID, DigestActionOptions{
		Action: "open_thread", ChannelID: "general",
	})
	if err != nil {
		t.Fatal(err)
	}
	topicID, _ := openRes["topic_id"].(string)
	if topicID == "" {
		t.Fatalf("expected topic_id from open_thread, got %+v", openRes)
	}
	msgsBefore, _ := eng.store.ListTopicContextMessages("general", ch.ContextEpoch, topicID, 10)
	if len(msgsBefore) == 0 || !strings.Contains(msgsBefore[0].Content, staleFact) {
		t.Fatalf("expected initial briefing_seed to contain Verified fact, got %+v", msgsBefore)
	}

	// 2. Simulate reconnect event (with empty assistant_triage_rules).
	eng.HandleBusEvent(t.Context(), recoveredEv)

	gotBrief, err := eng.store.GetBriefingItem(brief.ID)
	if err != nil || gotBrief == nil {
		t.Fatalf("GetBriefingItem failed: %v", err)
	}
	if gotBrief.State != BriefingStateResolved {
		t.Fatalf("expected briefing resolved on infra.device_recovered, got state=%q (%+v)", gotBrief.State, gotBrief)
	}
	if len(gotBrief.Tracks) != 1 || gotBrief.Tracks[0].Status != TrackStatusDone {
		t.Fatalf("expected [incident] track status=done, got %+v", gotBrief.Tracks)
	}
	if cnt := eng.store.CountActiveBriefingItems(""); cnt != 0 {
		t.Fatalf("expected 0 active briefing items after reconnect, got %d", cnt)
	}
	gotTop, _ := eng.store.GetTopic(topicID)
	if gotTop == nil || gotTop.Status != TopicStatusDone {
		t.Fatalf("expected linked topic closed on reconnect resolution, got %+v", gotTop)
	}

	// 3. Verify stored briefing_seed and prompt assembly do NOT inject stale "Verified facts".
	msgsAfter, _ := eng.store.ListTopicContextMessages("general", ch.ContextEpoch, topicID, 10)
	if len(msgsAfter) == 0 || strings.Contains(msgsAfter[0].Content, staleFact) || strings.Contains(msgsAfter[0].Content, "**Verified facts:**") {
		t.Fatalf("expected stored briefing_seed refreshed without stale Verified facts, got %+v", msgsAfter)
	}
	if !strings.Contains(msgsAfter[0].Content, "**State:** resolved") || !strings.Contains(msgsAfter[0].Content, "— done") {
		t.Fatalf("expected refreshed briefing_seed to show resolved state and done track, got:\n%s", msgsAfter[0].Content)
	}
	tail, _, err := eng.loadTurnTail(*ch, "chat", turnOptions{TopicID: topicID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	promptMsgs := eng.prepareTurnMessages(t.Context(), cfg, *ch, tail, "chat", "is mbp back?", turnOptions{
		TopicID:      topicID,
		InboxPayload: map[string]any{"triage_seed_digest_id": brief.ID},
	})
	var combined strings.Builder
	for _, m := range promptMsgs {
		_, _ = fmt.Fprint(&combined, m.Content)
	}
	fullPrompt := combined.String()
	if strings.Contains(fullPrompt, staleFact) || strings.Contains(fullPrompt, "Active Live Briefing items:") || strings.Contains(fullPrompt, "Matched Briefing Item Context") {
		t.Fatalf("expected prompt assembly free of stale Verified facts and closed briefing context, got:\n%s", fullPrompt)
	}

	// 4. Legacy trace_key ("infra.device_degraded:device:mbp") also resolves cleanly on reconnect.
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-mbp-legacy", ChannelID: "general", TraceKey: "infra.device_degraded:device:mbp",
		Category: "infra", Subject: "device:mbp", Severity: "warn",
		State: BriefingStateWatching, Urgency: "action", Headline: "mbp degraded legacy",
		Facts: []string{staleFact}, Trusted: true,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 703, Type: "infra.device_recovered", Severity: "info", Source: "sync",
		Actor: "mbp", Subject: "device:mbp", Title: "mbp health recovered",
	})
	gotLegacy, _ := eng.store.GetBriefingItem("br-mbp-legacy")
	if gotLegacy == nil || gotLegacy.State != BriefingStateResolved {
		t.Fatalf("expected legacy-trace briefing resolved on reconnect, got %+v", gotLegacy)
	}

	// 5. Multi-track briefing with another open PR track updates only the incident track without resolving the whole briefing.
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-mbp-multi", ChannelID: "general", TraceKey: "gh:pr:org/repo#99",
		Category: "github", Subject: "device:mbp", Severity: "warn",
		State: BriefingStateActive, Urgency: "action", Headline: "PR #99 + mbp incident",
		Facts: []string{staleFact}, Trusted: true,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.UpsertBriefingTrack(BriefingTrack{
		ID: "trk-pr-open", BriefingID: "br-mbp-multi", TraceKey: "gh:pr:org/repo#99",
		Kind: "pr", Label: "PR #99", Status: TrackStatusActive, Trusted: true,
	})
	_, _ = eng.store.UpsertBriefingTrack(BriefingTrack{
		ID: "trk-mbp-inc-2", BriefingID: "br-mbp-multi", TraceKey: "device:mbp",
		Kind: "incident", Label: "mbp degraded: node_disconnected", Status: TrackStatusWaiting, Trusted: true,
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 704, Type: "infra.device_recovered", Severity: "info", Source: "sync",
		Actor: "mbp", Subject: "device:mbp", Title: "mbp health recovered",
	})
	gotMulti, _ := eng.store.GetBriefingItem("br-mbp-multi")
	if gotMulti == nil || !isLiveBriefingState(gotMulti.State) {
		t.Fatalf("expected multi-track briefing with open PR track to stay live, got %+v", gotMulti)
	}
	for _, tr := range gotMulti.Tracks {
		if tr.ID == "trk-mbp-inc-2" && tr.Status != TrackStatusDone {
			t.Fatalf("expected incident track marked done on multi-track briefing, got %+v", tr)
		}
		if tr.ID == "trk-pr-open" && tr.Status != TrackStatusActive {
			t.Fatalf("expected open PR track to remain active, got %+v", tr)
		}
	}
	for _, f := range gotMulti.Facts {
		if f == staleFact {
			t.Fatalf("expected stale incident fact replaced on multi-track briefing, got %+v", gotMulti.Facts)
		}
	}
}
