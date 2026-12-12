package server

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func TestMachineTelemetryAuthWSHeartbeatAndSampleRPC(t *testing.T) {
	t.Parallel()
	f, _, bridge, srv, tmp := setupTestAssistantServer(t)
	f.AdminToken = "test-admin-secret-machine-0123456"
	_, workDev := approveTestDevice(t, f, tmp, "workbox", "mac", "managed")
	_, adminDev := approveTestDevice(t, f, tmp, "adminmac", "mac", "admin")

	// 1. Non-admin gets 403 on POST /v1/telemetry/machines/sample.
	f.IdentifyOverride = func(string) *registry.Device { return workDev }
	headers := map[string]string{adminTokenHeader: f.AdminToken}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/telemetry/machines/sample", http.MethodPost, `{}`, headers, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin POST /v1/telemetry/machines/sample, got %d", st)
	}

	// 2. Connect "workbox" over WS and send heartbeat carrying a spoofed device name.
	// Server must overwrite device with the authenticated WS identity ("workbox") in observability hose.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"
	conn, err := ws.DialWSWithHeaders(t.Context(), wsURL, nil, headers)
	if err != nil {
		t.Fatalf("DialWS failed: %v", err)
	}
	defer func() { _ = conn.Close() }()

	helloRaw, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{Device: "workbox", Providers: agents.DefaultProviderProfiles()},
	})
	if err := conn.WriteText(helloRaw); err != nil {
		t.Fatal(err)
	}
	_ = readWSFrameMatching(t, conn, func(fr agents.NodeFrame) bool { return fr.Type == "welcome" })

	hbRaw, _ := json.Marshal(agents.NodeFrame{
		Type: "heartbeat",
		Heartbeat: &agents.NodeHeartbeat{
			RawIDs: []string{},
			Machine: &telemetry.MachineSample{
				Device:            "spoofed-device",
				SampledAt:         time.Now().UTC().Format(time.RFC3339),
				Collector:         "node",
				CPUCores:          8,
				HostCPUPct:        18.5,
				MemTotalBytes:     16 * 1024 * 1024 * 1024,
				MemUsedBytes:      8 * 1024 * 1024 * 1024,
				MemUsedPct:        50.0,
				FleetCPUPct:       12.0,
				FleetCPUHostPct:   1.5,
				FleetRSSBytes:     40 * 1024 * 1024,
				FleetBinaryCount:  3,
				FleetProcessCount: 4,
				OrphanCount:       1,
				FleetProcesses: []telemetry.FleetProcessInfo{
					{PID: 101, Role: "fleet node", Category: "core", Binary: "fleet", RSSBytes: 35 * 1024 * 1024, Expected: true},
					{PID: 102, Role: "fleet test/temp", Category: "orphan", Binary: "fleet", RSSBytes: 5 * 1024 * 1024, Expected: false},
				},
			},
		},
	})
	if err := conn.WriteText(hbRaw); err != nil {
		t.Fatal(err)
	}

	hose := observability.DefaultHose(f.Root)
	var spoolRaw string
	deadline := time.Now().Add(3 * time.Second)
	for {
		_ = hose.Flush(t.Context())
		if data, readErr := os.ReadFile(observability.InspectSpool(f.Root).Path); readErr == nil {
			spoolRaw = string(data)
			if strings.Contains(spoolRaw, "fleet_machine_cpu_pct") && strings.Contains(spoolRaw, "workbox") {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for heartbeat machine sample in spool; got:\n%s", spoolRaw)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if strings.Contains(spoolRaw, "spoofed-device") {
		t.Fatalf("spoofed device leaked into spool:\n%s", spoolRaw)
	}

	// 3. Respond to node.profile RPC triggered by POST /v1/telemetry/machines/sample.
	f.IdentifyOverride = func(string) *registry.Device { return adminDev }
	rpcDone := make(chan struct{})
	go func() {
		defer close(rpcDone)
		reqFrame := readWSFrameMatching(t, conn, func(fr agents.NodeFrame) bool {
			return fr.Type == "rpc_req" && fr.RPCReq != nil && fr.RPCReq.Method == agents.RPCNodeProfile
		})
		resBytes, _ := json.Marshal(telemetry.MachineSample{
			Device:            "spoofed-again",
			SampledAt:         time.Now().UTC().Format(time.RFC3339),
			Collector:         "node",
			CPUCores:          8,
			HostCPUPct:        21.0,
			FleetCPUPct:       16.0,
			FleetCPUHostPct:   2.0,
			FleetRSSBytes:     44 * 1024 * 1024,
			FleetBinaryCount:  4,
			FleetProcessCount: 5,
		})
		respRaw, _ := json.Marshal(agents.NodeFrame{
			Type: "rpc_resp",
			RPCResp: &agents.RPCResponse{
				ID:     reqFrame.RPCReq.ID,
				Result: resBytes,
			},
		})
		_ = conn.WriteText(respRaw)
	}()

	st, _, body := doRawReq(t, srv.URL+"/v1/telemetry/machines/sample", http.MethodPost, `{"device":"workbox"}`, headers, "")
	if st != http.StatusOK {
		t.Fatalf("POST /v1/telemetry/machines/sample failed: %d (%s)", st, string(body))
	}
	<-rpcDone

	var sampleRes struct {
		OK      bool              `json:"ok"`
		Sampled []string          `json:"sampled"`
		Errors  map[string]string `json:"errors"`
	}
	if err := json.Unmarshal(body, &sampleRes); err != nil {
		t.Fatal(err)
	}
	if !sampleRes.OK || len(sampleRes.Sampled) != 1 || sampleRes.Sampled[0] != "workbox" {
		t.Fatalf("unexpected sample response: %+v", sampleRes)
	}

	if err := hose.Flush(t.Context()); err != nil {
		t.Fatalf("flush RPC sample: %v", err)
	}
	data, err := os.ReadFile(observability.InspectSpool(f.Root).Path)
	if err != nil {
		t.Fatalf("read spool after RPC: %v", err)
	}
	spoolRaw = string(data)
	if strings.Contains(spoolRaw, "spoofed-again") {
		t.Fatalf("spoofed RPC device leaked into spool:\n%s", spoolRaw)
	}
	if !strings.Contains(spoolRaw, "21") {
		t.Fatalf("expected RPC sample value 21 in spool:\n%s", spoolRaw)
	}

	// 4. Ops health sampler emits assistant, curator, and embedder gauges into the hose.
	sampleOpsHealthOnce(t.Context(), f, bridge)
	if err := hose.Flush(t.Context()); err != nil {
		t.Fatalf("flush ops health: %v", err)
	}
	data, err = os.ReadFile(observability.InspectSpool(f.Root).Path)
	if err != nil {
		t.Fatalf("read spool after ops health: %v", err)
	}
	spoolRaw = string(data)
	for _, metric := range []string{"fleet_assistant_reachable", "fleet_curator_pending_jobs", "fleet_embedder_total_count"} {
		if !strings.Contains(spoolRaw, metric) {
			t.Fatalf("expected ops metric %q in spool:\n%s", metric, spoolRaw)
		}
	}
}
