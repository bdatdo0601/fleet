package openrouter

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestRetryStatusAndDelay(t *testing.T) {
	t.Parallel()
	if !IsRetryableHTTPStatus(http.StatusTooManyRequests) || !IsRetryableHTTPStatus(http.StatusBadGateway) {
		t.Fatal("expected 429 and 502 to be retryable")
	}
	if IsRetryableHTTPStatus(http.StatusBadRequest) || IsRetryableHTTPStatus(http.StatusOK) {
		t.Fatal("expected 400 and 200 not to be retryable")
	}
	cli := NewClient()
	cli.RetryBaseDelay = 20 * time.Millisecond
	cli.RetryMaxDelay = 500 * time.Millisecond

	resp := &http.Response{Header: http.Header{"Retry-After": []string{"1"}}}
	if got := cli.RetryDelayForAttempt(0, resp); got != 500*time.Millisecond {
		t.Fatalf("expected Retry-After clamped to 500ms, got %v", got)
	}
	for range 10 {
		d := cli.RetryDelayForAttempt(2, nil)
		if d < 40*time.Millisecond || d > 80*time.Millisecond {
			t.Fatalf("expected jittered delay in [40ms,80ms], got %v", d)
		}
	}
}

func TestResolveTargetFlattenAndRequestBody(t *testing.T) {
	t.Parallel()
	cfg := Config{
		APIKey:           "sk-test",
		BaseURL:          "https://openrouter.ai/api/v1",
		DefaultChatModel: "anthropic/claude-haiku-5.5",
		ZDR:              true,
		DataCollection:   "deny",
		LocalLLM: LocalLLMConfig{
			Enabled:   true,
			BaseURL:   "http://127.0.0.1:11434/v1",
			Model:     "qwen3:8b",
			KeepAlive: "3m",
			NumCtx:    16384,
		},
	}

	base, key, mod, isLocal, err := ResolveLLMTarget(cfg, "")
	if err != nil || isLocal || base != cfg.BaseURL || key != "sk-test" || mod != "anthropic/claude-haiku-5.5" {
		t.Fatalf("unexpected remote target: base=%q key=%q mod=%q local=%v err=%v", base, key, mod, isLocal, err)
	}
	lBase, lKey, lMod, isLocal, err := ResolveLLMTarget(cfg, "local/default")
	if err != nil || !isLocal || lKey != "" || lBase != "http://127.0.0.1:11434/v1" || lMod != "qwen3:8b" {
		t.Fatalf("unexpected local target: base=%q key=%q mod=%q local=%v err=%v", lBase, lKey, lMod, isLocal, err)
	}
	if _, _, _, _, err := ResolveLLMTarget(Config{}, ""); err == nil {
		t.Fatal("expected error when APIKey missing")
	}
	if _, _, _, _, err := ResolveLLMTarget(Config{LocalLLM: LocalLLMConfig{Enabled: false}}, "local/default"); err == nil {
		t.Fatal("expected error when LocalLLM disabled")
	}

	msgs := []ChatMessage{
		{Role: "system", Content: []PromptPart{{Type: "text", Text: "A", CacheControl: map[string]any{"type": "ephemeral"}}, {Type: "text", Text: "B"}}},
		{Role: "user", Content: []ContentPart{{Type: "image_url", ImageURL: &ImageURLPart{URL: "data:image/png;base64,AA"}}}},
	}
	flat := FlattenPromptParts(msgs)
	if flat[0].Content != "A\n\nB" || flat[1].Content != "[image omitted for local model]" {
		t.Fatalf("unexpected FlattenPromptParts output: %+v", flat)
	}

	ctx := telemetry.WithInferenceMeta(t.Context(), telemetry.InferenceMeta{
		ChannelID: "general",
		TopicID:   strings.Repeat("x", 300),
	})
	sid := SessionID(ctx)
	if len(sid) == 0 || len(sid) > 256 {
		t.Fatalf("unexpected SessionID len=%d", len(sid))
	}

	streamBody := BuildChatRequestBody(cfg, cfg.BaseURL, "anthropic/claude-haiku-5.5", msgs, nil, true, 1024, false)
	ApplySessionID(streamBody, cfg.BaseURL, false, sid)
	if cc, _ := streamBody["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("expected top-level cache_control on Anthropic stream, got %#v", streamBody["cache_control"])
	}
	if streamBody["session_id"] != sid {
		t.Fatalf("expected session_id attached, got %#v", streamBody["session_id"])
	}
	museBody := BuildChatRequestBody(cfg, cfg.BaseURL, "meta/muse-ember", msgs, nil, false, 256, false)
	if r, _ := museBody["reasoning"].(map[string]any); r["effort"] != "minimal" {
		t.Fatalf("expected minimal reasoning effort on small muse call, got %#v", museBody["reasoning"])
	}
	localBody := BuildChatRequestBody(cfg, "http://127.0.0.1:11434/v1", "qwen3:8b", msgs, nil, true, 1024, true)
	if localBody["keep_alive"] != "3m" {
		t.Fatalf("expected keep_alive=3m, got %#v", localBody)
	}
	if _, hasThink := localBody["think"]; hasThink {
		t.Fatalf("expected streaming local qwen3 request to omit think, got %#v", localBody)
	}
	localNonStreamQwen := BuildChatRequestBody(cfg, "http://127.0.0.1:11434/v1", "qwen3:8b", msgs, nil, false, 1024, true)
	if localNonStreamQwen["think"] != false {
		t.Fatalf("expected non-streaming local qwen3 request to set think=false, got %#v", localNonStreamQwen)
	}
	localNonStreamOther := BuildChatRequestBody(cfg, "http://127.0.0.1:11434/v1", "llama3.1:8b", msgs, nil, false, 1024, true)
	if _, hasThink := localNonStreamOther["think"]; hasThink {
		t.Fatalf("expected non-qwen3 local model to omit think, got %#v", localNonStreamOther)
	}
}

