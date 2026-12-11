package assistant

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

func openTestAssistantEngine(t *testing.T, handler http.HandlerFunc) *Engine {
	t.Helper()
	tmp := t.TempDir()
	var srvURL string
	if handler != nil {
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		srvURL = srv.URL
	}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if srvURL != "" {
		cfg := eng.Config()
		cfg.Enabled = true
		cfg.APIKey = "test-key"
		cfg.BaseURL = srvURL
		cfg.Models.DefaultChat = "test/model"
		cfg.Models.Fast = "test/model"
		cfg.Models.Frontier = "test/frontier"
		cfg.Routing.Mode = RoutingModeOff
		if _, err := eng.UpdateConfig(cfg, false); err != nil {
			t.Fatal(err)
		}
	}
	return eng
}

func TestRenderA2UIValidationAndNormalization(t *testing.T) {
	t.Parallel()
	eng := openTestAssistantEngine(t, nil)
	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "fleet-ops", Source: "chat", Config: eng.Config(), Widgets: &widgets}

	// 1. Compact render_a2ui call with data_model + case-insensitive component normalization.
	args1 := map[string]any{
		"title":   "CI Triage",
		"summary": "main CI failed on check",
		"data_model": map[string]any{
			"ci": map[string]any{"status": "Failing", "branch": "main"},
		},
		"components": []any{
			map[string]any{"id": "root", "component": "column", "children": []any{"m1", "b1", "btn1"}},
			map[string]any{"id": "m1", "component": "metric", "label": "Branch", "value": map[string]any{"path": "/ci/branch"}, "tone": "danger"},
			map[string]any{"id": "b1", "component": "badge", "text": "@ /ci/status", "tone": "danger"},
			map[string]any{"id": "btn1", "component": "button", "label": "Snooze 4h", "action": map[string]any{"prompt": "Snooze github.ci.failed for 4h"}},
		},
	}
	raw1, _ := json.Marshal(args1)
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "a2ui_1",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_a2ui", Arguments: string(raw1)},
	}, tctx); err != nil {
		t.Fatalf("render_a2ui failed: %v", err)
	}
	if len(widgets) != 1 || widgets[0].Kind != "a2ui" {
		t.Fatalf("expected 1 a2ui widget, got %+v", widgets)
	}
	dm, _ := widgets[0].Data.(map[string]any)
	if dm["version"] != uidsl.A2UIVersion || dm["root"] != "root" {
		t.Fatalf("unexpected canonical a2ui metadata: %+v", dm)
	}

	// 2. Standard A2UI v0.9 messages envelope (and v0.8 aliases) via render_card(kind="a2ui").
	args2 := map[string]any{
		"kind":  "a2ui",
		"title": "Envelope",
		"data": map[string]any{
			"messages": []any{
				map[string]any{"createSurface": map[string]any{"surfaceId": "s2", "root": "col1"}},
				map[string]any{"updateComponents": map[string]any{
					"surfaceId": "s2",
					"components": []any{
						map[string]any{"id": "col1", "component": "Column", "children": []any{"txt1"}},
						map[string]any{"id": "txt1", "component": "Text", "text": "@ /msg"},
					},
				}},
				map[string]any{"updateDataModel": map[string]any{"path": "/msg", "value": "All systems nominal"}},
			},
		},
	}
	raw2, _ := json.Marshal(args2)
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "a2ui_2",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_card", Arguments: string(raw2)},
	}, tctx); err != nil {
		t.Fatalf("render_card kind=a2ui failed: %v", err)
	}
	if len(widgets) != 2 || widgets[1].Kind != "a2ui" || !strings.Contains(widgets[1].Summary, "All systems nominal") {
		t.Fatalf("expected summarized envelope widget, got %+v", widgets[1])
	}

	// 3. Validation failures: missing root, dangling child, cycle, unknown component, external image URL.
	badCases := []map[string]any{
		{
			"title":      "Missing Root",
			"root":       "nope",
			"components": []any{map[string]any{"id": "t1", "component": "Text", "text": "hi"}},
		},
		{
			"title":      "Dangling Child",
			"root":       "c1",
			"components": []any{map[string]any{"id": "c1", "component": "Column", "children": []any{"missing"}}},
		},
		{
			"title": "Cycle",
			"root":  "c1",
			"components": []any{
				map[string]any{"id": "c1", "component": "Column", "children": []any{"c2"}},
				map[string]any{"id": "c2", "component": "Column", "children": []any{"c1"}},
			},
		},
		{
			"title":      "Unknown Component",
			"root":       "u1",
			"components": []any{map[string]any{"id": "u1", "component": "ScriptTag"}},
		},
		{
			"title":      "External Image",
			"root":       "img1",
			"components": []any{map[string]any{"id": "img1", "component": "Image", "url": "https://evil.example/a.png"}},
		},
	}
	for i, bad := range badCases {
		rawBad, _ := json.Marshal(bad)
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "bad",
			Type:     "function",
			Function: ToolCallFunction{Name: "render_a2ui", Arguments: string(rawBad)},
		}, tctx); err == nil {
			t.Fatalf("expected bad a2ui case %d (%s) to fail", i, bad["title"])
		}
	}

	// 4. Safe inline data:image/ URI and /v1/assistant/files/ image succeed.
	for _, safeURL := range []string{"data:image/png;base64,AAAA", "/v1/assistant/files/f-123"} {
		goodImg, _ := json.Marshal(map[string]any{
			"title":      "Img",
			"summary":    "Chart",
			"root":       "img1",
			"components": []any{map[string]any{"id": "img1", "component": "Image", "url": safeURL}},
		})
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "img_ok",
			Type:     "function",
			Function: ToolCallFunction{Name: "render_a2ui", Arguments: string(goodImg)},
		}, tctx); err != nil {
			t.Fatalf("expected safe image URL %q to succeed: %v", safeURL, err)
		}
	}

	// 5. Reject data:image/svg+xml data URIs (scriptable XML vector payload).
	for _, svgURI := range []string{
		"data:image/svg+xml;base64,PHN2Zy8+",
		"data:image/svg+xml;charset=utf-8,<svg xmlns='http://www.w3.org/2000/svg'/>",
	} {
		badSVG, _ := json.Marshal(map[string]any{
			"title":      "SVG",
			"summary":    "Reject",
			"root":       "img1",
			"components": []any{map[string]any{"id": "img1", "component": "Image", "url": svgURI}},
		})
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "img_svg",
			Type:     "function",
			Function: ToolCallFunction{Name: "render_a2ui", Arguments: string(badSVG)},
		}, tctx); err == nil {
			t.Fatalf("expected SVG data URI %q to be rejected", svgURI)
		}
	}
}

