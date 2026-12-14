package server

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func registerMachineTelemetryDashboardRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/telemetry/machines", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		now := time.Now().UTC()
		winLabel, winDur, bucketDur := telemetry.ParseMachineWindow(q.Get("window"))
		since := now.Add(-winDur)

		devices := collectKnownMachineDevices(fleet)
		latest := map[string]telemetry.MachineSample{}
		if fleet != nil && fleet.MachineCache != nil {
			latest = fleet.MachineCache.Snapshot()
		}

		var points []telemetry.MachineSamplePoint
		var roleSeries []telemetry.MachineRoleSeries
		var orphanLogs []telemetry.OrphanLogEntry
		if cli, ok := newObsQueryClient(fleet); ok {
			var err error
			points, roleSeries, orphanLogs, err = queryVMMachineHistory(r.Context(), cli, since, now, bucketDur)
			if err != nil {
				return &core.FleetError{Msg: "query machine telemetry: " + err.Error(), Status: http.StatusBadGateway}
			}
			enrichLatestWithMachineInfo(r.Context(), cli, latest)
		}

		dash := telemetry.BuildMachineDashboard(telemetry.MachineDashboardInput{
			Window:         winLabel,
			Now:            now,
			SelectedDevice: q.Get("device"),
			Devices:        devices,
			Latest:         latest,
			Points:         points,
			RoleSeries:     roleSeries,
			OrphanLogs:     orphanLogs,
		})
		writeJSONForRequest(w, r, http.StatusOK, dash)
		return nil
	}))
}

func collectKnownMachineDevices(fleet *core.Fleet) []telemetry.MachineDeviceSpec {
	if fleet == nil || fleet.Registry == nil {
		return nil
	}
	devs, err := fleet.List()
	if err != nil {
		return nil
	}
	var onlineMap map[string]bool
	if fleet.Broker != nil {
		onlineMap = fleet.Broker.OnlineDevices()
	}
	lhName := resolveLighthouseName(fleet)
	out := make([]telemetry.MachineDeviceSpec, 0, len(devs))
	for _, d := range devs {
		if d.Kind == "mobile" || d.RevokedAt != nil {
			continue
		}
		online := onlineMap[d.Name]
		if d.Kind == "lighthouse" || d.Name == lhName {
			online = true
		}
		out = append(out, telemetry.MachineDeviceSpec{
			Name:   d.Name,
			Kind:   d.Kind,
			Online: online,
		})
	}
	return out
}

func queryVMMachineHistory(
	ctx context.Context,
	cli *obsQueryClient,
	since, now time.Time,
	step time.Duration,
) ([]telemetry.MachineSamplePoint, []telemetry.MachineRoleSeries, []telemetry.OrphanLogEntry, error) {
	step = max(step, time.Minute)
	gaugeSeries, err := cli.QueryVMRange(ctx, `{__name__=~"fleet_machine_.*|fleet_browser_.*|fleet_go_.*"}`, since, now, step)
	if err != nil {
		return nil, nil, nil, err
	}

	type pointKey struct {
		dev string
		ts  int64
	}
	byKey := map[pointKey]*telemetry.MachineSamplePoint{}
	ensurePt := func(dev string, ts int64) *telemetry.MachineSamplePoint {
		k := pointKey{dev: dev, ts: ts}
		pt := byKey[k]
		if pt == nil {
			pt = &telemetry.MachineSamplePoint{
				Device:    dev,
				SampledAt: time.Unix(ts, 0).UTC().Format(time.RFC3339),
			}
			byKey[k] = pt
		}
		return pt
	}

	for _, s := range gaugeSeries {
		name := s.Metric["__name__"]
		dev := strings.TrimSpace(s.Metric["device"])
		if dev == "" || name == "fleet_machine_info" || name == "fleet_machine_online" || name == "fleet_go_runtime_info" {
			continue
		}
		for _, pair := range s.Values {
			assignMachineGaugeMetric(ensurePt(dev, pair.ts), name, pair.val)
		}
	}

	rateExprs := []struct {
		kind string
		expr string
	}{
		{"net_rx", `sum by (device) (rate(fleet_machine_net_rx_bytes_total[5m]))`},
		{"net_tx", `sum by (device) (rate(fleet_machine_net_tx_bytes_total[5m]))`},
		{"mesh_rx", `sum by (device) (rate(fleet_machine_mesh_net_rx_bytes_total[5m]))`},
		{"mesh_tx", `sum by (device) (rate(fleet_machine_mesh_net_tx_bytes_total[5m]))`},
	}
	for _, rq := range rateExprs {
		series, rErr := cli.QueryVMRange(ctx, rq.expr, since, now, step)
		if rErr != nil {
			continue
		}
		for _, s := range series {
			dev := strings.TrimSpace(s.Metric["device"])
			if dev == "" {
				continue
			}
			for _, pair := range s.Values {
				pt := ensurePt(dev, pair.ts)
				switch rq.kind {
				case "net_rx":
					pt.NetRxBytesPerSec = pair.val
				case "net_tx":
					pt.NetTxBytesPerSec = pair.val
				case "mesh_rx":
					pt.MeshRxBytesPerSec = pair.val
				case "mesh_tx":
					pt.MeshTxBytesPerSec = pair.val
				}
			}
		}
	}

	points := make([]telemetry.MachineSamplePoint, 0, len(byKey))
	for _, pt := range byKey {
		points = append(points, *pt)
	}
	slices.SortFunc(points, func(a, b telemetry.MachineSamplePoint) int {
		return cmp.Compare(a.SampledAt, b.SampledAt)
	})

	roles := queryVMRoleSeries(ctx, cli)
	orphans := queryVLOrphanLogs(ctx, cli, since)
	return points, roles, orphans, nil
}

