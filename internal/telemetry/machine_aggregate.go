package telemetry

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// MachineSamplePoint is a compact historical time-series row without process lists.
type MachineSamplePoint struct {
	Device              string  `json:"device"`
	SampledAt           string  `json:"sampled_at"`
	HostCPUPct          float64 `json:"host_cpu_pct"`
	Load1               float64 `json:"load_1"`
	MemUsedPct          float64 `json:"mem_used_pct"`
	DiskUsedPct         float64 `json:"disk_used_pct"`
	FleetCPUPct         float64 `json:"fleet_cpu_pct"`
	FleetCPUHostPct     float64 `json:"fleet_cpu_host_pct"`
	FleetRSSBytes       int64   `json:"fleet_rss_bytes"`
	FleetMemPct         float64 `json:"fleet_mem_pct"`
	FleetBinaryCount    int     `json:"fleet_binary_count"`
	FleetProcessCount   int     `json:"fleet_process_count"`
	BrowserCPUPct       float64 `json:"browser_cpu_pct"`
	BrowserRSSBytes     int64   `json:"browser_rss_bytes"`
	BrowserProcessCount int     `json:"browser_process_count"`
	OrphanCount         int     `json:"orphan_count"`
	GoGoroutines        int     `json:"go_goroutines"`
	GoHeapBytes         uint64  `json:"go_heap_bytes"`
}

// MachineRoleBreakdown summarizes Fleet resource consumption by process category on a machine.
type MachineRoleBreakdown struct {
	Category string  `json:"category"`
	Count    int     `json:"count"`
	CPUPct   float64 `json:"cpu_pct"`
	RSSBytes int64   `json:"rss_bytes"`
}

// MachineWindowStats summarizes aggregated metrics across the selected query window.
type MachineWindowStats struct {
	Samples             int     `json:"samples"`
	AvgHostCPUPct       float64 `json:"avg_host_cpu_pct"`
	PeakHostCPUPct      float64 `json:"peak_host_cpu_pct"`
	AvgFleetCPUPct      float64 `json:"avg_fleet_cpu_pct"`
	PeakFleetCPUPct     float64 `json:"peak_fleet_cpu_pct"`
	AvgFleetCPUHostPct  float64 `json:"avg_fleet_cpu_host_pct"`
	PeakFleetCPUHostPct float64 `json:"peak_fleet_cpu_host_pct"`
	AvgMemUsedPct       float64 `json:"avg_mem_used_pct"`
	PeakMemUsedPct      float64 `json:"peak_mem_used_pct"`
	AvgFleetRSSBytes    int64   `json:"avg_fleet_rss_bytes"`
	PeakFleetRSSBytes   int64   `json:"peak_fleet_rss_bytes"`
	AvgBrowserRSSBytes  int64   `json:"avg_browser_rss_bytes"`
	PeakBrowserRSSBytes int64   `json:"peak_browser_rss_bytes"`
	PeakFleetProcesses  int     `json:"peak_fleet_processes"`
}

// MachineSummary combines identity, online status, latest sample, and window rollup for one host.
type MachineSummary struct {
	Device        string                 `json:"device"`
	Kind          string                 `json:"kind"`
	Online        bool                   `json:"online"`
	HasSample     bool                   `json:"has_sample"`
	Latest        *MachineSample         `json:"latest,omitempty"`
	Window        MachineWindowStats     `json:"window"`
	RoleBreakdown []MachineRoleBreakdown `json:"role_breakdown"`
}

// MachineTimelineBucket represents one fixed-duration time bucket for charts.
type MachineTimelineBucket struct {
	Timestamp         string  `json:"timestamp"`
	Samples           int     `json:"samples"`
	HostCPUPct        float64 `json:"host_cpu_pct"`
	FleetCPUPct       float64 `json:"fleet_cpu_pct"`
	FleetCPUHostPct   float64 `json:"fleet_cpu_host_pct"`
	MemUsedPct        float64 `json:"mem_used_pct"`
	FleetRSSBytes     int64   `json:"fleet_rss_bytes"`
	BrowserRSSBytes   int64   `json:"browser_rss_bytes"`
	FleetProcessCount int     `json:"fleet_process_count"`
	Load1             float64 `json:"load_1"`
}

