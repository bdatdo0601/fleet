package telemetry

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

type machineTimelineAcc struct {
	samples         int
	hostCPU         float64
	fleetCPU        float64
	fleetCPUHost    float64
	browserCPUHost  float64
	memPct          float64
	fleetMemPct     float64
	memUsed         int64
	swapUsed        int64
	fleetRSS        int64
	browserRSS      int64
	diskPct         float64
	fleetProcCount  int
	load1           float64
	load5           float64
	load15          float64
	netRxRate       float64
	netTxRate       float64
	meshRxRate      float64
	meshTxRate      float64
	goGoroutines    int
	goHeapAlloc     uint64
	goHeapInuse     uint64
	goSys           uint64
	bucketTimestamp time.Time
}

func buildMachineTimeline(points []MachineSamplePoint, since, now time.Time, bucketDur time.Duration) []MachineTimelineBucket {
	if len(points) == 0 || bucketDur <= 0 {
		return []MachineTimelineBucket{}
	}
	buckets := map[int64]*machineTimelineAcc{}
	sinceUnix := since.Unix()
	durSec := max(int64(bucketDur.Seconds()), 1)

	for _, p := range points {
		ts, err := time.Parse(time.RFC3339Nano, p.SampledAt)
		if err != nil || ts.Before(since) || ts.After(now.Add(2*time.Minute)) {
			continue
		}
		idx := max((ts.Unix()-sinceUnix)/durSec, 0)
		b := buckets[idx]
		if b == nil {
			b = &machineTimelineAcc{bucketTimestamp: since.Add(time.Duration(idx) * bucketDur).UTC()}
			buckets[idx] = b
		}
		b.add(p)
	}

	keys := make([]int64, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	out := make([]MachineTimelineBucket, 0, len(keys))
	for _, k := range keys {
		out = append(out, buckets[k].toBucket())
	}
	return out
}

func (b *machineTimelineAcc) add(p MachineSamplePoint) {
	b.samples++
	b.hostCPU += p.HostCPUPct
	b.fleetCPU += p.FleetCPUPct
	b.fleetCPUHost += p.FleetCPUHostPct
	b.browserCPUHost += p.BrowserCPUHostPct
	b.memPct += p.MemUsedPct
	b.fleetMemPct += p.FleetMemPct
	b.memUsed += p.MemUsedBytes
	b.swapUsed += p.SwapUsedBytes
	b.fleetRSS += p.FleetRSSBytes
	b.browserRSS += p.BrowserRSSBytes
	b.diskPct += p.DiskUsedPct
	b.fleetProcCount += p.FleetProcessCount
	b.load1 += p.Load1
	b.load5 += p.Load5
	b.load15 += p.Load15
	b.netRxRate += p.NetRxBytesPerSec
	b.netTxRate += p.NetTxBytesPerSec
	b.meshRxRate += p.MeshRxBytesPerSec
	b.meshTxRate += p.MeshTxBytesPerSec
	b.goGoroutines += p.GoGoroutines
	b.goHeapAlloc += p.GoHeapBytes
	b.goHeapInuse += p.GoHeapInuseBytes
	b.goSys += p.GoSysBytes
}

func (b *machineTimelineAcc) toBucket() MachineTimelineBucket {
	n := float64(b.samples)
	ni := int64(b.samples)
	nu := uint64(b.samples)
	return MachineTimelineBucket{
		Timestamp:         b.bucketTimestamp.Format(time.RFC3339),
		Samples:           b.samples,
		HostCPUPct:        roundPct(b.hostCPU / n),
		FleetCPUPct:       roundPct(b.fleetCPU / n),
		FleetCPUHostPct:   roundPct(b.fleetCPUHost / n),
		BrowserCPUHostPct: roundPct(b.browserCPUHost / n),
		MemUsedPct:        roundPct(b.memPct / n),
		FleetMemPct:       roundPct(b.fleetMemPct / n),
		MemUsedBytes:      b.memUsed / ni,
		SwapUsedBytes:     b.swapUsed / ni,
		FleetRSSBytes:     b.fleetRSS / ni,
		BrowserRSSBytes:   b.browserRSS / ni,
		DiskUsedPct:       roundPct(b.diskPct / n),
		FleetProcessCount: b.fleetProcCount / b.samples,
		Load1:             roundPct(b.load1 / n),
		Load5:             roundPct(b.load5 / n),
		Load15:            roundPct(b.load15 / n),
		NetRxBytesPerSec:  roundPct(b.netRxRate / n),
		NetTxBytesPerSec:  roundPct(b.netTxRate / n),
		MeshRxBytesPerSec: roundPct(b.meshRxRate / n),
		MeshTxBytesPerSec: roundPct(b.meshTxRate / n),
		GoGoroutines:      b.goGoroutines / b.samples,
		GoHeapAllocBytes:  b.goHeapAlloc / nu,
		GoHeapInuseBytes:  b.goHeapInuse / nu,
		GoSysBytes:        b.goSys / nu,
	}
}

func buildMachineInsights(machines []MachineSummary) []MachineInsight {
	var insights []MachineInsight
	for _, m := range machines {
		if m.Latest == nil {
			continue
		}
		insights = append(insights, evaluateMachineInsights(m)...)
	}
	slices.SortStableFunc(insights, func(a, b MachineInsight) int {
		return cmp.Compare(insightRank(a.Severity), insightRank(b.Severity))
	})
	if len(insights) > 12 {
		insights = insights[:12]
	}
	if insights == nil {
		return []MachineInsight{}
	}
	return insights
}

func insightRank(sev string) int {
	switch sev {
	case "danger":
		return 0
	case "warn":
		return 1
	default:
		return 2
	}
}

func evaluateMachineInsights(m MachineSummary) []MachineInsight {
	var out []MachineInsight
	out = append(out, evaluateProcessInsights(m)...)
	out = append(out, evaluateComputeInsights(m)...)
	out = append(out, evaluateStorageInsights(m.Device, m.Latest)...)
	return out
}

func evaluateProcessInsights(m MachineSummary) []MachineInsight {
	s := m.Latest
	var out []MachineInsight
	if s.OrphanCount > 0 {
		pids := make([]string, 0, s.OrphanCount)
		for _, p := range s.FleetProcesses {
			if !p.Expected {
				pids = append(pids, fmt.Sprintf("%d (%s)", p.PID, p.Role))
			}
		}
		out = append(out, MachineInsight{
			Severity: "warn",
			Category: "processes",
			Device:   m.Device,
			Title:    fmt.Sprintf("%d orphaned Fleet test/temp process(es)", s.OrphanCount),
			Detail:   fmt.Sprintf("%s has temp-binary fleet process(es): %s.", m.Device, strings.Join(pids, ", ")),
		})
	}
	if s.FleetBinaryCount > 6 {
		parts := make([]string, 0, len(m.RoleBreakdown))
		for _, rb := range m.RoleBreakdown {
			if rb.Category != "browser" {
				parts = append(parts, fmt.Sprintf("%s=%d", rb.Category, rb.Count))
			}
		}
		out = append(out, MachineInsight{
			Severity: "info",
			Category: "processes",
			Device:   m.Device,
			Title:    fmt.Sprintf("%d Fleet binaries running on %s", s.FleetBinaryCount, m.Device),
			Detail:   fmt.Sprintf("Multi-process isolation across roles (%s).", strings.Join(parts, ", ")),
		})
	}
	return out
}

func evaluateComputeInsights(m MachineSummary) []MachineInsight {
	s := m.Latest
	var out []MachineInsight
	if m.Window.PeakFleetCPUHostPct >= 30 {
		out = append(out, MachineInsight{
			Severity: "danger",
			Category: "cpu",
			Device:   m.Device,
			Title:    fmt.Sprintf("High Fleet CPU spike on %s", m.Device),
			Detail:   fmt.Sprintf("Fleet peaked at %.1f%% of total host CPU (%.1f%% core-normalized).", m.Window.PeakFleetCPUHostPct, m.Window.PeakFleetCPUPct),
		})
	} else if m.Window.AvgFleetCPUHostPct >= 15 || s.FleetCPUPct >= 100 {
		out = append(out, MachineInsight{
			Severity: "warn",
			Category: "cpu",
			Device:   m.Device,
			Title:    fmt.Sprintf("Elevated Fleet CPU usage on %s", m.Device),
			Detail:   fmt.Sprintf("Current Fleet CPU is %.1f%% (%.1f%% of host capacity).", s.FleetCPUPct, s.FleetCPUHostPct),
		})
	}

	const mib = 1024 * 1024
	if s.FleetRSSBytes >= 512*mib || s.FleetMemPct >= 10 {
		out = append(out, MachineInsight{
			Severity: "warn",
			Category: "memory",
			Device:   m.Device,
			Title:    fmt.Sprintf("Elevated Fleet core memory on %s", m.Device),
			Detail:   fmt.Sprintf("Fleet binaries use %d MiB RSS (%.1f%% of host RAM).", s.FleetRSSBytes/mib, s.FleetMemPct),
		})
	}
	if s.BrowserRSSBytes >= 1536*mib {
		out = append(out, MachineInsight{
			Severity: "warn",
			Category: "memory",
			Device:   m.Device,
			Title:    fmt.Sprintf("Shared Fleet Chrome footprint high on %s", m.Device),
			Detail:   fmt.Sprintf("Shared browser uses %d MiB across %d process(es).", s.BrowserRSSBytes/mib, s.BrowserProcessCount),
		})
	}
	if s.CPUCores > 0 && s.Load1 > float64(s.CPUCores)*1.5 {
		out = append(out, MachineInsight{
			Severity: "warn",
			Category: "load",
			Device:   m.Device,
			Title:    fmt.Sprintf("High load average on %s", m.Device),
			Detail:   fmt.Sprintf("1m load average %.2f exceeds 1.5x %d cores.", s.Load1, s.CPUCores),
		})
	}
	return out
}

func evaluateStorageInsights(device string, s *MachineSample) []MachineInsight {
	var out []MachineInsight
	if s.MemUsedPct >= 93 {
		out = append(out, MachineInsight{
			Severity: "danger",
			Category: "memory",
			Device:   device,
			Title:    fmt.Sprintf("Host memory critical on %s", device),
			Detail:   fmt.Sprintf("Host RAM is %.1f%% used.", s.MemUsedPct),
		})
	} else if s.MemUsedPct >= 85 {
		out = append(out, MachineInsight{
			Severity: "warn",
			Category: "memory",
			Device:   device,
			Title:    fmt.Sprintf("Host memory pressure on %s", device),
			Detail:   fmt.Sprintf("Host RAM is %.1f%% used.", s.MemUsedPct),
		})
	}
	if s.DiskUsedPct >= 93 {
		out = append(out, MachineInsight{
			Severity: "danger",
			Category: "disk",
			Device:   device,
			Title:    fmt.Sprintf("Disk nearly full on %s", device),
			Detail:   fmt.Sprintf("Root filesystem is %.1f%% used.", s.DiskUsedPct),
		})
	} else if s.DiskUsedPct >= 85 {
		out = append(out, MachineInsight{
			Severity: "warn",
			Category: "disk",
			Device:   device,
			Title:    fmt.Sprintf("High disk usage on %s", device),
			Detail:   fmt.Sprintf("Root filesystem is %.1f%% used.", s.DiskUsedPct),
		})
	}
	return out
}
