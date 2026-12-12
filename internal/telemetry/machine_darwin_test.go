//go:build darwin

package telemetry

import (
	"testing"
	"time"
)

func TestParseDarwinSysctlAndVMStat(t *testing.T) {
	now := time.Unix(1795684020, 0).UTC()
	rawSysctl := "14\n38654705664\n{ 4.45 9.68 7.57 }\nMac16,6\n{ sec = 1795680420, usec = 147575 } Thu Nov 26 03:07:00 2026\ntotal = 2048.00M  used = 982.56M  free = 1065.44M  (encrypted)\n"

	var snap osMetricsSnapshot
	parseDarwinSysctl(rawSysctl, now, &snap)

	if snap.CPUCores != 14 {
		t.Fatalf("CPUCores = %d, want 14", snap.CPUCores)
	}
	if snap.MemTotalBytes != 38654705664 {
		t.Fatalf("MemTotalBytes = %d, want 38654705664", snap.MemTotalBytes)
	}
	if snap.Load1 != 4.45 || snap.Load5 != 9.68 || snap.Load15 != 7.57 {
		t.Fatalf("loads = (%v, %v, %v)", snap.Load1, snap.Load5, snap.Load15)
	}
	if snap.Model != "Mac16,6" {
		t.Fatalf("Model = %q, want Mac16,6", snap.Model)
	}
	if snap.UptimeSeconds != 3600 {
		t.Fatalf("UptimeSeconds = %d, want 3600", snap.UptimeSeconds)
	}
	swapMB := 982.56
	wantSwap := int64(swapMB * 1024 * 1024)
	if snap.SwapUsedBytes != wantSwap {
		t.Fatalf("SwapUsedBytes = %d, want %d", snap.SwapUsedBytes, wantSwap)
	}

	rawVM := `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                                   347257.
Pages active:                                 718689.
Pages wired down:                             217490.
Pages purgeable:                                3390.
Anonymous pages:                              814285.
Pages occupied by compressor:                 280917.`
	used := parseDarwinVMStat(rawVM, snap.MemTotalBytes)
	wantUsed := ((814285 - 3390) + 217490 + 280917) * 16384
	if used != int64(wantUsed) {
		t.Fatalf("parseDarwinVMStat = %d, want %d", used, wantUsed)
	}
}
