package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/assistant/vault"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	maxToolRounds                  = 1000
	defaultBackgroundMaxToolRounds = 6
	defaultQuietPrepMaxToolRounds  = 4
	defaultDelegatedMaxToolRounds  = 20
	maxConcurrentWorkers           = 8
	maxParallelToolCalls           = 12
	maxConcurrentLocalCompute      = 2

	// FrontierEscalationTool is the synthetic HITL approval tool name used when gating frontier model escalation.
	FrontierEscalationTool = "frontier_escalation"

	// SilentTurnToken instructs an agent_watch or event turn to finish silently without posting to chat.
	SilentTurnToken = "NO_REPLY"
)

var (
	errRequeuedForBusyTopic = errors.New("requeued for busy topic")
	errSplitDispatched      = errors.New("compound message split across topics")
)

// UserMessageOptions configures optional topic, reply, attachment, and directive overrides when enqueueing a user message.
type UserMessageOptions struct {
	ModelOverride         string
	FileIDs               []string
	AutoApprove           bool
	SandboxMode           string
	DeliveryMode          string
	TopicID               string
	ReplyToID             int64
	ForceNewTopic         bool
	Source                string
	ExternalID            string
	ClientContext         *ClientContext
	WidgetAction          *WidgetActionSelection
	SkipDiscordExternalID string
	UntrustedEvent        bool
}

type frontierEscalationArgs struct {
	OriginalPrompt string  `json:"original_prompt"`
	FrontierModel  string  `json:"frontier_model"`
	FallbackModel  string  `json:"fallback_model"`
	Probability    float64 `json:"probability"`
	TopicHint      string  `json:"topic_hint"`
	DailySpendUSD  float64 `json:"daily_spend_usd,omitempty"`
	GrantMaxTurns  int     `json:"grant_max_turns,omitempty"`
	GrantMaxCost   float64 `json:"grant_max_cost,omitempty"`
}

type ephemeralToolResult struct {
	CallID   string
	ToolName string
	ArgsJSON string
	Content  string
}

type turnOptions struct {
	EventID                 int64
	TopicID                 string
	ReplyToID               int64
	UserMessageID           int64
	ReferencedTopicIDs      []string
	PrecomputedFrontierProb *float64
	RetryReplaceMsgID       int64
	TrackGrant              bool
	AutoApprove             bool
	SandboxMode             string
	NotifyOnDone            bool
	TriggerSource           string
	EventType               string
	TriggerUserText         string
	ProactiveDecision       string
	TurnStartedAt           time.Time
	ReplyToExternalID       string
	EphemeralUserPrompt     string
	EphemeralToolResult     *ephemeralToolResult
	InitialWidgets          []WidgetPayload
	ClientContext           *ClientContext
	TopicResolvedInTurn     bool
	QueuedBehindReply       bool
	TurnAlert               *TurnAlertOverride
	MatchedNotifyJobs       []MatchedNotifyJob
	CriticalSystemAlert     bool
	ReassignCount           int
	InboxPayload            map[string]any
	ResumeRunID             string
	ResumeRunRound          int
	ResumeSkipCallID        string
	UntrustedEvent          bool
	UntrustedEventSet       bool
	UntrustedEvents         []UntrustedEventRef
	DisableHostTools        bool
	FinalizeRunState        *AssistantRun
	FinalizeRunStatus       string
	PauseRunState           *AssistantRun
}

type turnRoute struct {
	Model          string
	CleanText      string
	BypassHITL     bool
	NotifyOnDone   bool
	Escalate       *frontierEscalationArgs
	BorderlineProb float64
	UsedGrant      *FrontierGrant
}

// StreamEvent is pushed over SSE to open Fleet Console #chat sessions.
type StreamEvent struct {
	Type      string `json:"type"`
	Seq       uint64 `json:"seq,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
	TopicID   string `json:"topic_id,omitempty"`
	Data      any    `json:"data,omitempty"`
}

// ActiveToolCall describes a tool call currently executing inside an active turn.
type ActiveToolCall struct {
	CallID      string `json:"call_id,omitempty"`
	Name        string `json:"name"`
	Summary     string `json:"summary,omitempty"`
	ArgsPreview string `json:"args_preview,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	Inner       bool   `json:"inner,omitempty"`
}

// ToolStep records one completed (or paused) tool invocation inside a turn.
type ToolStep struct {
	CallID        string `json:"call_id,omitempty"`
	Name          string `json:"name"`
	Summary       string `json:"summary,omitempty"`
	ArgsPreview   string `json:"args_preview,omitempty"`
	OutputPreview string `json:"output_preview,omitempty"`
	Status        string `json:"status"`
	DurationMs    int64  `json:"duration_ms,omitempty"`
	Error         string `json:"error,omitempty"`
	Round         int    `json:"round,omitempty"`
	Inner         bool   `json:"inner,omitempty"`
}

// ActiveRun describes an in-flight assistant turn for UI progress and cancellation.
type ActiveRun struct {
	RunID          string           `json:"run_id"`
	EventID        int64            `json:"event_id"`
	ChannelID      string           `json:"channel_id"`
	TopicID        string           `json:"topic_id,omitempty"`
	TopicTitle     string           `json:"topic_title,omitempty"`
	Model          string           `json:"model,omitempty"`
	Source         string           `json:"source,omitempty"`
	TriggerPreview string           `json:"trigger_preview,omitempty"`
	Phase          string           `json:"phase,omitempty"`
	ToolName       string           `json:"tool_name,omitempty"`
	ApprovalID     string           `json:"approval_id,omitempty"`
	GrantTurn      int              `json:"grant_turn,omitempty"`
	GrantMaxTurns  int              `json:"grant_max_turns,omitempty"`
	Round          int              `json:"round,omitempty"`
	MaxRounds      int              `json:"max_rounds,omitempty"`
	ToolCalls      int              `json:"tool_calls,omitempty"`
	InnerToolCalls int              `json:"inner_tool_calls,omitempty"`
	ActiveTools    []ActiveToolCall `json:"active_tools,omitempty"`
	Steps          []ToolStep       `json:"steps,omitempty"`
	Text           string           `json:"text,omitempty"`
	Reasoning      string           `json:"reasoning,omitempty"`
	Notes          []string         `json:"notes,omitempty"`
	StartedAt      string           `json:"started_at"`
}

type activeRunEntry struct {
	ActiveRun
	cancel context.CancelFunc
}

// Engine coordinates assistant storage, Vault, OpenRouter, Decisions, MCP, sandbox, timers, and SSE streaming.
type Engine struct {
	store       *Store
	logger      *slog.Logger
	configPath  string
	stateRoot   string
	opTokenPath string
	vaultDir    string
	filesDir    string
	deps        FleetDeps
	llm         *openRouterClient
	mcp         *MCPManager
	sandbox     *SandboxManager
	hostExec    HostExecRunner
	transcriber AudioTranscriber
	synthesizer AudioSynthesizer
	nowFn       func() time.Time
	Probes      DoctorProbes

	opMu          sync.RWMutex
	opReader      OPReaderFunc
	opClient      OPClient
	pendingOPArgs map[string]string

	configWriteMu sync.Mutex
	memoryMu      sync.Mutex
	memorySlotCh  chan struct{}
	observedMaxID map[string]int64
	observerMu    sync.Mutex
	observerRun   bool
	observerErrAt time.Time
	observerLogW  io.Writer
	vaultSyncMu   sync.Mutex
	lastEmbedSync map[string]time.Time

	cfgMu      sync.RWMutex
	cfg        Config
	cachedKey  string
	cachedRef  string
	cachedAt   time.Time
	opVaults   []OPVaultMeta
	opVaultsAt time.Time
	stopCh     chan struct{}
	cancel     context.CancelFunc
	starting   bool
	stopped    bool

	subMu          sync.Mutex
	subscribers    map[chan StreamEvent]struct{}
	eventSeq       atomic.Uint64
	widgetActionMu sync.Mutex

	presenceMu        sync.Mutex
	webPresenceSeen   bool
	webPresenceActive bool
	webLastVisibleAt  time.Time
	webVisibleRoute   string
	webVisibleChannel string
	webVisibleTopic   string

	receiptMu                sync.Mutex
	receiptWaiters           map[string][]chan struct{}
	readReceiptGraceOverride time.Duration

	notifyMu sync.RWMutex
	notifier Notifier

	routerMu                 sync.Mutex
	lastEscalate             map[string]time.Time
	lastConversationEscalate map[string]time.Time
	lastOpsReconcileAt       time.Time
	waitingAlerted           map[string]string
	waitingWatchAlerted      map[string]time.Time
	certAlerted              map[string]string
	lastImmediateBySub       map[string]time.Time
	lastHandoffAt            map[string]time.Time
	idleNotifyBySession      map[string]idleNotifyRecord
	notifyJobRecentEval      map[string]time.Time
	notifyJobInFlight        map[string]time.Time
	lastStreamLearnAt        time.Time
	streamLearnFailStreak    int
	triageMu                 sync.Mutex
	triageLastSweepAt        time.Time
	triageUnreadSalience     float64
	proactiveWakes           []time.Time
	proactiveGeneralPings    []time.Time
	eventStream              *eventStream

	inboxMu       sync.RWMutex
	inboxStatus   InboxStatus
	opSecretCache map[string]opSecretCacheEntry
	inboxReloadCh chan struct{}
	inboxHTTP     *http.Client
	trustedRepoFn func() (string, bool)
	pullMu        sync.Mutex
	pullLastRun   map[string]time.Time

	discordMu             sync.RWMutex
	discordSyncMu         sync.Mutex
	discordConnected      bool
	discordBotUserID      string
	discordCategoryID     string
	discordAPIBase        string
	discordGatewayURL     string
	discordMaxUploadBytes int64
	discordReloadCh       chan struct{}

	notifyCh                    chan struct{}
	localSem                    chan struct{}
	archiveMu                   sync.Mutex
	archiveRun                  bool
	titleMu                     sync.Mutex
	titleRefining               map[string]bool
	titleRefineErrAt            map[string]time.Time
	geoMu                       sync.Mutex
	geoCache                    map[string]geoCacheEntry
	runMu                       sync.Mutex
	activeRuns                  map[string]*activeRunEntry
	activeMCPMu                 sync.RWMutex
	activeMCP                   map[string]map[string]bool
	userSpaceMode               bool
	codeAprMu                   sync.Mutex
	codeAprWaiters              map[string]chan codeApprovalDecision
	codeApprovalTimeoutOverride time.Duration
	maxToolRoundsOverride       int
	maxRunRestartsOverride      int
	credHTTPClient              *http.Client
	wg                          sync.WaitGroup

	trustedMu       sync.RWMutex
	trustedDeviceFn func(string) bool
	catalogNotifyCh chan struct{}

	pluginMu         sync.Mutex
	pluginLoader     PluginLoaderFunc
	pluginSnap       PluginSnapshot
	pluginSnapAt     time.Time
	pluginSnapLoaded bool
	pluginSnapHash   string
	pluginRefreshCh  chan struct{}

	outboxMu             sync.Mutex
	outboxInFlight       map[int64]bool
	outboxDeferredLogged map[int64]bool
	outboxRetryAfter     map[int64]time.Time
}

// NotifyCatalogChanged signals subscribers over owner RPC that skills or MCP tools changed.
func (e *Engine) NotifyCatalogChanged() {
	if e == nil {
		return
	}
	if _, ok := e.deps.(CatalogChangeNotifier); ok && e.catalogNotifyCh != nil {
		select {
		case e.catalogNotifyCh <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) runCatalogNotifier(ctx context.Context) {
	defer e.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.catalogNotifyCh:
			if n, ok := e.deps.(CatalogChangeNotifier); ok {
				nCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				_ = n.NotifyCatalogChanged(nCtx)
				cancel()
			}
		}
	}
}

type codeApprovalDecision struct {
	Approved        bool
	Scope           string
	Choice          string
	Note            string
	ApprovalTicket  string
	TrustEvent      bool
	TrustEventScope string
}

// Open initializes assistant.db, assistant.json, and the default Obsidian/assistant vault directory.
func Open(dbPath, configPath, defaultVaultDir string, deps FleetDeps) (*Engine, error) {
	store, err := OpenStore(dbPath)
	if err != nil {
		return nil, err
	}
	cfg, err := LoadConfig(configPath)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	vaultRoot := ResolveVaultRoot(cfg.VaultPath, defaultVaultDir)
	if _, err := OpenVault(vaultRoot); err != nil {
		_ = store.Close()
		return nil, err
	}
	opTokenPath := ""
	stateRoot := filepath.Dir(defaultVaultDir)
	if configPath != "" {
		stateRoot = filepath.Dir(configPath)
		opTokenPath = filepath.Join(stateRoot, "op-service-account.token")
	}
	opReader := NewOPReader(opTokenPath)
	mcpMgr := NewMCPManager(MergePluginMCPServers(cfg.MCPServers, stateRoot), opReader)
	mcpMgr.SetOAuthStore(store)
	e := &Engine{
		store:                store,
		logger:               slog.Default(),
		configPath:           configPath,
		stateRoot:            stateRoot,
		opTokenPath:          opTokenPath,
		vaultDir:             defaultVaultDir,
		filesDir:             filepath.Join(stateRoot, "assistant-files"),
		deps:                 deps,
		llm:                  newOpenRouterClient(),
		mcp:                  mcpMgr,
		Probes:               DoctorProbes{SkillRegistry: NewSkillRegistry()},
		sandbox:              NewSandboxManager(filepath.Join(stateRoot, "sandbox"), nil),
		hostExec:             NewLocalHostExecRunner(),
		transcriber:          NewLocalWhisperTranscriberForState(stateRoot),
		synthesizer:          NewDefaultAudioSynthesizer(),
		opReader:             opReader,
		cfg:                  cfg,
		observedMaxID:        make(map[string]int64),
		subscribers:          make(map[chan StreamEvent]struct{}),
		lastEscalate:         make(map[string]time.Time),
		waitingAlerted:       make(map[string]string),
		waitingWatchAlerted:  make(map[string]time.Time),
		certAlerted:          make(map[string]string),
		lastImmediateBySub:   make(map[string]time.Time),
		lastHandoffAt:        make(map[string]time.Time),
		idleNotifyBySession:  make(map[string]idleNotifyRecord),
		notifyJobRecentEval:  make(map[string]time.Time),
		notifyJobInFlight:    make(map[string]time.Time),
		eventStream:          newEventStream(),
		opSecretCache:        make(map[string]opSecretCacheEntry),
		inboxReloadCh:        make(chan struct{}, 1),
		pullLastRun:          make(map[string]time.Time),
		discordReloadCh:      make(chan struct{}, 1),
		notifyCh:             make(chan struct{}, 1),
		catalogNotifyCh:      make(chan struct{}, 1),
		pluginRefreshCh:      make(chan struct{}, 1),
		localSem:             make(chan struct{}, maxConcurrentLocalCompute),
		titleRefining:        make(map[string]bool),
		activeRuns:           make(map[string]*activeRunEntry),
		activeMCP:            make(map[string]map[string]bool),
		codeAprWaiters:       make(map[string]chan codeApprovalDecision),
		receiptWaiters:       make(map[string][]chan struct{}),
		outboxInFlight:       make(map[int64]bool),
		outboxDeferredLogged: make(map[int64]bool),
		outboxRetryAfter:     make(map[int64]time.Time),
	}
	e.llm.acquireLocal = e.acquireLocalCompute
	e.llm.onCall = e.recordInferenceCall
	return e, nil
}

func (e *Engine) recordInferenceCall(rec telemetry.InferenceCall) {
	if e == nil || e.store == nil {
		return
	}
	_ = e.store.RecordInferenceCall(rec)
}

func turnInferenceMeta(turnSource, triggerSource, channelID, topicID string, roundNum int) telemetry.InferenceMeta {
	cleanTurn := strings.ToLower(strings.TrimSpace(turnSource))
	if !isBackgroundTurnSource(cleanTurn) {
		suffix := strings.ToLower(strings.TrimSpace(triggerSource))
		if suffix == "" || suffix == "chat" {
			if cleanTurn == "approval" {
				suffix = "approval"
			} else {
				suffix = "direct"
			}
		}
		return telemetry.InferenceMeta{
			Lane:      "foreground",
			Module:    "chat",
			Stream:    "chat." + suffix,
			ChannelID: channelID,
			TopicID:   topicID,
			RoundNum:  roundNum,
		}
	}
	module, stream := "chat", "chat.bg_"+cleanTurn
	switch cleanTurn {
	case "event", "event_batch":
		module, stream = "events", "events.proactive_turn"
	case "event_digest":
		module, stream = "events", "events.digest"
	case "conversation_delegation":
		module, stream = "events", "events.conversation_delegation"
	case "timer", "schedule", "heartbeat":
		module, stream = "schedules", "schedules."+cleanTurn
	case "inbox", "sqs":
		module, stream = "inbox", "inbox.turn"
	case "notify_job":
		module, stream = "notify_jobs", "notify_jobs.turn"
	case "agent_respond", "handoff", "agent_watch", "agent_handoff":
		module, stream = "agents", "agents."+cleanTurn
	}
	return telemetry.InferenceMeta{
		Lane:      "background",
		Module:    module,
		Stream:    stream,
		ChannelID: channelID,
		TopicID:   topicID,
		RoundNum:  roundNum,
	}
}

func (e *Engine) log() *slog.Logger {
	if e != nil && e.logger != nil {
		return e.logger
	}
	return slog.Default()
}

func (e *Engine) warnErr(msg string, err error, attrs ...any) {
	if err == nil {
		return
	}
	all := make([]any, 0, len(attrs)+2)
	all = append(all, "err", err)
	all = append(all, attrs...)
	e.log().Warn(msg, all...)
}

// Start launches the inbox worker, event bus router, 30s scheduler, and optional Discord gateway.
func (e *Engine) Start(parent context.Context) {
	e.cfgMu.Lock()
	if e.cancel != nil || e.starting {
		e.cfgMu.Unlock()
		return
	}
	e.starting = true
	e.cfgMu.Unlock()

	if _, err := e.store.RecoverRunningInbox(); err != nil {
		e.log().Warn("recover running inbox failed", "err", err)
	}
	if e.sandbox != nil {
		e.sandbox.CleanupStaleEphemeralWorkDirs()
	}

	e.cfgMu.Lock()
	e.starting = false
	if e.cancel != nil || e.stopped {
		e.cfgMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	e.cancel = cancel
	e.stopCh = make(chan struct{})
	e.stopped = false
	e.wg.Add(7)
	e.cfgMu.Unlock()

	go e.runWorker(ctx)
	go e.runEventRouter(ctx)
	go e.runScheduler(ctx)
	go e.runDiscordGateway(ctx)
	go e.runInboxPoller(ctx)
	go e.runCatalogNotifier(ctx)
	go e.runPluginRefresher(ctx)
}

func (e *Engine) trackWG(fn func()) {
	e.cfgMu.RLock()
	if e.stopped {
		e.cfgMu.RUnlock()
		return
	}
	e.wg.Add(1)
	e.cfgMu.RUnlock()
	go func() {
		defer e.wg.Done()
		fn()
	}()
}

func (e *Engine) spawnBG(fallbackCtx context.Context, timeout time.Duration, fn func(context.Context)) {
	e.cfgMu.RLock()
	if e.stopped {
		e.cfgMu.RUnlock()
		return
	}
	stopCh := e.stopCh
	e.wg.Add(1)
	e.cfgMu.RUnlock()

	base := context.WithoutCancel(fallbackCtx)
	var bgCtx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		bgCtx, cancel = context.WithTimeout(base, timeout)
	} else {
		bgCtx, cancel = context.WithCancel(base)
	}
	var watchWG sync.WaitGroup
	if stopCh != nil {
		watchWG.Go(func() {
			select {
			case <-stopCh:
				cancel()
			case <-bgCtx.Done():
			}
		})
	}
	go func() {
		defer e.wg.Done()
		defer watchWG.Wait()
		defer cancel()
		fn(bgCtx)
	}()
}

// Stop stops background goroutines and waits for them to exit.
func (e *Engine) Stop() {
	e.cfgMu.Lock()
	e.stopped = true
	cancel := e.cancel
	e.cancel = nil
	stopCh := e.stopCh
	e.stopCh = nil
	e.cfgMu.Unlock()
	if stopCh != nil {
		close(stopCh)
	}
	if cancel != nil {
		cancel()
	}
	e.wg.Wait()
	if e.mcp != nil {
		e.mcp.Close()
	}
	if e.sandbox != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		e.sandbox.Close(stopCtx)
	}
}

// Close stops workers and closes assistant.db.
func (e *Engine) Close() error {
	e.Stop()
	e.opMu.Lock()
	clear(e.pendingOPArgs)
	e.opMu.Unlock()
	if e.store != nil {
		return e.store.Close()
	}
	return nil
}

func (e *Engine) rememberPendingOPArgs(aprID, rawArgs string) {
	if e == nil || strings.TrimSpace(aprID) == "" || strings.TrimSpace(rawArgs) == "" {
		return
	}
	e.opMu.Lock()
	if e.pendingOPArgs == nil {
		e.pendingOPArgs = make(map[string]string)
	}
	if len(e.pendingOPArgs) >= 64 {
		clear(e.pendingOPArgs)
	}
	e.pendingOPArgs[aprID] = rawArgs
	e.opMu.Unlock()
}

func (e *Engine) takePendingOPArgs(aprID string) string {
	if e == nil || strings.TrimSpace(aprID) == "" {
		return ""
	}
	e.opMu.Lock()
	raw := e.pendingOPArgs[aprID]
	delete(e.pendingOPArgs, aprID)
	e.opMu.Unlock()
	return raw
}

func (e *Engine) isStopping() bool {
	if e == nil {
		return false
	}
	e.cfgMu.RLock()
	stopped := e.stopped
	e.cfgMu.RUnlock()
	return stopped
}

// Store exposes the backing Store for HTTP/CLI reads.
func (e *Engine) Store() *Store { return e.store }

// Vault returns the active path-jailed Vault instance.
func (e *Engine) Vault() (*Vault, error) { return e.vault() }

// SetPluginLoader configures the remote plugin snapshot loader (used in isolated assistant user-space mode).
func (e *Engine) SetPluginLoader(fn PluginLoaderFunc) {
	if e == nil {
		return
	}
	e.pluginMu.Lock()
	e.pluginLoader = fn
	e.pluginSnap = PluginSnapshot{}
	e.pluginSnapAt = time.Time{}
	e.pluginSnapLoaded = false
	e.pluginSnapHash = ""
	e.pluginMu.Unlock()
}

// ReloadPlugins refreshes installed plugin manifests and skills and reloads MCP, inbox, and node catalogs.
func (e *Engine) ReloadPlugins(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.pluginMu.Lock()
	loader := e.pluginLoader
	stateRoot := e.stateRoot
	e.pluginMu.Unlock()

	var snap PluginSnapshot
	var err error
	if loader != nil {
		snap, err = loader(ctx)
	} else {
		snap, err = BuildLocalPluginSnapshot(stateRoot)
	}
	if err != nil {
		return err
	}

	newHash := pluginSnapshotFingerprint(snap)
	e.pluginMu.Lock()
	changed := !e.pluginSnapLoaded || newHash != e.pluginSnapHash
	e.pluginSnap = snap
	e.pluginSnapAt = time.Now()
	e.pluginSnapLoaded = true
	e.pluginSnapHash = newHash
	e.pluginMu.Unlock()

	if changed {
		if e.mcp != nil {
			e.mcp.Reload(MergePluginManifestMCPServers(e.Config().MCPServers, snap.Plugins))
		}
		e.notifyInboxReload()
		e.NotifyCatalogChanged()
	}
	return nil
}

func (e *Engine) runPluginRefresher(ctx context.Context) {
	defer e.wg.Done()
	// Startup retry loop in case fleet assistant serve boots before fleet serve binds fleet-rpc.sock.
	retryDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(retryDeadline) {
		e.pluginMu.Lock()
		needRetry := e.pluginLoader != nil && !e.pluginSnapLoaded
		e.pluginMu.Unlock()
		if !needRetry {
			break
		}
		reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := e.ReloadPlugins(reqCtx)
		cancel()
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.pluginRefreshCh:
		case <-ticker.C:
		}
		e.pluginMu.Lock()
		hasLoader := e.pluginLoader != nil
		e.pluginMu.Unlock()
		if !hasLoader {
			continue
		}
		reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_ = e.ReloadPlugins(reqCtx)
		cancel()
	}
}

func (e *Engine) currentPluginSnapshot() PluginSnapshot {
	if e == nil {
		return PluginSnapshot{}
	}
	e.pluginMu.Lock()
	loader := e.pluginLoader
	stateRoot := e.stateRoot
	loaded := e.pluginSnapLoaded
	cached := e.pluginSnap
	stale := !loaded || time.Since(e.pluginSnapAt) >= 30*time.Second
	e.pluginMu.Unlock()

	if loader == nil {
		snap, err := BuildLocalPluginSnapshot(stateRoot)
		if err != nil {
			return PluginSnapshot{}
		}
		return snap
	}
	if stale && e.pluginRefreshCh != nil {
		select {
		case e.pluginRefreshCh <- struct{}{}:
		default:
		}
	}
	return cached
}

// EffectiveInboxConfig returns Events.Inbox merged with installed plugin push/pull sources.
func (e *Engine) EffectiveInboxConfig() EventInboxConfig {
	cfg := e.Config()
	if e == nil {
		return cfg.Events.Inbox
	}
	snap := e.currentPluginSnapshot()
	return MergePluginManifestInboxSources(cfg.Events.Inbox, snap.Plugins)
}

// EffectiveMCPServers returns user-configured MCP servers merged with installed plugin MCP servers.
func (e *Engine) EffectiveMCPServers() []MCPServerConfig {
	return e.effectiveMCPServersForConfig(e.Config())
}

func (e *Engine) effectiveMCPServersForConfig(cfg Config) []MCPServerConfig {
	if e == nil {
		return normalizeMCPServers(cfg.MCPServers)
	}
	snap := e.currentPluginSnapshot()
	return MergePluginManifestMCPServers(cfg.MCPServers, snap.Plugins)
}

func (e *Engine) vault() (*Vault, error) {
	cfg := e.Config()
	v, err := OpenVault(ResolveVaultRoot(cfg.VaultPath, e.vaultDir))
	if err != nil {
		return nil, err
	}
	snap := e.currentPluginSnapshot()
	if len(snap.Skills) > 0 {
		v.ExtraSkills = append(v.ExtraSkills, snap.Skills...)
	}
	return v, nil
}

// ResolveVault opens the primary "agent" vault.
func (e *Engine) ResolveVault(name string) (*Vault, VaultTarget, error) {
	cfg := e.Config()
	target := strings.ToLower(strings.TrimSpace(name))
	if target == "" || target == PrimaryVaultName {
		v, err := e.vault()
		if err != nil {
			return nil, VaultTarget{}, err
		}
		return v, VaultTarget{
			Name:          PrimaryVaultName,
			Path:          v.Root,
			AutoWriteDirs: append([]string(nil), cfg.AutoWriteDirs...),
		}, nil
	}
	return nil, VaultTarget{}, newErr(fmt.Sprintf("unknown vault %q (personal vaults are managed via plugins such as big-boi)", name), http.StatusNotFound)
}

// SearchVaults searches Markdown notes in the primary agent vault ("all", "agent", or empty).
func (e *Engine) SearchVaults(vaultName, query string, limit int) ([]VaultSearchHit, error) {
	return e.SearchVaultsContext(context.Background(), vaultName, query, limit)
}

// SearchVaultsContext searches Markdown notes with caller context in the primary agent vault.
func (e *Engine) SearchVaultsContext(ctx context.Context, vaultName, query string, limit int) ([]VaultSearchHit, error) {
	return e.SearchVaultsWithOptions(ctx, vaultName, query, limit, VaultSearchOptions{})
}

// SearchVaultsWithOptions searches Markdown notes with path_prefix and raw/ visibility options.
func (e *Engine) SearchVaultsWithOptions(ctx context.Context, vaultName, query string, limit int, opts VaultSearchOptions) ([]VaultSearchHit, error) {
	normPrefix, err := vault.NormalizeVaultPrefix(opts.PathPrefix)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	target := strings.ToLower(strings.TrimSpace(vaultName))
	if target == "all" {
		target = PrimaryVaultName
	}
	v, mount, err := e.ResolveVault(target)
	if err != nil {
		return nil, err
	}
	stampVault := func(hits []VaultSearchHit) []VaultSearchHit {
		for i := range hits {
			hits[i].Vault = mount.Name
		}
		return hits
	}
	if vault.IsRawVaultPath(normPrefix) {
		hits, sErr := v.SearchWithOptions(query, limit, VaultSearchOptions{PathPrefix: normPrefix, IncludeRaw: true})
		if sErr != nil {
			return nil, sErr
		}
		return stampVault(hits), nil
	}
	idxCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	e.maybeSyncVaultIndex(idxCtx, mount.Name)
	hits, iErr := e.SearchVaultIndexWithPrefix(idxCtx, mount.Name, query, normPrefix, limit, e.Config().Embeddings)
	cancel()
	if iErr == nil && len(hits) > 0 {
		if opts.IncludeRaw && normPrefix == "" && len(hits) < limit {
			if rawHits, rErr := v.SearchWithOptions(query, limit, VaultSearchOptions{PathPrefix: "raw", IncludeRaw: true}); rErr == nil {
				seen := make(map[string]struct{}, len(hits))
				for _, h := range hits {
					seen[strings.ToLower(h.Path)] = struct{}{}
				}
				for _, rh := range stampVault(rawHits) {
					if len(hits) >= limit {
						break
					}
					key := strings.ToLower(rh.Path)
					if _, dup := seen[key]; dup {
						continue
					}
					seen[key] = struct{}{}
					hits = append(hits, rh)
				}
			}
		}
		return hits, nil
	}
	hits, err = v.SearchWithOptions(query, limit, VaultSearchOptions{PathPrefix: normPrefix, IncludeRaw: opts.IncludeRaw})
	if err != nil {
		return nil, err
	}
	return stampVault(hits), nil
}

