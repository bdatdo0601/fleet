package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

func openInboxTestEngine(t *testing.T, deps FleetDeps) *Engine {
	t.Helper()
	dir := t.TempDir()
	eng, err := Open(
		filepath.Join(dir, "assistant.db"),
		filepath.Join(dir, "assistant.json"),
		filepath.Join(dir, "vault"),
		deps,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

func TestVerifyWebhookSignatureAndNormalize(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0).UTC()

	t.Run("built-in github source rejected when unclaimed by plugin", func(t *testing.T) {
		body := []byte(`{"action":"opened"}`)
		sig := "sha256=" + hmacSHA256Hex("gh-secret", body)
		headers := map[string]string{
			"source":              "github",
			"x-github-event":      "pull_request",
			"x-github-delivery":   "deliv-1",
			"x-hub-signature-256": sig,
		}
		if err := verifyWebhookSignature("github", body, headers, InboxSourceConfig{}, "gh-secret", now); err == nil {
			t.Fatal("expected built-in github webhook verification to be rejected")
		}
		if _, _, err := normalizeInboxWebhook("github", body, headers, ""); err == nil {
			t.Fatal("expected built-in github webhook normalization to be rejected")
		}
	})

	t.Run("plugin_webhook accepts x-hub-signature-256", func(t *testing.T) {
		body := []byte(`{"action":"opened","pull_request":{"number":42}}`)
		sig := "sha256=" + hmacSHA256Hex("gh-secret", body)
		headers := map[string]string{"x-hub-signature-256": sig}
		if err := verifyWebhookSignature("plugin_webhook", body, headers, InboxSourceConfig{}, "gh-secret", now); err != nil {
			t.Fatalf("expected valid plugin_webhook x-hub-signature-256, got %v", err)
		}
		if err := verifyWebhookSignature("plugin_webhook", body, map[string]string{"x-hub-signature-256": "sha256=deadbeef"}, InboxSourceConfig{}, "gh-secret", now); err == nil {
			t.Fatal("expected signature mismatch error")
		}
	})

	t.Run("generic unsigned policy and hmac", func(t *testing.T) {
		body := []byte(`{"event":"deploy.finished","severity":"warn","subject":"svc:api","title":"Deploy done"}`)
		if err := verifyWebhookSignature("generic", body, nil, InboxSourceConfig{}, "", now); err == nil {
			t.Fatal("expected unsigned webhook rejected when allow_unsigned=false")
		}
		if err := verifyWebhookSignature("generic", body, nil, InboxSourceConfig{AllowUnsigned: true}, "", now); err != nil {
			t.Fatalf("expected unsigned allowed when allow_unsigned=true, got %v", err)
		}
		sig := "sha256=" + hmacSHA256Hex("gen-secret", body)
		headers := map[string]string{
			"x-fleet-signature": sig,
			"x-fleet-source":    "sentry",
		}
		if err := verifyWebhookSignature("generic", body, headers, InboxSourceConfig{}, "gen-secret", now); err != nil {
			t.Fatalf("expected valid generic sig, got %v", err)
		}
		ev, keep, err := normalizeInboxWebhook("generic", body, headers, "")
		if err != nil || !keep || ev.Source != "generic:sentry" || ev.Type != "deploy.finished" {
			t.Fatalf("unexpected generic event: keep=%v err=%v ev=%+v", keep, err, ev)
		}
	})
}

func TestSQSPollSigV4AndDelete(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	var mu sync.Mutex
	var targets []string
	var deletedHandles []string
	var authHeaders []string

	ghBody := `{"action":"opened","pull_request":{"number":12,"title":"Test SQS","html_url":"https://github.com/a/b/pull/12"},"repository":{"full_name":"a/b"},"sender":{"login":"dev"}}`
	ghSig := "sha256=" + hmacSHA256Hex("gh-sec", []byte(ghBody))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		targets = append(targets, r.Header.Get("X-Amz-Target"))
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mu.Unlock()

		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch r.Header.Get("X-Amz-Target") {
		case "AmazonSQS.ReceiveMessage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Messages": []map[string]any{
					{
						"MessageId":     "msg-1",
						"ReceiptHandle": "rh-1",
						"Body":          ghBody,
						"MessageAttributes": map[string]any{
							"source":              map[string]any{"DataType": "String", "StringValue": "github"},
							"x-github-event":      map[string]any{"DataType": "String", "StringValue": "v:pull_request"},
							"x-github-delivery":   map[string]any{"DataType": "String", "StringValue": "v:d-100"},
							"x-hub-signature-256": map[string]any{"DataType": "String", "StringValue": "v:" + ghSig},
						},
					},
					{
						"MessageId":     "msg-bad",
						"ReceiptHandle": "rh-bad",
						"Body":          ghBody,
						"MessageAttributes": map[string]any{
							"source":              map[string]any{"DataType": "String", "StringValue": "github"},
							"x-github-event":      map[string]any{"DataType": "String", "StringValue": "v:pull_request"},
							"x-hub-signature-256": map[string]any{"DataType": "String", "StringValue": "v:sha256=bad"},
						},
					},
				},
			})
		case "AmazonSQS.DeleteMessage":
			mu.Lock()
			deletedHandles = append(deletedHandles, strVal(req["ReceiptHandle"]))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.Error(w, "unexpected target", http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	eng.inboxHTTP = srv.Client()

	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		switch ref {
		case "op://Fleet-Agent/AWS/ak":
			return "AKIAIOSFODNN7EXAMPLE", nil
		case "op://Fleet-Agent/AWS/sk":
			return "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", nil
		case "op://Fleet-Agent/GitHub/sec":
			return "gh-sec", nil
		default:
			return "", fmt.Errorf("unknown ref %s", ref)
		}
	})

	var forwardedMu sync.Mutex
	var forwardedBodies []string
	var forwardedEventHdr string
	var forwardedDeliveryHdr string
	var forwardedSigHdr string
	pluginSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		forwardedMu.Lock()
		forwardedBodies = append(forwardedBodies, string(b))
		forwardedEventHdr = r.Header.Get("X-GitHub-Event")
		forwardedDeliveryHdr = r.Header.Get("X-GitHub-Delivery")
		forwardedSigHdr = r.Header.Get("X-Hub-Signature-256")
		forwardedMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer pluginSrv.Close()

	inCfg := EventInboxConfig{
		Enabled:           true,
		SQSQueueURL:       srv.URL + "/123456789012/fleet-inbox-events",
		AWSRegion:         "us-east-2",
		AWSAccessKeyOPRef: "op://Fleet-Agent/AWS/ak",
		AWSSecretKeyOPRef: "op://Fleet-Agent/AWS/sk",
		PollWaitSeconds:   1,
		Sources: map[string]InboxSourceConfig{
			"github": {
				Kind:               "plugin_webhook",
				PluginName:         "big-boi",
				WebhookSecretOPRef: "op://Fleet-Agent/GitHub/sec",
				ForwardURL:         pluginSrv.URL + "/internal/push/github",
				ForwardOnly:        true,
			},
		},
	}

	if err := eng.pollSQSOnce(t.Context(), inCfg); err != nil {
		t.Fatalf("pollSQSOnce failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(targets) != 3 || targets[0] != "AmazonSQS.ReceiveMessage" {
		t.Fatalf("expected ReceiveMessage + 2 DeleteMessage calls, got %v", targets)
	}
	if !strings.Contains(authHeaders[0], "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/") || !strings.Contains(authHeaders[0], "/us-east-2/sqs/aws4_request") {
		t.Fatalf("unexpected SigV4 Authorization header: %q", authHeaders[0])
	}
	if len(deletedHandles) != 2 || deletedHandles[0] != "rh-1" || deletedHandles[1] != "rh-bad" {
		t.Fatalf("expected both valid and invalid-sig messages deleted, got %v", deletedHandles)
	}
	forwardedMu.Lock()
	defer forwardedMu.Unlock()
	if len(forwardedBodies) != 1 || forwardedBodies[0] != ghBody {
		t.Fatalf("expected 1 forwarded GitHub body, got %v", forwardedBodies)
	}
	if forwardedEventHdr != "pull_request" || forwardedDeliveryHdr != "d-100" || forwardedSigHdr != ghSig {
		t.Fatalf("expected GitHub headers forwarded, got event=%q delivery=%q sig=%q", forwardedEventHdr, forwardedDeliveryHdr, forwardedSigHdr)
	}
	if len(deps.events) != 0 {
		t.Fatalf("expected 0 duplicate Fleet events published when forward_only=true, got %+v", deps.events)
	}
	st := eng.InboxStatus()
	if st.ReceivedCount != 1 || st.DroppedCount != 1 {
		t.Fatalf("expected received=1 dropped=1, got %+v", st)
	}
}

