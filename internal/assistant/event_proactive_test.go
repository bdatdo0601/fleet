package assistant

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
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

func maybeHandleMockDigestSynthesis(w http.ResponseWriter, r *http.Request) bool {
	bodyBytes, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		return false
	}
	var payload struct {
		Task  string           `json:"task"`
		Items []map[string]any `json:"items"`
	}
	for _, m := range req.Messages {
		if m.Role != "user" {
			continue
		}
		raw := m.Content
		start := strings.IndexByte(raw, '{')
		end := strings.LastIndexByte(raw, '}')
		if start >= 0 && end > start {
			if err := json.Unmarshal([]byte(raw[start:end+1]), &payload); err == nil && payload.Task == "digest_synthesis" {
				break
			}
		}
		payload.Task = ""
	}
	if payload.Task != "digest_synthesis" {
		return false
	}
	briefs := make([]map[string]any, 0, len(payload.Items))
	for _, it := range payload.Items {
		title := strVal(it["title"])
		summary := strVal(it["summary"])
		briefs = append(briefs, map[string]any{
			"id":            strVal(it["id"]),
			"title":         title,
			"summary":       summary,
			"situation":     cmp.Or(summary, title),
			"current_state": "fyi",
			"state_detail":  title,
		})
	}
	rawJSON, _ := json.Marshal(map[string]any{"briefs": briefs})
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
	})
	return true
}

func extractTriageMockPayload(r *http.Request) ([]map[string]any, map[string]any) {
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	var payload map[string]any
	for _, m := range req.Messages {
		if m.Role == "user" {
			_ = json.Unmarshal([]byte(m.Content), &payload)
		}
	}
	rawCards, _ := payload["cards"].([]any)
	cards := make([]map[string]any, 0, len(rawCards))
	for _, rc := range rawCards {
		if m, ok := rc.(map[string]any); ok {
			cards = append(cards, m)
		}
	}
	return cards, payload
}

func TestProactiveBatchRoutingDebounceBudgetsAndDecision(t *testing.T) {
	t.Parallel()
	var decisionCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			if maybeHandleMockDigestSynthesis(w, r) {
				return
			}
			decisionCalls++
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":          strVal(c["id"]),
					"action":      "investigate",
					"channel":     "general",
					"group_key":   strVal(c["subject"]),
					"title":       strVal(c["title"]),
					"summary":     strVal(c["summary"]),
					"triage_note": "Investigate CI/PR alert",
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	cfg.Events.Triage.FastDebounceSeconds = 30
	cfg.Events.Triage.FastMaxWaitSeconds = 120
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	// Two GitHub events coalesce deterministically into one Digest card with 0 LLM calls.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 10, Type: "github.pr.review_requested", Severity: "warn", Source: "github",
		Subject: "github:org/repo#42", Title: "Review requested on PR #42", Summary: "Add event inbox",
	}, t0)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 11, Type: "github.pr.comment", Severity: "warn", Source: "github",
		Subject: "github:org/repo#42", Title: "Comment on PR #42", Summary: "Please check TestRouter",
	}, t0.Add(5*time.Second))

	// Before EDF settle expires, maybeRunTriageSweep waits without calling the LLM.
	eng.maybeRunTriageSweep(t.Context(), t0.Add(10*time.Second))
	if decisionCalls != 0 {
		t.Fatalf("expected triage sweep to wait for settle window, got calls=%d", decisionCalls)
	}

	// After settle window, sweep fires one batched Triage LLM call and enqueues #general investigation turn(s).
	eng.maybeRunTriageSweep(t.Context(), t0.Add(40*time.Second))
	if decisionCalls != 1 {
		t.Fatalf("expected 1 Triage LLM call after settle window, got %d", decisionCalls)
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) == 0 || inbox[0].ChannelID != "general" || inbox[0].Source != "event_batch" {
		t.Fatalf("expected event_batch inbox item in #general, got %+v", inbox)
	}
	queuedAfterFirst := len(inbox)

	// Without hourly budget cap, another CI failure in the same hour also escalates cleanly.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 12, Type: "github.ci.failed", Severity: "error", Source: "github",
		Subject: "github:org/repo#99", Title: "CI failed #99",
	}, t0.Add(60*time.Second))
	st2 := eng.RunTriageSweep(t.Context(), t0.Add(5*time.Minute), TriageSweepOptions{})
	if st2.InvestigatedCount == 0 {
		t.Fatalf("expected #99 to escalate without hourly budget block, got %+v", st2)
	}
	inboxAfter, _ := eng.store.ListInbox("queued", 10)
	if len(inboxAfter) <= queuedAfterFirst {
		t.Fatalf("expected #99 to enqueue extra inbox wake without hourly cap, got %d vs %d", len(inboxAfter), queuedAfterFirst)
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

	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 50, Type: "github.push", Severity: "info", Subject: "github:org/repo@main",
	})
	if pendingLen := eng.store.CountOpenDigestItems(); pendingLen != 0 {
		t.Fatalf("expected snoozed github.push excluded from open digest, got len=%d", pendingLen)
	}

	unmuteRes, err := eng.execEventsMuteTool(map[string]any{"action": "unmute", "pattern": "github.push"})
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := unmuteRes.(map[string]any); m["removed"] != 1 {
		t.Fatalf("expected 1 unmuted rule, got %+v", unmuteRes)
	}
}

