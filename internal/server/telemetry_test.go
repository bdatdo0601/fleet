package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestNativeTelemetryEndpointsEndToEnd(t *testing.T) {
	t.Parallel()
	f, _, _, _, dir := setupTestAssistantServer(t)
	f.AdminToken = "test-admin-secret-telemetry-0123456"
	_, adminDev := approveTestDevice(t, f, dir, "adminmac", "mac", "admin")
	f.IdentifyOverride = func(string) *registry.Device { return adminDev }
	if _, _, err := auth.EnsureIdentityKey(f.Root); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	tsUnix := float64(now.Unix())
	f.MachineCache.Update(telemetry.MachineSample{
		Device:        "adminmac",
		SampledAt:     now.Format(time.RFC3339Nano),
		OS:            "darwin",
		Arch:          "arm64",
		Model:         "MacBookPro18,2",
		Collector:     "darwin-sysctl",
		CPUCores:      10,
		HostCPUPct:    31.5,
		MemTotalBytes: 32 << 30,
		MemUsedBytes:  16 << 30,
		MemUsedPct:    50.0,
		FleetProcesses: []telemetry.FleetProcessInfo{
			{PID: 555, Role: "serve", Category: "core", CPUPct: 2.5, RSSBytes: 128 << 20, Expected: true},
		},
	})

	var signedQueries atomic.Int64
	var sawSortedLogsQuery atomic.Bool
	mockOBS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(auth.HeaderIdentity) == "" {
			http.Error(w, "missing X-Fleet-Identity", http.StatusUnauthorized)
			return
		}
		signedQueries.Add(1)
		qExpr := r.URL.Query().Get("query")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/query":
			handleMockVMInstant(w, qExpr, tsUnix)
		case "/api/v1/query_range":
			handleMockVMRange(w, qExpr, tsUnix)
		case "/select/logsql/query":
			if strings.Contains(qExpr, "timeout") && strings.Contains(qExpr, "| sort by (_time desc)") {
				sawSortedLogsQuery.Store(true)
			}
			handleMockVLQuery(w, qExpr, now)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockOBS.Close()

	plugDir := filepath.Join(f.Root, "plugins", "observability")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+mockOBS.URL+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(f, true)
	getJSON := func(target string, out any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443"+target, nil)
		req.Header.Set(adminTokenHeader, f.AdminToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", target, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
	}

	var infDash telemetry.Dashboard
	getJSON("/v1/telemetry/inference?window=24h", &infDash)
	if infDash.Totals.Calls != 1 || infDash.Totals.CostUSD < 0.149 || infDash.Totals.CostUSD > 0.151 {
		t.Fatalf("unexpected inference dashboard totals: %+v", infDash.Totals)
	}

	var machDash telemetry.MachineDashboard
	getJSON("/v1/telemetry/machines?window=24h", &machDash)
	var adminMach *telemetry.MachineSummary
	for i := range machDash.Machines {
		if machDash.Machines[i].Device == "adminmac" {
			adminMach = &machDash.Machines[i]
			break
		}
	}
	if adminMach == nil || adminMach.Latest == nil || adminMach.Latest.Model != "MacBookPro18,2" {
		t.Fatalf("unexpected machines dashboard: %+v", machDash.Machines)
	}

	var opsDash opsDashboardResponse
	getJSON("/v1/telemetry/ops?window=24h", &opsDash)
	if opsDash.Health.DailySpendUSD < 0.149 {
		t.Fatalf("unexpected ops daily spend: %+v", opsDash.Health)
	}

	var trafficDash trafficDashboardResponse
	getJSON("/v1/telemetry/traffic?window=24h", &trafficDash)
	if trafficDash.Totals.Requests != 42 || len(trafficDash.ByEndpoint) != 1 || trafficDash.ByEndpoint[0].Subdomain != "chat.mesh.example.com" {
		t.Fatalf("unexpected traffic dashboard: totals=%+v endpoints=%+v", trafficDash.Totals, trafficDash.ByEndpoint)
	}

	var logsDash logsExplorerResponse
	getJSON("/v1/telemetry/logs?window=1h&q=timeout", &logsDash)
	if len(logsDash.Rows) != 1 || len(logsDash.Stats) == 0 || !sawSortedLogsQuery.Load() || logsDash.Limit != 500 {
		t.Fatalf("unexpected logs explorer response: rows=%d stats=%d sorted=%v limit=%d", len(logsDash.Rows), len(logsDash.Stats), sawSortedLogsQuery.Load(), logsDash.Limit)
	}

	if signedQueries.Load() == 0 {
		t.Fatal("expected signed X-Fleet-Identity requests to mock observability upstream")
	}
}

func handleMockVMInstant(w http.ResponseWriter, qExpr string, tsUnix float64) {
	switch {
	case strings.Contains(qExpr, "fleet_machine_info"):
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"device":"adminmac","os":"darwin","arch":"arm64","model":"MacBookPro18,2","collector":"darwin-sysctl"},"value":[%.0f,"1"]}]}}`, tsUnix)
	case strings.Contains(qExpr, "fleet_http_requests_total"):
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"service":"edge","subdomain":"chat.mesh.example.com","status_class":"2xx"},"value":[%.0f,"42"]}]}}`, tsUnix)
	case strings.Contains(qExpr, "fleet_http_ingress_bytes_total"):
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"service":"edge","subdomain":"chat.mesh.example.com"},"value":[%.0f,"1024"]}]}}`, tsUnix)
	case strings.Contains(qExpr, "fleet_http_egress_bytes_total"):
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"service":"edge","subdomain":"chat.mesh.example.com"},"value":[%.0f,"8192"]}]}}`, tsUnix)
	case strings.Contains(qExpr, "fleet_http_request_duration_seconds_sum"):
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"service":"edge","subdomain":"chat.mesh.example.com"},"value":[%.0f,"1.68"]}]}}`, tsUnix)
	default:
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
	}
}

func handleMockVMRange(w http.ResponseWriter, qExpr string, tsUnix float64) {
	switch {
	case strings.Contains(qExpr, "fleet_machine_cpu_pct"):
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"device":"adminmac"},"values":[[%.0f,"31.5"]]}]}}`, tsUnix)
	case strings.Contains(qExpr, "fleet_assistant_daily_spend_usd"):
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{},"values":[[%.0f,"0.15"]]}]}}`, tsUnix)
	case strings.Contains(qExpr, "fleet_http_requests_total"):
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{},"values":[[%.0f,"1.5"]]}]}}`, tsUnix)
	default:
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
	}
}

