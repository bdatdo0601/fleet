package assistant

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

func TestSemanticUIToolsAskFormTableDashboard(t *testing.T) {
	t.Parallel()
	eng := openTestAssistantEngine(t, nil)
	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Widgets: &widgets}

	// 1. ask_form covering all supported field types, defaults, and cancel button.
	formArgs := map[string]any{
		"title":        "Deploy Service",
		"description":  "Configure release parameters.",
		"submit_label": "Deploy Now",
		"cancel_label": "Skip",
		"action_name":  "deploy_service",
		"fields": []any{
			map[string]any{"name": "service_name", "label": "Service", "type": "text", "default": "api"},
			map[string]any{"name": "notes", "label": "Notes", "type": "textarea", "rows": 4},
			map[string]any{"name": "port", "label": "Port", "type": "number", "default": 8080},
			map[string]any{"name": "token", "label": "Token", "type": "password"},
			map[string]any{"name": "env", "label": "Environment", "type": "select", "options": []any{"staging", "prod"}, "default": "staging"},
			map[string]any{"name": "regions", "label": "Regions", "type": "multiselect", "options": []any{"us-east", "eu-west"}},
			map[string]any{"name": "dry_run", "label": "Dry Run", "type": "checkbox", "default": true},
			map[string]any{"name": "replicas", "label": "Replicas", "type": "slider", "min": 1, "max": 10, "step": 1, "default": 3},
			map[string]any{"name": "ship_date", "label": "Date", "type": "date"},
			map[string]any{"name": "ship_time", "label": "Time", "type": "time"},
			map[string]any{"name": "window", "label": "Window", "type": "datetime"},
		},
	}
	rawForm, _ := json.Marshal(formArgs)
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "tc_form",
		Type:     "function",
		Function: ToolCallFunction{Name: "ask_form", Arguments: string(rawForm)},
	}, tctx); err != nil {
		t.Fatalf("ask_form failed: %v", err)
	}
	if len(widgets) != 1 || widgets[0].Kind != "a2ui" {
		t.Fatalf("expected 1 a2ui widget from ask_form, got %+v", widgets)
	}
	dataMap, _ := widgets[0].Data.(map[string]any)
	dm := uidsl.A2UIDataModelMap(dataMap)
	if dm["service_name"] != "api" || dm["dry_run"] != true {
		t.Fatalf("expected initialized dataModel defaults, got %+v", dm)
	}
	btns, hasInputs := uidsl.ExtractA2UIActionButtons(dataMap)
	if !hasInputs || len(btns) != 2 || btns[0].Label != "Deploy Now" || btns[1].Label != "Skip" {
		t.Fatalf("expected submit+cancel buttons and inputs, got hasInputs=%v btns=%+v", hasInputs, btns)
	}
	if !strings.Contains(btns[0].Prompt, "[A2UI: deploy_service]") || !strings.Contains(btns[0].Prompt, "env=staging") {
		t.Fatalf("expected bound context in submit prompt, got %q", btns[0].Prompt)
	}

	// ask_form error cases.
	for _, bad := range []map[string]any{
		{"fields": []any{map[string]any{"name": "x"}}},
		{"title": "Empty"},
		{"title": "NoOpts", "fields": []any{map[string]any{"name": "env", "type": "select"}}},
		{"title": "BadType", "fields": []any{map[string]any{"name": "x", "type": "hex_color"}}},
	} {
		if _, err := uidsl.BuildAskFormPayload(bad); err == nil {
			t.Fatalf("expected ask_form error for %+v", bad)
		}
	}

	// 2. render_table.
	rawTable, _ := json.Marshal(map[string]any{
		"title":             "Active PRs",
		"columns":           []any{"PR", "Status"},
		"rows":              []any{[]any{"#36", "Merged"}, []any{"#37", "Open"}},
		"row_action_prompt": "Inspect PR {{0}}",
		"actions":           []any{map[string]any{"label": "Refresh", "prompt": "Refresh PR list"}},
	})
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "tc_table",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_table", Arguments: string(rawTable)},
	}, tctx); err != nil {
		t.Fatalf("render_table failed: %v", err)
	}
	if len(widgets) != 2 || widgets[1].Kind != "a2ui" || !strings.Contains(widgets[1].Summary, "2 rows") {
		t.Fatalf("unexpected render_table widget: %+v", widgets[1])
	}
	if _, err := uidsl.BuildRenderTablePayload(map[string]any{"title": "NoCols"}); err == nil {
		t.Fatalf("expected render_table without columns to fail")
	}

	// 3. render_dashboard (stacked and tabbed modes).
	for _, tabbed := range []bool{false, true} {
		rawDash, _ := json.Marshal(map[string]any{
			"title":   "Ops Overview",
			"tabs":    tabbed,
			"metrics": []any{map[string]any{"label": "Nodes", "value": "4/4", "tone": "ok"}},
			"sections": []any{
				map[string]any{"title": "Alerts", "tone": "warn", "badges": []any{"1 warning"}, "markdown": "Check CI"},
				map[string]any{"title": "Host", "items": map[string]any{"CPU": "18%", "Mem": "42%"}, "table": map[string]any{"columns": []any{"Svc", "State"}, "rows": []any{[]any{"fleet", "up"}}}},
			},
		})
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "tc_dash",
			Type:     "function",
			Function: ToolCallFunction{Name: "render_dashboard", Arguments: string(rawDash)},
		}, tctx); err != nil {
			t.Fatalf("render_dashboard (tabs=%v) failed: %v", tabbed, err)
		}
	}
	lastDash, _ := widgets[len(widgets)-1].Data.(map[string]any)
	comps := uidsl.A2UIComponentList(lastDash)
	hasTabs := false
	for _, c := range comps {
		if strArg(c, "component") == "Tabs" {
			hasTabs = true
		}
	}
	if !hasTabs {
		t.Fatalf("expected Tabs component in tabbed render_dashboard, got %+v", comps)
	}
	if _, err := uidsl.BuildRenderDashboardPayload(map[string]any{"title": "Empty"}); err == nil {
		t.Fatalf("expected empty render_dashboard to fail")
	}
}

