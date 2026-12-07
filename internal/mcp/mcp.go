// Package mcp implements the stdio MCP JSON-RPC 2.0 server bridging local agent sessions to the lighthouse API.
package mcp

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/hooks"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/version"
)

const (
	maxMCPRequestBytes     = 4 * 1024 * 1024
	maxConcurrentToolCalls = 16
)

type toolSchemaProp struct {
	Type        string            `json:"type"`
	Enum        []string          `json:"enum,omitempty"`
	Items       map[string]string `json:"items,omitempty"`
	Description string            `json:"description"`
}

type toolInputSchema struct {
	Type       string                    `json:"type"`
	Properties map[string]toolSchemaProp `json:"properties"`
	Required   []string                  `json:"required,omitempty"`
}

// ToolDef defines one MCP tool schema returned by tools/list.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema toolInputSchema `json:"inputSchema"`
}

// Tools defines the MCP tools exposed to agent harnesses.
var Tools = []ToolDef{
	{
		Name: "fleet_providers",
		Description: "Inspect connected machines (`fleet node` daemons), providers (`claude`, `codex`, `antigravity`), " +
			"available backends (`app`, `rex`, `tmux`), capability profiles, and routing configuration. " +
			"Call this before spawning or selecting a backend so you know what each machine supports upfront.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"device": {Type: "string", Description: "Optional device filter."},
			},
		},
	},
	{
		Name: "fleet_list_agents",
		Description: "List AI agent sessions (claude, codex, antigravity) across the Fleet, including backend (`app`, `rex`, `tmux`), " +
			"state (`working`, `waiting_permission`, `waiting_question`, `waiting_process`, `idle`, `closed`), live capabilities, last TurnDigest summary, and pending actions.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"device":         {Type: "string", Description: "Optional fleet device name filter (e.g. lighthouse, laptop)."},
				"repo":           {Type: "string", Description: "Optional repository name filter."},
				"harness":        {Type: "string", Enum: paths.Harnesses, Description: "Optional provider/harness filter."},
				"state":          {Type: "string", Enum: []string{"working", "waiting", "waiting_permission", "waiting_question", "waiting_process", "idle", "closed"}, Description: "Optional state filter ('waiting' matches waiting_permission and waiting_question)."},
				"include_closed": {Type: "boolean", Description: "Include recently closed or archived sessions."},
			},
		},
	},
	{
		Name: "fleet_inspect_agent",
		Description: "Inspect one Fleet session's full state, backend, live capabilities, pending permission/question prompt, " +
			"last TurnDigest, git status/diff summary, filtered ACP events, indexed artifacts, and shared notes.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"agent_id":    {Type: "string", Description: "Target session name (or device/name), title, short ID, or full session_id."},
				"event_limit": {Type: "integer", Description: "Optional maximum number of recent filtered events to include."},
			},
			Required: []string{"agent_id"},
		},
	},
	{
		Name: "fleet_session_events",
		Description: "Read ACP v2-shaped filtered events for a session (`state_update`, `turn_digest`, `plan_update`, `artifact_update`, `diff_summary`, `tool_error`, `note_update`). " +
			"Does not wake or interrupt the target session.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"agent_id": {Type: "string", Description: "Target session name, device/name, short ID, or full session_id."},
				"kinds":    {Type: "array", Items: map[string]string{"type": "string"}, Description: "Optional event kinds to include."},
				"limit":    {Type: "integer", Description: "Maximum events to return (default 50)."},
			},
			Required: []string{"agent_id"},
		},
	},
	{
		Name:        "fleet_session_artifacts",
		Description: "List indexed artifacts & git diff summary for a session, or read a specific artifact, git diff, or bounded transcript on demand from its `fleet node`.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"agent_id":   {Type: "string", Description: "Target session name, device/name, short ID, or full session_id."},
				"action":     {Type: "string", Enum: []string{"list", "read"}, Description: "Action ('list' indexed artifacts or 'read' artifact/git_diff/transcript; defaults to 'read' when kind/path is set)."},
				"kind":       {Type: "string", Enum: []string{"artifact", "git_diff", "transcript"}, Description: "Artifact kind when reading (default: artifact if path given, else git_diff)."},
				"path":       {Type: "string", Description: "Indexed artifact file path (for kind='artifact')."},
				"final_only": {Type: "boolean", Description: "When kind='transcript', return only the complete final assistant response."},
				"last_n":     {Type: "integer", Description: "When kind='transcript', return only the last N transcript entries."},
				"max_chars":  {Type: "integer", Description: "Maximum response character budget (default 120000)."},
			},
			Required: []string{"agent_id"},
		},
	},
	{
		Name:        "fleet_session_note",
		Description: "List or append shared notes attached to a session without waking or interrupting it.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"agent_id": {Type: "string", Description: "Target session name, device/name, short ID, or full session_id."},
				"action":   {Type: "string", Enum: []string{"list", "add"}, Description: "Action ('add' when body is provided, otherwise 'list')."},
				"body":     {Type: "string", Description: "Note body to attach (for action='add')."},
				"author":   {Type: "string", Description: "Optional author label."},
				"limit":    {Type: "integer", Description: "Max notes to return when listing (default 50)."},
			},
			Required: []string{"agent_id"},
		},
	},
	{
		Name: "fleet_follow_up",
		Description: "Send a follow-up prompt/instruction to a live Fleet session via its `fleet node`, validated upfront against live provider capabilities, " +
			"or hand off to the always-on assistant via `assistant` / `assistant:<channel>`. " +
			"Returns structured capability error JSON (`capability_unsupported`, `capability_unavailable`, `session_blocked`, `device_offline`, `session_closed`) when a delivery path is unsupported or unavailable.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"to":      {Type: "string", Description: "Target session name (or device/name), title, short ID, full session_id, or 'assistant' / 'assistant:<channel>'."},
				"message": {Type: "string", Description: "Follow-up instruction or message text."},
				"mode":    {Type: "string", Enum: []string{"auto", "wake_idle", "queue_next", "steer"}, Description: "Delivery mode (default: auto)."},
				"from":    {Type: "string", Description: "Optional sender label."},
			},
			Required: []string{"to", "message"},
		},
	},
	{
		Name: "fleet_handoff",
		Description: "Hand off results, blockers, or a requested next step from the current Fleet session back to the always-on assistant, " +
			"routing to the originating watched channel and topic when available (works from any enrolled device).",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"message":    {Type: "string", Description: "Summary of what was completed, discovered, or is blocked."},
				"next_step":  {Type: "string", Description: "Optional explicit next action requested from the assistant."},
				"status":     {Type: "string", Enum: []string{"ready", "done", "blocked", "needs_input", "progress"}, Description: "Handoff status (default: ready)."},
				"session_id": {Type: "string", Description: "Source session ID or handle (optional; inferred when omitted)."},
				"channel":    {Type: "string", Description: "Optional target assistant channel override (e.g. fleet-ops, general)."},
				"topic_id":   {Type: "string", Description: "Optional target assistant topic ID override."},
			},
			Required: []string{"message"},
		},
	},
	{
		Name:        "fleet_ask_agent",
		Description: "Send a question to another capable Fleet session and wait for its next TurnDigest reply.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"to":              {Type: "string", Description: "Target session name (or device/name), title, short ID, or full session_id."},
				"question":        {Type: "string", Description: "Question to ask the peer session."},
				"timeout_seconds": {Type: "number", Description: "Maximum seconds to wait for a reply (default 30, max 120)."},
				"from":            {Type: "string", Description: "Optional sender label."},
			},
			Required: []string{"to", "question"},
		},
	},
	{
		Name:        "fleet_spawn_agent",
		Description: "Spawn a new provider session on any online `fleet node`, choosing explicit backend (`auto`, `app`, `rex`, `tmux`).",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"harness":   {Type: "string", Enum: paths.Harnesses, Description: "Provider/harness to spawn (`claude`, `codex`, or `antigravity`)."},
				"backend":   {Type: "string", Enum: []string{"auto", "app", "rex", "tmux"}, Description: "Execution backend (`auto` uses provider default; `rex` or `tmux` spawns inside terminal)."},
				"device":    {Type: "string", Description: "Target online machine (optional; defaults to routing config)."},
				"repo_path": {Type: "string", Description: "Repository name or directory path on the target machine."},
				"name":      {Type: "string", Description: "Optional friendly session handle."},
				"prompt":    {Type: "string", Description: "Optional initial task prompt."},
				"policy":    {Type: "string", Enum: []string{"auto", "bypass", "safe"}, Description: "Execution permission policy (default: auto)."},
				"model":     {Type: "string", Description: "Optional model override."},
				"strategy":  {Type: "string", Description: "Optional device selection strategy when device is omitted."},
			},
			Required: []string{"harness"},
		},
	},
	{
		Name:        "fleet_kill_agent",
		Description: "Close a single Fleet session (by agent_id) or all matching sessions (`all: true`) via its `fleet node`.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"agent_id": {Type: "string", Description: "Target session name, device/name, short ID, or full session_id (required unless all=true)."},
				"all":      {Type: "boolean", Description: "Close all matching live sessions instead of a single session."},
				"harness":  {Type: "string", Description: "Optional harness filter when all=true (`claude`, `codex`, `antigravity`, `all`)."},
				"device":   {Type: "string", Description: "Optional device filter when all=true."},
			},
		},
	},
	{
		Name:        "fleet_set_name",
		Description: "Set a friendly handle for a Fleet agent session so peers can address it easily.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"name":       {Type: "string", Description: "Friendly handle for the session (e.g. auth-worker)."},
				"session_id": {Type: "string", Description: "Target session name, short ID, or session_id (optional if caller session can be inferred from cwd)."},
			},
			Required: []string{"name"},
		},
	},
	{
		Name:        "fleet_memory_search",
		Description: "Search shared fleet memories across devices and harnesses using FTS5, or list recent memories. Defaults to global + current repository scopes.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"query":      {Type: "string", Description: "Search keywords (empty lists recent active memories)."},
				"scope":      {Type: "string", Description: "Scope filter: 'current' (default: global + current repo), 'global', 'repo:<name>', 'device:<name>', or 'all'."},
				"kind":       {Type: "string", Enum: memory.ValidKinds, Description: "Optional memory kind filter."},
				"tier":       {Type: "string", Enum: memory.ValidTiers, Description: "Optional injection tier filter."},
				"limit":      {Type: "integer", Description: "Maximum results to return (default 20, max 100)."},
				"session_id": {Type: "string", Description: "Caller session_id if explicitly provided (used to resolve current repository scope when the MCP server cwd is not a git repo)."},
			},
		},
	},
	{
		Name:        "fleet_memory_get",
		Description: "Fetch the full body and optional revision history of a shared fleet memory entry.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"scope":           {Type: "string", Description: "Memory scope ('global', 'repo:<name>', or 'device:<name>'). Defaults to 'global' (or parse '<scope>/<key>')."},
				"key":             {Type: "string", Description: "Memory key slug (or '<scope>/<key>')."},
				"include_history": {Type: "boolean", Description: "Include recent revision history."},
			},
			Required: []string{"key"},
		},
	},
	{
		Name:        "fleet_memory_set",
		Description: "Create or update a durable shared fleet memory on the lighthouse. Save standing cross-fleet preferences in scope='global' (tier='always'), or repo conventions/facts in scope='repo:<name>' (default). Never save ephemeral task state.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"key":        {Type: "string", Description: "Short stable slug (e.g. 'prefer-few-prs')."},
				"body":       {Type: "string", Description: "Durable preference rule, convention, or reference text."},
				"scope":      {Type: "string", Description: "Target scope ('global', 'repo:<name>', or 'device:<name>'). Defaults to current repo (or 'global')."},
				"kind":       {Type: "string", Enum: memory.ValidKinds, Description: "Memory category: preference, feedback, project, or reference."},
				"tier":       {Type: "string", Enum: memory.ValidTiers, Description: "'always' (auto-injected at SessionStart) or 'searchable' (index + FTS5)."},
				"summary":    {Type: "string", Description: "Optional concise single-line summary (<=200 chars) for SessionStart injection."},
				"session_id": {Type: "string", Description: "Caller session_id if explicitly provided."},
			},
			Required: []string{"key", "body"},
		},
	},
	{
		Name:        "fleet_memory_delete",
		Description: "Archive (soft-delete) an obsolete or mistaken shared fleet memory entry.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"scope":      {Type: "string", Description: "Memory scope ('global', 'repo:<name>', or 'device:<name>'). Defaults to current repo (or 'global')."},
				"key":        {Type: "string", Description: "Memory key slug to archive."},
				"session_id": {Type: "string", Description: "Caller session_id if explicitly provided."},
			},
			Required: []string{"key"},
		},
	},
	{
		Name:        "fleet_slack_channels",
		Description: "List configured Slack accounts and mapped channels, or also query Slack conversations via users.conversations when include_all is true.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"account":     {Type: "string", Description: "Optional Slack account ID (defaults to configured account, e.g. 'default')."},
				"include_all": {Type: "boolean", Description: "If true, also query Slack users.conversations for the selected account."},
				"limit":       {Type: "integer", Description: "Maximum number of Slack channels to fetch when include_all is true (default 100, max 200)."},
			},
		},
	},
	{
		Name:        "fleet_slack_read",
		Description: "Read Slack messages during investigation: fetch channel history, a full thread via thread_ts, or search messages via query.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"account":   {Type: "string", Description: "Optional Slack account ID (inferred from mapped channel if omitted)."},
				"channel":   {Type: "string", Description: "Slack channel ID (e.g. C01234567) for history/thread reads."},
				"thread_ts": {Type: "string", Description: "Parent message timestamp (ts) to fetch a full thread."},
				"query":     {Type: "string", Description: "Slack search query (search.messages); can be used alone or alongside channel."},
				"oldest":    {Type: "string", Description: "Optional oldest Slack timestamp bound for history/thread reads."},
				"latest":    {Type: "string", Description: "Optional latest Slack timestamp bound for history/thread reads."},
				"limit":     {Type: "integer", Description: "Maximum number of messages to return (default 25, max 100)."},
			},
		},
	},
	{
		Name:        "fleet_slack_send",
		Description: "Send a message or thread reply to a Slack channel using the configured Slacker account.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"account":   {Type: "string", Description: "Optional Slack account ID (inferred from mapped channel if omitted)."},
				"channel":   {Type: "string", Description: "Target Slack channel ID (e.g. C01234567). Must be mapped unless allow_unmapped_send is enabled on the account."},
				"text":      {Type: "string", Description: "Message text to post."},
				"thread_ts": {Type: "string", Description: "Optional parent message timestamp (ts) to post a thread reply."},
			},
			Required: []string{"channel", "text"},
		},
	},
	{
		Name:        "fleet_watch_agent",
		Description: "Subscribe, list, delete, or synchronously wait on authoritative Fleet session lifecycle transitions.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"action":          {Type: "string", Enum: []string{"create", "list", "delete", "wait"}, Description: "Action to perform (default: create)."},
				"target":          {Type: "string", Description: "Target session name, device/name, or session_id."},
				"target_device":   {Type: "string", Description: "Optional target device name for pending watch."},
				"target_name":     {Type: "string", Description: "Optional target session name for pending watch."},
				"events":          {Type: "array", Items: map[string]string{"type": "string"}, Description: "States to watch (default: idle, waiting_permission, waiting_question, closed)."},
				"once":            {Type: "boolean", Description: "Remove watch automatically after first trigger."},
				"allow_pending":   {Type: "boolean", Description: "Allow watching a session name before it starts reporting."},
				"include_current": {Type: "boolean", Description: "For action='wait', match immediately if current state already qualifies."},
				"timeout_seconds": {Type: "number", Description: "For action='wait', maximum seconds to wait (default 30, max 120)."},
				"watch_id":        {Type: "string", Description: "Watch ID to delete (optional for delete; otherwise matches target)."},
				"session_id":      {Type: "string", Description: "Caller session_id if explicitly provided."},
			},
		},
	},
	{
		Name:        "fleet_events_emit",
		Description: "Publish an event (external.event or custom type) to the authoritative Fleet Event Bus.",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"type":         {Type: "string", Description: "Event type (default: external.event)."},
				"severity":     {Type: "string", Enum: []string{"info", "warn", "error", "critical"}, Description: "Event severity (default: info)."},
				"subject":      {Type: "string", Description: "Optional subject identifier."},
				"channel_hint": {Type: "string", Description: "Optional preferred assistant channel (e.g. fleet-ops, general)."},
				"dedupe_key":   {Type: "string", Description: "Optional deduplication key."},
				"title":        {Type: "string", Description: "Short event title."},
				"summary":      {Type: "string", Description: "Concise event details."},
			},
		},
	},
	{
		Name:        "fleet_events_list",
		Description: "Query the authoritative Fleet Event Bus log (agent transitions, watches, usage thresholds, infra/TLS alerts, Slacker jobs, memory, external events).",
		InputSchema: toolInputSchema{
			Type: "object",
			Properties: map[string]toolSchemaProp{
				"type":     {Type: "string", Description: "Optional event type prefix filter (e.g. 'agent.', 'infra.', 'slacker.')."},
				"severity": {Type: "string", Enum: []string{"info", "warn", "error", "critical"}, Description: "Optional severity filter."},
				"source":   {Type: "string", Description: "Optional source filter."},
				"subject":  {Type: "string", Description: "Optional subject filter."},
				"after_id": {Type: "integer", Description: "Return events with ID greater than after_id."},
				"limit":    {Type: "integer", Description: "Maximum events to return (default 50)."},
			},
		},
	},
}

