package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

const (
	defaultMaxSessions          = 2048
	defaultIdleTimeout          = 3 * time.Minute
	defaultUnrepliedIdleTimeout = 15 * time.Second
	defaultReapInterval         = 15 * time.Second
	defaultHandshakePoll        = 2 * time.Second
	defaultHandshakeWarn        = 20 * time.Second
	slowHandshakePoll           = 30 * time.Second
	maxUDPPacketBytes           = 65535
	warnThrottleInterval        = 30 * time.Second
	tunnelReplyWriteTimout      = 5 * time.Second
)

type forwarderOpts struct {
	maxSessions          int
	idleTimeout          time.Duration
	unrepliedIdleTimeout time.Duration
	reapInterval         time.Duration
}

func defaultForwarderOpts() forwarderOpts {
	return forwarderOpts{
		maxSessions:          defaultMaxSessions,
		idleTimeout:          defaultIdleTimeout,
		unrepliedIdleTimeout: defaultUnrepliedIdleTimeout,
		reapInterval:         defaultReapInterval,
	}
}

// BuildIPCConfig formats the WireGuard UAPI configuration string for dev.IpcSet.
func BuildIPCConfig(cfg Config, resolvedEndpoint netip.AddrPort) (string, error) {
	cfg = NormalizeConfig(cfg)
	privHex, err := Base64KeyToHex(cfg.ClientPrivateKey)
	if err != nil {
		return "", fmt.Errorf("client_private_key: %w", err)
	}
	pubHex, err := Base64KeyToHex(cfg.ServerPublicKey)
	if err != nil {
		return "", fmt.Errorf("server_public_key: %w", err)
	}
	if !resolvedEndpoint.IsValid() {
		return "", fmt.Errorf("invalid resolved endpoint %v", resolvedEndpoint)
	}
	resolvedEndpoint = netip.AddrPortFrom(resolvedEndpoint.Addr().Unmap(), resolvedEndpoint.Port())
	var b strings.Builder
	fmt.Fprintf(&b, "private_key=%s\n", privHex)
	fmt.Fprintf(&b, "public_key=%s\n", pubHex)
	fmt.Fprintf(&b, "endpoint=%s\n", resolvedEndpoint.String())
	fmt.Fprintf(&b, "allowed_ip=%s/32\n", cfg.TunnelServerIP)
	fmt.Fprintf(&b, "persistent_keepalive_interval=%d\n", cfg.KeepaliveSeconds)
	return b.String(), nil
}

// Run establishes an outbound userspace WireGuard tunnel to cfg.Endpoint and forwards
// UDP packets received inside the tunnel on TunnelClientIP:TunnelPort to cfg.LocalTarget.
func Run(ctx context.Context, cfg Config, logf func(string, ...any)) error {
	return runWithReady(ctx, cfg, logf, nil)
}

