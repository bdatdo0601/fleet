package uidsl

import (
	"strings"
	"testing"
)

func TestBuildRenderA2UIPayloadAndSummarize(t *testing.T) {
	wp, err := BuildRenderA2UIPayload(map[string]any{
		"title": "CI Triage",
		"data_model": map[string]any{
			"ci": map[string]any{"status": "Failing", "branch": "main"},
		},
		"components": []any{
			map[string]any{"id": "root", "component": "column", "children": []any{"m1", "b1", "kv1", "btn1"}},
			map[string]any{"id": "m1", "component": "metric", "label": "Branch", "value": map[string]any{"path": "/ci/branch"}},
			map[string]any{"id": "b1", "component": "badge", "text": "@ /ci/status"},
			map[string]any{"id": "kv1", "component": "key_value", "items": map[string]any{"owner": "platform"}},
			map[string]any{"id": "btn1", "component": "button", "label": "Snooze", "action": map[string]any{"prompt": "Snooze CI alert"}},
		},
	})
	if err != nil {
		t.Fatalf("BuildRenderA2UIPayload failed: %v", err)
	}
	if wp.Kind != "a2ui" || wp.Title != "CI Triage" {
		t.Fatalf("unexpected payload header: %+v", wp)
	}
	dm, ok := wp.Data.(map[string]any)
	if !ok || dm["version"] != A2UIVersion || dm["root"] != "root" {
		t.Fatalf("unexpected surface metadata: %+v", wp.Data)
	}
	if !strings.Contains(wp.Summary, "Branch: main") || !strings.Contains(wp.Summary, "[Failing]") || !strings.Contains(wp.Summary, "owner: platform") {
		t.Fatalf("unexpected auto summary: %q", wp.Summary)
	}

	// Messages envelope form.
	envWP, err := BuildRenderA2UIPayload(map[string]any{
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
	})
	if err != nil {
		t.Fatalf("BuildRenderA2UIPayload envelope failed: %v", err)
	}
	envData, _ := envWP.Data.(map[string]any)
	if sum := SummarizeA2UISurface(envData); !strings.Contains(sum, "All systems nominal") {
		t.Fatalf("expected resolved summary, got %q", sum)
	}

	// Error cases.
	for _, bad := range []map[string]any{
		{"title": "Empty"},
		{"title": "BadCatalog", "catalogId": "https://evil.example/cat.json", "components": []any{map[string]any{"id": "t1", "component": "Text", "text": "hi"}}},
		{"title": "MissingRoot", "root": "nope", "components": []any{map[string]any{"id": "t1", "component": "Text", "text": "hi"}}},
		{"title": "Dangling", "root": "c1", "components": []any{map[string]any{"id": "c1", "component": "Column", "children": []any{"missing"}}}},
		{"title": "Cycle", "root": "c1", "components": []any{
			map[string]any{"id": "c1", "component": "Column", "children": []any{"c2"}},
			map[string]any{"id": "c2", "component": "Column", "children": []any{"c1"}},
		}},
		{"title": "BadImage", "root": "img1", "components": []any{map[string]any{"id": "img1", "component": "Image", "url": "https://evil.example/a.png"}}},
	} {
		if _, err := BuildRenderA2UIPayload(bad); err == nil {
			t.Fatalf("expected error for %+v", bad)
		}
	}
}

