package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func TestServerAuthConfigJWKSCLISessionSSHCertAndPocketIDGuard(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	f.EdgeToken = "test-edge-tok"
	_, remoteAdmin := approveTestDevice(t, f, tmp, "laptop", "mac", "admin")

	// Install pocket-id plugin manifest in f.Root.
	pidDir := filepath.Join(f.Root, "plugins", plugins.PocketIDPluginName)
	if err := os.MkdirAll(pidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "manifest.json"),
		[]byte(`{"name":"pocket-id","version":"2.19.3","service":{"upstream":"http://127.0.0.1:1411"},"edge":{"subdomain":"auth","exposure":"mesh_only","auth":{"mode":"none"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Enable core edge auth via PUT /v1/auth/config.
	if err := client.Call(srv.URL, http.MethodPut, "/v1/auth/config", auth.Config{
		Enabled:                true,
		Issuer:                 "https://auth.fleet.example.com",
		ClientID:               "cid-123",
		ClientSecret:           "sec-123",
		RequireCLIAdminSession: true,
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("PUT /v1/auth/config: %v", err)
	}

	// 2. Deleting pocket-id while core edge auth uses it returns 409.
	if err := client.Call(srv.URL, http.MethodDelete, "/v1/plugins/pocket-id", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected 409 blocking pocket-id removal, got %v", err)
	}

	// 3. GET /v1/auth/jwks returns Ed25519 key.
	var jwks struct {
		Keys []map[string]string `json:"keys"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/auth/jwks", nil, 5*time.Second, nil, &jwks); err != nil || len(jwks.Keys) != 1 || jwks.Keys[0]["crv"] != "Ed25519" {
		t.Fatalf("GET /v1/auth/jwks: %+v err=%v", jwks, err)
	}

	// 4. POST /v1/auth/ssh-cert mints OpenSSH user certificate and /v1/sync delivers trust anchors.
	userPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, _ := ssh.NewPublicKey(userPub)
	var certResp auth.SignedSSHUserCert
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/ssh-cert", map[string]any{
		"public_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))),
		"principals": []string{"datdo"},
		"hours":      8,
	}, 5*time.Second, nil, &certResp); err != nil {
		t.Fatalf("POST /v1/auth/ssh-cert: %v", err)
	}
	if !strings.Contains(certResp.Certificate, "-cert-v01@openssh.com ") {
		t.Fatalf("unexpected SSH cert: %+v", certResp)
	}

	var syncRes core.SyncResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sync", nil, 5*time.Second, nil, &syncRes); err != nil {
		t.Fatalf("GET /v1/sync: %v", err)
	}
	if syncRes.AuthIssuer != "https://auth.fleet.example.com" || !strings.Contains(syncRes.IdentityJWKS, "Ed25519") || !strings.HasPrefix(syncRes.SSHUserCAPub, "ssh-ed25519 ") {
		t.Fatalf("expected trust anchors in SyncResult, got %+v", syncRes)
	}

	// 4b. GET /v1/auth/status includes overview metadata (plugins, active device count, callback_url).
	var statusResp struct {
		ActiveDevices  int  `json:"active_devices"`
		RevokedDevices int  `json:"revoked_devices"`
		HasSSHCA       bool `json:"has_ssh_ca"`
		Plugins        []struct {
			Name         string `json:"name"`
			Subdomain    string `json:"subdomain"`
			AuthMode     string `json:"auth_mode"`
			CookieScope  string `json:"cookie_scope"`
			IssuerExempt bool   `json:"issuer_exempt"`
		} `json:"plugins"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/auth/status", nil, 5*time.Second, nil, &statusResp); err != nil {
		t.Fatalf("GET /v1/auth/status: %v", err)
	}
	if statusResp.ActiveDevices == 0 || !statusResp.HasSSHCA || len(statusResp.Plugins) == 0 ||
		statusResp.Plugins[0].Name != plugins.PocketIDPluginName || statusResp.Plugins[0].AuthMode != plugins.EdgeAuthModeNone || !statusResp.Plugins[0].IssuerExempt {
		t.Fatalf("unexpected /v1/auth/status overview payload: %+v", statusResp)
	}

	// 4c. POST /v1/auth/ssh-cert rejects privileged and malformed principals.
	for _, badPrincipal := range []string{"root", "ROOT", "admin", "bad user", "*"} {
		if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/ssh-cert", map[string]any{
			"public_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))),
			"principals": []string{badPrincipal},
			"hours":      8,
		}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "400") {
			t.Fatalf("expected 400 rejecting principal %q, got %v", badPrincipal, err)
		}
	}

	// 5. Remote admin device requires human-authenticated X-Fleet-CLI-Session on all sensitive mutations when RequireCLIAdminSession=true.
	_, targetDev := approveTestDevice(t, f, tmp, "victim", "mac", "managed")
	f.IdentifyOverride = func(string) *registry.Device { return remoteAdmin }
	edgeHeaders := map[string]string{
		tlsdns.HeaderEdgeToken: f.EdgeToken,
		tlsdns.HeaderClientIP:  remoteAdmin.IP,
		"X-Forwarded-Proto":    "https",
	}
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/v1/revoke", map[string]string{"name": targetDev.Name}},
		{http.MethodPut, "/v1/auth/config", auth.Config{Enabled: false}},
		{http.MethodPost, "/v1/auth/ssh-cert", map[string]any{"public_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))), "principals": []string{"datdo"}, "hours": 4}},
		{http.MethodPost, "/v1/recover/approve", core.RecoverOpts{Block: "invalid"}},
		{http.MethodPost, "/v1/set-group", map[string]string{"name": targetDev.Name, "group": "admin"}},
		{http.MethodPost, "/v1/set-profile", map[string]string{"name": targetDev.Name, "profile": "work"}},
		{http.MethodPost, "/v1/set-tags", map[string]any{"name": targetDev.Name, "tags": []string{"lab"}}},
		{http.MethodPost, "/v1/plugins/setup", map[string]string{"name": "demo"}},
		{http.MethodPost, "/v1/plugins/update", map[string]string{"name": "demo"}},
		{http.MethodPut, "/v1/plugins/demo/config", map[string]any{}},
		{http.MethodPost, "/v1/assistant/op-token", map[string]string{"op_ref": "op://a/b/c"}},
		{http.MethodPost, "/v1/assistant/approvals/apr-1/decide", map[string]any{"approve": true}},
	} {
		if err := client.Call(srv.URL, tc.method, tc.path, tc.body, 5*time.Second, edgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "401") {
			t.Fatalf("expected 401 without CLI session token on %s %s, got %v", tc.method, tc.path, err)
		}
	}

	// Remote admin device CANNOT self-mint a CLI session without human OIDC identity (neither unauthenticated nor with machine JWT).
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session", map[string]int{"ttl_minutes": 15}, 5*time.Second, edgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 on unauthenticated remote POST /v1/auth/cli-session, got %v", err)
	}
	priv, _, err := auth.LoadIdentityKey(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	machineJWT, err := auth.SignIdentityJWT(priv, auth.IdentityClaims{
		ActorType:       "machine",
		Device:          auth.DeviceClaims{Name: remoteAdmin.Name, IP: remoteAdmin.IP, Group: "admin"},
		RevocationEpoch: f.CurrentRevocationEpoch(),
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	machineEdgeHeaders := map[string]string{
		tlsdns.HeaderEdgeToken: f.EdgeToken,
		tlsdns.HeaderClientIP:  remoteAdmin.IP,
		"X-Forwarded-Proto":    "https",
		auth.HeaderIdentity:    machineJWT,
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session", map[string]int{"ttl_minutes": 15}, 5*time.Second, machineEdgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 on machine-JWT remote POST /v1/auth/cli-session, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session", map[string]int{"ttl_minutes": -5}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("expected 400 on negative ttl_minutes, got %v", err)
	}

	// Verified human JWT on remote admin device succeeds and mints a CLI session token.
	humanJWT, err := auth.SignIdentityJWT(priv, auth.IdentityClaims{
		ActorType:       "human",
		Sub:             "pocket-user-1",
		Email:           "dat@example.com",
		Groups:          []string{"admin"},
		Device:          auth.DeviceClaims{Name: remoteAdmin.Name, IP: remoteAdmin.IP, Group: "admin"},
		RevocationEpoch: f.CurrentRevocationEpoch(),
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	humanEdgeHeaders := map[string]string{
		tlsdns.HeaderEdgeToken: f.EdgeToken,
		tlsdns.HeaderClientIP:  remoteAdmin.IP,
		"X-Forwarded-Proto":    "https",
		auth.HeaderIdentity:    humanJWT,
	}
	var sessResp struct {
		Token   string `json:"token"`
		Subject string `json:"subject"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session", map[string]int{"ttl_minutes": 15}, 5*time.Second, humanEdgeHeaders, &sessResp); err != nil {
		t.Fatalf("POST /v1/auth/cli-session with human JWT: %v", err)
	}
	if sessResp.Token == "" || sessResp.Subject != "dat@example.com" {
		t.Fatalf("unexpected CLI session response: %+v", sessResp)
	}
	// 6. Browser-OIDC challenge flow for remote CLI login (/v1/auth/cli-session/start -> /auth/cli-approve -> /v1/auth/cli-session/poll).
	var startResp struct {
		ChallengeID  string `json:"challenge_id"`
		Secret       string `json:"secret"`
		AuthorizeURL string `json:"authorize_url"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session/start", map[string]int{"ttl_minutes": 20}, 5*time.Second, machineEdgeHeaders, &startResp); err != nil {
		t.Fatalf("POST /v1/auth/cli-session/start: %v", err)
	}
	if startResp.ChallengeID == "" || startResp.Secret == "" || !strings.Contains(startResp.AuthorizeURL, "/auth/cli-approve?challenge=") {
		t.Fatalf("unexpected start response: %+v", startResp)
	}
	var pollPending struct {
		Status string `json:"status"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session/poll", map[string]string{
		"challenge_id": startResp.ChallengeID,
		"secret":       startResp.Secret,
	}, 5*time.Second, machineEdgeHeaders, &pollPending); err != nil || pollPending.Status != "pending" {
		t.Fatalf("expected pending poll status, got %+v err=%v", pollPending, err)
	}

	// GET /auth/cli-approve rejects machine JWT with 401 and renders CSRF form for human JWT without approving.
	httpClient := &http.Client{Timeout: 5 * time.Second}
	parsedSrv, _ := url.Parse(srv.URL)
	approveURL := srv.URL + "/auth/cli-approve?challenge=" + url.QueryEscape(startResp.ChallengeID)
	unauthReq, _ := http.NewRequest(http.MethodGet, approveURL, nil)
	for k, v := range machineEdgeHeaders {
		unauthReq.Header.Set(k, v)
	}
	unauthResp, err := httpClient.Do(unauthReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on GET /auth/cli-approve with machine JWT, got %d", unauthResp.StatusCode)
	}

	authReq, _ := http.NewRequest(http.MethodGet, approveURL, nil)
	for k, v := range humanEdgeHeaders {
		authReq.Header.Set(k, v)
	}
	authResp, err := httpClient.Do(authReq)
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(authResp.Body)
	_ = authResp.Body.Close()
	if authResp.StatusCode != http.StatusOK || !strings.Contains(string(pageBytes), remoteAdmin.Name) {
		t.Fatalf("expected 200 approval page containing device name, got %d %q", authResp.StatusCode, string(pageBytes))
	}
	if got := authResp.Header.Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("expected Referrer-Policy=same-origin on /auth/cli-approve, got %q", got)
	}
	csrfMatch := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(string(pageBytes))
	if len(csrfMatch) != 2 {
		t.Fatalf("expected csrf_token input in approval page: %s", string(pageBytes))
	}
	csrfTok := csrfMatch[1]

	// POST /auth/cli-approve rejects bad CSRF token with 403.
	badForm := url.Values{"challenge_id": {startResp.ChallengeID}, "csrf_token": {"wrong-csrf"}, "decision": {"approve"}}
	badPostReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/auth/cli-approve", strings.NewReader(badForm.Encode()))
	badPostReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badPostReq.Header.Set("Origin", "https://"+parsedSrv.Host)
	badPostReq.Header.Set("Sec-Fetch-Site", "same-origin")
	for k, v := range humanEdgeHeaders {
		badPostReq.Header.Set(k, v)
	}
	badPostResp, err := httpClient.Do(badPostReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badPostResp.Body.Close()
	if badPostResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on bad CSRF token, got %d", badPostResp.StatusCode)
	}

	// Valid POST /auth/cli-approve approves the challenge.
	goodForm := url.Values{"challenge_id": {startResp.ChallengeID}, "csrf_token": {csrfTok}, "decision": {"approve"}}
	goodPostReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/auth/cli-approve", strings.NewReader(goodForm.Encode()))
	goodPostReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	goodPostReq.Header.Set("Origin", "https://"+parsedSrv.Host)
	goodPostReq.Header.Set("Sec-Fetch-Site", "same-origin")
	for k, v := range humanEdgeHeaders {
		goodPostReq.Header.Set(k, v)
	}
	goodPostResp, err := httpClient.Do(goodPostReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = goodPostResp.Body.Close()
	if goodPostResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid POST /auth/cli-approve, got %d", goodPostResp.StatusCode)
	}

	// Poll with wrong secret fails 403 without consuming the challenge.
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session/poll", map[string]string{
		"challenge_id": startResp.ChallengeID,
		"secret":       "wrong-secret",
	}, 5*time.Second, machineEdgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 on wrong challenge secret, got %v", err)
	}

	// Poll with right secret returns token once, then removes challenge.
	var pollApproved struct {
		Status  string `json:"status"`
		Token   string `json:"token"`
		Subject string `json:"subject"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session/poll", map[string]string{
		"challenge_id": startResp.ChallengeID,
		"secret":       startResp.Secret,
	}, 5*time.Second, machineEdgeHeaders, &pollApproved); err != nil || pollApproved.Status != "approved" || pollApproved.Token == "" || pollApproved.Subject != "dat@example.com" {
		t.Fatalf("expected approved poll token, got %+v err=%v", pollApproved, err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session/poll", map[string]string{
		"challenge_id": startResp.ChallengeID,
		"secret":       startResp.Secret,
	}, 5*time.Second, machineEdgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expected 404 after one-time poll pickup, got %v", err)
	}

	// 7. Execute sensitive mutation using the human-authenticated CLI session token.
	edgeHeadersWithCLI := map[string]string{
		tlsdns.HeaderEdgeToken: f.EdgeToken,
		tlsdns.HeaderClientIP:  remoteAdmin.IP,
		"X-Forwarded-Proto":    "https",
		auth.HeaderCLISession:  pollApproved.Token,
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/revoke", map[string]string{"name": targetDev.Name}, 5*time.Second, edgeHeadersWithCLI, nil); err != nil {
		t.Fatalf("expected revoke with valid CLI session token to succeed, got %v", err)
	}
}

func TestServerRecoverApproveSecurityChecks(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)

	// Generate keypair for "remote-mac" and approve it.
	keyPath := filepath.Join(tmp, "remote.key")
	pubPath := filepath.Join(tmp, "remote.pub")
	if err := pki.Keygen(keyPath, pubPath); err != nil {
		t.Fatal(err)
	}
	pubRaw, _ := os.ReadFile(pubPath)
	if _, err := f.Approve(core.ApproveOpts{
		Name:       "remote-mac",
		Pubkey:     string(pubRaw),
		Kind:       "mac",
		Group:      "managed",
		Profile:    "work",
		Passphrase: testPass,
	}); err != nil {
		t.Fatal(err)
	}

	reqBlock, err := codes.Encode(codes.RecoverRequest, core.RecoverRequestPayload{
		Name:   "remote-mac",
		Pubkey: string(pubRaw),
		Reason: "cert-expired",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Valid recovery succeeds and produces FLEET RECOVER RESPONSE.
	var res core.ApproveResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/recover/approve", core.RecoverOpts{
		Block:      reqBlock,
		Passphrase: testPass,
	}, 5*time.Second, nil, &res); err != nil {
		t.Fatalf("POST /v1/recover/approve: %v", err)
	}
	if !strings.Contains(res.ResponseBlock, "-----BEGIN FLEET RECOVER RESPONSE-----") || res.Group != "managed" {
		t.Fatalf("unexpected recover response: %+v", res)
	}

	// 2. Mismatched public key fails with 409 unless allow_new_key=true.
	_, otherPubPath := filepath.Join(tmp, "other.key"), filepath.Join(tmp, "other.pub")
	if err := pki.Keygen(filepath.Join(tmp, "other.key"), otherPubPath); err != nil {
		t.Fatal(err)
	}
	otherPubRaw, _ := os.ReadFile(otherPubPath)
	badKeyBlock, _ := codes.Encode(codes.RecoverRequest, core.RecoverRequestPayload{
		Name:   "remote-mac",
		Pubkey: string(otherPubRaw),
	})
	if err := client.Call(srv.URL, http.MethodPost, "/v1/recover/approve", core.RecoverOpts{
		Block:      badKeyBlock,
		Passphrase: testPass,
	}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected 409 on mismatched pubkey, got %v", err)
	}

	// 3. Revoked device is rejected with 403 and can never recover.
	if err := f.Revoke("remote-mac"); err != nil {
		t.Fatal(err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/recover/approve", core.RecoverOpts{
		Block:      reqBlock,
		Passphrase: testPass,
	}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 for revoked device recovery, got %v", err)
	}
}

func TestHardeningCertRenewAndWatchAssistantAllowlist(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	f.EdgeToken = "edge-tok-test"

	// 1. POST /v1/settings/hardening toggles flags and returns updated state.
	var hardenResp struct {
		OK             bool `json:"ok"`
		TLSEnforced    bool `json:"tls_enforced"`
		SSHVNCDisabled bool `json:"ssh_vnc_disabled"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/settings/hardening", map[string]bool{
		"tls_enforced":     true,
		"ssh_vnc_disabled": true,
	}, 5*time.Second, nil, &hardenResp); err != nil {
		t.Fatalf("POST /v1/settings/hardening: %v", err)
	}
	if !hardenResp.OK || !hardenResp.TLSEnforced || !hardenResp.SSHVNCDisabled {
		t.Fatalf("unexpected hardening response: %+v", hardenResp)
	}

	// 2. POST /v1/cert/renew is registered as a sensitive CLI admin mutation and renews active device.
	req := httptest.NewRequest(http.MethodPost, "/v1/cert/renew", nil)
	if !isSensitiveCLIAdminMutation(req) {
		t.Fatal("expected POST /v1/cert/renew to require CLI admin session when enabled")
	}
	_, mac := approveTestDevice(t, f, tmp, "renew-mac", "mac", "managed")
	var renewed core.ApproveResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/cert/renew", core.RenewCertOpts{
		Name:       mac.Name,
		Passphrase: testPass,
	}, 5*time.Second, nil, &renewed); err != nil {
		t.Fatalf("POST /v1/cert/renew: %v", err)
	}
	if renewed.Name != mac.Name || renewed.IP != mac.IP || renewed.Cert == "" {
		t.Fatalf("unexpected renew response: %+v", renewed)
	}

	// 3. mobile-watch allowlist on assistant proxy routes.
	_, watchDev := approveTestDevice(t, f, tmp, "apple-watch", "mobile", "mobile-watch")
	stubBridge := &AssistantBridge{Fleet: f}
	authMux := http.NewServeMux()
	registerAssistantProxyRoutes(authMux, stubBridge, false, func(adminOnly bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if adminOnly && !core.IsAdmin(watchDev) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
				return
			}
			if err := fn(w, r, watchDev); err != nil {
				handleError(w, r, err, true)
			}
		}
	})
	// Allowed watch paths pass the RBAC check (503 from nil proxy, not 403).
	for _, p := range []string{"/v1/assistant/voice", "/v1/assistant/voice/start", "/v1/assistant/approvals", "/v1/assistant/approvals/123", "/v1/assistant/tts"} {
		rr := httptest.NewRecorder()
		authMux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, p, nil))
		if rr.Code == http.StatusForbidden {
			t.Fatalf("expected mobile-watch allowed past RBAC on %s, got 403", p)
		}
	}
	// Disallowed watch paths return 403.
	for _, p := range []string{"/v1/assistant/chat", "/v1/assistant/memory", "/v1/assistant/op-token", "/v1/assistant/approvals/123/decide"} {
		rr := httptest.NewRecorder()
		authMux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, p, nil))
		if rr.Code != http.StatusForbidden {
			t.Fatalf("expected mobile-watch 403 on %s, got %d", p, rr.Code)
		}
	}

	// 4. cli-session/start rejects managed and mobile-watch devices with 403.
	f.IdentifyOverride = func(string) *registry.Device { return watchDev }
	edgeHeaders := map[string]string{
		tlsdns.HeaderEdgeToken: f.EdgeToken,
		tlsdns.HeaderClientIP:  watchDev.IP,
		"X-Forwarded-Proto":    "https",
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session/start", map[string]int{"ttl_minutes": 10}, 5*time.Second, edgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 for mobile-watch on /v1/auth/cli-session/start, got %v", err)
	}
}

