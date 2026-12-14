package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/telemetry"
	"github.com/bdatdo0601/fleet/internal/version"
	"github.com/bdatdo0601/fleet/internal/ws"
)

// HookEnvelope is the fast local UDS payload sent from `fleet agent-hook` to `fleet node`.
type HookEnvelope struct {
	Harness              string            `json:"harness"`
	Backend              string            `json:"backend,omitempty"`
	Event                string            `json:"event"`
	RawID                string            `json:"raw_id"`
	PID                  *int              `json:"pid,omitempty"`
	CWD                  string            `json:"cwd,omitempty"`
	Transcript           string            `json:"transcript_path,omitempty"`
	State                string            `json:"state"`
	StopReason           string            `json:"stop_reason,omitempty"`
	PendingAction        map[string]string `json:"pending_action,omitempty"`
	Name                 string            `json:"name,omitempty"`
	Title                string            `json:"title,omitempty"`
	ClaudeSocket         string            `json:"claude_socket,omitempty"`
	ClaudeToken          string            `json:"claude_token,omitempty"`
	AgyLSAddress         string            `json:"agy_ls_address,omitempty"`
	AgyCSRFToken         string            `json:"agy_csrf_token,omitempty"`
	RexSession           string            `json:"rex_session,omitempty"`
	RexBlock             string            `json:"rex_block,omitempty"`
	TmuxPane             string            `json:"tmux_pane,omitempty"`
	ToolError            string            `json:"tool_error,omitempty"`
	LastAssistantMessage string            `json:"last_assistant_message,omitempty"`
	FullyIdle            *bool             `json:"fully_idle,omitempty"`
	SubagentID           string            `json:"subagent_id,omitempty"`
	SubagentType         string            `json:"subagent_type,omitempty"`
}

// Opts configures the `fleet node` daemon.
type Opts struct {
	Device               string
	APIURL               string
	SocketPath           string
	StateDir             string
	HomeDir              string
	SkillsDir            string
	EnableSkillSync      bool
	DisableSkillSymlinks bool
	LocalTagFilter       []string
	DefaultBackend       string
	DefaultPolicy        session.Policy
	ReconcileInterval    time.Duration
	HeartbeatInterval    time.Duration
	StreamPollInterval   time.Duration
	TurnCompleteGrace    time.Duration
	DigestFlushWait      time.Duration
	WSPingInterval       time.Duration
	WSPongTimeout        time.Duration
	AgentAPIBin          string
	CodexBin             string
	CodexAppServerSock   string
	DisableCodexAppSrv   bool
	DisableStreamTailer  bool
	Stdout               io.Writer
	Stderr               io.Writer
	StartSessionFn       func(session.StartOpts) (string, error)
	KillAgentFn          func(session.KillTarget, io.Writer, io.Writer) error
	KillAllAgentsFn      func(string, []session.KillTarget, io.Writer, io.Writer) error
	RunCmdFn             RunCmdFn
	RunCaptureCmdFn      RunCaptureCmdFn
	SendClaudeFn         SendClaudeUDSFn
	ProbeProvidersFn     func() []agents.ProviderProfile
	ProbeSocketFn        func(string) bool
	PIDAliveFn           func(int) bool
	CheckAgyStatusFn     func(string) (session.AgyConversationStatus, error)
	DiscoverAgyHubFn     func() (lsAddr, csrfToken string, err error)
	CheckBgProcsFn       func(harness string, pid int) []string
	ListAgyAppFn         func() []session.AgyAppSessionInfo
	CollectArtifactsFn   func(harness, rawID, cwd string) []agents.ArtifactInfo
	ReadArtifactFn       func(agents.NodeReadArtifactParams) (agents.NodeReadArtifactResult, error)
	CollectMachineFn     func(context.Context) (telemetry.MachineSample, error)
}

// Daemon is the unified per-Mac Fleet node daemon.
type Daemon struct {
	opts                Opts
	device              string
	apiURL              string
	startedAt           time.Time
	mu                  sync.Mutex
	sessions            map[string]*trackedSession
	lastMachineSampleAt time.Time
	connMu              sync.Mutex
	conn                *ws.WSConn

	drivers map[string]ProviderDriver
	codexAS *codexAppServerClient
	browser *BrowserManager

	persistMu        sync.Mutex
	persistSeq       uint64
	lastPersistedSeq uint64

	// Ordered node->hub frame queue, guarded by mu (see outbox.go).
	out     []agents.NodeFrame
	outGen  uint64 // current connection generation; 0 while offline
	outSeq  uint64
	outWake chan struct{}

	// Gateway state (skills, catalog, peer roster, unread peer inbox).
	gatewayMu         sync.RWMutex
	deviceProfile     string
	effectiveTags     []string
	skillManifestHash string
	catalogHash       string
	remoteSkills      []agents.SkillBundle
	skills            map[string]agents.SkillBundle
	tools             []agents.ToolCatalogEntry
	peers             []agents.PeerSummary
	peerInbox         map[string][]agents.PeerInboxItem
	lastSyncEpoch     uint64
}

// New constructs a Daemon from opts.
func New(opts Opts) (*Daemon, error) {
	opts.Stdout = cmp.Or(opts.Stdout, io.Discard)
	opts.Stderr = cmp.Or(opts.Stderr, io.Discard)
	if opts.ReconcileInterval <= 0 {
		opts.ReconcileInterval = 5 * time.Second
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = 60 * time.Second
	}
	if opts.StreamPollInterval <= 0 {
		opts.StreamPollInterval = 1500 * time.Millisecond
	}
	if opts.TurnCompleteGrace <= 0 {
		opts.TurnCompleteGrace = 3 * time.Second
	}
	if opts.DigestFlushWait == 0 {
		opts.DigestFlushWait = 150 * time.Millisecond
	}
	dev := strings.TrimSpace(opts.Device)
	apiURL := strings.TrimSpace(opts.APIURL)
	if dev == "" || apiURL == "" || len(opts.LocalTagFilter) == 0 {
		if nodeCfg, err := client.LoadNode(); err == nil {
			dev = cmp.Or(dev, strings.TrimSpace(nodeCfg.Name))
			apiURL = cmp.Or(apiURL, strings.TrimSpace(nodeCfg.API))
			if len(opts.LocalTagFilter) == 0 && len(nodeCfg.TagsFilter) > 0 {
				opts.LocalTagFilter = slices.Clone(nodeCfg.TagsFilter)
			}
		}
	}
	if apiURL == "" {
		resolved, err := client.ResolveAPI("")
		if err != nil {
			return nil, err
		}
		apiURL = resolved
	}
	if dev == "" {
		if h, err := os.Hostname(); err == nil {
			dev = strings.ToLower(strings.TrimSuffix(h, ".local"))
		}
	}
	d := &Daemon{
		opts:      opts,
		device:    dev,
		apiURL:    apiURL,
		startedAt: time.Now().UTC(),
		sessions:  map[string]*trackedSession{},
		browser: NewBrowserManager(BrowserManagerOpts{
			StateDir: opts.StateDir,
			HomeDir:  opts.HomeDir,
			Stderr:   opts.Stderr,
		}),
	}
	d.initDrivers()
	d.loadPersistedSessions()
	d.loadGatewayCache()
	return d, nil
}

