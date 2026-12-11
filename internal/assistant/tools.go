package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/events"
)

// SpawnAgentRequest describes an assistant-initiated remote coding session launch.
type SpawnAgentRequest struct {
	Harness  string `json:"harness"`
	Backend  string `json:"backend,omitempty"`
	Name     string `json:"name,omitempty"`
	Device   string `json:"device,omitempty"`
	RepoPath string `json:"repo_path,omitempty"`
	Prompt   string `json:"prompt,omitempty"`
	Model    string `json:"model,omitempty"`
	Policy   string `json:"policy,omitempty"`
	UseTmux  bool   `json:"use_tmux,omitempty"`
}

// SpawnAgentResult reports the launched session on the target Mac node.
type SpawnAgentResult struct {
	JobID        string `json:"job_id,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	TargetDevice string `json:"target_device"`
	Harness      string `json:"harness"`
	Backend      string `json:"backend,omitempty"`
	SessionName  string `json:"session_name"`
	RepoPath     string `json:"repo_path"`
	Status       string `json:"status"`
	WorkerOnline bool   `json:"worker_online"`
}

// LighthouseWorkerStatus reports whether the lighthouse's own local Fleet worker is online.
type LighthouseWorkerStatus struct {
	Device           string `json:"device"`
	WorkerOnline     bool   `json:"worker_online"`
	LastPollAt       string `json:"last_poll_at,omitempty"`
	InDefaultDevices bool   `json:"in_default_devices,omitempty"`
}

// AgentWatchRequest describes a watch subscription created by the assistant.
type AgentWatchRequest struct {
	ChannelID      string   `json:"channel_id"`
	TopicID        string   `json:"topic_id,omitempty"`
	Target         string   `json:"target"`
	Events         []string `json:"events,omitempty"`
	ExplicitEvents *bool    `json:"explicit_events,omitempty"`
	Once           bool     `json:"once,omitempty"`
	PendingOnly    bool     `json:"pending_only,omitempty"`
}

// AgentWatchInfo summarizes an active watch owned by an assistant channel.
type AgentWatchInfo struct {
	ID             string   `json:"id"`
	ChannelID      string   `json:"channel_id"`
	TopicID        string   `json:"topic_id,omitempty"`
	TargetSession  string   `json:"target_session,omitempty"`
	TargetDevice   string   `json:"target_device,omitempty"`
	TargetName     string   `json:"target_name,omitempty"`
	Events         []string `json:"events"`
	ExplicitEvents bool     `json:"explicit_events,omitempty"`
	Once           bool     `json:"once"`
	CreatedAt      string   `json:"created_at"`
	UpdatedAt      string   `json:"updated_at"`
}

// AgentTranscriptRequest describes a full agent transcript fetch request from the assistant.
type AgentTranscriptRequest struct {
	Target    string   `json:"target"`
	LastN     int      `json:"last_n,omitempty"`
	Offset    int      `json:"offset,omitempty"`
	Limit     int      `json:"limit,omitempty"`
	Roles     []string `json:"roles,omitempty"`
	MaxChars  int      `json:"max_chars,omitempty"`
	FinalOnly bool     `json:"final_only,omitempty"`
}

// AgentRespondRequest configures FleetDeps.RespondPendingAgent.
type AgentRespondRequest struct {
	ActionID    string `json:"action_id,omitempty"`
	Decision    string `json:"decision"`
	Answer      string `json:"answer,omitempty"`
	OptionIndex int    `json:"option_index,omitempty"`
}

// FleetDeps abstracts Fleet subsystem access so assistant does not import core/slacker/agents directly.
type FleetDeps interface {
	ListProviders() (any, error)
	ListAgents(device, repo, harness, state string, includeStale bool) (any, error)
	InspectAgent(target string) (any, error)
	ListSessionEvents(target string, kinds []string, limit int) (any, error)
	ListSessionArtifacts(target string) (any, error)
	ReadSessionArtifact(ctx context.Context, target, kind, path string, finalOnly bool, lastN, maxChars int) (any, error)
	ListSessionNotes(target string, limit int) (any, error)
	AddSessionNote(target, author, body string) (any, error)
	FetchAgentTranscript(ctx context.Context, req AgentTranscriptRequest) (any, error)
	FollowUpAgent(ctx context.Context, fromChannel, to, message, mode string) (any, error)
	RespondPendingAgent(ctx context.Context, fromChannel, target string, req AgentRespondRequest) (any, error)
	AskAgent(ctx context.Context, fromChannel, to, question string, timeoutSec float64) (any, error)
	ListPaths(device, query string, limit int) (any, error)
	SpawnAgent(ctx context.Context, req SpawnAgentRequest) (SpawnAgentResult, error)
	KillAgent(ctx context.Context, sessionID string) (any, error)
	WatchAgent(req AgentWatchRequest) (AgentWatchInfo, error)
	ListWatches(channelID string) ([]AgentWatchInfo, error)
	DeleteWatch(channelID, idOrTarget string) (int, error)
	SweepStaleAgents(now time.Time)
	SystemHealth() (map[string]any, error)
	LighthouseWorkerStatus() LighthouseWorkerStatus
	MemorySearch(query, scope, kind, tier string, limit int) (any, error)
	MemoryGet(scope, key string) (any, error)
	MemorySet(scope, key, kind, tier, summary, body string) (any, error)
	MemoryContext(repo, device string) (string, error)
	ListMemoryProposals(status string, limit int) (any, error)
	DecideMemoryProposal(id int64, approve bool) (any, error)
	SlackChannels(ctx context.Context, account string, includeAll bool, limit int) (any, error)
	SlackRead(ctx context.Context, account, channel, threadTS, query, oldest string, limit int) (any, error)
	SlackSend(ctx context.Context, account, channel, text, threadTS string) (any, error)
	ListEvents(f events.Filter) ([]events.Event, error)
	ObservedEventCategories(limit int) ([]events.ObservedEventCategory, error)
	OwnerPolicy() (OwnerPolicy, error)
	GrantHostPathACL(ctx context.Context, path, mode, reason, approvalID, ticket, argsJSON string) (POSIXPathGrant, error)
	PublishEvent(ev events.Event) (events.Event, bool, error)
	SubscribeEvents() chan events.Event
	UnsubscribeEvents(ch chan events.Event)
}

// CatalogChangeNotifier is an optional FleetDeps extension for pushing live skill/MCP catalog updates.
type CatalogChangeNotifier interface {
	NotifyCatalogChanged(ctx context.Context) error
}

type publishedPathTracker struct {
	mu    sync.Mutex
	paths map[string]bool
}

func (p *publishedPathTracker) markPublished(rel string) bool {
	if p == nil {
		return true
	}
	clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/work/")
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paths == nil {
		p.paths = make(map[string]bool)
	}
	if p.paths[clean] {
		return false
	}
	p.paths[clean] = true
	return true
}

type toolExecContext struct {
	ChannelID         string
	TopicID           string
	Source            string
	TriggerSource     string
	Model             string
	Round             int
	RunID             string
	RunRound          int
	ParentCallID      string
	Config            Config
	BypassHITL        bool
	DisableHostTools  bool
	UntrustedEvent    bool
	UntrustedEventSet bool
	ApprovalID        string
	ApprovalTicket    string
	ApprovalArgsJSON  string
	SandboxMode       string
	CustomToolDepth   int
	CodeTimers        []*pausableTimer
	Widgets           *[]WidgetPayload
	PendingMedia      *[]ContentPart
	Steps             *[]ToolStep
	StepsMu           *sync.Mutex
	Published         *publishedPathTracker
	ToolsDirty        *atomic.Bool
	HasSideEffects    *atomic.Bool
	TopicResolved     *bool
	TurnAlert         **TurnAlertOverride
	ReboundTopic      **Topic
	UserMessageID     int64
	ReassignCount     int
	InboxPayload      map[string]any
}

func (t *toolExecContext) appendStep(step ToolStep) {
	if t == nil || t.Steps == nil {
		return
	}
	if t.StepsMu != nil {
		t.StepsMu.Lock()
		defer t.StepsMu.Unlock()
	}
	*t.Steps = append(*t.Steps, step)
}

type approvalRequiredError struct {
	ToolName   string
	ServerName string
	Summary    string
	RiskLevel  string
	ArgsJSON   string
	CallID     string
}

func (e *approvalRequiredError) Error() string { return "approval required: " + e.Summary }

func schemaObj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func makeToolSpec(name, desc string, params map[string]any) ToolSpec {
	return ToolSpec{
		Type:     "function",
		Function: ToolFunctionSpec{Name: name, Description: desc, Parameters: params},
	}
}

func isDirectChatSource(source string) bool {
	return source == "chat" || source == "approval"
}

func isBackgroundTurnSource(source string) bool {
	clean := strings.TrimSpace(source)
	return clean != "" && !isDirectChatSource(clean)
}

func toolCtxDisablesHostTools(tctx *toolExecContext) bool {
	return tctx != nil && (tctx.DisableHostTools || isBackgroundTurnSource(tctx.Source))
}

func (e *Engine) buildToolSpecsForTurn(ctx context.Context, channelID, topicID, sandboxMode string, disableHostTools bool) []ToolSpec {
	cfg := e.Config()
	mode := effectiveCodeMode(cfg, sandboxMode)
	switch mode {
	case CodeModeOnly:
		specs := codeModeToolSpecs()
		return append(specs, sandboxLifecycleToolSpecs()...)
	case CodeModeHybrid:
		specs := e.buildDirectToolSpecsForTurn(ctx, channelID, topicID, sandboxMode, disableHostTools)
		return append(specs, codeModeToolSpecs()...)
	default:
		return e.buildDirectToolSpecsForTurn(ctx, channelID, topicID, sandboxMode, disableHostTools)
	}
}

func (e *Engine) buildDirectToolSpecsForTurn(ctx context.Context, channelID, topicID, sandboxMode string, disableHostTools bool) []ToolSpec {
	cfg := e.Config()
	specs := fleetToolSpecs()
	specs = append(specs, configToolSpecs()...)
	specs = append(specs, skillToolSpecs()...)
	specs = append(specs, customAdminToolSpecs()...)
	specs = append(specs, credentialAndMCPToolSpecs()...)
	if cfg.Sandbox.Enabled && !strings.EqualFold(strings.TrimSpace(sandboxMode), "off") {
		specs = append(specs, sandboxToolSpecs()...)
		specs = append(specs, e.approvedCustomToolSpecs()...)
	}
	if !disableHostTools {
		specs = append(specs, hostRequestPathAccessToolSpec())
	}
	if cfg.HostAccess.Enabled && !disableHostTools {
		if len(cfg.HostAccess.Paths) > 0 {
			specs = append(specs, hostFileToolSpecs()...)
		}
		if cfg.HostAccess.AllowExec {
			specs = append(specs, hostExecToolSpec())
		}
	}
	if cfg.Transcribe.Enabled {
		specs = append(specs, transcribeToolSpec())
	}
	if e.mcp != nil {
		for _, ext := range e.mcp.ListDefaultAndActiveTools(ctx, e.activeMCPServerSet(channelID, topicID)) {
			specs = append(specs, makeToolSpec(ext.FullName, ext.Description, ext.InputSchema))
		}
	}
	return specs
}

func fleetToolSpecs() []ToolSpec {
	return slices.Concat(fleetAgentToolSpecs(), fleetOpsToolSpecs(), fleetKnowledgeAndUIToolSpecs())
}

func fleetAgentToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("fleet_providers", "List connected Fleet node daemons (`fleet node`), their online status, and static/runtime provider capability profiles (`agy:app`, `codex:rex`, `claude:rex`, `tmux`). Use this before spawning or following up to choose the best provider/backend.", schemaObj(map[string]any{})),
		makeToolSpec("fleet_list_agents", "List active Fleet AI agent sessions across Macs with their state (working, waiting_permission, waiting_question, waiting_process, idle, closed), effective_capabilities (including remote_approve and live_stream), live_progress (rolling JIT mid-turn summary), git_diff_stat, and last_digest.", schemaObj(map[string]any{
			"device": strProp("Optional device filter"), "repo": strProp("Optional repo filter"),
			"harness": strProp("Optional provider filter (agy, claude, codex)"), "state": strProp("Optional state filter (working, waiting, waiting_process, idle, closed)"),
			"include_stale": boolProp("Include recently closed sessions"),
		})),
		makeToolSpec("fleet_inspect_agent", "Inspect one Fleet agent session's status, effective_capabilities, live_progress, last_digest, artifact manifest, shared notes, and recent filtered events. Call fleet_session_artifacts or fleet_agent_transcript when you need full plan/diff/transcript bodies.", schemaObj(map[string]any{
			"agent_id": strProp("Session name, device/name, title, or session_id"),
		}, "agent_id")),
		makeToolSpec("fleet_session_events", "Read filtered ACP v2-shaped telemetry events for a session (state_update, turn_digest, plan_update, artifact_update, diff_summary, tool_error, note_update) without raw tool-call noise.", schemaObj(map[string]any{
			"agent_id": strProp("Session name, device/name, title, or session_id"),
			"kinds":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional event kind filter"},
			"limit":    intProp("Maximum events to return (default 30)"),
		}, "agent_id")),
		makeToolSpec("fleet_session_artifacts", "List or read a session's indexed artifacts (Agy brain plans/walkthroughs, Claude plans, live git diff, or transcript) directly over the node WebSocket without waking the session.", schemaObj(map[string]any{
			"agent_id":   strProp("Session name, device/name, title, or session_id"),
			"kind":       strProp("Read mode: omit to list manifest; or pass artifact, git_diff, or transcript"),
			"path":       strProp("Artifact path from manifest when kind=artifact"),
			"final_only": boolProp("When kind=transcript, return only the final assistant response"),
			"last_n":     intProp("When kind=transcript, return last N entries"),
			"max_chars":  intProp("Character budget when reading content"),
		}, "agent_id")),
		makeToolSpec("fleet_session_note", "Read or append lightweight shared notes on a session (does not wake the session; visible to peers, assistant, and Web UI).", schemaObj(map[string]any{
			"agent_id": strProp("Session name, device/name, title, or session_id"),
			"action":   strProp("list or add (default list, or add when body is provided)"),
			"body":     strProp("Markdown note body to append"),
			"limit":    intProp("Max notes to return when listing"),
		}, "agent_id")),
		makeToolSpec("fleet_agent_transcript", "Fetch the full untruncated transcript (or full final assistant response) for a Fleet agent session over the node WebSocket. Ground-truth source when verifying whether a session has completed or produced a final report; use final_only=true to retrieve a long final report without tool-call noise.", schemaObj(map[string]any{
			"agent_id":   strProp("Session name, device/name, title, or session_id"),
			"final_only": boolProp("Return only the complete untruncated final assistant response"),
			"last_n":     intProp("Return only the last N transcript entries"),
			"offset":     intProp("Starting item index for pagination (0-based)"),
			"limit":      intProp("Maximum number of entries to return"),
			"roles":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional role filter (user, assistant, tool)"},
			"max_chars":  intProp("Total character budget (default 48000, max 512000)"),
		}, "agent_id")),
		makeToolSpec("fleet_follow_up", "Send a capability-checked follow-up prompt to a live Fleet agent session (wakes idle sessions, queues on busy sessions, or steers active Codex app-server turns; fails fast with a typed CapabilityError if the session is blocked, closed, or its runtime mechanism is unavailable).", schemaObj(map[string]any{
			"to":      strProp("Target session name, device/name, title, or session_id"),
			"message": strProp("Follow-up prompt text"),
			"mode":    strProp("wake_idle (default), queue_next, or steer"),
		}, "to", "message")),
		makeToolSpec("fleet_respond_agent", "Approve, deny, cancel, or answer a pending permission or question on a waiting Fleet agent session (capability-checked and parallel-safe). Low-risk read/test/lint/build approvals on trusted Macs execute immediately; higher-risk writes/pushes/session grants/questions require HITL approval.", schemaObj(map[string]any{
			"agent_id":     strProp("Target session name, device/name, title, or session_id"),
			"decision":     strProp("approve | approve_session | deny | cancel | answer"),
			"action_id":    strProp("Optional pending_action.action_id to guard against stale replies"),
			"answer":       strProp("Answer text when decision=answer"),
			"option_index": intProp("1-based option index when selecting a numbered choice"),
			"reason":       strProp("Concise rationale for the decision or escalation"),
		}, "agent_id", "decision")),
		makeToolSpec("fleet_ask_agent", "Ask a live Fleet agent session a question (capability-checked) and wait for its next TurnDigest final assistant output.", schemaObj(map[string]any{
			"to": strProp("Target session name, device/name, or session_id"), "question": strProp("Question text"),
			"timeout_sec": intProp("Wait timeout in seconds (default 30)"),
		}, "to", "question")),
		makeToolSpec("fleet_watch_agent", "Subscribe, list, or delete an authoritative Fleet agent state watch that wakes this channel on transitions.", schemaObj(map[string]any{
			"action":   strProp("create, list, or delete (default create)"),
			"target":   strProp("Target session ID or device/name (required for create)"),
			"events":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "States to watch (defaults to events.proactive.agent_notify_states, initially [idle, waiting_permission, waiting_question]; explicit list overrides for this watch)"},
			"once":     boolProp("Automatically remove watch after firing once"),
			"watch_id": strProp("Watch ID or target to delete"),
		})),
		makeToolSpec("fleet_spawn_agent", "Spawn a Claude, Codex, or Antigravity session on an online Mac node (`fleet node`); spawned sessions automatically wake you on blockers, completion, or milestone notes (approval-gated). Check fleet_providers and fleet_list_agents first to reuse existing sessions or pick the best provider/backend (`auto`, `app`, `rex`, `tmux`). Never silently substitute a different device when the user explicitly named one that is not in fleet_providers — ask them to confirm first. Target workstation Macs (e.g. laptop, office) for software repo coding, PRs, or remote-Mac tasks. Target the lighthouse device ONLY for host ops outside Seatbelt host_access (installing/upgrading brew/uv/node/python packages, LaunchAgent/service fixes, stdio MCP binary setup; defaults to agy, always requires explicit approval; read skill_read(\"lighthouse-self-config\") first). Do NOT spawn for assistant config/models (use assistant_config_update), MCP config (use mcp_configure), quick lighthouse log/file reads or small mount edits (use host_*), or document/data tasks (use sandbox_*).", schemaObj(map[string]any{
			"harness": strProp("agy | claude | codex (defaults to agy when targeting the lighthouse unless another harness is specified)"), "device": strProp("Optional target Mac (e.g. laptop, office)"),
			"backend":   strProp("Optional backend: auto (default), app (agy desktop), rex, or tmux"),
			"repo_path": strProp("Optional path (~/path, absolute path, or workspace subpath) for an existing repo; omit for standalone/new tasks unrelated to an existing repo so Fleet creates a dedicated folder ~/workspace/<session_name> on the target Mac (or uses ~ on the lighthouse) — never reuse an unrelated repo path"), "prompt": strProp("Task prompt for the spawned coding agent"),
			"name": strProp("Optional friendly session name (also used as the folder name under ~/workspace when repo_path is omitted)"), "model": strProp("Optional model"),
			"policy": strProp("Optional policy (auto|bypass|safe)"), "use_tmux": boolProp("Alias for backend=tmux"),
		}, "prompt")),
		makeToolSpec("fleet_kill_agent", "Terminate a Fleet coding agent session (approval-gated).", schemaObj(map[string]any{
			"session_id": strProp("Session ID or target session"),
		}, "session_id")),
	}
}

func fleetOpsToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("escalate_to_general", "Post an urgent or high-signal alert from #work or background runs to #general and external notifications (respects cooldown unless priority=urgent).", schemaObj(map[string]any{
			"title":        strProp("Concise alert title"),
			"body":         strProp("Actionable alert details for the user"),
			"priority":     strProp("low, normal, or urgent"),
			"cooldown_key": strProp("Optional deduplication/cooldown key"),
		}, "title", "body")),
		makeToolSpec("fleet_digest_list", "List Event Digest ledger entries filtered by read receipt status (unread by default, read, escalated, or all). Items are automatically marked read when viewed by the user.", schemaObj(map[string]any{
			"status":   strProp("unread (default, no read receipt), read, escalated, or all"),
			"category": strProp("Optional category filter (agent, github, slack, infra, other)"),
			"channel":  strProp("Optional suggested channel filter (general or work)"),
			"before":   strProp("Optional pagination cursor (<updated_at>|<id>) from next_cursor"),
			"limit":    intProp("Max items to return (default 25)"),
		})),
		makeToolSpec("fleet_digest_act", "Escalate, mark read/unread, or mute similar events for a Digest ledger item.", schemaObj(map[string]any{
			"action":     strProp("escalate (default), mark_read, mark_unread, or mute"),
			"id":         strProp("Digest item ID (from fleet_digest_list)"),
			"channel_id": strProp("Target channel for escalate: general or work (defaults to current or suggested channel)"),
			"note":       strProp("Optional focus prompt or note passed to the escalated topic"),
			"hours":      intProp("Optional snooze duration in hours for action=mute (0 means permanent mute)"),
		}, "id")),
		makeToolSpec("fleet_events_list", "Query the authoritative Fleet event bus (agent transitions, infra alerts, usage thresholds, Slacker jobs, memory events).", schemaObj(map[string]any{
			"type": strProp("Optional event type"), "severity": strProp("info|warn|error|critical"),
			"source": strProp("Optional source"), "subject": strProp("Optional subject"), "limit": intProp("Max events (default 50)"),
		})),
		makeToolSpec("fleet_events_mute", "List, snooze, mute, or unmute proactive event patterns, subjects, or actors (e.g. from 1-tap Snooze 4h / Mute similar actions).", schemaObj(map[string]any{
			"action":  strProp("list, snooze, mute, or unmute (default list)"),
			"pattern": strProp("Event type prefix to mute/snooze (e.g. github.push, slack.message)"),
			"subject": strProp("Exact event subject or prefix* wildcard to mute/snooze (e.g. github:org/repo#42 or slack:work:C123*)"),
			"actor":   strProp("Exact actor/sender ID to mute/snooze"),
			"hours":   intProp("Snooze duration in hours (defaults to 4 for snooze; 0 means permanent mute)"),
			"reason":  strProp("Optional note for why this was muted/snoozed"),
			"id":      strProp("Rule ID for unmute"),
		})),
		makeToolSpec("fleet_notify_job", "Manage opt-in Notification Jobs & assistant-modifiable event routing rules evaluated by Tier-0 query / Jev / Haiku / LLM against inbound events and/or periodic checks. Use whenever the user asks to be notified, kept posted, watched, sent periodic summaries, or to route/attach/ignore matching events temporarily, continuously, or permanently.", schemaObj(map[string]any{
			"action":           strProp("list, create, update, complete, or remove (default list)"),
			"id":               strProp("Notify job ID (for update, complete, remove)"),
			"title":            strProp("Short job title (e.g. 'Slack deploy failures', 'Shaw packets')"),
			"description":      strProp("Natural-language criteria and monitoring instructions (optional when evaluator=deterministic and match_query is set)"),
			"mode":             strProp("event (inbound events only), schedule (periodic check/summary), or hybrid (both)"),
			"routing_action":   strProp("notify (default: wake + sacred Discord ping), wake (wake assistant using normal channel alert policy), attach_context (silent note in matched/target topic, 0 LLM tokens), resolve (auto-resolve matched/target topic, 0 LLM tokens), or ignore (semantic Jev mute)"),
			"sources":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional event source filters (e.g. slack, github, agent, infra, external); empty matches all"},
			"match_query":      strProp("Optional Tier-0 deterministic filter query (0 LLM tokens), e.g. 'type:agent.* state:idle,closed repo:fleet' or 'severity>=warn type:github.*'"),
			"evaluator":        strProp("Evaluation tier: deterministic (Tier 0 query only, 0 tokens), jev (default, fast classifier), haiku (fast LLM), or llm (full default model)"),
			"debounce_seconds": intProp("Optional per-subject settle window in seconds before evaluating (0-600)"),
			"auto_complete":    boolProp("Automatically mark rule completed once it matches/triggers (e.g. 'watch until complete')"),
			"channel_id":       strProp("Target Fleet channel (defaults to current channel)"),
			"topic_id":         strProp("Optional topic ID: 'auto' (Jev matches open topics across channels), 'current' (binds to active topic), or explicit topic ID"),
			"session_id":       strProp("Optional Fleet agent session ID; auto-retires when session closes"),
			"interval_minutes": map[string]any{"type": "number", "description": "Check cadence in minutes for schedule/hybrid jobs (minimum 1 minute)"},
			"interval_seconds": intProp("Check cadence in seconds for schedule/hybrid jobs (minimum 60s)"),
			"always_notify":    boolProp("True for periodic summaries on every tick; false (default) to notify only when criteria match"),
			"priority":         strProp("normal (default) or urgent"),
			"cooldown_seconds": intProp("Minimum seconds between repeat event pings for this job (default 60)"),
			"duration_hours":   map[string]any{"type": "number", "description": "Optional lifetime in hours before auto-expiring (e.g. 3 for 'next 3 hours')"},
			"duration_minutes": map[string]any{"type": "number", "description": "Optional lifetime in minutes before auto-expiring"},
			"expires_at":       strProp("Optional RFC3339 expiration timestamp"),
			"indefinite":       boolProp("True to keep active indefinitely without time expiry or relevance auto-retirement"),
			"auto_expire":      boolProp("Allow Jev to auto-retire when no longer relevant (default true unless indefinite)"),
			"reason":           strProp("Completion reason (for action=complete)"),
			"include_inactive": boolProp("Include recently expired/completed jobs in list"),
		})),
		makeToolSpec("fleet_system_health", "Inspect Fleet device cert expirations, Nebula mesh health, TLS cert expiry, Slacker job counts, and harness usage.", schemaObj(map[string]any{})),
		makeToolSpec("fleet_list_paths", "List known project directories and repositories tracked across Fleet Macs.", schemaObj(map[string]any{
			"device": strProp("Optional device filter"), "query": strProp("Optional path/repo substring"), "limit": intProp("Max results"),
		})),
		makeToolSpec("timer_schedule", "Create a one-shot, interval, or 5-field cron timer wakeup for the assistant. Defaults to binding to the active topic when called inside a topic (use scope=\"channel\" for channel-wide timers). Prefer fleet_watch_agent for monitoring Fleet coding sessions; use timers for reminders or polling non-Fleet conditions.", schemaObj(map[string]any{
			"name":             strProp("Short timer name"),
			"prompt":           strProp("Prompt to execute when timer fires"),
			"scope":            strProp("topic (default inside a topic) or channel"),
			"channel_id":       strProp("Target channel (defaults to active topic's channel, or general for channel scope)"),
			"topic_id":         strProp("Target topic ID (defaults to active topic when scope=topic)"),
			"schedule_kind":    strProp("once, interval, or cron"),
			"delay_seconds":    intProp("Delay in seconds before firing (for once, or initial delay for interval)"),
			"fire_at":          strProp("RFC3339 timestamp for once (or initial run)"),
			"interval_seconds": intProp("Repeat interval in seconds (clamped to >= 30s)"),
			"cron_expr":        strProp("5-field cron expression (e.g. '0 8 * * 1-5' for 8am weekdays)"),
			"max_runs":         intProp("Optional maximum number of runs before auto-disabling"),
			"ttl_seconds":      intProp("Optional lifetime in seconds before auto-disabling"),
			"expires_at":       strProp("Optional RFC3339 expiration timestamp"),
			"model":            strProp("Optional model override"),
		}, "name", "prompt")),
		makeToolSpec("timer_list", "List scheduled assistant timers.", schemaObj(map[string]any{
			"topic_id":         strProp("Optional topic ID filter ('current' for active topic)"),
			"include_disabled": boolProp("Include disabled/completed timers (default false)"),
		})),
		makeToolSpec("timer_cancel", "Delete a scheduled timer by id.", schemaObj(map[string]any{"id": strProp("Timer ID")}, "id")),
		makeToolSpec("outbox_notify", "Queue a proactive notification card/outbox item.", schemaObj(map[string]any{
			"title":              strProp("Short title"),
			"body":               strProp("Notification body"),
			"priority":           strProp("low|normal|urgent"),
			"actionable":         boolProp("Whether the item requires user action (defaults to true for normal/urgent, false for low)"),
			"time_sensitive":     boolProp("Whether the item is time-sensitive (defaults to true for urgent)"),
			"expires_in_minutes": intProp("Optional expiration window in minutes; expired items are dropped instead of delivered"),
		}, "body")),
	}
}

func fleetKnowledgeAndUIToolSpecs() []ToolSpec {
	specs := []ToolSpec{
		makeToolSpec("fleet_memory_proposals", "List, approve, or reject curated Fleet shared memory proposals.", schemaObj(map[string]any{
			"action":      strProp("list, approve, or reject (default list)"),
			"status":      strProp("Optional status filter for list (pending, approved, rejected)"),
			"limit":       intProp("Max items to return"),
			"proposal_id": intProp("Proposal ID for approve/reject"),
		})),
		makeToolSpec("fleet_memory_search", "Search shared cross-device Fleet memories.", schemaObj(map[string]any{
			"query": strProp("Search keywords"), "scope": strProp("global, repo:<name>, device:<name>, or all"),
			"kind": strProp("preference|feedback|project|reference"), "tier": strProp("always|searchable"), "limit": intProp("Max results"),
		})),
		makeToolSpec("fleet_memory_get", "Read full body of one shared Fleet memory.", schemaObj(map[string]any{
			"scope": strProp("Memory scope"), "key": strProp("Memory key"),
		}, "scope", "key")),
		makeToolSpec("fleet_memory_set", "Save or update a shared cross-device Fleet memory.", schemaObj(map[string]any{
			"scope": strProp("Target scope (global, repo:<name>, device:<name>)"), "key": strProp("Slug key"),
			"kind": strProp("preference|feedback|project|reference"), "tier": strProp("always|searchable"),
			"summary": strProp("Concise 1-line summary"), "body": strProp("Full markdown body"),
		}, "scope", "key", "body")),
		makeToolSpec("fleet_slack_channels", "List configured Slack accounts and mapped channels.", schemaObj(map[string]any{
			"account": strProp("Optional Slack account"), "include_all": boolProp("Query Slack API for all channels"), "limit": intProp("Limit"),
		})),
		makeToolSpec("fleet_slack_read", "Read messages or threads from a Slack channel.", schemaObj(map[string]any{
			"account": strProp("Optional account"), "channel": strProp("Channel ID"), "thread_ts": strProp("Thread timestamp"),
			"query": strProp("Search query"), "oldest": strProp("Optional oldest Slack message timestamp to read after"), "limit": intProp("Max messages"),
		})),
		makeToolSpec("fleet_slack_send", "Post a Slack message or thread reply (requires human approval).", schemaObj(map[string]any{
			"account": strProp("Optional account"), "channel": strProp("Channel ID"), "text": strProp("Message text"), "thread_ts": strProp("Optional thread_ts"),
		}, "channel", "text")),
		makeToolSpec("topic_list", "List ongoing or archived conversation topics across all channels (or a specific channel) with attention state, summaries, and bound sessions.", schemaObj(map[string]any{
			"channel":    strProp("Optional channel filter or 'all' (default 'all')"),
			"status":     strProp("ongoing (default), done, archived, or all"),
			"needs_user": boolProp("Optional filter for topics needing user attention"),
			"query":      strProp("Optional substring filter across title, slug, summary, or channel"),
			"limit":      intProp("Max topics to return (default 25, max 50)"),
		})),
		makeToolSpec("topic_read", "Inspect another topic across any channel: read its recent messages, bound sessions, pending approvals, timers, and Slack bindings.", schemaObj(map[string]any{
			"topic_id": strProp("Topic ID or $slug across any channel"),
			"limit":    intProp("Max recent messages to return (default 12, max 30)"),
		}, "topic_id")),
		makeToolSpec("topic_merge", "Merge one or more duplicate or related source topics (same or cross-channel) into a target topic and return the absorbed context inline.", schemaObj(map[string]any{
			"source_topic_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Source topic IDs or $slugs to absorb"},
			"target_topic_id":  strProp("Destination topic ID or $slug (defaults to current topic)"),
			"title":            strProp("Optional new title for the merged topic"),
			"reason":           strProp("Short reason for merging"),
		}, "source_topic_ids")),
		makeToolSpec("topic_reassign", "Reroute a misrouted interactive chat message into the right existing topic or a brand-new topic before taking side effects (ends the current turn silently and requeues in target).", schemaObj(map[string]any{
			"target_topic_id": strProp("Existing destination topic ID or $slug across any channel"),
			"new_topic":       boolProp("Create a new topic instead of routing to an existing one"),
			"title":           strProp("Optional title when new_topic=true"),
			"channel_id":      strProp("Optional target channel when new_topic=true"),
			"reason":          strProp("Why the request belongs in the target topic"),
		}, "reason")),
		makeToolSpec("topic_update", "Update a topic's title, pinned flag, or move it to another channel.", schemaObj(map[string]any{
			"topic_id":   strProp("Topic ID or $slug (defaults to current topic)"),
			"title":      strProp("New title (locks title)"),
			"channel_id": strProp("Move topic to another writable channel"),
			"pinned":     boolProp("Pin or unpin topic"),
		})),
		makeToolSpec("topic_resolve", "Mark one or more topics done/archived or clear needs_user when resolved or waiting on someone else.", schemaObj(map[string]any{
			"status":     strProp("done (default), archived, or ongoing"),
			"needs_user": boolProp("When status=ongoing, whether the topic still needs user action (default false)"),
			"reason":     strProp("Short explanation of why the topic is resolved or cleared"),
			"topic_id":   strProp("Optional single topic ID or $slug (defaults to active topic)"),
			"topic_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of topic IDs or $slugs for batch resolution"},
		}, "reason")),
		makeToolSpec("set_turn_alert", "Explicitly set Discord/channel notification loudness for the current assistant turn (overrides default smart gating for this reply).", schemaObj(map[string]any{
			"level":  strProp("silent (flags: 4096 quiet mirror), channel (loud notification in channel), ping (loud notification in channel), or urgent (loud + @mention)"),
			"reason": strProp("Short reason for choosing this alert level"),
		}, "level")),
		makeToolSpec("speech_vocabulary_add", "Save domain terms, project names, or proper nouns to shared speech-recognition vocabulary so watch voice input and whisper-cli recognize them accurately.", schemaObj(map[string]any{
			"terms": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "List of domain words or short phrases to remember for voice recognition"},
		}, "terms")),
		makeToolSpec("vault_search", "Search Markdown notes across the primary agent vault and any mounted Obsidian vaults.", schemaObj(map[string]any{
			"query": strProp("Search query terms"), "limit": intProp("Max results"),
			"vault": strProp("Optional vault name (\"all\" searches agent + mounted vaults, or specify \"agent\" / mounted vault name)"),
		}, "query")),
		makeToolSpec("vault_read", "Read one Markdown file from the Obsidian vault.", schemaObj(map[string]any{
			"path":  strProp("Relative path inside vault"),
			"vault": strProp("Optional vault name (default \"agent\")"),
		}, "path")),
		makeToolSpec("vault_append", "Append text to a Markdown file in the vault (requires approval outside auto-write folders).", schemaObj(map[string]any{
			"path": strProp("Relative path inside vault"), "content": strProp("Markdown text to append"),
			"vault": strProp("Optional vault name (default \"agent\")"),
		}, "path", "content")),
		makeToolSpec("vault_write", "Write a Markdown file in the vault (requires approval outside auto-write folders).", schemaObj(map[string]any{
			"path": strProp("Relative path inside vault"), "content": strProp("Full Markdown content"),
			"vault": strProp("Optional vault name (default \"agent\")"),
		}, "path", "content")),
		makeToolSpec("vault_delete", "Delete a file from the vault (requires approval outside auto-write folders).", schemaObj(map[string]any{
			"path":  strProp("Relative path inside vault"),
			"vault": strProp("Optional vault name (default \"agent\")"),
		}, "path")),
		makeToolSpec("tool_output_read", "Read a slice of a truncated tool output saved earlier in this channel by output_id.", schemaObj(map[string]any{
			"output_id": strProp("Saved output ID (e.g. out-a1b2c3d4e5f6) from a truncation notice"),
			"offset":    intProp("Starting byte offset (default 0)"),
			"max_bytes": intProp("Max bytes to return (default 16384, max 32768)"),
		}, "output_id")),
	}
	return append(specs, uiToolSpecs()...)
}

func uiToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("ask_form", "Attach a dynamic interactive form card to collect structured user input (text, textarea, number, password, select, multiselect, checkbox, slider, date/time). Compiles deterministically to A2UI with bound values and a Submit button.", schemaObj(map[string]any{
			"title":       strProp("Form title"),
			"summary":     strProp("1-2 sentence plain-text takeaway for Discord and notifications"),
			"description": strProp("Optional short instructions shown above fields"),
			"fields": map[string]any{
				"type": "array",
				"items": schemaObj(map[string]any{
					"name":        strProp("Field identifier (snake_case)"),
					"label":       strProp("Display label"),
					"type":        strProp("text | textarea | number | password | select | multiselect | checkbox | slider | date | time | datetime"),
					"options":     map[string]any{"type": "array", "description": "Required for select/multiselect (strings or {label,value})"},
					"default":     map[string]any{"description": "Optional default value"},
					"placeholder": strProp("Optional placeholder"),
					"min":         map[string]any{"type": "number"},
					"max":         map[string]any{"type": "number"},
					"step":        map[string]any{"type": "number"},
				}, "name"),
				"description": "Ordered list of form fields",
			},
			"submit_label": strProp("Submit button label (default \"Submit\")"),
			"cancel_label": strProp("Optional cancel/skip button label"),
			"action_name":  strProp("Optional action identifier (default \"form_submit\")"),
			"ttl_minutes":  map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title", "fields")),
		makeToolSpec("render_table", "Attach a structured interactive table card with optional row click action and follow-up buttons.", schemaObj(map[string]any{
			"title":             strProp("Table title"),
			"summary":           strProp("1-2 sentence plain-text takeaway"),
			"description":       strProp("Optional caption above table"),
			"columns":           map[string]any{"type": "array", "description": "Column names (strings) or {key, label} objects"},
			"rows":              map[string]any{"type": "array", "description": "Array of row arrays or row objects keyed by column key"},
			"row_action_prompt": strProp("Optional prompt sent when a row is clicked (supports {{field}} interpolation)"),
			"actions":           map[string]any{"type": "array", "description": "Optional [{label, prompt, variant?}] footer buttons"},
			"ttl_minutes":       map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title", "columns", "rows")),
		makeToolSpec("render_dashboard", "Attach a structured multi-metric or tabbed dashboard card.", schemaObj(map[string]any{
			"title":       strProp("Dashboard title"),
			"summary":     strProp("1-2 sentence plain-text takeaway"),
			"description": strProp("Optional subtitle"),
			"metrics":     map[string]any{"type": "array", "description": "Array of {label, value, delta?, tone?}"},
			"sections":    map[string]any{"type": "array", "description": "Array of {title, tone?, markdown?, items?, table?, badges?} (items accepts [{key, value}], {key: value}, or [\"label: value\"])"},
			"tabs":        map[string]any{"type": "boolean", "description": "Render sections as tabs when true and >=2 sections exist"},
			"actions":     map[string]any{"type": "array", "description": "Optional [{label, prompt, variant?}] footer buttons"},
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title")),
		makeToolSpec("render_ui", "Render a custom Generative UI surface using compact OpenUI-style DSL (dsl) or delegate layout/widget authoring to the UI subagent (intent + data). Prefer ask_form, render_table, render_dashboard, or render_card(choices) for standard patterns.", schemaObj(map[string]any{
			"title":       strProp("Surface title"),
			"summary":     strProp("1-2 sentence plain-text takeaway"),
			"dsl":         strProp("Optional compact OpenUI-style DSL (Column, Row, Card, Tabs, Tab, Form, Text, Badge, Metric, KeyValue, Table, TextField, Select, MultiSelect, CheckBox, Slider, DateInput, Button)"),
			"intent":      strProp("What the UI should display or collect (delegates to the fast UI subagent when dsl is omitted)"),
			"data":        map[string]any{"description": "Optional structured JSON data for the UI subagent to display"},
			"inputs":      map[string]any{"type": "array", "description": "Optional desired input controls for the UI subagent"},
			"actions":     map[string]any{"type": "array", "description": "Optional desired action buttons/prompts"},
			"mode":        strProp("auto (default) | a2ui | html"),
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title")),
		makeToolSpec("render_a2ui", "Attach a standardized A2UI v0.9 native UI surface to this reply (flat components + optional dataModel bindings, or compact dsl). Prefer ask_form/render_table/render_dashboard/render_ui for easier authoring.", schemaObj(map[string]any{
			"title":      strProp("Surface title"),
			"summary":    strProp("1-2 sentence plain-text takeaway shown in Discord and notifications"),
			"dsl":        strProp("Optional compact OpenUI-style DSL compiled server-side into A2UI v0.9"),
			"root":       strProp("Root component ID (defaults to \"root\" or the first component)"),
			"surface_id": strProp("Optional A2UI surfaceId (default \"surface-1\")"),
			"catalog_id": strProp("Optional catalog URI (default Fleet A2UI v0.9 catalog)"),
			"components": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "object"},
				"description": "Flat list of A2UI v0.9 components: [{id, component, ...props}] (Column, Row, Card, List, Tabs, Divider, Modal, Text, Badge, Metric, Table, KeyValue, Icon, Image, Button, TextField, CheckBox, ChoicePicker, Slider, DateTimeInput)",
			},
			"data_model": map[string]any{
				"type":        "object",
				"description": "Optional reactive JSON dataModel referenced by JSON Pointer paths ({\"path\":\"/x\"} or \"@ /x\")",
			},
			"messages": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "object"},
				"description": "Optional standard A2UI v0.9 message list (createSurface, updateComponents, updateDataModel)",
			},
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title", "summary")),
		makeToolSpec("render_card", "Attach a typed native UI card to this reply. Prefer render_a2ui for multi-section/interactive UI; use render_card for quick 1-tap choices, key_value, agents, agenda, markdown, mcp_oauth, or location_opt_in.", schemaObj(map[string]any{
			"kind":  strProp("choices | a2ui | key_value | agents | agenda | markdown | mcp_oauth | location_opt_in"),
			"title": strProp("Card title"),
			"data": map[string]any{
				"type":        "object",
				"description": "Payload matching kind: choices={choices:[{label,value}]}, a2ui={root,components,dataModel}, key_value={key:val}, agents={agents:[{name,device,state}]}, agenda={items:[{time,title}]}, markdown={markdown}, mcp_oauth={server,provider,url,scopes,authorized,cli_command}, location_opt_in={reason,follow_up}",
			},
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "kind", "data")),
		makeToolSpec("render_widget", "Attach an interactive sandboxed HTML/CSS/SVG Generative UI widget to this reply (no external URLs; use CSS vars --text/--muted/--border/--accent/--surface and data-fleet-action=\"...\" for clickable prompts).", schemaObj(map[string]any{
			"title":       strProp("Widget title"),
			"summary":     strProp("1-2 sentence plain-text takeaway shown in Discord and notifications where interactive HTML cannot render"),
			"html":        strProp("Self-contained HTML snippet (inline <style>/<script>/<svg> only; no external URLs)"),
			"ttl_minutes": map[string]any{"type": "integer", "description": "Optional action expiration in minutes (0 disables expiry; defaults to 1440)"},
		}, "title", "summary", "html")),
	}
}

func skillToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("skill_list", "List available SKILL.md playbooks in the Obsidian vault.", schemaObj(map[string]any{})),
		makeToolSpec("skill_read", "Read the full SKILL.md instructions (or a companion file) for a named skill.", schemaObj(map[string]any{
			"name": strProp("Skill slug"),
			"file": strProp("Optional relative companion file inside the skill bundle (e.g. REFERENCE.md or references/guide.md); omit to read SKILL.md"),
		}, "name")),
		makeToolSpec("skill_write", "Create or update a SKILL.md playbook (direct user chat only). Supports optional YAML frontmatter mcp_servers: [server_name] to auto-activate on_demand MCP servers when skill_read loads the skill.", schemaObj(map[string]any{
			"name": strProp("Skill slug (lowercase alphanumeric, - or _)"), "content": strProp("Full SKILL.md markdown including YAML frontmatter"),
		}, "name", "content")),
		makeToolSpec("skill_search", "Search the open agent skills registry (skills.sh) for installable SKILL.md playbooks.", schemaObj(map[string]any{
			"query": strProp("Search keywords (e.g. 'pdf', 'react testing', 'postgres')"),
			"limit": intProp("Max results (default 8, max 20)"),
		}, "query")),
		makeToolSpec("skill_fetch", "Preview an external skill from skills.sh, GitHub (owner/repo@skill or repo URL), or a direct HTTPS SKILL.md URL without installing it.", schemaObj(map[string]any{
			"source": strProp("Skill source: owner/repo@skill, owner/repo, skills.sh URL, GitHub URL, or https://.../SKILL.md"),
			"skill":  strProp("Optional skill name when source is owner/repo"),
			"ref":    strProp("Optional git branch, tag, or commit SHA"),
			"slug":   strProp("Optional target slug override"),
		}, "source")),
		makeToolSpec("skill_install", "Install or update a skill bundle into _skills/<slug>/ from skills.sh, GitHub (owner/repo@skill), or a direct HTTPS SKILL.md URL (approval-gated, direct user chat only; sync_to_fleet is stripped for safety).", schemaObj(map[string]any{
			"source":    strProp("Skill source: owner/repo@skill, owner/repo, skills.sh URL, GitHub URL, or https://.../SKILL.md"),
			"skill":     strProp("Optional skill name when source is owner/repo"),
			"ref":       strProp("Optional git branch, tag, or commit SHA"),
			"slug":      strProp("Optional target slug override"),
			"overwrite": boolProp("Overwrite if a skill with the same slug already exists"),
		}, "source")),
		makeToolSpec("skill_remove", "Uninstall a skill bundle from _skills/<name>/ (approval-gated, direct user chat only).", schemaObj(map[string]any{
			"name": strProp("Skill slug to remove"),
		}, "name")),
	}
}

func credentialAndMCPToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("credential_list_aliases", "List configured 1Password credential aliases and allowlisted hosts (no secrets returned).", schemaObj(map[string]any{})),
		makeToolSpec("onepassword_list_vaults", "List 1Password vaults accessible to the assistant Service Account.", schemaObj(map[string]any{})),
		makeToolSpec("onepassword_list_items", "List items in a 1Password vault (titles, categories, URLs, tags — no secrets).", schemaObj(map[string]any{
			"vault": strProp("Optional vault name or ID"),
		})),
		makeToolSpec("onepassword_get_item_meta", "Get field labels, URLs, and op:// references for a 1Password item (zero secrets returned).", schemaObj(map[string]any{
			"item": strProp("Item title or ID"), "vault": strProp("Optional vault name or ID"),
		}, "item")),
		makeToolSpec("onepassword_store_item", "Create a new credential item in a scoped 1Password vault (approval-gated).", schemaObj(map[string]any{
			"vault": strProp("Target 1Password vault"), "title": strProp("Item title"),
			"category": strProp("Category (default API Credential)"), "url": strProp("Associated API/website URL"),
			"fields": map[string]any{"type": "object", "description": "Field label->value pairs"},
		}, "vault", "title")),
		makeToolSpec("http_request_with_credential", "Perform an HTTP request injecting a 1Password secret (alias or op_ref+item) or an OAuth MCP server Bearer token (oauth_server, e.g. \"google-gmail\") into an allowlisted host without exposing the secret. Optionally save binary or base64-JSON responses directly to sandbox /work/in/.", schemaObj(map[string]any{
			"alias":                    strProp("Configured credential alias"),
			"op_ref":                   strProp("op://Vault/Item/field reference"),
			"item":                     strProp("1Password item name (required with op_ref to enforce URL host allowlist)"),
			"vault":                    strProp("Optional 1Password vault"),
			"oauth_server":             strProp("Configured OAuth MCP server name (e.g. \"google-gmail\", \"google-workspace\", \"google-calendar\") to inject its OAuth Bearer token"),
			"method":                   strProp("HTTP method (default GET)"),
			"url":                      strProp("Target URL"),
			"headers":                  map[string]any{"type": "object", "description": "Optional non-secret HTTP request headers"},
			"body":                     strProp("Optional request body"),
			"save_to_sandbox":          strProp("Optional destination path inside sandbox /work (e.g. \"in/invoice.pdf\") to write binary response bytes directly"),
			"decode_json_base64_field": strProp("Optional JSON field name (e.g. \"data\" for Gmail attachments.get) whose base64/base64url string is decoded before saving to save_to_sandbox"),
		}, "url")),
		makeToolSpec("mcp_list", "List configured external/internal MCP servers, their load_mode/status, and skill_bindings.", schemaObj(map[string]any{})),
		makeToolSpec("mcp_activate", "Activate one or more configured on_demand MCP servers for the current topic so their mcp__<server>__<tool> tools become available on the next round; returns compact typed call signatures so follow-up tools_search/tools_info calls can be skipped.", schemaObj(map[string]any{
			"name":  strProp("Single configured MCP server name"),
			"names": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of MCP server names to activate"},
		})),
		makeToolSpec("mcp_test", "Run an initialize + tools/list handshake test on a configured MCP server.", schemaObj(map[string]any{
			"name": strProp("Configured MCP server name"),
		}, "name")),
		makeToolSpec("mcp_restart", "Restart one or more configured MCP servers (stops running stdio process or clears HTTP session/tool cache, reconnects, and re-discovers tools) so newly added or updated capabilities become available on the next round.", schemaObj(map[string]any{
			"name":  strProp("Single configured MCP server name to restart"),
			"names": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of MCP server names to restart"},
			"all":   boolProp("When true, restart all enabled default MCP servers plus any currently connected or topic-active on_demand MCP servers (without waking dormant on_demand servers)"),
		})),
		makeToolSpec("mcp_configure", "Add or update an external/internal stdio or HTTP/SSE MCP server in assistant.json (approval-gated; partial updates preserve omitted fields; use op:// in env_refs/header_refs/oauth.client_secret_op_ref for secrets, and optional oauth for Google Workspace or OAuth 2.0/2.1 MCP servers).", schemaObj(map[string]any{
			"name":        strProp("Server slug ([a-z0-9][a-z0-9_-]*)"),
			"transport":   strProp("stdio or http"),
			"command":     strProp("Executable command for stdio transport"),
			"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Command arguments"},
			"env":         map[string]any{"type": "object", "description": "Non-secret environment variables"},
			"env_refs":    map[string]any{"type": "object", "description": "Secret env var -> op://Vault/Item/field mapping"},
			"url":         strProp("Endpoint URL for http/sse transport"),
			"headers":     map[string]any{"type": "object", "description": "Non-secret HTTP headers"},
			"header_refs": map[string]any{"type": "object", "description": "Secret HTTP header -> op://Vault/Item/field mapping"},
			"oauth": map[string]any{
				"type":        "object",
				"description": "Optional OAuth 2.0/2.1 PKCE config for HTTP MCP servers (supports provider=\"google\" for *.googleapis.com)",
				"properties": map[string]any{
					"enabled":              boolProp("Enable OAuth 2.0/2.1"),
					"provider":             strProp("Optional preset: google (auto-detected for *.googleapis.com)"),
					"client_id":            strProp("OAuth client_id (public or marked AI-powered agent for Google)"),
					"client_id_op_ref":     strProp("1Password op:// ref for client_id"),
					"client_secret_op_ref": strProp("1Password op:// ref for client_secret"),
					"refresh_token_op_ref": strProp("Optional 1Password op:// ref for pre-seeded refresh_token"),
					"scopes":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "OAuth scopes"},
					"auth_url":             strProp("Optional explicit authorization endpoint URL"),
					"token_url":            strProp("Optional explicit token endpoint URL"),
					"redirect_uri":         strProp("Optional default OAuth redirect URI"),
					"extra_auth_params":    map[string]any{"type": "object", "description": "Optional extra query params for authorize URL"},
				},
			},
			"enabled":                boolProp("Enable server (default true)"),
			"exposure":               strProp("Optional exposure scope: assistant_only (default), personal_devices, or tagged (target devices matching fleet_tags)"),
			"fleet_tags":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Node tags allowed to access this MCP server when exposure=tagged"},
			"require_personal":       boolProp("When exposure=tagged, require device profile=personal as well as matching fleet_tags (default true)"),
			"fleet_repos":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional repository names where this MCP server is prioritized"},
			"load_mode":              strProp("Optional loading mode: default (loaded on every turn) or on_demand (loaded only when activated by a skill's mcp_servers frontmatter or mcp_activate). Partial updates to existing servers preserve omitted fields."),
			"approval_policy":        strProp("Optional approval policy: all (gate every tool), writes_only (auto-allow tools declaring MCP annotations.readOnlyHint=true; gate writes/unannotated tools), or none (auto-allow unless listed in require_approval_tools)"),
			"require_approval_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Tool names requiring HITL approval (defaults to [\"*\"] for new servers unless approval_policy is set)"},
		}, "name")),
		makeToolSpec("mcp_remove", "Remove a configured MCP server from assistant.json (approval-gated).", schemaObj(map[string]any{
			"name": strProp("MCP server name to remove"),
		}, "name")),
		makeToolSpec("mcp_oauth_connect", "Attach an interactive OAuth sign-in card in #chat for a configured OAuth HTTP MCP server (e.g. Google Workspace) so the user can connect or re-authorize directly from chat.", schemaObj(map[string]any{
			"name": strProp("Configured OAuth MCP server name"),
		}, "name")),
	}
}

func decodeToolArgs(raw string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}, nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	return m, nil
}

func strArg(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func boolArg(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

func intArg(m map[string]any, key string, defVal int) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return defVal
	}
}

func (e *Engine) executeTool(ctx context.Context, tc ToolCall, tctx *toolExecContext) (string, error) {
	args, err := decodeToolArgs(tc.Function.Arguments)
	if err != nil {
		return "", fmt.Errorf("invalid arguments JSON: %w", err)
	}
	res, err := e.dispatchTool(ctx, tc.Function.Name, args, tc.Function.Arguments, tctx)
	if err != nil {
		return "", err
	}
	b, mErr := json.Marshal(res)
	if mErr != nil {
		return "", mErr
	}
	return string(b), nil
}

func isCredentialTool(name string) bool {
	return name == "credential_list_aliases" || name == "http_request_with_credential" || strings.HasPrefix(name, "onepassword_")
}

func isMCPManageTool(name string) bool {
	switch name {
	case "mcp_list", "mcp_activate", "mcp_test", "mcp_restart", "mcp_configure", "mcp_remove", "mcp_oauth_connect":
		return true
	default:
		return false
	}
}

func (e *Engine) dispatchStandaloneTool(ctx context.Context, name string, args map[string]any, tctx *toolExecContext) (any, bool, error) {
	switch name {
	case "escalate_to_general":
		res, err := e.execEscalateToGeneralTool(ctx, args)
		return res, true, err
	case "set_turn_alert":
		res, err := e.execSetTurnAlertTool(args, tctx)
		return res, true, err
	case "fleet_notify_job":
		res, err := e.execFleetNotifyJobTool(args, tctx)
		return res, true, err
	case "fleet_digest_list":
		res, err := e.execFleetDigestListTool(args)
		return res, true, err
	case "fleet_digest_act":
		res, err := e.execFleetDigestActTool(ctx, args, tctx)
		return res, true, err
	case "tool_output_read":
		res, err := e.execToolOutputRead(tctx.ChannelID, args)
		return res, true, err
	case "transcribe_audio":
		res, err := e.execTranscribeAudioTool(ctx, args, tctx)
		return res, true, err
	case "speech_vocabulary_add":
		res, err := e.execSpeechVocabularyAddTool(args)
		return res, true, err
	default:
		return nil, false, nil
	}
}

func (e *Engine) dispatchTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if name == "tools_search" || name == "tools_info" || name == "code_exec" {
		return e.dispatchCodeModeTool(ctx, name, args, rawArgs, tctx)
	}
	if res, handled, err := e.dispatchStandaloneTool(ctx, name, args, tctx); handled {
		return res, err
	}
	if strings.HasPrefix(name, "topic_") {
		return e.dispatchTopicTool(ctx, name, args, tctx)
	}
	if strings.HasPrefix(name, "fleet_") {
		return e.dispatchFleetTool(ctx, name, args, rawArgs, tctx)
	}
	if strings.HasPrefix(name, "skill_") {
		return e.dispatchSkillTool(ctx, name, args, rawArgs, tctx)
	}
	if strings.HasPrefix(name, "vault_") {
		return e.dispatchVaultTool(ctx, name, args, rawArgs, tctx)
	}
	if strings.HasPrefix(name, "timer_") || name == "outbox_notify" {
		return e.dispatchAutomationTool(ctx, name, args, tctx)
	}
	if isUITool(name) {
		return e.dispatchUITool(ctx, name, args, tctx)
	}
	if isCredentialTool(name) {
		return e.dispatchCredentialTool(ctx, name, args, rawArgs, tctx)
	}
	if isMCPManageTool(name) {
		return e.dispatchMCPManageTool(ctx, name, args, rawArgs, tctx)
	}
	if strings.HasPrefix(name, "assistant_config_") || name == "assistant_hitl_policy" {
		return e.dispatchConfigTool(ctx, name, args, rawArgs, tctx)
	}
	if strings.HasPrefix(name, "sandbox_") {
		return e.dispatchSandboxTool(ctx, name, args, rawArgs, tctx)
	}
	if strings.HasPrefix(name, "host_") {
		return e.dispatchHostTool(ctx, name, args, rawArgs, tctx)
	}
	if strings.HasPrefix(name, "custom_tool_") {
		return e.dispatchCustomToolAdmin(ctx, name, args, rawArgs, tctx)
	}
	if strings.HasPrefix(name, "custom__") {
		return e.dispatchCustomToolExec(ctx, name, args, rawArgs, tctx)
	}
	if strings.HasPrefix(name, "mcp__") && e.mcp != nil {
		return e.dispatchExternalMCPTool(ctx, name, args, rawArgs, tctx)
	}
	return nil, newErr(fmt.Sprintf("unknown tool %q", name), http.StatusBadRequest)
}

func hasNonEmptyAttendeesArg(args map[string]any) bool {
	if len(args) == 0 {
		return false
	}
	raw, ok := args["attendees"]
	if !ok || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case string:
		return strings.TrimSpace(v) != ""
	default:
		return true
	}
}

func (e *Engine) callExternalMCPWithElicitation(ctx context.Context, name string, args map[string]any, bypassHITL bool) (any, error) {
	res, err := e.mcp.CallTool(ctx, name, args)
	for range maxMCPElicitationAutoRound {
		eligErr, ok := errors.AsType[*MCPElicitationRequiredError](err)
		if !ok {
			if err != nil {
				lowName := strings.ToLower(name)
				if strings.Contains(lowName, "calendar") && strings.HasSuffix(lowName, "__update_event") && hasNonEmptyAttendeesArg(args) {
					return res, fmt.Errorf("%w (hint: Google Calendar auto-imported fromGmail events like flights/hotels cannot add attendees via update_event; create a shareable invite via create_event with the event details and attendees instead)", err)
				}
			}
			return res, err
		}
		ch := eligErr.Challenge
		if !bypassHITL {
			rawCh, mErr := json.Marshal(ch)
			if mErr != nil {
				return nil, mErr
			}
			return nil, &approvalRequiredError{
				ToolName:   MCPElicitationApprovalTool,
				ServerName: ch.ServerName,
				Summary:    cmp.Or(ch.Title, "Confirm "+ch.FullToolName),
				RiskLevel:  "mcp_elicitation",
				ArgsJSON:   string(rawCh),
			}
		}
		choice := PickAutoAllowElicitationChoice(ch.Options)
		if choice == "" {
			return nil, newErr(fmt.Sprintf("auto-approve enabled, but MCP confirmation for %s offered no allow option", ch.FullToolName), http.StatusBadRequest)
		}
		res, err = e.mcp.CallToolWithElicitation(ctx, ch.FullToolName, ch.Arguments, ch.RequestState, BuildMCPElicitationResponses(ch.RequestKey, ch.FieldName, "accept", choice))
	}
	if _, ok := errors.AsType[*MCPElicitationRequiredError](err); ok {
		return nil, newErr(fmt.Sprintf("MCP server requested too many chained confirmations for %s", name), http.StatusBadGateway)
	}
	if err != nil {
		lowName := strings.ToLower(name)
		if strings.Contains(lowName, "calendar") && strings.HasSuffix(lowName, "__update_event") && hasNonEmptyAttendeesArg(args) {
			return res, fmt.Errorf("%w (hint: Google Calendar auto-imported fromGmail events like flights/hotels cannot add attendees via update_event; create a shareable invite via create_event with the event details and attendees instead)", err)
		}
	}
	return res, err
}

func (e *Engine) dispatchExternalMCPTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	ext, ok := e.mcp.FindTool(ctx, name)
	if !ok {
		return nil, newErr(fmt.Sprintf("external MCP tool %q not found", name), http.StatusNotFound)
	}
	if ext.RequireApproval {
		if err := e.checkToolHITL(tctx, "external", name, fmt.Sprintf("Execute external MCP tool %s", name), cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
	} else if dec := e.EvaluateHITL(tctx.Config, tctx, "external", name); dec.Action == hitlActionDeny || dec.Rule == hitlActionAsk {
		if err := e.checkToolHITL(tctx, "external", name, fmt.Sprintf("Execute external MCP tool %s", name), cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
	}
	elicitDec := e.EvaluateHITL(tctx.Config, tctx, "mcp_elicitation", MCPElicitationApprovalTool)
	res, err := e.callExternalMCPWithElicitation(ctx, name, args, elicitDec.Action == hitlActionAllow)
	if err == nil {
		e.maybeAttachMCPAppWidget(ctx, ext, args, res, tctx)
	}
	return res, err
}

func isUntrustedEventSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "event", "event_batch", "event_digest":
		return true
	default:
		return false
	}
}

func isUntrustedTurn(source string, untrustedEvent, untrustedEventSet bool) bool {
	if strings.EqualFold(strings.TrimSpace(source), "event_digest") {
		return true
	}
	if untrustedEventSet {
		return untrustedEvent
	}
	return isUntrustedEventSource(source)
}

func isUntrustedEventTurn(tctx *toolExecContext) bool {
	if tctx == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(tctx.Source), "event_digest") ||
		strings.EqualFold(strings.TrimSpace(tctx.TriggerSource), "event_digest") {
		return true
	}
	if tctx.UntrustedEventSet {
		return tctx.UntrustedEvent
	}
	return isUntrustedEventSource(tctx.Source)
}

func (e *Engine) dispatchFleetTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if e.deps == nil {
		return nil, newErr("fleet dependencies unavailable", http.StatusServiceUnavailable)
	}
	if res, handled, err := e.dispatchFleetSessionTool(ctx, name, args, rawArgs, tctx); handled {
		return res, err
	}
	return e.dispatchFleetAuxTool(ctx, name, args, rawArgs, tctx)
}

func (e *Engine) dispatchFleetSessionTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, bool, error) {
	switch name {
	case "fleet_providers":
		res, err := e.deps.ListProviders()
		return res, true, err
	case "fleet_list_agents":
		res, err := e.deps.ListAgents(strArg(args, "device"), strArg(args, "repo"), strArg(args, "harness"), strArg(args, "state"), boolArg(args, "include_stale"))
		return res, true, err
	case "fleet_inspect_agent":
		res, err := e.deps.InspectAgent(strArg(args, "agent_id"))
		return res, true, err
	case "fleet_session_events":
		res, err := e.deps.ListSessionEvents(strArg(args, "agent_id"), strSliceArg(args, "kinds"), intArg(args, "limit", 30))
		return res, true, err
	case "fleet_session_artifacts":
		return e.execFleetSessionArtifactsTool(ctx, args)
	case "fleet_session_note":
		return e.execFleetSessionNoteTool(args, tctx)
	case "fleet_agent_transcript":
		res, err := e.deps.FetchAgentTranscript(ctx, AgentTranscriptRequest{
			Target:    strArg(args, "agent_id"),
			LastN:     intArg(args, "last_n", 0),
			Offset:    intArg(args, "offset", 0),
			Limit:     intArg(args, "limit", 0),
			Roles:     strSliceArg(args, "roles"),
			MaxChars:  intArg(args, "max_chars", 48000),
			FinalOnly: boolArg(args, "final_only"),
		})
		return res, true, err
	case "fleet_follow_up":
		if isUntrustedEventTurn(tctx) {
			return nil, true, newErr("fleet_follow_up is forbidden during event-triggered turns", http.StatusForbidden)
		}
		res, err := e.deps.FollowUpAgent(ctx, tctx.ChannelID, strArg(args, "to"), strArg(args, "message"), strArg(args, "mode"))
		return res, true, err
	case "fleet_respond_agent":
		res, err := e.execFleetRespondTool(ctx, args, rawArgs, tctx)
		return res, true, err
	case "fleet_ask_agent":
		if isUntrustedEventTurn(tctx) {
			return nil, true, newErr("fleet_ask_agent is forbidden during event-triggered turns", http.StatusForbidden)
		}
		res, err := e.deps.AskAgent(ctx, tctx.ChannelID, strArg(args, "to"), strArg(args, "question"), float64(intArg(args, "timeout_sec", 30)))
		return res, true, err
	case "fleet_watch_agent":
		res, err := e.execFleetWatchTool(args, tctx)
		return res, true, err
	case "fleet_spawn_agent":
		res, err := e.execFleetSpawnTool(ctx, args, rawArgs, tctx)
		return res, true, err
	case "fleet_kill_agent":
		res, err := e.execFleetKillTool(ctx, args, rawArgs, tctx)
		return res, true, err
	default:
		return nil, false, nil
	}
}

func (e *Engine) execFleetSessionArtifactsTool(ctx context.Context, args map[string]any) (any, bool, error) {
	kind := strArg(args, "kind")
	if kind == "" && strArg(args, "path") == "" && !boolArg(args, "final_only") && intArg(args, "last_n", 0) == 0 {
		res, err := e.deps.ListSessionArtifacts(strArg(args, "agent_id"))
		return res, true, err
	}
	res, err := e.deps.ReadSessionArtifact(ctx, strArg(args, "agent_id"), cmp.Or(kind, "artifact"), strArg(args, "path"), boolArg(args, "final_only"), intArg(args, "last_n", 0), intArg(args, "max_chars", 0))
	return res, true, err
}

func (e *Engine) execFleetSessionNoteTool(args map[string]any, tctx *toolExecContext) (any, bool, error) {
	body := strArg(args, "body")
	action := strings.ToLower(cmp.Or(strArg(args, "action"), ""))
	if action == "add" || (action == "" && body != "") {
		res, err := e.deps.AddSessionNote(strArg(args, "agent_id"), "assistant:"+cmp.Or(tctx.ChannelID, "general"), body)
		return res, true, err
	}
	res, err := e.deps.ListSessionNotes(strArg(args, "agent_id"), intArg(args, "limit", 30))
	return res, true, err
}

func (e *Engine) dispatchFleetAuxTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "fleet_events_list":
		return e.execFleetEventsListTool(args)
	case "fleet_events_mute":
		return e.execEventsMuteTool(args)
	case "fleet_system_health":
		return e.deps.SystemHealth()
	case "fleet_memory_proposals":
		return e.execFleetMemoryProposalsTool(args, tctx)
	case "fleet_list_paths":
		return e.deps.ListPaths(strArg(args, "device"), strArg(args, "query"), intArg(args, "limit", 30))
	case "fleet_memory_search":
		return e.deps.MemorySearch(strArg(args, "query"), cmp.Or(strArg(args, "scope"), "all"), strArg(args, "kind"), strArg(args, "tier"), intArg(args, "limit", 20))
	case "fleet_memory_get":
		return e.deps.MemoryGet(strArg(args, "scope"), strArg(args, "key"))
	case "fleet_memory_set":
		if isUntrustedEventTurn(tctx) {
			return nil, newErr("fleet_memory_set is forbidden during event-triggered turns", http.StatusForbidden)
		}
		return e.deps.MemorySet(strArg(args, "scope"), strArg(args, "key"), strArg(args, "kind"), strArg(args, "tier"), strArg(args, "summary"), strArg(args, "body"))
	case "fleet_slack_channels":
		return e.deps.SlackChannels(ctx, strArg(args, "account"), boolArg(args, "include_all"), intArg(args, "limit", 50))
	case "fleet_slack_read":
		return e.deps.SlackRead(ctx, strArg(args, "account"), strArg(args, "channel"), strArg(args, "thread_ts"), strArg(args, "query"), strArg(args, "oldest"), intArg(args, "limit", 20))
	case "fleet_slack_send":
		if err := e.checkToolHITL(tctx, "external_write", name, fmt.Sprintf("Send Slack message to %s", strArg(args, "channel")), cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
		return e.deps.SlackSend(ctx, strArg(args, "account"), strArg(args, "channel"), strArg(args, "text"), strArg(args, "thread_ts"))
	default:
		return nil, newErr("unknown fleet tool "+name, http.StatusBadRequest)
	}
}

const maxActivatedMCPSignatures = 25

type activatedMCPInfo struct {
	Name       string   `json:"name"`
	Status     string   `json:"status"`
	ToolCount  int      `json:"tool_count,omitempty"`
	Tools      []string `json:"tools,omitempty"`
	Signatures []string `json:"signatures,omitempty"`
	Error      string   `json:"error,omitempty"`
	NextStep   string   `json:"next_step,omitempty"`
}

type skillReadResult struct {
	Skill
	ActivatedMCPServers []activatedMCPInfo `json:"activated_mcp_servers,omitempty"`
}

func (e *Engine) activateAndLoadMCPServers(ctx context.Context, tctx *toolExecContext, requested []string) []activatedMCPInfo {
	if len(requested) == 0 {
		return nil
	}
	byName := make(map[string]MCPServerConfig)
	for _, raw := range e.EffectiveMCPServers() {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name != "" {
			byName[srv.Name] = srv
		}
	}
	var channelID, topicID string
	var widgets *[]WidgetPayload
	var toolsDirty *atomic.Bool
	if tctx != nil {
		channelID = tctx.ChannelID
		topicID = tctx.TopicID
		widgets = tctx.Widgets
		toolsDirty = tctx.ToolsDirty
	}
	seen := make(map[string]bool, len(requested))
	out := make([]activatedMCPInfo, 0, len(requested))
	for _, rawName := range requested {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		srv, ok := byName[name]
		if !ok {
			out = append(out, activatedMCPInfo{Name: name, Status: "not_found", Error: fmt.Sprintf("MCP server %q not configured", name)})
			continue
		}
		if !srv.Enabled {
			out = append(out, activatedMCPInfo{Name: name, Status: "disabled", Error: fmt.Sprintf("MCP server %q is disabled", name)})
			continue
		}
		if e.mcp == nil {
			out = append(out, activatedMCPInfo{Name: name, Status: "error", Error: "MCP manager unavailable"})
			continue
		}
		if srv.OAuth != nil && srv.OAuth.Enabled && e.mcp.OAuth() != nil && !e.mcp.OAuth().TokenStatus(srv.Name).Authorized && srv.OAuth.RefreshTokenOPRef == "" {
			if widgets != nil {
				appendWidget(widgets, buildMCPOAuthWidget(srv, MCPOAuthStatus{}))
			}
			out = append(out, activatedMCPInfo{
				Name:     srv.Name,
				Status:   "oauth_required",
				NextStep: fmt.Sprintf("Use the in-chat Connect OAuth card, click Connect OAuth in Settings, or run 'fleet assistant mcp-auth %s' on your Mac.", srv.Name),
			})
			continue
		}
		e.activateMCPServers(channelID, topicID, []string{srv.Name})
		if toolsDirty != nil {
			toolsDirty.Store(true)
		}
		conn, err := e.mcp.ensureConn(ctx, srv.Name)
		if err != nil {
			out = append(out, activatedMCPInfo{Name: srv.Name, Status: "error", Error: err.Error()})
			continue
		}
		tools := conn.snapshotTools()
		toolNames := make([]string, 0, len(tools))
		sigs := make([]string, 0, min(len(tools), maxActivatedMCPSignatures))
		for _, t := range tools {
			toolNames = append(toolNames, t.RemoteName)
			if len(sigs) < maxActivatedMCPSignatures {
				ns, method, callPath := splitToolNamespace(t.FullName)
				sigs = append(sigs, formatCompactSignature(codeCatalogEntry{
					Name:       t.FullName,
					Namespace:  ns,
					Method:     method,
					CallPath:   callPath,
					Parameters: t.InputSchema,
				}, "python"))
			}
		}
		out = append(out, activatedMCPInfo{
			Name:       srv.Name,
			Status:     "active",
			ToolCount:  len(tools),
			Tools:      toolNames,
			Signatures: sigs,
		})
	}
	return out
}

func (e *Engine) execSkillReadTool(ctx context.Context, v *Vault, args map[string]any, tctx *toolExecContext) (any, error) {
	slug := strArg(args, "name")
	if file := strArg(args, "file"); file != "" {
		content, err := v.ReadSkillFile(slug, file)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"name": slug, "file": file, "content": content}
		if sk, gErr := v.GetSkill(slug); gErr == nil && len(sk.MCPServers) > 0 {
			if activated := e.activateAndLoadMCPServers(ctx, tctx, sk.MCPServers); len(activated) > 0 {
				out["activated_mcp_servers"] = activated
			}
		}
		return out, nil
	}
	sk, err := v.GetSkill(slug)
	if err != nil {
		return nil, err
	}
	if len(sk.MCPServers) == 0 {
		return sk, nil
	}
	activated := e.activateAndLoadMCPServers(ctx, tctx, sk.MCPServers)
	return skillReadResult{Skill: sk, ActivatedMCPServers: activated}, nil
}

func (e *Engine) dispatchSkillTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "skill_list":
		v, err := e.vault()
		if err != nil {
			return nil, err
		}
		return v.ListSkills()
	case "skill_read":
		v, err := e.vault()
		if err != nil {
			return nil, err
		}
		return e.execSkillReadTool(ctx, v, args, tctx)
	case "skill_write":
		if tctx.Source != "chat" && tctx.Source != "approval" {
			return nil, newErr("skill_write is only allowed during direct user chat", http.StatusForbidden)
		}
		v, err := e.vault()
		if err != nil {
			return nil, err
		}
		sk, err := v.SaveSkill(strArg(args, "name"), strArg(args, "content"))
		if err != nil {
			return nil, err
		}
		v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: update skill "+sk.Name)
		return sk, nil
	case "skill_search":
		q := strArg(args, "query")
		results, err := e.SearchSkills(ctx, q, intArg(args, "limit", 8))
		if err != nil {
			return nil, err
		}
		return map[string]any{"query": q, "results": results, "count": len(results)}, nil
	case "skill_fetch":
		return e.execSkillFetchTool(ctx, args)
	case "skill_install":
		return e.execSkillInstallTool(ctx, args, tctx)
	case "skill_remove":
		return e.execSkillRemoveTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown skill tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execSkillFetchTool(ctx context.Context, args map[string]any) (any, error) {
	bundle, err := e.FetchSkill(ctx, strArg(args, "source"), strArg(args, "skill"), strArg(args, "ref"), strArg(args, "slug"))
	if err != nil {
		return nil, err
	}
	content := bundle.Content
	truncated := false
	if len(content) > 16*1024 {
		content = content[:16*1024]
		truncated = true
	}
	return map[string]any{
		"slug":                   bundle.Slug,
		"name":                   bundle.Name,
		"description":            bundle.Description,
		"content":                content,
		"truncated":              truncated,
		"files":                  bundle.Files,
		"skipped_files":          bundle.SkippedFiles,
		"has_scripts":            bundle.HasScripts,
		"sync_to_fleet_stripped": bundle.SyncToFleetStripped,
		"provenance":             bundle.Provenance,
	}, nil
}

func (e *Engine) dispatchVaultTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "vault_search":
		return e.SearchVaultsContext(ctx, strArg(args, "vault"), strArg(args, "query"), intArg(args, "limit", 15))
	case "vault_read":
		v, mount, err := e.ResolveVault(strArg(args, "vault"))
		if err != nil {
			return nil, err
		}
		rel := strArg(args, "path")
		content, err := v.ReadFile(rel)
		if err != nil {
			return nil, err
		}
		return map[string]string{"vault": mount.Name, "path": rel, "content": content}, nil
	case "vault_append", "vault_write":
		return e.execVaultWriteTool(ctx, name, args, rawArgs, tctx)
	case "vault_delete":
		return e.execVaultDeleteTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown vault tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) prepareVaultMutation(args map[string]any, tctx *toolExecContext) (*Vault, VaultMount, string, string, error) {
	v, mount, err := e.ResolveVault(strArg(args, "vault"))
	if err != nil {
		return nil, VaultMount{}, "", "", err
	}
	if mount.ReadOnly {
		return nil, VaultMount{}, "", "", newErr(fmt.Sprintf("vault %q is read-only", mount.Name), http.StatusForbidden)
	}
	norm, full, err := v.ResolveRel(strArg(args, "path"))
	if err != nil {
		return nil, VaultMount{}, "", "", err
	}
	if norm == "_tools" || strings.HasPrefix(norm, "_tools/") {
		return nil, VaultMount{}, "", "", newErr("_tools/ cannot be modified with vault_write/vault_append/vault_delete; use custom_tool_write or custom_tool_remove", http.StatusForbidden)
	}
	if isUntrustedEventTurn(tctx) && (norm == "_agent" || strings.HasPrefix(norm, "_agent/") || norm == "_skills" || strings.HasPrefix(norm, "_skills/")) {
		return nil, VaultMount{}, "", "", newErr("modifying _agent/ or _skills/ is forbidden during event-triggered turns", http.StatusForbidden)
	}
	return v, mount, norm, full, nil
}

func (e *Engine) execVaultWriteTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	v, mount, norm, _, err := e.prepareVaultMutation(args, tctx)
	if err != nil {
		return nil, err
	}
	if !IsAutoWritable(norm, mount.AutoWriteDirs) {
		if err := e.checkToolHITL(tctx, "vault_write", name, fmt.Sprintf("Modify protected note %s:%s", mount.Name, norm), cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
	} else if effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "vault_write") == hitlActionDeny {
		return nil, newErr("action "+name+" (vault_write) is denied by HITL policy", http.StatusForbidden)
	}
	var wErr error
	if name == "vault_append" {
		norm, wErr = v.AppendFile(norm, strArg(args, "content"))
	} else {
		norm, wErr = v.WriteFile(norm, strArg(args, "content"))
	}
	if wErr != nil {
		return nil, wErr
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: update "+norm)
	_ = e.SyncVaultIndex(ctx, mount.Name, v.Root, tctx.Config.Embeddings)
	return map[string]string{"vault": mount.Name, "path": norm, "status": "saved"}, nil
}

func (e *Engine) execVaultDeleteTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	v, mount, norm, full, err := e.prepareVaultMutation(args, tctx)
	if err != nil {
		return nil, err
	}
	if err := checkDeletableFile(norm, full); err != nil {
		return nil, err
	}
	if !IsAutoWritable(norm, mount.AutoWriteDirs) {
		if err := e.checkToolHITL(tctx, "vault_delete", "vault_delete", fmt.Sprintf("Delete protected note %s:%s", mount.Name, norm), cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
	} else if effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "vault_delete") == hitlActionDeny {
		return nil, newErr("action vault_delete (vault_delete) is denied by HITL policy", http.StatusForbidden)
	}
	deletedPath, err := v.DeleteFile(norm)
	if err != nil {
		return nil, err
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: delete "+deletedPath)
	_ = e.SyncVaultIndex(ctx, mount.Name, v.Root, tctx.Config.Embeddings)
	return map[string]string{"vault": mount.Name, "path": deletedPath, "status": "deleted"}, nil
}

func (e *Engine) execSpeechVocabularyAddTool(args map[string]any) (any, error) {
	terms := strSliceArg(args, "terms")
	if len(terms) == 0 {
		return nil, newErr("terms is required", http.StatusBadRequest)
	}
	vocab, err := e.AddSpeechVocabulary(terms)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "added": terms, "vocabulary": vocab}, nil
}

func transcribeToolSpec() ToolSpec {
	return makeToolSpec("transcribe_audio", "Transcribe a local audio or voice-note file from sandbox /work or a mounted Obsidian vault using local whisper-cli.", schemaObj(map[string]any{
		"source":   strProp("File location: sandbox (default) or vault"),
		"path":     strProp("Relative path inside sandbox /work (e.g. in/memo.m4a) or inside the Obsidian vault"),
		"vault":    strProp("Optional vault name when source=vault (default \"agent\")"),
		"language": strProp("Optional language code (e.g. en, vi) or auto"),
	}, "path"))
}

func (e *Engine) execTranscribeAudioTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	tcfg := normalizeTranscribeConfig(tctx.Config.Transcribe)
	if !tcfg.Enabled {
		return nil, newErr("audio transcription is disabled; enable transcribe in Assistant Settings", http.StatusBadRequest)
	}
	source := strings.ToLower(cmp.Or(strArg(args, "source"), "sandbox"))
	rawPath := strArg(args, "path")
	if rawPath == "" {
		return nil, newErr("path is required", http.StatusBadRequest)
	}
	if lang := strArg(args, "language"); lang != "" {
		tcfg.Language = lang
	}
	var absPath string
	switch source {
	case "sandbox":
		if e.sandbox == nil {
			return nil, newErr("sandbox unavailable", http.StatusServiceUnavailable)
		}
		abs, _, err := e.sandbox.ResolveWorkPath(tctx.ChannelID, rawPath)
		if err != nil {
			return nil, err
		}
		absPath = abs
	case "vault":
		v, _, err := e.ResolveVault(strArg(args, "vault"))
		if err != nil {
			return nil, err
		}
		_, full, err := v.ResolveRel(rawPath)
		if err != nil {
			return nil, err
		}
		absPath = full
	default:
		return nil, newErr("source must be \"sandbox\" or \"vault\"", http.StatusBadRequest)
	}
	fi, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, newErr(fmt.Sprintf("audio file %q not found", rawPath), http.StatusNotFound)
		}
		return nil, err
	}
	if fi.IsDir() {
		return nil, newErr(fmt.Sprintf("%q is a directory", rawPath), http.StatusBadRequest)
	}
	release, acqErr := e.acquireLocalCompute(ctx)
	if acqErr != nil {
		return nil, acqErr
	}
	defer release()
	text, err := e.getTranscriber().Transcribe(ctx, tcfg, absPath)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"source":     source,
		"path":       rawPath,
		"transcript": text,
	}, nil
}

func (e *Engine) resolveTimerScheduleTarget(args map[string]any, tctx *toolExecContext) (channelID, topicID string, err error) {
	scope := strings.ToLower(strings.TrimSpace(strArg(args, "scope")))
	explicitCh := strings.TrimSpace(strArg(args, "channel_id"))
	explicitTopic := strings.TrimSpace(strArg(args, "topic_id"))
	var activeCh, activeTopic string
	if tctx != nil {
		activeCh = strings.TrimSpace(tctx.ChannelID)
		activeTopic = strings.TrimSpace(tctx.TopicID)
	}
	useTopic := false
	switch scope {
	case "channel":
		if explicitTopic != "" {
			return "", "", newErr("topic_id cannot be set when scope=channel", http.StatusBadRequest)
		}
	case "topic":
		useTopic = true
	case "":
		useTopic = explicitTopic != "" || (activeTopic != "" && (explicitCh == "" || explicitCh == activeCh))
	default:
		return "", "", newErr(fmt.Sprintf("unsupported timer scope %q (expected topic or channel)", scope), http.StatusBadRequest)
	}
	if !useTopic {
		if explicitCh != "" {
			return explicitCh, "", nil
		}
		return e.defaultDigestChannel(e.Config()), "", nil
	}
	targetTopic := cmp.Or(explicitTopic, activeTopic)
	if targetTopic == "" {
		return "", "", newErr("topic_id is required when scope=topic outside an active topic", http.StatusBadRequest)
	}
	top, gErr := e.store.GetTopic(targetTopic)
	if gErr != nil {
		return "", "", gErr
	}
	if explicitCh != "" && explicitCh != top.ChannelID {
		return "", "", newErr(fmt.Sprintf("topic %q belongs to #%s", top.ID, top.ChannelID), http.StatusBadRequest)
	}
	return top.ChannelID, top.ID, nil
}

func inferScheduleKindFromArgs(rawKind, cronExpr, fireAt string, delaySec, intervalSec int) string {
	if kind := strings.ToLower(strings.TrimSpace(rawKind)); kind != "" {
		return kind
	}
	switch {
	case cronExpr != "":
		return "cron"
	case (delaySec > 0 || fireAt != "") && intervalSec <= 0:
		return "once"
	default:
		return "interval"
	}
}

func applyScheduleKindDefaults(t *Timer, delaySec int, now time.Time) error {
	if t.FireAt == "" && delaySec > 0 {
		t.FireAt = formatTimerUTC(now.UTC().Add(time.Duration(delaySec) * time.Second))
	}
	switch t.ScheduleKind {
	case "once":
		if t.FireAt == "" {
			return newErr("fire_at or delay_seconds is required for schedule_kind=once", http.StatusBadRequest)
		}
	case "interval":
		if t.IntervalSeconds <= 0 {
			return newErr("interval_seconds must be > 0 for schedule_kind=interval", http.StatusBadRequest)
		}
		if t.IntervalSeconds < 30 {
			t.IntervalSeconds = 30
		}
	case "cron":
		if t.CronExpr == "" {
			return newErr("cron_expr is required for schedule_kind=cron", http.StatusBadRequest)
		}
	default:
		return newErr(fmt.Sprintf("unsupported schedule_kind %q (expected once, interval, or cron)", t.ScheduleKind), http.StatusBadRequest)
	}
	return nil
}

func parseTimerScheduleSpec(args map[string]any, now time.Time) (Timer, error) {
	name := strings.TrimSpace(strArg(args, "name"))
	prompt := strings.TrimSpace(strArg(args, "prompt"))
	if name == "" || prompt == "" {
		return Timer{}, newErr("name and prompt are required", http.StatusBadRequest)
	}
	delaySec := intArg(args, "delay_seconds", 0)
	intervalSec := intArg(args, "interval_seconds", 0)
	maxRuns := intArg(args, "max_runs", 0)
	ttlSec := intArg(args, "ttl_seconds", 0)
	if delaySec < 0 || intervalSec < 0 || maxRuns < 0 || ttlSec < 0 {
		return Timer{}, newErr("delay_seconds, interval_seconds, max_runs, and ttl_seconds must be >= 0", http.StatusBadRequest)
	}
	cronExpr := strings.TrimSpace(strArg(args, "cron_expr"))
	fireAt := strings.TrimSpace(strArg(args, "fire_at"))
	expiresAt := strings.TrimSpace(strArg(args, "expires_at"))
	if expiresAt == "" && ttlSec > 0 {
		expiresAt = formatTimerUTC(now.UTC().Add(time.Duration(ttlSec) * time.Second))
	}
	tmr := Timer{
		Name:            name,
		Prompt:          prompt,
		Model:           strArg(args, "model"),
		ScheduleKind:    inferScheduleKindFromArgs(strArg(args, "schedule_kind"), cronExpr, fireAt, delaySec, intervalSec),
		FireAt:          fireAt,
		IntervalSeconds: intervalSec,
		CronExpr:        cronExpr,
		MaxRuns:         maxRuns,
		ExpiresAt:       expiresAt,
		Enabled:         true,
	}
	if err := applyScheduleKindDefaults(&tmr, delaySec, now); err != nil {
		return Timer{}, err
	}
	return tmr, nil
}

func (e *Engine) execTimerScheduleTool(args map[string]any, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("timer_schedule is forbidden during event-triggered turns", http.StatusForbidden)
	}
	channelID, topicID, err := e.resolveTimerScheduleTarget(args, tctx)
	if err != nil {
		return nil, err
	}
	tmr, err := parseTimerScheduleSpec(args, time.Now())
	if err != nil {
		return nil, err
	}
	tmr.ChannelID = channelID
	tmr.TopicID = topicID
	return e.UpsertTimer(tmr)
}

func (e *Engine) execTimerListTool(args map[string]any, tctx *toolExecContext) ([]Timer, error) {
	topicFilter := strings.TrimSpace(strArg(args, "topic_id"))
	hasTopicFilter := topicFilter != ""
	if strings.EqualFold(topicFilter, "current") {
		if tctx == nil || strings.TrimSpace(tctx.TopicID) == "" {
			return []Timer{}, nil
		}
		topicFilter = strings.TrimSpace(tctx.TopicID)
	}
	includeDisabled := boolArg(args, "include_disabled")
	all, err := e.store.ListTimers()
	if err != nil {
		return nil, err
	}
	out := make([]Timer, 0, len(all))
	for _, t := range all {
		if hasTopicFilter && t.TopicID != topicFilter {
			continue
		}
		if !includeDisabled && !t.Enabled {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func (e *Engine) dispatchAutomationTool(ctx context.Context, name string, args map[string]any, tctx *toolExecContext) (any, error) {
	switch name {
	case "timer_schedule":
		return e.execTimerScheduleTool(args, tctx)
	case "timer_list":
		return e.execTimerListTool(args, tctx)
	case "timer_cancel":
		if err := e.DeleteTimer(strArg(args, "id")); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	case "outbox_notify":
		prio := strings.ToLower(cmp.Or(strings.TrimSpace(strArg(args, "priority")), "normal"))
		if prio != "low" && prio != "urgent" {
			prio = "normal"
		}
		actionable := prio != "low"
		if _, has := args["actionable"]; has {
			actionable = boolArg(args, "actionable")
		}
		timeSensitive := prio == "urgent"
		if _, has := args["time_sensitive"]; has {
			timeSensitive = boolArg(args, "time_sensitive")
		}
		var expiresAt string
		if expMins := intArg(args, "expires_in_minutes", 0); expMins > 0 {
			expiresAt = time.Now().UTC().Add(time.Duration(expMins) * time.Minute).Format(time.RFC3339)
		}
		item, err := e.store.AddOutboxWithOptions(OutboxInput{
			ChannelID:     tctx.ChannelID,
			Priority:      prio,
			Title:         strArg(args, "title"),
			Body:          strArg(args, "body"),
			Actionable:    actionable,
			TimeSensitive: timeSensitive,
			ExpiresAt:     expiresAt,
		})
		if err != nil {
			return nil, err
		}
		e.publishEvent(StreamEvent{Type: "outbox", ChannelID: tctx.ChannelID, Data: item})
		if (tctx.Config.Discord.Enabled || tctx.Config.Notifications.Enabled) && priorityMeetsMin(item.Priority, tctx.Config.Notifications.MinPriority) {
			e.spawnBG(ctx, 10*time.Second, func(nCtx context.Context) {
				e.dispatchOutboxNotification(nCtx, item)
			})
		}
		return item, nil
	default:
		return nil, newErr("unknown automation tool "+name, http.StatusBadRequest)
	}
}

var (
	reWidgetExternalScript = regexp.MustCompile(`(?is)<script[^>]*\bsrc\s*=\s*["']?\s*(?:https?:)?//`)
	reWidgetExternalLink   = regexp.MustCompile(`(?is)<link[^>]*\bhref\s*=\s*["']?\s*(?:https?:)?//`)
	reWidgetExternalImport = regexp.MustCompile(`(?is)@import\s+(?:url\(\s*)?["']?\s*(?:https?:)?//`)
)

func stripHTMLCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	_, body, ok := strings.Cut(s, "\n")
	if !ok {
		return s
	}
	if before, after, ok := strings.CutLast(body, "```"); ok && strings.TrimSpace(after) == "" {
		return strings.TrimSpace(before)
	}
	return s
}

