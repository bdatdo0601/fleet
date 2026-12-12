package obsplugin

import (
	"cmp"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/mcpfmt"
)

func formatObsMCPResult(toolName string, args map[string]any, out any) map[string]any {
	if strings.EqualFold(strArg(args, "detail"), "full") {
		return marshalObsCompact(out)
	}
	switch toolName {
	case "query_logs":
		return formatObsQueryLogs(out)
	case "query_metrics":
		return formatObsQueryMetrics(out)
	case "list_metrics":
		return formatObsListMetrics(out)
	case "log_stats":
		return formatObsLogStats(out)
	default:
		return marshalObsCompact(out)
	}
}

func marshalObsCompact(out any) map[string]any {
	compact, err := mcpfmt.MarshalCompact(out)
	if err != nil {
		b, _ := json.Marshal(out)
		compact = string(b)
	}
	return mcpfmt.ToolResult(compact, nil)
}

func formatObsQueryLogs(out any) map[string]any {
	m, ok := out.(map[string]any)
	if !ok {
		return marshalObsCompact(out)
	}
	rawRows, ok := m["rows"].([]map[string]any)
	if !ok {
		return marshalObsCompact(out)
	}
	stripped := make([]map[string]any, 0, len(rawRows))
	lines := make([]string, 0, len(rawRows)+1)
	lines = append(lines, "count="+strconv.Itoa(len(rawRows)))
	for _, row := range rawRows {
		clean := make(map[string]any, len(row))
		for k, v := range row {
			if k == "_stream" || k == "_stream_id" {
				continue
			}
			clean[k] = v
		}
		stripped = append(stripped, clean)
		lines = append(lines, formatObsLogLine(clean))
	}
	return mcpfmt.ToolResult(strings.Join(lines, "\n"), map[string]any{
		"count": len(stripped),
		"rows":  stripped,
	})
}

func formatObsLogLine(row map[string]any) string {
	ts := rowStr(row, "_time")
	level := cmp.Or(rowStr(row, "level"), rowStr(row, "severity"), "-")
	svc := cmp.Or(rowStr(row, "service"), rowStr(row, "plugin"), "-")
	msg := mcpfmt.TruncateUTF8(strings.Join(strings.Fields(cmp.Or(rowStr(row, "_msg"), rowStr(row, "msg"))), " "), 300)
	parts := make([]string, 0, 4)
	if ts != "" {
		parts = append(parts, ts)
	}
	parts = append(parts, level, svc, msg)
	return strings.Join(parts, " | ")
}

func formatObsQueryMetrics(out any) map[string]any {
	m, ok := out.(map[string]any)
	if !ok {
		return marshalObsCompact(out)
	}
	data, ok := m["data"].(map[string]any)
	if !ok {
		return marshalObsCompact(out)
	}
	resType, _ := data["resultType"].(string)
	series, ok := data["result"].([]any)
	if !ok {
		return marshalObsCompact(out)
	}
	if len(series) == 0 {
		return mcpfmt.ToolResult(fmt.Sprintf("series=0 resultType=%s", cmp.Or(resType, "unknown")), out)
	}
	lines := make([]string, 0, len(series)+1)
	lines = append(lines, fmt.Sprintf("series=%d resultType=%s", len(series), cmp.Or(resType, "unknown")))
	for _, item := range series {
		sm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		labelText := formatMetricLabels(sm["metric"])
		switch resType {
		case "matrix":
			lines = append(lines, labelText+" "+summarizeMatrixValues(sm["values"]))
		default:
			lines = append(lines, labelText+" = "+formatVectorValue(sm["value"]))
		}
	}
	return mcpfmt.ToolResult(strings.Join(lines, "\n"), out)
}

func formatMetricLabels(raw any) string {
	labels, ok := raw.(map[string]any)
	if !ok || len(labels) == 0 {
		return "{}"
	}
	name := rowStr(labels, "__name__")
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if k != "__name__" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, fmt.Sprintf("%s=%q", k, fmt.Sprint(labels[k])))
	}
	if len(pairs) == 0 {
		return cmp.Or(name, "{}")
	}
	return fmt.Sprintf("%s{%s}", name, strings.Join(pairs, ","))
}

func formatVectorValue(raw any) string {
	pair, ok := raw.([]any)
	if !ok || len(pair) < 2 {
		return "?"
	}
	return fmt.Sprint(pair[1])
}

func summarizeMatrixValues(raw any) string {
	vals, ok := raw.([]any)
	if !ok || len(vals) == 0 {
		return "points=0"
	}
	var last string
	var minV, maxV float64
	hasNum := false
	for _, pt := range vals {
		pair, ok := pt.([]any)
		if !ok || len(pair) < 2 {
			continue
		}
		last = fmt.Sprint(pair[1])
		if f, err := strconv.ParseFloat(last, 64); err == nil {
			if !hasNum {
				minV, maxV, hasNum = f, f, true
			} else {
				minV = min(minV, f)
				maxV = max(maxV, f)
			}
		}
	}
	if !hasNum {
		return fmt.Sprintf("points=%d last=%s", len(vals), cmp.Or(last, "?"))
	}
	return fmt.Sprintf("points=%d last=%s min=%s max=%s",
		len(vals),
		last,
		strconv.FormatFloat(minV, 'g', -1, 64),
		strconv.FormatFloat(maxV, 'g', -1, 64),
	)
}

func formatObsListMetrics(out any) map[string]any {
	m, ok := out.(map[string]any)
	if !ok {
		return marshalObsCompact(out)
	}
	items, ok := m["data"].([]any)
	if !ok {
		return marshalObsCompact(out)
	}
	names := make([]string, 0, len(items))
	for _, it := range items {
		if s := strings.TrimSpace(fmt.Sprint(it)); s != "" {
			names = append(names, s)
		}
	}
	sep := ", "
	if len(names) > 10 {
		sep = "\n"
	}
	text := fmt.Sprintf("count=%d\n%s", len(names), strings.Join(names, sep))
	return mcpfmt.ToolResult(strings.TrimSpace(text), out)
}

func formatObsLogStats(out any) map[string]any {
	m, ok := out.(map[string]any)
	if !ok {
		return marshalObsCompact(out)
	}
	buckets, ok := m["buckets"].([]map[string]any)
	if !ok {
		return marshalObsCompact(out)
	}
	lines := make([]string, 0, len(buckets)+1)
	lines = append(lines, "buckets="+strconv.Itoa(len(buckets)))
	for _, b := range buckets {
		svc := rowStr(b, "service")
		plug := rowStr(b, "plugin")
		target := cmp.Or(svc, "-")
		if plug != "" {
			if svc != "" {
				target = svc + "/" + plug
			} else {
				target = plug
			}
		}
		lvl := cmp.Or(rowStr(b, "level"), "-")
		rows := cmp.Or(rowStr(b, "rows"), fmt.Sprint(b["rows"]))
		lines = append(lines, fmt.Sprintf("%s %s: %s", target, lvl, rows))
	}
	return mcpfmt.ToolResult(strings.Join(lines, "\n"), out)
}

func rowStr(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
