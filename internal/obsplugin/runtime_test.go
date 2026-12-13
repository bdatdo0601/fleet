package obsplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

func TestPersesHelperProcess(_ *testing.T) {
	if os.Getenv("FLEET_TEST_PERSES_HELPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

func TestPreparePersesConfigAndSyncPluginDashboards(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	rtDir := t.TempDir()
	stateDir := t.TempDir()

	plugDir := filepath.Join(stateDir, "plugins", "demo")
	if err := os.MkdirAll(filepath.Join(plugDir, "dashboards"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{
  "name": "demo",
  "version": "1.0.0",
  "service": {"upstream": "http://127.0.0.1:19001"},
  "observability": {"metrics_path": "/metrics", "dashboards": ["dashboards/demo.json"]}
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "dashboards", "demo.json"), []byte(`[{"kind":"Dashboard"}]`), 0o600); err != nil {
		t.Fatal(err)
	}

	files, err := PreparePersesConfig(Config{
		VMPort:     18428,
		VLPort:     18431,
		PersesPort: 18430,
		DataDir:    dataDir,
		RuntimeDir: rtDir,
		StateDir:   stateDir,
	})
	if err != nil {
		t.Fatalf("PreparePersesConfig failed: %v", err)
	}
	cfgBytes, err := os.ReadFile(files.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfgBytes), "127.0.0.0/8") || !strings.Contains(string(cfgBytes), "case_sensitive: true") {
		t.Fatalf("expected allowed_networks loopback and case_sensitive in config.yaml: %s", string(cfgBytes))
	}

	dashFiles := []string{
		"3-dashboard-machines.json",
		"4-dashboard-inference.json",
		"5-dashboard-traffic.json",
		"6-dashboard-logs.json",
		"7-dashboard-calls.json",
		"8-dashboard-ops.json",
	}
	for _, name := range append([]string{"1-project.json", "2-datasources.json"}, dashFiles...) {
		if _, err := os.Stat(filepath.Join(files.ProvisioningDir, name)); err != nil {
			t.Fatalf("expected %s: %v", name, err)
		}
	}

	validUnits := map[string]bool{
		"percent":      true,
		"bytes":        true,
		"bytes/sec":    true,
		"requests/sec": true,
		"milliseconds": true,
		"seconds":      true,
		"usd":          true,
	}
	wantVars := map[string][]string{
		"3-dashboard-machines.json":  {"device"},
		"4-dashboard-inference.json": {"lane", "module", "model"},
	}
	for _, name := range dashFiles {
		raw, rErr := os.ReadFile(filepath.Join(files.ProvisioningDir, name))
		if rErr != nil {
			t.Fatalf("read %s: %v", name, rErr)
		}
		var list []struct {
			Spec struct {
				Variables []struct {
					Kind string `json:"kind"`
					Spec struct {
						Name   string `json:"name"`
						Plugin struct {
							Kind string `json:"kind"`
						} `json:"plugin"`
					} `json:"spec"`
				} `json:"variables"`
				Panels map[string]struct {
					Spec struct {
						Plugin struct {
							Kind string         `json:"kind"`
							Spec map[string]any `json:"spec"`
						} `json:"plugin"`
						Queries []struct {
							Kind string `json:"kind"`
							Spec struct {
								Plugin struct {
									Kind string         `json:"kind"`
									Spec map[string]any `json:"spec"`
								} `json:"plugin"`
							} `json:"spec"`
						} `json:"queries"`
					} `json:"spec"`
				} `json:"panels"`
			} `json:"spec"`
		}
		if uErr := json.Unmarshal(raw, &list); uErr != nil || len(list) != 1 {
			t.Fatalf("unmarshal %s: err=%v len=%d", name, uErr, len(list))
		}
		if expectedVars, ok := wantVars[name]; ok {
			if len(list[0].Spec.Variables) != len(expectedVars) {
				t.Fatalf("%s: expected %d variables, got %d", name, len(expectedVars), len(list[0].Spec.Variables))
			}
			for i, v := range list[0].Spec.Variables {
				if v.Kind != "ListVariable" || v.Spec.Plugin.Kind != "PrometheusLabelValuesVariable" || v.Spec.Name != expectedVars[i] {
					t.Fatalf("%s: unexpected variable[%d]: %+v", name, i, v)
				}
			}
		}
		for key, panel := range list[0].Spec.Panels {
			if len(panel.Spec.Queries) == 0 {
				t.Fatalf("%s panel %s: missing queries", name, key)
			}
			kind := panel.Spec.Plugin.Kind
			pspec := panel.Spec.Plugin.Spec
			switch kind {
			case "TimeSeriesChart":
				if _, bad := pspec["format"]; bad {
					t.Fatalf("%s panel %s: TimeSeriesChart must not set top-level spec.format (use yAxis.format)", name, key)
				}
				if yAxis, ok := pspec["yAxis"].(map[string]any); ok {
					if fmtObj, ok := yAxis["format"].(map[string]any); ok {
						unit, _ := fmtObj["unit"].(string)
						if !validUnits[unit] {
							t.Fatalf("%s panel %s: invalid yAxis format unit %q", name, key, unit)
						}
					}
				}
			case "StatChart", "BarChart":
				if calc, _ := pspec["calculation"].(string); calc == "" {
					t.Fatalf("%s panel %s (%s): missing required spec.calculation", name, key, kind)
				}
				if fmtObj, ok := pspec["format"].(map[string]any); ok {
					unit, _ := fmtObj["unit"].(string)
					if !validUnits[unit] {
						t.Fatalf("%s panel %s (%s): invalid format unit %q", name, key, kind, unit)
					}
				}
			}
		}
	}

	dsBytes, _ := os.ReadFile(filepath.Join(files.ProvisioningDir, "2-datasources.json"))
	if !strings.Contains(string(dsBytes), "PrometheusDatasource") || !strings.Contains(string(dsBytes), "VictoriaLogsDatasource") {
		t.Fatalf("expected both VM and VL datasources in 2-datasources.json: %s", string(dsBytes))
	}

	synced := SyncPluginDashboards(stateDir, files.ProvisioningDir)
	if len(synced) != 1 || synced[0] != "demo/demo.json" {
		t.Fatalf("unexpected synced plugin dashboards: %v", synced)
	}
	if _, err := os.Stat(filepath.Join(files.ProvisioningDir, "plugin-demo-0.json")); err != nil {
		t.Fatalf("expected plugin-demo-0.json: %v", err)
	}
}

func TestProxyRoutingDoesNotWakePersesOnTelemetryOrMCP(t *testing.T) {
	t.Parallel()
	var vmHits, vlHits, persesHits atomic.Int32
	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vmHits.Add(1)
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer vmSrv.Close()

	vlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vlHits.Add(1)
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer vlSrv.Close()

	persesSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		persesHits.Add(1)
		_, _ = w.Write([]byte("perses-ui"))
	}))
	defer persesSrv.Close()

	var starts atomic.Int32
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	pm := NewPersesManager(PersesManagerOpts{
		IdleTimeout: 10 * time.Minute,
		NowFn:       func() time.Time { return now },
		HealthURL:   persesSrv.URL + "/api/v1/health",
		StartCmdFn: func(_ context.Context, _ string, _ ...string) (*exec.Cmd, error) {
			starts.Add(1)
			exe, _ := os.Executable()
			cmd := exec.Command(exe, "-test.run=^TestPersesHelperProcess$")
			cmd.Env = append(os.Environ(), "FLEET_TEST_PERSES_HELPER=1")
			if err := cmd.Start(); err != nil {
				return nil, err
			}
			return cmd, nil
		},
	})
	defer pm.Stop()

	handler, err := NewProxyHandler(ProxyOpts{
		VMBaseURL:     vmSrv.URL,
		VLBaseURL:     vlSrv.URL,
		PersesBaseURL: persesSrv.URL,
		Perses:        pm,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Telemetry push, healthz, and MCP must NOT wake Perses.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/healthz", ""},
		{http.MethodPost, "/api/v1/import/prometheus", "up 1\n"},
		{http.MethodPost, "/insert/jsonline", `{"_msg":"hi"}` + "\n"},
		{http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		handler.ServeHTTP(rec, req)
		if rec.Code >= 400 {
			t.Fatalf("%s %s failed HTTP %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if starts.Load() != 0 {
		t.Fatalf("expected 0 Perses starts on non-UI routes, got %d", starts.Load())
	}

	// Dashboard request MUST wake Perses.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/projects/fleet/dashboards/machines", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "perses-ui" {
		t.Fatalf("unexpected Perses response %d: %q", rec.Code, rec.Body.String())
	}
	if starts.Load() != 1 || !pm.Status().Running {
		t.Fatalf("expected Perses running after UI visit; starts=%d status=%+v", starts.Load(), pm.Status())
	}

	// Advancing clock past 10m idle timeout reaps Perses to zero.
	now = now.Add(11 * time.Minute)
	if !pm.ReapOnce() || pm.Status().Running {
		t.Fatalf("expected Perses to stop after idle timeout")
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
	if err := os.WriteFile(filepath.Join(stateDir, "plugins", plugName, "manifest.json"), []byte(`{"name":"alpha","version":"1.0.0"}`), 0o600); err != nil {
		// Create manifest dir cleanly.
		_ = os.MkdirAll(filepath.Join(stateDir, "plugins", plugName), 0o755)
		if err := os.WriteFile(filepath.Join(stateDir, "plugins", plugName, "manifest.json"), []byte(`{"name":"alpha","version":"1.0.0"}`), 0o600); err != nil {
			t.Fatal(err)
		}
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

	// Append error line.
	f, err := os.OpenFile(plugLog, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("connection error on upstream\n")
	_ = f.Close()
	tailer.PollOnce(context.Background())

	// Truncate and write fresh line (log rotation).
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
		var rpcResp struct {
			Result map[string]any `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &rpcResp); err == nil {
			if content, ok := rpcResp.Result["content"].([]any); ok && len(content) > 0 {
				txt, _ := content[0].(map[string]any)["text"].(string)
				if strings.Contains(txt, "\n  ") {
					t.Fatalf("expected compact non-indented text for %s, got %q", payload, txt)
				}
			}
		}
	}

	// Verify concise query_logs strips _stream/_stream_id and populates structuredContent.
	logsRec := httptest.NewRecorder()
	mcp.ServeHTTP(logsRec, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"query_logs","arguments":{"query":"level:error"}}}`)))
	var logsRPC struct {
		Result struct {
			Content           []struct{ Text string } `json:"content"`
			StructuredContent map[string]any          `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(logsRec.Body.Bytes(), &logsRPC); err != nil {
		t.Fatal(err)
	}
	if len(logsRPC.Result.Content) == 0 || !strings.Contains(logsRPC.Result.Content[0].Text, "2026-12-12T08:00:00Z | error | serve | boom") {
		t.Fatalf("unexpected concise query_logs text: %+v", logsRPC.Result.Content)
	}
	row0 := logsRPC.Result.StructuredContent["rows"].([]any)[0].(map[string]any)
	if _, hasStream := row0["_stream_id"]; hasStream {
		t.Fatalf("expected _stream_id stripped in concise structuredContent: %+v", row0)
	}

	// Verify detail="full" returns minified JSON in content.
	fullRec := httptest.NewRecorder()
	mcp.ServeHTTP(fullRec, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"query_logs","arguments":{"query":"level:error","detail":"full"}}}`)))
	var fullRPC struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(fullRec.Body.Bytes(), &fullRPC); err != nil {
		t.Fatal(err)
	}
	fullTxt := fullRPC.Result.Content[0].Text
	if strings.Contains(fullTxt, "\n  ") || !strings.Contains(fullTxt, `"_stream_id":"0001"`) {
		t.Fatalf("expected minified full JSON, got %q", fullTxt)
	}
}

type syncedLogBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncedLogBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncedLogBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestPersesProvisionsAllDashboards(t *testing.T) {
	t.Parallel()
	persesDir := strings.TrimSpace(os.Getenv("FLEET_TEST_PERSES_DIR"))
	if persesDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			persesDir = filepath.Join(home, ".cache", "fleet-ci-tools", "test-bin", "perses-runtime")
		}
	}
	persesBin := filepath.Join(persesDir, "perses")
	if _, err := os.Stat(persesBin); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("CI requires cached Perses runtime at %s: %v", persesBin, err)
		}
		t.Skipf("perses test runtime not installed at %s; set FLEET_TEST_PERSES_DIR to run", persesDir)
	}
	if _, err := os.Stat(filepath.Join(persesDir, "plugins-archive")); err != nil {
		t.Fatalf("perses plugins-archive missing under %s: %v", persesDir, err)
	}

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate loopback port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	dataDir := t.TempDir()
	files, err := PreparePersesConfig(Config{
		VMPort:     18428,
		VLPort:     18431,
		PersesPort: port,
		DataDir:    dataDir,
		RuntimeDir: persesDir,
		StateDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("PreparePersesConfig failed: %v", err)
	}

	listenAddr := fmt.Sprintf("127.0.0.1:%d", port)
	var logBuf syncedLogBuf
	cmd := exec.Command(persesBin, "--config="+files.ConfigPath, "--web.listen-address="+listenAddr)
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start perses: %v", err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-waitDone:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-waitDone
		}
	})

	baseURL := "http://" + listenAddr
	wantDash := DefaultDashboards()
	type apiResource struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	var gotDash []apiResource
	var lastStatus int
	var lastBody string
	deadline := time.Now().Add(20 * time.Second)
	client := &http.Client{Timeout: 2 * time.Second}
	for {
		select {
		case exitErr := <-waitDone:
			t.Fatalf("perses exited early (%v):\n%s", exitErr, logBuf.String())
		default:
		}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/api/v1/projects/fleet/dashboards", nil)
		resp, reqErr := client.Do(req)
		if reqErr == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			lastStatus = resp.StatusCode
			lastBody = string(body)
			if resp.StatusCode == http.StatusOK && json.Unmarshal(body, &gotDash) == nil && len(gotDash) == len(wantDash) {
				break
			}
		}
		if time.Now().After(deadline) {
			pluginsList, _ := filepath.Glob(filepath.Join(persesDir, "plugins-archive", "*.tar.gz"))
			dbList, _ := filepath.Glob(filepath.Join(dataDir, "perses", "db", "*"))
			t.Fatalf("timed out waiting for %d dashboards (got %d, last_status=%d last_body=%q, plugins=%v, db=%v):\n%s",
				len(wantDash), len(gotDash), lastStatus, lastBody, pluginsList, dbList, logBuf.String())
		}
		time.Sleep(200 * time.Millisecond)
	}

	seen := make(map[string]bool, len(gotDash))
	for _, d := range gotDash {
		seen[d.Metadata.Name] = true
	}
	for _, want := range wantDash {
		if !seen[want.Slug] {
			t.Fatalf("missing dashboard %q in Perses API; got=%v\nlogs:\n%s", want.Slug, gotDash, logBuf.String())
		}
	}

	dsReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/api/v1/projects/fleet/datasources", nil)
	dsResp, err := client.Do(dsReq)
	if err != nil {
		t.Fatalf("GET datasources: %v", err)
	}
	dsBody, _ := io.ReadAll(dsResp.Body)
	_ = dsResp.Body.Close()
	var gotDS []apiResource
	if err := json.Unmarshal(dsBody, &gotDS); err != nil {
		t.Fatalf("decode datasources (%s): %v", string(dsBody), err)
	}
	seenDS := make(map[string]bool, len(gotDS))
	for _, ds := range gotDS {
		seenDS[ds.Metadata.Name] = true
	}
	for _, dsName := range []string{"victoriametrics", "victorialogs"} {
		if !seenDS[dsName] {
			t.Fatalf("missing datasource %q in Perses API; got=%v", dsName, gotDS)
		}
	}

	if logs := logBuf.String(); strings.Contains(logs, "level=error") {
		t.Fatalf("perses logged provisioning/runtime errors:\n%s", logs)
	}
}
