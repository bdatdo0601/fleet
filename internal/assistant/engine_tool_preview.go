package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

var reDataURIBase64 = regexp.MustCompile(`(?i)data:[a-z0-9.+/-]+;base64,[A-Za-z0-9+/=_-]+`)

func isSensitiveArgKey(key string) bool {
	low := strings.ToLower(strings.TrimSpace(key))
	for _, tok := range []string{"password", "passwd", "secret", "token", "api_key", "apikey", "auth", "cookie", "credential", "private_key", "bearer"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func scalarArgString(v any) (string, bool) {
	switch val := v.(type) {
	case string:
		s := strings.Join(strings.Fields(val), " ")
		if s == "" {
			return "", false
		}
		return s, true
	case float64:
		return fmt.Sprintf("%g", val), true
	case int:
		return fmt.Sprintf("%d", val), true
	case int64:
		return fmt.Sprintf("%d", val), true
	case bool:
		return fmt.Sprintf("%t", val), true
	default:
		return "", false
	}
}

func cleanToolArgSummary(s string) string {
	return truncateText(strings.Join(strings.Fields(s), " "), 80)
}

func summarizeExecToolArgs(parsed map[string]any) string {
	var cmd string
	if rawArgv, ok := parsed["argv"].([]any); ok && len(rawArgv) > 0 {
		parts := make([]string, 0, len(rawArgv))
		for _, it := range rawArgv {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		}
		cmd = strings.Join(parts, " ")
	}
	if cmd == "" {
		cmd = cmp.Or(strArg(parsed, "command"), strArg(parsed, "cmd"))
	}
	if cmd == "" {
		return ""
	}
	if mount := strArg(parsed, "mount"); mount != "" {
		return cleanToolArgSummary(mount + ": " + cmd)
	}
	return cleanToolArgSummary(cmd)
}

func summarizeFileToolArgs(parsed map[string]any) (string, bool) {
	p := cmp.Or(strArg(parsed, "path"), strArg(parsed, "file_path"))
	mount := strArg(parsed, "mount")
	switch {
	case mount != "" && p != "":
		return cleanToolArgSummary(mount + ":" + p), true
	case p != "":
		return cleanToolArgSummary(p), true
	case mount != "":
		return cleanToolArgSummary(mount), true
	default:
		return "", false
	}
}

func summarizeGenericToolArgs(parsed map[string]any) string {
	priorityKeys := []string{
		"query", "q", "term", "search", "url", "uri", "restaurant",
		"name", "title", "location", "city", "channel", "topic",
		"session_id", "device", "server", "action", "path",
		"command", "prompt", "message", "id", "date",
	}
	var vals []string
	seen := make(map[string]struct{})
	for _, k := range priorityKeys {
		if isSensitiveArgKey(k) {
			continue
		}
		if s, ok := scalarArgString(parsed[k]); ok {
			seen[k] = struct{}{}
			vals = append(vals, s)
			if len(vals) >= 2 {
				return cleanToolArgSummary(strings.Join(vals, ", "))
			}
		}
	}
	if len(vals) > 0 {
		return cleanToolArgSummary(strings.Join(vals, ", "))
	}

	keys := make([]string, 0, len(parsed))
	for k := range parsed {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if _, ok := seen[k]; ok || isSensitiveArgKey(k) {
			continue
		}
		if s, ok := scalarArgString(parsed[k]); ok {
			vals = append(vals, fmt.Sprintf("%s=%s", k, s))
			if len(vals) >= 2 {
				break
			}
		}
	}
	return cleanToolArgSummary(strings.Join(vals, ", "))
}

func summarizeToolCallArgs(toolName, argsJSON string) string {
	raw := strings.TrimSpace(argsJSON)
	if raw == "" || raw == "{}" {
		return ""
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || len(parsed) == 0 {
		return ""
	}
	if summarizer := lookupToolArgSummarizer(toolName); summarizer != nil {
		if s, ok := summarizer(parsed); ok {
			return s
		}
	}
	return summarizeGenericToolArgs(parsed)
}

func redactSensitiveValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveArgKey(k) {
				out[k] = "[redacted]"
				continue
			}
			out[k] = redactSensitiveValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactSensitiveValue(item)
		}
		return out
	case string:
		cleaned := reDataURIBase64.ReplaceAllString(val, "[base64 omitted]")
		return truncateText(cleaned, 600)
	default:
		return v
	}
}