func handleMockVLQuery(w http.ResponseWriter, qExpr string, now time.Time) {
	ts := now.Format(time.RFC3339Nano)
	switch {
	case strings.Contains(qExpr, "source:inference_call"):
		_, _ = fmt.Fprintf(w, `{"_time":"%s","service":"assistant","source":"inference_call","lane":"foreground","module":"assistant","stream":"chat_reply","call_kind":"stream_chat","provider":"openrouter","model":"anthropic/claude-sonnet-4","status":"ok","duration_ms":"450","prompt_tokens":"1000","completion_tokens":"250","cost_usd":"0.15"}`+"\n", ts)
	case strings.Contains(qExpr, "source:machine_orphan"):
		_, _ = fmt.Fprintf(w, `{"_time":"%s","service":"machine-profiler","source":"machine_orphan","level":"warn","stream":"adminmac","_msg":"orphan pid=99"}`+"\n", ts)
	default:
		_, _ = fmt.Fprintf(w, `{"_time":"%s","service":"assistant","source":"ops_health","level":"error","_msg":"upstream request timeout"}`+"\n", ts)
	}
}

func TestTelemetryDashboardsHandleNonFiniteVMSamples(t *testing.T) {
	t.Parallel()
	f, _, _, _, dir := setupTestAssistantServer(t)
	f.AdminToken = "test-admin-secret-telemetry-nan-inf"
	_, adminDev := approveTestDevice(t, f, dir, "adminmac", "mac", "admin")
	f.IdentifyOverride = func(string) *registry.Device { return adminDev }
	if _, _, err := auth.EnsureIdentityKey(f.Root); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	tsUnix := float64(now.Unix())
	mockOBS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		qExpr := r.URL.Query().Get("query")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/query":
			if strings.Contains(qExpr, "fleet_http_requests_total") {
				_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"service":"edge","subdomain":"fleet","status_class":"2xx"},"value":[%.0f,"10"]},{"metric":{"service":"edge","subdomain":"bad","status_class":"5xx"},"value":[%.0f,"+Inf"]}]}}`, tsUnix, tsUnix)
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
		case "/api/v1/query_range":
			switch {
			case strings.Contains(qExpr, "fleet_http_requests_total"):
				_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{},"values":[[%.0f,"2.5"],[%.0f,"+Inf"],[%.0f,"NaN"]]}]}}`, tsUnix-60, tsUnix, tsUnix+60)
			case strings.Contains(qExpr, "fleet_http_request_duration_seconds_sum"):
				_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{},"values":[[%.0f,"0.05"],[%.0f,"-Inf"]]}]}}`, tsUnix-60, tsUnix)
			case strings.Contains(qExpr, "fleet_plugin_store_ops_total"):
				_, _ = fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{},"values":[[%.0f,"1.2"],[%.0f,"+Inf"]]}]}}`, tsUnix-60, tsUnix)
			default:
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
			}
		case "/select/logsql/query":
			if strings.Contains(qExpr, "source:inference_call") {
				_, _ = fmt.Fprintf(w, `{"_time":"%s","service":"assistant","source":"inference_call","lane":"foreground","module":"assistant","stream":"chat_reply","call_kind":"stream_chat","provider":"openrouter","model":"anthropic/claude-sonnet-4","status":"ok","duration_ms":"200","prompt_tokens":"100","completion_tokens":"50","cost_usd":"0.01"}`+"\n", now.Format(time.RFC3339Nano))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockOBS.Close()

	plugDir := filepath.Join(f.Root, "plugins", "observability")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"name":"observability","version":"1.0.0","service":{"upstream":"`+mockOBS.URL+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(f, true)
	for _, path := range []string{"/v1/telemetry/traffic?window=24h", "/v1/telemetry/ops?window=24h"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443"+path, nil)
		req.Header.Set(adminTokenHeader, f.AdminToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
		}
		if !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("GET %s returned invalid JSON: %s", path, rec.Body.String())
		}
	}
}