func runWithReady(ctx context.Context, cfg Config, logf func(string, ...any), ready chan<- struct{}) error {
	cfg = NormalizeConfig(cfg)
	if err := ValidateConfig(cfg); err != nil {
		return err
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	udpEndpoint, err := net.ResolveUDPAddr("udp4", cfg.Endpoint)
	if err != nil {
		return fmt.Errorf("resolve WireGuard endpoint %q: %w", cfg.Endpoint, err)
	}
	ap := udpEndpoint.AddrPort()
	endpointAP := netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	ipc, err := BuildIPCConfig(cfg, endpointAP)
	if err != nil {
		return err
	}

	clientAddr, err := netip.ParseAddr(cfg.TunnelClientIP)
	if err != nil {
		return fmt.Errorf("parse tunnel_client_ip %q: %w", cfg.TunnelClientIP, err)
	}

	tunDev, tnet, err := netstack.CreateNetTUN([]netip.Addr{clientAddr}, nil, cfg.MTU)
	if err != nil {
		return fmt.Errorf("create userspace WireGuard netstack: %w", err)
	}
	wgLogger := &device.Logger{
		Verbosef: func(string, ...any) {},
		Errorf: func(format string, args ...any) {
			logf("wireguard: "+format, args...)
		},
	}
	dev := device.NewDevice(tunDev, conn.NewDefaultBind(), wgLogger)
	if err := dev.IpcSet(ipc); err != nil {
		dev.Close()
		return fmt.Errorf("configure WireGuard device: %w", err)
	}

	listenAP := netip.AddrPortFrom(clientAddr, uint16(cfg.TunnelPort))
	tunnelConn, err := tnet.ListenUDPAddrPort(listenAP)
	if err != nil {
		dev.Close()
		return fmt.Errorf("listen inside WireGuard tunnel (%s): %w", listenAP, err)
	}
	defer func() { _ = tunnelConn.Close() }()

	if err := dev.Up(); err != nil {
		dev.Close()
		return fmt.Errorf("start WireGuard device: %w", err)
	}
	defer dev.Close()

	monCtx, stopMon := context.WithCancel(ctx)
	var monWG sync.WaitGroup
	monWG.Go(func() {
		monitorWireGuardHandshake(monCtx, dev, endpointAP.String(), defaultHandshakeWarn, defaultHandshakePoll, logf)
	})
	defer func() {
		stopMon()
		monWG.Wait()
	}()

	if ready != nil {
		close(ready)
	}
	logf("proxy: WireGuard tunnel up (%s -> %s), forwarding %s -> %s",
		cfg.TunnelClientIP, endpointAP, listenAP, cfg.LocalTarget)

	return runUDPForwarder(ctx, tunnelConn, cfg.LocalTarget, defaultForwarderOpts(), logf)
}

func parseLastHandshakeSec(ipc string) int64 {
	for line := range strings.SplitSeq(ipc, "\n") {
		if after, ok := strings.CutPrefix(strings.TrimSpace(line), "last_handshake_time_sec="); ok {
			secs, err := strconv.ParseInt(strings.TrimSpace(after), 10, 64)
			if err == nil && secs > 0 {
				return secs
			}
		}
	}
	return 0
}

func monitorWireGuardHandshake(ctx context.Context, dev *device.Device, endpoint string, warnAfter, pollInterval time.Duration, logf func(string, ...any)) {
	if logf == nil || dev == nil {
		return
	}
	if pollInterval <= 0 {
		pollInterval = defaultHandshakePoll
	}
	started := time.Now()
	warned := false
	timer := time.NewTimer(pollInterval)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		ipc, err := dev.IpcGet()
		if err == nil && parseLastHandshakeSec(ipc) > 0 {
			logf("proxy: WireGuard handshake established with %s", endpoint)
			return
		}
		nextPoll := pollInterval
		if !warned && warnAfter > 0 && time.Since(started) >= warnAfter {
			warned = true
			logf("proxy: warning: no WireGuard handshake with %s after %s (check Lightsail firewall/UserData or peer keys)", endpoint, warnAfter)
		}
		if warned {
			nextPoll = slowHandshakePoll
		}
		timer.Reset(nextPoll)
	}
}

type udpSession struct {
	key       string
	remote    net.Addr
	localConn *net.UDPConn
	lastSeen  atomic.Int64
	replied   atomic.Bool
}

type udpForwarder struct {
	tunnelConn net.PacketConn
	targetAddr *net.UDPAddr
	opts       forwarderOpts
	logf       func(string, ...any)

	mu       sync.Mutex
	closed   bool
	sessions map[string]*udpSession
	wg       sync.WaitGroup
	lastWarn atomic.Int64
}

func (f *udpForwarder) warnThrottled(format string, args ...any) {
	now := time.Now().UnixNano()
	prev := f.lastWarn.Load()
	if now-prev >= int64(warnThrottleInterval) && f.lastWarn.CompareAndSwap(prev, now) {
		f.logf(format, args...)
	}
}

func (f *udpForwarder) getOrCreateSession(remote net.Addr) (*udpSession, error) {
	key := remote.String()
	now := time.Now().UnixNano()

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil, net.ErrClosed
	}
	if sess, ok := f.sessions[key]; ok {
		sess.lastSeen.Store(now)
		return sess, nil
	}
	if len(f.sessions) >= f.opts.maxSessions {
		f.evictOldestLocked()
	}

	localConn, err := net.DialUDP("udp4", nil, f.targetAddr)
	if err != nil {
		return nil, err
	}
	sess := &udpSession{
		key:       key,
		remote:    remote,
		localConn: localConn,
	}
	sess.lastSeen.Store(now)
	f.sessions[key] = sess

	f.wg.Go(func() {
		f.pumpReplies(sess)
	})
	return sess, nil
}

func (f *udpForwarder) evictOldestLocked() {
	var oldestUnrepliedKey string
	var oldestUnreplied *udpSession
	var oldestUnrepliedTS int64
	var oldestKey string
	var oldestSess *udpSession
	var oldestTS int64
	for k, s := range f.sessions {
		ts := s.lastSeen.Load()
		if oldestSess == nil || ts < oldestTS {
			oldestKey = k
			oldestSess = s
			oldestTS = ts
		}
		if !s.replied.Load() && (oldestUnreplied == nil || ts < oldestUnrepliedTS) {
			oldestUnrepliedKey = k
			oldestUnreplied = s
			oldestUnrepliedTS = ts
		}
	}
	evictKey, evictSess := oldestKey, oldestSess
	if oldestUnreplied != nil {
		evictKey, evictSess = oldestUnrepliedKey, oldestUnreplied
	}
	if evictSess != nil {
		delete(f.sessions, evictKey)
		_ = evictSess.localConn.Close()
		f.warnThrottled("proxy: evicted idle session %s (cap=%d, replied=%t)", evictKey, f.opts.maxSessions, evictSess.replied.Load())
	}
}

