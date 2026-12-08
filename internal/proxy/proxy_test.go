package proxy

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

func TestKeypairConfigRoundtripAndValidation(t *testing.T) {
	priv, pub, err := GenerateKeypair()
	if err != nil {
		t.Fatalf("GenerateKeypair: %v", err)
	}
	derived, err := PublicKeyFromPrivate(priv)
	if err != nil || derived != pub {
		t.Fatalf("PublicKeyFromPrivate mismatch: got %q err=%v, want %q", derived, err, pub)
	}
	if hx, err := Base64KeyToHex(pub); err != nil || len(hx) != 64 {
		t.Fatalf("Base64KeyToHex: len=%d err=%v", len(hx), err)
	}
	ipcCfg, err := BuildIPCConfig(Config{
		ClientPrivateKey: priv,
		ServerPublicKey:  pub,
	}, netip.MustParseAddrPort("[::ffff:203.0.113.10]:51820"))
	if err != nil || !bytes.Contains([]byte(ipcCfg), []byte("endpoint=203.0.113.10:51820\n")) {
		t.Fatalf("expected IPv4-unmapped endpoint in IPC config, got %q err=%v", ipcCfg, err)
	}

	_, srvPub, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "nested", "proxy.json")
	cfg := Config{
		Enabled:          true,
		AWSRegion:        "us-east-1",
		PublicHost:       "LIGHTHOUSE.EXAMPLE.COM.",
		Endpoint:         "203.0.113.10:51820",
		ServerPublicKey:  srvPub,
		ClientPrivateKey: priv,
		ClientPublicKey:  pub,
	}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("ValidateConfig: %v", err)
	}
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	fi, err := os.Stat(cfgPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %v err=%v", fi.Mode().Perm(), err)
	}
	loaded, err := LoadConfig(cfgPath)
	if err != nil || loaded == nil {
		t.Fatalf("LoadConfig: %v (%+v)", err, loaded)
	}
	if loaded.PublicHost != "lighthouse.example.com" || loaded.TunnelClientIP != DefaultTunnelClientIP || loaded.LocalTarget != "127.0.0.1:443" {
		t.Fatalf("unexpected normalized config: %+v", loaded)
	}
	view := loaded.Redact()
	if !view.HasPrivateKey || view.ClientPublicKey != pub {
		t.Fatalf("unexpected redacted view: %+v", view)
	}

	bad := cfg
	bad.ServerPublicKey = "not-base64"
	if err := ValidateConfig(bad); err == nil {
		t.Fatal("expected error for invalid server_public_key")
	}
	bad = cfg
	bad.Endpoint = "missing-port"
	if err := ValidateConfig(bad); err == nil {
		t.Fatal("expected error for invalid endpoint")
	}
	if missing, err := LoadConfig(filepath.Join(t.TempDir(), "missing.json")); err != nil || missing != nil {
		t.Fatalf("expected nil, nil for missing config, got %+v err=%v", missing, err)
	}
}

func startLocalEchoUDP(t *testing.T) (string, func() []string) {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })

	var mu sync.Mutex
	var seenAddrs []string
	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			mu.Lock()
			seenAddrs = append(seenAddrs, addr.String())
			mu.Unlock()
			_, _ = pc.WriteTo(append([]byte("echo:"), buf[:n]...), addr)
		}
	}()
	return pc.LocalAddr().String(), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seenAddrs...)
	}
}