// ListVaultFiles lists files in the primary agent vault ("all", "agent", or empty).
func (e *Engine) ListVaultFiles(vaultName, query string, limit int) ([]VaultFileInfo, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	return e.ListVaultFilesWithPrefix(vaultName, "", query, limit)
}

// ListVaultFilesWithPrefix lists files in the primary agent vault scoped to an optional directory prefix.
func (e *Engine) ListVaultFilesWithPrefix(vaultName, prefix, query string, limit int) ([]VaultFileInfo, error) {
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	target := strings.ToLower(strings.TrimSpace(vaultName))
	if target == "all" {
		target = PrimaryVaultName
	}
	v, mount, err := e.ResolveVault(target)
	if err != nil {
		return nil, err
	}
	files, err := v.ListFilesWithPrefix(prefix, query, limit)
	if err != nil {
		return nil, err
	}
	for i := range files {
		files[i].Vault = mount.Name
	}
	slices.SortFunc(files, func(a, b VaultFileInfo) int {
		if a.ModTimeNs != b.ModTimeNs {
			return cmp.Compare(b.ModTimeNs, a.ModTimeNs)
		}
		return cmp.Compare(a.Path, b.Path)
	})
	if len(files) > limit {
		files = files[:limit]
	}
	return files, nil
}

// SubscribeWithSeq registers an SSE subscriber channel and returns the latest emitted event sequence number.
func (e *Engine) SubscribeWithSeq() (chan StreamEvent, uint64) {
	ch := make(chan StreamEvent, 512)
	e.subMu.Lock()
	e.subscribers[ch] = struct{}{}
	seq := e.eventSeq.Load()
	e.subMu.Unlock()
	return ch, seq
}

// CurrentEventSeq returns the latest monotonically increasing StreamEvent sequence number.
func (e *Engine) CurrentEventSeq() uint64 {
	if e == nil {
		return 0
	}
	return e.eventSeq.Load()
}

// Unsubscribe removes an SSE subscriber channel.
func (e *Engine) Unsubscribe(ch chan StreamEvent) {
	e.subMu.Lock()
	delete(e.subscribers, ch)
	e.subMu.Unlock()
}

func (e *Engine) hasSubscribers() bool {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	return len(e.subscribers) > 0
}

// RecordWebPresenceDetail tracks Fleet Console tab visibility, user activity, route, channel, and focused topic.
func (e *Engine) RecordWebPresenceDetail(visible, active bool, route, channelID, topicID string) {
	if e == nil {
		return
	}
	e.presenceMu.Lock()
	e.webPresenceSeen = true
	if visible {
		e.webLastVisibleAt = time.Now()
		e.webPresenceActive = active
		e.webVisibleRoute = strings.ToLower(strings.TrimSpace(route))
		e.webVisibleChannel = strings.TrimSpace(channelID)
		e.webVisibleTopic = strings.TrimSpace(topicID)
	} else {
		e.webLastVisibleAt = time.Time{}
		e.webPresenceActive = false
		e.webVisibleRoute = ""
		e.webVisibleChannel = ""
		e.webVisibleTopic = ""
	}
	e.presenceMu.Unlock()
}

// IsWebUserViewing reports whether an open Fleet Console tab was recently reported visible and active.
func (e *Engine) IsWebUserViewing(now time.Time) bool {
	if e == nil || !e.hasSubscribers() {
		return false
	}
	e.presenceMu.Lock()
	seen := e.webPresenceSeen
	active := e.webPresenceActive
	last := e.webLastVisibleAt
	e.presenceMu.Unlock()
	if !seen {
		return true
	}
	return active && !last.IsZero() && now.Sub(last) <= webPresenceTTLSeconds*time.Second
}

// SetUserSpaceMode marks the Engine as running inside the isolated `fleet-assistant` OS user space.
func (e *Engine) SetUserSpaceMode(enabled bool) {
	if e == nil {
		return
	}
	e.cfgMu.Lock()
	e.userSpaceMode = enabled
	e.cfgMu.Unlock()
}

func (e *Engine) isUserSpaceMode() bool {
	if e == nil {
		return false
	}
	e.cfgMu.RLock()
	v := e.userSpaceMode
	e.cfgMu.RUnlock()
	return v
}

// SetTrustedDeviceFunc registers a callback reporting whether device is an active admin/lighthouse node.
func (e *Engine) SetTrustedDeviceFunc(fn func(string) bool) {
	if e == nil {
		return
	}
	e.trustedMu.Lock()
	e.trustedDeviceFn = fn
	e.trustedMu.Unlock()
}

func (e *Engine) isTrustedDevice(device string) (known bool, trusted bool) {
	if e == nil {
		return false, false
	}
	e.trustedMu.RLock()
	fn := e.trustedDeviceFn
	e.trustedMu.RUnlock()
	if fn == nil {
		return false, false
	}
	return true, fn(device)
}

// SetHostExecRunner overrides the HostExecRunner (e.g. to route rare owner host_exec over fleet-rpc.sock).
func (e *Engine) SetHostExecRunner(r HostExecRunner) {
	if e == nil || r == nil {
		return
	}
	e.cfgMu.Lock()
	e.hostExec = r
	e.cfgMu.Unlock()
}

// SetOPReader overrides the 1Password secret resolver (e.g. to resolve via fleet-rpc.sock on owner).
func (e *Engine) SetOPReader(fn OPReaderFunc) {
	if e == nil || fn == nil {
		return
	}
	e.opMu.Lock()
	e.opReader = fn
	e.opMu.Unlock()
	if e.mcp != nil {
		e.mcp.SetOPReader(fn)
	}
}

// SetOPClient overrides 1Password metadata and store callbacks (e.g. via owner fleet-rpc.sock).
func (e *Engine) SetOPClient(c OPClient) {
	if e == nil {
		return
	}
	e.opMu.Lock()
	if c.ListItems != nil {
		e.opClient.ListItems = c.ListItems
	}
	if c.GetItemMeta != nil {
		e.opClient.GetItemMeta = c.GetItemMeta
	}
	if c.StoreItem != nil {
		e.opClient.StoreItem = c.StoreItem
	}
	e.opMu.Unlock()
}

// UserSpaceMode reports whether the Engine runs inside the isolated fleet-assistant OS user space.
func (e *Engine) UserSpaceMode() bool {
	return e.isUserSpaceMode()
}

// Sandbox returns the Engine's local Seatbelt sandbox manager.
func (e *Engine) Sandbox() *SandboxManager {
	if e == nil {
		return nil
	}
	return e.sandbox
}

// ListDelegations returns all active assistant watch delegations sorted/normalized (never nil).
func (e *Engine) ListDelegations() ([]AgentWatchInfo, error) {
	if e == nil || e.deps == nil {
		return []AgentWatchInfo{}, nil
	}
	watches, err := e.deps.ListWatches("")
	if err != nil {
		return nil, err
	}
	if watches == nil {
		return []AgentWatchInfo{}, nil
	}
	return watches, nil
}

// DeleteWatch removes an active session watch by its ID and publishes a watch_deleted SSE event.
func (e *Engine) DeleteWatch(id string) (int, error) {
	if e == nil || e.deps == nil {
		return 0, newErr("fleet watch control unavailable", http.StatusServiceUnavailable)
	}
	cleanID := strings.TrimSpace(id)
	if !strings.HasPrefix(cleanID, "w-") {
		return 0, newErr("invalid watch id", http.StatusBadRequest)
	}
	deleted, err := e.deps.DeleteWatch("", cleanID)
	if err != nil {
		return 0, err
	}
	if deleted > 0 {
		e.publishEvent(StreamEvent{
			Type: "watch_deleted",
			Data: map[string]any{"id": cleanID, "deleted": deleted},
		})
	}
	return deleted, nil
}

// PublishSessionProgress broadcasts a zero-token live session progress snapshot to SSE subscribers.
func (e *Engine) PublishSessionProgress(sess any) {
	if e == nil || sess == nil {
		return
	}
	e.publishEvent(StreamEvent{
		Type: "session_progress",
		Data: sess,
	})
}

func (e *Engine) publishEvent(ev StreamEvent) {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	ev.Seq = e.eventSeq.Add(1)
	for ch := range e.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (e *Engine) notify() {
	select {
	case e.notifyCh <- struct{}{}:
	default:
	}
	e.publishEvent(StreamEvent{Type: "inbox_updated"})
}

// CancelInboxItem cancels a single queued inbox wakeup item and broadcasts queue updates.
func (e *Engine) CancelInboxItem(id int64, reason string) (InboxEvent, bool, error) {
	if e == nil || e.store == nil {
		return InboxEvent{}, false, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, cancelled, err := e.store.CancelInboxItem(id, cmp.Or(strings.TrimSpace(reason), "cancelled by user"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return InboxEvent{}, false, newErr("inbox item not found", http.StatusNotFound)
		}
		return InboxEvent{}, false, err
	}
	if cancelled {
		e.publishEvent(StreamEvent{
			Type:      "inbox_updated",
			ChannelID: item.ChannelID,
			TopicID:   item.TopicID,
			Data:      map[string]any{"action": "cancelled", "id": id, "status": "cancelled"},
		})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: item.ChannelID, TopicID: item.TopicID})
	}
	return item, cancelled, nil
}

// EnqueueUserMessageWithTopic stores a user message with explicit topic, reply, or new-topic options.
func (e *Engine) EnqueueUserMessageWithTopic(channelID, content string, opts UserMessageOptions) (Message, InboxEvent, error) {
	if strings.TrimSpace(opts.Source) == "" {
		opts.Source = "web"
	}
	msg, ev, _, err := e.enqueueMessageInternal(channelID, content, opts)
	return msg, ev, err
}

func (e *Engine) buildAttachmentWidgets(channelID string, cleanIDs []string, content string) ([]WidgetPayload, string, error) {
	if len(cleanIDs) == 0 {
		return nil, content, nil
	}
	entries := make([]any, 0, len(cleanIDs))
	for _, id := range cleanIDs {
		f, fErr := e.store.GetFile(id)
		if fErr != nil {
			return nil, content, fErr
		}
		if f.ChannelID != channelID {
			return nil, content, newErr(fmt.Sprintf("file %q belongs to channel #%s", id, f.ChannelID), http.StatusBadRequest)
		}
		entries = append(entries, fileWidgetEntry(*f))
	}
	widgets := []WidgetPayload{{
		Kind: "files",
		Data: map[string]any{"files": entries},
	}}
	if content == "" {
		content = "Please inspect the attached file(s)."
	}
	return widgets, content, nil
}

func (e *Engine) resolveEnqueueTopic(ch *Channel, content string, opts UserMessageOptions) (string, string, []string, error) {
	if ch.ID == "events" {
		return "", content, nil, nil
	}
	allTopics, _ := e.store.ListTopics(ch.ID, ch.ContextEpoch, true)
	slugAliases := e.store.ListTopicAliases(ch.ID, ch.ContextEpoch)
	parsed := parseTopicInputWithAliases(content, allTopics, slugAliases, e.Config().Models.Aliases)
	content = parsed.CleanedText
	referencedIDs := parsed.ReferencedIDs
	replyToID := opts.ReplyToID

	switch {
	case strings.TrimSpace(opts.TopicID) != "":
		top, err := e.store.GetTopic(opts.TopicID)
		if err != nil {
			return "", content, referencedIDs, err
		}
		if top.ChannelID != ch.ID {
			return "", content, referencedIDs, newErr(fmt.Sprintf("topic %q belongs to #%s", top.ID, top.ChannelID), http.StatusBadRequest)
		}
		e.warnErr("touch topic failed", e.store.TouchTopic(top.ID, "", true), "topic_id", top.ID)
		return top.ID, content, referencedIDs, nil
	case replyToID > 0:
		parent, err := e.store.GetMessageByID(replyToID)
		if err != nil {
			return "", content, referencedIDs, err
		}
		if parent.ChannelID != ch.ID {
			return "", content, referencedIDs, newErr(fmt.Sprintf("reply target message %d belongs to #%s", replyToID, parent.ChannelID), http.StatusBadRequest)
		}
		if parent.TopicID != "" {
			e.warnErr("touch parent topic failed", e.store.TouchTopic(parent.TopicID, "", true), "topic_id", parent.TopicID)
			return parent.TopicID, content, referencedIDs, nil
		}
		if created, cErr := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        makeInitialTopicTitle(parent.Content, e.Config().Models.Aliases),
			Summary:      truncateText(parent.Content, 160),
			Model:        strings.TrimSpace(opts.ModelOverride),
			Status:       TopicStatusOngoing,
		}); cErr == nil {
			e.warnErr("set parent message topic failed", e.store.SetMessageTopic(parent.ID, created.ID), "message_id", parent.ID, "topic_id", created.ID)
			return created.ID, content, referencedIDs, nil
		}
		return "", content, referencedIDs, nil
	case parsed.TargetTopic != nil:
		e.warnErr("touch parsed target topic failed", e.store.TouchTopic(parsed.TargetTopic.ID, "", true), "topic_id", parsed.TargetTopic.ID)
		return parsed.TargetTopic.ID, content, referencedIDs, nil
	case opts.ForceNewTopic || parsed.ForceNew:
		created, err := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        makeInitialTopicTitle(content, e.Config().Models.Aliases),
			Summary:      truncateText(content, 160),
			Model:        strings.TrimSpace(opts.ModelOverride),
			Status:       TopicStatusOngoing,
		})
		if err != nil {
			return "", content, referencedIDs, err
		}
		return created.ID, content, referencedIDs, nil
	default:
		return "", content, referencedIDs, nil
	}
}

func normalizeSandboxMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return "", nil
	case "force", "off":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", newErr(fmt.Sprintf("invalid sandbox_mode %q (expected auto, force, or off)", raw), http.StatusBadRequest)
	}
}

func (e *Engine) applyWidgetActionOnEnqueue(ctx context.Context, opts *UserMessageOptions, source string) error {
	if opts == nil || opts.WidgetAction == nil || opts.WidgetAction.MessageID <= 0 {
		return nil
	}
	if opts.ReplyToID <= 0 {
		opts.ReplyToID = opts.WidgetAction.MessageID
	}
	_, err := e.ResolveWidgetActionBySelection(ctx, *opts.WidgetAction, source, opts.SkipDiscordExternalID)
	return err
}

func (e *Engine) supersedeWidgetActionsOnEnqueue(ctx context.Context, channelID, topicID string, sel *WidgetActionSelection, msgID int64, source string) {
	var excludeWidgetMsgID int64
	if sel != nil {
		excludeWidgetMsgID = sel.MessageID
	}
	e.SupersedeOpenWidgetActionsOnReply(ctx, channelID, topicID, excludeWidgetMsgID, msgID, source)
}

func (e *Engine) enqueueMessageInternal(channelID, content string, opts UserMessageOptions) (Message, InboxEvent, bool, error) {
	return e.enqueueMessageWithContext(context.Background(), channelID, content, opts)
}

func (e *Engine) enqueueMessageWithContext(ctx context.Context, channelID, content string, opts UserMessageOptions) (Message, InboxEvent, bool, error) {
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")
	content = strings.TrimSpace(content)
	sandboxMode, sbErr := normalizeSandboxMode(opts.SandboxMode)
	if sbErr != nil {
		return Message{}, InboxEvent{}, false, sbErr
	}
	deliveryMode, dmErr := normalizeDeliveryMode(opts.DeliveryMode)
	if dmErr != nil {
		return Message{}, InboxEvent{}, false, dmErr
	}
	source := cmp.Or(strings.TrimSpace(opts.Source), "web")
	externalID := strings.TrimSpace(opts.ExternalID)
	cleanIDs := normalizeStringListOrdered(opts.FileIDs)
	if content == "" && len(cleanIDs) == 0 {
		return Message{}, InboxEvent{}, false, newErr("message content is required", http.StatusBadRequest)
	}
	if externalID != "" && e.store.HasExternalMessage(source, externalID) {
		return Message{}, InboxEvent{}, false, nil
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	widgets, content, err := e.buildAttachmentWidgets(channelID, cleanIDs, content)
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}

	if err := e.applyWidgetActionOnEnqueue(ctx, &opts, source); err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	replyToID := opts.ReplyToID
	topicID, content, referencedIDs, err := e.resolveEnqueueTopic(ch, content, opts)
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}

	msg, err := e.store.AppendMessage(Message{
		ChannelID:    channelID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      topicID,
		ReplyToID:    replyToID,
		Role:         "user",
		Content:      content,
		Widgets:      widgets,
		Source:       source,
		ExternalID:   externalID,
	})
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	e.supersedeWidgetActionsOnEnqueue(ctx, channelID, topicID, opts.WidgetAction, msg.ID, source)
	if err := e.attachMessageFiles(channelID, topicID, msg.ID, cleanIDs); err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	if topicID != "" {
		e.warnErr("touch topic failed on enqueue", e.store.TouchTopic(topicID, truncateText(content, 160), true), "topic_id", topicID)
		e.clearTopicNeedsUser(topicID)
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: channelID, TopicID: topicID})
	}
	e.publishEvent(StreamEvent{Type: "message.created", ChannelID: channelID, TopicID: topicID, Data: msg})
	e.recordImplicitEnqueueReadReceipt(channelID, topicID, source, replyToID, msg.ID)
	if topicID != "" {
		e.warnErr("cancel pending topic approvals failed", e.store.CancelPendingTopicApprovalsByTool(channelID, topicID, FrontierEscalationTool), "channel_id", channelID, "topic_id", topicID)
	} else {
		e.warnErr("cancel pending channel approvals failed", e.store.CancelPendingTopicApprovalsByTool(channelID, "", FrontierEscalationTool), "channel_id", channelID)
	}

	dedupe := ""
	if externalID != "" {
		dedupe = source + ":" + externalID
	}
	payload := e.buildEnqueueInboxPayload(msg.ID, content, source, externalID, sandboxMode, deliveryMode, replyToID, cleanIDs, referencedIDs, opts)
	ev, _, err := e.store.EnqueueInboxTopic(channelID, topicID, "chat", dedupe, payload, opts.ModelOverride)
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	e.notify()
	return msg, ev, true, nil
}

func (e *Engine) buildEnqueueInboxPayload(
	msgID int64,
	content, source, externalID, sandboxMode, deliveryMode string,
	replyToID int64,
	fileIDs, referencedIDs []string,
	opts UserMessageOptions,
) map[string]any {
	payload := map[string]any{
		"message_id": msgID,
		"content":    content,
		"source":     source,
	}
	if externalID != "" {
		payload["external_id"] = externalID
	}
	if len(fileIDs) > 0 {
		payload["file_ids"] = fileIDs
	}
	if opts.AutoApprove {
		payload["auto_approve"] = true
	}
	if sandboxMode != "" {
		payload["sandbox_mode"] = sandboxMode
	}
	if deliveryMode != "" {
		payload["delivery_mode"] = deliveryMode
	}
	if replyToID > 0 {
		payload["reply_to_id"] = replyToID
	}
	if len(referencedIDs) > 0 {
		payload["referenced_topic_ids"] = referencedIDs
	}
	if opts.UntrustedEvent {
		payload["untrusted_event"] = true
	}
	if cc := e.sanitizeClientContextForPayload(opts.ClientContext); cc != nil {
		payload["client_context"] = cc
	}
	return payload
}

func (e *Engine) attachMessageFiles(channelID, topicID string, msgID int64, fileIDs []string) error {
	if err := e.store.AttachFilesToMessage(channelID, msgID, fileIDs); err != nil {
		return err
	}
	if topicID != "" && len(fileIDs) > 0 {
		_ = e.store.AssignSandboxFilesTopicByFileIDs(channelID, fileIDs, topicID)
	}
	return nil
}

func normalizeStringListOrdered(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	var out []string
	for _, raw := range items {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func (e *Engine) registerCodeApprovalWaiter(approvalID string) <-chan codeApprovalDecision {
	ch := make(chan codeApprovalDecision, 1)
	e.codeAprMu.Lock()
	if e.codeAprWaiters == nil {
		e.codeAprWaiters = make(map[string]chan codeApprovalDecision)
	}
	e.codeAprWaiters[approvalID] = ch
	e.codeAprMu.Unlock()
	return ch
}

func (e *Engine) unregisterCodeApprovalWaiter(approvalID string) {
	e.codeAprMu.Lock()
	delete(e.codeAprWaiters, approvalID)
	e.codeAprMu.Unlock()
}

func (e *Engine) deliverCodeApprovalDecision(approvalID string, dec codeApprovalDecision) bool {
	e.codeAprMu.Lock()
	ch, ok := e.codeAprWaiters[approvalID]
	if ok {
		delete(e.codeAprWaiters, approvalID)
	}
	e.codeAprMu.Unlock()
	if !ok {
		return false
	}
	select {
	case ch <- dec:
	default:
	}
	return true
}

func (e *Engine) cancelPendingApprovals(aprs []Approval, note string) {
	if e == nil || len(aprs) == 0 {
		return
	}
	for _, apr := range aprs {
		e.deliverCodeApprovalDecision(apr.ID, codeApprovalDecision{
			Approved: false,
			Note:     note,
		})
		e.publishEvent(StreamEvent{Type: "approval_decided", ChannelID: apr.ChannelID, TopicID: apr.TopicID, Data: apr})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: apr.ChannelID, TopicID: apr.TopicID})
	}
	e.PublishAttentionUpdated("approval", "", "")
}

// ActiveTopicFrontierGrant returns the currently valid frontier topic grant for (channelID, topicID), if any.
func (e *Engine) ActiveTopicFrontierGrant(channelID, topicID string) *FrontierGrant {
	ch, err := e.store.GetChannel(cmp.Or(strings.TrimSpace(channelID), "general"))
	if err != nil {
		return nil
	}
	g, err := e.store.GetActiveTopicFrontierGrant(ch.ID, topicID, ch.ContextEpoch, time.Now().UTC())
	if err != nil {
		return nil
	}
	return g
}

// RevokeTopicFrontierGrant clears the frontier grant for (channelID, topicID) (or all in channelID if topicID is empty).
func (e *Engine) RevokeTopicFrontierGrant(channelID, topicID string) error {
	clean := cmp.Or(strings.TrimSpace(channelID), "general")
	if err := e.store.DeleteTopicFrontierGrant(clean, topicID); err != nil {
		return err
	}
	e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: clean, TopicID: strings.TrimSpace(topicID)})
	return nil
}

func (e *Engine) nowUTC() time.Time {
	if e != nil {
		e.cfgMu.RLock()
		fn := e.nowFn
		e.cfgMu.RUnlock()
		if fn != nil {
			return fn().UTC()
		}
	}
	return time.Now().UTC()
}

// RetryWithFrontier re-runs a borderline prompt directly on the configured frontier model, optionally granting the topic.
func (e *Engine) RetryWithFrontier(channelID string, replaceMsgID int64, prompt string, grantTopic bool) (InboxEvent, error) {
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return InboxEvent{}, newErr("prompt is required", http.StatusBadRequest)
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return InboxEvent{}, err
	}
	var topicID string
	var replyToID int64
	if replaceMsgID > 0 {
		if orig, mErr := e.store.GetMessageByID(replaceMsgID); mErr == nil && orig != nil && orig.ChannelID == ch.ID {
			topicID = orig.TopicID
			replyToID = orig.ReplyToID
		}
	}
	_ = e.store.CancelPendingTopicApprovalsByTool(ch.ID, topicID, FrontierEscalationTool)
	cfg := e.Config()
	if grantTopic {
		exp := formatTimerUTC(time.Now().Add(time.Duration(cfg.Routing.GrantIdleMinutes) * time.Minute))
		if _, gErr := e.store.UpsertFrontierGrant(FrontierGrant{
			ChannelID:    ch.ID,
			TopicID:      topicID,
			ContextEpoch: ch.ContextEpoch,
			TopicSummary: truncateText(prompt, 160),
			TurnsUsed:    0,
			MaxTurns:     cfg.Routing.GrantMaxTurns,
			CostUSD:      0,
			MaxCostUSD:   cfg.Routing.GrantMaxCostUSD,
			ExpiresAt:    exp,
		}); gErr != nil {
			return InboxEvent{}, gErr
		}
		e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: ch.ID, TopicID: topicID})
	}
	payload := map[string]any{
		"content":              prompt,
		"retry_replace_msg_id": replaceMsgID,
		"use_grant":            grantTopic,
	}
	if replyToID > 0 {
		payload["reply_to_id"] = replyToID
	}
	ev, _, err := e.store.EnqueueInboxTopic(ch.ID, topicID, "chat", "", payload, cfg.Models.Frontier)
	if err != nil {
		return InboxEvent{}, err
	}
	e.notify()
	return ev, nil
}

// UpsertChannel creates or updates a Fleet channel and triggers Discord auto-sync if needed.
func (e *Engine) UpsertChannel(ctx context.Context, id, title, description, model string) (Channel, error) {
	ch, err := e.store.UpsertChannel(id, title, description, model)
	if err != nil {
		return Channel{}, err
	}
	e.publishEvent(StreamEvent{
		Type:      "channels_updated",
		ChannelID: ch.ID,
		Data:      map[string]any{"channel": ch},
	})
	d := e.Config().Discord
	if d.Enabled && (d.AutoSyncChannels == nil || *d.AutoSyncChannels) && d.Channels[ch.ID] == "" {
		e.spawnBG(ctx, 10*time.Second, func(syncCtx context.Context) {
			_, _ = e.SyncDiscordChannels(syncCtx)
		})
	}
	return ch, nil
}

// DeleteChannel cancels active work in id, deletes the channel, removes any Discord mapping, and broadcasts channels_updated.
func (e *Engine) DeleteChannel(ctx context.Context, id string) error {
	cleanID := normalizeChannelIDValue(id)
	if cleanID == "" {
		return newErr("channel id is required", http.StatusBadRequest)
	}
	if cleanID == "general" || cleanID == "events" {
		return newErr(fmt.Sprintf("system channel %q cannot be deleted", cleanID), http.StatusBadRequest)
	}
	_, _, _ = e.CancelChannelRun(cleanID, true)
	if err := e.store.DeleteChannel(cleanID); err != nil {
		return err
	}
	if e.removeDeletedChannelConfig(cleanID) {
		e.notifyDiscordReload()
	}
	e.publishEvent(StreamEvent{
		Type:      "channels_updated",
		ChannelID: cleanID,
		Data:      map[string]any{"deleted": true, "channel_id": cleanID},
	})
	_ = ctx
	return nil
}

// ResetChannel starts a fresh context epoch and optionally clears channel message history,
// leaving long-term Vault Observational Memory and Fleet shared memory untouched.
func (e *Engine) ResetChannel(id string, clearHistory bool) (Channel, error) {
	return e.resetChannelInternal(context.Background(), id, clearHistory, "web")
}

func (e *Engine) resetChannelInternal(ctx context.Context, id string, clearHistory bool, origin string) (Channel, error) {
	_, _, _ = e.CancelChannelRun(id, true)
	var pendingMsgs []Message
	if msgs, err := e.store.ListUnobservedMessages(id, 200); err == nil {
		pendingMsgs = msgs
	}
	var existingAuthGrants []AuthGrant
	if e.store != nil {
		existingAuthGrants = e.ListActiveAuthGrants(id)
	}
	e.ResolveOpenWidgetActionsForChannel(ctx, id, uidsl.WidgetActionStatusExpired, "Channel reset", origin)
	ch, err := e.store.ResetChannelContext(id, clearHistory)
	if err != nil {
		return Channel{}, err
	}
	for _, ag := range existingAuthGrants {
		e.logAuthEvent(
			"hitl.grant_ended",
			ag.ChannelID,
			ag.TopicID,
			cmp.Or(ag.ApprovalID, ag.ChannelID),
			"Domain authorization grant ended",
			fmt.Sprintf("%s %s grant ended (channel reset) — Purpose: %s", ag.Domain, ag.Mode, cmp.Or(ag.Purpose, "(none)")),
			map[string]any{
				"channel_id":  ag.ChannelID,
				"topic_id":    ag.TopicID,
				"domain":      ag.Domain,
				"mode":        ag.Mode,
				"scope":       ag.Scope,
				"purpose":     ag.Purpose,
				"approval_id": ag.ApprovalID,
				"reason":      "channel_reset",
			},
		)
	}
	e.publishEvent(StreamEvent{
		Type:      "channel_reset",
		ChannelID: ch.ID,
		Data:      map[string]any{"channel": ch, "cleared": clearHistory},
	})
	e.publishEvent(StreamEvent{
		Type:      "attention_updated",
		ChannelID: ch.ID,
		Data:      map[string]any{"kind": "channel", "channel_id": ch.ID},
	})
	e.flushObserverOnReset(ctx, ch.ID, pendingMsgs, clearHistory)
	e.clearActiveMCPServers(ch.ID, "")
	if origin != "discord" {
		cfg := e.Config()
		if cfg.Discord.Enabled && cfg.Discord.Channels[ch.ID] != "" {
			e.spawnBG(ctx, 15*time.Second, func(postCtx context.Context) {
				e.postDiscordContextCleared(postCtx, cfg, ch, origin, clearHistory)
			})
		}
	}
	return ch, nil
}

