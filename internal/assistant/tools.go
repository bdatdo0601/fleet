package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
)

// SpawnAgentRequest describes an assistant-initiated remote coding session launch.
type SpawnAgentRequest struct {
	Harness      string `json:"harness"`
	Backend      string `json:"backend,omitempty"`
	Name         string `json:"name,omitempty"`
	Device       string `json:"device,omitempty"`
	RepoPath     string `json:"repo_path,omitempty"`
	Prompt       string `json:"prompt,omitempty"`
	Model        string `json:"model,omitempty"`
	Policy       string `json:"policy,omitempty"`
	UseTmux      bool   `json:"use_tmux,omitempty"`
	Role         string `json:"role,omitempty"`
	RoleSnapshot string `json:"role_snapshot,omitempty"`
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

// FleetDeps abstracts Fleet subsystem access so assistant does not import core/agents directly.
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
	ListEvents(f events.Filter) ([]events.Event, error)
	ObservedEventCategories(limit int) ([]events.ObservedEventCategory, error)
	OwnerPolicy() (OwnerPolicy, error)
	GrantHostPathACL(ctx context.Context, path, mode, reason, approvalID, ticket, argsJSON string) (POSIXPathGrant, error)
	PublishEvent(ev events.Event) (events.Event, bool, error)
	TriggerReleaseCheck(reason string) error
	TriggerPluginUpdateCheck(name, reason string) error
	SubscribeEvents() chan events.Event
	UnsubscribeEvents(ch chan events.Event)
}

// CatalogChangeNotifier is an optional FleetDeps extension for pushing live skill/MCP catalog updates.
type CatalogChangeNotifier interface {
	NotifyCatalogChanged(ctx context.Context) error
}

// DeadEventAccess is an optional FleetDeps extension for reading/writing events.db DLQ and consumer cursors.
type DeadEventAccess interface {
	RecordDeadEvent(ev events.DeadEvent) (events.DeadEvent, error)
	ListDeadEvents(f events.DeadEventFilter) ([]events.DeadEvent, error)
	GetDeadEvent(id int64) (*events.DeadEvent, error)
	MarkDeadEventStatus(id int64, status, note string) (events.DeadEvent, error)
	GetConsumerCursor(consumerName string) (int64, bool, error)
	SetConsumerCursor(consumerName string, lastEventID int64) error
}

// MemoryV2Deps is an optional FleetDeps extension for unified v3 fluid graph memory operations.
type MemoryV2Deps interface {
	MemoryAssistantContext(channelID string) (string, error)
	MemoryTriageContext() (map[string]any, error)
	MemoryReconcile(writes []memory.ReconcileWrite) ([]memory.ReconcileItemResult, error)
	MemorySuppress(scope, key string, expectedRev *int, reason string) (any, error)
	MemoryListEvidence(scope, key string, limit int) (any, error)
	MemoryAddEvidence(scope, key string, p memory.AddEvidenceParams) (any, error)
	MemoryPolicy() (memory.Policy, error)
	MemoryAddObservation(p memory.ObservationParams) (memory.Observation, bool, error)
	MemorySyncWikiResource(p memory.WikiResourceParams) (memory.Item, error)
	MemoryArchiveMissingWikiResources(wikiID string, presentKeys map[string]bool) (int, error)
	MemoryRecordUsage(p memory.UsageParams) (memory.Item, error)
	MemoryAddEdge(srcScope, srcKey, rel, dstScope, dstKey, reason string) (memory.EdgeView, error)
	MemoryGetGraph(f memory.GraphFilter) (memory.SubgraphResult, error)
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
	ChannelID          string
	TopicID            string
	ActiveKey          string
	EventID            int64
	Source             string
	TriggerSource      string
	TriggerActor       string
	TriggerDigestID    string
	TriggerEventIDs    []int64
	Model              string
	Round              int
	RunID              string
	RunRound           int
	ParentCallID       string
	TurnFinishReason   string
	Config             Config
	BypassHITL         bool
	DisableHostTools   bool
	UntrustedEvent     bool
	UntrustedEventSet  bool
	UntrustedEvents    []UntrustedEventRef
	ApprovalID         string
	ApprovalTicket     string
	ApprovalArgsJSON   string
	ApprovedReplay     bool
	SandboxMode        string
	CustomToolDepth    int
	CodeTimers         []*pausableTimer
	Widgets            *[]WidgetPayload
	PendingMedia       *[]ContentPart
	Steps              *[]ToolStep
	StepsMu            *sync.Mutex
	Published          *publishedPathTracker
	ToolsDirty         *atomic.Bool
	HasSideEffects     *atomic.Bool
	TopicResolved      *bool
	NeedsInputBlocked  *bool
	TurnAlert          **TurnAlertOverride
	ReboundTopic       **Topic
	UserMessageID      int64
	ReassignCount      int
	InboxPayload       map[string]any
	Visibility         string
	ApprovalPolicy     string
	RequiredTool       string
	CommittedDigestIDs map[string]struct{}
	CommittedMu        *sync.Mutex
}

