package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseAndValidateObservabilityManifest(t *testing.T) {
	t.Parallel()
	if name, tag, ok := ParseBuiltinRef("observability"); !ok || name != ObservabilityPluginName || tag != "" {
		t.Fatalf("ParseBuiltinRef(observability) = (%q, %q, %v)", name, tag, ok)
	}
	if name, tag, ok := ParseBuiltinRef("builtin:observability@v1.158.0"); !ok || name != ObservabilityPluginName || tag != "v1.158.0" {
		t.Fatalf("ParseBuiltinRef(tag) = (%q, %q, %v)", name, tag, ok)
	}

	m := BuiltinObservabilityManifest("1.158.0")
	if err := ValidateManifest(m); err != nil {
		t.Fatalf("BuiltinObservabilityManifest invalid: %v", err)
	}
	if m.MCP == nil || m.MCP.URL != "http://127.0.0.1:18429/mcp" || m.MCP.Exposure != "personal_devices" {
		t.Fatalf("unexpected MCP config: %+v", m.MCP)
	}
	if len(m.Skills) != 1 || m.Skills[0] != "skills/fleet-observability" {
		t.Fatalf("unexpected skills: %+v", m.Skills)
	}
	if m.Service == nil || m.Service.Env["PERSES_IDLE_TIMEOUT"] != "10m" {
		t.Fatalf("unexpected PERSES_IDLE_TIMEOUT env: %+v", m.Service)
	}

	goodCustom := normalizeManifest(Manifest{
		Name:    "my-plugin",
		Version: "1.0.0",
		Service: &ServiceConfig{Upstream: "http://127.0.0.1:19000"},
		Observability: &ObservabilityConfig{
			MetricsPath:    "metrics",
			ScrapeInterval: "15s",
			Dashboards:     []string{"./dashboards/main.json"},
		},
	})
	if err := ValidateManifest(goodCustom); err != nil {
		t.Fatalf("valid plugin observability config rejected: %v", err)
	}
	if goodCustom.Observability.MetricsPath != "/metrics" {
		t.Fatalf("expected normalized leading /, got %q", goodCustom.Observability.MetricsPath)
	}

	badDash := Manifest{
		Name:          "bad-plugin",
		Version:       "1.0.0",
		Observability: &ObservabilityConfig{Dashboards: []string{"../escape.json"}},
	}
	if err := ValidateManifest(badDash); err == nil {
		t.Fatalf("expected dashboard path traversal to fail validation")
	}
}