func TestForwardOnlyDelegatesVerificationWhenSecretOmitted(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	ghBody := `{"action":"closed","pull_request":{"number":99,"merged":true,"title":"Delegate sig"},"repository":{"full_name":"a/b"}}`
	ghSig := "sha256=" + hmacSHA256Hex("plugin-only-secret", []byte(ghBody))

	var mu sync.Mutex
	var bodies []string
	var eventHdr, deliveryHdr, sigHdr string
	pluginSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		eventHdr = r.Header.Get("X-GitHub-Event")
		deliveryHdr = r.Header.Get("X-GitHub-Delivery")
		sigHdr = r.Header.Get("X-Hub-Signature-256")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer pluginSrv.Close()

	cfg := EventInboxConfig{
		Sources: map[string]InboxSourceConfig{
			"github": {
				Kind:        "plugin_webhook",
				PluginName:  "big-boi",
				ForwardURL:  pluginSrv.URL + "/internal/webhooks/github",
				ForwardOnly: true,
			},
		},
	}

	ok := eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
		MessageID: "msg-fwd",
		Body:      ghBody,
		MessageAttributes: map[string]sqsMessageAttr{
			"source":              {DataType: "String", StringValue: "github"},
			"x-github-event":      {DataType: "String", StringValue: "v:pull_request"},
			"x-github-delivery":   {DataType: "String", StringValue: "v:d-999"},
			"x-hub-signature-256": {DataType: "String", StringValue: "v:" + ghSig},
		},
	})
	if !ok {
		t.Fatal("expected forward_only message without WebhookSecretOPRef to forward instead of dropping")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 || bodies[0] != ghBody {
		t.Fatalf("expected 1 forwarded body, got %v", bodies)
	}
	if eventHdr != "pull_request" || deliveryHdr != "d-999" || sigHdr != ghSig {
		t.Fatalf("expected GitHub headers forwarded, got event=%q delivery=%q sig=%q", eventHdr, deliveryHdr, sigHdr)
	}
	if len(deps.events) != 0 {
		t.Fatalf("expected 0 duplicate Fleet events published, got %+v", deps.events)
	}
	st := eng.InboxStatus()
	if st.ReceivedCount != 1 || st.DroppedCount != 0 {
		t.Fatalf("expected received=1 dropped=0, got %+v", st)
	}
}