func TestBuildAskFormTableDashboardAndActions(t *testing.T) {
	formWP, err := BuildAskFormPayload(map[string]any{
		"title":        "Deploy",
		"submit_label": "Go",
		"cancel_label": "Cancel",
		"action_name":  "deploy",
		"fields": []any{
			map[string]any{"name": "env", "label": "Env", "type": "select", "options": []any{"staging", "prod"}, "default": "prod"},
			map[string]any{"name": "notes", "label": "Notes", "type": "textarea", "rows": 3},
			map[string]any{"name": "dry_run", "label": "Dry Run", "type": "checkbox", "default": true},
			map[string]any{"name": "replicas", "label": "Replicas", "type": "slider", "min": 1, "max": 5, "default": 2},
			map[string]any{"name": "date", "label": "Date", "type": "date"},
		},
	})
	if err != nil {
		t.Fatalf("BuildAskFormPayload failed: %v", err)
	}
	formData, _ := formWP.Data.(map[string]any)
	dm := A2UIDataModelMap(formData)
	if dm["env"] != "prod" || dm["dry_run"] != true {
		t.Fatalf("unexpected dataModel defaults: %+v", dm)
	}
	btns, hasInputs := ExtractA2UIActionButtons(formData)
	if !hasInputs || len(btns) != 2 || btns[0].Label != "Go" || !strings.Contains(btns[0].Prompt, "env=prod") {
		t.Fatalf("unexpected action buttons: hasInputs=%v btns=%+v", hasInputs, btns)
	}

	if _, err := BuildAskFormPayload(map[string]any{"title": "NoFields"}); err == nil {
		t.Fatal("expected BuildAskFormPayload without fields to fail")
	}

	tblWP, err := BuildRenderTablePayload(map[string]any{
		"title":             "PRs",
		"columns":           []any{"ID", "State"},
		"rows":              []any{[]any{"#1", "Open"}},
		"row_action_prompt": "Open {{0}}",
		"actions":           []any{map[string]any{"label": "Refresh", "prompt": "Refresh PRs"}},
	})
	if err != nil {
		t.Fatalf("BuildRenderTablePayload failed: %v", err)
	}
	if !strings.Contains(tblWP.Summary, "1 rows") {
		t.Fatalf("unexpected table summary: %q", tblWP.Summary)
	}
	if _, err := BuildRenderTablePayload(map[string]any{"title": "Empty"}); err == nil {
		t.Fatal("expected BuildRenderTablePayload without columns to fail")
	}

	dashWP, err := BuildRenderDashboardPayload(map[string]any{
		"title":   "Overview",
		"tabs":    true,
		"metrics": []any{map[string]any{"label": "Nodes", "value": "4/4", "tone": "ok"}},
		"sections": []any{
			map[string]any{"title": "Status", "badges": []any{"healthy"}, "markdown": "All good"},
			map[string]any{"title": "Host", "items": map[string]any{"CPU": "12%"}},
		},
	})
	if err != nil {
		t.Fatalf("BuildRenderDashboardPayload failed: %v", err)
	}
	dashData, _ := dashWP.Data.(map[string]any)
	hasTabs := false
	for _, c := range A2UIComponentList(dashData) {
		if strArg(c, "component") == "Tabs" {
			hasTabs = true
		}
	}
	if !hasTabs {
		t.Fatalf("expected Tabs component in dashboard: %+v", A2UIComponentList(dashData))
	}
	if _, err := BuildRenderDashboardPayload(map[string]any{"title": "Empty"}); err == nil {
		t.Fatal("expected empty BuildRenderDashboardPayload to fail")
	}
}

func TestCompileUIDSL(t *testing.T) {
	dsl := `
hdr = Row([Metric("PRs", 3, delta="+1"), Badge("Ready", tone="ok")])
form = Form("Confirm", [Select("env", ["staging", "prod"], default="prod")], submit="Run", action="run_job")
root = Column([hdr, form, Button("Help", prompt="Show help")])
`
	wp, err := CompileUIDSL(dsl, "Console", "")
	if err != nil {
		t.Fatalf("CompileUIDSL failed: %v", err)
	}
	if wp.Kind != "a2ui" || wp.Title != "Console" {
		t.Fatalf("unexpected widget: %+v", wp)
	}
	dataMap, _ := wp.Data.(map[string]any)
	btns, hasInputs := ExtractA2UIActionButtons(dataMap)
	if !hasInputs || len(btns) != 2 || !strings.Contains(btns[0].Prompt, "[A2UI: run_job] env=prod") {
		t.Fatalf("unexpected compiled buttons: hasInputs=%v btns=%+v", hasInputs, btns)
	}

	for _, bad := range []string{"", `Unknown("x")`, `Column([missing])`, `Text("unterminated`} {
		if _, err := CompileUIDSL(bad, "Bad", ""); err == nil {
			t.Fatalf("expected CompileUIDSL(%q) to fail", bad)
		}
	}
}

func TestHasA2UIInteractiveElements(t *testing.T) {
	t.Parallel()
	readOnly := map[string]any{
		"root": "col",
		"components": []any{
			map[string]any{"id": "col", "component": "Column", "children": []any{"m1", "t1"}},
			map[string]any{"id": "m1", "component": "Metric", "label": "PRs", "value": "3"},
			map[string]any{"id": "t1", "component": "Table", "columns": []any{"ID"}, "rows": []any{[]any{"1"}}},
		},
	}
	if HasA2UIInteractiveElements(readOnly) {
		t.Fatal("expected read-only A2UI surface to be non-interactive")
	}

	withRowAction := map[string]any{
		"root": "t1",
		"components": []any{
			map[string]any{
				"id":        "t1",
				"component": "Table",
				"columns":   []any{"ID"},
				"rows":      []any{[]any{"1"}},
				"rowAction": map[string]any{"prompt": "Open {{0}}"},
			},
		},
	}
	if !HasA2UIInteractiveElements(withRowAction) {
		t.Fatal("expected A2UI table with rowAction to be interactive")
	}

	withBtn := map[string]any{
		"root": "btn",
		"components": []any{
			map[string]any{"id": "btn", "component": "Button", "label": "Retry", "action": map[string]any{"prompt": "Retry CI"}},
		},
	}
	if !HasA2UIInteractiveElements(withBtn) {
		t.Fatal("expected A2UI surface with Button to be interactive")
	}
}
