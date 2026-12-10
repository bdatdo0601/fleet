package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func installWebhookTestPlugin(t *testing.T, stateDir, name, webhookURL string, subscribes []string) {
	t.Helper()
	srcDir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	subsJSON, _ := json.Marshal(subscribes)
	manifest := `{
  "name": "` + name + `",
  "version": "1.0.0",
  "events": {
    "emits_prefix": "bigboi.",
    "subscribes": ` + string(subsJSON) + `,
    "webhook": "` + webhookURL + `"
  }
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateDir, srcDir); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
}

func TestPluginWebhookDispatcherCursorRetryAndSelfEchoGuard(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	bus, err := events.Open(filepath.Join(stateDir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	var mu sync.Mutex
	var received []events.Event
	var failFirst atomic.Bool
	failFirst.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failFirst.Load() {
			http.Error(w, "temporary unavailable", http.StatusServiceUnavailable)
			return
		}
		var ev events.Event
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, ev)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	installWebhookTestPlugin(t, stateDir, "big-boi", srv.URL, []string{"github.*", "bigboi.*"})

	// 1. Self-echo events (from plugin:big-boi) must be skipped and never delivered.
	echo1, _, err := bus.Publish(events.Event{
		Type:      "bigboi.post.published",
		Source:    "plugin:big-boi",
		DedupeKey: "echo-1",
		Title:     "Self emitted",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 2. Non-subscribed event must be skipped and cursor must advance past it.
	_, _, err = bus.Publish(events.Event{
		Type:      "slack.message",
		Source:    "slack:socket:work",
		DedupeKey: "skip-1",
		Title:     "Slack msg",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 3. Subscribed external event should retry until healthy, then persist cursor.
	wantEv, _, err := bus.Publish(events.Event{
		Type:      "github.pr.merged",
		Source:    "github:webhook",
		DedupeKey: "gh-1",
		Title:     "Merged PR #1",
		Payload:   map[string]any{"repo": "bdatdo0601/big-boi", "repo_private": false},
	})
	if err != nil {
		t.Fatal(err)
	}

	disp := NewPluginWebhookDispatcher(bus, stateDir, srv.Client())
	now := time.Now()
	disp.nowFn = func() time.Time { return now }

	// First dispatch: skips echo1 & slack, fails on wantEv, so cursor stays at echo1+1 (the slack event ID) < wantEv.ID.
	disp.DispatchPending(t.Context())

	cur, ok, err := bus.GetWebhookCursor("big-boi")
	if err != nil || !ok || cur >= wantEv.ID || cur < echo1.ID {
		t.Fatalf("expected cursor paused before failed event %d (>=%d), got cur=%d ok=%v err=%v", wantEv.ID, echo1.ID, cur, ok, err)
	}

	// Still in backoff window -> skipped.
	failFirst.Store(false)
	disp.DispatchPending(t.Context())
	mu.Lock()
	if len(received) != 0 {
		t.Fatalf("expected backoff to defer retry, got %+v", received)
	}
	mu.Unlock()

	// Advance clock past backoff -> delivers wantEv and advances cursor.
	now = now.Add(10 * time.Second)
	disp.DispatchPending(t.Context())

	mu.Lock()
	if len(received) != 1 || received[0].ID != wantEv.ID {
		t.Fatalf("expected only wantEv delivered, got %+v", received)
	}
	mu.Unlock()

	cur2, _, err := bus.GetWebhookCursor("big-boi")
	if err != nil || cur2 != wantEv.ID {
		t.Fatalf("expected cursor advanced to %d, got %d err=%v", wantEv.ID, cur2, err)
	}

	// Re-running with new dispatcher instance must not re-deliver wantEv, and should deliver new assistant bigboi.* event.
	disp2 := NewPluginWebhookDispatcher(bus, stateDir, srv.Client())
	asstEv, _, err := bus.Publish(events.Event{
		Type:      "bigboi.thought.posted",
		Source:    "assistant",
		DedupeKey: "asst-1",
		Title:     "Assistant thought",
	})
	if err != nil {
		t.Fatal(err)
	}
	disp2.DispatchPending(t.Context())

	mu.Lock()
	if len(received) != 2 || received[1].ID != asstEv.ID {
		t.Fatalf("expected second delivery %d, got %+v", asstEv.ID, received)
	}
	mu.Unlock()
}

func TestPluginWebhookDeliversPluginPullEventsWithoutSelfEchoDrop(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	bus, err := events.Open(filepath.Join(stateDir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	var mu sync.Mutex
	var received []events.Event
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev events.Event
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, ev)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	installWebhookTestPlugin(t, stateDir, "big-boi", srv.URL, []string{"*"})

	pulledEv := events.Event{
		Type:      "bluesky.post",
		Source:    "bluesky",
		DedupeKey: "gen:bsky-1",
		Title:     "Hello Bluesky",
		Payload: map[string]any{
			"pull_plugin": "big-boi",
			"pull_source": "bluesky",
		},
	}
	if IsSelfEchoForPlugin("big-boi", pulledEv) {
		t.Fatalf("expected IsSelfEchoForPlugin to return false for plugin_pull event")
	}

	publishedPull, _, err := bus.Publish(pulledEv)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := bus.Publish(events.Event{
		Type:      "bigboi.post.published",
		Source:    "bluesky",
		DedupeKey: "echo-payload-1",
		Title:     "Self echo via payload",
		Payload:   map[string]any{"origin_plugin": "big-boi"},
	}); err != nil {
		t.Fatal(err)
	}

	disp := NewPluginWebhookDispatcher(bus, stateDir, srv.Client())
	disp.DispatchPending(t.Context())

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 1 || received[0].ID != publishedPull.ID {
		t.Fatalf("expected only pulled event delivered to big-boi webhook, got %+v", received)
	}
}

func TestPluginWebhookStreamProjectionCoalesceAndReplay(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	bus, err := events.Open(filepath.Join(stateDir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	var mu sync.Mutex
	var envelopes []StreamWebhookPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var env StreamWebhookPayload
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		envelopes = append(envelopes, env)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	srcDir := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "events": {
    "emits_prefix": "bigboi.",
    "subscribes": ["*"],
    "webhook": "` + srv.URL + `",
    "stream": {
      "exclude_private": true,
      "sources": ["github.*", "bluesky.*"],
      "aggregate": { "window_seconds": 300, "max_bullets": 5 },
      "rules": [
        {
          "id": "rule-pr-digest",
          "name": "PR Merges",
          "action": "allow",
          "priority": 60,
          "expr": "type == \"github.pr.merged\" && !repo_private",
          "aggregate": true,
          "group_by": "repo"
        },
        {
          "id": "rule-bsky",
          "name": "Bluesky",
          "action": "allow",
          "priority": 50,
          "expr": "type == \"bluesky.post\""
        }
      ]
    }
  }
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateDir, srcDir); err != nil {
		t.Fatalf("install plugin: %v", err)
	}

	_, _, _ = bus.Publish(events.Event{
		Type:      "agent.transition",
		Source:    "agents",
		DedupeKey: "agent-1",
		Title:     "Should be filtered out",
	})
	_, _, _ = bus.Publish(events.Event{
		Type:      "bluesky.post",
		Source:    "bluesky",
		DedupeKey: "bsky-1",
		Title:     "Hello world",
	})
	_, _, _ = bus.Publish(events.Event{
		Type:      "github.pr.merged",
		Source:    "github:webhook",
		DedupeKey: "pr-1",
		Title:     "PR #1 merged (bdatdo0601/big-boi)",
		Summary:   "feat: first update",
		Payload:   map[string]any{"repo": "bdatdo0601/big-boi", "repo_private": false},
	})
	_, _, _ = bus.Publish(events.Event{
		Type:      "github.pr.merged",
		Source:    "github:webhook",
		DedupeKey: "pr-2",
		Title:     "PR #2 merged (bdatdo0601/big-boi)",
		Summary:   "feat: second update",
		Payload:   map[string]any{"repo": "bdatdo0601/big-boi", "repo_private": false},
	})

	disp := NewPluginWebhookDispatcher(bus, stateDir, srv.Client())
	disp.DispatchPending(t.Context())

	mu.Lock()
	gotCount := len(envelopes)
	mu.Unlock()
	if gotCount != 4 {
		// Expected: bsky upsert, pr-1 upsert, delete pr-1 when switching to agg id, agg upsert.
		t.Fatalf("expected 4 stream webhook deliveries (bsky upsert, pr1 upsert, delete pr1, agg upsert), got %d: %+v", gotCount, envelopes)
	}

	// Now mute bluesky and replay -> expects delete for bsky item.
	override := events.PluginStreamConfig{
		ExcludePrivate: func() *bool { b := true; return &b }(),
		Sources:        []string{"github.*", "bluesky.*"},
		Rules: []events.PluginStreamRule{
			{
				ID:        "rule-pr-digest",
				Name:      "PR Merges",
				Action:    events.StreamActionAllow,
				Priority:  60,
				Expr:      `type == "github.pr.merged" && !repo_private`,
				Aggregate: true,
				GroupBy:   "repo",
			},
		},
	}
	if err := bus.SetPluginStreamConfig("big-boi", override); err != nil {
		t.Fatalf("SetPluginStreamConfig: %v", err)
	}
	summary, err := disp.ReplayPluginStream(t.Context(), "big-boi", nil)
	if err != nil {
		t.Fatalf("ReplayPluginStream: %v", err)
	}
	if summary.Deleted != 1 || summary.Projected != 1 {
		t.Fatalf("expected 1 deleted (bluesky) and 1 projected (PR digest), got %+v", summary)
	}
}
