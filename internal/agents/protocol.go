package agents

import "encoding/json"

// ACP v2-shaped normalized session event kinds projected from node collectors.
const (
	EventStateUpdate    = "state_update"
	EventTurnDigest     = "turn_digest"
	EventProgressUpdate = "progress_update"
	EventPlanUpdate     = "plan_update"
	EventArtifactUpdate = "artifact_update"
	EventDiffSummary    = "diff_summary"
	EventToolError      = "tool_error"
	EventNoteUpdate     = "note_update"
	EventHandoff        = "handoff"
	EventFollowUp       = "follow_up"
)

// Node WS RPC method names.
const (
	RPCNodeSpawn          = "node.spawn"
	RPCNodeFollowUp       = "node.follow_up"
	RPCNodeRespondPending = "node.respond_pending"
	RPCNodeClose          = "node.close"
	RPCNodeCloseAll       = "node.close_all"
	RPCNodeReadArtifact   = "node.read_artifact"
	RPCNodePing           = "node.ping"
)

// ProgressStep represents one checklist/plan step inside a live mid-turn summary.
type ProgressStep struct {
	Title  string `json:"title"`
	Status string `json:"status"` // pending | in_progress | done | skipped | failed
}

// LiveProgress holds the bounded, edge-filtered rolling JIT summary for an active session turn.
type LiveProgress struct {
	Phase        string         `json:"phase,omitempty"`
	Steps        []ProgressStep `json:"steps,omitempty"`
	RecentText   string         `json:"recent_text,omitempty"`
	FilesTouched []string       `json:"files_touched,omitempty"`
	CommandsRun  []string       `json:"commands_run,omitempty"`
	Links        []string       `json:"links,omitempty"`
	LastError    string         `json:"last_error,omitempty"`
	UpdatedAt    string         `json:"updated_at,omitempty"`
}

// TurnDigest summarizes one completed agent turn (projected on idle transition).
type TurnDigest struct {
	TurnNumber     int      `json:"turn_number"`
	StopReason     string   `json:"stop_reason,omitempty"`
	UserPrompt     string   `json:"user_prompt,omitempty"`
	FinalAssistant string   `json:"final_assistant,omitempty"`
	FilesModified  []string `json:"files_modified,omitempty"`
	CommandsRun    []string `json:"commands_run,omitempty"`
	ToolErrors     []string `json:"tool_errors,omitempty"`
	GitBranch      string   `json:"git_branch,omitempty"`
	GitDiffStat    string   `json:"git_diff_stat,omitempty"`
	CompletedAt    string   `json:"completed_at,omitempty"`
}

// ArtifactInfo is one indexed artifact entry (plan, walkthrough, brain doc, etc.).
type ArtifactInfo struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"` // plan | artifact | diff | transcript
	Title     string `json:"title,omitempty"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// SessionEvent is one ACP v2-shaped filtered telemetry event stored for a session.
type SessionEvent struct {
	ID        int64          `json:"id"`
	SessionID string         `json:"session_id"`
	Kind      string         `json:"kind"`
	Summary   string         `json:"summary"`
	Payload   map[string]any `json:"payload,omitempty"`
	CreatedAt string         `json:"created_at"`
}

// SessionNote is a shared lightweight note attached to a session (readable/writable without waking it).
type SessionNote struct {
	ID        int64  `json:"id"`
	SessionID string `json:"session_id"`
	Author    string `json:"author"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

// HealthIssue describes one degraded or auto-repaired capability detected on a node.
type HealthIssue struct {
	Code         string `json:"code"`
	Severity     string `json:"severity"` // warn | error
	Feature      string `json:"feature"`
	Summary      string `json:"summary"`
	AutoRepaired bool   `json:"auto_repaired,omitempty"`
}

// DeviceHealthReport summarizes the latest local health check from a device's `fleet sync-owner`.
type DeviceHealthReport struct {
	Device    string        `json:"device"`
	Status    string        `json:"status"` // ok | degraded
	Issues    []HealthIssue `json:"issues"`
	CheckedAt string        `json:"checked_at"`
}

