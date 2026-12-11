package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestProactiveBatchRoutingDebounceBudgetsAndDecision(t *testing.T) {
	t.Parallel()
	var decisionCalls int
	nextDecision := "suggest"
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			decisionCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": nextDecision, "prob": 0.9},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive = EventProactiveConfig{
		BatchDebounceSeconds: 60,
		BatchMaxWaitMinutes:  10,
		SalienceThreshold:    5.0,
		MaxWakesPerHour:      1,
		MaxGeneralPingsHour:  1,
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now()

	// Two medium-salience GitHub events arrive (3.0 + 3.5 = 6.5 >= 5.0).
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 10, Type: "github.pr.review_requested", Severity: "warn", Source: "github",
		Subject: "github:org/repo#42", Title: "Review requested on PR #42", Summary: "Add event inbox",
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 11, Type: "github.ci.failed", Severity: "error", Source: "github",
		Subject: "github:org/repo#42", Title: "CI failed on PR #42", Summary: "TestRouter failed",
	})

	// Before debounce window expires, flush does not fire yet.
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0, false); flushed {
		t.Fatal("expected batch flush to wait for debounce window")
	}

	// After debounce window, flush fires one System-1 batch triage and enqueues one #general turn.
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(90*time.Second), false); !flushed {
		t.Fatal("expected batch flush after debounce window")
	}
	if decisionCalls != 1 {
		t.Fatalf("expected 1 System-1 batch decision call, got %d", decisionCalls)
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].ChannelID != "general" || inbox[0].Source != "event_batch" {
		t.Fatalf("expected 1 event_batch inbox item in #general, got %+v", inbox)
	}

	// Another burst within the same hour (above threshold, reaching max_wait) hits MaxWakesPerHour=1 and is deferred without calling System-1.
	eng.enqueueProactiveBatch(events.Event{
		ID: 12, Type: "github.ci.failed", Severity: "error", Subject: "github:org/repo#99", Title: "CI failed #99",
	}, t0.Add(2*time.Minute))
	eng.enqueueProactiveBatch(events.Event{
		ID: 13, Type: "slack.mention", Severity: "warn", Subject: "github:org/repo#99", Title: "Mentioned on #99",
	}, t0.Add(2*time.Minute))
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(15*time.Minute), false); !flushed {
		t.Fatal("expected budget check flush to drain pending batch")
	}
	if decisionCalls != 1 {
		t.Fatalf("expected hourly wake budget to skip extra System-1 call, got calls=%d", decisionCalls)
	}
}

func TestEventsMuteSnoozeAndTopicMatch(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	// Create an ongoing topic mentioning github:org/repo#42 so subject matching resumes it.
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
	}
	topic, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "PR 42 Investigation",
		Summary:      "Checking github:org/repo#42",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      topic.ID,
		Role:         "assistant",
		Content:      "Investigating github:org/repo#42 CI logs.",
	})

	if gotTID := eng.resolveEventTopicID(*ch, events.Event{Type: "github.ci.failed", Subject: "github:org/repo#42"}); gotTID != topic.ID {
		t.Fatalf("expected subject-matched topic %q, got %q", topic.ID, gotTID)
	}

	// Mute github.push via fleet_events_mute tool and verify matching events are suppressed from pendingBatch.
	res, err := eng.execEventsMuteTool(map[string]any{
		"action":  "snooze",
		"pattern": "github.push",
		"hours":   4,
		"reason":  "noisy branch",
	})
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := res.(map[string]any); m["status"] != "snoozed" {
		t.Fatalf("unexpected mute result: %+v", res)
	}

	eng.enqueueProactiveBatch(events.Event{
		ID: 50, Type: "github.push", Severity: "info", Subject: "github:org/repo@main",
	}, time.Now())
	eng.routerMu.Lock()
	pendingLen := len(eng.pendingBatch)
	eng.routerMu.Unlock()
	if pendingLen != 0 {
		t.Fatalf("expected snoozed github.push excluded from pending batch, got len=%d", pendingLen)
	}

	unmuteRes, err := eng.execEventsMuteTool(map[string]any{"action": "unmute", "pattern": "github.push"})
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := unmuteRes.(map[string]any); m["removed"] != 1 {
		t.Fatalf("expected 1 unmuted rule, got %+v", unmuteRes)
	}
}

func TestEventAwareHeartbeatDigestAndActionPrompt(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	// Default scaffold has only comments in HEARTBEAT.md and 0 events -> skips heartbeat and digest (0 tokens).
	if _, ok := eng.buildHeartbeatChecklistPrompt(); ok {
		t.Fatal("expected heartbeat checklist skipped when HEARTBEAT.md is comments-only")
	}
	if _, _, ok := eng.buildBriefingDigestPrompt(eng.Config(), time.Now()); ok {
		t.Fatal("expected digest skipped when 0 unread events exist")
	}

	// Publish an event -> digest includes unread event and advances cursor; handled/muted/slack.self events are skipped.
	_, _, _ = deps.PublishEvent(events.Event{
		Type: "github.pr.merged", Severity: "info", Source: "github", Subject: "github:org/repo#15", Title: "PR #15 merged",
	})
	_, _, _ = deps.PublishEvent(events.Event{
		Type: "slack.self", Severity: "info", Source: "slack:socket:work", Subject: "slack:C1", Title: "Own Slack message",
		Payload: makeConvPayload("slack", "work", "C1", "channel", "", "1", "1", "self", map[string]any{"is_self": true}),
	})
	prompt, maxID, ok := eng.buildBriefingDigestPrompt(eng.Config(), time.Now())
	if !ok || maxID != 2 || !strings.Contains(prompt, "Unread Event Digest") || !strings.Contains(prompt, "PR #15 merged") {
		t.Fatalf("unexpected digest prompt: ok=%v maxID=%d prompt=%q", ok, maxID, prompt)
	}
	if strings.Contains(prompt, "Own Slack message") {
		t.Fatalf("expected slack.self excluded from digest highlights, got %q", prompt)
	}
	_ = eng.store.SetMeta(metaKeyDigestCursor, "2")
	if _, _, ok2 := eng.buildBriefingDigestPrompt(eng.Config(), time.Now()); ok2 {
		t.Fatal("expected digest skipped once digest cursor caught up")
	}

	// Handled event is skipped by scheduled digest.
	_, _, _ = deps.PublishEvent(events.Event{
		Type: "github.ci.failed", Severity: "error", Source: "github", Subject: "github:org/repo#16", Title: "CI failed #16",
	})
	eng.markEventsHandled(3)
	if _, maxSkipped, ok3 := eng.buildBriefingDigestPrompt(eng.Config(), time.Now()); ok3 || maxSkipped != 3 {
		t.Fatalf("expected handled event skipped with maxID=3, got ok=%v maxID=%d", ok3, maxSkipped)
	}

	// Verify action-biased instructions and output clarity contract are included in system prompt.
	ch, _ := eng.store.GetChannel("general")
	msgs := eng.buildPromptMessages(t.Context(), *ch, nil, nil)
	rawSys, _ := json.Marshal(msgs)
	if len(msgs) == 0 || !strings.Contains(string(rawSys), "Bias to Action") || !strings.Contains(string(rawSys), "Output Format") {
		t.Fatalf("expected Bias to Action and Output Format sections in system prompt")
	}
}

