package assistant

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	maxToolRounds                  = 1000
	defaultBackgroundMaxToolRounds = 6
	defaultQuietPrepMaxToolRounds  = 4
	defaultDelegatedMaxToolRounds  = 20
	maxConcurrentWorkers           = 8
	maxBackgroundWorkers           = 4
	maxInboxTransientRetries       = 2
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

	configWriteMu     sync.Mutex
	memoryMu          sync.Mutex
	extractorNotifyCh chan struct{}
	observerMu        sync.Mutex
	observerLogW      io.Writer
	vaultSyncMu       sync.Mutex
	lastEmbedSync     map[string]time.Time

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
	testOnEventProcess       func(context.Context, events.Event)

	notifyMu sync.RWMutex
	notifier Notifier

	routerMu                 sync.Mutex
	lastEscalate             map[string]time.Time
	lastConversationEscalate map[string]time.Time
	lastOpsReconcileAt       time.Time
	waitingAlerted           map[string]string
	waitingAlertedLoaded     bool
	waitingWatchAlerted      map[string]time.Time
	certAlerted              map[string]string
	lastHandoffAt            map[string]time.Time
	triageMu                 sync.Mutex
	triageLastSweepAt        time.Time
	triageRetryCounts        map[string]int
	triageRetryBackoffUntil  time.Time
	triageRetryMode          string
	briefingRecheckLastAt    time.Time
	briefingQueueMu          sync.Mutex
	loudPingMu               sync.Mutex
	recentLoudPings          []time.Time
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
	composerWarmMu              sync.Mutex
	composerWarmAt              map[string]time.Time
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

	actionMu       sync.RWMutex
	actionsSeeded  bool
	actionVecCache []actionVecRow
	actionVecModel string

	outboxMu             sync.Mutex
	outboxInFlight       map[int64]bool
	outboxDeferredLogged map[int64]bool
	outboxRetryAfter     map[int64]time.Time
}

// Open initializes assistant.db, assistant.json, and the default Markdown assistant vault directory.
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
		extractorNotifyCh:    make(chan struct{}, 1),
		subscribers:          make(map[chan StreamEvent]struct{}),
		lastEscalate:         make(map[string]time.Time),
		waitingAlerted:       make(map[string]string),
		waitingWatchAlerted:  make(map[string]time.Time),
		certAlerted:          make(map[string]string),
		lastHandoffAt:        make(map[string]time.Time),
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
		composerWarmAt:       make(map[string]time.Time),
		receiptWaiters:       make(map[string][]chan struct{}),
		outboxInFlight:       make(map[int64]bool),
		outboxDeferredLogged: make(map[int64]bool),
		outboxRetryAfter:     make(map[int64]time.Time),
		triageRetryCounts:    make(map[string]int),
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
	case "timer", "schedule":
		module, stream = "schedules", "schedules."+cleanTurn
	case "inbox", "sqs":
		module, stream = "inbox", "inbox.turn"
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
	e.migrateLegacyHeartbeatChecklist()
	if e.sandbox != nil {
		var pinned map[string]bool
		if e.store != nil {
			pinned = e.store.PinnedEphemeralDirs()
		}
		e.sandbox.CleanupStaleEphemeralWorkDirsExcept(pinned)
	}
	e.ReconcilePendingCleanups(parent, time.Now().UTC())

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
	e.wg.Add(8)
	e.cfgMu.Unlock()

	go e.runWorker(ctx)
	go e.runEventRouter(ctx)
	go e.runScheduler(ctx)
	go e.runDiscordGateway(ctx)
	go e.runInboxPoller(ctx)
	go e.runCatalogNotifier(ctx)
	go e.runPluginRefresher(ctx)
	go e.runMemoryExtractorLoop(ctx)
	e.spawnBG(ctx, observerBGTimeout, func(cutCtx context.Context) {
		_, _ = e.RunLegacyMemoryCutover(cutCtx)
	})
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

func (e *Engine) isRunning() bool {
	if e == nil {
		return false
	}
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	return e.cancel != nil && !e.stopped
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
