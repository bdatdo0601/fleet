package cli

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

const nebulaSwitchLog = "/var/log/fleet-nebula-switch.log"

func cmdNebula(args []string, cio *IO) error {
	if len(args) == 0 || args[0] != "switch" {
		return fmt.Errorf("usage: sudo fleet nebula switch [--lighthouse]")
	}
	return cmdNebulaSwitch(args[1:], cio)
}

// cmdNebulaSwitch replaces the Homebrew nebula service with the root-owned fleet service. The swap itself runs
// in a detached worker (its own session, output to nebulaSwitchLog), because the tunnel drops for a few seconds
// and an SSH session over the mesh would otherwise take the swap down with it, mid-way.
func cmdNebulaSwitch(args []string, cio *IO) error {
	fs := flag.NewFlagSet("nebula switch", flag.ContinueOnError)
	lighthouse := fs.Bool("lighthouse", false, "allow the switch on the lighthouse (every tunnel blips; do it on site if you can)")
	worker := fs.Bool("worker", false, "(internal) run the swap in this process")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if !system.IsRoot() {
		return fmt.Errorf("run as root: sudo fleet nebula switch")
	}
	logf := func(format string, a ...any) {
		cio.printf("%s "+format+"\n", append([]any{time.Now().Format("2006-01-02T15:04:05")}, a...)...)
	}
	if *worker {
		return system.SwitchNebula(logf, meshReachable)
	}
	if !system.LegacyNebulaActive() {
		cio.printf("this Mac already runs the fleet nebula service (%s)\n", paths.NebulaLabel)
		return nil
	}
	node, err := client.LoadNode()
	if err != nil {
		return err
	}
	if strings.HasPrefix(node.API, "http://127.0.0.1") && !*lighthouse {
		return fmt.Errorf("this is the lighthouse: every Mac's tunnel blips during the switch, and a failed rollback needs someone on site. Re-run with --lighthouse to proceed")
	}
	// Preflight in the foreground so a bad config or a failed download aborts before anything stops.
	if err := system.CopyLegacyNebulaFiles(); err != nil {
		return err
	}
	if _, err := system.EnsureNebula(); err != nil {
		return err
	}
	if err := system.ValidateNebulaConfig(); err != nil {
		return err
	}
	logFile, err := os.OpenFile(nebulaSwitchLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = logFile.Close() }()
	cmd := exec.Command(paths.InstalledBinaryPath(), "nebula", "switch", "--worker")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	cio.printf("preflight passed; switching nebula in the background (pid %d).\n", pid)
	cio.printf("The tunnel drops for a few seconds. If the mesh is not back within 45s, it rolls back to Homebrew nebula.\n")
	cio.printf("Result: %s (or `fleet status` once you reconnect).\n", nebulaSwitchLog)
	return nil
}
