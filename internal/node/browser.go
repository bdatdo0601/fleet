package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	defaultBrowserPollInterval      = 200 * time.Millisecond
	defaultBrowserPollTimeout       = 10 * time.Second
	defaultBrowserReconcileInterval = 15 * time.Second
	maxBrowserReconcileBackoff      = 2 * time.Minute
	browserStopWaitTimeout          = 5 * time.Second
)

// BrowserConfig is persisted in <stateDir>/browser.json.
type BrowserConfig struct {
	Enabled    bool   `json:"enabled"`
	Port       int    `json:"port"`
	ProfileDir string `json:"profile_dir"`
	ChromeBin  string `json:"chrome_bin,omitempty"`
}

// BrowserState is persisted in <stateDir>/browser-state.json while managed Chrome is running.
type BrowserState struct {
	PID        int    `json:"pid"`
	Port       int    `json:"port"`
	ProfileDir string `json:"profile_dir"`
	WSURL      string `json:"ws_url,omitempty"`
	ProxyAddr  string `json:"proxy_addr,omitempty"`
	StartedAt  string `json:"started_at"`
}

// BrowserStatus describes the current state of the shared agent Chrome instance.
type BrowserStatus struct {
	Enabled        bool   `json:"enabled"`
	State          string `json:"state"`
	Managed        bool   `json:"managed"`
	CDPURL         string `json:"cdp_url,omitempty"`
	WSURL          string `json:"ws_url,omitempty"`
	Port           int    `json:"port"`
	PID            int    `json:"pid,omitempty"`
	ProfileDir     string `json:"profile_dir"`
	ChromeBin      string `json:"chrome_bin,omitempty"`
	BrowserVersion string `json:"browser_version,omitempty"`
	Tabs           int    `json:"tabs"`
	ConflictReason string `json:"conflict_reason,omitempty"`
	Error          string `json:"error,omitempty"`
}

// BrowserEnsureRequest configures a browser ensure/start call.
type BrowserEnsureRequest struct {
	Port       int    `json:"port,omitempty"`
	ProfileDir string `json:"profile_dir,omitempty"`
	OpenURL    string `json:"open_url,omitempty"`
}

// BrowserOpenResult describes a tab opened in the shared agent Chrome.
type BrowserOpenResult struct {
	Status   BrowserStatus `json:"status"`
	TargetID string        `json:"target_id,omitempty"`
	URL      string        `json:"url,omitempty"`
}

// BrowserManagerOpts configures a BrowserManager.
type BrowserManagerOpts struct {
	StateDir                    string
	HomeDir                     string
	MeshDomain                  string
	Stderr                      io.Writer
	FindChromeFn                func() string
	StartProcFn                 func(bin string, args []string) (int, error)
	PIDAliveFn                  func(pid int) bool
	ProcMatchesProfileFn        func(pid int, profileDir string) bool
	FindProfilePIDFn            func(profileDir string) int
	KillPIDFn                   func(pid int, sig syscall.Signal) error
	HTTPClient                  *http.Client
	DefaultChromeActivePortPath string
	PollInterval                time.Duration
	PollTimeout                 time.Duration
	ReconcileInterval           time.Duration
	NowFn                       func() time.Time
}

// BrowserManager supervises a single dedicated Chrome instance with a non-default user-data-dir.
type BrowserManager struct {
	mu              sync.Mutex
	opMu            sync.Mutex
	stateDir        string
	homeDir         string
	stderr          io.Writer
	opts            BrowserManagerOpts
	httpClient      *http.Client
	meshDomain      string
	proxy           *browserFilterProxy
	lastReconcileAt time.Time
	nextRetryAt     time.Time
	failStreak      int
}

