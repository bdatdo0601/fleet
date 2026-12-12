package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/mcpfmt"
)

type gatewayFormattedResult struct {
	Text       string
	Structured any
}

func formatMCPToolError(err error) string {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && len(apiErr.RawBody) > 0 {
		var obj map[string]any
		if json.Unmarshal(apiErr.RawBody, &obj) == nil && (obj["reason"] != nil || obj["capability"] != nil || obj["session_state"] != nil) {
			if compact, mErr := mcpfmt.MarshalCompact(obj); mErr == nil {
				return compact
			}
		}
	}
	return err.Error()
}

func formatGatewayToolResult(toolName string, data any) mcpToolCallResult {
	if formatted, ok := data.(gatewayFormattedResult); ok {
		var structured any
		if formatted.Structured != nil {
			structured = mcpfmt.PruneEmpty(formatted.Structured)
		}
		return mcpToolCallResult{
			Content:           []mcpTextContent{{Type: "text", Text: formatted.Text}},
			StructuredContent: structured,
			IsError:           false,
		}
	}
	if toolName == "fleet_tool_call" {
		if unwrapped, ok := unwrapGatewayExtendedMCPResult(data); ok {
			return unwrapped
		}
	}
	compact, err := mcpfmt.MarshalCompact(data)
	if err != nil {
		b, _ := json.Marshal(data)
		compact = string(b)
	}
	return mcpToolCallResult{
		Content: []mcpTextContent{{Type: "text", Text: compact}},
		IsError: false,
	}
}

func unwrapGatewayExtendedMCPResult(data any) (mcpToolCallResult, bool) {
	outer, ok := data.(map[string]any)
	if !ok {
		return mcpToolCallResult{}, false
	}
	inner, ok := outer["result"].(map[string]any)
	if !ok {
		return mcpToolCallResult{}, false
	}
	rawContent, ok := inner["content"].([]any)
	if !ok || len(rawContent) == 0 {
		return mcpToolCallResult{}, false
	}
	texts := make([]string, 0, len(rawContent))
	for _, item := range rawContent {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		txt, _ := m["text"].(string)
		if (typ == "text" || typ == "") && txt != "" {
			texts = append(texts, txt)
		}
	}
	if len(texts) == 0 {
		return mcpToolCallResult{}, false
	}
	isErr, _ := inner["isError"].(bool)
	var structured any
	if sc, exists := inner["structuredContent"]; exists && sc != nil {
		structured = mcpfmt.PruneEmpty(sc)
	}
	return mcpToolCallResult{
		Content:           []mcpTextContent{{Type: "text", Text: strings.Join(texts, "\n\n")}},
		StructuredContent: structured,
		IsError:           isErr,
	}, true
}

func compactGatewayList(
	raw any,
	detail, key string,
	project func(map[string]any) map[string]any,
	formatLine func(map[string]any) string,
) any {
	if strings.EqualFold(strings.TrimSpace(detail), "full") {
		return raw
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	items, ok := m[key].([]any)
	if !ok {
		return raw
	}
	projected := make([]map[string]any, 0, len(items))
	lines := make([]string, 0, len(items)+1)
	lines = append(lines, key+"="+strconv.Itoa(len(items)))
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		proj := project(row)
		projected = append(projected, proj)
		lines = append(lines, formatLine(proj))
	}
	return gatewayFormattedResult{
		Text:       strings.Join(lines, "\n"),
		Structured: map[string]any{key: projected},
	}
}

func compactGatewayPeersList(raw any, detail string) any {
	return compactGatewayList(raw, detail, "sessions", projectSessionFields, formatSessionCompactLine)
}

func projectSessionFields(sm map[string]any) map[string]any {
	keys := []string{
		"session_id", "device", "harness", "name", "repo", "branch",
		"state", "can_follow_up", "summary", "git_diff_stat", "pending_action",
	}
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, exists := sm[k]; exists && v != nil {
			out[k] = v
		}
	}
	return out
}

func formatSessionCompactLine(sm map[string]any) string {
	sid := mapStr(sm, "session_id")
	device := mapStr(sm, "device")
	name := mapStr(sm, "name")
	harness := mapStr(sm, "harness")
	state := mapStr(sm, "state")
	repo := mapStr(sm, "repo")
	branch := mapStr(sm, "branch")
	summary := mcpfmt.TruncateUTF8(strings.Join(strings.Fields(mapStr(sm, "summary")), " "), 160)

	label := device
	if name != "" {
		if label != "" {
			label += "/" + name
		} else {
			label = name
		}
	}
	parts := []string{sid}
	if label != "" || harness != "" {
		if harness != "" {
			parts = append(parts, fmt.Sprintf("%s (%s)", label, harness))
		} else {
			parts = append(parts, label)
		}
	}
	if state != "" {
		parts = append(parts, "state="+state)
	}
	line := strings.Join(parts, " | ")
	if repo != "" {
		if branch != "" {
			line += " repo=" + repo + "@" + branch
		} else {
			line += " repo=" + repo
		}
	}
	if summary != "" {
		line += " summary=" + summary
	}
	return line
}

func compactGatewayEventsList(raw any, detail string) any {
	return compactGatewayList(raw, detail, "events", projectEventFields, formatEventCompactLine)
}

func projectEventFields(em map[string]any) map[string]any {
	keys := []string{"id", "type", "severity", "source", "actor", "subject", "title", "summary", "created_at"}
	out := make(map[string]any, len(keys)+1)
	for _, k := range keys {
		if v, exists := em[k]; exists && v != nil {
			out[k] = v
		}
	}
	if p, ok := em["payload"].(map[string]any); ok && len(p) > 0 {
		out["has_payload"] = true
	}
	return out
}

func formatEventCompactLine(em map[string]any) string {
	idStr := ""
	if v, ok := em["id"]; ok && v != nil {
		idStr = "#" + strings.TrimSuffix(fmt.Sprint(v), ".0")
	}
	sev := mapStr(em, "severity")
	typ := mapStr(em, "type")
	title := strings.Join(strings.Fields(mapStr(em, "title")), " ")
	summary := mcpfmt.TruncateUTF8(strings.Join(strings.Fields(mapStr(em, "summary")), " "), 160)

	var head []string
	if idStr != "" {
		head = append(head, idStr)
	}
	if sev != "" {
		head = append(head, "["+sev+"]")
	}
	if typ != "" {
		head = append(head, typ)
	}
	if title != "" {
		head = append(head, title)
	}
	line := strings.Join(head, " ")
	if summary != "" {
		if line != "" {
			line += " — " + summary
		} else {
			line = summary
		}
	}
	return line
}

func mapStr(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}
