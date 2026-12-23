package server

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func seedTestSession(t *testing.T, f *core.Fleet, device, harness, rawID, state string) {
	t.Helper()
	_, err := f.Agents.ApplyNodeEvent(device, agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: harness,
			Backend: "rex",
			RawID:   rawID,
			CWD:     "/tmp/repo",
			Repo:    "fleet",
			State:   state,
		},
		EventKind: agents.EventStateUpdate,
		Summary:   "state -> " + state,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func doRawReq(t *testing.T, url, method string, body string, headers map[string]string, customHost string) (int, http.Header, []byte) {
	t.Helper()
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if customHost != "" {
		req.Host = customHost
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, b
}

func approveTestDevice(t *testing.T, f *core.Fleet, tmp, name, kind, group string) (string, *registry.Device) {
	t.Helper()
	pubFile := filepath.Join(tmp, name+".pub")
	if err := pki.Keygen(filepath.Join(tmp, name+".key"), pubFile); err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(pubFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Approve(core.ApproveOpts{
		Name: name, Pubkey: string(pub), Kind: kind, Group: group, Passphrase: testPass,
	}); err != nil {
		t.Fatal(err)
	}
	dev, err := f.Registry.Get(name)
	if err != nil || dev == nil {
		t.Fatalf("missing approved device %s: %v", name, err)
	}
	return string(pub), dev
}

var (
	builtScriptRe = regexp.MustCompile(`<script[^>]+type="module"[^>]+src="(/assets/[^"]+\.js)"`)
	builtStyleRe  = regexp.MustCompile(`<link[^>]+rel="stylesheet"[^>]+href="(/assets/[^"]+\.css)"`)
)

func extractEmbeddedAssets(t *testing.T, html string) (string, string) {
	t.Helper()
	jsMatch := builtScriptRe.FindStringSubmatch(html)
	if len(jsMatch) < 2 {
		t.Fatalf("index.html missing module script /assets/*.js tag: %s", html)
	}
	cssMatch := builtStyleRe.FindStringSubmatch(html)
	if len(cssMatch) < 2 {
		t.Fatalf("index.html missing stylesheet /assets/*.css tag: %s", html)
	}
	return jsMatch[1], cssMatch[1]
}

func TestWebUIAssetsSecurityAndStrangers(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)

	status, hdr, body := doRawReq(t, srv.URL+"/", http.MethodGet, "", nil, "")
	if status != http.StatusOK {
		t.Fatalf("GET / status=%d body=%s", status, string(body))
	}
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("expected text/html, got %q", ct)
	}
	if csp := hdr.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "style-src 'self'") {
		t.Fatalf("unexpected CSP: %q", csp)
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" || hdr.Get("X-Frame-Options") != "DENY" || hdr.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing security headers: %+v", hdr)
	}
	jsPath, cssPath := extractEmbeddedAssets(t, string(body))

	assetCases := []struct {
		path       string
		wantPrefix string
	}{
		{jsPath, "text/javascript"},
		{cssPath, "text/css"},
		{"/assets/favicon.svg", "image/svg+xml"},
		{"/assets/icon-192.png", "image/png"},
		{"/assets/icon-512.png", "image/png"},
		{"/assets/apple-touch-icon.png", "image/png"},
		{"/favicon.ico", "image/svg+xml"},
		{"/apple-touch-icon.png", "image/png"},
		{"/manifest.webmanifest", "application/manifest+json"},
		{"/sw.js", "text/javascript"},
	}
	for _, tc := range assetCases {
		st, h, b := doRawReq(t, srv.URL+tc.path, http.MethodGet, "", nil, "")
		if st != http.StatusOK || len(b) == 0 || !strings.HasPrefix(h.Get("Content-Type"), tc.wantPrefix) {
			t.Fatalf("GET %s: status=%d ct=%q len=%d", tc.path, st, h.Get("Content-Type"), len(b))
		}
		if tc.path == "/manifest.webmanifest" {
			var manifest struct {
				ID       string `json:"id"`
				StartURL string `json:"start_url"`
				Scope    string `json:"scope"`
				Display  string `json:"display"`
				Icons    []struct {
					Src     string `json:"src"`
					Sizes   string `json:"sizes"`
					Type    string `json:"type"`
					Purpose string `json:"purpose"`
				} `json:"icons"`
			}
			if err := json.Unmarshal(b, &manifest); err != nil {
				t.Fatalf("unmarshal manifest: %v", err)
			}
			if manifest.ID != "/" || manifest.StartURL != "/" || manifest.Scope != "/" || manifest.Display != "standalone" {
				t.Fatalf("unexpected manifest metadata: %+v", manifest)
			}
			seen := make(map[string]bool)
			for _, ic := range manifest.Icons {
				if ic.Type != "image/png" || ic.Sizes == "any" {
					t.Fatalf("invalid manifest icon entry: %+v", ic)
				}
				if ic.Purpose != "any" && ic.Purpose != "maskable" {
					t.Fatalf("manifest icon purpose must be 'any' or 'maskable', got %+v", ic)
				}
				seen[ic.Sizes+"|"+ic.Purpose] = true
			}
			for _, req := range []string{"192x192|any", "192x192|maskable", "512x512|any", "512x512|maskable"} {
				if !seen[req] {
					t.Fatalf("manifest missing required icon %q in %+v", req, manifest.Icons)
				}
			}
		}
	}

	for _, bad := range []string{"/assets/.gitkeep", "/assets/%2e%2e%2findex.html", "/assets/missing.js", "/v1/unknown"} {
		st, _, _ := doRawReq(t, srv.URL+bad, http.MethodGet, "", nil, "")
		if st != http.StatusNotFound {
			t.Fatalf("GET %s: expected 404, got %d", bad, st)
		}
	}

	f.IdentifyOverride = func(string) *registry.Device { return nil }
	for _, p := range []string{"/", jsPath, "/manifest.webmanifest", "/sw.js", "/v1/overview"} {
		st, _, _ := doRawReq(t, srv.URL+p, http.MethodGet, "", nil, "")
		if st != http.StatusForbidden {
			t.Fatalf("stranger GET %s: expected 403, got %d", p, st)
		}
	}
}

