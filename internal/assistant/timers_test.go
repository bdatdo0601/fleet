package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestTimerSchemaMigrationFromLegacyTable(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "legacy-timers.db")
	db, err := registry.OpenSQLite(dbPath, `
		CREATE TABLE assistant_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO assistant_meta(key, value) VALUES ('schema_version', '2');
		CREATE TABLE assistant_channels (
			id TEXT PRIMARY KEY, title TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '', context_epoch INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE assistant_messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT, channel_id TEXT NOT NULL, context_epoch INTEGER NOT NULL DEFAULT 1,
			role TEXT NOT NULL, content TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '',
			prompt_tokens INTEGER NOT NULL DEFAULT 0, cached_tokens INTEGER NOT NULL DEFAULT 0,
			completion_tokens INTEGER NOT NULL DEFAULT 0, cost_usd REAL NOT NULL DEFAULT 0,
			tool_calls_json TEXT NOT NULL DEFAULT '', tool_call_id TEXT NOT NULL DEFAULT '',
			widgets_json TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT '',
			external_id TEXT NOT NULL DEFAULT '', observed INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL
		);
		CREATE TABLE assistant_inbox (
			id INTEGER PRIMARY KEY AUTOINCREMENT, channel_id TEXT NOT NULL, source TEXT NOT NULL,
			dedupe_key TEXT NOT NULL UNIQUE, payload_json TEXT NOT NULL DEFAULT '{}',
			model_override TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'queued',
			error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE assistant_approvals (
			id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, message_id INTEGER NOT NULL DEFAULT 0,
			tool_name TEXT NOT NULL, server_name TEXT NOT NULL DEFAULT '', args_json TEXT NOT NULL DEFAULT '{}',
			summary TEXT NOT NULL DEFAULT '', risk_level TEXT NOT NULL DEFAULT 'write',
			status TEXT NOT NULL DEFAULT 'pending', decision_note TEXT NOT NULL DEFAULT '',
			result_json TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, decided_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE assistant_frontier_grants (
			channel_id TEXT PRIMARY KEY, context_epoch INTEGER NOT NULL, topic_summary TEXT NOT NULL DEFAULT '',
			turns_used INTEGER NOT NULL DEFAULT 0, max_turns INTEGER NOT NULL DEFAULT 5,
			cost_usd REAL NOT NULL DEFAULT 0, max_cost_usd REAL NOT NULL DEFAULT 0.25,
			expires_at TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE assistant_timers (
			id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, name TEXT NOT NULL, prompt TEXT NOT NULL,
			model TEXT NOT NULL DEFAULT '', schedule_kind TEXT NOT NULL, fire_at TEXT NOT NULL DEFAULT '',
			interval_seconds INTEGER NOT NULL DEFAULT 0, cron_expr TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1, last_run_at TEXT NOT NULL DEFAULT '',
			next_run_at TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
	`, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := registry.NowISO()
	if _, err := db.Exec(
		`INSERT INTO assistant_timers(id, channel_id, name, prompt, schedule_kind, cron_expr, enabled, next_run_at, created_at, updated_at)
		 VALUES ('tmr-legacy', 'briefing', 'legacy-cron', 'Run briefing', 'cron', '0 8 * * 1-5', 1, ?, ?, ?)`,
		now, now, now,
	); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore migration failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	got, err := st.GetTimer("tmr-legacy")
	if err != nil || got.Name != "legacy-cron" || got.TopicID != "" || got.MaxRuns != 0 || got.RunCount != 0 || got.ExpiresAt != "" {
		t.Fatalf("unexpected migrated timer: %+v err=%v", got, err)
	}

	top, err := st.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Deploy Check"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := st.UpsertTimer(Timer{
		ChannelID:       "general",
		TopicID:         top.ID,
		Name:            "deploy-poll",
		Prompt:          "Check deploy",
		ScheduleKind:    "interval",
		IntervalSeconds: 60,
		MaxRuns:         5,
		ExpiresAt:       time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("UpsertTimer on migrated DB failed: %v", err)
	}
	if saved.TopicID != top.ID || saved.MaxRuns != 5 || !strings.HasSuffix(saved.ExpiresAt, "+00:00") {
		t.Fatalf("unexpected saved timer: %+v", saved)
	}
}