func TestEventAwareDigestAndActionPrompt(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	// 0 unread events -> skips digest (0 tokens).
	if _, _, ok := eng.buildBriefingDigestPrompt(eng.Config(), time.Now()); ok {
		t.Fatal("expected digest skipped when 0 unread events exist")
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
	nextAction := "hold"
	nextChannel := "general"
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			if maybeHandleMockDigestSynthesis(w, r) {
				return
			}
			decisionCalls++
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":      strVal(c["id"]),
					"action":  nextAction,
					"channel": nextChannel,
					"title":   strVal(c["title"]),
					"summary": strVal(c["summary"]),
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. agent.watch note, waiting_process & default closed go to #events only (no LLM wake);
	// explicit agent.watch closed (non-stale_timeout) wakes ops; agent.transition closed never wakes chat by default.
	// 1. agent.watch non-idle & default closed go to noise;
	// agent.watch idle wakes general/channel; agent.transition closed never wakes chat by default.
	now := time.Now().UTC()
	for _, tc := range []map[string]any{
		{"session_id": "s1", "new_state": "note", "summary": "Working"},
		{"session_id": "s1b", "new_state": "waiting_process", "summary": "Waiting on background task"},
		{"session_id": "s2", "new_state": "closed", "close_reason": "stale_timeout"},
		{"session_id": "s2a", "new_state": "closed", "close_reason": "session_end_hook"},
		{"session_id": "s2s", "new_state": "closed", "close_reason": "stale_timeout", "explicit_watch": true},
	} {
		sink, _, _, _, _, _ := eng.decideIngressOutcome(cfg.Events, events.Event{Type: "agent.watch", Payload: tc}, now)
		if sink != IngressSinkNoise {
			t.Fatalf("expected agent.watch %+v -> noise, got %s", tc, sink)
		}
	}
	sinkWatchClose, _, _, _, _, _ := eng.decideIngressOutcome(cfg.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s2b", "new_state": "closed", "close_reason": "session_end_hook", "explicit_watch": true}}, now)
	if sinkWatchClose != IngressSinkEscalate {
		t.Fatalf("expected explicit agent.watch closed -> escalate, got %s", sinkWatchClose)
	}
	sinkDone, _, _, _, _, _ := eng.decideIngressOutcome(cfg.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s3", "new_state": "idle"}}, now)
	if sinkDone != IngressSinkEscalate {
		t.Fatalf("expected agent.watch idle -> escalate, got %s", sinkDone)
	}
	for idx, tc := range []map[string]any{
		{"session_id": "s-tr-close", "old_state": "idle", "new_state": "closed", "close_reason": "session_end_hook", "last_assistant": "Done"},
		{"session_id": "s-tr-close2", "old_state": "working", "new_state": "closed", "close_reason": "closed_by_fleet", "summary": "Stopped"},
		{"session_id": "s-tr-stale", "old_state": "idle", "new_state": "closed", "close_reason": "stale_timeout", "last_assistant": "Old output"},
	} {
		ev := events.Event{ID: int64(100 + idx), Type: "agent.transition", Severity: "info", Source: "agents", Subject: strVal(tc["session_id"]), Title: "Agent closed", Payload: tc}
		if sink, _, _, _, _, _ := eng.decideIngressOutcome(cfg.Events, ev, now); sink != IngressSinkNoise {
			t.Fatalf("expected closed agent.transition -> noise, got %s for %+v", sink, tc)
		}
		eng.HandleBusEvent(t.Context(), ev)
	}
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected closed agent.transition events excluded from open digest, got %d", openCnt)
	}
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
		if sink, _, _, _, _, _ := eng.decideIngressOutcome(cfg.Events, evIdle, now); sink != IngressSinkDigest {
			t.Fatalf("expected %s -> idle agent.transition -> digest, got %s", oldSt, sink)
		}
	}
	sinkHandoff, chHandoff, _, _, _, _ := eng.decideIngressOutcome(cfg.Events, events.Event{Type: "agent.handoff", ChannelHint: "general", Payload: map[string]any{"session_id": "s4"}}, now)
	if sinkHandoff != IngressSinkEscalate || chHandoff != "general" {
		t.Fatalf("expected agent.handoff -> escalate/general, got %s/%s", sinkHandoff, chHandoff)
	}
	sinkDeg, chDeg, _, _, _, _ := eng.decideIngressOutcome(cfg.Events, events.Event{Type: "infra.device_degraded", Severity: "warn"}, now)
	if sinkDeg != IngressSinkDigest || chDeg != "general" {
		t.Fatalf("expected infra.device_degraded -> digest/general, got %s/%s", sinkDeg, chDeg)
	}
	sinkRec, _, _, _, _, _ := eng.decideIngressOutcome(cfg.Events, events.Event{Type: "infra.device_recovered", Severity: "info"}, now)
	if sinkRec != IngressSinkNoise {
		t.Fatalf("expected infra.device_recovered -> noise, got %s", sinkRec)
	}
	if !shouldSendDiscordPingForTurnCore(DiscordConfig{}, EventsConfig{}, turnOptions{TriggerSource: "agent_handoff"}, "", nil, false, time.Now(), false) {
		t.Fatal("expected shouldSendDiscordPingForTurnCore true for agent_handoff")
	}

	// 2. slack.self and github.push are static noise -> never enter open digest.
	eng.HandleBusEvent(t.Context(), events.Event{ID: 1, Type: "slack.self", Severity: "info", Subject: "slack:C1"})
	eng.HandleBusEvent(t.Context(), events.Event{ID: 2, Type: "github.push", Severity: "info", Subject: "github:org/repo@main"})
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected noise events skipped from open digest, got %d", openCnt)
	}

	// 3. PR event enters Digest, and handled decision resolves it cleanly without waking chat.
	nextAction = "handled"
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:org/repo#3", "PR opened", "", "digest", []events.Event{
		{ID: 3, Type: "github.pr.opened", Severity: "info", Subject: "github:org/repo#3", Title: "PR opened"},
	}, "info"); err != nil {
		t.Fatal(err)
	}
	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(15*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount > 0; !flushed {
		t.Fatal("expected forced triage sweep to review open digest item")
	}
	if decisionCalls != 1 {
		t.Fatalf("expected 1 Triage call, got %d", decisionCalls)
	}
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected 0 open digest items after handled resolution, got %d", openCnt)
	}
	handledDigest, _ := eng.store.ListDigestItems(DigestStatusHandled, "github", "", 10)
	if len(handledDigest) != 1 || handledDigest[0].Subject != "github:org/repo#3" {
		t.Fatalf("expected 1 handled digest item after triage, got %+v", handledDigest)
	}
	inboxAt3, _ := eng.store.ListInbox("queued", 10)
	if len(inboxAt3) != 0 {
		t.Fatalf("expected 0 chat inbox wakes for handled batch, got %d", len(inboxAt3))
	}

	// 4. investigate decision wakes #work once and does NOT double-escalate to #general.
	nextAction = "investigate"
	nextChannel = "work"
	if _, err := eng.recordOpenDigest(t.Context(), "work", "github:org/repo#4", "CI failed", "", "digest", []events.Event{
		{ID: 4, Type: "github.ci.failed", Severity: "error", Subject: "github:org/repo#4", Title: "CI failed"},
	}, "error"); err != nil {
		t.Fatal(err)
	}
	eng.RunTriageSweep(t.Context(), t0.Add(35*time.Minute), TriageSweepOptions{Force: true})
	genMsgs, _ := eng.store.ListMessages("general", 10)
	if len(genMsgs) != 0 {
		t.Fatalf("expected no duplicate #general message on #work investigate, got %+v", genMsgs)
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

	// 6. NO_REPLY is suppressed for timer, event_batch, and handoff turns.
	for _, src := range []string{"agent_watch", "agent_handoff", "event", "event_batch", "timer"} {
		if !isSilentTurnContent(src, "NO_REPLY") {
			t.Fatalf("expected NO_REPLY recognized for source %q", src)
		}
	}
}