func cloneActiveRun(r ActiveRun) ActiveRun {
	r.ActiveTools = slices.Clone(r.ActiveTools)
	r.Steps = slices.Clone(r.Steps)
	r.Notes = slices.Clone(r.Notes)
	return r
}

// ActiveRuns returns a sorted snapshot of all currently running topic/channel turns.
func (e *Engine) ActiveRuns() []ActiveRun {
	e.runMu.Lock()
	defer e.runMu.Unlock()
	if len(e.activeRuns) == 0 {
		return []ActiveRun{}
	}
	out := make([]ActiveRun, 0, len(e.activeRuns))
	for _, entry := range e.activeRuns {
		out = append(out, cloneActiveRun(entry.ActiveRun))
	}
	slices.SortFunc(out, func(a, b ActiveRun) int {
		if c := cmp.Compare(a.ChannelID, b.ChannelID); c != 0 {
			return c
		}
		return cmp.Compare(a.EventID, b.EventID)
	})
	return out
}

// ActiveRunsForChannel returns all currently running turns in channelID.
func (e *Engine) ActiveRunsForChannel(channelID string) []ActiveRun {
	clean := cmp.Or(strings.TrimSpace(channelID), "general")
	e.runMu.Lock()
	defer e.runMu.Unlock()
	var out []ActiveRun
	for _, entry := range e.activeRuns {
		if entry.ChannelID == clean {
			out = append(out, cloneActiveRun(entry.ActiveRun))
		}
	}
	slices.SortFunc(out, func(a, b ActiveRun) int {
		return cmp.Compare(a.EventID, b.EventID)
	})
	return out
}

// ActiveRun returns a snapshot of the first currently running turn for channelID, or nil if idle.
func (e *Engine) ActiveRun(channelID string) *ActiveRun {
	runs := e.ActiveRunsForChannel(channelID)
	if len(runs) == 0 {
		return nil
	}
	cp := runs[0]
	return &cp
}

// ActiveRunForTopic returns a snapshot of the currently running turn for (channelID, topicID), or nil if idle.
func (e *Engine) ActiveRunForTopic(channelID, topicID string) *ActiveRun {
	key := runKey(channelID, topicID)
	e.runMu.Lock()
	defer e.runMu.Unlock()
	entry, ok := e.activeRuns[key]
	if !ok {
		return nil
	}
	cp := cloneActiveRun(entry.ActiveRun)
	return &cp
}

func runIDOfEvent(eventID int64) string {
	if eventID > 0 {
		return fmt.Sprintf("ev-%d", eventID)
	}
	return ""
}

func (e *Engine) activeRunSnapshot(key string) (ActiveRun, bool) {
	e.runMu.Lock()
	defer e.runMu.Unlock()
	entry, ok := e.activeRuns[key]
	if !ok {
		return ActiveRun{}, false
	}
	return cloneActiveRun(entry.ActiveRun), true
}

func (e *Engine) activeRunID(key string, eventID int64) string {
	if snap, ok := e.activeRunSnapshot(key); ok && snap.RunID != "" {
		return snap.RunID
	}
	if rid := runIDOfEvent(eventID); rid != "" {
		return rid
	}
	return key
}

func (e *Engine) updateActiveRun(key string, fn func(*ActiveRun)) {
	e.runMu.Lock()
	if entry, ok := e.activeRuns[key]; ok {
		fn(&entry.ActiveRun)
	}
	e.runMu.Unlock()
}

func (e *Engine) clearActiveRunByEvent(eventID int64) (ActiveRun, bool) {
	if eventID <= 0 {
		return ActiveRun{}, false
	}
	var cleared ActiveRun
	var removed bool
	e.runMu.Lock()
	for k, cur := range e.activeRuns {
		if cur.EventID == eventID {
			cleared = cloneActiveRun(cur.ActiveRun)
			delete(e.activeRuns, k)
			removed = true
		}
	}
	e.runMu.Unlock()
	return cleared, removed
}

func (e *Engine) rekeyActiveRunByEvent(eventID int64, channelID, topicID, topicTitle, triggerPreview, phase string) (ActiveRun, bool) {
	if eventID <= 0 {
		return ActiveRun{}, false
	}
	newKey := runKey(channelID, topicID)
	e.runMu.Lock()
	defer e.runMu.Unlock()
	var oldKey string
	var entry *activeRunEntry
	for k, cur := range e.activeRuns {
		if cur.EventID == eventID {
			oldKey = k
			entry = cur
			break
		}
	}
	if entry == nil {
		return ActiveRun{}, false
	}
	if entry.RunID == "" {
		entry.RunID = runIDOfEvent(eventID)
	}
	if topicID != "" {
		entry.TopicID = topicID
	}
	if topicTitle != "" {
		entry.TopicTitle = topicTitle
	}
	if triggerPreview != "" {
		entry.TriggerPreview = triggerPreview
	}
	if phase != "" {
		entry.Phase = phase
	}
	if oldKey != newKey {
		delete(e.activeRuns, oldKey)
		e.activeRuns[newKey] = entry
	}
	return cloneActiveRun(entry.ActiveRun), true
}

// CancelChannelRun cancels all active turns in channelID and optionally cancels queued inbox items.
func (e *Engine) CancelChannelRun(channelID string, clearQueued bool) (bool, int64, error) {
	return e.CancelTopicRun(channelID, "", clearQueued)
}

// CancelTopicRun cancels active turn(s) for topicID in channelID (or all turns in channelID if topicID is empty).
func (e *Engine) CancelTopicRun(channelID, topicID string, clearQueued bool) (bool, int64, error) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	e.runMu.Lock()
	var cancels []context.CancelFunc
	if cleanTop != "" {
		if entry, ok := e.activeRuns[runKey(cleanCh, cleanTop)]; ok && entry.cancel != nil {
			cancels = append(cancels, entry.cancel)
		}
	} else {
		for _, entry := range e.activeRuns {
			if entry.ChannelID == cleanCh && entry.cancel != nil {
				cancels = append(cancels, entry.cancel)
			}
		}
	}
	e.runMu.Unlock()

	for _, fn := range cancels {
		fn()
	}
	ok := len(cancels) > 0
	var cancelledQueued int64
	if clearQueued {
		var err error
		cancelledQueued, err = e.store.CancelTopicQueuedInbox(cleanCh, cleanTop, "cancelled by user")
		if err != nil {
			return ok, 0, err
		}
	}
	if cancelledQueued > 0 {
		e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: cleanCh, TopicID: cleanTop})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: cleanCh, TopicID: cleanTop})
	}
	return ok, cancelledQueued, nil
}

func (e *Engine) busyRunKeysSnapshot() (map[string]struct{}, int) {
	e.runMu.Lock()
	defer e.runMu.Unlock()
	busy := make(map[string]struct{}, len(e.activeRuns))
	for k := range e.activeRuns {
		busy[k] = struct{}{}
	}
	return busy, len(e.activeRuns)
}

func (e *Engine) runWorker(ctx context.Context) {
	defer e.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		busy, activeCount := e.busyRunKeysSnapshot()
		if activeCount >= maxConcurrentWorkers {
			e.waitWorkerWake(ctx)
			continue
		}
		ev, err := e.store.ClaimNextInbox(busy)
		if err != nil || ev == nil {
			e.waitWorkerWake(ctx)
			continue
		}
		e.launchInboxTurn(ctx, *ev)
	}
}

func (e *Engine) waitWorkerWake(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-e.notifyCh:
	case <-time.After(2 * time.Second):
	}
}

func (e *Engine) launchInboxTurn(parent context.Context, ev InboxEvent) {
	turnCtx, turnCancel := context.WithCancel(parent)
	initKey := runKey(ev.ChannelID, ev.TopicID)
	runID := runIDOfEvent(ev.ID)
	topicTitle := ""
	if ev.TopicID != "" {
		if t, err := e.store.GetTopic(ev.TopicID); err == nil && t != nil {
			topicTitle = t.Title
		}
	}
	var triggerPayload map[string]any
	_ = json.Unmarshal([]byte(ev.PayloadJSON), &triggerPayload)
	triggerPreview := truncateText(strings.TrimSpace(cmp.Or(strArg(triggerPayload, "content"), strArg(triggerPayload, "prompt"))), 90)
	entry := &activeRunEntry{
		RunID:          runID,
		EventID:        ev.ID,
		ChannelID:      ev.ChannelID,
		TopicID:        ev.TopicID,
		TopicTitle:     topicTitle,
		Source:         ev.Source,
		TriggerPreview: triggerPreview,
		Phase:          "routing",
		MaxRounds:      e.effectiveMaxToolRounds(),
		StartedAt:      registry.NowISO(),
		cancel:         turnCancel,
	}
	e.runMu.Lock()
	e.activeRuns[initKey] = entry
	startSnap := cloneActiveRun(entry.ActiveRun)
	e.runMu.Unlock()
	e.publishEvent(StreamEvent{
		Type:      "run.started",
		RunID:     runID,
		ChannelID: ev.ChannelID,
		TopicID:   ev.TopicID,
		Data:      startSnap,
	})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID})
	e.publishEvent(StreamEvent{
		Type:      "inbox_updated",
		ChannelID: ev.ChannelID,
		TopicID:   ev.TopicID,
		Data:      map[string]any{"id": ev.ID, "status": "running"},
	})

	e.wg.Go(func() {
		terminalStatus := "completed"
		defer func() {
			turnCancel()
			removedRun, removed := e.clearActiveRunByEvent(ev.ID)
			if removed {
				e.publishEvent(StreamEvent{
					Type:      "run.ended",
					RunID:     cmp.Or(removedRun.RunID, runID),
					ChannelID: ev.ChannelID,
					TopicID:   cmp.Or(removedRun.TopicID, ev.TopicID),
					Data:      map[string]any{"status": terminalStatus, "event_id": ev.ID},
				})
				e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ev.ChannelID, TopicID: removedRun.TopicID})
			}
			e.notify()
		}()

		runErr := e.processInboxEvent(turnCtx, ev)
		switch {
		case errors.Is(runErr, errRequeuedForBusyTopic):
			terminalStatus = "requeued"
			return
		case errors.Is(runErr, errSplitDispatched):
			terminalStatus = "split"
			e.warnErr("finish inbox done failed", e.store.FinishInbox(ev.ID, "done", ""), "event_id", ev.ID)
			e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID, Data: map[string]any{"id": ev.ID, "status": "done"}})
		case runErr == nil:
			e.warnErr("finish inbox done failed", e.store.FinishInbox(ev.ID, "done", ""), "event_id", ev.ID)
			e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID, Data: map[string]any{"id": ev.ID, "status": "done"}})
		case parent.Err() != nil && (errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded)):
			// Graceful daemon shutdown interrupted this turn: keep status='running'
			// so RecoverRunningInbox() requeues and completes it on restart.
			terminalStatus = "interrupted"
			return
		case errors.Is(runErr, context.Canceled) && parent.Err() == nil:
			e.warnErr("finish inbox cancelled failed", e.store.FinishInbox(ev.ID, "cancelled", "cancelled by user"), "event_id", ev.ID)
			e.warnErr("finish run cancelled failed", e.store.FinishRunByInboxEvent(ev.ID, RunStatusCancelled), "event_id", ev.ID)
			removedRun, _ := e.clearActiveRunByEvent(ev.ID)
			finalTopic := cmp.Or(removedRun.TopicID, ev.TopicID)
			e.publishEvent(StreamEvent{
				Type:      "run.ended",
				RunID:     cmp.Or(removedRun.RunID, runID),
				ChannelID: ev.ChannelID,
				TopicID:   finalTopic,
				Data:      map[string]any{"status": "cancelled", "event_id": ev.ID},
			})
			e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ev.ChannelID, TopicID: finalTopic})
			e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID, Data: map[string]any{"id": ev.ID, "status": "cancelled"}})
		default:
			e.warnErr("finish inbox failed", e.store.FinishInbox(ev.ID, "failed", runErr.Error()), "event_id", ev.ID)
			e.warnErr("finish run failed", e.store.FinishRunByInboxEvent(ev.ID, RunStatusFailed), "event_id", ev.ID)
			removedRun, _ := e.clearActiveRunByEvent(ev.ID)
			finalTopic := cmp.Or(removedRun.TopicID, ev.TopicID)
			e.publishEvent(StreamEvent{
				Type:      "run.ended",
				RunID:     cmp.Or(removedRun.RunID, runID),
				ChannelID: ev.ChannelID,
				TopicID:   finalTopic,
				Data:      map[string]any{"status": "error", "error": runErr.Error(), "event_id": ev.ID},
			})
			e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ev.ChannelID, TopicID: finalTopic})
			e.publishEvent(StreamEvent{Type: "inbox_updated", ChannelID: ev.ChannelID, TopicID: ev.TopicID, Data: map[string]any{"id": ev.ID, "status": "failed"}})
		}
	})
}

func (e *Engine) runScheduler(ctx context.Context) {
	defer e.wg.Done()
	lastHeartbeat := time.Now().Add(-time.Hour)
	lastObserverCheck := time.Now().Add(-observerCheckInterval)
	var tickCount int
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			tickCount++
			e.runSchedulerTick(ctx, now, tickCount, &lastHeartbeat, &lastObserverCheck)
		}
	}
}

// PruneSandboxWorkspaces removes sandbox /work/in and /work/out files older than the configured retention period.
func (e *Engine) PruneSandboxWorkspaces(now time.Time) SandboxCleanupStats {
	if e.sandbox == nil {
		return SandboxCleanupStats{}
	}
	days := effectiveSandboxRetentionDays(e.Config().Sandbox)
	if days <= 0 {
		return SandboxCleanupStats{}
	}
	stats, removed := e.sandbox.PruneOldFiles(now, time.Duration(days)*24*time.Hour, "")
	for ch, rels := range removed {
		_ = e.store.DeleteSandboxFileMeta(ch, rels...)
	}
	return stats
}

func (e *Engine) runSchedulerTick(ctx context.Context, now time.Time, tickCount int, lastHeartbeat, lastObserverCheck *time.Time) {
	e.SweepExpiredWidgetActions(ctx, now)
	cfg := e.Config()
	if e.sandbox != nil && tickCount%120 == 2 {
		e.PruneSandboxWorkspaces(now)
	}
	if tickCount%120 == 3 && e.store != nil {
		stepCut := formatTimerUTC(now.Add(-runStepRetention))
		runCut := formatTimerUTC(now.Add(-runRowRetention))
		_, pruneErr := e.store.PruneOldRuns(stepCut, runCut)
		e.warnErr("prune old runs failed", pruneErr)
	}
	if tickCount%10 == 1 {
		e.SyncAllVaultIndexes(ctx)
	}
	if !cfg.Enabled || (strings.TrimSpace(cfg.APIKey) == "" && strings.TrimSpace(cfg.APIKeyOPRef) == "" && !cfg.LocalLLM.Enabled) {
		if e.deps != nil {
			e.deps.SweepStaleAgents(now)
		}
		return
	}
	e.runEventSweeps(ctx, now, tickCount)
	e.runPullSources(ctx, e.EffectiveInboxConfig(), now)
	e.maybeRunTriageSweep(ctx, now)
	e.FlushDeferredOutboxNotifications(ctx, now)
	e.FlushPendingRuleDebounces(ctx, now)
	e.FlushPendingIdleChecks(ctx, now)
	e.dispatchDueTimers(ctx, now)
	e.sweepNotifyJobs(ctx, now, tickCount)
	e.dispatchDueNotifyJobs(ctx, now)
	e.maybeScheduleStreamLearn(ctx, now)
	if cfg.ObserverIdleMinutes > 0 && now.Sub(*lastObserverCheck) >= observerCheckInterval {
		*lastObserverCheck = now
		e.maybeScheduleIdleObserve(ctx, cfg, now)
	}
	if tickCount%4 == 0 {
		e.maybeEmitTopicLifecycleEvent(ctx, cfg, now)
	}
	e.maybeScheduleHeartbeatAndDigest(ctx, cfg, now, lastHeartbeat)
}

// UpsertTimer validates any topic binding, persists a scheduled timer, and broadcasts topic updates.
func (e *Engine) UpsertTimer(t Timer) (Timer, error) {
	if cleanTopic := strings.TrimSpace(t.TopicID); cleanTopic != "" {
		top, err := e.store.GetTopic(cleanTopic)
		if err != nil {
			return Timer{}, err
		}
		if cleanCh := strings.TrimSpace(t.ChannelID); cleanCh != "" && cleanCh != top.ChannelID {
			return Timer{}, newErr(fmt.Sprintf("topic %q belongs to #%s", top.ID, top.ChannelID), http.StatusBadRequest)
		}
		t.ChannelID = top.ChannelID
		t.TopicID = top.ID
	}
	saved, err := e.store.UpsertTimer(t)
	if err != nil {
		return Timer{}, err
	}
	e.publishEvent(StreamEvent{
		Type:      "timers_updated",
		ChannelID: saved.ChannelID,
		TopicID:   saved.TopicID,
		Data:      map[string]any{"action": "upserted", "id": saved.ID},
	})
	if saved.TopicID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: saved.ChannelID, TopicID: saved.TopicID})
	}
	return saved, nil
}

// DeleteTimer removes a scheduled timer by ID and updates any bound topic.
func (e *Engine) DeleteTimer(id string) error {
	cleanID := strings.TrimSpace(id)
	tmr, _ := e.store.GetTimer(cleanID)
	if err := e.store.DeleteTimer(cleanID); err != nil {
		return err
	}
	chID, topID := "", ""
	if tmr != nil {
		chID = tmr.ChannelID
		topID = tmr.TopicID
	}
	e.publishEvent(StreamEvent{
		Type:      "timers_updated",
		ChannelID: chID,
		TopicID:   topID,
		Data:      map[string]any{"action": "deleted", "id": cleanID},
	})
	if topID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: chID, TopicID: topID})
	}
	return nil
}

func (e *Engine) timerTopicValid(t Timer) bool {
	if t.TopicID == "" {
		return true
	}
	top, tErr := e.store.GetTopic(t.TopicID)
	ch, cErr := e.store.GetChannel(t.ChannelID)
	if tErr != nil || cErr != nil || top == nil || ch == nil {
		return false
	}
	return top.ChannelID == ch.ID && top.ContextEpoch == ch.ContextEpoch && top.Status == TopicStatusOngoing
}

func buildTimerInboxPrompt(t Timer, now time.Time, finalRun bool) string {
	runNum := t.RunCount + 1
	runInfo := fmt.Sprintf("run %d", runNum)
	if t.MaxRuns > 0 {
		runInfo = fmt.Sprintf("run %d/%d", runNum, t.MaxRuns)
	}
	meta := []string{
		fmt.Sprintf("Scheduled timer %q (id=%s, kind=%s, %s, now=%s)", t.Name, t.ID, t.ScheduleKind, runInfo, formatTimerUTC(now)),
	}
	if t.ExpiresAt != "" {
		meta = append(meta, "expires_at="+t.ExpiresAt)
	}
	if finalRun && t.ScheduleKind != "once" {
		meta = append(meta, "final_run=true (timer will auto-disable after this turn)")
	}
	var b strings.Builder
	b.WriteString(strings.Join(meta, "; "))
	b.WriteString("\nTask: ")
	b.WriteString(t.Prompt)
	b.WriteString("\nInstructions: ")
	switch {
	case t.ScheduleKind == "once":
		b.WriteString("Execute the check/reminder and report concisely. Call `set_turn_alert(level=\"ping\", reason=\"...\")` if user attention is needed.")
	case finalRun:
		b.WriteString("This is the final scheduled run (run limit or TTL reached). Execute the check and report concisely; if the condition is still unmet, let the user know the scheduled check ended. Call `set_turn_alert(level=\"ping\", reason=\"...\")` if user attention is needed.")
	case t.TopicID != "" || t.MaxRuns > 0 || t.ExpiresAt != "" || t.ScheduleKind == "interval":
		fmt.Fprintf(&b, "If the condition is not yet met and nothing urgent changed, reply exact `%s` (suppressed silently). When the condition is met or needs user action, call `timer_cancel(id=%q)` to stop further checks, report concisely, and call `set_turn_alert(level=\"ping\", reason=\"...\")` if the user should be pinged.", SilentTurnToken, t.ID)
	default:
		fmt.Fprintf(&b, "Execute the scheduled task concisely, or reply exact `%s` if everything is routine.", SilentTurnToken)
	}
	return b.String()
}

func (e *Engine) dispatchDueTimers(ctx context.Context, now time.Time) {
	nowISO := formatTimerUTC(now)
	due, err := e.store.DueTimers(nowISO)
	if err != nil {
		return
	}
	for _, t := range due {
		if (t.ExpiresAt != "" && nowISO > t.ExpiresAt) || (t.MaxRuns > 0 && t.RunCount >= t.MaxRuns) {
			_ = e.store.DisableTimer(t.ID)
			e.publishEvent(StreamEvent{
				Type:      "timers_updated",
				ChannelID: t.ChannelID,
				TopicID:   t.TopicID,
				Data:      map[string]any{"action": "disabled", "id": t.ID},
			})
			if t.TopicID != "" {
				e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: t.ChannelID, TopicID: t.TopicID})
			}
			continue
		}
		if !e.timerTopicValid(t) {
			_ = e.store.DisableTimer(t.ID)
			e.publishEvent(StreamEvent{
				Type:      "timers_updated",
				ChannelID: t.ChannelID,
				TopicID:   t.TopicID,
				Data:      map[string]any{"action": "disabled", "id": t.ID},
			})
			continue
		}
		_, keepGoing := nextTimerRunAfter(t, now)
		finalRun := !keepGoing
		dedupe := fmt.Sprintf("tmr:%s:%s", t.ID, nowISO)
		chID := cmp.Or(strings.TrimSpace(t.ChannelID), "general")
		if chID == "events" {
			chID = "general"
		}
		evPayload := map[string]any{
			"timer_id":   t.ID,
			"timer_name": t.Name,
			"channel_id": chID,
			"topic_id":   t.TopicID,
			"model":      t.Model,
			"dedupe_key": dedupe,
			"final_run":  finalRun,
			"prompt":     buildTimerInboxPrompt(t, now, finalRun),
		}
		e.warnErr("mark timer run failed", e.store.MarkTimerRun(t, now), "timer_id", t.ID)
		e.publishEvent(StreamEvent{
			Type:      "timers_updated",
			ChannelID: chID,
			TopicID:   t.TopicID,
			Data:      map[string]any{"action": "ran", "id": t.ID},
		})
		if t.TopicID != "" && finalRun {
			e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: chID, TopicID: t.TopicID})
		}
		e.emitScheduledEvent(ctx, events.Event{
			Type:        "schedule.timer_due",
			Severity:    "info",
			Source:      "scheduler",
			Actor:       t.ID,
			Subject:     cmp.Or(t.TopicID, chID),
			ChannelHint: chID,
			DedupeKey:   "sched-" + dedupe,
			Title:       fmt.Sprintf("Timer due: %s", t.Name),
			Summary:     truncateText(t.Prompt, 200),
			Payload:     evPayload,
			CreatedAt:   nowISO,
		})
	}
}

func (e *Engine) defaultDigestChannel(cfg Config) string {
	if ch := normalizeChannelIDValue(cfg.Events.Proactive.DigestChannel); ch != "" && ch != "events" {
		if existing, err := e.store.GetChannel(ch); err == nil && existing != nil {
			return existing.ID
		}
	}
	return "general"
}

func (e *Engine) maybeScheduleHeartbeatAndDigest(ctx context.Context, cfg Config, now time.Time, lastHeartbeat *time.Time) {
	digestCh := e.defaultDigestChannel(cfg)
	if cfg.HeartbeatIntervalMinutes > 0 && now.Sub(*lastHeartbeat) >= time.Duration(cfg.HeartbeatIntervalMinutes)*time.Minute {
		*lastHeartbeat = now
		if prompt, ok := e.buildHeartbeatChecklistPrompt(); ok {
			dedupe := fmt.Sprintf("hb:%s", now.UTC().Format("2006-01-02T15:04"))
			e.emitScheduledEvent(ctx, events.Event{
				Type:        "schedule.heartbeat_due",
				Severity:    "info",
				Source:      "scheduler",
				Subject:     digestCh,
				ChannelHint: digestCh,
				DedupeKey:   "sched-" + dedupe,
				Title:       "Scheduled heartbeat check",
				Summary:     "Periodic HEARTBEAT.md checklist",
				Payload: map[string]any{
					"channel_id": digestCh,
					"dedupe_key": dedupe,
					"model":      cfg.Models.Heartbeat,
					"prompt":     prompt,
				},
				CreatedAt: formatTimerUTC(now.UTC()),
			})
		}
	}
	if cfg.Events.Proactive.DigestEnabled == nil || *cfg.Events.Proactive.DigestEnabled {
		lastSlot := ""
		if e.store != nil {
			lastSlot, _, _ = e.store.GetMeta(metaKeyDigestLastSlot)
		}
		if slotKey, due := dueDigestSlot(cfg.Events, now, lastSlot); due {
			_ = e.store.SetMeta(metaKeyDigestLastSlot, slotKey)
			e.emitScheduledEvent(ctx, events.Event{
				Type:      "schedule.digest_flush",
				Severity:  "info",
				Source:    "scheduler",
				Subject:   "digest",
				DedupeKey: "sched-digest:" + slotKey,
				Title:     "Scheduled Event Digest flush",
				Summary:   "Compact unhandled events into Event Digest store",
				Payload:   map[string]any{"slot": slotKey},
				CreatedAt: formatTimerUTC(now.UTC()),
			})
		}
	}
}

func (e *Engine) maybeScheduleStreamLearn(ctx context.Context, now time.Time) {
	if e == nil || e.store == nil {
		return
	}
	if e.store.CountUndistilledFeedback() < streamFeedbackLearnMinCount {
		return
	}
	e.routerMu.Lock()
	cooldown := streamLearnCooldown(e.streamLearnFailStreak)
	if !e.lastStreamLearnAt.IsZero() && now.Sub(e.lastStreamLearnAt) < cooldown {
		e.routerMu.Unlock()
		return
	}
	e.lastStreamLearnAt = now
	e.routerMu.Unlock()
	e.emitScheduledEvent(ctx, events.Event{
		Type:      "schedule.stream_learn",
		Severity:  "info",
		Source:    "scheduler",
		Subject:   "stream_prefs",
		DedupeKey: fmt.Sprintf("sched-learn:%d", now.UTC().Unix()),
		Title:     "Distill stream filter preferences",
		Summary:   "Distill accumulated user escalation/dismissal feedback into STREAM_PREFS.md",
		CreatedAt: formatTimerUTC(now.UTC()),
	})
}

func mergeTopicRefIDs(existing, autoRefs []string) []string {
	if len(autoRefs) == 0 {
		return existing
	}
	seen := make(map[string]struct{}, len(existing)+len(autoRefs))
	out := make([]string, 0, min(3, len(existing)+len(autoRefs)))
	for _, id := range existing {
		if id != "" {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				out = append(out, id)
			}
		}
	}
	for _, id := range autoRefs {
		if len(out) >= 3 {
			break
		}
		if id != "" {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				out = append(out, id)
			}
		}
	}
	return out
}

func (e *Engine) resolveChatOrNonChatTopic(
	ctx context.Context,
	cfg Config,
	ch Channel,
	ev InboxEvent,
	payload map[string]any,
	userText string,
	msgID int64,
) (resolvedID, resolvedTitle string, refs []string, pFrontier *float64, split bool) {
	if ev.Source != "chat" {
		if userText == "" {
			return "", "", nil, nil, false
		}
		rawTitle := strings.TrimSpace(strArg(payload, "topic_title"))
		if rawTitle == "" {
			rawTitle = fmt.Sprintf("[%s] %s", ev.Source, stripUntrustedEventFence(userText))
		}
		rawSummary := strings.TrimSpace(strArg(payload, "topic_summary"))
		if rawSummary == "" {
			rawSummary = stripUntrustedEventFence(userText)
		}
		title := makeInitialTopicTitle(rawTitle, cfg.Models.Aliases)
		if created, err := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        title,
			Summary:      truncateText(rawSummary, 160),
			Status:       TopicStatusOngoing,
		}); err == nil {
			return created.ID, created.Title, nil, nil, false
		}
		return "", "", nil, nil, false
	}

	ongoing, _ := e.store.ListTopics(ch.ID, ch.ContextEpoch, false)
	_, _, cleanText := parseTurnDirectives(userText, cfg.Models.Aliases)
	wantsFrontier := cfg.Routing.Mode != RoutingModeOff && strings.TrimSpace(ev.ModelOverride) == "" && strings.TrimSpace(ch.Model) == ""
	replyToID := int64Arg(payload, "reply_to_id")
	briefingItems := e.loadBriefingDigestCandidates(ch, replyToID)
	allowCompound := msgID > 0 && (replyToID == 0 || len(briefingItems) > 0)
	cls := e.classifyTurnWithTopicsAndBriefings(ctx, cfg, ch, cleanText, ongoing, briefingItems, wantsFrontier, allowCompound)
	if cls.IsCompoundSplit && allowCompound && e.dispatchCompoundSplit(ctx, cfg, ch, ev, payload, userText, msgID, ongoing, briefingItems) {
		return "", "", nil, nil, true
	}
	resolvedID = cls.TopicID
	if resolvedID != "" {
		for _, t := range ongoing {
			if t.ID == resolvedID {
				resolvedTitle = t.Title
				break
			}
		}
		e.warnErr("touch resolved topic failed", e.store.TouchTopic(resolvedID, truncateText(cleanText, 160), true), "topic_id", resolvedID)
		return resolvedID, resolvedTitle, cls.ReferencedTopicIDs, cls.FrontierProb, false
	}
	if cls.MatchedBriefingDigestID != "" {
		if created, ok := e.createTopicForMatchedBriefing(ch, cfg, ev, userText, cleanText, briefingItems, cls.MatchedBriefingDigestID, payload); ok {
			return created.ID, created.Title, cls.ReferencedTopicIDs, cls.FrontierProb, false
		}
	}
	if created, err := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        makeInitialTopicTitle(userText, cfg.Models.Aliases),
		Summary:      truncateText(cleanText, 160),
		Model:        strings.TrimSpace(ev.ModelOverride),
		Status:       TopicStatusOngoing,
	}); err == nil {
		return created.ID, created.Title, cls.ReferencedTopicIDs, cls.FrontierProb, false
	}
	return "", "", cls.ReferencedTopicIDs, cls.FrontierProb, false
}