func apiToNodeWSURL(rawAPI string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawAPI))
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported API scheme %q", u.Scheme)
	}
	u.Path = "/v1/node/ws"
	u.RawQuery = ""
	return u.String(), nil
}

const (
	initialReconnectBackoff = 1 * time.Second
	maxReconnectBackoff     = 15 * time.Second
	healthyConnResetAge     = 30 * time.Second
	maxConcurrentNodeRPCs   = 32
)

func nextReconnectBackoff(curBackoff, connDuration time.Duration) (delay, nextBackoff time.Duration) {
	if connDuration >= healthyConnResetAge {
		curBackoff = initialReconnectBackoff
	}
	jitterBound := min(curBackoff/4, 250*time.Millisecond)
	var jitter time.Duration
	if jitterBound > 0 {
		jitter = rand.N(jitterBound + 1)
	}
	delay = curBackoff + jitter
	nextBackoff = min(curBackoff*2, maxReconnectBackoff)
	return delay, nextBackoff
}

// Run starts the local UDS hook receiver, reconciler loop, and persistent Lighthouse WS loop until ctx is canceled.
func (d *Daemon) Run(ctx context.Context) error {
	wsURL, err := apiToNodeWSURL(d.apiURL)
	if err != nil {
		return err
	}

	sockPath := cmp.Or(strings.TrimSpace(d.opts.SocketPath), paths.NodeSocketPath())
	udsSrv, sockInfo, err := d.startLocalUDSServer(sockPath)
	if err != nil {
		return err
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = udsSrv.Shutdown(shutCtx)
		cancel()
		if sockInfo != nil {
			if curInfo, statErr := os.Stat(sockPath); statErr == nil && os.SameFile(sockInfo, curInfo) {
				_ = os.Remove(sockPath)
			}
		}
	}()

	runCtx, cancelRun := context.WithCancel(ctx)
	var bgWG sync.WaitGroup
	defer bgWG.Wait()
	defer cancelRun()

	bgWG.Go(func() { d.runReconcileLoop(runCtx) })
	if !d.opts.DisableStreamTailer {
		bgWG.Go(func() { d.runStreamTailLoop(runCtx) })
	}
	if !d.opts.DisableCodexAppSrv && d.codexAS != nil {
		bgWG.Go(func() { d.codexAS.run(runCtx) })
	}

	backoff := initialReconnectBackoff
	for {
		if ctx.Err() != nil {
			return nil
		}
		startedAt := time.Now()
		connErr := d.runWSConnection(ctx, wsURL)
		if ctx.Err() != nil {
			return nil
		}
		delay, next := nextReconnectBackoff(backoff, time.Since(startedAt))
		backoff = next
		if connErr != nil {
			_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node (%s) disconnected: %v; reconnecting in %s\n", d.device, connErr, delay)
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

func (d *Daemon) browserManager() *BrowserManager {
	if d.browser == nil {
		d.browser = NewBrowserManager(BrowserManagerOpts{
			StateDir: d.opts.StateDir,
			HomeDir:  d.opts.HomeDir,
			Stderr:   d.opts.Stderr,
		})
	}
	return d.browser
}

func (d *Daemon) runReconcileLoop(ctx context.Context) {
	ticker := time.NewTicker(d.opts.ReconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.Reconcile(ctx)
			d.browserManager().Reconcile(ctx)
		}
	}
}

func probeUDSListening(sockPath string) bool {
	p := strings.TrimSpace(sockPath)
	if p == "" {
		return false
	}
	conn, err := net.DialTimeout("unix", p, 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (d *Daemon) startLocalUDSServer(sockPath string) (*http.Server, os.FileInfo, error) {
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, nil, err
	}
	if probeUDSListening(sockPath) {
		return nil, nil, fmt.Errorf("node socket %s is already active", sockPath)
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", sockPath, err)
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	_ = os.Chmod(sockPath, 0o600)
	sockInfo, _ := os.Stat(sockPath)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", d.handleLocalHook)
	mux.HandleFunc("GET /status", d.handleLocalStatus)
	mux.HandleFunc("POST /mcp/rpc", d.handleLocalMCPRPC)
	mux.HandleFunc("GET /browser/status", d.handleLocalBrowserStatus)
	mux.HandleFunc("POST /browser/ensure", d.handleLocalBrowserEnsure)
	mux.HandleFunc("POST /browser/stop", d.handleLocalBrowserStop)
	mux.HandleFunc("POST /browser/restart", d.handleLocalBrowserRestart)
	mux.HandleFunc("POST /browser/open", d.handleLocalBrowserOpen)

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node uds error: %v\n", err)
		}
	}()
	return srv, sockInfo, nil
}

func (d *Daemon) handleLocalStatus(w http.ResponseWriter, r *http.Request) {
	d.connMu.Lock()
	connected := d.conn != nil
	d.connMu.Unlock()
	d.mu.Lock()
	count := len(d.sessions)
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"device":    d.device,
		"connected": connected,
		"sessions":  count,
		"version":   version.String(),
		"browser":   d.browserManager().Status(r.Context()),
	})
}

// HookResponse is returned by `fleet node` on POST /hook to enrich harness hooks with peer context and inbox items.
type HookResponse struct {
	OK         bool                   `json:"ok"`
	SessionID  string                 `json:"session_id,omitempty"`
	PeerRoster []agents.PeerSummary   `json:"peer_roster,omitempty"`
	Inbox      []agents.PeerInboxItem `json:"inbox,omitempty"`
}

func (d *Daemon) buildHookResponse(env HookEnvelope) HookResponse {
	resp := HookResponse{OK: true}
	normHarness, ok := agents.NormalizeProvider(env.Harness)
	if !ok {
		return resp
	}
	rawID, selfRepo, localPeers := d.resolveHookSelfAndLocalPeers(normHarness, env)
	if rawID != "" && rawID != "agy" && !strings.HasPrefix(rawID, "pid-") {
		if sid, _, err := agents.MakeSessionID(d.device, normHarness, rawID); err == nil {
			resp.SessionID = sid
		}
	}
	if env.Event == "SessionStart" {
		resp.PeerRoster = d.buildSessionStartPeers(resp.SessionID, selfRepo, localPeers)
	}
	if env.Event == "SessionStart" || env.Event == "PreInvocation" || env.Event == "UserPromptSubmit" {
		resp.Inbox = d.drainPeerInbox(resp.SessionID, rawID)
	}
	return resp
}