func TestStrictLoopbackRequiresEdgeToken(t *testing.T) {
	t.Parallel()
	f, srv, _ := setupTestServer(t)
	f.EdgeToken = "strict-edge-tok"

	// 1. Pre-isolation mode (default): legacy direct loopback remains allowed for Stage 4A rollout.
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("expected pre-isolation loopback GET /v1/overview to succeed, got %v", err)
	}

	// 2. Isolated mode (StrictLoopbackEdgeToken / loopback_edge_token_only=true): bare loopback returns 403.
	if err := f.SetLoopbackEdgeTokenOnly(true); err != nil {
		t.Fatal(err)
	}
	if !f.StrictLoopbackEdgeTokenEnabled() {
		t.Fatal("expected StrictLoopbackEdgeTokenEnabled() true after setting loopback_edge_token_only=true")
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 for direct loopback without edge token in strict mode, got %v", err)
	}

	// 3. Loopback carrying valid X-Fleet-Edge-Token + X-Fleet-Client-IP succeeds.
	edgeHeaders := map[string]string{
		tlsdns.HeaderEdgeToken: f.EdgeToken,
		tlsdns.HeaderClientIP:  "127.0.0.1",
		"X-Forwarded-Proto":    "https",
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, edgeHeaders, nil); err != nil {
		t.Fatalf("expected edge-token loopback GET /v1/overview to succeed in strict mode, got %v", err)
	}
}
