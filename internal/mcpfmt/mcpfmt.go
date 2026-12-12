// Package mcpfmt formats compact, token-efficient MCP tool outputs and event summaries.
package mcpfmt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// PruneEmpty recursively omits nil, empty strings, empty maps, and empty slices
// while preserving false, 0, and top-level empty containers.
func PruneEmpty(v any) any {
	if v == nil {
		return nil
	}
	norm, ok := normalizeForPrune(v)
	if !ok {
		return v
	}
	switch x := norm.(type) {
	case map[string]any:
		return pruneMap(x)
	case []any:
		return pruneSlice(x)
	default:
		return x
	}
}

func normalizeForPrune(v any) (any, bool) {
	switch x := v.(type) {
	case map[string]any, []any, string, bool, json.Number,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64:
		return x, true
	case json.RawMessage:
		return decodeRawJSON(x)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		return decodeRawJSON(b)
	}
}

func decodeRawJSON(b []byte) (any, bool) {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, true
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, false
	}
	return out, true
}

func pruneValue(v any) (any, bool) {
	if v == nil {
		return nil, false
	}
	switch x := v.(type) {
	case string:
		if x == "" {
			return nil, false
		}
		return x, true
	case map[string]any:
		p := pruneMap(x)
		if len(p) == 0 {
			return nil, false
		}
		return p, true
	case []any:
		p := pruneSlice(x)
		if len(p) == 0 {
			return nil, false
		}
		return p, true
	default:
		return x, true
	}
}

func pruneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if pv, keep := pruneValue(v); keep {
			out[k] = pv
		}
	}
	return out
}

func pruneSlice(s []any) []any {
	out := make([]any, 0, len(s))
	for _, item := range s {
		if pv, keep := pruneValue(item); keep {
			out = append(out, pv)
		}
	}
	return out
}

// MarshalCompact prunes empty fields and encodes v as minified JSON without HTML escaping.
func MarshalCompact(v any) (string, error) {
	pruned := PruneEmpty(v)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(pruned); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// ToolResult constructs a standard MCP tool result with text content and optional pruned structuredContent.
func ToolResult(text string, structured any) map[string]any {
	out := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
	if structured != nil {
		out["structuredContent"] = PruneEmpty(structured)
	}
	return out
}

// FormatKV renders a shallow map as sorted key=value pairs, flattening one nested map level.
func FormatKV(m map[string]any, maxBytes int) string {
	if len(m) == 0 {
		return ""
	}
	pruned := pruneMap(m)
	if len(pruned) == 0 {
		return ""
	}
	keys := sortedMapKeys(pruned)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		switch sub := pruned[k].(type) {
		case map[string]any:
			for _, sk := range sortedMapKeys(sub) {
				if val := formatKVScalar(sub[sk]); val != "" {
					parts = append(parts, k+"."+sk+"="+val)
				}
			}
		default:
			if val := formatKVScalar(sub); val != "" {
				parts = append(parts, k+"="+val)
			}
		}
	}
	return TruncateUTF8(strings.Join(parts, " "), maxBytes)
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func formatKVScalar(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return collapseWhitespace(x)
	case bool:
		return strconv.FormatBool(x)
	case json.Number:
		return x.String()
	case []any:
		items := make([]string, 0, len(x))
		for _, item := range x {
			if s := formatKVScalar(item); s != "" {
				items = append(items, s)
			}
		}
		if len(items) == 0 {
			return ""
		}
		return "[" + strings.Join(items, ",") + "]"
	case map[string]any:
		if len(x) == 0 {
			return ""
		}
		b, err := MarshalCompact(x)
		if err != nil {
			return ""
		}
		return b
	default:
		return collapseWhitespace(fmt.Sprint(x))
	}
}

func collapseWhitespace(s string) string {
	if s == "" {
		return ""
	}
	return strings.Join(strings.Fields(s), " ")
}

// PreviewLargeJSON inspects a raw JSON object or array and returns a compact structural summary header.
func PreviewLargeJSON(raw string, maxBytes int) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return "", false
	}
	decoded, ok := decodeRawJSON([]byte(trimmed))
	if !ok || decoded == nil {
		return "", false
	}
	switch x := decoded.(type) {
	case map[string]any:
		keys := sortedMapKeys(x)
		var arrayNotes []string
		for _, k := range keys {
			if arr, isArr := x[k].([]any); isArr {
				arrayNotes = append(arrayNotes, fmt.Sprintf("%s=%d items", k, len(arr)))
			}
		}
		msg := "[json object"
		if len(keys) > 0 {
			msg += " keys=" + strings.Join(keys, ",")
		}
		if len(arrayNotes) > 0 {
			msg += "; " + strings.Join(arrayNotes, ", ")
		}
		msg += "]"
		return TruncateUTF8(msg, maxBytes), true
	case []any:
		itemKeySet := make(map[string]bool)
		limit := min(len(x), 5)
		for i := range limit {
			if row, isMap := x[i].(map[string]any); isMap {
				for k := range row {
					itemKeySet[k] = true
				}
			}
		}
		msg := fmt.Sprintf("[json array len=%d", len(x))
		if len(itemKeySet) > 0 {
			itemKeys := make([]string, 0, len(itemKeySet))
			for k := range itemKeySet {
				itemKeys = append(itemKeys, k)
			}
			sort.Strings(itemKeys)
			msg += "; item_keys=" + strings.Join(itemKeys, ",")
		}
		msg += "]"
		return TruncateUTF8(msg, maxBytes), true
	default:
		return "", false
	}
}

// TruncateUTF8 truncates s to at most maxBytes on a valid UTF-8 boundary, appending "…" if shortened.
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…"
	if maxBytes <= len(ellipsis) {
		n := maxBytes
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		return s[:n]
	}
	cut := maxBytes - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}