func TestSingleOwnerRoutingNoisyEventsAndDigestSlots(t *testing.T) {
	t.Parallel()
	var decisionCalls int
	nextAction := "escalate"
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			decisionCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": nextAction, "prob": 0.95},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive.DigestTimes = []string{"08:30", "17:30"}
	cfg.Events.Proactive.BatchMaxWaitMinutes = 10
	cfg.Events.Proactive.SalienceThreshold = 5.0
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. agent.watch note, waiting_process & default closed go to #events only (no LLM wake);
	// explicit agent.watch closed (non-stale_timeout) wakes ops; agent.transition closed never wakes chat by default.
	for _, tc := range []map[string]any{
		{"session_id": "s1", "new_state": "note", "summary": "Working"},
		{"session_id": "s1b", "new_state": "waiting_process", "summary": "Waiting on background task"},
		{"session_id": "s2", "new_state": "closed", "close_reason": "stale_timeout"},
		{"session_id": "s2a", "new_state": "closed", "close_reason": "session_end_hook"},
		{"session_id": "s2s", "new_state": "closed", "close_reason": "stale_timeout", "explicit_watch": true},
	} {
		action, _ := decideStage0Route(cfg.Events, events.Event{Type: "agent.watch", Payload: tc})
		if action != routeEventsOnly {
			t.Fatalf("expected agent.watch %+v -> events_only, got %s", tc, action)
		}
	}
	actionWatchClose, _ := decideStage0Route(cfg.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s2b", "new_state": "closed", "close_reason": "session_end_hook", "explicit_watch": true}})
	if actionWatchClose != routeWakeOps {
		t.Fatalf("expected explicit agent.watch closed -> wake_ops, got %s", actionWatchClose)
	}
	actionDone, _ := decideStage0Route(cfg.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s3", "new_state": "idle"}})
	if actionDone != routeWakeOps {
		t.Fatalf("expected agent.watch idle -> wake_ops, got %s", actionDone)
	}
	for _, tc := range []map[string]any{
		{"session_id": "s-tr-close", "old_state": "idle", "new_state": "closed", "close_reason": "session_end_hook", "last_assistant": "Done"},
		{"session_id": "s-tr-close2", "old_state": "working", "new_state": "closed", "close_reason": "closed_by_fleet", "summary": "Stopped"},
		{"session_id": "s-tr-stale", "old_state": "idle", "new_state": "closed", "close_reason": "stale_timeout", "last_assistant": "Old output"},
	} {
		ev := events.Event{ID: 100, Type: "agent.transition", Severity: "info", Source: "agents", Subject: strVal(tc["session_id"]), Title: "Agent closed", Payload: tc}
		if isActionableAgentCompletion(cfg.Events.Proactive, ev) {
			t.Fatalf("expected closed agent.transition non-actionable: %+v", tc)
		}
		if w := eventSalienceWeight(cfg.Events.Proactive, ev); w != 0 {
			t.Fatalf("expected closed agent.transition salience 0, got %v for %+v", w, tc)
		}
		if action, _ := decideStage0Route(cfg.Events, ev); action != routeEventsOnly {
			t.Fatalf("expected closed agent.transition -> events_only, got %s for %+v", action, tc)
		}
		eng.HandleBusEvent(t.Context(), ev)
	}
	eng.routerMu.Lock()
	if len(eng.pendingBatch) != 0 {
		t.Fatalf("expected closed agent.transition events excluded from pendingBatch, got %d", len(eng.pendingBatch))
	}
	eng.routerMu.Unlock()
	if evMsgs, _ := eng.store.ListMessages("events", 20); len(evMsgs) < 3 {
		t.Fatalf("expected closed agent.transition events logged to #events, got %d", len(evMsgs))
	}
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected 0 chat inbox wakes for closed agent.transition, got %+v", inbox)
	}
	for _, oldSt := range []string{"working", "waiting_permission", "waiting_question"} {
		evIdle := events.Event{
			Type:     "agent.transition",
			Severity: "info",
			Source:   "agents",
			Subject:  "s-tr-idle-" + oldSt,
			Payload:  map[string]any{"session_id": "s-tr-idle-" + oldSt, "old_state": oldSt, "new_state": "idle", "last_assistant": "Finished turn"},
		}
		if !isActionableAgentCompletion(cfg.Events.Proactive, evIdle) {
			t.Fatalf("expected %s -> idle agent.transition actionable", oldSt)
		}
		if action, _ := decideStage0Route(cfg.Events, evIdle); action != routeBatch {
			t.Fatalf("expected %s -> idle agent.transition -> batch, got %s", oldSt, action)
		}
	}
	actionHandoff, chHandoff := decideStage0Route(cfg.Events, events.Event{Type: "agent.handoff", ChannelHint: "general", Payload: map[string]any{"session_id": "s4"}})
	if actionHandoff != routeWakeOps || chHandoff != "general" {
		t.Fatalf("expected agent.handoff -> wake_ops/general, got %s/%s", actionHandoff, chHandoff)
	}
	actionDeg, chDeg := decideStage0Route(cfg.Events, events.Event{Type: "infra.device_degraded", Severity: "warn"})
	if actionDeg != routeOpsNotify || chDeg != "general" {
		t.Fatalf("expected infra.device_degraded -> ops_notify/general, got %s/%s", actionDeg, chDeg)
	}
	actionRec, _ := decideStage0Route(cfg.Events, events.Event{Type: "infra.device_recovered", Severity: "info"})
	if actionRec != routeEventsOnly {
		t.Fatalf("expected infra.device_recovered -> events_only, got %s", actionRec)
	}
	if eng.shouldDebounceImmediate(cfg.Events, routeWakeOps, events.Event{Type: "agent.handoff", Subject: "s4"}, time.Now()) {
		t.Fatal("expected agent.handoff never debounced")
	}
	if !shouldSendDiscordPingForTurnCore(DiscordConfig{}, EventsConfig{}, turnOptions{TriggerSource: "agent_handoff"}, "", nil, false, time.Now(), false) {
		t.Fatal("expected shouldSendDiscordPingForTurnCore true for agent_handoff")
	}

	// 2. slack.self and github.push have 0.0 weight -> never enter pending batch.
	eng.HandleBusEvent(t.Context(), events.Event{ID: 1, Type: "slack.self", Severity: "info", Subject: "slack:C1"})
	eng.HandleBusEvent(t.Context(), events.Event{ID: 2, Type: "github.push", Severity: "info", Subject: "github:org/repo@main"})
	eng.routerMu.Lock()
	if len(eng.pendingBatch) != 0 {
		t.Fatalf("expected 0 weight events skipped from pendingBatch, got %d", len(eng.pendingBatch))
	}
	eng.routerMu.Unlock()

	// 3. Low-salience batch flushes through Jev at maxWait into Event Digest without waking chat.
	nextAction = "fyi"
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	eng.enqueueProactiveBatch(events.Event{ID: 3, Type: "github.pr.opened", Severity: "info", Subject: "github:org/repo#3", Title: "PR opened"}, t0)
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(15*time.Minute), false); !flushed {
		t.Fatal("expected maxWait sub-threshold batch to flush through Jev into Event Digest")
	}
	if decisionCalls != 1 {
		t.Fatalf("expected 1 System-1 call for maxWait batch, got %d", decisionCalls)
	}
	nextAction = "escalate"
	expiredDigest, _ := eng.store.ListDigestItems(DigestStatusUnread, "github", "", 10)
	if len(expiredDigest) != 1 || expiredDigest[0].Subject != "github:org/repo#3" {
		t.Fatalf("expected 1 unread digest item for maxWait batch, got %+v", expiredDigest)
	}
	inboxAt3, _ := eng.store.ListInbox("queued", 10)
	if len(inboxAt3) != 0 {
		t.Fatalf("expected 0 chat inbox wakes for fyi batch, got %d", len(inboxAt3))
	}

	// 4. escalate decision wakes #work once and does NOT double-escalate to #general.
	eng.executeBatchTriage(t.Context(), cfg.Events, []events.Event{{ID: 4, Type: "github.ci.failed", Severity: "error", Subject: "github:org/repo#4", Title: "CI failed"}}, 6.0, batchTriageResult{Decision: "escalate", TargetChannel: "work"}, t0)
	genMsgs, _ := eng.store.ListMessages("general", 10)
	if len(genMsgs) != 0 {
		t.Fatalf("expected no duplicate EscalateToGeneral message on batch escalate, got %+v", genMsgs)
	}

	// 5. Fixed digest_times slot triggers once per slot.
	slot1, ok1 := dueDigestSlot(cfg.Events, time.Date(2026, 11, 30, 8, 35, 0, 0, time.UTC), "")
	if !ok1 || slot1 != "2026-11-30@08:30" {
		t.Fatalf("expected 08:30 slot due, got ok=%v slot=%q", ok1, slot1)
	}
	if _, okRepeat := dueDigestSlot(cfg.Events, time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC), slot1); okRepeat {
		t.Fatal("expected same digest slot not to repeat")
	}
	slot2, ok2 := dueDigestSlot(cfg.Events, time.Date(2026, 11, 30, 17, 30, 0, 0, time.UTC), slot1)
	if !ok2 || slot2 != "2026-11-30@17:30" {
		t.Fatalf("expected 17:30 slot due, got ok=%v slot=%q", ok2, slot2)
	}

	// 6. NO_REPLY is suppressed for heartbeat, event_batch, and handoff turns.
	for _, src := range []string{"agent_watch", "agent_handoff", "event", "event_batch", "heartbeat"} {
		if !isSilentTurnContent(src, "NO_REPLY") {
			t.Fatalf("expected NO_REPLY recognized for source %q", src)
		}
	}
}

func TestNoisyGitHubEventsAndSoloActionableThresholds(t *testing.T) {
	t.Parallel()
	var decisionCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			decisionCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "suggest", "prob": 0.9},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive.BatchDebounceSeconds = 30
	cfg.Events.Proactive.SalienceThreshold = 5.0
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Non-terminal GitHub CI events and repo-less advisories carry 0.0 weight and stay out of batch/digest.
	noisy := []events.Event{
		{Type: "github.workflow_job", Severity: "info", Source: "github:webhook", Subject: "github:org/repo@main", Title: "Job queued"},
		{Type: "github.workflow_run.in_progress", Severity: "info", Source: "github:webhook", Subject: "github:org/repo@main", Title: "Run in progress"},
		{Type: "github.check_run.created", Severity: "info", Source: "github:webhook", Subject: "github:org/repo@main", Title: "Check created"},
		{Type: "github.check_suite.requested", Severity: "info", Source: "github:webhook", Subject: "github:org/repo@main", Title: "Suite requested"},
		{Type: "github.security_advisory", Severity: "warn", Source: "github:webhook", Title: "Advisory missing repo", Payload: map[string]any{"repo": ""}},
	}
	for _, ev := range noisy {
		stored, _, _ := deps.PublishEvent(ev)
		eng.HandleBusEvent(t.Context(), stored)
	}
	eng.routerMu.Lock()
	if len(eng.pendingBatch) != 0 {
		t.Fatalf("expected noisy GitHub events skipped from pendingBatch, got %d", len(eng.pendingBatch))
	}
	eng.routerMu.Unlock()
	if prompt, _, ok := eng.buildBriefingDigestPrompt(eng.Config(), time.Now()); ok {
		t.Fatalf("expected noisy GitHub events excluded from briefing digest, got %q", prompt)
	}

	// Repo-bearing security advisory IS retained for briefing digest.
	advStored, _, _ := deps.PublishEvent(events.Event{
		Type: "github.security_advisory", Severity: "warn", Source: "github:webhook",
		Subject: "github:org/repo", Title: "Dependabot alert", Payload: map[string]any{"repo": "org/repo"},
	})
	eng.markEventsHandled(advStored.ID)
	// Unhandled copy triggers digest:
	_, _, _ = deps.PublishEvent(events.Event{
		Type: "github.security_advisory", Severity: "warn", Source: "github:webhook",
		Subject: "github:org/repo", Title: "Advisory for org/repo", Payload: map[string]any{"repo": "org/repo"},
	})
	if prompt, _, ok := eng.buildBriefingDigestPrompt(eng.Config(), time.Now()); !ok || !strings.Contains(prompt, "Advisory for org/repo") {
		t.Fatalf("expected repo-bearing advisory in digest, got ok=%v prompt=%q", ok, prompt)
	}

	// Solo slack.dm clears salience_threshold=5.0 on its own and triggers triage after debounce.
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng.enqueueProactiveBatch(events.Event{
		ID: 91, Type: "slack.dm", Severity: "warn", Subject: "slack:D1:1", Title: "Slack DM from teammate",
		Payload: makeConvPayload("slack", "work", "D1", "im", "", "1", "1", "dm", map[string]any{"is_dm": true}),
	}, t0)
	if !eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(45*time.Second), false) {
		t.Fatal("expected solo slack.dm to flush after debounce")
	}
	if decisionCalls != 1 {
		t.Fatalf("expected 1 System-1 call for solo slack.dm, got %d", decisionCalls)
	}

	// Solo github.ci.failed clears salience_threshold=5.0 on its own as well.
	eng.enqueueProactiveBatch(events.Event{
		ID: 92, Type: "github.ci.failed", Severity: "error", Subject: "github:org/repo@main", Title: "CI failed on main",
	}, t0.Add(2*time.Minute))
	if !eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(3*time.Minute), false) {
		t.Fatal("expected solo github.ci.failed to flush after debounce")
	}
	if decisionCalls != 2 {
		t.Fatalf("expected 2nd System-1 call for solo github.ci.failed, got %d", decisionCalls)
	}
}