// ServeOpts configures ServeStdio.
type ServeOpts struct {
	Harness string
	Profile string
	Stdin   io.Reader
	Stdout  io.Writer
	APIURL  string
	CWD     string
}

func fetchAgentSession(ctx context.Context, api, sid string) *agents.SessionDetail {
	if sid == "" {
		return nil
	}
	var resp struct {
		Session agents.SessionDetail `json:"session"`
	}
	if err := client.CallContext(ctx, api, "GET", "/v1/sessions/"+url.PathEscape(sid), nil, 30*time.Second, nil, &resp); err != nil {
		return nil
	}
	return &resp.Session
}

func resolveCallerSessionID(ctx context.Context, api, harness, cwd string, ppid int, explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	q := url.Values{}
	if harness != "" {
		q.Set("harness", harness)
	}
	var resp struct {
		Sessions []agents.Session `json:"sessions"`
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	if err := client.CallContext(ctx, api, "GET", "/v1/sessions"+qs, nil, 5*time.Second, nil, &resp); err != nil {
		return ""
	}
	for _, s := range resp.Sessions {
		if ppid > 0 && s.PID != nil && *s.PID == ppid {
			return s.SessionID
		}
	}
	var matchCWD string
	for _, s := range resp.Sessions {
		if cwd != "" && s.CWD == cwd {
			if matchCWD != "" {
				return ""
			}
			matchCWD = s.SessionID
		}
	}
	return matchCWD
}

func decodeArgs[T any](raw json.RawMessage) (T, error) {
	var args T
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return args, nil
	}
	err := json.Unmarshal(raw, &args)
	return args, err
}

