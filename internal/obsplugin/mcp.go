package obsplugin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const mcpProtocolVersion = "2025-03-26"

type mcpToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type jsonRPCReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// NewMCPHandler builds the streamable-HTTP MCP server backed directly by VictoriaMetrics and VictoriaLogs.
func NewMCPHandler(opts ProxyOpts, client *http.Client) http.Handler {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeRPCError(w, nil, -32700, "failed to read body")
			return
		}
		var req jsonRPCReq
		if err := json.Unmarshal(raw, &req); err != nil {
			writeRPCError(w, nil, -32700, "invalid JSON")
			return
		}
		handleMCPMethod(r.Context(), w, opts, client, req)
	})
}

func handleMCPMethod(ctx context.Context, w http.ResponseWriter, opts ProxyOpts, client *http.Client, req jsonRPCReq) {
	switch req.Method {
	case "initialize":
		writeRPCResult(w, req.ID, map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "fleet-observability", "version": "1.0.0"},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		writeRPCResult(w, req.ID, map[string]any{"tools": observabilityMCPTools()})
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeRPCError(w, req.ID, -32602, "invalid params")
			return
		}
		out, err := callObservabilityTool(ctx, opts, client, params.Name, params.Arguments)
		if err != nil {
			writeRPCResult(w, req.ID, map[string]any{
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
				"isError": true,
			})
			return
		}
		writeRPCResult(w, req.ID, formatObsMCPResult(params.Name, params.Arguments, out))
	default:
		writeRPCError(w, req.ID, -32601, "method not found: "+req.Method)
	}
}

func observabilityMCPTools() []mcpToolSpec {
	return []mcpToolSpec{
		{
			Name:        "query_metrics",
			Description: "Run a PromQL or MetricsQL instant or range query against VictoriaMetrics.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query":  map[string]any{"type": "string", "description": "PromQL / MetricsQL expression."},
					"start":  map[string]any{"type": "string", "description": "Optional RFC3339 or relative start (e.g. 1h, 24h) for range queries."},
					"end":    map[string]any{"type": "string", "description": "Optional RFC3339 or relative end time."},
					"step":   map[string]any{"type": "string", "description": "Step interval for range queries (default 1m)."},
					"detail": map[string]any{"type": "string", "enum": []string{"concise", "full"}, "description": "Response detail: concise (default) or full."},
				},
			},
		},
		{
			Name:        "list_metrics",
			Description: "Discover available metric names or label values stored in VictoriaMetrics.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"label": map[string]any{"type": "string", "description": "Label name to list (default __name__)."},
					"match": map[string]any{"type": "string", "description": "Optional series selector filter (e.g. {plugin=\"slacker\"})."},
				},
			},
		},
		{
			Name:        "query_logs",
			Description: "Run a LogsQL query against VictoriaLogs across Fleet services and plugins.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query":  map[string]any{"type": "string", "description": "LogsQL filter query (e.g. * or level:error)."},
					"start":  map[string]any{"type": "string", "description": "Lookback start (e.g. 1h, 24h, or RFC3339; default 1h)."},
					"end":    map[string]any{"type": "string", "description": "Optional end timestamp."},
					"limit":  map[string]any{"type": "integer", "description": "Max log lines to return (default 20, max 500)."},
					"detail": map[string]any{"type": "string", "enum": []string{"concise", "full"}, "description": "Response detail: concise (default) or full."},
				},
			},
		},
		{
			Name:        "log_stats",
			Description: "Summarize log volume grouped by service, plugin, and level in VictoriaLogs.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"start":   map[string]any{"type": "string", "description": "Lookback start (default 24h)."},
					"service": map[string]any{"type": "string", "description": "Optional service filter."},
					"plugin":  map[string]any{"type": "string", "description": "Optional plugin filter."},
				},
			},
		},
		{
			Name:        "observability_status",
			Description: "Inspect VictoriaMetrics, VictoriaLogs, Perses scale-to-zero status, tailed log files, and scraped plugins.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
}

