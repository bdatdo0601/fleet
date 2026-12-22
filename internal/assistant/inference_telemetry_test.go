package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// A process-wide telemetry worker can flush after a test removes its TempDir.
// Only the tests that inspect the spool should start one.
func TestMain(m *testing.M) {
	if err := os.Setenv("FLEET_OBSERVABILITY_DISABLED", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func enableTestSpool(t *testing.T, stateDir string) {
	t.Helper()
	t.Setenv("FLEET_OBSERVABILITY_DISABLED", "0")
	t.Cleanup(observability.DefaultHose(stateDir).Close)
}

func readSpoolInferenceCalls(t *testing.T, stateDir string) []observability.LogEntry {
	t.Helper()
	if err := observability.DefaultHose(stateDir).Flush(t.Context()); err != nil {
		t.Fatalf("flush observability hose: %v", err)
	}
	spool := observability.InspectSpool(stateDir)
	raw, err := os.ReadFile(spool.Path)
	if err != nil {
		t.Fatalf("read spool %s: %v", spool.Path, err)
	}
	var out []observability.LogEntry
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var outer struct {
			Kind    string `json:"kind"`
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &outer); err != nil || outer.Kind != "log" {
			continue
		}
		var entry observability.LogEntry
		if err := json.Unmarshal([]byte(outer.Payload), &entry); err == nil && entry.Source == "inference_call" {
			out = append(out, entry)
		}
	}
	return out
}

func TestOpenRouterClientRecordsInferenceTelemetry(t *testing.T) {
	tmp := t.TempDir()
	enableTestSpool(t, tmp)
	st, err := OpenStore(filepath.Join(tmp, "assistant.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	mode := "stream_ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			switch mode {
			case "stream_ok":
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				time.Sleep(15 * time.Millisecond)
				_, _ = fmt.Fprintln(w, `data: {"provider":"Anthropic","choices":[{"delta":{"content":"Hello"}}],"usage":null}`)
				if fl != nil {
					fl.Flush()
				}
				_, _ = fmt.Fprintln(w, `data: {"provider":"Anthropic","choices":[{"finish_reason":"stop","delta":{}}],"usage":{"prompt_tokens":1200,"completion_tokens":45,"cost":0.0042,"prompt_tokens_details":{"cached_tokens":900},"completion_tokens_details":{"reasoning_tokens":5}}}`)
				_, _ = fmt.Fprintln(w, `data: [DONE]`)
			case "complete_ok":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"provider":"OpenAI","choices":[{"finish_reason":"stop","message":{"content":"Observed."}}],"usage":{"prompt_tokens":500,"completion_tokens":20,"cost":0.0011,"prompt_tokens_details":{"cached_tokens":250}}}`))
			case "http_500":
				http.Error(w, "upstream overloaded", http.StatusInternalServerError)
			case "timeout":
				time.Sleep(150 * time.Millisecond)
			}
		case strings.HasSuffix(r.URL.Path, "/api/alpha/decisions"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"provider":"Google","answers":{"tier":{"choice":"fast","confidence":0.92}},"usage":{"prompt_tokens":80,"completion_tokens":4,"cost":0.0002,"prompt_tokens_details":{"cached_tokens":40}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := newOpenRouterClient()
	cli.onCall = func(rec telemetry.InferenceCall) {
		if rErr := st.RecordInferenceCall(rec); rErr != nil {
			t.Errorf("RecordInferenceCall failed: %v", rErr)
		}
	}

	cfg := DefaultConfig()
	cfg.APIKey = "sk-test"
	cfg.BaseURL = srv.URL + "/api/v1"
	cfg.Models.DefaultChat = "anthropic/claude-sonnet-4.5"
	cfg.Models.Fast = "anthropic/claude-haiku-4.5"
	cfg.Models.Decision = "google/gemini-decision-1"

	// 1. Streaming chat completion with TTFT, cached tokens, reasoning tokens, and cost.
	fgCtx := telemetry.WithInferenceMeta(context.Background(), telemetry.InferenceMeta{
		Lane:      "foreground",
		Module:    "chat",
		Stream:    "chat.web",
		ChannelID: "general",
		TopicID:   "top-1",
		RoundNum:  2,
	})
	turn, err := cli.StreamChat(fgCtx, cfg, cfg.Models.DefaultChat, []ChatMessage{{Role: "user", Content: "hi"}}, nil, nil)
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}
	if turn.Content != "Hello" || turn.Usage.CachedTokens != 900 {
		t.Fatalf("unexpected StreamChat result: %+v", turn)
	}

	// 2. CompleteText fallback call.
	mode = "complete_ok"
	bgCtx := telemetry.WithInferenceMeta(context.Background(), telemetry.InferenceMeta{
		Lane:       "background",
		Module:     "memory_pipeline",
		Stream:     "memory_pipeline.observer",
		IsFallback: true,
	})
	out, err := cli.CompleteText(bgCtx, cfg, cfg.Models.Fast, "sys", "usr", 128)
	if err != nil || out != "Observed." {
		t.Fatalf("CompleteText failed: %q err=%v", out, err)
	}

	// 3. Decision call.
	decCtx := telemetry.WithInferenceMeta(context.Background(), telemetry.InferenceMeta{
		Lane:   "foreground",
		Module: "routing",
		Stream: "routing.frontier_gate",
	})
	ans, err := cli.DecideState(decCtx, cfg, map[string]any{"input": "test"}, []DecisionQuestion{{ID: "tier", Type: "choice", Options: []string{"fast"}}})
	if err != nil || ans["tier"].Value != "fast" {
		t.Fatalf("DecideState failed: %+v err=%v", ans, err)
	}

	// 4. HTTP 500 error.
	mode = "http_500"
	if _, err := cli.CompleteText(bgCtx, cfg, cfg.Models.Fast, "sys", "usr", 128); err == nil {
		t.Fatal("expected HTTP 500 error")
	}

	// 5. Timeout error.
	mode = "timeout"
	toCtx, cancel := context.WithTimeout(bgCtx, 30*time.Millisecond)
	defer cancel()
	if _, err := cli.CompleteText(toCtx, cfg, cfg.Models.Fast, "sys", "usr", 128); err == nil {
		t.Fatal("expected timeout error")
	}

	calls := readSpoolInferenceCalls(t, tmp)
	if len(calls) != 5 {
		t.Fatalf("expected 5 spooled calls, got len=%d (%+v)", len(calls), calls)
	}

	byStream := map[string][]observability.LogEntry{}
	for _, c := range calls {
		byStream[c.Stream] = append(byStream[c.Stream], c)
	}

	streamChat := byStream["chat.web"][0]
	if streamChat.Lane != "foreground" || streamChat.CallKind != "stream_chat" || streamChat.UpstreamProvider != "Anthropic" ||
		streamChat.PromptTokens != 1200 || streamChat.CachedTokens != 900 || streamChat.ReasoningTokens != 5 ||
		streamChat.TTFTMS <= 0 || streamChat.ChannelID != "general" || streamChat.TopicID != "top-1" || streamChat.RoundNum != 2 {
		raw, _ := json.Marshal(streamChat)
		t.Fatalf("unexpected stream_chat record: %s", raw)
	}

	decCall := byStream["routing.frontier_gate"][0]
	if decCall.CallKind != "decision" || decCall.UpstreamProvider != "Google" || decCall.CostUSD != 0.0002 {
		t.Fatalf("unexpected decision record: %+v", decCall)
	}

	obsCalls := byStream["memory_pipeline.observer"]
	if len(obsCalls) != 3 {
		t.Fatalf("expected 3 observer calls (ok, 500, timeout), got %d", len(obsCalls))
	}
	statuses := map[string]bool{}
	for _, oc := range obsCalls {
		statuses[oc.Status] = true
		if !oc.IsFallback {
			t.Fatalf("expected IsFallback=true on observer call: %+v", oc)
		}
	}
	if !statuses["ok"] || !statuses["error"] || !statuses["timeout"] {
		t.Fatalf("expected ok, error, and timeout statuses, got %+v", statuses)
	}
}

func TestCompleteTextReasoningEmptyRetryAndFloor(t *testing.T) {
	tmp := t.TempDir()
	enableTestSpool(t, tmp)
	st, err := OpenStore(filepath.Join(tmp, "assistant.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	var seenMaxTokens []int
	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenMaxTokens = append(seenMaxTokens, body.MaxTokens)
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "retry_succeeds":
			if len(seenMaxTokens) == 1 {
				_, _ = w.Write([]byte(`{
					"provider":"Anthropic",
					"choices":[{"finish_reason":"length","message":{"content":"","reasoning_details":[{"type":"reasoning.encrypted","data":"abc"}]}}],
					"usage":{"prompt_tokens":100,"completion_tokens":256,"completion_tokens_details":{"reasoning_tokens":256}}
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"provider":"Anthropic",
				"choices":[{"finish_reason":"stop","message":{"content":"Postgres Pool Fix"}}],
				"usage":{"prompt_tokens":100,"completion_tokens":320,"completion_tokens_details":{"reasoning_tokens":300}}
			}`))
		case "always_length":
			_, _ = w.Write([]byte(`{
				"provider":"Anthropic",
				"choices":[{"finish_reason":"length","message":{"content":"","reasoning_details":[{"type":"reasoning.summary","summary":"thinking"}]}}],
				"usage":{"prompt_tokens":100,"completion_tokens":16384,"completion_tokens_details":{"reasoning_tokens":16384}}
			}`))
		}
	}))
	defer srv.Close()

	cli := newOpenRouterClient()
	cli.onCall = func(rec telemetry.InferenceCall) {
		if rErr := st.RecordInferenceCall(rec); rErr != nil {
			t.Errorf("RecordInferenceCall failed: %v", rErr)
		}
	}

	cfg := DefaultConfig()
	cfg.APIKey = "sk-test"
	cfg.BaseURL = srv.URL + "/api/v1"
	cfg.Models.Fast = DefaultFastModel

	// 1. Small maxTokens (32) is clamped to 256; length truncation with reasoning_details retries once at 1024 with is_fallback=true.
	mode = "retry_succeeds"
	ctx := telemetry.WithInferenceMeta(t.Context(), telemetry.InferenceMeta{
		Lane:   "background",
		Module: "topics",
		Stream: "topics.title_refine",
	})
	out, err := cli.CompleteText(ctx, cfg, cfg.Models.Fast, "sys", "usr", 32)
	if err != nil || out != "Postgres Pool Fix" {
		t.Fatalf("expected CompleteText retry to succeed, got out=%q err=%v", out, err)
	}
	if len(seenMaxTokens) != 2 || seenMaxTokens[0] != minCompleteTextMaxTokens || seenMaxTokens[1] != 1024 {
		t.Fatalf("expected max_tokens sequence [%d, 1024], got %v", minCompleteTextMaxTokens, seenMaxTokens)
	}

	// 2. At maxCompleteTextLengthRetryCap (16384), no extra retry is issued and error surfaces reasoning_present=true and reasoning_tokens.
	seenMaxTokens = nil
	mode = "always_length"
	_, err = cli.CompleteText(ctx, cfg, cfg.Models.Fast, "sys", "usr", maxCompleteTextLengthRetryCap)
	if err == nil {
		t.Fatal("expected error when completion remains empty at cap")
	}
	if len(seenMaxTokens) != 1 || seenMaxTokens[0] != maxCompleteTextLengthRetryCap {
		t.Fatalf("expected single call at cap %d, got %v", maxCompleteTextLengthRetryCap, seenMaxTokens)
	}
	if !strings.Contains(err.Error(), "reasoning_present=true") || !strings.Contains(err.Error(), "reasoning_tokens=16384") {
		t.Fatalf("expected reasoning_present=true and reasoning_tokens=16384 in error, got %q", err.Error())
	}

	calls := readSpoolInferenceCalls(t, tmp)
	if len(calls) != 3 {
		t.Fatalf("expected 3 recorded inference calls (2 from retry flow + 1 at cap), got %d", len(calls))
	}
	// FIFO order in spool: calls[0]=initial length error, calls[1]=retry ok (IsFallback=true), calls[2]=cap error.
	if calls[0].IsFallback || calls[0].Status != "error" || calls[0].ReasoningTokens != 256 {
		t.Fatalf("expected initial attempt to record error with reasoning_tokens=256, got %+v", calls[0])
	}
	if !calls[1].IsFallback || calls[1].Status != "ok" {
		t.Fatalf("expected retry attempt to record is_fallback=true and status=ok, got %+v", calls[1])
	}
}

func TestTurnInferenceMetaClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		turnSource    string
		triggerSource string
		wantLane      string
		wantModule    string
		wantStream    string
	}{
		{"web_chat", "chat", "web", "foreground", "chat", "chat.web"},
		{"discord_chat", "chat", "discord", "foreground", "chat", "chat.discord"},
		{"cli_chat", "chat", "cli", "foreground", "chat", "chat.cli"},
		{"direct_chat_empty", "chat", "", "foreground", "chat", "chat.direct"},
		{"direct_chat_same", "chat", "chat", "foreground", "chat", "chat.direct"},
		{"approval_resume", "approval", "approval", "foreground", "chat", "chat.approval"},
		{"approval_empty", "approval", "", "foreground", "chat", "chat.approval"},
		{"event_proactive", "event", "event", "background", "events", "events.proactive_turn"},
		{"event_batch", "event_batch", "event_batch", "background", "events", "events.proactive_turn"},
		{"event_digest", "event_digest", "event_digest", "background", "events", "events.digest"},
		{"conversation_delegation", "conversation_delegation", "conversation_delegation", "background", "events", "events.conversation_delegation"},
		{"agent_watch", "agent_watch", "agent_watch", "background", "agents", "agents.agent_watch"},
		{"agent_handoff", "agent_handoff", "agent_handoff", "background", "agents", "agents.agent_handoff"},
		{"timer", "timer", "timer", "background", "schedules", "schedules.timer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := turnInferenceMeta(tc.turnSource, tc.triggerSource, "general", "top-1", 3)
			if got.Lane != tc.wantLane || got.Module != tc.wantModule || got.Stream != tc.wantStream || got.RoundNum != 3 {
				t.Fatalf("turnInferenceMeta(%q, %q) = %+v, want lane=%q module=%q stream=%q round=3",
					tc.turnSource, tc.triggerSource, got, tc.wantLane, tc.wantModule, tc.wantStream)
			}
		})
	}
}

func TestOpenRouterPromptCachingAndSessionID(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.BaseURL = DefaultOpenRouterURL
	cfg.APIKey = "sk-test"
	msgs := []ChatMessage{{Role: "user", Content: "hi"}}

	// 1. Anthropic streaming chat on openrouter.ai gets top-level cache_control and session_id.
	ctx := telemetry.WithInferenceMeta(context.Background(), telemetry.InferenceMeta{
		ChannelID: "general",
		TopicID:   "top-123",
	})
	sessID := openRouterSessionID(ctx)
	if sessID != "fleet:general:top-123" {
		t.Fatalf("unexpected openRouterSessionID: %q", sessID)
	}
	anthBody := buildChatRequestBody(cfg, DefaultOpenRouterURL, "anthropic/claude-haiku-5.5", msgs, nil, true, 8192, false)
	applyOpenRouterSessionID(anthBody, DefaultOpenRouterURL, false, sessID)
	if anthBody["session_id"] != "fleet:general:top-123" {
		t.Fatalf("expected session_id in OpenRouter body, got %+v", anthBody["session_id"])
	}
	cc, ok := anthBody["cache_control"].(map[string]any)
	if !ok || cc["type"] != "ephemeral" {
		t.Fatalf("expected top-level ephemeral cache_control for Anthropic streaming, got %+v", anthBody["cache_control"])
	}

	// 2. Non-streaming (CompleteText) omits top-level cache_control.
	anthNonStream := buildChatRequestBody(cfg, DefaultOpenRouterURL, "anthropic/claude-haiku-5.5", msgs, nil, false, 128, false)
	applyOpenRouterSessionID(anthNonStream, DefaultOpenRouterURL, false, sessID)
	if _, hasCC := anthNonStream["cache_control"]; hasCC {
		t.Fatalf("expected no cache_control on non-streaming request, got %+v", anthNonStream["cache_control"])
	}

	// 3. OpenAI / Gemini on openrouter.ai get session_id WITHOUT top-level cache_control.
	for _, m := range []string{"openai/gpt-6.2-sol", "google/gemini-3-flash"} {
		b := buildChatRequestBody(cfg, DefaultOpenRouterURL, m, msgs, nil, true, 8192, false)
		applyOpenRouterSessionID(b, DefaultOpenRouterURL, false, sessID)
		if b["session_id"] != "fleet:general:top-123" {
			t.Fatalf("expected session_id for %s, got %+v", m, b["session_id"])
		}
		if _, hasCC := b["cache_control"]; hasCC {
			t.Fatalf("expected no top-level cache_control for %s, got %+v", m, b["cache_control"])
		}
	}

	// 4. Local LLM and non-OpenRouter URLs omit both session_id and cache_control.
	localBody := buildChatRequestBody(cfg, "http://127.0.0.1:11434/v1", "qwen3:8b", msgs, nil, true, 8192, true)
	applyOpenRouterSessionID(localBody, "http://127.0.0.1:11434/v1", true, sessID)
	if _, hasSess := localBody["session_id"]; hasSess {
		t.Fatalf("expected no session_id for local LLM")
	}
	if _, hasCC := localBody["cache_control"]; hasCC {
		t.Fatalf("expected no cache_control for local LLM")
	}
	customBody := buildChatRequestBody(cfg, "https://api.example.com/v1", "anthropic/claude-haiku-5.5", msgs, nil, true, 8192, false)
	applyOpenRouterSessionID(customBody, "https://api.example.com/v1", false, sessID)
	if _, hasSess := customBody["session_id"]; hasSess {
		t.Fatalf("expected no session_id for non-OpenRouter URL")
	}
	if _, hasCC := customBody["cache_control"]; hasCC {
		t.Fatalf("expected no cache_control for non-OpenRouter URL")
	}

	// 5. session_id is capped at 256 bytes.
	longCtx := telemetry.WithInferenceMeta(context.Background(), telemetry.InferenceMeta{
		ChannelID: "general",
		TopicID:   strings.Repeat("x", 300),
	})
	if longID := openRouterSessionID(longCtx); len(longID) > 256 || len(longID) == 0 {
		t.Fatalf("expected session_id truncated to <= 256 bytes, got len=%d", len(longID))
	}

	// 6. End-to-end StreamChat injects session_id and cache_control from InferenceMeta.
	var capturedBody map[string]any
	cli := newOpenRouterClient()
	cli.streamHTTP = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &capturedBody)
			sse := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(bytes.NewBufferString(sse)),
			}, nil
		}),
	}
	if _, err := cli.StreamChat(ctx, cfg, "anthropic/claude-haiku-5.5", msgs, nil, nil); err != nil {
		t.Fatalf("StreamChat with mock OpenRouter transport failed: %v", err)
	}
	if capturedBody["session_id"] != "fleet:general:top-123" {
		t.Fatalf("expected StreamChat session_id=fleet:general:top-123, got %+v", capturedBody["session_id"])
	}
	if ccMap, _ := capturedBody["cache_control"].(map[string]any); ccMap["type"] != "ephemeral" {
		t.Fatalf("expected StreamChat cache_control ephemeral, got %+v", capturedBody["cache_control"])
	}
}