func TestNoisyGitHubEventsAndSoloActionableThresholds(t *testing.T) {
	t.Parallel()
	var decisionCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			if maybeHandleMockDigestSynthesis(w, r) {
				return
			}
			decisionCalls++
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":      strVal(c["id"]),
					"action":  "investigate",
					"channel": "general",
					"title":   strVal(c["title"]),
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	cfg.Events.Triage.FastDebounceSeconds = 30
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Non-terminal GitHub CI events and repo-less advisories are noisy -> 0 open digest items.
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
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected noisy GitHub events skipped from open digest, got %d", openCnt)
	}

	// Repo-bearing security advisory IS staged in open digest.
	advStored, _, _ := deps.PublishEvent(events.Event{
		Type: "github.security_advisory", Severity: "warn", Source: "github:webhook",
		Subject: "github:org/repo", Title: "Advisory for org/repo", Payload: map[string]any{"repo": "org/repo"},
	})
	eng.HandleBusEvent(t.Context(), advStored)
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 1 {
		t.Fatalf("expected repo-bearing advisory staged in open digest, got %d", openCnt)
	}

	// Solo slack.dm settles after FastDebounceSeconds and triggers triage sweep.
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 91, Type: "slack.dm", Severity: "warn", Subject: "slack:D1:1", Title: "Slack DM from teammate",
		Payload: makeConvPayload("slack", "work", "D1", "im", "", "1", "1", "dm", map[string]any{"is_dm": true}),
	}, t0)
	if eng.RunTriageSweep(t.Context(), t0.Add(45*time.Second), TriageSweepOptions{Mode: "sweep", Force: false}).ReviewedCount == 0 {
		t.Fatal("expected settled solo slack.dm to trigger triage sweep")
	}
	if decisionCalls != 1 {
		t.Fatalf("expected 1 Triage call for solo slack.dm, got %d", decisionCalls)
	}

	// Solo github.ci.failed settles and triggers triage sweep as well.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 92, Type: "github.ci.failed", Severity: "error", Subject: "github:org/repo@main", Title: "CI failed on main",
	}, t0.Add(60*time.Second))
	if eng.RunTriageSweep(t.Context(), t0.Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: false}).ReviewedCount == 0 {
		t.Fatal("expected settled solo github.ci.failed to trigger triage sweep")
	}
	if decisionCalls != 2 {
		t.Fatalf("expected 2nd Triage call for solo github.ci.failed, got %d", decisionCalls)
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

	// 2. Wildcard subject and actor mute rules.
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

func TestUnifiedAgentTransitionTopicMatchingAndTriage(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var decCalls int
	var lastPayload map[string]any
	nextAction := "direct_notify"
	nextTopicID := ""

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if maybeHandleMockDigestSynthesis(w, r) {
				return
			}
			cards, payload := extractTriageMockPayload(r)
			mu.Lock()
			decCalls++
			lastPayload = payload
			act := nextAction
			tid := nextTopicID
			mu.Unlock()
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":               strVal(c["id"]),
					"action":           act,
					"channel":          "general",
					"matched_topic_id": tid,
					"title":            strVal(c["title"]),
					"summary":          strVal(c["summary"]),
					"triage_note":      "Agent completion update",
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Triage.FastDebounceSeconds = 30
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

	// 1. Completed agent.transition stages directly into open Digest and Triage direct_notify posts to matched open topic authTop.
	mu.Lock()
	nextAction = "direct_notify"
	nextTopicID = authTop.ID
	mu.Unlock()

	t0 := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 701, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:codex:auth-1",
		Title: "Agent auth-fix: idle", Summary: "auth-fix (codex on laptop) -> idle",
		Payload: map[string]any{
			"origin_trusted": true, "session_id": "laptop:codex:auth-1", "repo": "auth-api",
			"old_state": "working", "new_state": "idle", "last_assistant": "Implemented refresh token rotation and unit tests pass.",
		},
	}, t0)
	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(70*time.Second), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount > 0; !flushed {
		t.Fatal("expected agent completion digest to flush on triage sweep")
	}
	mu.Lock()
	calls1 := decCalls
	payload1 := lastPayload
	mu.Unlock()
	if calls1 != 1 {
		t.Fatalf("expected 1 Triage sweep call, got %d", calls1)
	}
	if payload1["triage_notes"] != "Treat auth-api PR updates as urgent." {
		t.Fatalf("expected triage_notes passed to Triage payload, got %+v", payload1["triage_notes"])
	}

	// 2. investigate decision escalates to matched open topic authTop.
	mu.Lock()
	nextAction = "investigate"
	nextTopicID = authTop.ID
	mu.Unlock()
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 702, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:codex:auth-1",
		Payload: map[string]any{
			"origin_trusted": true, "session_id": "laptop:codex:auth-1",
			"old_state": "working", "new_state": "idle", "last_assistant": "CI failed on lint check.",
		},
	}, t0.Add(80*time.Second))
	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(150*time.Second), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount > 0; !flushed {
		t.Fatal("expected second completion to flush on triage sweep")
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].ChannelID != "general" || inbox[0].TopicID != authTop.ID || inbox[0].Source != "event_batch" {
		t.Fatalf("expected investigate decision to wake #general authTop, got %+v", inbox)
	}

	// 3. handled decision closes digest card silently without waking System-2.
	mu.Lock()
	nextAction = "handled"
	nextTopicID = opsTop.ID
	mu.Unlock()
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 703, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:billing-1",
		Title: "Agent billing: idle",
		Payload: map[string]any{
			"origin_trusted": true, "session_id": "laptop:claude:billing-1",
			"old_state": "working", "new_state": "idle", "summary": "Migration finished cleanly.",
		},
	}, t0.Add(160*time.Second))
	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(220*time.Second), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount > 0; !flushed {
		t.Fatal("expected handled batch to flush")
	}
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected handled decision to leave 0 open digest items, got %d", openCnt)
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

	now := time.Now().UTC()
	closeEv := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:c1",
		Payload: map[string]any{"session_id": "laptop:claude:c1", "old_state": "idle", "new_state": "closed", "close_reason": "session_end_hook", "last_assistant": "Wrapped up."},
	}
	if sink, _, _, _, _, _ := eng.decideIngressOutcome(live.Events, closeEv, now); sink != IngressSinkDigest {
		t.Fatalf("expected closed transition -> digest when enabled, got %s", sink)
	}
	staleEv := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:c2",
		Payload: map[string]any{"session_id": "laptop:claude:c2", "old_state": "idle", "new_state": "closed", "close_reason": "stale_timeout", "last_assistant": "Old."},
	}
	if sink, _, _, _, _, _ := eng.decideIngressOutcome(live.Events, staleEv, now); sink != IngressSinkNoise {
		t.Fatalf("expected stale_timeout transition -> noise, got %s", sink)
	}
	for _, st := range []string{"working", "waiting_process"} {
		ev := events.Event{
			Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:" + st,
			Payload: map[string]any{"session_id": "laptop:claude:" + st, "old_state": "idle", "new_state": st, "title": "State " + st},
		}
		if sink, _, _, _, _, _ := eng.decideIngressOutcome(live.Events, ev, now); sink != IngressSinkDigest {
			t.Fatalf("expected %s transition -> digest when enabled, got %s", st, sink)
		}
		if wSink, _, _, _, _, _ := eng.decideIngressOutcome(live.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s", "new_state": st}}, now); wSink != IngressSinkEscalate {
			t.Fatalf("expected default agent.watch %s -> escalate when enabled, got %s", st, wSink)
		}
	}
	// waiting_permission was dropped -> dwell error and default watch go to noise; explicit watch still escalates.
	if sink, _, _, _, _, _ := eng.decideIngressOutcome(live.Events, events.Event{
		Type: "agent.transition", Severity: "error", Source: "assistant_sweep",
		Payload: map[string]any{"session_id": "s", "new_state": "waiting_permission"},
	}, now); sink != IngressSinkNoise {
		t.Fatalf("expected disabled waiting_permission dwell -> noise, got %s", sink)
	}
	if wSink, _, _, _, _, _ := eng.decideIngressOutcome(live.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s", "new_state": "waiting_permission"}}, now); wSink != IngressSinkNoise {
		t.Fatalf("expected disabled default agent.watch waiting_permission -> noise, got %s", wSink)
	}
	if wExp, _, _, _, _, _ := eng.decideIngressOutcome(live.Events, events.Event{Type: "agent.watch", Payload: map[string]any{"session_id": "s", "new_state": "waiting_permission", "explicit_watch": true}}, now); wExp != IngressSinkEscalate {
		t.Fatalf("expected explicit agent.watch waiting_permission -> escalate even when disabled globally, got %s", wExp)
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
	if sink, _, _, _, _, _ := eng2.decideIngressOutcome(eng2.Config().Events, events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents",
		Payload: map[string]any{"session_id": "s", "old_state": "working", "new_state": "idle", "last_assistant": "Done"},
	}, now); sink != IngressSinkNoise {
		t.Fatalf("expected idle transition -> noise when agent_notify_states=[], got %s", sink)
	}
}

