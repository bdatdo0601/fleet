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
	"github.com/bdatdo0601/fleet/internal/codes"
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
		Scope: "global", Key: "style", Kind: "preference", Body: "concise", EnqueueCurate: new(false),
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
	if managedOv["agents"] == nil || managedOv["memory"] == nil || managedOv["curator"] == nil {
		t.Fatalf("managed overview missing non-admin sections: %+v", managedOv)
	}
}

func TestAdminJoinDecodeConfigRevocationsDDNSAndLogs(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	// Prepare Mac join request block.
	lapPubFile := filepath.Join(tmp, "lap.pub")
	if err := pki.Keygen(filepath.Join(tmp, "lap.key"), lapPubFile); err != nil {
		t.Fatal(err)
	}
	lapPub, _ := os.ReadFile(lapPubFile)
	reqBlock, err := codes.Encode(codes.Request, map[string]any{"v": 1, "name": "laptop", "pubkey": string(lapPub)})
	if err != nil {
		t.Fatal(err)
	}

	var decoded core.DecodedJoinBlock
	if err := client.Call(srv.URL, http.MethodPost, "/v1/join/decode", map[string]string{"block": reqBlock}, 5*time.Second, nil, &decoded); err != nil {
		t.Fatalf("join/decode mac failed: %v", err)
	}
	if decoded.Kind != "mac" || decoded.Name != "laptop" || decoded.RequestID == "" || decoded.Existing {
		t.Fatalf("unexpected decoded join block: %+v", decoded)
	}

	var appRes core.ApproveResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/approve", map[string]any{
		"name": "laptop", "pubkey": decoded.Pubkey, "kind": "mac", "group": "admin", "passphrase": testPass,
	}, 5*time.Second, nil, &appRes); err != nil {
		t.Fatalf("approve failed: %v", err)
	}
	if appRes.ResponseBlock == "" {
		t.Fatalf("expected response_block in approve result")
	}
	var respDecoded map[string]any
	if err := codes.Decode(codes.Response, appRes.ResponseBlock, &respDecoded); err != nil {
		t.Fatalf("decode response_block failed: %v", err)
	}
	if respDecoded["name"] != "laptop" || respDecoded["ip"] != appRes.IP || respDecoded["ca_id"] != appRes.CAID {
		t.Fatalf("unexpected decoded response_block: %+v", respDecoded)
	}

	// Decoding again detects existing device.
	var decodedAgain core.DecodedJoinBlock
	if err := client.Call(srv.URL, http.MethodPost, "/v1/join/decode", map[string]string{"block": reqBlock}, 5*time.Second, nil, &decodedAgain); err != nil {
		t.Fatal(err)
	}
	if !decodedAgain.Existing || decodedAgain.ExistingIP != appRes.IP || decodedAgain.ExistingGroup != "admin" {
		t.Fatalf("expected existing laptop metadata, got %+v", decodedAgain)
	}

	// Mobile public key decode & config check.
	phonePub, _ := approveTestDevice(t, f, tmp, "phone", "mobile", "admin")
	var mobDec core.DecodedJoinBlock
	if err := client.Call(srv.URL, http.MethodPost, "/v1/join/decode", map[string]string{"block": phonePub}, 5*time.Second, nil, &mobDec); err != nil {
		t.Fatal(err)
	}
	if mobDec.Kind != "mobile" || mobDec.RequestID == "" {
		t.Fatalf("unexpected mobile decode: %+v", mobDec)
	}

	var cfgRes map[string]string
	if err := client.Call(srv.URL, http.MethodGet, "/v1/devices/laptop/config", nil, 5*time.Second, nil, &cfgRes); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cfgRes["config"], "10.213.0.1") {
		t.Fatalf("unexpected device config: %+v", cfgRes)
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/devices/phone/config", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("expected 400 for mobile device config, got %v", err)
	}

	// Revocation list.
	if err := f.Revoke("laptop"); err != nil {
		t.Fatal(err)
	}
	var revRes struct {
		Revocations []registry.RevokedCert `json:"revocations"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/revocations", nil, 5*time.Second, nil, &revRes); err != nil {
		t.Fatal(err)
	}
	if len(revRes.Revocations) != 1 || revRes.Revocations[0].Name != "laptop" {
		t.Fatalf("unexpected revocations: %+v", revRes.Revocations)
	}

	// Logs tailing.
	if err := os.WriteFile(filepath.Join(f.Root, "serve.log"), []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var logRes struct {
		Name   string   `json:"name"`
		Exists bool     `json:"exists"`
		Lines  []string `json:"lines"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/logs?name=serve&lines=2", nil, 5*time.Second, nil, &logRes); err != nil {
		t.Fatal(err)
	}
	if !logRes.Exists || len(logRes.Lines) != 2 || logRes.Lines[0] != "line2" || logRes.Lines[1] != "line3" {
		t.Fatalf("unexpected log tail: %+v", logRes)
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/logs?name=bogus", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("expected 400 for bogus log name, got %v", err)
	}

	// DDNS & Policy.
	var ddnsRes map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/ddns", nil, 5*time.Second, nil, &ddnsRes); err != nil {
		t.Fatal(err)
	}
	if ddnsRes["configured"] != false {
		t.Fatalf("expected configured=false, got %+v", ddnsRes)
	}
	var polRes map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/ddns/policy?zone_id=Z123ABC&name=home.example.com", nil, 5*time.Second, nil, &polRes); err != nil {
		t.Fatal(err)
	}
	if polRes["Version"] != "2012-10-17" {
		t.Fatalf("unexpected IAM policy: %+v", polRes)
	}

	// Nebula status & restart queue.
	var nebBefore core.NebulaHealthStatus
	if err := client.Call(srv.URL, http.MethodGet, "/v1/nebula/status", nil, 5*time.Second, nil, &nebBefore); err != nil {
		t.Fatal(err)
	}
	if nebBefore.Pending {
		t.Fatalf("expected no pending nebula restart initially, got %+v", nebBefore)
	}
	var nebRestartRes struct {
		Status  string                    `json:"status"`
		Request core.NebulaRestartRequest `json:"request"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/nebula/restart", map[string]string{"reason": "ui test"}, 5*time.Second, nil, &nebRestartRes); err != nil {
		t.Fatal(err)
	}
	if nebRestartRes.Status != "queued" || nebRestartRes.Request.ID == "" || nebRestartRes.Request.By != "lighthouse" || nebRestartRes.Request.Reason != "ui test" {
		t.Fatalf("unexpected nebula restart response: %+v", nebRestartRes)
	}
	var nebAfter core.NebulaHealthStatus
	if err := client.Call(srv.URL, http.MethodGet, "/v1/nebula/status", nil, 5*time.Second, nil, &nebAfter); err != nil {
		t.Fatal(err)
	}
	if !nebAfter.Pending || nebAfter.PendingRequest == nil || nebAfter.PendingRequest.ID != nebRestartRes.Request.ID {
		t.Fatalf("expected pending nebula restart after POST, got %+v", nebAfter)
	}

	// Managed device blocked from all admin endpoints.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	for _, ep := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/v1/join/decode", map[string]string{"block": reqBlock}},
		{http.MethodGet, "/v1/devices/laptop/config", nil},
		{http.MethodGet, "/v1/revocations", nil},
		{http.MethodGet, "/v1/ddns", nil},
		{http.MethodGet, "/v1/ddns/policy?zone_id=Z123ABC&name=home.example.com", nil},
		{http.MethodGet, "/v1/logs?name=serve", nil},
		{http.MethodGet, "/v1/nebula/status", nil},
		{http.MethodPost, "/v1/nebula/restart", map[string]string{}},
	} {
		err := client.Call(srv.URL, ep.method, ep.path, ep.body, 5*time.Second, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Fatalf("managed %s %s expected 403, got %v", ep.method, ep.path, err)
		}
	}
}

func TestSessionNotesEventsAndAdminControls(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	seedTestSession(t, f, "office", "claude", "s1", "idle")
	seedTestSession(t, f, "lighthouse", "codex", "s2", "working")

	// Add a shared note as admin lighthouse and verify no phantom session is created.
	var noteRes struct {
		Note agents.SessionNote `json:"note"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/office:claude:s1/notes", map[string]string{
		"body": "hello from web",
	}, 5*time.Second, nil, &noteRes); err != nil {
		t.Fatalf("POST /v1/sessions/{id}/notes failed: %v", err)
	}
	if noteRes.Note.Author != "lighthouse" || noteRes.Note.Body != "hello from web" {
		t.Fatalf("unexpected note response: %+v", noteRes)
	}

	var listRes struct {
		Sessions []agents.Session `json:"sessions"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sessions?include_closed=true", nil, 5*time.Second, nil, &listRes); err != nil {
		t.Fatal(err)
	}
	for _, a := range listRes.Sessions {
		if a.Device == "lighthouse" && a.Harness != "codex" {
			t.Fatalf("operator note created unexpected session: %+v", a)
		}
	}

	var notesFeed struct {
		Notes []agents.SessionNote `json:"notes"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sessions/office:claude:s1/notes", nil, 5*time.Second, nil, &notesFeed); err != nil {
		t.Fatal(err)
	}
	if len(notesFeed.Notes) != 1 || notesFeed.Notes[0].Body != "hello from web" {
		t.Fatalf("unexpected notes feed: %+v", notesFeed.Notes)
	}

	// Events feed includes both state_update and note_update.
	var eventsFeed struct {
		Events []agents.SessionEvent `json:"events"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sessions/office:claude:s1/events", nil, 5*time.Second, nil, &eventsFeed); err != nil {
		t.Fatal(err)
	}
	if len(eventsFeed.Events) < 2 {
		t.Fatalf("expected >= 2 session events, got %+v", eventsFeed.Events)
	}

	// Admin can rename and close another device's session.
	var renameRes map[string]string
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/office:claude:s1/rename", map[string]string{
		"name": "office-renamed",
	}, 5*time.Second, nil, &renameRes); err != nil {
		t.Fatalf("admin cross-device rename failed: %v", err)
	}
	if renameRes["name"] != "office-renamed" {
		t.Fatalf("unexpected rename response: %+v", renameRes)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/office:claude:s1/close", map[string]string{}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("admin cross-device close failed: %v", err)
	}
	detail, err := f.Agents.GetSession("office:claude:s1")
	if err != nil || detail.State != "closed" || detail.Name != "office-renamed" {
		t.Fatalf("expected closed + renamed session, got %+v, err=%v", detail, err)
	}

	// Managed device cannot rename or close mini's session.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	for _, ep := range []struct {
		path string
		body map[string]string
	}{
		{"/v1/sessions/lighthouse:codex:s2/rename", map[string]string{"name": "hijack"}},
		{"/v1/sessions/lighthouse:codex:s2/close", map[string]string{}},
	} {
		err := client.Call(srv.URL, http.MethodPost, ep.path, ep.body, 5*time.Second, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Fatalf("managed %s on other device expected 403, got %v", ep.path, err)
		}
	}
}

func TestMemoryScopesAndProposalBatch(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)

	for _, up := range []memory.UpsertParams{
		{Scope: "repo:fleet", Key: "k1", Kind: "project", Body: "body 1", EnqueueCurate: new(false)},
		{Scope: "global", Key: "g1", Kind: "preference", Body: "body 2", EnqueueCurate: new(false)},
	} {
		if _, err := f.Memory.Upsert(up); err != nil {
			t.Fatal(err)
		}
	}

	var scopesRes struct {
		Scopes []string `json:"scopes"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/scopes", nil, 5*time.Second, nil, &scopesRes); err != nil {
		t.Fatal(err)
	}
	if len(scopesRes.Scopes) != 2 || scopesRes.Scopes[0] != "global" || scopesRes.Scopes[1] != "repo:fleet" {
		t.Fatalf("unexpected scopes: %+v", scopesRes.Scopes)
	}

	p1, err := f.Memory.CreateProposal(memory.ProposalParams{
		Action: "promote_global", TargetScope: "global", TargetKey: "prop-one",
		Kind: "preference", Tier: "always", Summary: "one", Body: "rule one", Reason: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := f.Memory.CreateProposal(memory.ProposalParams{
		Action: "promote_global", TargetScope: "global", TargetKey: "prop-two",
		Kind: "preference", Tier: "always", Summary: "two", Body: "rule two", Reason: "test",
	})
	if err != nil {
		t.Fatal(err)
	}

	var rejRes map[string]any
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/proposals/batch", map[string]any{
		"ids": []int64{p1.ID}, "decision": "reject",
	}, 5*time.Second, nil, &rejRes); err != nil {
		t.Fatal(err)
	}
	if rejRes["count"] != float64(1) {
		t.Fatalf("expected count=1, got %+v", rejRes)
	}

	var appRes map[string]any
	if err := client.Call(srv.URL, http.MethodPost, "/v1/memory/proposals/batch", map[string]any{
		"all_pending": true, "decision": "approve",
	}, 5*time.Second, nil, &appRes); err != nil {
		t.Fatal(err)
	}
	if appRes["count"] != float64(1) {
		t.Fatalf("expected 1 approved pending proposal, got %+v", appRes)
	}
	if gotP2, err := f.Memory.GetProposal(p2.ID); err != nil || gotP2.Status != "approved" {
		t.Fatalf("expected p2 approved, got %+v, err=%v", gotP2, err)
	}
	if _, err := f.Memory.Get("global", "prop-two", false); err != nil {
		t.Fatalf("expected prop-two memory to be created: %v", err)
	}
}

