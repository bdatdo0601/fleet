package server

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func TestIsRexSubdomain(t *testing.T) {
	cases := []struct {
		host, domain string
		wantDev      string
		wantOK       bool
	}{
		{"rex-mbpppf2.mesh.example.com", "mesh.example.com", "mbpppf2", true},
		{"REX-LAPTOP.mesh.example.com:443", "mesh.example.com", "laptop", true},
		{"a.rex-mbpppf2.mesh.example.com", "mesh.example.com", "", false},
		{"rex-.mesh.example.com", "mesh.example.com", "", false},
		{"notes.mesh.example.com", "mesh.example.com", "", false},
		{"rex-mbpppf2.other.example.com", "mesh.example.com", "", false},
	}
	for _, tc := range cases {
		got, ok := IsRexSubdomain(tc.host, tc.domain)
		if ok != tc.wantOK || got != tc.wantDev {
			t.Errorf("IsRexSubdomain(%q, %q) = (%q, %v), want (%q, %v)", tc.host, tc.domain, got, ok, tc.wantDev, tc.wantOK)
		}
	}
}

func makeMaskedWSFrame(opcode byte, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteByte(0x80 | opcode)
	n := len(payload)
	switch {
	case n < 126:
		buf.WriteByte(0x80 | byte(n))
	case n <= 65535:
		buf.WriteByte(0x80 | 126)
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(n))
		buf.Write(ext[:])
	}
	mask := [4]byte{1, 2, 3, 4}
	buf.Write(mask[:])
	for i, b := range payload {
		buf.WriteByte(b ^ mask[i%4])
	}
	return buf.Bytes()
}

func TestCopyWSClientWithIdleIgnoresPingPong(t *testing.T) {
	var in bytes.Buffer
	in.Write(makeMaskedWSFrame(0x9, []byte("ping"))) // Ping -> ignore
	in.Write(makeMaskedWSFrame(0xA, []byte("pong"))) // Pong -> ignore
	in.Write(makeMaskedWSFrame(0x1, []byte("hi")))   // Text -> count
	in.Write(makeMaskedWSFrame(0x2, []byte{1, 2}))   // Binary -> count
	in.Write(makeMaskedWSFrame(0x0, []byte("cont"))) // Continuation -> count
	in.Write(makeMaskedWSFrame(0x8, nil))            // Close -> ignore
	raw := append([]byte(nil), in.Bytes()...)

	var dst bytes.Buffer
	var count atomic.Int32
	copyWSClientWithIdle(&dst, bytes.NewReader(raw), func() { count.Add(1) })

	if got := count.Load(); got != 3 {
		t.Fatalf("expected 3 data frames to advance idle timer, got %d", got)
	}
	if !bytes.Equal(dst.Bytes(), raw) {
		t.Fatal("expected exact verbatim forwarding of WS bytes")
	}
}