func (t *toolExecContext) activeRunKey(channelID, topicID string) string {
	if t != nil && strings.TrimSpace(t.ActiveKey) != "" {
		return t.ActiveKey
	}
	return runKey(channelID, topicID)
}

func (t *toolExecContext) eventID() int64 {
	if t == nil {
		return 0
	}
	return t.EventID
}

func (t *toolExecContext) isSilentVisibility() bool {
	return t != nil && t.Visibility == WorkerVisibilitySilent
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
	specs = append(specs, actionAdminToolSpecs()...)
	specs = append(specs, credentialAndMCPToolSpecs()...)
	if cfg.Sandbox.Enabled && !strings.EqualFold(strings.TrimSpace(sandboxMode), "off") {
		specs = append(specs, sandboxToolSpecs()...)
		specs = append(specs, e.approvedCustomToolSpecs()...)
	}
	if !disableHostTools {
		specs = append(specs, hostRequestPathAccessToolSpec())
	}
	if cfg.HostAccess.Enabled && !disableHostTools && len(cfg.HostAccess.Paths) > 0 {
		specs = append(specs, hostFileToolSpecs()...)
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

func sanitizeToolCallArgsForHistory(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return "{}"
	}
	return raw
}

func sanitizeToolCallsForHistory(calls []ToolCall, roundNum int) []ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]ToolCall, len(calls))
	for i, tc := range calls {
		tc.ID = effectiveToolCallID(roundNum, i, tc.ID)
		tc.Function.Arguments = sanitizeToolCallArgsForHistory(tc.Function.Arguments)
		out[i] = tc
	}
	return out
}

func (e *Engine) executeTool(ctx context.Context, tc ToolCall, tctx *toolExecContext) (string, error) {
	args, err := decodeToolArgs(tc.Function.Arguments)
	if err != nil {
		if tctx != nil && strings.EqualFold(strings.TrimSpace(tctx.TurnFinishReason), "length") {
			return "", fmt.Errorf("invalid arguments JSON (output truncated at max_tokens): %w; retry the tool call with shorter, valid JSON arguments", err)
		}
		return "", fmt.Errorf("invalid arguments JSON: %w; retry the tool call with compact, valid JSON arguments", err)
	}
	res, err := e.dispatchTool(ctx, tc.Function.Name, args, tc.Function.Arguments, tctx)
	if err != nil {
		return "", err
	}
	return marshalCompactToolResult(res)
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
	case "fleet_digest_list":
		res, err := e.execFleetDigestListTool(args)
		return res, true, err
	case "fleet_digest_act", "fleet_briefing_act":
		res, err := e.execFleetDigestActTool(ctx, args, tctx)
		return res, true, err
	case "fleet_briefing_list":
		res, err := e.execFleetBriefingListTool(ctx, args)
		return res, true, err
	case "fleet_briefing_upsert":
		res, err := e.execFleetBriefingUpsertTool(ctx, args, tctx)
		return res, true, err
	case "fleet_workstream_list":
		res, err := e.execFleetWorkstreamListTool(args)
		return res, true, err
	case "fleet_workstream_upsert":
		res, err := e.execFleetWorkstreamUpsertTool(args, tctx)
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
	case "topic_recall":
		res, err := e.execTopicRecallTool(args, tctx)
		return res, true, err
	case "memory_remember":
		res, err := e.execMemoryRememberTool(ctx, args, tctx)
		return res, true, err
	case "memory_suppress":
		res, err := e.execMemorySuppressTool(args)
		return res, true, err
	case "memory_evidence":
		res, err := e.execMemoryEvidenceTool(args)
		return res, true, err
	default:
		return nil, false, nil
	}
}