func scrubOnePasswordStoreArgsJSON(rawArgs string) string {
	raw := strings.TrimSpace(rawArgs)
	if raw == "" || raw == "{}" {
		return cmp.Or(raw, "{}")
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(raw), &parsed) != nil || len(parsed) == 0 {
		return "{}"
	}
	out := maps.Clone(parsed)
	for k, v := range out {
		if k == "fields" {
			if fieldMap, ok := v.(map[string]any); ok {
				redactedFields := make(map[string]any, len(fieldMap))
				for fk := range fieldMap {
					redactedFields[fk] = "[redacted]"
				}
				out[k] = redactedFields
			}
			continue
		}
		if isSensitiveArgKey(k) {
			out[k] = "[redacted]"
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func scrubToolArgsJSONForStorage(toolName, rawArgs string) string {
	if strings.TrimSpace(toolName) == "onepassword_store_item" {
		return scrubOnePasswordStoreArgsJSON(rawArgs)
	}
	return rawArgs
}

func formatToolArgsPreviewForTool(toolName, argsJSON string) string {
	return formatToolArgsPreview(scrubToolArgsJSONForStorage(toolName, argsJSON))
}

func formatToolArgsPreview(argsJSON string) string {
	raw := strings.TrimSpace(argsJSON)
	if raw == "" || raw == "{}" {
		return ""
	}
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		cleaned := reDataURIBase64.ReplaceAllString(raw, "[base64 omitted]")
		return truncateText(cleaned, maxToolArgsPreviewBytes)
	}
	redacted := redactSensitiveValue(parsed)
	formatted, err := json.MarshalIndent(redacted, "", "  ")
	if err != nil {
		return truncateText(raw, maxToolArgsPreviewBytes)
	}
	text := strings.TrimSpace(string(formatted))
	if text == "" || text == "{}" || text == "null" {
		return ""
	}
	return truncateText(text, maxToolArgsPreviewBytes)
}

func formatToolOutputPreview(outStr string) string {
	raw := strings.TrimSpace(outStr)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[") {
		var parsed any
		if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
			redacted := redactSensitiveValue(parsed)
			if formatted, mErr := json.MarshalIndent(redacted, "", "  "); mErr == nil {
				return truncateText(strings.TrimSpace(string(formatted)), maxToolOutputPreviewBytes)
			}
		}
	}
	cleaned := reDataURIBase64.ReplaceAllString(raw, "[base64 omitted]")
	return truncateText(cleaned, maxToolOutputPreviewBytes)
}

func buildToolStepsWidget(steps []ToolStep, reasoning string, notes []string) WidgetPayload {
	capped := steps
	if len(capped) > maxRunStepsTracked {
		capped = capped[len(capped)-maxRunStepsTracked:]
	}
	topCount := 0
	innerCount := 0
	for _, st := range steps {
		if st.Inner {
			innerCount++
		} else {
			topCount++
		}
	}
	data := map[string]any{
		"steps":      append([]ToolStep(nil), capped...),
		"tool_calls": topCount,
	}
	if innerCount > 0 {
		data["inner_tool_calls"] = innerCount
	}
	if r := strings.TrimSpace(reasoning); r != "" {
		data["reasoning"] = r
	}
	if len(notes) > 0 {
		data["notes"] = append([]string(nil), notes...)
	}
	plural := "s"
	if topCount == 1 {
		plural = ""
	}
	title := fmt.Sprintf("%d tool%s used", topCount, plural)
	if innerCount > 0 {
		innerPlural := "s"
		if innerCount == 1 {
			innerPlural = ""
		}
		title = fmt.Sprintf("%d tool%s · %d inner call%s", topCount, plural, innerCount, innerPlural)
	}
	return WidgetPayload{
		Kind:  "tool_steps",
		Title: title,
		Data:  data,
	}
}