func setupRexTestFleet(t *testing.T) (*core.Fleet, *RexHub, *httptest.Server, map[string]*registry.Device) {
	t.Helper()
	dir := t.TempDir()
	fleet, err := core.Open(dir)
	if err != nil {
		t.Fatalf("core.Open: %v", err)
	}
	t.Cleanup(func() { _ = fleet.Close() })

	_, _, err = auth.EnsureIdentityKey(dir)
	if err != nil {
		t.Fatalf("EnsureIdentityKey: %v", err)
	}
	devices := map[string]*registry.Device{
		"10.213.0.10": {Name: "laptop", IP: "10.213.0.10", Kind: "mac", Grp: "workstation", Profile: "personal"},
		"10.213.0.11": {Name: "phone", IP: "10.213.0.11", Kind: "mobile", Grp: "mobile-admin", Profile: "personal"},
		"10.213.0.20": {Name: "mbpppf2", IP: "10.213.0.20", Kind: "mac", Grp: "workstation", Profile: "personal"},
	}
	for ip, d := range devices {
		if err := fleet.Registry.Add(registry.AddParams{
			Name: d.Name, IP: ip, Kind: d.Kind, Grp: d.Grp, Profile: d.Profile,
			Pubkey: "pk-" + d.Name, Cert: "cert-" + d.Name, Fingerprint: "fp-" + d.Name, NotAfter: "2030-01-01T00:00:00+00:00",
		}); err != nil {
			t.Fatalf("add device %s: %v", d.Name, err)
		}
	}
	fleet.EdgeToken = "test-edge-tok"
	hub := NewRexHub(fleet)
	t.Cleanup(hub.Close)

	mux := http.NewServeMux()
	route := func(adminOnly bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			peer := r.Header.Get(tlsdns.HeaderClientIP)
			if peer == "" {
				peer = "10.213.0.10"
			}
			caller := devices[peer]
			if caller == nil {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "unknown peer"})
				return
			}
			if adminOnly && !core.IsAdmin(caller) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "not admin"})
				return
			}
			if err := fn(w, r, caller); err != nil {
				handleError(w, r, err, true)
			}
		}
	}
	RegisterRexRoutes(mux, fleet, hub, route)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if dev, ok := IsRexSubdomain(r.Host, "mesh.test"); ok {
			hub.HandleRexHost(w, r, r.Header.Get(tlsdns.HeaderClientIP), dev)
			return
		}
		http.NotFound(w, r)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return fleet, hub, ts, devices
}