func TestBrowserOriginAndDNSRebindingProtection(t *testing.T) {
	t.Parallel()
	_, srv, _ := setupTestServer(t)

	// Cross-origin Origin rejected.
	st, _, _ := doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", map[string]string{
		"Origin": "https://evil.example",
	}, "")
	if st != http.StatusForbidden {
		t.Fatalf("cross-origin GET expected 403, got %d", st)
	}

	// Same-origin Origin + Sec-Fetch-Site accepted.
	st, _, _ = doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", map[string]string{
		"Origin":         srv.URL,
		"Sec-Fetch-Site": "same-origin",
	}, "")
	if st != http.StatusOK {
		t.Fatalf("same-origin GET expected 200, got %d", st)
	}

	// Cross-site POST rejected even without Origin.
	st, _, _ = doRawReq(t, srv.URL+"/v1/sessions/close-all", http.MethodPost, `{}`, map[string]string{
		"Sec-Fetch-Site": "cross-site",
	}, "")
	if st != http.StatusForbidden {
		t.Fatalf("cross-site POST expected 403, got %d", st)
	}

	// DNS rebinding Host rejected, while mesh IP and configured lighthouse_host allowed.
	st, _, _ = doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", nil, "evil.example.com:7443")
	if st != http.StatusForbidden {
		t.Fatalf("disallowed Host expected 403, got %d", st)
	}
	for _, allowed := range []string{"10.213.0.1:7443", "home.example.com:7443", "lighthouse.local:7443"} {
		st, _, _ = doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", nil, allowed)
		if st != http.StatusOK {
			t.Fatalf("allowed Host %q expected 200, got %d", allowed, st)
		}
	}
}