func TestLocalQwen3CompleteTextThinkFallback(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	var seenThink []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		val, ok := body["think"]
		if !ok {
			seenThink = append(seenThink, nil)
		} else {
			seenThink = append(seenThink, val)
		}
		if attempts.Add(1) == 1 {
			http.Error(w, `{"error":"unknown field think"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()

	cli := NewClient()
	cfg := Config{
		LocalLLM: LocalLLMConfig{
			Enabled: true,
			BaseURL: srv.URL + "/v1",
			Model:   "qwen3:8b",
		},
	}
	txt, err := cli.CompleteText(t.Context(), cfg, "local/default", "sys", "usr", 256)
	if err != nil || txt != "ok" || attempts.Load() != 2 {
		t.Fatalf("expected CompleteText think retry to succeed, txt=%q attempts=%d err=%v", txt, attempts.Load(), err)
	}
	if len(seenThink) != 2 || seenThink[0] != false || seenThink[1] != nil {
		t.Fatalf("expected first attempt think=false and second attempt omitted, got %#v", seenThink)
	}
}

func TestStreamChatRetrySSEAndIdleTimeout(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hang/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-time.After(300 * time.Millisecond):
			case <-r.Context().Done():
			}
			return
		}
		if attempts.Add(1) == 1 {
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"provider":"Anthropic","choices":[{"delta":{"reasoning_content":"Think."}}]}`,
			`data: {"choices":[{"delta":{"content":"Hello","tool_calls":[{"index":0,"id":"tc1","type":"function","function":{"name":"vault_","arguments":"{\"a\":"}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":"1}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"cost":0.01,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens_details":{"reasoning_tokens":2}}}`,
			`data: [DONE]`,
			``,
		}, "\n\n"))
	}))
	defer srv.Close()

	var emitted []telemetry.InferenceCall
	cli := NewClient()
	cli.RetryBaseDelay = 2 * time.Millisecond
	cli.SSEIdleTimeout = 50 * time.Millisecond
	cli.OnCall = func(rec telemetry.InferenceCall) { emitted = append(emitted, rec) }

	var deltas, reasons []string
	cfg := Config{APIKey: "k", BaseURL: srv.URL + "/v1"}
	res, err := cli.StreamChat(
		t.Context(),
		cfg,
		"anthropic/claude-haiku-5.5",
		[]ChatMessage{{Role: "user", Content: "hi"}},
		nil,
		func(d string) { deltas = append(deltas, d) },
		func(r string) { reasons = append(reasons, r) },
	)
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}
	if res.Content != "Hello" || res.Reasoning != "Think." || len(res.ToolCalls) != 1 || res.ToolCalls[0].Function.Name != "vault_read" || res.Usage.CachedTokens != 4 {
		t.Fatalf("unexpected StreamChat result: %+v", res)
	}
	if len(deltas) != 1 || len(reasons) != 1 || len(emitted) != 1 || emitted[0].UpstreamProvider != "Anthropic" {
		t.Fatalf("unexpected callbacks/telemetry: deltas=%v reasons=%v emitted=%+v", deltas, reasons, emitted)
	}

	_, err = cli.StreamChat(t.Context(), Config{APIKey: "k", BaseURL: srv.URL + "/hang"}, "m", []ChatMessage{{Role: "user", Content: "hi"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "idle timeout") {
		t.Fatalf("expected idle timeout error, got %v", err)
	}

	if _, _, err := ReadChatSSEWithIdleTimeout(strings.NewReader(`data: {"choices":[{"delta":{"content":"partial"}}]}`+"\n\n"), 0, nil); err == nil {
		t.Fatal("expected premature EOF error")
	}
}

func TestCompleteTextRetriesAndDecisions(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/chat/completions":
			n := calls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				_, _ = io.WriteString(w, `{"provider":"Anthropic","choices":[{"finish_reason":"length","message":{"content":"","reasoning_details":[{"type":"summary"}]}}],"usage":{"prompt_tokens":50,"completion_tokens":256,"completion_tokens_details":{"reasoning_tokens":256}}}`)
				return
			}
			_, _ = io.WriteString(w, `{"provider":"Anthropic","choices":[{"finish_reason":"stop","message":{"content":"Resolved"}}],"usage":{"prompt_tokens":50,"completion_tokens":10}}`)
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"provider":"Google","answers":{"urgent":{"noul":0.8},"route":{"probabilities":[{"key":"fast","probability":0.85},{"key":"frontier","probability":0.15}]}},"usage":{"prompt_tokens":30,"completion_tokens":2}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewClient()
	cfg := Config{
		APIKey:          "sk-test",
		BaseURL:         srv.URL + "/api/v1",
		DecisionModel:   "google/gemini-decision-1",
		DecisionTimeout: 2 * time.Second,
	}
	txt, err := cli.CompleteText(t.Context(), cfg, "anthropic/claude-haiku-5.5", "sys", "usr", 32)
	if err != nil || txt != "Resolved" || calls.Load() != 2 {
		t.Fatalf("expected length-retry CompleteText success, got txt=%q calls=%d err=%v", txt, calls.Load(), err)
	}

	ans, err := cli.Decide(t.Context(), cfg, "check server", []DecisionQuestion{
		{ID: "urgent", Type: "noul", Prompt: "urgent?"},
		{ID: "route", Type: "choice", Options: []string{"fast", "frontier"}},
	})
	if err != nil {
		t.Fatalf("Decide failed: %v", err)
	}
	if ans["urgent"].Value != "true" || ans["route"].Value != "fast" || ans["route"].Prob("FAST") != 0.85 {
		t.Fatalf("unexpected Decide answers: %+v", ans)
	}
}