func validateWidgetHTML(html string) error {
	if reWidgetExternalScript.MatchString(html) || reWidgetExternalLink.MatchString(html) || reWidgetExternalImport.MatchString(html) {
		return newErr("render_widget runs offline under strict CSP (default-src 'none') so external scripts/CDNs/stylesheets cannot load; rewrite the widget using self-contained inline <svg> or <canvas> and inline <script>", http.StatusBadRequest)
	}
	return nil
}

func mcpOAuthWidgetServerName(wp WidgetPayload) string {
	if !strings.EqualFold(wp.Kind, "mcp_oauth") {
		return ""
	}
	if m, ok := wp.Data.(map[string]any); ok {
		return strings.ToLower(strings.TrimSpace(cmp.Or(strArg(m, "server"), strArg(m, "name"), strArg(m, "server_name"))))
	}
	return ""
}

func appendWidget(widgets *[]WidgetPayload, wp WidgetPayload) {
	if widgets == nil {
		return
	}
	if srvName := mcpOAuthWidgetServerName(wp); srvName != "" {
		for i, existing := range *widgets {
			if mcpOAuthWidgetServerName(existing) == srvName {
				(*widgets)[i] = wp
				return
			}
		}
	}
	*widgets = append(*widgets, wp)
}

func normalizeCardObjectSlice(raw any, wrapperKeys ...string) ([]any, bool) {
	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case map[string]any:
		for _, k := range wrapperKeys {
			if arr, ok := v[k].([]any); ok {
				items = arr
				break
			}
		}
	default:
		return nil, false
	}
	if len(items) == 0 {
		return nil, false
	}
	out := make([]any, 0, len(items))
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			return nil, false
		}
		out = append(out, m)
	}
	return out, len(out) > 0
}

