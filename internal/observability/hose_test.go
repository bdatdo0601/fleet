package observability

import (
	"bytes"
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestHoseLivePluginRoutingAndFallbackSpool(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var mu sync.Mutex
	var gotMetrics []string
	var gotLogs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/import/prometheus":
			gotMetrics = append(gotMetrics, string(raw))
		case "/insert/jsonline":
			gotLogs = append(gotLogs, string(raw))
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	var nowMu sync.Mutex
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	h := NewHose(HoseOpts{
		StateDir:      stateDir,
		FlushInterval: time.Hour,
		NowFn:         getNow,
	})
	defer h.Close()

	// 1. Plugin absent -> falls back to 1-day spool.
	h.RecordMachineSample(telemetry.MachineSample{
		Device:         "macmini",
		SampledAt:      now.Format(time.RFC3339),
		OS:             "darwin",
		Arch:           "arm64",
		HostCPUPct:     18.5,
		NetRxBytes:     1024,
		NetTxBytes:     2048,
		MeshNetRxBytes: 512,
		MeshNetTxBytes: 768,
		FleetProcesses: []telemetry.FleetProcessInfo{
			{Role: "serve", Category: "core", CPUPct: 2.0, RSSBytes: 4096},
		},
	})
	if err := h.Flush(context.Background()); err != nil {
		t.Fatalf("flush spool: %v", err)
	}
	spool := InspectSpool(stateDir)
	if spool.FileCount != 1 || spool.SizeBytes == 0 {
		t.Fatalf("expected active spool file, got %+v", spool)
	}

	// 2. Install observability manifest pointing to mock server -> advances clock past cache TTL and ships live.
	plugDir := filepath.Join(stateDir, "plugins", "observability")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+srv.URL+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	nowMu.Lock()
	now = now.Add(10 * time.Second)
	curNow := now
	nowMu.Unlock()

	h.RecordInferenceCall(telemetry.InferenceCall{
		CreatedAt:        curNow.Format(time.RFC3339),
		Source:           "assistant",
		Lane:             "foreground",
		Module:           "chat",
		Stream:           "chat.web",
		CallKind:         "stream_chat",
		Model:            "qwen-local",
		Provider:         "ollama",
		Status:           "ok",
		IsLocal:          true,
		IsFallback:       false,
		DurationMS:       180,
		PromptTokens:     50,
		CompletionTokens: 12,
		CostUSD:          0,
	})
	h.RecordInferenceCall(telemetry.InferenceCall{
		CreatedAt:        curNow.Format(time.RFC3339),
		Lane:             "foreground",
		Module:           "assistant",
		Stream:           "chat",
		Model:            "gpt-5",
		Provider:         "openrouter",
		Status:           "error",
		ErrorText:        "rate limit",
		DurationMS:       450,
		PromptTokens:     100,
		CompletionTokens: 25,
		CostUSD:          0.012,
	})
	h.RecordOpsHealth(OpsHealthSample{
		AssistantReachable:  true,
		AssistantActiveRuns: 2,
		DailySpendUSD:       0.42,
		DailySoftCapUSD:     5.0,
		CuratorEnabled:      true,
		CuratorPendingJobs:  3,
		CuratorFailedJobs:   1,
		EmbedderEnabled:     true,
		EmbedderEmbedded:    100,
		EmbedderPending:     4,
		EmbedderTotal:       104,
	})
	if err := h.Flush(context.Background()); err != nil {
		t.Fatalf("flush live: %v", err)
	}

	mu.Lock()
	metricsJoined := strings.Join(gotMetrics, "\n")
	logsJoined := strings.Join(gotLogs, "\n")
	mu.Unlock()
	for _, wantMetric := range []string{
		`fleet_inference_cost_usd_total{`,
		`call_kind="stream_chat"`,
		`is_local="true"`,
		`fleet_assistant_reachable 1`,
		`fleet_curator_pending_jobs 3`,
		`fleet_embedder_pending_count 4`,
	} {
		if !strings.Contains(metricsJoined, wantMetric) {
			t.Fatalf("expected metric %s in %q", wantMetric, metricsJoined)
		}
	}
	for _, wantLog := range []string{
		`"_msg":"rate limit"`,
		`"source":"inference_call"`,
		`"model":"qwen-local"`,
		`"is_local":true`,
	} {
		if !strings.Contains(logsJoined, wantLog) {
			t.Fatalf("expected log fragment %s in %q", wantLog, logsJoined)
		}
	}
}

func TestHoseSpoolRetentionAndCap(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	spoolDir := filepath.Join(stateDir, "telemetry")
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(spoolDir, "hose-2026-12-09.jsonl")
	if err := os.WriteFile(oldPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	_ = os.Chtimes(oldPath, oldTime, oldTime)

	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	h := NewHose(HoseOpts{
		StateDir:      stateDir,
		FlushInterval: time.Hour,
		MaxSpoolBytes: 512,
		NowFn:         func() time.Time { return now },
	})
	defer h.Close()

	for range 10 {
		h.EmitLog(LogEntry{Msg: strings.Repeat("a", 64), Service: "serve", Level: "info"})
	}
	if err := h.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expected expired spool file %s to be pruned", oldPath)
	}
	todayPath := filepath.Join(spoolDir, "hose-2026-12-12.jsonl")
	info, err := os.Stat(todayPath)
	if err != nil {
		t.Fatalf("stat today spool: %v", err)
	}
	if info.Size() == 0 || info.Size() > 512 {
		t.Fatalf("spool size %d not within (0, 512]", info.Size())
	}
}

func TestWrapHTTPHandlerIngressEgress(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var mu sync.Mutex
	var gotMetrics string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotMetrics += string(raw)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	plugDir := filepath.Join(stateDir, "plugins", "observability")
	_ = os.MkdirAll(plugDir, 0o755)
	_ = os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+srv.URL+`"}}`), 0o600)

	h := NewHose(HoseOpts{StateDir: stateDir, FlushInterval: time.Hour})
	defer h.Close()

	handler := WrapHTTPHandler("edge", func(r *http.Request) (string, string) {
		return "plugin:slacker", SubdomainFromHost(r.Host)
	}, h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		_, _ = w.Write([]byte("hello world"))
	}))

	req := httptest.NewRequest(http.MethodPost, "https://slacker.example.test/hook", bytes.NewBufferString("12345"))
	req.Host = "slacker.example.test"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if !rec.Flushed {
		t.Fatalf("expected ResponseWriter Flush delegation to work")
	}

	if err := h.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	metrics := gotMetrics
	mu.Unlock()
	if !strings.Contains(metrics, `fleet_http_ingress_bytes_total{service="plugin:slacker",subdomain="slacker",method="POST",status_class="2xx"} 5`) {
		t.Fatalf("unexpected ingress metric: %s", metrics)
	}
	if !strings.Contains(metrics, `fleet_http_egress_bytes_total{service="plugin:slacker",subdomain="slacker",method="POST",status_class="2xx"} 11`) {
		t.Fatalf("unexpected egress metric: %s", metrics)
	}
}

