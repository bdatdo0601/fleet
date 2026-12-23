package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/version"
)

type mcpCallerMeta struct {
	Harness string
	CWD     string
	PPID    int
}

type mcpRPCRequest struct {
	ID     any             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpRPCResponse struct {
	JSONRPC string       `json:"jsonrpc"`
	ID      any          `json:"id"`
	Result  any          `json:"result,omitempty"`
	Error   *mcpRPCError `json:"error,omitempty"`
}

type mcpTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpToolCallResult struct {
	Content           []mcpTextContent `json:"content"`
	StructuredContent any              `json:"structuredContent,omitempty"`
	IsError           bool             `json:"isError"`
}

func (d *Daemon) handleLocalMCPRPC(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024+1))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	if len(raw) > 4*1024*1024 {
		writeMCPJSON(w, mcpRPCResponse{JSONRPC: "2.0", Error: &mcpRPCError{Code: -32700, Message: "request exceeds maximum size"}})
		return
	}
	var req mcpRPCRequest
	if json.Unmarshal(bytes.TrimSpace(raw), &req) != nil {
		writeMCPJSON(w, mcpRPCResponse{JSONRPC: "2.0", Error: &mcpRPCError{Code: -32700, Message: "parse error"}})
		return
	}
	if req.ID == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ppid, _ := strconv.Atoi(strings.TrimSpace(r.Header.Get("X-Fleet-PPID")))
	meta := mcpCallerMeta{
		Harness: strings.TrimSpace(r.Header.Get("X-Fleet-Harness")),
		CWD:     strings.TrimSpace(r.Header.Get("X-Fleet-CWD")),
		PPID:    ppid,
	}
	resp := d.dispatchMCPRPC(r.Context(), req, meta)
	writeMCPJSON(w, resp)
}

func writeMCPJSON(w http.ResponseWriter, resp mcpRPCResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func decodeMCPArgs[T any](raw json.RawMessage) (T, error) {
	var out T
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return out, nil
	}
	err := json.Unmarshal(trimmed, &out)
	return out, err
}

func (d *Daemon) dispatchMCPRPC(ctx context.Context, req mcpRPCRequest, meta mcpCallerMeta) mcpRPCResponse {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if trimmed := bytes.TrimSpace(req.Params); len(trimmed) > 0 && string(trimmed) != "null" {
			if json.Unmarshal(trimmed, &p) != nil {
				return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &mcpRPCError{Code: -32602, Message: "invalid params"}}
			}
		}
		return mcpRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": cmp.Or(p.ProtocolVersion, "2024-11-05"),
				"capabilities": map[string]any{
					"tools":     struct{}{},
					"resources": struct{}{},
				},
				"serverInfo": map[string]string{"name": "fleet", "version": version.Version},
			},
		}
	case "ping":
		return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: struct{}{}}
	case "tools/list":
		return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": GatewayTools}}
	case "resources/list":
		return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"resources": d.listSkillResources()}}
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if json.Unmarshal(bytes.TrimSpace(req.Params), &p) != nil || strings.TrimSpace(p.URI) == "" {
			return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &mcpRPCError{Code: -32602, Message: "uri is required"}}
		}
		contents, err := d.readSkillResource(p.URI)
		if err != nil {
			return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &mcpRPCError{Code: -32002, Message: err.Error()}}
		}
		return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"contents": contents}}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		trimmed := bytes.TrimSpace(req.Params)
		if len(trimmed) == 0 || string(trimmed) == "null" || json.Unmarshal(trimmed, &p) != nil || strings.TrimSpace(p.Name) == "" {
			return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &mcpRPCError{Code: -32602, Message: "invalid params"}}
		}
		data, callErr := d.callGatewayTool(ctx, p.Name, p.Arguments, meta)
		if callErr != nil {
			return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: mcpToolCallResult{
				Content: []mcpTextContent{{Type: "text", Text: formatMCPToolError(callErr)}},
				IsError: true,
			}}
		}
		return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: formatGatewayToolResult(p.Name, data)}
	default:
		return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &mcpRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}}
	}
}

