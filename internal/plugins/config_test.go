package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTestConfigurablePlugin(t *testing.T, reloadURL string) (string, InstalledPlugin) {
	t.Helper()
	srcDir := t.TempDir()
	stateDir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(srcDir, "schemas"), 0o755); err != nil {
		t.Fatal(err)
	}
	schema := `{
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
	if err := os.WriteFile(filepath.Join(srcDir, "schemas", "config.schema.json"), []byte(schema), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{
		"name":    "vaulted",
		"version": "1.0.0",
		"service": map[string]any{
			"upstream": "http://127.0.0.1:18999",
			"command":  []string{"/bin/echo", "ok"},
		},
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
	inst, err := Install(stateDir, srcDir)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	return stateDir, inst
}

func TestValidateManifestConfigSpec(t *testing.T) {
	cases := []struct {
		name    string
		cfg     *ConfigSpec
		wantErr bool
	}{
		{name: "valid", cfg: &ConfigSpec{Schema: "schemas/config.schema.json", ReloadURL: "http://127.0.0.1:7810/internal/config-reload"}},
		{name: "valid_no_reload", cfg: &ConfigSpec{Schema: "schemas/config.schema.json"}},
		{name: "escape_schema", cfg: &ConfigSpec{Schema: "../outside.json"}, wantErr: true},
		{name: "non_json_schema", cfg: &ConfigSpec{Schema: "schemas/config.txt"}, wantErr: true},
		{name: "non_loopback_reload", cfg: &ConfigSpec{Schema: "schemas/config.schema.json", ReloadURL: "https://example.com/reload"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateManifest(Manifest{
				Name:    "cfg-test",
				Version: "1.0.0",
				Config:  tc.cfg,
			})
			if tc.wantErr && err == nil {
				t.Fatal("expected ValidateManifest error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected ValidateManifest error: %v", err)
			}
		})
	}
}

func TestPluginConfigLoadSaveReloadAndEnv(t *testing.T) {
	var reloaded bool
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reloaded = true
		var body struct {
			Plugin string         `json:"plugin"`
			Config map[string]any `json:"config"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode reload body: %v", err)
		}
		if vaultObj, ok := body.Config["vault"].(map[string]any); ok {
			gotPath, _ = vaultObj["path"].(string)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	stateDir, inst := writeTestConfigurablePlugin(t, srv.URL+"/internal/config-reload")

	initial, err := LoadPluginConfig(stateDir, inst)
	if err != nil {
		t.Fatalf("LoadPluginConfig failed: %v", err)
	}
	if len(initial.Config) != 0 || initial.Schema == nil {
		t.Fatalf("unexpected initial config state: %+v", initial)
	}

	if _, err := SavePluginConfig(stateDir, inst, map[string]any{"unknownKey": 123}); !errors.Is(err, ErrSchemaValidation) {
		t.Fatalf("expected ErrSchemaValidation, got %v", err)
	}

	saved, err := SavePluginConfig(stateDir, inst, map[string]any{
		"vault": map[string]any{
			"enabled":       true,
			"path":          "~/personal-vault",
			"autoWriteDirs": []string{"Inbox"},
		},
	})
	if err != nil {
		t.Fatalf("SavePluginConfig failed: %v", err)
	}

	ok, errMsg := NotifyPluginConfigReload(context.Background(), inst, saved, srv.Client())
	if !ok || errMsg != "" || !reloaded || gotPath != "~/personal-vault" {
		t.Fatalf("reload failed: ok=%v err=%q reloaded=%v gotPath=%q", ok, errMsg, reloaded, gotPath)
	}

	loaded, err := LoadPluginConfig(stateDir, inst)
	if err != nil {
		t.Fatalf("LoadPluginConfig after save failed: %v", err)
	}
	if loaded.UpdatedAt == "" {
		t.Fatal("expected updated_at to be populated")
	}

	env, err := ResolveServiceEnv(context.Background(), stateDir, inst, nil)
	if err != nil {
		t.Fatalf("ResolveServiceEnv failed: %v", err)
	}
	wantEnv := "FLEET_PLUGIN_CONFIG_PATH=" + PluginConfigPath(stateDir, inst.Manifest.Name)
	if !slices.ContainsFunc(env, func(entry string) bool {
		return strings.EqualFold(entry, wantEnv) || entry == wantEnv
	}) {
		t.Fatalf("expected %q in service env", wantEnv)
	}
}