func TestInstallBuiltinObservabilityAndEnvInjection(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	vmTar, vmHex := buildTestPluginTarGz(t, map[string]string{
		"victoria-metrics-prod": "#!/bin/sh\necho vm\n",
		"extra.txt":             "ignore-me",
	})
	vlTar, vlHex := buildTestPluginTarGz(t, map[string]string{
		"victoria-logs-prod": "#!/bin/sh\necho vl\n",
	})
	persesTar, persesHex := buildTestPluginTarGz(t, map[string]string{
		"perses": "#!/bin/sh\necho perses\n",
		"plugins-archive/Prometheus-0.59.1.tar.gz":  "prom-bundle",
		"plugins-archive/VictoriaLogs-0.5.1.tar.gz": "vl-bundle",
		"plugins-archive/LogsTable-0.4.1.tar.gz":    "lt-bundle",
		"plugins-archive/LogExplorer-0.2.1.tar.gz":  "le-bundle",
		"plugins-archive/ClickHouse-0.9.0.tar.gz":   "should-skip",
	})

	vmArchive, vmSums := victoriaAssetNames("victoria-metrics", "v1.158.0", "linux", "amd64")
	vlArchive, vlSums := victoriaAssetNames("victoria-logs", "v1.56.0", "linux", "amd64")
	persesArchive, persesSums := persesAssetNames("v0.55.1", "linux", "amd64")

	var baseURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/VictoriaMetrics/VictoriaMetrics/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.158.0",
				"assets": []map[string]string{
					{"name": vmArchive, "browser_download_url": baseURL + "/dl/" + vmArchive},
					{"name": vmSums, "browser_download_url": baseURL + "/dl/" + vmSums},
				},
			})
		case "/repos/VictoriaMetrics/VictoriaLogs/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.56.0",
				"assets": []map[string]string{
					{"name": vlArchive, "browser_download_url": baseURL + "/dl/" + vlArchive},
					{"name": vlSums, "browser_download_url": baseURL + "/dl/" + vlSums},
				},
			})
		case "/repos/perses/perses/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.55.1",
				"assets": []map[string]string{
					{"name": persesArchive, "browser_download_url": baseURL + "/dl/" + persesArchive},
					{"name": persesSums, "browser_download_url": baseURL + "/dl/" + persesSums},
				},
			})
		case "/dl/" + vmArchive:
			_, _ = w.Write(vmTar)
		case "/dl/" + vmSums:
			_, _ = w.Write([]byte(vmHex + "  " + vmArchive + "\n"))
		case "/dl/" + vlArchive:
			_, _ = w.Write(vlTar)
		case "/dl/" + vlSums:
			_, _ = w.Write([]byte(vlHex + "  " + vlArchive + "\n"))
		case "/dl/" + persesArchive:
			_, _ = w.Write(persesTar)
		case "/dl/" + persesSums:
			_, _ = w.Write([]byte(persesHex + "  " + persesArchive + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	baseURL = srv.URL

	inst, st, err := InstallBuiltin(context.Background(), stateDir, ObservabilityPluginName, "", BuiltinInstallOpts{
		GOOS:    "linux",
		GOARCH:  "amd64",
		Fetcher: &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true},
	})
	if err != nil {
		t.Fatalf("InstallBuiltin observability failed: %v", err)
	}
	if st.Tag != "v1.158.0" || inst.Manifest.Name != ObservabilityPluginName {
		t.Fatalf("unexpected release state %+v or manifest %+v", st, inst.Manifest)
	}

	rtDir := filepath.Join(inst.Dir, runtimeSubdir)
	for _, bin := range []string{"victoria-metrics-prod", "victoria-logs-prod", "perses"} {
		if _, err := os.Stat(filepath.Join(rtDir, bin)); err != nil {
			t.Fatalf("expected binary %s: %v", bin, err)
		}
	}
	if _, err := os.Stat(filepath.Join(rtDir, "extra.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected extra.txt to be skipped")
	}
	if _, err := os.Stat(filepath.Join(rtDir, "plugins-archive", "VictoriaLogs-0.5.1.tar.gz")); err != nil {
		t.Fatalf("expected VictoriaLogs Perses bundle: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rtDir, "plugins-archive", "ClickHouse-0.9.0.tar.gz")); !os.IsNotExist(err) {
		t.Fatalf("expected ClickHouse bundle to be skipped")
	}
	if _, err := os.Stat(filepath.Join(inst.Dir, skillsSubdir, "fleet-observability", "SKILL.md")); err != nil {
		t.Fatalf("expected bundled skill SKILL.md: %v", err)
	}

	// Verify ResolveServiceEnv injects FLEET_*_PUSH_URL into other plugins when observability is installed.
	otherInst := InstalledPlugin{
		Dir: filepath.Join(stateDir, "plugins", "demo"),
		Manifest: normalizeManifest(Manifest{
			Name:    "demo",
			Version: "1.0.0",
			Service: &ServiceConfig{Upstream: "http://127.0.0.1:19100"},
		}),
	}
	env, err := ResolveServiceEnv(context.Background(), stateDir, otherInst, nil)
	if err != nil {
		t.Fatalf("ResolveServiceEnv demo: %v", err)
	}
	if !slices.Contains(env, "FLEET_METRICS_PUSH_URL=http://127.0.0.1:18429/api/v1/import/prometheus") {
		t.Fatalf("expected FLEET_METRICS_PUSH_URL in env: %v", env)
	}
	if !slices.Contains(env, "FLEET_LOGS_PUSH_URL=http://127.0.0.1:18429/insert/jsonline") {
		t.Fatalf("expected FLEET_LOGS_PUSH_URL in env: %v", env)
	}
}
