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

func readDevToolsActivePort(path string) (port int, wsPath string, ok bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, "", false
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 {
		return 0, "", false
	}
	p, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || p <= 0 || p > 65535 {
		return 0, "", false
	}
	if len(lines) >= 2 {
		wsPath = strings.TrimSpace(lines[1])
	}
	return p, wsPath, true
}

func (m *BrowserManager) defaultChromeActivePortPath() string {
	if strings.TrimSpace(m.opts.DefaultChromeActivePortPath) != "" {
		return strings.TrimSpace(m.opts.DefaultChromeActivePortPath)
	}
	return filepath.Join(m.homeDir, "Library", "Application Support", "Google", "Chrome", "DevToolsActivePort")
}

func (m *BrowserManager) fetchCDPVersion(ctx context.Context, port int) (cdpVersionInfo, error) {
	u := fmt.Sprintf("http://127.0.0.1:%d/json/version", port)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return cdpVersionInfo{}, err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return cdpVersionInfo{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return cdpVersionInfo{}, fmt.Errorf("HTTP %d from /json/version", resp.StatusCode)
	}
	var info cdpVersionInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return cdpVersionInfo{}, err
	}
	return info, nil
}

func (m *BrowserManager) fetchCDPTabCount(ctx context.Context, port int) int {
	u := fmt.Sprintf("http://127.0.0.1:%d/json/list", port)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	var targets []cdpTargetInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&targets); err != nil {
		return 0
	}
	count := 0
	for _, t := range targets {
		if t.Type == "" || t.Type == "page" {
			count++
		}
	}
	return count
}

func (m *BrowserManager) portListening(ctx context.Context, port int) bool {
	var d net.Dialer
	d.Timeout = 300 * time.Millisecond
	conn, err := d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (m *BrowserManager) resolveManagedPID(cfg BrowserConfig, st BrowserState) int {
	if st.PID > 0 && st.ProfileDir == cfg.ProfileDir && m.pidAlive(st.PID) && m.procMatchesProfile(st.PID, cfg.ProfileDir) {
		return st.PID
	}
	if pid := m.findProfilePID(cfg.ProfileDir); pid > 0 && m.pidAlive(pid) && m.procMatchesProfile(pid, cfg.ProfileDir) {
		return pid
	}
	return 0
}

func (m *BrowserManager) conflictMessage(port int) string {
	if defPort, _, ok := readDevToolsActivePort(m.defaultChromeActivePortPath()); ok && defPort == port {
		return fmt.Sprintf("port %d is occupied by your default Chrome profile (chrome://inspect/#remote-debugging); disable remote debugging there so fleet node can start the prompt-free shared agent Chrome", port)
	}
	return fmt.Sprintf("port %d is occupied by another process", port)
}

func (m *BrowserManager) probeStatus(ctx context.Context, cfg BrowserConfig, saved BrowserState) BrowserStatus {
	chromeBin := cmp.Or(cfg.ChromeBin, m.findChrome())
	st := BrowserStatus{
		Enabled:    cfg.Enabled,
		State:      "stopped",
		Port:       cfg.Port,
		ProfileDir: cfg.ProfileDir,
		ChromeBin:  chromeBin,
	}
	managedPID := m.resolveManagedPID(cfg, saved)

	ver, verErr := m.fetchCDPVersion(ctx, cfg.Port)
	activePort, wsSuffix, hasActive := readDevToolsActivePort(filepath.Join(cfg.ProfileDir, "DevToolsActivePort"))
	wsMatches := hasActive && activePort == cfg.Port && wsSuffix != "" && strings.HasSuffix(ver.WebSocketDebuggerURL, wsSuffix)

	if verErr == nil && (wsMatches || managedPID > 0) {
		st.State = "running"
		st.Managed = true
		st.CDPURL = fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
		st.WSURL = cmp.Or(ver.WebSocketDebuggerURL, saved.WSURL)
		st.PID = managedPID
		st.BrowserVersion = ver.Browser
		st.Tabs = m.fetchCDPTabCount(ctx, cfg.Port)
		return st
	}

	if verErr == nil || m.portListening(ctx, cfg.Port) {
		st.State = "port_conflict"
		st.ConflictReason = m.conflictMessage(cfg.Port)
		return st
	}

	if chromeBin == "" {
		st.State = "unavailable"
		st.Error = "Google Chrome binary not found"
	}
	return st
}

// Status returns the current shared agent Chrome status without holding locks across I/O.
func (m *BrowserManager) Status(ctx context.Context) BrowserStatus {
	m.mu.Lock()
	cfg := m.loadConfig()
	saved := m.loadState()
	m.mu.Unlock()
	return m.probeStatus(ctx, cfg, saved)
}

func browserLaunchArgs(port int, profileDir string) []string {
	return []string{
		"--remote-debugging-address=127.0.0.1",
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--no-startup-window",
	}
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
	pid, err := m.startProcess(chromeBin, browserLaunchArgs(cfg.Port, cfg.ProfileDir))
	if err != nil {
		st.State = "error"
		st.Error = err.Error()
		return st, err
	}
	ready, err := m.waitForBrowserReady(ctx, cfg, pid)
	if err != nil {
		m.reapFailedStartup(ctx, cfg, pid)
		return ready, err
	}
	newState := BrowserState{
		PID:        cmp.Or(ready.PID, pid),
		Port:       cfg.Port,
		ProfileDir: cfg.ProfileDir,
		WSURL:      ready.WSURL,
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

func writeBrowserJSON(w http.ResponseWriter, statusCode int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(v)
}

func (d *Daemon) handleLocalBrowserStatus(w http.ResponseWriter, r *http.Request) {
	writeBrowserJSON(w, http.StatusOK, d.browserManager().Status(r.Context()))
}

func (d *Daemon) handleLocalBrowserEnsure(w http.ResponseWriter, r *http.Request) {
	var req BrowserEnsureRequest
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if err != nil {
			writeBrowserJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
			if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
				writeBrowserJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
				return
			}
		}
	}
	st, err := d.browserManager().Ensure(r.Context(), req)
	if err != nil {
		writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st, "error": err.Error()})
		return
	}
	writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (d *Daemon) handleLocalBrowserStop(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Disable *bool `json:"disable"`
	}
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
			_ = json.Unmarshal([]byte(trimmed), &req)
		}
	}
	disable := true
	if req.Disable != nil {
		disable = *req.Disable
	}
	st, err := d.browserManager().Stop(r.Context(), disable)
	if err != nil {
		writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st, "error": err.Error()})
		return
	}
	writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (d *Daemon) handleLocalBrowserRestart(w http.ResponseWriter, r *http.Request) {
	st, err := d.browserManager().Restart(r.Context())
	if err != nil {
		writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st, "error": err.Error()})
		return
	}
	writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (d *Daemon) handleLocalBrowserOpen(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if err != nil {
			writeBrowserJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
			if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
				writeBrowserJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
				return
			}
		}
	}
	res, err := d.browserManager().OpenTab(r.Context(), req.URL)
	if err != nil {
		writeBrowserJSON(w, http.StatusOK, map[string]any{"status": res.Status, "target_id": res.TargetID, "url": res.URL, "error": err.Error()})
		return
	}
	writeBrowserJSON(w, http.StatusOK, res)
}
