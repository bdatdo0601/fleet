package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestOpenRouterClientRecordsInferenceTelemetry(t *testing.T) {
	tmp := t.TempDir()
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

	since := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	calls, truncated, err := st.ListInferenceCallsSince(since, 100)
	if err != nil {
		t.Fatal(err)
	}
	if truncated || len(calls) != 5 {
		t.Fatalf("expected 5 calls (truncated=false), got len=%d truncated=%v", len(calls), truncated)
	}

	// Verify newest-first ordering and captured telemetry fields across records.
	byStream := map[string][]telemetry.InferenceCall{}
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

	sum, err := st.InferenceSummary24h()
	if err != nil {
		t.Fatal(err)
	}
	if sum.Calls != 5 || sum.ErrorCount != 2 || sum.TimeoutCount != 1 {
		t.Fatalf("unexpected 24h summary: %+v", sum)
	}

	// Verify limit truncation detection.
	limited, isTrunc, err := st.ListInferenceCallsSince(since, 2)
	if err != nil || !isTrunc || len(limited) != 2 {
		t.Fatalf("expected truncated=true len=2, got len=%d trunc=%v err=%v", len(limited), isTrunc, err)
	}
}