type cdpVersionInfo struct {
	Browser              string `json:"Browser"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

type cdpTargetInfo struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

// DiscoverChromeBinary locates Google Chrome or Chromium on the local machine.
func DiscoverChromeBinary() string {
	if envBin := strings.TrimSpace(os.Getenv("FLEET_BROWSER_BIN")); envBin != "" {
		if fi, err := os.Stat(envBin); err == nil && !fi.IsDir() {
			return envBin
		}
	}
	candidates := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// NewBrowserManager constructs a BrowserManager for supervising the shared agent Chrome.
func NewBrowserManager(opts BrowserManagerOpts) *BrowserManager {
	stateDir := cmp.Or(strings.TrimSpace(opts.StateDir), paths.NodeLocalStateDir())
	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultBrowserPollInterval
	}
	if opts.PollTimeout <= 0 {
		opts.PollTimeout = defaultBrowserPollTimeout
	}
	if opts.ReconcileInterval <= 0 {
		opts.ReconcileInterval = defaultBrowserReconcileInterval
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 1500 * time.Millisecond}
	}
	return &BrowserManager{
		stateDir:   stateDir,
		homeDir:    homeDir,
		stderr:     cmp.Or(opts.Stderr, io.Discard),
		opts:       opts,
		httpClient: hc,
		meshDomain: normalizeMeshDomain(opts.MeshDomain),
	}
}

// SetMeshDomain updates the mesh domain blocked by the managed Chrome filtering proxy.
func (m *BrowserManager) SetMeshDomain(domain string) {
	norm := normalizeMeshDomain(domain)
	m.mu.Lock()
	m.meshDomain = norm
	px := m.proxy
	m.mu.Unlock()
	if px != nil {
		px.SetMeshDomain(norm)
	}
}

func (m *BrowserManager) ensureFilterProxy() (string, error) {
	return m.ensureFilterProxyOn("127.0.0.1:0")
}

func (m *BrowserManager) ensureFilterProxyOn(listenAddr string) (string, error) {
	want := strings.TrimSpace(listenAddr)
	m.mu.Lock()
	if m.proxy != nil && (want == "" || want == "127.0.0.1:0" || m.proxy.Addr() == want) {
		addr := m.proxy.Addr()
		m.mu.Unlock()
		return addr, nil
	}
	oldProxy := m.proxy
	domain := m.meshDomain
	m.mu.Unlock()

	px, err := startBrowserFilterProxy(domain, want)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	if m.proxy != nil && m.proxy != oldProxy && (want == "" || want == "127.0.0.1:0" || m.proxy.Addr() == want) {
		addr := m.proxy.Addr()
		m.mu.Unlock()
		_ = px.Close()
		return addr, nil
	}
	px.SetMeshDomain(m.meshDomain)
	prev := m.proxy
	m.proxy = px
	addr := px.Addr()
	m.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
	return addr, nil
}

// CloseProxy stops the loopback browser filtering proxy without terminating Chrome.
func (m *BrowserManager) CloseProxy() {
	m.stopFilterProxy()
}

func (m *BrowserManager) addrListening(ctx context.Context, addr string) bool {
	if strings.TrimSpace(addr) == "" {
		return false
	}
	var d net.Dialer
	d.Timeout = 300 * time.Millisecond
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// ensureAdoptedProxy rebinds the loopback filter proxy on saved.ProxyAddr after a fleet node
// restart so an adopted Chrome keeps working without losing tabs or session cookies.
func (m *BrowserManager) ensureAdoptedProxy(ctx context.Context, saved BrowserState) error {
	addr := strings.TrimSpace(saved.ProxyAddr)
	if addr == "" {
		return nil
	}
	m.mu.Lock()
	hasMatching := m.proxy != nil && m.proxy.Addr() == addr
	m.mu.Unlock()
	if hasMatching || m.addrListening(ctx, addr) {
		return nil
	}
	_, err := m.ensureFilterProxyOn(addr)
	return err
}

func (m *BrowserManager) stopFilterProxy() {
	m.mu.Lock()
	px := m.proxy
	m.proxy = nil
	m.mu.Unlock()
	if px != nil {
		_ = px.Close()
	}
}

func (m *BrowserManager) now() time.Time {
	if m.opts.NowFn != nil {
		return m.opts.NowFn()
	}
	return time.Now()
}

func (m *BrowserManager) findChrome() string {
	if m.opts.FindChromeFn != nil {
		return m.opts.FindChromeFn()
	}
	return DiscoverChromeBinary()
}

func (m *BrowserManager) pidAlive(pid int) bool {
	if m.opts.PIDAliveFn != nil {
		return m.opts.PIDAliveFn(pid)
	}
	return pidAlive(pid)
}

func (m *BrowserManager) procMatchesProfile(pid int, profileDir string) bool {
	if pid <= 0 || strings.TrimSpace(profileDir) == "" {
		return false
	}
	if m.opts.ProcMatchesProfileFn != nil {
		return m.opts.ProcMatchesProfileFn(pid, profileDir)
	}
	cmd := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "--user-data-dir="+profileDir)
}

func (m *BrowserManager) findProfilePID(profileDir string) int {
	if strings.TrimSpace(profileDir) == "" {
		return 0
	}
	if m.opts.FindProfilePIDFn != nil {
		return m.opts.FindProfilePIDFn(profileDir)
	}
	out, err := exec.Command("ps", "-eo", "pid=,args=").Output()
	if err != nil {
		return 0
	}
	needle := "--user-data-dir=" + profileDir
	for line := range strings.SplitSeq(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || !strings.Contains(trimmed, needle) || strings.Contains(trimmed, "--type=") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}
		if pid, pErr := strconv.Atoi(fields[0]); pErr == nil && pid > 0 {
			return pid
		}
	}
	return 0
}

func (m *BrowserManager) startProcess(bin string, args []string) (int, error) {
	if m.opts.StartProcFn != nil {
		return m.opts.StartProcFn(bin, args)
	}
	cmd := exec.Command(bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err == nil {
		cmd.Stdin = devNull
		cmd.Stdout = devNull
		cmd.Stderr = devNull
		defer func() { _ = devNull.Close() }()
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	return pid, nil
}

func (m *BrowserManager) killPID(pid int, sig syscall.Signal) error {
	if m.opts.KillPIDFn != nil {
		return m.opts.KillPIDFn(pid, sig)
	}
	return syscall.Kill(pid, sig)
}

func (m *BrowserManager) defaultConfig() BrowserConfig {
	return BrowserConfig{
		Port:       paths.BrowserPort(),
		ProfileDir: paths.BrowserProfileDir(),
	}
}

func (m *BrowserManager) loadConfig() BrowserConfig {
	cfg := m.defaultConfig()
	raw, err := os.ReadFile(paths.BrowserConfigPath(m.stateDir))
	if err != nil {
		return cfg
	}
	var loaded BrowserConfig
	if json.Unmarshal(raw, &loaded) != nil {
		return cfg
	}
	if loaded.Port > 0 {
		cfg.Port = loaded.Port
	}
	if strings.TrimSpace(loaded.ProfileDir) != "" {
		cfg.ProfileDir = strings.TrimSpace(loaded.ProfileDir)
	}
	cfg.Enabled = loaded.Enabled
	cfg.ChromeBin = strings.TrimSpace(loaded.ChromeBin)
	return cfg
}

func (m *BrowserManager) saveConfig(cfg BrowserConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	_, err = paths.WriteFileAtomic(paths.BrowserConfigPath(m.stateDir), append(b, '\n'), 0o600, nil, nil)
	return err
}

func (m *BrowserManager) loadState() BrowserState {
	raw, err := os.ReadFile(paths.BrowserStatePath(m.stateDir))
	if err != nil {
		return BrowserState{}
	}
	var st BrowserState
	if json.Unmarshal(raw, &st) != nil {
		return BrowserState{}
	}
	return st
}

func (m *BrowserManager) saveState(st BrowserState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	_, err = paths.WriteFileAtomic(paths.BrowserStatePath(m.stateDir), append(b, '\n'), 0o600, nil, nil)
	return err
}

func (m *BrowserManager) removeState() {
	_ = os.Remove(paths.BrowserStatePath(m.stateDir))
}

func browserLaunchArgs(port int, profileDir, proxyAddr string) []string {
	args := []string{
		"--remote-debugging-address=127.0.0.1",
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--no-startup-window",
	}
	if strings.TrimSpace(proxyAddr) != "" {
		args = append(args,
			"--proxy-server=http://"+strings.TrimSpace(proxyAddr),
			"--proxy-bypass-list=<-loopback>",
		)
	}
	return args
}

func (m *BrowserManager) waitForBrowserReady(ctx context.Context, cfg BrowserConfig, pid int) (BrowserStatus, error) {
	deadline := m.now().Add(m.opts.PollTimeout)
	for {
		st := m.probeStatus(ctx, cfg, BrowserState{PID: pid, ProfileDir: cfg.ProfileDir})
		if st.State == "running" && st.Managed {
			if st.PID == 0 && pid > 0 && m.pidAlive(pid) {
				st.PID = pid
			}
			return st, nil
		}
		if st.State == "port_conflict" {
			return st, errors.New(st.ConflictReason)
		}
		if pid > 0 && !m.pidAlive(pid) {
			st.State = "error"
			st.Error = fmt.Sprintf("Chrome exited before exposing CDP on 127.0.0.1:%d", cfg.Port)
			return st, errors.New(st.Error)
		}
		if !m.now().Before(deadline) {
			st.State = "error"
			st.Error = fmt.Sprintf("timed out waiting for Chrome CDP on 127.0.0.1:%d", cfg.Port)
			return st, errors.New(st.Error)
		}
		t := time.NewTimer(m.opts.PollInterval)
		select {
		case <-ctx.Done():
			t.Stop()
			return m.probeStatus(ctx, cfg, BrowserState{PID: pid, ProfileDir: cfg.ProfileDir}), ctx.Err()
		case <-t.C:
		}
	}
}

func (m *BrowserManager) openTabURL(ctx context.Context, port int, targetURL string) (string, string, error) {
	target := cmp.Or(strings.TrimSpace(targetURL), "about:blank")
	u := fmt.Sprintf("http://127.0.0.1:%d/json/new?%s", port, url.QueryEscape(target))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, nil)
	if err != nil {
		return "", "", err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", "", fmt.Errorf("open tab HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var opened cdpTargetInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&opened); err != nil {
		return "", "", err
	}
	return opened.ID, cmp.Or(opened.URL, target), nil
}

func (m *BrowserManager) reapFailedStartup(ctx context.Context, cfg BrowserConfig, pid int) {
	if pid <= 0 || !m.pidAlive(pid) {
		return
	}
	if m.opts.StartProcFn == nil && !m.procMatchesProfile(pid, cfg.ProfileDir) {
		return
	}
	reapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = m.killPID(pid, syscall.SIGTERM)
	if !m.waitPIDExit(reapCtx, pid, 500*time.Millisecond) && m.pidAlive(pid) {
		_ = m.killPID(pid, syscall.SIGKILL)
		_ = m.waitPIDExit(reapCtx, pid, 500*time.Millisecond)
	}
}

func (m *BrowserManager) ensureRunning(ctx context.Context, cfg BrowserConfig, openURL string) (BrowserStatus, error) {
	m.mu.Lock()
	saved := m.loadState()
	m.mu.Unlock()

	st := m.probeStatus(ctx, cfg, saved)
	if st.State == "running" && st.Managed {
		if err := m.ensureAdoptedProxy(ctx, saved); err != nil {
			_, _ = fmt.Fprintf(m.stderr, "fleet browser proxy rebind failed on %s: %v\n", saved.ProxyAddr, err)
		}
		m.mu.Lock()
		m.failStreak = 0
		m.nextRetryAt = time.Time{}
		m.mu.Unlock()
		return m.maybeOpenEnsureTab(ctx, cfg, st, saved, openURL)
	}
	if st.State == "port_conflict" {
		return st, errors.New(st.ConflictReason)
	}
	chromeBin := cmp.Or(cfg.ChromeBin, st.ChromeBin)
	if chromeBin == "" {
		st.State = "unavailable"
		st.Error = "Google Chrome binary not found"
		return st, errors.New(st.Error)
	}
	if err := os.MkdirAll(cfg.ProfileDir, 0o700); err != nil {
		st.State = "error"
		st.Error = err.Error()
		return st, err
	}
	if m.findProfilePID(cfg.ProfileDir) == 0 {
		_ = os.Remove(filepath.Join(cfg.ProfileDir, "DevToolsActivePort"))
	}
	proxyAddr, err := m.ensureFilterProxy()
	if err != nil {
		st.State = "error"
		st.Error = fmt.Sprintf("start browser filter proxy: %v", err)
		return st, err
	}
	pid, err := m.startProcess(chromeBin, browserLaunchArgs(cfg.Port, cfg.ProfileDir, proxyAddr))
	if err != nil {
		m.stopFilterProxy()
		st.State = "error"
		st.Error = err.Error()
		return st, err
	}
	ready, err := m.waitForBrowserReady(ctx, cfg, pid)
	if err != nil {
		m.reapFailedStartup(ctx, cfg, pid)
		m.stopFilterProxy()
		return ready, err
	}
	newState := BrowserState{
		PID:        cmp.Or(ready.PID, pid),
		Port:       cfg.Port,
		ProfileDir: cfg.ProfileDir,
		WSURL:      ready.WSURL,
		ProxyAddr:  proxyAddr,
		StartedAt:  registry.NowISO(),
	}
	m.mu.Lock()
	_ = m.saveState(newState)
	m.failStreak = 0
	m.nextRetryAt = time.Time{}
	m.mu.Unlock()
	return m.maybeOpenEnsureTab(ctx, cfg, ready, newState, openURL)
}

func (m *BrowserManager) maybeOpenEnsureTab(ctx context.Context, cfg BrowserConfig, st BrowserStatus, saved BrowserState, openURL string) (BrowserStatus, error) {
	if strings.TrimSpace(openURL) == "" {
		return st, nil
	}
	if _, _, err := m.openTabURL(ctx, cfg.Port, openURL); err != nil {
		return st, err
	}
	return m.probeStatus(ctx, cfg, saved), nil
}

// Ensure enables and starts the shared agent Chrome if it is not already running.
func (m *BrowserManager) Ensure(ctx context.Context, req BrowserEnsureRequest) (BrowserStatus, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.Lock()
	cfg := m.applyEnsureConfigLocked(req, true)
	err := m.saveConfig(cfg)
	m.mu.Unlock()
	if err != nil {
		return BrowserStatus{Enabled: true, State: "error", Port: cfg.Port, ProfileDir: cfg.ProfileDir, Error: err.Error()}, err
	}
	return m.ensureRunning(ctx, cfg, req.OpenURL)
}

// Configure updates browser.json without launching Chrome immediately.
func (m *BrowserManager) Configure(req BrowserEnsureRequest, enabled bool) (BrowserConfig, error) {
	m.mu.Lock()
	cfg := m.applyEnsureConfigLocked(req, enabled)
	err := m.saveConfig(cfg)
	m.mu.Unlock()
	if err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (m *BrowserManager) applyEnsureConfigLocked(req BrowserEnsureRequest, enabled bool) BrowserConfig {
	cfg := m.loadConfig()
	if req.Port > 0 {
		cfg.Port = req.Port
	}
	if strings.TrimSpace(req.ProfileDir) != "" {
		cfg.ProfileDir = strings.TrimSpace(req.ProfileDir)
	}
	cfg.Enabled = enabled
	if cfg.ChromeBin == "" {
		cfg.ChromeBin = m.findChrome()
	}
	return cfg
}

func (m *BrowserManager) waitPIDExit(ctx context.Context, pid int, timeout time.Duration) bool {
	deadline := m.now().Add(timeout)
	for {
		if !m.pidAlive(pid) {
			return true
		}
		if !m.now().Before(deadline) {
			return false
		}
		t := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return !m.pidAlive(pid)
		case <-t.C:
		}
	}
}

func (m *BrowserManager) stopOp(ctx context.Context, disable bool) (BrowserStatus, error) {
	m.mu.Lock()
	cfg := m.loadConfig()
	if disable {
		cfg.Enabled = false
		if err := m.saveConfig(cfg); err != nil {
			saved := m.loadState()
			m.mu.Unlock()
			return m.probeStatus(ctx, cfg, saved), err
		}
	}
	saved := m.loadState()
	m.mu.Unlock()

	pid := m.resolveManagedPID(cfg, saved)
	if pid > 0 && m.procMatchesProfile(pid, cfg.ProfileDir) {
		_ = m.killPID(pid, syscall.SIGTERM)
		if !m.waitPIDExit(ctx, pid, browserStopWaitTimeout) && m.procMatchesProfile(pid, cfg.ProfileDir) {
			_ = m.killPID(pid, syscall.SIGKILL)
			_ = m.waitPIDExit(ctx, pid, time.Second)
		}
	}
	m.stopFilterProxy()
	m.mu.Lock()
	m.removeState()
	m.failStreak = 0
	m.nextRetryAt = time.Time{}
	m.mu.Unlock()
	return m.probeStatus(ctx, cfg, BrowserState{}), nil
}

// Stop stops the managed Chrome instance (and disables auto-restart when disable is true).
func (m *BrowserManager) Stop(ctx context.Context, disable bool) (BrowserStatus, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.stopOp(ctx, disable)
}

// Restart stops and re-launches the managed shared agent Chrome.
func (m *BrowserManager) Restart(ctx context.Context) (BrowserStatus, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if _, err := m.stopOp(ctx, false); err != nil {
		return m.Status(ctx), err
	}
	m.mu.Lock()
	cfg := m.loadConfig()
	cfg.Enabled = true
	if cfg.ChromeBin == "" {
		cfg.ChromeBin = m.findChrome()
	}
	err := m.saveConfig(cfg)
	m.mu.Unlock()
	if err != nil {
		return m.probeStatus(ctx, cfg, BrowserState{}), err
	}
	return m.ensureRunning(ctx, cfg, "")
}

// OpenTab ensures the shared Chrome is running and opens targetURL in a new tab.
func (m *BrowserManager) OpenTab(ctx context.Context, targetURL string) (BrowserOpenResult, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.Lock()
	cfg := m.loadConfig()
	cfg.Enabled = true
	if cfg.ChromeBin == "" {
		cfg.ChromeBin = m.findChrome()
	}
	err := m.saveConfig(cfg)
	saved := m.loadState()
	m.mu.Unlock()
	if err != nil {
		return BrowserOpenResult{Status: m.probeStatus(ctx, cfg, saved)}, err
	}
	st, err := m.ensureRunning(ctx, cfg, "")
	if err != nil {
		return BrowserOpenResult{Status: st}, err
	}
	targetID, resolvedURL, err := m.openTabURL(ctx, cfg.Port, targetURL)
	if err != nil {
		return BrowserOpenResult{Status: st}, err
	}
	m.mu.Lock()
	saved = m.loadState()
	m.mu.Unlock()
	st = m.probeStatus(ctx, cfg, saved)
	return BrowserOpenResult{Status: st, TargetID: targetID, URL: resolvedURL}, nil
}

// Reconcile keeps the shared agent Chrome running when enabled in browser.json.
func (m *BrowserManager) Reconcile(ctx context.Context) {
	if !m.opMu.TryLock() {
		return
	}
	defer m.opMu.Unlock()

	m.mu.Lock()
	now := m.now()
	if !m.lastReconcileAt.IsZero() && now.Sub(m.lastReconcileAt) < m.opts.ReconcileInterval {
		m.mu.Unlock()
		return
	}
	m.lastReconcileAt = now

	cfg := m.loadConfig()
	if !cfg.Enabled {
		m.mu.Unlock()
		return
	}
	if !m.nextRetryAt.IsZero() && now.Before(m.nextRetryAt) {
		m.mu.Unlock()
		return
	}
	saved := m.loadState()
	m.mu.Unlock()

	st := m.probeStatus(ctx, cfg, saved)
	if st.State == "running" && st.Managed {
		if err := m.ensureAdoptedProxy(ctx, saved); err != nil {
			_, _ = fmt.Fprintf(m.stderr, "fleet browser proxy rebind error (%s): %v\n", saved.ProxyAddr, err)
		}
		return
	}
	if st.State != "stopped" {
		return
	}
	if _, err := m.ensureRunning(ctx, cfg, ""); err != nil {
		m.mu.Lock()
		m.failStreak++
		backoff := min(m.opts.ReconcileInterval<<min(m.failStreak-1, 4), maxBrowserReconcileBackoff)
		m.nextRetryAt = m.now().Add(backoff)
		m.mu.Unlock()
		_, _ = fmt.Fprintf(m.stderr, "fleet browser reconcile error: %v (next retry in %s)\n", err, backoff)
	}
}