func TestLegacyGitHubInboxConfigStrippedOnNormalize(t *testing.T) {
	t.Parallel()
	norm := normalizeEventInboxConfig(EventInboxConfig{
		Sources: map[string]InboxSourceConfig{
			"github":  {WebhookSecretOPRef: "op://Vault/GH/sec"},
			"generic": {AllowUnsigned: true},
		},
		PullSources: []PullSourceConfig{
			{Name: "gh-notif", Kind: "github_notifications"},
			{Name: "rss-feed", Kind: "rss", URL: "https://example.com/rss"},
		},
	})
	if _, exists := norm.Sources["github"]; exists {
		t.Fatalf("expected legacy built-in github source stripped, got %+v", norm.Sources)
	}
	if _, exists := norm.Sources["generic"]; !exists {
		t.Fatalf("expected generic source kept, got %+v", norm.Sources)
	}
	if len(norm.PullSources) != 1 || norm.PullSources[0].Name != "rss-feed" {
		t.Fatalf("expected legacy github_notifications stripped, got %+v", norm.PullSources)
	}

	// Plugin-owned github webhook (kind=plugin_webhook) is preserved, and forward_only without forward_url is rejected.
	pluginOwned := normalizeEventInboxConfig(EventInboxConfig{
		Sources: map[string]InboxSourceConfig{
			"github": {Kind: "plugin_webhook", PluginName: "big-boi", ForwardURL: "http://127.0.0.1:7810/push/github", ForwardOnly: true},
		},
	})
	if src, ok := pluginOwned.Sources["github"]; !ok || !src.ForwardOnly {
		t.Fatalf("expected plugin_webhook github source preserved, got %+v", pluginOwned.Sources)
	}
	if err := validateEventInboxConfig(EventInboxConfig{
		Sources: map[string]InboxSourceConfig{
			"github": {Kind: "plugin_webhook", ForwardOnly: true},
		},
	}); err == nil {
		t.Fatal("expected forward_only without forward_url rejected")
	}
}

func TestEventsConfigValidationAndPreservation(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	cfg := eng.Config()
	cfg.Events.Inbox = EventInboxConfig{
		Enabled:           true,
		SQSQueueURL:       "https://sqs.us-east-2.amazonaws.com/123456789012/fleet-inbox-events",
		AWSRegion:         "us-east-2",
		AWSAccessKeyOPRef: "op://Fleet-Agent/AWS/ak",
		AWSSecretKeyOPRef: "op://Fleet-Agent/AWS/sk",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatalf("expected valid inbox config, got %v", err)
	}

	// Simulate partial Settings save updating only quiet hours while leaving inbox zero.
	partial := eng.Config()
	partial.Events = EventsConfig{
		QuietHoursStart: "22:00",
		QuietHoursEnd:   "06:30",
	}
	view, err := eng.UpdateConfig(partial, false)
	if err != nil {
		t.Fatalf("partial update failed: %v", err)
	}
	if !view.Events.Inbox.Enabled || view.Events.Inbox.SQSQueueURL == "" {
		t.Fatalf("expected inbox config preserved across partial events update, got %+v", view.Events.Inbox)
	}

	bad := eng.Config()
	bad.Events.Inbox.SQSQueueURL = "http://example.com/not-https"
	if _, err := eng.UpdateConfig(bad, false); err == nil {
		t.Fatal("expected non-https non-local sqs_queue_url rejected")
	}
}

func TestPluginOwnedPushAndPullSources(t *testing.T) {
	t.Parallel()
	stateRoot := t.TempDir()

	var mu sync.Mutex
	var forwardedBodies []string
	var pullCursors []string
	pullCalls := 0

	pluginSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/push/my-hook":
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			forwardedBodies = append(forwardedBodies, string(b))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case "/internal/pull/bluesky":
			mu.Lock()
			pullCalls++
			pullCursors = append(pullCursors, r.URL.Query().Get("cursor"))
			callNum := pullCalls
			mu.Unlock()
			if callNum == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"cursor": "cur-1",
					"events": []map[string]any{
						{
							"type":    "bigboi.thought.posted",
							"title":   "Hello Bluesky",
							"summary": "First skeet",
							"id":      "bsky-1",
						},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotModified)
		default:
			http.NotFound(w, r)
		}
	}))
	defer pluginSrv.Close()

	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Go Blog</title>