func (e *Engine) resolveTurnTopicAndLock(ctx context.Context, cfg Config, ch Channel, ev InboxEvent, payload map[string]any, userText string, msgID int64) (string, []string, *float64, error) {
	topicID := strings.TrimSpace(ev.TopicID)
	if ch.ID == "events" || topicID != "" {
		return topicID, nil, nil, nil
	}
	resolvedID, resolvedTitle, refs, pFrontier, split := e.resolveChatOrNonChatTopic(ctx, cfg, ch, ev, payload, userText, msgID)
	if split {
		return "", nil, nil, errSplitDispatched
	}
	if resolvedID == "" {
		return "", refs, pFrontier, nil
	}
	if ev.Source == "chat" {
		e.clearTopicNeedsUser(resolvedID)
	}
	if msgID > 0 {
		e.warnErr("set message topic failed", e.store.SetMessageTopic(msgID, resolvedID), "message_id", msgID, "topic_id", resolvedID)
	}
	e.warnErr("backfill digest topic failed", e.store.BackfillDigestEscalatedTopic(ev.ID, resolvedID), "event_id", ev.ID, "topic_id", resolvedID)
	newKey := runKey(ch.ID, resolvedID)
	var requeuedRun ActiveRun
	var updatedRun ActiveRun
	var hasUpdatedRun bool
	e.runMu.Lock()
	if existing, busy := e.activeRuns[newKey]; busy && existing.EventID != ev.ID {
		if cur, hasCh := e.activeRuns[ch.ID]; hasCh && cur.EventID == ev.ID {
			requeuedRun = cloneActiveRun(cur.ActiveRun)
			delete(e.activeRuns, ch.ID)
		}
		e.runMu.Unlock()
		e.warnErr("requeue inbox with topic failed", e.store.RequeueInboxWithTopic(ev.ID, resolvedID), "event_id", ev.ID, "topic_id", resolvedID)
		e.publishEvent(StreamEvent{
			Type:      "run.ended",
			RunID:     cmp.Or(requeuedRun.RunID, runIDOfEvent(ev.ID)),
			ChannelID: ch.ID,
			TopicID:   requeuedRun.TopicID,
			Data:      map[string]any{"status": "requeued", "event_id": ev.ID},
		})
		if msgID > 0 {
			e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: ch.ID, TopicID: resolvedID, Data: map[string]any{"id": msgID, "topic_id": resolvedID}})
		}
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: resolvedID})
		return "", nil, nil, errRequeuedForBusyTopic
	}
	if cur, hasCh := e.activeRuns[ch.ID]; hasCh && cur.EventID == ev.ID {
		delete(e.activeRuns, ch.ID)
		cur.TopicID = resolvedID
		cur.TopicTitle = resolvedTitle
		e.activeRuns[newKey] = cur
		updatedRun = cloneActiveRun(cur.ActiveRun)
		hasUpdatedRun = true
	}
	e.runMu.Unlock()
	e.warnErr("set inbox topic failed", e.store.SetInboxTopic(ev.ID, resolvedID), "event_id", ev.ID, "topic_id", resolvedID)
	if hasUpdatedRun {
		e.publishEvent(StreamEvent{
			Type:      "run.updated",
			RunID:     cmp.Or(updatedRun.RunID, runIDOfEvent(ev.ID)),
			ChannelID: ch.ID,
			TopicID:   resolvedID,
			Data:      updatedRun,
		})
	}
	if msgID > 0 {
		e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: ch.ID, TopicID: resolvedID, Data: map[string]any{"id": msgID, "topic_id": resolvedID}})
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: resolvedID})
	e.notify()
	return resolvedID, refs, pFrontier, nil
}

func (e *Engine) appendNonChatInboxMessage(ch Channel, topicID, source, userText string, inboxID int64) int64 {
	if source == "chat" || userText == "" {
		return 0
	}
	extID := ""
	if inboxID > 0 {
		extID = fmt.Sprintf("inbox:%d", inboxID)
		if existing, err := e.store.FindMessageByExternalID(source, extID); err == nil && existing != nil && existing.ID > 0 {
			return existing.ID
		}
	}
	appended, _ := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      topicID,
		Role:         "user",
		Content:      fmt.Sprintf("[%s] %s", source, userText),
		Source:       source,
		ExternalID:   extID,
	})
	if appended.ID > 0 {
		e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, TopicID: topicID, Data: appended})
	}
	return appended.ID
}

func int64Arg(args map[string]any, key string) int64 {
	if raw, ok := args[key].(float64); ok && raw > 0 {
		return int64(raw)
	}
	return 0
}

func (e *Engine) processInboxEvent(ctx context.Context, ev InboxEvent) error {
	cfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cfg.APIKey) == "" && !cfg.LocalLLM.Enabled {
		return newErr("assistant API key is not configured", http.StatusBadRequest)
	}
	ch, err := e.store.GetChannel(ev.ChannelID)
	if err != nil {
		return err
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(ev.PayloadJSON), &payload)
	if payload == nil {
		payload = make(map[string]any)
	}

	if ev.Source == "approval" {
		return e.handleApprovalResume(ctx, cfg, *ch, ev.ID, payload)
	}
	userText := cmp.Or(strArg(payload, "content"), strArg(payload, "prompt"))
	if ev.Source == "chat" {
		userText = e.autoTranscribeAttachments(ctx, cfg, *ch, payload, userText)
	}
	msgID := int64Arg(payload, "message_id")
	replyToID := int64Arg(payload, "reply_to_id")
	referencedIDs := extractFileIDsFromPayloadKey(payload, "referenced_topic_ids")

	topicID, autoRefs, precomputedFrontierProb, err := e.resolveTurnTopicAndLock(ctx, cfg, *ch, ev, payload, userText, msgID)
	if err != nil {
		return err
	}
	if topicID != "" {
		e.bindTopicConversationContextsFromPayload(topicID, payload)
		e.bindTopicOpsContextsFromPayload(topicID, payload)
	}
	referencedIDs = mergeTopicRefIDs(referencedIDs, autoRefs)
	if ev.Source == "chat" && msgID > 0 && len(referencedIDs) > 0 {
		e.attachTopicRefsWidget(ch.ID, msgID, referencedIDs)
	}
	ephemeralUserPrompt := ""
	if isSilentTurnSource(ev.Source) {
		if strings.TrimSpace(userText) != "" {
			ephemeralUserPrompt = fmt.Sprintf("[%s] %s", ev.Source, userText)
		}
	} else if nonChatID := e.appendNonChatInboxMessage(*ch, topicID, ev.Source, userText, ev.ID); nonChatID > 0 {
		msgID = nonChatID
	}
	retryReplaceID := int64Arg(payload, "retry_replace_msg_id")
	useGrant, _ := payload["use_grant"].(bool)
	autoApprove, _ := payload["auto_approve"].(bool)
	sandboxMode, _ := normalizeSandboxMode(strArg(payload, "sandbox_mode"))
	notifyOnDone, _ := payload["notify_on_done"].(bool)
	trigSource := cmp.Or(strArg(payload, "source"), ev.Source)
	eventType := strArg(payload, "event_type")
	proactiveDecision := strArg(payload, "decision")
	matchedJobs := extractMatchedNotifyJobs(payload)
	criticalAlert, _ := payload["critical_system_alert"].(bool)
	replyToExt := strArg(payload, "external_id")
	clientCtx := extractClientContextFromPayload(payload)
	if ev.Source == "chat" {
		clientCtx = e.enrichClientContext(ctx, clientCtx)
	}
	var resumeRunID string
	if ev.Source == "chat" && isContinueAfterLimitPrompt(userText) && e.store != nil {
		if paused, pErr := e.store.GetLatestPausedLimitRun(ch.ID, topicID, ch.ContextEpoch); pErr == nil && paused != nil {
			resumeRunID = paused.ID
		}
	}
	untrustedEv, untrustedEvSet := payload["untrusted_event"].(bool)
	untrustedEvents := extractUntrustedEventRefsFromPayload(payload)
	return e.runAgentTurn(ctx, cfg, *ch, ev.Source, userText, ev.ModelOverride, turnOptions{
		EventID:                 ev.ID,
		TopicID:                 topicID,
		ReplyToID:               cmp.Or(replyToID, msgID),
		UserMessageID:           msgID,
		ReferencedTopicIDs:      referencedIDs,
		PrecomputedFrontierProb: precomputedFrontierProb,
		RetryReplaceMsgID:       retryReplaceID,
		TrackGrant:              useGrant,
		AutoApprove:             autoApprove,
		SandboxMode:             sandboxMode,
		NotifyOnDone:            notifyOnDone,
		TriggerSource:           trigSource,
		EventType:               eventType,
		TriggerUserText:         userText,
		ProactiveDecision:       proactiveDecision,
		MatchedNotifyJobs:       matchedJobs,
		CriticalSystemAlert:     criticalAlert,
		ReassignCount:           intArg(payload, "reassign_count", 0),
		InboxPayload:            maps.Clone(payload),
		TurnStartedAt:           time.Now(),
		ReplyToExternalID:       replyToExt,
		EphemeralUserPrompt:     ephemeralUserPrompt,
		ClientContext:           clientCtx,
		ResumeRunID:             resumeRunID,
		UntrustedEvent:          untrustedEv,
		UntrustedEventSet:       untrustedEvSet,
		UntrustedEvents:         untrustedEvents,
	})
}

func (e *Engine) acquireLocalCompute(ctx context.Context) (func(), error) {
	if e.localSem == nil {
		return func() {}, nil
	}
	select {
	case e.localSem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() { <-e.localSem })
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) getTranscriber() AudioTranscriber {
	e.cfgMu.RLock()
	tr := e.transcriber
	e.cfgMu.RUnlock()
	if tr != nil {
		return tr
	}
	return NewLocalWhisperTranscriber()
}

func extractFileIDsFromPayload(payload map[string]any) []string {
	return extractFileIDsFromPayloadKey(payload, "file_ids")
}

func extractFileIDsFromPayloadKey(payload map[string]any, key string) []string {
	raw, ok := payload[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

func (e *Engine) autoTranscribeAttachments(ctx context.Context, cfg Config, ch Channel, payload map[string]any, userText string) string {
	tcfg := normalizeTranscribeConfig(cfg.Transcribe)
	if !tcfg.Enabled || (tcfg.AutoTranscribe != nil && !*tcfg.AutoTranscribe) {
		return userText
	}
	fileIDs := extractFileIDsFromPayload(payload)
	if len(fileIDs) == 0 {
		return userText
	}
	tr := e.getTranscriber()
	var sections []string
	for _, id := range fileIDs {
		f, err := e.store.GetFile(id)
		if err != nil || f == nil || !IsAudioFile(f.Name, f.MimeType) {
			continue
		}
		release, acqErr := e.acquireLocalCompute(ctx)
		if acqErr != nil {
			sections = append(sections, fmt.Sprintf("[Audio transcription unavailable for %s: %v]", f.Name, acqErr))
			continue
		}
		text, tErr := e.transcribeWithTelemetry(ctx, tr, tcfg, f.StoragePath, "transcribe.attachment")
		release()
		if tErr != nil {
			sections = append(sections, fmt.Sprintf("[Audio transcription unavailable for %s: %v]", f.Name, tErr))
			continue
		}
		if strings.TrimSpace(text) == "" {
			sections = append(sections, fmt.Sprintf("[Voice transcript (%s): (empty/silence)]", f.Name))
			continue
		}
		sections = append(sections, fmt.Sprintf("[Voice transcript (%s)]:\n%s", f.Name, strings.TrimSpace(text)))
	}
	if len(sections) == 0 {
		return userText
	}
	joined := strings.Join(sections, "\n\n")
	updated := joined
	if trimmed := strings.TrimSpace(userText); trimmed != "" && trimmed != "Please inspect the attached file(s)." {
		updated = trimmed + "\n\n" + joined
	}
	if rawID, ok := payload["message_id"].(float64); ok && rawID > 0 {
		msgID := int64(rawID)
		if err := e.store.UpdateMessageContent(msgID, updated); err == nil {
			e.publishEvent(StreamEvent{
				Type:      "message.updated",
				ChannelID: ch.ID,
				Data: map[string]any{
					"id":         msgID,
					"channel_id": ch.ID,
					"content":    updated,
				},
			})
		}
	}
	return updated
}

func (e *Engine) handleApprovalResume(ctx context.Context, cfg Config, ch Channel, eventID int64, payload map[string]any) error {
	aprID, _ := payload["approval_id"].(string)
	apr, err := e.store.GetApproval(aprID)
	if err != nil {
		return err
	}
	originTrigger, originAA := e.resolveApprovalOriginContext(apr, payload, cfg)
	resumeAutoApprove := originAA || (strings.EqualFold(originTrigger, "discord") && cfg.Discord.AutoApprove)
	topicTitle := ""
	if apr.TopicID != "" {
		if t, err := e.store.GetTopic(apr.TopicID); err == nil && t != nil {
			topicTitle = t.Title
		}
	}
	if updatedRun, ok := e.rekeyActiveRunByEvent(eventID, ch.ID, apr.TopicID, topicTitle, "Approval: "+apr.ToolName, "thinking"); ok {
		e.publishEvent(StreamEvent{
			Type:      "run.updated",
			RunID:     cmp.Or(updatedRun.RunID, runIDOfEvent(eventID)),
			ChannelID: ch.ID,
			TopicID:   apr.TopicID,
			Data:      updatedRun,
		})
	}
	if apr.ToolName == FrontierEscalationTool {
		return e.handleFrontierEscalationResume(ctx, cfg, ch, eventID, apr, payload, resumeAutoApprove)
	}
	if apr.ToolName == MCPElicitationApprovalTool {
		return e.handleMCPElicitationResume(ctx, cfg, ch, eventID, apr, payload, resumeAutoApprove)
	}
	originRunSource := ""
	if apr.RunID != "" && e.store != nil {
		originRunSource = e.store.GetRunOriginSource(apr.RunID)
	}
	bgOrigin := isBackgroundTurnSource(originRunSource)
	resumeSource := resolveApprovalResumeSource(originRunSource)
	approvalTicket, _ := payload["approval_ticket"].(string)
	execArgs := cmp.Or(e.takePendingOPArgs(apr.ID), apr.ArgsJSON)
	toolSummary, widgets, ephemeral := e.resolveStandardApprovalOutcome(ctx, cfg, ch, apr, execArgs, approvalTicket, resumeSource, resumeAutoApprove, bgOrigin)
	e.appendApprovalResultMessage(ch, apr, toolSummary)
	if apr.ServerName != "" {
		e.activateMCPServers(ch.ID, apr.TopicID, []string{apr.ServerName})
	}
	resumeSkipCallID := e.recordCodeApprovalOutcome(apr, ephemeral, toolSummary)
	resumeModel := e.store.GetMessageModel(apr.MessageID)
	resumeUntrusted, resumeUntrustedEvents := approvalResumeUntrustedState(apr, payload)
	return e.runAgentTurn(ctx, cfg, ch, resumeSource, toolSummary, resumeModel, turnOptions{
		EventID:             eventID,
		TopicID:             apr.TopicID,
		ReplyToID:           apr.MessageID,
		AutoApprove:         resumeAutoApprove,
		TriggerSource:       "approval",
		TriggerUserText:     toolSummary,
		EphemeralToolResult: ephemeral,
		InitialWidgets:      widgets,
		ResumeRunID:         apr.RunID,
		ResumeRunRound:      apr.RunRound,
		ResumeSkipCallID:    resumeSkipCallID,
		UntrustedEvent:      resumeUntrusted,
		UntrustedEventSet:   true,
		UntrustedEvents:     resumeUntrustedEvents,
		DisableHostTools:    bgOrigin,
	})
}

func (e *Engine) appendApprovalResultMessage(ch Channel, apr *Approval, toolSummary string) {
	if e == nil || e.store == nil || apr == nil {
		return
	}
	extID := "approval_result:" + apr.ID
	if e.store.HasExternalMessage("approval", extID) {
		return
	}
	_, appErr := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      apr.TopicID,
		ReplyToID:    apr.MessageID,
		Role:         "user",
		Source:       "approval",
		ExternalID:   extID,
		Content:      "[approval_result] " + toolSummary,
	})
	e.warnErr("append approval result message failed", appErr, "channel_id", ch.ID, "approval_id", apr.ID)
}

func (e *Engine) buildExecutedApprovalResult(chID, topicID, callID, toolName, argsJSON, resultJSON string) *ephemeralToolResult {
	shaped := e.formatToolResultForLLM(chID, topicID, toolName, resultJSON)
	return &ephemeralToolResult{
		CallID:   callID,
		ToolName: toolName,
		ArgsJSON: cmp.Or(argsJSON, "{}"),
		Content:  shaped,
	}
}

func (e *Engine) resolveStandardApprovalOutcome(
	ctx context.Context,
	cfg Config,
	ch Channel,
	apr *Approval,
	execArgs, approvalTicket, resumeSource string,
	resumeAutoApprove, bgOrigin bool,
) (string, []WidgetPayload, *ephemeralToolResult) {
	var widgets []WidgetPayload
	switch apr.Status {
	case "approved":
		res, execErr := e.executeTool(ctx, ToolCall{
			ID:       apr.ID,
			Type:     "function",
			Function: ToolCallFunction{Name: apr.ToolName, Arguments: execArgs},
		}, &toolExecContext{
			ChannelID:        ch.ID,
			TopicID:          apr.TopicID,
			Source:           resumeSource,
			TriggerSource:    "approval",
			Config:           cfg,
			BypassHITL:       resumeAutoApprove,
			ApprovedReplay:   true,
			DisableHostTools: bgOrigin,
			ApprovalID:       apr.ID,
			ApprovalTicket:   approvalTicket,
			ApprovalArgsJSON: execArgs,
			Widgets:          &widgets,
		})
		if execErr != nil {
			e.warnErr("set approval result failed", e.store.SetApprovalResult(apr.ID, "failed", execErr.Error()), "approval_id", apr.ID)
			return fmt.Sprintf("Approved action `%s` failed: %s", apr.ToolName, truncateText(execErr.Error(), 600)), widgets, nil
		}
		e.warnErr("set approval result executed failed", e.store.SetApprovalResult(apr.ID, "executed", res), "approval_id", apr.ID)
		eph := e.buildExecutedApprovalResult(ch.ID, apr.TopicID, apr.ID, apr.ToolName, apr.ArgsJSON, res)
		return fmt.Sprintf("Approved action `%s` executed (%s; approval %s).", apr.ToolName, formatByteSize(int64(len(res))), apr.ID), widgets, eph
	case "executed":
		eph := e.buildExecutedApprovalResult(ch.ID, apr.TopicID, apr.ID, apr.ToolName, apr.ArgsJSON, apr.ResultJSON)
		return fmt.Sprintf("Approved action `%s` executed (%s; approval %s).", apr.ToolName, formatByteSize(int64(len(apr.ResultJSON))), apr.ID), nil, eph
	case "failed":
		return fmt.Sprintf("Approved action `%s` failed: %s", apr.ToolName, truncateText(apr.ResultJSON, 600)), nil, nil
	default:
		return fmt.Sprintf("Action `%s` was denied by user (%s).", apr.ToolName, cmp.Or(apr.DecisionNote, "no note")), nil, nil
	}
}

func (e *Engine) completeMCPElicitationApproval(ctx context.Context, cfg Config, challenge MCPElicitationChallenge, choice string, bypassHITL bool) (any, error) {
	selected := cmp.Or(choice, PickAutoAllowElicitationChoice(challenge.Options))
	if selected == "" {
		return nil, newErr(fmt.Sprintf("no allow choice available for %s", challenge.FullToolName), http.StatusBadRequest)
	}
	res, err := e.mcp.CallToolWithElicitation(ctx, challenge.FullToolName, challenge.Arguments, challenge.RequestState, BuildMCPElicitationResponses(challenge.RequestKey, challenge.FieldName, "accept", selected))
	if cfg.AutoApprove || bypassHITL {
		for range maxMCPElicitationAutoRound - 1 {
			eligErr, ok := errors.AsType[*MCPElicitationRequiredError](err)
			if !ok {
				break
			}
			next := PickAutoAllowElicitationChoice(eligErr.Challenge.Options)
			if next == "" {
				break
			}
			res, err = e.mcp.CallToolWithElicitation(ctx, eligErr.Challenge.FullToolName, eligErr.Challenge.Arguments, eligErr.Challenge.RequestState, BuildMCPElicitationResponses(eligErr.Challenge.RequestKey, eligErr.Challenge.FieldName, "accept", next))
		}
	}
	return res, err
}

func (e *Engine) handleMCPElicitationResume(ctx context.Context, cfg Config, ch Channel, eventID int64, apr *Approval, payload map[string]any, resumeAutoApprove bool) error {
	var challenge MCPElicitationChallenge
	_ = json.Unmarshal([]byte(apr.ArgsJSON), &challenge)
	choice := strings.TrimSpace(strArg(payload, "choice"))
	if choice == "" {
		if after, ok := strings.CutPrefix(strings.TrimSpace(apr.DecisionNote), "choice:"); ok {
			choice = strings.TrimSpace(after)
		}
	}
	resumeModel := e.store.GetMessageModel(apr.MessageID)
	originRunSource := ""
	if apr.RunID != "" && e.store != nil {
		originRunSource = e.store.GetRunOriginSource(apr.RunID)
	}
	bgOrigin := isBackgroundTurnSource(originRunSource)
	resumeSource := resolveApprovalResumeSource(originRunSource)
	toolLabel := cmp.Or(challenge.FullToolName, apr.ToolName)
	var toolSummary string
	var ephemeral *ephemeralToolResult

	resumeUntrusted, resumeUntrustedEvents := approvalResumeUntrustedState(apr, payload)
	switch {
	case apr.Status == "executed":
		if apr.ResultJSON == "chained confirmation" && apr.RunID != "" && e.store != nil {
			if pendingAprs, pErr := e.store.ListPendingApprovalsForRun(apr.RunID, apr.RunRound); pErr == nil && len(pendingAprs) > 0 {
				return nil
			}
		}
		argsJSON, _ := json.Marshal(cmp.Or[any](challenge.Arguments, map[string]any{}))
		ephemeral = e.buildExecutedApprovalResult(ch.ID, apr.TopicID, apr.ID, toolLabel, string(argsJSON), apr.ResultJSON)
		toolSummary = fmt.Sprintf("Confirmed action `%s` executed (%s; approval %s).", toolLabel, formatByteSize(int64(len(apr.ResultJSON))), apr.ID)
	case apr.Status == "failed":
		toolSummary = fmt.Sprintf("Confirmed action `%s` failed: %s", toolLabel, truncateText(apr.ResultJSON, 600))
	case apr.Status == "approved" && !strings.HasPrefix(strings.ToUpper(choice), "DENY_"):
		chainedPause, summary, eph, chainErr := e.executeApprovedMCPElicitationResume(ctx, cfg, ch, eventID, apr, challenge, choice, resumeModel, resumeAutoApprove, bgOrigin, resumeUntrusted, resumeUntrustedEvents)
		if chainedPause {
			return chainErr
		}
		toolSummary, ephemeral = summary, eph
	default:
		e.cancelDeniedMCPElicitation(ctx, challenge, choice)
		toolSummary = fmt.Sprintf("Action `%s` was denied by user (%s).", toolLabel, cmp.Or(apr.DecisionNote, choice, "declined"))
	}

	e.appendApprovalResultMessage(ch, apr, toolSummary)
	if srvName := cmp.Or(challenge.ServerName, apr.ServerName); srvName != "" {
		e.activateMCPServers(ch.ID, apr.TopicID, []string{srvName})
	}
	resumeSkipCallID := e.recordCodeApprovalOutcome(apr, ephemeral, toolSummary)
	return e.runAgentTurn(ctx, cfg, ch, resumeSource, toolSummary, resumeModel, turnOptions{
		EventID:             eventID,
		TopicID:             apr.TopicID,
		ReplyToID:           apr.MessageID,
		AutoApprove:         resumeAutoApprove,
		TriggerSource:       "approval",
		TriggerUserText:     toolSummary,
		EphemeralToolResult: ephemeral,
		ResumeRunID:         apr.RunID,
		ResumeRunRound:      apr.RunRound,
		ResumeSkipCallID:    resumeSkipCallID,
		UntrustedEvent:      resumeUntrusted,
		UntrustedEventSet:   true,
		UntrustedEvents:     resumeUntrustedEvents,
		DisableHostTools:    bgOrigin,
	})
}

func (e *Engine) executeApprovedMCPElicitationResume(
	ctx context.Context,
	cfg Config,
	ch Channel,
	eventID int64,
	apr *Approval,
	challenge MCPElicitationChallenge,
	choice, resumeModel string,
	resumeAutoApprove, bgOrigin, resumeUntrusted bool,
	resumeUntrustedEvents []UntrustedEventRef,
) (bool, string, *ephemeralToolResult, error) {
	toolLabel := cmp.Or(challenge.FullToolName, apr.ToolName)
	if e.mcp == nil {
		err := errors.New("MCP manager unavailable")
		e.warnErr("set approval result failed", e.store.SetApprovalResult(apr.ID, "failed", err.Error()), "approval_id", apr.ID)
		return false, fmt.Sprintf("Confirmed action `%s` failed: %s", toolLabel, err.Error()), nil, nil
	}
	res, execErr := e.completeMCPElicitationApproval(ctx, cfg, challenge, choice, resumeAutoApprove)
	if eligErr, ok := errors.AsType[*MCPElicitationRequiredError](execErr); ok {
		rawCh, mErr := json.Marshal(eligErr.Challenge)
		if mErr == nil {
			e.warnErr("set approval result chained failed", e.store.SetApprovalResult(apr.ID, "executed", "chained confirmation"), "approval_id", apr.ID)
			return true, "", nil, e.pauseForApproval(ctx, ch, resumeModel, StreamUsage{}, nil, &approvalRequiredError{
				ToolName:   MCPElicitationApprovalTool,
				ServerName: eligErr.Challenge.ServerName,
				Summary:    cmp.Or(eligErr.Challenge.Title, "Confirm "+eligErr.Challenge.FullToolName),
				RiskLevel:  "mcp_elicitation",
				ArgsJSON:   string(rawCh),
				CallID:     apr.CallID,
			}, turnOptions{
				EventID:           eventID,
				TopicID:           apr.TopicID,
				ReplyToID:         apr.MessageID,
				AutoApprove:       resumeAutoApprove,
				TriggerSource:     "approval",
				ResumeRunID:       apr.RunID,
				ResumeRunRound:    apr.RunRound,
				ResumeSkipCallID:  apr.CallID,
				UntrustedEvent:    resumeUntrusted,
				UntrustedEventSet: true,
				UntrustedEvents:   resumeUntrustedEvents,
				DisableHostTools:  bgOrigin,
			})
		}
	}
	if execErr != nil {
		e.warnErr("set approval result failed", e.store.SetApprovalResult(apr.ID, "failed", execErr.Error()), "approval_id", apr.ID)
		return false, fmt.Sprintf("Confirmed action `%s` failed: %s", toolLabel, truncateText(execErr.Error(), 600)), nil, nil
	}
	resJSON, _ := json.Marshal(res)
	resStr := string(resJSON)
	e.warnErr("set approval result executed failed", e.store.SetApprovalResult(apr.ID, "executed", resStr), "approval_id", apr.ID)
	argsJSON, _ := json.Marshal(cmp.Or[any](challenge.Arguments, map[string]any{}))
	eph := e.buildExecutedApprovalResult(ch.ID, apr.TopicID, apr.ID, challenge.FullToolName, string(argsJSON), resStr)
	summary := fmt.Sprintf("Confirmed action `%s` executed (%s; approval %s).", toolLabel, formatByteSize(int64(len(resStr))), apr.ID)
	return false, summary, eph, nil
}

