package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestEnsureAssistantSocketDir(t *testing.T) {
	origMkdir := mkdirAllForUDS
	t.Cleanup(func() { mkdirAllForUDS = origMkdir })

	// Default /var/run/fleet-assistant returning permission denied skips gracefully.
	mkdirAllForUDS = func(string, os.FileMode) error { return os.ErrPermission }
	var buf bytes.Buffer
	ok, err := ensureAssistantSocketDir(filepath.Join(paths.DefaultAssistantRunDir, "toolplane.sock"), 0o755, "toolplane.sock", &buf)
	if err != nil {
		t.Fatalf("expected nil error for unprovisioned default run dir, got %v", err)
	}
	if ok {
		t.Fatal("expected ok=false when default run dir is unprovisioned")
	}
	if !strings.Contains(buf.String(), "fleet setup assistant") {
		t.Fatalf("expected setup hint in log, got %q", buf.String())
	}

	// Custom non-default path still returns the error.
	if _, err := ensureAssistantSocketDir(filepath.Join(t.TempDir(), "nested", "toolplane.sock"), 0o755, "toolplane.sock", &buf); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected permission error for custom run dir, got %v", err)
	}

	// Start() methods skip cleanly when default dir is unprovisioned.
	tpSrv := NewToolPlaneUDSServer(nil, filepath.Join(paths.DefaultAssistantRunDir, "toolplane.sock"), "tok")
	if err := tpSrv.Start(context.Background()); err != nil {
		t.Fatalf("ToolPlaneUDSServer.Start returned error: %v", err)
	}
}

func TestBuildLayersSummaryAndOverview(t *testing.T) {
	origInstalled := assistantDaemonInstalledFn
	assistantDaemonInstalledFn = func() bool { return false }
	t.Cleanup(func() { assistantDaemonInstalledFn = origInstalled })

	f, srv, tmp := setupTestServer(t)

	// 1. Bare Core lighthouse.
	bare := buildLayersSummary(f, map[string]any{"enabled": false, "configured": false}, false)
	if !bare.Core.Ready || !bare.Core.ToolPlane || !bare.Core.Events || !bare.Core.Memory {
		t.Fatalf("unexpected bare core flags: %+v", bare.Core)
	}
	if bare.Core.TLS || bare.Core.Auth || bare.Core.AuthPluginInstalled || bare.Core.Observability {
		t.Fatalf("expected optional core modules false on bare lighthouse: %+v", bare.Core)
	}
	if bare.Assistant.Installed || bare.Assistant.Running || bare.Assistant.Enabled || bare.Assistant.Configured {
		t.Fatalf("expected assistant inactive on bare lighthouse: %+v", bare.Assistant)
	}
	if bare.Plugins.Installed != 0 || len(bare.Plugins.Names) != 0 {
		t.Fatalf("expected 0 layer-3 plugins, got %+v", bare.Plugins)
	}

	// 2. Enable TLS, Auth, pocket-id, observability, and a Layer 3 plugin (slacker).
	if err := f.Registry.SetSetting("tls_domain", "fleet.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SaveConfig(f.Root, auth.Config{Enabled: true, Issuer: "https://auth.fleet.example.com", ClientID: "cid"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []plugins.Manifest{
		plugins.BuiltinPocketIDManifest("v2.0.0", "https://auth.fleet.example.com"),
		plugins.BuiltinObservabilityManifest("v1.0.0"),
		plugins.BuiltinSlackerManifest("v1.0.0"),
	} {
		dir := filepath.Join(f.Root, "plugins", p.Name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	full := buildLayersSummary(f, map[string]any{"enabled": true, "configured": true}, true)
	if !full.Core.TLS || !full.Core.Auth || !full.Core.AuthPluginInstalled || !full.Core.Observability {
		t.Fatalf("expected optional core modules true: %+v", full.Core)
	}
	if !full.Assistant.Installed || !full.Assistant.Running || !full.Assistant.Enabled || !full.Assistant.Configured {
		t.Fatalf("expected assistant active: %+v", full.Assistant)
	}
	// Core built-ins (pocket-id, observability) are excluded from Layer 3 plugin list.
	if full.Plugins.Installed != 1 || len(full.Plugins.Names) != 1 || full.Plugins.Names[0] != plugins.SlackerPluginName {
		t.Fatalf("expected only slacker in Layer 3 plugins, got %+v", full.Plugins)
	}

	// 3. Admin /v1/overview includes layers; managed device overview strips layers.
	var adminOv map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, &adminOv); err != nil {
		t.Fatalf("admin overview failed: %v", err)
	}
	if _, ok := adminOv["layers"]; !ok {
		t.Fatalf("expected admin overview to include layers, got keys %v", adminOv)
	}

	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	f.IdentifyOverride = func(string) *registry.Device { return office }
	var managedOv map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, &managedOv); err != nil {
		t.Fatalf("managed overview failed: %v", err)
	}
	if _, ok := managedOv["layers"]; ok {
		t.Fatalf("managed overview must not expose layers, got %v", managedOv["layers"])
	}
}
