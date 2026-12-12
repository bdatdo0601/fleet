package node

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestDaemonDispatchRPCNodeProfileAndHeartbeatMachine(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	d, err := New(Opts{
		Device:     "test-mac",
		APIURL:     "http://127.0.0.1:7443",
		StateDir:   t.TempDir(),
		HomeDir:    t.TempDir(),
		SocketPath: t.TempDir() + "/node.sock",
		CollectMachineFn: func(context.Context) (telemetry.MachineSample, error) {
			return telemetry.MachineSample{
				SampledAt:         now.Format(time.RFC3339),
				Collector:         "node",
				CPUCores:          8,
				HostCPUPct:        14.0,
				FleetCPUPct:       8.0,
				FleetRSSBytes:     30 * 1024 * 1024,
				FleetBinaryCount:  2,
				FleetProcessCount: 2,
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("New daemon: %v", err)
	}

	resp := d.dispatchRPC(t.Context(), agents.RPCRequest{
		ID:     "rpc-prof-1",
		Method: agents.RPCNodeProfile,
	})
	if resp.Error != "" {
		t.Fatalf("dispatchRPC(node.profile) error: %s", resp.Error)
	}
	var got telemetry.MachineSample
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("unmarshal profile RPC result: %v", err)
	}
	if got.Device != "test-mac" || got.FleetBinaryCount != 2 {
		t.Fatalf("unexpected profile RPC result: %+v", got)
	}

	_, _ = d.openOutboxWithSnapshot()
	d.sendHeartbeat(t.Context())

	d.mu.Lock()
	var hbFrame *agents.NodeHeartbeat
	for _, fr := range d.out {
		if fr.Type == "heartbeat" && fr.Heartbeat != nil {
			hbFrame = fr.Heartbeat
		}
	}
	d.mu.Unlock()
	if hbFrame == nil || hbFrame.Machine == nil || hbFrame.Machine.Device != "test-mac" {
		t.Fatalf("expected heartbeat with machine sample, got %+v", hbFrame)
	}
}