func (e *Engine) cancelDeniedMCPElicitation(ctx context.Context, challenge MCPElicitationChallenge, choice string) {
	if e.mcp == nil || challenge.FullToolName == "" || challenge.RequestState == "" {
		return
	}
	denyAction, denyVal := "cancel", ""
	if strings.HasPrefix(strings.ToUpper(choice), "DENY_") {
		denyAction, denyVal = "accept", choice
	} else {
		for _, opt := range challenge.Options {
			if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(opt.Value)), "DENY_") {
				denyAction, denyVal = "accept", opt.Value
				break
			}
		}
	}
	dCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, _ = e.mcp.CallToolWithElicitation(dCtx, challenge.FullToolName, challenge.Arguments, challenge.RequestState, BuildMCPElicitationResponses(challenge.RequestKey, challenge.FieldName, denyAction, denyVal))
	cancel()
}

func (e *Engine) handleFrontierEscalationResume(ctx context.Context, cfg Config, ch Channel, eventID int64, apr *Approval, payload map[string]any, resumeAutoApprove bool) error {
	var args frontierEscalationArgs
	_ = json.Unmarshal([]byte(apr.ArgsJSON), &args)
	fallback := cmp.Or(args.FallbackModel, concreteDefaultChat(cfg))
	scope, _ := payload["scope"].(string)
	isTopic := strings.EqualFold(scope, "topic") || strings.Contains(apr.DecisionNote, "scope:topic")
	frontierModel := cmp.Or(args.FrontierModel, cfg.Models.Frontier)
	resumeUntrusted, resumeUntrustedEvents := approvalResumeUntrustedState(apr, payload)

	switch apr.Status {
	case "approved":
		if isTopic {
			exp := formatTimerUTC(time.Now().Add(time.Duration(cfg.Routing.GrantIdleMinutes) * time.Minute))
			_, grantErr := e.store.UpsertFrontierGrant(FrontierGrant{
				ChannelID:    ch.ID,
				TopicID:      apr.TopicID,
				ContextEpoch: ch.ContextEpoch,
				TopicSummary: cmp.Or(args.TopicHint, truncateText(args.OriginalPrompt, 160)),
				TurnsUsed:    0,
				MaxTurns:     cfg.Routing.GrantMaxTurns,
				CostUSD:      0,
				MaxCostUSD:   cfg.Routing.GrantMaxCostUSD,
				ExpiresAt:    exp,
			})
			e.warnErr("upsert frontier grant failed", grantErr, "channel_id", ch.ID, "topic_id", apr.TopicID)
			e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: ch.ID, TopicID: apr.TopicID})
		}
		e.warnErr("set frontier approval result failed", e.store.SetApprovalResult(apr.ID, "executed", "Approved model: "+frontierModel), "approval_id", apr.ID)
	case "executed":
		// Already activated before crash; resume directly on the approved frontier model.
	default:
		return e.runAgentTurn(ctx, cfg, ch, "chat", args.OriginalPrompt, fallback, turnOptions{
			EventID:           eventID,
			TopicID:           apr.TopicID,
			ReplyToID:         apr.MessageID,
			AutoApprove:       resumeAutoApprove,
			TriggerSource:     "approval",
			TriggerUserText:   args.OriginalPrompt,
			UntrustedEvent:    resumeUntrusted,
			UntrustedEventSet: true,
			UntrustedEvents:   resumeUntrustedEvents,
		})
	}
	return e.runAgentTurn(ctx, cfg, ch, "chat", args.OriginalPrompt, frontierModel, turnOptions{
		EventID:           eventID,
		TopicID:           apr.TopicID,
		ReplyToID:         apr.MessageID,
		TrackGrant:        isTopic,
		AutoApprove:       resumeAutoApprove,
		TriggerSource:     "approval",
		TriggerUserText:   args.OriginalPrompt,
		UntrustedEvent:    resumeUntrusted,
		UntrustedEventSet: true,
		UntrustedEvents:   resumeUntrustedEvents,
	})
}

func (e *Engine) loadTurnTail(ch Channel, source string, opts turnOptions, excludeMsgIDs map[int64]bool) ([]Message, bool, error) {
	limit := 40
	if isBackgroundTurnSource(source) {
		limit = 12
	}
	tail, err := e.store.ListTopicContextMessages(ch.ID, ch.ContextEpoch, opts.TopicID, limit)
	if err != nil {
		return nil, false, err
	}
	if opts.RetryReplaceMsgID <= 0 && len(excludeMsgIDs) == 0 && opts.UserMessageID <= 0 {
		return tail, false, nil
	}
	filtered := make([]Message, 0, len(tail))
	for _, m := range tail {
		if opts.RetryReplaceMsgID > 0 && m.ID >= opts.RetryReplaceMsgID {
			continue
		}
		if excludeMsgIDs[m.ID] {
			continue
		}
		if opts.UserMessageID > 0 && m.Role == "user" && m.ID > opts.UserMessageID {
			continue
		}
		filtered = append(filtered, m)
	}
	filtered, queuedBehindReply := reorderQueuedTailMessage(filtered, opts.UserMessageID)
	return filtered, queuedBehindReply, nil
}

func reorderQueuedTailMessage(msgs []Message, userMsgID int64) ([]Message, bool) {
	if userMsgID <= 0 {
		return msgs, false
	}
	targetIdx := -1
	for i := range msgs {
		if msgs[i].ID == userMsgID && msgs[i].Role == "user" {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return msgs, false
	}
	hasNewerAssistant := false
	for j := targetIdx + 1; j < len(msgs); j++ {
		if msgs[j].Role == "assistant" {
			hasNewerAssistant = true
			break
		}
	}
	if !hasNewerAssistant {
		return msgs, false
	}
	target := msgs[targetIdx]
	reordered := make([]Message, 0, len(msgs))
	reordered = append(reordered, msgs[:targetIdx]...)
	reordered = append(reordered, msgs[targetIdx+1:]...)
	reordered = append(reordered, target)
	return reordered, true
}

const (
	maxRunStepsTracked        = 40
	maxToolArgsPreviewBytes   = 1200
	maxToolOutputPreviewBytes = 1600
	maxReasoningStoredBytes   = 4000
	maxRunTextStoredBytes     = 64 * 1024
	maxTurnNotesTracked       = 6
	maxTurnNoteBytes          = 400
)

var reDataURIBase64 = regexp.MustCompile(`(?i)data:[a-z0-9.+/-]+;base64,[A-Za-z0-9+/=_-]+`)

func appendBoundedText(cur, addition string, maxBytes int) string {
	if addition == "" {
		return cur
	}
	return truncateText(cur+addition, maxBytes)
}

func (e *Engine) resolveTurnGrantCounts(chID string, route turnRoute, opts turnOptions) (int, int) {
	grantForMeta := route.UsedGrant
	if grantForMeta == nil && opts.TrackGrant {
		grantForMeta = e.ActiveTopicFrontierGrant(chID, opts.TopicID)
	}
	if grantForMeta == nil {
		return 0, 0
	}
	return grantForMeta.TurnsUsed + 1, grantForMeta.MaxTurns
}

func appendContextLine(base, addition string) string {
	if addition == "" {
		return base
	}
	if base == "" {
		return addition
	}
	return base + "\n" + addition
}

func (e *Engine) buildTurnContextBlock(ch Channel, source string, opts turnOptions) string {
	clientCtxLine := appendContextLine(
		e.buildTurnClientContextLine(source, opts),
		e.buildTurnTopicContextLine(ch, opts.TopicID),
	)
	if opts.TopicID != "" && e.store != nil {
		if top, tErr := e.store.GetTopic(opts.TopicID); tErr == nil && len(top.ActiveSessions) > 0 {
			clientCtxLine = appendContextLine(clientCtxLine, "[Active Fleet sessions bound to this topic: "+strings.Join(top.ActiveSessions, ", ")+"]")
		}
	}
	if opts.SandboxMode == "force" {
		clientCtxLine = appendContextLine(clientCtxLine, "[Sandbox mode: FORCE — use `sandbox_exec` / `sandbox_*` tools to analyze files, perform calculations, or verify outputs.]")
	}
	if opts.QueuedBehindReply {
		clientCtxLine = appendContextLine(clientCtxLine, "[Timing note: The user sent this message while your previous reply was still generating. Treat it as an adjustment or follow-up to that in-progress turn — NOT as confirmation or approval of any new question posed at the end of your previous reply.]")
	}
	return clientCtxLine
}

func (e *Engine) prepareTurnMessages(
	ctx context.Context,
	cfg Config,
	ch Channel,
	tail []Message,
	source, userText string,
	opts turnOptions,
) []ChatMessage {
	refContext := e.buildReferencedTopicsContext(ch, opts.ReferencedTopicIDs)
	refContext = appendBriefingSeedRefContext(refContext, e.store, opts.InboxPayload)
	clientCtxLine := e.buildTurnContextBlock(ch, source, opts)
	hasEphemeralUser := strings.TrimSpace(opts.EphemeralUserPrompt) != ""
	disableHostTools := opts.DisableHostTools || isBackgroundTurnSource(source)
	msgs := e.buildPromptMessagesForTurn(ctx, ch, tail, cfg.Models.Aliases, refContext, clientCtxLine, source, opts.ProactiveDecision, opts.SandboxMode, hasEphemeralUser, disableHostTools)
	if opts.RetryReplaceMsgID > 0 && (len(msgs) <= 1 || msgs[len(msgs)-1].Role != "user") && strings.TrimSpace(userText) != "" {
		retryTxt := userText
		if clientCtxLine != "" {
			retryTxt += "\n" + clientCtxLine
		}
		if !hasEphemeralUser {
			if memBlock := e.buildTurnMemoryBlock(ctx, userText); memBlock != "" {
				retryTxt += "\n" + memBlock
			}
		}
		msgs = append(msgs, ChatMessage{Role: "user", Content: retryTxt})
	}
	if hasEphemeralUser {
		ephem := opts.EphemeralUserPrompt
		if clientCtxLine != "" {
			ephem += "\n" + clientCtxLine
		}
		if memBlock := e.buildTurnMemoryBlock(ctx, opts.EphemeralUserPrompt); memBlock != "" {
			ephem += "\n" + memBlock
		}
		msgs = append(msgs, ChatMessage{Role: "user", Content: ephem})
	}
	if ar := opts.EphemeralToolResult; ar != nil {
		msgs = append(msgs,
			ChatMessage{
				Role: "assistant",
				ToolCalls: []ToolCall{{
					ID:   ar.CallID,
					Type: "function",
					Function: ToolCallFunction{
						Name:      ar.ToolName,
						Arguments: cmp.Or(ar.ArgsJSON, "{}"),
					},
				}},
			},
			ChatMessage{
				Role:       "tool",
				ToolCallID: ar.CallID,
				Content:    ar.Content,
			},
		)
	}
	return msgs
}

func (e *Engine) streamTurnRound(
	ctx context.Context,
	cfg Config,
	chID, topicID, activeKey, model string,
	eventID int64,
	roundNum int,
	msgs []ChatMessage,
	tools []ToolSpec,
	canBeSilent bool,
) (ChatTurnResult, error) {
	runID := e.activeRunID(activeKey, eventID)
	e.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.Round = roundNum
		r.Phase = "thinking"
		r.ToolName = ""
		r.ActiveTools = nil
	})
	streamed := false
	streamingOpen := !canBeSilent
	var deltaBuf strings.Builder
	onDelta := func(delta string) {
		if delta == "" {
			return
		}
		if !streamingOpen {
			deltaBuf.WriteString(delta)
			cur := deltaBuf.String()
			if len(cur) <= 24 && couldMatchSilentPrefix(cur) {
				return
			}
			streamingOpen = true
			delta = cur
			deltaBuf.Reset()
		}
		e.updateActiveRun(activeKey, func(r *ActiveRun) {
			r.Text = appendBoundedText(r.Text, delta, maxRunTextStoredBytes)
			if !streamed {
				r.Phase = "streaming"
			}
		})
		streamed = true
		e.publishEvent(StreamEvent{
			Type:      "run.delta",
			RunID:     runID,
			ChannelID: chID,
			TopicID:   topicID,
			Data: map[string]any{
				"kind":  "text",
				"delta": delta,
				"round": roundNum,
			},
		})
	}
	onReasoning := func(rDelta string) {
		if rDelta == "" {
			return
		}
		e.updateActiveRun(activeKey, func(r *ActiveRun) {
			r.Reasoning = appendBoundedText(r.Reasoning, rDelta, maxReasoningStoredBytes)
		})
		e.publishEvent(StreamEvent{
			Type:      "run.delta",
			RunID:     runID,
			ChannelID: chID,
			TopicID:   topicID,
			Data: map[string]any{
				"kind":  "reasoning",
				"delta": rDelta,
				"round": roundNum,
			},
		})
	}
	return e.llm.StreamChat(ctx, cfg, model, msgs, tools, onDelta, onReasoning)
}

func (e *Engine) finishSilentTurn(cfg Config, chID string, totalUsage StreamUsage, route turnRoute, opts turnOptions) {
	e.recordTurnGrantUsage(cfg, chID, opts.TopicID, totalUsage.CostUSD, route.UsedGrant != nil || opts.TrackGrant)
	runID := runIDOfEvent(opts.EventID)
	if opts.EventID > 0 {
		if cleared, removed := e.clearActiveRunByEvent(opts.EventID); removed && cleared.RunID != "" {
			runID = cleared.RunID
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.ended",
		RunID:     cmp.Or(runID, runKey(chID, opts.TopicID)),
		ChannelID: chID,
		TopicID:   opts.TopicID,
		Data:      map[string]any{"status": "silent"},
	})
	if opts.TopicID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: chID, TopicID: opts.TopicID})
	}
}

func (e *Engine) effectiveMaxRunRestarts() int {
	if e != nil && e.maxRunRestartsOverride > 0 {
		return e.maxRunRestartsOverride
	}
	return defaultMaxRunRestarts
}

func (e *Engine) acquireTurnRun(ch Channel, opts turnOptions) (*AssistantRun, bool, error) {
	if e == nil || e.store == nil || (opts.EventID <= 0 && opts.ResumeRunID == "") {
		return nil, false, nil
	}
	if opts.ResumeRunID != "" {
		run, crashRequeued, err := e.store.ReopenRunForResume(opts.ResumeRunID, opts.EventID)
		if err != nil {
			return nil, false, err
		}
		return &run, crashRequeued, nil
	}
	run, resumed, err := e.store.CreateOrResumeRun(opts.EventID, ch.ID, opts.TopicID, ch.ContextEpoch, "")
	if err != nil {
		return nil, false, err
	}
	return &run, resumed, nil
}

func (e *Engine) recordCodeApprovalOutcome(apr *Approval, ephemeral *ephemeralToolResult, toolSummary string) string {
	if apr == nil || apr.RunID == "" || !strings.Contains(apr.CallID, ":") {
		return apr.CallID
	}
	parentCallID, _, _ := strings.Cut(apr.CallID, ":")
	if e != nil && e.store != nil {
		var shaped, errCode, errMsg string
		var statusCode int
		stepStatus := "ok"
		if ephemeral != nil {
			shaped = ephemeral.Content
		} else {
			stepStatus = "denied"
			if apr.Status == "approved" || apr.Status == "failed" {
				stepStatus = "error"
				errCode = "tool_error"
			} else {
				errCode = "approval_denied"
			}
			errMsg = toolSummary
			statusCode = http.StatusForbidden
		}
		if b, err := json.Marshal(codeCallResultPayload{
			ToolName:   apr.ToolName,
			Arguments:  apr.ArgsJSON,
			Shaped:     shaped,
			Step:       ToolStep{CallID: apr.CallID, Name: apr.ToolName, Status: stepStatus, Round: apr.RunRound},
			ErrCode:    errCode,
			ErrMessage: errMsg,
			ErrStatus:  statusCode,
			ApprovalID: apr.ID,
		}); err == nil {
			e.warnErr("record code approval run step failed", e.store.RecordRunStep(RunStep{
				RunID:        apr.RunID,
				Round:        apr.RunRound,
				Kind:         RunStepCodeCallResult,
				CallID:       apr.CallID,
				ToolName:     apr.ToolName,
				ReplayPolicy: ReplayPolicyUnsafe,
				PayloadJSON:  string(b),
			}), "run_id", apr.RunID, "call_id", apr.CallID)
		}
	}
	return parentCallID
}

func (e *Engine) checkpointRoundIntents(run *AssistantRun, roundNum int, model, topicID string, turn ChatTurnResult, totalUsage StreamUsage, turnNotes []string, reasoning string, widgets []WidgetPayload, lastUIText string, topicResolved bool) {
	if run == nil || run.ID == "" || e.store == nil {
		return
	}
	run.Model = model
	run.TopicID = topicID
	run.Round = roundNum
	run.Usage = totalUsage
	run.Notes = append([]string(nil), turnNotes...)
	run.Reasoning = reasoning
	run.Widgets = append([]WidgetPayload(nil), widgets...)
	run.LastUIText = lastUIText
	run.TopicResolved = topicResolved

	normCalls := make([]ToolCall, len(turn.ToolCalls))
	intents := make([]RunStep, len(turn.ToolCalls))
	for i, tc := range turn.ToolCalls {
		cid := effectiveToolCallID(roundNum, i, tc.ID)
		tc.ID = cid
		scrubbedArgs := scrubToolArgsJSONForStorage(tc.Function.Name, tc.Function.Arguments)
		tc.Function.Arguments = scrubbedArgs
		normCalls[i] = tc
		argBytes, _ := json.Marshal(toolIntentStepPayload{Arguments: scrubbedArgs})
		intents[i] = RunStep{
			CallID:         cid,
			ToolName:       tc.Function.Name,
			ReplayPolicy:   toolReplayPolicy(tc.Function.Name, tc.Function.Arguments),
			PayloadJSON:    string(argBytes),
			IdempotencyKey: fmt.Sprintf("%s:%d:%s", run.ID, roundNum, cid),
		}
	}
	callsBytes, err := json.Marshal(assistantCallsStepPayload{Content: turn.Content, ToolCalls: normCalls})
	if err != nil {
		return
	}
	e.warnErr("checkpoint round intents failed", e.store.RecordRoundIntents(run.ID, roundNum, string(callsBytes), intents, *run), "run_id", run.ID, "round", roundNum)
}

func (e *Engine) saveRunState(run *AssistantRun, status, model, topicID string, roundNum int, totalUsage StreamUsage, turnNotes []string, reasoning string, widgets []WidgetPayload, lastUIText string, topicResolved bool) {
	if run == nil || run.ID == "" || e.store == nil {
		return
	}
	run.Status = status
	run.Model = model
	run.TopicID = topicID
	run.Round = roundNum
	run.Usage = totalUsage
	run.Notes = append([]string(nil), turnNotes...)
	run.Reasoning = reasoning
	run.Widgets = append([]WidgetPayload(nil), widgets...)
	run.LastUIText = lastUIText
	run.TopicResolved = topicResolved
	e.warnErr("update run state failed", e.store.UpdateRunState(*run), "run_id", run.ID, "status", status)
}

func mergeToolBatchOutcomeCtx(tctx *toolExecContext, res toolBatchOutcome) {
	if tctx == nil {
		return
	}
	if res.topicResolved && tctx.TopicResolved != nil {
		*tctx.TopicResolved = true
	}
	if res.turnAlert != nil && tctx.TurnAlert != nil {
		*tctx.TurnAlert = res.turnAlert
	}
	if res.reboundTopic != nil && tctx.ReboundTopic != nil {
		*tctx.ReboundTopic = res.reboundTopic
	}
}

func (e *Engine) resolveInterruptedRound(
	ctx context.Context,
	chID, topicID, model, runID string,
	roundNum int,
	calls assistantCallsStepPayload,
	completedByCallID map[string]toolResultStepPayload,
	intentsByCallID map[string]RunStep,
	existingSteps []RunStep,
	tctx *toolExecContext,
) ([]ChatMessage, []ToolStep, []WidgetPayload, *approvalRequiredError, error) {
	toolMsgs := make([]ChatMessage, 0, len(calls.ToolCalls)+1)
	var batchSteps []ToolStep
	var addedWidgets []WidgetPayload
	var batchMedia []ContentPart

	for idx, tc := range calls.ToolCalls {
		cid := effectiveToolCallID(roundNum, idx, tc.ID)
		tc.ID = cid
		if cached, ok := completedByCallID[cid]; ok {
			batchSteps = append(batchSteps, cached.Step)
			if len(cached.Widgets) > 0 {
				addedWidgets = append(addedWidgets, cached.Widgets...)
			}
			toolMsgs = append(toolMsgs, ChatMessage{Role: "tool", ToolCallID: cid, Content: cached.Content})
			continue
		}
		intent, hasIntent := intentsByCallID[cid]
		storedPolicy := ReplayPolicyUnsafe
		if hasIntent && intent.ReplayPolicy != "" {
			storedPolicy = intent.ReplayPolicy
		}
		currentPolicy := toolReplayPolicy(tc.Function.Name, tc.Function.Arguments)
		if storedPolicy == ReplayPolicySafe && currentPolicy == ReplayPolicySafe {
			res := e.executeSingleToolCall(ctx, chID, topicID, model, roundNum, len(calls.ToolCalls), idx, tc, tctx)
			if ctx.Err() != nil {
				return nil, nil, nil, nil, ctx.Err()
			}
			mergeToolBatchOutcomeCtx(tctx, res)
			if len(res.bridgedSteps) > 0 {
				batchSteps = append(batchSteps, res.bridgedSteps...)
			}
			batchSteps = append(batchSteps, res.step)
			if len(res.widgets) > 0 {
				addedWidgets = append(addedWidgets, res.widgets...)
			}
			if len(res.media) > 0 {
				appendVisionMediaParts(&batchMedia, res.media)
			}
			if aprErr, ok := errors.AsType[*approvalRequiredError](res.execErr); ok {
				return nil, batchSteps, addedWidgets, aprErr, nil
			}
			toolMsgs = append(toolMsgs, ChatMessage{Role: "tool", ToolCallID: cid, Content: res.formattedOut})
			continue
		}

		// Unsafe tool cut off mid-execution: settle as interrupted without re-executing side effects.
		interruptedOut := fmt.Sprintf(`{"error":"tool %s was interrupted by a daemon restart before completion and may have partially run"}`, tc.Function.Name)
		if tc.Function.Name == "code_exec" {
			interruptedOut = buildInterruptedCodeExecSummary(existingSteps, roundNum, cid)
		}
		step := ToolStep{
			CallID:      cid,
			Name:        tc.Function.Name,
			Summary:     summarizeToolCallArgs(tc.Function.Name, tc.Function.Arguments),
			ArgsPreview: formatToolArgsPreviewForTool(tc.Function.Name, tc.Function.Arguments),
			Status:      "error",
			Error:       "interrupted by daemon restart",
			Round:       roundNum,
		}
		if resPayload, mErr := json.Marshal(toolResultStepPayload{
			Content:     interruptedOut,
			Step:        step,
			IsError:     true,
			Interrupted: true,
		}); mErr == nil && e.store != nil {
			e.warnErr("record interrupted run step failed", e.store.RecordRunStep(RunStep{
				RunID:        runID,
				Round:        roundNum,
				Seq:          idx + 1,
				Kind:         RunStepToolResult,
				CallID:       cid,
				ToolName:     tc.Function.Name,
				ReplayPolicy: ReplayPolicyUnsafe,
				PayloadJSON:  string(resPayload),
			}), "run_id", runID, "call_id", cid)
		}
		batchSteps = append(batchSteps, step)
		toolMsgs = append(toolMsgs, ChatMessage{Role: "tool", ToolCallID: cid, Content: interruptedOut})
	}
	if len(batchMedia) > 0 {
		parts := make([]ContentPart, 0, 1+len(batchMedia))
		parts = append(parts, ContentPart{Type: "text", Text: "[Visual media loaded from tools/sandbox for inspection:]"})
		parts = append(parts, batchMedia...)
		toolMsgs = append(toolMsgs, ChatMessage{Role: "user", Content: parts})
	}
	return toolMsgs, batchSteps, addedWidgets, nil, nil
}

func (e *Engine) runAgentTurn(ctx context.Context, cfg Config, ch Channel, source, userText, explicitModel string, opts turnOptions) error {
	if !opts.UntrustedEventSet && isUntrustedEventSource(source) {
		opts.UntrustedEvent = true
		opts.UntrustedEventSet = true
	}
	run, crashRequeued, runErr := e.acquireTurnRun(ch, opts)
	if runErr != nil {
		return runErr
	}
	if run != nil && run.Status == RunStatusCompleted {
		return nil
	}

	existingSteps, excludeMsgIDs := e.loadRunStepsForTurn(run, crashRequeued, opts)

	var skills []Skill
	if v, err := e.vault(); err == nil && v != nil {
		skills, _ = v.ListSkills()
	}
	tail, queuedBehindReply, err := e.loadTurnTail(ch, source, opts, excludeMsgIDs)
	if err != nil {
		return err
	}
	opts.QueuedBehindReply = queuedBehindReply

	directCrashResume := run != nil && crashRequeued && opts.ResumeRunID == ""
	route, escalated, err := e.resolveTurnRouteForRun(ctx, cfg, ch, source, userText, explicitModel, tail, skills, opts, run, directCrashResume)
	if err != nil || escalated {
		return err
	}
	if route.NotifyOnDone {
		opts.NotifyOnDone = true
	}
	model := route.Model
	if opts.TurnStartedAt.IsZero() {
		opts.TurnStartedAt = time.Now()
	}

	disableHostTools := opts.DisableHostTools || isBackgroundTurnSource(source)
	msgs := e.prepareTurnMessages(ctx, cfg, ch, tail, source, userText, opts)
	tools := e.buildTurnToolsForDecision(ctx, ch.ID, opts, disableHostTools)
	activeKey := runKey(ch.ID, opts.TopicID)
	toolLimit := e.effectiveMaxToolRoundsForTurn(source, opts.ProactiveDecision)

	ts := &turnExecState{
		cfg:                 cfg,
		ch:                  ch,
		source:              source,
		route:               route,
		model:               model,
		opts:                opts,
		run:                 run,
		msgs:                msgs,
		tools:               tools,
		activeKey:           activeKey,
		toolLimit:           toolLimit,
		widgets:             append([]WidgetPayload(nil), opts.InitialWidgets...),
		lastUIToolRoundText: "",
	}
	if ts.run != nil {
		if ts.run.RestartCount >= e.effectiveMaxRunRestarts() {
			stopMsg := fmt.Sprintf("Stopped after %d interrupted restarts to prevent a crash loop. Send a new message to retry.", ts.run.RestartCount)
			return e.finalizeAgentTurnWithRun(ctx, cfg, ch, model, stopMsg, ts.run.Usage, ts.widgets, ts.steps, ts.run.Reasoning, ts.run.Notes, route, opts, ts.run.TopicResolved, ts.turnAlert, ts.run, RunStatusFailed)
		}
		ts.opts.ResumeRunID = ts.run.ID
		if ts.run.Model == "" {
			ts.run.Model = model
		}
	}

	tctx := &toolExecContext{
		ChannelID:         ch.ID,
		TopicID:           opts.TopicID,
		Source:            source,
		TriggerSource:     opts.TriggerSource,
		Config:            cfg,
		BypassHITL:        route.BypassHITL,
		DisableHostTools:  disableHostTools,
		UntrustedEvent:    opts.UntrustedEvent,
		UntrustedEventSet: opts.UntrustedEventSet,
		UntrustedEvents:   opts.UntrustedEvents,
		SandboxMode:       opts.SandboxMode,
		Widgets:           &ts.widgets,
		Published:         &publishedPathTracker{},
		ToolsDirty:        &ts.toolsDirty,
		HasSideEffects:    &ts.hasSideEffects,
		TopicResolved:     &ts.topicResolved,
		TurnAlert:         &ts.turnAlert,
		ReboundTopic:      &ts.reboundTopic,
		UserMessageID:     opts.UserMessageID,
		ReassignCount:     opts.ReassignCount,
		InboxPayload:      opts.InboxPayload,
	}
	if ts.run != nil {
		tctx.RunID = ts.run.ID
	}

	paused, err := e.restoreDurableRunState(ctx, ts, tctx, existingSteps, crashRequeued, directCrashResume)
	if err != nil || paused {
		return err
	}

	e.publishThinkingRunStart(ch, ts)

	return e.runTurnRoundsLoop(ctx, ts, tctx)
}

func (e *Engine) publishThinkingRunStart(ch Channel, ts *turnExecState) {
	grantTurn, grantMaxTurns := e.resolveTurnGrantCounts(ch.ID, ts.route, ts.opts)
	e.updateActiveRun(ts.activeKey, func(r *ActiveRun) {
		r.Model = ts.model
		r.TopicID = ts.opts.TopicID
		r.Phase = "thinking"
		r.GrantTurn = grantTurn
		r.GrantMaxTurns = grantMaxTurns
		r.Round = ts.startRound + 1
		r.MaxRounds = ts.startRound + ts.toolLimit
		r.ToolName = ""
		r.ActiveTools = nil
		r.ApprovalID = ""
	})
	runSnap, ok := e.activeRunSnapshot(ts.activeKey)
	if !ok {
		runSnap = ActiveRun{
			RunID:          cmp.Or(runIDOfEvent(ts.opts.EventID), ts.activeKey),
			EventID:        ts.opts.EventID,
			ChannelID:      ch.ID,
			TopicID:        ts.opts.TopicID,
			Model:          ts.model,
			TriggerPreview: truncateText(strings.Join(strings.Fields(ts.opts.TriggerUserText), " "), 90),
			Phase:          "thinking",
			GrantTurn:      grantTurn,
			GrantMaxTurns:  grantMaxTurns,
			Round:          ts.startRound + 1,
			MaxRounds:      ts.startRound + ts.toolLimit,
			StartedAt:      registry.NowISO(),
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.updated",
		RunID:     cmp.Or(runSnap.RunID, ts.activeKey),
		ChannelID: ch.ID,
		TopicID:   ts.opts.TopicID,
		Data:      runSnap,
	})
}

