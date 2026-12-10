package assistant

import (
	"context"
	"encoding/json"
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

	t.Run("github hmac valid and invalid", func(t *testing.T) {
		body := []byte(`{"action":"review_requested","pull_request":{"number":42,"title":"Add SQS inbox","html_url":"https://github.com/org/repo/pull/42"},"repository":{"full_name":"org/repo"},"sender":{"login":"octocat"}}`)
		sig := "sha256=" + hmacSHA256Hex("gh-secret", body)
		headers := map[string]string{
			"source":              "github",
			"x-github-event":      "pull_request",
			"x-github-delivery":   "deliv-1",
			"x-hub-signature-256": sig,
		}
		if err := verifyWebhookSignature("github", body, headers, InboxSourceConfig{}, "gh-secret", now); err != nil {
			t.Fatalf("expected valid github hmac, got %v", err)
		}
		badHeaders := map[string]string{"x-hub-signature-256": "sha256=deadbeef"}
		if err := verifyWebhookSignature("github", body, badHeaders, InboxSourceConfig{}, "gh-secret", now); err == nil {
			t.Fatal("expected github signature mismatch error")
		}
		ev, keep, err := normalizeInboxWebhook("github", body, headers, "")
		if err != nil || !keep {
			t.Fatalf("expected kept normalized event, got keep=%v err=%v", keep, err)
		}
		if ev.Type != "github.pr.review_requested" || ev.Source != "github:webhook" || ev.Subject != "github:org/repo#42" || ev.Severity != "warn" || ev.DedupeKey != "gh:deliv-1" {
			t.Fatalf("unexpected github event: %+v", ev)
		}
	})

	t.Run("github merged pr uses merged label and sets pr_title", func(t *testing.T) {
		body := []byte(`{"action":"closed","pull_request":{"number":42,"merged":true,"title":"feat(events): friendly public stream","html_url":"https://github.com/bdatdo0601/big-boi/pull/42"},"repository":{"full_name":"bdatdo0601/big-boi"}}`)
		ev, keep, err := normalizeInboxWebhook("github", body, map[string]string{"x-github-event": "pull_request"}, "")
		if err != nil || !keep {
			t.Fatalf("normalize merged pr failed: keep=%v err=%v", keep, err)
		}
		if ev.Type != "github.pr.merged" || ev.Title != "PR #42 merged (bdatdo0601/big-boi)" {
			t.Fatalf("unexpected merged PR event: %+v", ev)
		}
		if ev.Payload["pr_title"] != "feat(events): friendly public stream" {
			t.Fatalf("expected pr_title in payload, got %+v", ev.Payload)
		}
	})

	t.Run("github ci failure", func(t *testing.T) {
		body := []byte(`{"action":"completed","workflow_run":{"name":"CI","status":"completed","conclusion":"failure","head_branch":"main","html_url":"https://github.com/org/repo/actions/runs/9","pull_requests":[{"number":77}]},"repository":{"full_name":"org/repo"}}`)
		ev, keep, err := normalizeInboxWebhook("github", body, map[string]string{"x-github-event": "workflow_run"}, "")
		if err != nil || !keep {
			t.Fatalf("normalize ci failed: keep=%v err=%v", keep, err)
		}
		if ev.Type != "github.ci.failed" || ev.Severity != "error" || ev.Subject != "github:org/repo#77" {
			t.Fatalf("unexpected ci event: %+v", ev)
		}
	})

	t.Run("slack signature, replay guard, url_verification skip, and callback", func(t *testing.T) {
		body := []byte(`{"type":"event_callback","event_id":"Ev123","event":{"type":"app_mention","channel":"C99","user":"U1","text":"<@Ubot> check PR 42","ts":"1700000000.000100"}}`)
		ts := fmt.Sprint(now.Unix())
		sig := "v0=" + hmacSHA256Hex("slack-secret", []byte("v0:"+ts+":"+string(body)))
		headers := map[string]string{
			"x-slack-request-timestamp": ts,
			"x-slack-signature":         sig,
		}
		if err := verifyWebhookSignature("slack", body, headers, InboxSourceConfig{}, "slack-secret", now); err != nil {
			t.Fatalf("expected valid slack sig, got %v", err)
		}
		if err := verifyWebhookSignature("slack", body, headers, InboxSourceConfig{}, "slack-secret", now.Add(10*time.Minute)); err == nil {
			t.Fatal("expected slack timestamp outside replay window error")
		}
		ev, keep, err := normalizeInboxWebhook("slack", body, headers, "")
		if err != nil || !keep {
			t.Fatalf("normalize slack failed: keep=%v err=%v", keep, err)
		}
		if ev.Type != "slack.mention" || ev.Source != "slack:webhook" || ev.Severity != "warn" || ev.Subject != "slack:C99:1700000000.000100" {
			t.Fatalf("unexpected slack event: %+v", ev)
		}

		_, keepUV, err := normalizeInboxWebhook("slack", []byte(`{"type":"url_verification","challenge":"abc"}`), nil, "")
		if err != nil || keepUV {
			t.Fatalf("expected url_verification skipped cleanly, got keep=%v err=%v", keepUV, err)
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

	inCfg := EventInboxConfig{
		Enabled:           true,
		SQSQueueURL:       srv.URL + "/123456789012/fleet-inbox-events",
		AWSRegion:         "us-east-2",
		AWSAccessKeyOPRef: "op://Fleet-Agent/AWS/ak",
		AWSSecretKeyOPRef: "op://Fleet-Agent/AWS/sk",
		PollWaitSeconds:   1,
		Sources: map[string]InboxSourceConfig{
			"github": {WebhookSecretOPRef: "op://Fleet-Agent/GitHub/sec"},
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
	if len(deps.events) != 1 || deps.events[0].Subject != "github:a/b#12" {
		t.Fatalf("expected 1 published event for valid msg, got %+v", deps.events)
	}
	st := eng.InboxStatus()
	if st.ReceivedCount != 1 || st.DroppedCount != 1 {
		t.Fatalf("expected received=1 dropped=1, got %+v", st)
	}
}

func TestGitHubNotificationsPullETag(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	eng.SetOPReader(func(_ context.Context, _ string) (string, error) {
		return "ghp_testtoken", nil
	})

	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer ghp_testtoken" {
			http.Error(w, "missing auth", http.StatusUnauthorized)
			return
		}
		if calls == 1 {
			w.Header().Set("ETag", `"etag-v1"`)
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":         "n-1",
					"unread":     true,
					"reason":     "review_requested",
					"updated_at": "2026-11-30T00:00:00Z",
					"repository": map[string]any{"full_name": "org/repo"},
					"subject":    map[string]any{"title": "Review PR", "type": "PullRequest", "url": "https://api.github.com/repos/org/repo/pulls/88"},
				},
			})
			return
		}
		if r.Header.Get("If-None-Match") != `"etag-v1"` {
			t.Fatalf("expected If-None-Match ETag on second poll, got %q", r.Header.Get("If-None-Match"))
		}
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()
	eng.inboxHTTP = srv.Client()

	inCfg := EventInboxConfig{
		PullSources: []PullSourceConfig{{
			Name:            "gh-notif",
			Kind:            "github_notifications",
			IntervalMinutes: 15,
			TokenOPRef:      "op://Fleet-Agent/GitHub/pat",
			URL:             srv.URL,
		}},
	}

	now := time.Now().UTC()
	eng.runPullSources(t.Context(), inCfg, now)
	if len(deps.events) != 1 || deps.events[0].Subject != "github:org/repo#88" || deps.events[0].Source != "github:pull" {
		t.Fatalf("expected 1 pulled github notification, got %+v", deps.events)
	}

	// Second call within interval is skipped; after interval uses ETag -> 304.
	eng.runPullSources(t.Context(), inCfg, now.Add(5*time.Minute))
	if calls != 1 {
		t.Fatalf("expected second call within interval skipped, got calls=%d", calls)
	}
	eng.runPullSources(t.Context(), inCfg, now.Add(20*time.Minute))
	if calls != 2 || len(deps.events) != 1 {
		t.Fatalf("expected ETag 304 on 20m poll with 0 new events, got calls=%d events=%d", calls, len(deps.events))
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

func TestGitHubReleaseAndRepoPrivateNormalizer(t *testing.T) {
	t.Parallel()

	pubReleaseBody := []byte(`{
  "action": "published",
  "release": {
    "tag_name": "v2.1.0",
    "name": "Big Boi v2.1.0",
    "html_url": "https://github.com/bdatdo0601/big-boi/releases/tag/v2.1.0",
    "body": "Unified event pipeline release",
    "draft": false,
    "prerelease": false
  },
  "repository": {
    "full_name": "bdatdo0601/big-boi",
    "private": false
  },
  "sender": { "login": "bdatdo0601" }
}`)
	ev, keep, err := normalizeInboxWebhook("github", pubReleaseBody, map[string]string{
		"x-github-event":    "release",
		"x-github-delivery": "rel-1",
	}, "")
	if err != nil || !keep {
		t.Fatalf("normalize release failed: keep=%v err=%v", keep, err)
	}
	if ev.Type != "github.release.published" || ev.Subject != "github:bdatdo0601/big-boi@v2.1.0" {
		t.Fatalf("unexpected release event: %+v", ev)
	}
	if ev.Payload["url"] != "https://github.com/bdatdo0601/big-boi/releases/tag/v2.1.0" || ev.Payload["tag_name"] != "v2.1.0" {
		t.Fatalf("missing release payload metadata: %+v", ev.Payload)
	}
	if priv, ok := ev.Payload["repo_private"].(bool); !ok || priv {
		t.Fatalf("expected repo_private=false, got %+v", ev.Payload)
	}

	privPRBody := []byte(`{
  "action": "closed",
  "pull_request": {
    "number": 9,
    "merged": true,
    "title": "Secret fix",
    "html_url": "https://github.com/bdatdo0601/private-repo/pull/9"
  },
  "repository": {
    "full_name": "bdatdo0601/private-repo",
    "private": true
  }
}`)
	privEv, keep, err := normalizeInboxWebhook("github", privPRBody, map[string]string{
		"x-github-event": "pull_request",
	}, "")
	if err != nil || !keep {
		t.Fatalf("normalize private PR failed: keep=%v err=%v", keep, err)
	}
	if priv, ok := privEv.Payload["repo_private"].(bool); !ok || !priv {
		t.Fatalf("expected repo_private=true, got %+v", privEv.Payload)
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
	if ev.Type != "bluesky.post" || ev.Source != "bluesky" || ev.Summary != "Full post body" || ev.DedupeKey != "gen:at://did:plc:1/post/1" {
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
