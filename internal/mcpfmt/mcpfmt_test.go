package mcpfmt

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPruneEmptyAndMarshalCompact(t *testing.T) {
	t.Parallel()

	type sample struct {
		ID        int64          `json:"id"`
		OK        bool           `json:"ok"`
		Count     int            `json:"count"`
		EmptyStr  string         `json:"empty_str"`
		EmptyList []string       `json:"empty_list"`
		EmptyMap  map[string]any `json:"empty_map"`
		Nested    map[string]any `json:"nested"`
		URL       string         `json:"url"`
	}

	in := sample{
		ID:        9007199254740993,
		OK:        false,
		Count:     0,
		EmptyStr:  "",
		EmptyList: []string{},
		EmptyMap:  map[string]any{},
		Nested: map[string]any{
			"drop": nil,
			"keep": 0,
			"sub":  map[string]any{"blank": ""},
		},
		URL: "https://example.com?a=1&b=<2>",
	}

	out, err := MarshalCompact(in)
	if err != nil {
		t.Fatalf("MarshalCompact failed: %v", err)
	}
	if strings.Contains(out, "\n") || strings.Contains(out, "  ") {
		t.Fatalf("expected minified JSON, got %s", out)
	}
	if !strings.Contains(out, "9007199254740993") {
		t.Fatalf("expected int64 precision preserved, got %s", out)
	}
	if !strings.Contains(out, `"ok":false`) || !strings.Contains(out, `"count":0`) || !strings.Contains(out, `"keep":0`) {
		t.Fatalf("expected false and 0 preserved, got %s", out)
	}
	for _, dropped := range []string{"empty_str", "empty_list", "empty_map", "drop", "sub"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("expected empty field %q omitted, got %s", dropped, out)
		}
	}
	if !strings.Contains(out, "a=1&b=<2>") {
		t.Fatalf("expected HTML characters unescaped, got %s", out)
	}

	emptyObj, err := MarshalCompact(map[string]any{"blank": ""})
	if err != nil || emptyObj != "{}" {
		t.Fatalf("expected top-level empty object {}, got %q err=%v", emptyObj, err)
	}
	emptyArr, err := MarshalCompact([]any{})
	if err != nil || emptyArr != "[]" {
		t.Fatalf("expected top-level empty array [], got %q err=%v", emptyArr, err)
	}
}

func TestToolResultAndFormatKV(t *testing.T) {
	t.Parallel()

	res := ToolResult("ok line", map[string]any{"ok": false, "empty": ""})
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"text":"ok line"`) || !strings.Contains(string(raw), `"ok":false`) || strings.Contains(string(raw), "empty") {
		t.Fatalf("unexpected ToolResult: %s", string(raw))
	}

	kv := FormatKV(map[string]any{
		"z":      "line1\n\tline2",
		"empty":  "",
		"count":  0,
		"nested": map[string]any{"b": true, "a": "x", "drop": ""},
		"tags":   []any{"ops", "", "alert"},
	}, 0)
	want := "count=0 nested.a=x nested.b=true tags=[ops,alert] z=line1 line2"
	if kv != want {
		t.Fatalf("FormatKV mismatch:\ngot:  %q\nwant: %q", kv, want)
	}

	trunc := FormatKV(map[string]any{"msg": "hello🚀日本語world"}, 14)
	if !utf8.ValidString(trunc) || !strings.HasSuffix(trunc, "…") || len(trunc) > 14 {
		t.Fatalf("expected UTF-8 safe truncation <=14 bytes, got %q (len=%d)", trunc, len(trunc))
	}
}

func TestPreviewLargeJSON(t *testing.T) {
	t.Parallel()

	objSummary, ok := PreviewLargeJSON(`{"count":240,"rows":[{"id":1},{"id":2}]}`, 200)
	if !ok || objSummary != "[json object keys=count,rows; rows=2 items]" {
		t.Fatalf("unexpected object preview: ok=%v summary=%q", ok, objSummary)
	}

	arrSummary, ok := PreviewLargeJSON(`[{"id":1,"title":"a"},{"id":2,"type":"b"}]`, 200)
	if !ok || arrSummary != "[json array len=2; item_keys=id,title,type]" {
		t.Fatalf("unexpected array preview: ok=%v summary=%q", ok, arrSummary)
	}

	if _, ok := PreviewLargeJSON("plain text", 200); ok {
		t.Fatal("expected non-JSON to return ok=false")
	}
}