type turnExecState struct {
	cfg                 Config
	ch                  Channel
	source              string
	route               turnRoute
	model               string
	opts                turnOptions
	run                 *AssistantRun
	msgs                []ChatMessage
	tools               []ToolSpec
	activeKey           string
	toolLimit           int
	startRound          int
	widgets             []WidgetPayload
	steps               []ToolStep
	reasoning           strings.Builder
	notes               []string
	toolsDirty          atomic.Bool
	hasSideEffects      atomic.Bool
	topicResolved       bool
	turnAlert           *TurnAlertOverride
	reboundTopic        *Topic
	totalUsage          StreamUsage
	lastUIToolRoundText string
}

func (e *Engine) resolveTurnRouteForRun(
	ctx context.Context,
	cfg Config,
	ch Channel,
	source, userText, explicitModel string,
	tail []Message,
	skills []Skill,
	opts turnOptions,
	run *AssistantRun,
	directCrashResume bool,
) (turnRoute, bool, error) {
	if directCrashResume && strings.TrimSpace(run.Model) != "" {
		_, bypassHITL, cleanText := parseTurnDirectives(userText, cfg.Models.Aliases)
		return turnRoute{
			Model:      run.Model,
			CleanText:  cleanText,
			BypassHITL: !isUntrustedTurn(source, opts.UntrustedEvent, opts.UntrustedEventSet) && effectiveAutoApproveForTurn(cfg, opts.AutoApprove, bypassHITL, cmp.Or(opts.TriggerSource, source), opts.UntrustedEvent, opts.UntrustedEventSet),
		}, false, nil
	}
	route := e.resolveTurnRoute(ctx, cfg, ch, source, userText, explicitModel, tail, skills, opts)
	if route.NotifyOnDone {
		opts.NotifyOnDone = true
	}
	if route.Escalate != nil {
		liveCfg := e.Config()
		if !isUntrustedTurn(source, opts.UntrustedEvent, opts.UntrustedEventSet) && effectiveAutoApproveForTurn(liveCfg, opts.AutoApprove, route.BypassHITL, cmp.Or(opts.TriggerSource, source), opts.UntrustedEvent, opts.UntrustedEventSet) {
			route.Model = cmp.Or(route.Escalate.FrontierModel, liveCfg.Models.Frontier)
			route.BypassHITL = true
			route.Escalate = nil
			return route, false, nil
		}
		if run != nil && e.store != nil {
			e.warnErr("finish run waiting approval failed", e.store.FinishRun(run.ID, RunStatusWaitingApproval), "run_id", run.ID)
		}
		return route, true, e.pauseForFrontierEscalation(ctx, ch, route.Escalate, opts)
	}
	return route, false, nil
}

func (e *Engine) restoreDurableRunState(
	ctx context.Context,
	ts *turnExecState,
	tctx *toolExecContext,
	existingSteps []RunStep,
	crashRequeued, directCrashResume bool,
) (bool, error) {
	if ts.run == nil || e.store == nil {
		return false, nil
	}
	if len(existingSteps) == 0 {
		existingSteps, _ = e.store.ListRunSteps(ts.run.ID)
	}
	isFreshPausedLimit := !crashRequeued && ts.opts.ResumeRunRound == 0 && len(existingSteps) > 0
	if !isFreshPausedLimit && (directCrashResume || ts.opts.ResumeRunRound > 0) {
		restoreTurnRunMetadata(ts)
	}

	switch {
	case ts.opts.ResumeRunRound > 0:
		preSteps, postSteps := partitionStepsByMaxRound(existingSteps, ts.opts.ResumeRunRound)
		e.replayPreApprovalSteps(ts, preSteps)
		if len(postSteps) > 0 {
			return e.restoreDirectCrashRun(ctx, ts, tctx, postSteps)
		}
		ts.startRound = ts.run.Round
	case isFreshPausedLimit || (directCrashResume && ts.run.PausedLimitRound > 0):
		boundary := cmp.Or(ts.run.PausedLimitRound, ts.run.Round)
		limitSteps, postSteps := partitionStepsByMaxRound(existingSteps, boundary)
		replayBoundedLimitPrefix(ts, limitSteps, boundary)
		if len(postSteps) > 0 {
			return e.restoreDirectCrashRun(ctx, ts, tctx, postSteps)
		}
		ts.startRound = max(ts.run.Round, boundary)
	case directCrashResume && len(existingSteps) > 0:
		return e.restoreDirectCrashRun(ctx, ts, tctx, existingSteps)
	}
	return false, nil
}

func restoreTurnRunMetadata(ts *turnExecState) {
	ts.totalUsage = ts.run.Usage
	ts.notes = append([]string(nil), ts.run.Notes...)
	if ts.run.Reasoning != "" {
		ts.reasoning.WriteString(ts.run.Reasoning)
	}
	for _, w := range ts.run.Widgets {
		appendWidget(&ts.widgets, w)
	}
	ts.lastUIToolRoundText = ts.run.LastUIText
	ts.topicResolved = ts.run.TopicResolved
}

func replayBoundedLimitPrefix(ts *turnExecState, limitSteps []RunStep, boundary int) {
	if len(limitSteps) == 0 || boundary <= 0 {
		return
	}
	rec := reconstructRunHistory(limitSteps, boundary, "")
	bounded := boundHistoryForReplay(rec.Msgs, maxReplayRoundsOnContinue, maxReplayPayloadBytes)
	ts.msgs = insertHistoryBeforeMarker(ts.msgs, bounded, "Stopped after reaching max tool rounds")
}

func (e *Engine) replayPreApprovalSteps(ts *turnExecState, preSteps []RunStep) {
	if limitBoundary := ts.run.PausedLimitRound; limitBoundary > 0 && limitBoundary < ts.opts.ResumeRunRound {
		limitPrefix, midSteps := partitionStepsByMaxRound(preSteps, limitBoundary)
		replayBoundedLimitPrefix(ts, limitPrefix, limitBoundary)
		pre := reconstructRunHistory(midSteps, ts.opts.ResumeRunRound, ts.opts.ResumeSkipCallID)
		ts.appendRecoveredParts(pre)
		ts.msgs = insertHistoryBeforeMarker(ts.msgs, pre.Msgs, "Paused awaiting your approval:")
		return
	}
	rec := reconstructRunHistory(preSteps, ts.opts.ResumeRunRound, ts.opts.ResumeSkipCallID)
	ts.appendRecoveredParts(rec)
	ts.msgs = insertHistoryBeforeMarker(ts.msgs, rec.Msgs, "Paused awaiting your approval:")
}

func (ts *turnExecState) appendRecoveredParts(rec reconstructedRun) {
	ts.steps = append(ts.steps, rec.Steps...)
	for _, w := range rec.Widgets {
		appendWidget(&ts.widgets, w)
	}
}

func (e *Engine) restoreDirectCrashRun(
	ctx context.Context,
	ts *turnExecState,
	tctx *toolExecContext,
	existingSteps []RunStep,
) (bool, error) {
	rec := reconstructRunHistory(existingSteps, 0, "")
	ts.appendRecoveredParts(rec)
	ts.msgs = append(ts.msgs, rec.Msgs...)
	if rec.IncompleteRound <= 0 {
		ts.startRound = ts.run.Round
		return false, nil
	}
	pendingAprs, _ := e.store.ListPendingApprovalsForRun(ts.run.ID, rec.IncompleteRound)
	if len(pendingAprs) > 0 {
		e.warnErr("finish restored run waiting approval failed", e.store.FinishRun(ts.run.ID, RunStatusWaitingApproval), "run_id", ts.run.ID)
		return true, nil
	}
	tctx.RunRound = rec.IncompleteRound
	rMsgs, rSteps, rWidgets, aprErr, rErr := e.resolveInterruptedRound(
		ctx, ts.ch.ID, ts.opts.TopicID, ts.model, ts.run.ID,
		rec.IncompleteRound, rec.IncompleteCalls, rec.CompletedByCallID, rec.IntentsByCallID,
		existingSteps, tctx,
	)
	if rErr != nil {
		return false, rErr
	}
	ts.steps = append(ts.steps, rSteps...)
	for _, w := range rWidgets {
		appendWidget(&ts.widgets, w)
	}
	if aprErr != nil {
		ts.widgets = appendTurnWorkWidgets(ts.widgets, ts.steps, ts.reasoning.String(), ts.notes)
		ts.opts.ResumeRunRound = rec.IncompleteRound
		syncTurnRunSnapshot(ts, RunStatusWaitingApproval, rec.IncompleteRound)
		ts.opts.PauseRunState = ts.run
		e.saveRunState(ts.run, RunStatusWaitingApproval, ts.model, ts.opts.TopicID, rec.IncompleteRound, ts.totalUsage, ts.notes, ts.reasoning.String(), ts.widgets, ts.lastUIToolRoundText, ts.topicResolved)
		return true, e.pauseForApproval(ctx, ts.ch, ts.model, ts.totalUsage, ts.widgets, aprErr, ts.opts)
	}
	normCalls := make([]ToolCall, len(rec.IncompleteCalls.ToolCalls))
	for idx, tc := range rec.IncompleteCalls.ToolCalls {
		tc.ID = effectiveToolCallID(rec.IncompleteRound, idx, tc.ID)
		normCalls[idx] = tc
	}
	ts.msgs = append(ts.msgs, ChatMessage{Role: "assistant", Content: rec.IncompleteCalls.Content, ToolCalls: normCalls})
	ts.msgs = append(ts.msgs, rMsgs...)
	ts.startRound = rec.IncompleteRound
	e.saveRunState(ts.run, RunStatusRunning, ts.model, ts.opts.TopicID, ts.startRound, ts.totalUsage, ts.notes, ts.reasoning.String(), ts.widgets, ts.lastUIToolRoundText, ts.topicResolved)
	return false, nil
}

func (e *Engine) runTurnRoundsLoop(ctx context.Context, ts *turnExecState, tctx *toolExecContext) error {
	canBeSilent := isSilentTurnSource(ts.source)
	var loopTracker toolLoopTracker
	for offset := range ts.toolLimit {
		if err := ctx.Err(); err != nil {
			return err
		}
		roundNum := ts.startRound + offset + 1
		tctx.RunRound = roundNum
		roundCtx := telemetry.WithInferenceMeta(ctx, turnInferenceMeta(ts.source, ts.opts.TriggerSource, ts.ch.ID, ts.opts.TopicID, roundNum))
		turn, err := e.streamTurnRound(roundCtx, ts.cfg, ts.ch.ID, ts.opts.TopicID, ts.activeKey, ts.model, ts.opts.EventID, roundNum, ts.msgs, ts.tools, canBeSilent)
		if err != nil {
			return err
		}
		ts.totalUsage.PromptTokens += turn.Usage.PromptTokens
		ts.totalUsage.CachedTokens += turn.Usage.CachedTokens
		ts.totalUsage.CompletionTokens += turn.Usage.CompletionTokens
		ts.totalUsage.CostUSD += turn.Usage.CostUSD
		appendBoundedReasoning(&ts.reasoning, turn.Reasoning)

		if len(turn.ToolCalls) == 0 {
			if offset+1 < ts.toolLimit && e.drainTopicSteerMessages(ctx, ts, roundNum, turn.Content) {
				continue
			}
			return e.finishTurnResponse(ctx, ts, turn.Content)
		}
		ts.notes = e.recordTurnRoundBoundary(ts.ch.ID, ts.opts.TopicID, ts.activeKey, ts.opts.EventID, roundNum, turn.Content, ts.notes)
		ts.lastUIToolRoundText = nextUIToolRoundText(turn, ts.lastUIToolRoundText)
		e.checkpointRoundIntents(ts.run, roundNum, ts.model, ts.opts.TopicID, turn, ts.totalUsage, ts.notes, ts.reasoning.String(), ts.widgets, ts.lastUIToolRoundText, ts.topicResolved)
		ts.msgs = append(ts.msgs, ChatMessage{Role: "assistant", Content: turn.Content, ToolCalls: turn.ToolCalls})
		toolMsgs, batchSteps, aprErr, batchErr := e.executeToolBatch(ctx, ts.ch.ID, ts.opts.TopicID, ts.model, roundNum, turn.ToolCalls, tctx)
		ts.steps = append(ts.steps, batchSteps...)
		if _, reassigned := errors.AsType[*topicReassignedError](batchErr); reassigned {
			if ts.run != nil && e.store != nil {
				e.warnErr("finish reassigned run completed failed", e.store.FinishRun(ts.run.ID, RunStatusCompleted), "run_id", ts.run.ID)
			}
			e.finishSilentTurn(ts.cfg, ts.ch.ID, ts.totalUsage, ts.route, ts.opts)
			return nil
		}
		if batchErr != nil {
			return batchErr
		}
		if aprErr != nil {
			ts.widgets = appendTurnWorkWidgets(ts.widgets, ts.steps, ts.reasoning.String(), ts.notes)
			ts.opts.ResumeRunRound = roundNum
			syncTurnRunSnapshot(ts, RunStatusWaitingApproval, roundNum)
			ts.opts.PauseRunState = ts.run
			e.saveRunState(ts.run, RunStatusWaitingApproval, ts.model, ts.opts.TopicID, roundNum, ts.totalUsage, ts.notes, ts.reasoning.String(), ts.widgets, ts.lastUIToolRoundText, ts.topicResolved)
			return e.pauseForApproval(ctx, ts.ch, ts.model, ts.totalUsage, ts.widgets, aprErr, ts.opts)
		}
		if loopTracker.observe(turn.ToolCalls, toolMsgs, batchSteps, roundNum, offset) {
			return e.finishLoopGuardTurn(ctx, ts, roundNum, toolMsgs, canBeSilent)
		}
		ts.msgs = append(ts.msgs, toolMsgs...)
		e.applyReboundTopic(ts, tctx)
		if ts.toolsDirty.Swap(false) && ts.opts.ProactiveDecision != "fyi" {
			ts.tools = e.buildToolSpecsForTurn(ctx, ts.ch.ID, ts.opts.TopicID, ts.opts.SandboxMode, ts.opts.DisableHostTools || isBackgroundTurnSource(ts.source))
		}
		e.drainTopicSteerMessages(ctx, ts, roundNum, "")
	}
	if isBackgroundTurnSource(ts.source) && (e == nil || e.maxToolRoundsOverride <= 0) {
		return e.finishBackgroundTurnAtRoundLimit(ctx, ts, canBeSilent)
	}
	stopMsg := buildMaxToolRoundsStopContent(ts.toolLimit, ts.steps, ts.notes)
	ts.widgets = append(ts.widgets, buildMaxToolRoundsChoiceWidget())
	syncTurnRunSnapshot(ts, RunStatusPausedLimit, ts.startRound+ts.toolLimit)
	return e.finalizeAgentTurnWithRun(ctx, ts.cfg, ts.ch, ts.model, stopMsg, ts.totalUsage, ts.widgets, ts.steps, ts.reasoning.String(), ts.notes, ts.route, ts.opts, ts.topicResolved, ts.turnAlert, ts.run, RunStatusPausedLimit)
}

func (e *Engine) applyReboundTopic(ts *turnExecState, tctx *toolExecContext) {
	if ts.reboundTopic == nil {
		return
	}
	rb := ts.reboundTopic
	ts.reboundTopic = nil
	ts.opts.TopicID = rb.ID
	ts.activeKey = runKey(rb.ChannelID, rb.ID)
	tctx.TopicID = rb.ID
	tctx.ChannelID = rb.ChannelID
	if newCh, chErr := e.store.GetChannel(rb.ChannelID); chErr == nil && newCh != nil {
		ts.ch = *newCh
	}
	if ts.run != nil {
		ts.run.TopicID = rb.ID
		ts.run.ChannelID = rb.ChannelID
	}
	ts.toolsDirty.Store(true)
}

type toolLoopTracker struct {
	prevCallsDigest           string
	prevOutcomesDigest        string
	consecutiveRepeatRounds   int
	consecutiveAllErrorRounds int
}

func canonicalizeToolCallArgs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return trimmed
	}
	norm, err := json.Marshal(parsed)
	if err != nil {
		return trimmed
	}
	return string(norm)
}

func toolBatchLoopDigest(calls []ToolCall, toolMsgs []ChatMessage, batchSteps []ToolStep) (callsDigest, outcomesDigest string, allErrors bool) {
	if len(calls) == 0 {
		return "", "", false
	}
	ch := sha256.New()
	for _, tc := range calls {
		ch.Write([]byte(tc.Function.Name))
		ch.Write([]byte{0})
		ch.Write([]byte(canonicalizeToolCallArgs(tc.Function.Arguments)))
		ch.Write([]byte{'\n'})
	}
	callsDigest = hex.EncodeToString(ch.Sum(nil))

	oh := sha256.New()
	for _, m := range toolMsgs {
		if m.Role != "tool" {
			continue
		}
		if s, ok := m.Content.(string); ok {
			oh.Write([]byte(s))
		} else {
			_, _ = fmt.Fprint(oh, m.Content)
		}
		oh.Write([]byte{0})
	}
	outcomesDigest = hex.EncodeToString(oh.Sum(nil))

	topCount := 0
	allErr := true
	for _, st := range batchSteps {
		if st.Inner {
			continue
		}
		topCount++
		if st.Status != "error" {
			allErr = false
		}
	}
	return callsDigest, outcomesDigest, topCount > 0 && allErr
}

func appendToolLoopNotice(toolMsgs []ChatMessage, notice string) {
	if notice == "" {
		return
	}
	for i := len(toolMsgs) - 1; i >= 0; i-- {
		if toolMsgs[i].Role != "tool" {
			continue
		}
		if s, ok := toolMsgs[i].Content.(string); ok {
			toolMsgs[i].Content = s + "\n\n" + notice
			return
		}
	}
}

func (t *toolLoopTracker) observe(calls []ToolCall, toolMsgs []ChatMessage, batchSteps []ToolStep, roundNum, offset int) bool {
	callsDigest, outcomesDigest, allErrors := toolBatchLoopDigest(calls, toolMsgs, batchSteps)
	if callsDigest != "" && callsDigest == t.prevCallsDigest && outcomesDigest == t.prevOutcomesDigest {
		t.consecutiveRepeatRounds++
	} else {
		t.consecutiveRepeatRounds = 0
	}
	t.prevCallsDigest = callsDigest
	t.prevOutcomesDigest = outcomesDigest

	if allErrors {
		t.consecutiveAllErrorRounds++
	} else {
		t.consecutiveAllErrorRounds = 0
	}

	if t.consecutiveRepeatRounds >= 2 {
		appendToolLoopNotice(toolMsgs, "[Loop guard: Repeated the same tool call(s) 3 times with identical output. Stop calling tools and present your best final answer or explain what is blocked.]")
		return true
	}
	if t.consecutiveRepeatRounds == 1 {
		appendToolLoopNotice(toolMsgs, "[Loop notice: You repeated the exact same tool call(s) with the same result. Change approach, batch remaining work in one call, or answer the user now.]")
	}
	if t.consecutiveAllErrorRounds >= 3 && t.consecutiveAllErrorRounds%3 == 0 {
		appendToolLoopNotice(toolMsgs, "[Loop notice: Multiple consecutive tool rounds returned only errors. Inspect the error/schema once or explain the blocker to the user instead of retrying blindly.]")
	}
	if t.consecutiveRepeatRounds == 0 && offset > 0 && (offset+1)%5 == 0 {
		appendToolLoopNotice(toolMsgs, fmt.Sprintf("[Efficiency note: Round %d reached. Batch remaining lookups in parallel or in a single code_exec script, or answer now if you have enough information.]", roundNum))
	}
	return false
}

func (e *Engine) finishLoopGuardTurn(ctx context.Context, ts *turnExecState, roundNum int, toolMsgs []ChatMessage, canBeSilent bool) error {
	ts.msgs = append(ts.msgs, toolMsgs...)
	finalRound := roundNum + 1
	finalCtx := telemetry.WithInferenceMeta(ctx, turnInferenceMeta(ts.source, ts.opts.TriggerSource, ts.ch.ID, ts.opts.TopicID, finalRound))
	turn, err := e.streamTurnRound(finalCtx, ts.cfg, ts.ch.ID, ts.opts.TopicID, ts.activeKey, ts.model, ts.opts.EventID, finalRound, ts.msgs, nil, canBeSilent)
	if err != nil {
		return err
	}
	ts.totalUsage.PromptTokens += turn.Usage.PromptTokens
	ts.totalUsage.CachedTokens += turn.Usage.CachedTokens
	ts.totalUsage.CompletionTokens += turn.Usage.CompletionTokens
	ts.totalUsage.CostUSD += turn.Usage.CostUSD
	appendBoundedReasoning(&ts.reasoning, turn.Reasoning)
	return e.finishTurnResponse(ctx, ts, turn.Content)
}

func (e *Engine) finishTurnResponse(ctx context.Context, ts *turnExecState, turnContent string) error {
	finalContent := resolveFinalTurnContent(turnContent, ts.lastUIToolRoundText)
	if isSilentTurnContent(ts.source, finalContent) {
		if ts.run != nil && e.store != nil {
			e.warnErr("finish silent run completed failed", e.store.FinishRun(ts.run.ID, RunStatusCompleted), "run_id", ts.run.ID)
		}
		e.finishSilentTurn(ts.cfg, ts.ch.ID, ts.totalUsage, ts.route, ts.opts)
		return nil
	}
	if ts.route.BorderlineProb > 0 {
		ts.widgets = append(ts.widgets, buildFrontierRetryWidget(ts.route.CleanText, ts.cfg.Models.Frontier, ts.route.BorderlineProb))
	}
	if err := e.finalizeAgentTurnWithRun(ctx, ts.cfg, ts.ch, ts.model, finalContent, ts.totalUsage, ts.widgets, ts.steps, ts.reasoning.String(), ts.notes, ts.route, ts.opts, ts.topicResolved, ts.turnAlert, ts.run, RunStatusCompleted); err != nil {
		return err
	}
	return nil
}

func syncTurnRunSnapshot(ts *turnExecState, status string, roundNum int) {
	if ts == nil || ts.run == nil {
		return
	}
	ts.run.Status = status
	ts.run.Model = ts.model
	ts.run.TopicID = ts.opts.TopicID
	if roundNum > 0 {
		ts.run.Round = roundNum
	}
	ts.run.Usage = ts.totalUsage
	ts.run.Notes = append([]string(nil), ts.notes...)
	ts.run.Reasoning = ts.reasoning.String()
	ts.run.Widgets = append([]WidgetPayload(nil), ts.widgets...)
	ts.run.LastUIText = ts.lastUIToolRoundText
	ts.run.TopicResolved = ts.topicResolved
}

func (e *Engine) finishBackgroundTurnAtRoundLimit(ctx context.Context, ts *turnExecState, canBeSilent bool) error {
	roundNum := ts.startRound + ts.toolLimit + 1
	synthMsgs := append(slices.Clone(ts.msgs), ChatMessage{
		Role:    "user",
		Content: "Tool-call budget reached. Do not invoke any more tools. Provide your concise final summary now using the findings already gathered, or reply exact `NO_REPLY` if no user attention is needed.",
	})
	roundCtx := telemetry.WithInferenceMeta(ctx, turnInferenceMeta(ts.source, ts.opts.TriggerSource, ts.ch.ID, ts.opts.TopicID, roundNum))
	turn, err := e.streamTurnRound(roundCtx, ts.cfg, ts.ch.ID, ts.opts.TopicID, ts.activeKey, ts.model, ts.opts.EventID, roundNum, synthMsgs, nil, canBeSilent)
	if err != nil {
		return err
	}
	ts.totalUsage.PromptTokens += turn.Usage.PromptTokens
	ts.totalUsage.CachedTokens += turn.Usage.CachedTokens
	ts.totalUsage.CompletionTokens += turn.Usage.CompletionTokens
	ts.totalUsage.CostUSD += turn.Usage.CostUSD
	appendBoundedReasoning(&ts.reasoning, turn.Reasoning)
	return e.finishTurnResponse(ctx, ts, turn.Content)
}

func (e *Engine) buildTurnToolsForDecision(ctx context.Context, chID string, opts turnOptions, disableHostTools bool) []ToolSpec {
	if opts.ProactiveDecision == "fyi" {
		return nil
	}
	return e.buildToolSpecsForTurn(ctx, chID, opts.TopicID, opts.SandboxMode, disableHostTools)
}

func (e *Engine) effectiveMaxToolRounds() int {
	if e != nil && e.maxToolRoundsOverride > 0 {
		return e.maxToolRoundsOverride
	}
	return maxToolRounds
}

func (e *Engine) effectiveMaxToolRoundsForTurn(source, proactiveDecision string) int {
	if e != nil && e.maxToolRoundsOverride > 0 {
		return e.maxToolRoundsOverride
	}
	if !isBackgroundTurnSource(source) {
		return maxToolRounds
	}
	switch {
	case source == "agent_handoff" || source == "conversation_delegation":
		return defaultDelegatedMaxToolRounds
	case proactiveDecision == "fyi":
		return 1
	case proactiveDecision == "quiet_prep":
		return defaultQuietPrepMaxToolRounds
	default:
		return defaultBackgroundMaxToolRounds
	}
}

func buildMaxToolRoundsChoiceWidget() WidgetPayload {
	return WidgetPayload{
		Kind:  "choices",
		Title: "Resume",
		Data: map[string]any{
			"choices": []map[string]string{
				{
					"label": "Continue",
					"value": "Continue from where you stopped after reaching the tool-round limit.",
				},
			},
		},
	}
}

func buildMaxToolRoundsStopContent(limit int, steps []ToolStep, notes []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Stopped after reaching max tool rounds (%d; %d tool call(s) executed).", limit, len(steps))
	if len(notes) > 0 {
		b.WriteString("\n\nRecent progress notes:")
		start := max(0, len(notes)-3)
		for _, n := range notes[start:] {
			fmt.Fprintf(&b, "\n- %s", truncateText(strings.TrimSpace(n), 200))
		}
	}
	if len(steps) > 0 {
		b.WriteString("\n\nLast tool calls:")
		start := max(0, len(steps)-5)
		for _, s := range steps[start:] {
			detail := cmp.Or(s.Error, s.Summary)
			if detail != "" {
				fmt.Fprintf(&b, "\n- round %d `%s` (%s): %s", s.Round, s.Name, s.Status, truncateText(detail, 160))
			} else {
				fmt.Fprintf(&b, "\n- round %d `%s` (%s)", s.Round, s.Name, s.Status)
			}
		}
	}
	b.WriteString("\n\nReply \"continue\" (or click Continue below) to resume with recent tool history preserved.")
	return b.String()
}

func appendBoundedReasoning(b *strings.Builder, raw string) {
	rText := strings.TrimSpace(raw)
	if rText == "" || b.Len() >= maxReasoningStoredBytes {
		return
	}
	if b.Len() > 0 {
		b.WriteString("\n\n")
	}
	if b.Len() >= maxReasoningStoredBytes {
		return
	}
	b.WriteString(truncateText(rText, maxReasoningStoredBytes-b.Len()))
}

func (e *Engine) recordTurnRoundBoundary(channelID, topicID, activeKey string, eventID int64, roundNum int, rawContent string, turnNotes []string) []string {
	note := strings.TrimSpace(rawContent)
	runID := e.activeRunID(activeKey, eventID)
	if note == "" {
		e.updateActiveRun(activeKey, func(r *ActiveRun) {
			r.Text = ""
		})
		if rawContent != "" {
			e.publishEvent(StreamEvent{
				Type:      "run.round",
				RunID:     runID,
				ChannelID: channelID,
				TopicID:   topicID,
				Data: map[string]any{
					"round": roundNum,
				},
			})
		}
		return turnNotes
	}
	boundedNote := truncateText(note, maxTurnNoteBytes)
	addedNote := false
	if len(turnNotes) < maxTurnNotesTracked {
		turnNotes = append(turnNotes, boundedNote)
		addedNote = true
	}
	e.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.Text = ""
		if addedNote {
			r.Notes = append(r.Notes, boundedNote)
		}
	})
	e.publishEvent(StreamEvent{
		Type:      "run.round",
		RunID:     runID,
		ChannelID: channelID,
		TopicID:   topicID,
		Data: map[string]any{
			"round": roundNum,
			"note":  boundedNote,
		},
	})
	return turnNotes
}

func appendTurnWorkWidgets(widgets []WidgetPayload, steps []ToolStep, reasoning string, notes []string) []WidgetPayload {
	if len(steps) > 0 {
		return append(widgets, buildToolStepsWidget(steps, reasoning, notes))
	}
	if r := strings.TrimSpace(reasoning); r != "" {
		return append(widgets, WidgetPayload{
			Kind:  "reasoning",
			Title: "Reasoning",
			Data: map[string]any{
				"text": r,
			},
		})
	}
	return widgets
}

