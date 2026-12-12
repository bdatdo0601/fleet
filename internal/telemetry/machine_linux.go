//go:build linux

package telemetry

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func collectOSMetrics(
	ctx context.Context,
	runCmd func(ctx context.Context, name string, args ...string) (string, error),
	_ time.Time,
) (osMetricsSnapshot, error) {
	snap := osMetricsSnapshot{
		CPUCores: max(runtime.NumCPU(), 1),
	}

	if raw, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) >= 3 {
			snap.Load1, _ = strconv.ParseFloat(fields[0], 64)
			snap.Load5, _ = strconv.ParseFloat(fields[1], 64)
			snap.Load15, _ = strconv.ParseFloat(fields[2], 64)
		}
	}

	if raw, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) >= 1 {
			if sec, pErr := strconv.ParseFloat(fields[0], 64); pErr == nil && sec > 0 {
				snap.UptimeSeconds = int64(sec)
			}
		}
	}

	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		parseLinuxMeminfo(string(raw), &snap)
	}

	if psOut, err := runCmd(ctx, "ps", "-eo", "pid=,ppid=,user=,%cpu=,rss=,etime=,args="); err == nil {
		snap.PSOutput = psOut
	}

	return snap, nil
}

func parseLinuxMeminfo(raw string, snap *osMetricsSnapshot) {
	vals := map[string]int64{}
	for line := range strings.SplitSeq(raw, "\n") {
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		if kb, err := strconv.ParseInt(fields[0], 10, 64); err == nil && kb >= 0 {
			vals[strings.TrimSpace(k)] = kb * 1024
		}
	}
	snap.MemTotalBytes = vals["MemTotal"]
	if avail, ok := vals["MemAvailable"]; ok && snap.MemTotalBytes >= avail {
		snap.MemUsedBytes = snap.MemTotalBytes - avail
	} else if free, ok := vals["MemFree"]; ok && snap.MemTotalBytes >= free {
		snap.MemUsedBytes = snap.MemTotalBytes - free
	}
	if swapTotal, ok := vals["SwapTotal"]; ok {
		swapFree := vals["SwapFree"]
		if swapTotal >= swapFree {
			snap.SwapUsedBytes = swapTotal - swapFree
		}
	}
}