<item><title>Go 1.27</title><link>https://go.dev/blog/go127</link><guid>go127</guid><description>&lt;p&gt;Release notes&lt;/p&gt;</description></item>
</channel></rss>`)
	}))
	defer rssSrv.Close()

	pluginSrc := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(pluginSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "events": {
    "emits_prefix": "bigboi.",
    "push_sources": [
      {
        "name": "my-hook",
        "kind": "plugin_webhook",
        "allow_unsigned": true,
        "forward_url": "` + pluginSrv.URL + `/internal/push/my-hook",
        "default_channel": "work"
      }
    ],
    "pull_sources": [
      {
        "name": "bluesky",
        "kind": "plugin_pull",
        "interval_minutes": 15,
        "url": "` + pluginSrv.URL + `/internal/pull/bluesky"
      },
      {
        "name": "go-rss",
        "kind": "rss",
        "interval_minutes": 30,
        "url": "` + rssSrv.URL + `/feed.xml"
      },
      {
        "name": "weekly-digest",
        "kind": "assistant",
        "interval_minutes": 60,
        "default_channel": "general",
        "prompt": "Check pending big-boi events."
      }
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(pluginSrc, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateRoot, pluginSrc); err != nil {
		t.Fatal(err)
	}

	deps := &fakeDeps{}
	eng, err := Open(
		filepath.Join(stateRoot, "assistant.db"),
		filepath.Join(stateRoot, "assistant.json"),
		filepath.Join(stateRoot, "vault"),
		deps,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.inboxHTTP = pluginSrv.Client()

	st := eng.InboxStatus()
	if !slices.Contains(st.Sources, "my-hook") || !slices.Contains(st.PullSources, "bluesky") || !slices.Contains(st.PullSources, "go-rss") || !slices.Contains(st.PullSources, "weekly-digest") {
		t.Fatalf("expected plugin-owned sources in InboxStatus, got %+v", st)
	}

	// Test plugin_webhook push_source via generic SQS attribute routing + loopback forward.
	ok := eng.processInboxSQSMessage(t.Context(), eng.EffectiveInboxConfig(), sqsMessage{
		MessageID:     "m-push-1",
		ReceiptHandle: "rh-push-1",
		Body:          `{"event":"bigboi.custom","title":"Push hook test"}`,
		MessageAttributes: map[string]sqsMessageAttr{
			"source":         {DataType: "String", StringValue: "generic"},
			"x-fleet-source": {DataType: "String", StringValue: "v:my-hook"},
		},
	})
	if !ok {
		t.Fatal("expected plugin_webhook SQS message to succeed")
	}
	mu.Lock()
	if len(forwardedBodies) != 1 || !strings.Contains(forwardedBodies[0], "Push hook test") {
		t.Fatalf("expected forwarded payload to plugin, got %+v", forwardedBodies)
	}
	mu.Unlock()

	// Test all 3 plugin pull_sources (plugin_pull, rss, assistant).
	now := time.Now().UTC()
	eng.runPullSources(t.Context(), eng.EffectiveInboxConfig(), now)

	// Poll again after 20 minutes to verify cursor is passed to plugin_pull.
	eng.runPullSources(t.Context(), eng.EffectiveInboxConfig(), now.Add(20*time.Minute))

	mu.Lock()
	if len(pullCursors) != 2 || pullCursors[0] != "" || pullCursors[1] != "cur-1" {
		t.Fatalf("unexpected plugin_pull cursors: %+v", pullCursors)
	}
	mu.Unlock()

	var sawPush, sawBsky, sawRSS bool
	for _, ev := range deps.events {
		switch {
		case ev.Source == "plugin:big-boi" && ev.Title == "Push hook test":
			sawPush = true
		case ev.Source == "pull:bluesky" && ev.Title == "Hello Bluesky":
			if ev.Payload["pull_plugin"] != "big-boi" || ev.Payload["pull_source"] != "bluesky" {
				t.Fatalf("expected pull_plugin and pull_source metadata on pulled event, got %+v", ev.Payload)
			}
			if _, hasOrigin := ev.Payload["origin_plugin"]; hasOrigin {
				t.Fatalf("plugin_pull must not set origin_plugin (would trigger self-echo guard), got %+v", ev.Payload)
			}
			sawBsky = true
		case ev.Type == "rss.item" && ev.Title == "Go 1.27":
			sawRSS = true
		}
	}
	if !sawPush || !sawBsky || !sawRSS {
		t.Fatalf("missing expected events (push=%v bsky=%v rss=%v): %+v", sawPush, sawBsky, sawRSS, deps.events)
	}

	inboxItems, err := eng.store.ListInbox("", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(inboxItems) != 1 || !strings.Contains(inboxItems[0].PayloadJSON, "Check pending big-boi events.") {
		t.Fatalf("expected assistant pull_source to enqueue inbox item, got %+v", inboxItems)
	}
	scheds := eng.buildBuiltinSchedules(eng.Config(), now)
	if !slices.ContainsFunc(scheds, func(s BuiltinSchedule) bool { return s.ID == "builtin:pull:bluesky" }) {
		t.Fatalf("expected builtin:pull:bluesky in schedules, got %+v", scheds)
	}
}

func TestPluginPullItemsEnvelopeAndAliases(t *testing.T) {
	t.Parallel()
	var pullCalls int
	var lastCursor string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pullCalls++
		lastCursor = r.URL.Query().Get("cursor")
		w.Header().Set("Content-Type", "application/json")
		if pullCalls == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cursor": "cur-items-1",
				"items": []map[string]any{
					{
						"external_id": "at://did:plc:1/post/1",
						"event_type":  "bluesky.post",
						"source":      "bluesky",
						"title":       "My Bluesky post",
						"body":        "Full post body",
					},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	stateRoot := t.TempDir()
	pluginSrc := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(pluginSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "events": {
    "emits_prefix": "bigboi.",
    "pull_sources": [
      {
        "name": "bluesky",
        "kind": "plugin_pull",
        "interval_minutes": 5,
        "url": "` + srv.URL + `/internal/pull/bluesky"
      }
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(pluginSrc, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateRoot, pluginSrc); err != nil {
		t.Fatal(err)
	}

	deps := &fakeDeps{}
	eng, err := Open(
		filepath.Join(stateRoot, "assistant.db"),
		filepath.Join(stateRoot, "assistant.json"),
		filepath.Join(stateRoot, "vault"),
		deps,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.inboxHTTP = srv.Client()

	now := time.Now().UTC()
	eng.runPullSources(t.Context(), eng.EffectiveInboxConfig(), now)
	eng.runPullSources(t.Context(), eng.EffectiveInboxConfig(), now.Add(10*time.Minute))

	if lastCursor != "cur-items-1" {
		t.Fatalf("expected second poll cursor cur-items-1, got %q", lastCursor)
	}
	if len(deps.events) != 1 {
		t.Fatalf("expected 1 normalized event, got %+v", deps.events)
	}
	ev := deps.events[0]
	if ev.Type != "bluesky.post" || ev.Source != "pull:bluesky" || ev.Summary != "Full post body" || ev.DedupeKey != "gen:at://did:plc:1/post/1" {
		t.Fatalf("unexpected pulled event fields: %+v", ev)
	}
}

func TestPullSourceFailureSurfacesInInboxStatusAndTrigger(t *testing.T) {
	t.Parallel()
	var failMode atomic.Bool
	failMode.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failMode.Load() {
			http.Error(w, "bluesky API HTTP 400: invalid actor", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cursor":"cur-ok","events":[{"type":"bluesky.post","source":"bluesky","dedupe_key":"ok-1","title":"Recovered post","summary":"Recovered post"}]}`))
	}))
	defer srv.Close()

	stateRoot := t.TempDir()
	pluginSrc := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(pluginSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "events": {
    "pull_sources": [
      {
        "name": "bluesky",
        "kind": "plugin_pull",
        "interval_minutes": 15,
        "url": "` + srv.URL + `/internal/pull/bluesky"
      }
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(pluginSrc, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateRoot, pluginSrc); err != nil {
		t.Fatal(err)
	}

	deps := &fakeDeps{}
	eng, err := Open(
		filepath.Join(stateRoot, "assistant.db"),
		filepath.Join(stateRoot, "assistant.json"),
		filepath.Join(stateRoot, "vault"),
		deps,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.inboxHTTP = srv.Client()

	eng.runPullSources(t.Context(), eng.EffectiveInboxConfig(), time.Now().UTC())
	st := eng.InboxStatus()
	if len(st.PullStatuses) != 1 || st.PullStatuses[0].LastError == "" {
		t.Fatalf("expected recorded LastError on PullStatuses, got %+v", st.PullStatuses)
	}

	// Fix upstream and trigger immediately before the 15-minute interval expires.
	failMode.Store(false)
	pullSt, trigErr := eng.TriggerPullSource(t.Context(), "bluesky")
	if trigErr != nil {
		t.Fatalf("expected TriggerPullSource to succeed, got err=%v", trigErr)
	}
	if pullSt.LastError != "" || pullSt.LastItemCount != 1 || pullSt.Cursor != "cur-ok" {
		t.Fatalf("expected cleared error and 1 item on TriggerPullSource, got %+v", pullSt)
	}
}

func TestSQSURLValidationAndBatchFailureBackoff(t *testing.T) {
	t.Parallel()
	for _, badURL := range []string{
		"http://127.0.0.1:8080/123456789012/fleet-inbox",
		"http://sqs.us-east-1.amazonaws.com/123456789012/fleet-inbox",
		"https://evil.example.com/123456789012/fleet-inbox",
		"https://sqs.us-east-1.amazonaws.com.evil.com/123456789012/fleet-inbox",
	} {
		if err := validateInboxQueueURL(badURL); err == nil {
			t.Fatalf("expected validateInboxQueueURL(%q) rejected", badURL)
		}
	}
	for _, goodURL := range []string{
		"https://sqs.us-east-1.amazonaws.com/123456789012/fleet-inbox",
		"https://sqs.us-west-2.api.aws/123456789012/fleet-inbox",
	} {
		if err := validateInboxQueueURL(goodURL); err != nil {
			t.Fatalf("expected validateInboxQueueURL(%q) valid, got %v", goodURL, err)
		}
	}

	var deleted atomic.Int32
	sqsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := r.Header.Get("X-Amz-Target")
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		switch target {
		case "AmazonSQS.ReceiveMessage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Messages": []map[string]any{
					{
						"MessageId":     "m-fail-1",
						"ReceiptHandle": "rh-fail-1",
						"Body":          `{"bad":true}`,
						"MessageAttributes": map[string]any{
							"source": map[string]any{"DataType": "String", "StringValue": "github"},
						},
					},
				},
			})
		case "AmazonSQS.DeleteMessage":
			deleted.Add(1)
			_, _ = w.Write([]byte("{}"))
		}
	}))
	defer sqsSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		switch ref {
		case "op://Fleet-Agent/AWS/ak":
			return "AKIAIOSFODNN7EXAMPLE", nil
		case "op://Fleet-Agent/AWS/sk":
			return "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", nil
		default:
			return "", fmt.Errorf("missing secret %s", ref)
		}
	})
	eng.inboxHTTP = sqsSrv.Client()
	inCfg := EventInboxConfig{
		Enabled:           true,
		SQSQueueURL:       sqsSrv.URL + "/123456789012/q",
		AWSRegion:         "us-east-1",
		AWSAccessKeyOPRef: "op://Fleet-Agent/AWS/ak",
		AWSSecretKeyOPRef: "op://Fleet-Agent/AWS/sk",
		Sources: map[string]InboxSourceConfig{
			"github": {
				Kind:               "plugin_webhook",
				PluginName:         "big-boi",
				WebhookSecretOPRef: "op://Fleet-Agent/Missing/sec",
			},
		},
	}
	err := eng.pollSQSOnce(t.Context(), inCfg)
	if _, ok := errors.AsType[sqsBatchProcessError](err); !ok {
		t.Fatalf("expected sqsBatchProcessError when message processing fails, got %v", err)
	}
	if deleted.Load() != 0 {
		t.Fatalf("expected failed SQS message not to be deleted, deleted=%d", deleted.Load())
	}
	if eng.InboxStatus().LastError == "" {
		t.Fatalf("expected LastError populated on message processing failure")
	}
}