func (e *Engine) finalizeAgentTurnWithRun(
	ctx context.Context,
	cfg Config,
	ch Channel,
	model, content string,
	totalUsage StreamUsage,
	widgets []WidgetPayload,
	turnSteps []ToolStep,
	turnReasoning string,
	turnNotes []string,
	route turnRoute,
	opts turnOptions,
	topicResolved bool,
	turnAlert *TurnAlertOverride,
	run *AssistantRun,
	targetStatus string,
) error {
	widgets = appendTurnWorkWidgets(widgets, turnSteps, turnReasoning, turnNotes)
	e.recordTurnGrantUsage(cfg, ch.ID, opts.TopicID, totalUsage.CostUSD, route.UsedGrant != nil || opts.TrackGrant)
	opts.TopicResolvedInTurn = topicResolved
	opts.TurnAlert = turnAlert
	if run != nil && targetStatus != "" {
		run.Model = model
		run.TopicID = opts.TopicID
		run.Usage = totalUsage
		run.Notes = append([]string(nil), turnNotes...)
		run.Reasoning = turnReasoning
		run.Widgets = append([]WidgetPayload(nil), widgets...)
		run.TopicResolved = topicResolved
		opts.FinalizeRunState = run
		opts.FinalizeRunStatus = targetStatus
	}
	return e.finishTurnSuccess(ctx, cfg, ch, model, content, totalUsage, widgets, opts)
}

type toolBatchOutcome struct {
	outStr        string
	formattedOut  string
	execErr       error
	widgets       []WidgetPayload
	media         []ContentPart
	bridgedSteps  []ToolStep
	step          ToolStep
	topicResolved bool
	turnAlert     *TurnAlertOverride
	reboundTopic  *Topic
}

func isSensitiveArgKey(key string) bool {
	low := strings.ToLower(strings.TrimSpace(key))
	for _, tok := range []string{"password", "passwd", "secret", "token", "api_key", "apikey", "auth", "cookie", "credential", "private_key", "bearer"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func scalarArgString(v any) (string, bool) {
	switch val := v.(type) {
	case string:
		s := strings.Join(strings.Fields(val), " ")
		if s == "" {
			return "", false
		}
		return s, true
	case float64:
		return fmt.Sprintf("%g", val), true
	case int:
		return fmt.Sprintf("%d", val), true
	case int64:
		return fmt.Sprintf("%d", val), true
	case bool:
		return fmt.Sprintf("%t", val), true
	default:
		return "", false
	}
}

func cleanToolArgSummary(s string) string {
	return truncateText(strings.Join(strings.Fields(s), " "), 80)
}

func summarizeExecToolArgs(parsed map[string]any) string {
	var cmd string
	if rawArgv, ok := parsed["argv"].([]any); ok && len(rawArgv) > 0 {
		parts := make([]string, 0, len(rawArgv))
		for _, it := range rawArgv {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		}
		cmd = strings.Join(parts, " ")
	}
	if cmd == "" {
		cmd = cmp.Or(strArg(parsed, "command"), strArg(parsed, "cmd"))
	}
	if cmd == "" {
		return ""
	}
	if mount := strArg(parsed, "mount"); mount != "" {
		return cleanToolArgSummary(mount + ": " + cmd)
	}
	return cleanToolArgSummary(cmd)
}

func summarizeFileToolArgs(parsed map[string]any) (string, bool) {
	p := cmp.Or(strArg(parsed, "path"), strArg(parsed, "file_path"))
	mount := strArg(parsed, "mount")
	switch {
	case mount != "" && p != "":
		return cleanToolArgSummary(mount + ":" + p), true
	case p != "":
		return cleanToolArgSummary(p), true
	case mount != "":
		return cleanToolArgSummary(mount), true
	default:
		return "", false
	}
}

func summarizeGenericToolArgs(parsed map[string]any) string {
	priorityKeys := []string{
		"query", "q", "term", "search", "url", "uri", "restaurant",
		"name", "title", "location", "city", "channel", "topic",
		"session_id", "device", "server", "action", "path",
		"command", "prompt", "message", "id", "date",
	}
	var vals []string
	seen := make(map[string]struct{})
	for _, k := range priorityKeys {
		if isSensitiveArgKey(k) {
			continue
		}
		if s, ok := scalarArgString(parsed[k]); ok {
			seen[k] = struct{}{}
			vals = append(vals, s)
			if len(vals) >= 2 {
				return cleanToolArgSummary(strings.Join(vals, ", "))
			}
		}
	}
	if len(vals) > 0 {
		return cleanToolArgSummary(strings.Join(vals, ", "))
	}

	keys := make([]string, 0, len(parsed))
	for k := range parsed {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if _, ok := seen[k]; ok || isSensitiveArgKey(k) {
			continue
		}
		if s, ok := scalarArgString(parsed[k]); ok {
			vals = append(vals, fmt.Sprintf("%s=%s", k, s))
			if len(vals) >= 2 {
				break
			}
		}
	}
	return cleanToolArgSummary(strings.Join(vals, ", "))
}

func summarizeToolCallArgs(toolName, argsJSON string) string {
	raw := strings.TrimSpace(argsJSON)
	if raw == "" || raw == "{}" {
		return ""
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || len(parsed) == 0 {
		return ""
	}
	if summarizer := lookupToolArgSummarizer(toolName); summarizer != nil {
		if s, ok := summarizer(parsed); ok {
			return s
		}
	}
	return summarizeGenericToolArgs(parsed)
}

func redactSensitiveValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveArgKey(k) {
				out[k] = "[redacted]"
				continue
			}
			out[k] = redactSensitiveValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactSensitiveValue(item)
		}
		return out
	case string:
		cleaned := reDataURIBase64.ReplaceAllString(val, "[base64 omitted]")
		return truncateText(cleaned, 600)
	default:
		return v
	}
}

func scrubOnePasswordStoreArgsJSON(rawArgs string) string {
	raw := strings.TrimSpace(rawArgs)
	if raw == "" || raw == "{}" {
		return cmp.Or(raw, "{}")
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(raw), &parsed) != nil || len(parsed) == 0 {
		return "{}"
	}
	out := maps.Clone(parsed)
	for k, v := range out {
		if k == "fields" {
			if fieldMap, ok := v.(map[string]any); ok {
				redactedFields := make(map[string]any, len(fieldMap))
				for fk := range fieldMap {
					redactedFields[fk] = "[redacted]"
				}
				out[k] = redactedFields
			}
			continue
		}
		if isSensitiveArgKey(k) {
			out[k] = "[redacted]"
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func scrubToolArgsJSONForStorage(toolName, rawArgs string) string {
	if strings.TrimSpace(toolName) == "onepassword_store_item" {
		return scrubOnePasswordStoreArgsJSON(rawArgs)
	}
	return rawArgs
}

func formatToolArgsPreviewForTool(toolName, argsJSON string) string {
	return formatToolArgsPreview(scrubToolArgsJSONForStorage(toolName, argsJSON))
}

func formatToolArgsPreview(argsJSON string) string {
	raw := strings.TrimSpace(argsJSON)
	if raw == "" || raw == "{}" {
		return ""
	}
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		cleaned := reDataURIBase64.ReplaceAllString(raw, "[base64 omitted]")
		return truncateText(cleaned, maxToolArgsPreviewBytes)
	}
	redacted := redactSensitiveValue(parsed)
	formatted, err := json.MarshalIndent(redacted, "", "  ")
	if err != nil {
		return truncateText(raw, maxToolArgsPreviewBytes)
	}
	text := strings.TrimSpace(string(formatted))
	if text == "" || text == "{}" || text == "null" {
		return ""
	}
	return truncateText(text, maxToolArgsPreviewBytes)
}

func formatToolOutputPreview(outStr string) string {
	raw := strings.TrimSpace(outStr)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[") {
		var parsed any
		if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
			redacted := redactSensitiveValue(parsed)
			if formatted, mErr := json.MarshalIndent(redacted, "", "  "); mErr == nil {
				return truncateText(strings.TrimSpace(string(formatted)), maxToolOutputPreviewBytes)
			}
		}
	}
	cleaned := reDataURIBase64.ReplaceAllString(raw, "[base64 omitted]")
	return truncateText(cleaned, maxToolOutputPreviewBytes)
}

func buildToolStepsWidget(steps []ToolStep, reasoning string, notes []string) WidgetPayload {
	capped := steps
	if len(capped) > maxRunStepsTracked {
		capped = capped[len(capped)-maxRunStepsTracked:]
	}
	topCount := 0
	innerCount := 0
	for _, st := range steps {
		if st.Inner {
			innerCount++
		} else {
			topCount++
		}
	}
	data := map[string]any{
		"steps":      append([]ToolStep(nil), capped...),
		"tool_calls": topCount,
	}
	if innerCount > 0 {
		data["inner_tool_calls"] = innerCount
	}
	if r := strings.TrimSpace(reasoning); r != "" {
		data["reasoning"] = r
	}
	if len(notes) > 0 {
		data["notes"] = append([]string(nil), notes...)
	}
	plural := "s"
	if topCount == 1 {
		plural = ""
	}
	title := fmt.Sprintf("%d tool%s used", topCount, plural)
	if innerCount > 0 {
		innerPlural := "s"
		if innerCount == 1 {
			innerPlural = ""
		}
		title = fmt.Sprintf("%d tool%s · %d inner call%s", topCount, plural, innerCount, innerPlural)
	}
	return WidgetPayload{
		Kind:  "tool_steps",
		Title: title,
		Data:  data,
	}
}

func (e *Engine) executeSingleToolCall(
	ctx context.Context,
	channelID, topicID, model string,
	roundNum, batchSize, idx int,
	tc ToolCall,
	tctx *toolExecContext,
) toolBatchOutcome {
	activeKey := runKey(channelID, topicID)
	startedAt := time.Now()
	startedISO := formatTimerUTC(startedAt)
	callID := effectiveToolCallID(roundNum, idx, tc.ID)
	summary := summarizeToolCallArgs(tc.Function.Name, tc.Function.Arguments)
	argsPreview := formatToolArgsPreviewForTool(tc.Function.Name, tc.Function.Arguments)
	var toolCount, innerCount int
	e.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.Phase = "tool"
		r.ToolName = tc.Function.Name
		r.Round = roundNum
		r.ToolCalls++
		toolCount = r.ToolCalls
		innerCount = r.InnerToolCalls
		r.ActiveTools = append(r.ActiveTools, ActiveToolCall{
			CallID:      callID,
			Name:        tc.Function.Name,
			Summary:     summary,
			ArgsPreview: argsPreview,
			StartedAt:   startedISO,
		})
	})
	runID := e.activeRunID(activeKey, 0)
	e.publishEvent(StreamEvent{
		Type:      "run.tool",
		RunID:     runID,
		ChannelID: channelID,
		TopicID:   topicID,
		Data: map[string]any{
			"state":            "start",
			"call_id":          callID,
			"name":             tc.Function.Name,
			"summary":          summary,
			"args_preview":     argsPreview,
			"model":            model,
			"round":            roundNum,
			"max_rounds":       e.effectiveMaxToolRounds(),
			"tool_calls":       toolCount,
			"inner_tool_calls": innerCount,
			"batch_size":       batchSize,
			"started_at":       startedISO,
		},
	})
	var localWidgets []WidgetPayload
	var localMedia []ContentPart
	var localSteps []ToolStep
	var localStepsMu sync.Mutex
	var localTopicResolved bool
	var localTurnAlert *TurnAlertOverride
	var localReboundTopic *Topic
	localCtx := *tctx
	localCtx.ApprovedReplay = false
	localCtx.Model = model
	localCtx.Round = roundNum
	localCtx.RunRound = roundNum
	localCtx.ParentCallID = callID
	localCtx.Widgets = &localWidgets
	localCtx.PendingMedia = &localMedia
	localCtx.Steps = &localSteps
	localCtx.StepsMu = &localStepsMu
	localCtx.TopicResolved = &localTopicResolved
	localCtx.TurnAlert = &localTurnAlert
	localCtx.ReboundTopic = &localReboundTopic
	outStr, execErr := e.executeTool(ctx, tc, &localCtx)
	if aprErr, ok := errors.AsType[*approvalRequiredError](execErr); ok {
		if autoOut, handled, autoErr := e.tryAutoApproveToolError(ctx, tc, &localCtx, aprErr); handled {
			outStr, execErr = autoOut, autoErr
		}
	}
	if reasErr, isReassign := errors.AsType[*topicReassignedError](execErr); isReassign {
		durMs := time.Since(startedAt).Milliseconds()
		step, errPreview := buildCompletedToolStep(callID, tc, roundNum, summary, argsPreview, reasErr.Error(), durMs, nil)
		e.finishToolRunMetrics(activeKey, channelID, topicID, callID, tc.Function.Name, summary, argsPreview, step, errPreview, roundNum, toolCount)
		return toolBatchOutcome{
			outStr:  reasErr.Error(),
			execErr: reasErr,
			step:    step,
		}
	}
	if execErr == nil && tctx.HasSideEffects != nil && tc.Function.Name != "topic_reassign" && toolReplayPolicy(tc.Function.Name, tc.Function.Arguments) == ReplayPolicyUnsafe {
		tctx.HasSideEffects.Store(true)
	}
	durMs := time.Since(startedAt).Milliseconds()
	step, errPreview := buildCompletedToolStep(callID, tc, roundNum, summary, argsPreview, outStr, durMs, execErr)
	var formattedOut string
	if step.Status != "approval" && ctx.Err() == nil {
		formattedOut = e.persistToolStepOutcome(channelID, topicID, roundNum, idx, callID, tc, step, outStr, execErr, localWidgets, &localMedia, tctx)
	}
	e.finishToolRunMetrics(activeKey, channelID, topicID, callID, tc.Function.Name, summary, argsPreview, step, errPreview, roundNum, toolCount)
	return toolBatchOutcome{
		outStr:        outStr,
		formattedOut:  formattedOut,
		execErr:       execErr,
		widgets:       localWidgets,
		media:         localMedia,
		bridgedSteps:  localSteps,
		step:          step,
		topicResolved: localTopicResolved,
		turnAlert:     localTurnAlert,
		reboundTopic:  localReboundTopic,
	}
}

func buildCompletedToolStep(
	callID string,
	tc ToolCall,
	roundNum int,
	summary, argsPreview, outStr string,
	durMs int64,
	execErr error,
) (ToolStep, string) {
	status := "ok"
	errPreview := ""
	if aprErr, isApr := errors.AsType[*approvalRequiredError](execErr); isApr {
		status = "approval"
		aprErr.CallID = callID
	} else if execErr != nil {
		status = "error"
		errPreview = truncateText(strings.Join(strings.Fields(execErr.Error()), " "), 120)
	}
	step := ToolStep{
		CallID:        callID,
		Name:          tc.Function.Name,
		Summary:       summary,
		ArgsPreview:   argsPreview,
		OutputPreview: formatToolOutputPreview(outStr),
		Status:        status,
		DurationMs:    durMs,
		Error:         errPreview,
		Round:         roundNum,
	}
	return step, errPreview
}

func (e *Engine) persistToolStepOutcome(
	channelID, topicID string,
	roundNum, idx int,
	callID string,
	tc ToolCall,
	step ToolStep,
	outStr string,
	execErr error,
	localWidgets []WidgetPayload,
	localMedia *[]ContentPart,
	tctx *toolExecContext,
) string {
	var formattedOut string
	if execErr != nil {
		formattedOut = fmt.Sprintf(`{"error":%q}`, execErr.Error())
	} else {
		formattedOut = e.formatToolResultForLLMWithMedia(channelID, topicID, tc.Function.Name, outStr, localMedia)
	}
	if tctx != nil && tctx.RunID != "" && e.store != nil {
		if resPayload, mErr := json.Marshal(toolResultStepPayload{
			Content: formattedOut,
			Step:    step,
			Widgets: localWidgets,
			IsError: execErr != nil,
		}); mErr == nil {
			e.warnErr("record tool result run step failed", e.store.RecordRunStep(RunStep{
				RunID:        tctx.RunID,
				Round:        roundNum,
				Seq:          idx + 1,
				Kind:         RunStepToolResult,
				CallID:       callID,
				ToolName:     tc.Function.Name,
				ReplayPolicy: toolReplayPolicy(tc.Function.Name, tc.Function.Arguments),
				PayloadJSON:  string(resPayload),
			}), "run_id", tctx.RunID, "call_id", callID)
		}
	}
	return formattedOut
}

func (e *Engine) completeActiveToolRun(activeKey, callID string, step ToolStep) (toolCount, innerCount int) {
	e.updateActiveRun(activeKey, func(r *ActiveRun) {
		nextActive := make([]ActiveToolCall, 0, len(r.ActiveTools))
		for _, at := range r.ActiveTools {
			if at.CallID != callID {
				nextActive = append(nextActive, at)
			}
		}
		r.ActiveTools = nextActive
		if len(nextActive) > 0 {
			r.Phase = "tool"
			r.ToolName = nextActive[0].Name
		} else {
			r.Phase = "thinking"
			r.ToolName = ""
		}
		r.Steps = append(r.Steps, step)
		if len(r.Steps) > maxRunStepsTracked {
			r.Steps = r.Steps[len(r.Steps)-maxRunStepsTracked:]
		}
		toolCount = r.ToolCalls
		innerCount = r.InnerToolCalls
	})
	return toolCount, innerCount
}

func (e *Engine) finishToolRunMetrics(
	activeKey, channelID, topicID, callID, toolName, summary, argsPreview string,
	step ToolStep,
	errPreview string,
	roundNum, toolCount int,
) {
	runTools, innerCount := e.completeActiveToolRun(activeKey, callID, step)
	if runTools > 0 {
		toolCount = runTools
	}
	runID := e.activeRunID(activeKey, 0)
	e.publishEvent(StreamEvent{
		Type:      "run.tool",
		RunID:     runID,
		ChannelID: channelID,
		TopicID:   topicID,
		Data: map[string]any{
			"state":            "done",
			"call_id":          callID,
			"name":             toolName,
			"summary":          summary,
			"args_preview":     argsPreview,
			"output_preview":   step.OutputPreview,
			"status":           step.Status,
			"duration_ms":      step.DurationMs,
			"error":            errPreview,
			"round":            roundNum,
			"max_rounds":       e.effectiveMaxToolRounds(),
			"tool_calls":       toolCount,
			"inner_tool_calls": innerCount,
		},
	})
}

func (e *Engine) executeToolBatch(
	ctx context.Context,
	channelID, topicID, model string,
	roundNum int,
	calls []ToolCall,
	tctx *toolExecContext,
) ([]ChatMessage, []ToolStep, *approvalRequiredError, error) {
	outcomes := make([]toolBatchOutcome, len(calls))
	if len(calls) == 1 {
		outcomes[0] = e.executeSingleToolCall(ctx, channelID, topicID, model, roundNum, 1, 0, calls[0], tctx)
	} else {
		sem := make(chan struct{}, min(maxParallelToolCalls, len(calls)))
		var wg sync.WaitGroup
		for i, tc := range calls {
			if ctx.Err() != nil {
				break
			}
			sem <- struct{}{}
			wg.Add(1)
			go func(idx int, call ToolCall) {
				defer wg.Done()
				defer func() { <-sem }()
				outcomes[idx] = e.executeSingleToolCall(ctx, channelID, topicID, model, roundNum, len(calls), idx, call, tctx)
			}(i, tc)
		}
		wg.Wait()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}

	toolMsgs := make([]ChatMessage, 0, len(calls)+1)
	batchSteps := make([]ToolStep, 0, len(calls))
	var batchMedia []ContentPart
	for i, tc := range calls {
		res := outcomes[i]
		mergeToolBatchOutcomeCtx(tctx, res)
		if len(res.bridgedSteps) > 0 {
			batchSteps = append(batchSteps, res.bridgedSteps...)
		}
		batchSteps = append(batchSteps, res.step)
		if len(res.widgets) > 0 && tctx.Widgets != nil {
			*tctx.Widgets = append(*tctx.Widgets, res.widgets...)
		}
		if len(res.media) > 0 {
			appendVisionMediaParts(&batchMedia, res.media)
		}
		if reasErr, ok := errors.AsType[*topicReassignedError](res.execErr); ok {
			return nil, batchSteps, nil, reasErr
		}
		if aprErr, ok := errors.AsType[*approvalRequiredError](res.execErr); ok {
			return nil, batchSteps, aprErr, nil
		}
		outStr := res.formattedOut
		if outStr == "" {
			if res.execErr != nil {
				outStr = fmt.Sprintf(`{"error":%q}`, res.execErr.Error())
			} else {
				outStr = e.formatToolResultForLLMWithMedia(channelID, topicID, tc.Function.Name, res.outStr, &batchMedia)
			}
		}
		toolMsgs = append(toolMsgs, ChatMessage{Role: "tool", ToolCallID: effectiveToolCallID(roundNum, i, tc.ID), Content: outStr})
	}
	if len(batchMedia) > 0 {
		parts := make([]ContentPart, 0, 1+len(batchMedia))
		parts = append(parts, ContentPart{Type: "text", Text: "[Visual media loaded from tools/sandbox for inspection:]"})
		parts = append(parts, batchMedia...)
		toolMsgs = append(toolMsgs, ChatMessage{Role: "user", Content: parts})
	}
	return toolMsgs, batchSteps, nil, nil
}

func buildFrontierRetryWidget(prompt, frontierModel string, prob float64) WidgetPayload {
	return WidgetPayload{
		Kind:  "frontier_retry",
		Title: fmt.Sprintf("Borderline complexity (%.0f%%)", prob*100),
		Data: map[string]any{
			"prompt":         prompt,
			"frontier_model": frontierModel,
			"probability":    prob,
		},
	}
}

func (e *Engine) recordTurnGrantUsage(cfg Config, channelID, topicID string, costUSD float64, track bool) {
	if !track {
		return
	}
	exp := formatTimerUTC(time.Now().Add(time.Duration(normalizeRoutingConfig(cfg.Routing).GrantIdleMinutes) * time.Minute))
	if err := e.store.RecordTopicFrontierGrantUsage(channelID, topicID, costUSD, exp); err == nil {
		e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: channelID, TopicID: topicID})
	}
}

func (e *Engine) pauseForFrontierEscalation(ctx context.Context, ch Channel, esc *frontierEscalationArgs, opts turnOptions) error {
	liveCfg := e.Config()
	if !isUntrustedTurn(opts.TriggerSource, opts.UntrustedEvent, opts.UntrustedEventSet) && effectiveAutoApproveForTurn(liveCfg, opts.AutoApprove, false, opts.TriggerSource, opts.UntrustedEvent, opts.UntrustedEventSet) {
		return e.runAgentTurn(ctx, liveCfg, ch, "chat", esc.OriginalPrompt, cmp.Or(esc.FrontierModel, liveCfg.Models.Frontier), turnOptions{
			EventID:         opts.EventID,
			TopicID:         opts.TopicID,
			ReplyToID:       opts.ReplyToID,
			UserMessageID:   opts.UserMessageID,
			AutoApprove:     true,
			TriggerSource:   opts.TriggerSource,
			TriggerUserText: esc.OriginalPrompt,
		})
	}
	rawArgs, err := json.Marshal(esc)
	if err != nil {
		return err
	}
	apr, err := e.store.CreateApproval(Approval{
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
		MessageID: opts.UserMessageID,
		ToolName:  FrontierEscalationTool,
		ArgsJSON:  string(rawArgs),
		Summary:   fmt.Sprintf("Escalate to %s (%.0f%% complex)", esc.FrontierModel, esc.Probability*100),
		RiskLevel: "model",
	})
	if err != nil {
		return err
	}
	runID := runIDOfEvent(opts.EventID)
	if opts.EventID > 0 {
		if cleared, removed := e.clearActiveRunByEvent(opts.EventID); removed && cleared.RunID != "" {
			runID = cleared.RunID
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.ended",
		RunID:     cmp.Or(runID, runKey(ch.ID, opts.TopicID)),
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
		Data:      map[string]any{"status": "paused_approval"},
	})
	e.publishEvent(StreamEvent{Type: "approval", ChannelID: ch.ID, TopicID: opts.TopicID, Data: apr})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: opts.TopicID})
	e.dispatchApprovalNotification(ctx, ch, apr, opts.TriggerSource, false)
	return nil
}

func isSilentTurnSource(source string) bool {
	return source == "agent_watch" || source == "agent_handoff" || source == "conversation_delegation" || source == "event" || source == "event_batch" || source == "event_digest" || source == "heartbeat" || source == "timer" || source == "notify_job"
}

func isSilentTurnContent(source, content string) bool {
	if !isSilentTurnSource(source) {
		return false
	}
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || strings.EqualFold(trimmed, SilentTurnToken) {
		return true
	}
	cleaned := strings.Trim(trimmed, "`*_ \t\r\n.")
	return strings.EqualFold(cleaned, SilentTurnToken)
}

func couldMatchSilentPrefix(raw string) bool {
	cleaned := strings.Trim(strings.TrimSpace(raw), "`*_.")
	if cleaned == "" {
		return true
	}
	low := strings.ToLower(cleaned)
	tok := strings.ToLower(SilentTurnToken)
	return strings.HasPrefix(tok, low) || low == tok
}

func resolveFinalTurnContent(content, lastUIToolRoundText string) string {
	finalContent := strings.TrimSpace(content)
	if lastUIToolRoundText != "" && (finalContent == "" || isUIToolStubReply(finalContent)) {
		return lastUIToolRoundText
	}
	return finalContent
}

func nextUIToolRoundText(turn ChatTurnResult, prev string) string {
	if !allUIToolCalls(turn.ToolCalls) {
		return ""
	}
	if txt := strings.TrimSpace(turn.Content); txt != "" {
		return txt
	}
	return prev
}

func isUIToolName(name string) bool {
	return name == "render_card" || name == "render_a2ui" || name == "render_widget"
}

func allUIToolCalls(calls []ToolCall) bool {
	if len(calls) == 0 {
		return false
	}
	for _, tc := range calls {
		if !isUIToolName(tc.Function.Name) {
			return false
		}
	}
	return true
}

func isUIToolStubReply(text string) bool {
	clean := strings.TrimSpace(text)
	if len(clean) > 220 {
		return false
	}
	low := strings.ToLower(clean)
	for _, marker := range []string{
		"brief is above",
		"brief sent",
		"card attached",
		"card is attached",
		"on the card above",
		"buttons are attached above",
		"choose an action on the card",
		"choose a card button",
		"pick a next action on the card",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func (e *Engine) finishTurnSuccess(ctx context.Context, cfg Config, ch Channel, model, content string, usage StreamUsage, widgets []WidgetPayload, opts turnOptions) error {
	cleaned, rescued := extractFencedUIWidgets(e, content)
	for _, w := range rescued {
		appendWidget(&widgets, w)
	}
	displayText, spokenText := ExtractSpokenText(cleaned)
	trimmed := strings.TrimSpace(displayText)
	actionableIdxs := e.prepareTurnWidgetActions(cfg, e.nowUTC(), widgets)
	msgInput := Message{
		ChannelID:        ch.ID,
		ContextEpoch:     ch.ContextEpoch,
		TopicID:          opts.TopicID,
		ReplyToID:        opts.ReplyToID,
		Role:             "assistant",
		Content:          trimmed,
		Model:            model,
		PromptTokens:     usage.PromptTokens,
		CachedTokens:     usage.CachedTokens,
		CompletionTokens: usage.CompletionTokens,
		CostUSD:          usage.CostUSD,
		Widgets:          widgets,
	}
	var msg Message
	var err error
	if opts.FinalizeRunStatus != "" {
		var duplicate bool
		msg, duplicate, err = e.store.CompleteRunWithMessage(opts.FinalizeRunState, opts.FinalizeRunStatus, msgInput)
		if err != nil {
			return err
		}
		if duplicate {
			return nil
		}
	} else {
		msg, err = e.store.AppendMessage(msgInput)
		if err != nil {
			return err
		}
	}
	msg.SpokenText = spokenText
	if len(actionableIdxs) > 0 {
		e.registerMessageWidgetActions(ctx, msg, actionableIdxs)
	}
	if opts.TopicID != "" {
		e.warnErr("touch topic failed after turn", e.store.TouchTopic(opts.TopicID, truncateText(trimmed, 160), false), "topic_id", opts.TopicID)
		top, topErr := e.store.GetTopic(opts.TopicID)
		isClosed := topErr == nil && top != nil && top.Status != TopicStatusOngoing
		if !opts.TopicResolvedInTurn && !isClosed && turnRequiresUserAttention(ch, opts, widgets) {
			needsUser := true
			_, uErr := e.store.UpdateTopic(opts.TopicID, TopicPatch{NeedsUser: &needsUser})
			e.warnErr("mark topic needs_user failed", uErr, "topic_id", opts.TopicID)
		}
		forceSingleAutonomousTitle := isSilentTurnSource(opts.TriggerSource) && topErr == nil && top != nil && !top.TitleRefined && top.TitleMsgCount == 0
		e.maybeRefineTopicTitle(ctx, cfg, ch, opts.TopicID, forceSingleAutonomousTitle)
	}
	runID := runIDOfEvent(opts.EventID)
	if opts.EventID > 0 {
		if cleared, removed := e.clearActiveRunByEvent(opts.EventID); removed && cleared.RunID != "" {
			runID = cleared.RunID
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.ended",
		RunID:     cmp.Or(runID, runKey(ch.ID, opts.TopicID)),
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
		Data: map[string]any{
			"status":  "completed",
			"message": msg,
		},
	})
	if opts.TopicID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: opts.TopicID})
	}
	e.spawnBG(ctx, observerBGTimeout, func(bgCtx context.Context) {
		pingSent := e.mirrorTurnToDiscord(bgCtx, cfg, ch, opts, msg.ID, msg.Content, widgets)
		e.finalizeMatchedNotifyJobs(bgCtx, cfg, ch, opts, msg, pingSent)
		e.maybeAutoObserve(bgCtx, cfg, ch.ID)
	})
	return nil
}

