package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type capturedChatRequest struct {
	Messages []ChatMessage `json:"messages"`
	Tools    []ToolSpec    `json:"tools"`
	Stream   bool          `json:"stream"`
}

func setupToolLoopTestEngine(t *testing.T, handler http.HandlerFunc) *Engine {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = srv.URL + "/api/v1"
	cfg.APIKey = "sk-test"
	cfg.AutoApprove = true
	cfg.Routing.Mode = RoutingModeOff
	cfg.Models.DefaultChat = "anthropic/claude-haiku-5.5"
	cfg.Sandbox.Enabled = false
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	return eng
}

func TestToolLoopRepeatBreakerAndEfficiencyNotice(t *testing.T) {
	t.Parallel()

	t.Run("repeat_breaker_stops_infinite_loop", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var reqs []capturedChatRequest
		var calls atomic.Int32

		eng := setupToolLoopTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/api/alpha/decisions") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.1}}}`))
				return
			}
			var req capturedChatRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"KEEP"}}]}`))
				return
			}
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()

			n := calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if len(req.Tools) > 0 && n <= 10 {
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_%d\",\"type\":\"function\",\"function\":{\"name\":\"vault_search\",\"arguments\":\"{\\\"query\\\":\\\"note\\\"}\"}}]}}]}\n\n", n)
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			} else {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Stopped by loop guard.\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		})

		v, err := eng.vault()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.WriteFile("_agent/notes/sample.md", "note content"); err != nil {
			t.Fatal(err)
		}

		eng.Start(t.Context())
		sub := eng.Subscribe()
		defer eng.Unsubscribe(sub)

		if _, _, err := eng.EnqueueUserMessage("general", "find notes", ""); err != nil {
			t.Fatal(err)
		}
		ev := waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
			if ev.Type != "run.ended" || ev.ChannelID != "general" {
				return false
			}
			d, ok := ev.Data.(map[string]any)
			return ok && d["status"] == "completed"
		})
		doneData, _ := ev.Data.(map[string]any)
		doneMsg, ok := doneData["message"].(Message)
		if !ok || !strings.Contains(doneMsg.Content, "Stopped by loop guard.") {
			t.Fatalf("expected loop guard final message, got %+v", ev.Data)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(reqs) != 4 {
			t.Fatalf("expected 4 LLM requests (3 tool rounds + 1 final tools=nil round), got %d", len(reqs))
		}
		if len(reqs[3].Tools) != 0 {
			t.Fatalf("expected final loop-guard request to omit tools, got %d tools", len(reqs[3].Tools))
		}

		// Round 1 tool result (seen in reqs[1]) has no loop notice.
		r1ToolIdx := len(reqs[1].Messages) - 1
		r1Content := fmt.Sprint(reqs[1].Messages[r1ToolIdx].Content)
		if strings.Contains(r1Content, "[Loop notice:") || strings.Contains(r1Content, "[Loop guard:") {
			t.Fatalf("expected no loop notice after round 1, got %q", r1Content)
		}

		// Round 2 tool result (seen in reqs[2]) gets soft [Loop notice:], while Round 1 message stays byte-identical.
		if gotR1 := fmt.Sprint(reqs[2].Messages[r1ToolIdx].Content); gotR1 != r1Content {
			t.Fatalf("expected Round 1 tool message to stay immutable for prompt caching; got %q want %q", gotR1, r1Content)
		}
		r2ToolIdx := len(reqs[2].Messages) - 1
		r2Content := fmt.Sprint(reqs[2].Messages[r2ToolIdx].Content)
		if !strings.Contains(r2Content, "[Loop notice:") {
			t.Fatalf("expected soft [Loop notice:] on round 2 repeat, got %q", r2Content)
		}

		// Round 3 tool result (seen in reqs[3]) gets [Loop guard:], while Round 1 & 2 messages stay immutable.
		if gotR1 := fmt.Sprint(reqs[3].Messages[r1ToolIdx].Content); gotR1 != r1Content {
			t.Fatalf("expected Round 1 tool message immutable on round 4; got %q", gotR1)
		}
		if gotR2 := fmt.Sprint(reqs[3].Messages[r2ToolIdx].Content); gotR2 != r2Content {
			t.Fatalf("expected Round 2 tool message immutable on round 4; got %q", gotR2)
		}
		r3Content := fmt.Sprint(reqs[3].Messages[len(reqs[3].Messages)-1].Content)
		if !strings.Contains(r3Content, "[Loop guard:") {
			t.Fatalf("expected hard [Loop guard:] on round 3 repeat, got %q", r3Content)
		}
	})

	t.Run("efficiency_nudge_at_round_5", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var reqs []capturedChatRequest
		var round atomic.Int32

		eng := setupToolLoopTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/api/alpha/decisions") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.1}}}`))
				return
			}
			var req capturedChatRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"KEEP"}}]}`))
				return
			}
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()

			idx := round.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if idx <= 5 {
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_%d\",\"type\":\"function\",\"function\":{\"name\":\"vault_search\",\"arguments\":\"{\\\"query\\\":\\\"q%d\\\"}\"}}]}}]}\n\n", idx, idx)
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			} else {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Done after 5 rounds.\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		})

		eng.Start(t.Context())
		sub := eng.Subscribe()
		defer eng.Unsubscribe(sub)

		if _, _, err := eng.EnqueueUserMessage("general", "multi step search", ""); err != nil {
			t.Fatal(err)
		}
		waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
			if ev.Type != "run.ended" || ev.ChannelID != "general" {
				return false
			}
			d, ok := ev.Data.(map[string]any)
			return ok && d["status"] == "completed"
		})

		mu.Lock()
		defer mu.Unlock()
		if len(reqs) != 6 {
			t.Fatalf("expected 6 requests (5 tool rounds + 1 final answer), got %d", len(reqs))
		}
		for i := 1; i <= 4; i++ {
			msg := fmt.Sprint(reqs[i].Messages[len(reqs[i].Messages)-1].Content)
			if strings.Contains(msg, "[Efficiency note:") {
				t.Fatalf("expected no efficiency note before round 5, got at req %d: %q", i, msg)
			}
		}
		// Earlier round-1 tool message remains identical in reqs[5].
		r1Idx := len(reqs[1].Messages) - 1
		if fmt.Sprint(reqs[5].Messages[r1Idx].Content) != fmt.Sprint(reqs[1].Messages[r1Idx].Content) {
			t.Fatalf("expected round 1 tool message to stay immutable through round 6")
		}
		r5Msg := fmt.Sprint(reqs[5].Messages[len(reqs[5].Messages)-1].Content)
		if !strings.Contains(r5Msg, "[Efficiency note: Round 5 reached.") {
			t.Fatalf("expected [Efficiency note: Round 5 reached.] on round 5 tool result, got %q", r5Msg)
		}
	})

	t.Run("consecutive_all_error_stall_notice", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var reqs []capturedChatRequest
		var round atomic.Int32

		eng := setupToolLoopTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/api/alpha/decisions") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.1}}}`))
				return
			}
			var req capturedChatRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"KEEP"}}]}`))
				return
			}
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()

			idx := round.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if idx <= 3 {
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"err_%d\",\"type\":\"function\",\"function\":{\"name\":\"vault_read\",\"arguments\":\"{\\\"path\\\":\\\"missing-%d.md\\\"}\"}}]}}]}\n\n", idx, idx)
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			} else {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Files missing.\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		})

		eng.Start(t.Context())
		sub := eng.Subscribe()
		defer eng.Unsubscribe(sub)

		if _, _, err := eng.EnqueueUserMessage("general", "read missing files", ""); err != nil {
			t.Fatal(err)
		}
		waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
			if ev.Type != "run.ended" || ev.ChannelID != "general" {
				return false
			}
			d, ok := ev.Data.(map[string]any)
			return ok && d["status"] == "completed"
		})

		mu.Lock()
		defer mu.Unlock()
		if len(reqs) != 4 {
			t.Fatalf("expected 4 requests (3 error rounds + 1 final), got %d", len(reqs))
		}
		r3Msg := fmt.Sprint(reqs[3].Messages[len(reqs[3].Messages)-1].Content)
		if !strings.Contains(r3Msg, "returned only errors") {
			t.Fatalf("expected consecutive all-error stall notice on round 3, got %q", r3Msg)
		}
	})
}

func TestWebChatTurnRecordsForegroundChatWebTelemetry(t *testing.T) {
	t.Parallel()
	eng := setupToolLoopTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/api/alpha/decisions") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.1}}}`))
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"KEEP"}}]}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"provider\":\"Anthropic\",\"choices\":[{\"delta\":{\"content\":\"Web reply.\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":10,\"cost\":0.001,\"prompt_tokens_details\":{\"cached_tokens\":800}}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})

	top, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Web Topic", Slug: "web-topic"})
	if err != nil {
		t.Fatal(err)
	}

	since := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	eng.Start(t.Context())
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "hello from web", UserMessageOptions{
		Source:  "web",
		TopicID: top.ID,
	}); err != nil {
		t.Fatal(err)
	}
	waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "run.ended" || ev.ChannelID != "general" || ev.TopicID != top.ID {
			return false
		}
		d, ok := ev.Data.(map[string]any)
		return ok && d["status"] == "completed"
	})

	calls, _, err := eng.ListInferenceCallsSince(since, 50)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, c := range calls {
		if c.CallKind != "stream_chat" {
			continue
		}
		if c.Stream == "chat.bg_web" || c.Lane == "background" {
			t.Fatalf("web chat turn must not record background/chat.bg_web: %+v", c)
		}
		if c.Lane == "foreground" && c.Module == "chat" && c.Stream == "chat.web" && c.ChannelID == "general" && c.TopicID == top.ID && c.RoundNum == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected foreground chat.web stream_chat telemetry record, got %+v", calls)
	}
}
