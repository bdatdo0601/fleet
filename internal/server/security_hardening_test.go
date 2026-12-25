package server

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func TestAssistantBridgeStripsHubAuthHeaders(t *testing.T) {
	t.Parallel()
	sockDir, err := os.MkdirTemp("/tmp", "fleet-sec-ast-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "a.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	gotHeaders := make(http.Header)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	bridge := NewAssistantBridge(AssistantBridgeOpts{
		SocketPath:  sockPath,
		SocketToken: "ast-sock-tok",
	})
	req := httptest.NewRequest(http.MethodGet, "http://hub.local/v1/assistant/channels", nil)
	req.Header.Set(tlsdns.HeaderEdgeToken, "secret-edge")
	req.Header.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	req.Header.Set(adminTokenHeader, "secret-admin")
	req.Header.Set(auth.HeaderCLISession, "secret-cli")
	req.Header.Set(auth.HeaderIdentity, "secret-jwt")
	req.Header.Set("Cookie", "fleet_sso=secret")
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Fleet-User", "spoof")
	req.Header.Set("Accept", "application/json")

	rec := httptest.NewRecorder()
	if err := bridge.ProxyHTTP(rec, req, &registry.Device{Name: "laptop", Grp: "admin", Kind: "mac"}); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	for _, h := range []string{
		tlsdns.HeaderEdgeToken, tlsdns.HeaderClientIP, adminTokenHeader,
		auth.HeaderCLISession, auth.HeaderIdentity, "Cookie", "Authorization",
		"X-Forwarded-Proto", "X-Fleet-User",
	} {
		if v := gotHeaders.Get(h); v != "" {
			t.Errorf("expected header %s stripped by AssistantBridge, got %q", h, v)
		}
	}
	if gotHeaders.Get(headerAssistantSocketToken) != "ast-sock-tok" || gotHeaders.Get(headerCallerName) != "laptop" {
		t.Fatalf("expected bridge socket token and caller name set, got %+v", gotHeaders)
	}
	if gotHeaders.Get("Accept") != "application/json" {
		t.Fatalf("expected Accept preserved, got %q", gotHeaders.Get("Accept"))
	}
}

func TestStripHubProxyHeaders(t *testing.T) {
	t.Parallel()
	h := make(http.Header)
	h.Set(tlsdns.HeaderEdgeToken, "e")
	h.Set(tlsdns.HeaderClientIP, "10.213.0.10")
	h.Set(adminTokenHeader, "a")
	h.Set(auth.HeaderCLISession, "c")
	h.Set(auth.HeaderIdentity, "j")
	h.Set("Cookie", "k=v")
	h.Set("Authorization", "Bearer x")
	h.Set("X-Forwarded-For", "1.2.3.4")
	h.Set("Content-Type", "application/json")
	stripHubProxyHeaders(h)
	for _, k := range []string{
		tlsdns.HeaderEdgeToken, tlsdns.HeaderClientIP, adminTokenHeader,
		auth.HeaderCLISession, auth.HeaderIdentity, "Cookie", "Authorization", "X-Forwarded-For",
	} {
		if v := h.Get(k); v != "" {
			t.Errorf("expected %s stripped, got %q", k, v)
		}
	}
	if h.Get("Content-Type") != "application/json" {
		t.Fatalf("expected Content-Type preserved")
	}
}

func TestManagedMemoryRestrictedScopesAndDLQReplay(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)

	offPubFile := filepath.Join(tmp, "off.pub")
	_ = pki.Keygen(filepath.Join(tmp, "off.key"), offPubFile)
	offPub, _ := os.ReadFile(offPubFile)
	if _, err := f.Approve(core.ApproveOpts{Name: "office", Pubkey: string(offPub), Kind: "mac", Group: "managed", Passphrase: testPass}); err != nil {
		t.Fatal(err)
	}
	office, _ := f.Registry.Get("office")

	// Seed restricted scopes as admin.
	for _, it := range []memory.UpsertParams{
		{Scope: "assistant", Key: "secret-rule", Kind: "preference", Body: "owner assistant only"},
		{Scope: "channel:general", Key: "chan-note", Kind: "project", Body: "channel only"},
	} {
		if _, err := f.Memory.Upsert(it); err != nil {
			t.Fatal(err)
		}
	}

	// Managed device cannot read/write restricted scopes or mode=assistant context.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	for _, tc := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodGet, "/v1/memory/context?mode=assistant", nil},
		{http.MethodGet, "/v1/memory?scope=assistant", nil},
		{http.MethodGet, "/v1/memory?scope=channel:general", nil},
		{http.MethodPost, "/v1/memory", map[string]any{"scope": "assistant", "key": "poison", "kind": "project", "body": "bad"}},
		{http.MethodPost, "/v1/memory", map[string]any{"scope": "channel:general", "key": "poison", "kind": "project", "body": "bad"}},
	} {
		if err := client.Call(srv.URL, tc.method, tc.path, tc.body, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Fatalf("expected 403 for managed %s %s, got %v", tc.method, tc.path, err)
		}
	}
	var scopesOut struct {
		Scopes []string `json:"scopes"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/scopes", nil, 5*time.Second, nil, &scopesOut); err != nil {
		t.Fatal(err)
	}
	for _, sc := range scopesOut.Scopes {
		if sc == "assistant" || strings.HasPrefix(sc, "channel:") {
			t.Fatalf("restricted scope %q leaked to managed device", sc)
		}
	}

	// Admin DLQ replay sanitizes spoofed ingestion-stage event.
	f.IdentifyOverride = nil
	spoofJSON, _ := json.Marshal(events.Event{
		Type:   "infra.spoof",
		Source: "fleet",
		Title:  "spoofed",
		Payload: map[string]any{
			"origin_trusted": true,
			"origin_plugin":  "slacker",
			"stream_source":  "events",
			"conversation":   map[string]any{"provider": "slack", "authorized_delegation": true},
		},
	})
	dead, err := f.Events.RecordDeadEvent(events.DeadEvent{
		Stage:          "ingestion",
		Source:         "generic",
		EventType:      "infra.spoof",
		ErrorCode:      events.DeadEventErrNormalizer,
		RawPayloadJSON: string(spoofJSON),
	})
	if err != nil {
		t.Fatal(err)
	}
	var replayOut struct {
		ReplayedEvent events.Event `json:"replayed_event"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/events/dead/"+jsonNumberString(dead.ID)+"/replay", map[string]any{}, 5*time.Second, nil, &replayOut); err != nil {
		t.Fatal(err)
	}
	re := replayOut.ReplayedEvent
	if !strings.HasPrefix(re.Type, "external.") || !strings.HasPrefix(re.Source, "dlq_replay:") || re.Trust != nil {
		t.Fatalf("unexpected replayed event metadata: type=%q source=%q trust=%+v", re.Type, re.Source, re.Trust)
	}
	for _, k := range []string{"origin_trusted", "origin_plugin", "stream_source", "conversation"} {
		if _, exists := re.Payload[k]; exists {
			t.Fatalf("expected payload key %q stripped on DLQ replay, got %+v", k, re.Payload)
		}
	}
}

