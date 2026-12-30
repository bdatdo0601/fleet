package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func newTestSetupIO(out, errBuf *bytes.Buffer) *IO {
	return &IO{Stdin: strings.NewReader(""), Stdout: out, Stderr: errBuf}
}

func makeStubSetupDeps(sd, runDir string, calls *[]string) setupDeps {
	record := func(name string) func([]string, *IO) error {
		return func(args []string, _ *IO) error {
			*calls = append(*calls, name+":"+strings.Join(args, " "))
			return nil
		}
	}
	return setupDeps{
		stateDir:               func() string { return sd },
		runDir:                 func() string { return runDir },
		requireNotRoot:         func(string) error { return nil },
		fetchOverview:          func() (map[string]any, error) { return nil, os.ErrNotExist },
		assistantInstalled:     func() bool { return false },
		restartServe:           func() error { *calls = append(*calls, "restart-serve"); return nil },
		runInit:                record("init"),
		runTLSSetup:            record("tls-setup"),
		runAuthSetup:           record("auth-setup"),
		runPluginInstall:       record("plugin-install"),
		runPluginSetup:         record("plugin-setup"),
		runPluginDoctor:        record("plugin-doctor"),
		runAssistantUserCreate: record("assistant-user-create"),
		runAssistantSetup:      record("assistant-setup"),
		runAssistantDoctor:     record("assistant-doctor"),
	}
}