func TestSanitizeExternalEventTypeReservesInternalPrefixes(t *testing.T) {
	t.Parallel()
	for _, reserved := range []string{"schedule", "schedule.timer_due", "slacker", "slacker.job", "mcp", "mcp.oauth", "MCP.OAuth"} {
		got := sanitizeExternalEventType(reserved, "", "external.event")
		if !strings.HasPrefix(got, "external.") {
			t.Fatalf("expected reserved external type %q prefixed with external., got %q", reserved, got)
		}
	}
	if got := sanitizeExternalEventType("billing.invoice_paid", "", "external.event"); got != "billing.invoice_paid" {
		t.Fatalf("expected non-reserved type unchanged, got %q", got)
	}
}

func TestSQSReleaseWebhookTriggersReleaseCheck(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	eng.trustedRepoFn = func() (string, bool) { return "alice/fleet-releases", true }

	forwardSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer forwardSrv.Close()

	cfg := EventInboxConfig{
		Enabled: true,
		Sources: map[string]InboxSourceConfig{
			"github": {
				Kind:               "plugin_webhook",
				PluginName:         "github-plugin",
				WebhookSecretOPRef: "op://vault/gh/secret",
				ForwardURL:         forwardSrv.URL + "/hook",
				ForwardOnly:        true,
			},
			"generic": {
				Kind:          "generic",
				AllowUnsigned: true,
			},
		},
	}
	eng.SetOPReader(func(_ context.Context, _ string) (string, error) {
		return "gh-rel-sec", nil
	})

	// 1. Valid GitHub release.published on trusted repo triggers check (even with ForwardOnly=true).
	pubBody := []byte(`{"action":"published","repository":{"full_name":"alice/fleet-releases"},"release":{"tag_name":"v2026.12.13"}}`)
	pubSig := "sha256=" + hmacSHA256Hex("gh-rel-sec", pubBody)
	ok := eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
		MessageID: "m1",
		Body:      string(pubBody),
		MessageAttributes: map[string]sqsMessageAttr{
			"source":              {DataType: "String", StringValue: "github"},
			"x-github-event":      {DataType: "String", StringValue: "v:release"},
			"x-hub-signature-256": {DataType: "String", StringValue: "v:" + pubSig},
		},
	})
	if !ok {
		t.Fatal("expected valid github release webhook to process cleanly")
	}

	// 2. Non-published action does not trigger.
	draftBody := []byte(`{"action":"created","repository":{"full_name":"alice/fleet-releases"},"release":{"tag_name":"v2026.12.14"}}`)
	draftSig := "sha256=" + hmacSHA256Hex("gh-rel-sec", draftBody)
	_ = eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
		MessageID: "m2",
		Body:      string(draftBody),
		MessageAttributes: map[string]sqsMessageAttr{
			"source":              {DataType: "String", StringValue: "github"},
			"x-github-event":      {DataType: "String", StringValue: "v:release"},
			"x-hub-signature-256": {DataType: "String", StringValue: "v:" + draftSig},
		},
	})

	// 3. Different repo does not trigger.
	otherBody := []byte(`{"action":"published","repository":{"full_name":"bob/other-repo"},"release":{"tag_name":"v1.0.0"}}`)
	otherSig := "sha256=" + hmacSHA256Hex("gh-rel-sec", otherBody)
	_ = eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
		MessageID: "m3",
		Body:      string(otherBody),
		MessageAttributes: map[string]sqsMessageAttr{
			"source":              {DataType: "String", StringValue: "github"},
			"x-github-event":      {DataType: "String", StringValue: "v:release"},
			"x-hub-signature-256": {DataType: "String", StringValue: "v:" + otherSig},
		},
	})

	// 4. Invalid signature is rejected and does NOT trigger.
	_ = eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
		MessageID: "m4",
		Body:      string(pubBody),
		MessageAttributes: map[string]sqsMessageAttr{
			"source":              {DataType: "String", StringValue: "github"},
			"x-github-event":      {DataType: "String", StringValue: "v:release"},
			"x-hub-signature-256": {DataType: "String", StringValue: "v:sha256=deadbeef"},
		},
	})

	// 5. Generic release.published event on trusted repo triggers check.
	genBody := []byte(`{"repo":"alice/fleet-releases","tag":"v2026.12.15"}`)
	_ = eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
		MessageID: "m5",
		Body:      string(genBody),
		MessageAttributes: map[string]sqsMessageAttr{
			"source":        {DataType: "String", StringValue: "generic"},
			"x-fleet-event": {DataType: "String", StringValue: "v:release.published"},
		},
	})

	deps.mu.Lock()
	got := slices.Clone(deps.releaseChecks)
	deps.mu.Unlock()
	want := []string{"sqs_release:v2026.12.13", "sqs_release:v2026.12.15"}
	if !slices.Equal(got, want) {
		t.Fatalf("TriggerReleaseCheck calls = %v, want %v", got, want)
	}
}

