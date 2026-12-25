package node

import (
	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
)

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
				"detail":          {Type: "string", Enum: []string{"concise", "full"}, Description: "Response detail for action='list' (default: concise)."},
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
				"idempotency_key": {Type: "string", Description: "Optional idempotency key for safe retries (follow_up, handoff)."},
				"decisions":       {Type: "array", Items: map[string]string{"type": "string"}, Description: "Key decisions made (for action='handoff')."},
				"constraints":     {Type: "array", Items: map[string]string{"type": "string"}, Description: "Active constraints or invariants (for action='handoff')."},
				"open_questions":  {Type: "array", Items: map[string]string{"type": "string"}, Description: "Open questions requiring follow-up (for action='handoff')."},
				"artifact_refs":   {Type: "array", Items: map[string]string{"type": "string"}, Description: "Relevant file paths, PRs, or artifact refs (for action='handoff')."},
				"outcome":         {Type: "string", Description: "Compact outcome summary (for action='handoff')."},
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
				"backend":    {Type: "string", Enum: []string{"auto", "app", "rex"}, Description: "Execution backend."},
				"device":     {Type: "string", Description: "Target online machine."},
				"repo_path":  {Type: "string", Description: "Repository name or directory path on the target machine."},
				"name":       {Type: "string", Description: "Optional friendly session handle."},
				"prompt":     {Type: "string", Description: "Optional initial task prompt."},
				"policy":     {Type: "string", Enum: []string{"auto", "bypass", "safe"}, Description: "Execution permission policy (default: auto)."},
				"model":      {Type: "string", Description: "Optional model override."},
				"strategy":   {Type: "string", Description: "Optional device selection strategy."},
				"dedupe_key": {Type: "string", Description: "Optional idempotency key."},
				"grant":      {Type: "string", Description: "Optional named Session Grant narrowing tool access for the spawned session."},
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
		Description: "Search Tool Plane Skill Pack tools exposed to this node (memory, Slack, Event Bus, plugins, bundles, connectors, external MCPs).",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"query":      {Type: "string", Description: "Search keywords (empty lists available extended tools)."},
				"category":   {Type: "string", Enum: []string{"all", "fleet", "mcp", "personal"}, Description: "Optional category filter."},
				"limit":      {Type: "integer", Description: "Maximum matches to return (default 20)."},
				"session_id": {Type: "string", Description: "Optional caller session_id for repo-relevance scoring."},
				"grant":      {Type: "string", Description: "Optional named Session Grant narrowing visibility."},
			},
		},
	},
	{
		Name:        "fleet_tools_describe",
		Description: "Fetch full JSON input/output schemas for 1–20 Tool Plane tool IDs.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"ids":        {Type: "array", Items: map[string]string{"type": "string"}, Description: "Tool IDs (e.g. [\"fleet-slack.read_messages\", \"bigboi-vault.search\"])."},
				"session_id": {Type: "string", Description: "Optional caller session_id."},
				"grant":      {Type: "string", Description: "Optional named Session Grant."},
			},
			Required: []string{"ids"},
		},
	},
	{
		Name:        "fleet_tool_call",
		Description: "Invoke any Tool Plane tool discovered via `fleet_tools_search` or `fleet_skill`.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"tool":       {Type: "string", Description: "Full tool ID (e.g. fleet_memory_search, fleet-slack.read_messages, bigboi-vault.search, mcp__slacker__read_messages)."},
				"arguments":  {Type: "object", Description: "JSON arguments matching the tool's input_schema."},
				"session_id": {Type: "string", Description: "Optional caller session_id for repo-scoped calls."},
				"grant":      {Type: "string", Description: "Optional named Session Grant."},
				"wait_sec":   {Type: "integer", Description: "Optional seconds to wait for live browser approval (0–60)."},
			},
			Required: []string{"tool"},
		},
	},
	{
		Name:        "fleet_code_exec",
		Description: "Execute Python 3 or Bun TypeScript in the lighthouse Seatbelt sandbox with direct access to authorized Tool Plane packs (zero credentials on client Mac).",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"lang":        {Type: "string", Enum: []string{"python", "ts"}, Description: "Execution language (default: python)."},
				"code":        {Type: "string", Description: "Python or TypeScript source code."},
				"timeout_sec": {Type: "integer", Description: "Active execution timeout in seconds (default 60, max 300)."},
				"session_id":  {Type: "string", Description: "Optional caller session_id."},
				"grant":       {Type: "string", Description: "Optional named Session Grant."},
			},
			Required: []string{"code"},
		},
	},
	{
		Name:        "fleet_tool_resume",
		Description: "Resume a paused Tool Plane approval request after the user approves it in the Fleet PWA/mobile app.",
		InputSchema: mcpToolInputSchema{
			Type: "object",
			Properties: map[string]mcpToolSchemaProp{
				"request_id": {Type: "string", Description: "Pending request_id returned by approval_required."},
				"session_id": {Type: "string", Description: "Optional caller session_id."},
				"grant":      {Type: "string", Description: "Optional named Session Grant."},
			},
			Required: []string{"request_id"},
		},
	},
}

