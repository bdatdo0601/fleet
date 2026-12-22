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
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func dialTestVNCTunnel(t *testing.T, serverAddr, leaseID, peerIP, vncAddr string) (*yamux.Session, func()) {
	t.Helper()
	wsURL := "ws://" + serverAddr + "/v1/node/rex-tunnel?lease_id=" + leaseID
	bc, err := ws.DialBinaryWithHeaders(t.Context(), wsURL, nil, map[string]string{
		tlsdns.HeaderClientIP:  peerIP,
		tlsdns.HeaderEdgeToken: "test-edge-tok",
	}, 5*time.Second)
	if err != nil {
		t.Fatalf("dial vnc tunnel: %v", err)
	}
	yCfg := yamux.DefaultConfig()
	yCfg.LogOutput = io.Discard
	sess, err := yamux.Client(bc, yCfg)
	if err != nil {
		_ = bc.Close()
		t.Fatalf("yamux client: %v", err)
	}
	go func() {
		for {
			stream, aErr := sess.AcceptStream()
			if aErr != nil {
				return
			}
			go func() {
				defer func() { _ = stream.Close() }()
				local, dErr := net.DialTimeout("tcp", vncAddr, 3*time.Second)
				if dErr != nil {
					return
				}
				defer func() { _ = local.Close() }()
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(local, stream); done <- struct{}{} }()
				go func() { _, _ = io.Copy(stream, local); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	return sess, func() { _ = sess.Close() }
}

func startMockVNCServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.WriteString(c, "RFB 003.008\n")
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestVNCLeasedTunnelIsolationAndRevoke(t *testing.T) {
	fleet, hub, ts, _ := setupRexTestFleet(t)
	serverAddr := strings.TrimPrefix(ts.URL, "http://")
	vncAddr := startMockVNCServer(t)

	priv, _, err := auth.EnsureIdentityKey(fleet.Root)
	if err != nil {
		t.Fatal(err)
	}
	cliTok, _, err := auth.SignCLISessionToken(priv, "laptop", "dat@example.com", 0, 30*time.Minute, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Connect mock boot-level vnc-agent for mbpppf2.
	agentConn, err := ws.DialWSWithHeaders(t.Context(), "ws://"+serverAddr+"/v1/node/vnc-agent", nil, map[string]string{
		tlsdns.HeaderClientIP:  "10.213.0.20",
		tlsdns.HeaderEdgeToken: "test-edge-tok",
	})
	if err != nil {
		t.Fatalf("dial vnc-agent: %v", err)
	}
	defer func() { _ = agentConn.Close() }()

	// Read hello frame.
	helloRaw, err := agentConn.ReadText(t.Context())
	if err != nil || !strings.Contains(string(helloRaw), `"hello"`) {
		t.Fatalf("expected hello frame, got %q err=%v", helloRaw, err)
	}

	// 2. Mint CLI bearer_token VNC lease.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/vnc/leases", strings.NewReader(`{"target_device":"mbpppf2","ttl_minutes":30}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	req.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	req.Header.Set(auth.HeaderCLISession, cliTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		Lease  registry.RexLease `json:"lease"`
		Token  string            `json:"token"`
		WSPath string            `json:"ws_path"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&created)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || created.Lease.Service != "vnc" || created.Token == "" {
		t.Fatalf("unexpected create VNC lease response: status=%d body=%+v", resp.StatusCode, created)
	}

	openRaw, err := agentConn.ReadText(t.Context())
	if err != nil || !strings.Contains(string(openRaw), `"vnc_lease_open"`) {
		t.Fatalf("expected vnc_lease_open frame, got %q err=%v", openRaw, err)
	}
	_, closeTunnel := dialTestVNCTunnel(t, serverAddr, created.Lease.ID, "10.213.0.20", vncAddr)
	defer closeTunnel()

	// 3. Cross-service isolation: VNC lease must NOT authorize rex-<device>.
	rexReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/ping", nil)
	rexReq.Host = "rex-mbpppf2.mesh.test"
	rexReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	rexReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	rexReq.Header.Set("Authorization", "Bearer "+created.Token)
	rexResp, err := http.DefaultClient.Do(rexReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = rexResp.Body.Close()
	if rexResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when using VNC lease on rex host, got %d", rexResp.StatusCode)
	}

	// 4. Rex lease must NOT authorize /v1/vnc/ws.
	rexLeaseReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/rex/leases", strings.NewReader(`{"target_device":"mbpppf2"}`))
	rexLeaseReq.Header.Set("Content-Type", "application/json")
	rexLeaseReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	rexLeaseReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	rexLeaseReq.Header.Set(auth.HeaderCLISession, cliTok)
	rexLeaseResp, err := http.DefaultClient.Do(rexLeaseReq)
	if err != nil {
		t.Fatal(err)
	}
	var rexCreated struct {
		Lease registry.RexLease `json:"lease"`
		Token string            `json:"token"`
	}
	_ = json.NewDecoder(rexLeaseResp.Body).Decode(&rexCreated)
	_ = rexLeaseResp.Body.Close()
	badWSReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/vnc/ws?lease_id="+rexCreated.Lease.ID, nil)
	badWSReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	badWSReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	badWSReq.Header.Set("Authorization", "Bearer "+rexCreated.Token)
	badWSResp, err := http.DefaultClient.Do(badWSReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badWSResp.Body.Close()
	if badWSResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when using Rex lease on /v1/vnc/ws, got %d", badWSResp.StatusCode)
	}

	// 5. Connect CLI VNC WS and exchange RFB banner + echo bytes.
	vncWS, err := ws.DialBinaryWithHeaders(t.Context(), "ws://"+serverAddr+created.WSPath, nil, map[string]string{
		tlsdns.HeaderClientIP:  "10.213.0.10",
		tlsdns.HeaderEdgeToken: "test-edge-tok",
		"Authorization":        "Bearer " + created.Token,
	}, 5*time.Second)
	if err != nil {
		t.Fatalf("dial vnc ws: %v", err)
	}
	defer func() { _ = vncWS.Close() }()
	banner := make([]byte, len("RFB 003.008\n"))
	if _, err := io.ReadFull(vncWS, banner); err != nil {
		t.Fatalf("read RFB banner: %v", err)
	}
	if string(banner) != "RFB 003.008\n" {
		t.Fatalf("unexpected banner %q", banner)
	}
	if _, err := vncWS.Write([]byte("ping-rfb")); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, len("ping-rfb"))
	if _, err := io.ReadFull(vncWS, echo); err != nil {
		t.Fatal(err)
	}
	if string(echo) != "ping-rfb" {
		t.Fatalf("unexpected echo %q", echo)
	}

	// 6. Browser noVNC oidc_session lease: cross-origin blocked, same-origin succeeds.
	bReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/vnc/leases", strings.NewReader(`{"target_device":"mbpppf2","auth_mode":"oidc_session"}`))
	bReq.Header.Set("Content-Type", "application/json")
	bReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	bReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	bReq.Header.Set(auth.HeaderCLISession, cliTok)
	bResp, err := http.DefaultClient.Do(bReq)
	if err != nil {
		t.Fatal(err)
	}
	var browserCreated struct {
		Lease  registry.RexLease `json:"lease"`
		WSPath string            `json:"ws_path"`
	}
	_ = json.NewDecoder(bResp.Body).Decode(&browserCreated)
	_ = bResp.Body.Close()
	if bResp.StatusCode != http.StatusCreated || browserCreated.Lease.AuthMode != vncAuthModeOIDCSession {
		t.Fatalf("expected oidc_session lease created, got status=%d lease=%+v", bResp.StatusCode, browserCreated.Lease)
	}
	_, closeBrowserTunnel := dialTestVNCTunnel(t, serverAddr, browserCreated.Lease.ID, "10.213.0.20", vncAddr)
	defer closeBrowserTunnel()
	// Drain vnc_lease_open for browser lease.
	_, _ = agentConn.ReadText(t.Context())

	evilReq, _ := http.NewRequest(http.MethodGet, ts.URL+browserCreated.WSPath, nil)
	evilReq.Header.Set("Origin", "https://evil.example")
	evilReq.Header.Set("Sec-Fetch-Site", "cross-site")
	evilReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	evilReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	evilReq.Header.Set(auth.HeaderCLISession, cliTok)
	evilResp, err := http.DefaultClient.Do(evilReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = evilResp.Body.Close()
	if evilResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin browser VNC WS, got %d", evilResp.StatusCode)
	}

	// Same-origin raw upgrade check with binary subprotocol.
	conn, err := net.Dial("tcp", serverAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var keyRaw [16]byte
	_, _ = rand.Read(keyRaw[:])
	wsKey := base64.StdEncoding.EncodeToString(keyRaw[:])
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: binary\r\nOrigin: http://%s\r\nSec-Fetch-Site: same-origin\r\n%s: 10.213.0.10\r\n%s: test-edge-tok\r\n%s: %s\r\n\r\n",
		browserCreated.WSPath, serverAddr, wsKey, serverAddr, tlsdns.HeaderClientIP, tlsdns.HeaderEdgeToken, auth.HeaderCLISession, cliTok)
	br := bufio.NewReader(conn)
	upgResp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	_ = upgResp.Body.Close()
	if upgResp.StatusCode != http.StatusSwitchingProtocols || upgResp.Header.Get("Sec-WebSocket-Protocol") != "binary" {
		t.Fatalf("expected 101 binary subprotocol for same-origin noVNC, got status=%d proto=%q", upgResp.StatusCode, upgResp.Header.Get("Sec-WebSocket-Protocol"))
	}

	// 7. RevokeAll terminates active VNC leases and sends vnc_lease_close to vnc-agent.
	if n := hub.RevokeAll("panic"); n < 2 {
		t.Fatalf("expected at least 2 leases revoked, got %d", n)
	}
	closeRaw, err := agentConn.ReadText(t.Context())
	if err != nil || !strings.Contains(string(closeRaw), `"vnc_lease_close"`) {
		t.Fatalf("expected vnc_lease_close frame after RevokeAll, got %q err=%v", closeRaw, err)
	}
}
