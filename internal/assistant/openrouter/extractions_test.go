package openrouter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestExtractFieldsSuccessPNullAndZDR(t *testing.T) {
	t.Parallel()

	var gotPath string
	var gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "ext-123",
			"model": "cloudflare/clairic",
			"provider": "cloudflare",
			"answers": {
				"title": {
					"type": "text",
					"value": "buy eggs",
					"confidence": 0.99,
					"p_null": 0.01,
					"span": [13, 21]
				},
				"fire_at": {
					"type": "datetime",
					"value": "2026-12-17T18:00:00",
					"confidence": 0.12,
					"p_null": 0.94
				}
			},
			"usage": {
				"input_tokens": 35,
				"output_tokens": 0,
				"cost": 0.0000035
			}
		}`))
	}))
	defer srv.Close()

	var mu sync.Mutex
	var calls []telemetry.InferenceCall
	cli := NewClient()
	cli.OnCall = func(c telemetry.InferenceCall) {
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
	}

	// Verify openrouter.ai URL helper attaches ZDR, omits unsupported usage key, and maps to /api/alpha/extractions.
	orBody := BuildExtractionsRequestBody(Config{
		BaseURL:         "https://openrouter.ai/api/v1",
		ExtractionModel: "cloudflare/clairic",
		ZDR:             true,
		DataCollection:  "deny",
	}, "remind me to buy eggs", map[string]ExtractionFieldSpec{
		"title":   {Type: "text", Instructions: "Reminder item", Decimals: 2, Items: "text"},
		"fire_at": {Type: "datetime", Instructions: "Target fire time"},
	})
	if ep := extractionsEndpoint("https://openrouter.ai/api/v1"); ep != "https://openrouter.ai/api/alpha/extractions" {
		t.Fatalf("unexpected openrouter extractions endpoint: %q", ep)
	}
	if _, hasUsage := orBody["usage"]; hasUsage {
		t.Fatalf("expected OpenRouter extractions body to omit unsupported usage key, got %#v", orBody["usage"])
	}
	if prov, _ := orBody["provider"].(map[string]any); prov["zdr"] != true || prov["data_collection"] != "deny" {
		t.Fatalf("expected ZDR provider metadata on OpenRouter body, got %#v", orBody["provider"])
	}
	if fieldsMap, _ := orBody["fields"].(map[string]any); fieldsMap != nil {
		if titleField, _ := fieldsMap["title"].(map[string]any); titleField["decimals"] != nil || titleField["items"] != nil {
			t.Fatalf("expected text field to omit decimals and items for strict schema, got %#v", titleField)
		}
	}
	if objStateBody := BuildExtractionsRequestBody(Config{ExtractionModel: "cloudflare/clairic"}, map[string]any{"k": "v"}, map[string]ExtractionFieldSpec{"title": {Type: "text"}}); objStateBody["state"] != `{"k":"v"}` {
		t.Fatalf("expected non-string extraction state serialized as JSON string, got %#v", objStateBody["state"])
	}

	cfg := Config{
		APIKey:            "sk-or-test",
		BaseURL:           srv.URL + "/api/v1",
		ExtractionModel:   "cloudflare/clairic",
		ExtractionTimeout: 2 * time.Second,
	}
	ans, err := cli.ExtractFields(t.Context(), cfg, "remind me to buy eggs", map[string]ExtractionFieldSpec{
		"title":   {Type: "text", Instructions: "What to remember"},
		"fire_at": {Type: "datetime", Instructions: "When to trigger"},
	})
	if err != nil {
		t.Fatalf("ExtractFields failed: %v", err)
	}
	if gotPath != "/api/alpha/extractions" {
		t.Fatalf("expected /api/alpha/extractions, got %q", gotPath)
	}
	if gotAuth != "Bearer sk-or-test" {
		t.Fatalf("expected bearer header, got %q", gotAuth)
	}
	if gotBody["model"] != "cloudflare/clairic" {
		t.Fatalf("expected model cloudflare/clairic, got %#v", gotBody["model"])
	}
	if ans["title"].Value != "buy eggs" || ans["title"].Confidence != 0.99 || len(ans["title"].Span) != 2 {
		t.Fatalf("unexpected title answer: %+v", ans["title"])
	}
	if ans["fire_at"].Value != nil || ans["fire_at"].PNull != 0.94 {
		t.Fatalf("expected high p_null field normalized to nil, got %+v", ans["fire_at"])
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0].CallKind != "extraction" || calls[0].Status != "ok" || calls[0].PromptTokens != 35 {
		t.Fatalf("unexpected telemetry call: %+v", calls)
	}
}

func TestExtractFieldsValidationAndErrors(t *testing.T) {
	t.Parallel()

	cli := NewClient()
	cfg := Config{APIKey: "k", BaseURL: "http://127.0.0.1:1/api/v1", ExtractionModel: "cloudflare/clairic"}
	if _, err := cli.ExtractFields(t.Context(), cfg, "text", map[string]ExtractionFieldSpec{
		"bad": {Type: "unknown_type"},
	}); err == nil {
		t.Fatal("expected unsupported extraction field type error")
	}
	if _, err := cli.ExtractFields(t.Context(), cfg, "text", map[string]ExtractionFieldSpec{
		"items": {Type: "list"},
	}); err == nil {
		t.Fatal("expected list without items error")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad extraction schema", http.StatusBadRequest)
	}))
	defer srv.Close()

	cfg.BaseURL = srv.URL + "/api/v1"
	if _, err := cli.ExtractFields(t.Context(), cfg, "text", map[string]ExtractionFieldSpec{
		"title": {Type: "text"},
	}); err == nil {
		t.Fatal("expected HTTP 400 error")
	}

	// Alternative response container ("results") works too.
	srvResults := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":{"tags":{"type":"list","value":["ops","urgent"],"p_null":0.05,"confidence":0.92}}}`))
	}))
	defer srvResults.Close()

	cfg.BaseURL = srvResults.URL + "/api/v1"
	res, err := cli.ExtractFields(t.Context(), cfg, "tag ops urgent", map[string]ExtractionFieldSpec{
		"tags": {Type: "list", Items: "text"},
	})
	if err != nil {
		t.Fatalf("ExtractFields results wrapper failed: %v", err)
	}
	if res["tags"].Confidence != 0.92 {
		t.Fatalf("expected tags result, got %+v", res["tags"])
	}
}

func TestExtractFieldsDeadlinePrecedence(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(150 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":{"title":{"type":"text","value":"ok","p_null":0.01,"confidence":0.99}}}`))
	}))
	defer srv.Close()

	cli := NewClient()
	cfg := Config{
		APIKey:            "sk-or-test",
		BaseURL:           srv.URL + "/api/v1",
		ExtractionModel:   "cloudflare/clairic",
		ExtractionTimeout: 40 * time.Millisecond,
	}
	fields := map[string]ExtractionFieldSpec{"title": {Type: "text"}}

	// Without a caller deadline, cfg.ExtractionTimeout applies.
	if _, err := cli.ExtractFields(t.Context(), cfg, "state", fields); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded without caller deadline, got %v", err)
	}

	// With a caller deadline, ExtractFields honors it instead of clamping to cfg.ExtractionTimeout.
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	ans, err := cli.ExtractFields(ctx, cfg, "state", fields)
	if err != nil {
		t.Fatalf("expected caller deadline honored, got error: %v", err)
	}
	if ans["title"].Value != "ok" {
		t.Fatalf("unexpected extracted answer: %+v", ans["title"])
	}
}
