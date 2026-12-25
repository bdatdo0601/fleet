package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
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
	ToolError            string            `json:"tool_error,omitempty"`
	LastAssistantMessage string            `json:"last_assistant_message,omitempty"`
	FullyIdle            *bool             `json:"fully_idle,omitempty"`
	SubagentID           string            `json:"subagent_id,omitempty"`
	SubagentType         string            `json:"subagent_type,omitempty"`
}

// Opts configures the `fleet node` daemon.
type Opts struct {
	Device                      string
	APIURL                      string
	SocketPath                  string
	StateDir                    string
	HomeDir                     string
	SkillsDir                   string
	EnableSkillSync             bool
	DisableSkillSymlinks        bool
	LocalTagFilter              []string
	DefaultBackend              string
	DefaultPolicy               session.Policy
	ReconcileInterval           time.Duration
	HeartbeatInterval           time.Duration
	StreamPollInterval          time.Duration
	TurnCompleteGrace           time.Duration
	DigestFlushWait             time.Duration
	CodexPermissionGrace        time.Duration
	WSPingInterval              time.Duration
	WSPongTimeout               time.Duration
	AgentAPIBin                 string
	CodexBin                    string
	CodexAppServerSock          string
	DisableCodexAppSrv          bool
	DisableStreamTailer         bool
	AutoRexCodexApp             bool
	Stdout                      io.Writer
	Stderr                      io.Writer
	StartSessionFn              func(session.StartOpts) (string, error)
	KillAgentFn                 func(session.KillTarget, io.Writer, io.Writer) error
	KillAllAgentsFn             func(string, []session.KillTarget, io.Writer, io.Writer) error
	RunCmdFn                    RunCmdFn
	RunCaptureCmdFn             RunCaptureCmdFn
	SendClaudeFn                SendClaudeUDSFn
	ProbeProvidersFn            func() []agents.ProviderProfile
	ProbeSocketFn               func(string) bool
	PIDAliveFn                  func(int) bool
	CheckAgyStatusFn            func(string) (session.AgyConversationStatus, error)
	DiscoverAgyHubFn            func() (lsAddr, csrfToken string, err error)
	FetchAgyRemoteControlInfoFn func(ctx context.Context, lsAddr, csrfToken string) (session.AgyRemoteControlInfo, error)
	CheckBgProcsFn              func(harness string, pid int) []string
	ListAgyAppFn                func() []session.AgyAppSessionInfo
	IsUpgradeActiveFn           func(harness string) bool
	CollectArtifactsFn          func(harness, rawID, cwd string) []agents.ArtifactInfo
	ReadArtifactFn              func(agents.NodeReadArtifactParams) (agents.NodeReadArtifactResult, error)
	CollectMachineFn            func(context.Context) (telemetry.MachineSample, error)
}

// Daemon is the unified per-Mac Fleet node daemon.
type Daemon struct {
	opts                Opts
	device              string
	apiURL              string
	startedAt           time.Time
	mu                  sync.Mutex
	stopped             bool
	sessions            map[string]*trackedSession
	lastMachineSampleAt time.Time
	connMu              sync.Mutex
	conn                *ws.WSConn

	drivers     map[string]ProviderDriver
	codexAS     *codexAppServerClient
	browser     *BrowserManager
	rexTunnels  *RexTunnelManager
	rexProxies  *RexLocalProxyManager
	authPresets *AuthPresetManager

	persistMu        sync.Mutex
	persistSeq       uint64
	lastPersistedSeq uint64

	// Ordered node->hub frame queue, guarded by mu (see outbox.go).
	out                  []agents.NodeFrame
	outGen               uint64 // current connection generation; 0 while offline
	outSeq               uint64
	connEpoch            uint64 // hub-assigned conn_epoch from welcome (Session v3 fencing)
	outWake              chan struct{}
	pendingCodexArchives map[string]bool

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

const defaultCodexPermissionGrace = 25 * time.Second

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
	if opts.CodexPermissionGrace == 0 {
		opts.CodexPermissionGrace = defaultCodexPermissionGrace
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
		opts:                 opts,
		device:               dev,
		apiURL:               apiURL,
		startedAt:            time.Now().UTC(),
		sessions:             map[string]*trackedSession{},
		pendingCodexArchives: map[string]bool{},
		browser: NewBrowserManager(BrowserManagerOpts{
			StateDir:   opts.StateDir,
			HomeDir:    opts.HomeDir,
			MeshDomain: meshDomainFromAPIURL(apiURL),
			Stderr:     opts.Stderr,
		}),
	}
	d.initDrivers()
	d.initRexManagers()
	d.loadPersistedSessions()
	d.loadGatewayCache()
	return d, nil
}

func (d *Daemon) initRexManagers() {
	d.rexTunnels = NewRexTunnelManager(RexTunnelOpts{
		Device:  d.device,
		APIURL:  d.apiURL,
		HomeDir: d.opts.HomeDir,
		Stderr:  d.opts.Stderr,
	})
	d.rexProxies = NewRexLocalProxyManager("", d.opts.Stderr)
	d.authPresets = NewAuthPresetManager(AuthPresetOpts{
		Device:   d.device,
		HomeDir:  d.opts.HomeDir,
		RunCmdFn: d.opts.RunCaptureCmdFn,
		EmitResultFn: func(res agents.AuthPresetResultFrame) {
			d.mu.Lock()
			d.enqueueLocked(agents.NodeFrame{
				Type:             "cli_auth_preset_result",
				AuthPresetResult: &res,
			})
			d.mu.Unlock()
		},
	})
}