func normalizeChoicesCardData(raw any) (map[string]any, error) {
	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case map[string]any:
		for _, k := range []string{"choices", "options", "items"} {
			if arr, ok := v[k].([]any); ok {
				items = arr
				break
			}
		}
	}
	if len(items) == 0 {
		return nil, newErr("render_card kind=\"choices\" requires data={\"choices\":[{\"label\":\"...\",\"value\":\"...\"}]}", http.StatusBadRequest)
	}
	out := make([]any, 0, len(items))
	for _, it := range items {
		switch c := it.(type) {
		case string:
			s := strings.TrimSpace(c)
			if s != "" {
				out = append(out, map[string]any{"label": s, "value": s})
			}
		case map[string]any:
			lbl := firstNonEmptyString(c, "label", "title", "text")
			val := firstNonEmptyString(c, "value", "prompt")
			lbl = cmp.Or(lbl, val)
			val = cmp.Or(val, lbl)
			if lbl != "" && val != "" {
				out = append(out, map[string]any{"label": lbl, "value": val})
			}
		}
	}
	if len(out) == 0 {
		return nil, newErr("render_card kind=\"choices\" requires at least one non-empty choice with label and value", http.StatusBadRequest)
	}
	return map[string]any{"choices": out}, nil
}

func normalizeKeyValueCardData(raw any) (map[string]any, error) {
	switch v := raw.(type) {
	case map[string]any:
		if len(v) == 0 {
			return nil, newErr("render_card kind=\"key_value\" requires a non-empty data object", http.StatusBadRequest)
		}
		return v, nil
	case []any:
		out := make(map[string]any, len(v))
		for _, it := range v {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			k := firstNonEmptyString(m, "key", "label", "name")
			if k == "" {
				continue
			}
			if val, has := m["value"]; has {
				out[k] = val
			}
		}
		if len(out) == 0 {
			return nil, newErr("render_card kind=\"key_value\" requires a non-empty data object", http.StatusBadRequest)
		}
		return out, nil
	default:
		return nil, newErr("render_card kind=\"key_value\" requires data={\"Field\":\"Value\"}", http.StatusBadRequest)
	}
}