func (d *Daemon) resolveHookSelfAndLocalPeers(normHarness string, env HookEnvelope) (rawID, selfRepo string, localPeers []agents.PeerSummary) {
	rawID = strings.TrimSpace(env.RawID)
	var selfCWD string
	d.mu.Lock()
	if strings.HasPrefix(rawID, "pid-") {
		rawID = d.resolveHookRawIDLocked(normHarness, rawID, env)
	}
	if ts := d.sessions[rawID]; ts != nil {
		selfRepo = ts.repo
		selfCWD = ts.cwd
	} else {
		for _, ts := range d.sessions {
			pidMatch := env.PID != nil && *env.PID > 0 && ts.pid != nil && *ts.pid == *env.PID
			cwdMatch := env.CWD != "" && ts.cwd == env.CWD
			if ts.harness == normHarness && (pidMatch || cwdMatch) {
				rawID = ts.rawID
				selfRepo = ts.repo
				selfCWD = ts.cwd
				break
			}
		}
	}
	localPeers = make([]agents.PeerSummary, 0, len(d.sessions))
	for _, ts := range d.sessions {
		if strings.EqualFold(ts.state, "closed") {
			continue
		}
		sid, _, err := agents.MakeSessionID(d.device, ts.harness, ts.rawID)
		if err != nil {
			continue
		}
		caps := d.computeCapabilities(ts)
		var summary string
		if ts.lastDigest != nil {
			summary = agents.TruncateRunes(ts.lastDigest.FinalAssistant, 200)
		}
		localPeers = append(localPeers, agents.PeerSummary{
			SessionID:   sid,
			Device:      d.device,
			Harness:     ts.harness,
			Backend:     ts.backend,
			Name:        ts.name,
			Title:       ts.title,
			Repo:        ts.repo,
			Branch:      ts.branch,
			CWD:         ts.cwd,
			State:       ts.state,
			Summary:     summary,
			CanFollowUp: caps.FollowUpIdle.OK || caps.QueueWhileBusy.OK,
		})
	}
	d.mu.Unlock()

	if selfRepo == "" {
		selfRepo = filepath.Base(cmp.Or(selfCWD, env.CWD))
		if selfRepo == "." || selfRepo == "/" {
			selfRepo = ""
		}
	}
	return rawID, selfRepo, localPeers
}

func (d *Daemon) buildSessionStartPeers(selfSessionID, selfRepo string, localPeers []agents.PeerSummary) []agents.PeerSummary {
	d.gatewayMu.RLock()
	remotePeers := slices.Clone(d.peers)
	d.gatewayMu.RUnlock()

	byID := make(map[string]agents.PeerSummary, len(remotePeers)+len(localPeers))
	for _, p := range remotePeers {
		if strings.EqualFold(p.State, "closed") || p.SessionID == "" {
			continue
		}
		byID[p.SessionID] = p
	}
	for _, p := range localPeers {
		if _, exists := byID[p.SessionID]; !exists {
			byID[p.SessionID] = p
		}
	}
	delete(byID, selfSessionID)
	peers := make([]agents.PeerSummary, 0, len(byID))
	for _, p := range byID {
		peers = append(peers, p)
	}
	rank := func(p agents.PeerSummary) int {
		if selfRepo != "" && strings.EqualFold(p.Repo, selfRepo) {
			return 0
		}
		if p.Device == d.device {
			return 1
		}
		return 2
	}
	slices.SortFunc(peers, func(a, b agents.PeerSummary) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		return strings.Compare(cmp.Or(a.Name, a.SessionID), cmp.Or(b.Name, b.SessionID))
	})
	if len(peers) > 8 {
		peers = peers[:8]
	}
	return peers
}

func (d *Daemon) drainPeerInbox(sessionID, rawID string) []agents.PeerInboxItem {
	d.gatewayMu.Lock()
	defer d.gatewayMu.Unlock()
	if len(d.peerInbox) == 0 {
		return nil
	}
	var keys []string
	if sessionID != "" {
		keys = append(keys, sessionID)
	}
	if rawID != "" && rawID != sessionID {
		keys = append(keys, rawID)
	}
	var drained []agents.PeerInboxItem
	for _, k := range keys {
		q := d.peerInbox[k]
		if len(q) == 0 {
			continue
		}
		take := min(len(q), 5-len(drained))
		drained = append(drained, q[:take]...)
		if take >= len(q) {
			delete(d.peerInbox, k)
		} else {
			d.peerInbox[k] = q[take:]
		}
		if len(drained) >= 5 {
			break
		}
	}
	return drained
}