func TestSQSReleaseWebhookTriggersPluginUpdateCheck(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	stateRoot := t.TempDir()

	writePlugin := func(name, manifestJSON string) {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifestJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := plugins.Install(stateRoot, dir); err != nil {
			t.Fatal(err)
		}
	}
	writePlugin("big-boi", `{"name":"big-boi","version":"2.0.0","source":"github:bdatdo0601/big-boi"}`)
	writePlugin("pocket-id", `{"name":"pocket-id","version":"2.0.0","source":"builtin:pocket-id"}`)
	writePlugin("pinned-app", `{"name":"pinned-app","version":"1.0.0","source":"github:acme/pinned@v1.0.0"}`)
	writePlugin("disabled-app", `{"name":"disabled-app","version":"1.0.0","source":"github:acme/disabled","auto_update":false}`)

	eng, err := Open(
		filepath.Join(stateRoot, "assistant.db"),
		filepath.Join(stateRoot, "assistant.json"),
		filepath.Join(stateRoot, "vault"),
		deps,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	// Empty trustedRepo verifies plugin webhooks still trigger in dev builds or without Fleet release trust.
	eng.trustedRepoFn = func() (string, bool) { return "", false }

	forwardSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer forwardSrv.Close()

	cfg := EventInboxConfig{
		Enabled: true,
		Sources: map[string]InboxSourceConfig{
			"github": {
				Kind:               "plugin_webhook",
				PluginName:         "github-plugin",
				WebhookSecretOPRef: "op://vault/gh/secret",
				ForwardURL:         forwardSrv.URL + "/hook",
				ForwardOnly:        true,
			},
			"generic": {
				Kind:          "generic",
				AllowUnsigned: true,
			},
		},
	}
	eng.SetOPReader(func(_ context.Context, _ string) (string, error) {
		return "gh-rel-sec", nil
	})

	sendGH := func(id string, body string) {
		sig := "sha256=" + hmacSHA256Hex("gh-rel-sec", []byte(body))
		ok := eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
			MessageID: id,
			Body:      body,
			MessageAttributes: map[string]sqsMessageAttr{
				"source":              {DataType: "String", StringValue: "github"},
				"x-github-event":      {DataType: "String", StringValue: "v:release"},
				"x-hub-signature-256": {DataType: "String", StringValue: "v:" + sig},
			},
		})
		if !ok {
			t.Fatalf("message %s failed to process", id)
		}
	}

	// 1. GitHub release.published for github: plugin (with ForwardOnly=true and empty trustedRepo).
	sendGH("p1", `{"action":"published","repository":{"full_name":"BDATDO0601/big-boi"},"release":{"tag_name":"v2.1.0"}}`)
	// 2. GitHub release.published for builtin:pocket-id upstream repo.
	sendGH("p2", `{"action":"published","repository":{"full_name":"pocket-id/pocket-id"},"release":{"tag_name":"v2.20.0"}}`)
	// 3. Pinned tag and auto_update=false plugins are ignored.
	sendGH("p3", `{"action":"published","repository":{"full_name":"acme/pinned"},"release":{"tag_name":"v1.1.0"}}`)
	sendGH("p4", `{"action":"published","repository":{"full_name":"acme/disabled"},"release":{"tag_name":"v1.1.0"}}`)

	// 4. x-fleet-event: release.published with repo or plugin.
	_ = eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
		MessageID: "p5",
		Body:      `{"repo":"bdatdo0601/big-boi","tag":"v2.1.1"}`,
		MessageAttributes: map[string]sqsMessageAttr{
			"source":        {DataType: "String", StringValue: "generic"},
			"x-fleet-event": {DataType: "String", StringValue: "v:release.published"},
		},
	})
	_ = eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
		MessageID: "p6",
		Body:      `{"plugin":"pocket-id","tag":"v2.20.1"}`,
		MessageAttributes: map[string]sqsMessageAttr{
			"source":        {DataType: "String", StringValue: "generic"},
			"x-fleet-event": {DataType: "String", StringValue: "v:release.published"},
		},
	})

	deps.mu.Lock()
	gotPlugins := slices.Clone(deps.pluginUpdateChecks)
	gotRel := slices.Clone(deps.releaseChecks)
	deps.mu.Unlock()
	wantPlugins := []string{
		"big-boi:sqs_release:v2.1.0",
		"pocket-id:sqs_release:v2.20.0",
		"big-boi:sqs_release:v2.1.1",
		"pocket-id:sqs_release:v2.20.1",
	}
	if !slices.Equal(gotPlugins, wantPlugins) {
		t.Fatalf("TriggerPluginUpdateCheck calls = %v, want %v", gotPlugins, wantPlugins)
	}
	if len(gotRel) != 0 {
		t.Fatalf("expected 0 Fleet release checks when trustedRepo is empty, got %v", gotRel)
	}
}