func callJSON(ctx context.Context, api, method, path string, body any, timeout time.Duration) (any, error) {
	var out map[string]any
	if err := client.CallContext(ctx, api, method, path, body, timeout, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func callProviders(ctx context.Context, api string, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		Device string `json:"device"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	out, err := callJSON(ctx, api, "GET", "/v1/providers", nil, 15*time.Second)
	if err != nil || strings.TrimSpace(a.Device) == "" {
		return out, err
	}
	m, ok := out.(map[string]any)
	if !ok {
		return out, nil
	}
	if nodes, ok := m["nodes"].([]any); ok {
		filtered := make([]any, 0, 1)
		for _, n := range nodes {
			if nm, ok := n.(map[string]any); ok {
				if dev, _ := nm["device"].(string); strings.EqualFold(dev, strings.TrimSpace(a.Device)) {
					filtered = append(filtered, n)
				}
			}
		}
		m["nodes"] = filtered
	}
	return m, nil
}

func callListAgents(ctx context.Context, api string, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		Device        string `json:"device"`
		Repo          string `json:"repo"`
		Harness       string `json:"harness"`
		State         string `json:"state"`
		IncludeClosed bool   `json:"include_closed"`
		IncludeStale  bool   `json:"include_stale"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	for k, v := range map[string]string{"device": a.Device, "repo": a.Repo, "harness": a.Harness, "state": a.State} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if a.IncludeClosed || a.IncludeStale {
		q.Set("include_closed", "true")
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return callJSON(ctx, api, "GET", "/v1/sessions"+qs, nil, 30*time.Second)
}

func callInspectAgent(ctx context.Context, api string, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		AgentID    string `json:"agent_id"`
		EventLimit *int   `json:"event_limit"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	agentID := strings.TrimSpace(a.AgentID)
	if agentID == "" {
		return nil, errors.New("agent_id is required")
	}
	qs := ""
	if a.EventLimit != nil && *a.EventLimit > 0 {
		qs = "?event_limit=" + strconv.Itoa(*a.EventLimit)
	}
	return callJSON(ctx, api, "GET", "/v1/sessions/"+url.PathEscape(agentID)+qs, nil, 30*time.Second)
}

func callSessionEvents(ctx context.Context, api string, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		AgentID string   `json:"agent_id"`
		Kinds   []string `json:"kinds"`
		Limit   *int     `json:"limit"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	agentID := strings.TrimSpace(a.AgentID)
	if agentID == "" {
		return nil, errors.New("agent_id is required")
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
	return callJSON(ctx, api, "GET", "/v1/sessions/"+url.PathEscape(agentID)+"/events"+qs, nil, 30*time.Second)
}

func callSessionArtifacts(ctx context.Context, api string, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		AgentID   string `json:"agent_id"`
		Action    string `json:"action"`
		Kind      string `json:"kind"`
		Path      string `json:"path"`
		FinalOnly bool   `json:"final_only"`
		LastN     int    `json:"last_n"`
		MaxChars  int    `json:"max_chars"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	agentID := strings.TrimSpace(a.AgentID)
	if agentID == "" {
		return nil, errors.New("agent_id is required")
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if action == "" {
		if a.Kind != "" || a.Path != "" || a.FinalOnly || a.LastN > 0 {
			action = "read"
		} else {
			action = "list"
		}
	}
	base := "/v1/sessions/" + url.PathEscape(agentID)
	if action == "list" {
		return callJSON(ctx, api, "GET", base+"/artifacts", nil, 30*time.Second)
	}
	if action != "read" {
		return nil, fmt.Errorf("unknown fleet_session_artifacts action %q (expected list or read)", action)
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
	return callJSON(ctx, api, "GET", base+"/artifacts/read"+qs, nil, 30*time.Second)
}

func callSessionNote(ctx context.Context, api string, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		AgentID string `json:"agent_id"`
		Action  string `json:"action"`
		Body    string `json:"body"`
		Author  string `json:"author"`
		Limit   *int   `json:"limit"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	agentID := strings.TrimSpace(a.AgentID)
	if agentID == "" {
		return nil, errors.New("agent_id is required")
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if action == "" {
		if strings.TrimSpace(a.Body) != "" {
			action = "add"
		} else {
			action = "list"
		}
	}
	path := "/v1/sessions/" + url.PathEscape(agentID) + "/notes"
	if action == "list" {
		if a.Limit != nil && *a.Limit > 0 {
			path += "?limit=" + strconv.Itoa(*a.Limit)
		}
		return callJSON(ctx, api, "GET", path, nil, 30*time.Second)
	}
	if action == "add" {
		return callJSON(ctx, api, "POST", path, map[string]string{
			"body":   a.Body,
			"author": a.Author,
		}, 30*time.Second)
	}
	return nil, fmt.Errorf("unknown fleet_session_note action %q (expected list or add)", action)
}

func callFollowUp(ctx context.Context, api, harness, cwd string, ppid int, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		To      string `json:"to"`
		Message string `json:"message"`
		Mode    string `json:"mode"`
		From    string `json:"from"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	target := strings.TrimSpace(a.To)
	if target == "" {
		return nil, errors.New("to is required")
	}
	if strings.TrimSpace(a.Message) == "" {
		return nil, errors.New("message is required")
	}
	from := strings.TrimSpace(a.From)
	if from == "" {
		if _, ok := agents.ParseAssistantTarget(target); ok {
			from = resolveCallerSessionID(ctx, api, harness, cwd, ppid, "")
		}
	}
	return callJSON(ctx, api, "POST", "/v1/sessions/"+url.PathEscape(target)+"/follow-up", map[string]any{
		"message": a.Message,
		"mode":    a.Mode,
		"from":    from,
	}, 30*time.Second)
}

func callHandoff(ctx context.Context, api, harness, cwd string, ppid int, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		Message   string `json:"message"`
		NextStep  string `json:"next_step"`
		Status    string `json:"status"`
		SessionID string `json:"session_id"`
		Channel   string `json:"channel"`
		TopicID   string `json:"topic_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Message) == "" {
		return nil, errors.New("message is required")
	}
	sid := resolveCallerSessionID(ctx, api, harness, cwd, ppid, a.SessionID)
	body := map[string]any{
		"message":   a.Message,
		"next_step": a.NextStep,
		"status":    a.Status,
		"channel":   a.Channel,
		"topic_id":  a.TopicID,
	}
	if sid != "" {
		return callJSON(ctx, api, "POST", "/v1/sessions/"+url.PathEscape(sid)+"/handoff", body, 30*time.Second)
	}
	body["harness"] = harness
	body["cwd"] = cwd
	return callJSON(ctx, api, "POST", "/v1/sessions/handoff", body, 30*time.Second)
}

func callAskAgent(ctx context.Context, api string, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		To             string   `json:"to"`
		Question       string   `json:"question"`
		TimeoutSeconds *float64 `json:"timeout_seconds"`
		From           string   `json:"from"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	target := strings.TrimSpace(a.To)
	if target == "" {
		return nil, errors.New("to is required")
	}
	if strings.TrimSpace(a.Question) == "" {
		return nil, errors.New("question is required")
	}
	timeoutSec := 30.0
	if a.TimeoutSeconds != nil {
		timeoutSec = *a.TimeoutSeconds
	}
	httpTimeout := max(min(timeoutSec, 120.0)+10.0, 5.0)
	return callJSON(ctx, api, "POST", "/v1/sessions/"+url.PathEscape(target)+"/ask", map[string]any{
		"question": a.Question,
		"timeout":  timeoutSec,
		"from":     a.From,
	}, time.Duration(httpTimeout*float64(time.Second)))
}

func callSpawnAgent(ctx context.Context, api string, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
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
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	return callJSON(ctx, api, "POST", "/v1/sessions/spawn", map[string]any{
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
}

func callKillAgent(ctx context.Context, api string, rawArgs json.RawMessage) (any, error) {
	a, err := decodeArgs[struct {
		AgentID string `json:"agent_id"`
		All     bool   `json:"all"`
		Harness string `json:"harness"`
		Device  string `json:"device"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	if a.All {
		return callJSON(ctx, api, "POST", "/v1/sessions/close-all", map[string]string{
			"harness": a.Harness,
			"device":  a.Device,
		}, 30*time.Second)
	}
	target := strings.TrimSpace(a.AgentID)
	if target == "" {
		return nil, errors.New("agent_id is required unless all=true")
	}
	return callJSON(ctx, api, "POST", "/v1/sessions/"+url.PathEscape(target)+"/close", map[string]any{}, 30*time.Second)
}

func callTool(ctx context.Context, name string, rawArgs json.RawMessage, apiURL, harness string, ppid int, cwd string) (any, error) {
	api, err := client.ResolveAPI(apiURL)
	if err != nil {
		return nil, err
	}
	switch name {
	case "fleet_providers":
		return callProviders(ctx, api, rawArgs)
	case "fleet_list_agents":
		return callListAgents(ctx, api, rawArgs)
	case "fleet_inspect_agent":
		return callInspectAgent(ctx, api, rawArgs)
	case "fleet_session_events":
		return callSessionEvents(ctx, api, rawArgs)
	case "fleet_session_artifacts":
		return callSessionArtifacts(ctx, api, rawArgs)
	case "fleet_session_note":
		return callSessionNote(ctx, api, rawArgs)
	case "fleet_follow_up":
		return callFollowUp(ctx, api, harness, cwd, ppid, rawArgs)
	case "fleet_handoff":
		return callHandoff(ctx, api, harness, cwd, ppid, rawArgs)
	case "fleet_ask_agent":
		return callAskAgent(ctx, api, rawArgs)
	case "fleet_spawn_agent":
		return callSpawnAgent(ctx, api, rawArgs)
	case "fleet_kill_agent":
		return callKillAgent(ctx, api, rawArgs)
	case "fleet_set_name":
		a, err := decodeArgs[struct {
			Name      string `json:"name"`
			SessionID string `json:"session_id"`
			AgentID   string `json:"agent_id"`
		}](rawArgs)
		if err != nil {
			return nil, err
		}
		target := resolveCallerSessionID(ctx, api, harness, cwd, ppid, cmp.Or(a.SessionID, a.AgentID))
		if target == "" {
			return nil, errors.New("session_id could not be inferred; pass session_id explicitly")
		}
		return callJSON(ctx, api, "POST", "/v1/sessions/"+url.PathEscape(target)+"/rename", map[string]string{
			"name": a.Name,
		}, 30*time.Second)

	case "fleet_memory_search", "fleet_memory_get", "fleet_memory_set", "fleet_memory_delete":
		return callMemoryTool(ctx, name, rawArgs, api, harness, cwd)

	case "fleet_slack_channels", "fleet_slack_read", "fleet_slack_send":
		return callSlackTool(ctx, name, rawArgs, api)

	case "fleet_watch_agent":
		return callWatchTool(ctx, api, harness, cwd, ppid, rawArgs)

	case "fleet_events_emit", "fleet_events_list":
		return callEventsTool(ctx, name, rawArgs, api)

	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func formatToolError(err error) string {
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

type rpcRequest struct {
	ID     any             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError"`
}

func dispatchRPC(ctx context.Context, req rpcRequest, opts ServeOpts, ppid int, cwd string) rpcResponse {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if trimmed := bytes.TrimSpace(req.Params); len(trimmed) > 0 && string(trimmed) != "null" {
			if json.Unmarshal(trimmed, &p) != nil {
				return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}
			}
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": cmp.Or(p.ProtocolVersion, "2024-11-05"),
				"capabilities":    map[string]any{"tools": struct{}{}},
				"serverInfo":      map[string]string{"name": "fleet", "version": version.Version},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: struct{}{}}
	case "tools/list":
		if strings.EqualFold(strings.TrimSpace(opts.Profile), "personal") {
			tools, lErr := listPersonalProfileTools(ctx, opts.APIURL)
			if lErr != nil {
				return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32000, Message: lErr.Error()}}
			}
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": tools}}
		}
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": Tools}}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		trimmed := bytes.TrimSpace(req.Params)
		if len(trimmed) == 0 || string(trimmed) == "null" || json.Unmarshal(trimmed, &p) != nil || strings.TrimSpace(p.Name) == "" {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}
		}
		var data any
		var callErr error
		if strings.EqualFold(strings.TrimSpace(opts.Profile), "personal") {
			data, callErr = callPersonalProfileTool(ctx, p.Name, p.Arguments, opts.APIURL)
		} else {
			data, callErr = callTool(ctx, p.Name, p.Arguments, opts.APIURL, opts.Harness, ppid, cwd)
		}
		if callErr != nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: toolCallResult{
				Content: []textContent{{Type: "text", Text: formatToolError(callErr)}},
				IsError: true,
			}}
		}
		pretty, _ := json.MarshalIndent(data, "", "  ")
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: toolCallResult{
			Content: []textContent{{Type: "text", Text: string(pretty)}},
			IsError: false,
		}}
	default:
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}}
	}
}

