package node

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
)

// RexLocalProxyRegisterReq configures a daemon-hosted Rex Desktop Unix socket proxy.
// Token is kept strictly in memory and never persisted or returned.
type RexLocalProxyRegisterReq struct {
	TargetDevice string `json:"target_device"`
	LeaseID      string `json:"lease_id"`
	RexURL       string `json:"rex_url"`
	Token        string `json:"token"`
	ExpiresAt    string `json:"expires_at"`
}

// RexLocalProxyCloseReq closes one or all daemon-hosted Rex Desktop sockets.
type RexLocalProxyCloseReq struct {
	TargetDevice string `json:"target_device,omitempty"`
	LeaseID      string `json:"lease_id,omitempty"`
	All          bool   `json:"all,omitempty"`
}

// RexLocalProxyInfo describes an active daemon-hosted Rex Desktop socket without exposing secrets.
type RexLocalProxyInfo struct {
	TargetDevice string `json:"target_device"`
	LeaseID      string `json:"lease_id"`
	SocketPath   string `json:"socket_path"`
	ExpiresAt    string `json:"expires_at"`
}

type activeLocalRexProxy struct {
	target    string
	leaseID   string
	sockPath  string
	targetURL *url.URL
	expiresAt time.Time
	ln        net.Listener
	timer     *time.Timer
	cancel    context.CancelFunc

	mu        sync.Mutex
	token     string
	closed    bool
	conns     map[net.Conn]struct{}
	closeOnce sync.Once
}

func (p *activeLocalRexProxy) info() RexLocalProxyInfo {
	return RexLocalProxyInfo{
		TargetDevice: p.target,
		LeaseID:      p.leaseID,
		SocketPath:   p.sockPath,
		ExpiresAt:    p.expiresAt.Format(time.RFC3339),
	}
}

func (p *activeLocalRexProxy) getToken() string {
	p.mu.Lock()
	tok := p.token
	p.mu.Unlock()
	return tok
}

func (p *activeLocalRexProxy) trackConn(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.conns[c] = struct{}{}
	return true
}

func (p *activeLocalRexProxy) untrackConn(c net.Conn) {
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
}

func (p *activeLocalRexProxy) closeAll() {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.token = ""
		if p.timer != nil {
			p.timer.Stop()
		}
		cancel := p.cancel
		ln := p.ln
		conns := make([]net.Conn, 0, len(p.conns))
		for c := range p.conns {
			conns = append(conns, c)
		}
		clear(p.conns)
		p.mu.Unlock()

		if cancel != nil {
			cancel()
		}
		if ln != nil {
			_ = ln.Close()
		}
		for _, c := range conns {
			_ = c.Close()
		}
		if p.sockPath != "" {
			_ = os.Remove(p.sockPath)
		}
	})
}

// RexLocalProxyManager hosts stable per-Mac Unix sockets inside fleet node for /Applications/Rex.app/.
type RexLocalProxyManager struct {
	baseDir    string
	verifyPeer func(net.Conn) error
	tlsCfg     *tls.Config
	stderr     io.Writer

	mu      sync.Mutex
	proxies map[string]*activeLocalRexProxy
}

// NewRexLocalProxyManager creates a RexLocalProxyManager.
func NewRexLocalProxyManager(baseDir string, stderr io.Writer) *RexLocalProxyManager {
	dir := cmp.Or(strings.TrimSpace(baseDir), filepath.Join(paths.LocalStateRoot(), "fleet-rex"))
	if stderr == nil {
		stderr = io.Discard
	}
	return &RexLocalProxyManager{
		baseDir:    dir,
		verifyPeer: checkRexAppPeer,
		stderr:     stderr,
		proxies:    map[string]*activeLocalRexProxy{},
	}
}

func validateLocalRexURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			return nil, fmt.Errorf("rex endpoint %q must not include a password", raw)
		}
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("unsupported rex endpoint scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("missing host in rex endpoint %q", raw)
	}
	return u, nil
}

func prepareStableRexSocket(baseDir, target string) (string, error) {
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return "", err
	}
	sockPath := filepath.Join(baseDir, target+".sock")
	if fi, err := os.Lstat(sockPath); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return "", fmt.Errorf("refusing to overwrite non-socket file %s", sockPath)
		}
		if rmErr := os.Remove(sockPath); rmErr != nil {
			return "", rmErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return sockPath, nil
}

