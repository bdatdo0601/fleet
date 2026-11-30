package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestProactiveBatchRoutingDebounceBudgetsAndDecision(t *testing.T) {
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

	// After debounce window, flush fires one System-1 batch triage and enqueues one #fleet-ops turn.
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(90*time.Second), false); !flushed {
		t.Fatal("expected batch flush after debounce window")
	}
	if decisionCalls != 1 {
		t.Fatalf("expected 1 System-1 batch decision call, got %d", decisionCalls)
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].ChannelID != "fleet-ops" || inbox[0].Source != "event_batch" {
		t.Fatalf("expected 1 event_batch inbox item in #fleet-ops, got %+v", inbox)
	}

	// Another burst within the same hour (reaching max_wait) hits MaxWakesPerHour=1 and is deferred without calling System-1.
	eng.enqueueProactiveBatch(events.Event{
		ID: 12, Type: "github.ci.failed", Severity: "error", Subject: "github:org/repo#99", Title: "CI failed #99",
	}, t0.Add(2*time.Minute))
	if flushed := eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(15*time.Minute), false); !flushed {
		t.Fatal("expected budget check flush to drain pending batch")
	}
	if decisionCalls != 1 {
		t.Fatalf("expected hourly wake budget to skip extra System-1 call, got calls=%d", decisionCalls)
	}
}

func TestEventsMuteSnoozeAndTopicMatch(t *testing.T) {
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	// Create an ongoing topic mentioning github:org/repo#42 so subject matching resumes it.
	ch, _ := eng.store.GetChannel("fleet-ops")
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
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	// Default scaffold has only comments in HEARTBEAT.md and 0 events -> skips heartbeat (0 tokens).
	if _, _, ok := eng.buildBriefingHeartbeatPrompt(eng.Config(), time.Now()); ok {
		t.Fatal("expected heartbeat skipped when HEARTBEAT.md is comments-only and 0 unread events exist")
	}

	// Publish an event -> heartbeat includes unread digest and advances cursor.
	_, _, _ = deps.PublishEvent(events.Event{
		Type: "github.pr.merged", Severity: "info", Source: "github", Subject: "github:org/repo#15", Title: "PR #15 merged",
	})
	prompt, maxID, ok := eng.buildBriefingHeartbeatPrompt(eng.Config(), time.Now())
	if !ok || maxID != 1 || !strings.Contains(prompt, "Unread Event Digest") || !strings.Contains(prompt, "PR #15 merged") {
		t.Fatalf("unexpected digest prompt: ok=%v maxID=%d prompt=%q", ok, maxID, prompt)
	}
	_ = eng.store.SetMeta(metaKeyDigestCursor, "1")
	if _, _, ok2 := eng.buildBriefingHeartbeatPrompt(eng.Config(), time.Now()); ok2 {
		t.Fatal("expected heartbeat skipped once digest cursor caught up")
	}

	// Verify action-biased instructions are included in system prompt.
	ch, _ := eng.store.GetChannel("general")
	msgs := eng.buildPromptMessages(t.Context(), *ch, nil, nil)
	rawSys, _ := json.Marshal(msgs)
	if len(msgs) == 0 || !strings.Contains(string(rawSys), "Bias to Action") {
		t.Fatalf("expected Bias to Action section in system prompt")
	}
}
