package node

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/ws"
)

const (
	defaultVNCAddr         = "127.0.0.1:5900"
	vncMaxBackoff          = 30 * time.Second
	vncInitialBackoff      = 1 * time.Second
	vncDefaultDialWait     = 10 * time.Second
	defaultVNCPingInterval = 25 * time.Second
	defaultVNCPongTimeout  = 75 * time.Second
)

// VNCAgentOpts configures the boot-level, zero-exec leased VNC tunnel agent.
type VNCAgentOpts struct {
	Device         string
	APIURL         string
	VNCAddr        string
	HubPubKeyPath  string
	HubPubKey      ed25519.PublicKey
	AdminToken     string
	TLSConfig      *tls.Config
	DialTimeout    time.Duration
	WSPingInterval time.Duration
	WSPongTimeout  time.Duration
	Stderr         io.Writer
}

type vncControlFrame struct {
	Type           string `json:"type"`
	LeaseID        string `json:"lease_id,omitempty"`
	Ticket         string `json:"ticket,omitempty"`
	Reason         string `json:"reason,omitempty"`
	ExpiresAt      int64  `json:"expires_at,omitempty"`
	IdleTimeoutSec int    `json:"idle_timeout_sec,omitempty"`
}

// ValidateLoopbackVNCAddr ensures vnc-agent only ever dials a loopback TCP address.
func ValidateLoopbackVNCAddr(addr string) error {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return errors.New("vnc address must not be empty")
	}
	host, port, err := net.SplitHostPort(trimmed)
	if err != nil {
		return fmt.Errorf("invalid vnc address %q: %w", addr, err)
	}
	if port == "" {
		return fmt.Errorf("missing port in vnc address %q", addr)
	}
	cleanHost := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if cleanHost == "localhost" {
		return nil
	}
	ip := net.ParseIP(cleanHost)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("vnc address %q must be a loopback address", addr)
	}
	return nil
}

// VNCAgent runs at boot (LaunchDaemon) and opens outbound lease-scoped yamux tunnels
// exclusively to a verified loopback VNC server (default 127.0.0.1:5900).
type VNCAgent struct {
	opts    VNCAgentOpts
	mu      sync.Mutex
	tunnels map[string]*activeNodeTunnel
	revoked map[string]struct{}
}

// NewVNCAgent validates opts and returns a new VNCAgent.
func NewVNCAgent(opts VNCAgentOpts) (*VNCAgent, error) {
	if strings.TrimSpace(opts.VNCAddr) == "" {
		opts.VNCAddr = defaultVNCAddr
	}
	if err := ValidateLoopbackVNCAddr(opts.VNCAddr); err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Device) == "" {
		return nil, errors.New("device name is required")
	}
	if strings.TrimSpace(opts.APIURL) == "" {
		return nil, errors.New("API URL is required")
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = vncDefaultDialWait
	}
	if opts.WSPingInterval <= 0 {
		opts.WSPingInterval = defaultVNCPingInterval
	}
	if opts.WSPongTimeout <= 0 {
		opts.WSPongTimeout = defaultVNCPongTimeout
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	return &VNCAgent{
		opts:    opts,
		tunnels: map[string]*activeNodeTunnel{},
		revoked: map[string]struct{}{},
	}, nil
}

func (a *VNCAgent) loadHubPubKey() (ed25519.PublicKey, error) {
	if len(a.opts.HubPubKey) == ed25519.PublicKeySize {
		return a.opts.HubPubKey, nil
	}
	p := strings.TrimSpace(a.opts.HubPubKeyPath)
	if p == "" {
		p = paths.DefaultHubIdentityPubPath
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read hub identity pubkey %s: %w", p, err)
	}
	return auth.DecodePublicKeyBase64(strings.TrimSpace(string(raw)))
}

func (a *VNCAgent) wsURL(path string, query url.Values) (string, error) {
	u, err := url.Parse(strings.TrimSpace(a.opts.APIURL))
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
	u.Path = path
	u.RawQuery = query.Encode()
	return u.String(), nil
}

func (a *VNCAgent) requestHeaders() map[string]string {
	var hdrs map[string]string
	setHeader := func(k, v string) {
		if v == "" {
			return
		}
		if hdrs == nil {
			hdrs = map[string]string{}
		}
		hdrs[k] = v
	}
	setHeader("X-Fleet-Admin-Token", strings.TrimSpace(a.opts.AdminToken))
	for k, v := range client.LocalEdgeHeaders(a.opts.APIURL) {
		setHeader(k, v)
	}
	return hdrs
}

// Run maintains the control WebSocket to /v1/node/vnc-agent until ctx is canceled.
func (a *VNCAgent) Run(ctx context.Context) error {
	defer a.CloseAll()
	backoff := vncInitialBackoff
	for {
		if ctx.Err() != nil {
			return nil
		}
		connected, err := a.runOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			backoff = vncInitialBackoff
		}
		if err != nil {
			_, _ = fmt.Fprintf(a.opts.Stderr, "fleet vnc-agent: disconnected: %v (retrying in %s)\n", err, backoff)
		}
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		if !connected {
			backoff = min(backoff*2, vncMaxBackoff)
		}
	}
}