// Register creates or replaces the stable daemon-hosted Rex Desktop socket for req.TargetDevice.
func (m *RexLocalProxyManager) Register(req RexLocalProxyRegisterReq) (RexLocalProxyInfo, error) {
	target := strings.ToLower(strings.TrimSpace(req.TargetDevice))
	if target == "" || !paths.NamePattern.MatchString(target) {
		return RexLocalProxyInfo{}, fmt.Errorf("invalid target_device %q", req.TargetDevice)
	}
	leaseID := strings.TrimSpace(req.LeaseID)
	if leaseID == "" {
		return RexLocalProxyInfo{}, errors.New("lease_id is required")
	}
	tok := strings.TrimSpace(req.Token)
	if tok == "" {
		return RexLocalProxyInfo{}, errors.New("token is required")
	}
	targetURL, err := validateLocalRexURL(req.RexURL)
	if err != nil {
		return RexLocalProxyInfo{}, err
	}
	exp, err := time.Parse(time.RFC3339, strings.TrimSpace(req.ExpiresAt))
	if err != nil {
		return RexLocalProxyInfo{}, fmt.Errorf("invalid expires_at %q: %w", req.ExpiresAt, err)
	}
	if !time.Now().Before(exp) {
		return RexLocalProxyInfo{}, errors.New("rex lease already expired")
	}

	m.mu.Lock()
	old := m.proxies[target]
	delete(m.proxies, target)
	m.mu.Unlock()
	if old != nil {
		old.closeAll()
	}

	sockPath, err := prepareStableRexSocket(m.baseDir, target)
	if err != nil {
		return RexLocalProxyInfo{}, err
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return RexLocalProxyInfo{}, err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return RexLocalProxyInfo{}, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	p := &activeLocalRexProxy{
		target:    target,
		leaseID:   leaseID,
		sockPath:  sockPath,
		targetURL: targetURL,
		expiresAt: exp.UTC(),
		ln:        ln,
		cancel:    cancel,
		token:     tok,
		conns:     map[net.Conn]struct{}{},
	}
	p.timer = time.AfterFunc(time.Until(exp), func() {
		m.CloseByLeaseID(leaseID)
	})

	m.mu.Lock()
	m.proxies[target] = p
	m.mu.Unlock()

	go m.serve(ctx, p)
	return p.info(), nil
}

func (m *RexLocalProxyManager) serve(ctx context.Context, p *activeLocalRexProxy) {
	go func() {
		<-ctx.Done()
		_ = p.ln.Close()
	}()
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		go m.handleConn(ctx, p, c)
	}
}

func (m *RexLocalProxyManager) dialUpstream(ctx context.Context, u *url.URL) (net.Conn, error) {
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)
	d := &net.Dialer{Timeout: 10 * time.Second}
	if u.Scheme == "https" {
		cfg := m.tlsCfg
		if cfg == nil {
			cfg = client.PQClientTLSConfig(host)
		} else {
			cfg = cfg.Clone()
			if cfg.ServerName == "" {
				cfg.ServerName = host
			}
		}
		return (&tls.Dialer{NetDialer: d, Config: cfg}).DialContext(ctx, "tcp", addr)
	}
	return d.DialContext(ctx, "tcp", addr)
}