// NodeInfo describes a connected or known `fleet node` daemon.
type NodeInfo struct {
	Device          string            `json:"device"`
	Version         string            `json:"version"`
	Commit          string            `json:"commit,omitempty"`
	Online          bool              `json:"online"`
	WorkspaceDir    string            `json:"workspace_dir,omitempty"`
	DefaultBack     string            `json:"default_backend,omitempty"`
	Providers       []ProviderProfile `json:"providers"`
	ConnectedAt     string            `json:"connected_at,omitempty"`
	LastSeenAt      string            `json:"last_seen_at,omitempty"`
	LiveSessions    int               `json:"live_sessions"`
	HealthStatus    string            `json:"health_status,omitempty"`
	HealthIssues    []HealthIssue     `json:"health_issues,omitempty"`
	HealthCheckedAt string            `json:"health_checked_at,omitempty"`
}

// NodeHeartbeat refreshes liveness timestamps on the lighthouse for active sessions on a connected node.
type NodeHeartbeat struct {
	RawIDs []string `json:"raw_ids"`
}

// NodeFrame is the multiplexed JSON envelope exchanged over `/v1/node/ws`.
type NodeFrame struct {
	Type      string          `json:"type"` // hello | snapshot | heartbeat | event | rpc_req | rpc_resp | ping | pong
	Hello     *NodeHello      `json:"hello,omitempty"`
	Snapshot  *NodeSnapshot   `json:"snapshot,omitempty"`
	Heartbeat *NodeHeartbeat  `json:"heartbeat,omitempty"`
	Event     *NodeEventPush  `json:"event,omitempty"`
	RPCReq    *RPCRequest     `json:"rpc_req,omitempty"`
	RPCResp   *RPCResponse    `json:"rpc_resp,omitempty"`
	Raw       json.RawMessage `json:"raw,omitempty"`
}

// NodeHello is sent immediately by `fleet node` when `/v1/node/ws` connects.
type NodeHello struct {
	Device         string            `json:"device"`
	Version        string            `json:"version"`
	Commit         string            `json:"commit,omitempty"`
	WorkspaceDir   string            `json:"workspace_dir,omitempty"`
	DefaultBackend string            `json:"default_backend,omitempty"`
	Providers      []ProviderProfile `json:"providers"`
}

// SessionSnapshot is a full reconciled session state sent by `fleet node`.
type SessionSnapshot struct {
	Harness        string                `json:"harness"`
	Backend        string                `json:"backend"`
	RawID          string                `json:"raw_id"`
	PID            *int                  `json:"pid,omitempty"`
	CWD            string                `json:"cwd,omitempty"`
	Repo           string                `json:"repo,omitempty"`
	Branch         string                `json:"branch,omitempty"`
	Name           string                `json:"name,omitempty"`
	ExplicitName   bool                  `json:"explicit_name,omitempty"`
	Title          string                `json:"title,omitempty"`
	State          string                `json:"state"`
	StopReason     string                `json:"stop_reason,omitempty"`
	CloseReason    string                `json:"close_reason,omitempty"`
	PendingAction  map[string]string     `json:"pending_action,omitempty"`
	Capabilities   EffectiveCapabilities `json:"capabilities"`
	GitStatus      string                `json:"git_status,omitempty"`
	GitDiffStat    string                `json:"git_diff_stat,omitempty"`
	TranscriptPath string                `json:"transcript_path,omitempty"`
	LiveProgress   *LiveProgress         `json:"live_progress,omitempty"`
	LastDigest     *TurnDigest           `json:"last_digest,omitempty"`
	Artifacts      []ArtifactInfo        `json:"artifacts,omitempty"`
	RemoteURL      string                `json:"remote_url,omitempty"`
	RexSession     string                `json:"rex_session,omitempty"`
	RexBlock       string                `json:"rex_block,omitempty"`
	TmuxPane       string                `json:"tmux_pane,omitempty"`
}

// NodeSnapshot carries a full reconciled snapshot of all live sessions on a node.
type NodeSnapshot struct {
	Sessions []SessionSnapshot `json:"sessions"`
	FullSync bool              `json:"full_sync,omitempty"`
}

// NodeEventPush carries one session update + optional filtered ACP v2-shaped event.
type NodeEventPush struct {
	Session   SessionSnapshot `json:"session"`
	EventKind string          `json:"event_kind,omitempty"`
	Summary   string          `json:"summary,omitempty"`
	Payload   map[string]any  `json:"payload,omitempty"`
}

