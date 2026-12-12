package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestStreamQueryDSL(t *testing.T) {
	t.Parallel()
	ev := events.Event{
		Type:     "github.ci.failed",
		Source:   "github:webhook",
		Severity: "error",
		Subject:  "github:org/repo#42",
		Title:    "CI check failed on main",
		Summary:  "Unit test suite failed on Go 1.27",
		Payload: map[string]any{
			"repo":       "org/repo",
			"state":      "failed",
			"old_state":  "running",
			"session_id": "laptop:codex:s1",
		},
	}

	matchCases := []struct {
		query string
		want  bool
	}{
		{query: `source:github* type:github.ci.* severity>=warn`, want: true},
		{query: `repo:org/repo state:failed`, want: true},
		{query: `text:"Go 1.27" -state:idle`, want: true},
		{query: `severity<warn`, want: false},
		{query: `source:slack`, want: false},
		{query: `old_state!=running`, want: false},
	}
	for _, tc := range matchCases {
		if _, err := parseStreamQuery(tc.query); err != nil {
			t.Fatalf("parseStreamQuery(%q) unexpected error: %v", tc.query, err)
		}
		if got := matchStreamQuery(tc.query, ev); got != tc.want {
			t.Fatalf("matchStreamQuery(%q) = %v, want %v", tc.query, got, tc.want)
		}
	}

	invalidCases := []string{
		`unknown:foo`,
		`bareword`,
		`title>=foo`,
		`text:"unterminated`,
		`type == "broken`,
		`unknown_ident == "x"`,
	}
	for _, q := range invalidCases {
		if _, err := parseStreamQuery(q); err == nil {
			t.Fatalf("expected parseStreamQuery(%q) error", q)
		}
	}

	exprCases := []struct {
		query string
		want  bool
	}{
		{query: `type startsWith "github.ci." && severity == "error" && repo == "org/repo"`, want: true},
		{query: `!repo_private && (title contains "failed" || state == "running")`, want: true},
		{query: `source matches "^slack:"`, want: false},
	}
	for _, tc := range exprCases {
		if _, err := parseStreamQuery(tc.query); err != nil {
			t.Fatalf("parseStreamQuery(%q) unexpected error: %v", tc.query, err)
		}
		if got := matchStreamQuery(tc.query, ev); got != tc.want {
			t.Fatalf("matchStreamQuery(%q) = %v, want %v", tc.query, got, tc.want)
		}
	}
}

func TestDebouncedJevIdleGateCancellationAndTopicReopen(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	verdict := "in_progress_waiting"
	prob := 0.91
	var jevCalls int

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		jevCalls++
		v := verdict
		p := prob
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"idle_status": map[string]any{
					"choice":        v,
					"probabilities": map[string]float64{v: p},
				},
			},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Proactive.AgentDebounceSeconds = 30
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Seed a done topic bound to the watched session (reproduces sibling-close edge case).
	ch, _ := eng.store.GetChannel("general")
	top, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Watch worker task", Status: TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.bindTopicSession(top.ID, "laptop:claude:w1")

	// 1. agent.watch idle is buffered (0 immediate inbox wakes).
	t0 := time.Now()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 101, Type: "agent.watch", Severity: "info", Source: "agents",
		Subject: "laptop:claude:w1", ChannelHint: "general",
		Payload: map[string]any{
			"origin_trusted": true,
			"explicit_watch": true,
			"session_id":     "laptop:claude:w1",
			"new_state":      "idle",
			"last_assistant": "Running final CI checks...",
		},
	})
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected agent.watch idle to be debounced, got immediate inbox=%+v", inbox)
	}

	// 2. Working transition cancels the buffered idle check (0 Jev calls).
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 102, Type: "agent.transition", Severity: "info", Source: "agents",
		Subject: "laptop:claude:w1",
		Payload: map[string]any{"session_id": "laptop:claude:w1", "old_state": "idle", "new_state": "working"},
	})
	if flushed := eng.FlushPendingIdleChecks(t.Context(), t0.Add(45*time.Second)); flushed != 0 {
		t.Fatalf("expected cancelled idle check not to flush, got %d", flushed)
	}
	if jevCalls != 0 {
		t.Fatalf("expected 0 Jev calls after cancellation, got %d", jevCalls)
	}

	// 3. Re-idle with in_progress_waiting suppresses wake and caches digest so repeat skips Jev.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 103, Type: "agent.watch", Severity: "info", Source: "agents",
		Subject: "laptop:claude:w1", ChannelHint: "general",
		Payload: map[string]any{
			"origin_trusted": true,
			"explicit_watch": true,
			"session_id":     "laptop:claude:w1",
			"new_state":      "idle",
			"last_assistant": "Waiting on background build step.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	if jevCalls != 1 {
		t.Fatalf("expected 1 Jev call after settle, got %d", jevCalls)
	}
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected in_progress_waiting to suppress wake, got %+v", inbox)
	}

	// Identical digest re-submitted should be skipped without calling Jev again.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 104, Type: "agent.watch", Severity: "info", Source: "agents",
		Subject: "laptop:claude:w1", ChannelHint: "general",
		Payload: map[string]any{
			"origin_trusted": true,
			"explicit_watch": true,
			"session_id":     "laptop:claude:w1",
			"new_state":      "idle",
			"last_assistant": "Waiting on background build step.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(80*time.Second))
	if jevCalls != 1 {
		t.Fatalf("expected identical idle digest to skip duplicate Jev call, got %d", jevCalls)
	}

	// 4. Updated assistant output with terminal_complete escalates and reopens the done bound topic.
	mu.Lock()
	verdict = "terminal_complete"
	mu.Unlock()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 105, Type: "agent.watch", Severity: "info", Source: "agents",
		Subject: "laptop:claude:w1", ChannelHint: "general",
		Payload: map[string]any{
			"origin_trusted": true,
			"explicit_watch": true,
			"session_id":     "laptop:claude:w1",
			"new_state":      "idle",
			"last_assistant": "All tests green and PR merged — task complete.",
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(120*time.Second))
	if jevCalls != 2 {
		t.Fatalf("expected 2nd Jev call on updated idle digest, got %d", jevCalls)
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].TopicID != top.ID || inbox[0].ChannelID != "general" {
		t.Fatalf("expected terminal_complete to enqueue watched topic wakeup, got %+v", inbox)
	}
	reloadedTop, _ := eng.store.GetTopic(top.ID)
	if reloadedTop.Status != TopicStatusOngoing {
		t.Fatalf("expected watched done topic reopened to ongoing, got %+v", reloadedTop)
	}
}

func TestSettledIdleSweepCatchesWatchedSession(t *testing.T) {
	t.Parallel()
	var jevCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		jevCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"idle_status": map[string]any{
					"choice":        "terminal_complete",
					"probabilities": map[string]float64{"terminal_complete": 0.93},
				},
			},
		})
	}))
	defer llmSrv.Close()

	now := time.Now().UTC()
	deps := &fakeDeps{
		watches: []AgentWatchInfo{{
			ID:             "watch-1",
			ChannelID:      "work",
			TargetSession:  "laptop:codex:sweep-1",
			Events:         []string{"idle"},
			ExplicitEvents: true,
		}},
	}
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Proactive.AgentDebounceSeconds = 30
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	snaps := []sweepAgentSnapshot{{
		SessionID:      "laptop:codex:sweep-1",
		Device:         "laptop",
		Harness:        "codex",
		Name:           "sweep-worker",
		State:          "idle",
		StateChangedAt: now.Add(-60 * time.Second).Format(time.RFC3339),
		LastDigest: &struct {
			FinalAssistant string `json:"final_assistant"`
		}{FinalAssistant: "Finished refactoring API handlers."},
	}}
	eng.sweepSettledIdleSessions(t.Context(), eng.Config().Events, snaps, now)
	if jevCalls.Load() != 1 {
		t.Fatalf("expected settled idle sweep to invoke Jev once, got %d", jevCalls.Load())
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].ChannelID != "work" {
		t.Fatalf("expected settled sweep to wake #work, got %+v", inbox)
	}

	// Repeat sweep on unchanged digest must skip Jev.
	eng.sweepSettledIdleSessions(t.Context(), eng.Config().Events, snaps, now.Add(30*time.Second))
	if jevCalls.Load() != 1 {
		t.Fatalf("expected repeat settled sweep with unchanged digest to skip Jev, got %d", jevCalls.Load())
	}
}

