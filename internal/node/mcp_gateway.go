package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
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
	Content []mcpTextContent `json:"content"`
	IsError bool             `json:"isError"`
}

type mcpToolSchemaProp struct {
	Type        string            `json:"type"`
	Enum        []string          `json:"enum,omitempty"`
	Items       map[string]string `json:"items,omitempty"`
	Description string            `json:"description"`
}

type mcpToolInputSchema struct {
	Type       string                       `json:"type"`
	Properties map[string]mcpToolSchemaProp `json:"properties"`
	Required   []string                     `json:"required,omitempty"`
}

// MCPToolDef describes one top-level tool exposed by the `fleet node` MCP gateway.
type MCPToolDef struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	InputSchema mcpToolInputSchema `json:"inputSchema"`
}

// GatewayTools defines the fixed 7-tool slim MCP surface served by `fleet node`.
var GatewayTools = []MCPToolDef{
	{
		Name: "fleet_peers",
		Description: "Discover nodes, live AI sessions (`claude`, `codex`, `antigravity`), capabilities, TurnDigests, ACP events, and artifacts across the Fleet. " +
			"Use action='list' (default), 'inspect', 'events', 'artifacts', or 'providers'.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"action":          {Type: "string", Enum: []string{"list", "inspect", "events", "artifacts", "providers"}, Description: "Operation to perform (defaults to 'inspect' when agent_id is given, else 'list')."},
				"agent_id":        {Type: "string", Description: "Target session name, device/name, title, short ID, or full session_id (required for inspect/events/artifacts)."},
				"device":          {Type: "string", Description: "Optional device filter."},
				"repo":            {Type: "string", Description: "Optional repository name filter (for action='list')."},
				"harness":         {Type: "string", Enum: paths.Harnesses, Description: "Optional harness filter (for action='list')."},
				"state":           {Type: "string", Enum: []string{"working", "waiting", "waiting_permission", "waiting_question", "waiting_process", "idle", "closed"}, Description: "Optional state filter (for action='list')."},
				"include_closed":  {Type: "boolean", Description: "Include recently closed sessions (for action='list')."},
				"event_limit":     {Type: "integer", Description: "Maximum events to include (for inspect)."},
				"kinds":           {Type: "array", Items: map[string]string{"type": "string"}, Description: "Event kinds filter (for action='events')."},
				"limit":           {Type: "integer", Description: "Maximum events to return (for action='events')."},
				"artifact_action": {Type: "string", Enum: []string{"list", "read"}, Description: "Artifact sub-action when action='artifacts'."},
				"kind":            {Type: "string", Enum: []string{"artifact", "git_diff", "transcript"}, Description: "Artifact kind when reading."},
				"path":            {Type: "string", Description: "Indexed artifact path (for kind='artifact')."},
				"final_only":      {Type: "boolean", Description: "For kind='transcript', return only the final assistant reply."},
				"last_n":          {Type: "integer", Description: "For kind='transcript', return last N entries."},
				"max_chars":       {Type: "integer", Description: "Max characters for artifact/transcript reads."},
			},
		},
	},
	{
		Name: "fleet_message",
		Description: "Coordinate with peer sessions or the always-on lighthouse assistant. " +
			"Supports action='follow_up', 'ask', 'note', 'handoff', or 'rename'.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"action":          {Type: "string", Enum: []string{"follow_up", "ask", "note", "handoff", "rename"}, Description: "Messaging action to execute."},
				"to":              {Type: "string", Description: "Target session or 'assistant' / 'assistant:<channel>' (for follow_up/ask)."},
				"agent_id":        {Type: "string", Description: "Target session for note/rename."},
				"session_id":      {Type: "string", Description: "Explicit caller session_id (optional; inferred from node session if omitted)."},
				"message":         {Type: "string", Description: "Follow-up or handoff message text."},
				"question":        {Type: "string", Description: "Question text (for action='ask')."},
				"mode":            {Type: "string", Enum: []string{"auto", "wake_idle", "queue_next", "steer"}, Description: "Follow-up delivery mode."},
				"from":            {Type: "string", Description: "Optional sender label."},
				"note_action":     {Type: "string", Enum: []string{"list", "add"}, Description: "Sub-action when action='note'."},
				"body":            {Type: "string", Description: "Note body (for action='note')."},
				"author":          {Type: "string", Description: "Optional note author label."},
				"limit":           {Type: "integer", Description: "Max notes to return when listing."},
				"next_step":       {Type: "string", Description: "Requested next step (for action='handoff')."},
				"status":          {Type: "string", Enum: []string{"ready", "done", "blocked", "needs_input", "progress"}, Description: "Handoff status."},
				"channel":         {Type: "string", Description: "Target assistant channel override (for action='handoff')."},
				"topic_id":        {Type: "string", Description: "Target assistant topic override (for action='handoff')."},
				"timeout_seconds": {Type: "number", Description: "Max seconds to wait for reply (for action='ask')."},
				"name":            {Type: "string", Description: "New friendly handle (for action='rename')."},
			},
			Required: []string{"action"},
		},
	},
	{
		Name:        "fleet_watch",
		Description: "Subscribe, list, delete, or synchronously wait on authoritative Fleet session lifecycle transitions.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"action":          {Type: "string", Enum: []string{"create", "list", "delete", "wait"}, Description: "Watch action (default: create)."},
				"target":          {Type: "string", Description: "Target session name, device/name, or session_id."},
				"target_device":   {Type: "string", Description: "Optional target device name for pending watch."},
				"target_name":     {Type: "string", Description: "Optional target session name for pending watch."},
				"events":          {Type: "array", Items: map[string]string{"type": "string"}, Description: "States to watch (default: idle, waiting_permission, waiting_question)."},
				"once":            {Type: "boolean", Description: "Remove watch automatically after first trigger."},
				"allow_pending":   {Type: "boolean", Description: "Allow watching a session name before it starts reporting."},
				"include_current": {Type: "boolean", Description: "For action='wait', match immediately if current state qualifies."},
				"timeout_seconds": {Type: "number", Description: "For action='wait', max seconds to wait (default 30, max 120)."},
				"watch_id":        {Type: "string", Description: "Watch ID to delete."},
				"session_id":      {Type: "string", Description: "Caller session_id (optional; inferred when omitted)."},
			},
		},
	},
	{
		Name:        "fleet_spawn",
		Description: "Spawn a new provider session (`claude`, `codex`, or `antigravity`) on any online `fleet node`, or close existing sessions.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"action":     {Type: "string", Enum: []string{"spawn", "close", "close_all"}, Description: "Action to perform (default: spawn, or close when agent_id is given without harness)."},
				"harness":    {Type: "string", Enum: paths.Harnesses, Description: "Provider/harness to spawn or filter when close_all."},
				"backend":    {Type: "string", Enum: []string{"auto", "app", "rex", "tmux"}, Description: "Execution backend."},
				"device":     {Type: "string", Description: "Target online machine."},
				"repo_path":  {Type: "string", Description: "Repository name or directory path on the target machine."},
				"name":       {Type: "string", Description: "Optional friendly session handle."},
				"prompt":     {Type: "string", Description: "Optional initial task prompt."},
				"policy":     {Type: "string", Enum: []string{"auto", "bypass", "safe"}, Description: "Execution permission policy (default: auto)."},
				"model":      {Type: "string", Description: "Optional model override."},
				"strategy":   {Type: "string", Description: "Optional device selection strategy."},
				"dedupe_key": {Type: "string", Description: "Optional idempotency key."},
				"agent_id":   {Type: "string", Description: "Target session to close (for action='close')."},
			},
		},
	},
	{
		Name: "fleet_skill",
		Description: "List or read Fleet skills synced to this node on demand (bypasses harness skill-budget limits). " +
			"Reading a skill also returns its local `bundle_dir` for companion scripts and ready-to-call schemas for any declared `mcp_servers`.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"action":     {Type: "string", Enum: []string{"list", "read"}, Description: "Action ('read' when slug/name is given, else 'list')."},
				"slug":       {Type: "string", Description: "Skill slug to read."},
				"file":       {Type: "string", Description: "Optional companion file path inside the skill bundle (e.g. references/guide.md)."},
				"session_id": {Type: "string", Description: "Optional caller session_id for repository ranking."},
			},
		},
	},
	{
		Name:        "fleet_tools_search",
		Description: "Search extended Fleet tools (memory, Slack, Event Bus) plus tag-exposed external MCP and personal tools on this node.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"query":      {Type: "string", Description: "Search keywords (empty lists available extended tools)."},
				"category":   {Type: "string", Enum: []string{"all", "fleet", "mcp", "personal"}, Description: "Optional category filter."},
				"limit":      {Type: "integer", Description: "Maximum matches to return (default 20)."},
				"session_id": {Type: "string", Description: "Optional caller session_id for repo-relevance scoring."},
			},
		},
	},
	{
		Name:        "fleet_tool_call",
		Description: "Invoke any extended tool discovered via `fleet_tools_search` or `fleet_skill`.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"tool":       {Type: "string", Description: "Full tool name (e.g. fleet_memory_search, fleet_slack_read, mcp__gcal__list_events, personal_vault_search)."},
				"arguments":  {Type: "object", Description: "JSON arguments matching the tool's input_schema."},
				"session_id": {Type: "string", Description: "Optional caller session_id for repo-scoped calls."},
			},
			Required: []string{"tool"},
		},
	},
}