func TestTopicNeedsUserLifecycleBriefingRollupAndArchiveGuard(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	opsCh, err := eng.store.GetChannel("work")
	if err != nil {
		t.Fatal(err)
	}
	suggestTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		Title:        "Martin Kess DM",
		Summary:      "Martin asked about MTO review time",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	quietTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		Title:        "Quiet Log Check",
		Summary:      "Silent inspection",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	// suggest turn marks needs_user=true; quiet_prep never sets needs_user.
	if err := eng.finishTurnSuccess(t.Context(), eng.Config(), *opsCh, "model", "DM needs your reply.", StreamUsage{}, []WidgetPayload{{
		Kind: "choices",
		Data: map[string]any{"choices": []any{map[string]any{"label": "Draft reply", "value": "Draft reply"}}},
	}}, turnOptions{
		TopicID:           suggestTop.ID,
		TriggerSource:     "event_batch",
		ProactiveDecision: "suggest",
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.finishTurnSuccess(t.Context(), eng.Config(), *opsCh, "model", "Checked logs.", StreamUsage{}, nil, turnOptions{
		TopicID:           quietTop.ID,
		TriggerSource:     "event_batch",
		ProactiveDecision: "quiet_prep",
	}); err != nil {
		t.Fatal(err)
	}

	gotSuggest, _ := eng.store.GetTopic(suggestTop.ID)
	gotQuiet, _ := eng.store.GetTopic(quietTop.ID)
	if !gotSuggest.NeedsUser {
		t.Fatalf("expected suggest topic to have NeedsUser=true")
	}
	if gotQuiet.NeedsUser {
		t.Fatalf("expected quiet_prep topic to have NeedsUser=false")
	}

	views, err := eng.ListChannelTopics("work", false)
	if err != nil {
		t.Fatal(err)
	}
	var sawNeedsUser bool
	for _, tv := range views {
		if tv.ID == suggestTop.ID {
			if tv.AttentionState != "needs_user" {
				t.Fatalf("expected AttentionState=needs_user, got %q", tv.AttentionState)
			}
			sawNeedsUser = true
		}
	}
	if !sawNeedsUser {
		t.Fatalf("missing suggestTop in ListChannelTopics")
	}

	sc := eng.store.Summary()
	if sc.NeedsUserTopics != 1 || sc.ChannelAttention["work"] != 1 {
		t.Fatalf("unexpected Summary attention counts: %+v", sc)
	}

	// Fresh needs_user topic is protected from 60m auto-archive; >24h old topic is not.
	if !eng.isTopicBlockedForArchive(*gotSuggest) {
		t.Fatal("expected fresh needs_user topic blocked from auto-archive")
	}
	staleTopic := *gotSuggest
	staleTopic.UpdatedAt = time.Now().UTC().Add(-25 * time.Hour).Format(time.RFC3339)
	if eng.isTopicBlockedForArchive(staleTopic) {
		t.Fatal("expected >24h needs_user topic not blocked from auto-archive")
	}

	// Digest rollup includes open unacted topics even when 0 unhandled events exist.
	prompt, _, ok := eng.buildBriefingDigestPrompt(eng.Config(), time.Now())
	if !ok || !strings.Contains(prompt, "Open Unacted Items") || !strings.Contains(prompt, "Martin Kess DM") {
		t.Fatalf("expected open topic rollup in digest prompt, got ok=%v prompt=%q", ok, prompt)
	}

	// User reply clears needs_user=false.
	if _, _, err := eng.EnqueueUserMessageWithTopic("work", "Handle this now", UserMessageOptions{TopicID: suggestTop.ID}); err != nil {
		t.Fatal(err)
	}
	afterReply, _ := eng.store.GetTopic(suggestTop.ID)
	if afterReply.NeedsUser {
		t.Fatal("expected user reply to clear NeedsUser")
	}
	if sc2 := eng.store.Summary(); sc2.NeedsUserTopics != 0 {
		t.Fatalf("expected NeedsUserTopics=0 after reply, got %+v", sc2)
	}

	// Marking status=done also clears needs_user=false.
	tr := true
	if _, err := eng.UpdateChannelTopic(t.Context(), suggestTop.ID, TopicPatch{NeedsUser: &tr}); err != nil {
		t.Fatal(err)
	}
	done := TopicStatusDone
	updatedDone, err := eng.UpdateChannelTopic(t.Context(), suggestTop.ID, TopicPatch{Status: &done})
	if err != nil {
		t.Fatal(err)
	}
	if updatedDone.NeedsUser {
		t.Fatal("expected status=done to clear NeedsUser")
	}
}

func TestEventLogLastAssistantSweepDwellFYISalienceAndMutes(t *testing.T) {
	t.Parallel()
	// 1. formatEventLogLine appends truncated last_assistant excerpt without duplicating summary.
	line := formatEventLogLine(events.Event{
		Type:     "agent.transition",
		Severity: "warn",
		Source:   "agents",
		Title:    "Agent codex-1: waiting_permission",
		Summary:  "codex-1 (codex on laptop) -> waiting_permission",
		Payload:  map[string]any{"last_assistant": "Need approval to push branch\nwith 2 commits"},
	})
	if !strings.Contains(line, "> Need approval to push branch with 2 commits") {
		t.Fatalf("expected last_assistant excerpt in #events line, got %q", line)
	}

	// 2. Broadcast-without-direct-mention and bot Slack messages stay below wake threshold (5.0).
	bcastWeight := eventSalienceWeight(EventProactiveConfig{}, events.Event{
		Type:    "slack.mention",
		Payload: makeConvPayload("slack", "work", "C1", "channel", "", "1", "1", "mention", map[string]any{"is_broadcast": true, "is_mention": false}),
	})
	if bcastWeight != 1.0 {
		t.Fatalf("expected broadcast Slack mention weight 1.0, got %v", bcastWeight)
	}
	botWeight := eventSalienceWeight(EventProactiveConfig{}, events.Event{
		Type:    "slack.dm",
		Payload: makeConvPayload("slack", "work", "D1", "im", "", "1", "1", "dm", map[string]any{"is_bot": true}),
	})
	if botWeight != 1.5 {
		t.Fatalf("expected Slack bot message weight 1.5, got %v", botWeight)
	}

	// 3. Wildcard subject and actor mute rules.
	rules := []EventMuteRule{
		{ID: "m1", Subject: "slack:work:C42*"},
		{ID: "m2", Pattern: "slack.", Actor: "U_NOISY"},
	}
	if !eventMatchesMutes(events.Event{Type: "slack.dm", Subject: "slack:work:C42:100.1"}, rules) {
		t.Fatal("expected wildcard subject mute to match")
	}
	if !eventMatchesMutes(events.Event{Type: "slack.message", Subject: "slack:work:C99:1.1", Actor: "u_noisy"}, rules) {
		t.Fatal("expected pattern+actor mute to match case-insensitively")
	}
	if eventMatchesMutes(events.Event{Type: "github.pr.opened", Subject: "github:org/repo#1", Actor: "u_noisy"}, rules) {
		t.Fatal("did not expect slack.+actor rule to match github event")
	}

	// 4. Default dwell is 2m and sweepWaitingAgents includes last_assistant & pending_action.
	defCfg := DefaultEventsConfig()
	if defCfg.WaitingDwellMinutes != 2 {
		t.Fatalf("expected DefaultEventsWaitingDwellMins=2, got %d", defCfg.WaitingDwellMinutes)
	}
	oldStamp := time.Now().UTC().Add(-3 * time.Minute).Format(time.RFC3339)
	deps := &attentionTestDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			return []attentionAgentSnapshot{{
				SessionID:      "laptop:codex:dwell1",
				Device:         "laptop",
				Harness:        "codex",
				Name:           "stuck-job",
				Repo:           "fleet",
				Branch:         "feat/x",
				State:          "waiting_question",
				StateChangedAt: oldStamp,
				UpdatedAt:      oldStamp,
				PendingAction:  map[string]string{"kind": "question", "detail": "Pick deploy target"},
				LastDigest: &struct {
					FinalAssistant string `json:"final_assistant"`
				}{FinalAssistant: "Should I deploy to staging or prod?"},
			}}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	eng.sweepWaitingAgents(defCfg, time.Now().UTC())
	if len(deps.events) != 1 {
		t.Fatalf("expected 1 dwell event after 3m with 2m default dwell, got %d", len(deps.events))
	}
	if deps.events[0].Payload["last_assistant"] != "Should I deploy to staging or prod?" {
		t.Fatalf("expected last_assistant in dwell payload, got %+v", deps.events[0].Payload)
	}

	// 5. fyi batch decision does not set NeedsUser.
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
	}
	fyiTop, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "FYI item"})
	if turnRequiresUserAttention(*ch, turnOptions{TopicID: fyiTop.ID, TriggerSource: "event_batch", ProactiveDecision: "fyi"}, nil) {
		t.Fatal("expected fyi proactive decision not to require user attention")
	}
	if !turnRequiresUserAttention(*ch, turnOptions{TopicID: fyiTop.ID, TriggerSource: "event", EventType: "agent.transition"}, nil) {
		t.Fatal("expected agent.transition event turn to require user attention")
	}
}