func TestNotifyJobNonHijackingDeterministicAutoCompleteAndDebounce(t *testing.T) {
	t.Parallel()
	var jevCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		jevCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": map[string]any{}})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. Broad sources:["agents"] rule must NOT hijack agent.watch or agent.handoff.
	broadJob, err := eng.CreateNotifyJob(NotifyJob{
		Title: "Agent summary alerts", Description: "Any agent update",
		Mode: NotifyJobModeEvent, Sources: []string{"agents"}, ChannelID: "work", Indefinite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	watchEv := events.Event{
		ID: 201, Type: "agent.watch", Source: "agents", Subject: "laptop:claude:x1",
		Payload: map[string]any{"session_id": "laptop:claude:x1", "new_state": "waiting_permission"},
	}
	if !notifyJobMatchesEventSource(broadJob, events.Event{Type: "agent.transition", Source: "agents"}) {
		t.Fatal("expected broad agents rule to match agent.transition")
	}
	if notifyJobMatchesEventSource(broadJob, watchEv) {
		t.Fatal("expected broad agents rule NOT to hijack agent.watch")
	}
	if notifyJobMatchesEventSource(broadJob, events.Event{Type: "agent.handoff", Source: "agents"}) {
		t.Fatal("expected broad agents rule NOT to hijack agent.handoff")
	}
	_ = eng.DeleteNotifyJob(broadJob.ID)

	// 2. Deterministic + match_query + auto_complete fires with 0 LLM calls and completes rule.
	detJob, err := eng.CreateNotifyJob(NotifyJob{
		Title: "PR merge watcher", MatchQuery: `type:github.pr.merged repo:org/repo`,
		Evaluator: NotifyJobEvaluatorDeterministic, Mode: NotifyJobModeEvent,
		ChannelID: "work", AutoComplete: true, Indefinite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Non-matching repo -> 0 matches.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 202, Type: "github.pr.merged", Source: "github", Subject: "github:other/repo#1",
		Payload: map[string]any{"repo": "other/repo"},
	})
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected non-matching match_query to stay silent, got %+v", inbox)
	}
	// Matching event -> fires at Tier 0 and auto-completes.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 203, Type: "github.pr.merged", Source: "github", Subject: "github:org/repo#9",
		Payload: map[string]any{"repo": "org/repo"},
	})
	if jevCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls for deterministic rule, got %d", jevCalls.Load())
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].ChannelID != "work" {
		t.Fatalf("expected deterministic rule to enqueue in #work, got %+v", inbox)
	}
	gotDet, _ := eng.store.GetNotifyJob(detJob.ID)
	if gotDet.Status != NotifyJobStatusCompleted {
		t.Fatalf("expected auto_complete rule marked completed, got %+v", gotDet)
	}

	// 3. Debounced deterministic rule waits before flushing.
	debJob, err := eng.CreateNotifyJob(NotifyJob{
		Title: "Debounced failure watch", MatchQuery: `type:github.ci.failed`,
		Evaluator: NotifyJobEvaluatorDeterministic, Mode: NotifyJobModeEvent,
		DebounceSeconds: 20, ChannelID: "general", Indefinite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 204, Type: "github.ci.failed", Source: "github", Subject: "github:org/repo#10", Title: "CI failed #10",
	})
	if inboxNow, _ := eng.store.ListInbox("queued", 10); len(inboxNow) != 1 {
		t.Fatalf("expected debounced rule event held before window, got %+v", inboxNow)
	}
	if n := eng.FlushPendingRuleDebounces(t.Context(), time.Now().Add(25*time.Second)); n != 1 {
		t.Fatalf("expected 1 debounced rule flushed, got %d (%s)", n, debJob.ID)
	}
	if inboxAfter, _ := eng.store.ListInbox("queued", 10); len(inboxAfter) != 2 {
		t.Fatalf("expected debounced rule flush to enqueue, got %+v", inboxAfter)
	}
}

func TestAcyclicSchedulerStreamAndChannelRetirement(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{
		events: []events.Event{{
			ID: 301, Type: "github.pr.opened", Severity: "info", Source: "github",
			Subject: "github:org/repo#77", Title: "PR #77 opened",
		}},
	})

	// Seeded channels contain only general, work, events.
	channels, err := eng.store.ListChannels()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, ch := range channels {
		ids = append(ids, ch.ID)
	}
	if !slices.Equal(ids, []string{"general", "work", "events"}) {
		t.Fatalf("expected retired #fleet-ops and #briefing; got channels %v", ids)
	}

	// routeOpsNotify goes to Digest store instead of #fleet-ops.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 302, Type: "infra.device_degraded", Severity: "warn", Source: "infra",
		Subject: "device:mac-studio", Title: "Device offline",
	})
	if items, _ := eng.ListDigestItems(DigestStatusUnread, "", "", 10); len(items) == 0 {
		t.Fatal("expected routeOpsNotify warning landed in Digest")
	}

	// Acyclic schedule.timer_due flows through HandleBusEvent.
	eng.emitScheduledEvent(t.Context(), events.Event{
		Type: "schedule.timer_due", Subject: "general", ChannelHint: "general", DedupeKey: "tmr:test:1",
		Payload: map[string]any{"timer_id": "tmr-1", "timer_name": "check", "channel_id": "general", "dedupe_key": "tmr:test:1", "prompt": "Check PR"},
	})
	// Acyclic schedule.rule_check for a completed job drops cleanly without enqueueing.
	doneJob, _ := eng.CreateNotifyJob(NotifyJob{
		Title: "Completed poll", MatchQuery: "source:cron", Evaluator: NotifyJobEvaluatorDeterministic,
		Mode: NotifyJobModeSchedule, IntervalSeconds: 60, ChannelID: "general",
	})
	_, _ = eng.store.RetireNotifyJob(doneJob.ID, NotifyJobStatusCompleted, "already done", "")
	eng.emitScheduledEvent(t.Context(), events.Event{
		Type: "schedule.rule_check", ChannelHint: "general",
		Payload: map[string]any{"notify_job_id": doneJob.ID, "dedupe_key": "nj:done:1"},
	})
	// Acyclic schedule.digest_flush flushes unread dep events into Digest store.
	eng.emitScheduledEvent(t.Context(), events.Event{Type: "schedule.digest_flush"})

	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].Source != "timer" {
		t.Fatalf("expected only schedule.timer_due enqueued (retired rule dropped), got %+v", inbox)
	}
	digestAll, _ := eng.ListDigestItems("all", "", "", 20)
	if len(digestAll) < 2 {
		t.Fatalf("expected schedule.digest_flush item recorded alongside routeOpsNotify, got %+v", digestAll)
	}
}