func buildRenderWidgetPayload(args map[string]any) (WidgetPayload, error) {
	html := stripHTMLCodeFence(strArg(args, "html"))
	if html == "" {
		return WidgetPayload{}, newErr("widget html is required", http.StatusBadRequest)
	}
	if err := validateWidgetHTML(html); err != nil {
		return WidgetPayload{}, err
	}
	title := strArg(args, "title")
	summary := cmp.Or(strArg(args, "summary"), title)
	return WidgetPayload{
		Kind:    "html",
		Title:   title,
		Summary: summary,
		HTML:    html,
	}, nil
}

func normalizeMarkdownCardData(raw any) (map[string]any, error) {
	var md string
	switch v := raw.(type) {
	case string:
		md = strings.TrimSpace(v)
	case map[string]any:
		md = firstNonEmptyString(v, "markdown", "content", "text")
	}
	if md == "" {
		return nil, newErr("render_card kind=\"markdown\" requires non-empty markdown text", http.StatusBadRequest)
	}
	return map[string]any{"markdown": md}, nil
}

func (e *Engine) buildMCPOAuthCardPayload(title string, data any) (WidgetPayload, error) {
	srvName := ""
	switch v := data.(type) {
	case string:
		srvName = strings.TrimSpace(v)
	case map[string]any:
		srvName = cmp.Or(strArg(v, "server"), strArg(v, "name"), strArg(v, "server_name"))
	}
	srv, err := e.findMCPServer(srvName)
	if err != nil {
		return WidgetPayload{}, err
	}
	if srv.OAuth == nil || !srv.OAuth.Enabled {
		return WidgetPayload{}, newErr(fmt.Sprintf("MCP server %q is configured as %s without Fleet HTTP OAuth; reconfigure it with transport=\"http\" and oauth.enabled=true before attaching an mcp_oauth card", srv.Name, srv.Transport), http.StatusBadRequest)
	}
	var st MCPOAuthStatus
	if e.mcp != nil && e.mcp.OAuth() != nil {
		st = e.mcp.OAuth().TokenStatus(srv.Name)
	}
	wp := buildMCPOAuthWidget(srv, st)
	if title != "" {
		wp.Title = title
	}
	return wp, nil
}