var machineGaugeSetters = map[string]func(*telemetry.MachineSamplePoint, float64){
	"fleet_machine_cpu_pct":               func(pt *telemetry.MachineSamplePoint, v float64) { pt.HostCPUPct = v },
	"fleet_machine_load1":                 func(pt *telemetry.MachineSamplePoint, v float64) { pt.Load1 = v },
	"fleet_machine_load5":                 func(pt *telemetry.MachineSamplePoint, v float64) { pt.Load5 = v },
	"fleet_machine_load15":                func(pt *telemetry.MachineSamplePoint, v float64) { pt.Load15 = v },
	"fleet_machine_mem_total_bytes":       func(pt *telemetry.MachineSamplePoint, v float64) { pt.MemTotalBytes = int64(v) },
	"fleet_machine_mem_used_bytes":        func(pt *telemetry.MachineSamplePoint, v float64) { pt.MemUsedBytes = int64(v) },
	"fleet_machine_mem_used_pct":          func(pt *telemetry.MachineSamplePoint, v float64) { pt.MemUsedPct = v },
	"fleet_machine_swap_used_bytes":       func(pt *telemetry.MachineSamplePoint, v float64) { pt.SwapUsedBytes = int64(v) },
	"fleet_machine_disk_total_bytes":      func(pt *telemetry.MachineSamplePoint, v float64) { pt.DiskTotalBytes = int64(v) },
	"fleet_machine_disk_used_bytes":       func(pt *telemetry.MachineSamplePoint, v float64) { pt.DiskUsedBytes = int64(v) },
	"fleet_machine_disk_used_pct":         func(pt *telemetry.MachineSamplePoint, v float64) { pt.DiskUsedPct = v },
	"fleet_machine_uptime_seconds":        func(pt *telemetry.MachineSamplePoint, v float64) { pt.UptimeSeconds = int64(v) },
	"fleet_machine_total_processes":       func(pt *telemetry.MachineSamplePoint, v float64) { pt.TotalProcesses = int(v) },
	"fleet_machine_fleet_cpu_pct":         func(pt *telemetry.MachineSamplePoint, v float64) { pt.FleetCPUPct = v },
	"fleet_machine_fleet_cpu_host_pct":    func(pt *telemetry.MachineSamplePoint, v float64) { pt.FleetCPUHostPct = v },
	"fleet_machine_fleet_rss_bytes":       func(pt *telemetry.MachineSamplePoint, v float64) { pt.FleetRSSBytes = int64(v) },
	"fleet_machine_fleet_mem_pct":         func(pt *telemetry.MachineSamplePoint, v float64) { pt.FleetMemPct = v },
	"fleet_machine_fleet_binary_count":    func(pt *telemetry.MachineSamplePoint, v float64) { pt.FleetBinaryCount = int(v) },
	"fleet_machine_fleet_process_count":   func(pt *telemetry.MachineSamplePoint, v float64) { pt.FleetProcessCount = int(v) },
	"fleet_browser_cpu_pct":               func(pt *telemetry.MachineSamplePoint, v float64) { pt.BrowserCPUPct = v },
	"fleet_browser_cpu_host_pct":          func(pt *telemetry.MachineSamplePoint, v float64) { pt.BrowserCPUHostPct = v },
	"fleet_browser_rss_bytes":             func(pt *telemetry.MachineSamplePoint, v float64) { pt.BrowserRSSBytes = int64(v) },
	"fleet_machine_browser_process_count": func(pt *telemetry.MachineSamplePoint, v float64) { pt.BrowserProcessCount = int(v) },
	"fleet_machine_orphan_count":          func(pt *telemetry.MachineSamplePoint, v float64) { pt.OrphanCount = int(v) },
	"fleet_go_goroutines":                 func(pt *telemetry.MachineSamplePoint, v float64) { pt.GoGoroutines += int(v) },
	"fleet_go_heap_alloc_bytes":           func(pt *telemetry.MachineSamplePoint, v float64) { pt.GoHeapBytes += uint64(max(v, 0)) },
	"fleet_go_heap_inuse_bytes":           func(pt *telemetry.MachineSamplePoint, v float64) { pt.GoHeapInuseBytes += uint64(max(v, 0)) },
	"fleet_go_sys_bytes":                  func(pt *telemetry.MachineSamplePoint, v float64) { pt.GoSysBytes += uint64(max(v, 0)) },
	"fleet_go_gc_cycles_total":            func(pt *telemetry.MachineSamplePoint, v float64) { pt.GoGCCycles += uint32(max(v, 0)) },
	"fleet_go_uptime_seconds": func(pt *telemetry.MachineSamplePoint, v float64) {
		pt.GoUptimeSeconds = max(pt.GoUptimeSeconds, int64(v))
	},
}