func (m *RexLocalProxyManager) handleConn(ctx context.Context, p *activeLocalRexProxy, clientConn net.Conn) {
	defer func() { _ = clientConn.Close() }()
	verify := m.verifyPeer
	if verify == nil {
		verify = checkRexAppPeer
	}
	if err := verify(clientConn); err != nil {
		_, _ = fmt.Fprintf(m.stderr, "fleet node rex proxy %s rejected peer: %v\n", p.target, err)
		return
	}
	if !p.trackConn(clientConn) {
		return
	}
	defer p.untrackConn(clientConn)

	br := bufio.NewReader(clientConn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	tok := p.getToken()
	if tok == "" {
		return
	}
	upConn, err := m.dialUpstream(ctx, p.targetURL)
	if err != nil {
		_, _ = io.WriteString(clientConn, "HTTP/1.1 502 Bad Gateway\r\nContent-Type: application/json\r\n\r\n{\"error\":\"rex upstream unavailable\"}")
		return
	}
	defer func() { _ = upConn.Close() }()
	if !p.trackConn(upConn) {
		return
	}
	defer p.untrackConn(upConn)

	req.Host = p.targetURL.Host
	req.URL.Scheme = ""
	req.URL.Host = ""
	req.Header.Del("Origin")
	req.Header.Del("Sec-Fetch-Site")
	req.Header.Del("Sec-Fetch-Mode")
	req.Header.Set("Authorization", "Bearer "+tok)
	if err := req.Write(upConn); err != nil {
		return
	}
	upReader := bufio.NewReader(upConn)
	resp, err := http.ReadResponse(upReader, req)
	if err != nil {
		return
	}
	if err := resp.Write(clientConn); err != nil {
		_ = resp.Body.Close()
		return
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		done := make(chan struct{}, 2)
		go func() { _, _ = io.Copy(clientConn, upReader); done <- struct{}{} }()
		go func() { _, _ = io.Copy(upConn, br); done <- struct{}{} }()
		<-done
		return
	}
	_ = resp.Body.Close()
}

// CloseTarget immediately closes the local Rex proxy socket for target.
func (m *RexLocalProxyManager) CloseTarget(target string) int {
	key := strings.ToLower(strings.TrimSpace(target))
	if key == "" {
		return 0
	}
	m.mu.Lock()
	p := m.proxies[key]
	if p != nil {
		delete(m.proxies, key)
	}
	m.mu.Unlock()
	if p == nil {
		return 0
	}
	p.closeAll()
	return 1
}

// CloseByLeaseID immediately closes any local Rex proxy matching leaseID.
func (m *RexLocalProxyManager) CloseByLeaseID(leaseID string) int {
	id := strings.TrimSpace(leaseID)
	if id == "" {
		return 0
	}
	var matched []*activeLocalRexProxy
	m.mu.Lock()
	for k, p := range m.proxies {
		if p.leaseID == id {
			matched = append(matched, p)
			delete(m.proxies, k)
		}
	}
	m.mu.Unlock()
	for _, p := range matched {
		p.closeAll()
	}
	return len(matched)
}

// CloseAll immediately closes every local Rex proxy socket and deletes socket files.
func (m *RexLocalProxyManager) CloseAll() int {
	m.mu.Lock()
	list := make([]*activeLocalRexProxy, 0, len(m.proxies))
	for _, p := range m.proxies {
		list = append(list, p)
	}
	clear(m.proxies)
	m.mu.Unlock()
	for _, p := range list {
		p.closeAll()
	}
	return len(list)
}

// List returns active daemon-hosted Rex Desktop sockets (never exposing tokens).
func (m *RexLocalProxyManager) List() []RexLocalProxyInfo {
	m.mu.Lock()
	out := make([]RexLocalProxyInfo, 0, len(m.proxies))
	for _, p := range m.proxies {
		out = append(out, p.info())
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].TargetDevice < out[j].TargetDevice })
	return out
}

func (d *Daemon) handleLocalRexProxyRegister(w http.ResponseWriter, r *http.Request) {
	if d.rexProxies == nil {
		writeNodeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "rex local proxy manager unavailable"})
		return
	}
	var req RexLocalProxyRegisterReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeNodeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	info, err := d.rexProxies.Register(req) //nolint:contextcheck // daemon-hosted socket outlives registration HTTP request
	if err != nil {
		writeNodeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeNodeJSON(w, http.StatusOK, info)
}

func (d *Daemon) handleLocalRexProxyClose(w http.ResponseWriter, r *http.Request) {
	if d.rexProxies == nil {
		writeNodeJSON(w, http.StatusOK, map[string]any{"closed": 0})
		return
	}
	var req RexLocalProxyCloseReq
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req)
	}
	closed := 0
	switch {
	case req.All:
		closed = d.rexProxies.CloseAll()
	default:
		if req.TargetDevice != "" {
			closed += d.rexProxies.CloseTarget(req.TargetDevice)
		}
		if req.LeaseID != "" {
			closed += d.rexProxies.CloseByLeaseID(req.LeaseID)
		}
	}
	writeNodeJSON(w, http.StatusOK, map[string]any{"closed": closed})
}

func (d *Daemon) handleLocalRexProxyStatus(w http.ResponseWriter, _ *http.Request) {
	if d.rexProxies == nil {
		writeNodeJSON(w, http.StatusOK, map[string]any{"proxies": []RexLocalProxyInfo{}})
		return
	}
	writeNodeJSON(w, http.StatusOK, map[string]any{"proxies": d.rexProxies.List()})
}

func writeNodeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