func (d *Daemon) handleLocalHook(w http.ResponseWriter, r *http.Request) {
	var env HookEnvelope
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&env); err != nil {
		http.Error(w, "invalid hook payload", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 6*time.Second)
	defer cancel()
	d.ProcessHook(ctx, env)
	resp := d.buildHookResponse(env)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

type hookPhaseResult struct {
	exists              bool
	prevState           string
	effState            string
	suppressWaiting     bool
	redundantIdleNotify bool
	needIdleResolve     bool
	resolvePID          *int
	activeSubagents     map[string]string
	mySeq               uint64
	turnNum             int
	cwd                 string
	tp                  string
	fastDone            bool
}

func (d *Daemon) isUntrackedAgySubagent(normHarness, rawID string) bool {
	if normHarness != "antigravity" {
		return false
	}
	d.mu.Lock()
	_, alreadyTracked := d.sessions[rawID]
	d.mu.Unlock()
	if alreadyTracked {
		return false
	}
	st, err := d.checkAgyStatus(rawID)
	return err == nil && st.IsSubagent
}

func isIntermediateWorkingHook(env HookEnvelope, exists bool, prevState, effState string) bool {
	return exists && prevState == effState && effState == "working" &&
		env.ToolError == "" && (env.Event == "PostToolUse" || env.Event == "PreToolUse")
}

func isRedundantIdleDigest(cur *trackedSession, env HookEnvelope, digest *agents.TurnDigest) bool {
	if digest == nil {
		return true
	}
	if cur.lastDigest == nil {
		return false
	}
	return strings.TrimSpace(env.LastAssistantMessage) == "" ||
		strings.TrimSpace(digest.FinalAssistant) == strings.TrimSpace(cur.lastDigest.FinalAssistant)
}

func cloneOptionalIntPtr(p *int) *int {
	if p == nil || *p <= 0 {
		return nil
	}
	v := *p
	return &v
}

func (d *Daemon) beginHookUpdate(normHarness, rawID string, env HookEnvelope, state string) hookPhaseResult {
	d.mu.Lock()
	ts, exists := d.ensureHookTrackedSessionLocked(normHarness, rawID, env)
	prevState := ts.state
	redundantIdle := exists && prevState == "idle" && state == "idle" && env.Event == "Notification"
	metaChanged := applyHookMetadataLocked(ts, env)
	if !strings.HasPrefix(rawID, "pid-") {
		if d.coalescePIDPlaceholdersLocked(ts, env.PID, env.Transcript) {
			metaChanged = true
		}
	}
	candidateState := cmp.Or(state, prevState)
	if isIntermediateWorkingHook(env, exists, prevState, candidateState) {
		ts.pendingTurnCompleteAt = time.Time{}
		ts.pendingFinalAssistant = ""
		var seq uint64
		var persistData []byte
		if metaChanged {
			seq, persistData = d.snapshotPersistLocked()
		}
		d.mu.Unlock()
		d.writePersistedSessions(seq, persistData)
		return hookPhaseResult{fastDone: true}
	}
	effState, suppressWaiting, pendingChanged := applyHookEnvelopeLocked(ts, env, state, prevState)
	if suppressWaiting && env.ToolError == "" {
		var seq uint64
		var persistData []byte
		if metaChanged || pendingChanged {
			seq, persistData = d.snapshotPersistLocked()
		}
		d.mu.Unlock()
		d.writePersistedSessions(seq, persistData)
		return hookPhaseResult{fastDone: true}
	}
	ts.hookSeq++
	mySeq := ts.hookSeq
	if env.Event == "UserPromptSubmit" || (normHarness == "antigravity" && env.Event == "PreInvocation") || effState == "idle" {
		ts.resetProgressLocked()
	}
	resolvePID := cloneOptionalIntPtr(env.PID)
	if resolvePID == nil {
		resolvePID = cloneOptionalIntPtr(ts.pid)
	}
	var subCopy map[string]string
	if len(ts.activeSubagents) > 0 {
		subCopy = make(map[string]string, len(ts.activeSubagents))
		maps.Copy(subCopy, ts.activeSubagents)
	}
	turnNum := ts.turnCount + 1
	if redundantIdle {
		turnNum = max(ts.turnCount, 1)
	}
	res := hookPhaseResult{
		exists:              exists,
		prevState:           prevState,
		effState:            effState,
		suppressWaiting:     suppressWaiting,
		redundantIdleNotify: redundantIdle,
		needIdleResolve:     state == "idle" && env.Event != "StopFailure",
		resolvePID:          resolvePID,
		activeSubagents:     subCopy,
		mySeq:               mySeq,
		turnNum:             turnNum,
		cwd:                 ts.cwd,
		tp:                  ts.transcriptPath,
	}
	d.mu.Unlock()
	return res
}

func (d *Daemon) commitHookUpdate(rawID string, env HookEnvelope, phase hookPhaseResult, repo, branch, gitStatus, diffStat string, digest *agents.TurnDigest, freshArts []agents.ArtifactInfo, resolvedPending map[string]string) {
	d.mu.Lock()
	cur, ok := d.sessions[rawID]
	if !ok || cur.hookSeq != phase.mySeq {
		d.mu.Unlock()
		return
	}
	if phase.needIdleResolve {
		if phase.effState == "idle" && len(cur.activeSubagents) > 0 {
			phase.effState = "waiting_process"
			resolvedPending = buildWaitingProcessAction(cur.activeSubagents, nil, env.Event)
		}
		cur.state = phase.effState
		if phase.effState == "waiting_process" {
			cur.pendingAction = maps.Clone(resolvedPending)
		} else {
			cur.pendingAction = nil
		}
	}
	if repo != "" {
		cur.repo = repo
	}
	if branch != "" {
		cur.branch = branch
	}
	cur.gitStatus = gitStatus
	cur.gitDiffStat = diffStat
	_, cur.artifacts = diffArtifacts(cur.artifacts, freshArts)
	if phase.redundantIdleNotify && phase.effState == "idle" && isRedundantIdleDigest(cur, env, digest) {
		seq, persistData := d.snapshotPersistLocked()
		d.mu.Unlock()
		d.writePersistedSessions(seq, persistData)
		return
	}
	if digest != nil {
		cur.lastDigest = digest
		cur.turnCount = digest.TurnNumber
		cur.resetProgressLocked()
	} else if phase.effState == "idle" {
		cur.resetProgressLocked()
	}
	d.enqueueHookEventLocked(cur, env, phase.effState, phase.prevState, phase.exists, phase.suppressWaiting, phase.turnNum, digest)
	seq, persistData := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, persistData)
}

// ProcessHook ingests a local lifecycle hook, applies edge filtering, updates local state, and emits normalized events.
func (d *Daemon) ProcessHook(ctx context.Context, env HookEnvelope) {
	normHarness, ok := agents.NormalizeProvider(env.Harness)
	if !ok || strings.TrimSpace(env.RawID) == "" {
		return
	}
	rawID := strings.TrimSpace(env.RawID)
	if strings.HasPrefix(rawID, "pid-") {
		d.mu.Lock()
		rawID = d.resolveHookRawIDLocked(normHarness, rawID, env)
		d.mu.Unlock()
	}
	if env.Event == "SubagentStart" || env.Event == "SubagentStop" {
		d.processSubagentHook(ctx, normHarness, rawID, env)
		return
	}
	state := strings.ToLower(strings.TrimSpace(env.State))
	if state == "exited" || state == "closed" {
		d.closeTrackedSession(rawID, "session_end_hook")
		return
	}
	if d.isUntrackedAgySubagent(normHarness, rawID) {
		return
	}

	phase := d.beginHookUpdate(normHarness, rawID, env, state)
	if phase.fastDone {
		return
	}
	var resolvedPending map[string]string
	if phase.needIdleResolve {
		phase.effState, resolvedPending = d.resolveIdleOrWaitingProcessSnapshot(ctx, normHarness, rawID, env, phase.resolvePID, phase.activeSubagents)
	}

	repo, branch, gitStatus, diffStat := CollectGitInfo(ctx, phase.cwd)
	var digest *agents.TurnDigest
	if phase.effState == "idle" || phase.effState == "waiting_process" {
		digest = BuildTurnDigest(ctx, TurnDigestOpts{
			Harness:           normHarness,
			RawID:             rawID,
			TranscriptPath:    phase.tp,
			CWD:               phase.cwd,
			StopReason:        env.StopReason,
			HookLastAssistant: env.LastAssistantMessage,
			GitBranch:         branch,
			GitDiffStat:       diffStat,
			TurnNum:           phase.turnNum,
			FlushWait:         d.opts.DigestFlushWait,
		})
	}
	freshArts := d.collectArtifacts(normHarness, rawID, phase.cwd)
	d.commitHookUpdate(rawID, env, phase, repo, branch, gitStatus, diffStat, digest, freshArts, resolvedPending)
}

func matchesPIDPlaceholder(ts, other *trackedSession, envPID *int, envTranscript string) bool {
	if ts == nil || other == nil || other.harness != ts.harness {
		return false
	}
	tp := cmp.Or(ts.transcriptPath, strings.TrimSpace(envTranscript))
	if tp != "" && other.transcriptPath == tp {
		return true
	}
	pid := ts.pid
	if (pid == nil || *pid <= 0) && envPID != nil && *envPID > 0 {
		pid = envPID
	}
	return pid != nil && *pid > 0 && other.pid != nil && *other.pid == *pid
}