func readLineBounded(br *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			return nil, true, err
		}
		buf = append(buf, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, false, err
		}
	}
}

func handleRPCLine(
	rpcCtx context.Context,
	trimmed []byte,
	opts ServeOpts,
	ppid int,
	cwd string,
	sem chan struct{},
	rpcWG *sync.WaitGroup,
	writeResp func(rpcResponse),
) {
	var req rpcRequest
	if json.Unmarshal(trimmed, &req) != nil {
		writeResp(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
		return
	}
	if req.ID == nil {
		return
	}
	if req.Method != "tools/call" {
		writeResp(dispatchRPC(rpcCtx, req, opts, ppid, cwd))
		return
	}
	select {
	case sem <- struct{}{}:
		rpcWG.Add(1)
		go func(r rpcRequest) {
			defer rpcWG.Done()
			defer func() { <-sem }()
			writeResp(dispatchRPC(rpcCtx, r, opts, ppid, cwd))
		}(req)
	case <-rpcCtx.Done():
	}
}

// ServeStdio runs the newline-delimited JSON-RPC 2.0 MCP server on stdin/stdout.
func ServeStdio(opts ServeOpts) (int, error) {
	prof := strings.ToLower(cmp.Or(strings.TrimSpace(opts.Profile), "core"))
	if prof != "core" && prof != "personal" {
		return 1, fmt.Errorf("unknown mcp profile %q (expected core or personal)", opts.Profile)
	}
	opts.Profile = prof
	if !paths.ValidHarness(opts.Harness) {
		return 1, fmt.Errorf("unknown harness %q", opts.Harness)
	}
	stdin := cmp.Or(opts.Stdin, io.Reader(os.Stdin))
	stdout := cmp.Or(opts.Stdout, io.Writer(os.Stdout))
	ppid := os.Getppid()
	if opts.Harness == "claude" {
		ppid = hooks.ClaudeProcessPID()
	}
	cwd := opts.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	var writeMu sync.Mutex
	writeResp := func(v rpcResponse) {
		if b, err := json.Marshal(v); err == nil {
			writeMu.Lock()
			_, _ = stdout.Write(append(b, '\n'))
			writeMu.Unlock()
		}
	}

	rpcCtx, cancelRPC := context.WithCancel(context.Background())
	defer cancelRPC()
	sem := make(chan struct{}, maxConcurrentToolCalls)
	var rpcWG sync.WaitGroup

	br := bufio.NewReader(stdin)
	for {
		line, tooLong, err := readLineBounded(br, maxMCPRequestBytes)
		if tooLong {
			writeResp(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "request exceeds maximum line size"}})
		} else if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			handleRPCLine(rpcCtx, trimmed, opts, ppid, cwd, sem, &rpcWG, writeResp)
		}
		if err != nil {
			break
		}
	}
	cancelRPC()
	rpcWG.Wait()
	return 0, nil
}