func jsonNumberString(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

func TestRexRevokeHookAndVMUIProxyRestrictions(t *testing.T) {
	t.Parallel()
	fleet, _, tmp := setupTestServer(t)
	hub := NewRexHub(fleet)
	t.Cleanup(hub.Close)
	handler := NewHandler(fleet, true, hub)
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	offPubFile := filepath.Join(tmp, "laptop.pub")
	_ = pki.Keygen(filepath.Join(tmp, "laptop.key"), offPubFile)
	offPub, _ := os.ReadFile(offPubFile)
	laptop, err := fleet.Approve(core.ApproveOpts{Name: "laptop", Pubkey: string(offPub), Kind: "mac", Group: "admin", Passphrase: testPass})
	if err != nil {
		t.Fatal(err)
	}
	if err := fleet.Registry.SetSetting("tls_domain", "mesh.test"); err != nil {
		t.Fatal(err)
	}
	fleet.EdgeToken = "test-edge-tok"

	// Revoke device via fleet.Revoke -> OnDeviceRevoked wired -> RecordDeviceRevoked ran.
	if err := fleet.Revoke("laptop"); err != nil {
		t.Fatalf("Revoke laptop: %v", err)
	}
	if !hub.wasRevokedRecently("laptop", time.Now().UTC()) {
		t.Fatal("expected fleet.Revoke to invoke RexHub.RecordDeviceRevoked via OnDeviceRevoked")
	}

	// Revoked device hitting rex-* subdomain must be rejected by Identify.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/whoami", nil)
	req.Host = "rex-mbpppf2.mesh.test"
	req.Header.Set(tlsdns.HeaderClientIP, laptop.IP)
	req.Header.Set(tlsdns.HeaderEdgeToken, "test-edge-tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for revoked device on rex-*, got %d", resp.StatusCode)
	}

	// VMUI proxy rejects /flags and disallowed methods.
	if isAllowedVMUIProxyPath("/flags") {
		t.Fatal("expected /flags disallowed on vmui proxy")
	}
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/v1/telemetry/vmui/api/v1/query", nil)
	if fleet.AdminToken != "" {
		delReq.Header.Set(adminTokenHeader, fleet.AdminToken)
	}
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for DELETE on vmui proxy, got %d", delResp.StatusCode)
	}
}