func dialClientYamuxTunnel(t *testing.T, serverAddr, leaseID, peerIP, mockSock string) (*yamux.Session, func()) {
	t.Helper()
	conn, err := net.Dial("tcp", serverAddr)
	if err != nil {
		t.Fatalf("dial server: %v", err)
	}
	var keyRaw [16]byte
	_, _ = rand.Read(keyRaw[:])
	wsKey := base64.StdEncoding.EncodeToString(keyRaw[:])
	fmt.Fprintf(conn, "GET /v1/node/rex-tunnel?lease_id=%s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n%s: %s\r\n%s: test-edge-tok\r\n\r\n",
		leaseID, serverAddr, wsKey, tlsdns.HeaderClientIP, peerIP, tlsdns.HeaderEdgeToken)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("tunnel upgrade read: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != ws.AcceptHash(wsKey) {
		t.Fatalf("unexpected tunnel upgrade status=%d", resp.StatusCode)
	}
	wsConn := newWSBinaryConn(conn, br, false)
	yCfg := yamux.DefaultConfig()
	yCfg.LogOutput = io.Discard
	sess, err := yamux.Client(wsConn, yCfg)
	if err != nil {
		t.Fatalf("yamux.Client: %v", err)
	}
	go func() {
		for {
			stream, err := sess.AcceptStream()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = stream.Close() }()
				uc, err := net.Dial("unix", mockSock)
				if err != nil {
					return
				}
				defer func() { _ = uc.Close() }()
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(uc, stream); done <- struct{}{} }()
				go func() { _, _ = io.Copy(stream, uc); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	return sess, func() { _ = sess.Close(); _ = conn.Close() }
}

func TestRexEndToEndYamuxCSWSHBearerAndRevoke(t *testing.T) {
	fleet, _, ts, _ := setupRexTestFleet(t)

	// Mock local Rex Unix socket server (short /tmp path avoids macOS 104-byte sun_path limit).
	sockDir, err := os.MkdirTemp("/tmp", "fleet-rex-srv-")
	if err != nil {
		t.Fatalf("mkdir temp sock: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	mockSock := filepath.Join(sockDir, "s.sock")
	uln, err := net.Listen("unix", mockSock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	mockSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/whoami" {
			writeJSON(w, http.StatusOK, map[string]string{"uid": "501"})
			return
		}
		http.NotFound(w, r)
	})}
	go func() { _ = mockSrv.Serve(uln) }()
	t.Cleanup(func() { _ = mockSrv.Close() })

	// Sign a human CLI session token for laptop.
	priv, _, err := auth.LoadIdentityKey(fleet.Root)
	if err != nil {
		t.Fatalf("LoadIdentityKey: %v", err)
	}
	cliTok, _, err := auth.SignCLISessionToken(priv, "laptop", "dat@example.com", 0, 30*time.Minute, time.Now().UTC())
	if err != nil {
		t.Fatalf("SignCLISessionToken: %v", err)
	}

	// Mint lease for workstation laptop -> mbpppf2.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/rex/leases", strings.NewReader(`{"target_device":"mbpppf2"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	req.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	req.Header.Set(auth.HeaderCLISession, cliTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create lease: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 201, got %d: %s", resp.StatusCode, body)
	}
	var created struct {
		Lease registry.RexLease `json:"lease"`
		Token string            `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	if created.Lease.AuthMode != rexAuthModeBearer || created.Token == "" {
		t.Fatalf("expected bearer token lease, got %+v tokenLen=%d", created.Lease, len(created.Token))
	}

	// Connect mock node yamux tunnel.
	serverAddr := strings.TrimPrefix(ts.URL, "http://")
	_, closeTunnel := dialClientYamuxTunnel(t, serverAddr, created.Lease.ID, "10.213.0.20", mockSock)
	defer closeTunnel()

	// 1. CSWSH rejection (Origin / Sec-Fetch-Site / Sec-Fetch-Mode).
	for _, hdr := range []struct{ k, v string }{
		{"Origin", "https://evil.example"},
		{"Sec-Fetch-Site", "cross-site"},
		{"Sec-Fetch-Mode", "cors"},
	} {
		r, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/whoami", nil)
		r.Host = "rex-mbpppf2.mesh.test"
		r.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
		r.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
		r.Header.Set("Authorization", "Bearer "+created.Token)
		r.Header.Set(hdr.k, hdr.v)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("cswsh request: %v", err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for %s=%s, got %d", hdr.k, hdr.v, res.StatusCode)
		}
	}

	// 2. Missing / wrong bearer token rejected with 403 JSON.
	for _, tok := range []string{"", "wrong-token"} {
		r, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/whoami", nil)
		r.Host = "rex-mbpppf2.mesh.test"
		r.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
		r.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("bearer test: %v", err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden || !strings.Contains(string(body), `"error"`) {
			t.Fatalf("expected 403 JSON for tok=%q, got %d: %s", tok, res.StatusCode, body)
		}
	}

	// 3. Valid bearer token succeeds end-to-end through yamux -> unix mock socket.
	okReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/whoami", nil)
	okReq.Host = "rex-mbpppf2.mesh.test"
	okReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	okReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	okReq.Header.Set("Authorization", "Bearer "+created.Token)
	okRes, err := http.DefaultClient.Do(okReq)
	if err != nil {
		t.Fatalf("valid proxy request: %v", err)
	}
	okBody, _ := io.ReadAll(okRes.Body)
	_ = okRes.Body.Close()
	if okRes.StatusCode != http.StatusOK || !strings.Contains(string(okBody), `"501"`) {
		t.Fatalf("expected 200 with uid 501, got %d: %s", okRes.StatusCode, okBody)
	}

	// 4. Revoke lease -> immediate hard cutoff (403 locked).
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/v1/rex/leases/"+created.Lease.ID, nil)
	delReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	delReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	delRes, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("delete lease: %v", err)
	}
	_ = delRes.Body.Close()
	if delRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on revoke, got %d", delRes.StatusCode)
	}

	afterReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/whoami", nil)
	afterReq.Host = "rex-mbpppf2.mesh.test"
	afterReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	afterReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	afterReq.Header.Set("Authorization", "Bearer "+created.Token)
	afterRes, err := http.DefaultClient.Do(afterReq)
	if err != nil {
		t.Fatalf("post-revoke request: %v", err)
	}
	_ = afterRes.Body.Close()
	if afterRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 after revoke, got %d", afterRes.StatusCode)
	}
}

func TestRexLegacyMobileAdminLeaseAndTargetAlias(t *testing.T) {
	fleet, _, ts, devices := setupRexTestFleet(t)

	// Add a legacy mobile device (kind="mobile", grp="admin") matching pre-Stage-4E phones/tablets.
	legacyMobile := &registry.Device{Name: "mobile-pixel-10", IP: "10.213.0.15", Kind: "mobile", Grp: "admin", Profile: "personal"}
	devices[legacyMobile.IP] = legacyMobile
	if err := fleet.Registry.Add(registry.AddParams{
		Name: legacyMobile.Name, IP: legacyMobile.IP, Kind: legacyMobile.Kind, Grp: legacyMobile.Grp, Profile: legacyMobile.Profile,
		Pubkey: "pk-pixel", Cert: "cert-pixel", Fingerprint: "fp-pixel", NotAfter: "2030-01-01T00:00:00+00:00",
	}); err != nil {
		t.Fatalf("add legacy mobile: %v", err)
	}

	sockDir, err := os.MkdirTemp("/tmp", "fleet-rex-mob-")
	if err != nil {
		t.Fatalf("mkdir temp sock: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	mockSock := filepath.Join(sockDir, "s.sock")
	uln, err := net.Listen("unix", mockSock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	mockSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/whoami" {
			writeJSON(w, http.StatusOK, map[string]string{"client": "rex-pocket"})
			return
		}
		http.NotFound(w, r)
	})}
	go func() { _ = mockSrv.Serve(uln) }()
	t.Cleanup(func() { _ = mockSrv.Close() })

	priv, _, err := auth.LoadIdentityKey(fleet.Root)
	if err != nil {
		t.Fatalf("LoadIdentityKey: %v", err)
	}
	cliTok, _, err := auth.SignCLISessionToken(priv, legacyMobile.Name, "dat@example.com", 0, 30*time.Minute, time.Now().UTC())
	if err != nil {
		t.Fatalf("SignCLISessionToken: %v", err)
	}

	// Verify /v1/rex/trust grants +20:caller_mobile_admin and returns minute fields.
	trustReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/rex/trust?target=mbpppf2", nil)
	trustReq.Header.Set(tlsdns.HeaderClientIP, legacyMobile.IP)
	trustReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	trustReq.Header.Set(auth.HeaderCLISession, cliTok)
	trustResp, err := http.DefaultClient.Do(trustReq)
	if err != nil {
		t.Fatalf("trust request: %v", err)
	}
	var trustOut struct {
		MaxTTLMinutes      int      `json:"max_ttl_minutes"`
		IdleTimeoutMinutes int      `json:"idle_timeout_minutes"`
		Factors            []string `json:"factors"`
	}
	if err := json.NewDecoder(trustResp.Body).Decode(&trustOut); err != nil {
		_ = trustResp.Body.Close()
		t.Fatalf("decode trust: %v", err)
	}
	_ = trustResp.Body.Close()
	if trustResp.StatusCode != http.StatusOK || trustOut.MaxTTLMinutes <= 0 || trustOut.IdleTimeoutMinutes <= 0 {
		t.Fatalf("expected 200 with positive minute fields, got %d %+v", trustResp.StatusCode, trustOut)
	}
	if !strings.Contains(strings.Join(trustOut.Factors, ","), "+20:caller_mobile_admin") {
		t.Fatalf("expected +20:caller_mobile_admin for legacy mobile admin, got %v", trustOut.Factors)
	}

	// Create lease using {"target": "..."} alias (matching older/UI payloads).
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/rex/leases", strings.NewReader(`{"target":"mbpppf2","ttl_minutes":30}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(tlsdns.HeaderClientIP, legacyMobile.IP)
	req.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	req.Header.Set(auth.HeaderCLISession, cliTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create lease: %v", err)
	}
	var created struct {
		Lease registry.RexLease `json:"lease"`
		Token string            `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode lease: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}
	if created.Lease.AuthMode != rexAuthModeIPBoundMobile || created.Token != "" {
		t.Fatalf("expected ip_bound_mobile lease with no token, got %+v tokenLen=%d", created.Lease, len(created.Token))
	}

	serverAddr := strings.TrimPrefix(ts.URL, "http://")
	_, closeTunnel := dialClientYamuxTunnel(t, serverAddr, created.Lease.ID, "10.213.0.20", mockSock)
	defer closeTunnel()

	// Proxy succeeds without Authorization header for legacy mobile-admin.
	okReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/whoami", nil)
	okReq.Host = "rex-mbpppf2.mesh.test"
	okReq.Header.Set(tlsdns.HeaderClientIP, legacyMobile.IP)
	okReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	okRes, err := http.DefaultClient.Do(okReq)
	if err != nil {
		t.Fatalf("mobile proxy request: %v", err)
	}
	okBody, _ := io.ReadAll(okRes.Body)
	_ = okRes.Body.Close()
	if okRes.StatusCode != http.StatusOK || !strings.Contains(string(okBody), "rex-pocket") {
		t.Fatalf("expected 200 from mobile ip-bound lease, got %d: %s", okRes.StatusCode, okBody)
	}
}

func TestRexRevokeAllLockdown(t *testing.T) {
	fleet, _, ts, _ := setupRexTestFleet(t)

	priv, _, err := auth.LoadIdentityKey(fleet.Root)
	if err != nil {
		t.Fatalf("LoadIdentityKey: %v", err)
	}
	laptopTok, _, err := auth.SignCLISessionToken(priv, "laptop", "dat@example.com", 0, 30*time.Minute, time.Now().UTC())
	if err != nil {
		t.Fatalf("SignCLISessionToken laptop: %v", err)
	}
	phoneTok, _, err := auth.SignCLISessionToken(priv, "phone", "dat@example.com", 0, 30*time.Minute, time.Now().UTC())
	if err != nil {
		t.Fatalf("SignCLISessionToken phone: %v", err)
	}

	var tokens []string
	for _, tc := range []struct{ ip, tok string }{
		{"10.213.0.10", laptopTok},
		{"10.213.0.11", phoneTok},
	} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/rex/leases", strings.NewReader(`{"target_device":"mbpppf2"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(tlsdns.HeaderClientIP, tc.ip)
		req.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
		req.Header.Set(auth.HeaderCLISession, tc.tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("create lease %s: %v", tc.ip, err)
		}
		var out struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("expected 201 for %s, got %d", tc.ip, resp.StatusCode)
		}
		tokens = append(tokens, out.Token)
	}

	revReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/rex/leases/revoke-all", nil)
	revReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	revReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	revResp, err := http.DefaultClient.Do(revReq)
	if err != nil {
		t.Fatalf("revoke-all: %v", err)
	}
	var revOut struct {
		OK      bool `json:"ok"`
		Revoked int  `json:"revoked"`
	}
	_ = json.NewDecoder(revResp.Body).Decode(&revOut)
	_ = revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK || !revOut.OK || revOut.Revoked < 2 {
		t.Fatalf("expected revoke-all >=2, got %d %+v", revResp.StatusCode, revOut)
	}

	checkReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/whoami", nil)
	checkReq.Host = "rex-mbpppf2.mesh.test"
	checkReq.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	checkReq.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	checkReq.Header.Set("Authorization", "Bearer "+tokens[0])
	checkRes, err := http.DefaultClient.Do(checkReq)
	if err != nil {
		t.Fatalf("post-lockdown check: %v", err)
	}
	_ = checkRes.Body.Close()
	if checkRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 after revoke-all, got %d", checkRes.StatusCode)
	}
}