// RPCRequest is a lighthouse -> node RPC invocation over `/v1/node/ws`.
type RPCRequest struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// RPCResponse is a node -> lighthouse RPC reply over `/v1/node/ws`.
type RPCResponse struct {
	ID          string           `json:"id"`
	Result      json.RawMessage  `json:"result,omitempty"`
	Error       string           `json:"error,omitempty"`
	ErrorStatus int              `json:"error_status,omitempty"`
	CapError    *CapabilityError `json:"cap_error,omitempty"`
}

// NodeSpawnParams is the RPC payload for `node.spawn`.
type NodeSpawnParams struct {
	Harness       string `json:"harness"`
	Backend       string `json:"backend"`
	Name          string `json:"name"`
	RepoPath      string `json:"repo_path"`
	CreateRepoDir bool   `json:"create_repo_dir,omitempty"`
	Prompt        string `json:"prompt,omitempty"`
	Model         string `json:"model,omitempty"`
	Policy        string `json:"policy,omitempty"`
}

// NodeSpawnResult is returned by `node.spawn`.
type NodeSpawnResult struct {
	Backend string           `json:"backend"`
	RawID   string           `json:"raw_id,omitempty"`
	Name    string           `json:"name"`
	Session *SessionSnapshot `json:"session,omitempty"`
}

// NodeFollowUpParams is the RPC payload for `node.follow_up`.
type NodeFollowUpParams struct {
	SessionID string `json:"session_id"`
	Harness   string `json:"harness"`
	Backend   string `json:"backend"`
	FullRawID string `json:"full_raw_id"`
	PID       *int   `json:"pid,omitempty"`
	Message   string `json:"message"`
	Mode      string `json:"mode"`
	From      string `json:"from,omitempty"`
}

// NodeFollowUpResult is returned by `node.follow_up`.
type NodeFollowUpResult struct {
	Accepted bool   `json:"accepted"`
	Via      string `json:"via"`
	Mode     string `json:"mode"`
}

// NodeRespondPendingParams is the RPC payload for `node.respond_pending`.
type NodeRespondPendingParams struct {
	SessionID   string `json:"session_id"`
	Harness     string `json:"harness"`
	Backend     string `json:"backend"`
	FullRawID   string `json:"full_raw_id"`
	PID         *int   `json:"pid,omitempty"`
	ActionID    string `json:"action_id,omitempty"`
	Decision    string `json:"decision"` // approve | approve_session | deny | cancel | answer
	Answer      string `json:"answer,omitempty"`
	OptionIndex int    `json:"option_index,omitempty"`
	From        string `json:"from,omitempty"`
}

// NodeRespondPendingResult is returned by `node.respond_pending`.
type NodeRespondPendingResult struct {
	Accepted bool   `json:"accepted"`
	Via      string `json:"via"`
	ActionID string `json:"action_id,omitempty"`
	Decision string `json:"decision"`
}

// NodeCloseParams is the RPC payload for `node.close`.
type NodeCloseParams struct {
	SessionID string `json:"session_id"`
	Harness   string `json:"harness"`
	Name      string `json:"name,omitempty"`
	FullRawID string `json:"full_raw_id,omitempty"`
	PID       *int   `json:"pid,omitempty"`
}

// NodeCloseAllParams is the RPC payload for `node.close_all`.
type NodeCloseAllParams struct {
	Harness string            `json:"harness"`
	Targets []NodeCloseParams `json:"targets,omitempty"`
}

// NodeReadArtifactParams is the RPC payload for `node.read_artifact`.
type NodeReadArtifactParams struct {
	SessionID      string `json:"session_id"`
	Harness        string `json:"harness"`
	FullRawID      string `json:"full_raw_id"`
	CWD            string `json:"cwd,omitempty"`
	TranscriptPath string `json:"transcript_path,omitempty"`
	Kind           string `json:"kind"` // artifact | git_diff | transcript
	Path           string `json:"path,omitempty"`
	FinalOnly      bool   `json:"final_only,omitempty"`
	LastN          int    `json:"last_n,omitempty"`
	MaxChars       int    `json:"max_chars,omitempty"`
}

// NodeReadArtifactResult is returned by `node.read_artifact`.
type NodeReadArtifactResult struct {
	Kind      string `json:"kind"`
	Path      string `json:"path,omitempty"`
	Title     string `json:"title,omitempty"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}
