package uidsl

import (
	"strings"
	"testing"
)

func TestCatalogSummary(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]string{
		`Chart("Jobs", [-1,0,4])`:                    "Jobs: 4 (latest)",
		`$/p = 0; Progress("Build", $/p)`:            "Build: 0%",
		`Callout("Ready", "Ship now", "ok")`:         "Ready — Ship now",
		`CodeBlock("echo {{ .Name }}", "sh")`:        "sh code snippet",
		`Accordion([Section("Details", Divider())])`: "Details",
	} {
		wp, err := CompileUIDSL(src, "", "")
		if err != nil || wp.Summary != want {
			t.Errorf("%s: summary %q, error %v", src, wp.Summary, err)
		}
	}
	wp, err := CompileUIDSL(`Form("Deploy", [Accordion([Section("Options", [TextField("name", default="api"), CheckBox("dry", default=true)])])])`, "", "")
	if err != nil {
		t.Fatal(err)
	}
	buttons, _ := ExtractA2UIActionButtons(wp.Data.(map[string]any))
	if len(buttons) != 1 || !strings.Contains(buttons[0].Prompt, "dry=true, name=api") {
		t.Fatalf("missing fields: %+v", buttons)
	}
}

func TestCatalogValidation(t *testing.T) {
	t.Parallel()
	for _, src := range []string{
		`Chart("Latency", [])`, `Chart("Latency", [1,"2"])`, `Chart("Latency", [1], variant="pie")`,
		`Chart("Latency", [1], labels=["a","b"])`, `$/data = [false]; Chart("Jobs", $/data)`,
		`Progress("Run", -1)`, `Progress("Run", 101)`, `Progress("Run", "50%")`,
		`Callout("", "empty")`, `Callout("Missing")`, `Callout("Oops","Bad","red")`,
		`Accordion([])`, `Accordion([Section("Empty",[])])`, `Accordion([Section("Cycle","c1")])`,
		`Accordion([Section("Missing","oops")])`, `CodeBlock("")`, `CodeBlock(2)`,
	} {
		if _, err := CompileUIDSL(src, "", ""); err == nil {
			t.Errorf("accepted %s", src)
		}
	}
	for _, comp := range []map[string]any{
		{"component": "Chart", "title": "Jobs", "values": make([]any, 121)},
		{"component": "Accordion", "sections": []any{map[string]any{"child": "root"}}},
		{"component": "Accordion", "sections": []any{map[string]any{"title": "Logs", "child": "root"}}},
	} {
		comp["id"] = "root"
		if _, err := BuildRenderA2UIPayload(map[string]any{"components": []any{comp}}); err == nil {
			t.Errorf("accepted %v", comp)
		}
	}
}
