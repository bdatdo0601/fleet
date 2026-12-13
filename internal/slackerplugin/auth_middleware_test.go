package slackerplugin

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
}