func adoptMissingSessionMetadataLocked(dst, src *trackedSession) {
	if dst.pid == nil && src.pid != nil && *src.pid > 0 {
		p := *src.pid
		dst.pid = &p
	}
	setIfChanged(&dst.cwd, src.cwd)
	setIfChanged(&dst.transcriptPath, src.transcriptPath)
	setIfChanged(&dst.title, src.title)
	if src.name != "" && (dst.name == "" || (!dst.explicitName && src.explicitName)) {
		dst.name = src.name
		dst.explicitName = src.explicitName
	}
	setIfChanged(&dst.rexSession, src.rexSession)
	setIfChanged(&dst.rexBlock, src.rexBlock)
	setIfChanged(&dst.tmuxPane, src.tmuxPane)
	if dst.turnStartedAt.IsZero() && !src.turnStartedAt.IsZero() {
		dst.turnStartedAt = src.turnStartedAt
	}
}

func (d *Daemon) resolveHookRawIDLocked(normHarness, rawID string, env HookEnvelope) string {
	if !strings.HasPrefix(rawID, "pid-") {
		return rawID
	}
	envTP := strings.TrimSpace(env.Transcript)
	pidMatch := ""
	for id, ts := range d.sessions {
		if strings.HasPrefix(id, "pid-") || ts.harness != normHarness {
			continue
		}
		if envTP != "" && ts.transcriptPath == envTP {
			return id
		}
		if pidMatch == "" && env.PID != nil && *env.PID > 0 && ts.pid != nil && *ts.pid == *env.PID {
			pidMatch = id
		}
	}
	return cmp.Or(pidMatch, rawID)
}

func (d *Daemon) coalescePIDPlaceholdersLocked(ts *trackedSession, envPID *int, envTranscript string) bool {
	if ts == nil || strings.HasPrefix(ts.rawID, "pid-") {
		return false
	}
	coalesced := false
	for pidKey, other := range d.sessions {
		if !strings.HasPrefix(pidKey, "pid-") || pidKey == ts.rawID {
			continue
		}
		if !matchesPIDPlaceholder(ts, other, envPID, envTranscript) {
			continue
		}
		adoptMissingSessionMetadataLocked(ts, other)
		snap := d.toSnapshot(other)
		snap.State = "closed"
		snap.CloseReason = "coalesced_pid_session"
		delete(d.sessions, pidKey)
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Summary:   "state -> closed (coalesced_pid_session)",
			Payload:   map[string]any{"new_state": "closed", "close_reason": "coalesced_pid_session"},
		})
		coalesced = true
	}
	return coalesced
}

func (d *Daemon) ensureHookTrackedSessionLocked(normHarness, rawID string, env HookEnvelope) (*trackedSession, bool) {
	ts, exists := d.sessions[rawID]
	if !exists {
		backend := strings.TrimSpace(env.Backend)
		if backend == "" {
			backend = agents.BackendRex
			if normHarness == "antigravity" {
				backend = agents.BackendApp
			}
		}
		ts = &trackedSession{
			harness:   normHarness,
			backend:   backend,
			rawID:     rawID,
			artifacts: map[string]agents.ArtifactInfo{},
		}
		d.sessions[rawID] = ts
	} else if b := strings.TrimSpace(env.Backend); b != "" {
		ts.backend = b
	}
	return ts, exists
}

func setIfChanged(dst *string, val string) bool {
	v := strings.TrimSpace(val)
	if v == "" || *dst == v {
		return false
	}
	*dst = v
	return true
}

func applyHookMetadataLocked(ts *trackedSession, env HookEnvelope) bool {
	changed := false
	if env.PID != nil && *env.PID > 0 && (ts.pid == nil || *ts.pid != *env.PID) {
		p := *env.PID
		ts.pid = &p
		changed = true
	}
	changed = setIfChanged(&ts.cwd, env.CWD) || changed
	changed = setIfChanged(&ts.transcriptPath, env.Transcript) || changed
	if v := strings.TrimSpace(env.Name); v != "" && (ts.name != v || !ts.explicitName) {
		ts.name = v
		ts.explicitName = true
		changed = true
	}
	changed = setIfChanged(&ts.title, env.Title) || changed
	if v := strings.TrimSpace(env.ClaudeSocket); v != "" && (ts.claudeSocket != v || ts.claudeToken != env.ClaudeToken) {
		ts.claudeSocket = v
		ts.claudeToken = env.ClaudeToken
		changed = true
	}
	if v := strings.TrimSpace(env.AgyLSAddress); v != "" && (ts.agyLSAddress != v || ts.agyCSRFToken != env.AgyCSRFToken) {
		ts.agyLSAddress = v
		ts.agyCSRFToken = env.AgyCSRFToken
		changed = true
	}
	changed = setIfChanged(&ts.rexSession, env.RexSession) || changed
	changed = setIfChanged(&ts.rexBlock, env.RexBlock) || changed
	changed = setIfChanged(&ts.tmuxPane, env.TmuxPane) || changed
	return changed
}

func isSameWaitingPrompt(existing, incoming map[string]string) bool {
	if len(existing) == 0 || len(incoming) == 0 {
		return false
	}
	exTool := strings.TrimSpace(existing["tool"])
	inTool := strings.TrimSpace(incoming["tool"])
	if exTool == "" || exTool != inTool {
		return false
	}
	exDetail := strings.TrimSpace(existing["detail"])
	inDetail := strings.TrimSpace(incoming["detail"])
	return inDetail == "" || exDetail == inDetail
}

func mergePendingActionMissing(dst, src map[string]string) bool {
	changed := false
	for k, v := range src {
		if k == "action_id" {
			continue
		}
		if strings.TrimSpace(v) != "" && strings.TrimSpace(dst[k]) == "" {
			dst[k] = v
			changed = true
		}
	}
	return changed
}

func applyHookEnvelopeLocked(ts *trackedSession, env HookEnvelope, state, prevState string) (effectiveState string, suppressEvent, pendingChanged bool) {
	// Generic Notification reminders (e.g., Claude Notification:permission_prompt) must not
	// overwrite an active waiting_question or specific waiting_permission prompt.
	if env.Event == "Notification" && agents.IsWaitingState(state) && agents.IsWaitingState(ts.state) {
		return ts.state, true, false
	}
	// Duplicate waiting hooks for the same prompt (e.g., PreToolUse followed by PermissionRequest)
	// preserve the existing action_id and merge any newly supplied fields without emitting twice.
	if agents.IsWaitingState(state) && ts.state == state && isSameWaitingPrompt(ts.pendingAction, env.PendingAction) {
		return ts.state, true, mergePendingActionMissing(ts.pendingAction, env.PendingAction)
	}
	ts.pendingTurnCompleteAt = time.Time{}
	ts.pendingFinalAssistant = ""
	if state != "" {
		ts.state = state
	}
	if env.Event == "UserPromptSubmit" || (ts.harness == "antigravity" && env.Event == "PreInvocation") || (prevState != "working" && ts.state == "working") {
		ts.turnStartedAt = time.Now()
	}
	if env.StopReason != "" {
		ts.stopReason = env.StopReason
	}
	if env.Event == "SessionStart" {
		ts.activeSubagents = nil
	}
	if agents.IsWaitingState(ts.state) || ts.state == "waiting_process" {
		pa := maps.Clone(env.PendingAction)
		if agents.IsWaitingState(ts.state) {
			if pa == nil {
				pa = map[string]string{}
			}
			if strings.TrimSpace(pa["action_id"]) == "" {
				ts.actionSeq++
				pa["action_id"] = fmt.Sprintf("%s:%d", ts.rawID, ts.actionSeq)
			}
		}
		ts.pendingAction = pa
	} else {
		ts.pendingAction = nil
	}
	return ts.state, false, true
}

