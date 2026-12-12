package telemetry

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestClassifyFleetProcessAndRedaction(t *testing.T) {
	psLines := strings.Join([]string{
		"60304     1 datdo   1.5  35968   33:45 /usr/local/libexec/fleet/fleet node --backend auto",
		"24295 24281 datdo   0.2  20144 01:19:25 /opt/homebrew/bin/fleet mcp bridge --harness antigravity --token super-secret-tok",
		"55720     1 root    0.1  23600 04-08:02:11 /usr/local/libexec/fleet/nebula -config /etc/fleet/nebula/config.yml",
		"29347     1 datdo   0.0   5072 03-15:03:58 /var/folders/82/wxf/T/fleet-session-bin-1609/fleet session agy __rex-run slack-c1-2 --prompt secret-prompt",
		"84401     1 datdo   2.0 225104 02-15:46:19 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome --remote-debugging-port=9222 --user-data-dir=/Users/datdo/.local/state/fleet-node/chrome-profile",
		"84410 84401 datdo   0.5  82960 02-15:46:19 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome Helper --type=gpu-process --user-data-dir=/Users/datdo/.local/state/fleet-node/chrome-profile",
		"12345     1 datdo  12.0 512000 01:00:00 /Applications/Antigravity.app/Contents/MacOS/Antigravity --secret=abc123",
	}, "\n")

	sample := MachineSample{
		CPUCores:      8,
		MemTotalBytes: 16 * 1024 * 1024 * 1024,
	}
	populateProcessMetrics(&sample, psLines)

	if sample.TotalProcesses != 7 {
		t.Fatalf("TotalProcesses = %d, want 7", sample.TotalProcesses)
	}
	if sample.FleetBinaryCount != 3 {
		t.Fatalf("FleetBinaryCount = %d, want 3", sample.FleetBinaryCount)
	}
	if sample.FleetProcessCount != 4 {
		t.Fatalf("FleetProcessCount = %d, want 4 (3 fleet + 1 nebula)", sample.FleetProcessCount)
	}
	if sample.BrowserProcessCount != 2 {
		t.Fatalf("BrowserProcessCount = %d, want 2", sample.BrowserProcessCount)
	}
	if sample.OrphanCount != 1 {
		t.Fatalf("OrphanCount = %d, want 1", sample.OrphanCount)
	}

	var sawMCP, sawOrphan bool
	for _, p := range sample.FleetProcesses {
		if p.PID == 24295 {
			sawMCP = true
			if p.Role != "fleet mcp bridge (antigravity)" || p.Category != "mcp" {
				t.Fatalf("unexpected mcp process classification: %+v", p)
			}
			if strings.Contains(p.Summary, "super-secret-tok") {
				t.Fatalf("expected secret token to be redacted from summary: %s", p.Summary)
			}
			if !strings.Contains(p.Summary, "--token <redacted>") {
				t.Fatalf("expected --token <redacted> in summary: %s", p.Summary)
			}
		}
		if p.PID == 29347 {
			sawOrphan = true
			if p.Category != "orphan" || p.Expected {
				t.Fatalf("unexpected orphan classification: %+v", p)
			}
			if strings.Contains(p.Summary, "secret-prompt") {
				t.Fatalf("expected prompt value to be redacted from summary: %s", p.Summary)
			}
		}
	}
	if !sawMCP || !sawOrphan {
		t.Fatalf("missing expected fleet processes: sawMCP=%v sawOrphan=%v", sawMCP, sawOrphan)
	}

	if len(sample.TopHostProcesses) != 1 {
		t.Fatalf("TopHostProcesses = %d, want 1", len(sample.TopHostProcesses))
	}
	if sample.TopHostProcesses[0].Name != "Antigravity" {
		t.Fatalf("host process name = %q, want Antigravity", sample.TopHostProcesses[0].Name)
	}
}

func TestCollectMachineSampleWithStubs(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	sample, err := CollectMachineSample(context.Background(), MachineCollectOpts{
		Device:     "test-mac",
		Collector:  "node",
		DaemonName: "fleet node",
		StartedAt:  now.Add(-10 * time.Minute),
		NowFn:      func() time.Time { return now },
		StatfsFn:   func(string) (int64, int64, error) { return 1000, 250, nil },
		RunCmdFn: func(_ context.Context, name string, _ ...string) (string, error) {
			switch name {
			case "sysctl":
				return "10\n17179869184\n{ 2.50 2.00 1.50 }\nMac16,6\n{ sec = 1797073200, usec = 0 }\ntotal = 2048.00M  used = 512.00M  free = 1536.00M\n", nil
			case "vm_stat":
				return "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages wired down: 100000.\nPages purgeable: 1000.\nAnonymous pages: 200000.\nPages occupied by compressor: 50000.\n", nil
			case "ps":
				return "100 1 datdo 2.0 32768 10:00 /usr/local/libexec/fleet/fleet node --backend auto\n", nil
			default:
				return "", nil
			}
		},
	})
	if err != nil {
		t.Fatalf("CollectMachineSample error: %v", err)
	}
	if sample.Device != "test-mac" || sample.DiskUsedPct != 25 {
		t.Fatalf("unexpected sample metadata/disk: %+v", sample)
	}
	if sample.GoRuntime == nil || sample.GoRuntime.Daemon != "fleet node" || sample.GoRuntime.UptimeSeconds != 600 {
		t.Fatalf("unexpected GoRuntime: %+v", sample.GoRuntime)
	}
	if sample.FleetBinaryCount != 1 {
		t.Fatalf("FleetBinaryCount = %d, want 1", sample.FleetBinaryCount)
	}
}