func TestHoseRecordPluginStoreOp(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var mu sync.Mutex
	var gotMetrics []string
	var gotLogs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/import/prometheus":
			gotMetrics = append(gotMetrics, string(raw))
		case "/insert/jsonline":
			gotLogs = append(gotLogs, string(raw))
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	plugDir := filepath.Join(stateDir, "plugins", "observability")
	_ = os.MkdirAll(plugDir, 0o755)
	_ = os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+srv.URL+`"}}`), 0o600)

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	h := NewHose(HoseOpts{
		StateDir:      stateDir,
		FlushInterval: time.Hour,
		NowFn:         func() time.Time { return now },
	})
	defer h.Close()

	h.RecordPluginStoreOp(PluginStoreOpEvent{
		Plugin:     "big-boi",
		Collection: "feed_sources",
		RecordID:   "src-1",
		Action:     "upserted",
		Changed:    true,
		Duration:   15 * time.Millisecond,
	})
	h.RecordPluginStoreOp(PluginStoreOpEvent{
		Plugin:     "big-boi",
		Collection: "feed_sources",
		RecordID:   "src-1",
		Action:     "upserted",
		Changed:    false,
		Duration:   5 * time.Millisecond,
	})
	h.RecordPluginStoreOp(PluginStoreOpEvent{
		Plugin:     "big-boi",
		Collection: "feed_sources",
		RecordID:   "bad-1",
		Action:     "upserted",
		Changed:    false,
		Duration:   2 * time.Millisecond,
		Err:        "schema validation failed",
	})
	h.RecordPluginStoreOp(PluginStoreOpEvent{
		Plugin:     "big-boi",
		Collection: "feed_sources",
		RecordID:   "src-1",
		Action:     "deleted",
		Changed:    true,
		Duration:   8 * time.Millisecond,
	})
	if err := h.Flush(context.Background()); err != nil {
		t.Fatalf("flush store ops: %v", err)
	}

	mu.Lock()
	metrics := strings.Join(gotMetrics, "\n")
	logs := strings.Join(gotLogs, "\n")
	mu.Unlock()

	for _, want := range []string{
		`fleet_plugin_store_ops_total{plugin="big-boi",collection="feed_sources",action="upserted",changed="true",status="ok"} 1`,
		`fleet_plugin_store_ops_total{plugin="big-boi",collection="feed_sources",action="upserted",changed="false",status="ok"} 1`,
		`fleet_plugin_store_ops_total{plugin="big-boi",collection="feed_sources",action="upserted",changed="false",status="error"} 1`,
		`fleet_plugin_store_ops_total{plugin="big-boi",collection="feed_sources",action="deleted",changed="true",status="ok"} 1`,
		`fleet_plugin_store_op_duration_seconds_sum{plugin="big-boi",collection="feed_sources",action="upserted",status="ok"}`,
	} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("expected metric %q in:\n%s", want, metrics)
		}
	}

	logLines := strings.Split(strings.TrimSpace(logs), "\n")
	if len(logLines) != 3 {
		t.Fatalf("expected 3 log lines (changed upsert, error, delete; no-op omitted), got %d:\n%s", len(logLines), logs)
	}
	if !strings.Contains(logs, `"_msg":"plugin store upserted feed_sources/src-1"`) ||
		!strings.Contains(logs, `"_msg":"plugin store upserted feed_sources/bad-1 failed: schema validation failed"`) ||
		!strings.Contains(logs, `"_msg":"plugin store deleted feed_sources/src-1"`) {
		t.Fatalf("unexpected store logs:\n%s", logs)
	}
}

