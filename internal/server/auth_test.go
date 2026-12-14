package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"os"
	"path/filepath"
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

	// 5. Remote admin device requires human OIDC identity for /v1/auth/cli-session and X-Fleet-CLI-Session on sensitive mutations.
	_, targetDev := approveTestDevice(t, f, tmp, "victim", "mac", "managed")
	f.IdentifyOverride = func(string) *registry.Device { return remoteAdmin }
	edgeHeaders := map[string]string{
		tlsdns.HeaderEdgeToken: f.EdgeToken,
		tlsdns.HeaderClientIP:  remoteAdmin.IP,
		"X-Forwarded-Proto":    "https",
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/revoke", map[string]string{"name": targetDev.Name}, 5*time.Second, edgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 without CLI session token, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPut, "/v1/auth/config", auth.Config{Enabled: false}, 5*time.Second, edgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 on PUT /v1/auth/config without CLI session token, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/ssh-cert", map[string]any{
		"public_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))),
		"principals": []string{"datdo"},
	}, 5*time.Second, edgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 on POST /v1/auth/ssh-cert without CLI session token, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/set-group", map[string]string{"name": targetDev.Name, "group": "admin"}, 5*time.Second, edgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 on POST /v1/set-group without CLI session token, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/recover/approve", map[string]string{"block": "x"}, 5*time.Second, edgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 on POST /v1/recover/approve without CLI session token, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session", map[string]int{"ttl_minutes": 15}, 5*time.Second, edgeHeaders, nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 on remote POST /v1/auth/cli-session without human OIDC JWT, got %v", err)
	}

	idPriv, _, err := auth.LoadIdentityKey(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	humanJWT, err := auth.SignIdentityJWT(idPriv, auth.IdentityClaims{
		ActorType: "human",
		Sub:       "user-1",
		Email:     "dat@example.com",
		Groups:    []string{"admin"},
		Device: auth.DeviceClaims{
			Name:  remoteAdmin.Name,
			IP:    remoteAdmin.IP,
			Group: "admin",
		},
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
		Token string `json:"token"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/auth/cli-session", map[string]int{"ttl_minutes": 15}, 5*time.Second, humanEdgeHeaders, &sessResp); err != nil {
		t.Fatalf("POST /v1/auth/cli-session with human OIDC JWT: %v", err)
	}
	edgeHeadersWithCLI := map[string]string{
		tlsdns.HeaderEdgeToken: f.EdgeToken,
		tlsdns.HeaderClientIP:  remoteAdmin.IP,
		"X-Forwarded-Proto":    "https",
		auth.HeaderCLISession:  sessResp.Token,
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