func TestChannelRoutesValidationAndIngressTarget(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := DefaultEventsConfig()
	cfg.ChannelRoutes = []EventChannelRoute{
		{EventPrefix: "slack.", ChannelID: "work"},
		{Repo: "iron-fillet", ChannelID: "work"},
		{Repo: "bdatdo0601/fleet", ChannelID: "fleet-ops"},
	}
	if err := ValidateEventsConfig(cfg); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
	norm := normalizeEventsConfig(cfg)
	now := time.Now().UTC()

	slackEv := events.Event{Type: "slack.mention", Severity: "warn", Source: "slack:socket:purplefish", Subject: "slack:purplefish:C123:1700.1"}
	if sink, ch, _, _, _, _ := eng.decideIngressOutcome(norm, slackEv, now); sink != IngressSinkDigest || ch != "work" {
		t.Fatalf("expected slack.mention -> digest/work, got %s/%s", sink, ch)
	}

	workPR := events.Event{Type: "github.ci.failed", Severity: "error", Source: "github", Subject: "github:purplefish-ai/iron-fillet#15801"}
	if sink, ch, _, _, _, _ := eng.decideIngressOutcome(norm, workPR, now); sink != IngressSinkDigest || ch != "work" {
		t.Fatalf("expected iron-fillet PR -> digest/work, got %s/%s", sink, ch)
	}

	workAgent := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "mbpppf2:codex:1",
		Payload: map[string]any{"session_id": "mbpppf2:codex:1", "old_state": "working", "new_state": "idle", "repo": "iron-fillet", "last_assistant": "Done"},
	}
	if sink, ch, _, _, _, _ := eng.decideIngressOutcome(norm, workAgent, now); sink != IngressSinkDigest || ch != "work" {
		t.Fatalf("expected iron-fillet agent -> digest/work, got %s/%s", sink, ch)
	}

	fleetAgent := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:agy:2",
		Payload: map[string]any{"session_id": "laptop:agy:2", "old_state": "working", "new_state": "idle", "repo": "fleet", "last_assistant": "Done"},
	}
	if sink, ch, _, _, _, _ := eng.decideIngressOutcome(norm, fleetAgent, now); sink != IngressSinkDigest || ch != "fleet-ops" {
		t.Fatalf("expected fleet agent -> digest/fleet-ops, got %s/%s", sink, ch)
	}

	hinted := events.Event{Type: "slack.mention", Severity: "warn", ChannelHint: "general", Subject: "slack:purplefish:C123:1700.2"}
	if _, ch, _, _, _, _ := eng.decideIngressOutcome(norm, hinted, now); ch != "general" {
		t.Fatalf("expected ChannelHint to override ChannelRoutes, got %q", ch)
	}

	// Validation errors for ChannelRoutes.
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
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"idle_status": map[string]any{"choice": "terminal_complete", "probabilities": map[string]float64{"terminal_complete": 0.95}},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if maybeHandleMockDigestSynthesis(w, r) {
				return
			}
			cards, _ := extractTriageMockPayload(r)
			var subjs []string
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				subj := strVal(c["subject"])
				subjs = append(subjs, subj)
				act := "investigate"
				ch := strVal(c["suggested_channel"])
				if strings.Contains(strings.ToLower(subj), "c07tcn6eb6e") {
					act = "handled"
				}
				decs = append(decs, map[string]any{
					"id":        strVal(c["id"]),
					"action":    act,
					"channel":   ch,
					"group_key": subj,
					"title":     strVal(c["title"]),
					"summary":   strVal(c["summary"]),
				})
			}
			mu.Lock()
			triages = append(triages, subjs)
			mu.Unlock()
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
		default:
			http.NotFound(w, r)
		}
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
	cfg.Events.ChannelRoutes = []EventChannelRoute{
		{EventPrefix: "slack.", ChannelID: "work"},
		{Repo: "iron-fillet", ChannelID: "work"},
		{Repo: "bdatdo0601/fleet", ChannelID: "fleet-ops"},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "work", "slack:purplefish:C0AMXGAV47L:179675.100", "Mention in #fillet-packet-review", "", "slack", []events.Event{{
		ID: 201, Type: "slack.mention", Severity: "warn", Source: "slack:socket:purplefish",
		Subject: "slack:purplefish:C0AMXGAV47L:179675.100", Title: "Mention in #fillet-packet-review",
		Payload: makeConvPayload("slack", "purplefish", "C0AMXGAV47L", "channel", "179675.100", "179675.100", "179675.100", "mention", map[string]any{"is_mention": true}),
	}}, "warn"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#88", "CI failed on PR #88", "", "github", []events.Event{{
		ID: 202, Type: "github.ci.failed", Severity: "error", Source: "github",
		Subject: "github:bdatdo0601/fleet#88", Title: "CI failed on PR #88",
	}}, "error"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.recordOpenDigest(t.Context(), "work", "slack:purplefish:C07TCN6EB6E:179676.200", "Minor note", "", "slack", []events.Event{{
		ID: 203, Type: "slack.message", Severity: "info", Source: "slack:socket:purplefish",
		Subject: "slack:purplefish:C07TCN6EB6E:179676.200", Title: "Minor note",
		Payload: makeConvPayload("slack", "purplefish", "C07TCN6EB6E", "channel", "179676.200", "179676.200", "179676.200", "message", nil),
	}}, "info"); err != nil {
		t.Fatal(err)
	}

	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(45*time.Second), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount > 0; !flushed {
		t.Fatal("expected forced triage sweep to review all 3 cards")
	}

	mu.Lock()
	gotTriages := slices.Clone(triages)
	mu.Unlock()
	if len(gotTriages) != 1 || len(gotTriages[0]) != 3 {
		t.Fatalf("expected 1 batched triage sweep reviewing 3 cards, got %+v", gotTriages)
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

	if pendingLen := eng.store.CountOpenDigestItems(); pendingLen != 0 {
		t.Fatalf("expected 0 open digest items after handled minor note, got %d", pendingLen)
	}
	if handledNotes, _ := eng.store.ListDigestItems(DigestStatusHandled, "", "", 10); len(handledNotes) != 1 {
		t.Fatalf("expected 1 handled minor note resolved cleanly, got %+v", handledNotes)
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
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":          strVal(c["id"]),
					"action":      "investigate",
					"channel":     "general",
					"title":       strVal(c["title"]),
					"summary":     strVal(c["summary"]),
					"triage_note": "Critical error escalated",
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	respectQuiet := false
	cfg.Events.Triage.RespectQuietHours = &respectQuiet
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 9, 0, 15, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#99", "CI failed on PR #99", "", "github", []events.Event{{
		ID:       901,
		Type:     "github.ci.failed",
		Severity: "error",
		Source:   "github:webhook",
		Subject:  "github:bdatdo0601/fleet#99",
		Title:    "CI failed on PR #99",
		Summary:  "test job failed",
		Payload:  map[string]any{"repo": "bdatdo0601/fleet"},
	}}, "error"); err != nil {
		t.Fatal(err)
	}

	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(3*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount > 0; !flushed {
		t.Fatal("expected quiet-hours triage sweep to escalate high-priority item")
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 {
		t.Fatalf("expected 1 queued inbox turn preserving priority during quiet hours, got %d (%+v)", len(inbox), inbox)
	}
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected 0 open digest items when escalated to inbox, got %d", openCnt)
	}
	items, _ := eng.store.ListDigestItems(DigestStatusInvestigating, "github", "", 10)
	if len(items) != 1 || items[0].Subject != "github:bdatdo0601/fleet#99" || items[0].EscalatedInboxID <= 0 {
		t.Fatalf("expected investigating Digest ledger card with inbox ID, got %+v", items)
	}
}