func TestHoseExpandedMachineInferenceHistogramsAndOpsMetrics(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var mu sync.Mutex
	var gotMetrics []string
	var gotLogs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/import/prometheus":
			gotMetrics = append(gotMetrics, string(raw))
		case "/insert/jsonline":
			gotLogs = append(gotLogs, string(raw))
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	plugDir := filepath.Join(stateDir, "plugins", "observability")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+srv.URL+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	h := NewHose(HoseOpts{
		StateDir:      stateDir,
		FlushInterval: time.Hour,
		NowFn:         func() time.Time { return now },
	})
	defer h.Close()

	h.RecordMachineSample(telemetry.MachineSample{
		Device:              "studio",
		SampledAt:           now.Format(time.RFC3339),
		OS:                  "darwin",
		Arch:                "arm64",
		CPUCores:            12,
		HostCPUPct:          24.5,
		TotalProcesses:      320,
		FleetCPUPct:         36.0,
		FleetCPUHostPct:     3.0,
		FleetRSSBytes:       256 << 20,
		FleetMemPct:         1.5,
		FleetBinaryCount:    4,
		FleetProcessCount:   7,
		BrowserCPUPct:       8.5,
		BrowserRSSBytes:     128 << 20,
		BrowserProcessCount: 3,
		OrphanCount:         1,
		GoRuntime: &telemetry.GoRuntimeStats{
			Daemon:         "fleet node",
			Goroutines:     42,
			HeapAllocBytes: 16 << 20,
			HeapInuseBytes: 20 << 20,
			SysBytes:       48 << 20,
			NumGC:          19,
			UptimeSeconds:  7200,
		},
		FleetProcesses: []telemetry.FleetProcessInfo{
			{PID: 10, Role: "fleet node", Category: "core", Binary: "fleet", CPUPct: 2.0, RSSBytes: 32 << 20, Expected: true},
			{PID: 99, Role: "fleet test/temp", Category: "orphan", Binary: "fleet", CPUPct: 14.2, RSSBytes: 64 << 20, Summary: "fleet test temp-bin", Expected: false},
		},
		TopHostProcesses: []telemetry.HostProcessInfo{
			{PID: 201, Name: "clang", CPUPct: 45.0, RSSBytes: 512 << 20},
			{PID: 202, Name: "clang", CPUPct: 25.0, RSSBytes: 256 << 20},
		},
	})

	h.RecordInferenceCall(telemetry.InferenceCall{
		CreatedAt:        now.Format(time.RFC3339),
		Lane:             "foreground",
		Module:           "assistant",
		Stream:           "chat.web",
		CallKind:         "stream_chat",
		Provider:         "openrouter",
		UpstreamProvider: "anthropic",
		Model:            "claude-sonnet-4",
		Status:           "ok",
		DurationMS:       420,
		TTFTMS:           140,
		PromptTokens:     500,
		CachedTokens:     300,
		CompletionTokens: 120,
		CostUSD:          0.008,
	})

	h.RecordOpsHealth(OpsHealthSample{
		AssistantReachable: true,
		NodesOnline:        2,
		NodesTotal:         3,
		AgentsLive:         5,
		AgentsWaiting:      1,
	})

	if err := h.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}

	mu.Lock()
	metrics := strings.Join(gotMetrics, "\n")
	logs := strings.Join(gotLogs, "\n")
	mu.Unlock()

	for _, want := range []string{
		`fleet_machine_cpu_cores{device="studio"} 12`,
		`fleet_machine_total_processes{device="studio"} 320`,
		`fleet_machine_fleet_cpu_pct{device="studio"} 36`,
		`fleet_machine_fleet_cpu_host_pct{device="studio"} 3`,
		`fleet_machine_fleet_rss_bytes{device="studio"} 268435456`,
		`fleet_machine_fleet_mem_pct{device="studio"} 1.5`,
		`fleet_machine_fleet_binary_count{device="studio"} 4`,
		`fleet_machine_fleet_process_count{device="studio"} 7`,
		`fleet_machine_browser_process_count{device="studio"} 3`,
		`fleet_machine_orphan_count{device="studio"} 1`,
		`fleet_go_heap_inuse_bytes{device="studio",daemon="fleet node"} 20971520`,
		`fleet_go_sys_bytes{device="studio",daemon="fleet node"} 50331648`,
		`fleet_go_gc_cycles_total{device="studio",daemon="fleet node"} 19`,
		`fleet_go_uptime_seconds{device="studio",daemon="fleet node"} 7200`,
		`fleet_host_top_process_rss_bytes{device="studio",name="clang"} 805306368`,
		`fleet_host_top_process_cpu_pct{device="studio",name="clang"} 70`,
		`upstream_provider="anthropic"`,
		`fleet_inference_duration_ms_bucket{lane="foreground",module="assistant",stream="chat.web",model="claude-sonnet-4",provider="openrouter",le="250"} 0`,
		`fleet_inference_duration_ms_bucket{lane="foreground",module="assistant",stream="chat.web",model="claude-sonnet-4",provider="openrouter",le="500"} 1`,
		`fleet_inference_duration_ms_bucket{lane="foreground",module="assistant",stream="chat.web",model="claude-sonnet-4",provider="openrouter",le="+Inf"} 1`,
		`fleet_inference_duration_ms_sum{lane="foreground",module="assistant",stream="chat.web",model="claude-sonnet-4",provider="openrouter"} 420`,
		`fleet_inference_duration_ms_count{lane="foreground",module="assistant",stream="chat.web",model="claude-sonnet-4",provider="openrouter"} 1`,
		`fleet_inference_ttft_ms_bucket{lane="foreground",module="assistant",stream="chat.web",model="claude-sonnet-4",provider="openrouter",le="150"} 1`,
		`fleet_inference_ttft_ms_sum{lane="foreground",module="assistant",stream="chat.web",model="claude-sonnet-4",provider="openrouter"} 140`,
		`fleet_inference_ttft_ms_count{lane="foreground",module="assistant",stream="chat.web",model="claude-sonnet-4",provider="openrouter"} 1`,
		`fleet_nodes_online 2`,
		`fleet_nodes_total 3`,
		`fleet_agents_live 5`,
		`fleet_agents_waiting 1`,
	} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("expected metric %q in:\n%s", want, metrics)
		}
	}

	if !strings.Contains(logs, `"source":"machine_orphan"`) || !strings.Contains(logs, `"level":"warn"`) || !strings.Contains(logs, `pid=99`) {
		t.Fatalf("expected machine_orphan warning log in:\n%s", logs)
	}
}

