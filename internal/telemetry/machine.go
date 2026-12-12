package telemetry

import (
	"cmp"
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxFleetProcessesReported = 64
	maxTopHostProcesses       = 5
	maxProcessSummaryRunes    = 140
)

// FleetProcessInfo describes one Fleet-owned or Fleet-managed process observed on a machine.
type FleetProcessInfo struct {
	PID      int     `json:"pid"`
	PPID     int     `json:"ppid"`
	User     string  `json:"user"`
	Role     string  `json:"role"`
	Category string  `json:"category"` // core | mcp | mesh | plugin | session | browser | orphan | other
	Binary   string  `json:"binary"`
	Summary  string  `json:"summary"`
	CPUPct   float64 `json:"cpu_pct"` // Activity Monitor style per-core %CPU (100% = 1 core)
	RSSBytes int64   `json:"rss_bytes"`
	Elapsed  string  `json:"elapsed"`
	Expected bool    `json:"expected"`
}

// HostProcessInfo describes a top non-Fleet process on the host (basename only, no raw args).
type HostProcessInfo struct {
	PID      int     `json:"pid"`
	User     string  `json:"user"`
	Name     string  `json:"name"`
	CPUPct   float64 `json:"cpu_pct"`
	RSSBytes int64   `json:"rss_bytes"`
	Elapsed  string  `json:"elapsed"`
}

// GoRuntimeStats captures live Go runtime resource counters for the sampling daemon.
type GoRuntimeStats struct {
	Daemon         string `json:"daemon"`
	PID            int    `json:"pid"`
	Goroutines     int    `json:"goroutines"`
	HeapAllocBytes uint64 `json:"heap_alloc_bytes"`
	HeapInuseBytes uint64 `json:"heap_inuse_bytes"`
	SysBytes       uint64 `json:"sys_bytes"`
	NumGC          uint32 `json:"num_gc"`
	UptimeSeconds  int64  `json:"uptime_seconds"`
}

// MachineSample is a single point-in-time host and Fleet process resource snapshot.
type MachineSample struct {
	Device              string             `json:"device"`
	SampledAt           string             `json:"sampled_at"`
	Collector           string             `json:"collector"` // node | lighthouse
	OS                  string             `json:"os"`
	Arch                string             `json:"arch"`
	Model               string             `json:"model,omitempty"`
	CPUCores            int                `json:"cpu_cores"`
	HostCPUPct          float64            `json:"host_cpu_pct"` // 0-100% of total machine capacity
	Load1               float64            `json:"load_1"`
	Load5               float64            `json:"load_5"`
	Load15              float64            `json:"load_15"`
	MemTotalBytes       int64              `json:"mem_total_bytes"`
	MemUsedBytes        int64              `json:"mem_used_bytes"`
	MemUsedPct          float64            `json:"mem_used_pct"`
	SwapUsedBytes       int64              `json:"swap_used_bytes"`
	DiskTotalBytes      int64              `json:"disk_total_bytes"`
	DiskUsedBytes       int64              `json:"disk_used_bytes"`
	DiskUsedPct         float64            `json:"disk_used_pct"`
	UptimeSeconds       int64              `json:"uptime_seconds"`
	TotalProcesses      int                `json:"total_processes"`
	NetRxBytes          int64              `json:"net_rx_bytes"`
	NetTxBytes          int64              `json:"net_tx_bytes"`
	MeshNetRxBytes      int64              `json:"mesh_net_rx_bytes"`
	MeshNetTxBytes      int64              `json:"mesh_net_tx_bytes"`
	FleetCPUPct         float64            `json:"fleet_cpu_pct"`      // sum of core %CPU across Fleet processes (non-browser)
	FleetCPUHostPct     float64            `json:"fleet_cpu_host_pct"` // FleetCPUPct / CPUCores
	FleetRSSBytes       int64              `json:"fleet_rss_bytes"`    // sum RSS across Fleet processes (non-browser)
	FleetMemPct         float64            `json:"fleet_mem_pct"`
	FleetBinaryCount    int                `json:"fleet_binary_count"`
	FleetProcessCount   int                `json:"fleet_process_count"`
	BrowserCPUPct       float64            `json:"browser_cpu_pct"`
	BrowserRSSBytes     int64              `json:"browser_rss_bytes"`
	BrowserProcessCount int                `json:"browser_process_count"`
	OrphanCount         int                `json:"orphan_count"`
	GoRuntime           *GoRuntimeStats    `json:"go_runtime,omitempty"`
	FleetProcesses      []FleetProcessInfo `json:"fleet_processes"`
	TopHostProcesses    []HostProcessInfo  `json:"top_host_processes"`
}