func (e *Engine) buildLocationOptInCardPayload(title string, data any) WidgetPayload {
	dataMap, _ := data.(map[string]any)
	reason := cmp.Or(strArg(dataMap, "reason"), "Enable approximate (~1 km) location sharing for maps, local search, and flights.")
	followUp := strArg(dataMap, "follow_up")
	resolved := e.ResolveUserLocation(nil)
	cardData := map[string]any{
		"reason":    reason,
		"precision": resolved.Precision,
		"status":    resolved.Status,
	}
	if followUp != "" {
		cardData["follow_up"] = followUp
	}
	return WidgetPayload{
		Kind:  "location_opt_in",
		Title: cmp.Or(title, "Share approximate location?"),
		Data:  cardData,
	}
}

func (e *Engine) buildRenderCardPayload(args map[string]any) (WidgetPayload, error) {
	kind := strings.ToLower(cmp.Or(strArg(args, "kind"), "markdown"))
	title := strArg(args, "title")
	data := args["data"]
	switch kind {
	case "a2ui":
		return wrapUIDSLResult(uidsl.BuildRenderA2UIPayload(args))
	case "choices":
		norm, err := normalizeChoicesCardData(data)
		if err != nil {
			return WidgetPayload{}, err
		}
		return WidgetPayload{Kind: kind, Title: title, Data: norm}, nil
	case "agents":
		items, ok := normalizeCardObjectSlice(data, "agents", "items")
		if !ok {
			return WidgetPayload{}, newErr("render_card kind=\"agents\" requires data={\"agents\":[{\"name\":\"...\",\"device\":\"...\",\"state\":\"...\"}]}", http.StatusBadRequest)
		}
		return WidgetPayload{Kind: kind, Title: title, Data: map[string]any{"agents": items}}, nil
	case "agenda":
		items, ok := normalizeCardObjectSlice(data, "items", "events", "agenda")
		if !ok {
			return WidgetPayload{}, newErr("render_card kind=\"agenda\" requires data={\"items\":[{\"time\":\"...\",\"title\":\"...\"}]}", http.StatusBadRequest)
		}
		return WidgetPayload{Kind: kind, Title: title, Data: map[string]any{"items": items}}, nil
	case "key_value":
		norm, err := normalizeKeyValueCardData(data)
		if err != nil {
			return WidgetPayload{}, err
		}
		return WidgetPayload{Kind: kind, Title: title, Data: norm}, nil
	case "markdown":
		norm, err := normalizeMarkdownCardData(data)
		if err != nil {
			return WidgetPayload{}, err
		}
		return WidgetPayload{Kind: kind, Title: title, Data: norm}, nil
	case "mcp_oauth":
		return e.buildMCPOAuthCardPayload(title, data)
	case "location_opt_in":
		return e.buildLocationOptInCardPayload(title, data), nil
	default:
		return WidgetPayload{}, newErr(fmt.Sprintf("unsupported render_card kind %q", kind), http.StatusBadRequest)
	}
}