func TestHoseSignedIdentityAndExtendedMetrics(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	if _, _, err := auth.EnsureIdentityKey(stateDir); err != nil {
		t.Fatal(err)
	}
	plugDir := filepath.Join(stateDir, "plugins", "observability")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var metricBodies, logBodies []string
	var metricAuth, logAuth int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/import/prometheus":
			if r.Header.Get(auth.HeaderIdentity) != "" {
				metricAuth++
			}
			metricBodies = append(metricBodies, string(raw))
		case "/insert/jsonline":
			if r.Header.Get(auth.HeaderIdentity) != "" {
				logAuth++
			}
			logBodies = append(logBodies, string(raw))
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+srv.URL+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 13, 14, 15, 16, 250*int(time.Millisecond), time.UTC)
	h := NewHose(HoseOpts{
		StateDir:      stateDir,
		FlushInterval: time.Hour,
		NowFn:         func() time.Time { return now },
	})
	defer h.Close()

	h.RecordMachineSample(telemetry.MachineSample{
		Device:        "macbook",
		SampledAt:     now.Format(time.RFC3339Nano),
		OS:            "darwin",
		Arch:          "arm64",
		Model:         "MacBookPro18,2",
		Collector:     "darwin-sysctl",
		CPUCores:      10,
		BrowserCPUPct: 25.0,
		GoRuntime: &telemetry.GoRuntimeStats{
			Daemon: "serve",
			PID:    7788,
		},
	})
	h.RecordOpsHealth(OpsHealthSample{
		AssistantReachable: false,
		AssistantError:     "gateway offline",
		LocalLLMEnabled:    true,
		CuratorEnabled:     true,
		CuratorConfigured:  true,
		CuratorLastError:   "curator failed",
		EmbedderEnabled:    true,
		EmbedderLastError:  "embedder failed",
		Devices: []DeviceOnlineSample{
			{Device: "macbook", Kind: "laptop", Online: true},
		},
	})
	if err := h.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}

	mu.Lock()
	metrics := strings.Join(metricBodies, "\n")
	logs := strings.Join(logBodies, "\n")
	mAuth, lAuth := metricAuth, logAuth
	mu.Unlock()

	if mAuth == 0 || lAuth == 0 {
		t.Fatalf("expected X-Fleet-Identity header on both metrics (%d) and logs (%d) pushes", mAuth, lAuth)
	}
	for _, want := range []string{
		`fleet_machine_info{device="macbook",os="darwin",arch="arm64",model="MacBookPro18,2",collector="darwin-sysctl"} 1`,
		`fleet_browser_cpu_host_pct{device="macbook"} 2.5`,
		`fleet_go_runtime_info{device="macbook",daemon="serve",pid="7788"} 1`,
		`fleet_local_llm_enabled 1`,
		`fleet_curator_configured 1`,
		`fleet_machine_online{device="macbook",kind="laptop"} 1`,
	} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("expected metric %q in:\n%s", want, metrics)
		}
	}
	for _, wantLog := range []string{`"source":"ops_health"`, `gateway offline`, `curator failed`, `embedder failed`} {
		if !strings.Contains(logs, wantLog) {
			t.Fatalf("expected ops health log fragment %q in:\n%s", wantLog, logs)
		}
	}
}