func TestFlushProactiveBatchWakeCapDefersToDigest(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":      strVal(c["id"]),
					"action":  "investigate",
					"channel": "general",
					"title":   strVal(c["title"]),
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#101", "CI failed #101", "", "github", []events.Event{{
		ID: 911, Type: "github.ci.failed", Severity: "error", Subject: "github:bdatdo0601/fleet#101", Title: "CI failed #101",
	}}, "error"); err != nil {
		t.Fatal(err)
	}
	if eng.RunTriageSweep(t.Context(), t0.Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected first sweep to escalate #101")
	}

	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#102", "CI failed #102", "", "github", []events.Event{{
		ID: 912, Type: "github.ci.failed", Severity: "error", Subject: "github:bdatdo0601/fleet#102", Title: "CI failed #102",
	}}, "error"); err != nil {
		t.Fatal(err)
	}
	if eng.RunTriageSweep(t.Context(), t0.Add(5*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected wake-cap deferral sweep to review #102")
	}

	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 2 {
		t.Fatalf("expected both #101 and #102 queued without hourly cap, got %d", len(inbox))
	}
	escalatedItems, _ := eng.store.ListDigestItems(DigestStatusInvestigating, "github", "", 10)
	has101 := slices.ContainsFunc(escalatedItems, func(d DigestItem) bool {
		return d.Subject == "github:bdatdo0601/fleet#101" && d.EscalatedInboxID > 0
	})
	has102 := slices.ContainsFunc(escalatedItems, func(d DigestItem) bool {
		return d.Subject == "github:bdatdo0601/fleet#102" && d.EscalatedInboxID > 0
	})
	openItems, _ := eng.store.ListDigestItems(DigestStatusOpen, "github", "", 10)
	if !has101 || !has102 || len(openItems) != 0 {
		t.Fatalf("expected both #101 and #102 investigating in ledger with 0 open, investigating=%+v open=%+v", escalatedItems, openItems)
	}
}

