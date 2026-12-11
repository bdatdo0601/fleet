package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

func installServerConfigurablePlugin(t *testing.T, stateDir, reloadURL string) {
	t.Helper()
	srcDir := filepath.Join(t.TempDir(), "big-boi")
	schemasDir := filepath.Join(srcDir, "schemas")
	if err := os.MkdirAll(schemasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	schemaJSON := `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "vault": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "enabled": { "type": "boolean" },
        "path": { "type": "string" },
        "autoWriteDirs": { "type": "array", "items": { "type": "string" } }
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(schemasDir, "config.schema.json"), []byte(schemaJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{
		"name":    "big-boi",
		"version": "2.0.0",
		"config": map[string]any{
			"schema":     "schemas/config.schema.json",
			"reload_url": reloadURL,
		},
	}
	mb, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateDir, srcDir); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
}

func TestPluginConfigHTTPRoutes(t *testing.T) {
	t.Parallel()
	var reloadCalls int
	var reloadedPath string
	reloadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reloadCalls++
		var body struct {
			Plugin string         `json:"plugin"`
			Config map[string]any `json:"config"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode reload body: %v", err)
		}
		if v, ok := body.Config["vault"].(map[string]any); ok {
			reloadedPath, _ = v["path"].(string)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer reloadSrv.Close()

	f, srv, _ := setupTestServer(t)
	installServerStorePlugin(t, f.Root)

	// Plugin without config returns 404.
	st, _, _ := doRawReq(t, srv.URL+"/v1/plugins/big-boi/config", http.MethodGet, "", nil, "")
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 when plugin declares no config, got %d", st)
	}

	// Reinstall with config schema.
	installServerConfigurablePlugin(t, f.Root, reloadSrv.URL+"/internal/config-reload")

	st, _, body := doRawReq(t, srv.URL+"/v1/plugins/big-boi/config", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET config status = %d: %s", st, body)
	}
	var got plugins.PluginConfigState
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Plugin != "big-boi" || got.Schema == nil || len(got.Config) != 0 {
		t.Fatalf("unexpected GET config response: %+v", got)
	}

	// Schema violation returns 400.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/config", http.MethodPut, `{"config":{"bogus":true}}`, nil, "")
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for schema failure, got %d: %s", st, body)
	}

	// Valid PUT persists config, notifies reload_url, and emits event.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/config", http.MethodPut, `{"config":{"vault":{"enabled":true,"path":"~/personal-vault","autoWriteDirs":["Inbox"]}}}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("PUT config status = %d: %s", st, body)
	}
	var saveResp struct {
		Plugin   string         `json:"plugin"`
		Config   map[string]any `json:"config"`
		Reloaded bool           `json:"reloaded"`
	}
	if err := json.Unmarshal(body, &saveResp); err != nil {
		t.Fatal(err)
	}
	if !saveResp.Reloaded || reloadCalls != 1 || reloadedPath != "~/personal-vault" {
		t.Fatalf("unexpected PUT config response: %+v reloadCalls=%d reloadedPath=%q", saveResp, reloadCalls, reloadedPath)
	}

	// Subsequent GET reflects saved config.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi/config", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("second GET config status = %d: %s", st, body)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	vaultObj, _ := got.Config["vault"].(map[string]any)
	if vaultObj["path"] != "~/personal-vault" {
		t.Fatalf("expected persisted vault.path, got %+v", got.Config)
	}
}