func TestGSuitePluginWebhookForwardsAuthorizationAndGoogHeaders(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	var (
		mu       sync.Mutex
		gotBody  string
		gotAuth  string
		gotChan  string
		gotToken string
	)
	pluginSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = string(b)
		gotAuth = r.Header.Get("Authorization")
		gotChan = r.Header.Get("X-Goog-Channel-Id")
		gotToken = r.Header.Get("X-Goog-Channel-Token")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer pluginSrv.Close()

	cfg := EventInboxConfig{
		Sources: map[string]InboxSourceConfig{
			"gsuite": {
				Kind:          "plugin_webhook",
				PluginName:    "big-boi",
				AllowUnsigned: true,
				ForwardURL:    pluginSrv.URL + "/internal/webhooks/gsuite",
				ForwardOnly:   true,
			},
		},
	}

	rawPayload := `{"message":{"data":"eyJlbWFpbEFkZHJlc3MiOiJ1c2VyQGV4YW1wbGUuY29tIiwiaGlzdG9yeUlkIjoiMTIzNDUifQ==","messageId":"m-1"}}`
	ok := eng.processInboxSQSMessage(t.Context(), cfg, sqsMessage{
		MessageID: "msg-gsuite-1",
		Body:      rawPayload,
		MessageAttributes: map[string]sqsMessageAttr{
			"source":               {DataType: "String", StringValue: "gsuite"},
			"authorization":        {DataType: "String", StringValue: "v:Bearer header.payload.sig"},
			"x-goog-channel-id":    {DataType: "String", StringValue: "v:chan-42"},
			"x-goog-channel-token": {DataType: "String", StringValue: "v:tok-99"},
		},
	})
	if !ok {
		t.Fatal("expected gsuite plugin_webhook SQS message to forward successfully")
	}

	mu.Lock()
	defer mu.Unlock()
	if gotBody != rawPayload {
		t.Fatalf("unexpected forwarded body: %q", gotBody)
	}
	if gotAuth != "Bearer header.payload.sig" {
		t.Fatalf("expected Authorization header forwarded, got %q", gotAuth)
	}
	if gotChan != "chan-42" || gotToken != "tok-99" {
		t.Fatalf("expected X-Goog-* headers forwarded, got channel=%q token=%q", gotChan, gotToken)
	}
	if len(deps.events) != 0 {
		t.Fatalf("expected 0 duplicate Fleet events when forward_only=true, got %+v", deps.events)
	}
}