func TestSubThresholdBatchJevCatchesActionableMergedPRAndHaikuSummary(t *testing.T) {
	t.Parallel()
	nextAction := "investigate"
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				title := "Triage PR Summary"
				if nextAction == "investigate" {
					title = strVal(c["title"])
				}
				decs = append(decs, map[string]any{
					"id":      strVal(c["id"]),
					"action":  nextAction,
					"channel": "general",
					"title":   title,
					"summary": "Compact triage summary.",
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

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
	if eng.RunTriageSweep(t.Context(), t0.Add(20*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected triage sweep to process sub-threshold github.pr.comment")
	}
	inbox1, _ := eng.store.ListInbox("queued", 10)
	if len(inbox1) != 1 {
		t.Fatalf("expected 1 queued inbox turn when Triage flagged investigate, got %d", len(inbox1))
	}
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected 0 open digest items when #104 escalated to inbox, got %d", openCnt)
	}
	items1, _ := eng.store.ListDigestItems(DigestStatusInvestigating, "github", "", 10)
	if len(items1) != 1 || items1[0].Subject != "github:bdatdo0601/fleet#104" || items1[0].EscalatedInboxID <= 0 {
		t.Fatalf("expected 1 investigating ledger item for #104, got %+v", items1)
	}

	nextAction = "handled"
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
	if eng.RunTriageSweep(t.Context(), t0.Add(40*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected github.pr.merged sweep to run")
	}
	inbox2, _ := eng.store.ListInbox("queued", 10)
	if len(inbox2) != 1 {
		t.Fatalf("expected no new inbox turn for github.pr.merged with handled, got %d", len(inbox2))
	}
	items2, _ := eng.store.ListDigestItems(DigestStatusHandled, "github", "", 10)
	has105 := slices.ContainsFunc(items2, func(d DigestItem) bool {
		return d.Subject == "github:bdatdo0601/fleet#105" && d.Title == "Triage PR Summary"
	})
	if !has105 {
		t.Fatalf("expected Triage-summarized Digest item for #105 merged PR, got %+v", items2)
	}
}

func TestBatchReopensRecentDoneTopicAndSkipsStaleDone(t *testing.T) {
	t.Parallel()
	nextAction := "direct_notify"
	var doneID string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":               strVal(c["id"]),
					"action":           nextAction,
					"channel":          "general",
					"matched_topic_id": doneID,
					"title":            strVal(c["title"]),
					"summary":          strVal(c["summary"]),
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	doneTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "PR 109 Topic",
		Status:       TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	doneID = doneTop.ID
	if _, err := eng.store.AppendMessage(Message{
		ChannelID:    "general",
		ContextEpoch: 1,
		TopicID:      doneTop.ID,
		Role:         "assistant",
		Content:      "Merged PR #109 into main.",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#109", "PR #109 merged", "", "github", []events.Event{{
		ID: 1201, Type: "github.pr.merged", Subject: "github:bdatdo0601/fleet#109", Title: "PR #109 merged", Summary: "PR #109 closed",
	}}, "info"); err != nil {
		t.Fatal(err)
	}
	eng.RunTriageSweep(t.Context(), time.Now(), TriageSweepOptions{Force: true})

	reloaded, err := eng.store.GetTopic(doneTop.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Status != TopicStatusOngoing {
		t.Fatalf("expected direct_notify to reopen recent (<24h) done topic, got status=%q", reloaded.Status)
	}
	msgs, _ := eng.store.ListMessagesByTopic("general", doneTop.ID, 10)
	if len(msgs) != 2 {
		t.Fatalf("expected direct_notify to append message to reopened recent done topic, got %d", len(msgs))
	}

	// Stale done topic (>24h old) must NOT be reopened or appended to.
	staleDone, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Stale Done Topic",
		Status:       TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	oldISO := formatTimerUTC(time.Now().UTC().Add(-36 * time.Hour))
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET status = 'done', updated_at = ? WHERE id = ?`, oldISO, staleDone.ID)
	doneID = staleDone.ID
	if _, err := eng.store.AppendMessage(Message{
		ChannelID:    "general",
		ContextEpoch: 1,
		TopicID:      staleDone.ID,
		Role:         "assistant",
		Content:      "Old completed work.",
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET status = 'done', updated_at = ? WHERE id = ?`, oldISO, staleDone.ID)

	nextAction = "investigate"
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#110", "PR #110 followup", "", "github", []events.Event{{
		ID: 1202, Type: "github.pr.comment", Subject: "github:bdatdo0601/fleet#110", Title: "PR #110 comment",
	}}, "warn"); err != nil {
		t.Fatal(err)
	}
	eng.RunTriageSweep(t.Context(), time.Now().Add(time.Minute), TriageSweepOptions{Force: true})

	reloadedStale, _ := eng.store.GetTopic(staleDone.ID)
	if reloadedStale.Status != TopicStatusDone {
		t.Fatalf("expected investigate not to reopen stale (>24h) done topic, got status=%q", reloadedStale.Status)
	}
	msgs, _ = eng.store.ListMessagesByTopic("general", staleDone.ID, 10)
	if len(msgs) != 1 {
		t.Fatalf("expected investigate not to append messages to stale done topic, got %d", len(msgs))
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
	candMap, _ := eng.loadCandidateOpenTopics(10, explicitEventTargetChannel(eng.Config().Events, slackBatch[0]))
	if len(candMap) != 0 {
		t.Fatalf("expected slack.* routed to #work not to see #general fuzzy candidates, got candMap=%+v", candMap)
	}

	// Unrouted event still sees cross-channel fuzzy candidates.
	unrouted := []events.Event{{
		ID:      1302,
		Type:    "agent.transition",
		Subject: "laptop:antigravity:abc",
		Title:   "Agent abc idle",
	}}
	candUnrouted, _ := eng.loadCandidateOpenTopics(10, explicitEventTargetChannel(eng.Config().Events, unrouted[0]))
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
	matches, err := eng.store.FindOngoingTopicsByConversation("slack", "purplefish", "C0AMXGAV47L", "1796825614.346509", "1796825614.346509")
	if err != nil || len(matches) == 0 || matches[0].TopicID != genTop.ID {
		t.Fatalf("expected explicit Slack binding to resolve cross-channel topic %s, got %+v (err=%v)", genTop.ID, matches, err)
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
	tid, title, _ := eng.resolveChatOrNonChatTopic(t.Context(), eng.Config(), *ch, InboxEvent{Source: "event_batch"}, payload, "Proactive Event Batch (1 events)", 0)
	if tid == "" || strings.Contains(title, "[event_batch]") || strings.Contains(title, "Proactive Event Batch") {
		t.Fatalf("expected clean initial topic title for event_batch, got id=%q title=%q", tid, title)
	}
}

func TestWaitingWatchSuppressesDwellSweepAndTriageWakeCap(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var jevCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			mu.Lock()
			jevCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "ops_turn", "prob": 0.92},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if maybeHandleMockDigestSynthesis(w, r) {
				return
			}
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":      strVal(c["id"]),
					"action":  "investigate",
					"channel": "general",
					"title":   strVal(c["title"]),
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	cfg.Events.WaitingDwellMinutes = 2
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

	// 2. Triage escalates both jobs cleanly without hourly deferral.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1503, Type: "agent.job", Severity: "error", Source: "agents", Subject: "job-1", Title: "Job 1 failed",
		Payload: map[string]any{"status": "failed"},
	})
	eng.RunTriageSweep(t.Context(), t0.Add(time.Minute), TriageSweepOptions{Force: true})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1504, Type: "agent.job", Severity: "error", Source: "agents", Subject: "job-2", Title: "Job 2 failed",
		Payload: map[string]any{"status": "failed"},
	})
	eng.RunTriageSweep(t.Context(), t0.Add(2*time.Minute), TriageSweepOptions{Force: true})
	inboxAfter, _ := eng.store.ListInbox("queued", 10)
	if len(inboxAfter) != 3 { // 1 watch + 2 job triages
		t.Fatalf("expected both routeTriage jobs queued without hourly cap, got %d (%+v)", len(inboxAfter), inboxAfter)
	}
}