func TestOpenUIDSLCompilerRescueAndCatalog(t *testing.T) {
	t.Parallel()
	dsl := `
# Header metrics and interactive form
hdr = Row([Metric("Open PRs", 2, delta="+1", tone="info"), Badge("Healthy", tone="ok")])
details = Tab("Summary", [KeyValue([{"key": "Branch", "value": "main"}]), Divider(), Text("Ready to ship", variant="caption", markdown=true)])
tbl = Tab("Checks", Table(["Job", "Result"], [["lint", "pass"], ["test", "pass"]], row_action="Inspect job"))
tabs = Tabs([details, tbl])
form = Form("Approve Release", [
  Select("env", ["staging", "prod"], label="Target", default="prod"),
  MultiSelect("checks", ["lint", "race"], label="Run", default=["lint"]),
  CheckBox("notify", label="Notify Discord", default=true),
  Slider("rollout", 10, 100, label="Rollout %", default=50, step=10),
  DateInput("date", label="Release Date", default="2026-12-07"),
  TextArea("notes", label="Notes", default="Ship it")
], submit="Ship", cancel="Hold", action="release_ship")
root = Column([hdr, tabs, form, Button("Refresh", prompt="Refresh release status", variant="ghost")])
`
	wp, err := uidsl.CompileUIDSL(dsl, "Release Console", "")
	if err != nil {
		t.Fatalf("compileUIDSL failed: %v", err)
	}
	if wp.Kind != "a2ui" || wp.Title != "Release Console" {
		t.Fatalf("unexpected widget payload: %+v", wp)
	}
	dmMap, _ := wp.Data.(map[string]any)
	btns, hasInputs := uidsl.ExtractA2UIActionButtons(dmMap)
	if !hasInputs || len(btns) != 3 {
		t.Fatalf("expected 3 buttons (Ship, Hold, Refresh) + inputs, got hasInputs=%v btns=%+v", hasInputs, btns)
	}
	if !strings.Contains(btns[0].Prompt, "[A2UI: release_ship]") || !strings.Contains(btns[0].Prompt, "env=prod") || !strings.Contains(btns[0].Prompt, "rollout=50") {
		t.Fatalf("expected Form macro to auto-collect input fields into Submit context, got %q", btns[0].Prompt)
	}

	// render_a2ui with dsl parameter.
	wpDirect, err := uidsl.BuildRenderA2UIPayload(map[string]any{
		"title":   "Quick Status",
		"summary": "All green.",
		"dsl":     `Column([Text("Status OK"), Button("Ping", prompt="Ping")])`,
	})
	if err != nil || wpDirect.Kind != "a2ui" {
		t.Fatalf("render_a2ui dsl failed: wp=%+v err=%v", wpDirect, err)
	}

	// Rescue ```ui and ```openui fences in Markdown output.
	md := "Summary text.\n\n```ui\nColumn([Badge(\"Ready\", tone=\"ok\"), Button(\"Go\", prompt=\"Go\")])\n```\n\n```openui\nText(\"Second view\")\n```\n"
	cleaned, rescued := extractFencedUIWidgets(nil, md)
	if len(rescued) != 2 || rescued[0].Kind != "a2ui" || rescued[1].Kind != "a2ui" {
		t.Fatalf("expected 2 rescued DSL widgets, got %+v", rescued)
	}
	if strings.Contains(cleaned, "```ui") || strings.Contains(cleaned, "```openui") {
		t.Fatalf("expected DSL fences stripped from markdown, got:\n%s", cleaned)
	}

	// Error cases.
	for _, bad := range []string{
		"",
		`UnknownWidget("hi")`,
		`Column([undefinedVar])`,
		`Text("unterminated`,
		`Column([Text("ok")`,
	} {
		if _, err := uidsl.CompileUIDSL(bad, "Bad", ""); err == nil {
			t.Fatalf("expected compileUIDSL(%q) to fail", bad)
		}
	}

	// Code Mode catalog exposes ui.ask_form, ui.render_table, ui.render_dashboard, ui.render_ui.
	eng := openTestAssistantEngine(t, nil)
	cat := eng.buildCodeCatalog(t.Context(), "general", "", "auto")
	seen := map[string]bool{}
	for _, ent := range cat {
		seen[ent.CallPath] = true
	}
	for _, want := range []string{"ui.ask_form", "ui.render_table", "ui.render_dashboard", "ui.render_ui"} {
		if !seen[want] {
			t.Fatalf("expected %s in Code Mode catalog", want)
		}
	}
}