func (e *Engine) clearTopicNeedsUser(topicID string) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil || !top.NeedsUser {
		return
	}
	cleared := false
	_, uErr := e.store.UpdateTopic(top.ID, TopicPatch{NeedsUser: &cleared})
	e.warnErr("clear topic needs_user failed", uErr, "topic_id", top.ID)
}

func hasActionableChoiceWidgets(widgets []WidgetPayload) bool {
	for _, w := range widgets {
		switch w.Kind {
		case "choices":
			if _, _, ok := lookupWidgetChoice(w, 0); ok {
				return true
			}
		case "a2ui":
			dataMap, _ := w.Data.(map[string]any)
			if btns, _ := uidsl.ExtractA2UIActionButtons(dataMap); len(btns) > 0 {
				return true
			}
		}
	}
	return false
}

func turnRequiresUserAttention(ch Channel, opts turnOptions, widgets []WidgetPayload) bool {
	if opts.TopicResolvedInTurn || ch.ID == "events" || strings.TrimSpace(opts.TopicID) == "" || opts.ProactiveDecision == "quiet_prep" {
		return false
	}
	if opts.TriggerSource == "event_batch" {
		return opts.ProactiveDecision == "suggest" || opts.ProactiveDecision == "escalate"
	}
	switch opts.TriggerSource {
	case "agent_watch", "agent_handoff", "conversation_delegation", "heartbeat", "timer":
		return hasActionableChoiceWidgets(widgets)
	case "event", "event_digest":
		if opts.TriggerSource == "event" && opts.EventType == "agent.transition" {
			return true
		}
		return hasActionableChoiceWidgets(widgets)
	default:
		return false
	}
}

func effectiveAutoApproveForTurn(cfg Config, turnAutoApprove, slashAutoApprove bool, triggerSource string, untrustedEvent, untrustedEventSet bool) bool {
	if isUntrustedTurn(triggerSource, untrustedEvent, untrustedEventSet) {
		return false
	}
	if cfg.AutoApprove || turnAutoApprove || slashAutoApprove {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(triggerSource), "discord") && cfg.Discord.AutoApprove
}

func (e *Engine) isAgentPermissionAutoApprovable(argsJSON string, tctx *toolExecContext) bool {
	if isUntrustedEventTurn(tctx) {
		return false
	}
	if e == nil || e.deps == nil {
		return false
	}
	var args map[string]any
	if json.Unmarshal([]byte(argsJSON), &args) != nil {
		return false
	}
	target := cmp.Or(strArg(args, "agent_id"), strArg(args, "to"), strArg(args, "session_id"))
	if target == "" {
		return false
	}
	meta, err := inspectAgentMeta(e.deps, target)
	if err != nil {
		return false
	}
	return e.resolveRespondOriginTrust(meta, tctx)
}

func (e *Engine) canAutoApprovePendingChallenge(cfg Config, aprErr *approvalRequiredError, turnAutoApprove bool, triggerSource string) bool {
	return e.canAutoApprovePendingChallengeInScope(cfg, aprErr, turnAutoApprove, triggerSource, "", "", false, false)
}

func (e *Engine) canAutoApprovePendingChallengeInScope(cfg Config, aprErr *approvalRequiredError, turnAutoApprove bool, triggerSource, channelID, topicID string, untrustedEvent, untrustedEventSet bool) bool {
	if aprErr == nil {
		return false
	}
	src := strings.TrimSpace(triggerSource)
	if src == "" || strings.EqualFold(src, "approval") {
		src = "chat"
	}
	evalCtx := &toolExecContext{
		ChannelID:         channelID,
		TopicID:           topicID,
		Source:            src,
		TriggerSource:     triggerSource,
		BypassHITL:        turnAutoApprove,
		UntrustedEvent:    untrustedEvent,
		UntrustedEventSet: untrustedEventSet,
		Config:            cfg,
	}
	dec := e.EvaluateHITL(cfg, evalCtx, aprErr.RiskLevel, aprErr.ToolName)
	if dec.Action != hitlActionAllow {
		return false
	}
	if aprErr.ToolName == MCPElicitationApprovalTool {
		var challenge MCPElicitationChallenge
		if json.Unmarshal([]byte(aprErr.ArgsJSON), &challenge) != nil {
			return false
		}
		return PickAutoAllowElicitationChoice(challenge.Options) != ""
	}
	if strings.EqualFold(strings.TrimSpace(aprErr.RiskLevel), "agent_permission") && dec.Reason == "auto_approve" {
		return e.isAgentPermissionAutoApprovable(aprErr.ArgsJSON, evalCtx)
	}
	return true
}

func (e *Engine) effectiveCtxAutoApprove(cfg Config, tctx *toolExecContext) bool {
	if tctx == nil {
		return cfg.AutoApprove
	}
	if isUntrustedEventTurn(tctx) {
		return false
	}
	return effectiveAutoApproveForTurn(cfg, tctx.BypassHITL, false, cmp.Or(tctx.TriggerSource, tctx.Source), tctx.UntrustedEvent, tctx.UntrustedEventSet)
}

func mergeOriginPayloadHints(payload map[string]any, aliases map[string]string, triggerSource *string, autoApprove *bool) {
	if payload == nil {
		return
	}
	if aa, ok := payload["auto_approve"].(bool); ok && aa {
		*autoApprove = true
	}
	if *triggerSource == "" {
		*triggerSource = cmp.Or(strings.TrimSpace(strArg(payload, "trigger_source")), strings.TrimSpace(strArg(payload, "source")))
	}
	if !*autoApprove {
		content := cmp.Or(strArg(payload, "content"), strArg(payload, "prompt"))
		_, slashAA, _ := parseTurnDirectives(content, aliases)
		*autoApprove = slashAA
	}
}

func (e *Engine) lookupOriginUserMessage(msgID int64) *Message {
	if e == nil || e.store == nil || msgID <= 0 {
		return nil
	}
	msg, err := e.store.GetMessageByID(msgID)
	if err != nil || msg == nil {
		return nil
	}
	if msg.Role == "user" {
		return msg
	}
	if msg.ReplyToID <= 0 {
		return nil
	}
	orig, oErr := e.store.GetMessageByID(msg.ReplyToID)
	if oErr != nil {
		return nil
	}
	return orig
}

func (e *Engine) resolveApprovalOriginContext(apr *Approval, payload map[string]any, cfg Config) (triggerSource string, autoApprove bool) {
	if apr == nil {
		return "", false
	}
	mergeOriginPayloadHints(payload, cfg.Models.Aliases, &triggerSource, &autoApprove)
	if e != nil && e.store != nil && apr.RunID != "" {
		if origPayload, ok := e.store.GetRunOriginPayload(apr.RunID); ok {
			mergeOriginPayloadHints(origPayload, cfg.Models.Aliases, &triggerSource, &autoApprove)
		}
	}
	if triggerSource == "" || !autoApprove {
		if userMsg := e.lookupOriginUserMessage(apr.MessageID); userMsg != nil {
			if triggerSource == "" {
				triggerSource = strings.TrimSpace(userMsg.Source)
			}
			if !autoApprove {
				_, slashAA, _ := parseTurnDirectives(userMsg.Content, cfg.Models.Aliases)
				autoApprove = slashAA
			}
		}
	}
	return triggerSource, autoApprove
}

func (e *Engine) completeMCPElicitationChallenge(ctx context.Context, cfg Config, rawArgs string, bypassHITL bool) (string, error) {
	if e.mcp == nil {
		return "", newErr("MCP manager unavailable", http.StatusServiceUnavailable)
	}
	var challenge MCPElicitationChallenge
	if err := json.Unmarshal([]byte(rawArgs), &challenge); err != nil {
		return "", err
	}
	res, err := e.completeMCPElicitationApproval(ctx, cfg, challenge, "", bypassHITL)
	if err != nil {
		if eligErr, ok := errors.AsType[*MCPElicitationRequiredError](err); ok {
			rawCh, mErr := json.Marshal(eligErr.Challenge)
			if mErr == nil {
				return "", &approvalRequiredError{
					ToolName:   MCPElicitationApprovalTool,
					ServerName: eligErr.Challenge.ServerName,
					Summary:    cmp.Or(eligErr.Challenge.Title, "Confirm "+eligErr.Challenge.FullToolName),
					RiskLevel:  "mcp_elicitation",
					ArgsJSON:   string(rawCh),
				}
			}
		}
		return "", err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (e *Engine) tryAutoApproveToolError(ctx context.Context, tc ToolCall, localCtx *toolExecContext, aprErr *approvalRequiredError) (string, bool, error) {
	if e == nil || localCtx == nil || aprErr == nil {
		return "", false, nil
	}
	liveCfg := e.Config()
	if !e.canAutoApprovePendingChallengeInScope(liveCfg, aprErr, localCtx.BypassHITL, cmp.Or(localCtx.TriggerSource, localCtx.Source), localCtx.ChannelID, localCtx.TopicID, localCtx.UntrustedEvent, localCtx.UntrustedEventSet) {
		return "", false, nil
	}
	localCtx.Config = liveCfg
	localCtx.ApprovedReplay = true
	if aprErr.ToolName == MCPElicitationApprovalTool {
		outStr, err := e.completeMCPElicitationChallenge(ctx, liveCfg, aprErr.ArgsJSON, true)
		return outStr, true, err
	}
	outStr, err := e.executeTool(ctx, tc, localCtx)
	return outStr, true, err
}

func (e *Engine) executeAutoApprovedPause(ctx context.Context, liveCfg Config, ch Channel, model string, widgets []WidgetPayload, aprErr *approvalRequiredError, opts turnOptions) error {
	var extraWidgets []WidgetPayload
	extraWidgets = append(extraWidgets, widgets...)
	var res string
	var execErr error
	resumeSource := resolveApprovalResumeSource(opts.TriggerSource)
	toolName := aprErr.ToolName
	argsJSON := cmp.Or(aprErr.ArgsJSON, "{}")
	if aprErr.ToolName == MCPElicitationApprovalTool {
		var challenge MCPElicitationChallenge
		_ = json.Unmarshal([]byte(argsJSON), &challenge)
		if challenge.FullToolName != "" {
			toolName = challenge.FullToolName
			if b, mErr := json.Marshal(cmp.Or[any](challenge.Arguments, map[string]any{})); mErr == nil {
				argsJSON = string(b)
			}
		}
		res, execErr = e.completeMCPElicitationChallenge(ctx, liveCfg, aprErr.ArgsJSON, true)
	} else {
		execArgs := cmp.Or(aprErr.rawArgsJSON, aprErr.ArgsJSON)
		res, execErr = e.executeTool(ctx, ToolCall{
			ID:       cmp.Or(aprErr.CallID, randomHexID("auto")),
			Type:     "function",
			Function: ToolCallFunction{Name: aprErr.ToolName, Arguments: execArgs},
		}, &toolExecContext{
			ChannelID:         ch.ID,
			TopicID:           opts.TopicID,
			Source:            resumeSource,
			TriggerSource:     opts.TriggerSource,
			Config:            liveCfg,
			BypassHITL:        opts.AutoApprove,
			ApprovedReplay:    true,
			UntrustedEvent:    opts.UntrustedEvent,
			UntrustedEventSet: opts.UntrustedEventSet,
			UntrustedEvents:   opts.UntrustedEvents,
			DisableHostTools:  opts.DisableHostTools,
			Widgets:           &extraWidgets,
		})
	}
	if nestedApr, ok := errors.AsType[*approvalRequiredError](execErr); ok {
		return e.pauseForApprovalLockedFallback(ctx, ch, model, StreamUsage{}, extraWidgets, nestedApr, opts)
	}
	var toolSummary string
	var ephemeral *ephemeralToolResult
	callID := cmp.Or(aprErr.CallID, randomHexID("auto"))
	if execErr != nil {
		toolSummary = fmt.Sprintf("Auto-approved action `%s` failed: %s", toolName, truncateText(execErr.Error(), 600))
	} else {
		shaped := e.formatToolResultForLLM(ch.ID, opts.TopicID, toolName, res)
		toolSummary = fmt.Sprintf("Auto-approved action `%s` executed (%s).", toolName, formatByteSize(int64(len(res))))
		ephemeral = &ephemeralToolResult{
			CallID:   callID,
			ToolName: toolName,
			ArgsJSON: argsJSON,
			Content:  shaped,
		}
	}
	if aprErr.ServerName != "" {
		e.activateMCPServers(ch.ID, opts.TopicID, []string{aprErr.ServerName})
	}
	resumeSkipCallID := cmp.Or(opts.ResumeSkipCallID, aprErr.CallID)
	if opts.ResumeRunID != "" && e.store != nil {
		e.warnErr("resume auto-approved run state failed", e.store.FinishRun(opts.ResumeRunID, RunStatusRunning), "run_id", opts.ResumeRunID)
	}
	return e.runAgentTurn(ctx, liveCfg, ch, resumeSource, toolSummary, model, turnOptions{
		EventID:             opts.EventID,
		TopicID:             opts.TopicID,
		ReplyToID:           opts.ReplyToID,
		AutoApprove:         opts.AutoApprove,
		TriggerSource:       "approval",
		TriggerUserText:     toolSummary,
		EphemeralToolResult: ephemeral,
		InitialWidgets:      extraWidgets,
		ResumeRunID:         opts.ResumeRunID,
		ResumeRunRound:      opts.ResumeRunRound,
		ResumeSkipCallID:    resumeSkipCallID,
		UntrustedEvent:      opts.UntrustedEvent,
		UntrustedEventSet:   opts.UntrustedEventSet,
		UntrustedEvents:     opts.UntrustedEvents,
		DisableHostTools:    opts.DisableHostTools,
	})
}

func (e *Engine) pauseForApproval(ctx context.Context, ch Channel, model string, usage StreamUsage, widgets []WidgetPayload, aprErr *approvalRequiredError, opts turnOptions) error {
	liveCfg := e.Config()
	if e.canAutoApprovePendingChallengeInScope(liveCfg, aprErr, opts.AutoApprove, opts.TriggerSource, ch.ID, opts.TopicID, opts.UntrustedEvent, opts.UntrustedEventSet) {
		return e.executeAutoApprovedPause(ctx, liveCfg, ch, model, widgets, aprErr, opts)
	}
	return e.pauseForApprovalLockedFallback(ctx, ch, model, usage, widgets, aprErr, opts)
}

func (e *Engine) pauseForApprovalLockedFallback(ctx context.Context, ch Channel, model string, usage StreamUsage, widgets []WidgetPayload, aprErr *approvalRequiredError, opts turnOptions) error {
	msg, apr, err := e.store.PauseRunWithApproval(opts.PauseRunState, Message{
		ChannelID:        ch.ID,
		ContextEpoch:     ch.ContextEpoch,
		TopicID:          opts.TopicID,
		ReplyToID:        opts.ReplyToID,
		Role:             "assistant",
		Content:          "Paused awaiting your approval: " + aprErr.Summary,
		Model:            model,
		PromptTokens:     usage.PromptTokens,
		CachedTokens:     usage.CachedTokens,
		CompletionTokens: usage.CompletionTokens,
		CostUSD:          usage.CostUSD,
		Widgets:          widgets,
	}, Approval{
		ChannelID:       ch.ID,
		TopicID:         opts.TopicID,
		RunID:           opts.ResumeRunID,
		RunRound:        opts.ResumeRunRound,
		CallID:          aprErr.CallID,
		ToolName:        aprErr.ToolName,
		ServerName:      aprErr.ServerName,
		ArgsJSON:        aprErr.ArgsJSON,
		Summary:         aprErr.Summary,
		RiskLevel:       aprErr.RiskLevel,
		UntrustedTurn:   opts.UntrustedEvent,
		UntrustedEvents: approvalUntrustedEventsForTurn(opts),
	})
	if err != nil {
		return err
	}
	if aprErr.rawArgsJSON != "" {
		e.rememberPendingOPArgs(apr.ID, aprErr.rawArgsJSON)
	}
	runID := runIDOfEvent(opts.EventID)
	if opts.EventID > 0 {
		if cleared, removed := e.clearActiveRunByEvent(opts.EventID); removed && cleared.RunID != "" {
			runID = cleared.RunID
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.ended",
		RunID:     cmp.Or(runID, runKey(ch.ID, opts.TopicID)),
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
		Data: map[string]any{
			"status":  "paused_approval",
			"message": msg,
		},
	})
	e.publishEvent(StreamEvent{Type: "approval", ChannelID: ch.ID, TopicID: opts.TopicID, Data: apr})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: opts.TopicID})
	e.dispatchApprovalNotification(ctx, ch, apr, opts.TriggerSource, true)
	return nil
}

func (e *Engine) activeNotifier(cfg NotificationsConfig) Notifier {
	e.notifyMu.RLock()
	custom := e.notifier
	e.notifyMu.RUnlock()
	if custom != nil {
		return custom
	}
	return NewDiscordWebhookNotifier(cfg, e.getOPReader(), nil)
}

func (e *Engine) dispatchNotification(ctx context.Context, n Notification) error {
	if e.IsNotificationRead(n) {
		return nil
	}
	cfg := e.Config()
	if !cfg.Notifications.Enabled {
		return nil
	}
	return e.activeNotifier(cfg.Notifications).Send(ctx, n)
}

func canDeliverOutboxExternally(cfg Config, item OutboxItem) bool {
	if cfg.Discord.Enabled && item.ChannelID != "events" && resolveDiscordTargetChannelID(cfg.Discord, item.ChannelID, true) != "" {
		return true
	}
	return cfg.Notifications.Enabled && priorityMeetsMin(item.Priority, cfg.Notifications.MinPriority)
}

func (e *Engine) claimOutboxInFlight(id int64) bool {
	if id <= 0 {
		return true
	}
	e.outboxMu.Lock()
	defer e.outboxMu.Unlock()
	if e.outboxInFlight == nil {
		e.outboxInFlight = make(map[int64]bool)
	}
	if e.outboxInFlight[id] {
		return false
	}
	e.outboxInFlight[id] = true
	return true
}

func (e *Engine) releaseOutboxInFlight(id int64) {
	if id <= 0 {
		return
	}
	e.outboxMu.Lock()
	delete(e.outboxInFlight, id)
	e.outboxMu.Unlock()
}

func (e *Engine) clearOutboxTracking(id int64) {
	if id <= 0 {
		return
	}
	e.outboxMu.Lock()
	delete(e.outboxRetryAfter, id)
	delete(e.outboxDeferredLogged, id)
	e.outboxMu.Unlock()
}

func (e *Engine) setOutboxRetryAfter(id int64, until time.Time) {
	if id <= 0 {
		return
	}
	e.outboxMu.Lock()
	if e.outboxRetryAfter == nil {
		e.outboxRetryAfter = make(map[int64]time.Time)
	}
	e.outboxRetryAfter[id] = until
	e.outboxMu.Unlock()
}

func (e *Engine) logOutboxDeferredOnce(item OutboxItem) {
	if e == nil || item.ID <= 0 {
		return
	}
	e.outboxMu.Lock()
	if e.outboxDeferredLogged == nil {
		e.outboxDeferredLogged = make(map[int64]bool)
	}
	if e.outboxDeferredLogged[item.ID] {
		e.outboxMu.Unlock()
		return
	}
	e.outboxDeferredLogged[item.ID] = true
	e.outboxMu.Unlock()
	headline := cmp.Or(strings.TrimSpace(item.Title), truncateText(strings.TrimSpace(item.Body), 80), "Notification")
	e.appendSystemChannelNotice("events", "event:outbox",
		fmt.Sprintf("[OUTBOX] deferred #%s (%s) until quiet hours end: %s", item.ChannelID, cmp.Or(item.Priority, "normal"), headline))
}

func (e *Engine) dispatchOutboxNotification(ctx context.Context, item OutboxItem) {
	e.dispatchOutboxNotificationAt(ctx, item, time.Now())
}

func (e *Engine) expireOutboxItem(item OutboxItem) {
	if e == nil || e.store == nil || item.ID <= 0 {
		return
	}
	e.warnErr("mark expired outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
	e.clearOutboxTracking(item.ID)
	headline := cmp.Or(strings.TrimSpace(item.Title), truncateText(strings.TrimSpace(item.Body), 80), "Notification")
	e.appendSystemChannelNotice("events", "event:outbox",
		fmt.Sprintf("[OUTBOX] expired #%s (%s): %s", item.ChannelID, cmp.Or(item.Priority, "normal"), headline))
}

func (e *Engine) dispatchOutboxNotificationAt(ctx context.Context, item OutboxItem, now time.Time) {
	var expiresAt time.Time
	if strings.TrimSpace(item.ExpiresAt) != "" {
		if exp, ok := parseMessageTime(item.ExpiresAt); ok {
			expiresAt = exp
			if !now.Before(expiresAt) {
				e.expireOutboxItem(item)
				return
			}
		}
	}
	if !e.claimOutboxInFlight(item.ID) {
		return
	}
	defer e.releaseOutboxInFlight(item.ID)
	if item.ID > 0 && e.store != nil && e.store.IsOutboxDelivered(item.ID) {
		e.clearOutboxTracking(item.ID)
		return
	}

	cfg := e.Config()
	reqCtx, cancel := context.WithTimeout(ctx, e.readReceiptGraceDuration(cfg)+15*time.Second)
	defer cancel()
	if e.waitForOutboxReadReceipt(reqCtx, cfg, item) {
		e.warnErr("mark outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
		e.clearOutboxTracking(item.ID)
		return
	}

	prio := strings.ToLower(cmp.Or(strings.TrimSpace(item.Priority), "normal"))
	pol := effectiveChannelAlertPolicy(cfg.Events.Alerting, item.ChannelID)
	viewingTarget, activeOther := e.webPresenceState(now, "outbox", item.ChannelID, "")
	dec := evaluateNotificationFlowchart(NotificationEvalInput{
		Kind:             NotifyKindOutbox,
		ChannelID:        item.ChannelID,
		TriggerSource:    "outbox",
		Priority:         prio,
		Actionable:       item.Actionable,
		TimeSensitive:    item.TimeSensitive,
		Urgent:           prio == "urgent",
		FYI:              prio == "low",
		HasDiscordCh:     resolveDiscordTargetChannelID(cfg.Discord, item.ChannelID, true) != "",
		MirrorAllowed:    true,
		WebViewingTarget: viewingTarget,
		WebActiveOther:   activeOther,
		QuietHours:       inQuietHours(cfg.Events, now),
		ChannelPolicy:    pol,
		Now:              now,
		ExpiresAt:        expiresAt,
		BaseReason:       "outbox",
	}, cfg.Discord.AuthorizedUserID)

	switch dec.Action {
	case NotifyActionDrop:
		if dec.Expired {
			e.expireOutboxItem(item)
		} else {
			e.warnErr("mark dropped outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
			e.clearOutboxTracking(item.ID)
		}
		return
	case NotifyActionDefer:
		e.logOutboxDeferredOnce(item)
		return
	}

	if cfg.Discord.Enabled && e.sendOutboxToDiscord(reqCtx, cfg, item, dec) {
		e.warnErr("mark outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
		e.clearOutboxTracking(item.ID)
		return
	}
	if !cfg.Notifications.Enabled {
		if canDeliverOutboxExternally(cfg, item) {
			e.setOutboxRetryAfter(item.ID, now.Add(5*time.Minute))
		}
		return
	}
	if err := e.dispatchNotification(reqCtx, Notification{
		Category:  "outbox",
		ChannelID: item.ChannelID,
		OutboxID:  item.ID,
		Priority:  item.Priority,
		Title:     cmp.Or(item.Title, "Assistant Notification"),
		Summary:   item.Body,
		Silent:    dec.Silent,
	}); err == nil {
		e.warnErr("mark outbox delivered failed", e.store.MarkOutboxDelivered(item.ID), "outbox_id", item.ID)
		e.clearOutboxTracking(item.ID)
	} else {
		e.log().Warn("dispatch outbox notification failed", "outbox_id", item.ID, "channel_id", item.ChannelID, "err", err)
		e.setOutboxRetryAfter(item.ID, now.Add(5*time.Minute))
	}
}

// FlushDeferredOutboxNotifications delivers undelivered outbox notifications once quiet hours end.
func (e *Engine) FlushDeferredOutboxNotifications(ctx context.Context, now time.Time) int {
	if e == nil || e.store == nil {
		return 0
	}
	cfg := e.Config()
	if inQuietHours(cfg.Events, now) || (!cfg.Discord.Enabled && !cfg.Notifications.Enabled) {
		return 0
	}
	items, err := e.store.ListOutbox(50, true)
	if err != nil || len(items) == 0 {
		return 0
	}
	slices.Reverse(items)

	sent := 0
	for _, item := range items {
		if strings.TrimSpace(item.ExpiresAt) != "" {
			if exp, ok := parseMessageTime(item.ExpiresAt); ok && !now.Before(exp) {
				e.expireOutboxItem(item)
				continue
			}
		}
		if createdAt, ok := parseMessageTime(item.CreatedAt); ok && now.Sub(createdAt) > 24*time.Hour {
			e.expireOutboxItem(item)
			continue
		}
		if sent >= 10 {
			break
		}
		if !canDeliverOutboxExternally(cfg, item) {
			continue
		}
		e.outboxMu.Lock()
		retryAfter := e.outboxRetryAfter[item.ID]
		e.outboxMu.Unlock()
		if !retryAfter.IsZero() && now.Before(retryAfter) {
			continue
		}
		e.dispatchOutboxNotificationAt(ctx, item, now)
		sent++
	}
	return sent
}

// TestNotification verifies that configured Discord Webhook notifications resolve and deliver cleanly.
func (e *Engine) TestNotification(ctx context.Context) error {
	cfg := e.Config()
	return e.activeNotifier(cfg.Notifications).Send(ctx, Notification{
		Category:  "test",
		ChannelID: "general",
		Priority:  "normal",
		Title:     "Fleet Assistant Test Alert",
		Summary:   "Outbound-only Discord webhook notifications are connected and working.",
		Fields: []NotificationField{
			{Name: "Status", Value: "OK", Inline: true},
		},
	})
}

func (e *Engine) activeMCPServerSet(channelID, topicID string) map[string]bool {
	key := runKey(channelID, topicID)
	e.activeMCPMu.RLock()
	set, ok := e.activeMCP[key]
	if ok {
		out := make(map[string]bool, len(set))
		for k, v := range set {
			if v {
				out[k] = true
			}
		}
		e.activeMCPMu.RUnlock()
		return out
	}
	e.activeMCPMu.RUnlock()

	cleanTop := strings.TrimSpace(topicID)
	if cleanTop == "" || e.store == nil {
		return nil
	}
	topic, err := e.store.GetTopic(cleanTop)
	if err != nil {
		return nil
	}
	e.activeMCPMu.Lock()
	defer e.activeMCPMu.Unlock()
	if existing, exists := e.activeMCP[key]; exists {
		out := make(map[string]bool, len(existing))
		for k, v := range existing {
			if v {
				out[k] = true
			}
		}
		return out
	}
	hydrated := make(map[string]bool, len(topic.ActiveMCPServers))
	for _, s := range topic.ActiveMCPServers {
		clean := strings.ToLower(strings.TrimSpace(s))
		if clean != "" {
			hydrated[clean] = true
		}
	}
	e.activeMCP[key] = hydrated
	out := make(map[string]bool, len(hydrated))
	maps.Copy(out, hydrated)
	return out
}

func (e *Engine) activateMCPServers(channelID, topicID string, names []string) {
	if len(names) == 0 {
		return
	}
	enabled := make(map[string]bool)
	for _, raw := range e.EffectiveMCPServers() {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name != "" && srv.Enabled {
			enabled[srv.Name] = true
		}
	}
	var valid []string
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" || seen[clean] || !enabled[clean] {
			continue
		}
		seen[clean] = true
		valid = append(valid, clean)
	}
	if len(valid) == 0 {
		return
	}

	// Ensure existing persisted topic state is hydrated before unioning.
	_ = e.activeMCPServerSet(channelID, topicID)

	key := runKey(channelID, topicID)
	e.activeMCPMu.Lock()
	set := e.activeMCP[key]
	if set == nil {
		set = make(map[string]bool, len(valid))
		e.activeMCP[key] = set
	}
	changed := false
	for _, name := range valid {
		if !set[name] {
			set[name] = true
			changed = true
		}
	}
	var all []string
	if changed {
		all = make([]string, 0, len(set))
		for name, ok := range set {
			if ok {
				all = append(all, name)
			}
		}
		slices.Sort(all)
	}
	e.activeMCPMu.Unlock()

	if changed {
		if cleanTop := strings.TrimSpace(topicID); cleanTop != "" && e.store != nil {
			_, _ = e.store.UpdateTopic(cleanTop, TopicPatch{ActiveMCPServers: &all})
		}
	}
}

func (e *Engine) clearActiveMCPServers(channelID, topicID string) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	e.activeMCPMu.Lock()
	defer e.activeMCPMu.Unlock()
	if cleanTop != "" {
		delete(e.activeMCP, runKey(cleanCh, cleanTop))
		return
	}
	delete(e.activeMCP, cleanCh)
	prefix := cleanCh + ":"
	for k := range e.activeMCP {
		if strings.HasPrefix(k, prefix) {
			delete(e.activeMCP, k)
		}
	}
}
