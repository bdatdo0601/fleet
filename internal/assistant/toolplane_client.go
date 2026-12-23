package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ToolPlaneClient talks strictly one-way to fleet serve's toolplane.sock.
// fleet-assistant owns zero duplicate MCP/vault/policy/approval control state.
type ToolPlaneClient struct {
	SocketPath string
	Token      string
	httpClient *http.Client
}

// NewToolPlaneClient constructs a UDS HTTP client bound to toolplane.sock.
func NewToolPlaneClient(sockPath, token string) *ToolPlaneClient {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sockPath)
		},
	}
	return &ToolPlaneClient{
		SocketPath: sockPath,
		Token:      strings.TrimSpace(token),
		httpClient: &http.Client{Transport: transport, Timeout: 60 * time.Second},
	}
}

func (c *ToolPlaneClient) doJSON(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://toolplane"+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("toolplane %s %s HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// ReadDirective reads soul, style, triage, or streams directive from Tool Plane's vault.
func (c *ToolPlaneClient) ReadDirective(ctx context.Context, name string) (string, error) {
	var resp struct {
		Content string `json:"content"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/directives/"+url.PathEscape(name), nil, &resp); err != nil {
		return "", err
	}
	return resp.Content, nil
}

// WriteDirective writes soul, style, triage, or streams directive through Tool Plane's vault.
func (c *ToolPlaneClient) WriteDirective(ctx context.Context, name, content string) (string, error) {
	var resp struct {
		Content string `json:"content"`
	}
	if err := c.doJSON(ctx, http.MethodPut, "/v1/directives/"+url.PathEscape(name), map[string]string{"content": content}, &resp); err != nil {
		return "", err
	}
	return resp.Content, nil
}

// ListPacks fetches Cedar-filtered Skill Pack summaries for the assistant principal.
func (c *ToolPlaneClient) ListPacks(ctx context.Context, channelID, trustTier string) ([]map[string]any, error) {
	var resp struct {
		Packs []map[string]any `json:"packs"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/tools/packs", map[string]any{
		"kind":       "assistant",
		"id":         channelID,
		"channel":    channelID,
		"trust_tier": trustTier,
	}, &resp)
	return resp.Packs, err
}

// SearchTools searches authorized Tool Plane tools.
func (c *ToolPlaneClient) SearchTools(ctx context.Context, channelID, trustTier, query, pack string, limit int) ([]map[string]any, error) {
	var resp struct {
		Tools []map[string]any `json:"tools"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/tools/search", map[string]any{
		"principal": map[string]any{"kind": "assistant", "id": channelID, "channel": channelID, "trust_tier": trustTier},
		"query":     query,
		"pack":      pack,
		"limit":     limit,
	}, &resp)
	return resp.Tools, err
}

// CallTool invokes a Tool Plane tool through Cedar + Jev + unified approvals.
func (c *ToolPlaneClient) CallTool(ctx context.Context, channelID, topicID, runID, trustTier, tool string, args map[string]any) (any, error) {
	return c.callToolWithMode(ctx, channelID, topicID, runID, trustTier, tool, args, false)
}

// CallToolAutonomous invokes a Tool Plane tool with no_ask=true so DecisionAsk fails closed without creating an approval.
func (c *ToolPlaneClient) CallToolAutonomous(ctx context.Context, channelID, topicID, runID, trustTier, tool string, args map[string]any) (any, error) {
	return c.callToolWithMode(ctx, channelID, topicID, runID, trustTier, tool, args, true)
}

func (c *ToolPlaneClient) callToolWithMode(ctx context.Context, channelID, topicID, runID, trustTier, tool string, args map[string]any, noAsk bool) (any, error) {
	var resp struct {
		Result any `json:"result"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/tools/call", map[string]any{
		"principal": map[string]any{
			"kind":       "assistant",
			"id":         channelID,
			"channel":    channelID,
			"topic_id":   topicID,
			"run_id":     runID,
			"trust_tier": trustTier,
		},
		"tool":      tool,
		"arguments": args,
		"no_ask":    noAsk,
	}, &resp)
	return resp.Result, err
}

// ReadPack fetches SKILL.md and authorized tool signatures for one Skill Pack.
func (c *ToolPlaneClient) ReadPack(ctx context.Context, channelID, trustTier, slug, file string) (map[string]any, error) {
	var resp map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/v1/tools/read-pack", map[string]any{
		"principal": map[string]any{"kind": "assistant", "id": channelID, "channel": channelID, "trust_tier": trustTier},
		"slug":      slug,
		"file":      file,
	}, &resp)
	return resp, err
}

// SubmitApproval registers an assistant-local HITL approval (e.g. host_write_file) in toolplane.db.
func (c *ToolPlaneClient) SubmitApproval(ctx context.Context, channelID, topicID, runID, toolID, argsJSON, summary, reason string, webOnly bool) (string, error) {
	var resp struct {
		ID string `json:"id"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/approvals", map[string]any{
		"principal_kind": "assistant",
		"principal_id":   channelID,
		"channel_id":     channelID,
		"topic_id":       topicID,
		"run_id":         runID,
		"tool_id":        toolID,
		"args_json":      argsJSON,
		"summary":        summary,
		"reason":         reason,
		"web_only":       webOnly,
	}, &resp)
	return resp.ID, err
}

// WaitApproval blocks until an approval registered in toolplane.db leaves pending state.
func (c *ToolPlaneClient) WaitApproval(ctx context.Context, approvalID string, timeoutSec int) (status, note string, err error) {
	var resp struct {
		Status       string `json:"status"`
		DecisionNote string `json:"decision_note"`
	}
	err = c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/v1/approvals/%s/wait?timeout_sec=%d", url.PathEscape(approvalID), timeoutSec), nil, &resp)
	return resp.Status, resp.DecisionNote, err
}

// SetToolPlaneClient attaches a one-way Tool Plane UDS client to the assistant Engine.
func (e *Engine) SetToolPlaneClient(c *ToolPlaneClient) {
	if e == nil {
		return
	}
	e.toolPlane = c
}

// ToolPlane returns the Engine's attached ToolPlaneClient (nil when unset).
func (e *Engine) ToolPlane() *ToolPlaneClient {
	if e == nil {
		return nil
	}
	return e.toolPlane
}
