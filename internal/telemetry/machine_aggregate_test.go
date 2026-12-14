package telemetry

import (
	"testing"
	"time"
)

func TestMachineSnapshotCacheAndBuildDashboard(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)

	cache := NewMachineSnapshotCache()
	sample := MachineSample{
		Device:            "studio",
		SampledAt:         now.Format(time.RFC3339Nano),
		OS:                "darwin",
		Arch:              "arm64",
		Model:             "Mac14,13",
		Collector:         "darwin-sysctl",
		CPUCores:          12,
		HostCPUPct:        42.0,
		MemTotalBytes:     64 << 30,
		MemUsedBytes:      56 << 30,
		MemUsedPct:        87.5,
		DiskTotalBytes:    1 << 40,
		DiskUsedBytes:     900 << 30,
		DiskUsedPct:       88.0,
		FleetBinaryCount:  2,
		FleetProcessCount: 2,
		BrowserRSSBytes:   256 << 20,
		OrphanCount:       1,
		GoRuntime:         &GoRuntimeStats{Daemon: "serve", PID: 1001, Goroutines: 30},
		FleetProcesses: []FleetProcessInfo{
			{PID: 1001, Role: "serve", Category: "core", CPUPct: 3.5, RSSBytes: 128 << 20, Expected: true},
			{PID: 2002, Role: "stale", Category: "orphan", CPUPct: 20.0, RSSBytes: 512 << 20, Expected: false},
		},
	}
	cache.Update(sample)
	sample.FleetProcesses[0].Role = "mutated"
	sample.GoRuntime.PID = 9999

	snap := cache.Snapshot()
	if snap["studio"].FleetProcesses[0].Role != "serve" || snap["studio"].GoRuntime.PID != 1001 {
		t.Fatalf("expected MachineSnapshotCache to isolate stored sample from external mutation: %+v", snap["studio"])
	}

	dash := BuildMachineDashboard(MachineDashboardInput{
		Window: "24h",
		Now:    now,
		Devices: []MachineDeviceSpec{
			{Name: "studio", Kind: "server", Online: true},
		},
		Latest: snap,
		Points: []MachineSamplePoint{
			{
				Device:            "studio",
				SampledAt:         now.Add(-15 * time.Minute).Format(time.RFC3339Nano),
				HostCPUPct:        42.0,
				MemUsedPct:        87.5,
				DiskUsedPct:       88.0,
				BrowserCPUHostPct: 1.5,
				FleetProcessCount: 2,
			},
		},
		RoleSeries: []MachineRoleSeries{
			{Device: "studio", Role: "serve", Category: "core", CPUPct: 3.5, RSSBytes: 128 << 20, Count: 1},
		},
		OrphanLogs: []OrphanLogEntry{
			{Time: now.Add(-1 * time.Minute).Format(time.RFC3339), Device: "studio", Message: "orphan pid=2002"},
		},
	})

	if dash.Summary.ReportingCount != 1 || dash.Summary.OnlineCount != 1 || dash.Summary.TotalOrphanProcesses != 1 {
		t.Fatalf("unexpected summary: %+v", dash.Summary)
	}
	if len(dash.Machines) != 1 || dash.Machines[0].Latest == nil || dash.Machines[0].Latest.Model != "Mac14,13" {
		t.Fatalf("unexpected machines: %+v", dash.Machines)
	}
	if len(dash.RoleSeries) != 1 || len(dash.OrphanLogs) != 1 || len(dash.Insights) == 0 {
		t.Fatalf("expected role_series, orphan_logs, and insights populated: %+v", dash)
	}
}