func TestOverviewAdminAndManaged(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	_, rev := approveTestDevice(t, f, tmp, "oldbox", "mac", "managed")
	if err := f.Revoke(rev.Name); err != nil {
		t.Fatal(err)
	}

	seedTestSession(t, f, "office", "claude", "s1", "waiting_permission")
	seedTestSession(t, f, "office", "antigravity", "s2", "waiting_process")
	if _, err := f.Memory.Upsert(memory.UpsertParams{
		Scope: "global", Key: "style", Kind: "preference", Body: "concise",
	}); err != nil {
		t.Fatal(err)
	}

	var adminOv map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, &adminOv); err != nil {
		t.Fatalf("admin overview failed: %v", err)
	}
	caller := adminOv["caller"].(map[string]any)
	if caller["is_admin"] != true {
		t.Fatalf("expected is_admin=true, got %+v", caller)
	}
	if adminOv["devices"] == nil || adminOv["ca"] == nil || adminOv["settings"] == nil || adminOv["ddns"] == nil {
		t.Fatalf("admin overview missing admin sections: %+v", adminOv)
	}
	agentsMap := adminOv["agents"].(map[string]any)
	if agentsMap["waiting"] != float64(1) || agentsMap["waiting_process"] != float64(1) || agentsMap["idle"] != float64(0) {
		t.Fatalf("expected waiting=1 waiting_process=1 idle=0, got %+v", agentsMap)
	}

	f.IdentifyOverride = func(string) *registry.Device { return office }
	var managedOv map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, &managedOv); err != nil {
		t.Fatalf("managed overview failed: %v", err)
	}
	mCaller := managedOv["caller"].(map[string]any)
	if mCaller["is_admin"] != false || mCaller["name"] != "office" {
		t.Fatalf("unexpected managed caller: %+v", mCaller)
	}
	for _, hidden := range []string{"devices", "ca", "settings", "ddns", "manifest"} {
		if _, exists := managedOv[hidden]; exists {
			t.Fatalf("managed overview leaked admin field %q", hidden)
		}
	}
	if managedOv["agents"] == nil || managedOv["memory"] == nil || managedOv["reflector"] == nil {
		t.Fatalf("managed overview missing non-admin sections: %+v", managedOv)
	}
}