func TestUnifiedAgentTransitionTopicMatchingAndSuppression(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var decCalls int
	var lastReqState map[string]any
	nextAction := "attach_context"
	nextTopicID := ""
	nextTopicProb := 0.90
	nextNoneProb := 0.05

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			State     map[string]any `json:"state"`
			Questions map[string]any `json:"questions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if _, ok := req.Questions["idle_status"]; ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"idle_status": map[string]any{"choice": "terminal_complete", "probabilities": map[string]float64{"terminal_complete": 0.95}},
				},
			})
			return
		}
		mu.Lock()
		decCalls++
		lastReqState = req.State
		act := nextAction
		tid := nextTopicID
		tp := nextTopicProb
		np := nextNoneProb
		mu.Unlock()

		answers := map[string]any{
			"action": map[string]any{"choice": act, "probabilities": map[string]float64{act: 0.92}},
		}
		if tid != "" {
			answers["matched_topic"] = map[string]any{
				"choice": tid,
				"probabilities": map[string]float64{
					tid:    tp,
					"none": np,
				},
			}
		} else {
			answers["matched_topic"] = map[string]any{
				"choice": "none",
				"probabilities": map[string]float64{
					"none": 0.95,
				},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive.BatchDebounceSeconds = 120
	cfg.Events.Proactive.AgentDebounceSeconds = 30
	cfg.Events.Proactive.SalienceThreshold = 5.0
	cfg.Events.Proactive.TriageNotes = "Treat auth-api PR updates as urgent."
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	genCh, _ := eng.store.GetChannel("general")
	authTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    genCh.ID,
		ContextEpoch: genCh.ContextEpoch,
		Title:        "Auth API Refresh Token Fix",
		Summary:      "Fix JWT refresh rotation in auth-api",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	opsCh, _ := eng.store.GetChannel("work")
	opsTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		Title:        "Billing Worker Migration",
		Summary:      "Run migration on billing-worker",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Completed agent.transition enters debounced idle gate, flushes at 35s, routes to Lane-2, matches #general topic,
	// binds session, attaches silent context note without waking System-2, and passes triage_notes.
	mu.Lock()
	nextAction = "attach_context"
	nextTopicID = authTop.ID
	mu.Unlock()

	t0 := time.Now()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:       701,
		Type:     "agent.transition",
		Severity: "info",
		Source:   "agents",
		Subject:  "laptop:codex:auth-1",
		Title:    "Agent auth-fix: idle",
		Summary:  "auth-fix (codex on laptop) -> idle",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:codex:auth-1",
			"device":         "laptop",
			"name":           "auth-fix",
			"repo":           "auth-api",
			"branch":         "fix/jwt-refresh",
			"old_state":      "working",
			"new_state":      "idle",
			"git_diff_stat":  "2 files changed, 24 insertions(+)",
			"last_assistant": "Implemented refresh token rotation and unit tests pass.",
		},
	})
	if idleFlushed := eng.FlushPendingIdleChecks(t.Context(), t0.Add(15*time.Second)); idleFlushed != 0 {
		t.Fatalf("expected idle gate to wait for 30s settle, got %d", idleFlushed)
	}
	eng.FlushPendingIdleChecks(t.Context(), t0.Add(35*time.Second))
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(70*time.Second), false); !flushed {
		t.Fatal("expected agent completion batch to flush after settle")
	}
	mu.Lock()
	calls1 := decCalls
	reqState1 := lastReqState
	mu.Unlock()
	if calls1 != 1 {
		t.Fatalf("expected 1 Jev batch_triage call, got %d", calls1)
	}
	if reqState1["triage_notes"] != "Treat auth-api PR updates as urgent." {
		t.Fatalf("expected triage_notes passed to Jev state, got %+v", reqState1["triage_notes"])
	}
	openTopicsRaw, _ := reqState1["open_topics"].([]any)
	if len(openTopicsRaw) < 2 {
		t.Fatalf("expected open_topics from #general and #work, got %+v", reqState1["open_topics"])
	}
	reloadedAuth, _ := eng.store.GetTopic(authTop.ID)
	if !strings.Contains(strings.Join(reloadedAuth.ActiveSessions, ","), "laptop:codex:auth-1") {
		t.Fatalf("expected session bound to matched topic, got %+v", reloadedAuth.ActiveSessions)
	}
	authMsgs, _ := eng.store.ListMessagesByTopic(genCh.ID, authTop.ID, 10)
	if len(authMsgs) != 1 || !strings.Contains(authMsgs[0].Content, "Implemented refresh token rotation") {
		t.Fatalf("expected silent context note appended to #general topic, got %+v", authMsgs)
	}
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected attach_context not to wake System-2, got %+v", inbox)
	}

	// 2. Subsequent update from bound session skips open_topics search and can suggest -> wakes #general topic directly.
	mu.Lock()
	nextAction = "suggest"
	nextTopicID = ""
	mu.Unlock()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:       702,
		Type:     "agent.transition",
		Severity: "info",
		Source:   "agents",
		Subject:  "laptop:codex:auth-1",
		Title:    "Agent auth-fix: idle",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:codex:auth-1",
			"old_state":      "working",
			"new_state":      "idle",
			"last_assistant": "CI failed on lint check — ready for your decision.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), time.Now().Add(90*time.Second), false); !flushed {
		t.Fatal("expected second bound session completion to flush")
	}
	mu.Lock()
	reqState2 := lastReqState
	mu.Unlock()
	if reqState2["bound_topic"] == nil {
		t.Fatalf("expected bound_topic in state for already-bound session, got %+v", reqState2)
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].ChannelID != "general" || inbox[0].TopicID != authTop.ID || inbox[0].Source != "event_batch" {
		t.Fatalf("expected suggest decision to wake #general authTop, got %+v", inbox)
	}

	// 3. resolve decision marks #work topic done without waking System-2.
	mu.Lock()
	nextAction = "resolve"
	nextTopicID = opsTop.ID
	mu.Unlock()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:       703,
		Type:     "agent.transition",
		Severity: "info",
		Source:   "agents",
		Subject:  "laptop:claude:billing-1",
		Title:    "Agent billing: idle",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:claude:billing-1",
			"old_state":      "working",
			"new_state":      "idle",
			"summary":        "Migration finished cleanly.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), time.Now().Add(150*time.Second), false); !flushed {
		t.Fatal("expected resolve batch to flush")
	}
	reloadedOps, _ := eng.store.GetTopic(opsTop.ID)
	if reloadedOps.Status != TopicStatusDone || reloadedOps.NeedsUser {
		t.Fatalf("expected resolve decision to close #work topic, got %+v", reloadedOps)
	}

	// 4. Rapid working -> idle -> working cancels buffered idle transition before flush (0 extra Jev calls).
	mu.Lock()
	callsBeforeCancel := decCalls
	mu.Unlock()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 704, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:codex:rapid-1",
		Payload: map[string]any{"session_id": "laptop:codex:rapid-1", "old_state": "working", "new_state": "idle", "last_assistant": "Step 1 done."},
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 705, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:codex:rapid-1",
		Payload: map[string]any{"session_id": "laptop:codex:rapid-1", "old_state": "idle", "new_state": "working"},
	})
	if idleFlushed := eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second)); idleFlushed != 0 {
		t.Fatalf("expected working transition to cancel buffered idle check, got %d", idleFlushed)
	}
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(200*time.Second), false); flushed {
		t.Fatal("expected no batch flush after cancellation")
	}
	mu.Lock()
	callsAfterCancel := decCalls
	mu.Unlock()
	if callsAfterCancel != callsBeforeCancel {
		t.Fatalf("expected 0 Jev calls after rapid working resume, got %d -> %d", callsBeforeCancel, callsAfterCancel)
	}

	// 5. agent.watch idle coalesces with agent.transition idle in pendingIdle AND suppresses follow-on agent.transition idle.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 706, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:watch-1",
		Payload: map[string]any{"session_id": "laptop:claude:watch-1", "old_state": "working", "new_state": "idle", "last_assistant": "Done."},
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 707, Type: "agent.watch", Severity: "info", Source: "agents", Subject: "laptop:claude:watch-1", ChannelHint: "work",
		Payload: map[string]any{"origin_trusted": true, "session_id": "laptop:claude:watch-1", "new_state": "idle", "last_assistant": "Done."},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 708, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:watch-1",
		Payload: map[string]any{"session_id": "laptop:claude:watch-1", "old_state": "working", "new_state": "idle", "last_assistant": "Done."},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(85*time.Second))
	eng.routerMu.Lock()
	pendingAfterSuppress := len(eng.pendingBatch)
	eng.routerMu.Unlock()
	if pendingAfterSuppress != 0 {
		t.Fatalf("expected immediate agent.transition idle after watch/handoff to be suppressed, got %d", pendingAfterSuppress)
	}

	// 6. Unmatched info agent.transition with matched_topic=none lands in Event Digest (no inbox spam).
	mu.Lock()
	nextAction = "suggest"
	nextTopicID = ""
	mu.Unlock()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 709, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:codex:unrelated",
		Payload: map[string]any{"session_id": "laptop:codex:unrelated", "old_state": "working", "new_state": "idle", "last_assistant": "Edited local scratch file."},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), time.Now().Add(250*time.Second), false); !flushed {
		t.Fatal("expected flush to run")
	}
	inboxAfterUnmatched, _ := eng.store.ListInbox("queued", 10)
	if len(inboxAfterUnmatched) != 2 { // 1 from suggest (#general) + 1 from agent.watch (#work)
		t.Fatalf("expected unmatched info agent completion not to create new inbox item, got %d (%+v)", len(inboxAfterUnmatched), inboxAfterUnmatched)
	}
	unmatchedDigest, _ := eng.store.ListDigestItems(DigestStatusUnread, "agent", "", 10)
	if !slices.ContainsFunc(unmatchedDigest, func(d DigestItem) bool { return d.Subject == "laptop:codex:unrelated" }) {
		t.Fatalf("expected unmatched info agent completion to land in Event Digest, got %+v", unmatchedDigest)
	}
}

func TestIdleFromWaitingProcessAndFlapSuppression(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var decCalls int
	var targetTopicID string

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Questions map[string]any `json:"questions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if _, ok := req.Questions["idle_status"]; ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"idle_status": map[string]any{"choice": "terminal_complete", "probabilities": map[string]float64{"terminal_complete": 0.95}},
				},
			})
			return
		}
		mu.Lock()
		decCalls++
		tid := targetTopicID
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"action": map[string]any{"choice": "suggest", "probabilities": map[string]float64{"suggest": 0.93}},
				"matched_topic": map[string]any{
					"choice":        tid,
					"probabilities": map[string]float64{tid: 0.92, "none": 0.03},
				},
			},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive.BatchDebounceSeconds = 120
	cfg.Events.Proactive.AgentDebounceSeconds = 30
	cfg.Events.Proactive.SalienceThreshold = 5.0
	cfg.Events.Proactive.MaxWakesPerHour = 10
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	opsCh, _ := eng.store.GetChannel("work")
	top, err := eng.store.CreateTopic(Topic{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		Title:        "Background Task Watch",
		Summary:      "Track bg worker",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	targetTopicID = top.ID
	mu.Unlock()

	t0 := time.Now()

	// 1. waiting_process -> idle IS actionable and wakes the bound topic after debounce.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 901, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:bg-1",
		Title: "Agent bg-1: idle",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:claude:bg-1",
			"old_state":      "waiting_process",
			"new_state":      "idle",
			"last_assistant": "Background suite passed.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), t0.Add(35*time.Second))
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(75*time.Second), false); !flushed {
		t.Fatal("expected waiting_process -> idle transition to flush")
	}
	mu.Lock()
	calls1 := decCalls
	mu.Unlock()
	if calls1 != 1 {
		t.Fatalf("expected 1 Jev batch call for waiting_process -> idle, got %d", calls1)
	}
	inbox1, _ := eng.store.ListInbox("queued", 10)
	if len(inbox1) != 1 || inbox1[0].TopicID != top.ID {
		t.Fatalf("expected waiting_process -> idle to enqueue inbox wake, got %+v", inbox1)
	}

	// 2. Post-notification idle -> waiting_process -> idle flap (no active turn, same digest) is suppressed.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 902, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:bg-1",
		Payload: map[string]any{
			"session_id": "laptop:claude:bg-1",
			"old_state":  "idle",
			"new_state":  "waiting_process",
		},
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 903, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:bg-1",
		Title: "Agent bg-1: idle",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:claude:bg-1",
			"old_state":      "waiting_process",
			"new_state":      "idle",
			"last_assistant": "Background suite passed.",
		},
	})
	if idleFlushed := eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second)); idleFlushed != 0 {
		t.Fatalf("expected transient idle <-> waiting_process flap not to enter pendingIdle, got %d", idleFlushed)
	}
	eng.routerMu.Lock()
	pendingAfterFlap := len(eng.pendingBatch)
	eng.routerMu.Unlock()
	if pendingAfterFlap != 0 {
		t.Fatalf("expected transient idle <-> waiting_process flap not to enter pendingBatch, got %d", pendingAfterFlap)
	}

	// 3. New active turn (via PublishAttentionUpdated working) unlocks next waiting_process -> idle notification.
	eng.PublishAttentionUpdated("agent", "laptop:claude:bg-1", "working")
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 904, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:bg-1",
		Title: "Agent bg-1: idle",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:claude:bg-1",
			"old_state":      "waiting_process",
			"new_state":      "idle",
			"last_assistant": "Second turn finished.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), time.Now().Add(90*time.Second), false); !flushed {
		t.Fatal("expected waiting_process -> idle after new working turn to flush")
	}
	inbox2, _ := eng.store.ListInbox("queued", 10)
	if len(inbox2) != 2 {
		t.Fatalf("expected 2nd inbox wake after new working turn, got %d (%+v)", len(inbox2), inbox2)
	}

	// 4. working -> idle followed quickly by idle -> waiting_process cancels premature idle so waiting_process -> idle notifies once.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 905, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:bg-2",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:claude:bg-2",
			"old_state":      "working",
			"new_state":      "idle",
			"last_assistant": "Main turn done; starting background check.",
		},
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 906, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:bg-2",
		Payload: map[string]any{
			"session_id": "laptop:claude:bg-2",
			"old_state":  "idle",
			"new_state":  "waiting_process",
		},
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 907, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:bg-2",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:claude:bg-2",
			"old_state":      "waiting_process",
			"new_state":      "idle",
			"last_assistant": "Background check finished.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), time.Now().Add(150*time.Second), false); !flushed {
		t.Fatal("expected settled waiting_process -> idle to flush once")
	}
	inbox3, _ := eng.store.ListInbox("queued", 10)
	if len(inbox3) != 3 {
		t.Fatalf("expected 3rd inbox wake after coalesced waiting_process -> idle, got %d (%+v)", len(inbox3), inbox3)
	}

	// 5. agent.watch idle -> waiting_process -> idle flap is suppressed even after >30s handoff window.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 908, Type: "agent.watch", Severity: "info", Source: "agents", Subject: "laptop:claude:w-flap", ChannelHint: "work",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:claude:w-flap",
			"old_state":      "working",
			"new_state":      "idle",
			"last_assistant": "Watch turn done.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	inbox4, _ := eng.store.ListInbox("queued", 10)
	if len(inbox4) != 4 {
		t.Fatalf("expected initial agent.watch idle to enqueue after settle, got %d", len(inbox4))
	}
	// Expire handoffIdleSuppressWindow to prove flap guard still blocks waiting_process -> idle with same digest.
	eng.routerMu.Lock()
	eng.lastHandoffAt["laptop:claude:w-flap"] = time.Now().Add(-time.Minute)
	eng.routerMu.Unlock()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 909, Type: "agent.watch", Severity: "info", Source: "agents", Subject: "laptop:claude:w-flap", ChannelHint: "work",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:claude:w-flap",
			"old_state":      "waiting_process",
			"new_state":      "idle",
			"last_assistant": "Watch turn done.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(85*time.Second))
	inbox5, _ := eng.store.ListInbox("queued", 10)
	if len(inbox5) != 4 {
		t.Fatalf("expected agent.watch waiting_process -> idle flap to be suppressed, got %d", len(inbox5))
	}
}