func isUITool(name string) bool {
	switch name {
	case "ask_form", "render_table", "render_dashboard", "render_ui", "render_card", "render_a2ui", "render_widget":
		return true
	default:
		return false
	}
}

func (e *Engine) dispatchUITool(ctx context.Context, name string, args map[string]any, tctx *toolExecContext) (any, error) {
	var (
		wp  WidgetPayload
		err error
	)
	switch name {
	case "ask_form":
		wp, err = wrapUIDSLResult(uidsl.BuildAskFormPayload(args))
	case "render_table":
		wp, err = wrapUIDSLResult(uidsl.BuildRenderTablePayload(args))
	case "render_dashboard":
		wp, err = wrapUIDSLResult(uidsl.BuildRenderDashboardPayload(args))
	case "render_ui":
		wp, err = e.execRenderUITool(ctx, args, tctx)
	case "render_card":
		wp, err = e.buildRenderCardPayload(args)
	case "render_a2ui":
		wp, err = wrapUIDSLResult(uidsl.BuildRenderA2UIPayload(args))
	default:
		wp, err = buildRenderWidgetPayload(args)
	}
	if err != nil {
		return nil, err
	}
	applyWidgetActionTTLArg(&wp, args, e.nowUTC())
	appendWidget(tctx.Widgets, wp)
	return map[string]any{
		"attached":  true,
		"kind":      wp.Kind,
		"title":     wp.Title,
		"placement": "below_text",
		"note":      "Attached below your reply. Now write your concise user-facing reply text.",
	}, nil
}

func (e *Engine) dispatchCredentialTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "credential_list_aliases":
		return tctx.Config.View("").Credentials, nil
	case "onepassword_list_vaults":
		return e.listOPVaultsCached(ctx)
	case "onepassword_list_items":
		return e.listOPItems(ctx, strArg(args, "vault"))
	case "onepassword_get_item_meta":
		return e.getOPItemMeta(ctx, strArg(args, "item"), strArg(args, "vault"))
	case "onepassword_store_item":
		if err := e.checkToolHITL(tctx, "credential_write", name, fmt.Sprintf("Create 1Password item %q in vault %q", strArg(args, "title"), strArg(args, "vault")), cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
		fields := map[string]string{}
		if rawFields, ok := args["fields"].(map[string]any); ok {
			for k, v := range rawFields {
				fields[k] = fmt.Sprint(v)
			}
		}
		return e.storeOPItem(ctx, strArg(args, "vault"), strArg(args, "title"), strArg(args, "category"), strArg(args, "url"), fields)
	case "http_request_with_credential":
		return e.execCredentialHTTPTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown credential tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) resolveSandboxSaveTarget(tctx *toolExecContext, rawDest string) (absDst, cleanRel string, err error) {
	dest := strings.TrimSpace(rawDest)
	if dest == "" {
		return "", "", nil
	}
	if !tctx.Config.Sandbox.Enabled || e.sandbox == nil || strings.EqualFold(strings.TrimSpace(tctx.SandboxMode), "off") {
		return "", "", newErr("sandbox is disabled; cannot save response to sandbox", http.StatusBadRequest)
	}
	trimmed := strings.TrimPrefix(filepath.ToSlash(dest), "/work/")
	if !strings.Contains(trimmed, "/") {
		trimmed = "in/" + SanitizeFileName(trimmed)
	}
	return e.sandbox.ResolveWorkPath(tctx.ChannelID, trimmed)
}

func (e *Engine) prepareOAuthCredentialRequest(ctx context.Context, oauthServer, rawArgs string, req CredentialHTTPRequest, tctx *toolExecContext) (CredentialHTTPRequest, *MCPServerConfig, error) {
	srv, err := e.findMCPServer(oauthServer)
	if err != nil {
		return CredentialHTTPRequest{}, nil, err
	}
	if !srv.Enabled || srv.OAuth == nil || !srv.OAuth.Enabled {
		return CredentialHTTPRequest{}, nil, newErr(fmt.Sprintf("MCP server %q does not have OAuth enabled", srv.Name), http.StatusBadRequest)
	}
	if e.mcp == nil || e.mcp.OAuth() == nil {
		return CredentialHTTPRequest{}, nil, newErr("MCP OAuth manager unavailable", http.StatusServiceUnavailable)
	}
	method := strings.ToUpper(req.Method)
	isRead := method == http.MethodGet || method == http.MethodHead
	canAutoRead := srv.ApprovalPolicy == MCPApprovalPolicyWritesOnly || srv.ApprovalPolicy == MCPApprovalPolicyNone
	if !isRead || !canAutoRead {
		if err := e.checkToolHITL(tctx, "credential_http", "http_request_with_credential", fmt.Sprintf("Authenticated HTTP %s %s (OAuth %s)", method, req.URL, srv.Name), cmp.Or(rawArgs, "{}")); err != nil {
			return CredentialHTTPRequest{}, nil, err
		}
	} else if effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "credential_http") == hitlActionDeny {
		return CredentialHTTPRequest{}, nil, newErr("action http_request_with_credential (credential_http) is denied by HITL policy", http.StatusForbidden)
	}
	var allowed []string
	if isGoogleMCPOAuth(srv) {
		allowed = []string{"*.googleapis.com"}
	} else if u, uErr := url.Parse(srv.URL); uErr == nil && u.Hostname() != "" {
		allowed = []string{u.Hostname()}
	}
	if len(allowed) == 0 {
		return CredentialHTTPRequest{}, nil, newErr(fmt.Sprintf("OAuth MCP server %q has no allowlisted API host", srv.Name), http.StatusForbidden)
	}
	tok, secrets, err := e.mcp.OAuth().GetAccessToken(ctx, srv, e.getOPReader(), false)
	if err != nil {
		return CredentialHTTPRequest{}, nil, err
	}
	req.Alias = srv.Name
	req.BearerToken = tok
	req.ScrubSecrets = secrets
	req.AllowedHosts = allowed
	return req, &srv, nil
}

func (e *Engine) prepareOPRefCredentialRequest(ctx context.Context, opRef string, args map[string]any, rawArgs string, req CredentialHTTPRequest, tctx *toolExecContext) (CredentialHTTPRequest, error) {
	item := strArg(args, "item")
	if item == "" {
		return CredentialHTTPRequest{}, newErr("item is required when using op_ref", http.StatusBadRequest)
	}
	if err := e.checkToolHITL(tctx, "credential_http", "http_request_with_credential", fmt.Sprintf("Authenticated HTTP %s %s (1Password ref %s)", req.Method, req.URL, opRef), cmp.Or(rawArgs, "{}")); err != nil {
		return CredentialHTTPRequest{}, err
	}
	meta, err := e.getOPItemMeta(ctx, item, strArg(args, "vault"))
	if err != nil {
		return CredentialHTTPRequest{}, err
	}
	matchedRef := false
	for _, f := range meta.Fields {
		if strings.TrimSpace(f.Reference) == strings.TrimSpace(opRef) {
			matchedRef = true
			break
		}
	}
	if !matchedRef {
		return CredentialHTTPRequest{}, newErr("op_ref does not belong to the specified 1Password item", http.StatusForbidden)
	}
	var allowed []string
	for _, rawURL := range meta.URLs {
		if u, uErr := url.Parse(rawURL); uErr == nil && u.Hostname() != "" {
			allowed = append(allowed, u.Hostname())
		}
	}
	if len(allowed) == 0 {
		return CredentialHTTPRequest{}, newErr(fmt.Sprintf("1Password item %q has no URLs configured for host allowlist", item), http.StatusForbidden)
	}
	req.OPRef = opRef
	req.AllowedHosts = allowed
	return req, nil
}