// MachineCollectOpts configures CollectMachineSample and allows deterministic test hooks.
type MachineCollectOpts struct {
	Device     string
	Collector  string
	DaemonName string
	StartedAt  time.Time
	DiskPath   string
	RunCmdFn   func(ctx context.Context, name string, args ...string) (string, error)
	StatfsFn   func(path string) (totalBytes, usedBytes int64, err error)
	NowFn      func() time.Time
}

type osMetricsSnapshot struct {
	Model          string
	CPUCores       int
	Load1          float64
	Load5          float64
	Load15         float64
	MemTotalBytes  int64
	MemUsedBytes   int64
	SwapUsedBytes  int64
	UptimeSeconds  int64
	PSOutput       string
	NetRxBytes     int64
	NetTxBytes     int64
	MeshNetRxBytes int64
	MeshNetTxBytes int64
}

type parsedPSRow struct {
	pid      int
	ppid     int
	user     string
	cpuPct   float64
	rssBytes int64
	elapsed  string
	args     string
}

// CollectMachineSample gathers host CPU, memory, disk, Go runtime, and Fleet process metrics.
func CollectMachineSample(ctx context.Context, opts MachineCollectOpts) (MachineSample, error) {
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	runCmd := opts.RunCmdFn
	if runCmd == nil {
		runCmd = defaultRunCmd
	}
	statfs := opts.StatfsFn
	if statfs == nil {
		statfs = defaultStatfs
	}
	diskPath := cmp.Or(strings.TrimSpace(opts.DiskPath), "/")

	osSnap, err := collectOSMetrics(ctx, runCmd, now)
	if err != nil {
		return MachineSample{}, err
	}

	cores := max(osSnap.CPUCores, runtime.NumCPU(), 1)
	diskTotal, diskUsed, _ := statfs(diskPath)

	var memStats runtime.MemStats
	runtime.ReadMemStats(&memStats)
	var daemonUptime int64
	if !opts.StartedAt.IsZero() {
		daemonUptime = max(int64(now.Sub(opts.StartedAt).Seconds()), 0)
	}

	sample := MachineSample{
		Device:         strings.TrimSpace(opts.Device),
		SampledAt:      now.Format(time.RFC3339),
		Collector:      cmp.Or(strings.TrimSpace(opts.Collector), "node"),
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		Model:          osSnap.Model,
		CPUCores:       cores,
		Load1:          roundPct(osSnap.Load1),
		Load5:          roundPct(osSnap.Load5),
		Load15:         roundPct(osSnap.Load15),
		MemTotalBytes:  osSnap.MemTotalBytes,
		MemUsedBytes:   osSnap.MemUsedBytes,
		SwapUsedBytes:  osSnap.SwapUsedBytes,
		DiskTotalBytes: diskTotal,
		DiskUsedBytes:  diskUsed,
		UptimeSeconds:  osSnap.UptimeSeconds,
		NetRxBytes:     osSnap.NetRxBytes,
		NetTxBytes:     osSnap.NetTxBytes,
		MeshNetRxBytes: osSnap.MeshNetRxBytes,
		MeshNetTxBytes: osSnap.MeshNetTxBytes,
		GoRuntime: &GoRuntimeStats{
			Daemon:         cmp.Or(strings.TrimSpace(opts.DaemonName), "fleet"),
			PID:            os.Getpid(),
			Goroutines:     runtime.NumGoroutine(),
			HeapAllocBytes: memStats.HeapAlloc,
			HeapInuseBytes: memStats.HeapInuse,
			SysBytes:       memStats.Sys,
			NumGC:          memStats.NumGC,
			UptimeSeconds:  daemonUptime,
		},
	}

	if sample.MemTotalBytes > 0 {
		sample.MemUsedPct = roundPct(clampPct(float64(sample.MemUsedBytes) * 100 / float64(sample.MemTotalBytes)))
	}
	if sample.DiskTotalBytes > 0 {
		sample.DiskUsedPct = roundPct(clampPct(float64(sample.DiskUsedBytes) * 100 / float64(sample.DiskTotalBytes)))
	}

	populateProcessMetrics(&sample, osSnap.PSOutput)
	return sample, nil
}