var builtInExtendedCatalog = []agents.ToolCatalogEntry{
	{
		FullName:    "fleet_memory_search",
		Category:    "fleet",
		Description: "Search shared Fleet memories across devices and harnesses using FTS5.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":      map[string]any{"type": "string", "description": "Search keywords (empty lists recent active memories)."},
				"scope":      map[string]any{"type": "string", "description": "Scope filter: 'current', 'global', 'repo:<name>', 'device:<name>', or 'all'."},
				"kind":       map[string]any{"type": "string", "enum": memory.ValidKinds},
				"tier":       map[string]any{"type": "string", "enum": memory.ValidTiers},
				"limit":      map[string]any{"type": "integer"},
				"session_id": map[string]any{"type": "string"},
			},
		},
	},
	{
		FullName:    "fleet_memory_get",
		Category:    "fleet",
		Description: "Fetch the full body and optional revision history of a shared Fleet memory entry.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"scope":           map[string]any{"type": "string"},
				"key":             map[string]any{"type": "string"},
				"include_history": map[string]any{"type": "boolean"},
			},
			"required": []string{"key"},
		},
	},
	{
		FullName:    "fleet_memory_set",
		Category:    "fleet",
		Description: "Create or update a durable shared Fleet memory on the lighthouse.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"key":        map[string]any{"type": "string"},
				"body":       map[string]any{"type": "string"},
				"scope":      map[string]any{"type": "string"},
				"kind":       map[string]any{"type": "string", "enum": memory.ValidKinds},
				"tier":       map[string]any{"type": "string", "enum": memory.ValidTiers},
				"summary":    map[string]any{"type": "string"},
				"session_id": map[string]any{"type": "string"},
			},
			"required": []string{"key", "body"},
		},
	},
	{
		FullName:    "fleet_memory_delete",
		Category:    "fleet",
		Description: "Archive (soft-delete) an obsolete shared Fleet memory entry.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"scope":      map[string]any{"type": "string"},
				"key":        map[string]any{"type": "string"},
				"session_id": map[string]any{"type": "string"},
			},
			"required": []string{"key"},
		},
	},
	{
		FullName:    "fleet_slack_channels",
		Category:    "fleet",
		Description: "List configured Slack accounts and mapped channels.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"account":     map[string]any{"type": "string"},
				"include_all": map[string]any{"type": "boolean"},
				"limit":       map[string]any{"type": "integer"},
			},
		},
	},
	{
		FullName:    "fleet_slack_read",
		Category:    "fleet",
		Description: "Read Slack channel history, a full thread, or search messages.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"account":   map[string]any{"type": "string"},
				"channel":   map[string]any{"type": "string"},
				"thread_ts": map[string]any{"type": "string"},
				"query":     map[string]any{"type": "string"},
				"oldest":    map[string]any{"type": "string"},
				"latest":    map[string]any{"type": "string"},
				"limit":     map[string]any{"type": "integer"},
			},
		},
	},
	{
		FullName:    "fleet_slack_send",
		Category:    "fleet",
		Description: "Send a message or thread reply to a Slack channel using Slacker.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"account":   map[string]any{"type": "string"},
				"channel":   map[string]any{"type": "string"},
				"text":      map[string]any{"type": "string"},
				"thread_ts": map[string]any{"type": "string"},
			},
			"required": []string{"channel", "text"},
		},
	},
	{
		FullName:    "fleet_events_emit",
		Category:    "fleet",
		Description: "Publish an event to the authoritative Fleet Event Bus.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"type":         map[string]any{"type": "string"},
				"severity":     map[string]any{"type": "string", "enum": []string{"info", "warn", "error", "critical"}},
				"subject":      map[string]any{"type": "string"},
				"channel_hint": map[string]any{"type": "string"},
				"dedupe_key":   map[string]any{"type": "string"},
				"title":        map[string]any{"type": "string"},
				"summary":      map[string]any{"type": "string"},
			},
		},
	},
	{
		FullName:    "fleet_events_list",
		Category:    "fleet",
		Description: "Query the authoritative Fleet Event Bus log.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"type":     map[string]any{"type": "string"},
				"severity": map[string]any{"type": "string", "enum": []string{"info", "warn", "error", "critical"}},
				"source":   map[string]any{"type": "string"},
				"subject":  map[string]any{"type": "string"},
				"after_id": map[string]any{"type": "integer"},
				"limit":    map[string]any{"type": "integer"},
			},
		},
	},
	{
		FullName:    "fleet_browser_status",
		Category:    "fleet",
		Description: "Return status, CDP URL, PID, and conflict diagnostics for the shared Fleet-managed agent Chrome.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	},
	{
		FullName:    "fleet_browser_ensure",
		Category:    "fleet",
		Description: "Enable and ensure the single shared prompt-free agent Chrome is running on CDP :9222, optionally opening a URL.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"open_url": map[string]any{"type": "string", "description": "Optional URL to open in a new tab once Chrome is ready."},
			},
		},
	},
	{
		FullName:    "fleet_browser_open",
		Category:    "fleet",
		Description: "Open a URL in a new tab of the shared Fleet-managed agent Chrome.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url": map[string]any{"type": "string", "description": "URL to open in a new tab."},
			},
			"required": []string{"url"},
		},
	},
	{
		FullName:    "fleet_browser_restart",
		Category:    "fleet",
		Description: "Restart the shared Fleet-managed agent Chrome instance.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	},
	{
		FullName:    "fleet_browser_stop",
		Category:    "fleet",
		Description: "Stop the shared Fleet-managed agent Chrome instance and disable auto-restart.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	},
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

func formatMCPToolError(err error) string {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && len(apiErr.RawBody) > 0 {
		var obj map[string]any
		if json.Unmarshal(apiErr.RawBody, &obj) == nil && (obj["reason"] != nil || obj["capability"] != nil || obj["session_state"] != nil) {
			if pretty, mErr := json.MarshalIndent(obj, "", "  "); mErr == nil {
				return string(pretty)
			}
		}
	}
	return err.Error()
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
		pretty, _ := json.MarshalIndent(data, "", "  ")
		return mcpRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: mcpToolCallResult{
			Content: []mcpTextContent{{Type: "text", Text: string(pretty)}},
			IsError: false,
		}}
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
	case "fleet_tool_call":
		return d.callGatewayToolCall(ctx, rawArgs, meta)
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

type peerGatewayArgs struct {
	Action         string   `json:"action"`
	AgentID        string   `json:"agent_id"`
	Device         string   `json:"device"`
	Repo           string   `json:"repo"`
	Harness        string   `json:"harness"`
	State          string   `json:"state"`
	IncludeClosed  bool     `json:"include_closed"`
	EventLimit     *int     `json:"event_limit"`
	Kinds          []string `json:"kinds"`
	Limit          *int     `json:"limit"`
	ArtifactAction string   `json:"artifact_action"`
	Kind           string   `json:"kind"`
	Path           string   `json:"path"`
	FinalOnly      bool     `json:"final_only"`
	LastN          int      `json:"last_n"`
	MaxChars       int      `json:"max_chars"`
}

func (d *Daemon) callGatewayPeers(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[peerGatewayArgs](rawArgs)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if action == "" {
		if strings.TrimSpace(a.AgentID) != "" {
			action = "inspect"
		} else {
			action = "list"
		}
	}
	switch action {
	case "providers":
		return d.callGatewayPeersProviders(ctx, a.Device)
	case "list":
		return d.callGatewayPeersList(ctx, a)
	case "inspect":
		id := strings.TrimSpace(a.AgentID)
		if id == "" {
			return nil, errors.New("agent_id is required for action='inspect'")
		}
		qs := ""
		if a.EventLimit != nil && *a.EventLimit > 0 {
			qs = "?event_limit=" + strconv.Itoa(*a.EventLimit)
		}
		return d.callGatewayAPI(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+qs, nil, 30*time.Second)
	case "events":
		return d.callGatewayPeersEvents(ctx, a)
	case "artifacts":
		return d.callGatewayPeersArtifacts(ctx, a)
	default:
		return nil, fmt.Errorf("unknown fleet_peers action %q", action)
	}
}

func (d *Daemon) callGatewayPeersProviders(ctx context.Context, device string) (any, error) {
	out, err := d.callGatewayAPI(ctx, http.MethodGet, "/v1/providers", nil, 15*time.Second)
	want := strings.TrimSpace(device)
	if err != nil || want == "" {
		return out, err
	}
	if m, ok := out.(map[string]any); ok {
		if nodes, ok := m["nodes"].([]any); ok {
			filtered := make([]any, 0, 1)
			for _, n := range nodes {
				if nm, ok := n.(map[string]any); ok {
					if dev, _ := nm["device"].(string); strings.EqualFold(dev, want) {
						filtered = append(filtered, n)
					}
				}
			}
			m["nodes"] = filtered
		}
		return m, nil
	}
	return out, nil
}

func (d *Daemon) callGatewayPeersList(ctx context.Context, a peerGatewayArgs) (any, error) {
	q := url.Values{}
	for k, v := range map[string]string{"device": a.Device, "repo": a.Repo, "harness": a.Harness, "state": a.State} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if a.IncludeClosed {
		q.Set("include_closed", "true")
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/sessions"+qs, nil, 30*time.Second)
}

func (d *Daemon) callGatewayPeersEvents(ctx context.Context, a peerGatewayArgs) (any, error) {
	id := strings.TrimSpace(a.AgentID)
	if id == "" {
		return nil, errors.New("agent_id is required for action='events'")
	}
	q := url.Values{}
	if len(a.Kinds) > 0 {
		q.Set("kinds", strings.Join(a.Kinds, ","))
	}
	if a.Limit != nil && *a.Limit > 0 {
		q.Set("limit", strconv.Itoa(*a.Limit))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/events"+qs, nil, 30*time.Second)
}

func (d *Daemon) callGatewayPeersArtifacts(ctx context.Context, a peerGatewayArgs) (any, error) {
	id := strings.TrimSpace(a.AgentID)
	if id == "" {
		return nil, errors.New("agent_id is required for action='artifacts'")
	}
	sub := strings.ToLower(strings.TrimSpace(a.ArtifactAction))
	if sub == "" {
		if a.Kind != "" || a.Path != "" || a.FinalOnly || a.LastN > 0 {
			sub = "read"
		} else {
			sub = "list"
		}
	}
	base := "/v1/sessions/" + url.PathEscape(id)
	if sub == "list" {
		return d.callGatewayAPI(ctx, http.MethodGet, base+"/artifacts", nil, 30*time.Second)
	}
	q := url.Values{}
	if a.Kind != "" {
		q.Set("kind", a.Kind)
	}
	if a.Path != "" {
		q.Set("path", a.Path)
	}
	if a.FinalOnly {
		q.Set("final_only", "1")
	}
	if a.LastN > 0 {
		q.Set("last_n", strconv.Itoa(a.LastN))
	}
	if a.MaxChars > 0 {
		q.Set("max_chars", strconv.Itoa(a.MaxChars))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, base+"/artifacts/read"+qs, nil, 30*time.Second)
}

type messageGatewayArgs struct {
	Action         string   `json:"action"`
	To             string   `json:"to"`
	AgentID        string   `json:"agent_id"`
	SessionID      string   `json:"session_id"`
	Message        string   `json:"message"`
	Question       string   `json:"question"`
	Mode           string   `json:"mode"`
	From           string   `json:"from"`
	NoteAction     string   `json:"note_action"`
	Body           string   `json:"body"`
	Author         string   `json:"author"`
	Limit          *int     `json:"limit"`
	NextStep       string   `json:"next_step"`
	Status         string   `json:"status"`
	Channel        string   `json:"channel"`
	TopicID        string   `json:"topic_id"`
	TimeoutSeconds *float64 `json:"timeout_seconds"`
	Name           string   `json:"name"`
}

func (d *Daemon) callGatewayMessage(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[messageGatewayArgs](rawArgs)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "follow_up":
		return d.callGatewayMessageFollowUp(ctx, a, meta)
	case "ask":
		return d.callGatewayMessageAsk(ctx, a)
	case "note":
		return d.callGatewayMessageNote(ctx, a, meta)
	case "handoff":
		return d.callGatewayMessageHandoff(ctx, a, meta)
	case "rename":
		return d.callGatewayMessageRename(ctx, a, meta)
	default:
		return nil, fmt.Errorf("unknown fleet_message action %q", strings.TrimSpace(a.Action))
	}
}

func (d *Daemon) callGatewayMessageFollowUp(ctx context.Context, a messageGatewayArgs, meta mcpCallerMeta) (any, error) {
	target := strings.TrimSpace(cmp.Or(a.To, a.AgentID))
	if target == "" {
		return nil, errors.New("to is required")
	}
	if strings.TrimSpace(a.Message) == "" {
		return nil, errors.New("message is required")
	}
	from := strings.TrimSpace(a.From)
	if from == "" {
		if _, ok := agents.ParseAssistantTarget(target); ok {
			from, _ = d.resolveGatewayCallerSession(ctx, meta, a.SessionID)
		}
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(target)+"/follow-up", map[string]any{
		"message": a.Message,
		"mode":    a.Mode,
		"from":    from,
	}, 30*time.Second)
}

func (d *Daemon) callGatewayMessageAsk(ctx context.Context, a messageGatewayArgs) (any, error) {
	target := strings.TrimSpace(cmp.Or(a.To, a.AgentID))
	if target == "" {
		return nil, errors.New("to is required")
	}
	q := strings.TrimSpace(cmp.Or(a.Question, a.Message))
	if q == "" {
		return nil, errors.New("question is required")
	}
	timeoutSec := 30.0
	if a.TimeoutSeconds != nil {
		timeoutSec = *a.TimeoutSeconds
	}
	httpTimeout := max(min(timeoutSec, 120.0)+10.0, 5.0)
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(target)+"/ask", map[string]any{
		"question": q,
		"timeout":  timeoutSec,
		"from":     a.From,
	}, time.Duration(httpTimeout*float64(time.Second)))
}

func (d *Daemon) callGatewayMessageNote(ctx context.Context, a messageGatewayArgs, meta mcpCallerMeta) (any, error) {
	target := strings.TrimSpace(cmp.Or(a.AgentID, a.To, a.SessionID))
	if target == "" {
		var rErr error
		target, rErr = d.resolveGatewayCallerSession(ctx, meta, "")
		if rErr != nil {
			return nil, rErr
		}
	}
	if target == "" {
		return nil, errors.New("agent_id is required")
	}
	sub := strings.ToLower(strings.TrimSpace(a.NoteAction))
	if sub == "" {
		if strings.TrimSpace(cmp.Or(a.Body, a.Message)) != "" {
			sub = "add"
		} else {
			sub = "list"
		}
	}
	p := "/v1/sessions/" + url.PathEscape(target) + "/notes"
	if sub == "list" {
		if a.Limit != nil && *a.Limit > 0 {
			p += "?limit=" + strconv.Itoa(*a.Limit)
		}
		return d.callGatewayAPI(ctx, http.MethodGet, p, nil, 30*time.Second)
	}
	return d.callGatewayAPI(ctx, http.MethodPost, p, map[string]string{
		"body":   cmp.Or(a.Body, a.Message),
		"author": a.Author,
	}, 30*time.Second)
}

func (d *Daemon) callGatewayMessageHandoff(ctx context.Context, a messageGatewayArgs, meta mcpCallerMeta) (any, error) {
	if strings.TrimSpace(a.Message) == "" {
		return nil, errors.New("message is required")
	}
	sid, rErr := d.resolveGatewayCallerSession(ctx, meta, a.SessionID)
	if rErr != nil {
		return nil, rErr
	}
	body := map[string]any{
		"message":   a.Message,
		"next_step": a.NextStep,
		"status":    a.Status,
		"channel":   a.Channel,
		"topic_id":  a.TopicID,
	}
	if sid != "" {
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/handoff", body, 30*time.Second)
	}
	body["harness"] = meta.Harness
	body["cwd"] = meta.CWD
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/handoff", body, 30*time.Second)
}

func (d *Daemon) callGatewayMessageRename(ctx context.Context, a messageGatewayArgs, meta mcpCallerMeta) (any, error) {
	if strings.TrimSpace(a.Name) == "" {
		return nil, errors.New("name is required")
	}
	target, rErr := d.resolveGatewayCallerSession(ctx, meta, cmp.Or(a.SessionID, a.AgentID))
	if rErr != nil {
		return nil, rErr
	}
	if target == "" {
		return nil, errors.New("session_id could not be inferred; pass session_id explicitly")
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(target)+"/rename", map[string]string{
		"name": a.Name,
	}, 30*time.Second)
}

func (d *Daemon) callGatewayWatch(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[struct {
		Action         string   `json:"action"`
		Target         string   `json:"target"`
		TargetDevice   string   `json:"target_device"`
		TargetName     string   `json:"target_name"`
		Events         []string `json:"events"`
		Once           bool     `json:"once"`
		AllowPending   bool     `json:"allow_pending"`
		IncludeCurrent bool     `json:"include_current"`
		TimeoutSeconds *float64 `json:"timeout_seconds"`
		WatchID        string   `json:"watch_id"`
		SessionID      string   `json:"session_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(cmp.Or(strings.TrimSpace(a.Action), "create"))
	switch action {
	case "list":
		q := url.Values{}
		if a.Target != "" {
			q.Set("target", a.Target)
		}
		qs := ""
		if enc := q.Encode(); enc != "" {
			qs = "?" + enc
		}
		return d.callGatewayAPI(ctx, http.MethodGet, "/v1/sessions/watches"+qs, nil, 30*time.Second)
	case "delete":
		id := cmp.Or(strings.TrimSpace(a.WatchID), "by-target")
		q := url.Values{}
		if id == "by-target" && a.Target != "" {
			q.Set("target", a.Target)
		}
		qs := ""
		if enc := q.Encode(); enc != "" {
			qs = "?" + enc
		}
		return d.callGatewayAPI(ctx, http.MethodDelete, "/v1/sessions/watches/"+url.PathEscape(id)+qs, nil, 30*time.Second)
	case "wait":
		timeout := 30.0
		if a.TimeoutSeconds != nil && *a.TimeoutSeconds > 0 {
			timeout = *a.TimeoutSeconds
		}
		httpTimeout := max(min(timeout, 120.0)+10.0, 5.0)
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/watches/wait", map[string]any{
			"target":          a.Target,
			"target_device":   a.TargetDevice,
			"target_name":     a.TargetName,
			"events":          a.Events,
			"timeout":         timeout,
			"include_current": a.IncludeCurrent,
			"allow_pending":   a.AllowPending,
		}, time.Duration(httpTimeout*float64(time.Second)))
	case "create":
		sid, rErr := d.resolveGatewayCallerSession(ctx, meta, a.SessionID)
		if rErr != nil {
			return nil, rErr
		}
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/watches", map[string]any{
			"session_id":    sid,
			"target":        a.Target,
			"target_device": a.TargetDevice,
			"target_name":   a.TargetName,
			"events":        a.Events,
			"once":          a.Once,
			"allow_pending": a.AllowPending,
		}, 30*time.Second)
	default:
		return nil, fmt.Errorf("unknown fleet_watch action %q", action)
	}
}

func (d *Daemon) callGatewaySpawn(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Action    string `json:"action"`
		Harness   string `json:"harness"`
		Backend   string `json:"backend"`
		Device    string `json:"device"`
		RepoPath  string `json:"repo_path"`
		Name      string `json:"name"`
		Prompt    string `json:"prompt"`
		Policy    string `json:"policy"`
		Model     string `json:"model"`
		Strategy  string `json:"strategy"`
		DedupeKey string `json:"dedupe_key"`
		AgentID   string `json:"agent_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if action == "" {
		if strings.TrimSpace(a.AgentID) != "" && strings.TrimSpace(a.Harness) == "" {
			action = "close"
		} else {
			action = "spawn"
		}
	}
	switch action {
	case "spawn":
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/spawn", map[string]any{
			"source":     "mcp",
			"harness":    a.Harness,
			"backend":    a.Backend,
			"device":     a.Device,
			"repo_path":  a.RepoPath,
			"name":       a.Name,
			"prompt":     a.Prompt,
			"policy":     a.Policy,
			"model":      a.Model,
			"strategy":   a.Strategy,
			"dedupe_key": a.DedupeKey,
		}, 30*time.Second)
	case "close":
		target := strings.TrimSpace(a.AgentID)
		if target == "" {
			return nil, errors.New("agent_id is required for action='close'")
		}
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(target)+"/close", map[string]any{}, 30*time.Second)
	case "close_all":
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/close-all", map[string]string{
			"harness": a.Harness,
			"device":  a.Device,
		}, 30*time.Second)
	default:
		return nil, fmt.Errorf("unknown fleet_spawn action %q", action)
	}
}