func TestTLSDNSAndEdgeProxyAuth(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	f.EdgeToken = strings.Repeat("ab", 32)
	if err := f.SetTLS(tlsdns.Config{
		Domain:      "fleet.example.com",
		ZoneID:      "Z0123ABC",
		Profile:     "fleet-ddns",
		Nameservers: []string{"ns-1.awsdns.com"},
		PublicA:     true,
		PrivateDNS:  true,
	}); err != nil {
		t.Fatal(err)
	}

	// Host allowlist permits tls_domain while rejecting unknown hosts.
	st, _, _ := doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", nil, "fleet.example.com:443")
	if st != http.StatusOK {
		t.Fatalf("expected tls_domain Host to be allowed, got %d", st)
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", nil, "spoof.example.com:443")
	if st != http.StatusForbidden {
		t.Fatalf("expected unknown Host to return 403, got %d", st)
	}

	// Edge token + loopback resolves X-Fleet-Client-IP to the managed device (admin endpoint returns 403).
	st, _, _ = doRawReq(t, srv.URL+"/v1/tls", http.MethodGet, "", map[string]string{
		tlsdns.HeaderEdgeToken: f.EdgeToken,
		tlsdns.HeaderClientIP:  office.IP,
	}, "fleet.example.com")
	if st != http.StatusForbidden {
		t.Fatalf("expected managed device forwarded via edge token to get 403 on /v1/tls, got %d", st)
	}

	// Invalid edge token on a proxied loopback request fails closed (403 Forbidden).
	st, _, _ = doRawReq(t, srv.URL+"/v1/tls", http.MethodGet, "", map[string]string{
		tlsdns.HeaderEdgeToken: "wrong-token",
		tlsdns.HeaderClientIP:  office.IP,
	}, "fleet.example.com")
	if st != http.StatusForbidden {
		t.Fatalf("expected wrong edge token to fail closed with 403, got %d", st)
	}

	// GET /v1/dns/records returns active devices mapped under fleet.example.com (plus plugin subdomains and admin IPs).
	_, laptop := approveTestDevice(t, f, tmp, "laptop", "mac", "admin")
	pluginSrc := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(pluginSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginSrc, "manifest.json"), []byte(`{"name":"big-boi","version":"2.0.0","service":{"upstream":"http://127.0.0.1:7810"},"edge":{"subdomain":"bigboi","exposure":"mesh_only"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, pluginSrc); err != nil {
		t.Fatal(err)
	}

	var snap tlsdns.DNSSnapshot
	if err := client.Call(srv.URL, http.MethodGet, "/v1/dns/records", nil, 5*time.Second, nil, &snap); err != nil {
		t.Fatalf("GET /v1/dns/records failed: %v", err)
	}
	if !snap.Enabled || snap.Domain != "fleet.example.com" || snap.Records["office.fleet.example.com"] != office.IP || snap.Records["fleet.example.com"] != paths.LighthouseIP || snap.Records["bigboi.fleet.example.com"] != paths.LighthouseIP {
		t.Fatalf("unexpected DNS records snapshot: %+v", snap)
	}
	if !slices.Contains(snap.AdminIPs, paths.LighthouseIP) || !slices.Contains(snap.AdminIPs, laptop.IP) || slices.Contains(snap.AdminIPs, office.IP) {
		t.Fatalf("expected AdminIPs to contain lighthouse (%s) and admin (%s) and exclude managed (%s), got %+v", paths.LighthouseIP, laptop.IP, office.IP, snap.AdminIPs)
	}

	// GET /v1/tls/policy returns TXT + A statements (including wildcard A).
	var pol map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/tls/policy?zone_id=Z0123ABC&domain=fleet.example.com", nil, 5*time.Second, nil, &pol); err != nil {
		t.Fatalf("GET /v1/tls/policy failed: %v", err)
	}
	if pol["Version"] != "2012-10-17" {
		t.Fatalf("unexpected TLS policy: %+v", pol)
	}
	polBytes, _ := json.Marshal(pol)
	if !strings.Contains(string(polBytes), `\\052.fleet.example.com`) {
		t.Fatalf("expected wildcard A record in TLS policy, got %s", string(polBytes))
	}

	// GET /v1/logs?name=edge is accepted as a valid log name.
	var logRes map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/logs?name=edge", nil, 5*time.Second, nil, &logRes); err != nil {
		t.Fatalf("GET /v1/logs?name=edge failed: %v", err)
	}
	if logRes["name"] != "edge" {
		t.Fatalf("unexpected edge log response: %+v", logRes)
	}
}

func TestWebSecurityHardeningRegressions(t *testing.T) {
	t.Parallel()
	_, _, _, srv, _ := setupTestAssistantServer(t)

	// 1. /assistant-widget requires iframe Fetch-Metadata headers when present and sends sandbox CSP + COOP.
	if st, _, _ := doRawReq(t, srv.URL+"/assistant-widget", http.MethodGet, "", map[string]string{
		"Sec-Fetch-Dest": "document",
		"Sec-Fetch-Site": "same-origin",
	}, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Dest: document on /assistant-widget, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/assistant-widget", http.MethodGet, "", map[string]string{
		"Sec-Fetch-Dest": "iframe",
		"Sec-Fetch-Site": "cross-site",
	}, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site: cross-site on /assistant-widget, got %d", st)
	}
	st, hdr, _ := doRawReq(t, srv.URL+"/assistant-widget", http.MethodGet, "", map[string]string{
		"Sec-Fetch-Dest": "iframe",
		"Sec-Fetch-Site": "same-origin",
	}, "")
	if st != http.StatusOK {
		t.Fatalf("expected 200 on valid /assistant-widget request, got %d", st)
	}
	if hdr.Get("Cross-Origin-Opener-Policy") != "same-origin" {
		t.Fatalf("expected COOP same-origin on /assistant-widget, got %q", hdr.Get("Cross-Origin-Opener-Policy"))
	}
	wcsp := hdr.Get("Content-Security-Policy")
	if !strings.Contains(wcsp, "sandbox allow-scripts") || !strings.Contains(wcsp, "frame-ancestors 'self'") {
		t.Fatalf("unexpected widget CSP: %q", wcsp)
	}

	// 2. GET / checks COOP + object-src 'none'; GET /assets/index.html is rejected with 404.
	st, hdr, _ = doRawReq(t, srv.URL+"/", http.MethodGet, "", nil, "")
	if st != http.StatusOK || hdr.Get("Cross-Origin-Opener-Policy") != "same-origin" || !strings.Contains(hdr.Get("Content-Security-Policy"), "object-src 'none'") {
		t.Fatalf("unexpected / headers: status=%d coop=%q csp=%q", st, hdr.Get("Cross-Origin-Opener-Policy"), hdr.Get("Content-Security-Policy"))
	}
	if st, _, _ := doRawReq(t, srv.URL+"/assets/index.html", http.MethodGet, "", nil, ""); st != http.StatusNotFound {
		t.Fatalf("expected 404 on /assets/index.html, got %d", st)
	}

	// 3. POST rejects non-JSON Content-Type (415) and cross-scheme Origin (403).
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi"}`, map[string]string{
		"Content-Type": "text/plain",
	}, ""); st != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain Content-Type, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi"}`, map[string]string{
		"Origin": "https://127.0.0.1:7443",
	}, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 for https Origin over plain http, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi"}`, map[string]string{
		"X-Forwarded-Proto": "https",
		"Origin":            "http://127.0.0.1:7443",
	}, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 for http Origin when X-Forwarded-Proto is https, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/logs?name=plugin:../serve", http.MethodGet, "", nil, ""); st != http.StatusBadRequest && st != http.StatusNotFound {
		t.Fatalf("expected 400 or 404 for invalid plugin log name, got %d", st)
	}
}

