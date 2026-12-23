package node

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/ws"
)

// RexTunnelOpts configures node-side Rex tunnel verification and local dialing.
type RexTunnelOpts struct {
	Device        string
	APIURL        string
	AdminToken    string
	HomeDir       string
	PolicyPath    string
	HubPubKeyPath string
	HubPubKey     ed25519.PublicKey
	TLSConfig     *tls.Config
	RexSocketPath string
	Stderr        io.Writer
	DialTimeout   time.Duration
}

type activeNodeTunnel struct {
	leaseID   string
	session   *yamux.Session
	timer     *time.Timer
	closeOnce sync.Once
	mu        sync.Mutex
	conns     map[net.Conn]struct{}
}

func (t *activeNodeTunnel) attach(c net.Conn) {
	t.mu.Lock()
	t.conns[c] = struct{}{}
	t.mu.Unlock()
}

func (t *activeNodeTunnel) detach(c net.Conn) {
	t.mu.Lock()
	delete(t.conns, c)
	t.mu.Unlock()
}

func (t *activeNodeTunnel) closeAll() {
	t.closeOnce.Do(func() {
		if t.timer != nil {
			t.timer.Stop()
		}
		t.mu.Lock()
		conns := make([]net.Conn, 0, len(t.conns))
		for c := range t.conns {
			conns = append(conns, c)
		}
		clear(t.conns)
		t.mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
		if t.session != nil {
			_ = t.session.Close()
		}
	})
}

// RexTunnelManager manages outbound lease-scoped yamux tunnels from fleet node to fleet serve.
type RexTunnelManager struct {
	opts    RexTunnelOpts
	mu      sync.Mutex
	tunnels map[string]*activeNodeTunnel
	revoked map[string]struct{}
}

// NewRexTunnelManager creates a RexTunnelManager.
func NewRexTunnelManager(opts RexTunnelOpts) *RexTunnelManager {
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = 10 * time.Second
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	return &RexTunnelManager{
		opts:    opts,
		tunnels: map[string]*activeNodeTunnel{},
		revoked: map[string]struct{}{},
	}
}

func (m *RexTunnelManager) loadHubPubKey() (ed25519.PublicKey, error) {
	if len(m.opts.HubPubKey) == ed25519.PublicKeySize {
		return m.opts.HubPubKey, nil
	}
	p := strings.TrimSpace(m.opts.HubPubKeyPath)
	if p == "" {
		p = paths.DefaultHubIdentityPubPath
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read hub identity pubkey %s: %w", p, err)
	}
	return auth.DecodePublicKeyBase64(string(raw))
}

func (m *RexTunnelManager) tunnelURL(frameAPI, leaseID string) (string, error) {
	base := strings.TrimSpace(m.opts.APIURL)
	if base == "" {
		base = strings.TrimSpace(frameAPI)
	}
	u, err := url.Parse(base)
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
		return "", fmt.Errorf("unsupported tunnel scheme %q", u.Scheme)
	}
	u.Path = "/v1/node/rex-tunnel"
	q := url.Values{}
	q.Set("lease_id", leaseID)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// HandleLeaseOpen verifies the signed ticket and local policy, then dials /v1/node/rex-tunnel.
func (m *RexTunnelManager) HandleLeaseOpen(ctx context.Context, frame agents.RexLeaseOpenFrame) error {
	pol, err := LoadNodePolicy(m.opts.PolicyPath)
	if err != nil {
		return err
	}
	if !pol.AllowRexTunnel {
		return errors.New("local node policy disables rex tunnels")
	}
	pub, err := m.loadHubPubKey()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	ticket, err := auth.VerifyServiceTicket(pub, frame.Ticket, m.opts.Device, "rex", now)
	if err != nil {
		return err
	}
	m.mu.Lock()
	_, isRevoked := m.revoked[ticket.LeaseID]
	m.mu.Unlock()
	if isRevoked {
		return errors.New("rex lease already revoked")
	}
	reqTTL := time.Until(time.Unix(ticket.ExpiresAt, 0).UTC())
	reqIdle := time.Duration(ticket.IdleTimeoutSec) * time.Second
	ttl, _ := pol.ClampLease(reqTTL, reqIdle)
	if ttl <= 0 {
		return errors.New("rex lease expired after local policy clamp")
	}

	wsURL, err := m.tunnelURL(frame.APIURL, ticket.LeaseID)
	if err != nil {
		return err
	}
	conn, err := dialNodeWSBinary(ctx, wsURL, m.opts.TLSConfig, m.opts.AdminToken, m.opts.DialTimeout)
	if err != nil {
		return err
	}
	yCfg := yamux.DefaultConfig()
	yCfg.LogOutput = io.Discard
	sess, err := yamux.Client(conn, yCfg)
	if err != nil {
		_ = conn.Close()
		return err
	}
	sockPath := strings.TrimSpace(m.opts.RexSocketPath)
	if sockPath == "" {
		sockPath = pol.EffectiveRexSocketPath(m.opts.HomeDir)
	}
	at := &activeNodeTunnel{
		leaseID: ticket.LeaseID,
		session: sess,
		conns:   map[net.Conn]struct{}{},
	}
	at.timer = time.AfterFunc(ttl, func() {
		m.HandleLeaseClose(ticket.LeaseID, "local_expiry")
	})

	m.mu.Lock()
	if old := m.tunnels[ticket.LeaseID]; old != nil {
		old.closeAll()
	}
	m.tunnels[ticket.LeaseID] = at
	m.mu.Unlock()

	go m.acceptLoop(at, sockPath)
	return nil
}