func detectLocalNebulaVersion(parentCtx context.Context) string {
	ctx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, paths.InstalledNebulaPath(), "-version").Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	return strings.TrimPrefix(line, "Version: ")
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
	if d.rexProxies != nil {
		d.rexProxies.Restore() //nolint:contextcheck // daemon-hosted sockets outlive startup call and close on Shutdown/CloseAll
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
	defer d.stopAllPermDebounceTimers()
	defer func() {
		if d.rexTunnels != nil {
			d.rexTunnels.CloseAll()
		}
		if d.rexProxies != nil {
			d.rexProxies.Shutdown()
		}
		if d.authPresets != nil {
			d.authPresets.CloseAll(ctx)
		}
		if d.browser != nil {
			d.browser.CloseProxy()
		}
	}()
	defer cancelRun()

	bgWG.Go(func() { d.runReconcileLoop(runCtx) })
	if d.authPresets != nil {
		bgWG.Go(func() { d.authPresets.RunWatcher(runCtx, 0) })
	}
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
			StateDir:   d.opts.StateDir,
			HomeDir:    d.opts.HomeDir,
			MeshDomain: meshDomainFromAPIURL(d.apiURL),
			Stderr:     d.opts.Stderr,
		})
	}
	return d.browser
}

func meshDomainFromAPIURL(apiURL string) string {
	u, err := url.Parse(strings.TrimSpace(apiURL))
	if err != nil || u.Scheme != "https" {
		return ""
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if host == "" || host == "localhost" {
		return ""
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return ""
	}
	return host
}

func (d *Daemon) runReconcileLoop(ctx context.Context) {
	d.browserManager().Reconcile(ctx)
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

func (d *Daemon) probeProviders(ctx context.Context) []agents.ProviderProfile {
	if d.opts.ProbeProvidersFn != nil {
		return d.opts.ProbeProvidersFn()
	}
	return ProbeLocalProvidersCtx(ctx)
}

func (d *Daemon) runWSConnection(ctx context.Context, wsURL string) error {
	var wsHeaders map[string]string
	setHeader := func(k, v string) {
		if v == "" {
			return
		}
		if wsHeaders == nil {
			wsHeaders = map[string]string{}
		}
		wsHeaders[k] = v
	}
	setHeader("X-Fleet-Admin-Token", client.LocalAdminToken(wsURL))
	for k, v := range client.LocalEdgeHeaders(wsURL) {
		setHeader(k, v)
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
	_, policyErr := LoadNodePolicy("")
	hello := agents.NodeHello{
		ProtocolVersion:   agents.ProtocolVersionV3,
		Device:            d.device,
		Version:           version.Version,
		NebulaVersion:     detectLocalNebulaVersion(ctx),
		PolicyOK:          policyErr == nil,
		Commit:            version.Commit,
		DefaultBackend:    d.opts.DefaultBackend,
		Providers:         d.probeProviders(ctx),
		Harnesses:         d.detectInstalledHarnesses(),
		LocalTagFilter:    slices.Clone(d.opts.LocalTagFilter),
		SkillManifestHash: skillHash,
		CatalogHash:       catalogHash,
		ProtocolCaps:      []string{"mcp_gateway", "live_skills", "peer_inbox", "session_v3", "conn_epoch"},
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
	default:
		d.dispatchRexFrame(pingCtx, frame, connWG)
	}
	return nil
}

func (d *Daemon) dispatchRexFrame(pingCtx context.Context, frame agents.NodeFrame, connWG *sync.WaitGroup) {
	switch frame.Type {
	case "rex_lease_open":
		if frame.RexLeaseOpen != nil && d.rexTunnels != nil {
			req := *frame.RexLeaseOpen
			connWG.Go(func() {
				if err := d.rexTunnels.HandleLeaseOpen(pingCtx, req); err != nil {
					_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node rex_lease_open %s failed: %v\n", req.LeaseID, err)
				}
			})
		}
	case "rex_lease_close":
		if frame.RexLeaseClose != nil {
			if frame.RexLeaseClose.LeaseID == "*" {
				if d.rexTunnels != nil {
					d.rexTunnels.CloseAll()
				}
				if d.rexProxies != nil {
					d.rexProxies.CloseAll()
				}
			} else {
				if d.rexTunnels != nil {
					d.rexTunnels.HandleLeaseClose(frame.RexLeaseClose.LeaseID, frame.RexLeaseClose.Reason)
				}
				if d.rexProxies != nil {
					d.rexProxies.CloseByLeaseID(frame.RexLeaseClose.LeaseID)
				}
			}
		}
	case "cli_auth_preset":
		if frame.AuthPresetReq != nil && d.authPresets != nil {
			req := *frame.AuthPresetReq
			connWG.Go(func() {
				if err := d.authPresets.HandlePresetReq(pingCtx, req); err != nil {
					_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node cli_auth_preset %s failed: %v\n", req.ID, err)
				}
			})
		}
	case "cli_auth_preset_code":
		if frame.AuthPresetCode != nil && d.authPresets != nil {
			req := *frame.AuthPresetCode
			connWG.Go(func() {
				if err := d.authPresets.HandlePresetCode(pingCtx, req); err != nil {
					_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node cli_auth_preset_code %s failed: %v\n", req.ID, err)
				}
			})
		}
	}
}

func writeFrame(conn *ws.WSConn, frame agents.NodeFrame) error {
	b, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	return conn.WriteText(b)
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