func TestWebhookAndPluginLinksAppURLPolicy(t *testing.T) {
	t.Parallel()
	body := []byte(`{
		"type":"mail.received",
		"title":"Receipt",
		"url":"https://mail.example.com/msg/1",
		"links":[{"rel":"source","provider":"gmail","label":"Gmail","url":"https://mail.example.com/msg/1","app_urls":{"macos":"message://%3Cr1%40example.com%3E"}}]
	}`)
	evGeneric, keep, err := normalizeInboxWebhook("generic", body, map[string]string{"x-fleet-source": "ext"}, "general")
	if err != nil || !keep {
		t.Fatalf("normalizeInboxWebhook failed: keep=%v err=%v", keep, err)
	}
	if evGeneric.URL != "https://mail.example.com/msg/1" || len(evGeneric.Links) != 1 || len(evGeneric.Links[0].AppURLs) != 0 {
		t.Fatalf("expected generic webhook to preserve url and strip app_urls, got url=%q links=%+v", evGeneric.URL, evGeneric.Links)
	}

	evPlugin, keep, err := normalizePluginWebhook("mail", InboxSourceConfig{PluginName: "big-boi", DefaultChannel: "general"}, body, nil)
	if err != nil || !keep {
		t.Fatalf("normalizePluginWebhook failed: keep=%v err=%v", keep, err)
	}
	if len(evPlugin.Links) != 1 || evPlugin.Links[0].AppURLs["macos"] != "message://%3Cr1%40example.com%3E" {
		t.Fatalf("expected plugin webhook to preserve app_urls, got %+v", evPlugin.Links)
	}
}