func callObservabilityTool(ctx context.Context, opts ProxyOpts, client *http.Client, name string, args map[string]any) (any, error) {
	switch name {
	case "query_metrics":
		return mcpQueryMetrics(ctx, opts.VMBaseURL, client, args)
	case "list_metrics":
		return mcpListMetrics(ctx, opts.VMBaseURL, client, args)
	case "query_logs":
		return mcpQueryLogs(ctx, opts.VLBaseURL, client, args)
	case "log_stats":
		return mcpLogStats(ctx, opts.VLBaseURL, client, args)
	case "observability_status":
		return collectHealthSnapshot(opts, client), nil
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func mcpQueryMetrics(ctx context.Context, vmBase string, client *http.Client, args map[string]any) (any, error) {
	q := strArg(args, "query")
	if q == "" {
		return nil, errors.New("query is required")
	}
	v := url.Values{}
	v.Set("query", q)
	start := strArg(args, "start")
	endpoint := "/api/v1/query"
	if start != "" {
		endpoint = "/api/v1/query_range"
		v.Set("start", start)
		v.Set("end", cmp.Or(strArg(args, "end"), "now"))
		v.Set("step", cmp.Or(strArg(args, "step"), "1m"))
	}
	return getJSON(ctx, client, strings.TrimRight(vmBase, "/")+endpoint+"?"+v.Encode())
}

func mcpListMetrics(ctx context.Context, vmBase string, client *http.Client, args map[string]any) (any, error) {
	label := cmp.Or(strArg(args, "label"), "__name__")
	v := url.Values{}
	if match := strArg(args, "match"); match != "" {
		v.Add("match[]", match)
	}
	u := strings.TrimRight(vmBase, "/") + "/api/v1/label/" + url.PathEscape(label) + "/values"
	if enc := v.Encode(); enc != "" {
		u += "?" + enc
	}
	return getJSON(ctx, client, u)
}

func mcpQueryLogs(ctx context.Context, vlBase string, client *http.Client, args map[string]any) (any, error) {
	q := cmp.Or(strArg(args, "query"), "*")
	limit := min(max(intArg(args, "limit", 20), 1), 500)
	v := url.Values{}
	v.Set("query", q)
	v.Set("start", cmp.Or(strArg(args, "start"), "1h"))
	if end := strArg(args, "end"); end != "" {
		v.Set("end", end)
	}
	v.Set("limit", strconv.Itoa(limit))
	rows, err := queryVictoriaLogsNDJSON(ctx, client, strings.TrimRight(vlBase, "/")+"/select/logsql/query?"+v.Encode())
	if err != nil {
		return nil, err
	}
	return map[string]any{"count": len(rows), "rows": rows}, nil
}

func mcpLogStats(ctx context.Context, vlBase string, client *http.Client, args map[string]any) (any, error) {
	var filters []string
	if svc := strArg(args, "service"); svc != "" {
		filters = append(filters, `service:"`+strings.ReplaceAll(svc, `"`, `\"`)+`"`)
	}
	if plug := strArg(args, "plugin"); plug != "" {
		filters = append(filters, `plugin:"`+strings.ReplaceAll(plug, `"`, `\"`)+`"`)
	}
	prefix := "*"
	if len(filters) > 0 {
		prefix = strings.Join(filters, " AND ")
	}
	q := prefix + " | stats by (service, plugin, level) count() as rows"
	v := url.Values{}
	v.Set("query", q)
	v.Set("start", cmp.Or(strArg(args, "start"), "24h"))
	rows, err := queryVictoriaLogsNDJSON(ctx, client, strings.TrimRight(vlBase, "/")+"/select/logsql/query?"+v.Encode())
	if err != nil {
		return nil, err
	}
	return map[string]any{"query": q, "buckets": rows}, nil
}

func queryVictoriaLogsNDJSON(ctx context.Context, client *http.Client, fullURL string) ([]map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("VictoriaLogs HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	rows := make([]map[string]any, 0)
	for line := range strings.SplitSeq(strings.TrimSpace(string(body)), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(trimmed), &row); err == nil {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func getJSON(ctx context.Context, client *http.Client, fullURL string) (any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("upstream HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode JSON response: %w", err)
	}
	return out, nil
}

func writeRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      decodeRPCID(id),
		"result":  result,
	})
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      decodeRPCID(id),
		"error":   map[string]any{"code": code, "message": msg},
	})
}

func decodeRPCID(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err == nil {
		return v
	}
	return string(raw)
}

func strArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	raw, ok := args[key]
	if !ok || raw == nil {
		return ""
	}
	if s, ok := raw.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(raw))
}

func intArg(args map[string]any, key string, def int) int {
	if args == nil {
		return def
	}
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return def
	}
}