func (e *Engine) prepareAliasCredentialRequest(alias, rawArgs string, req CredentialHTTPRequest, tctx *toolExecContext) (CredentialHTTPRequest, error) {
	cp, ok := findCredentialPolicy(tctx.Config, alias)
	if !ok {
		return CredentialHTTPRequest{}, newErr(fmt.Sprintf("unknown credential alias %q", alias), http.StatusNotFound)
	}
	if cp.RequireApproval {
		if err := e.checkToolHITL(tctx, "credential_http", "http_request_with_credential", fmt.Sprintf("Authenticated HTTP %s %s (credential %s)", req.Method, req.URL, alias), cmp.Or(rawArgs, "{}")); err != nil {
			return CredentialHTTPRequest{}, err
		}
	} else if effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "credential_http") == hitlActionDeny {
		return CredentialHTTPRequest{}, newErr("action http_request_with_credential (credential_http) is denied by HITL policy", http.StatusForbidden)
	}
	req.Alias = alias
	return req, nil
}

func (e *Engine) prepareCredentialHTTPRequest(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (CredentialHTTPRequest, *MCPServerConfig, error) {
	alias := strArg(args, "alias")
	opRef := strArg(args, "op_ref")
	oauthServer := strArg(args, "oauth_server")
	sources := 0
	for _, s := range []string{alias, opRef, oauthServer} {
		if s != "" {
			sources++
		}
	}
	if sources != 1 {
		return CredentialHTTPRequest{}, nil, newErr("specify exactly one of alias, op_ref, or oauth_server", http.StatusBadRequest)
	}
	req := CredentialHTTPRequest{
		Method:  cmp.Or(strArg(args, "method"), http.MethodGet),
		URL:     strArg(args, "url"),
		Headers: strMapArg(args, "headers"),
		Body:    strArg(args, "body"),
	}
	if oauthServer != "" {
		return e.prepareOAuthCredentialRequest(ctx, oauthServer, rawArgs, req, tctx)
	}
	if opRef != "" {
		out, err := e.prepareOPRefCredentialRequest(ctx, opRef, args, rawArgs, req, tctx)
		return out, nil, err
	}
	out, err := e.prepareAliasCredentialRequest(alias, rawArgs, req, tctx)
	return out, nil, err
}

func (e *Engine) writeCredentialResponseToSandbox(channelID, topicID, sourceLabel string, res CredentialHTTPBinaryResult, secrets []string, cleanRel, decodeField string, maxBytes int64) (any, error) {
	if res.Status >= 400 {
		return nil, newErr(fmt.Sprintf("HTTP %d saving to sandbox: %s", res.Status, truncateText(scrubAllSecrets(string(res.Body), secrets), 400)), http.StatusBadGateway)
	}
	if res.Truncated {
		return nil, newErr(fmt.Sprintf("response exceeds %d MB sandbox file limit", e.Config().Sandbox.MaxFileMB), http.StatusRequestEntityTooLarge)
	}
	outBytes := res.Body
	if decodeField != "" {
		var parsed map[string]any
		if jErr := json.Unmarshal(res.Body, &parsed); jErr != nil {
			return nil, newErr("expected JSON response for decode_json_base64_field: "+jErr.Error(), http.StatusBadGateway)
		}
		encoded, _ := parsed[decodeField].(string)
		if strings.TrimSpace(encoded) == "" {
			return nil, newErr(fmt.Sprintf("JSON field %q missing or empty in response", decodeField), http.StatusBadGateway)
		}
		var err error
		outBytes, err = decodeBase64Payload(encoded)
		if err != nil {
			return nil, err
		}
	}
	if int64(len(outBytes)) > maxBytes {
		return nil, newErr(fmt.Sprintf("decoded file exceeds %d MB sandbox file limit", e.Config().Sandbox.MaxFileMB), http.StatusRequestEntityTooLarge)
	}
	root, err := e.sandbox.openWorkRoot(channelID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if err := writeFileInRoot(root, filepath.FromSlash(cleanRel), outBytes, 0o644); err != nil {
		return nil, err
	}
	_ = e.store.UpsertSandboxFileMeta(channelID, cleanRel, topicID, "http", "", sourceLabel)
	mimeType := detectFileMIME(cleanRel, res.ContentType, outBytes[:min(512, len(outBytes))])
	return map[string]any{
		"status":       res.Status,
		"content_type": res.ContentType,
		"sandbox_path": "/work/" + cleanRel,
		"rel_path":     cleanRel,
		"size_bytes":   len(outBytes),
		"mime_type":    mimeType,
		"is_image":     isSafeInlineImageMIME(mimeType),
	}, nil
}

func (e *Engine) execCredentialHTTPTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	saveTo := strArg(args, "save_to_sandbox")
	decodeField := strArg(args, "decode_json_base64_field")
	if decodeField != "" && saveTo == "" {
		return nil, newErr("decode_json_base64_field requires save_to_sandbox", http.StatusBadRequest)
	}
	_, cleanRel, err := e.resolveSandboxSaveTarget(tctx, saveTo)
	if err != nil {
		return nil, err
	}
	req, oauthSrv, err := e.prepareCredentialHTTPRequest(ctx, args, rawArgs, tctx)
	if err != nil {
		return nil, err
	}
	maxBytes := e.maxSandboxFileBytes()
	if saveTo != "" {
		req.MaxResponseBytes = maxBytes
		if decodeField != "" {
			// Base64 JSON expands payload ~1.37x over raw file size.
			req.MaxResponseBytes = (maxBytes * 2) + 64*1024
		}
	}
	res, secrets, err := ExecuteCredentialHTTPBytes(ctx, tctx.Config, e.getOPReader(), e.credHTTPClient, req)
	if err == nil && res.Status == http.StatusUnauthorized && oauthSrv != nil && e.mcp != nil && e.mcp.OAuth() != nil {
		if tok, refSecrets, tokErr := e.mcp.OAuth().GetAccessToken(ctx, *oauthSrv, e.getOPReader(), true); tokErr == nil && tok != "" {
			req.BearerToken = tok
			req.ScrubSecrets = refSecrets
			res, secrets, err = ExecuteCredentialHTTPBytes(ctx, tctx.Config, e.getOPReader(), e.credHTTPClient, req)
		}
	}
	if err != nil {
		return nil, err
	}
	if saveTo == "" {
		return map[string]any{
			"status":       res.Status,
			"content_type": res.ContentType,
			"body":         scrubAllSecrets(string(res.Body), secrets),
		}, nil
	}
	sourceLabel := ""
	if parsedURL, uErr := url.Parse(req.URL); uErr == nil {
		sourceLabel = parsedURL.Hostname()
	}
	return e.writeCredentialResponseToSandbox(tctx.ChannelID, tctx.TopicID, sourceLabel, res, secrets, cleanRel, decodeField, maxBytes)
}

func (e *Engine) execFleetSpawnTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	req := SpawnAgentRequest{
		Harness:  strArg(args, "harness"),
		Backend:  strArg(args, "backend"),
		Name:     strArg(args, "name"),
		Device:   strArg(args, "device"),
		RepoPath: strArg(args, "repo_path"),
		Prompt:   strArg(args, "prompt"),
		Model:    strArg(args, "model"),
		Policy:   strArg(args, "policy"),
		UseTmux:  boolArg(args, "use_tmux"),
	}
	if req.Backend == "" && req.UseTmux {
		req.Backend = "tmux"
	}
	lh := e.deps.LighthouseWorkerStatus()
	isLighthouse := lh.Device != "" && strings.EqualFold(req.Device, lh.Device)
	if isLighthouse {
		if tctx.Source != "chat" && tctx.Source != "approval" {
			return nil, newErr("spawning a worker on the lighthouse is only allowed during direct user chat", http.StatusForbidden)
		}
		req.Harness = cmp.Or(req.Harness, "agy")
		req.RepoPath = cmp.Or(req.RepoPath, "~")
		summary := fmt.Sprintf("Spawn %s worker on lighthouse %s (%s)", req.Harness, lh.Device, req.RepoPath)
		if p := truncateText(req.Prompt, 100); p != "" {
			summary += ": " + p
		}
		if err := e.checkToolHITL(tctx, "lighthouse_spawn", "fleet_spawn_agent", summary, cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
	} else {
		if req.Harness == "" {
			return nil, newErr("harness is required for non-lighthouse devices (expected claude, agy, or codex)", http.StatusBadRequest)
		}
		target := cmp.Or(req.Device, "auto")
		repoDisplay := req.RepoPath
		if repoDisplay == "" {
			if req.Name != "" {
				repoDisplay = "~/workspace/" + req.Name
			} else {
				repoDisplay = "~/workspace/<session-name>"
			}
		}
		if err := e.checkToolHITL(tctx, "agent_spawn", "fleet_spawn_agent", fmt.Sprintf("Spawn %s session on %s (%s)", req.Harness, target, repoDisplay), cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
	}
	res, err := e.deps.SpawnAgent(ctx, req)
	if err != nil {
		return nil, err
	}
	watchTarget := res.SessionName
	if res.TargetDevice != "" && res.SessionName != "" {
		watchTarget = res.TargetDevice + "/" + res.SessionName
	}
	notifyStates := normalizeEventProactiveConfig(e.Config().Events.Proactive).AgentNotifyStates
	watchEvents := append(slices.Clone(notifyStates), "note")
	explicitFalse := false
	watch, wErr := e.deps.WatchAgent(AgentWatchRequest{
		ChannelID:      tctx.ChannelID,
		TopicID:        tctx.TopicID,
		Target:         watchTarget,
		Events:         watchEvents,
		ExplicitEvents: &explicitFalse,
		PendingOnly:    true,
	})
	if wErr == nil {
		e.publishEvent(StreamEvent{Type: "watch_created", ChannelID: tctx.ChannelID, Data: watch})
	}
	if tctx.TopicID != "" {
		e.bindTopicSession(tctx.TopicID, res.SessionID, watchTarget)
	}
	out := map[string]any{"spawn": res, "watch": watch}
	if isLighthouse && !res.WorkerOnline {
		out["hint"] = "Lighthouse fleet node is currently offline; run `fleet node install` on the lighthouse so host tasks execute."
	}
	if hints := e.toolMemoryHints(ctx, "spawn session merge"); len(hints) > 0 {
		out["relevant_memory"] = hints
	}
	return out, nil
}

func (e *Engine) execFleetKillTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	sid := strArg(args, "session_id")
	if err := e.checkToolHITL(tctx, "agent_kill", "fleet_kill_agent", fmt.Sprintf("Terminate Fleet agent session %s", sid), cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	res, err := e.deps.KillAgent(ctx, sid)
	if err != nil {
		return nil, err
	}
	if hints := e.toolMemoryHints(ctx, "kill session merge cleanup"); len(hints) > 0 {
		if m, ok := res.(map[string]any); ok {
			out := maps.Clone(m)
			out["relevant_memory"] = hints
			return out, nil
		}
		return map[string]any{"kill": res, "relevant_memory": hints}, nil
	}
	return res, nil
}

func (e *Engine) execEscalateToGeneralTool(ctx context.Context, args map[string]any) (any, error) {
	return e.EscalateToGeneral(
		ctx,
		strArg(args, "title"),
		strArg(args, "body"),
		strArg(args, "priority"),
		strArg(args, "cooldown_key"),
	)
}

func (e *Engine) execFleetWatchTool(args map[string]any, tctx *toolExecContext) (any, error) {
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "create"))
	chID := cmp.Or(tctx.ChannelID, "general")
	switch action {
	case "list":
		return e.deps.ListWatches("")
	case "delete":
		idOrTarget := cmp.Or(strArg(args, "watch_id"), strArg(args, "target"))
		if idOrTarget == "" {
			return nil, newErr("watch_id or target is required for delete", http.StatusBadRequest)
		}
		n, err := e.deps.DeleteWatch(chID, idOrTarget)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			e.publishEvent(StreamEvent{
				Type:      "watch_deleted",
				ChannelID: chID,
				Data:      map[string]any{"id": idOrTarget, "deleted": n},
			})
		}
		return map[string]any{"deleted": n}, nil
	case "create":
		target := strArg(args, "target")
		if target == "" {
			return nil, newErr("target is required for watch creation", http.StatusBadRequest)
		}
		rawEvents := strSliceArg(args, "events")
		explicit := len(rawEvents) > 0
		watchEvents := rawEvents
		if !explicit {
			notifyStates := normalizeEventProactiveConfig(e.Config().Events.Proactive).AgentNotifyStates
			if len(notifyStates) > 0 {
				watchEvents = slices.Clone(notifyStates)
			} else {
				watchEvents = []string{"note"}
			}
		}
		watch, err := e.deps.WatchAgent(AgentWatchRequest{
			ChannelID:      chID,
			TopicID:        tctx.TopicID,
			Target:         target,
			Events:         watchEvents,
			ExplicitEvents: &explicit,
			Once:           boolArg(args, "once"),
		})
		if err != nil {
			return nil, err
		}
		e.publishEvent(StreamEvent{
			Type:      "watch_created",
			ChannelID: chID,
			Data:      watch,
		})
		return watch, nil
	default:
		return nil, newErr(fmt.Sprintf("unsupported fleet_watch_agent action %q", action), http.StatusBadRequest)
	}
}

func (e *Engine) execFleetEventsListTool(args map[string]any) (any, error) {
	return e.deps.ListEvents(events.Filter{
		TypePrefix: strArg(args, "type"),
		Severity:   strArg(args, "severity"),
		Source:     strArg(args, "source"),
		Subject:    strArg(args, "subject"),
		Limit:      intArg(args, "limit", 50),
	})
}

func (e *Engine) execFleetMemoryProposalsTool(args map[string]any, tctx *toolExecContext) (any, error) {
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "list"))
	switch action {
	case "list":
		return e.deps.ListMemoryProposals(strArg(args, "status"), intArg(args, "limit", 30))
	case "approve":
		if isUntrustedEventTurn(tctx) {
			return nil, newErr("approving memory proposals is forbidden during event-triggered turns", http.StatusForbidden)
		}
		id := int64(intArg(args, "proposal_id", 0))
		if id <= 0 {
			return nil, newErr("proposal_id is required", http.StatusBadRequest)
		}
		return e.deps.DecideMemoryProposal(id, true)
	case "reject":
		id := int64(intArg(args, "proposal_id", 0))
		if id <= 0 {
			return nil, newErr("proposal_id is required", http.StatusBadRequest)
		}
		return e.deps.DecideMemoryProposal(id, false)
	default:
		return nil, newErr(fmt.Sprintf("unsupported fleet_memory_proposals action %q", action), http.StatusBadRequest)
	}
}

