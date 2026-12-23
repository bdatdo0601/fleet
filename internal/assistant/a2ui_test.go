package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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