func (d *Daemon) callGatewaySkill(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[struct {
		Action    string `json:"action"`
		Slug      string `json:"slug"`
		Name      string `json:"name"`
		File      string `json:"file"`
		SessionID string `json:"session_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	slug := strings.TrimSpace(cmp.Or(a.Slug, a.Name))
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if action == "" {
		if slug != "" {
			action = "read"
		} else {
			action = "list"
		}
	}
	switch action {
	case "list":
		return d.callGatewaySkillList(d.callerRepoSlug(ctx, meta, a.SessionID)), nil
	case "read":
		return d.callGatewaySkillRead(slug, a.File)
	default:
		return nil, fmt.Errorf("unknown fleet_skill action %q", action)
	}
}

func (d *Daemon) callGatewaySkillList(callerRepo string) map[string]any {
	d.gatewayMu.RLock()
	skillsCopy := make([]agents.SkillBundle, 0, len(d.skills))
	for _, sk := range d.skills {
		skillsCopy = append(skillsCopy, sk)
	}
	effTags := slices.Clone(d.effectiveTags)
	d.gatewayMu.RUnlock()

	type skillSummary struct {
		Name            string   `json:"name"`
		Description     string   `json:"description,omitempty"`
		Delivery        string   `json:"delivery"`
		Core            bool     `json:"core,omitempty"`
		Repos           []string `json:"repos,omitempty"`
		MCPServers      []string `json:"mcp_servers,omitempty"`
		LocalMCPServers []string `json:"local_mcp_servers,omitempty"`
		MissingMCPs     []string `json:"missing_mcps,omitempty"`
		Files           []string `json:"files,omitempty"`
	}
	slices.SortFunc(skillsCopy, func(x, y agents.SkillBundle) int {
		rx := callerRepo != "" && slices.Contains(x.Repos, callerRepo)
		ry := callerRepo != "" && slices.Contains(y.Repos, callerRepo)
		if rx != ry {
			if rx {
				return -1
			}
			return 1
		}
		return strings.Compare(x.Name, y.Name)
	})
	items := make([]skillSummary, 0, len(skillsCopy))
	for _, sk := range skillsCopy {
		files := make([]string, 0, len(sk.Files))
		for _, f := range sk.Files {
			files = append(files, f.Path)
		}
		items = append(items, skillSummary{
			Name:            sk.Name,
			Description:     sk.Description,
			Delivery:        sk.Delivery,
			Core:            sk.Core,
			Repos:           sk.Repos,
			MCPServers:      sk.MCPServers,
			LocalMCPServers: sk.LocalMCPServers,
			MissingMCPs:     sk.MissingMCPs,
			Files:           files,
		})
	}
	return map[string]any{"effective_tags": effTags, "skills": items}
}

func (d *Daemon) callGatewaySkillRead(slug, reqFile string) (any, error) {
	if slug == "" {
		return nil, errors.New("slug is required for action='read'")
	}
	d.gatewayMu.RLock()
	sk, ok := d.skills[slug]
	toolsCopy := slices.Clone(d.tools)
	d.gatewayMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("skill %q is not synced to this node", slug)
	}
	files := make([]string, 0, len(sk.Files))
	for _, f := range sk.Files {
		files = append(files, f.Path)
	}
	content := sk.Content
	targetFile := "SKILL.md"
	if rel := strings.TrimSpace(reqFile); rel != "" && rel != "SKILL.md" {
		clean := filepath.ToSlash(filepath.Clean(rel))
		found := false
		for _, f := range sk.Files {
			if f.Path == clean {
				content = f.Content
				targetFile = clean
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("file %q not found in skill %q", rel, slug)
		}
	}
	mcpTools := make([]agents.ToolCatalogEntry, 0)
	if len(sk.MCPServers) > 0 {
		want := make(map[string]bool, len(sk.MCPServers))
		for _, s := range sk.MCPServers {
			want[strings.ToLower(s)] = true
		}
		for _, t := range toolsCopy {
			if want[strings.ToLower(t.ServerName)] {
				mcpTools = append(mcpTools, t)
			}
		}
	}
	return map[string]any{
		"name":              sk.Name,
		"description":       sk.Description,
		"delivery":          sk.Delivery,
		"bundle_dir":        filepath.Join(d.effectiveSkillsDir(), slug),
		"file":              targetFile,
		"files":             files,
		"content":           content,
		"mcp_servers":       sk.MCPServers,
		"local_mcp_servers": sk.LocalMCPServers,
		"missing_mcps":      sk.MissingMCPs,
		"mcp_tools":         mcpTools,
	}, nil
}

func (d *Daemon) listSkillResources() []map[string]any {
	d.gatewayMu.RLock()
	defer d.gatewayMu.RUnlock()
	names := make([]string, 0, len(d.skills))
	for k := range d.skills {
		names = append(names, k)
	}
	slices.Sort(names)
	out := make([]map[string]any, 0, len(names))
	for _, k := range names {
		sk := d.skills[k]
		out = append(out, map[string]any{
			"uri":         "fleet://skills/" + sk.Name,
			"name":        sk.Name,
			"description": sk.Description,
			"mimeType":    "text/markdown",
		})
	}
	return out
}

func (d *Daemon) readSkillResource(uri string) ([]map[string]any, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(uri), "fleet://skills/")
	if !ok || rest == "" {
		return nil, fmt.Errorf("invalid resource URI %q", uri)
	}
	slug, rel, hasRel := strings.Cut(rest, "/")
	d.gatewayMu.RLock()
	sk, found := d.skills[slug]
	d.gatewayMu.RUnlock()
	if !found {
		return nil, fmt.Errorf("skill %q not found", slug)
	}
	text := sk.Content
	if hasRel && rel != "" && rel != "SKILL.md" {
		matched := false
		for _, f := range sk.Files {
			if f.Path == rel {
				text = f.Content
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("skill file %q not found", rel)
		}
	}
	return []map[string]any{{
		"uri":      uri,
		"mimeType": "text/markdown",
		"text":     text,
	}}, nil
}

func (d *Daemon) callGatewayToolsSearch(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[struct {
		Query     string `json:"query"`
		Category  string `json:"category"`
		Limit     int    `json:"limit"`
		SessionID string `json:"session_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	catFilter := strings.ToLower(cmp.Or(strings.TrimSpace(a.Category), "all"))
	limit := a.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	callerRepo := d.callerRepoSlug(ctx, meta, a.SessionID)
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(a.Query)))

	d.gatewayMu.RLock()
	dynamicTools := slices.Clone(d.tools)
	effTags := slices.Clone(d.effectiveTags)
	d.gatewayMu.RUnlock()

	all := make([]agents.ToolCatalogEntry, 0, len(builtInExtendedCatalog)+len(dynamicTools))
	all = append(all, builtInExtendedCatalog...)
	all = append(all, dynamicTools...)

	type scored struct {
		entry agents.ToolCatalogEntry
		score int
	}
	var hits []scored
	for _, t := range all {
		if catFilter != "all" && t.Category != catFilter {
			continue
		}
		score := 0
		if len(terms) == 0 {
			score = 1
		} else {
			hay := strings.ToLower(t.FullName + " " + t.ServerName + " " + t.Description + " " + strings.Join(t.Tags, " "))
			matchedAll := true
			for _, term := range terms {
				if !strings.Contains(hay, term) {
					matchedAll = false
					break
				}
				switch {
				case strings.Contains(strings.ToLower(t.FullName), term):
					score += 4
				case strings.Contains(strings.ToLower(t.ServerName), term):
					score += 3
				default:
					score++
				}
			}
			if !matchedAll {
				continue
			}
		}
		if callerRepo != "" && slices.Contains(t.Repos, callerRepo) {
			score += 5
		}
		hits = append(hits, scored{entry: t, score: score})
	}
	slices.SortFunc(hits, func(x, y scored) int {
		if x.score != y.score {
			return y.score - x.score
		}
		return strings.Compare(x.entry.FullName, y.entry.FullName)
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]agents.ToolCatalogEntry, len(hits))
	for i, h := range hits {
		out[i] = h.entry
	}
	return map[string]any{"effective_tags": effTags, "tools": out}, nil
}