func (e *Engine) dispatchTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	isReadOnly := tctx != nil && isReadOnlyWorkerTurn(tctx.ApprovalPolicy, tctx.Visibility, isUntrustedEventTurn(tctx))
	if name == "tools_search" || name == "tools_info" || name == "code_exec" {
		if isReadOnly {
			return nil, newErr(fmt.Sprintf("tool %q is disabled under read_only approval policy", name), http.StatusForbidden)
		}
		return e.dispatchCodeModeTool(ctx, name, args, rawArgs, tctx)
	}
	if isReadOnly && !e.isAllowedReadOnlyTool(ctx, name, tctx.RequiredTool) {
		return nil, newErr(fmt.Sprintf("tool %q is disabled under read_only approval policy", name), http.StatusForbidden)
	}
	if name == reportTriageEvidenceToolName {
		return e.execReportTriageEvidence(ctx, args, tctx)
	}
	if name == executeBriefingActionToolName {
		return e.execExecuteBriefingActionTool(ctx, args, tctx)
	}
	if res, handled, err := e.dispatchRuntimeV2Tool(ctx, name, args, rawArgs, tctx); handled {
		return res, err
	}
	if res, handled, err := e.dispatchStandaloneTool(ctx, name, args, tctx); handled {
		return res, err
	}
	return e.dispatchDomainTool(ctx, name, args, rawArgs, tctx)
}

func (e *Engine) dispatchRuntimeV2Tool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, bool, error) {
	switch name {
	case "goal_create":
		res, err := e.execGoalCreateTool(args, rawArgs, tctx)
		return res, true, err
	case "goal_list":
		res, err := e.execGoalListTool(args)
		return res, true, err
	case "goal_control":
		res, err := e.execGoalControlTool(ctx, args, tctx)
		return res, true, err
	case "goal_report":
		res, err := e.execGoalReportTool(args, tctx)
		return res, true, err
	case "discovery_propose":
		res, err := e.execDiscoveryProposeTool(args, rawArgs, tctx)
		return res, true, err
	case "discovery_list":
		res, err := e.execDiscoveryListTool(args)
		return res, true, err
	case "discovery_control":
		res, err := e.execDiscoveryControlTool(args, rawArgs, tctx)
		return res, true, err
	case "discovery_complete":
		res, err := e.execDiscoveryCompleteTool(args, tctx)
		return res, true, err
	case "role_list":
		res, err := e.execRoleListTool(args)
		return res, true, err
	case "role_read":
		res, err := e.execRoleReadTool(args)
		return res, true, err
	case "role_save":
		res, err := e.execRoleSaveTool(ctx, args, rawArgs, tctx)
		return res, true, err
	case "role_delete":
		res, err := e.execRoleDeleteTool(ctx, args, rawArgs, tctx)
		return res, true, err
	default:
		return nil, false, nil
	}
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
	if _, ok := FleetCallerFromContext(ctx); !ok {
		ctx = WithFleetCaller(ctx, FleetCaller{
			Name:    "assistant",
			Group:   "admin",
			Kind:    "lighthouse",
			Profile: "personal",
		})
	}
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
			return nil, newMCPElicitationApprovalError(ch, rawCh)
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
	} else if dec := e.EvaluateHITL(tctx.Config, tctx, "external", name); dec.Action == hitlActionDeny || externalHITLPolicyAsks(tctx) {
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