func TestHoseDeliveryDiagnosticsAutoReplayAndClearSpool(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	plugDir := filepath.Join(stateDir, "plugins", "observability")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	rejectRequests := true
	var replayedMetrics, replayedLogs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		reject := rejectRequests
		if !reject {
			switch r.URL.Path {
			case "/api/v1/import/prometheus":
				replayedMetrics = append(replayedMetrics, string(raw))
			case "/insert/jsonline":
				replayedLogs = append(replayedLogs, string(raw))
			}
		}
		mu.Unlock()
		if reject {
			http.Error(w, "invalid identity key", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+srv.URL+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 14, 3, 15, 0, 0, time.UTC)
	h := NewHose(HoseOpts{
		StateDir:      stateDir,
		FlushInterval: time.Hour,
		NowFn:         func() time.Time { return now },
	})
	defer h.Close()

	h.RecordInferenceCall(telemetry.InferenceCall{
		CreatedAt: now.Format(time.RFC3339Nano),
		Lane:      "foreground",
		Module:    "chat",
		Stream:    "chat.web",
		Model:     "anthropic/claude-sonnet-4",
		Status:    "ok",
		CostUSD:   0.042,
	})
	if err := h.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	ds := h.DeliveryStatus()
	if ds.LastPushOK || ds.LastPushStatus != http.StatusUnauthorized || ds.ConsecutiveFailures == 0 || !strings.Contains(ds.LastPushError, "invalid identity key") {
		t.Fatalf("unexpected delivery failure status: %+v", ds)
	}
	if sp := InspectSpool(stateDir); sp.FileCount != 1 || sp.SizeBytes == 0 {
		t.Fatalf("expected failed push to spool locally, got %+v", sp)
	}

	// Recover upstream and push a second event -> should auto-replay and drain the spool file.
	mu.Lock()
	rejectRequests = false
	mu.Unlock()

	h.RecordOpsHealth(OpsHealthSample{AssistantReachable: true, DailySpendUSD: 0.042})
	if err := h.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := h.DeliveryStatus()
		sp := InspectSpool(stateDir)
		if st.LastPushOK && !st.Replaying && sp.FileCount == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if sp := InspectSpool(stateDir); sp.FileCount != 0 {
		t.Fatalf("expected spool to drain automatically on healthy push, got %+v", sp)
	}
	ds = h.DeliveryStatus()
	if !ds.LastPushOK || ds.ConsecutiveFailures != 0 || ds.ReplayedRecords == 0 {
		t.Fatalf("unexpected post-replay delivery status: %+v", ds)
	}

	mu.Lock()
	logsJoined := strings.Join(replayedLogs, "\n")
	metricsJoined := strings.Join(replayedMetrics, "\n")
	mu.Unlock()
	if !strings.Contains(logsJoined, `"cost_usd":0.042`) || !strings.Contains(metricsJoined, `fleet_inference_cost_usd_total`) {
		t.Fatalf("expected replayed inference record in logs/metrics:\nlogs:\n%s\nmetrics:\n%s", logsJoined, metricsJoined)
	}

	// Verify ClearSpool removes explicit leftover files.
	h.writeToSpool("log", []string{`{"_msg":"manual leftover"}`})
	if sp := InspectSpool(stateDir); sp.FileCount != 1 {
		t.Fatalf("expected manual spool file, got %+v", sp)
	}
	removed, err := ClearSpool(stateDir)
	if err != nil || removed != 1 || InspectSpool(stateDir).FileCount != 0 {
		t.Fatalf("expected ClearSpool to remove 1 file cleanly, removed=%d err=%v", removed, err)
	}
}

func TestHoseMonotonicCounterTimestampsAndFinitePromFloats(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	plugDir := filepath.Join(stateDir, "plugins", "observability")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var metricBodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/api/v1/import/prometheus" {
			mu.Lock()
			metricBodies = append(metricBodies, string(raw))
			mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+srv.URL+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	fixedNow := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	baseTS := fixedNow.UnixMilli()
	h := NewHose(HoseOpts{
		StateDir:      stateDir,
		FlushInterval: time.Hour,
		NowFn:         func() time.Time { return fixedNow },
	})
	defer h.Close()

	for range 3 {
		h.RecordHTTPRequest(HTTPMetricEvent{
			Service:      "edge",
			Subdomain:    "fleet",
			Method:       "GET",
			StatusCode:   200,
			Duration:     10 * time.Millisecond,
			IngressBytes: 64,
			EgressBytes:  128,
		})
		h.RecordPluginStoreOp(PluginStoreOpEvent{
			Plugin:     "slacker",
			Collection: "msgs",
			Action:     "upserted",
			Changed:    false,
			Duration:   5 * time.Millisecond,
		})
	}
	if err := h.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}

	mu.Lock()
	joined := strings.Join(metricBodies, "\n")
	mu.Unlock()

	extractTS := func(prefix string) []int64 {
		var out []int64
		for line := range strings.SplitSeq(joined, "\n") {
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			ts, err := strconv.ParseInt(fields[len(fields)-1], 10, 64)
			if err != nil {
				t.Fatalf("bad timestamp in %q: %v", line, err)
			}
			out = append(out, ts)
		}
		return out
	}

	httpTS := extractTS("fleet_http_requests_total{")
	storeTS := extractTS("fleet_plugin_store_ops_total{")
	want := []int64{baseTS, baseTS + 1, baseTS + 2}
	for name, got := range map[string][]int64{"http": httpTS, "store": storeTS} {
		if len(got) != len(want) {
			t.Fatalf("%s timestamps len = %d, want %d (got=%v)\nmetrics:\n%s", name, len(got), len(want), got, joined)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s timestamp[%d] = %d, want %d (got=%v)", name, i, got[i], want[i], got)
			}
		}
	}

	nanLines := appendPromFloat(nil, "test_metric", math.NaN(), 1234, "k", "v")
	infLines := appendPromFloat(nil, "test_metric", math.Inf(1), 1234, "k", "v")
	if len(nanLines) != 1 || nanLines[0] != `test_metric{k="v"} 0 1234` {
		t.Fatalf("unexpected NaN prom line: %v", nanLines)
	}
	if len(infLines) != 1 || infLines[0] != `test_metric{k="v"} 0 1234` {
		t.Fatalf("unexpected +Inf prom line: %v", infLines)
	}
}