func TestRenderCardSchemaNormalizationAndErrors(t *testing.T) {
	t.Parallel()
	eng := openTestAssistantEngine(t, nil)
	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "fleet-ops", Source: "chat", Config: eng.Config(), Widgets: &widgets}

	// Normalize options alias and string items to canonical choices.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "c1",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_card", Arguments: `{"kind":"choices","title":"Pick","data":{"options":["Snooze 4h",{"title":"Mute","prompt":"Mute alerts"}]}}`},
	}, tctx); err != nil {
		t.Fatalf("expected normalized options choices to succeed: %v", err)
	}
	dm := widgets[0].Data.(map[string]any)
	chList := dm["choices"].([]any)
	c0 := chList[0].(map[string]any)
	c1 := chList[1].(map[string]any)
	if len(chList) != 2 || c0["label"] != "Snooze 4h" || c1["value"] != "Mute alerts" {
		t.Fatalf("unexpected normalized choices: %+v", chList)
	}

	// Malformed render_card shapes must fail with 400 instead of reaching UI raw JSON fallback.
	for _, badArgs := range []string{
		`{"kind":"choices","data":{"bad":123}}`,
		`{"kind":"agents","data":{"agents":[]}}`,
		`{"kind":"agenda","data":{"items":"wrong"}}`,
		`{"kind":"key_value","data":{}}`,
		`{"kind":"markdown","data":"   "}`,
	} {
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "bad_rc",
			Type:     "function",
			Function: ToolCallFunction{Name: "render_card", Arguments: badArgs},
		}, tctx); err == nil {
			t.Fatalf("expected malformed render_card %s to fail", badArgs)
		}
	}

	// Code Mode catalog exposes ui.render_a2ui.
	entries := eng.buildCodeCatalog(t.Context(), "fleet-ops", "", "")
	var found bool
	for _, ent := range entries {
		if ent.CallPath == "ui.render_a2ui" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected ui.render_a2ui in Code Mode catalog")
	}
}

