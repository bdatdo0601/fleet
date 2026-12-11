package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func TestPluginRoutesAuthAndLifecycle(t *testing.T) {
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	f.EdgeToken = "test-edge-token"
	nonAdminHdrs := map[string]string{
		tlsdns.HeaderEdgeToken: "test-edge-token",
		tlsdns.HeaderClientIP:  office.IP,
	}

	var agentInstalls []string
	var agentRestarts []string
	var agentUninstalls []string
	storedSecrets := map[string]string{}

	origInstall := pluginInstallAgentFn
	origRestart := pluginRestartAgentFn
	origUninstall := pluginUninstallAgentFn
	origRunner := pluginOnboardRunner
	origFetcher := pluginReleaseFetcher
	t.Cleanup(func() {
		pluginInstallAgentFn = origInstall
		pluginRestartAgentFn = origRestart
		pluginUninstallAgentFn = origUninstall
		pluginOnboardRunner = origRunner
		pluginReleaseFetcher = origFetcher
	})

	pluginInstallAgentFn = func(_ string, inst plugins.InstalledPlugin) error {
		agentInstalls = append(agentInstalls, inst.Manifest.Name)
		return nil
	}
	pluginRestartAgentFn = func(_ string, inst plugins.InstalledPlugin) error {
		agentRestarts = append(agentRestarts, inst.Manifest.Name)
		return nil
	}
	pluginUninstallAgentFn = func(_ string, name string) error {
		agentUninstalls = append(agentUninstalls, name)
		return nil
	}
	pluginOnboardRunner = func(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
		if name != "op" || len(args) == 0 {
			return nil, nil, errors.New("unexpected command")
		}
		switch args[0] {
		case "whoami":
			return []byte(`{"user":"service"}`), nil, nil
		case "vault":
			return []byte(`{"name":"CustomVault"}`), nil, nil
		case "item":
			if args[1] == "get" {
				if len(storedSecrets) == 0 {
					return nil, []byte("not found"), errors.New("exit 1")
				}
				type opField struct {
					ID    string `json:"id"`
					Label string `json:"label"`
					Value string `json:"value"`
				}
				fields := make([]opField, 0, len(storedSecrets))
				for k, v := range storedSecrets {
					fields = append(fields, opField{ID: k, Label: k, Value: v})
				}
				b, _ := json.Marshal(map[string]any{"id": "item-1", "fields": fields})
				return b, nil, nil
			}
			for _, a := range args {
				if k, v, ok := strings.Cut(a, "="); ok {
					fieldName, _, _ := strings.Cut(k, "[")
					storedSecrets[fieldName] = v
				}
			}
			return []byte(`{"id":"item-1"}`), nil, nil
		case "read":
			return nil, []byte("unexpected op read call"), errors.New("unexpected op read")
		}
		return nil, nil, errors.New("unexpected op args")
	}

	var healthy atomic.Bool
	healthy.Store(true)
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		if healthy.Load() {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer upstreamSrv.Close()

	// Build a valid local plugin directory with skills, schemas, and secrets.
	srcDir := filepath.Join(t.TempDir(), "studio")
	skillDir := filepath.Join(srcDir, "skills", "studio")
	schemasDir := filepath.Join(srcDir, "schemas")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(schemasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: studio\ndescription: test\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(schemasDir, "note.schema.json"), []byte(`{"type":"object","properties":{"title":{"type":"string"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "studio",
  "version": "1.2.0",
  "service": { "upstream": "` + upstreamSrv.URL + `", "health": "/healthz", "command": ["echo", "hi"] },
  "edge": { "subdomain": "studio", "exposure": "mesh_only" },
  "secrets": {
    "vault": "FleetAgent",
    "item": "plugin-studio",
    "fields": [
      { "env": "STUDIO_API_KEY", "field": "api_key", "required": true }
    ]
  },
  "storage": {
    "collections": {
      "notes": { "schema": "schemas/note.schema.json" }
    }
  },
  "skills": ["./skills/studio"]
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	bundle, _, err := plugins.PackLocalBundle(srcDir)
	if err != nil {
		t.Fatalf("PackLocalBundle failed: %v", err)
	}

	// 1. Managed (non-admin) device can read /v1/plugins and /v1/plugins/doctor, but gets 403 on mutations.
	st, _, body := doRawReq(t, srv.URL+"/v1/plugins", http.MethodGet, "", nonAdminHdrs, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"plugins":[]`) {
		t.Fatalf("expected empty plugin list for managed device, got %d body=%s", st, string(body))
	}
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/v1/plugins/install", `{"target":"pocket-id"}`},
		{http.MethodPost, "/v1/plugins/setup", `{"target":"studio"}`},
		{http.MethodPost, "/v1/plugins/update", `{}`},
		{http.MethodPost, "/v1/plugins/studio/restart", ""},
		{http.MethodDelete, "/v1/plugins/studio", ""},
	} {
		st, _, _ = doRawReq(t, srv.URL+tc.path, tc.method, tc.body, nonAdminHdrs, "")
		if st != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin %s %s, got %d", tc.method, tc.path, st)
		}
	}

	// 2. JSON install rejects local filesystem path strings with 400.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/install", http.MethodPost, `{"target":"/tmp/local-plugin"}`, nil, "")
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for local path install JSON, got %d body=%s", st, string(body))
	}

	// 3. Admin uploads gzip bundle with ?no_service=1.
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/plugins/install?no_service=1", bytes.NewReader(bundle))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bundle install failed: status=%d body=%s", resp.StatusCode, string(respBody))
	}
	if len(agentInstalls) != 0 {
		t.Fatalf("expected no_service=1 to defer LaunchAgent install, got %+v", agentInstalls)
	}

	// 4. Non-admin can read list, get, and doctor.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins", http.MethodGet, "", nonAdminHdrs, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"studio"`) {
		t.Fatalf("GET /v1/plugins failed: status=%d body=%s", st, string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/studio", http.MethodGet, "", nonAdminHdrs, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"version":"1.2.0"`) {
		t.Fatalf("GET /v1/plugins/studio failed: status=%d body=%s", st, string(body))
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/plugins/missing", http.MethodGet, "", nonAdminHdrs, "")
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 for missing plugin, got %d", st)
	}

	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/doctor?name=studio", http.MethodGet, "", nonAdminHdrs, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"healthy":true`) {
		t.Fatalf("GET /v1/plugins/doctor healthy failed: status=%d body=%s", st, string(body))
	}
	healthy.Store(false)
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/doctor", http.MethodGet, "", nonAdminHdrs, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"healthy":false`) {
		t.Fatalf("GET /v1/plugins/doctor unhealthy failed: status=%d body=%s", st, string(body))
	}

	// 5. Setup without required overrides returns 422 with missing_fields, then succeeds with overrides + start_service.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/setup", http.MethodPost, `{"target":"studio","vault":"CustomVault","item":"custom-studio"}`, nil, "")
	if st != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 missing_fields, got %d body=%s", st, string(body))
	}
	var missingResp struct {
		Error         string                    `json:"error"`
		MissingFields []plugins.SecretFieldSpec `json:"missing_fields"`
	}
	if err := json.Unmarshal(body, &missingResp); err != nil || len(missingResp.MissingFields) != 1 || missingResp.MissingFields[0].Field != "api_key" {
		t.Fatalf("unexpected 422 payload: %s err=%v", string(body), err)
	}

	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/setup", http.MethodPost,
		`{"target":"studio","vault":"CustomVault","item":"custom-studio","overrides":{"api_key":"secret-123"},"start_service":true}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"vault":"CustomVault"`) {
		t.Fatalf("setup retry failed: status=%d body=%s", st, string(body))
	}
	if len(agentInstalls) != 1 || agentInstalls[0] != "studio" {
		t.Fatalf("expected start_service to install LaunchAgent once, got %+v", agentInstalls)
	}
	reloaded, err := plugins.LoadOne(f.Root, "studio")
	if err != nil || reloaded.Manifest.Secrets.Vault != "CustomVault" || reloaded.Manifest.Secrets.Item != "custom-studio" {
		t.Fatalf("expected persisted secrets vault/item override, got %+v err=%v", reloaded.Manifest.Secrets, err)
	}

	// 6. Open plugin store handle, run update (no-op for local), then delete plugin and verify store handle closes cleanly.
	st, _, _ = doRawReq(t, srv.URL+"/v1/plugins/studio/store/collections", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("expected open store collections 200, got %d", st)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/update", http.MethodPost, `{"name":"studio"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"updated":false`) {
		t.Fatalf("POST /v1/plugins/update failed: status=%d body=%s", st, string(body))
	}

	// Restart service plugin succeeds, missing plugin returns 404, non-service plugin returns 400.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/studio/restart", http.MethodPost, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"restarted":true`) || !strings.Contains(string(body), `"name":"studio"`) {
		t.Fatalf("POST /v1/plugins/studio/restart failed: status=%d body=%s", st, string(body))
	}
	if len(agentRestarts) != 1 || agentRestarts[0] != "studio" {
		t.Fatalf("expected RestartUserAgent hook to run for studio, got %+v", agentRestarts)
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/plugins/nonexistent/restart", http.MethodPost, "", nil, "")
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent plugin restart, got %d", st)
	}
	noSvcDir := filepath.Join(t.TempDir(), "nosvc")
	if err := os.MkdirAll(noSvcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noSvcDir, "manifest.json"), []byte(`{"name":"nosvc","version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, noSvcDir); err != nil {
		t.Fatalf("install nosvc failed: %v", err)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/nosvc/restart", http.MethodPost, "", nil, "")
	if st != http.StatusBadRequest || !strings.Contains(string(body), "does not define a runnable service") {
		t.Fatalf("expected 400 for non-service plugin restart, got %d body=%s", st, string(body))
	}

	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/studio", http.MethodDelete, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"removed":true`) {
		t.Fatalf("DELETE /v1/plugins/studio failed: status=%d body=%s", st, string(body))
	}
	if len(agentUninstalls) != 1 || agentUninstalls[0] != "studio" {
		t.Fatalf("expected UninstallUserAgent hook to run for studio, got %+v", agentUninstalls)
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/plugins/studio/store/collections", http.MethodGet, "", nil, "")
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 from plugin store after plugin removal, got %d", st)
	}
}