func TestDigestCompactionEscalateDismissToolsAndLearning(t *testing.T) {
	t.Parallel()
	var completeCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		completeCalls.Add(1)
		bodyBytes, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": "- Prefer escalating org/repo updates to #work.\n- Keep routine info items in Digest.",
				},
			}},
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bodyBytes)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// >=3 events triggers Haiku digest compaction.
	evs := []events.Event{
		{ID: 401, Type: "github.pr.opened", Severity: "info", Source: "github", Subject: "github:org/repo#1", Title: "PR #1 opened", Payload: map[string]any{"repo": "org/repo"}},
		{ID: 402, Type: "github.pr.review", Severity: "warn", Source: "github", Subject: "github:org/repo#2", Title: "PR #2 review", Payload: map[string]any{"repo": "org/repo"}},
		{ID: 403, Type: "github.ci.succeeded", Severity: "info", Source: "github", Subject: "github:org/repo#3", Title: "CI #3 passed", Payload: map[string]any{"repo": "org/repo"}},
	}
	if err := eng.recordUnreadDigest(t.Context(), "work", "github:org/repo", "", "", "test_compaction", evs, "warn"); err != nil {
		t.Fatal(err)
	}
	if completeCalls.Load() != 0 {
		t.Fatalf("expected 0 Haiku compaction calls on deterministic digest ingress, got %d", completeCalls.Load())
	}

	// List via tool.
	listOut, err := eng.dispatchTool(t.Context(), "fleet_digest_list", map[string]any{"status": "unread"}, "", &toolExecContext{ChannelID: "general", Source: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	items := listOut.(map[string]any)["items"].([]DigestItem)
	if len(items) != 1 || len(items[0].Bullets) != 3 {
		t.Fatalf("unexpected deterministic digest item: %+v", items)
	}

	// Escalate with user focus prompt to #work via tool.
	escOut, err := eng.dispatchTool(t.Context(), "fleet_digest_act", map[string]any{
		"action":     "escalate",
		"id":         items[0].ID,
		"channel_id": "work",
		"note":       "Focus only on PR #2 review blockers.",
	}, "", &toolExecContext{ChannelID: "general", Source: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	escMap := escOut.(map[string]any)
	if escMap["channel_id"] != "work" {
		t.Fatalf("expected escalation in #work, got %+v", escMap)
	}
	msgs, _ := eng.store.ListTopicContextMessages("work", 1, escMap["topic_id"].(string), 10)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "[Escalated from Event Digest]") || !strings.Contains(msgs[0].Content, "Focus only on PR #2 review blockers.") {
		t.Fatalf("expected escalation message with digest header and user note, got %+v", msgs)
	}

	// Record dismissals and test bounded salience bias & critical protection.
	if err := eng.recordUnreadDigest(t.Context(), "general", "device:noisy", "Noisy host", "Ping timeout", "test_dismiss", []events.Event{{ID: 404, Type: "infra.warn", Severity: "warn", Subject: "device:noisy"}}, "warn"); err != nil {
		t.Fatal(err)
	}
	unread2, _ := eng.ListDigestItems(DigestStatusUnread, "", "", 10)
	if len(unread2) != 1 {
		t.Fatalf("expected 1 unread digest item, got %d", len(unread2))
	}
	if _, err := eng.DismissDigestItem(unread2[0].ID); err != nil {
		t.Fatal(err)
	}

	bias, prefCh := eng.streamSalienceBias(events.Event{Type: "github.pr.review", Subject: "github:org/repo", Payload: map[string]any{"repo": "org/repo"}})
	if bias <= 0 || prefCh != "work" {
		t.Fatalf("expected positive bias & preferred channel #work after escalate, got bias=%v ch=%q", bias, prefCh)
	}
	for i := range 8 {
		_ = i
		_ = eng.store.RecordStreamFeedback("infra|subject:device:noisy", "infra", "", "dismiss", "general", "", "")
	}
	negBias, _ := eng.streamSalienceBias(events.Event{Type: "infra.warn", Severity: "warn", Subject: "device:noisy"})
	if negBias < -2.0 || negBias >= 0 {
		t.Fatalf("expected bounded negative bias in [-2.0, 0), got %v", negBias)
	}
	critBias, _ := eng.streamSalienceBias(events.Event{Type: "infra.down", Severity: "critical", Subject: "device:noisy"})
	if critBias < 0 {
		t.Fatalf("expected critical event never penalized, got %v", critBias)
	}

	// DistillStreamPreferences writes _agent/memory/STREAM_PREFS.md and caches it for Jev.
	ok, err := eng.DistillStreamPreferences(t.Context(), time.Now().UTC())
	if err != nil || !ok {
		t.Fatalf("expected DistillStreamPreferences ok=true, got ok=%v err=%v", ok, err)
	}
	if prefs := eng.loadLearnedStreamPrefs(); !strings.Contains(prefs, "Prefer escalating org/repo") {
		t.Fatalf("expected STREAM_PREFS.md cached, got %q", prefs)
	}
}

func TestDigestLedgerReadReceiptsPaginationAndMute(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})

	// 1. Insert digest items and mark one read via RecordReadReceipt(DigestIDs).
	d1, err := eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-1",
		Category:         "github",
		SuggestedChannel: "work",
		Subject:          "github:org/repo#1",
		Title:            "PR #1 CI update",
		Summary:          "All checks passed",
		Repo:             "org/repo",
		Severity:         "info",
		CreatedAt:        "2026-12-01T10:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Backdate updated_at deterministically for cursor order tests.
	if _, err := eng.store.db.Exec(`UPDATE assistant_digest_items SET updated_at = ? WHERE id = ?`, "2026-12-01T10:00:00Z", d1.ID); err != nil {
		t.Fatal(err)
	}

	recorded, err := eng.RecordReadReceipt(ReadReceiptInput{
		Source:    "web",
		DigestIDs: []string{d1.ID},
	})
	if err != nil || recorded != 1 {
		t.Fatalf("expected recorded=1, got %d err=%v", recorded, err)
	}
	if !eng.store.IsDigestRead(d1.ID) {
		t.Fatal("expected IsDigestRead true after RecordReadReceipt")
	}

	// Verify updated_at stayed stable, item filtered from unread, included in read/all.
	got1, err := eng.store.GetDigestItem(d1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.UpdatedAt != "2026-12-01T10:00:00Z" || got1.ReadAt == "" || got1.Status != DigestStatusRead {
		t.Fatalf("unexpected read item state: %+v", got1)
	}
	if unread := eng.store.CountUnreadDigestItems(); unread != 0 {
		t.Fatalf("expected 0 unread items, got %d", unread)
	}
	unreadOut, err := eng.dispatchTool(t.Context(), "fleet_digest_list", map[string]any{"status": "unread"}, "", &toolExecContext{ChannelID: "general", Source: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	if len(unreadOut.(map[string]any)["items"].([]DigestItem)) != 0 {
		t.Fatalf("expected fleet_digest_list(unread) empty, got %+v", unreadOut)
	}
	readOut, err := eng.dispatchTool(t.Context(), "fleet_digest_list", map[string]any{"status": "read"}, "", &toolExecContext{ChannelID: "general", Source: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	if len(readOut.(map[string]any)["items"].([]DigestItem)) != 1 {
		t.Fatalf("expected 1 item in fleet_digest_list(read), got %+v", readOut)
	}

	// 2. Coalescing freeze: subsequent event for same (category, subject) creates a NEW unread row.
	d2, err := eng.store.UpsertDigestItem(DigestItem{
		Category:         "github",
		SuggestedChannel: "work",
		Subject:          "github:org/repo#1",
		Title:            "PR #1 new commit",
		Repo:             "org/repo",
		Severity:         "info",
	})
	if err != nil {
		t.Fatal(err)
	}
	if d2.ID == d1.ID {
		t.Fatalf("expected new digest row after read receipt, coalesced into %s", d1.ID)
	}
	if eng.store.CountUnreadDigestItems() != 1 || eng.store.CountReadDigestItems() != 1 {
		t.Fatalf("expected 1 unread and 1 read, got unread=%d read=%d", eng.store.CountUnreadDigestItems(), eng.store.CountReadDigestItems())
	}

	// 3. Mark unread via tool restores d1 to unread and deletes read receipt.
	if _, err := eng.dispatchTool(t.Context(), "fleet_digest_act", map[string]any{
		"action": "mark_unread",
		"id":     d1.ID,
	}, "", &toolExecContext{ChannelID: "general", Source: "chat"}); err != nil {
		t.Fatal(err)
	}
	if eng.store.IsDigestRead(d1.ID) {
		t.Fatal("expected IsDigestRead false after mark_unread")
	}
	if eng.store.CountUnreadDigestItems() != 2 {
		t.Fatalf("expected 2 unread after mark_unread, got %d", eng.store.CountUnreadDigestItems())
	}

	// 4. Mute via tool creates EventMuteRule, marks item read, and records negative stream feedback.
	dSlack, err := eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-slack",
		Category:         "slack",
		SuggestedChannel: "work",
		Subject:          "slack:work:C999:1700000000.1",
		Title:            "Noisy Slack thread",
		Repo:             "",
		Severity:         "info",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.dispatchTool(t.Context(), "fleet_digest_act", map[string]any{
		"action": "mute",
		"id":     dSlack.ID,
	}, "", &toolExecContext{ChannelID: "work", Source: "chat"}); err != nil {
		t.Fatal(err)
	}
	if !eng.store.IsDigestRead(dSlack.ID) {
		t.Fatal("expected muted digest item to be marked read")
	}
	mutes := eng.ListEventMutes(time.Now().UTC())
	if !eventMatchesMutes(events.Event{Type: "slack.message", Subject: "slack:work:C999:1700000099.2"}, mutes) {
		t.Fatalf("expected mute rule derived from Slack subject to match subsequent channel events, rules=%+v", mutes)
	}
	negBias, _ := eng.streamSalienceBias(events.Event{
		Type:    "slack.message",
		Subject: "slack:work:C999:1700000000.1",
		Payload: makeConvPayload("slack", "work", "C999", "channel", "", "1700000000.1", "1700000000.1", "message", nil),
	})
	if negBias >= 0 {
		t.Fatalf("expected negative streamSalienceBias after mute, got %v", negBias)
	}

	// 5. Cursor pagination across read items + 90-day pruning.
	for i := range 5 {
		id := fmt.Sprintf("dg-page-%d", i)
		ts := fmt.Sprintf("2026-11-2%dT12:00:00Z", i)
		if _, err := eng.store.UpsertDigestItem(DigestItem{
			ID:         id,
			Category:   "infra",
			Subject:    fmt.Sprintf("host:%d", i),
			Title:      fmt.Sprintf("Host %d check", i),
			Status:     DigestStatusRead,
			ReadAt:     ts,
			ReadSource: "web",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.store.db.Exec(`UPDATE assistant_digest_items SET updated_at = ? WHERE id = ?`, ts, id); err != nil {
			t.Fatal(err)
		}
	}
	page1, err := eng.ListDigestItemsPage(DigestListOptions{Status: DigestStatusRead, Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Items) != 3 || !page1.HasMore || page1.NextCursor == "" {
		t.Fatalf("unexpected page1: %+v", page1)
	}
	page2, err := eng.ListDigestItemsPage(DigestListOptions{Status: DigestStatusRead, Before: page1.NextCursor, Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Items) != 3 || page2.HasMore {
		t.Fatalf("unexpected page2: %+v", page2)
	}
	seenIDs := map[string]bool{}
	for _, it := range append(page1.Items, page2.Items...) {
		if seenIDs[it.ID] {
			t.Fatalf("duplicate item %s across pages", it.ID)
		}
		seenIDs[it.ID] = true
	}

	// 90-day retention pruning removes old ledger rows and receipts.
	if _, err := eng.store.db.Exec(`UPDATE assistant_digest_items SET updated_at = ? WHERE id = ?`, "2026-08-01T00:00:00Z", "dg-page-0"); err != nil {
		t.Fatal(err)
	}
	cutoff := formatTimerUTC(time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC).Add(-digestRetentionDays * 24 * time.Hour))
	if err := eng.store.PruneOldDigestItems(cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.GetDigestItem("dg-page-0"); err == nil {
		t.Fatal("expected >90d digest item to be pruned")
	}
	if _, err := eng.store.GetDigestItem("dg-page-4"); err != nil {
		t.Fatalf("expected recent read digest item to remain in ledger, got err=%v", err)
	}
}

func TestDigestSchemaMigrationFromLegacyTable(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "legacy-digest.db")
	db, err := registry.OpenSQLite(dbPath, `
		CREATE TABLE assistant_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO assistant_meta(key, value) VALUES ('schema_version', '2');
		CREATE TABLE assistant_digest_items (
			id                 TEXT PRIMARY KEY,
			category           TEXT NOT NULL DEFAULT 'other',
			suggested_channel  TEXT NOT NULL DEFAULT 'general',
			subject            TEXT NOT NULL DEFAULT '',
			title              TEXT NOT NULL,
			summary            TEXT NOT NULL DEFAULT '',
			bullets_json       TEXT NOT NULL DEFAULT '[]',
			event_ids_json     TEXT NOT NULL DEFAULT '[]',
			event_count        INTEGER NOT NULL DEFAULT 1,
			session_id         TEXT NOT NULL DEFAULT '',
			repo               TEXT NOT NULL DEFAULT '',
			severity           TEXT NOT NULL DEFAULT 'info',
			status             TEXT NOT NULL DEFAULT 'unread',
			escalated_channel  TEXT NOT NULL DEFAULT '',
			escalated_topic_id TEXT NOT NULL DEFAULT '',
			created_at         TEXT NOT NULL,
			updated_at         TEXT NOT NULL
		);
	`, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := registry.NowISO()
	for _, row := range []struct {
		id     string
		status string
	}{
		{id: "dg-unread", status: "unread"},
		{id: "dg-dismissed", status: "dismissed"},
		{id: "dg-escalated", status: "escalated"},
	} {
		if _, err := db.Exec(
			`INSERT INTO assistant_digest_items(id, title, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			row.id, "Digest "+row.id, row.status, now, now,
		); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore migration failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	var idxName string
	if err := st.db.QueryRow(
		`SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_assistant_digest_read_updated'`,
	).Scan(&idxName); err != nil || idxName != "idx_assistant_digest_read_updated" {
		t.Fatalf("expected idx_assistant_digest_read_updated to exist, got %q err=%v", idxName, err)
	}
	var inboxIdxName string
	if err := st.db.QueryRow(
		`SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_assistant_digest_inbox'`,
	).Scan(&inboxIdxName); err != nil || inboxIdxName != "idx_assistant_digest_inbox" {
		t.Fatalf("expected idx_assistant_digest_inbox to exist, got %q err=%v", inboxIdxName, err)
	}

	unread, err := st.GetDigestItem("dg-unread")
	if err != nil {
		t.Fatalf("GetDigestItem(dg-unread) failed: %v", err)
	}
	if unread.Status != DigestStatusUnread || unread.ReadAt != "" || unread.ReadSource != "" {
		t.Fatalf("unexpected migrated unread row: %+v", unread)
	}

	dismissed, err := st.GetDigestItem("dg-dismissed")
	if err != nil {
		t.Fatalf("GetDigestItem(dg-dismissed) failed: %v", err)
	}
	if dismissed.Status != DigestStatusRead || dismissed.ReadAt == "" || dismissed.ReadSource != "dismissed" {
		t.Fatalf("unexpected migrated dismissed row: %+v", dismissed)
	}

	escalated, err := st.GetDigestItem("dg-escalated")
	if err != nil {
		t.Fatalf("GetDigestItem(dg-escalated) failed: %v", err)
	}
	if escalated.Status != DigestStatusEscalated || escalated.ReadAt == "" || escalated.ReadSource != "escalated" {
		t.Fatalf("unexpected migrated escalated row: %+v", escalated)
	}

	page, err := st.ListDigestItemsPage(DigestListOptions{Status: DigestStatusRead, Limit: 10})
	if err != nil {
		t.Fatalf("ListDigestItemsPage failed: %v", err)
	}
	if len(page.Items) != 2 || page.UnreadCount != 1 || page.ReadCount != 2 {
		t.Fatalf("unexpected read page after migration: %+v", page)
	}
}

func TestGlobalIngressMutesSweepSettledAndIdleFailSafe(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.APIKey = ""
	cfg.LocalLLM.Enabled = false
	cfg.Events.Proactive.AgentDebounceSeconds = 30
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.AddEventMute(EventMuteRule{
		Pattern: "agent.watch",
		Subject: "laptop:claude:muted-1",
		Reason:  "snooze test",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AddEventMute(EventMuteRule{
		Pattern: "agent.job",
		Subject: "job-muted",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Muted agent.watch waiting_permission and muted routeTriage job are suppressed at HandleBusEvent.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1101, Type: "agent.watch", Severity: "info", Source: "agents", Subject: "laptop:claude:muted-1", ChannelHint: "work",
		Payload: map[string]any{"origin_trusted": true, "explicit_watch": true, "session_id": "laptop:claude:muted-1", "new_state": "waiting_permission"},
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1102, Type: "agent.job", Severity: "error", Source: "agents", Subject: "job-muted", Title: "Muted job failure",
		Payload: map[string]any{"status": "failed"},
	})
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected muted watch and job events suppressed at ingress, got %+v", inbox)
	}

	// 2. Critical system event bypasses mutes and posts zero-token alert to #general.
	if _, err := eng.AddEventMute(EventMuteRule{Pattern: "infra.nebula_restart"}); err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1103, Type: "infra.nebula_restart", Severity: "critical", Source: "infra", Subject: "lighthouse", Title: "Nebula restarted",
	})
	genMsgs, _ := eng.store.ListMessages("general", 10)
	if !slices.ContainsFunc(genMsgs, func(m Message) bool { return strings.Contains(m.Content, "Nebula restarted") }) {
		t.Fatalf("expected critical infra.nebula_restart to bypass mute and alert #general, got %+v", genMsgs)
	}

	// 3. Muted non-idle transition still cancels buffered pending idle for that session.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1104, Type: "agent.watch", Severity: "info", Source: "agents", Subject: "laptop:claude:cancel-muted", ChannelHint: "work",
		Payload: map[string]any{"origin_trusted": true, "explicit_watch": true, "session_id": "laptop:claude:cancel-muted", "new_state": "idle"},
	})
	if _, err := eng.AddEventMute(EventMuteRule{Pattern: "agent.transition", Subject: "laptop:claude:cancel-muted"}); err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1105, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:cancel-muted",
		Payload: map[string]any{"session_id": "laptop:claude:cancel-muted", "old_state": "idle", "new_state": "working"},
	})
	if flushed := eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(time.Minute)); flushed != 0 {
		t.Fatalf("expected muted working transition to cancel pending idle, got flushed=%d", flushed)
	}

	// 4. Decision LLM unavailable: unwatched settled idle routes to Event Digest (and deterministic NotifyJobs still run), NOT a blind inbox wake.
	now := time.Now().UTC()
	ch, _ := eng.store.GetChannel("general")
	top, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Unwatched task", Status: TopicStatusOngoing})
	eng.bindTopicSession(top.ID, "laptop:codex:unwatched-offline")
	snaps := []sweepAgentSnapshot{{
		SessionID:      "laptop:codex:unwatched-offline",
		Device:         "laptop",
		Harness:        "codex",
		Name:           "offline-worker",
		State:          "idle",
		StateChangedAt: now.Add(-60 * time.Second).Format(time.RFC3339),
		LastDigest: &struct {
			FinalAssistant string `json:"final_assistant"`
		}{FinalAssistant: "Completed migration script."},
	}}
	eng.sweepSettledIdleSessions(t.Context(), eng.Config().Events, snaps, now)
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected unwatched idle with no Decision LLM not to wake inbox blindly, got %+v", inbox)
	}
	dgItems, _ := eng.store.ListDigestItems(DigestStatusUnread, "agent", "", 10)
	if !slices.ContainsFunc(dgItems, func(d DigestItem) bool { return d.Subject == "laptop:codex:unwatched-offline" }) {
		t.Fatalf("expected unwatched idle fallback to record Event Digest item, got %+v", dgItems)
	}
	// Deterministic sweep routing through HandleBusEvent must log to #events.
	evMsgs, _ := eng.store.ListMessages("events", 30)
	if !slices.ContainsFunc(evMsgs, func(m Message) bool { return strings.Contains(m.Content, "offline-worker") }) {
		t.Fatalf("expected sweepSettledIdleSessions to log through HandleBusEvent to #events, got %+v", evMsgs)
	}
}

func TestStoreClaimNextInboxCoalescingAndCancel(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	st := eng.Store()

	// 1. Same-topic, same-trust automated wakeups coalesce into the oldest queued row.
	ev1, ins1, err := st.EnqueueInboxTopic("work", "top-1", "event", "c-1", map[string]any{
		"prompt":          "First untrusted PR update",
		"untrusted_event": true,
		"event_count":     1,
		"ops_bindings":    []map[string]any{{"provider": "github", "channel_id": "org/repo#1", "subject": "org/repo#1"}},
	}, "")
	if err != nil || !ins1 {
		t.Fatalf("enqueue ev1 failed: ins=%v err=%v", ins1, err)
	}
	ev2, ins2, err := st.EnqueueInboxTopic("work", "top-1", "event_batch", "c-2", map[string]any{
		"prompt":          "Second untrusted CI update",
		"untrusted_event": true,
		"event_count":     2,
		"ops_bindings":    []map[string]any{{"provider": "github", "channel_id": "org/repo#1", "subject": "org/repo#1"}, {"provider": "github", "channel_id": "org/repo#2", "subject": "org/repo#2"}},
	}, "")
	if err != nil || !ins2 {
		t.Fatalf("enqueue ev2 failed: ins=%v err=%v", ins2, err)
	}
	// Trusted wakeup on the same topic must NOT coalesce into the untrusted row.
	evTrusted, insT, err := st.EnqueueInboxTopic("work", "top-1", "agent_handoff", "c-trusted", map[string]any{
		"prompt":          "Trusted handoff",
		"untrusted_event": false,
	}, "")
	if err != nil || !insT {
		t.Fatalf("enqueue evTrusted failed: ins=%v err=%v", insT, err)
	}
	// Interactive chat wakeup on the same topic must NOT coalesce.
	evChat, insC, err := st.EnqueueInboxTopic("work", "top-1", "chat", "c-chat", map[string]any{
		"content": "User follow-up question",
	}, "")
	if err != nil || !insC {
		t.Fatalf("enqueue evChat failed: ins=%v err=%v", insC, err)
	}

	claimed, err := st.ClaimNextInbox()
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextInbox failed: %v", err)
	}
	if claimed.ID != ev1.ID || claimed.Status != "running" {
		t.Fatalf("expected ev1 (%d) claimed as running, got %+v", ev1.ID, claimed)
	}
	var merged map[string]any
	if err := json.Unmarshal([]byte(claimed.PayloadJSON), &merged); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strVal(merged["prompt"]), "First untrusted PR update") || !strings.Contains(strVal(merged["prompt"]), "Second untrusted CI update") {
		t.Fatalf("expected merged prompt from ev1 and ev2, got %q", merged["prompt"])
	}
	if merged["untrusted_event"] != true {
		t.Fatalf("expected untrusted_event=true preserved, got %+v", merged["untrusted_event"])
	}
	if intArg(merged, "event_count", 0) != 3 {
		t.Fatalf("expected summed event_count=3, got %v", merged["event_count"])
	}
	coalescedRaw, _ := merged["coalesced_inbox_ids"].([]any)
	if len(coalescedRaw) != 1 || int64(coalescedRaw[0].(float64)) != ev2.ID {
		t.Fatalf("expected coalesced_inbox_ids=[%d], got %+v", ev2.ID, merged["coalesced_inbox_ids"])
	}

	// Verify ev2 is marked done with coalesced note, while trusted & chat stay queued.
	doneItems, _ := st.ListInbox("done", 10)
	if !slices.ContainsFunc(doneItems, func(it InboxEvent) bool {
		return it.ID == ev2.ID && it.Error == fmt.Sprintf("coalesced into inbox #%d", ev1.ID)
	}) {
		t.Fatalf("expected ev2 marked done as coalesced into #%d, got %+v", ev1.ID, doneItems)
	}
	queuedItems, _ := st.ListInbox("queued", 10)
	if len(queuedItems) != 2 {
		t.Fatalf("expected trusted + chat rows still queued, got %+v", queuedItems)
	}

	// 2. Engine.CancelInboxItem cancels queued row, ignores running row, and counts reflect updates.
	cancelledEv, ok, err := eng.CancelInboxItem(evTrusted.ID, "no longer needed")
	if err != nil || !ok || cancelledEv.Status != "cancelled" {
		t.Fatalf("expected evTrusted cancelled, got ok=%v err=%v ev=%+v", ok, err, cancelledEv)
	}
	_, okRunning, err := eng.CancelInboxItem(ev1.ID, "too late")
	if err != nil || okRunning {
		t.Fatalf("expected cancelling running row to be a no-op (ok=false), got ok=%v err=%v", okRunning, err)
	}
	counts := st.InboxStatusCounts()
	if counts["queued"] != 1 || counts["running"] != 1 || counts["done"] != 1 || counts["cancelled"] != 1 {
		t.Fatalf("unexpected InboxStatusCounts: %+v (chatID=%d)", counts, evChat.ID)
	}
}

func TestMarkAllDigestItemsRead(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})

	for _, id := range []string{"dg-all-1", "dg-all-2", "dg-all-3"} {
		if _, err := eng.store.UpsertDigestItem(DigestItem{
			ID:               id,
			Category:         "github",
			SuggestedChannel: "work",
			Subject:          "github:org/repo#" + id,
			Title:            "Digest " + id,
			Severity:         "info",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Mark one read beforehand with an earlier timestamp to verify it stays untouched.
	const priorReadAt = "2026-12-01T00:00:00Z"
	if _, err := eng.store.MarkDigestItemRead("dg-all-1", "cli", priorReadAt); err != nil {
		t.Fatal(err)
	}

	marked, err := eng.MarkAllDigestItemsRead("web")
	if err != nil {
		t.Fatalf("MarkAllDigestItemsRead failed: %v", err)
	}
	if marked != 2 {
		t.Fatalf("expected 2 unread items marked read, got %d", marked)
	}
	if got := eng.store.CountUnreadDigestItems(); got != 0 {
		t.Fatalf("expected 0 unread digest items, got %d", got)
	}
	if got := eng.store.CountReadDigestItems(); got != 3 {
		t.Fatalf("expected 3 read digest items, got %d", got)
	}

	d1, err := eng.store.GetDigestItem("dg-all-1")
	if err != nil {
		t.Fatal(err)
	}
	if d1.ReadAt != priorReadAt || d1.ReadSource != "cli" {
		t.Fatalf("expected previously read item preserved, got %+v", d1)
	}
	d2, err := eng.store.GetDigestItem("dg-all-2")
	if err != nil {
		t.Fatal(err)
	}
	if d2.Status != DigestStatusRead || d2.ReadAt == "" || !eng.store.IsDigestRead("dg-all-2") {
		t.Fatalf("expected dg-all-2 marked read with receipt, got %+v", d2)
	}

	markedAgain, err := eng.MarkAllDigestItemsRead("web")
	if err != nil || markedAgain != 0 {
		t.Fatalf("expected 0 marked on second run, got %d err=%v", markedAgain, err)
	}
}

func TestEscalateBusEvent(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	ev, _, err := deps.PublishEvent(events.Event{
		Type:     "agent.transition",
		Severity: "warn",
		Source:   "node:macbook",
		Actor:    "codex",
		Subject:  "laptop:codex:sess-42",
		Title:    "Agent waiting for review",
		Summary:  "Finished refactoring parser",
		Payload: map[string]any{
			"session_id":     "laptop:codex:sess-42",
			"repo":           "org/repo",
			"last_assistant": "All tests passed locally.",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	eng := openInboxTestEngine(t, deps)

	if _, err := eng.EscalateBusEvent(t.Context(), 9999, "work", ""); err == nil {
		t.Fatal("expected error when escalating nonexistent event")
	}

	res, err := eng.EscalateBusEvent(t.Context(), ev.ID, "work", "Check if PR needs rebasing")
	if err != nil {
		t.Fatalf("EscalateBusEvent failed: %v", err)
	}
	if res["channel_id"] != "work" {
		t.Fatalf("expected escalated channel work, got %+v", res)
	}
	topicID, _ := res["topic_id"].(string)
	if topicID == "" {
		t.Fatalf("expected non-empty topic_id, got %+v", res)
	}

	msgs, err := eng.store.ListMessagesByTopic("work", topicID, 10)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("expected escalated message in #work topic %s, got %+v (%v)", topicID, msgs, err)
	}
	content := msgs[len(msgs)-1].Content
	if !strings.Contains(content, "[Escalated from Event Stream]") || !strings.Contains(content, "Check if PR needs rebasing") {
		t.Fatalf("unexpected escalated message content: %q", content)
	}

	// Escalating to "events" falls back to a writable channel rather than posting into #events.
	resFallback, err := eng.EscalateBusEvent(t.Context(), ev.ID, "events", "")
	if err != nil {
		t.Fatalf("EscalateBusEvent fallback failed: %v", err)
	}
	if resFallback["channel_id"] == "events" || resFallback["channel_id"] == "" {
		t.Fatalf("expected writable fallback channel, got %+v", resFallback)
	}
}

func TestFourStateDigestLedgerAccountingNoiseCoalescingAndBackfill(t *testing.T) {
	t.Parallel()
	var llmCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{"action": map[string]any{"value": "sleep", "prob": 0.9}},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			var req struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			var payload struct {
				Cards []struct {
					ID string `json:"id"`
				} `json:"cards"`
			}
			for _, m := range req.Messages {
				if m.Role == "user" {
					_ = json.Unmarshal([]byte(m.Content), &payload)
				}
			}
			decs := make([]map[string]any, 0, len(payload.Cards))
			for _, c := range payload.Cards {
				decs = append(decs, map[string]any{
					"id":          c.ID,
					"action":      "noise",
					"channel":     "work",
					"triage_note": "triage_noise",
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"content": string(rawJSON)},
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
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	// 1. Multiple noisy GitHub CI events coalesce into 1 daily noise card with 0 LLM calls and no SSE churn.
	for i := range 3 {
		eng.HandleBusEvent(t.Context(), events.Event{
			ID:       int64(2100 + i),
			Type:     "github.check_run.completed",
			Severity: "info",
			Source:   "github",
			Subject:  "github:bdatdo0601/fleet#12",
			Title:    fmt.Sprintf("Check run %d passed", i+1),
			Payload:  map[string]any{"repo": "bdatdo0601/fleet"},
		})
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls for noisy events, got %d", llmCalls.Load())
	}
	if unread := eng.store.CountUnreadDigestItems(); unread != 0 {
		t.Fatalf("expected 0 unread digest items for noise, got %d", unread)
	}
	noiseItems, err := eng.ListDigestItems(DigestStatusNoise, "", "", 10)
	if err != nil || len(noiseItems) != 1 || noiseItems[0].EventCount != 3 || noiseItems[0].DispositionReason != "low_salience" {
		t.Fatalf("expected 1 coalesced daily noise item with event_count=3, got %+v err=%v", noiseItems, err)
	}
	// Ensure no attention_updated or digest_updated SSE emitted for noise.
	for draining := true; draining; {
		select {
		case ev := <-sub:
			if ev.Type == "attention_updated" || ev.Type == "digest_updated" {
				t.Fatalf("expected no %s SSE for noise digest, got %+v", ev.Type, ev)
			}
		default:
			draining = false
		}
	}

	// 2. Muted event and triage_sleep also land in noise without touching unread.
	if _, err := eng.AddEventMute(EventMuteRule{Pattern: "slack.", Subject: "slack:work:C999:*", Reason: "mute noisy channel"}); err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 2110, Type: "slack.message", Severity: "info", Source: "slack", Subject: "slack:work:C999:1", Title: "Bot noise",
	})
	if err := eng.recordUnreadDigest(t.Context(), "work", "github:org/repo#9", "Low priority PR", "", "digest", []events.Event{{
		ID: 2111, Type: "github.pr.opened", Severity: "info", Subject: "github:org/repo#9", Title: "Low priority PR",
	}}, "info"); err != nil {
		t.Fatal(err)
	}
	eng.RunTriageSweep(t.Context(), time.Now().UTC(), TriageSweepOptions{Force: true})
	if unread := eng.store.CountUnreadDigestItems(); unread != 0 {
		t.Fatalf("expected 0 unread after muted + sleep, got %d", unread)
	}
	if noiseCnt := eng.store.CountDigestItemsByStatus(DigestStatusNoise); noiseCnt != 3 {
		t.Fatalf("expected 3 noise items total, got %d", noiseCnt)
	}

	// 3. Silent action (routeAttachContext) creates a handled ledger row with topic link and 0 unread.
	ongoingTop, err := eng.store.CreateTopic(Topic{ChannelID: "work", ContextEpoch: 1, Title: "PR #50", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	eng.executeRoutedEventWithTopic(t.Context(), cfg, events.Event{
		ID: 2112, Type: "github.pr.comment", Severity: "info", Subject: "github:org/repo#50", Title: "Comment on PR #50",
	}, routeAttachContext, "work", ongoingTop.ID)
	handledItems, _ := eng.ListDigestItems(DigestStatusHandled, "", "", 10)
	if len(handledItems) != 1 || handledItems[0].EscalatedTopicID != ongoingTop.ID || handledItems[0].EscalatedChannel != "work" {
		t.Fatalf("expected 1 handled digest item linked to %s, got %+v", ongoingTop.ID, handledItems)
	}

	// 4. Escalated event without topic sets escalated_inbox_id; ClaimNextInbox coalescing repoints it; resolveTurnTopicAndLock backfills topic ID.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 2113, Type: "agent.handoff", Severity: "info", Source: "agent", Subject: "sess-a",
		Title:   "Handoff A",
		Payload: map[string]any{"origin_trusted": true, "session_id": "sess-a", "message": "Ready"},
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 2114, Type: "agent.handoff", Severity: "info", Source: "agent", Subject: "sess-b",
		Title:   "Handoff B",
		Payload: map[string]any{"origin_trusted": true, "session_id": "sess-b", "message": "Also ready"},
	})
	if unread := eng.store.CountUnreadDigestItems(); unread != 0 {
		t.Fatalf("expected 0 unread after escalations, got %d", unread)
	}
	escItems, _ := eng.ListDigestItems(DigestStatusEscalated, "", "", 10)
	if len(escItems) != 2 || escItems[0].EscalatedInboxID <= 0 || escItems[1].EscalatedInboxID <= 0 {
		t.Fatalf("expected 2 escalated items with inbox IDs, got %+v", escItems)
	}

	// Coalesce two queued rows on ongoingTop and check escalated_inbox_id repointing + topic backfill.
	evC1, _, _ := eng.store.EnqueueInboxTopic("work", ongoingTop.ID, "event", "c1", map[string]any{"prompt": "p1", "untrusted_event": true}, "")
	evC2, _, _ := eng.store.EnqueueInboxTopic("work", ongoingTop.ID, "event", "c2", map[string]any{"prompt": "p2", "untrusted_event": true}, "")
	_ = eng.recordEscalatedDigest("work", "", evC2.ID, "event:event", []events.Event{{ID: 2115, Type: "github.pr.opened", Subject: "github:org/repo#51", Title: "PR #51"}})
	claimed, err := eng.store.ClaimNextInbox()
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextInbox failed: %v", err)
	}
	if claimed.ID == evC1.ID {
		// Re-check coalesced digest row repointed to evC1.ID and backfilled with ongoingTop.ID.
		escAfter, _ := eng.ListDigestItems(DigestStatusEscalated, "github", "", 10)
		if len(escAfter) != 1 || escAfter[0].EscalatedInboxID != evC1.ID || escAfter[0].EscalatedTopicID != ongoingTop.ID {
			t.Fatalf("expected coalesced digest repointed to inbox %d and topic %s, got %+v", evC1.ID, ongoingTop.ID, escAfter)
		}
	}

	// Test direct BackfillDigestEscalatedTopic via resolveTurnTopicAndLock path.
	evUnbound, _, _ := eng.store.EnqueueInboxTopic("work", "", "event", "unbound-1", map[string]any{"prompt": "Investigate issue"}, "")
	_ = eng.recordEscalatedDigest("work", "", evUnbound.ID, "event:event", []events.Event{{ID: 2116, Type: "infra.warn", Subject: "host:db-1", Title: "DB disk warn"}})
	if err := eng.store.BackfillDigestEscalatedTopic(evUnbound.ID, ongoingTop.ID); err != nil {
		t.Fatal(err)
	}
	escInfra, _ := eng.ListDigestItems(DigestStatusEscalated, "infra", "", 10)
	if len(escInfra) != 1 || escInfra[0].EscalatedTopicID != ongoingTop.ID {
		t.Fatalf("expected BackfillDigestEscalatedTopic to set %s, got %+v", ongoingTop.ID, escInfra)
	}

	// 5. Noise retention prunes >14d noise while keeping >14d unread/escalated (<90d).
	old20d := formatTimerUTC(time.Now().UTC().Add(-20 * 24 * time.Hour))
	if _, err := eng.store.db.Exec(`UPDATE assistant_digest_items SET updated_at = ? WHERE status = 'noise'`, old20d); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.db.Exec(`UPDATE assistant_digest_items SET updated_at = ? WHERE status = 'escalated'`, old20d); err != nil {
		t.Fatal(err)
	}
	noiseCutoff := formatTimerUTC(time.Now().UTC().Add(-digestNoiseRetentionDays * 24 * time.Hour))
	if err := eng.store.PruneOldNoiseDigestItems(noiseCutoff); err != nil {
		t.Fatal(err)
	}
	if cnt := eng.store.CountDigestItemsByStatus(DigestStatusNoise); cnt != 0 {
		t.Fatalf("expected 20d old noise pruned after 14d cutoff, got %d", cnt)
	}
	if cnt := eng.store.CountDigestItemsByStatus(DigestStatusEscalated); cnt == 0 {
		t.Fatal("expected 20d old escalated items preserved within 90d retention")
	}

	// 6. AttentionCounts excludes noise/handled/escalated from Total.
	feed, err := eng.BuildAttentionFeed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if feed.Counts.UnreadDigest != 0 || feed.Counts.EscalatedDigest == 0 || feed.Counts.HandledDigest == 0 {
		t.Fatalf("unexpected AttentionCounts: %+v", feed.Counts)
	}
}

func TestDistillStreamPreferencesFallbackBudgetAndBackoff(t *testing.T) {
	t.Parallel()

	type reqRecord struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
	}
	var mu sync.Mutex
	var reqs []reqRecord
	var forceFail atomic.Bool

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var body reqRecord
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		reqs = append(reqs, body)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if forceFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream failure"}}`))
			return
		}
		if body.Model == "meta/muse-ember" {
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"content":""}}],"usage":{"prompt_tokens":200,"completion_tokens":2048,"completion_tokens_details":{"reasoning_tokens":2048}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"- Escalate critical infra alerts.\n- Route org/repo PRs to #work."}}]}`))
	}))

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "test-key"
	cfg.Models.Reflector = "meta/muse-ember"
	cfg.Models.Fast = DefaultFastModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	baseNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	fbTS := formatTimerUTC(baseNow.Add(-time.Minute))
	for i := range streamFeedbackLearnMinCount {
		key := fmt.Sprintf("github.pr|repo:org/repo-%d", i)
		if err := eng.store.RecordStreamFeedback(key, "github", "github.pr", "escalate", "work", "Review PR", fbTS); err != nil {
			t.Fatal(err)
		}
	}

	ok, err := eng.DistillStreamPreferences(t.Context(), baseNow)
	if err != nil || !ok {
		t.Fatalf("expected fallback DistillStreamPreferences to succeed, got ok=%v err=%v", ok, err)
	}

	mu.Lock()
	gotReqs := slices.Clone(reqs)
	mu.Unlock()
	if len(gotReqs) != 2 || gotReqs[0].Model != "meta/muse-ember" || gotReqs[1].Model != DefaultFastModel {
		t.Fatalf("expected [meta/muse-ember %s], got %+v", DefaultFastModel, gotReqs)
	}
	if gotReqs[0].MaxTokens != streamPrefsMaxTokens {
		t.Fatalf("expected max_tokens=%d, got %d", streamPrefsMaxTokens, gotReqs[0].MaxTokens)
	}
	if prefs := eng.loadLearnedStreamPrefs(); !strings.Contains(prefs, "Escalate critical infra alerts.") {
		t.Fatalf("expected STREAM_PREFS.md written via fallback, got %q", prefs)
	}
	if eng.store.CountUndistilledFeedback() != 0 {
		t.Fatalf("expected undistilled feedback cleared after success, got %d", eng.store.CountUndistilledFeedback())
	}
	if eng.streamLearnFailStreak != 0 {
		t.Fatalf("expected streamLearnFailStreak=0 after success, got %d", eng.streamLearnFailStreak)
	}

	// Verify exponential cooldown table: 15m -> 30m -> 1h -> 2h (capped).
	wantCooldowns := []struct {
		streak int
		want   time.Duration
	}{
		{0, 15 * time.Minute},
		{1, 30 * time.Minute},
		{2, time.Hour},
		{3, 2 * time.Hour},
		{5, 2 * time.Hour},
	}
	for _, tc := range wantCooldowns {
		if got := streamLearnCooldown(tc.streak); got != tc.want {
			t.Fatalf("streamLearnCooldown(%d) = %v, want %v", tc.streak, got, tc.want)
		}
	}

	// Simulate failures and verify backoff gates maybeScheduleStreamLearn.
	forceFail.Store(true)
	failFBTS := formatTimerUTC(baseNow.Add(30 * time.Minute))
	for i := range streamFeedbackLearnMinCount {
		key := fmt.Sprintf("infra.warn|repo:org/svc-%d", i)
		if err := eng.store.RecordStreamFeedback(key, "infra", "infra.warn", "dismiss", "general", "Noisy alert", failFBTS); err != nil {
			t.Fatal(err)
		}
	}

	failAt := baseNow.Add(time.Hour)
	if ok, err := eng.DistillStreamPreferences(t.Context(), failAt); ok || err == nil {
		t.Fatalf("expected DistillStreamPreferences failure, got ok=%v err=%v", ok, err)
	}
	eng.routerMu.Lock()
	streakAfterFail := eng.streamLearnFailStreak
	lastAt := eng.lastStreamLearnAt
	eng.routerMu.Unlock()
	if streakAfterFail != 1 || !lastAt.Equal(failAt) {
		t.Fatalf("expected failStreak=1 and lastStreamLearnAt=%v, got streak=%d lastAt=%v", failAt, streakAfterFail, lastAt)
	}

	// Within 30m cooldown (20m elapsed): should skip scheduling.
	eng.maybeScheduleStreamLearn(t.Context(), failAt.Add(20*time.Minute))
	eng.routerMu.Lock()
	stillAt := eng.lastStreamLearnAt
	eng.routerMu.Unlock()
	if !stillAt.Equal(failAt) {
		t.Fatalf("expected maybeScheduleStreamLearn to skip during 30m backoff, lastStreamLearnAt changed to %v", stillAt)
	}

	// Past 30m cooldown (31m elapsed): should schedule and update lastStreamLearnAt.
	retryAt := failAt.Add(31 * time.Minute)
	eng.maybeScheduleStreamLearn(t.Context(), retryAt)
	eng.routerMu.Lock()
	scheduledAt := eng.lastStreamLearnAt
	eng.routerMu.Unlock()
	if !scheduledAt.Equal(retryAt) {
		t.Fatalf("expected maybeScheduleStreamLearn to schedule after backoff at %v, got %v", retryAt, scheduledAt)
	}

	// Close engine before closing llmSrv so background goroutine drains cleanly.
	_ = eng.Close()
	llmSrv.Close()
}

func TestHandleScheduledBusEventRejectsSpoofedSource(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := eng.Config()
	now := time.Now().UTC()
	for _, src := range []string{"webhook", "external:hook", "github:webhook", ""} {
		if eng.handleScheduledBusEvent(t.Context(), cfg, events.Event{
			ID:      9001,
			Type:    "schedule.heartbeat_due",
			Source:  src,
			Payload: map[string]any{"channel_id": "general"},
		}, now) {
			t.Fatalf("expected spoofed schedule.heartbeat_due from source %q to be rejected", src)
		}
	}
	if !eng.handleScheduledBusEvent(t.Context(), cfg, events.Event{
		ID:      9002,
		Type:    "schedule.timer_due",
		Source:  "scheduler",
		Payload: map[string]any{"timer_id": "nonexistent"},
	}, now) {
		t.Fatalf("expected internal source=scheduler schedule.timer_due to be accepted")
	}
}

type routerBurstDeps struct {
	*fakeDeps
	mu      sync.Mutex
	subCh   chan events.Event
	subDone chan struct{}
	dropped atomic.Int64
}

func (d *routerBurstDeps) SubscribeEvents() chan events.Event {
	d.mu.Lock()
	ch := make(chan events.Event, 128)
	d.subCh = ch
	if d.subDone != nil {
		close(d.subDone)
		d.subDone = nil
	}
	d.mu.Unlock()
	return ch
}

func (d *routerBurstDeps) UnsubscribeEvents(ch chan events.Event) {
	d.mu.Lock()
	if d.subCh == ch {
		d.subCh = nil
	}
	d.mu.Unlock()
	close(ch)
}

func (d *routerBurstDeps) PublishEvent(ev events.Event) (events.Event, bool, error) {
	ev, ok, err := d.fakeDeps.PublishEvent(ev)
	d.mu.Lock()
	ch := d.subCh
	d.mu.Unlock()
	if ch != nil {
		select {
		case ch <- ev:
		default:
			d.dropped.Add(1)
		}
	}
	return ev, ok, err
}

func TestEventRouterDrainsMoreThan128EventsWhileHandlerBlocks(t *testing.T) {
	t.Parallel()

	var slowMu sync.Mutex
	var callNum int
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var closeFirstOnce sync.Once
	closeFirst := func() { closeFirstOnce.Do(func() { close(releaseFirst) }) }
	secondStarted := make(chan struct{})
	releaseSecond := make(chan struct{})
	var closeSecondOnce sync.Once
	closeSecond := func() { closeSecondOnce.Do(func() { close(releaseSecond) }) }

	var notifyJobID string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		slowMu.Lock()
		callNum++
		n := callNum
		jid := notifyJobID
		slowMu.Unlock()
		switch n {
		case 1:
			close(firstStarted)
			select {
			case <-releaseFirst:
			case <-r.Context().Done():
			}
		case 2:
			close(secondStarted)
			select {
			case <-releaseSecond:
			case <-r.Context().Done():
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"job_" + jid: map[string]any{
					"choice":        "false",
					"probabilities": map[string]float64{"false": 0.99},
				},
			},
		})
	}))
	defer llmSrv.Close()
	defer closeFirst()
	defer closeSecond()

	deps := &routerBurstDeps{
		fakeDeps: &fakeDeps{},
		subDone:  make(chan struct{}),
	}
	subReady := deps.subDone
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	nj, err := eng.CreateNotifyJob(NotifyJob{
		Title: "Slow Jev watcher", Description: "Evaluate agent events via System-1",
		Mode: NotifyJobModeEvent, Evaluator: NotifyJobEvaluatorJev,
		MatchQuery: "type:agent.job", RoutingAction: NotifyJobActionIgnore, Indefinite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	slowMu.Lock()
	notifyJobID = nj.ID
	slowMu.Unlock()

	routerCtx, cancelRouter := context.WithCancel(t.Context())
	defer func() {
		cancelRouter()
		closeFirst()
		closeSecond()
		eng.wg.Wait()
	}()
	eng.wg.Add(1)
	go eng.runEventRouter(routerCtx)

	select {
	case <-subReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for runEventRouter to subscribe")
	}

	// Publish slow triage event #1 (agent.job error routes directly to System-1 triage) and wait until worker blocks on it.
	if _, _, err := deps.PublishEvent(events.Event{
		Type:     "agent.job",
		Severity: "info",
		Title:    "slow-triage-1",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first slow triage handler")
	}

	// Burst 150 (>128) events in two 75-event batches while worker #1 remains blocked,
	// letting runEventRouter actively drain the 128-slot bus channel into its bounded queue.
	deps.mu.Lock()
	busCh := deps.subCh
	deps.mu.Unlock()
	const batchSize = 75
	const batches = 2
	const burstCount = batchSize * batches
	for b := range batches {
		for i := range batchSize {
			if _, _, err := deps.PublishEvent(events.Event{
				Type:     "mcp.restarted",
				Severity: "info",
				Title:    fmt.Sprintf("burst-%d", b*batchSize+i),
			}); err != nil {
				t.Fatal(err)
			}
		}
		drainDeadline := time.Now().Add(5 * time.Second)
		for len(busCh) > 0 && time.Now().Before(drainDeadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if remaining := len(busCh); remaining != 0 {
			t.Fatalf("expected runEventRouter to drain bus channel on batch %d while handler blocks, remaining=%d", b, remaining)
		}
	}
	if dropped := deps.dropped.Load(); dropped != 0 {
		t.Fatalf("expected 0 dropped bus events during burst, got %d", dropped)
	}

	// Release slow handler #1 and verify all 1 + burstCount events are processed.
	closeFirst()
	wantTotal := 1 + burstCount
	procDeadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(procDeadline) {
		msgs, err := eng.store.ListMessages("events", 500)
		if err == nil && len(msgs) >= wantTotal {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	msgs, err := eng.store.ListMessages("events", 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != wantTotal {
		t.Fatalf("expected %d logged #events messages, got %d", wantTotal, len(msgs))
	}

	// Trigger a second blocking handler, queue a follow-up, and verify clean exit on cancel.
	if _, _, err := deps.PublishEvent(events.Event{
		Type:     "agent.job",
		Severity: "info",
		Title:    "slow-triage-2",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-secondStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for second slow triage handler")
	}
	for i := range 20 {
		_, _, _ = deps.PublishEvent(events.Event{
			Type:     "mcp.restarted",
			Severity: "info",
			Title:    fmt.Sprintf("tail-%d", i),
		})
	}

	cancelRouter()
	closeSecond()

	waitDone := make(chan struct{})
	go func() {
		eng.wg.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for runEventRouter and worker to exit on ctx cancellation")
	}
}

func TestUnwatchedIdleSettleDoesNotSuppressExplicitWatchSameDigest(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"idle_status": map[string]any{
					"choice":        "terminal_complete",
					"probabilities": map[string]float64{"terminal_complete": 0.95},
				},
			},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Proactive.AgentDebounceSeconds = 30
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	const sid = "office:claude:idle-race-1"
	const lastMsg = "Finished edits; waiting on bg task."

	// 1. Unwatched transition settles first and records unwatched digest key only.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:       501,
		Type:     "agent.transition",
		Severity: "info",
		Source:   "agents",
		Subject:  sid,
		Payload: map[string]any{
			"session_id":     sid,
			"old_state":      "waiting_process",
			"new_state":      "idle",
			"last_assistant": lastMsg,
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	if inbox, _ := eng.store.ListInbox("", 10); len(inbox) != 0 {
		t.Fatalf("expected unwatched transition not to enqueue watch inbox item, got %+v", inbox)
	}

	// 2. Arriving explicit agent.watch with identical digest still triggers wakeup.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:          502,
		Type:        "agent.watch",
		Severity:    "info",
		Source:      "agents",
		Subject:     sid,
		ChannelHint: "general",
		Payload: map[string]any{
			"origin_trusted": true,
			"explicit_watch": true,
			"session_id":     sid,
			"old_state":      "waiting_process",
			"new_state":      "idle",
			"last_assistant": lastMsg,
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(80*time.Second))
	inbox, err := eng.store.ListInbox("", 10)
	if err != nil || len(inbox) != 1 {
		t.Fatalf("expected 1 watch inbox wakeup after unwatched settle, got %d (err=%v)", len(inbox), err)
	}

	// 3. Repeat flap agent.watch with identical digest is deduplicated.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:          503,
		Type:        "agent.watch",
		Severity:    "info",
		Source:      "agents",
		Subject:     sid,
		ChannelHint: "general",
		Payload: map[string]any{
			"origin_trusted": true,
			"explicit_watch": true,
			"session_id":     sid,
			"old_state":      "waiting_process",
			"new_state":      "idle",
			"last_assistant": lastMsg,
		},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(120*time.Second))
	inboxAfter, _ := eng.store.ListInbox("", 10)
	if len(inboxAfter) != 1 {
		t.Fatalf("expected second identical watch flap to be suppressed, got %d inbox items", len(inboxAfter))
	}
}