func TestPerPartitionTimersTrustIsolationAndBiasPreservation(t *testing.T) {
	t.Parallel()
	var topID string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":               strVal(c["id"]),
					"action":           "investigate",
					"channel":          "work",
					"matched_topic_id": topID,
					"title":            strVal(c["title"]),
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.TrustRules = []EventTrustRule{{Source: "trusted-ci", Type: "*", Trust: "trusted"}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ch, _ := eng.store.GetChannel("work")
	top, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "PR #55", Status: TopicStatusOngoing})
	topID = top.ID
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: top.ID, Provider: "github", Account: "org/repo", ChannelID: "github:org/repo#55", ChannelType: "pr", Subject: "github:org/repo#55",
	})
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: top.ID, Provider: "slack", Account: "work", ChannelID: "C55", ChannelType: "channel", ThreadTS: "55.1", RootTS: "55.1", Subject: "slack:work:C55:55.1",
	})

	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "work", "github:org/repo#55", "Trusted CI failed", "", "github", []events.Event{{
		ID: 1601, Type: "github.ci.failed", Severity: "error", Source: "trusted-ci", Subject: "github:org/repo#55", Title: "Trusted CI failed",
	}}, "error"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.recordOpenDigest(t.Context(), "work", "slack:work:C55:55.1", "Trusted Slack mention", "", "slack", []events.Event{{
		ID: 1602, Type: "slack.mention", Severity: "warn", Source: "trusted-ci", Subject: "slack:work:C55:55.1", Title: "Trusted Slack mention",
		Payload: makeConvPayload("slack", "work", "C55", "channel", "55.1", "55.1", "55.1", "mention", map[string]any{"is_mention": true}),
	}}, "warn"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.recordOpenDigest(t.Context(), "work", "github:org/repo#55-untrusted", "Untrusted comment", "", "github", []events.Event{{
		ID: 1603, Type: "github.pr.comment", Severity: "info", Source: "github:webhook", Subject: "github:org/repo#55", Title: "Untrusted comment",
	}}, "info"); err != nil {
		t.Fatal(err)
	}

	if eng.RunTriageSweep(t.Context(), t0.Add(20*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected triage sweep to flush trusted and untrusted cards")
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 2 {
		t.Fatalf("expected 2 separate inbox turns (trusted + untrusted isolated), got %+v", inbox)
	}
	var hasTrusted, hasUntrusted bool
	for _, it := range inbox {
		if it.TopicID != top.ID {
			t.Fatalf("expected topic %s, got %+v", top.ID, it)
		}
		if strings.Contains(it.PayloadJSON, `"untrusted_event":false`) {
			hasTrusted = true
		}
		if strings.Contains(it.PayloadJSON, `"untrusted_event":true`) {
			hasUntrusted = true
		}
	}
	if !hasTrusted || !hasUntrusted {
		t.Fatalf("expected separate trusted and untrusted turns, got %+v", inbox)
	}
}

func TestNoisyGitHubReleasesAndFallbackDecisionDefaults(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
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
		if action != "published" && !isNoisyGitHubEvent(ev) {
			t.Fatalf("expected github.release (%s) flagged as noisy", action)
		}
		if action == "published" && isNoisyGitHubEvent(ev) {
			t.Fatalf("expected github.release (published) not flagged as noisy")
		}
		if action != "published" {
			eng.HandleBusEvent(t.Context(), ev)
		}
	}
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected github.release burst not to enter open digest, got %d", openCnt)
	}

	decs := fallbackTriageDecisions([]DigestItem{
		{ID: "info-1", Severity: "info"},
		{ID: "warn-1", Severity: "warn"},
		{ID: "err-1", Severity: "error"},
	})
	if decs["info-1"].Action != "review" {
		t.Fatalf("expected offline fallback for info to request review, got %q", decs["info-1"].Action)
	}
	if decs["warn-1"].Action != "direct_notify" {
		t.Fatalf("expected offline fallback for warn to be direct_notify, got %q", decs["warn-1"].Action)
	}
	if decs["err-1"].Action != "investigate" {
		t.Fatalf("expected offline fallback for error to be investigate, got %q", decs["err-1"].Action)
	}
}