func (a *VNCAgent) runOnce(ctx context.Context) (bool, error) {
	ctrlURL, err := a.wsURL("/v1/node/vnc-agent", nil)
	if err != nil {
		return false, err
	}
	conn, err := ws.DialWSWithHeaders(ctx, ctrlURL, a.opts.TLSConfig, a.requestHeaders())
	if err != nil {
		return false, err
	}
	conn.SetPongTimeout(a.opts.WSPongTimeout)

	pingCtx, cancelPing := context.WithCancel(ctx)
	var pingWG sync.WaitGroup
	defer func() {
		cancelPing()
		_ = conn.Close()
		pingWG.Wait()
	}()
	pingWG.Go(func() {
		t := time.NewTicker(a.opts.WSPingInterval)
		defer t.Stop()
		for {
			select {
			case <-pingCtx.Done():
				return
			case <-t.C:
				if pErr := conn.WritePing([]byte("fleet-vnc-agent")); pErr != nil {
					_ = conn.Close()
					return
				}
			}
		}
	})

	for {
		raw, rErr := conn.ReadText(ctx)
		if rErr != nil {
			return true, rErr
		}
		var frame vncControlFrame
		if jErr := json.Unmarshal(raw, &frame); jErr != nil {
			continue
		}
		switch frame.Type {
		case "vnc_lease_open":
			go func(fr vncControlFrame) {
				if hErr := a.HandleLeaseOpen(ctx, fr); hErr != nil {
					_, _ = fmt.Fprintf(a.opts.Stderr, "fleet vnc-agent: lease %s rejected: %v\n", fr.LeaseID, hErr)
				}
			}(frame)
		case "vnc_lease_close":
			if frame.LeaseID == "*" {
				a.CloseAll()
			} else {
				a.HandleLeaseClose(frame.LeaseID)
			}
		}
	}
}

// HandleLeaseOpen verifies the Hub-signed VNC ticket and bridges yamux streams to the loopback VNC port.
func (a *VNCAgent) HandleLeaseOpen(ctx context.Context, frame vncControlFrame) error {
	pub, err := a.loadHubPubKey()
	if err != nil {
		return err
	}
	ticket, err := auth.VerifyServiceTicket(pub, frame.Ticket, a.opts.Device, "vnc", time.Now().UTC())
	if err != nil {
		return err
	}
	a.mu.Lock()
	_, isRevoked := a.revoked[ticket.LeaseID]
	a.mu.Unlock()
	if isRevoked {
		return errors.New("vnc lease already revoked")
	}
	ttl := time.Until(time.Unix(ticket.ExpiresAt, 0).UTC())
	if ttl <= 0 {
		return errors.New("vnc lease expired")
	}
	q := url.Values{"lease_id": {ticket.LeaseID}}
	tunnelURL, err := a.wsURL("/v1/node/rex-tunnel", q)
	if err != nil {
		return err
	}
	bc, err := ws.DialBinaryWithHeaders(ctx, tunnelURL, a.opts.TLSConfig, a.requestHeaders(), a.opts.DialTimeout)
	if err != nil {
		return err
	}
	yCfg := yamux.DefaultConfig()
	yCfg.LogOutput = io.Discard
	sess, err := yamux.Client(bc, yCfg)
	if err != nil {
		_ = bc.Close()
		return err
	}
	at := &activeNodeTunnel{
		leaseID: ticket.LeaseID,
		session: sess,
		conns:   map[net.Conn]struct{}{},
	}
	at.timer = time.AfterFunc(ttl, func() {
		a.HandleLeaseClose(ticket.LeaseID)
	})
	a.mu.Lock()
	if _, revokedNow := a.revoked[ticket.LeaseID]; revokedNow {
		a.mu.Unlock()
		at.closeAll()
		return errors.New("vnc lease revoked while connecting")
	}
	prev := a.tunnels[ticket.LeaseID]
	a.tunnels[ticket.LeaseID] = at
	a.mu.Unlock()
	if prev != nil {
		prev.closeAll()
	}
	go a.serveTunnel(at)
	return nil
}

func (a *VNCAgent) serveTunnel(at *activeNodeTunnel) {
	defer func() {
		a.mu.Lock()
		if a.tunnels[at.leaseID] == at {
			delete(a.tunnels, at.leaseID)
		}
		a.mu.Unlock()
		at.closeAll()
	}()
	for {
		stream, err := at.session.AcceptStream()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = stream.Close() }()
			localConn, err := net.DialTimeout("tcp", a.opts.VNCAddr, a.opts.DialTimeout)
			if err != nil {
				_, _ = fmt.Fprintf(a.opts.Stderr, "fleet vnc-agent: lease %s dial %s failed: %v\n", at.leaseID, a.opts.VNCAddr, err)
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

// HandleLeaseClose immediately terminates the named VNC tunnel and marks it revoked.
func (a *VNCAgent) HandleLeaseClose(leaseID string) {
	id := strings.TrimSpace(leaseID)
	if id == "" {
		return
	}
	a.mu.Lock()
	a.revoked[id] = struct{}{}
	at := a.tunnels[id]
	delete(a.tunnels, id)
	a.mu.Unlock()
	if at != nil {
		at.closeAll()
	}
}

// CloseAll terminates every active VNC tunnel on this node.
func (a *VNCAgent) CloseAll() {
	a.mu.Lock()
	list := make([]*activeNodeTunnel, 0, len(a.tunnels))
	for _, at := range a.tunnels {
		list = append(list, at)
	}
	clear(a.tunnels)
	a.mu.Unlock()
	for _, at := range list {
		at.closeAll()
	}
}
