package telemetry

import (
	"cmp"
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
	Load5               float64 `json:"load_5"`
	Load15              float64 `json:"load_15"`
	MemTotalBytes       int64   `json:"mem_total_bytes"`
	MemUsedBytes        int64   `json:"mem_used_bytes"`
	MemUsedPct          float64 `json:"mem_used_pct"`
	SwapUsedBytes       int64   `json:"swap_used_bytes"`
	DiskTotalBytes      int64   `json:"disk_total_bytes"`
	DiskUsedBytes       int64   `json:"disk_used_bytes"`
	DiskUsedPct         float64 `json:"disk_used_pct"`
	UptimeSeconds       int64   `json:"uptime_seconds"`
	TotalProcesses      int     `json:"total_processes"`
	NetRxBytesPerSec    float64 `json:"net_rx_bytes_per_sec"`
	NetTxBytesPerSec    float64 `json:"net_tx_bytes_per_sec"`
	MeshRxBytesPerSec   float64 `json:"mesh_rx_bytes_per_sec"`
	MeshTxBytesPerSec   float64 `json:"mesh_tx_bytes_per_sec"`
	FleetCPUPct         float64 `json:"fleet_cpu_pct"`
	FleetCPUHostPct     float64 `json:"fleet_cpu_host_pct"`
	FleetRSSBytes       int64   `json:"fleet_rss_bytes"`
	FleetMemPct         float64 `json:"fleet_mem_pct"`
	FleetBinaryCount    int     `json:"fleet_binary_count"`
	FleetProcessCount   int     `json:"fleet_process_count"`
	BrowserCPUPct       float64 `json:"browser_cpu_pct"`
	BrowserCPUHostPct   float64 `json:"browser_cpu_host_pct"`
	BrowserRSSBytes     int64   `json:"browser_rss_bytes"`
	BrowserProcessCount int     `json:"browser_process_count"`
	OrphanCount         int     `json:"orphan_count"`
	GoGoroutines        int     `json:"go_goroutines"`
	GoHeapBytes         uint64  `json:"go_heap_bytes"`
	GoHeapInuseBytes    uint64  `json:"go_heap_inuse_bytes"`
	GoSysBytes          uint64  `json:"go_sys_bytes"`
	GoGCCycles          uint32  `json:"go_gc_cycles"`
	GoUptimeSeconds     int64   `json:"go_uptime_seconds"`
}

// MachineRoleBreakdown summarizes Fleet resource consumption by process category or role on a machine.
type MachineRoleBreakdown struct {
	Category string  `json:"category"`
	Count    int     `json:"count"`
	CPUPct   float64 `json:"cpu_pct"`
	RSSBytes int64   `json:"rss_bytes"`
}

// MachineRoleSeries summarizes historical Fleet process role usage from VictoriaMetrics.
type MachineRoleSeries struct {
	Device   string  `json:"device"`
	Role     string  `json:"role"`
	Category string  `json:"category"`
	CPUPct   float64 `json:"cpu_pct"`
	RSSBytes int64   `json:"rss_bytes"`
	Count    int     `json:"count"`
}

// OrphanLogEntry represents one orphan process alert log from VictoriaLogs.
type OrphanLogEntry struct {
	Time    string `json:"time"`
	Device  string `json:"device"`
	Message string `json:"message"`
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
	BrowserCPUHostPct float64 `json:"browser_cpu_host_pct"`
	MemUsedPct        float64 `json:"mem_used_pct"`
	FleetMemPct       float64 `json:"fleet_mem_pct"`
	MemUsedBytes      int64   `json:"mem_used_bytes"`
	SwapUsedBytes     int64   `json:"swap_used_bytes"`
	FleetRSSBytes     int64   `json:"fleet_rss_bytes"`
	BrowserRSSBytes   int64   `json:"browser_rss_bytes"`
	DiskUsedPct       float64 `json:"disk_used_pct"`
	FleetProcessCount int     `json:"fleet_process_count"`
	Load1             float64 `json:"load_1"`
	Load5             float64 `json:"load_5"`
	Load15            float64 `json:"load_15"`
	NetRxBytesPerSec  float64 `json:"net_rx_bytes_per_sec"`
	NetTxBytesPerSec  float64 `json:"net_tx_bytes_per_sec"`
	MeshRxBytesPerSec float64 `json:"mesh_rx_bytes_per_sec"`
	MeshTxBytesPerSec float64 `json:"mesh_tx_bytes_per_sec"`
	GoGoroutines      int     `json:"go_goroutines"`
	GoHeapAllocBytes  uint64  `json:"go_heap_alloc_bytes"`
	GoHeapInuseBytes  uint64  `json:"go_heap_inuse_bytes"`
	GoSysBytes        uint64  `json:"go_sys_bytes"`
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
	RoleSeries     []MachineRoleSeries     `json:"role_series"`
	OrphanLogs     []OrphanLogEntry        `json:"orphan_logs"`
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
	RoleSeries     []MachineRoleSeries
	OrphanLogs     []OrphanLogEntry
}

// ParseMachineWindow normalizes a machine telemetry window into label, duration, and bucket width.
func ParseMachineWindow(raw string) (label string, dur, bucket time.Duration) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1h":
		return "1h", time.Hour, 2 * time.Minute
	case "6h":
		return "6h", 6 * time.Hour, 10 * time.Minute
	case "7d":
		return "7d", 7 * 24 * time.Hour, 3 * time.Hour
	case "30d":
		return "30d", 30 * 24 * time.Hour, 12 * time.Hour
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
		} else if pts := pointsByDev[spec.Name]; len(pts) > 0 {
			derived := sampleFromLatestPoint(spec, pts[len(pts)-1])
			latestPtr = &derived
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

	roleSeries := filterRoleSeries(in.RoleSeries, selected)
	orphanLogs := in.OrphanLogs
	if orphanLogs == nil {
		orphanLogs = []OrphanLogEntry{}
	}

	return MachineDashboard{
		Window:         winLabel,
		Since:          since.Format(time.RFC3339),
		GeneratedAt:    now.Format(time.RFC3339),
		SelectedDevice: selected,
		Summary:        computeMachineFleetTotals(machines),
		Machines:       machines,
		Timeline:       buildMachineTimeline(timelinePoints, since, now, bucketDur),
		RoleSeries:     roleSeries,
		OrphanLogs:     orphanLogs,
		Insights:       buildMachineInsights(machines),
	}
}

func sampleFromLatestPoint(spec MachineDeviceSpec, pt MachineSamplePoint) MachineSample {
	return MachineSample{
		Device:              spec.Name,
		SampledAt:           pt.SampledAt,
		Collector:           "metrics",
		HostCPUPct:          pt.HostCPUPct,
		Load1:               pt.Load1,
		Load5:               pt.Load5,
		Load15:              pt.Load15,
		MemTotalBytes:       pt.MemTotalBytes,
		MemUsedBytes:        pt.MemUsedBytes,
		MemUsedPct:          pt.MemUsedPct,
		SwapUsedBytes:       pt.SwapUsedBytes,
		DiskTotalBytes:      pt.DiskTotalBytes,
		DiskUsedBytes:       pt.DiskUsedBytes,
		DiskUsedPct:         pt.DiskUsedPct,
		UptimeSeconds:       pt.UptimeSeconds,
		TotalProcesses:      pt.TotalProcesses,
		FleetCPUPct:         pt.FleetCPUPct,
		FleetCPUHostPct:     pt.FleetCPUHostPct,
		FleetRSSBytes:       pt.FleetRSSBytes,
		FleetMemPct:         pt.FleetMemPct,
		FleetBinaryCount:    pt.FleetBinaryCount,
		FleetProcessCount:   pt.FleetProcessCount,
		BrowserCPUPct:       pt.BrowserCPUPct,
		BrowserRSSBytes:     pt.BrowserRSSBytes,
		BrowserProcessCount: pt.BrowserProcessCount,
		OrphanCount:         pt.OrphanCount,
		GoRuntime: &GoRuntimeStats{
			Daemon:         "fleet",
			Goroutines:     pt.GoGoroutines,
			HeapAllocBytes: pt.GoHeapBytes,
			HeapInuseBytes: pt.GoHeapInuseBytes,
			SysBytes:       pt.GoSysBytes,
			NumGC:          pt.GoGCCycles,
			UptimeSeconds:  pt.GoUptimeSeconds,
		},
		FleetProcesses:   []FleetProcessInfo{},
		TopHostProcesses: []HostProcessInfo{},
	}
}

func filterRoleSeries(all []MachineRoleSeries, selected string) []MachineRoleSeries {
	out := make([]MachineRoleSeries, 0, len(all))
	for _, item := range all {
		if selected != "" && selected != "all" && item.Device != selected {
			continue
		}
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b MachineRoleSeries) int {
		if a.RSSBytes != b.RSSBytes {
			return cmp.Compare(b.RSSBytes, a.RSSBytes)
		}
		if d := cmp.Compare(a.Device, b.Device); d != 0 {
			return d
		}
		return cmp.Compare(a.Role, b.Role)
	})
	return out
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
		if name != "" {
			if _, exists := out[name]; !exists {
				out[name] = MachineDeviceSpec{Name: name, Kind: "mac"}
			}
		}
	}
	for _, pt := range in.Points {
		name := strings.TrimSpace(pt.Device)
		if name != "" {
			if _, exists := out[name]; !exists {
				out[name] = MachineDeviceSpec{Name: name, Kind: "mac"}
			}
		}
	}
	return out
}

func groupPointsByDevice(points []MachineSamplePoint, since time.Time) map[string][]MachineSamplePoint {
	out := map[string][]MachineSamplePoint{}
	for _, pt := range points {
		if ts, err := time.Parse(time.RFC3339Nano, pt.SampledAt); err == nil && ts.Before(since) {
			continue
		}
		dev := strings.TrimSpace(pt.Device)
		if dev == "" {
			continue
		}
		out[dev] = append(out[dev], pt)
	}
	for dev := range out {
		slices.SortFunc(out[dev], func(a, b MachineSamplePoint) int {
			return cmp.Compare(a.SampledAt, b.SampledAt)
		})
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
