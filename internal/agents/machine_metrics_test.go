package agents

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestMachineMetricsRecordListAndPrune(t *testing.T) {
	hub, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatalf("Open hub: %v", err)
	}
	defer func() { _ = hub.Close() }()

	now := time.Now().UTC().Truncate(time.Second)
	oldSample := telemetry.MachineSample{
		Device:        "laptop",
		SampledAt:     now.Add(-8 * 24 * time.Hour).Format(time.RFC3339),
		Collector:     "node",
		CPUCores:      8,
		HostCPUPct:    12.5,
		FleetCPUPct:   8.0,
		FleetRSSBytes: 32 * 1024 * 1024,
	}
	if err := hub.RecordMachineSample(oldSample); err != nil {
		t.Fatalf("RecordMachineSample old: %v", err)
	}

	recentSample := telemetry.MachineSample{
		Device:            "laptop",
		SampledAt:         now.Add(-5 * time.Minute).Format(time.RFC3339),
		Collector:         "node",
		CPUCores:          8,
		HostCPUPct:        22.0,
		FleetCPUPct:       16.0,
		FleetCPUHostPct:   2.0,
		FleetRSSBytes:     48 * 1024 * 1024,
		FleetBinaryCount:  4,
		FleetProcessCount: 5,
		GoRuntime: &telemetry.GoRuntimeStats{
			Daemon:         "fleet node",
			PID:            1234,
			Goroutines:     42,
			HeapAllocBytes: 1024 * 1024,
		},
		FleetProcesses: []telemetry.FleetProcessInfo{
			{PID: 1234, Role: "fleet node", Category: "core", Binary: "fleet", RSSBytes: 36 * 1024 * 1024, Expected: true},
		},
	}
	if err := hub.RecordMachineSample(recentSample); err != nil {
		t.Fatalf("RecordMachineSample recent: %v", err)
	}

	latest, err := hub.ListLatestMachineSamples()
	if err != nil {
		t.Fatalf("ListLatestMachineSamples: %v", err)
	}
	if len(latest) != 1 || latest["laptop"].FleetBinaryCount != 4 {
		t.Fatalf("unexpected latest map: %+v", latest)
	}

	ts, ok := hub.LatestMachineSampleTime("laptop")
	if !ok || !ts.Equal(now.Add(-5*time.Minute)) {
		t.Fatalf("LatestMachineSampleTime = (%v, %v)", ts, ok)
	}

	hub.mu.Lock()
	if err := hub.pruneLocked(true); err != nil {
		hub.mu.Unlock()
		t.Fatalf("pruneLocked: %v", err)
	}
	hub.mu.Unlock()

	points, err := hub.ListMachineSamplePoints("laptop", now.Add(-14*24*time.Hour).Format(time.RFC3339), 100)
	if err != nil {
		t.Fatalf("ListMachineSamplePoints: %v", err)
	}
	if len(points) != 1 || points[0].FleetProcessCount != 5 || points[0].GoGoroutines != 42 {
		t.Fatalf("unexpected points after 7d prune: %+v", points)
	}
}