func (f *udpForwarder) pumpReplies(sess *udpSession) {
	buf := make([]byte, maxUDPPacketBytes)
	defer func() {
		f.mu.Lock()
		if cur, ok := f.sessions[sess.key]; ok && cur == sess {
			delete(f.sessions, sess.key)
		}
		f.mu.Unlock()
		_ = sess.localConn.Close()
	}()

	for {
		n, err := sess.localConn.Read(buf)
		if err != nil {
			return
		}
		sess.replied.Store(true)
		sess.lastSeen.Store(time.Now().UnixNano())
		_ = f.tunnelConn.SetWriteDeadline(time.Now().Add(tunnelReplyWriteTimout))
		if _, wErr := f.tunnelConn.WriteTo(buf[:n], sess.remote); wErr != nil {
			if errors.Is(wErr, net.ErrClosed) {
				return
			}
			f.warnThrottled("proxy: tunnel write to %s: %v", sess.key, wErr)
		}
	}
}

func (f *udpForwarder) reapIdleOnce(now time.Time) {
	verifiedCutoff := now.Add(-f.opts.idleTimeout).UnixNano()
	unrepliedCutoff := now.Add(-f.opts.unrepliedIdleTimeout).UnixNano()
	var expired []*udpSession

	f.mu.Lock()
	for k, s := range f.sessions {
		cutoff := unrepliedCutoff
		if s.replied.Load() {
			cutoff = verifiedCutoff
		}
		if s.lastSeen.Load() < cutoff {
			delete(f.sessions, k)
			expired = append(expired, s)
		}
	}
	f.mu.Unlock()

	for _, s := range expired {
		_ = s.localConn.Close()
	}
}

func (f *udpForwarder) closeAll() {
	f.mu.Lock()
	f.closed = true
	all := make([]*udpSession, 0, len(f.sessions))
	for k, s := range f.sessions {
		delete(f.sessions, k)
		all = append(all, s)
	}
	f.mu.Unlock()

	for _, s := range all {
		_ = s.localConn.Close()
	}
}

func runUDPForwarder(ctx context.Context, tunnelConn net.PacketConn, localTarget string, opts forwarderOpts, logf func(string, ...any)) error {
	if opts.maxSessions <= 0 {
		opts.maxSessions = defaultMaxSessions
	}
	if opts.idleTimeout <= 0 {
		opts.idleTimeout = defaultIdleTimeout
	}
	if opts.unrepliedIdleTimeout <= 0 {
		opts.unrepliedIdleTimeout = defaultUnrepliedIdleTimeout
	}
	if opts.reapInterval <= 0 {
		opts.reapInterval = defaultReapInterval
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	targetAddr, err := net.ResolveUDPAddr("udp4", localTarget)
	if err != nil {
		return fmt.Errorf("resolve local_target %q: %w", localTarget, err)
	}

	fwd := &udpForwarder{
		tunnelConn: tunnelConn,
		targetAddr: targetAddr,
		opts:       opts,
		logf:       logf,
		sessions:   make(map[string]*udpSession),
	}

	stopAfter := context.AfterFunc(ctx, func() {
		_ = tunnelConn.Close()
	})
	defer stopAfter()

	reapCtx, stopReap := context.WithCancel(ctx)
	fwd.wg.Go(func() {
		ticker := time.NewTicker(opts.reapInterval)
		defer ticker.Stop()
		for {
			select {
			case <-reapCtx.Done():
				return
			case now := <-ticker.C:
				fwd.reapIdleOnce(now)
			}
		}
	})

	buf := make([]byte, maxUDPPacketBytes)
	var readErr error
	for {
		n, remote, err := tunnelConn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				readErr = err
			}
			break
		}
		if n == 0 || remote == nil {
			continue
		}
		sess, err := fwd.getOrCreateSession(remote)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				fwd.warnThrottled("proxy: dial %s for %s: %v", localTarget, remote, err)
			}
			continue
		}
		if _, err := sess.localConn.Write(buf[:n]); err != nil {
			fwd.warnThrottled("proxy: write %s for %s: %v", localTarget, sess.key, err)
		}
	}

	stopReap()
	fwd.closeAll()
	fwd.wg.Wait()
	return readErr
}