func writeFakePlugin(t *testing.T, sd string, mf plugins.Manifest) {
	t.Helper()
	dir := filepath.Join(sd, "plugins", mf.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(mf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSetupStatusJSONAndText(t *testing.T) {
	sd := t.TempDir()
	runDir := t.TempDir()
	var calls []string
	deps := makeStubSetupDeps(sd, runDir, &calls)

	// Bare uninitialized machine.
	var out, errBuf bytes.Buffer
	if err := runSetup([]string{"status", "--json"}, newTestSetupIO(&out, &errBuf), deps); err != nil {
		t.Fatal(err)
	}
	var bare setupStatusView
	if err := json.Unmarshal(out.Bytes(), &bare); err != nil {
		t.Fatal(err)
	}
	if bare.Core.Initialized || len(bare.NextSteps) != 1 || !strings.Contains(bare.NextSteps[0], "fleet setup core") {
		t.Fatalf("unexpected bare setup status: %+v", bare)
	}

	// Provision Core + Auth + Observability + Slacker + Assistant.
	for _, f := range []string{"fleet.db", "events.db", "memory.db"} {
		if err := os.WriteFile(filepath.Join(sd, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := auth.SaveConfig(sd, auth.Config{Enabled: true, Issuer: "https://auth.fleet.example.com", ClientID: "cid"}); err != nil {
		t.Fatal(err)
	}
	writeFakePlugin(t, sd, plugins.BuiltinPocketIDManifest("v2.0.0", "https://auth.fleet.example.com"))
	writeFakePlugin(t, sd, plugins.BuiltinObservabilityManifest("v1.0.0"))
	writeFakePlugin(t, sd, plugins.BuiltinSlackerManifest("v1.0.0"))
	deps.assistantInstalled = func() bool { return true }
	deps.fetchOverview = func() (map[string]any, error) {
		return map[string]any{
			"server": map[string]any{"tls_domain": "fleet.example.com"},
			"layers": map[string]any{
				"core":      map[string]any{"ready": true, "tls": true, "auth": true, "auth_plugin_installed": true, "observability": true, "toolplane": true, "events": true, "memory": true},
				"assistant": map[string]any{"installed": true, "running": true, "enabled": true, "configured": true},
				"plugins":   map[string]any{"installed": 1, "names": []any{"slacker"}},
			},
		}, nil
	}

	out.Reset()
	if err := runSetup([]string{"status"}, newTestSetupIO(&out, &errBuf), deps); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"Layer 1 — Fleet Core", "Layer 2 — Fleet Assistant", "Layer 3 — Fleet Plugins", "fleet.example.com", "slacker"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in status output:\n%s", want, text)
		}
	}
}

func TestSetupCoreFreshAndIdempotent(t *testing.T) {
	sd := t.TempDir()
	runDir := t.TempDir()
	var calls []string
	deps := makeStubSetupDeps(sd, runDir, &calls)
	var out, errBuf bytes.Buffer

	if err := runSetup([]string{
		"core", "--yes",
		"--host", "lh.example.com",
		"--ingress", "lightsail",
		"--tls-domain", "fleet.example.com",
		"--with-auth", "--auth-client-id", "cid-1",
		"--with-observability",
	}, newTestSetupIO(&out, &errBuf), deps); err != nil {
		t.Fatal(err)
	}

	wantOrder := []string{
		"init:--host lh.example.com --ingress lightsail",
		"tls-setup:--domain fleet.example.com",
		"plugin-install:pocket-id --domain fleet.example.com",
		"auth-setup:--client-id cid-1",
		"plugin-install:observability",
	}
	if !slices.Equal(calls, wantOrder) {
		t.Fatalf("calls = %v, want %v", calls, wantOrder)
	}

	// Re-run with fleet.db + plugins already present -> skips init and plugin installs.
	if err := os.WriteFile(filepath.Join(sd, "fleet.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeFakePlugin(t, sd, plugins.BuiltinPocketIDManifest("v2.0.0", "https://auth.fleet.example.com"))
	writeFakePlugin(t, sd, plugins.BuiltinObservabilityManifest("v1.0.0"))
	calls = nil
	if err := runSetup([]string{"core", "--yes", "--with-auth", "--with-observability"}, newTestSetupIO(&out, &errBuf), deps); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("expected idempotent re-run to invoke no subcommands, got %v", calls)
	}
}

func TestSetupAssistantFlow(t *testing.T) {
	sd := t.TempDir()
	runDir := t.TempDir()
	var calls []string
	deps := makeStubSetupDeps(sd, runDir, &calls)
	var out, errBuf bytes.Buffer

	// Fails cleanly without Core initialized.
	if err := runSetup([]string{"assistant", "--yes"}, newTestSetupIO(&out, &errBuf), deps); err == nil || !strings.Contains(err.Error(), "fleet setup core") {
		t.Fatalf("expected core-required error, got %v", err)
	}

	if err := os.WriteFile(filepath.Join(sd, "fleet.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runSetup([]string{"assistant", "--yes", "--vault", "/vault", "--api-key", "sk-test"}, newTestSetupIO(&out, &errBuf), deps); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"assistant-user-create:--vault /vault",
		"restart-serve",
		"assistant-setup:--api-key sk-test --vault /vault --enable",
		"assistant-doctor:",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}

	// Second run when already installed and sockets exist skips user create and serve restart.
	calls = nil
	deps.assistantInstalled = func() bool { return true }
	if err := os.WriteFile(filepath.Join(runDir, "toolplane.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "fleet-rpc.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runSetup([]string{"assistant", "--yes"}, newTestSetupIO(&out, &errBuf), deps); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"assistant-doctor:"}) {
		t.Fatalf("expected only doctor on already-provisioned run, got %v", calls)
	}

	// Third run when daemon is installed but ephemeral run dir was wiped (e.g. macOS reboot)
	// re-provisions the run dir and restarts fleet serve.
	calls = nil
	if err := os.RemoveAll(runDir); err != nil {
		t.Fatal(err)
	}
	if err := runSetup([]string{"assistant", "--yes"}, newTestSetupIO(&out, &errBuf), deps); err != nil {
		t.Fatal(err)
	}
	wantRepair := []string{"assistant-user-create:", "restart-serve", "assistant-doctor:"}
	if !slices.Equal(calls, wantRepair) {
		t.Fatalf("expected run-dir repair calls %v, got %v", wantRepair, calls)
	}
}

func TestSetupPluginFlow(t *testing.T) {
	sd := t.TempDir()
	runDir := t.TempDir()
	var calls []string
	deps := makeStubSetupDeps(sd, runDir, &calls)
	var out, errBuf bytes.Buffer

	if err := runSetup([]string{"plugin", "slacker", "--profile", "personal", "--non-interactive"}, newTestSetupIO(&out, &errBuf), deps); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"plugin-install:slacker --non-interactive",
		"plugin-setup:slacker --profile personal --non-interactive",
		"plugin-doctor:slacker",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}

	if got := resolveSetupPluginName("github:acme/my-plugin@v1.2.3"); got != "my-plugin" {
		t.Fatalf("resolveSetupPluginName github ref = %q, want my-plugin", got)
	}
}