func TestUsageEndpointsAndOverviewIntegration(t *testing.T) {
	t.Parallel()
	_, srv, _ := setupTestServer(t)

	var postRes struct {
		Usage []agents.HarnessUsage `json:"usage"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/usage", map[string]any{
		"usage": []agents.HarnessUsage{
			{
				Harness: "codex",
				Source:  "codex-app-server",
				Plan:    "pro",
				Status:  "ok",
				Windows: []agents.UsageWindow{{Label: "7d", UsedPercent: 6, WindowMins: 10080}},
			},
		},
	}, 5*time.Second, nil, &postRes); err != nil {
		t.Fatal(err)
	}
	if len(postRes.Usage) != 1 || postRes.Usage[0].Device != "lighthouse" || postRes.Usage[0].Plan != "pro" {
		t.Fatalf("unexpected POST /v1/usage response: %+v", postRes.Usage)
	}

	var getRes struct {
		Usage []agents.HarnessUsage `json:"usage"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/usage", nil, 5*time.Second, nil, &getRes); err != nil {
		t.Fatal(err)
	}
	if len(getRes.Usage) != 1 || getRes.Usage[0].Windows[0].UsedPercent != 6 {
		t.Fatalf("unexpected GET /v1/usage response: %+v", getRes.Usage)
	}

	var ovRes struct {
		Usage []agents.HarnessUsage `json:"usage"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, &ovRes); err != nil {
		t.Fatal(err)
	}
	if len(ovRes.Usage) != 1 || ovRes.Usage[0].Harness != "codex" {
		t.Fatalf("expected usage in GET /v1/overview, got %+v", ovRes.Usage)
	}
}

func TestAgentKillAndKillAllEndpoints(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	for _, tc := range []struct{ dev, harness, id, state string }{
		{"office", "claude", "c1", "working"},
		{"office", "codex", "x1", "working"},
		{"lighthouse", "codex", "x2", "idle"},
		{"lighthouse", "antigravity", "a1", "working"},
	} {
		seedTestSession(t, f, tc.dev, tc.harness, tc.id, tc.state)
	}

	// Managed device cannot close mini's session.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/lighthouse:codex:x2/close", map[string]string{}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed close on other device, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/close-all", map[string]string{"harness": "codex", "device": "lighthouse"}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed close-all on other device, got %v", err)
	}

	// Admin closes single session (office:claude:c1).
	f.IdentifyOverride = nil
	var killRes struct {
		OK        bool   `json:"ok"`
		SessionID string `json:"session_id"`
		Device    string `json:"device"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/office:claude:c1/close", map[string]string{}, 5*time.Second, nil, &killRes); err != nil {
		t.Fatal(err)
	}
	if !killRes.OK || killRes.Device != "office" || killRes.SessionID != "office:claude:c1" {
		t.Fatalf("unexpected close response: %+v", killRes)
	}
	if det, err := f.Agents.GetSession("office:claude:c1"); err != nil || det.State != "closed" {
		t.Fatalf("expected office:claude:c1 closed after close, got %+v err=%v", det, err)
	}

	// Admin closes all codex sessions -> closes x1 & x2, leaves a1 live.
	var kaCodex struct {
		OK      bool     `json:"ok"`
		Harness string   `json:"harness"`
		Closed  int      `json:"closed"`
		Devices []string `json:"devices"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/close-all", map[string]string{"harness": "codex"}, 5*time.Second, nil, &kaCodex); err != nil {
		t.Fatal(err)
	}
	if !kaCodex.OK || kaCodex.Harness != "codex" || kaCodex.Closed != 2 {
		t.Fatalf("unexpected close-all codex response: %+v", kaCodex)
	}
	live, err := f.Agents.ListSessions("", "", "", "", false)
	if err != nil || len(live) != 1 || live[0].SessionID != "lighthouse:antigravity:a1" {
		t.Fatalf("expected only lighthouse:antigravity:a1 left live, got %+v err=%v", live, err)
	}

	// Admin closes all remaining sessions across all harnesses.
	var kaAll struct {
		OK      bool     `json:"ok"`
		Harness string   `json:"harness"`
		Closed  int      `json:"closed"`
		Devices []string `json:"devices"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/close-all", map[string]string{}, 5*time.Second, nil, &kaAll); err != nil {
		t.Fatal(err)
	}
	if !kaAll.OK || kaAll.Harness != "all" || kaAll.Closed != 1 {
		t.Fatalf("unexpected close-all all response: %+v", kaAll)
	}
	liveAfter, err := f.Agents.ListSessions("", "", "", "", false)
	if err != nil || len(liveAfter) != 0 {
		t.Fatalf("expected 0 live agents after close-all, got %+v err=%v", liveAfter, err)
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
	_, srv, _ := setupTestServer(t)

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
}

func TestWebUIPluginIframeEmbedding(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)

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
	f, srv, _ := setupTestServer(t)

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