func TestWakeBudgetEnforcedForTriagedIdleAndSlackAmbiguity(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "ops_turn", "prob": 0.9},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if maybeHandleMockDigestSynthesis(w, r) {
				return
			}
			cards, _ := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"id":      strVal(c["id"]),
					"action":  "investigate",
					"channel": "general",
					"title":   strVal(c["title"]),
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	// First triaged idle event wakes inbox.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID:       2201,
		Type:     "agent.transition",
		Severity: "error",
		Source:   "agents",
		Subject:  "mac:claude:s1",
		Title:    "Agent s1 failed",
		Payload:  map[string]any{"session_id": "mac:claude:s1", "old_state": "working", "new_state": "idle"},
	}, now)
	eng.RunTriageSweep(t.Context(), now.Add(time.Minute), TriageSweepOptions{Force: true})
	inbox1, _ := eng.store.ListInbox("queued", 10)
	if len(inbox1) != 1 {
		t.Fatalf("expected first triaged idle event to wake inbox, got %+v", inbox1)
	}

	// Conversation reconcile_ambiguous escalates deterministically at ingress; second triaged idle event also escalates without hourly cap.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID:          2202,
		Type:        "slack.mention",
		Severity:    "warn",
		Source:      "slack:socket:work",
		Subject:     "slack:work:C10:100.1",
		ChannelHint: "general",
		Title:       "Ambiguous Slack update",
		Payload:     makeConvPayload("slack", "work", "C10", "channel", "100.1", "100.1", "100.1", "reconcile_ambiguous", nil),
	}, now.Add(2*time.Minute))
	eng.handleBusEventAt(t.Context(), events.Event{
		ID:       2203,
		Type:     "agent.transition",
		Severity: "error",
		Source:   "agents",
		Subject:  "mac:claude:s2",
		Title:    "Agent s2 failed",
		Payload:  map[string]any{"session_id": "mac:claude:s2", "old_state": "working", "new_state": "idle"},
	}, now.Add(3*time.Minute))
	eng.RunTriageSweep(t.Context(), now.Add(5*time.Minute), TriageSweepOptions{Force: true})
	inbox3, _ := eng.store.ListInbox("queued", 10)
	if len(inbox3) != 3 {
		t.Fatalf("expected all 3 escalated events queued without hourly cap, got %d (%+v)", len(inbox3), inbox3)
	}
}

func TestBigBoiGitHubEventsTriageAndNotifyMatching(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	wfEv := events.Event{Type: "bigboi.github.workflow_job", Severity: "info", Source: "github"}
	if !isNoisyGitHubEvent(wfEv) {
		t.Fatal("expected bigboi.github.workflow_job to be treated as noisy GitHub event")
	}

	prEv := events.Event{Type: "bigboi.github.pr.merged", Severity: "info", Source: "plugin:big-boi"}
	sink, _, _, _, _, _ := eng.decideIngressOutcome(eng.Config().Events, prEv, time.Now().UTC())
	if sink != IngressSinkDigest {
		t.Fatalf("expected bigboi.github.pr.merged -> digest, got %s", sink)
	}
	cat, _, _, _ := inferDigestCategoryAndMeta([]events.Event{prEv})
	if cat != "github" {
		t.Fatalf("expected bigboi.github.pr.merged digest category \"github\", got %q", cat)
	}
	if !isFastTriageCategoryOrType([]events.Event{{Type: "bigboi.github.pr.opened"}}, "other", "info") {
		t.Fatal("expected isFastTriageCategoryOrType to match bigboi.github.pr.opened")
	}
}
