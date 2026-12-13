package obsplugin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
)

func TestObsPluginProxyRejectsUnsignedLoopbackWhenAuthRequired(t *testing.T) {
	priv, pub, err := auth.EnsureIdentityKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_AUTH_REQUIRED", "true")
	t.Setenv("FLEET_IDENTITY_PUBKEY", auth.EncodePublicKeyBase64(pub))

	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	defer vmSrv.Close()

	h, err := NewProxyHandler(ProxyOpts{
		VMBaseURL:     vmSrv.URL,
		VLBaseURL:     vmSrv.URL,
		PersesBaseURL: vmSrv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Direct loopback UI/query without X-Fleet-Identity returns 401.
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/v1/query?query=up", nil))
	if rec1.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without X-Fleet-Identity, got %d", rec1.Code)
	}

	// 2. /healthz and /mcp stay reachable for probes and assistant.
	recH := httptest.NewRecorder()
	h.ServeHTTP(recH, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recH.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", recH.Code)
	}

	// 3. Valid X-Fleet-Identity JWT unlocks /api/v1/query.
	tok, err := auth.SignIdentityJWT(priv, auth.IdentityClaims{
		ActorType: "human",
		Sub:       "u1",
		Device:    auth.DeviceClaims{Name: "laptop", IP: "10.213.0.2", Group: "admin"},
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/query?query=up", nil)
	req2.Header.Set(auth.HeaderIdentity, tok)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid X-Fleet-Identity, got %d", rec2.Code)
	}
}