func assignMachineGaugeMetric(pt *telemetry.MachineSamplePoint, name string, val float64) {
	if setFn, ok := machineGaugeSetters[name]; ok {
		setFn(pt, val)
	}
}

func queryVMRoleSeries(ctx context.Context, cli *obsQueryClient) []telemetry.MachineRoleSeries {
	type roleKey struct {
		dev  string
		role string
		cat  string
	}
	byRole := map[roleKey]*telemetry.MachineRoleSeries{}
	ensureRole := func(m map[string]string) *telemetry.MachineRoleSeries {
		k := roleKey{
			dev:  strings.TrimSpace(m["device"]),
			role: cmp.Or(strings.TrimSpace(m["role"]), "unknown"),
			cat:  cmp.Or(strings.TrimSpace(m["category"]), "other"),
		}
		item := byRole[k]
		if item == nil {
			item = &telemetry.MachineRoleSeries{Device: k.dev, Role: k.role, Category: k.cat}
			byRole[k] = item
		}
		return item
	}
	if vec, err := cli.QueryVMInstant(ctx, "last_over_time(fleet_process_rss_bytes[15m])"); err == nil {
		for _, v := range vec {
			if strings.TrimSpace(v.Metric["device"]) != "" {
				ensureRole(v.Metric).RSSBytes = int64(v.Value)
			}
		}
	}
	if vec, err := cli.QueryVMInstant(ctx, "last_over_time(fleet_process_cpu_pct[15m])"); err == nil {
		for _, v := range vec {
			if strings.TrimSpace(v.Metric["device"]) != "" {
				ensureRole(v.Metric).CPUPct = v.Value
			}
		}
	}
	if vec, err := cli.QueryVMInstant(ctx, "last_over_time(fleet_process_count[15m])"); err == nil {
		for _, v := range vec {
			if strings.TrimSpace(v.Metric["device"]) != "" {
				ensureRole(v.Metric).Count = int(v.Value)
			}
		}
	}
	out := make([]telemetry.MachineRoleSeries, 0, len(byRole))
	for _, r := range byRole {
		out = append(out, *r)
	}
	return out
}

func queryVLOrphanLogs(ctx context.Context, cli *obsQueryClient, since time.Time) []telemetry.OrphanLogEntry {
	rows, err := cli.QueryVLLogs(ctx, "source:machine_orphan", since.Format(time.RFC3339), "", 50)
	if err != nil {
		return []telemetry.OrphanLogEntry{}
	}
	out := make([]telemetry.OrphanLogEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, telemetry.OrphanLogEntry{
			Time:    rowStr(r, "_time"),
			Device:  rowStr(r, "stream"),
			Message: rowStr(r, "_msg"),
		})
	}
	return out
}

func enrichLatestWithMachineInfo(ctx context.Context, cli *obsQueryClient, latest map[string]telemetry.MachineSample) {
	if vec, err := cli.QueryVMInstant(ctx, "last_over_time(fleet_machine_info[24h])"); err == nil {
		for _, v := range vec {
			dev := strings.TrimSpace(v.Metric["device"])
			if dev == "" {
				continue
			}
			cur, ok := latest[dev]
			if !ok {
				cur = telemetry.MachineSample{Device: dev}
			}
			cur.OS = cmp.Or(cur.OS, v.Metric["os"])
			cur.Arch = cmp.Or(cur.Arch, v.Metric["arch"])
			cur.Model = cmp.Or(cur.Model, v.Metric["model"])
			cur.Collector = cmp.Or(cur.Collector, v.Metric["collector"])
			latest[dev] = cur
		}
	}
}