func TestWebUIPluginIframeEmbedding(t *testing.T) {
	t.Parallel()
	f, _, _, srv, _ := setupTestAssistantServer(t)

	const domain = "fleet.example.com"
	if err := f.Registry.SetSetting("tls_domain", domain); err != nil {
		t.Fatal(err)
	}
	f.EdgeToken = "test-edge-token"

	pluginDir := filepath.Join(f.Root, "plugins", "big-boi")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := plugins.Manifest{
		Name:    "big-boi",
		Version: "1.0.0",
		Service: &plugins.ServiceConfig{Upstream: "http://127.0.0.1:7810"},
		Edge: &plugins.EdgeConfig{
			Subdomain:      "bigboi",
			Exposure:       "mesh_only",
			FrameAncestors: []string{"https://example.com", "https://*.example.com", "https://evil.org"},
		},
	}
	rawManifest, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "manifest.json"), rawManifest, 0o600); err != nil {
		t.Fatal(err)
	}

	st, hdr, _ := doRawReq(t, srv.URL+"/", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET / expected 200, got %d", st)
	}
	if xfo := hdr.Get("X-Frame-Options"); xfo != "" {
		t.Fatalf("expected X-Frame-Options to be omitted when plugin installed, got %q", xfo)
	}
	csp := hdr.Get("Content-Security-Policy")
	for _, want := range []string{
		"https://bigboi.fleet.example.com",
		"https://example.com",
		"https://*.example.com",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("expected CSP to include %q, got %q", want, csp)
		}
	}
	if strings.Contains(csp, "https://evil.org") {
		t.Fatalf("expected CSP to exclude cross-domain frame_ancestor, got %q", csp)
	}

	edgeHeaders := func(extra map[string]string) map[string]string {
		out := map[string]string{
			tlsdns.HeaderEdgeToken: "test-edge-token",
			tlsdns.HeaderClientIP:  "127.0.0.1",
			"X-Forwarded-Proto":    "https",
		}
		maps.Copy(out, extra)
		return out
	}

	if st, _, body := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi"}`, edgeHeaders(map[string]string{
		"Sec-Fetch-Site": "same-site",
		"Origin":         "https://" + domain,
	}), domain); st == http.StatusForbidden {
		t.Fatalf("expected same-site POST with matching Origin to pass origin check, got 403 (%s)", string(body))
	}

	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi"}`, edgeHeaders(map[string]string{
		"Sec-Fetch-Site": "same-site",
		"Origin":         "https://bigboi." + domain,
	}), domain); st != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched Origin on same-site POST, got %d", st)
	}

	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi"}`, edgeHeaders(map[string]string{
		"Sec-Fetch-Site": "same-site",
	}), domain); st != http.StatusForbidden {
		t.Fatalf("expected 403 for same-site POST missing Origin, got %d", st)
	}

	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi"}`, edgeHeaders(map[string]string{
		"Sec-Fetch-Site": "cross-site",
		"Origin":         "https://" + domain,
	}), domain); st != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site POST, got %d", st)
	}

	if st, _, _ := doRawReq(t, srv.URL+"/assistant-widget", http.MethodGet, "", map[string]string{
		"Sec-Fetch-Dest": "iframe",
		"Sec-Fetch-Site": "same-site",
	}, ""); st != http.StatusOK {
		t.Fatalf("expected 200 for /assistant-widget with Sec-Fetch-Site: same-site, got %d", st)
	}
}

