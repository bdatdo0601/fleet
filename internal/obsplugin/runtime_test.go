package obsplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

func TestConfigFromEnvIgnoresLegacyPersesVars(t *testing.T) {
	t.Setenv("PERSES_PORT", "18430")
	t.Setenv("PERSES_IDLE_TIMEOUT", "invalid-legacy-value")
	t.Setenv("VM_PORT", "19428")
	t.Setenv("VL_PORT", "19431")
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatalf("ConfigFromEnv failed: %v", err)
	}
	if cfg.VMPort != 19428 || cfg.VLPort != 19431 {
		t.Fatalf("unexpected ports: %+v", cfg)
	}
}

func TestProxyRoutingVMUIAndTelemetry(t *testing.T) {
	t.Parallel()
	var vmHits, vlHits int
	var mu sync.Mutex
	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		vmHits++
		mu.Unlock()
		switch {
		case r.URL.Path == "/health":
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/vmui/"):
			_, _ = w.Write([]byte("vm-explorer"))
		case r.URL.Path == "/api/v1/import/prometheus":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		}
	}))
	defer vmSrv.Close()

	vlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		vlHits++
		mu.Unlock()
		switch {
		case r.URL.Path == "/health":
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/select/vmui/"):
			_, _ = w.Write([]byte("vl-explorer"))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer vlSrv.Close()

	handler, err := NewProxyHandler(ProxyOpts{
		VMBaseURL: vmSrv.URL,
		VLBaseURL: vlSrv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		method, path, body, want string
	}{
		{http.MethodGet, "/healthz", "", `"vmui_path":"/vmui/"`},
		{http.MethodPost, "/api/v1/import/prometheus", "up 1\n", ""},
		{http.MethodPost, "/insert/jsonline", `{"_msg":"hi"}` + "\n", ""},
		{http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "query_metrics"},
		{http.MethodGet, "/vmui/", "", "vm-explorer"},
		{http.MethodGet, "/select/vmui/", "", "vl-explorer"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		handler.ServeHTTP(rec, req)
		if rec.Code >= 400 {
			t.Fatalf("%s %s failed HTTP %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if tc.want != "" && !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s %s expected %q in %q", tc.method, tc.path, tc.want, rec.Body.String())
		}
	}

	// Root redirects to /vmui/ and unknown routes return 404.
	rootRec := httptest.NewRecorder()
	handler.ServeHTTP(rootRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rootRec.Code != http.StatusFound || rootRec.Header().Get("Location") != "/vmui/" {
		t.Fatalf("expected 302 -> /vmui/, got %d %q", rootRec.Code, rootRec.Header().Get("Location"))
	}
	missRec := httptest.NewRecorder()
	handler.ServeHTTP(missRec, httptest.NewRequest(http.MethodGet, "/unknown", nil))
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", missRec.Code)
	}
}

func TestLogTailerIncrementalAndRotation(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	plugName := "alpha"
	plugLog := filepath.Join(stateDir, "plugins", plugName+".log")
	if err := os.MkdirAll(filepath.Dir(plugLog), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(stateDir, "plugins", plugName), 0o755)
	if err := os.WriteFile(filepath.Join(stateDir, "plugins", plugName, "manifest.json"), []byte(`{"name":"alpha","version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var received []string
	vlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, string(raw))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer vlSrv.Close()

	if err := os.WriteFile(plugLog, []byte("2026-12-12T08:00:00Z started plugin alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tailer := NewLogTailer(stateDir, vlSrv.URL)
	tailer.PollOnce(context.Background())

	f, err := os.OpenFile(plugLog, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("connection error on upstream\n")
	_ = f.Close()
	tailer.PollOnce(context.Background())

	if err := os.WriteFile(plugLog, []byte("rotated log entry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tailer.PollOnce(context.Background())

	mu.Lock()
	joined := strings.Join(received, "\n")
	mu.Unlock()
	for _, want := range []string{
		`"plugin":"alpha"`,
		`"service":"plugin:alpha"`,
		`"level":"error"`,
		`"_msg":"rotated log entry"`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %s in shipped logs: %s", want, joined)
		}
	}
}

func TestPluginScraperAndMCPTools(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	plugMetricsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("custom_queue_depth 7\n"))
	}))
	defer plugMetricsSrv.Close()

	plugDir := filepath.Join(stateDir, "plugins", "worker")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := plugins.Manifest{
		Name:    "worker",
		Version: "1.0.0",
		Service: &plugins.ServiceConfig{Upstream: plugMetricsSrv.URL},
		Observability: &plugins.ObservabilityConfig{
			MetricsPath:    "/metrics",
			ScrapeInterval: "30s",
		},
	}
	rawMan, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), rawMan, 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var gotImportPath string
	var gotImportBody string
	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/import/prometheus":
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotImportPath = r.URL.RequestURI()
			gotImportBody = string(b)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case "/api/v1/query":
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		case "/api/v1/label/__name__/values":
			_, _ = w.Write([]byte(`{"status":"success","data":["fleet_machine_cpu_pct"]}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer vmSrv.Close()

	vlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/select/logsql/query" {
			_, _ = w.Write([]byte(`{"_time":"2026-12-12T08:00:00Z","_msg":"boom","service":"serve","level":"error","_stream":"{service=\"serve\"}","_stream_id":"0001"}` + "\n"))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer vlSrv.Close()

	scraper := NewPluginScraper(stateDir, vmSrv.URL)
	scraper.ScrapeDue(context.Background(), true)

	mu.Lock()
	impPath, impBody := gotImportPath, gotImportBody
	mu.Unlock()
	if !strings.Contains(impPath, "extra_label=plugin%3Dworker") || !strings.Contains(impBody, "custom_queue_depth 7") {
		t.Fatalf("unexpected plugin scrape import path=%q body=%q", impPath, impBody)
	}
	if active := scraper.ScrapedPlugins(); len(active) != 1 || active[0] != "worker" {
		t.Fatalf("unexpected active scraped plugins: %v", active)
	}

	mcp := NewMCPHandler(ProxyOpts{VMBaseURL: vmSrv.URL, VLBaseURL: vlSrv.URL, Scraper: scraper}, vmSrv.Client())
	for _, payload := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"query_metrics","arguments":{"query":"up"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_metrics","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"query_logs","arguments":{"query":"level:error"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"log_stats","arguments":{"service":"serve"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"observability_status","arguments":{}}}`,
	} {
		rec := httptest.NewRecorder()
		mcp.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(payload)))
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"isError":true`) {
			t.Fatalf("MCP call failed for %s -> %d %s", payload, rec.Code, rec.Body.String())
		}
	}
}