func TestUIDSLDiamondDAGAndDepthCap(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString(`leaf = Column([TextArea("leaf_in", label="Leaf", default="ok")])` + "\n")
	prev := "leaf"
	// 24 levels of diamond reuse: 2^24 = 16M paths without memoization, trivial with visited map.
	for i := range 24 {
		cur := "n" + string(rune('a'+i))
		b.WriteString(cur + " = Column([" + prev + ", " + prev + "])\n")
		prev = cur
	}
	b.WriteString(`Form("Submit", [` + prev + `], submit="Go", action="submit_dag")`)
	wp, err := uidsl.CompileUIDSL(b.String(), "Diamond DAG", "Fast memoized walk")
	if err != nil {
		t.Fatalf("expected diamond DAG to compile quickly, got %v", err)
	}
	dataMap := wp.Data.(map[string]any)
	btns, hasInputs := uidsl.ExtractA2UIActionButtons(dataMap)
	if !hasInputs || len(btns) == 0 || !strings.Contains(btns[0].Prompt, "leaf_in=ok") {
		t.Fatalf("expected memoized field walk to collect leaf_in=ok, hasInputs=%v btns=%+v", hasInputs, btns)
	}

	// Depth > maxUIDSLFieldWalkDepth (64) terminates cleanly and caps field walk without stack overflow.
	var deep strings.Builder
	deep.WriteString(`deep0 = Column([TextArea("deep_in", label="Deep", default="hidden")])` + "\n")
	prevDeep := "deep0"
	for i := 1; i <= 70; i++ {
		cur := fmt.Sprintf("deep%d", i)
		fmt.Fprintf(&deep, "%s = Column([%s])\n", cur, prevDeep)
		prevDeep = cur
	}
	deep.WriteString(`Form("Deep", [` + prevDeep + `], submit="Go", action="submit_deep")`)
	wpDeep, err := uidsl.CompileUIDSL(deep.String(), "Deep DAG", "")
	if err != nil {
		t.Fatalf("expected deep DAG to compile safely, got %v", err)
	}
	deepBtns, _ := uidsl.ExtractA2UIActionButtons(wpDeep.Data.(map[string]any))
	if len(deepBtns) == 0 || strings.Contains(deepBtns[0].Prompt, "deep_in=") {
		t.Fatalf("expected depth > 64 field walk to stop collecting beyond cap, got %+v", deepBtns)
	}
}