var builtInExtendedCatalog = []agents.ToolCatalogEntry{
	{
		FullName:    "fleet_memory_search",
		Category:    "fleet",
		Description: "Search shared Fleet graph memories across devices and harnesses (hybrid BM25 + vector + 1-hop graph expansion).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":      map[string]any{"type": "string", "description": "Search keywords (empty lists recent active memories)."},
				"scope":      map[string]any{"type": "string", "description": "Scope filter: 'current', 'global', 'repo:<name>', 'device:<name>', 'wiki:agent', or 'all'."},
				"kind":       map[string]any{"type": "string", "enum": memory.ValidKinds},
				"pinned":     map[string]any{"type": "boolean"},
				"limit":      map[string]any{"type": "integer"},
				"session_id": map[string]any{"type": "string"},
			},
		},
	},
	{
		FullName:    "fleet_memory_get",
		Category:    "fleet",
		Description: "Fetch the full body, graph links, evidence, usage receipts, and optional revision history of a Fleet memory node.",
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
		Description: "Create or update a durable shared Fleet memory node directly (zero approval, all scopes).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"key":         map[string]any{"type": "string"},
				"body":        map[string]any{"type": "string"},
				"scope":       map[string]any{"type": "string"},
				"kind":        map[string]any{"type": "string", "enum": memory.ValidKinds},
				"pinned":      map[string]any{"type": "boolean"},
				"valid_until": map[string]any{"type": "string"},
				"summary":     map[string]any{"type": "string"},
				"links":       map[string]any{"type": "array", "description": "Optional typed edges [{rel, target_scope, target_key, reason}]."},
				"session_id":  map[string]any{"type": "string"},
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
		FullName:    "fleet_memory_link",
		Category:    "fleet",
		Description: "Create a typed directed edge between two Fleet memory nodes.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"src_scope":  map[string]any{"type": "string"},
				"src_key":    map[string]any{"type": "string"},
				"rel":        map[string]any{"type": "string", "enum": memory.ValidEdgeRels},
				"dst_scope":  map[string]any{"type": "string"},
				"dst_key":    map[string]any{"type": "string"},
				"reason":     map[string]any{"type": "string"},
				"session_id": map[string]any{"type": "string"},
			},
			"required": []string{"src_key", "rel", "dst_key"},
		},
	},
	{
		FullName:    "fleet_memory_feedback",
		Category:    "fleet",
		Description: "Record helpful or corrected (MeaCulpa) feedback on a Fleet memory node to reinforce or decay it.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"scope":      map[string]any{"type": "string"},
				"key":        map[string]any{"type": "string"},
				"outcome":    map[string]any{"type": "string", "enum": []string{"helpful", "corrected"}},
				"note":       map[string]any{"type": "string"},
				"session_id": map[string]any{"type": "string"},
			},
			"required": []string{"key", "outcome"},
		},
	},
	{
		FullName:    "fleet_memory_graph",
		Category:    "fleet",
		Description: "Inspect a memory subgraph neighborhood and pinned contradictions.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"scope":        map[string]any{"type": "string"},
				"kind":         map[string]any{"type": "string", "enum": memory.ValidKinds},
				"rel":          map[string]any{"type": "string", "enum": memory.ValidEdgeRels},
				"center_scope": map[string]any{"type": "string"},
				"center_key":   map[string]any{"type": "string"},
				"max_hops":     map[string]any{"type": "integer"},
				"limit":        map[string]any{"type": "integer"},
			},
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
				"limit":    map[string]any{"type": "integer", "description": "Max events to return (default 20)."},
				"detail":   map[string]any{"type": "string", "enum": []string{"concise", "full"}},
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