func (d *Daemon) resolveIdleOrWaitingProcess(ctx context.Context, normHarness, rawID string, env HookEnvelope) (string, map[string]string) {
	var resolvePID *int
	var subCopy map[string]string
	d.mu.Lock()
	if ts, ok := d.sessions[rawID]; ok {
		resolvePID = cloneOptionalIntPtr(ts.pid)
		if len(ts.activeSubagents) > 0 {
			subCopy = make(map[string]string, len(ts.activeSubagents))
			maps.Copy(subCopy, ts.activeSubagents)
		}
	}
	d.mu.Unlock()
	if pid := cloneOptionalIntPtr(env.PID); pid != nil {
		resolvePID = pid
	}
	return d.resolveIdleOrWaitingProcessSnapshot(ctx, normHarness, rawID, env, resolvePID, subCopy)
}

func (d *Daemon) resolveIdleOrWaitingProcessSnapshot(ctx context.Context, normHarness, rawID string, env HookEnvelope, effPID *int, subCopy map[string]string) (string, map[string]string) {
	if normHarness == "antigravity" {
		if env.FullyIdle == nil {
			if st, err := d.checkAgyStatus(rawID); err == nil && st.NotFullyIdle {
				return "waiting_process", map[string]string{
					"kind":   "process",
					"detail": "Waiting on background task",
					"event":  env.Event,
				}
			}
		}
		return "idle", nil
	}
	if normHarness != "claude" && normHarness != "codex" {
		return "idle", nil
	}
	bgProcs := d.checkBackgroundProcesses(ctx, normHarness, effPID)
	if len(subCopy) > 0 || len(bgProcs) > 0 {
		return "waiting_process", buildWaitingProcessAction(subCopy, bgProcs, env.Event)
	}
	return "idle", nil
}

func (d *Daemon) processSubagentHook(ctx context.Context, normHarness, rawID string, env HookEnvelope) {
	subID := cmp.Or(strings.TrimSpace(env.SubagentID), "subagent")
	subType := strings.TrimSpace(env.SubagentType)

	if env.Event == "SubagentStart" {
		d.mu.Lock()
		ts, exists := d.sessions[rawID]
		if !exists {
			backend := agents.BackendRex
			if normHarness == "antigravity" {
				backend = agents.BackendApp
			}
			ts = &trackedSession{
				harness:   normHarness,
				backend:   backend,
				rawID:     rawID,
				state:     "working",
				artifacts: map[string]agents.ArtifactInfo{},
			}
			d.sessions[rawID] = ts
		}
		if env.PID != nil && *env.PID > 0 && ts.pid == nil {
			ts.pid = env.PID
		}
		if v := strings.TrimSpace(env.CWD); v != "" && ts.cwd == "" {
			ts.cwd = v
		}
		if ts.activeSubagents == nil {
			ts.activeSubagents = map[string]string{}
		}
		ts.activeSubagents[subID] = subType
		switch ts.state {
		case "idle":
			ts.state = "waiting_process"
			ts.pendingAction = buildWaitingProcessAction(ts.activeSubagents, nil, env.Event)
			d.enqueueEventLocked(agents.NodeEventPush{
				Session:   d.toSnapshot(ts),
				EventKind: agents.EventStateUpdate,
				Payload: map[string]any{
					"old_state": "idle",
					"new_state": "waiting_process",
				},
			})
		case "waiting_process":
			ts.pendingAction = buildWaitingProcessAction(ts.activeSubagents, nil, env.Event)
		}
		seq, data := d.snapshotPersistLocked()
		d.mu.Unlock()
		d.writePersistedSessions(seq, data)
		return
	}

	d.mu.Lock()
	ts, ok := d.sessions[rawID]
	if !ok {
		d.mu.Unlock()
		return
	}
	delete(ts.activeSubagents, subID)
	if ts.state != "waiting_process" || len(ts.activeSubagents) > 0 {
		if ts.state == "waiting_process" && len(ts.activeSubagents) > 0 {
			ts.pendingAction = buildWaitingProcessAction(ts.activeSubagents, nil, env.Event)
		}
		seq, data := d.snapshotPersistLocked()
		d.mu.Unlock()
		d.writePersistedSessions(seq, data)
		return
	}
	harness, pid := ts.harness, ts.pid
	d.mu.Unlock()

	bgProcs := d.checkBackgroundProcesses(ctx, harness, pid)

	d.mu.Lock()
	cur, ok := d.sessions[rawID]
	if !ok || cur.state != "waiting_process" || len(cur.activeSubagents) > 0 {
		d.mu.Unlock()
		return
	}
	if len(bgProcs) == 0 {
		cur.state = "idle"
		cur.pendingAction = nil
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   d.toSnapshot(cur),
			EventKind: agents.EventStateUpdate,
			Payload: map[string]any{
				"old_state":   "waiting_process",
				"new_state":   "idle",
				"stop_reason": cur.stopReason,
			},
		})
	} else {
		cur.pendingAction = buildWaitingProcessAction(cur.activeSubagents, bgProcs, env.Event)
	}
	seq, data := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}

// enqueueHookEventLocked performs edge filtering and enqueues while d.mu is held so
// a slower handler can never deliver an older snapshot after a newer one.
func (d *Daemon) enqueueHookEventLocked(cur *trackedSession, env HookEnvelope, state, prevState string, exists, suppressWaiting bool, turnNum int, digest *agents.TurnDigest) {
	snap := d.toSnapshot(cur)
	switch {
	case env.ToolError != "":
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventToolError,
			Summary:   agents.TruncateRunes(env.ToolError, 300),
			Payload:   map[string]any{"turn_number": turnNum},
		})
	case state == "idle" && digest != nil:
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventTurnDigest,
			Summary:   agents.TruncateRunes(cmp.Or(digest.FinalAssistant, "turn completed"), 200),
			Payload: map[string]any{
				"turn_number":    digest.TurnNumber,
				"stop_reason":    digest.StopReason,
				"files_modified": digest.FilesModified,
				"git_diff_stat":  digest.GitDiffStat,
			},
		})
	case !exists || prevState != state || (agents.IsWaitingState(state) && !suppressWaiting):
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Payload: map[string]any{
				"old_state":   prevState,
				"new_state":   state,
				"stop_reason": env.StopReason,
			},
		})
	}
}

func (d *Daemon) probeProviders() []agents.ProviderProfile {
	if d.opts.ProbeProvidersFn != nil {
		return d.opts.ProbeProvidersFn()
	}
	return ProbeLocalProviders()
}

