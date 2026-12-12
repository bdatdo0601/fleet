//go:build darwin

package telemetry

import (
	"context"
	"strconv"
	"strings"
	"time"
)

func collectOSMetrics(
	ctx context.Context,
	runCmd func(ctx context.Context, name string, args ...string) (string, error),
	now time.Time,
) (osMetricsSnapshot, error) {
	var snap osMetricsSnapshot

	if sysctlOut, err := runCmd(
		ctx,
		"sysctl", "-n",
		"hw.ncpu", "hw.memsize", "vm.loadavg", "hw.model", "kern.boottime", "vm.swapusage",
	); err == nil {
		parseDarwinSysctl(sysctlOut, now, &snap)
	}

	if vmOut, err := runCmd(ctx, "vm_stat"); err == nil {
		snap.MemUsedBytes = parseDarwinVMStat(vmOut, snap.MemTotalBytes)
	}

	if psOut, err := runCmd(ctx, "ps", "-Axo", "pid=,ppid=,user=,%cpu=,rss=,etime=,args="); err == nil {
		snap.PSOutput = psOut
	}

	return snap, nil
}

func parseDarwinSysctl(raw string, now time.Time, snap *osMetricsSnapshot) {
	lines := strings.Split(strings.TrimRight(raw, "\r\n"), "\n")
	if len(lines) >= 1 {
		if n, err := strconv.Atoi(strings.TrimSpace(lines[0])); err == nil && n > 0 {
			snap.CPUCores = n
		}
	}
	if len(lines) >= 2 {
		if n, err := strconv.ParseInt(strings.TrimSpace(lines[1]), 10, 64); err == nil && n > 0 {
			snap.MemTotalBytes = n
		}
	}
	if len(lines) >= 3 {
		snap.Load1, snap.Load5, snap.Load15 = parseLoadAvgBraces(lines[2])
	}
	if len(lines) >= 4 {
		snap.Model = strings.TrimSpace(lines[3])
	}
	if len(lines) >= 5 {
		snap.UptimeSeconds = parseBoottimeUptime(lines[4], now)
	}
	if len(lines) >= 6 {
		snap.SwapUsedBytes = parseSwapUsedBytes(lines[5])
	}
}

func parseLoadAvgBraces(line string) (l1, l5, l15 float64) {
	trimmed := strings.Trim(strings.TrimSpace(line), "{}")
	fields := strings.Fields(trimmed)
	if len(fields) >= 3 {
		l1, _ = strconv.ParseFloat(fields[0], 64)
		l5, _ = strconv.ParseFloat(fields[1], 64)
		l15, _ = strconv.ParseFloat(fields[2], 64)
	}
	return l1, l5, l15
}

func parseBoottimeUptime(line string, now time.Time) int64 {
	_, after, ok := strings.Cut(line, "sec =")
	if !ok {
		return 0
	}
	numStr, _, _ := strings.Cut(strings.TrimSpace(after), ",")
	sec, err := strconv.ParseInt(strings.TrimSpace(numStr), 10, 64)
	if err != nil || sec <= 0 {
		return 0
	}
	return max(now.Unix()-sec, 0)
}

func parseSwapUsedBytes(line string) int64 {
	_, after, ok := strings.Cut(line, "used =")
	if !ok {
		return 0
	}
	fields := strings.Fields(after)
	if len(fields) == 0 {
		return 0
	}
	return parseHumanSizeToken(fields[0])
}

func parseHumanSizeToken(tok string) int64 {
	s := strings.TrimSpace(tok)
	if s == "" {
		return 0
	}
	var mult float64 = 1
	last := s[len(s)-1]
	switch last {
	case 'G', 'g':
		mult = 1024 * 1024 * 1024
		s = s[:len(s)-1]
	case 'M', 'm':
		mult = 1024 * 1024
		s = s[:len(s)-1]
	case 'K', 'k':
		mult = 1024
		s = s[:len(s)-1]
	case 'B', 'b':
		s = s[:len(s)-1]
	}
	val, err := strconv.ParseFloat(s, 64)
	if err != nil || val < 0 {
		return 0
	}
	return int64(val * mult)
}

func parseDarwinVMStat(raw string, memTotalBytes int64) int64 {
	var pageSize int64 = 4096
	pages := map[string]int64{}

	for line := range strings.SplitSeq(raw, "\n") {
		if strings.Contains(line, "page size of ") {
			_, after, ok := strings.Cut(line, "page size of ")
			if ok {
				numStr, _, _ := strings.Cut(after, " ")
				if ps, err := strconv.ParseInt(strings.TrimSpace(numStr), 10, 64); err == nil && ps > 0 {
					pageSize = ps
				}
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		valStr := strings.TrimSuffix(strings.TrimSpace(v), ".")
		if n, err := strconv.ParseInt(valStr, 10, 64); err == nil && n >= 0 {
			pages[key] = n
		}
	}

	anon := pages["Anonymous pages"]
	purgeable := pages["Pages purgeable"]
	wired := pages["Pages wired down"]
	compressor := pages["Pages occupied by compressor"]
	active := pages["Pages active"]

	var usedPages int64
	if anon > 0 {
		usedPages = max(anon-purgeable, 0) + wired + compressor
	} else {
		usedPages = active + wired + compressor
	}
	used := usedPages * pageSize
	if memTotalBytes > 0 && used > memTotalBytes {
		used = memTotalBytes
	}
	return max(used, 0)
}