func TestAgentNotifyStatesConfigAndRouting(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultPath := filepath.Join(tmp, "vault")

	eng, err := Open(dbPath, cfgPath, vaultPath, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Default includes idle, waiting_permission, waiting_question (and excludes closed/working/waiting_process).
	defStates := eng.Config().Events.Proactive.AgentNotifyStates
	if !slices.Equal(defStates, []string{"idle", "waiting_permission", "waiting_question"}) {
		t.Fatalf("unexpected default agent_notify_states: %+v", defStates)
	}

	// 2. Validation rejects unknown states.
	badCfg := eng.Config()
	badCfg.Events.Proactive.AgentNotifyStates = []string{"idle", "bogus"}
	if _, err := eng.UpdateConfig(badCfg, false); err == nil {
		t.Fatal("expected invalid agent_notify_states value to fail validation")
	}

	// 3. Enabling closed/working/waiting_process enables batch + default watch routing,
	// while stale_timeout stays excluded.
	cfg := eng.Config()
	cfg.Events.Proactive.AgentNotifyStates = []string{"idle", "closed", "working", "waiting_process"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatalf("UpdateConfig custom agent_notify_states failed: %v", err)
	}
	live := eng.Config()

	closeEv := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:c1",
		Payload: map[string]any{"session_id": "laptop:claude:c1", "old_state": "idle", "new_state": "closed", "close_reason": "session_end_hook", "last_assistant": "Wrapped up."},
	}
	if !isActionableAgentCompletion(live.Events.Proactive, closeEv) {
		t.Fatal("expected non-stale_timeout closed actionable when closed is enabled")
	}
	if action, _ := decideStage0Route(live.Events, closeEv); action != routeBatch {
		t.Fatalf("expected closed transition -> batch when enabled, got %s", action)
	}
	staleEv := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:c2",
		Payload: map[string]any{"session_id": "laptop:claude:c2", "old_state": "idle", "new_state": "closed", "close_reason": "stale_timeout", "last_assistant": "Old."},
	}
	if isActionableAgentCompletion(live.Events.Proactive, staleEv) {
		t.Fatal("expected stale_timeout closed non-actionable even when closed is enabled")
	}
	if action, _ := decideStage0Route(live.Events, staleEv); action != routeEventsOnly {
		t.Fatalf("expected stale_timeout transition -> events_only, got %s", action)
	}
	for _, st := range []string{"working", "waiting_process"} {
		ev := events.Event{
			Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:" + st,
			Payload: map[string]any{"session_id": "laptop:claude:" + st, "old_state": "idle", "new_state": st, "title": "State " + st},
		}
		if action, _ := decideStage0Route(live.Events, ev); action != routeBatch {
			t.Fatalf("expected %s transition -> batch when enabled, got %s", st, action)
		}
		if wAction, _ := decideStage0Route(live.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s", "new_state": st}}); wAction != routeWakeOps {
			t.Fatalf("expected default agent.watch %s -> wake_ops when enabled, got %s", st, wAction)
		}
	}
	// waiting_permission was dropped -> dwell error and default watch go to events_only; explicit watch still wakes.
	if action, _ := decideStage0Route(live.Events, events.Event{
		Type: "agent.transition", Severity: "error", Source: "assistant_sweep",
		Payload: map[string]any{"session_id": "s", "new_state": "waiting_permission"},
	}); action != routeEventsOnly {
		t.Fatalf("expected disabled waiting_permission dwell -> events_only, got %s", action)
	}
	if wAction, _ := decideStage0Route(live.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s", "new_state": "waiting_permission"}}); wAction != routeEventsOnly {
		t.Fatalf("expected disabled default agent.watch waiting_permission -> events_only, got %s", wAction)
	}
	if wExp, _ := decideStage0Route(live.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s", "new_state": "waiting_permission", "explicit_watch": true}}); wExp != routeWakeOps {
		t.Fatalf("expected explicit agent.watch waiting_permission -> wake_ops even when disabled globally, got %s", wExp)
	}

	// 4. Empty slice [] persists across assistant.json reload (not reset to defaults).
	emptyCfg := eng.Config()
	emptyCfg.Events.Proactive.AgentNotifyStates = []string{}
	if _, err := eng.UpdateConfig(emptyCfg, false); err != nil {
		t.Fatalf("UpdateConfig empty agent_notify_states failed: %v", err)
	}
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	eng2, err := Open(dbPath, cfgPath, vaultPath, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()
	reloaded := eng2.Config().Events.Proactive.AgentNotifyStates
	if reloaded == nil || len(reloaded) != 0 {
		t.Fatalf("expected empty agent_notify_states [] to persist across reload, got %#v", reloaded)
	}
	if action, _ := decideStage0Route(eng2.Config().Events, events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents",
		Payload: map[string]any{"session_id": "s", "old_state": "working", "new_state": "idle", "last_assistant": "Done"},
	}); action != routeEventsOnly {
		t.Fatalf("expected idle transition -> events_only when agent_notify_states=[], got %s", action)
	}
}

func TestChannelRoutesAndDigestChannelValidation(t *testing.T) {
	t.Parallel()
	cfg := DefaultEventsConfig()
	cfg.ChannelRoutes = []EventChannelRoute{
		{EventPrefix: "slack.", ChannelID: "work"},
		{Repo: "iron-fillet", ChannelID: "work"},
		{Repo: "bdatdo0601/fleet", ChannelID: "fleet-ops"},
	}
	cfg.Proactive.DigestChannel = "#general"
	if err := ValidateEventsConfig(cfg); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
	norm := normalizeEventsConfig(cfg)
	if norm.Proactive.DigestChannel != "general" {
		t.Fatalf("expected normalized DigestChannel=general, got %q", norm.Proactive.DigestChannel)
	}

	slackEv := events.Event{Type: "slack.mention", Severity: "warn", Source: "slack:socket:purplefish", Subject: "slack:purplefish:C123:1700.1"}
	if act, ch := decideStage0Route(norm, slackEv); act != routeBatch || ch != "work" {
		t.Fatalf("expected slack.mention -> batch/work, got %s/%s", act, ch)
	}

	workPR := events.Event{Type: "github.ci.failed", Severity: "error", Source: "github", Subject: "github:purplefish-ai/iron-fillet#15801"}
	if act, ch := decideStage0Route(norm, workPR); act != routeBatch || ch != "work" {
		t.Fatalf("expected iron-fillet PR -> batch/work, got %s/%s", act, ch)
	}

	workAgent := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "mbpppf2:codex:1",
		Payload: map[string]any{"session_id": "mbpppf2:codex:1", "old_state": "working", "new_state": "idle", "repo": "iron-fillet", "last_assistant": "Done"},
	}
	if act, ch := decideStage0Route(norm, workAgent); act != routeBatch || ch != "work" {
		t.Fatalf("expected iron-fillet agent -> batch/work, got %s/%s", act, ch)
	}

	fleetAgent := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:agy:2",
		Payload: map[string]any{"session_id": "laptop:agy:2", "old_state": "working", "new_state": "idle", "repo": "fleet", "last_assistant": "Done"},
	}
	if act, ch := decideStage0Route(norm, fleetAgent); act != routeBatch || ch != "fleet-ops" {
		t.Fatalf("expected fleet agent -> batch/fleet-ops, got %s/%s", act, ch)
	}

	hinted := events.Event{Type: "slack.mention", Severity: "warn", ChannelHint: "general", Subject: "slack:purplefish:C123:1700.2"}
	if _, ch := decideStage0Route(norm, hinted); ch != "general" {
		t.Fatalf("expected ChannelHint to override ChannelRoutes, got %q", ch)
	}

	// Validation errors for ChannelRoutes and DigestChannel.
	for _, bad := range []EventsConfig{
		func() EventsConfig {
			c := DefaultEventsConfig()
			c.ChannelRoutes = []EventChannelRoute{{EventPrefix: "slack.", ChannelID: "events"}}
			return c
		}(),
		func() EventsConfig {
			c := DefaultEventsConfig()
			c.ChannelRoutes = []EventChannelRoute{{ChannelID: "work"}}
			return c
		}(),
		func() EventsConfig {
			c := DefaultEventsConfig()
			c.Proactive.DigestChannel = "events"
			return c
		}(),
	} {
		if err := ValidateEventsConfig(bad); err == nil {
			t.Fatalf("expected ValidateEventsConfig error for %+v", bad)
		}
	}
}

