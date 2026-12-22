package system

import (
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func TestBuildVNCDaemonOptsAndFirewallAnchor(t *testing.T) {
	opts := buildVNCDaemonOpts("/usr/local/libexec/fleet/fleet", "", "")
	if opts.Label != paths.VNCLabel {
		t.Fatalf("label = %q, want %q", opts.Label, paths.VNCLabel)
	}
	if len(opts.Args) != 2 || opts.Args[1] != "vnc-agent" {
		t.Fatalf("unexpected args: %v", opts.Args)
	}
	if !opts.KeepAlive {
		t.Fatal("expected KeepAlive=true")
	}
	if opts.LogPath != paths.VNCLogPath {
		t.Fatalf("logPath = %q, want %q", opts.LogPath, paths.VNCLogPath)
	}

	rootOpts := buildVNCDaemonOpts("/usr/local/libexec/fleet/fleet", "root", "")
	if rootOpts.User != "" {
		t.Fatalf("expected empty User for root, got %q", rootOpts.User)
	}

	rule, err := InstallVNCFirewallAnchor(true)
	if err != nil {
		t.Fatalf("dry-run InstallVNCFirewallAnchor: %v", err)
	}
	if !strings.Contains(rule, "block drop in quick on ! lo0 proto tcp to any port 5900") {
		t.Fatalf("unexpected pf rule:\n%s", rule)
	}
}