func TestPluginOverviewSummaryAndLogs(t *testing.T) {
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	f.EdgeToken = "test-edge-token"
	nonAdminHdrs := map[string]string{
		tlsdns.HeaderEdgeToken: "test-edge-token",
		tlsdns.HeaderClientIP:  office.IP,
	}

	srcDir := filepath.Join(t.TempDir(), "notes")
	schemasDir := filepath.Join(srcDir, "schemas")
	if err := os.MkdirAll(schemasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(schemasDir, "item.schema.json"), []byte(`{"type":"object"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "notes",
  "version": "1.0.0",
  "service": { "upstream": "http://127.0.0.1:19999", "health": "/healthz", "command": ["echo", "hi"] },
  "edge": { "subdomain": "notes" },
  "mcp": { "url": "http://127.0.0.1:19999/mcp" },
  "storage": { "collections": { "items": { "schema": "schemas/item.schema.json" } } }
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, srcDir); err != nil {
		t.Fatalf("install plugin failed: %v", err)
	}

	// Overview includes plugin counts for both admin and managed callers.
	for _, hdrs := range []map[string]string{nil, nonAdminHdrs} {
		st, _, body := doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", hdrs, "")
		if st != http.StatusOK {
			t.Fatalf("GET /v1/overview failed: status=%d body=%s", st, string(body))
		}
		var ov struct {
			Plugins struct {
				Installed   int `json:"installed"`
				WithEdge    int `json:"with_edge"`
				WithStorage int `json:"with_storage"`
				WithMCP     int `json:"with_mcp"`
			} `json:"plugins"`
		}
		if err := json.Unmarshal(body, &ov); err != nil {
			t.Fatalf("unmarshal overview: %v", err)
		}
		if ov.Plugins.Installed != 1 || ov.Plugins.WithEdge != 1 || ov.Plugins.WithStorage != 1 || ov.Plugins.WithMCP != 1 {
			t.Fatalf("unexpected overview.plugins summary: %+v", ov.Plugins)
		}
	}

	// Plugin log tailing returns lines from paths.PluginLogPath.
	logPath := paths.PluginLogPath(f.Root, "notes")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("line-1\nline-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _, body := doRawReq(t, srv.URL+"/v1/logs?name=plugin:notes&lines=50", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/logs?name=plugin:notes failed: status=%d body=%s", st, string(body))
	}
	var logResp struct {
		Name   string   `json:"name"`
		Exists bool     `json:"exists"`
		Lines  []string `json:"lines"`
	}
	if err := json.Unmarshal(body, &logResp); err != nil {
		t.Fatalf("unmarshal logs: %v", err)
	}
	if logResp.Name != "plugin:notes" || !logResp.Exists || len(logResp.Lines) != 2 || logResp.Lines[1] != "line-2" {
		t.Fatalf("unexpected plugin log payload: %+v", logResp)
	}

	// Nonexistent or traversal plugin names are rejected cleanly.
	st, _, _ = doRawReq(t, srv.URL+"/v1/logs?name=plugin:nonexistent", http.MethodGet, "", nil, "")
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent plugin log, got %d", st)
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/logs?name=plugin:../serve", http.MethodGet, "", nil, "")
	if st != http.StatusBadRequest && st != http.StatusNotFound {
		t.Fatalf("expected 400 or 404 for invalid plugin log name, got %d", st)
	}
}