func TestProactiveBatchPartitioningAndTopicIsolation(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var triages [][]string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			State     map[string]any `json:"state"`
			Questions map[string]any `json:"questions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if _, ok := req.Questions["idle_status"]; ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"idle_status": map[string]any{"choice": "terminal_complete", "probabilities": map[string]float64{"terminal_complete": 0.95}},
				},
			})
			return
		}
		evs, _ := req.State["events"].([]any)
		var subjs []string
		for _, raw := range evs {
			m, _ := raw.(map[string]any)
			subjs = append(subjs, strVal(m["subject"]))
		}
		mu.Lock()
		triages = append(triages, subjs)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"action": map[string]any{"value": "suggest", "prob": 0.9},
			},
		})
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	if _, err := eng.store.UpsertChannel("work", "#work", "Work Slack & iron-fillet", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive.BatchDebounceSeconds = 30
	cfg.Events.Proactive.AgentDebounceSeconds = 30
	cfg.Events.Proactive.BatchMaxWaitMinutes = 10
	cfg.Events.Proactive.SalienceThreshold = 5.0
	cfg.Events.Proactive.MaxWakesPerHour = 10
	cfg.Events.ChannelRoutes = []EventChannelRoute{
		{EventPrefix: "slack.", ChannelID: "work"},
		{Repo: "iron-fillet", ChannelID: "work"},
		{Repo: "bdatdo0601/fleet", ChannelID: "fleet-ops"},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	// Mixed burst:
	// 1) Slack mention -> #work (salience 5.0, ready)
	// 2) Fleet PR CI failure -> #fleet-ops (salience 5.5, ready)
	// 3) Low-salience Slack message in another thread -> #work (salience 1.0, must stay pending on debounce!)
	eng.enqueueProactiveBatch(events.Event{
		ID: 201, Type: "slack.mention", Severity: "warn", Source: "slack:socket:purplefish",
		Subject: "slack:purplefish:C0AMXGAV47L:179675.100", Title: "Mention in #fillet-packet-review",
		Payload: makeConvPayload("slack", "purplefish", "C0AMXGAV47L", "channel", "179675.100", "179675.100", "179675.100", "mention", map[string]any{"is_mention": true}),
	}, t0)
	eng.enqueueProactiveBatch(events.Event{
		ID: 202, Type: "github.ci.failed", Severity: "error", Source: "github",
		Subject: "github:bdatdo0601/fleet#88", Title: "CI failed on PR #88",
	}, t0)
	eng.enqueueProactiveBatch(events.Event{
		ID: 203, Type: "slack.message", Severity: "info", Source: "slack:socket:purplefish",
		Subject: "slack:purplefish:C07TCN6EB6E:179676.200", Title: "Minor note",
		Payload: makeConvPayload("slack", "purplefish", "C07TCN6EB6E", "channel", "179676.200", "179676.200", "179676.200", "message", nil),
	}, t0)

	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(45*time.Second), false); !flushed {
		t.Fatal("expected ready partitions to flush after debounce")
	}

	mu.Lock()
	gotTriages := slices.Clone(triages)
	mu.Unlock()
	if len(gotTriages) != 2 {
		t.Fatalf("expected 2 separate partition triages, got %d: %+v", len(gotTriages), gotTriages)
	}
	for _, subjs := range gotTriages {
		if len(subjs) != 1 {
			t.Fatalf("expected each partition triage to contain 1 isolated subject, got %+v", gotTriages)
		}
	}

	inbox, err := eng.store.ListInbox("queued", 10)
	if err != nil || len(inbox) != 2 {
		t.Fatalf("expected 2 queued event_batch items (#work and #general), got %+v (%v)", inbox, err)
	}
	byChannel := map[string]InboxEvent{}
	for _, item := range inbox {
		byChannel[item.ChannelID] = item
	}
	if byChannel["work"].ChannelID != "work" || byChannel["general"].ChannelID != "general" {
		t.Fatalf("expected separate routed channels #work and #general, got %+v", byChannel)
	}
	if !strings.Contains(byChannel["work"].PayloadJSON, "conversation_bindings") || strings.Contains(byChannel["work"].PayloadJSON, "github:bdatdo0601/fleet#88") {
		t.Fatalf("expected #work batch payload isolated to Slack event, got %s", byChannel["work"].PayloadJSON)
	}
	if !strings.Contains(byChannel["general"].PayloadJSON, "ops_bindings") || strings.Contains(byChannel["general"].PayloadJSON, "C0AMXGAV47L") {
		t.Fatalf("expected #general batch payload isolated to GitHub event, got %s", byChannel["general"].PayloadJSON)
	}

	// Sub-threshold Slack message (ID 203) stayed in pendingBatch during debounce, then flushes through Jev at maxWait.
	eng.routerMu.Lock()
	pendingLen := len(eng.pendingBatch)
	eng.routerMu.Unlock()
	if pendingLen != 1 {
		t.Fatalf("expected 1 sub-threshold partition retained in pendingBatch, got %d", pendingLen)
	}
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(15*time.Minute), false); !flushed {
		t.Fatal("expected remaining low-salience partition to flush through Jev at maxWait")
	}
	eng.routerMu.Lock()
	pendingAfter := len(eng.pendingBatch)
	eng.routerMu.Unlock()
	if pendingAfter != 0 {
		t.Fatalf("expected pendingBatch drained after maxWait expiration, got %d", pendingAfter)
	}
}

func TestIsSpecificTopicSubjectSubstringSafety(t *testing.T) {
	t.Parallel()
	for _, reject := range []string{"fleet", "bdatdo0601/fleet", "github:bdatdo0601/fleet", "github:bdatdo0601/fleet@main", "slack:purplefish:C123"} {
		if isSpecificTopicSubject(reject) {
			t.Fatalf("expected %q NOT to be treated as specific substring-matchable subject", reject)
		}
	}
	for _, allow := range []string{"github:bdatdo0601/fleet#88", "slack:purplefish:C123:1700.1", "laptop:antigravity:1a1ca166-ec8"} {
		if !isSpecificTopicSubject(allow) {
			t.Fatalf("expected %q to be allowed for specific topic matching", allow)
		}
	}

	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
	}
	top, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Unrelated Fleet Release Topic", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: top.ID,
		Role: "assistant", Content: "Checked github:bdatdo0601/fleet release notes.",
	})

	// Bare repo subject must NOT hijack unrelated topic via substring match.
	bareEv := events.Event{Type: "github.release", Subject: "github:bdatdo0601/fleet"}
	if got := eng.resolveEventTopicID(*ch, bareEv); got != "" {
		t.Fatalf("expected bare repo subject not to hijack topic %q, got %q", top.ID, got)
	}

	// Specific PR subject mentioning #88 DOES match a topic containing github:bdatdo0601/fleet#88.
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: top.ID,
		Role: "assistant", Content: "Investigating github:bdatdo0601/fleet#88 CI failure.",
	})
	prEv := events.Event{Type: "github.ci.failed", Subject: "github:bdatdo0601/fleet#88"}
	if got := eng.resolveEventTopicID(*ch, prEv); got != top.ID {
		t.Fatalf("expected specific PR subject to match topic %q, got %q", top.ID, got)
	}
}

func TestFlushProactiveBatchDuringQuietHoursPreservesPriority(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "suggest", "prob": 0.92},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "23:00"
	cfg.Events.QuietHoursEnd = "07:00"
	cfg.Events.Proactive.SalienceThreshold = 5.0
	cfg.Events.Proactive.BatchDebounceSeconds = 60
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 9, 0, 15, 0, 0, time.UTC)
	eng.enqueueProactiveBatch(events.Event{
		ID:       901,
		Type:     "github.ci.failed",
		Severity: "error",
		Source:   "github:webhook",
		Subject:  "github:bdatdo0601/fleet#99",
		Title:    "CI failed on PR #99",
		Summary:  "test job failed",
		Payload:  map[string]any{"repo": "bdatdo0601/fleet"},
	}, t0)

	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(3*time.Minute), false); !flushed {
		t.Fatal("expected quiet-hours batch to preserve priority and flush")
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 {
		t.Fatalf("expected 1 queued inbox turn preserving priority during quiet hours, got %d (%+v)", len(inbox), inbox)
	}
	if unread := eng.store.CountUnreadDigestItems(); unread != 0 {
		t.Fatalf("expected 0 unread digest items when quiet-hours batch escalated to inbox, got %d", unread)
	}
	items, _ := eng.store.ListDigestItems(DigestStatusEscalated, "github", "", 10)
	if len(items) != 1 || items[0].Subject != "github:bdatdo0601/fleet#99" || items[0].EscalatedInboxID <= 0 {
		t.Fatalf("expected salient quiet-hours batch to record escalated Digest ledger card with inbox ID, got %+v", items)
	}
	evMsgs, _ := eng.store.ListMessages("events", 20)
	if !slices.ContainsFunc(evMsgs, func(m Message) bool { return strings.Contains(m.Content, "-> suggest (#") }) {
		t.Fatalf("expected [STREAM] suggest trace line in #events, got %+v", evMsgs)
	}
}

func TestFlushProactiveBatchWakeCapDefersToDigest(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "suggest", "prob": 0.9},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive.SalienceThreshold = 5.0
	cfg.Events.Proactive.BatchDebounceSeconds = 60
	cfg.Events.Proactive.MaxWakesPerHour = 1
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	eng.enqueueProactiveBatch(events.Event{
		ID:       911,
		Type:     "github.ci.failed",
		Severity: "error",
		Subject:  "github:bdatdo0601/fleet#101",
		Title:    "CI failed #101",
	}, t0)
	if !eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(2*time.Minute), false) {
		t.Fatal("expected first batch to flush")
	}

	eng.enqueueProactiveBatch(events.Event{
		ID:       912,
		Type:     "github.ci.failed",
		Severity: "error",
		Subject:  "github:bdatdo0601/fleet#102",
		Title:    "CI failed #102",
	}, t0.Add(3*time.Minute))
	if !eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(5*time.Minute), false) {
		t.Fatal("expected wake-cap deferral flush to succeed")
	}

	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 {
		t.Fatalf("expected exactly 1 queued wake within 1/h cap, got %d", len(inbox))
	}
	escalatedItems, _ := eng.store.ListDigestItems(DigestStatusEscalated, "github", "", 10)
	has101 := slices.ContainsFunc(escalatedItems, func(d DigestItem) bool {
		return d.Subject == "github:bdatdo0601/fleet#101" && d.EscalatedInboxID > 0
	})
	unreadItems, _ := eng.store.ListDigestItems(DigestStatusUnread, "github", "", 10)
	has102 := slices.ContainsFunc(unreadItems, func(d DigestItem) bool { return d.Subject == "github:bdatdo0601/fleet#102" })
	if !has101 || !has102 {
		t.Fatalf("expected #101 escalated in ledger and deferred #102 unread in Event Digest, escalated=%+v unread=%+v", escalatedItems, unreadItems)
	}
}

func TestSubThresholdBatchJevCatchesActionableMergedPRAndHaikuSummary(t *testing.T) {
	t.Parallel()
	nextAction := "suggest"
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": nextAction, "prob": 0.91},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"content": `{"title":"Haiku PR Summary","summary":"Compact Haiku summary.","bullets":["bullet 1"]}`,
					},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive.BatchDebounceSeconds = 60
	cfg.Events.Proactive.BatchMaxWaitMinutes = 5
	cfg.Events.Proactive.SalienceThreshold = 5.0
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Part 1: Single sub-threshold PR comment (1.5 < 5.0) flushed at 5m maxWait; Jev flags suggest -> inbox + Haiku Digest card.
	t0 := time.Now()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:       921,
		Type:     "github.pr.comment",
		Severity: "info",
		Source:   "github:webhook",
		Subject:  "github:bdatdo0601/fleet#104",
		Title:    "PR #104 comment",
		Summary:  "Please check race condition",
		Payload:  map[string]any{"repo": "bdatdo0601/fleet"},
	})
	if !eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(6*time.Minute), false) {
		t.Fatal("expected sub-threshold github.pr.comment to flush at 5m maxWait")
	}
	inbox1, _ := eng.store.ListInbox("queued", 10)
	if len(inbox1) != 1 {
		t.Fatalf("expected 1 queued inbox turn when Jev flagged suggest, got %d", len(inbox1))
	}
	if unread := eng.store.CountUnreadDigestItems(); unread != 0 {
		t.Fatalf("expected 0 unread digest items when #104 escalated to inbox, got %d", unread)
	}
	items1, _ := eng.store.ListDigestItems(DigestStatusEscalated, "github", "", 10)
	if len(items1) != 1 || items1[0].Subject != "github:bdatdo0601/fleet#104" || items1[0].EscalatedInboxID <= 0 {
		t.Fatalf("expected 1 zero-token escalated ledger item for #104, got %+v", items1)
	}

	// Part 2: github.pr.merged (weight 1.0) flushed with Jev=fyi -> Digest card only, no new inbox turn.
	nextAction = "fyi"
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:       922,
		Type:     "github.pr.merged",
		Severity: "info",
		Source:   "github:webhook",
		Subject:  "github:bdatdo0601/fleet#105",
		Title:    "PR #105 merged",
		Summary:  "Merged feat/digest",
		Payload:  map[string]any{"repo": "bdatdo0601/fleet"},
	})
	if !eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(12*time.Minute), false) {
		t.Fatal("expected github.pr.merged (weight 1.0) to flush at 5m maxWait")
	}
	inbox2, _ := eng.store.ListInbox("queued", 10)
	if len(inbox2) != 1 {
		t.Fatalf("expected no new inbox turn for github.pr.merged with fyi, got %d", len(inbox2))
	}
	items2, _ := eng.store.ListDigestItems(DigestStatusUnread, "github", "", 10)
	has105 := slices.ContainsFunc(items2, func(d DigestItem) bool {
		return d.Subject == "github:bdatdo0601/fleet#105" && d.Title == "Haiku PR Summary"
	})
	if !has105 {
		t.Fatalf("expected Haiku-summarized Digest item for #105 merged PR, got %+v", items2)
	}
}

func TestBatchFYIDoesNotReopenDoneTopicAndAttachRespectsDone(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	doneTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "PR 109 Topic",
		Status:       TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.AppendMessage(Message{
		ChannelID:    "general",
		ContextEpoch: 1,
		TopicID:      doneTop.ID,
		Role:         "assistant",
		Content:      "Merged PR #109 into main.",
	}); err != nil {
		t.Fatal(err)
	}

	ev := events.Event{
		ID:      1201,
		Type:    "github.pr.merged",
		Subject: "github:bdatdo0601/fleet#109",
		Title:   "PR #109 merged",
		Summary: "PR #109 closed",
	}
	now := time.Now()
	eng.executeBatchTriage(t.Context(), eng.Config().Events, []events.Event{ev}, 5.0, batchTriageResult{
		Decision:      "fyi",
		TargetChannel: "general",
	}, now)

	reloaded, err := eng.store.GetTopic(doneTop.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Status != TopicStatusDone {
		t.Fatalf("expected fyi batch not to reopen done topic, got status=%q", reloaded.Status)
	}
	msgs, _ := eng.store.ListMessagesByTopic("general", doneTop.ID, 10)
	if len(msgs) != 1 {
		t.Fatalf("expected fyi batch not to append messages to done topic, got %d", len(msgs))
	}

	ev2 := ev
	ev2.ID = 1202
	eng.executeBatchTriage(t.Context(), eng.Config().Events, []events.Event{ev2}, 5.0, batchTriageResult{
		Decision:              "attach_context",
		TargetChannel:         "general",
		MatchedTopicID:        doneTop.ID,
		MatchedTopicChannelID: "general",
	}, now.Add(time.Minute))

	reloaded, _ = eng.store.GetTopic(doneTop.ID)
	if reloaded.Status != TopicStatusDone {
		t.Fatalf("expected attach_context not to reopen done topic, got status=%q", reloaded.Status)
	}
	msgs, _ = eng.store.ListMessagesByTopic("general", doneTop.ID, 10)
	if len(msgs) != 1 {
		t.Fatalf("expected attach_context not to attach to done topic, got %d", len(msgs))
	}
	items, _ := eng.store.ListDigestItems(DigestStatusUnread, "", "", 10)
	if len(items) == 0 {
		t.Fatal("expected attach_context fallback to record event in Event Digest")
	}
}

func TestExplicitChannelRouteIsolatesFuzzyTopicCandidatesAndPreservesBindings(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.Events.ChannelRoutes = []EventChannelRoute{{EventPrefix: "slack.", ChannelID: "work"}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	genTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "General Ongoing Thread",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	slackBatch := []events.Event{{
		ID:      1301,
		Type:    "slack.message",
		Subject: "slack:purplefish:C0AMXGAV47L:1796825614.346509",
		Title:   "Slack message in C0AMXGAV47L",
		Payload: makeConvPayload("slack", "purplefish", "C0AMXGAV47L", "channel", "", "1796825614.346509", "1796825614.346509", "message", nil),
	}}
	state := map[string]any{}
	boundTop, candMap, _ := eng.prepareTriageTopicState(eng.Config().Events, slackBatch, state)
	if boundTop != nil || len(candMap) != 0 {
		t.Fatalf("expected slack.* routed to #work not to see #general fuzzy candidates, got bound=%+v candMap=%+v", boundTop, candMap)
	}

	// Unrouted event still sees cross-channel fuzzy candidates.
	unrouted := []events.Event{{
		ID:      1302,
		Type:    "agent.transition",
		Subject: "laptop:antigravity:abc",
		Title:   "Agent abc idle",
	}}
	_, candUnrouted, _ := eng.prepareTriageTopicState(eng.Config().Events, unrouted, map[string]any{})
	if _, ok := candUnrouted[genTop.ID]; !ok {
		t.Fatalf("expected unrouted event to see #general ongoing candidate, got %+v", candUnrouted)
	}

	// Deterministic bound Slack thread still resolves cross-channel.
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:   genTop.ID,
		Provider:  "slack",
		Account:   "purplefish",
		ChannelID: "C0AMXGAV47L",
		ThreadTS:  "1796825614.346509",
		RootTS:    "1796825614.346509",
	}); err != nil {
		t.Fatal(err)
	}
	slackBatch[0].Payload["conversation"].(map[string]any)["thread_id"] = "1796825614.346509"
	bound, _, _ := eng.prepareTriageTopicState(eng.Config().Events, slackBatch, map[string]any{})
	if bound == nil || bound.ID != genTop.ID {
		t.Fatalf("expected explicit Slack binding to resolve cross-channel topic %s, got %+v", genTop.ID, bound)
	}
}

func TestAppendSilentTopicNoteDedupeAndCleanEventTopicTitles(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	top, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Silent Dedupe",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	note := "**Matched Event Update**\n- `session-1` -> `idle`: Done"
	eng.appendSilentTopicNote(top, "event_context", note)
	eng.appendSilentTopicNote(top, "event_context", note)
	msgs, _ := eng.store.ListMessagesByTopic("general", top.ID, 10)
	if len(msgs) != 1 {
		t.Fatalf("expected duplicate consecutive silent note to be suppressed, got %d messages", len(msgs))
	}

	if shouldRefineTopicTitle(&Topic{ID: "t", Title: "PR #109 opened"}, 1, false) {
		t.Fatal("expected non-forced 1-message topic not to trigger title refinement")
	}
	if !shouldRefineTopicTitle(&Topic{ID: "t", Title: "PR #109 opened"}, 1, true) {
		t.Fatal("expected forced 1-message autonomous topic to qualify for title refinement")
	}
	ch, _ := eng.store.GetChannel("general")
	payload := map[string]any{
		"topic_title":   buildEventTopicTitle([]events.Event{{Type: "github.pr.opened", Title: "PR #109 opened (bdatdo0601/fleet)"}}),
		"topic_summary": buildEventTopicSummary([]events.Event{{Type: "github.pr.opened", Title: "PR #109 opened (bdatdo0601/fleet)"}}),
	}
	tid, title, _, _, _ := eng.resolveChatOrNonChatTopic(t.Context(), eng.Config(), *ch, InboxEvent{Source: "event_batch"}, payload, "Proactive Event Batch (1 events)", 0)
	if tid == "" || strings.Contains(title, "[event_batch]") || strings.Contains(title, "Proactive Event Batch") {
		t.Fatalf("expected clean initial topic title for event_batch, got id=%q title=%q", tid, title)
	}
}

func TestEvaluatedIdleDigestPersistsAcrossEngineReopen(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultDir := filepath.Join(tmp, "vault")

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"idle_status": map[string]any{"choice": "in_progress_waiting", "probabilities": map[string]float64{"in_progress_waiting": 0.96}},
			},
		})
	}))
	defer llmSrv.Close()

	eng1, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := eng1.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Models.Decision = "typesafe/jev-1.14"
	if _, err := eng1.UpdateConfig(cfg, false); err != nil {
		_ = eng1.Close()
		t.Fatal(err)
	}

	ev := events.Event{
		ID:      1401,
		Type:    "agent.transition",
		Source:  "agents",
		Subject: "laptop:antigravity:sess-1",
		Payload: map[string]any{
			"session_id":     "laptop:antigravity:sess-1",
			"new_state":      "idle",
			"last_assistant": "Merged PR #109 into main.",
		},
	}
	eng1.processSettledIdleCheck(t.Context(), &pendingIdleCheck{
		SessionID:       "laptop:antigravity:sess-1",
		TransitionEvent: &ev,
	}, nil, time.Now())
	if err := eng1.Close(); err != nil {
		t.Fatal(err)
	}

	eng2, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()

	if eng2.shouldDispatchSweepIdle("laptop:antigravity:sess-1", "laptop:antigravity:sess-1", ev) {
		t.Fatal("expected evaluated idle digest persisted across restart to suppress duplicate sweep dispatch")
	}
}

func TestWaitingWatchSuppressesDwellSweepAndTriageWakeCap(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var jevCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		jevCalls++
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"action": map[string]any{"value": "ops_turn", "prob": 0.92},
			},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.WaitingDwellMinutes = 2
	cfg.Events.Proactive.MaxWakesPerHour = 1
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. agent.watch waiting_permission records watch alert and suppresses 2m dwell sweep.
	t0 := time.Now().UTC()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1501, Type: "agent.watch", Severity: "info", Source: "agents", Subject: "laptop:claude:wait-1", ChannelHint: "work",
		Payload: map[string]any{
			"origin_trusted": true,
			"explicit_watch": true,
			"session_id":     "laptop:claude:wait-1",
			"new_state":      "waiting_permission",
		},
	})
	snaps := []sweepAgentSnapshot{{
		SessionID:      "laptop:claude:wait-1",
		Device:         "laptop",
		Harness:        "claude",
		Name:           "wait-worker",
		State:          "waiting_permission",
		StateChangedAt: t0.Add(-5 * time.Minute).Format(time.RFC3339),
		Summary:        "Needs permission for rm",
	}}
	eng.sweepWaitingAgentsFromSnapshots(eng.Config().Events, snaps, t0)
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 1 {
		t.Fatalf("expected only 1 inbox wake (no duplicate dwell sweep), got %d", len(inbox))
	}

	// Leaving waiting state clears watch alert so a later waiting dwell triggers normally.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1502, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:wait-1",
		Payload: map[string]any{"session_id": "laptop:claude:wait-1", "old_state": "waiting_permission", "new_state": "working"},
	})
	eng.routerMu.Lock()
	_, stillWatched := eng.waitingWatchAlerted["laptop:claude:wait-1"]
	eng.routerMu.Unlock()
	if stillWatched {
		t.Fatal("expected waitingWatchAlerted cleared when session left waiting state")
	}

	// 2. routeTriage respects MaxWakesPerHour=1 and defers 2nd ops_turn to Event Digest.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1503, Type: "agent.job", Severity: "error", Source: "agents", Subject: "job-1", Title: "Job 1 failed",
		Payload: map[string]any{"status": "failed"},
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1504, Type: "agent.job", Severity: "error", Source: "agents", Subject: "job-2", Title: "Job 2 failed",
		Payload: map[string]any{"status": "failed"},
	})
	inboxAfter, _ := eng.store.ListInbox("queued", 10)
	if len(inboxAfter) != 2 { // 1 watch + 1 first job triage
		t.Fatalf("expected 2nd routeTriage wake capped at MaxWakesPerHour=1, got %d (%+v)", len(inboxAfter), inboxAfter)
	}
	dg, _ := eng.store.ListDigestItems(DigestStatusUnread, "", "", 10)
	if !slices.ContainsFunc(dg, func(d DigestItem) bool { return d.Subject == "job-2" }) {
		t.Fatalf("expected capped routeTriage job-2 deferred to Event Digest, got %+v", dg)
	}
}

func TestPerPartitionTimersTrustIsolationAndBiasPreservation(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var triages [][]string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			State map[string]any `json:"state"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		evs, _ := req.State["events"].([]any)
		var ids []string
		for _, raw := range evs {
			m, _ := raw.(map[string]any)
			ids = append(ids, strVal(m["subject"]))
		}
		mu.Lock()
		triages = append(triages, ids)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{"action": map[string]any{"value": "suggest", "prob": 0.9}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive.BatchDebounceSeconds = 60
	cfg.Events.Proactive.BatchMaxWaitMinutes = 5
	cfg.Events.Proactive.SalienceThreshold = 5.0
	cfg.Events.Proactive.MaxWakesPerHour = 10
	cfg.Events.TrustRules = []EventTrustRule{{Source: "trusted-ci", Type: "*", Trust: "trusted"}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ch, _ := eng.store.GetChannel("work")
	top, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "PR #55", Status: TopicStatusOngoing})
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: top.ID, Provider: "github", Account: "org/repo", ChannelID: "github:org/repo#55", ChannelType: "pr", Subject: "github:org/repo#55",
	})
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: top.ID, Provider: "slack", Account: "work", ChannelID: "C55", ChannelType: "channel", ThreadTS: "55.1", RootTS: "55.1", Subject: "slack:work:C55:55.1",
	})

	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	// Partition A (ready at t0, debounce 60s): trusted CI failure bound to top.
	eng.enqueueProactiveBatch(events.Event{
		ID: 1601, Type: "github.ci.failed", Severity: "error", Source: "trusted-ci", Subject: "github:org/repo#55", Title: "Trusted CI failed",
	}, t0)
	// Same-trust bound Slack mention on same topic -> coalesces with Partition A!
	eng.enqueueProactiveBatch(events.Event{
		ID: 1602, Type: "slack.mention", Severity: "warn", Source: "trusted-ci", Subject: "slack:work:C55:55.1", Title: "Trusted Slack mention",
		Payload: makeConvPayload("slack", "work", "C55", "channel", "55.1", "55.1", "55.1", "mention", map[string]any{"is_mention": true}),
	}, t0.Add(10*time.Second))
	// Untrusted event on the SAME bound topic at t0+50s -> MUST stay in separate untrusted partition AND not reset Partition A's debounce!
	eng.enqueueProactiveBatch(events.Event{
		ID: 1603, Type: "github.pr.comment", Severity: "info", Source: "github:webhook", Subject: "github:org/repo#55", Title: "Untrusted comment",
	}, t0.Add(50*time.Second))

	// At t0+75s: Partition A's LastAt (t0+10s) is 65s old (>=60s debounce), so Partition A flushes immediately despite untrusted arriving at t0+50s!
	if !eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(75*time.Second), false) {
		t.Fatal("expected trusted Partition A to flush on its own debounce")
	}
	inbox1, _ := eng.store.ListInbox("queued", 10)
	if len(inbox1) != 1 || inbox1[0].TopicID != top.ID || !strings.Contains(inbox1[0].PayloadJSON, `"untrusted_event":false`) {
		t.Fatalf("expected 1 trusted bound-topic wakeup coalescing github+slack, got %+v", inbox1)
	}
	// Untrusted partition must still remain pending (not prematurely flushed by Partition A).
	eng.routerMu.Lock()
	remLen := len(eng.pendingBatch)
	eng.routerMu.Unlock()
	if remLen != 1 {
		t.Fatalf("expected untrusted partition retained until its own maxWait, got %d", remLen)
	}

	// Verify learned streamSalienceBias is preserved in partition salience.
	patKey := streamPatternKey("github", "github.pr.comment", "org/repo", "", "github:org/repo#88")
	_ = eng.store.RecordStreamFeedback(patKey, "github", "github.pr.comment", "escalate", "work", "important", t0.Format(time.RFC3339))
	_ = eng.store.RecordStreamFeedback(patKey, "github", "github.pr.comment", "escalate", "work", "important", t0.Format(time.RFC3339))
	biasEv := events.Event{
		ID: 1604, Type: "github.pr.comment", Severity: "info", Source: "github:webhook", Subject: "github:org/repo#88",
		Payload: map[string]any{"repo": "org/repo"},
	}
	eng.enqueueProactiveBatch(biasEv, t0.Add(6*time.Minute))
	eng.routerMu.Lock()
	parts := eng.partitionProactiveBatch(eng.Config().Events, eng.pendingBatch)
	eng.routerMu.Unlock()
	var foundBiasSalience float64
	for _, p := range parts {
		for _, ev := range p.Events {
			if ev.ID == 1604 {
				foundBiasSalience = p.Salience
			}
		}
	}
	rawW := eventSalienceWeight(eng.Config().Events.Proactive, biasEv)
	if foundBiasSalience <= rawW {
		t.Fatalf("expected partition salience to retain positive streamSalienceBias (> %.2f), got %.2f", rawW, foundBiasSalience)
	}
}

