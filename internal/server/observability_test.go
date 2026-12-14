package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestObservabilityStatusAndVMUIProxyRoutes(t *testing.T) {
	t.Parallel()
	f, _, _, _, dir := setupTestAssistantServer(t)
	f.AdminToken = "test-admin-secret-obs-0123456"
	_, adminDev := approveTestDevice(t, f, dir, "adminmac", "mac", "admin")
	_, workDev := approveTestDevice(t, f, dir, "workmac", "mac", "managed")
	f.IdentifyOverride = func(string) *registry.Device { return adminDev }
	if err := f.Registry.SetSetting("tls_domain", "mesh.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.EnsureIdentityKey(f.Root); err != nil {
		t.Fatal(err)
	}

	// Seed a spool file under f.Root to verify spool reporting when plugin is uninstalled.
	spool := observability.InspectSpool(f.Root)
	_ = os.MkdirAll(spool.Dir, 0o700)
	if err := os.WriteFile(spool.Path, []byte(`{"ts":"2026-12-12T00:00:00Z","kind":"log","payload":"hi"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(f, true)

	makeAdminReq := func(method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:7443"+target, nil)
		req.Header.Set(adminTokenHeader, f.AdminToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Uninstalled state reports installed=false and spool path/bytes.
	rec := makeAdminReq(http.MethodGet, "/v1/telemetry/observability/status")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status (uninstalled) = %d: %s", rec.Code, rec.Body.String())
	}
	var st observabilityStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Installed || st.SpoolFiles != 1 || st.SpoolBytes == 0 {
		t.Fatalf("unexpected uninstalled status: %+v", st)
	}

	// 2. Install mock observability plugin manifest + healthz/vmui server.
	var sawIdentity atomic.Bool
	mockPlugin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"vm_ok":true,"vl_ok":true,"vmui_path":"/vmui/","vlui_path":"/select/vmui/","tailed_logs":["serve","plugin:slacker"],"scraped_plugins":["slacker"]}`))
		case "/vmui":
			if r.Header.Get(auth.HeaderIdentity) != "" {
				sawIdentity.Store(true)
			}
			http.Redirect(w, r, "/vmui/", http.StatusFound)
		case "/vmui/":
			if r.Header.Get(auth.HeaderIdentity) != "" {
				sawIdentity.Store(true)
			}
			w.Header().Set("X-Frame-Options", "DENY")
			_, _ = w.Write([]byte(`<html>vmui</html>`))
		case "/api/v1/query":
			if r.Header.Get(auth.HeaderIdentity) != "" {
				sawIdentity.Store(true)
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		case "/select/logsql/query":
			if r.Header.Get(auth.HeaderIdentity) != "" {
				sawIdentity.Store(true)
			}
			_, _ = w.Write([]byte(""))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockPlugin.Close()

	plugDir := filepath.Join(f.Root, "plugins", "observability")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{
  "name": "observability",
  "version": "1.158.0",
  "service": {"upstream": "`+mockPlugin.URL+`"},
  "edge": {"subdomain": "observability", "exposure": "mesh_only"}
}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rec2 := makeAdminReq(http.MethodGet, "/v1/telemetry/observability/status")
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET status (installed) = %d: %s", rec2.Code, rec2.Body.String())
	}
	var st2 observabilityStatusResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &st2); err != nil {
		t.Fatal(err)
	}
	if !st2.Installed || !st2.Running || !st2.VMOK || !st2.VLOK {
		t.Fatalf("unexpected installed status: %+v", st2)
	}
	if st2.VMUIURL != "/v1/telemetry/vmui/vmui/" || st2.VLUIURL != "/v1/telemetry/vmui/select/vmui/" {
		t.Fatalf("unexpected VMUI proxy URLs: %+v", st2)
	}
	if st2.VMUIExternal != "https://observability.mesh.example.com/vmui/" || st2.VLUIExternal != "https://observability.mesh.example.com/select/vmui/" {
		t.Fatalf("unexpected external VMUI URLs: %+v", st2)
	}

	// 3. Same-origin VMUI proxy forwards with X-Fleet-Identity, rewrites Location, and sets SAMEORIGIN framing.
	recRedir := makeAdminReq(http.MethodGet, "/v1/telemetry/vmui/vmui")
	if recRedir.Code != http.StatusFound || recRedir.Header().Get("Location") != "/v1/telemetry/vmui/vmui/" {
		t.Fatalf("expected rewritten Location, got code=%d loc=%q", recRedir.Code, recRedir.Header().Get("Location"))
	}
	recVMUI := makeAdminReq(http.MethodGet, "/v1/telemetry/vmui/vmui/")
	if recVMUI.Code != http.StatusOK || !strings.Contains(recVMUI.Body.String(), "vmui") {
		t.Fatalf("GET /v1/telemetry/vmui/vmui/ failed: %d %s", recVMUI.Code, recVMUI.Body.String())
	}
	if got := recVMUI.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("expected X-Frame-Options SAMEORIGIN, got %q", got)
	}
	if got := recVMUI.Header().Get("Content-Security-Policy"); got != vmuiProxyCSP {
		t.Fatalf("expected strict vmuiProxyCSP, got %q", got)
	}
	if got := recVMUI.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options nosniff, got %q", got)
	}
	if got := recVMUI.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("expected Referrer-Policy no-referrer, got %q", got)
	}
	if !sawIdentity.Load() {
		t.Fatalf("expected X-Fleet-Identity forwarded to observability upstream")
	}

	// POST queries (used by VMUI/VictoriaLogs) are allowed; ingest write paths are blocked.
	recPostQuery := makeAdminReq(http.MethodPost, "/v1/telemetry/vmui/api/v1/query")
	if recPostQuery.Code != http.StatusOK {
		t.Fatalf("POST /v1/telemetry/vmui/api/v1/query = %d", recPostQuery.Code)
	}
	recBlockedWrite := makeAdminReq(http.MethodPost, "/v1/telemetry/vmui/api/v1/import/prometheus")
	if recBlockedWrite.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for write import path via vmui proxy, got %d", recBlockedWrite.Code)
	}

	// Non-admin device cannot access VMUI proxy.
	f.IdentifyOverride = func(string) *registry.Device { return workDev }
	recNonAdmin := makeAdminReq(http.MethodGet, "/v1/telemetry/vmui/vmui/")
	if recNonAdmin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin on vmui proxy, got %d", recNonAdmin.Code)
	}

	// Admin can clear leftover spool via POST /v1/telemetry/observability/spool/clear.
	f.IdentifyOverride = func(string) *registry.Device { return adminDev }
	recClear := makeAdminReq(http.MethodPost, "/v1/telemetry/observability/spool/clear")
	if recClear.Code != http.StatusOK {
		t.Fatalf("POST /v1/telemetry/observability/spool/clear = %d: %s", recClear.Code, recClear.Body.String())
	}
	var clearedStatus observabilityStatusResponse
	if err := json.Unmarshal(recClear.Body.Bytes(), &clearedStatus); err != nil {
		t.Fatal(err)
	}
	if clearedStatus.SpoolFiles != 0 || clearedStatus.SpoolBytes != 0 {
		t.Fatalf("expected spool cleared to 0, got %+v", clearedStatus)
	}
}