func TestUDPForwarderMultiplexingIdleReapAndCap(t *testing.T) {
	targetAddr, seenAddrs := startLocalEchoUDP(t)

	tunnelPC, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tunnelPC.Close() }()

	peer1, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer1.Close() }()

	peer2, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer2.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- runUDPForwarder(ctx, tunnelPC, targetAddr, forwarderOpts{
			maxSessions:  1,
			idleTimeout:  60 * time.Millisecond,
			reapInterval: 15 * time.Millisecond,
		}, nil)
	}()

	// Peer 1 sends and receives its own reply.
	if _, err := peer1.WriteTo([]byte("one"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 128)
	_ = peer1.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := peer1.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "echo:one" {
		t.Fatalf("peer1 reply: got %q err=%v", buf[:n], err)
	}

	// Peer 2 sends with maxSessions=1 -> evicts peer 1 and uses a distinct local UDP source port.
	if _, err := peer2.WriteTo([]byte("two"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = peer2.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err = peer2.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "echo:two" {
		t.Fatalf("peer2 reply: got %q err=%v", buf[:n], err)
	}

	addrs := seenAddrs()
	if len(addrs) != 2 || addrs[0] == addrs[1] {
		t.Fatalf("expected 2 distinct local UDP source ports, got %v", addrs)
	}

	// Wait past idleTimeout + reapInterval so peer2 is reaped, then confirm peer1 can send again.
	time.Sleep(110 * time.Millisecond)
	if _, err := peer1.WriteTo([]byte("again"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = peer1.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err = peer1.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "echo:again" {
		t.Fatalf("peer1 after reap: got %q err=%v", buf[:n], err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runUDPForwarder returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarder shutdown")
	}
}

func TestRunEndToEndUserspaceWireGuardTunnel(t *testing.T) {
	srvPriv, srvPub, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	cliPriv, cliPub, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	srvPrivHex, err := Base64KeyToHex(srvPriv)
	if err != nil {
		t.Fatal(err)
	}
	cliPubHex, err := Base64KeyToHex(cliPub)
	if err != nil {
		t.Fatal(err)
	}

	var logMu sync.Mutex
	var logs []string
	appendLog := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	dumpLogs := func() string {
		logMu.Lock()
		defer logMu.Unlock()
		return fmt.Sprintf("%v", logs)
	}

	// Spin up an in-memory WireGuard server peer (10.99.0.1) on an ephemeral UDP port.
	srvAddr := netip.MustParseAddr("10.99.0.1")
	srvTun, srvNet, err := netstack.CreateNetTUN([]netip.Addr{srvAddr}, nil, DefaultMTU)
	if err != nil {
		t.Fatalf("server CreateNetTUN: %v", err)
	}
	srvDev := device.NewDevice(srvTun, conn.NewDefaultBind(), &device.Logger{
		Verbosef: func(string, ...any) {},
		Errorf:   func(format string, args ...any) { appendLog("srv: "+format, args...) },
	})
	defer srvDev.Close()

	srvIPC := fmt.Sprintf("private_key=%s\nlisten_port=0\npublic_key=%s\nallowed_ip=10.99.0.2/32\n", srvPrivHex, cliPubHex)
	if err := srvDev.IpcSet(srvIPC); err != nil {
		t.Fatalf("server IpcSet: %v", err)
	}
	if err := srvDev.Up(); err != nil {
		t.Fatalf("server Up: %v", err)
	}
	ipcState, err := srvDev.IpcGet()
	if err != nil {
		t.Fatalf("server IpcGet: %v", err)
	}
	var srvListenPort string
	for line := range bytes.SplitSeq([]byte(ipcState), []byte("\n")) {
		if after, ok := bytes.CutPrefix(line, []byte("listen_port=")); ok {
			srvListenPort = string(bytes.TrimSpace(after))
			break
		}
	}
	if srvListenPort == "" || srvListenPort == "0" {
		t.Fatalf("failed to read ephemeral WireGuard server listen_port from:\n%s", ipcState)
	}

	echoTarget, _ := startLocalEchoUDP(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	cfg := Config{
		Enabled:          true,
		Endpoint:         "127.0.0.1:" + srvListenPort,
		ServerPublicKey:  srvPub,
		ClientPrivateKey: cliPriv,
		ClientPublicKey:  cliPub,
		TunnelClientIP:   DefaultTunnelClientIP,
		TunnelServerIP:   DefaultTunnelServerIP,
		TunnelPort:       4430,
		LocalTarget:      echoTarget,
		KeepaliveSeconds: 1,
		MTU:              DefaultMTU,
	}

	ready := make(chan struct{})
	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- runWithReady(ctx, cfg, appendLog, ready)
	}()

	select {
	case <-ready:
	case err := <-runErrCh:
		t.Fatalf("Run exited early: %v (logs=%s)", err, dumpLogs())
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for Run readiness (logs=%s)", dumpLogs())
	}

	// Dial the forwarded Nebula port on 10.99.0.2 from inside the server's WireGuard netstack.
	udpConn, err := srvNet.DialUDPAddrPort(
		netip.AddrPortFrom(srvAddr, 0),
		netip.MustParseAddrPort("10.99.0.2:4430"),
	)
	if err != nil {
		t.Fatalf("srvNet.DialUDPAddrPort: %v", err)
	}
	defer func() { _ = udpConn.Close() }()

	var gotReply []byte
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := udpConn.Write([]byte("nebula-ping")); err != nil {
			t.Fatalf("tunnel Write: %v", err)
		}
		_ = udpConn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		buf := make([]byte, 128)
		n, err := udpConn.Read(buf)
		if err == nil {
			gotReply = buf[:n]
			break
		}
	}
	if string(gotReply) != "echo:nebula-ping" {
		t.Fatalf("expected echo:nebula-ping over WireGuard tunnel, got %q (logs=%s)", gotReply, dumpLogs())
	}

	// Handshake monitor polls every 2s and logs once last_handshake_time_sec > 0.
	monDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(monDeadline) {
		if strings.Contains(dumpLogs(), "WireGuard handshake established") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(dumpLogs(), "WireGuard handshake established") {
		t.Fatalf("expected handshake established log, got logs=%s", dumpLogs())
	}

	cancel()
	select {
	case err := <-runErrCh:
		if err != nil {
			t.Fatalf("Run returned error on shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Run shutdown")
	}
}

func TestForwarderEvictsUnrepliedBeforeVerifiedSession(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })

	var mu sync.Mutex
	var verifiedPorts []string
	silentSeen := make(chan struct{}, 4)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			msg := string(buf[:n])
			if msg == "silent" {
				select {
				case silentSeen <- struct{}{}:
				default:
				}
				continue
			}
			mu.Lock()
			verifiedPorts = append(verifiedPorts, addr.String())
			mu.Unlock()
			_, _ = pc.WriteTo([]byte("ok:"+msg), addr)
		}
	}()

	tunnelPC, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tunnelPC.Close() }()

	verifiedPeer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = verifiedPeer.Close() }()

	unrepliedPeer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unrepliedPeer.Close() }()

	thirdPeer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = thirdPeer.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- runUDPForwarder(ctx, tunnelPC, pc.LocalAddr().String(), forwarderOpts{
			maxSessions:  2,
			idleTimeout:  30 * time.Second,
			reapInterval: 5 * time.Second,
		}, nil)
	}()

	buf := make([]byte, 128)
	// Session 1: verified (receives reply).
	if _, err := verifiedPeer.WriteTo([]byte("v1"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = verifiedPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _, err := verifiedPeer.ReadFrom(buf); err != nil || string(buf[:n]) != "ok:v1" {
		t.Fatalf("verifiedPeer first reply: got %q err=%v", buf[:n], err)
	}

	// Session 2: unreplied (spoofed/dropped flood traffic, newer than session 1).
	if _, err := unrepliedPeer.WriteTo([]byte("silent"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-silentSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for silent packet")
	}

	// Session 3 forces eviction at maxSessions=2: must evict unrepliedPeer, not older verifiedPeer.
	if _, err := thirdPeer.WriteTo([]byte("v3"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = thirdPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _, err := thirdPeer.ReadFrom(buf); err != nil || string(buf[:n]) != "ok:v3" {
		t.Fatalf("thirdPeer reply: got %q err=%v", buf[:n], err)
	}

	// Verified peer sends again: same local UDP source port proves its session was preserved.
	if _, err := verifiedPeer.WriteTo([]byte("v2"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = verifiedPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _, err := verifiedPeer.ReadFrom(buf); err != nil || string(buf[:n]) != "ok:v2" {
		t.Fatalf("verifiedPeer second reply: got %q err=%v", buf[:n], err)
	}

	mu.Lock()
	ports := append([]string(nil), verifiedPorts...)
	mu.Unlock()
	if len(ports) != 3 || ports[0] != ports[2] {
		t.Fatalf("expected verifiedPeer to retain same local UDP port across eviction of unrepliedPeer, got %v", ports)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runUDPForwarder returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarder shutdown")
	}
}

func TestParseLastHandshakeSec(t *testing.T) {
	if got := parseLastHandshakeSec(""); got != 0 {
		t.Fatalf("empty ipc: got %d, want 0", got)
	}
	if got := parseLastHandshakeSec("public_key=abc\nlast_handshake_time_sec=0\n"); got != 0 {
		t.Fatalf("zero handshake: got %d, want 0", got)
	}
	if got := parseLastHandshakeSec("public_key=abc\nlast_handshake_time_sec=1733611100\nlast_handshake_time_nsec=42\n"); got != 1733611100 {
		t.Fatalf("non-zero handshake: got %d, want 1733611100", got)
	}
}

func TestForwarderReapsUnrepliedFasterThanVerified(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })

	var mu sync.Mutex
	var ports []string
	silentSeen := make(chan struct{}, 4)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			msg := string(buf[:n])
			mu.Lock()
			ports = append(ports, msg+"@"+addr.String())
			mu.Unlock()
			if msg == "silent" {
				select {
				case silentSeen <- struct{}{}:
				default:
				}
				continue
			}
			_, _ = pc.WriteTo([]byte("ok:"+msg), addr)
		}
	}()

	tunnelPC, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tunnelPC.Close() }()

	verifiedPeer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = verifiedPeer.Close() }()

	unrepliedPeer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unrepliedPeer.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- runUDPForwarder(ctx, tunnelPC, pc.LocalAddr().String(), forwarderOpts{
			maxSessions:          4,
			idleTimeout:          500 * time.Millisecond,
			unrepliedIdleTimeout: 40 * time.Millisecond,
			reapInterval:         15 * time.Millisecond,
		}, nil)
	}()

	buf := make([]byte, 128)
	if _, err := verifiedPeer.WriteTo([]byte("v1"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = verifiedPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _, err := verifiedPeer.ReadFrom(buf); err != nil || string(buf[:n]) != "ok:v1" {
		t.Fatalf("verifiedPeer first reply: got %q err=%v", buf[:n], err)
	}

	if _, err := unrepliedPeer.WriteTo([]byte("silent"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-silentSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for silent packet")
	}

	// Past unrepliedIdleTimeout + reapInterval (100ms > 40ms), but well under idleTimeout (500ms).
	time.Sleep(100 * time.Millisecond)

	if _, err := verifiedPeer.WriteTo([]byte("v2"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = verifiedPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _, err := verifiedPeer.ReadFrom(buf); err != nil || string(buf[:n]) != "ok:v2" {
		t.Fatalf("verifiedPeer second reply: got %q err=%v", buf[:n], err)
	}
	if _, err := unrepliedPeer.WriteTo([]byte("u2"), tunnelPC.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = unrepliedPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _, err := unrepliedPeer.ReadFrom(buf); err != nil || string(buf[:n]) != "ok:u2" {
		t.Fatalf("unrepliedPeer second reply: got %q err=%v", buf[:n], err)
	}

	mu.Lock()
	gotPorts := append([]string(nil), ports...)
	mu.Unlock()
	byMsg := make(map[string]string)
	for _, entry := range gotPorts {
		msg, addr, _ := strings.Cut(entry, "@")
		byMsg[msg] = addr
	}
	if byMsg["v1"] == "" || byMsg["v1"] != byMsg["v2"] {
		t.Fatalf("expected verifiedPeer to keep same local UDP port, got %v", byMsg)
	}
	if byMsg["silent"] == "" || byMsg["u2"] == "" || byMsg["silent"] == byMsg["u2"] {
		t.Fatalf("expected unrepliedPeer to be reaped and re-dial a new port, got %v", byMsg)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runUDPForwarder returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarder shutdown")
	}
}