func TestA2UIExpressAndInlineExtraction(t *testing.T) {
	t.Parallel()
	express := `<a2ui>
$/flight/number = "NH 105"
$/flight/gate = "B12"
root = Card(Column([
  Text($/flight/number),
  Text($/flight/gate, "caption"),
  Button(Text("Board now"), action=Event("check_in", {flight: $/flight/number}))
]))
</a2ui>`
	wp, err := uidsl.CompileUIDSL(express, "Flight Pass", "")
	if err != nil {
		t.Fatalf("CompileUIDSL(express) failed: %v", err)
	}
	if wp.Kind != "a2ui" {
		t.Fatalf("expected a2ui widget, got %+v", wp)
	}
	dataMap, _ := wp.Data.(map[string]any)
	dm := uidsl.A2UIDataModelMap(dataMap)
	flightMap, _ := dm["flight"].(map[string]any)
	if flightMap["number"] != "NH 105" || flightMap["gate"] != "B12" {
		t.Fatalf("unexpected flight dataModel: %+v", dm)
	}
	btns, _ := uidsl.ExtractA2UIActionButtons(dataMap)
	if len(btns) != 1 || btns[0].Label != "Board now" || btns[0].Prompt != "[A2UI: check_in] flight=NH 105" {
		t.Fatalf("unexpected action button extraction: %+v", btns)
	}
	sum := uidsl.SummarizeA2UISurface(dataMap)
	if !strings.Contains(sum, "NH 105") || !strings.Contains(sum, "B12") {
		t.Fatalf("expected SummarizeA2UISurface to resolve bound text, got %q", sum)
	}

	// Trailing $/ assignment must not clobber root, and Express input bindings + List/Icon/Image compile.
	richExpress := `
$/user/email = "ada@fleet.local"
$/items = ["a", "b"]
row = Row([Icon("check"), Text("Item")])
root = Column([
  Image("/v1/assistant/files/chart.png", alt="Chart"),
  List(row, path=$/items),
  TextField(label="Email", value=$/user/email)
])
$/extra = "kept"
`
	wpRich, err := uidsl.CompileUIDSL(richExpress, "Rich Express", "")
	if err != nil {
		t.Fatalf("CompileUIDSL(richExpress) failed: %v", err)
	}
	richMap, _ := wpRich.Data.(map[string]any)
	richDM := uidsl.A2UIDataModelMap(richMap)
	userMap, _ := richDM["user"].(map[string]any)
	if userMap["email"] != "ada@fleet.local" || richDM["extra"] != "kept" {
		t.Fatalf("unexpected rich dataModel: %+v", richDM)
	}

	// Rescuing inline <a2ui> blocks and ```a2ui / ```a2ui-express fences while ignoring ```text blocks.
	md := strings.Join([]string{
		"Flight update:",
		"<a2ui>",
		`$/flight/number = "NH 105"`,
		`root = Text($/flight/number)`,
		"</a2ui>",
		"",
		"```a2ui",
		`Badge("On Time", tone="ok")`,
		"```",
		"",
		"```a2ui-express",
		`Metric("Gate", "B12")`,
		"```",
		"",
		"```text",
		"<a2ui>Text(\"not extracted\")</a2ui>",
		"```",
	}, "\n")
	cleaned, rescued := extractFencedUIWidgets(nil, md)
	if len(rescued) != 3 {
		t.Fatalf("expected 3 rescued widgets (inline + 2 fences), got %d: %+v", len(rescued), rescued)
	}
	if !strings.Contains(cleaned, "```text\n<a2ui>Text(\"not extracted\")</a2ui>\n```") {
		t.Fatalf("expected <a2ui> inside ```text fence to remain intact, got:\n%s", cleaned)
	}
	if strings.Contains(cleaned, `$/flight/number = "NH 105"`) || strings.Contains(cleaned, "```a2ui") {
		t.Fatalf("expected rescued <a2ui> blocks stripped from markdown, got:\n%s", cleaned)
	}
}

func TestNativeDashboardExpress(t *testing.T) {
	t.Parallel()
	src := `<a2ui>
$/times = [34, 29, 38, 23]
root = Column([
  Chart("Build time (s)", $/times, variant="line", labels=["Mon","Tue","Wed","Thu"]),
  Progress("Rollout", 75, tone="ok"),
  Callout("Pending", "One host still needs an update.", tone="warn"),
  Accordion([Section("Check hosts", CodeBlock("fleet status", language="sh"))])
])
</a2ui>`
	widget, err := compileUISubagentResponse(src, "Release", "", "auto")
	if err != nil {
		t.Fatal(err)
	}
	if widget.Kind != "a2ui" || !strings.Contains(widget.Summary, "Rollout: 75%") {
		t.Fatalf("unexpected widget: %+v", widget)
	}
	data := widget.Data.(map[string]any)
	var kinds []string
	for _, comp := range uidsl.A2UIComponentList(data) {
		kinds = append(kinds, strArg(comp, "component"))
	}
	if got := strings.Join(kinds, ","); got != "Chart,Progress,Callout,CodeBlock,Accordion,Column" {
		t.Fatalf("unexpected components: %s", got)
	}
	if uidsl.HasA2UIInteractiveElements(data) {
		t.Fatal("local disclosure and copy controls should not require a chat response")
	}
}
