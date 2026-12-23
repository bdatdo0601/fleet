package obsplugin

import (
	"net/http"
	"net/http/httptest"
	"strings"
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
	t.Setenv("FLEET_DOMAIN", "fleet.example.com")

	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/vmui/" {
			w.Header().Set("X-Frame-Options", "DENY")
			_, _ = w.Write([]byte(`<html>vmui</html>`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	defer vmSrv.Close()

	h, err := NewProxyHandler(ProxyOpts{
		VMBaseURL: vmSrv.URL,
		VLBaseURL: vmSrv.URL,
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

	// 2. /healthz and direct loopback /mcp stay reachable for probes and assistant.
	recH := httptest.NewRecorder()
	h.ServeHTTP(recH, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recH.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", recH.Code)
	}
	loopMCP := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	recLoopMCP := httptest.NewRecorder()
	h.ServeHTTP(recLoopMCP, loopMCP)
	if recLoopMCP.Code != http.StatusOK {
		t.Fatalf("expected 200 on direct loopback /mcp, got %d", recLoopMCP.Code)
	}

	// 2b. Proxied /mcp requires valid X-Fleet-Identity and personal/admin device.
	proxiedNoAuth := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	proxiedNoAuth.Header.Set("X-Forwarded-Proto", "https")
	recProxiedNoAuth := httptest.NewRecorder()
	h.ServeHTTP(recProxiedNoAuth, proxiedNoAuth)
	if recProxiedNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on proxied /mcp without X-Fleet-Identity, got %d", recProxiedNoAuth.Code)
	}

	workTok, err := auth.SignIdentityJWT(priv, auth.IdentityClaims{
		ActorType: "human",
		Sub:       "u-work",
		Device:    auth.DeviceClaims{Name: "work-mac", IP: "10.213.0.3", Group: "managed", Profile: "work"},
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	proxiedWork := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	proxiedWork.Header.Set("X-Forwarded-Proto", "https")
	proxiedWork.Header.Set(auth.HeaderIdentity, workTok)
	recProxiedWork := httptest.NewRecorder()
	h.ServeHTTP(recProxiedWork, proxiedWork)
	if recProxiedWork.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on proxied /mcp for work/managed device, got %d", recProxiedWork.Code)
	}

	// 3. Valid X-Fleet-Identity JWT unlocks /api/v1/query and proxied /mcp.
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

	proxiedAdmin := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	proxiedAdmin.Header.Set("X-Forwarded-Proto", "https")
	proxiedAdmin.Header.Set(auth.HeaderIdentity, tok)
	recProxiedAdmin := httptest.NewRecorder()
	h.ServeHTTP(recProxiedAdmin, proxiedAdmin)
	if recProxiedAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 on proxied /mcp for admin device, got %d", recProxiedAdmin.Code)
	}

	// 4. VMUI responses allow framing from parent FLEET_DOMAIN and strip restrictive X-Frame-Options.
	vmuiReq := httptest.NewRequest(http.MethodGet, "/vmui/", nil)
	vmuiReq.Header.Set(auth.HeaderIdentity, tok)
	recVMUI := httptest.NewRecorder()
	h.ServeHTTP(recVMUI, vmuiReq)
	if recVMUI.Code != http.StatusOK {
		t.Fatalf("expected 200 on /vmui/, got %d", recVMUI.Code)
	}
	if xfo := recVMUI.Header().Get("X-Frame-Options"); xfo != "" {
		t.Fatalf("expected X-Frame-Options cleared for parent-domain framing, got %q", xfo)
	}
	if csp := recVMUI.Header().Get("Content-Security-Policy"); csp != "frame-ancestors 'self' https://fleet.example.com" {
		t.Fatalf("unexpected VMUI CSP: %q", csp)
	}

	// 5. Work/managed JWT gets 403 on all non-/healthz HTTP routes, not just /mcp.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/query?query=up"},
		{http.MethodGet, "/vmui/"},
		{http.MethodGet, "/flags"},
		{http.MethodGet, "/select/logsql/query?query=*"},
	} {
		wReq := httptest.NewRequest(tc.method, tc.path, nil)
		wReq.Header.Set("X-Forwarded-Proto", "https")
		wReq.Header.Set(auth.HeaderIdentity, workTok)
		wRec := httptest.NewRecorder()
		h.ServeHTTP(wRec, wReq)
		if wRec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for work/managed device on %s %s, got %d", tc.method, tc.path, wRec.Code)
		}
	}

	// 6. Lighthouse service JWT works on /api/v1/query and direct /insert/jsonline, but proxied ingest is forbidden.
	lhTok, err := auth.SignIdentityJWT(priv, auth.IdentityClaims{
		ActorType: "machine",
		Sub:       "fleet-vmui",
		Device:    auth.DeviceClaims{Name: "lighthouse", Group: "lighthouse"},
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	lhReq := httptest.NewRequest(http.MethodGet, "/api/v1/query?query=up", nil)
	lhReq.Header.Set(auth.HeaderIdentity, lhTok)
	lhRec := httptest.NewRecorder()
	h.ServeHTTP(lhRec, lhReq)
	if lhRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for lighthouse service JWT on /api/v1/query, got %d", lhRec.Code)
	}
	pxIngest := httptest.NewRequest(http.MethodPost, "/insert/jsonline", strings.NewReader(`{"_msg":"x"}`+"\n"))
	pxIngest.Header.Set("X-Forwarded-Proto", "https")
	pxIngest.Header.Set(auth.HeaderIdentity, tok)
	pxIngestRec := httptest.NewRecorder()
	h.ServeHTTP(pxIngestRec, pxIngest)
	if pxIngestRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for proxied /insert/jsonline, got %d", pxIngestRec.Code)
	}
}
