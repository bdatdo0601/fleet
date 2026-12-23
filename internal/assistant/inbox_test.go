package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
