package node

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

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
