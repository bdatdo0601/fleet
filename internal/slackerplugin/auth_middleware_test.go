package slackerplugin

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
)

func TestPluginServerRejectsUnsignedLoopbackWhenAuthRequired(t *testing.T) {
	priv, pub, err := auth.EnsureIdentityKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_AUTH_REQUIRED", "true")
	t.Setenv("FLEET_IDENTITY_PUBKEY", auth.EncodePublicKeyBase64(pub))

	store, err := Open(filepath.Join(t.TempDir(), "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	srv := NewPluginServer(store, nil, nil, "test")
	h := srv.Handler()

	// 1. Unsigned /api/status rejected with 401.
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec1.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without X-Fleet-Identity, got %d", rec1.Code)
	}

	// 2. /healthz stays open without JWT.
	recHealth := httptest.NewRecorder()
	h.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recHealth.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", recHealth.Code)
	}

	// 3. Valid X-Fleet-Identity JWT unlocks /api/status.
	tok, err := auth.SignIdentityJWT(priv, auth.IdentityClaims{
		ActorType: "human",
		Sub:       "u1",
		Device:    auth.DeviceClaims{Name: "laptop", IP: "10.213.0.2", Group: "admin"},
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	reqAuthed := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	reqAuthed.Header.Set(auth.HeaderIdentity, tok)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, reqAuthed)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid X-Fleet-Identity, got %d", rec2.Code)
	}

	// 4. Proxied /webhooks/fleet and /events/stream are forbidden, and proxied /mcp enforces JWT + ignores X-Fleet-Caller-Group.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/webhooks/fleet"},
		{http.MethodGet, "/events/stream"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set(auth.HeaderIdentity, tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for proxied %s %s, got %d", tc.method, tc.path, rec.Code)
		}
	}

	mcpBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_status","arguments":{}}}`
	proxiedMCPNoAuth := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(mcpBody))
	proxiedMCPNoAuth.Header.Set("X-Forwarded-Proto", "https")
	proxiedMCPNoAuth.Header.Set("X-Fleet-Caller-Group", "admin")
	recMCPNoAuth := httptest.NewRecorder()
	h.ServeHTTP(recMCPNoAuth, proxiedMCPNoAuth)
	if recMCPNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on proxied /mcp without JWT, got %d", recMCPNoAuth.Code)
	}

	managedTok, err := auth.SignIdentityJWT(priv, auth.IdentityClaims{
		ActorType: "human",
		Sub:       "u-managed",
		Device:    auth.DeviceClaims{Name: "managed-mac", IP: "10.213.0.4", Group: "managed", Profile: "work"},
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	spoofedMCP := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(mcpBody))
	spoofedMCP.Header.Set("X-Forwarded-Proto", "https")
	spoofedMCP.Header.Set(auth.HeaderIdentity, managedTok)
	spoofedMCP.Header.Set("X-Fleet-Caller-Group", "admin")
	recSpoofed := httptest.NewRecorder()
	h.ServeHTTP(recSpoofed, spoofedMCP)
	if recSpoofed.Code != http.StatusOK || !strings.Contains(recSpoofed.Body.String(), "admin role required") {
		t.Fatalf("expected admin role denied when JWT group is managed despite spoofed header, got %d %s", recSpoofed.Code, recSpoofed.Body.String())
	}
}
