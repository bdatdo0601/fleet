package toolplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// MCPCaller wraps Streamable HTTP JSON-RPC calls against daemon plugin /mcp and external MCP servers.
type MCPCaller struct {
	Client *http.Client
	seq    atomic.Int64
}

func (m *MCPCaller) httpClient() *http.Client {
	if m != nil && m.Client != nil {
		return m.Client
	}
	return &http.Client{Timeout: 45 * time.Second}
}

func (m *MCPCaller) rpc(ctx context.Context, endpoint string, headers map[string]string, method string, params any) (json.RawMessage, error) {
	id := m.seq.Add(1)
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		if strings.TrimSpace(k) != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, newErr(resp.StatusCode, "mcp_http_error", fmt.Sprintf("MCP endpoint HTTP %d: %s", resp.StatusCode, truncateStr(string(raw), 300)))
	}
	payload := extractSSEOrJSON(raw)
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil, fmt.Errorf("decode MCP response: %w", err)
	}
	if env.Error != nil {
		return nil, newErr(502, "mcp_rpc_error", fmt.Sprintf("MCP error %d: %s", env.Error.Code, env.Error.Message))
	}
	return env.Result, nil
}

func extractSSEOrJSON(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '{' {
		return trimmed
	}
	var lastData []byte
	for line := range strings.SplitSeq(string(trimmed), "\n") {
		if after, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
			if cand := strings.TrimSpace(after); cand != "" && cand[0] == '{' {
				lastData = []byte(cand)
			}
		}
	}
	if len(lastData) > 0 {
		return lastData
	}
	return trimmed
}

func truncateStr(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// RemoteMCPTool is one tool descriptor returned by tools/list.
type RemoteMCPTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations struct {
		ReadOnlyHint    *bool `json:"readOnlyHint"`
		DestructiveHint *bool `json:"destructiveHint"`
	} `json:"annotations"`
	Meta map[string]any `json:"_meta"`
}

// ListTools fetches all tools from an MCP endpoint (cursor-paginated).
func (m *MCPCaller) ListTools(ctx context.Context, endpoint string, headers map[string]string) ([]RemoteMCPTool, error) {
	var all []RemoteMCPTool
	cursor := ""
	for range 16 {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := m.rpc(ctx, endpoint, headers, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      []RemoteMCPTool `json:"tools"`
			NextCursor string          `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Tools...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return all, nil
}

// PrincipalHeaders formats signed/internal X-Fleet-* headers forwarded to daemon plugins.
func PrincipalHeaders(p Principal) map[string]string {
	pType, pID := p.EntityUID()
	h := map[string]string{
		"X-Fleet-Principal": strings.ToLower(strings.TrimPrefix(pType, "Fleet::")) + ":" + pID,
	}
	if p.Device != "" {
		h["X-Fleet-Device"] = p.Device
	}
	if p.Group != "" {
		h["X-Fleet-Group"] = p.Group
	}
	if p.Profile != "" {
		h["X-Fleet-Profile"] = p.Profile
	}
	if len(p.Tags) > 0 {
		h["X-Fleet-Tags"] = strings.Join(p.Tags, ",")
	}
	if p.SessionID != "" {
		h["X-Fleet-Session-ID"] = p.SessionID
	}
	if p.Grant != "" {
		h["X-Fleet-Grant"] = p.Grant
	}
	return h
}

// CallTool invokes a remote MCP tool and returns its decoded JSON or text content.
func (m *MCPCaller) CallTool(ctx context.Context, endpoint string, headers map[string]string, toolName string, args map[string]any) (any, error) {
	if args == nil {
		args = map[string]any{}
	}
	res, err := m.rpc(ctx, endpoint, headers, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": args,
	})
	if err != nil {
		return nil, err
	}
	var env struct {
		IsError           bool           `json:"isError"`
		StructuredContent map[string]any `json:"structuredContent"`
		Content           []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(res, &env); err != nil {
		var raw any
		if json.Unmarshal(res, &raw) == nil {
			return raw, nil
		}
		return string(res), nil
	}
	var textParts []string
	for _, c := range env.Content {
		if c.Text != "" {
			textParts = append(textParts, c.Text)
		}
	}
	joined := strings.Join(textParts, "\n")
	if env.IsError {
		return nil, newErr(502, "mcp_tool_error", truncateStr(joined, 600))
	}
	if len(env.StructuredContent) > 0 {
		return env.StructuredContent, nil
	}
	if joined != "" {
		var parsed any
		if json.Unmarshal([]byte(joined), &parsed) == nil {
			return parsed, nil
		}
		return joined, nil
	}
	var raw any
	_ = json.Unmarshal(res, &raw)
	return raw, nil
}
