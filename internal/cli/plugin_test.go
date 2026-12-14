package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/server"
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

	if code, helpOut, _ := runPluginCLI([]string{"plugin", "--help"}); code != 0 || !strings.Contains(helpOut, "pocket-id") || !strings.Contains(helpOut, "restart") {
		t.Fatalf("expected pocket-id and restart in plugin help, got code=%d out=%q", code, helpOut)
	}
}

func TestPluginCLIRemoteNonLighthouseFlow(t *testing.T) {
	f, srv, tmp := setupCLIServer(t)

	// Simulate running on a non-lighthouse Mac whose own ~/.fleet state dir is empty.
	remoteLocalState := filepath.Join(tmp, "non-lighthouse-state")
	if err := os.MkdirAll(remoteLocalState, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_STATE_DIR", remoteLocalState)
	nodeBytes, err := json.Marshal(client.NodeConfig{Name: "laptop", API: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "etc", "fleet.json"), nodeBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Provide a fake `op` shim in PATH so remote `fleet plugin setup` can prompt and persist secrets.
	opBinDir := filepath.Join(tmp, "op-bin")
	if err := os.MkdirAll(opBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	opMarker := filepath.Join(tmp, "op-item-created")
	opScript := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"  whoami) echo '{\"user\":\"service\"}' ; exit 0 ;;\n" +
		"  vault) echo '{\"name\":\"FleetAgent\"}' ; exit 0 ;;\n" +
		"  item)\n" +
		"    if [ \"$2\" = \"get\" ]; then\n" +
		"      [ -f \"" + opMarker + "\" ] && { echo '{\"id\":\"1\",\"fields\":[{\"label\":\"api_key\",\"value\":\"secret-from-prompt\"}]}'; exit 0; }\n" +
		"      exit 1\n" +
		"    fi\n" +
		"    printf '%s\\n' \"$*\" > \"" + opMarker + "\"\n" +
		"    echo '{\"id\":\"1\"}'\n" +
		"    exit 0\n" +
		"    ;;\n" +
		"  read)\n" +
		"    [ -f \"" + opMarker + "\" ] && { echo 'secret-from-prompt'; exit 0; }\n" +
		"    exit 1\n" +
		"    ;;\n" +
		"esac\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(opBinDir, "op"), []byte(opScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", opBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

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

	srcDir := filepath.Join(t.TempDir(), "remote-app")
	skillDir := filepath.Join(srcDir, "skills", "remote-app")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: remote-app\ndescription: test\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "remote-app",
  "version": "1.0.0",
  "service": { "upstream": "` + upstreamSrv.URL + `", "health": "/healthz" },
  "edge": { "subdomain": "remoteapp", "exposure": "mesh_only" },
  "secrets": {
    "vault": "FleetAgent",
    "item": "plugin-remote-app",
    "fields": [
      { "env": "REMOTE_API_KEY", "field": "api_key", "required": true }
    ]
  },
  "skills": ["./skills/remote-app"]
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Install local directory from non-lighthouse machine (no --state-dir).
	if code, out, errOut := runPluginCLI([]string{"plugin", "install", srcDir}); code != 0 || !strings.Contains(out, "remote-app@1.0.0") {
		t.Fatalf("remote plugin install failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(f.Root, "plugins", "remote-app", "manifest.json")); err != nil {
		t.Fatalf("expected plugin installed on lighthouse state dir, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(remoteLocalState, "plugins")); !os.IsNotExist(err) {
		t.Fatalf("expected non-lighthouse local plugins dir to remain absent, got err=%v", err)
	}

	// 2. List table and --json without --state-dir.
	if code, out, errOut := runPluginCLI([]string{"plugin", "list"}); code != 0 || !strings.Contains(out, "remoteapp") {
		t.Fatalf("remote plugin list failed: code=%d out=%q err=%q", code, out, errOut)
	}
	code, jsonOut, errOut := runPluginCLI([]string{"plugin", "list", "--json"})
	if code != 0 {
		t.Fatalf("remote plugin list --json failed: code=%d err=%q", code, errOut)
	}
	var listed []plugins.InstalledPlugin
	if err := json.Unmarshal([]byte(jsonOut), &listed); err != nil || len(listed) != 1 || listed[0].Manifest.Name != "remote-app" {
		t.Fatalf("unexpected remote JSON list: %q err=%v", jsonOut, err)
	}

	// 3. Doctor table, --json, and unhealthy non-zero exit.
	if code, out, errOut := runPluginCLI([]string{"plugin", "doctor"}); code != 0 || !strings.Contains(out, "OK   remote-app") {
		t.Fatalf("remote doctor healthy failed: code=%d out=%q err=%q", code, out, errOut)
	}
	code, docJSON, errOut := runPluginCLI([]string{"plugin", "doctor", "--json", "remote-app"})
	if code != 0 {
		t.Fatalf("remote doctor --json failed: code=%d err=%q", code, errOut)
	}
	var docEntries []server.PluginDoctorEntry
	if err := json.Unmarshal([]byte(docJSON), &docEntries); err != nil || len(docEntries) != 1 || !docEntries[0].Healthy {
		t.Fatalf("unexpected doctor --json output: %q err=%v", docJSON, err)
	}
	healthy.Store(false)
	if code, out, _ := runPluginCLI([]string{"plugin", "doctor"}); code == 0 || !strings.Contains(out, "FAIL remote-app") {
		t.Fatalf("expected non-zero exit on unhealthy remote doctor, got code=%d out=%q", code, out)
	}

	// 4. Interactive setup triggers 422 missing_fields -> local prompt -> retry -> 200.
	code, setupOut, setupErr := runCLIWithIO(strings.NewReader("secret-from-prompt\n"), "plugin", "setup", "remote-app")
	if code != 0 || !strings.Contains(setupOut, "Enter value for api_key") || !strings.Contains(setupOut, "onboarded op://FleetAgent/plugin-remote-app") {
		t.Fatalf("remote interactive setup failed: code=%d out=%q err=%q", code, setupOut, setupErr)
	}

	// 5. Restart (remote-app has no service.command -> error), Update, and remove.
	if code, _, errOut := runPluginCLI([]string{"plugin", "restart", "remote-app"}); code == 0 || !strings.Contains(errOut, "does not define a runnable service") {
		t.Fatalf("expected runnable service error on remote restart, got code=%d err=%q", code, errOut)
	}
	if code, out, errOut := runPluginCLI([]string{"plugin", "update", "remote-app"}); code != 0 || !strings.Contains(out, "up to date: remote-app") {
		t.Fatalf("remote update failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, errOut := runPluginCLI([]string{"plugin", "remove", "remote-app"}); code != 0 || !strings.Contains(out, "removed plugin remote-app") {
		t.Fatalf("remote remove failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, errOut := runPluginCLI([]string{"plugin", "list"}); code != 0 || !strings.Contains(out, "no plugins installed") {
		t.Fatalf("expected empty remote list after remove: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestPluginCLIRestart(t *testing.T) {
	f, srv, tmp := setupCLIServer(t)
	remoteLocalState := filepath.Join(tmp, "non-lighthouse-state")
	if err := os.MkdirAll(remoteLocalState, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_STATE_DIR", remoteLocalState)
	nodeBytes, err := json.Marshal(client.NodeConfig{Name: "laptop", API: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "etc", "fleet.json"), nodeBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	svcDir := filepath.Join(t.TempDir(), "svc-app")
	if err := os.MkdirAll(svcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svcDir, "manifest.json"), []byte(`{
  "name": "svc-app",
  "version": "1.0.0",
  "service": { "upstream": "http://127.0.0.1:19988", "command": ["echo", "hi"] }
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, svcDir); err != nil {
		t.Fatalf("install svc-app into remote root failed: %v", err)
	}

	// Remote restart succeeds for runnable plugin and fails cleanly for missing plugin.
	if code, out, errOut := runPluginCLI([]string{"plugin", "restart", "svc-app"}); code != 0 || !strings.Contains(out, "restarted plugin svc-app") {
		t.Fatalf("remote restart failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, _, errOut := runPluginCLI([]string{"plugin", "restart", "missing"}); code == 0 || !strings.Contains(errOut, "not installed") {
		t.Fatalf("expected not installed error on remote restart, got code=%d err=%q", code, errOut)
	}

	// Local --state-dir restart succeeds for runnable plugin and rejects non-service plugin.
	localState := t.TempDir()
	if _, err := plugins.Install(localState, svcDir); err != nil {
		t.Fatalf("install svc-app into localState failed: %v", err)
	}
	noSvcDir := filepath.Join(t.TempDir(), "nosvc-app")
	if err := os.MkdirAll(noSvcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noSvcDir, "manifest.json"), []byte(`{"name":"nosvc-app","version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(localState, noSvcDir); err != nil {
		t.Fatalf("install nosvc-app failed: %v", err)
	}

	if code, out, errOut := runPluginCLI([]string{"plugin", "restart", "--state-dir", localState, "svc-app"}); code != 0 || !strings.Contains(out, "restarted plugin svc-app") {
		t.Fatalf("local restart failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, _, errOut := runPluginCLI([]string{"plugin", "restart", "--state-dir", localState, "nosvc-app"}); code == 0 || !strings.Contains(errOut, "does not define a runnable service") {
		t.Fatalf("expected runnable service error on local restart, got code=%d err=%q", code, errOut)
	}
	if code, _, errOut := runPluginCLI([]string{"plugin", "restart", "--state-dir", localState, "missing"}); code == 0 || !strings.Contains(errOut, "not installed") {
		t.Fatalf("expected not installed error on local restart, got code=%d err=%q", code, errOut)
	}
}

func TestPluginCLIConfigGetSet(t *testing.T) {
	f, srv, tmp := setupCLIServer(t)
	remoteLocalState := filepath.Join(tmp, "non-lighthouse-state")
	if err := os.MkdirAll(remoteLocalState, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_STATE_DIR", remoteLocalState)
	nodeBytes, err := json.Marshal(client.NodeConfig{Name: "laptop", API: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "etc", "fleet.json"), nodeBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	var reloadCount int
	reloadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reloadCount++
		w.WriteHeader(http.StatusOK)
	}))
	defer reloadSrv.Close()

	srcDir := filepath.Join(t.TempDir(), "cfg-app")
	if err := os.MkdirAll(filepath.Join(srcDir, "schemas"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "schemas", "config.schema.json"), []byte(`{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "enabled": { "type": "boolean" },
    "path": { "type": "string" }
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(`{
  "name": "cfg-app",
  "version": "1.0.0",
  "config": { "schema": "schemas/config.schema.json", "reload_url": "`+reloadSrv.URL+`/reload" }
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, srcDir); err != nil {
		t.Fatalf("install into remote root failed: %v", err)
	}

	// Remote set + get
	if code, out, errOut := runPluginCLI([]string{"plugin", "config", "set", "--json-data", `{"enabled":true,"path":"~/personal-vault"}`, "cfg-app"}); code != 0 || !strings.Contains(out, "reloaded=true") {
		t.Fatalf("remote config set failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if reloadCount != 1 {
		t.Fatalf("expected 1 reload call, got %d", reloadCount)
	}
	code, out, errOut := runPluginCLI([]string{"plugin", "config", "get", "cfg-app"})
	if code != 0 || !strings.Contains(out, "~/personal-vault") {
		t.Fatalf("remote config get failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// Local --state-dir set via --file + get --json
	localState := t.TempDir()
	if _, err := plugins.Install(localState, srcDir); err != nil {
		t.Fatalf("install into localState failed: %v", err)
	}
	cfgFile := filepath.Join(t.TempDir(), "cfg.json")
	if err := os.WriteFile(cfgFile, []byte(`{"enabled":false,"path":"/tmp/vault"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runPluginCLI([]string{"plugin", "config", "set", "--state-dir", localState, "--file", cfgFile, "cfg-app"}); code != 0 || !strings.Contains(out, "updated config for cfg-app") {
		t.Fatalf("local config set failed: code=%d out=%q err=%q", code, out, errOut)
	}
	code, out, errOut = runPluginCLI([]string{"plugin", "config", "get", "--state-dir", localState, "--json", "cfg-app"})
	if code != 0 || !strings.Contains(out, "/tmp/vault") {
		t.Fatalf("local config get --json failed: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestPluginPrerequisitesWarnOnSyncAndPromptOnSetup(t *testing.T) {
	t.Parallel()
	localState := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "prereq-app")
	skillDir := filepath.Join(srcDir, "skills", "prereq-app")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: prereq-app\ndescription: test\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "prereq-app",
  "version": "1.0.0",
  "skills": ["./skills/prereq-app"],
  "prerequisites": [
    {
      "id": "missing-cli",
      "kind": "binary",
      "name": "fleet-missing-prereq-test-bin",
      "os": ["darwin", "linux"],
      "optional": true,
      "brew_formula": "signal-cli",
      "description": "Test messaging CLI",
      "help": "Install via Homebrew"
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runPluginCLI([]string{"plugin", "install", "--state-dir", localState, srcDir}); code != 0 {
		t.Fatalf("local install failed: code=%d out=%q err=%q", code, out, errOut)
	}

	var syncOut, syncErr bytes.Buffer
	syncCIO := &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &syncOut,
		Stderr: &syncErr,
	}
	syncInstalledPlugins(syncCIO, "[test]", localState)
	if !strings.Contains(syncOut.String(), "plugin prereq-app prerequisite warning [missing-cli]:") ||
		!strings.Contains(syncOut.String(), "fleet plugin setup prereq-app") {
		t.Fatalf("expected sync prerequisite warning, got out=%q err=%q", syncOut.String(), syncErr.String())
	}

	if code, out, errOut := runPluginCLI([]string{"plugin", "doctor", "--state-dir", localState, "prereq-app"}); code != 0 || !strings.Contains(out, "WARN prereq [missing-cli]") {
		t.Fatalf("expected WARN prereq in doctor output, got code=%d out=%q err=%q", code, out, errOut)
	}

	// Prerequisites-only plugin (no secrets schema) should prompt interactively and succeed cleanly.
	code, out, errOut := runCLIWithIO(strings.NewReader("n\n"), "plugin", "setup", "--state-dir", localState, "prereq-app")
	if code != 0 || !strings.Contains(out, "missing-cli") {
		t.Fatalf("expected interactive setup for prerequisites-only plugin, got code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestIsFleetRuntimePlugin(t *testing.T) {
	t.Parallel()
	obs := plugins.InstalledPlugin{Manifest: plugins.BuiltinObservabilityManifest("1.0.0")}
	if !isFleetRuntimePlugin(obs) {
		t.Fatalf("expected builtin:observability to be detected as fleet runtime plugin")
	}

	absFleet := plugins.InstalledPlugin{
		Manifest: plugins.Manifest{
			Name:    "slacker",
			Service: &plugins.ServiceConfig{Command: []string{"/opt/homebrew/bin/fleet", "plugin-runtime", "slacker"}},
		},
	}
	if !isFleetRuntimePlugin(absFleet) {
		t.Fatalf("expected absolute /opt/homebrew/bin/fleet plugin-runtime to be detected")
	}

	thirdParty := plugins.InstalledPlugin{
		Manifest: plugins.Manifest{
			Name:    "pocket-id",
			Service: &plugins.ServiceConfig{Command: []string{"./runtime/pocket-id"}},
		},
	}
	if isFleetRuntimePlugin(thirdParty) {
		t.Fatalf("expected third-party binary plugin not to match fleet runtime plugin")
	}
}

func TestPluginCheckAndSyncViaAPI(t *testing.T) {
	etc := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etc)
	stateDir := t.TempDir()

	var checkCalls, updateCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/plugins/check" && r.Method == http.MethodPost:
			checkCalls++
			if checkCalls == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "triggered": true, "cooldown_seconds": 0})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "triggered": false, "cooldown_seconds": 14})
		case r.URL.Path == "/v1/plugins/update" && r.Method == http.MethodPost:
			updateCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"name": "demo", "old_tag": "v1", "new_tag": "v2", "updated": true},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	nodeBytes, err := json.Marshal(client.NodeConfig{Name: "lighthouse", API: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etc, "fleet.json"), nodeBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	if code, out, errOut := runPluginCLI([]string{"plugin", "check", "demo"}); code != 0 || !strings.Contains(out, "triggered") {
		t.Fatalf("plugin check (1) code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, errOut := runPluginCLI([]string{"plugin", "check", "demo"}); code != 0 || !strings.Contains(out, "cooldown 14s") {
		t.Fatalf("plugin check (2) code=%d out=%q err=%q", code, out, errOut)
	}

	var syncOut bytes.Buffer
	syncCIO := &IO{Stdout: &syncOut, Stderr: &syncOut}
	syncInstalledPluginsViaAPI(syncCIO, "[test]", srv.URL, stateDir)
	if updateCalls != 1 || !strings.Contains(syncOut.String(), "updated plugin demo (v1 -> v2)") {
		t.Fatalf("expected syncInstalledPluginsViaAPI to call API, updateCalls=%d out=%q", updateCalls, syncOut.String())
	}

	// Fallback to local syncInstalledPlugins when API is unreachable.
	srv.Close()
	srcDir := filepath.Join(t.TempDir(), "local-only")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(`{"name":"local-only","version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateDir, srcDir); err != nil {
		t.Fatal(err)
	}
	syncOut.Reset()
	syncInstalledPluginsViaAPI(syncCIO, "[test]", srv.URL, stateDir)
	if strings.Contains(syncOut.String(), "warning") {
		t.Fatalf("expected clean local fallback when API is offline, got %q", syncOut.String())
	}
}