func TestNoisyGitHubReleasesAndFallbackDecisionDefaults(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			// Return an unrecognized decision value to exercise fallback handling.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "unknown_choice", "prob": 0.5},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	for _, action := range []string{"created", "edited", "released", "deleted", "published"} {
		ev := events.Event{
			ID:       int64(2100 + len(action)),
			Type:     "github.release",
			Severity: "info",
			Source:   "github:webhook",
			Subject:  "github:bdatdo0601/fleet",
			Title:    "GitHub release " + action,
			Payload:  map[string]any{"action": action, "repo": "bdatdo0601/fleet"},
		}
		if w := eventSalienceWeight(cfg.Events.Proactive, ev); w != 0.0 {
			t.Fatalf("expected github.release (%s) weight=0.0, got %.2f", action, w)
		}
		if action != "published" && !isNoisyGitHubEvent(ev) {
			t.Fatalf("expected github.release (%s) flagged as noisy", action)
		}
		if action == "published" && isNoisyGitHubEvent(ev) {
			t.Fatalf("expected github.release (published) not flagged as noisy")
		}
		eng.HandleBusEvent(t.Context(), ev)
	}
	eng.routerMu.Lock()
	pendingLen := len(eng.pendingBatch)
	eng.routerMu.Unlock()
	if pendingLen != 0 {
		t.Fatalf("expected github.release burst not to enter pendingBatch, got %d", pendingLen)
	}

	infoBatch := []events.Event{{ID: 2150, Type: "slack.message", Severity: "info", Subject: "slack:work:C1:1", Payload: makeConvPayload("slack", "work", "C1", "channel", "", "1", "1", "message", nil)}}
	if res := eng.triageEventBatchWithSystem1(t.Context(), infoBatch, 1.0); res.Decision != "fyi" {
		t.Fatalf("expected unrecognized triage fallback for info batch to be fyi, got %q", res.Decision)
	}
	errBatch := []events.Event{{ID: 2151, Type: "github.ci.failed", Severity: "error", Subject: "github:org/repo#1"}}
	if res := eng.triageEventBatchWithSystem1(t.Context(), errBatch, 5.5); res.Decision != "quiet_prep" {
		t.Fatalf("expected unrecognized triage fallback for error batch to be quiet_prep, got %q", res.Decision)
	}
}