// MachineInsight highlights a resource hotspot, orphan process, or host pressure condition.
type MachineInsight struct {
	Severity string `json:"severity"` // info | warn | danger
	Category string `json:"category"` // cpu | memory | processes | disk | load
	Device   string `json:"device"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
}

// MachineFleetTotals aggregates latest Fleet resource intensity across all reporting machines.
type MachineFleetTotals struct {
	MachineCount          int     `json:"machine_count"`
	ReportingCount        int     `json:"reporting_count"`
	OnlineCount           int     `json:"online_count"`
	TotalFleetBinaries    int     `json:"total_fleet_binaries"`
	TotalFleetProcesses   int     `json:"total_fleet_processes"`
	TotalBrowserProcesses int     `json:"total_browser_processes"`
	TotalOrphanProcesses  int     `json:"total_orphan_processes"`
	TotalFleetCPUPct      float64 `json:"total_fleet_cpu_pct"`
	AvgFleetCPUHostPct    float64 `json:"avg_fleet_cpu_host_pct"`
	TotalFleetRSSBytes    int64   `json:"total_fleet_rss_bytes"`
	TotalBrowserRSSBytes  int64   `json:"total_browser_rss_bytes"`
	HottestCPUDevice      string  `json:"hottest_cpu_device,omitempty"`
	HottestMemDevice      string  `json:"hottest_mem_device,omitempty"`
}

// MachineDashboard is the full response returned by GET /v1/telemetry/machines.
type MachineDashboard struct {
	Window         string                  `json:"window"`
	Since          string                  `json:"since"`
	GeneratedAt    string                  `json:"generated_at"`
	SelectedDevice string                  `json:"selected_device"`
	Summary        MachineFleetTotals      `json:"summary"`
	Machines       []MachineSummary        `json:"machines"`
	Timeline       []MachineTimelineBucket `json:"timeline"`
	Insights       []MachineInsight        `json:"insights"`
}

// MachineDeviceSpec identifies a known host in the fleet.
type MachineDeviceSpec struct {
	Name   string
	Kind   string
	Online bool
}

// MachineDashboardInput carries raw inputs for BuildMachineDashboard.
type MachineDashboardInput struct {
	Window         string
	Now            time.Time
	SelectedDevice string
	Devices        []MachineDeviceSpec
	Latest         map[string]MachineSample
	Points         []MachineSamplePoint
}

// ParseMachineWindow normalizes a machine telemetry window into label, duration, and bucket width.
func ParseMachineWindow(raw string) (label string, dur time.Duration, bucket time.Duration) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1h":
		return "1h", time.Hour, 2 * time.Minute
	case "6h":
		return "6h", 6 * time.Hour, 10 * time.Minute
	case "7d":
		return "7d", 7 * 24 * time.Hour, 3 * time.Hour
	default:
		return "24h", 24 * time.Hour, 30 * time.Minute
	}
}

// BuildMachineDashboard aggregates host resource snapshots and time-series points into a dashboard.
func BuildMachineDashboard(in MachineDashboardInput) MachineDashboard {
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	winLabel, winDur, bucketDur := ParseMachineWindow(in.Window)
	since := now.Add(-winDur)

	deviceMap := collectMachineDeviceSpecs(in)
	pointsByDev := groupPointsByDevice(in.Points, since)
	machines := make([]MachineSummary, 0, len(deviceMap))

	for _, spec := range deviceMap {
		var latestPtr *MachineSample
		if s, ok := in.Latest[spec.Name]; ok {
			copySample := s
			latestPtr = &copySample
		}
		pts := pointsByDev[spec.Name]
		machines = append(machines, MachineSummary{
			Device:        spec.Name,
			Kind:          spec.Kind,
			Online:        spec.Online,
			HasSample:     latestPtr != nil || len(pts) > 0,
			Latest:        latestPtr,
			Window:        computeMachineWindowStats(pts),
			RoleBreakdown: computeRoleBreakdown(latestPtr),
		})
	}

	sortMachineSummaries(machines)

	selected := resolveSelectedDevice(in.SelectedDevice, machines)
	timelinePoints := in.Points
	if selected != "" && selected != "all" {
		timelinePoints = pointsByDev[selected]
	}

	return MachineDashboard{
		Window:         winLabel,
		Since:          since.Format(time.RFC3339),
		GeneratedAt:    now.Format(time.RFC3339),
		SelectedDevice: selected,
		Summary:        computeMachineFleetTotals(machines),
		Machines:       machines,
		Timeline:       buildMachineTimeline(timelinePoints, since, now, bucketDur),
		Insights:       buildMachineInsights(machines),
	}
}

func collectMachineDeviceSpecs(in MachineDashboardInput) map[string]MachineDeviceSpec {
	out := make(map[string]MachineDeviceSpec, len(in.Devices)+len(in.Latest))
	for _, d := range in.Devices {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			continue
		}
		out[name] = MachineDeviceSpec{
			Name:   name,
			Kind:   cmp.Or(strings.TrimSpace(d.Kind), "mac"),
			Online: d.Online,
		}
	}
	for dev := range in.Latest {
		name := strings.TrimSpace(dev)
		if name == "" {
			continue
		}
		if _, exists := out[name]; !exists {
			out[name] = MachineDeviceSpec{Name: name, Kind: "mac"}
		}
	}
	for _, pt := range in.Points {
		name := strings.TrimSpace(pt.Device)
		if name == "" {
			continue
		}
		if _, exists := out[name]; !exists {
			out[name] = MachineDeviceSpec{Name: name, Kind: "mac"}
		}
	}
	return out
}

func groupPointsByDevice(points []MachineSamplePoint, since time.Time) map[string][]MachineSamplePoint {
	out := map[string][]MachineSamplePoint{}
	for _, pt := range points {
		if ts, err := time.Parse(time.RFC3339, pt.SampledAt); err == nil && ts.Before(since) {
			continue
		}
		dev := strings.TrimSpace(pt.Device)
		if dev == "" {
			continue
		}
		out[dev] = append(out[dev], pt)
	}
	return out
}

func sortMachineSummaries(machines []MachineSummary) {
	slices.SortFunc(machines, func(a, b MachineSummary) int {
		if a.Kind == "lighthouse" && b.Kind != "lighthouse" {
			return -1
		}
		if b.Kind == "lighthouse" && a.Kind != "lighthouse" {
			return 1
		}
		if a.Online != b.Online {
			if a.Online {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Device, b.Device)
	})
}

func resolveSelectedDevice(requested string, machines []MachineSummary) string {
	req := strings.TrimSpace(requested)
	if req == "all" {
		return "all"
	}
	if req != "" {
		for _, m := range machines {
			if m.Device == req {
				return req
			}
		}
	}
	for _, m := range machines {
		if m.HasSample {
			return m.Device
		}
	}
	if len(machines) > 0 {
		return machines[0].Device
	}
	return ""
}

func computeMachineWindowStats(pts []MachineSamplePoint) MachineWindowStats {
	n := len(pts)
	if n == 0 {
		return MachineWindowStats{}
	}
	var sumHostCPU, sumFleetCPU, sumFleetCPUHost, sumMem float64
	var sumFleetRSS, sumBrowserRSS int64
	var st MachineWindowStats
	st.Samples = n

	for _, p := range pts {
		sumHostCPU += p.HostCPUPct
		sumFleetCPU += p.FleetCPUPct
		sumFleetCPUHost += p.FleetCPUHostPct
		sumMem += p.MemUsedPct
		sumFleetRSS += p.FleetRSSBytes
		sumBrowserRSS += p.BrowserRSSBytes

		st.PeakHostCPUPct = max(st.PeakHostCPUPct, p.HostCPUPct)
		st.PeakFleetCPUPct = max(st.PeakFleetCPUPct, p.FleetCPUPct)
		st.PeakFleetCPUHostPct = max(st.PeakFleetCPUHostPct, p.FleetCPUHostPct)
		st.PeakMemUsedPct = max(st.PeakMemUsedPct, p.MemUsedPct)
		st.PeakFleetRSSBytes = max(st.PeakFleetRSSBytes, p.FleetRSSBytes)
		st.PeakBrowserRSSBytes = max(st.PeakBrowserRSSBytes, p.BrowserRSSBytes)
		st.PeakFleetProcesses = max(st.PeakFleetProcesses, p.FleetProcessCount)
	}

	fn := float64(n)
	st.AvgHostCPUPct = roundPct(sumHostCPU / fn)
	st.AvgFleetCPUPct = roundPct(sumFleetCPU / fn)
	st.AvgFleetCPUHostPct = roundPct(sumFleetCPUHost / fn)
	st.AvgMemUsedPct = roundPct(sumMem / fn)
	st.AvgFleetRSSBytes = sumFleetRSS / int64(n)
	st.AvgBrowserRSSBytes = sumBrowserRSS / int64(n)
	st.PeakHostCPUPct = roundPct(st.PeakHostCPUPct)
	st.PeakFleetCPUPct = roundPct(st.PeakFleetCPUPct)
	st.PeakFleetCPUHostPct = roundPct(st.PeakFleetCPUHostPct)
	st.PeakMemUsedPct = roundPct(st.PeakMemUsedPct)
	return st
}

func computeRoleBreakdown(sample *MachineSample) []MachineRoleBreakdown {
	if sample == nil || len(sample.FleetProcesses) == 0 {
		return []MachineRoleBreakdown{}
	}
	byCat := map[string]*MachineRoleBreakdown{}
	for _, p := range sample.FleetProcesses {
		cat := cmp.Or(p.Category, "other")
		entry := byCat[cat]
		if entry == nil {
			entry = &MachineRoleBreakdown{Category: cat}
			byCat[cat] = entry
		}
		entry.Count++
		entry.CPUPct += p.CPUPct
		entry.RSSBytes += p.RSSBytes
	}
	out := make([]MachineRoleBreakdown, 0, len(byCat))
	for _, item := range byCat {
		item.CPUPct = roundPct(item.CPUPct)
		out = append(out, *item)
	}
	slices.SortFunc(out, func(a, b MachineRoleBreakdown) int {
		if a.RSSBytes != b.RSSBytes {
			return cmp.Compare(b.RSSBytes, a.RSSBytes)
		}
		return cmp.Compare(a.Category, b.Category)
	})
	return out
}

func computeMachineFleetTotals(machines []MachineSummary) MachineFleetTotals {
	var totals MachineFleetTotals
	totals.MachineCount = len(machines)

	var sumHostShare float64
	var maxCPU, maxMem float64

	for _, m := range machines {
		if m.Online {
			totals.OnlineCount++
		}
		if m.Latest == nil {
			continue
		}
		s := m.Latest
		totals.ReportingCount++
		totals.TotalFleetBinaries += s.FleetBinaryCount
		totals.TotalFleetProcesses += s.FleetProcessCount
		totals.TotalBrowserProcesses += s.BrowserProcessCount
		totals.TotalOrphanProcesses += s.OrphanCount
		totals.TotalFleetCPUPct += s.FleetCPUPct
		totals.TotalFleetRSSBytes += s.FleetRSSBytes
		totals.TotalBrowserRSSBytes += s.BrowserRSSBytes
		sumHostShare += s.FleetCPUHostPct

		if s.FleetCPUPct > maxCPU || totals.HottestCPUDevice == "" {
			maxCPU = s.FleetCPUPct
			totals.HottestCPUDevice = m.Device
		}
		if float64(s.FleetRSSBytes) > maxMem || totals.HottestMemDevice == "" {
			maxMem = float64(s.FleetRSSBytes)
			totals.HottestMemDevice = m.Device
		}
	}

	totals.TotalFleetCPUPct = roundPct(totals.TotalFleetCPUPct)
	if totals.ReportingCount > 0 {
		totals.AvgFleetCPUHostPct = roundPct(sumHostShare / float64(totals.ReportingCount))
	}
	return totals
}

func buildMachineTimeline(points []MachineSamplePoint, since, now time.Time, bucketDur time.Duration) []MachineTimelineBucket {
	if len(points) == 0 || bucketDur <= 0 {
		return []MachineTimelineBucket{}
	}
	type acc struct {
		samples         int
		hostCPU         float64
		fleetCPU        float64
		fleetCPUHost    float64
		memPct          float64
		fleetRSS        int64
		browserRSS      int64
		fleetProcCount  int
		load1           float64
		bucketTimestamp time.Time
	}
	buckets := map[int64]*acc{}
	sinceUnix := since.Unix()
	durSec := max(int64(bucketDur.Seconds()), 1)

	for _, p := range points {
		ts, err := time.Parse(time.RFC3339, p.SampledAt)
		if err != nil || ts.Before(since) || ts.After(now.Add(time.Minute)) {
			continue
		}
		idx := max((ts.Unix()-sinceUnix)/durSec, 0)
		b := buckets[idx]
		if b == nil {
			b = &acc{bucketTimestamp: since.Add(time.Duration(idx) * bucketDur).UTC()}
			buckets[idx] = b
		}
		b.samples++
		b.hostCPU += p.HostCPUPct
		b.fleetCPU += p.FleetCPUPct
		b.fleetCPUHost += p.FleetCPUHostPct
		b.memPct += p.MemUsedPct
		b.fleetRSS += p.FleetRSSBytes
		b.browserRSS += p.BrowserRSSBytes
		b.fleetProcCount += p.FleetProcessCount
		b.load1 += p.Load1
	}

	keys := make([]int64, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	out := make([]MachineTimelineBucket, 0, len(keys))
	for _, k := range keys {
		b := buckets[k]
		n := float64(b.samples)
		ni := int64(b.samples)
		out = append(out, MachineTimelineBucket{
			Timestamp:         b.bucketTimestamp.Format(time.RFC3339),
			Samples:           b.samples,
			HostCPUPct:        roundPct(b.hostCPU / n),
			FleetCPUPct:       roundPct(b.fleetCPU / n),
			FleetCPUHostPct:   roundPct(b.fleetCPUHost / n),
			MemUsedPct:        roundPct(b.memPct / n),
			FleetRSSBytes:     b.fleetRSS / ni,
			BrowserRSSBytes:   b.browserRSS / ni,
			FleetProcessCount: b.fleetProcCount / b.samples,
			Load1:             roundPct(b.load1 / n),
		})
	}
	return out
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
			if rb.Category == "browser" {
				continue
			}
			parts = append(parts, fmt.Sprintf("%s=%d", rb.Category, rb.Count))
		}
		out = append(out, MachineInsight{
			Severity: "info",
			Category: "processes",
			Device:   m.Device,
			Title:    fmt.Sprintf("%d Fleet binaries running on %s", s.FleetBinaryCount, m.Device),
			Detail:   fmt.Sprintf("Multi-process isolation across roles (%s).", strings.Join(parts, ", ")),
		})
	}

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
	if s.MemUsedPct >= 93 {
		out = append(out, MachineInsight{
			Severity: "danger",
			Category: "memory",
			Device:   m.Device,
			Title:    fmt.Sprintf("Host memory critical on %s", m.Device),
			Detail:   fmt.Sprintf("Host RAM is %.1f%% used.", s.MemUsedPct),
		})
	} else if s.MemUsedPct >= 85 {
		out = append(out, MachineInsight{
			Severity: "warn",
			Category: "memory",
			Device:   m.Device,
			Title:    fmt.Sprintf("Host memory pressure on %s", m.Device),
			Detail:   fmt.Sprintf("Host RAM is %.1f%% used.", s.MemUsedPct),
		})
	}
	if s.DiskUsedPct >= 93 {
		out = append(out, MachineInsight{
			Severity: "danger",
			Category: "disk",
			Device:   m.Device,
			Title:    fmt.Sprintf("Disk nearly full on %s", m.Device),
			Detail:   fmt.Sprintf("Root filesystem is %.1f%% used.", s.DiskUsedPct),
		})
	} else if s.DiskUsedPct >= 85 {
		out = append(out, MachineInsight{
			Severity: "warn",
			Category: "disk",
			Device:   m.Device,
			Title:    fmt.Sprintf("High disk usage on %s", m.Device),
			Detail:   fmt.Sprintf("Root filesystem is %.1f%% used.", s.DiskUsedPct),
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