func defaultRunCmd(ctx context.Context, name string, args ...string) (string, error) {
	cCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cCtx, name, args...).Output()
	return string(out), err
}

func defaultStatfs(path string) (totalBytes, usedBytes int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	if st.Bsize <= 0 {
		return 0, 0, nil
	}
	bsize := uint64(st.Bsize)
	var used uint64
	if st.Blocks >= st.Bavail {
		used = st.Blocks - st.Bavail
	}
	return int64(st.Blocks * bsize), int64(used * bsize), nil
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func roundPct(v float64) float64 {
	return math.Round(v*100) / 100
}

func populateProcessMetrics(sample *MachineSample, psOutput string) {
	rows := ParsePSRows(psOutput)
	sample.TotalProcesses = len(rows)

	var totalCPUCoresPct float64
	var fleetProcs []FleetProcessInfo
	var hostProcs []HostProcessInfo

	for _, row := range rows {
		totalCPUCoresPct += row.cpuPct
		if fp, ok := ClassifyFleetProcess(row.pid, row.ppid, row.user, row.cpuPct, row.rssBytes, row.elapsed, row.args); ok {
			fleetProcs = append(fleetProcs, fp)
			if fp.Category == "browser" {
				sample.BrowserProcessCount++
				sample.BrowserCPUPct += fp.CPUPct
				sample.BrowserRSSBytes += fp.RSSBytes
			} else {
				sample.FleetProcessCount++
				sample.FleetCPUPct += fp.CPUPct
				sample.FleetRSSBytes += fp.RSSBytes
				if fp.Binary == "fleet" {
					sample.FleetBinaryCount++
				}
				if !fp.Expected {
					sample.OrphanCount++
				}
			}
			continue
		}
		if name := extractProcessBasename(row.args); name != "" {
			hostProcs = append(hostProcs, HostProcessInfo{
				PID:      row.pid,
				User:     row.user,
				Name:     name,
				CPUPct:   roundPct(row.cpuPct),
				RSSBytes: row.rssBytes,
				Elapsed:  row.elapsed,
			})
		}
	}

	slices.SortFunc(fleetProcs, func(a, b FleetProcessInfo) int {
		if a.RSSBytes != b.RSSBytes {
			return cmp.Compare(b.RSSBytes, a.RSSBytes)
		}
		return cmp.Compare(a.PID, b.PID)
	})
	if len(fleetProcs) > maxFleetProcessesReported {
		fleetProcs = fleetProcs[:maxFleetProcessesReported]
	}

	slices.SortFunc(hostProcs, func(a, b HostProcessInfo) int {
		if a.RSSBytes != b.RSSBytes {
			return cmp.Compare(b.RSSBytes, a.RSSBytes)
		}
		return cmp.Compare(a.PID, b.PID)
	})
	if len(hostProcs) > maxTopHostProcesses {
		hostProcs = hostProcs[:maxTopHostProcesses]
	}

	if fleetProcs == nil {
		fleetProcs = []FleetProcessInfo{}
	}
	if hostProcs == nil {
		hostProcs = []HostProcessInfo{}
	}

	sample.FleetProcesses = fleetProcs
	sample.TopHostProcesses = hostProcs

	cores := float64(max(sample.CPUCores, 1))
	sample.HostCPUPct = roundPct(clampPct(totalCPUCoresPct / cores))
	sample.FleetCPUPct = roundPct(sample.FleetCPUPct)
	sample.FleetCPUHostPct = roundPct(clampPct(sample.FleetCPUPct / cores))
	sample.BrowserCPUPct = roundPct(sample.BrowserCPUPct)
	if sample.MemTotalBytes > 0 {
		sample.FleetMemPct = roundPct(clampPct(float64(sample.FleetRSSBytes) * 100 / float64(sample.MemTotalBytes)))
	}
}

// ParsePSRows parses `ps -Axo pid=,ppid=,user=,%cpu=,rss=,etime=,args=` output lines.
func ParsePSRows(psOutput string) []parsedPSRow {
	var out []parsedPSRow
	for line := range strings.SplitSeq(psOutput, "\n") {
		row, ok := parsePSRow(line)
		if ok {
			out = append(out, row)
		}
	}
	return out
}

func parsePSRow(line string) (parsedPSRow, bool) {
	fields := strings.Fields(line)
	if len(fields) < 7 {
		return parsedPSRow{}, false
	}
	pid, err1 := strconv.Atoi(fields[0])
	ppid, err2 := strconv.Atoi(fields[1])
	cpuPct, err3 := strconv.ParseFloat(fields[3], 64)
	rssKB, err4 := strconv.ParseInt(fields[4], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || pid <= 0 {
		return parsedPSRow{}, false
	}

	// Locate start of the 7th whitespace-separated token so internal arg spacing is preserved.
	idx := 0
	for range 6 {
		for idx < len(line) && (line[idx] == ' ' || line[idx] == '\t') {
			idx++
		}
		for idx < len(line) && line[idx] != ' ' && line[idx] != '\t' {
			idx++
		}
	}
	for idx < len(line) && (line[idx] == ' ' || line[idx] == '\t') {
		idx++
	}
	args := strings.TrimSpace(line[idx:])
	if args == "" {
		return parsedPSRow{}, false
	}
	return parsedPSRow{
		pid:      pid,
		ppid:     ppid,
		user:     fields[2],
		cpuPct:   max(cpuPct, 0),
		rssBytes: max(rssKB, 0) * 1024,
		elapsed:  fields[5],
		args:     args,
	}, true
}

func extractProcessBasename(args string) string {
	tokens := strings.Fields(args)
	if len(tokens) == 0 {
		return ""
	}
	return filepath.Base(tokens[0])
}

func isTempTestPath(binPath string) bool {
	return strings.HasPrefix(binPath, "/var/folders/") ||
		strings.HasPrefix(binPath, "/private/var/folders/") ||
		strings.HasPrefix(binPath, "/tmp/") ||
		strings.HasPrefix(binPath, "/private/tmp/")
}

// ClassifyFleetProcess identifies whether a process belongs to Fleet and assigns its role and category.
func ClassifyFleetProcess(pid, ppid int, user string, cpuPct float64, rssBytes int64, elapsed, args string) (FleetProcessInfo, bool) {
	tokens := strings.Fields(args)
	if len(tokens) == 0 {
		return FleetProcessInfo{}, false
	}
	binPath := tokens[0]
	binName := filepath.Base(binPath)

	if binName == "fleet" {
		role, cat, expected := classifyFleetSubcommand(binPath, tokens[1:])
		return FleetProcessInfo{
			PID:      pid,
			PPID:     ppid,
			User:     user,
			Role:     role,
			Category: cat,
			Binary:   "fleet",
			Summary:  SanitizeProcessSummary(tokens),
			CPUPct:   roundPct(cpuPct),
			RSSBytes: rssBytes,
			Elapsed:  elapsed,
			Expected: expected,
		}, true
	}

	if binName == "nebula" && strings.Contains(strings.ToLower(args), "fleet") {
		return FleetProcessInfo{
			PID:      pid,
			PPID:     ppid,
			User:     user,
			Role:     "nebula",
			Category: "mesh",
			Binary:   "nebula",
			Summary:  SanitizeProcessSummary(tokens),
			CPUPct:   roundPct(cpuPct),
			RSSBytes: rssBytes,
			Elapsed:  elapsed,
			Expected: true,
		}, true
	}

	if strings.Contains(args, "fleet-node/chrome-profile") {
		role := "fleet chrome"
		if strings.Contains(args, "--type=") {
			role = "fleet chrome helper"
		}
		return FleetProcessInfo{
			PID:      pid,
			PPID:     ppid,
			User:     user,
			Role:     role,
			Category: "browser",
			Binary:   binName,
			Summary:  summarizeChromeArgs(tokens),
			CPUPct:   roundPct(cpuPct),
			RSSBytes: rssBytes,
			Elapsed:  elapsed,
			Expected: true,
		}, true
	}

	return FleetProcessInfo{}, false
}

func classifyFleetSubcommand(binPath string, subArgs []string) (role, category string, expected bool) {
	if isTempTestPath(binPath) {
		return "fleet test/temp", "orphan", false
	}
	if len(subArgs) == 0 {
		return "fleet", "other", true
	}
	sub := subArgs[0]
	switch sub {
	case "node", "serve", "edge", "assistant", "ddns", "proxy", "sync":
		return "fleet " + sub, "core", true
	case "mcp":
		if harness := extractFlagValue(subArgs[1:], "--harness"); harness != "" {
			return "fleet mcp bridge (" + harness + ")", "mcp", true
		}
		if len(subArgs) > 1 && !strings.HasPrefix(subArgs[1], "-") {
			return "fleet mcp " + subArgs[1], "mcp", true
		}
		return "fleet mcp", "mcp", true
	case "slacker", "plugin", "obsidian-sync":
		return "fleet " + sub, "plugin", true
	case "session":
		return "fleet session", "session", true
	default:
		return "fleet " + sub, "other", true
	}
}

func extractFlagValue(args []string, flagName string) string {
	for i := range args {
		if args[i] == flagName && i+1 < len(args) {
			return args[i+1]
		}
		if val, ok := strings.CutPrefix(args[i], flagName+"="); ok {
			return val
		}
	}
	return ""
}

func isSensitiveFlag(flag string) bool {
	lower := strings.ToLower(flag)
	for _, key := range []string{"token", "secret", "password", "passphrase", "key", "prompt", "settings", "auth", "cookie"} {
		if strings.Contains(lower, key) {
			return true
		}
	}
	return false
}

// SanitizeProcessSummary formats command tokens while redacting sensitive flag values.
func SanitizeProcessSummary(tokens []string) string {
	if len(tokens) == 0 {
		return ""
	}
	cleaned := make([]string, 0, len(tokens))
	cleaned = append(cleaned, filepath.Base(tokens[0]))
	redactNext := false
	for _, tok := range tokens[1:] {
		if redactNext {
			cleaned = append(cleaned, "<redacted>")
			redactNext = false
			continue
		}
		if strings.HasPrefix(tok, "-") {
			if eq := strings.IndexByte(tok, '='); eq > 0 {
				flag := tok[:eq]
				if isSensitiveFlag(flag) {
					cleaned = append(cleaned, flag+"=<redacted>")
				} else {
					cleaned = append(cleaned, tok)
				}
				continue
			}
			if isSensitiveFlag(tok) {
				cleaned = append(cleaned, tok)
				redactNext = true
				continue
			}
		}
		cleaned = append(cleaned, tok)
	}
	return TruncateError(strings.Join(cleaned, " "), maxProcessSummaryRunes)
}

func summarizeChromeArgs(tokens []string) string {
	parts := []string{filepath.Base(tokens[0])}
	for _, tok := range tokens[1:] {
		if strings.HasPrefix(tok, "--type=") ||
			strings.HasPrefix(tok, "--utility-sub-type=") ||
			strings.HasPrefix(tok, "--remote-debugging-port=") {
			parts = append(parts, tok)
		}
	}
	return TruncateError(strings.Join(parts, " "), maxProcessSummaryRunes)
}
