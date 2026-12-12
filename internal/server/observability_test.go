package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestObservabilityStatusAndPersesStopRoutes(t *testing.T) {
	t.Parallel()
	f, _, _, _, dir := setupTestAssistantServer(t)
	f.AdminToken = "test-admin-secret-obs-0123456"
	_, adminDev := approveTestDevice(t, f, dir, "adminmac", "mac", "admin")
	f.IdentifyOverride = func(string) *registry.Device { return adminDev }
	if err := f.Registry.SetSetting("tls_domain", "mesh.example.com"); err != nil {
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

	// 2. Install mock observability plugin manifest + healthz server.
	var stopCalls atomic.Int32
	mockPlugin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"vm_ok":true,"vl_ok":true,"perses_running":true,"idle_timeout":"10m","tailed_logs":["serve","plugin:slacker"],"scraped_plugins":["slacker"]}`))
		case "/internal/perses/stop":
			stopCalls.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"stopped":true}`))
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
	if !st2.Installed || !st2.Running || !st2.VMOK || !st2.VLOK || !st2.PersesRunning {
		t.Fatalf("unexpected installed status: %+v", st2)
	}
	if st2.URL != "https://observability.mesh.example.com" || len(st2.Dashboards) != 6 {
		t.Fatalf("unexpected dashboard URLs: %+v", st2)
	}

	recStop := makeAdminReq(http.MethodPost, "/v1/telemetry/observability/perses/stop")
	if recStop.Code != http.StatusOK || stopCalls.Load() != 1 {
		t.Fatalf("POST perses/stop failed: code=%d calls=%d body=%s", recStop.Code, stopCalls.Load(), recStop.Body.String())
	}
}