func TestDecideStateRejectsUnsupportedQuestionTypeLocally(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	var recs []telemetry.InferenceCall
	cli := NewClient()
	cli.OnCall = func(rec telemetry.InferenceCall) { recs = append(recs, rec) }
	cfg := Config{APIKey: "sk-test", BaseURL: srv.URL + "/api/v1", DecisionModel: "typesafe/jev-1.16", DecisionTimeout: time.Second}
	_, err := cli.DecideState(t.Context(), cfg, map[string]any{"k": "v"}, []DecisionQuestion{
		{ID: "alert_level", Type: "choice", Options: []string{"silent", "notify"}},
		{ID: "primary_factor", Type: "text", Instructions: "why?"},
	})
	if err == nil || !strings.Contains(err.Error(), `"primary_factor" has unsupported type "text"`) {
		t.Fatalf("expected local unsupported-type error, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected no HTTP call for invalid questions, got %d", hits.Load())
	}
	if len(recs) != 1 || recs[0].Status != "error" || recs[0].CallKind != "decision" {
		t.Fatalf("expected one error decision telemetry record, got %+v", recs)
	}
	for _, typ := range []string{"", "noul", "choice", "score", "box"} {
		if vErr := ValidateDecisionQuestions([]DecisionQuestion{{ID: "q", Type: typ}}); vErr != nil {
			t.Fatalf("expected type %q to be accepted, got %v", typ, vErr)
		}
	}
}