func (d *Daemon) runWSConnection(ctx context.Context, wsURL string) error {
	var wsHeaders map[string]string
	if tok := client.LocalAdminToken(wsURL); tok != "" {
		wsHeaders = map[string]string{"X-Fleet-Admin-Token": tok}
	}
	conn, err := ws.DialWSWithHeaders(ctx, wsURL, client.PQClientTLSConfig(""), wsHeaders)
	if err != nil {
		return err
	}
	var connWG sync.WaitGroup
	defer connWG.Wait()

	d.connMu.Lock()
	d.conn = conn
	d.connMu.Unlock()
	defer func() {
		d.connMu.Lock()
		if d.conn == conn {
			d.conn = nil
		}
		d.connMu.Unlock()
		_ = conn.Close()
	}()

	// Reconcile and send hello while the outbox is still closed (outGen == 0), then
	// atomically open the outbox with the initial FullSync snapshot at index 0 so no
	// concurrent hook/event can be queued ahead of it (SessionSync.tla Reconnect).
	d.Reconcile(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	skillHash, catalogHash := d.currentHelloHashes()
	hello := agents.NodeHello{
		Device:            d.device,
		Version:           version.Version,
		Commit:            version.Commit,
		DefaultBackend:    d.opts.DefaultBackend,
		Providers:         d.probeProviders(),
		Harnesses:         d.detectInstalledHarnesses(),
		LocalTagFilter:    slices.Clone(d.opts.LocalTagFilter),
		SkillManifestHash: skillHash,
		CatalogHash:       catalogHash,
		ProtocolCaps:      []string{"mcp_gateway", "live_skills", "peer_inbox"},
	}
	if err := writeFrame(conn, agents.NodeFrame{Type: "hello", Hello: &hello}); err != nil {
		return err
	}
	gen, wake := d.openOutboxWithSnapshot()
	defer d.closeOutbox(gen)

	pingInterval := cmp.Or(d.opts.WSPingInterval, 25*time.Second)
	pongTimeout := cmp.Or(d.opts.WSPongTimeout, 75*time.Second)
	conn.SetPongTimeout(pongTimeout)

	pingCtx, cancelPing := context.WithCancel(ctx)
	defer cancelPing()
	connWG.Go(func() {
		if err := d.drainOutbox(pingCtx, conn, gen, wake); err != nil {
			_ = conn.Close()
		}
	})
	connWG.Go(func() {
		t := time.NewTicker(pingInterval)
		hb := time.NewTicker(d.opts.HeartbeatInterval)
		defer t.Stop()
		defer hb.Stop()
		d.sendHeartbeat(pingCtx)
		for {
			select {
			case <-pingCtx.Done():
				return
			case <-t.C:
				if err := conn.WritePing([]byte("fleet-node")); err != nil {
					_ = conn.Close()
					return
				}
			case <-hb.C:
				d.sendHeartbeat(pingCtx)
			}
		}
	})

	rpcSem := make(chan struct{}, maxConcurrentNodeRPCs)
	for {
		raw, err := conn.ReadText(ctx)
		if err != nil {
			return err
		}
		var frame agents.NodeFrame
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		if err := d.dispatchIncomingWSFrame(pingCtx, gen, frame, rpcSem, &connWG); err != nil {
			return err
		}
	}
}

func (d *Daemon) dispatchIncomingWSFrame(pingCtx context.Context, gen uint64, frame agents.NodeFrame, rpcSem chan struct{}, connWG *sync.WaitGroup) error {
	switch frame.Type {
	case "rpc_req":
		if frame.RPCReq == nil {
			return nil
		}
		req := *frame.RPCReq
		select {
		case rpcSem <- struct{}{}:
			connWG.Go(func() {
				defer func() { <-rpcSem }()
				d.handleRPC(pingCtx, gen, req)
			})
		case <-pingCtx.Done():
			return pingCtx.Err()
		}
	case "welcome":
		d.applyWelcome(frame.Welcome)
	case "skills_delta":
		d.applySkillsDelta(frame.SkillsDelta)
	case "catalog_delta":
		d.applyCatalogDelta(frame.CatalogDelta)
	case "peers_delta":
		d.applyPeersDelta(frame.PeersDelta)
	case "peer_inbox":
		d.enqueuePeerInbox(frame.PeerInbox)
	case "sync_nebula":
		d.handleSyncNebula(frame.SyncNebula)
	}
	return nil
}

func writeFrame(conn *ws.WSConn, frame agents.NodeFrame) error {
	b, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	return conn.WriteText(b)
}

// handleRPC runs one hub RPC. The response joins the ordered outbox of the connection that
// sent the request, so frames the RPC enqueued (for example a spawn's state_update) reach
// the hub first.
func (d *Daemon) handleRPC(ctx context.Context, gen uint64, req agents.RPCRequest) {
	resp := d.dispatchRPC(ctx, req)
	d.enqueueForGen(gen, agents.NodeFrame{Type: "rpc_resp", RPCResp: &resp})
}

func (d *Daemon) dispatchRPC(ctx context.Context, req agents.RPCRequest) agents.RPCResponse {
	resp := agents.RPCResponse{ID: req.ID}
	switch req.Method {
	case agents.RPCNodePing:
		resp.Result = json.RawMessage(`{"ok":true}`)
	case agents.RPCNodeProfile:
		d.execRPCProfile(ctx, &resp)
	case agents.RPCNodeSpawn:
		d.execRPCSpawn(ctx, req.Params, &resp)
	case agents.RPCNodeFollowUp:
		var p agents.NodeFollowUpParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = "invalid follow_up params: " + err.Error()
		} else {
			setCapRPCResponse(&resp, func() (any, *agents.CapabilityError) {
				return d.deliverFollowUp(ctx, p)
			})
		}
	case agents.RPCNodeRespondPending:
		var p agents.NodeRespondPendingParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = "invalid respond_pending params: " + err.Error()
		} else {
			setCapRPCResponse(&resp, func() (any, *agents.CapabilityError) {
				return d.deliverRespondPending(ctx, p)
			})
		}
	case agents.RPCNodeClose:
		var p agents.NodeCloseParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = "invalid close params: " + err.Error()
		} else if err := d.execClose(p); err != nil {
			resp.Error = err.Error()
		} else {
			resp.Result = json.RawMessage(`{"ok":true}`)
		}
	case agents.RPCNodeCloseAll:
		var p agents.NodeCloseAllParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = "invalid close_all params: " + err.Error()
		} else if err := d.execCloseAll(p); err != nil {
			resp.Error = err.Error()
		} else {
			resp.Result = json.RawMessage(`{"ok":true}`)
		}
	case agents.RPCNodeReadArtifact:
		d.execRPCReadArtifact(req.Params, &resp)
	default:
		resp.Error = "unknown RPC method: " + req.Method
	}
	return resp
}

func setCapRPCResponse(resp *agents.RPCResponse, fn func() (any, *agents.CapabilityError)) {
	res, capErr := fn()
	if capErr != nil {
		resp.CapError = capErr
		return
	}
	resp.Result, _ = json.Marshal(res)
}

