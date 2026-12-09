package assistant

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRenderUISubagentAndSelfHeal(t *testing.T) {
	t.Parallel()
	var llmCalls atomic.Int32
	var scenario atomic.Int32

	eng := openTestAssistantEngine(t, func(w http.ResponseWriter, r *http.Request) {
		n := llmCalls.Add(1)
		bodyBytes, _ := io.ReadAll(r.Body)
		bodyStr := string(bodyBytes)
		w.Header().Set("Content-Type", "application/json")

		var reply string
		switch scenario.Load() {
		case 1:
			// Delegated DSL mode.
			reply = `{"format":"dsl","summary":"2 sessions active.","dsl":"Column([Metric(\"Sessions\", 2), Button(\"Inspect\", prompt=\"Inspect sessions\")])"}`
		case 2:
			// Delegated HTML mode.
			reply = `{"format":"html","summary":"Latency chart.","html":"<svg viewBox=\"0 0 100 40\"><rect width=\"80\" height=\"20\" fill=\"var(--accent)\"/></svg>"}`
		case 3:
			// Self-heal: first call returns invalid DSL, second returns fixed DSL after error feedback.
			if n == 1 {
				reply = `{"format":"dsl","summary":"Broken","dsl":"BogusComponent(\"nope\")"}`
			} else {
				if !strings.Contains(bodyStr, "Previous output failed validation") {
					t.Errorf("expected retry prompt to include validation feedback, got %s", bodyStr)
				}
				reply = `{"format":"dsl","summary":"Recovered view.","dsl":"Column([Badge(\"Recovered\", tone=\"ok\")])"}`
			}
		case 4:
			// Persistent invalid output across both attempts.
			reply = `not valid json at all`
		case 5:
			// Mode mismatch (a2ui requested, html returned).
			reply = `{"format":"html","summary":"Wrong mode","html":"<div>hi</div>"}`
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": reply}},
			},
		})
	})

	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Widgets: &widgets}

	// 1. Direct DSL path makes zero LLM calls.
	rawDirect, _ := json.Marshal(map[string]any{
		"title":   "Direct DSL",
		"summary": "Zero latency",
		"dsl":     `Column([Text("Hello"), Button("OK", prompt="OK")])`,
	})
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui_direct",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_ui", Arguments: string(rawDirect)},
	}, tctx); err != nil {
		t.Fatalf("render_ui direct DSL failed: %v", err)
	}
	if llmCalls.Load() != 0 || len(widgets) != 1 || widgets[0].Kind != "a2ui" {
		t.Fatalf("expected 0 LLM calls and 1 a2ui widget, got calls=%d widgets=%+v", llmCalls.Load(), widgets)
	}

	// 2. Delegated DSL subagent path.
	scenario.Store(1)
	rawDelegated, _ := json.Marshal(map[string]any{
		"title":  "Agent Status",
		"intent": "Show active session count and inspect action",
		"data":   map[string]any{"sessions": 2},
	})
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui_sub_dsl",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_ui", Arguments: string(rawDelegated)},
	}, tctx); err != nil {
		t.Fatalf("render_ui delegated DSL failed: %v", err)
	}
	if llmCalls.Load() != 1 || len(widgets) != 2 || widgets[1].Kind != "a2ui" {
		t.Fatalf("unexpected delegated DSL result: calls=%d widgets=%+v", llmCalls.Load(), widgets)
	}

	// 3. Delegated HTML mode.
	scenario.Store(2)
	rawHTML, _ := json.Marshal(map[string]any{
		"title":  "Latency Chart",
		"intent": "Draw an SVG bar chart",
		"mode":   "html",
	})
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui_sub_html",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_ui", Arguments: string(rawHTML)},
	}, tctx); err != nil {
		t.Fatalf("render_ui html mode failed: %v", err)
	}
	if len(widgets) != 3 || widgets[2].Kind != "html" || !strings.Contains(widgets[2].HTML, "<svg") {
		t.Fatalf("unexpected delegated HTML widget: %+v", widgets[2])
	}

	// 4. Automatic self-heal retry.
	llmCalls.Store(0)
	scenario.Store(3)
	rawHeal, _ := json.Marshal(map[string]any{
		"title":  "Self Heal",
		"intent": "Render status badge",
		"mode":   "a2ui",
	})
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui_heal",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_ui", Arguments: string(rawHeal)},
	}, tctx); err != nil {
		t.Fatalf("render_ui self-heal failed: %v", err)
	}
	if llmCalls.Load() != 2 || len(widgets) != 4 || widgets[3].Summary != "Recovered view." {
		t.Fatalf("expected 2 LLM attempts and recovered widget, got calls=%d widgets=%+v", llmCalls.Load(), widgets)
	}

	// 5. Persistent failure and mode mismatch propagate errors.
	scenario.Store(4)
	if _, err := eng.execRenderUITool(t.Context(), map[string]any{"title": "Bad", "intent": "Fail"}, tctx); err == nil {
		t.Fatalf("expected persistent invalid JSON error")
	}
	scenario.Store(5)
	if _, err := eng.execRenderUITool(t.Context(), map[string]any{"title": "Mismatch", "intent": "Chart", "mode": "a2ui"}, tctx); err == nil {
		t.Fatalf("expected mode mismatch error")
	}
}