func (d *Daemon) callGatewayAPI(ctx context.Context, method, path string, body any, timeout time.Duration) (any, error) {
	api, err := client.ResolveAPI(d.apiURL)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := client.CallContext(ctx, api, method, path, body, timeout, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *Daemon) resolveGatewayCallerSession(ctx context.Context, meta mcpCallerMeta, explicit string) (string, error) {
	if clean := strings.TrimSpace(explicit); clean != "" {
		return d.resolveExplicitCallerSession(ctx, clean, explicit)
	}
	if local := d.resolveLocalCallerSession(meta); local != "" {
		return local, nil
	}
	return d.resolveRemoteCallerSession(ctx, meta), nil
}

func (d *Daemon) resolveExplicitCallerSession(ctx context.Context, cleanExplicit, rawExplicit string) (string, error) {
	d.mu.Lock()
	hasLocal := len(d.sessions) > 0
	matchedLocal := false
	for _, ts := range d.sessions {
		sid, _, _ := agents.MakeSessionID(d.device, ts.harness, ts.rawID)
		if sid == cleanExplicit || ts.rawID == cleanExplicit || (ts.name != "" && ts.name == cleanExplicit) {
			matchedLocal = true
			cleanExplicit = sid
			break
		}
	}
	d.mu.Unlock()
	if hasLocal && strings.HasPrefix(cleanExplicit, d.device+":") && !matchedLocal {
		if sess := d.fetchRemoteSession(ctx, cleanExplicit); sess == nil {
			return "", fmt.Errorf("session_id %q is not active on node %s", rawExplicit, d.device)
		}
	}
	return cleanExplicit, nil
}

func (d *Daemon) resolveLocalCallerSession(meta mcpCallerMeta) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var cwdMatch string
	var cwdAmbiguous bool
	for _, ts := range d.sessions {
		if strings.EqualFold(ts.state, "closed") || (meta.Harness != "" && ts.harness != meta.Harness) {
			continue
		}
		sid, _, err := agents.MakeSessionID(d.device, ts.harness, ts.rawID)
		if err != nil {
			continue
		}
		if meta.PPID > 0 && ts.pid != nil && *ts.pid == meta.PPID {
			return sid
		}
		if meta.CWD != "" && ts.cwd == meta.CWD {
			if cwdMatch != "" {
				cwdAmbiguous = true
			} else {
				cwdMatch = sid
			}
		}
	}
	if cwdMatch != "" && !cwdAmbiguous {
		return cwdMatch
	}
	return ""
}

func (d *Daemon) resolveRemoteCallerSession(ctx context.Context, meta mcpCallerMeta) string {
	api, err := client.ResolveAPI(d.apiURL)
	if err != nil {
		return ""
	}
	q := url.Values{}
	if meta.Harness != "" {
		q.Set("harness", meta.Harness)
	}
	if d.device != "" {
		q.Set("device", d.device)
	}
	var resp struct {
		Sessions []agents.Session `json:"sessions"`
	}
	if client.CallContext(ctx, api, http.MethodGet, "/v1/sessions?"+q.Encode(), nil, 5*time.Second, nil, &resp) != nil {
		return ""
	}
	for _, s := range resp.Sessions {
		if meta.PPID > 0 && s.PID != nil && *s.PID == meta.PPID {
			return s.SessionID
		}
	}
	var remoteCWD string
	for _, s := range resp.Sessions {
		if meta.CWD != "" && s.CWD == meta.CWD {
			if remoteCWD != "" {
				return ""
			}
			remoteCWD = s.SessionID
		}
	}
	return remoteCWD
}

func (d *Daemon) fetchRemoteSession(ctx context.Context, sid string) *agents.SessionDetail {
	api, err := client.ResolveAPI(d.apiURL)
	if err != nil || sid == "" {
		return nil
	}
	var resp struct {
		Session agents.SessionDetail `json:"session"`
	}
	if err := client.CallContext(ctx, api, http.MethodGet, "/v1/sessions/"+url.PathEscape(sid), nil, 10*time.Second, nil, &resp); err != nil {
		return nil
	}
	return &resp.Session
}

func (d *Daemon) callerRepoSlug(ctx context.Context, meta mcpCallerMeta, explicitSessionID string) string {
	sid := strings.TrimSpace(explicitSessionID)
	if sid == "" {
		sid, _ = d.resolveGatewayCallerSession(ctx, meta, "")
	}
	if sid != "" {
		d.mu.Lock()
		for _, ts := range d.sessions {
			candSID, _, _ := agents.MakeSessionID(d.device, ts.harness, ts.rawID)
			if candSID == sid || ts.rawID == sid {
				repo := ts.repo
				cwd := ts.cwd
				d.mu.Unlock()
				if repo != "" {
					return memory.NormalizeSlug(repo, 80)
				}
				if cwd != "" {
					return memory.CanonicalRepoContext(ctx, cwd)
				}
				goto remoteCheck
			}
		}
		d.mu.Unlock()
	remoteCheck:
		if sess := d.fetchRemoteSession(ctx, sid); sess != nil {
			if sess.Repo != "" {
				return memory.NormalizeSlug(sess.Repo, 80)
			}
			if sess.CWD != "" {
				return memory.CanonicalRepoContext(ctx, sess.CWD)
			}
		}
	}
	if meta.CWD != "" {
		return memory.CanonicalRepoContext(ctx, meta.CWD)
	}
	return ""
}

func (d *Daemon) callGatewayTool(ctx context.Context, name string, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	switch name {
	case "fleet_peers":
		return d.callGatewayPeers(ctx, rawArgs)
	case "fleet_message":
		return d.callGatewayMessage(ctx, rawArgs, meta)
	case "fleet_watch":
		return d.callGatewayWatch(ctx, rawArgs, meta)
	case "fleet_spawn":
		return d.callGatewaySpawn(ctx, rawArgs)
	case "fleet_skill":
		return d.callGatewaySkill(ctx, rawArgs, meta)
	case "fleet_tools_search":
		return d.callGatewayToolsSearch(ctx, rawArgs, meta)
	case "fleet_tools_describe":
		return d.callGatewayToolsDescribe(ctx, rawArgs)
	case "fleet_tool_call":
		return d.callGatewayToolCall(ctx, rawArgs, meta)
	case "fleet_code_exec":
		return d.callGatewayCodeExec(ctx, rawArgs)
	case "fleet_tool_resume":
		return d.callGatewayToolResume(ctx, rawArgs)
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}
