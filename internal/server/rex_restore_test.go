package server

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

type captureNodeConn struct {
	mu     sync.Mutex
	frames []agents.NodeFrame
	ch     chan agents.NodeFrame
}

func newCaptureNodeConn() *captureNodeConn {
	return &captureNodeConn{ch: make(chan agents.NodeFrame, 16)}
}

func (c *captureNodeConn) WriteText(data []byte) error {
	var f agents.NodeFrame
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	c.mu.Lock()
	c.frames = append(c.frames, f)
	c.mu.Unlock()
	select {
	case c.ch <- f:
	default:
	}
	return nil
}

func (c *captureNodeConn) Close() error { return nil }

func dialMockRexTunnel(serverAddr, leaseID, body string) (*yamux.Session, error) {
	conn, err := net.DialTimeout("tcp", serverAddr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	var keyRaw [16]byte
	_, _ = rand.Read(keyRaw[:])
	wsKey := base64.StdEncoding.EncodeToString(keyRaw[:])
	_, _ = fmt.Fprintf(conn, "GET /v1/node/rex-tunnel?lease_id=%s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		leaseID, serverAddr, wsKey)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != ws.AcceptHash(wsKey) {
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected tunnel upgrade status=%d", resp.StatusCode)
	}
	yCfg := yamux.DefaultConfig()
	yCfg.LogOutput = io.Discard
	sess, err := yamux.Client(newWSBinaryConn(conn, br, false), yCfg)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	go func() {
		defer func() { _ = sess.Close() }()
		for {
			stream, sErr := sess.AcceptStream()
			if sErr != nil {
				return
			}
			go func() {
				defer func() { _ = stream.Close() }()
				req, rErr := http.ReadRequest(bufio.NewReader(stream))
				if rErr != nil {
					return
				}
				_ = req.Body.Close()
				_, _ = io.WriteString(stream, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: "+
					strconv.Itoa(len(body))+"\r\nConnection: close\r\n\r\n"+body)
			}()
		}
	}()
	return sess, nil
}

func TestRexRestoreAcrossHubRestartAndLazyReopen(t *testing.T) {
	dir := t.TempDir()
	fleet, err := core.Open(dir)
	if err != nil {
		t.Fatalf("core.Open: %v", err)
	}
	t.Cleanup(func() { _ = fleet.Close() })

	_, pub, err := auth.EnsureIdentityKey(dir)
	if err != nil {
		t.Fatalf("EnsureIdentityKey: %v", err)
	}
	for _, d := range []struct{ name, ip, kind, grp string }{
		{"laptop", "10.213.0.10", "mac", "workstation"},
		{"phone", "10.213.0.11", "mobile", "mobile-admin"},
		{"mini", "10.213.0.20", "mac", "workstation"},
	} {
		if err := fleet.Registry.Add(registry.AddParams{
			Name: d.name, IP: d.ip, Kind: d.kind, Grp: d.grp, Profile: "personal",
			Pubkey: "pk-" + d.name, Cert: "cert-" + d.name, Fingerprint: "fp-" + d.name, NotAfter: "2030-01-01T00:00:00+00:00",
		}); err != nil {
			t.Fatalf("add device %s: %v", d.name, err)
		}
	}

	now := time.Now().UTC().Truncate(time.Second)
	bearerTok := "restored-bearer-token-value"
	validExp := now.Add(30 * time.Minute).Format("2006-01-02T15:04:05+00:00")
	recentAct := now.Format("2006-01-02T15:04:05+00:00")
	staleAct := now.Add(-20 * time.Minute).Format("2006-01-02T15:04:05+00:00")
	pastExp := now.Add(-5 * time.Minute).Format("2006-01-02T15:04:05+00:00")

	leases := []registry.RexLease{
		{
			ID: "lease-bearer", CallerDevice: "laptop", CallerIP: "10.213.0.10", CallerSub: "u1",
			TargetDevice: "mini", AuthMode: rexAuthModeBearer, TokenHash: hashRexToken(bearerTok),
			TrustScore: 90, TrustTier: "high", CreatedAt: recentAct, ExpiresAt: validExp,
			IdleTimeoutSec: 600, LastActivityAt: recentAct,
		},
		{
			ID: "lease-mobile", CallerDevice: "phone", CallerIP: "10.213.0.11", CallerSub: "u1",
			TargetDevice: "mini", AuthMode: rexAuthModeIPBoundMobile,
			TrustScore: 85, TrustTier: "high", CreatedAt: recentAct, ExpiresAt: validExp,
			IdleTimeoutSec: 600, LastActivityAt: recentAct,
		},
		{
			ID: "lease-idle-expired", CallerDevice: "laptop", CallerIP: "10.213.0.10", CallerSub: "u1",
			TargetDevice: "mini", AuthMode: rexAuthModeBearer, TokenHash: hashRexToken("dead-idle"),
			TrustScore: 80, TrustTier: "medium", CreatedAt: staleAct, ExpiresAt: validExp,
			IdleTimeoutSec: 300, LastActivityAt: staleAct,
		},
		{
			ID: "lease-time-expired", CallerDevice: "laptop", CallerIP: "10.213.0.10", CallerSub: "u1",
			TargetDevice: "mini", AuthMode: rexAuthModeBearer, TokenHash: hashRexToken("dead-time"),
			TrustScore: 80, TrustTier: "medium", CreatedAt: staleAct, ExpiresAt: pastExp,
			IdleTimeoutSec: 600, LastActivityAt: recentAct,
		},
	}
	for _, l := range leases {
		if err := fleet.Registry.CreateRexLease(l); err != nil {
			t.Fatalf("CreateRexLease %s: %v", l.ID, err)
		}
	}

	// Simulate fleet serve restart by creating a brand new RexHub on the same DB.
	oldHub := NewRexHub(fleet)
	oldHub.Close()

	nodeConn := newCaptureNodeConn()
	fleet.Broker.Register("mini", nodeConn, agents.NodeHello{Device: "mini", PolicyOK: true})

	hub := NewRexHub(fleet)
	t.Cleanup(hub.Close)
	hub.tunnelAcceptTimeout = 3 * time.Second

	// Active leases must be restored; expired and idle-expired must be revoked in DB.
	hub.mu.Lock()
	gotCount := len(hub.leases)
	_, hasBearer := hub.leases["lease-bearer"]
	_, hasMobile := hub.leases["lease-mobile"]
	hub.mu.Unlock()
	if gotCount != 2 || !hasBearer || !hasMobile {
		t.Fatalf("expected 2 active restored leases (bearer+mobile), got count=%d bearer=%v mobile=%v", gotCount, hasBearer, hasMobile)
	}
	if idleRow, _ := fleet.Registry.GetRexLease("lease-idle-expired"); idleRow == nil || idleRow.RevokedAt == nil || *idleRow.RevokedReason != "idle_timeout" {
		t.Fatalf("expected lease-idle-expired revoked with idle_timeout, got %+v", idleRow)
	}
	hub.mu.Lock()
	_, hasTimeExpired := hub.leases["lease-time-expired"]
	hub.mu.Unlock()
	if hasTimeExpired {
		t.Fatal("expected lease-time-expired excluded from restored in-memory leases")
	}
	if activeAfter, aErr := fleet.Registry.ListActiveRexLeases(time.Now().UTC().Format("2006-01-02T15:04:05+00:00")); aErr != nil {
		t.Fatalf("ListActiveRexLeases: %v", aErr)
	} else {
		for _, r := range activeAfter {
			if r.ID == "lease-time-expired" {
				t.Fatal("expected lease-time-expired excluded from ListActiveRexLeases")
			}
		}
	}

	// Expect freshly signed rex_lease_open frames sent immediately for online target node.
	seenOpens := map[string]agents.RexLeaseOpenFrame{}
	deadline := time.After(3 * time.Second)
	for len(seenOpens) < 2 {
		select {
		case fr := <-nodeConn.ch:
			if fr.Type == "rex_lease_open" && fr.RexLeaseOpen != nil {
				if _, vErr := auth.VerifyRexTicket(pub, fr.RexLeaseOpen.Ticket, "mini", time.Now().UTC()); vErr != nil {
					t.Fatalf("invalid re-signed ticket for %s: %v", fr.RexLeaseOpen.LeaseID, vErr)
				}
				seenOpens[fr.RexLeaseOpen.LeaseID] = *fr.RexLeaseOpen
			}
		case <-deadline:
			t.Fatalf("timed out waiting for rex_lease_open frames, got %v", seenOpens)
		}
	}

	// Start HTTP test server routing /v1/node/rex-tunnel to hub.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/node/rex-tunnel", func(w http.ResponseWriter, r *http.Request) {
		mini, _ := fleet.Registry.Get("mini")
		if err := handleNodeRexTunnel(hub)(w, r, mini); err != nil {
			handleError(w, r, err, true)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	// Connect mock tunnels for both restored leases.
	sessBearer, err := dialMockRexTunnel(addr, "lease-bearer", "bearer-ok")
	if err != nil {
		t.Fatalf("dial bearer tunnel: %v", err)
	}
	defer func() { _ = sessBearer.Close() }()
	sessMobile, err := dialMockRexTunnel(addr, "lease-mobile", "mobile-ok")
	if err != nil {
		t.Fatalf("dial mobile tunnel: %v", err)
	}
	defer func() { _ = sessMobile.Close() }()

	// Verify both restored leases proxy traffic.
	recBearer := httptest.NewRecorder()
	reqBearer := httptest.NewRequest(http.MethodGet, "http://rex-mini.fleet.test/ping", nil)
	reqBearer.Header.Set("Authorization", "Bearer "+bearerTok)
	hub.HandleRexHost(recBearer, reqBearer, "10.213.0.10", "mini")
	if recBearer.Code != http.StatusOK || recBearer.Body.String() != "bearer-ok" {
		t.Fatalf("bearer proxy failed: code=%d body=%q", recBearer.Code, recBearer.Body.String())
	}

	recMobile := httptest.NewRecorder()
	reqMobile := httptest.NewRequest(http.MethodGet, "http://rex-mini.fleet.test/ping", nil)
	hub.HandleRexHost(recMobile, reqMobile, "10.213.0.11", "mini")
	if recMobile.Code != http.StatusOK || recMobile.Body.String() != "mobile-ok" {
		t.Fatalf("mobile proxy failed: code=%d body=%q", recMobile.Code, recMobile.Body.String())
	}

	// Simulate tunnel drop and verify openTargetStream lazily triggers rex_lease_open after cooldown.
	hub.mu.Lock()
	activeBearer := hub.leases["lease-bearer"]
	hub.mu.Unlock()
	activeBearer.mu.Lock()
	activeBearer.lastReopenSent = time.Time{}
	activeBearer.mu.Unlock()
	_ = sessBearer.Close()

	// Wait for handleNodeRexTunnel to clear activeBearer.session.
	waitClear := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitClear) {
		activeBearer.mu.Lock()
		cleared := activeBearer.session == nil
		activeBearer.mu.Unlock()
		if cleared {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Answer the lazy rex_lease_open asynchronously when openTargetStream triggers it.
	reopenDone := make(chan struct{}, 1)
	go func() {
		select {
		case fr := <-nodeConn.ch:
			if fr.Type == "rex_lease_open" && fr.RexLeaseOpen != nil && fr.RexLeaseOpen.LeaseID == "lease-bearer" {
				if s2, dErr := dialMockRexTunnel(addr, "lease-bearer", "reopened-ok"); dErr == nil {
					t.Cleanup(func() { _ = s2.Close() })
				}
				reopenDone <- struct{}{}
			}
		case <-time.After(3 * time.Second):
		}
	}()

	recReopen := httptest.NewRecorder()
	reqReopen := httptest.NewRequest(http.MethodGet, "http://rex-mini.fleet.test/ping", nil)
	reqReopen.Header.Set("Authorization", "Bearer "+bearerTok)
	hub.HandleRexHost(recReopen, reqReopen, "10.213.0.10", "mini")
	if recReopen.Code != http.StatusOK || recReopen.Body.String() != "reopened-ok" {
		t.Fatalf("lazy reopen proxy failed: code=%d body=%q", recReopen.Code, recReopen.Body.String())
	}
	<-reopenDone

	// RevokeAll must terminate restored leases in both memory and SQLite.
	if n := hub.RevokeAll("test_lockdown"); n < 2 {
		t.Fatalf("expected RevokeAll >= 2, got %d", n)
	}
	remaining, err := fleet.Registry.ListActiveRexLeases(time.Now().UTC().Format("2006-01-02T15:04:05+00:00"))
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected 0 active DB leases after RevokeAll, got %v err=%v", remaining, err)
	}
}