func (m *RexTunnelManager) acceptLoop(at *activeNodeTunnel, sockPath string) {
	defer func() {
		m.mu.Lock()
		if m.tunnels[at.leaseID] == at {
			delete(m.tunnels, at.leaseID)
		}
		m.mu.Unlock()
		at.closeAll()
	}()
	for {
		stream, err := at.session.AcceptStream()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = stream.Close() }()
			localConn, err := net.DialTimeout("unix", sockPath, m.opts.DialTimeout)
			if err != nil {
				return
			}
			at.attach(stream)
			at.attach(localConn)
			defer func() {
				at.detach(stream)
				at.detach(localConn)
				_ = localConn.Close()
			}()
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(localConn, stream); done <- struct{}{} }()
			go func() { _, _ = io.Copy(stream, localConn); done <- struct{}{} }()
			<-done
		}()
	}
}

// HandleLeaseClose immediately terminates an active tunnel and marks the lease ID revoked.
func (m *RexTunnelManager) HandleLeaseClose(leaseID, _ string) {
	id := strings.TrimSpace(leaseID)
	if id == "" {
		return
	}
	m.mu.Lock()
	m.revoked[id] = struct{}{}
	at := m.tunnels[id]
	delete(m.tunnels, id)
	m.mu.Unlock()
	if at != nil {
		at.closeAll()
	}
}

// CloseAll terminates every active Rex tunnel on this node.
func (m *RexTunnelManager) CloseAll() {
	m.mu.Lock()
	list := make([]*activeNodeTunnel, 0, len(m.tunnels))
	for _, at := range m.tunnels {
		list = append(list, at)
	}
	clear(m.tunnels)
	m.mu.Unlock()
	for _, at := range list {
		at.closeAll()
	}
}

// ActiveCount reports how many Rex tunnels are currently open.
func (m *RexTunnelManager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.tunnels)
}

func dialNodeWSBinary(ctx context.Context, rawURL string, tlsCfg *tls.Config, adminToken string, timeout time.Duration) (net.Conn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		if u.Scheme == "wss" {
			port = "443"
		} else {
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	if u.Scheme == "wss" {
		cfg := tlsCfg
		if cfg == nil {
			cfg = client.PQClientTLSConfig(host)
		} else {
			cfg = cfg.Clone()
			if cfg.ServerName == "" {
				cfg.ServerName = host
			}
		}
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: cfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	var keyRaw [16]byte
	_, _ = rand.Read(keyRaw[:])
	wsKey := base64.StdEncoding.EncodeToString(keyRaw[:])
	tok := strings.TrimSpace(adminToken)
	if tok == "" {
		tok = client.LocalAdminToken(rawURL)
	}
	var extraHeaders strings.Builder
	if tok != "" {
		fmt.Fprintf(&extraHeaders, "X-Fleet-Admin-Token: %s\r\n", tok)
	}
	if edgeHdrs := client.LocalEdgeHeaders(rawURL); len(edgeHdrs) > 0 {
		for _, k := range []string{"X-Fleet-Edge-Token", "X-Fleet-Client-IP"} {
			if v := edgeHdrs[k]; v != "" {
				fmt.Fprintf(&extraHeaders, "%s: %s\r\n", k, v)
			}
		}
	}
	reqStr := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\n%sUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		u.RequestURI(), u.Host, extraHeaders.String(), wsKey,
	)
	if _, err := io.WriteString(conn, reqStr); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols || strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")) != ws.AcceptHash(wsKey) {
		_ = conn.Close()
		return nil, fmt.Errorf("rex-tunnel websocket upgrade rejected: HTTP %d", resp.StatusCode)
	}
	return &nodeWSBinaryConn{conn: conn, br: br}, nil
}

type nodeWSBinaryConn struct {
	conn    net.Conn
	br      *bufio.Reader
	writeMu sync.Mutex
	readMu  sync.Mutex
	rem     uint64
}

func (c *nodeWSBinaryConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for c.rem == 0 {
		var hdr [2]byte
		if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
			return 0, err
		}
		opcode := hdr[0] & 0x0f
		l := uint64(hdr[1] & 0x7f)
		switch l {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, err
			}
			l = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, err
			}
			l = binary.BigEndian.Uint64(ext[:])
		}
		if opcode == 0x8 {
			return 0, io.EOF
		}
		if opcode == 0x9 || opcode == 0xA {
			if l > 0 {
				var skip [125]byte
				if _, err := io.ReadFull(c.br, skip[:min(l, 125)]); err != nil {
					return 0, err
				}
				if opcode == 0x9 {
					_ = c.writeFrame(0xA, skip[:min(l, 125)])
				}
			}
			continue
		}
		c.rem = l
	}
	n, err := c.br.Read(p[:min(uint64(len(p)), c.rem)])
	if n > 0 {
		c.rem -= uint64(n)
	}
	return n, err
}

func (c *nodeWSBinaryConn) Write(p []byte) (int, error) {
	if err := c.writeFrame(0x2, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *nodeWSBinaryConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	n := len(payload)
	hl := 2
	switch {
	case n < 126:
		hdr[1] = 0x80 | byte(n)
	case n <= 65535:
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hl = 4
	default:
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hl = 10
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	copy(hdr[hl:hl+4], mask[:])
	hl += 4
	frame := make([]byte, hl+n)
	copy(frame[:hl], hdr[:hl])
	for i := range n {
		frame[hl+i] = payload[i] ^ mask[i%4]
	}
	_, err := c.conn.Write(frame)
	return err
}

func (c *nodeWSBinaryConn) Close() error                       { return c.conn.Close() }
func (c *nodeWSBinaryConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *nodeWSBinaryConn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *nodeWSBinaryConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *nodeWSBinaryConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *nodeWSBinaryConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }
