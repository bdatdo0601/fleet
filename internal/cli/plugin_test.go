package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

func runPluginCLI(args []string) (int, string, string) {
	return runCLIWithIO(strings.NewReader(""), args...)
}

func TestPluginCLILifecycle(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "big-boi")
	skillDir := filepath.Join(srcDir, "skills", "big-boi")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: big-boi\ndescription: test\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var healthy atomic.Bool
	healthy.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	defer srv.Close()

	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "service": { "upstream": "` + srv.URL + `", "health": "/healthz" },
  "edge": { "subdomain": "bigboi", "exposure": "mesh_only" },
  "mcp": { "url": "` + srv.URL + `/mcp", "transport": "streamable-http", "tags": ["personal"] },
  "skills": ["./skills/big-boi"]
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. help text
	if code, out, _ := runPluginCLI([]string{"plugin", "--help"}); code != 0 || !strings.Contains(out, "fleet plugin") {
		t.Fatalf("unexpected help output: code=%d out=%q", code, out)
	}

	// 2. install
	if code, out, errOut := runPluginCLI([]string{"plugin", "install", "--state-dir", stateDir, srcDir}); code != 0 || !strings.Contains(out, "big-boi@2.0.0") {
		t.Fatalf("plugin install failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// 3. list table & --json
	if code, out, errOut := runPluginCLI([]string{"plugin", "list", "--state-dir", stateDir}); code != 0 || !strings.Contains(out, "bigboi") {
		t.Fatalf("plugin list failed: code=%d out=%q err=%q", code, out, errOut)
	}
	code, jsonOut, errOut := runPluginCLI([]string{"plugin", "list", "--state-dir", stateDir, "--json"})
	if code != 0 {
		t.Fatalf("plugin list --json failed: code=%d err=%q", code, errOut)
	}
	var listed []plugins.InstalledPlugin
	if err := json.Unmarshal([]byte(jsonOut), &listed); err != nil || len(listed) != 1 || listed[0].Manifest.Name != "big-boi" {
		t.Fatalf("unexpected JSON output: %q err=%v", jsonOut, err)
	}

	// 4. doctor healthy, unhealthy, and missing plugin name
	if code, out, errOut := runPluginCLI([]string{"plugin", "doctor", "--state-dir", stateDir, "big-boi"}); code != 0 || !strings.Contains(out, "OK") {
		t.Fatalf("plugin doctor healthy failed: code=%d out=%q err=%q", code, out, errOut)
	}
	healthy.Store(false)
	if code, out, _ := runPluginCLI([]string{"plugin", "doctor", "--state-dir", stateDir}); code == 0 || !strings.Contains(out, "FAIL") {
		t.Fatalf("expected non-zero exit for unhealthy plugin, got code=%d out=%q", code, out)
	}
	if code, _, errOut := runPluginCLI([]string{"plugin", "doctor", "--state-dir", stateDir, "missing"}); code == 0 || !strings.Contains(errOut, "not installed") {
		t.Fatalf("expected error for missing plugin, got code=%d err=%q", code, errOut)
	}

	// 5. remove
	if code, out, errOut := runPluginCLI([]string{"plugin", "remove", "--state-dir", stateDir, "big-boi"}); code != 0 || !strings.Contains(out, "removed plugin big-boi") {
		t.Fatalf("plugin remove failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, errOut := runPluginCLI([]string{"plugin", "list", "--state-dir", stateDir}); code != 0 || !strings.Contains(out, "no plugins installed") {
		t.Fatalf("expected empty list after remove: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestPluginUpdateAndSyncHelper(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "local-plug")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(`{"name":"local-plug","version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runPluginCLI([]string{"plugin", "install", "--state-dir", stateDir, "--no-service", srcDir}); code != 0 {
		t.Fatalf("install failed: %s", errOut)
	}
	if code, out, errOut := runPluginCLI([]string{"plugin", "update", "--state-dir", stateDir, "local-plug"}); code != 0 || !strings.Contains(out, "up to date") {
		t.Fatalf("unexpected update output: code=%d out=%q err=%q", code, out, errOut)
	}

	var outBuf strings.Builder
	cio := &IO{Stdout: &outBuf, Stderr: &outBuf}
	syncInstalledPlugins(cio, "2026-12-09T00:00:00", stateDir)
	if strings.Contains(outBuf.String(), "warning") {
		t.Fatalf("unexpected warning from syncInstalledPlugins for local plugin: %s", outBuf.String())
	}

	if code, helpOut, _ := runPluginCLI([]string{"plugin", "--help"}); code != 0 || !strings.Contains(helpOut, "pocket-id") {
		t.Fatalf("expected pocket-id in plugin help, got code=%d out=%q", code, helpOut)
	}
}