func (d *Daemon) callGatewayToolCall(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[struct {
		Tool      string          `json:"tool"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		SessionID string          `json:"session_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	toolName := strings.TrimSpace(cmp.Or(a.Tool, a.Name))
	if toolName == "" {
		return nil, errors.New("tool is required")
	}
	argsRaw := a.Arguments
	if len(bytes.TrimSpace(argsRaw)) == 0 {
		argsRaw = json.RawMessage(`{}`)
	}

	switch toolName {
	case "fleet_memory_search":
		return d.callGatewayMemorySearch(ctx, argsRaw, meta, a.SessionID)
	case "fleet_memory_get":
		return d.callGatewayMemoryGet(ctx, argsRaw)
	case "fleet_memory_set":
		return d.callGatewayMemorySet(ctx, argsRaw, meta, a.SessionID)
	case "fleet_memory_delete":
		return d.callGatewayMemoryDelete(ctx, argsRaw, meta, a.SessionID)
	case "fleet_slack_channels":
		return d.callGatewaySlackChannels(ctx, argsRaw)
	case "fleet_slack_read":
		return d.callGatewaySlackRead(ctx, argsRaw)
	case "fleet_slack_send":
		return d.callGatewaySlackSend(ctx, argsRaw)
	case "fleet_events_emit":
		return d.callGatewayEventsEmit(ctx, argsRaw)
	case "fleet_events_list":
		return d.callGatewayEventsList(ctx, argsRaw)
	case "fleet_browser_status", "fleet_browser_ensure", "fleet_browser_open", "fleet_browser_restart", "fleet_browser_stop":
		return d.callGatewayBrowserTool(ctx, toolName, argsRaw)
	case "personal_vault_search", "personal_vault_read", "personal_vault_capture", "personal_user_location":
		return d.callGatewayPersonalTool(ctx, toolName, argsRaw)
	default:
		if strings.HasPrefix(toolName, "mcp__") {
			parsedArgs := map[string]any{}
			if len(argsRaw) > 0 && string(bytes.TrimSpace(argsRaw)) != "null" {
				if err := json.Unmarshal(argsRaw, &parsedArgs); err != nil {
					return nil, err
				}
			}
			return d.callGatewayAPI(ctx, http.MethodPost, "/v1/fleet/mcp/call", map[string]any{
				"tool":      toolName,
				"arguments": parsedArgs,
			}, 60*time.Second)
		}
		return nil, fmt.Errorf("unknown extended tool %q", toolName)
	}
}

func (d *Daemon) callGatewayPersonalTool(ctx context.Context, toolName string, argsRaw json.RawMessage) (any, error) {
	switch toolName {
	case "personal_vault_search":
		p, err := decodeMCPArgs[struct {
			Query string `json:"query"`
			Vault string `json:"vault"`
			Limit int    `json:"limit"`
		}](argsRaw)
		if err != nil {
			return nil, err
		}
		q := url.Values{"q": {strings.TrimSpace(p.Query)}}
		if p.Vault != "" {
			q.Set("vault", p.Vault)
		}
		if p.Limit > 0 {
			q.Set("limit", strconv.Itoa(p.Limit))
		}
		return d.callGatewayAPI(ctx, http.MethodGet, "/v1/personal/vault/search?"+q.Encode(), nil, 30*time.Second)
	case "personal_vault_read":
		p, err := decodeMCPArgs[struct {
			Path  string `json:"path"`
			Vault string `json:"vault"`
		}](argsRaw)
		if err != nil {
			return nil, err
		}
		q := url.Values{"path": {strings.TrimSpace(p.Path)}}
		if p.Vault != "" {
			q.Set("vault", p.Vault)
		}
		return d.callGatewayAPI(ctx, http.MethodGet, "/v1/personal/vault/read?"+q.Encode(), nil, 30*time.Second)
	case "personal_vault_capture":
		p, err := decodeMCPArgs[struct {
			Path    string `json:"path"`
			Content string `json:"content"`
			Vault   string `json:"vault"`
			Append  bool   `json:"append"`
		}](argsRaw)
		if err != nil {
			return nil, err
		}
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/personal/vault/capture", map[string]any{
			"path":    p.Path,
			"content": p.Content,
			"vault":   p.Vault,
			"append":  p.Append,
		}, 30*time.Second)
	case "personal_user_location":
		return d.callGatewayAPI(ctx, http.MethodGet, "/v1/personal/location", nil, 15*time.Second)
	default:
		return nil, fmt.Errorf("unknown personal tool %q", toolName)
	}
}