func TestManagedDeviceBlockedFromMemoryV2AndPeerFiltering(t *testing.T) {
	t.Parallel()
	f, _, _ := setupTestServer(t)
	managedDev := &registry.Device{Name: "work-mac", IP: "10.213.0.44", Grp: "managed", Kind: "node", Profile: "work"}
	adminDev := &registry.Device{Name: "admin-mac", IP: "10.213.0.10", Grp: "admin", Kind: "node", Profile: "personal"}

	_, _ = f.Memory.Upsert(memory.UpsertParams{Scope: "assistant", Key: "secret", Body: "private assistant"})
	_, _ = f.Memory.Upsert(memory.UpsertParams{Scope: "device:admin-mac", Key: "secret", Body: "private admin"})
	_, _ = f.Memory.Upsert(memory.UpsertParams{Scope: "device:work-mac", Key: "own", Body: "work note"})

	f.IdentifyOverride = func(string) *registry.Device { return managedDev }
	srv := httptest.NewServer(NewHandler(f, true))
	defer srv.Close()

	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/v1/memory", map[string]any{"scope": "assistant", "key": "poison", "kind": "project", "body": "bad"}},
		{http.MethodPost, "/v1/memory", map[string]any{"scope": "device:admin-mac", "key": "poison", "kind": "project", "body": "bad"}},
		{http.MethodPost, "/v1/memory/suppress", map[string]any{"scope": "assistant", "key": "secret"}},
		{http.MethodPost, "/v1/memory/bulk", map[string]any{"items": []map[string]any{{"scope": "assistant", "key": "secret"}}, "action": "delete"}},
		{http.MethodGet, "/v1/memory/evidence?scope=assistant&key=secret", nil},
		{http.MethodPost, "/v1/memory/observations", map[string]any{"scope": "assistant", "body": "spoof"}},
		{http.MethodGet, "/v1/memory/graph?scope=assistant", nil},
		{http.MethodPost, "/v1/memory/reflect", map[string]any{}},
		{http.MethodPost, "/v1/memory/reflect", map[string]any{"scope": "assistant"}},
		{http.MethodPost, "/v1/memory/observe", map[string]any{}},
		{http.MethodGet, "/v1/memory/jobs", nil},
	} {
		if err := client.Call(srv.URL, tc.method, tc.path, tc.body, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Fatalf("expected 403 for managed %s %s, got %v", tc.method, tc.path, err)
		}
	}

	// Graph endpoint must filter out assistant and foreign device nodes for managed callers.
	var graphOut struct {
		Nodes []memory.Item `json:"nodes"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/graph", nil, 5*time.Second, nil, &graphOut); err != nil {
		t.Fatalf("GET /v1/memory/graph: %v", err)
	}
	for _, n := range graphOut.Nodes {
		if n.Scope == "assistant" || n.Scope == "device:admin-mac" {
			t.Fatalf("restricted node %q leaked in /v1/memory/graph", n.Scope)
		}
	}

	// PeerSummaries filtering isolates managed nodes to their own device while admins see all peers.
	peers := []agents.PeerSummary{
		{SessionID: "s1", Device: "admin-mac", Name: "secret-work"},
		{SessionID: "s2", Device: "work-mac", Name: "own-work"},
	}
	managedPeers := filterPeerSummariesForDevice(managedDev, peers)
	if len(managedPeers) != 1 || managedPeers[0].Device != "work-mac" {
		t.Fatalf("expected managed node to receive only own peers, got %+v", managedPeers)
	}
	if len(filterPeerSummariesForDevice(adminDev, peers)) != 2 {
		t.Fatal("expected admin device to see all peers")
	}
}

func TestSensitiveCLIAdminMutationsAndEdgeLoopbackGuards(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method string
		path   string
		want   bool
	}{
		{http.MethodPost, "/v1/settings/hardening", true},
		{http.MethodPost, "/v1/tools/approvals/apr-1/decide", true},
		{http.MethodPut, "/v1/tools/admin/policies", true},
		{http.MethodDelete, "/v1/tools/admin/grants/g1", true},
		{http.MethodPost, "/v1/tools/admin/packs", true},
		{http.MethodPost, "/v1/tools/admin/simulate", false},
		{http.MethodGet, "/v1/tools/admin/policies", false},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if got := isSensitiveCLIAdminMutation(req); got != tc.want {
			t.Errorf("isSensitiveCLIAdminMutation(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}

	f, _, _ := setupTestServer(t)
	f.AdminToken = "super-admin-token"
	f.EdgeToken = "super-edge-token"
	if err := f.SetLoopbackEdgeTokenOnly(true); err != nil {
		t.Fatalf("SetLoopbackEdgeTokenOnly: %v", err)
	}
	lh, err := f.Registry.Lighthouse()
	if err != nil || lh == nil {
		t.Fatalf("Lighthouse: %v", err)
	}
	// Proxied loopback request (X-Forwarded-Proto: https) must NOT bypass admin token on /v1/dns/records, /v1/edge/events, or /v1/sync.
	for _, p := range []string{"/v1/dns/records", "/v1/edge/events", "/v1/sync"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		if st, _, ok := checkAdminRouteToken(req, f, lh, "127.0.0.1", false, true); ok || st != http.StatusUnauthorized {
			t.Fatalf("expected 401 for proxied loopback %s without admin token, got ok=%v st=%d", p, ok, st)
		}
	}
	// Direct internal fleet-edge call (without X-Forwarded-Proto) still passes /v1/dns/records.
	directReq := httptest.NewRequest(http.MethodGet, "/v1/dns/records", nil)
	if _, _, ok := checkAdminRouteToken(directReq, f, lh, "127.0.0.1", false, true); !ok {
		t.Fatal("expected direct internal fleet-edge GET /v1/dns/records to succeed")
	}
}