func TestTimerScheduleAndListTools(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "CI Watch"})
	if err != nil {
		t.Fatal(err)
	}
	otherTop, err := eng.store.CreateTopic(Topic{ChannelID: "fleet-ops", ContextEpoch: 1, Title: "Ops Watch"})
	if err != nil {
		t.Fatal(err)
	}

	tctx := &toolExecContext{ChannelID: "general", TopicID: top.ID, Source: "chat", Config: eng.Config()}

	// Default scope inside a topic binds to active topic, clamps interval <30s to 30s, sets ttl_seconds and max_runs.
	raw, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "t1",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "timer_schedule",
			Arguments: `{"name":"ci-poll","prompt":"Check CI status","interval_seconds":10,"max_runs":4,"ttl_seconds":300}`,
		},
	}, tctx)
	if err != nil {
		t.Fatalf("timer_schedule interval failed: %v", err)
	}
	var pollTimer Timer
	if err := json.Unmarshal([]byte(raw), &pollTimer); err != nil {
		t.Fatalf("decode timer_schedule: %v (%s)", err, raw)
	}
	if pollTimer.TopicID != top.ID || pollTimer.ChannelID != "general" {
		t.Fatalf("expected timer bound to active topic %s in #general, got %+v", top.ID, pollTimer)
	}
	if pollTimer.IntervalSeconds != 30 || pollTimer.MaxRuns != 4 || pollTimer.ExpiresAt == "" {
		t.Fatalf("expected clamped interval=30, max_runs=4, expires_at set; got %+v", pollTimer)
	}

	// delay_seconds creates a one-shot timer.
	rawOnce, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "t2",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "timer_schedule",
			Arguments: `{"name":"ping-later","prompt":"Remind user","delay_seconds":120}`,
		},
	}, tctx)
	if err != nil {
		t.Fatalf("timer_schedule delay_seconds failed: %v", err)
	}
	var onceTimer Timer
	if err := json.Unmarshal([]byte(rawOnce), &onceTimer); err != nil {
		t.Fatal(err)
	}
	if onceTimer.ScheduleKind != "once" || onceTimer.TopicID != top.ID || onceTimer.FireAt == "" {
		t.Fatalf("expected one-shot topic timer, got %+v", onceTimer)
	}

	// scope="channel" overrides active topic binding.
	rawCh, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "t3",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "timer_schedule",
			Arguments: `{"name":"channel-cron","prompt":"Daily summary","scope":"channel","channel_id":"briefing","cron_expr":"0 8 * * 1-5"}`,
		},
	}, tctx)
	if err != nil {
		t.Fatalf("timer_schedule channel scope failed: %v", err)
	}
	var chTimer Timer
	if err := json.Unmarshal([]byte(rawCh), &chTimer); err != nil {
		t.Fatal(err)
	}
	if chTimer.TopicID != "" || chTimer.ChannelID != "briefing" || chTimer.ScheduleKind != "cron" {
		t.Fatalf("expected channel-level cron in #briefing, got %+v", chTimer)
	}

	// Disabled timer in active topic for include_disabled check.
	if _, err := eng.store.UpsertTimer(Timer{
		ChannelID: "general", TopicID: top.ID, Name: "disabled-tmr", Prompt: "Done",
		ScheduleKind: "once", FireAt: time.Now().UTC().Format(time.RFC3339), Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.UpsertTimer(Timer{
		ChannelID: "fleet-ops", TopicID: otherTop.ID, Name: "other-topic-tmr", Prompt: "Other",
		ScheduleKind: "interval", IntervalSeconds: 60, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// timer_list with topic_id="current" returns only enabled timers in active topic.
	listCurRaw, err := eng.executeTool(t.Context(), ToolCall{
		ID: "l1", Type: "function", Function: ToolCallFunction{Name: "timer_list", Arguments: `{"topic_id":"current"}`},
	}, tctx)
	if err != nil {
		t.Fatalf("timer_list current failed: %v", err)
	}
	var curTimers []Timer
	if err := json.Unmarshal([]byte(listCurRaw), &curTimers); err != nil {
		t.Fatal(err)
	}
	if len(curTimers) != 2 {
		t.Fatalf("expected 2 enabled timers in current topic, got %d: %+v", len(curTimers), curTimers)
	}

	// include_disabled=true includes disabled timer.
	listAllCurRaw, err := eng.executeTool(t.Context(), ToolCall{
		ID: "l2", Type: "function", Function: ToolCallFunction{Name: "timer_list", Arguments: `{"topic_id":"current","include_disabled":true}`},
	}, tctx)
	if err != nil {
		t.Fatal(err)
	}
	var allCurTimers []Timer
	_ = json.Unmarshal([]byte(listAllCurRaw), &allCurTimers)
	if len(allCurTimers) != 3 {
		t.Fatalf("expected 3 timers with include_disabled=true, got %d", len(allCurTimers))
	}

	// Error cases.
	for _, tc := range []struct {
		name string
		args string
		ctx  *toolExecContext
	}{
		{name: "invalid RFC3339", args: `{"name":"bad","prompt":"x","fire_at":"not-a-time"}`, ctx: tctx},
		{name: "mismatched channel", args: `{"name":"bad","prompt":"x","topic_id":"` + otherTop.ID + `","channel_id":"general","interval_seconds":60}`, ctx: tctx},
		{name: "untrusted event turn", args: `{"name":"bad","prompt":"x","interval_seconds":60}`, ctx: &toolExecContext{ChannelID: "general", TopicID: top.ID, Source: "event", Config: eng.Config()}},
	} {
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID: "err-" + tc.name, Type: "function", Function: ToolCallFunction{Name: "timer_schedule", Arguments: tc.args},
		}, tc.ctx); err == nil {
			t.Fatalf("expected error for %s, got nil", tc.name)
		}
	}
}

func TestDispatchDueTimersSilentPollMaxRunsExpiryAndTopicBinding(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var replyQueue []string
	var seenPrompts []string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		for _, m := range body.Messages {
			if m.Role == "user" {
				if s, ok := m.Content.(string); ok {
					seenPrompts = append(seenPrompts, s)
				}
			}
		}
		reply := SilentTurnToken
		if len(replyQueue) > 0 {
			reply = replyQueue[0]
			replyQueue = replyQueue[1:]
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		payload, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{
				"delta":         map[string]any{"content": reply},
				"finish_reason": "stop",
			}},
		})
		_, _ = w.Write([]byte("data: " + string(payload) + "\n\ndata: [DONE]\n\n"))
	}))
	defer llmSrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = llmSrv.URL
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Build Check"})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	tmr, err := eng.UpsertTimer(Timer{
		ChannelID:       "general",
		TopicID:         top.ID,
		Name:            "build-poll",
		Prompt:          "Check if build finished",
		ScheduleKind:    "interval",
		IntervalSeconds: 30,
		MaxRuns:         2,
		NextRunAt:       formatTimerUTC(base.Add(-time.Second)),
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Run 1: NO_REPLY keeps topic clean and does not create extra topics.
	mu.Lock()
	replyQueue = []string{SilentTurnToken, "Build #42 succeeded."}
	mu.Unlock()

	eng.dispatchDueTimers(t.Context(), base)
	ev1, err := eng.store.ClaimNextInbox()
	if err != nil || ev1 == nil {
		t.Fatalf("expected queued timer inbox event, got %+v err=%v", ev1, err)
	}
	if ev1.TopicID != top.ID || ev1.Source != "timer" {
		t.Fatalf("expected timer inbox event bound to %s, got %+v", top.ID, ev1)
	}
	if err := eng.processInboxEvent(t.Context(), *ev1); err != nil {
		t.Fatalf("processInboxEvent run 1 failed: %v", err)
	}
	_ = eng.store.FinishInbox(ev1.ID, "done", "")

	msgsAfterSilent, err := eng.store.ListTopicContextMessages("general", 1, top.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgsAfterSilent) != 0 {
		t.Fatalf("expected 0 stored messages after NO_REPLY timer poll, got %+v", msgsAfterSilent)
	}
	topics, _ := eng.store.ListTopics("general", 1, true)
	if len(topics) != 1 {
		t.Fatalf("expected no extra topics created, got %d", len(topics))
	}
	afterRun1, err := eng.store.GetTimer(tmr.ID)
	if err != nil || afterRun1.RunCount != 1 || !afterRun1.Enabled {
		t.Fatalf("expected run_count=1 and enabled=true after run 1, got %+v err=%v", afterRun1, err)
	}

	// Run 2 (final run due to max_runs=2): prompt marks final_run, timer disables, reply lands in bound topic.
	run2Time := base.Add(35 * time.Second)
	eng.dispatchDueTimers(t.Context(), run2Time)
	ev2, err := eng.store.ClaimNextInbox()
	if err != nil || ev2 == nil {
		t.Fatalf("expected run 2 inbox event, got %+v err=%v", ev2, err)
	}
	if err := eng.processInboxEvent(t.Context(), *ev2); err != nil {
		t.Fatalf("processInboxEvent run 2 failed: %v", err)
	}
	_ = eng.store.FinishInbox(ev2.ID, "done", "")

	msgsAfterReply, err := eng.store.ListTopicContextMessages("general", 1, top.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgsAfterReply) != 1 || msgsAfterReply[0].Role != "assistant" || !strings.Contains(msgsAfterReply[0].Content, "Build #42 succeeded.") {
		t.Fatalf("expected assistant reply in bound topic, got %+v", msgsAfterReply)
	}
	afterRun2, err := eng.store.GetTimer(tmr.ID)
	if err != nil || afterRun2.RunCount != 2 || afterRun2.Enabled || afterRun2.NextRunAt != "" {
		t.Fatalf("expected timer disabled after reaching max_runs=2, got %+v err=%v", afterRun2, err)
	}
	mu.Lock()
	if len(seenPrompts) < 2 || !strings.Contains(seenPrompts[1], "final_run=true") {
		t.Fatalf("expected final_run=true in second prompt, got %+v", seenPrompts)
	}
	mu.Unlock()

	// Discord ping check for timer source.
	discCfg := DiscordConfig{PingChannelID: "pings-ch"}
	if !shouldSendDiscordPingForTurn(discCfg, EventsConfig{}, turnOptions{TriggerSource: "timer", TopicID: top.ID}, "Build #42 succeeded.", nil, false, run2Time) {
		t.Fatal("expected shouldSendDiscordPingForTurn to return true for timer source")
	}

	// Expired timer is disabled without enqueueing.
	expTimer, err := eng.UpsertTimer(Timer{
		ChannelID:       "general",
		TopicID:         top.ID,
		Name:            "expired-poll",
		Prompt:          "Check expired",
		ScheduleKind:    "interval",
		IntervalSeconds: 30,
		NextRunAt:       formatTimerUTC(base),
		ExpiresAt:       formatTimerUTC(base.Add(10 * time.Second)),
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.dispatchDueTimers(t.Context(), base.Add(20*time.Second))
	if evNil, _ := eng.store.ClaimNextInbox(); evNil != nil {
		t.Fatalf("expected expired timer not to enqueue, got %+v", evNil)
	}
	gotExp, err := eng.store.GetTimer(expTimer.ID)
	if err != nil || gotExp.Enabled {
		t.Fatalf("expected expired timer to be disabled, got %+v err=%v", gotExp, err)
	}
}

func TestTimerTopicLifecycleIntegration(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	topA, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic A"})
	if err != nil {
		t.Fatal(err)
	}
	topB, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic B"})
	if err != nil {
		t.Fatal(err)
	}

	tmrA, err := eng.UpsertTimer(Timer{
		ChannelID: "general", TopicID: topA.ID, Name: "check-a", Prompt: "Check A",
		ScheduleKind: "interval", IntervalSeconds: 60, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.UpsertTimer(Timer{
		ChannelID: "briefing", Name: "channel-cron", Prompt: "Briefing",
		ScheduleKind: "cron", CronExpr: "0 8 * * 1-5", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Active timer blocks auto-archive and populates TopicView.ActiveTimers.
	if !eng.isTopicBlockedForArchive(topA) {
		t.Fatal("expected active timer to block topic auto-archive")
	}
	views, err := eng.ListChannelTopics("general", false)
	if err != nil {
		t.Fatal(err)
	}
	var viewA *TopicView
	for i := range views {
		if views[i].ID == topA.ID {
			viewA = &views[i]
		}
	}
	if viewA == nil || viewA.ActiveTimers != 1 {
		t.Fatalf("expected TopicView.ActiveTimers=1 for topA, got %+v", viewA)
	}

	// Merging topA into topB transfers topA's timer to topB.
	if _, _, err := eng.MergeTopicsBatch(t.Context(), []string{topA.ID}, topB.ID, ""); err != nil {
		t.Fatalf("MergeTopicsBatch failed: %v", err)
	}
	moved, err := eng.store.GetTimer(tmrA.ID)
	if err != nil || moved.TopicID != topB.ID {
		t.Fatalf("expected timer moved to topB %s, got %+v err=%v", topB.ID, moved, err)
	}

	// Closing topB deletes its timers.
	done := TopicStatusDone
	if _, err := eng.UpdateChannelTopic(t.Context(), topB.ID, TopicPatch{Status: &done}); err != nil {
		t.Fatalf("UpdateChannelTopic done failed: %v", err)
	}
	if _, err := eng.store.GetTimer(tmrA.ID); err == nil {
		t.Fatal("expected timer deleted when bound topic closed")
	}

	// ResetChannelContext deletes topic-bound timers in that channel while preserving channel-level timers.
	topC, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic C"})
	if err != nil {
		t.Fatal(err)
	}
	tmrC, err := eng.UpsertTimer(Timer{
		ChannelID: "general", TopicID: topC.ID, Name: "check-c", Prompt: "Check C",
		ScheduleKind: "interval", IntervalSeconds: 60, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ResetChannel("general", false); err != nil {
		t.Fatalf("ResetChannel failed: %v", err)
	}
	if _, err := eng.store.GetTimer(tmrC.ID); err == nil {
		t.Fatal("expected topic-bound timer deleted on ResetChannel")
	}
	remaining, err := eng.store.ListTimers()
	if err != nil || len(remaining) != 1 || remaining[0].Name != "channel-cron" {
		t.Fatalf("expected channel-level timer preserved after ResetChannel, got %+v err=%v", remaining, err)
	}
}