func TestWakeBudgetEnforcedForTriagedIdleAndSlackAmbiguity(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "ops_turn", "prob": 0.9},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Proactive.MaxWakesPerHour = 1
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	// First wake consumes the 1/h budget via triaged unwatched idle transition.
	eng.dispatchUnwatchedIdleTransition(t.Context(), events.Event{
		ID:       2201,
		Type:     "agent.transition",
		Severity: "error",
		Source:   "agents",
		Subject:  "mac:claude:s1",
		Title:    "Agent s1 failed",
		Payload:  map[string]any{"session_id": "mac:claude:s1", "new_state": "idle"},
	}, now)
	inbox1, _ := eng.store.ListInbox("queued", 10)
	if len(inbox1) != 1 {
		t.Fatalf("expected first triaged idle event to wake inbox, got %+v", inbox1)
	}

	// Second wake in the same hour (conversation.reconcile_ambiguous) must hit wake budget and defer to unread digest.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:          2202,
		Type:        "conversation.reconcile_ambiguous",
		Severity:    "warn",
		Source:      "conversation_reconcile",
		Subject:     "slack:work:C10:100.1",
		ChannelHint: "general",
		Title:       "Ambiguous Slack update",
		Payload:     map[string]any{"prompt": "Check ambiguity"},
	})
	inbox2, _ := eng.store.ListInbox("queued", 10)
	if len(inbox2) != 1 {
		t.Fatalf("expected wake budget to suppress conversation.reconcile_ambiguous wake, got %+v", inbox2)
	}
	unread, _ := eng.store.ListDigestItems(DigestStatusUnread, "", "", 10)
	if !slices.ContainsFunc(unread, func(d DigestItem) bool { return d.Subject == "slack:work:C10:100.1" }) {
		t.Fatalf("expected deferred conversation.reconcile_ambiguous in unread digest, got %+v", unread)
	}

	// Second triaged idle transition within the same hour must also defer to unread digest.
	eng.dispatchUnwatchedIdleTransition(t.Context(), events.Event{
		ID:       2203,
		Type:     "agent.transition",
		Severity: "error",
		Source:   "agents",
		Subject:  "mac:claude:s2",
		Title:    "Agent s2 failed",
		Payload:  map[string]any{"session_id": "mac:claude:s2", "new_state": "idle"},
	}, now.Add(time.Minute))
	inbox3, _ := eng.store.ListInbox("queued", 10)
	if len(inbox3) != 1 {
		t.Fatalf("expected wake budget to defer second triaged idle event, got %+v", inbox3)
	}
	unread2, _ := eng.store.ListDigestItems(DigestStatusUnread, "", "", 10)
	if !slices.ContainsFunc(unread2, func(d DigestItem) bool { return d.Subject == "mac:claude:s2" }) {
		t.Fatalf("expected deferred triaged idle event in unread digest, got %+v", unread2)
	}
}