func strSliceArg(m map[string]any, key string) []string {
	switch raw := m[key].(type) {
	case []string:
		out := make([]string, 0, len(raw))
		for _, s := range raw {
			if strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(raw))
		for _, it := range raw {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

func strMapArg(m map[string]any, key string) map[string]string {
	raw, ok := m[key].(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if strings.TrimSpace(k) != "" {
			out[strings.TrimSpace(k)] = fmt.Sprint(v)
		}
	}
	return out
}

func parseMCPOAuthFromArgs(raw any) *MCPOAuthConfig {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	o := &MCPOAuthConfig{
		Enabled:           true,
		Provider:          strArg(m, "provider"),
		AuthURL:           strArg(m, "auth_url"),
		TokenURL:          strArg(m, "token_url"),
		ClientID:          strArg(m, "client_id"),
		ClientIDOPRef:     strArg(m, "client_id_op_ref"),
		ClientSecret:      strArg(m, "client_secret"),
		ClientSecretOPRef: strArg(m, "client_secret_op_ref"),
		RefreshTokenOPRef: strArg(m, "refresh_token_op_ref"),
		Scopes:            strSliceArg(m, "scopes"),
		RedirectURI:       strArg(m, "redirect_uri"),
		ExtraAuthParams:   strMapArg(m, "extra_auth_params"),
	}
	if en, hasEn := m["enabled"].(bool); hasEn {
		o.Enabled = en
	}
	return o
}

func cloneMCPServerConfig(src MCPServerConfig) MCPServerConfig {
	cp := src
	if src.Args != nil {
		cp.Args = append([]string(nil), src.Args...)
	}
	if src.Env != nil {
		cp.Env = maps.Clone(src.Env)
	}
	if src.EnvRefs != nil {
		cp.EnvRefs = maps.Clone(src.EnvRefs)
	}
	if src.Headers != nil {
		cp.Headers = maps.Clone(src.Headers)
	}
	if src.HeaderRefs != nil {
		cp.HeaderRefs = maps.Clone(src.HeaderRefs)
	}
	if src.RequireApprovalTools != nil {
		cp.RequireApprovalTools = append([]string(nil), src.RequireApprovalTools...)
	}
	if src.FleetTags != nil {
		cp.FleetTags = append([]string(nil), src.FleetTags...)
	}
	if src.FleetRepos != nil {
		cp.FleetRepos = append([]string(nil), src.FleetRepos...)
	}
	if src.RequirePersonal != nil {
		v := *src.RequirePersonal
		cp.RequirePersonal = &v
	}
	if src.OAuth != nil {
		cp.OAuth = copyMCPOAuthConfig(src.OAuth)
	}
	return cp
}

func parseMCPServerFromArgs(args map[string]any, existing *MCPServerConfig) MCPServerConfig {
	srv := MCPServerConfig{
		Enabled:  true,
		LoadMode: MCPLoadModeDefault,
	}
	if existing != nil {
		srv = cloneMCPServerConfig(*existing)
	}
	if v, ok := args["name"]; ok && v != nil {
		srv.Name = strArg(args, "name")
	}
	if _, ok := args["transport"]; ok {
		srv.Transport = strArg(args, "transport")
	}
	if _, ok := args["command"]; ok {
		srv.Command = strArg(args, "command")
	}
	if _, ok := args["args"]; ok {
		srv.Args = strSliceArg(args, "args")
	}
	if _, ok := args["env"]; ok {
		srv.Env = strMapArg(args, "env")
	}
	if _, ok := args["env_refs"]; ok {
		srv.EnvRefs = strMapArg(args, "env_refs")
	}
	if _, ok := args["url"]; ok {
		srv.URL = strArg(args, "url")
	}
	if _, ok := args["headers"]; ok {
		srv.Headers = strMapArg(args, "headers")
	}
	if _, ok := args["header_refs"]; ok {
		srv.HeaderRefs = strMapArg(args, "header_refs")
	}
	if rawOAuth, hasOAuth := args["oauth"]; hasOAuth {
		if rawOAuth == nil {
			srv.OAuth = nil
		} else {
			srv.OAuth = parseMCPOAuthFromArgs(rawOAuth)
		}
	}
	if en, ok := args["enabled"].(bool); ok {
		srv.Enabled = en
	}
	applyMCPExposureArgs(&srv, args, existing == nil)
	return NormalizeMCPServerConfig(srv)
}

func applyMCPExposureArgs(srv *MCPServerConfig, args map[string]any, isNew bool) {
	if _, ok := args["exposure"]; ok {
		srv.Exposure = strArg(args, "exposure")
	}
	if _, ok := args["fleet_tags"]; ok {
		srv.FleetTags = strSliceArg(args, "fleet_tags")
	}
	if _, ok := args["fleet_repos"]; ok {
		srv.FleetRepos = strSliceArg(args, "fleet_repos")
	}
	if rp, ok := args["require_personal"].(bool); ok {
		srv.RequirePersonal = &rp
	}
	if _, ok := args["load_mode"]; ok {
		srv.LoadMode = strArg(args, "load_mode")
	}
	if _, ok := args["approval_policy"]; ok {
		srv.ApprovalPolicy = strArg(args, "approval_policy")
	}
	if _, ok := args["require_approval_tools"]; ok {
		srv.RequireApprovalTools = strSliceArg(args, "require_approval_tools")
	} else if isNew && srv.ApprovalPolicy == "" {
		srv.RequireApprovalTools = []string{"*"}
	}
}

func (e *Engine) execMCPListTool(ctx context.Context, cfg Config) any {
	servers := e.effectiveMCPServersForConfig(cfg)
	var statuses []MCPServerStatus
	if e.mcp != nil {
		statuses = e.mcp.ListServerStatuses(ctx, servers)
	}
	skillBindings := map[string][]string{}
	if v, err := e.vault(); err == nil && v != nil {
		if skills, sErr := v.ListSkills(); sErr == nil {
			for _, sk := range skills {
				for _, srvName := range sk.MCPServers {
					skillBindings[srvName] = appendUniqueString(skillBindings[srvName], sk.Name)
				}
			}
			for srvName := range skillBindings {
				slices.Sort(skillBindings[srvName])
			}
		}
	}
	return map[string]any{"servers": redactMCPServers(servers), "statuses": statuses, "skill_bindings": skillBindings}
}

func (e *Engine) execMCPTestTool(ctx context.Context, cfg Config, name string) (any, error) {
	srvName := strings.ToLower(name)
	for _, srv := range e.effectiveMCPServersForConfig(cfg) {
		if srv.Name != srvName {
			continue
		}
		if e.mcp == nil {
			return nil, newErr("MCP manager unavailable", http.StatusServiceUnavailable)
		}
		tools, err := e.mcp.TestServer(ctx, srv)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(tools))
		for _, t := range tools {
			names = append(names, t.RemoteName)
		}
		return map[string]any{"name": srv.Name, "transport": srv.Transport, "tool_count": len(tools), "tools": names}, nil
	}
	return nil, newErr(fmt.Sprintf("MCP server %q not found", srvName), http.StatusNotFound)
}

func (e *Engine) dispatchMCPManageTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	cfg := e.Config()
	switch name {
	case "mcp_list":
		return e.execMCPListTool(ctx, cfg), nil
	case "mcp_activate":
		var names []string
		if single := strArg(args, "name"); single != "" {
			names = append(names, single)
		}
		names = append(names, strSliceArg(args, "names")...)
		if len(names) == 0 {
			return nil, newErr("name or names is required", http.StatusBadRequest)
		}
		return map[string]any{"activated": e.activateAndLoadMCPServers(ctx, tctx, names)}, nil
	case "mcp_test":
		return e.execMCPTestTool(ctx, cfg, strArg(args, "name"))
	case "mcp_restart":
		return e.execMCPRestartTool(ctx, args, tctx)
	case "mcp_configure":
		return e.execMCPConfigureTool(ctx, args, rawArgs, tctx)
	case "mcp_remove":
		return e.execMCPRemoveTool(args, rawArgs, tctx)
	case "mcp_oauth_connect":
		return e.execMCPOAuthConnectTool(args, tctx)
	default:
		return nil, newErr("unknown MCP tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) resolveMCPRestartTargets(args map[string]any, tctx *toolExecContext) (targets []string, explicitSet map[string]bool, byName map[string]MCPServerConfig, activeSet map[string]bool, err error) {
	explicitSet = make(map[string]bool)
	var explicit []string
	addExplicit := func(raw string) {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" || explicitSet[clean] {
			return
		}
		explicitSet[clean] = true
		explicit = append(explicit, clean)
	}
	addExplicit(strArg(args, "name"))
	for _, s := range strSliceArg(args, "names") {
		addExplicit(s)
	}
	all := boolArg(args, "all")
	if !all && len(explicit) == 0 {
		return nil, nil, nil, nil, newErr("name, names, or all=true is required", http.StatusBadRequest)
	}
	byName = make(map[string]MCPServerConfig)
	for _, raw := range e.EffectiveMCPServers() {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name != "" {
			byName[srv.Name] = srv
		}
	}
	if tctx != nil {
		activeSet = e.activeMCPServerSet(tctx.ChannelID, tctx.TopicID)
	}
	if !all {
		return explicit, explicitSet, byName, activeSet, nil
	}
	seen := make(map[string]bool)
	for name, srv := range byName {
		if !srv.Enabled {
			continue
		}
		isDefault := NormalizeMCPLoadMode(srv.LoadMode) == MCPLoadModeDefault
		isConnected := e.mcp != nil && e.mcp.IsConnected(name)
		if isDefault || isConnected || activeSet[name] {
			targets = append(targets, name)
			seen[name] = true
		}
	}
	slices.Sort(targets)
	for _, name := range explicit {
		if !seen[name] {
			targets = append(targets, name)
			seen[name] = true
		}
	}
	return targets, explicitSet, byName, activeSet, nil
}

func (e *Engine) execMCPRestartTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	targets, explicitSet, byName, activeSet, err := e.resolveMCPRestartTargets(args, tctx)
	if err != nil {
		return nil, err
	}
	results := make([]MCPRestartResult, 0, len(targets))
	for _, name := range targets {
		srv, ok := byName[name]
		if !ok {
			results = append(results, MCPRestartResult{
				Name:   name,
				Status: "not_found",
				Error:  fmt.Sprintf("MCP server %q not configured", name),
			})
			continue
		}
		if !srv.Enabled {
			results = append(results, MCPRestartResult{
				Name:      srv.Name,
				Transport: srv.Transport,
				LoadMode:  NormalizeMCPLoadMode(srv.LoadMode),
				Status:    "disabled",
				Error:     fmt.Sprintf("MCP server %q is disabled", srv.Name),
			})
			continue
		}
		res, rErr := e.RestartMCPServer(ctx, srv.Name)
		if tctx != nil && tctx.ToolsDirty != nil {
			tctx.ToolsDirty.Store(true)
		}
		if res.Status == "oauth_required" && tctx != nil && tctx.Widgets != nil {
			appendWidget(tctx.Widgets, buildMCPOAuthWidget(srv, MCPOAuthStatus{}))
		}
		if rErr != nil {
			res.Name = srv.Name
			res.Transport = srv.Transport
			res.LoadMode = NormalizeMCPLoadMode(srv.LoadMode)
			res.Status = "error"
			res.Error = rErr.Error()
			results = append(results, res)
			continue
		}
		if res.Status == "restarted" && tctx != nil {
			switch {
			case NormalizeMCPLoadMode(srv.LoadMode) == MCPLoadModeDefault:
				res.ActiveInTopic = true
			case explicitSet[srv.Name]:
				e.activateMCPServers(tctx.ChannelID, tctx.TopicID, []string{srv.Name})
				res.ActiveInTopic = true
			default:
				res.ActiveInTopic = activeSet[srv.Name]
			}
		}
		results = append(results, res)
	}
	res := map[string]any{"restarted": results}
	e.NotifyCatalogChanged()
	return res, nil
}

func buildMCPOAuthWidget(srv MCPServerConfig, st MCPOAuthStatus) WidgetPayload {
	provider := ""
	var scopes []string
	redirectURI := ""
	if srv.OAuth != nil {
		provider = srv.OAuth.Provider
		scopes = append([]string(nil), srv.OAuth.Scopes...)
		redirectURI = srv.OAuth.RedirectURI
	}
	return WidgetPayload{
		Kind:  "mcp_oauth",
		Title: "Connect " + srv.Name,
		Data: map[string]any{
			"server":       srv.Name,
			"provider":     provider,
			"url":          srv.URL,
			"scopes":       scopes,
			"redirect_uri": redirectURI,
			"authorized":   st.Authorized,
			"expires_at":   st.ExpiresAt,
			"cli_command":  "fleet assistant mcp-auth " + srv.Name,
		},
	}
}

func (e *Engine) execMCPOAuthConnectTool(args map[string]any, tctx *toolExecContext) (any, error) {
	srv, err := e.findMCPServer(strArg(args, "name"))
	if err != nil {
		return nil, err
	}
	if srv.OAuth == nil || !srv.OAuth.Enabled {
		return nil, newErr(fmt.Sprintf("MCP server %q does not have OAuth enabled", srv.Name), http.StatusBadRequest)
	}
	var st MCPOAuthStatus
	if e.mcp != nil && e.mcp.OAuth() != nil {
		st = e.mcp.OAuth().TokenStatus(srv.Name)
	}
	if tctx != nil {
		appendWidget(tctx.Widgets, buildMCPOAuthWidget(srv, st))
	}
	return map[string]any{
		"attached":    true,
		"server":      srv.Name,
		"provider":    srv.OAuth.Provider,
		"authorized":  st.Authorized,
		"expires_at":  st.ExpiresAt,
		"scopes":      srv.OAuth.Scopes,
		"cli_command": "fleet assistant mcp-auth " + srv.Name,
	}, nil
}

func (e *Engine) execMCPConfigureTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("mcp_configure is only allowed during direct user chat", http.StatusForbidden)
	}
	cur := e.Config()
	name := strings.ToLower(strArg(args, "name"))
	var existing *MCPServerConfig
	for i := range cur.MCPServers {
		if cur.MCPServers[i].Name == name {
			existing = &cur.MCPServers[i]
			break
		}
	}
	srv := parseMCPServerFromArgs(args, existing)
	if err := ValidateMCPServerConfig(srv, true); err != nil {
		return nil, err
	}
	target := cmp.Or(srv.URL, strings.TrimSpace(srv.Command+" "+strings.Join(srv.Args, " ")))
	verb := "Configure"
	if existing != nil {
		verb = "Update"
	}
	if err := e.checkToolHITL(tctx, "mcp_config", "mcp_configure", fmt.Sprintf("%s %s MCP server %q (%s, load_mode=%s)", verb, srv.Transport, srv.Name, target, srv.LoadMode), cmp.Or(rawArgs, "{}")); err != nil {
		if aprErr, ok := errors.AsType[*approvalRequiredError](err); ok {
			aprErr.ServerName = srv.Name
		}
		return nil, err
	}
	e.configWriteMu.Lock()
	cur = e.Config()
	nextServers := make([]MCPServerConfig, 0, len(cur.MCPServers)+1)
	replaced := false
	for _, s := range cur.MCPServers {
		if s.Name == srv.Name {
			nextServers = append(nextServers, srv)
			replaced = true
		} else {
			nextServers = append(nextServers, s)
		}
	}
	if !replaced {
		nextServers = append(nextServers, srv)
	}
	cur.MCPServers = nextServers
	_, err := e.updateConfigLocked(cur, false)
	e.configWriteMu.Unlock()
	if err != nil {
		return nil, err
	}
	tctx.Config = e.Config()
	if tctx.ToolsDirty != nil {
		tctx.ToolsDirty.Store(true)
	}
	e.NotifyCatalogChanged()
	res := map[string]any{"status": "saved", "server": redactMCPServers([]MCPServerConfig{srv})[0]}
	e.populateConfiguredMCPResult(ctx, srv, tctx, res)
	return res, nil
}

func (e *Engine) populateConfiguredMCPResult(ctx context.Context, srv MCPServerConfig, tctx *toolExecContext, res map[string]any) {
	if !srv.Enabled || e.mcp == nil {
		return
	}
	if srv.OAuth != nil && srv.OAuth.Enabled && e.mcp.OAuth() != nil && !e.mcp.OAuth().TokenStatus(srv.Name).Authorized && srv.OAuth.RefreshTokenOPRef == "" {
		res["oauth_required"] = true
		res["next_step"] = fmt.Sprintf("Use the in-chat Connect OAuth card, click Connect OAuth in Settings, or run 'fleet assistant mcp-auth %s' on your Mac.", srv.Name)
		if tctx != nil {
			appendWidget(tctx.Widgets, buildMCPOAuthWidget(srv, MCPOAuthStatus{}))
		}
		return
	}
	tCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tools, tErr := e.mcp.TestServer(tCtx, srv)
	if tErr != nil {
		res["test_error"] = tErr.Error()
		return
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.RemoteName)
	}
	res["discovered_tools"] = names
}

func (e *Engine) execMCPRemoveTool(args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("mcp_remove is only allowed during direct user chat", http.StatusForbidden)
	}
	name := strings.ToLower(strArg(args, "name"))
	if name == "" {
		return nil, newErr("MCP server name is required", http.StatusBadRequest)
	}
	if err := e.checkToolHITL(tctx, "mcp_config", "mcp_remove", fmt.Sprintf("Remove MCP server %q", name), cmp.Or(rawArgs, "{}")); err != nil {
		if aprErr, ok := errors.AsType[*approvalRequiredError](err); ok {
			aprErr.ServerName = name
		}
		return nil, err
	}
	e.configWriteMu.Lock()
	cur := e.Config()
	idx := slices.IndexFunc(cur.MCPServers, func(s MCPServerConfig) bool { return s.Name == name })
	if idx < 0 {
		e.configWriteMu.Unlock()
		return nil, newErr(fmt.Sprintf("MCP server %q not found", name), http.StatusNotFound)
	}
	cur.MCPServers = slices.Delete(cur.MCPServers, idx, idx+1)
	_, err := e.updateConfigLocked(cur, false)
	e.configWriteMu.Unlock()
	if err != nil {
		return nil, err
	}
	_ = e.RevokeMCPOAuth(name)
	tctx.Config = e.Config()
	if tctx.ToolsDirty != nil {
		tctx.ToolsDirty.Store(true)
	}
	e.NotifyCatalogChanged()
	return map[string]any{"status": "removed", "name": name}, nil
}

func (e *Engine) execSkillInstallTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("skill_install is only allowed during direct user chat", http.StatusForbidden)
	}
	source := strArg(args, "source")
	skill := strArg(args, "skill")
	ref := strArg(args, "ref")
	slug := strArg(args, "slug")
	overwrite := boolArg(args, "overwrite")

	bundle, err := e.FetchSkill(ctx, source, skill, ref, slug)
	if err != nil {
		return nil, err
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	_, existingErr := v.GetSkill(bundle.Slug)
	exists := existingErr == nil
	if !overwrite && exists {
		return nil, newErr(fmt.Sprintf("skill %q already exists; set overwrite=true to update", bundle.Slug), http.StatusConflict)
	}
	pinnedRef := cmp.Or(bundle.Provenance.CommitSHA, ref)
	pinnedArgs := map[string]any{
		"source":    source,
		"overwrite": overwrite,
		"slug":      bundle.Slug,
	}
	if skill != "" {
		pinnedArgs["skill"] = skill
	}
	if pinnedRef != "" {
		pinnedArgs["ref"] = pinnedRef
	}
	rawPinned, _ := json.Marshal(pinnedArgs)
	verb := "Install"
	if exists {
		verb = "Update"
	}
	var meta []string
	if bundle.Provenance.CommitSHA != "" {
		shortSHA := bundle.Provenance.CommitSHA
		if len(shortSHA) > 7 {
			shortSHA = shortSHA[:7]
		}
		meta = append(meta, "commit "+shortSHA)
	}
	meta = append(meta, fmt.Sprintf("%d file(s)", len(bundle.Files)+1))
	if bundle.HasScripts {
		meta = append(meta, "includes scripts — sandbox only")
	}
	if err := e.checkToolHITL(tctx, "skill_install", "skill_install", fmt.Sprintf("%s skill %q from %s (%s)", verb, bundle.Slug, bundle.Provenance.Source, strings.Join(meta, ", ")), string(rawPinned)); err != nil {
		if aprErr, ok := errors.AsType[*approvalRequiredError](err); ok {
			aprErr.ServerName = bundle.Slug
		}
		return nil, err
	}

	sk, err := v.SaveSkillBundle(bundle.Slug, bundle.Content, bundle.ExtraFiles, &bundle.Provenance)
	if err != nil {
		return nil, err
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: install skill "+sk.Name)
	e.NotifyCatalogChanged()
	return map[string]any{
		"status":                 "installed",
		"skill":                  sk,
		"files_installed":        len(bundle.Files) + 1,
		"skipped_files":          bundle.SkippedFiles,
		"has_scripts":            bundle.HasScripts,
		"sync_to_fleet_stripped": bundle.SyncToFleetStripped,
	}, nil
}

func (e *Engine) execSkillRemoveTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("skill_remove is only allowed during direct user chat", http.StatusForbidden)
	}
	name := strings.TrimSpace(strArg(args, "name"))
	if !skillSlugRE.MatchString(name) {
		return nil, newErr("invalid skill name", http.StatusBadRequest)
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	if _, err := v.GetSkill(name); err != nil {
		return nil, err
	}
	if err := e.checkToolHITL(tctx, "skill_remove", "skill_remove", fmt.Sprintf("Remove skill %q from _skills/", name), cmp.Or(rawArgs, "{}")); err != nil {
		if aprErr, ok := errors.AsType[*approvalRequiredError](err); ok {
			aprErr.ServerName = name
		}
		return nil, err
	}
	if err := v.DeleteSkill(name); err != nil {
		return nil, err
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: remove skill "+name)
	e.NotifyCatalogChanged()
	return map[string]any{"status": "removed", "name": name}, nil
}