func TestCostDetailsFallbackAndUsageInclude(t *testing.T) {
	t.Parallel()
	orBody := BuildChatRequestBody(Config{}, "https://openrouter.ai/api/v1", "anthropic/claude-sonnet-4", []ChatMessage{{Role: "user", Content: "hi"}}, nil, false, 128, false)
	if u, ok := orBody["usage"].(map[string]any); !ok || u["include"] != true {
		t.Fatalf("expected OpenRouter chat request payload to set usage.include=true, got %#v", orBody["usage"])
	}
	decBody := BuildDecisionsRequestBody(Config{BaseURL: "https://openrouter.ai/api/v1", DecisionModel: "typesafe/jev-1.16"}, map[string]any{"input": "hi"}, []DecisionQuestion{{ID: "ok", Type: "noul", Prompt: "ok?"}})
	if _, hasUsage := decBody["usage"]; hasUsage {
		t.Fatalf("expected OpenRouter decisions request payload to omit unsupported usage key, got %#v", decBody["usage"])
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/chat/completions":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if stream, _ := body["stream"].(bool); stream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, strings.Join([]string{
					`data: {"choices":[{"delta":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":4,"cost":0,"cost_details":{"upstream_inference_cost":0.025}}}`,
					`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4,"cost":0}}`,
					`data: [DONE]`,
					``,
				}, "\n\n"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"provider":"Anthropic","choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"prompt_tokens":20,"completion_tokens":5,"cost":0,"cost_details":{"upstream_inference_cost":0.0125}}}`)
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"provider":"Google","answers":{"ok":{"noul":0.9}},"usage":{"input_tokens":12,"output_tokens":2,"input_tokens_details":{"cached_tokens":7},"cost":0,"cost_details":{"upstream_inference_cost":0.0042}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var emitted []telemetry.InferenceCall
	cli := NewClient()
	cli.OnCall = func(rec telemetry.InferenceCall) { emitted = append(emitted, rec) }
	cfg := Config{APIKey: "sk-test", BaseURL: srv.URL + "/api/v1", DecisionModel: "google/gemini-2.5-flash"}

	txt, err := cli.CompleteText(t.Context(), cfg, "anthropic/claude-sonnet-4", "sys", "hi", 128)
	if err != nil || txt != "done" {
		t.Fatalf("CompleteText: txt=%q err=%v", txt, err)
	}
	if len(emitted) < 1 || emitted[0].CostUSD != 0.0125 {
		t.Fatalf("expected CompleteText upstream_inference_cost 0.0125, got %+v", emitted)
	}

	sRes, err := cli.StreamChat(t.Context(), cfg, "anthropic/claude-sonnet-4", []ChatMessage{{Role: "user", Content: "hi"}}, nil, nil)
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}
	if sRes.Usage.CostUSD != 0.025 {
		t.Fatalf("expected StreamChat to preserve non-zero cost 0.025 across zero trailing chunk, got %v", sRes.Usage.CostUSD)
	}

	if _, err := cli.Decide(t.Context(), cfg, "ctx", []DecisionQuestion{{ID: "ok", Type: "noul", Prompt: "ok?"}}); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if len(emitted) < 3 || emitted[2].CostUSD != 0.0042 || emitted[2].PromptTokens != 12 || emitted[2].CompletionTokens != 2 || emitted[2].CachedTokens != 7 {
		t.Fatalf("expected Decide input/output/cached tokens and upstream_inference_cost 0.0042 in emitted telemetry, got %+v", emitted)
	}
}