func TestWebUIPluginAllowParentDomainFraming(t *testing.T) {
	t.Parallel()
	f, _, _, srv, _ := setupTestAssistantServer(t)

	if err := f.Registry.SetSetting("tls_domain", "fleet.alice.dev"); err != nil {
		t.Fatal(err)
	}
	pluginDir := filepath.Join(f.Root, "plugins", "big-boi")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := plugins.Manifest{
		Name:    "big-boi",
		Version: "1.0.0",
		Service: &plugins.ServiceConfig{Upstream: "http://127.0.0.1:7810"},
		Edge: &plugins.EdgeConfig{
			Subdomain:                "bigboi",
			Exposure:                 "mesh_only",
			AllowParentDomainFraming: true,
		},
	}
	rawManifest, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "manifest.json"), rawManifest, 0o600); err != nil {
		t.Fatal(err)
	}

	st, hdr, _ := doRawReq(t, srv.URL+"/assistant-widget", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /assistant-widget expected 200, got %d", st)
	}
	csp := hdr.Get("Content-Security-Policy")
	for _, want := range []string{
		"https://bigboi.fleet.alice.dev",
		"https://alice.dev",
		"https://*.alice.dev",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("expected CSP to include %q, got %q", want, csp)
		}
	}
}

func TestWebUIObservabilityFrameSrcCSP(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)

	if err := f.Registry.SetSetting("tls_domain", "fleet.alice.dev"); err != nil {
		t.Fatal(err)
	}
	obsDir := filepath.Join(f.Root, "plugins", plugins.ObservabilityPluginName)
	if err := os.MkdirAll(obsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := plugins.BuiltinObservabilityManifest("1.0.0")
	manifest.Skills = nil
	rawManifest, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(obsDir, "manifest.json"), rawManifest, 0o600); err != nil {
		t.Fatal(err)
	}

	st, hdr, _ := doRawReq(t, srv.URL+"/", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET / expected 200, got %d", st)
	}
	csp := hdr.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-src 'self' https://observability.fleet.alice.dev") {
		t.Fatalf("expected root CSP frame-src to allow isolated observability origin, got %q", csp)
	}
}