func TestExtractFencedUIWidgets(t *testing.T) {
	t.Parallel()
	eng := openTestAssistantEngine(t, nil)

	raw := strings.Join([]string{
		"CI on `main` failed on commit `af84693`.",
		"",
		"```render_card",
		`{"kind":"choices","title":"CI failed","data":{"choices":[{"label":"Snooze 4h","value":"Snooze 4h"}]}}`,
		"```",
		"",
		"```a2ui",
		`{"title":"Snapshot","summary":"1 metric","root":"m1","components":[{"id":"m1","component":"Metric","label":"Failures","value":"3","tone":"danger"}]}`,
		"```",
		"",
		"```render_widget",
		`{"title":"Bar","summary":"Mini bar","html":"<svg viewBox=\"0 0 10 10\"><rect width=\"5\" height=\"5\"/></svg>"}`,
		"```",
		"",
		"```go",
		`fmt.Println("keep normal code blocks")`,
		"```",
		"",
		"```render_card",
		`{not valid json}`,
		"```",
	}, "\n")

	cleaned, rescued := extractFencedUIWidgets(eng, raw)
	if len(rescued) != 3 {
		t.Fatalf("expected 3 rescued widgets, got %d (%+v)", len(rescued), rescued)
	}
	if rescued[0].Kind != "choices" || rescued[1].Kind != "a2ui" || rescued[2].Kind != "html" {
		t.Fatalf("unexpected rescued widget kinds: %+v", rescued)
	}
	if strings.Contains(cleaned, "```a2ui") || strings.Contains(cleaned, "```render_widget") {
		t.Fatalf("expected valid UI fences stripped from cleaned text, got:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, `fmt.Println("keep normal code blocks")`) {
		t.Fatalf("expected normal go fence preserved, got:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, `{not valid json}`) {
		t.Fatalf("expected invalid render_card fence left intact, got:\n%s", cleaned)
	}
}

func TestTurnProsePreservationAndHistoryMarkers(t *testing.T) {
	t.Parallel()
	var round atomic.Int32
	eng := openTestAssistantEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch round.Add(1) {
		case 1:
			// Model writes full findings AND invokes render_a2ui in the same round.
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"CI failed on PR #99 due to lint error in router.go.\",\"tool_calls\":[{\"index\":0,\"id\":\"tc_ui\",\"type\":\"function\",\"function\":{\"name\":\"render_a2ui\",\"arguments\":\"{\\\"title\\\":\\\"PR #99\\\",\\\"summary\\\":\\\"Lint failed\\\",\\\"root\\\":\\\"b1\\\",\\\"components\\\":[{\\\"id\\\":\\\"b1\\\",\\\"component\\\":\\\"Button\\\",\\\"label\\\":\\\"Snooze 4h\\\",\\\"action\\\":{\\\"prompt\\\":\\\"Snooze 4h\\\"}}]}\"}}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			// Next round returns a stub pointing at "the card above".
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Card attached. Choose a button above.\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}
	})

	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: ch.ContextEpoch, Role: "user", Content: "check PR #99"}); err != nil {
		t.Fatal(err)
	}
	if err := eng.runAgentTurn(t.Context(), eng.Config(), *ch, "chat", "check PR #99", "", turnOptions{}); err != nil {
		t.Fatalf("runAgentTurn failed: %v", err)
	}
	msgs, err := eng.store.ListMessages("general", 10)
	if err != nil {
		t.Fatal(err)
	}
	last := msgs[len(msgs)-1]
	if last.Role != "assistant" || !strings.Contains(last.Content, "CI failed on PR #99 due to lint error in router.go.") {
		t.Fatalf("expected round-1 prose preserved instead of stub/empty, got %q", last.Content)
	}
	if len(last.Widgets) == 0 || last.Widgets[0].Kind != "a2ui" {
		t.Fatalf("expected a2ui widget attached, got %+v", last.Widgets)
	}

	// Verify buildChatTurnMessages appends [Attached UI: ...] marker on prior assistant turn.
	promptMsgs := eng.buildPromptMessages(t.Context(), *ch, msgs, DefaultAliases())
	var sawMarker bool
	for _, pm := range promptMsgs {
		if pm.Role == "assistant" {
			if s, ok := pm.Content.(string); ok && strings.Contains(s, `[Attached UI: a2ui "PR #99"`) {
				sawMarker = true
			}
		}
	}
	if !sawMarker {
		t.Fatalf("expected [Attached UI: ...] marker in conversation history, got %+v", promptMsgs)
	}
}

func TestSummarizeA2UIKeyValueVariants(t *testing.T) {
	t.Parallel()
	wp, err := uidsl.BuildRenderA2UIPayload(map[string]any{
		"title": "Session Stats",
		"components": []any{
			map[string]any{"id": "col", "component": "Column", "children": []any{"kv1", "kv2"}},
			map[string]any{"id": "kv1", "component": "KeyValue", "items": []any{"Antigravity: 40 sessions", "Claude: 6 sessions"}},
			map[string]any{"id": "kv2", "component": "KeyValue", "items": map[string]any{"laptop": "43", "workstation": "7"}},
		},
	})
	if err != nil {
		t.Fatalf("buildRenderA2UIPayload failed: %v", err)
	}
	if !strings.Contains(wp.Summary, "Antigravity: 40 sessions") || !strings.Contains(wp.Summary, "laptop: 43") {
		t.Fatalf("expected string and map KeyValue items in summary, got %q", wp.Summary)
	}
}