func (d *Daemon) execRPCSpawn(ctx context.Context, rawParams json.RawMessage, resp *agents.RPCResponse) {
	var p agents.NodeSpawnParams
	if err := json.Unmarshal(rawParams, &p); err != nil {
		resp.Error = "invalid spawn params: " + err.Error()
		return
	}
	res, capErr, err := d.execSpawn(ctx, p)
	switch {
	case capErr != nil:
		resp.CapError = capErr
	case err != nil:
		resp.Error = err.Error()
		if errors.Is(err, session.ErrSessionExists) {
			resp.ErrorStatus = http.StatusConflict
		}
	default:
		resp.Result, _ = json.Marshal(res)
	}
}

func (d *Daemon) execRPCReadArtifact(rawParams json.RawMessage, resp *agents.RPCResponse) {
	var p agents.NodeReadArtifactParams
	if err := json.Unmarshal(rawParams, &p); err != nil {
		resp.Error = "invalid read_artifact params: " + err.Error()
		return
	}
	readFn := d.opts.ReadArtifactFn
	if readFn == nil {
		readFn = ReadArtifact
	}
	res, err := readFn(p)
	if err != nil {
		resp.Error = err.Error()
		return
	}
	resp.Result, _ = json.Marshal(res)
}

func expandHome(p string) string {
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			return h
		}
	}
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func prepareSpawnDir(p agents.NodeSpawnParams) (string, error) {
	dir := expandHome(p.RepoPath)
	if p.CreateRepoDir && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("create spawn workspace directory %s: %w", dir, err)
		}
	}
	return dir, nil
}

func (d *Daemon) execSpawn(ctx context.Context, p agents.NodeSpawnParams) (agents.NodeSpawnResult, *agents.CapabilityError, error) {
	reqBack := cmp.Or(p.Backend, d.opts.DefaultBackend, agents.BackendAuto)
	resolvedBack, capErr := agents.ResolveSpawnBackend(d.device, p.Harness, reqBack, d.probeProviders())
	if capErr != nil {
		return agents.NodeSpawnResult{}, capErr, nil
	}
	pol, err := session.ParsePolicy(p.Policy, cmp.Or(d.opts.DefaultPolicy, session.PolicyAuto))
	if err != nil {
		pol = session.PolicyAuto
	}
	startFn := d.opts.StartSessionFn
	if startFn == nil {
		startFn = session.Start
	}
	dir, err := prepareSpawnDir(p)
	if err != nil {
		return agents.NodeSpawnResult{}, nil, err
	}
	launchedBack, err := startFn(session.StartOpts{
		Harness:   p.Harness,
		Name:      p.Name,
		Directory: dir,
		UseRex:    resolvedBack == agents.BackendRex,
		UseTmux:   resolvedBack == agents.BackendTmux,
		Model:     p.Model,
		Policy:    pol,
		Prompt:    p.Prompt,
		Stdout:    d.opts.Stdout,
		Stderr:    d.opts.Stderr,
	})
	if err != nil {
		return agents.NodeSpawnResult{}, nil, err
	}
	normProv, _ := agents.NormalizeProvider(p.Harness)
	rawID := ""
	if normProv == "antigravity" && launchedBack == agents.BackendApp {
		rawID = session.AppSessionConversationID(session.HarnessAgy, p.Name)
	}
	res := agents.NodeSpawnResult{
		Backend: cmp.Or(launchedBack, resolvedBack),
		RawID:   rawID,
		Name:    p.Name,
	}
	if rawID != "" {
		repo, branch, status, diffStat := CollectGitInfo(ctx, dir)
		d.mu.Lock()
		ts := &trackedSession{
			harness:      normProv,
			backend:      res.Backend,
			rawID:        rawID,
			cwd:          dir,
			repo:         repo,
			branch:       branch,
			name:         p.Name,
			explicitName: true,
			state:        "working",
			gitStatus:    status,
			gitDiffStat:  diffStat,
			artifacts:    map[string]agents.ArtifactInfo{},
		}
		d.sessions[rawID] = ts
		snap := d.toSnapshot(ts)
		d.enqueueEventLocked(agents.NodeEventPush{Session: snap, EventKind: agents.EventStateUpdate, Summary: "spawned via fleet"})
		seq, data := d.snapshotPersistLocked()
		d.mu.Unlock()
		d.writePersistedSessions(seq, data)
		res.Session = &snap
	}
	return res, nil, nil
}

func (d *Daemon) execClose(p agents.NodeCloseParams) error {
	killFn := d.opts.KillAgentFn
	if killFn == nil {
		killFn = session.KillAgent
	}
	sessHarness, ok := session.NormalizeHarness(p.Harness)
	if !ok {
		sessHarness = p.Harness
	}
	err := killFn(session.KillTarget{
		SessionID: p.SessionID,
		Harness:   sessHarness,
		Name:      p.Name,
		FullRawID: p.FullRawID,
		PID:       p.PID,
	}, d.opts.Stdout, d.opts.Stderr)
	d.removeTrackedByTarget(p.FullRawID, p.Name)
	return err
}

func (d *Daemon) execCloseAll(p agents.NodeCloseAllParams) error {
	killAllFn := d.opts.KillAllAgentsFn
	if killAllFn == nil {
		killAllFn = session.KillAllAgents
	}
	targets := make([]session.KillTarget, 0, len(p.Targets))
	for _, t := range p.Targets {
		sh, ok := session.NormalizeHarness(t.Harness)
		if !ok {
			sh = t.Harness
		}
		targets = append(targets, session.KillTarget{
			SessionID: t.SessionID,
			Harness:   sh,
			Name:      t.Name,
			FullRawID: t.FullRawID,
			PID:       t.PID,
		})
	}
	err := killAllFn(p.Harness, targets, d.opts.Stdout, d.opts.Stderr)
	normFilter, hasFilter := agents.NormalizeProvider(p.Harness)
	d.mu.Lock()
	for id, ts := range d.sessions {
		if !hasFilter || ts.harness == normFilter {
			delete(d.sessions, id)
		}
	}
	seq, data := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
	return err
}

// AcquirePIDLock takes an exclusive flock(2) on <stateDir>/node.pid for `fleet node` and
// returns a release function. The kernel drops the lock when the process exits, so a crashed
// node never blocks the next start, and two concurrent starts cannot both win. The file is
// never unlinked: removing a locked path would let a third process lock a fresh inode.
func AcquirePIDLock(stateDir string) (func(), error) {
	dir := cmp.Or(strings.TrimSpace(stateDir), paths.NodeLocalStateDir())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(dir, "node.pid")
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			holder := "unknown"
			if raw, rErr := os.ReadFile(lockPath); rErr == nil && strings.TrimSpace(string(raw)) != "" {
				holder = strings.TrimSpace(string(raw))
			}
			return nil, fmt.Errorf("another fleet node is already running (pid %s)", holder)
		}
		return nil, fmt.Errorf("lock %s: %w", lockPath, err)
	}
	if err := f.Truncate(0); err != nil {
		_ = f.Close()
		return nil, err
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = f.Truncate(0)
		_ = f.Close()
	}, nil
}