func TestCompleteTextStrictRejectsLengthTruncationAndConstrainsInkling(t *testing.T) {
	t.Parallel()
	cfg := Config{APIKey: "sk-test", BaseURL: "https://openrouter.ai/api/v1"}
	msgs := []ChatMessage{{Role: "user", Content: "hi"}}

	inkLow := BuildChatRequestBody(cfg, cfg.BaseURL, "thinkingmachines/inkling-2-small", msgs, nil, false, 2048, false)
	if r, _ := inkLow["reasoning"].(map[string]any); r["effort"] != "low" {
		t.Fatalf("expected reasoning.effort=low for non-streaming inkling-2-small, got %#v", inkLow["reasoning"])
	}
	inkMin := BuildChatRequestBody(cfg, cfg.BaseURL, "thinkingmachines/inkling-2-small", msgs, nil, false, 256, false)
	if r, _ := inkMin["reasoning"].(map[string]any); r["effort"] != "minimal" {
		t.Fatalf("expected reasoning.effort=minimal for small inkling-2-small, got %#v", inkMin["reasoning"])
	}
	inkStream := BuildChatRequestBody(cfg, cfg.BaseURL, "thinkingmachines/inkling-2-small", msgs, nil, true, 8192, false)
	if _, hasReasoning := inkStream["reasoning"]; hasReasoning {
		t.Fatalf("expected no reasoning override on streaming inkling-2-small, got %#v", inkStream["reasoning"])
	}
	dsLow := BuildChatRequestBody(cfg, cfg.BaseURL, "deepseek/deepseek-v4.1-flash-1214", msgs, nil, false, 2048, false)
	if r, _ := dsLow["reasoning"].(map[string]any); r["effort"] != "low" {
		t.Fatalf("expected reasoning.effort=low for non-streaming deepseek-v4.1-flash-1214, got %#v", dsLow["reasoning"])
	}
	dsMin := BuildChatRequestBody(cfg, cfg.BaseURL, "deepseek/deepseek-v4.1-flash-1214", msgs, nil, false, 512, false)
	if r, _ := dsMin["reasoning"].(map[string]any); r["effort"] != "minimal" {
		t.Fatalf("expected reasoning.effort=minimal for small deepseek-v4.1-flash-1214, got %#v", dsMin["reasoning"])
	}
	dsStream := BuildChatRequestBody(cfg, cfg.BaseURL, "deepseek/deepseek-v4.1-flash-1214", msgs, nil, true, 8192, false)
	if _, hasReasoning := dsStream["reasoning"]; hasReasoning {
		t.Fatalf("expected no reasoning override on streaming deepseek-v4.1-flash-1214, got %#v", dsStream["reasoning"])
	}
	dsOtherLow := BuildChatRequestBody(cfg, cfg.BaseURL, "deepseek/deepseek-chat-v3.1", msgs, nil, false, 4096, false)
	if r, _ := dsOtherLow["reasoning"].(map[string]any); r["effort"] != "low" {
		t.Fatalf("expected reasoning.effort=low for non-streaming deepseek/deepseek-chat-v3.1, got %#v", dsOtherLow["reasoning"])
	}
	dsOtherMin := BuildChatRequestBody(cfg, cfg.BaseURL, "deepseek/deepseek-chat-v3.1", msgs, nil, false, 512, false)
	if r, _ := dsOtherMin["reasoning"].(map[string]any); r["effort"] != "minimal" {
		t.Fatalf("expected reasoning.effort=minimal for small deepseek/deepseek-chat-v3.1, got %#v", dsOtherMin["reasoning"])
	}

	var mode string
	var seenMaxTokens []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenMaxTokens = append(seenMaxTokens, body.MaxTokens)
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "retry_then_stop":
			if len(seenMaxTokens) == 1 {
				_, _ = io.WriteString(w, `{"provider":"Anthropic","choices":[{"finish_reason":"length","message":{"content":"{\"partial\":"}}],"usage":{"prompt_tokens":100,"completion_tokens":500}}`)
				return
			}
			_, _ = io.WriteString(w, `{"provider":"Anthropic","choices":[{"finish_reason":"stop","message":{"content":"{\"ok\":true}"}}],"usage":{"prompt_tokens":100,"completion_tokens":40}}`)
		case "always_length":
			_, _ = io.WriteString(w, `{"provider":"Anthropic","choices":[{"finish_reason":"length","message":{"content":"{\"partial\":"}}],"usage":{"prompt_tokens":100,"completion_tokens":2048}}`)
		}
	}))
	defer srv.Close()

	var recs []telemetry.InferenceCall
	cli := NewClient()
	cli.OnCall = func(rec telemetry.InferenceCall) { recs = append(recs, rec) }
	testCfg := Config{APIKey: "sk-test", BaseURL: srv.URL + "/api/v1"}

	// 1. CompleteTextStrict retries once from 500 -> 1024 on non-empty finish_reason=length and records first call as status=error.
	mode = "retry_then_stop"
	ctx := telemetry.WithInferenceMeta(t.Context(), telemetry.InferenceMeta{
		Lane:   "background",
		Module: "events",
		Stream: "events.triage_sweep",
	})
	out, err := cli.CompleteTextStrict(ctx, testCfg, "anthropic/claude-haiku-5.5", "sys", "usr", 500)
	if err != nil || out != `{"ok":true}` {
		t.Fatalf("expected CompleteTextStrict retry to succeed, got out=%q err=%v", out, err)
	}
	if len(seenMaxTokens) != 2 || seenMaxTokens[0] != 500 || seenMaxTokens[1] != 1024 {
		t.Fatalf("expected max_tokens [500, 1024], got %v", seenMaxTokens)
	}
	if len(recs) != 2 || recs[0].Status != "error" || recs[0].IsFallback || recs[1].Status != "ok" || !recs[1].IsFallback {
		t.Fatalf("unexpected telemetry records on strict length retry: %+v", recs)
	}

	// 2. Triage-sized budget (4096) retries once by doubling to 8192 on finish_reason=length.
	recs = nil
	seenMaxTokens = nil
	mode = "retry_then_stop"
	out, err = cli.CompleteTextStrict(ctx, testCfg, "deepseek/deepseek-v4.1-flash-1214", "sys", "usr", 4096)
	if err != nil || out != `{"ok":true}` {
		t.Fatalf("expected CompleteTextStrict triage retry to succeed, got out=%q err=%v", out, err)
	}
	if len(seenMaxTokens) != 2 || seenMaxTokens[0] != 4096 || seenMaxTokens[1] != 8192 {
		t.Fatalf("expected max_tokens [4096, 8192], got %v", seenMaxTokens)
	}

	// 3. At cap (16384), CompleteTextStrict fails without retrying and records status=error.
	recs = nil
	seenMaxTokens = nil
	mode = "always_length"
	_, err = cli.CompleteTextStrict(ctx, testCfg, "anthropic/claude-haiku-5.5", "sys", "usr", MaxCompleteTextLengthRetryCap)
	if err == nil || !strings.Contains(err.Error(), "truncated content") {
		t.Fatalf("expected truncated content error at cap, got %v", err)
	}
	if len(seenMaxTokens) != 1 || len(recs) != 1 || recs[0].Status != "error" {
		t.Fatalf("expected 1 error call at cap, max=%v recs=%+v", seenMaxTokens, recs)
	}

	// 4. Non-strict CompleteText keeps returning non-empty length-truncated text with status=ok.
	recs = nil
	seenMaxTokens = nil
	txt, err := cli.CompleteText(ctx, testCfg, "anthropic/claude-haiku-5.5", "sys", "usr", MaxCompleteTextLengthRetryCap)
	if err != nil || txt != `{"partial":` || len(recs) != 1 || recs[0].Status != "ok" {
		t.Fatalf("expected non-strict CompleteText to preserve existing behavior, txt=%q err=%v recs=%+v", txt, err, recs)
	}
}