func splitGatewayScopeKey(scope, key string, fallbackFn func() string) (string, string) {
	scope = strings.TrimSpace(scope)
	key = strings.TrimSpace(key)
	if scope == "" {
		if idx := strings.IndexByte(key, '/'); idx > 0 {
			scope = key[:idx]
			key = key[idx+1:]
		} else if fallbackFn != nil {
			scope = fallbackFn()
		}
	}
	return scope, key
}

func (d *Daemon) callGatewayMemorySearch(ctx context.Context, raw json.RawMessage, meta mcpCallerMeta, fallbackSID string) (any, error) {
	a, err := decodeMCPArgs[struct {
		Query     string `json:"query"`
		Scope     string `json:"scope"`
		Kind      string `json:"kind"`
		Tier      string `json:"tier"`
		Limit     *int   `json:"limit"`
		SessionID string `json:"session_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if strings.TrimSpace(a.Query) != "" {
		q.Set("q", strings.TrimSpace(a.Query))
	}
	switch strings.TrimSpace(a.Scope) {
	case "", "current":
		if repo := d.callerRepoSlug(ctx, meta, cmp.Or(a.SessionID, fallbackSID)); repo != "" {
			q.Set("scopes", "global,repo:"+repo)
		} else {
			q.Set("scope", "global")
		}
	case "all":
	default:
		q.Set("scope", strings.TrimSpace(a.Scope))
	}
	if a.Kind != "" {
		q.Set("kind", a.Kind)
	}
	if a.Tier != "" {
		q.Set("tier", a.Tier)
	}
	if a.Limit != nil && *a.Limit > 0 {
		q.Set("limit", strconv.Itoa(*a.Limit))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/memory"+qs, nil, 15*time.Second)
}

func (d *Daemon) callGatewayMemoryGet(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Scope          string `json:"scope"`
		Key            string `json:"key"`
		IncludeHistory bool   `json:"include_history"`
	}](raw)
	if err != nil {
		return nil, err
	}
	scope, key := splitGatewayScopeKey(a.Scope, a.Key, func() string { return "global" })
	q := url.Values{"scope": {scope}, "key": {key}}
	if a.IncludeHistory {
		q.Set("history", "true")
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/memory/item?"+q.Encode(), nil, 15*time.Second)
}

func (d *Daemon) callGatewayMemorySet(ctx context.Context, raw json.RawMessage, meta mcpCallerMeta, fallbackSID string) (any, error) {
	a, err := decodeMCPArgs[struct {
		Scope     string `json:"scope"`
		Key       string `json:"key"`
		Kind      string `json:"kind"`
		Tier      string `json:"tier"`
		Summary   string `json:"summary"`
		Body      string `json:"body"`
		SessionID string `json:"session_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	sid := cmp.Or(a.SessionID, fallbackSID)
	scope, key := splitGatewayScopeKey(a.Scope, a.Key, func() string {
		if repo := d.callerRepoSlug(ctx, meta, sid); repo != "" {
			return "repo:" + repo
		}
		return "global"
	})
	body := map[string]any{
		"scope":   scope,
		"key":     key,
		"kind":    cmp.Or(a.Kind, "project"),
		"tier":    a.Tier,
		"summary": a.Summary,
		"body":    a.Body,
		"source":  "fleet",
		"harness": meta.Harness,
	}
	if sid != "" {
		body["session_id"] = sid
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/memory", body, 15*time.Second)
}

func (d *Daemon) callGatewayMemoryDelete(ctx context.Context, raw json.RawMessage, meta mcpCallerMeta, fallbackSID string) (any, error) {
	a, err := decodeMCPArgs[struct {
		Scope     string `json:"scope"`
		Key       string `json:"key"`
		SessionID string `json:"session_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	sid := cmp.Or(a.SessionID, fallbackSID)
	scope, key := splitGatewayScopeKey(a.Scope, a.Key, func() string {
		if repo := d.callerRepoSlug(ctx, meta, sid); repo != "" {
			return "repo:" + repo
		}
		return "global"
	})
	q := url.Values{"scope": {scope}, "key": {key}, "harness": {meta.Harness}}
	if sid != "" {
		q.Set("session_id", sid)
	}
	return d.callGatewayAPI(ctx, http.MethodDelete, "/v1/memory/item?"+q.Encode(), nil, 15*time.Second)
}

func (d *Daemon) callGatewaySlackChannels(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Account    string `json:"account"`
		IncludeAll bool   `json:"include_all"`
		Limit      *int   `json:"limit"`
	}](raw)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if acct := strings.TrimSpace(a.Account); acct != "" {
		q.Set("account", acct)
	}
	if a.IncludeAll {
		q.Set("include_all", "true")
	}
	if a.Limit != nil && *a.Limit > 0 {
		q.Set("limit", strconv.Itoa(*a.Limit))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/slacker/channels"+qs, nil, 15*time.Second)
}

func (d *Daemon) callGatewaySlackRead(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Account  string `json:"account"`
		Channel  string `json:"channel"`
		ThreadTS string `json:"thread_ts"`
		Query    string `json:"query"`
		Oldest   string `json:"oldest"`
		Latest   string `json:"latest"`
		Limit    *int   `json:"limit"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Channel) == "" && strings.TrimSpace(a.Query) == "" {
		return nil, errors.New("channel or query is required")
	}
	q := url.Values{}
	if acct := strings.TrimSpace(a.Account); acct != "" {
		q.Set("account", acct)
	}
	if ch := strings.TrimSpace(a.Channel); ch != "" {
		q.Set("channel", ch)
	}
	if ts := strings.TrimSpace(a.ThreadTS); ts != "" {
		q.Set("thread_ts", ts)
	}
	if query := strings.TrimSpace(a.Query); query != "" {
		q.Set("query", query)
	}
	if oldest := strings.TrimSpace(a.Oldest); oldest != "" {
		q.Set("oldest", oldest)
	}
	if latest := strings.TrimSpace(a.Latest); latest != "" {
		q.Set("latest", latest)
	}
	if a.Limit != nil && *a.Limit > 0 {
		q.Set("limit", strconv.Itoa(*a.Limit))
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/slacker/messages?"+q.Encode(), nil, 15*time.Second)
}

func (d *Daemon) callGatewaySlackSend(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Account  string `json:"account"`
		Channel  string `json:"channel"`
		Text     string `json:"text"`
		ThreadTS string `json:"thread_ts"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Channel) == "" || strings.TrimSpace(a.Text) == "" {
		return nil, errors.New("channel and text are required")
	}
	body := map[string]string{"channel": strings.TrimSpace(a.Channel), "text": a.Text}
	if acct := strings.TrimSpace(a.Account); acct != "" {
		body["account"] = acct
	}
	if ts := strings.TrimSpace(a.ThreadTS); ts != "" {
		body["thread_ts"] = ts
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/slacker/send", body, 15*time.Second)
}

func (d *Daemon) callGatewayEventsEmit(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Type        string `json:"type"`
		Severity    string `json:"severity"`
		Subject     string `json:"subject"`
		ChannelHint string `json:"channel_hint"`
		DedupeKey   string `json:"dedupe_key"`
		Title       string `json:"title"`
		Summary     string `json:"summary"`
	}](raw)
	if err != nil {
		return nil, err
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/events", map[string]any{
		"type":         a.Type,
		"severity":     a.Severity,
		"subject":      a.Subject,
		"channel_hint": a.ChannelHint,
		"dedupe_key":   a.DedupeKey,
		"title":        a.Title,
		"summary":      a.Summary,
	}, 30*time.Second)
}

func (d *Daemon) callGatewayEventsList(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Type     string `json:"type"`
		Severity string `json:"severity"`
		Source   string `json:"source"`
		Subject  string `json:"subject"`
		AfterID  int64  `json:"after_id"`
		Limit    int    `json:"limit"`
	}](raw)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	for k, v := range map[string]string{"type": a.Type, "severity": a.Severity, "source": a.Source, "subject": a.Subject} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if a.AfterID > 0 {
		q.Set("after_id", strconv.FormatInt(a.AfterID, 10))
	}
	if a.Limit > 0 {
		q.Set("limit", strconv.Itoa(a.Limit))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/events"+qs, nil, 30*time.Second)
}

func (d *Daemon) callGatewayBrowserTool(ctx context.Context, toolName string, raw json.RawMessage) (any, error) {
	mgr := d.browserManager()
	switch toolName {
	case "fleet_browser_status":
		return mgr.Status(ctx), nil
	case "fleet_browser_ensure":
		p, err := decodeMCPArgs[struct {
			OpenURL string `json:"open_url"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return mgr.Ensure(ctx, BrowserEnsureRequest{OpenURL: p.OpenURL})
	case "fleet_browser_open":
		p, err := decodeMCPArgs[struct {
			URL string `json:"url"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(p.URL) == "" {
			return nil, errors.New("url is required")
		}
		return mgr.OpenTab(ctx, p.URL)
	case "fleet_browser_restart":
		return mgr.Restart(ctx)
	case "fleet_browser_stop":
		return mgr.Stop(ctx, true)
	default:
		return nil, fmt.Errorf("unknown browser tool %q", toolName)
	}
}
