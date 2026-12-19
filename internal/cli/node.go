package cli

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/system"
)

func nodeUsageText() string {
	return `usage: fleet node [subcommand] [options]

Daemon mode (default when no subcommand given):
  fleet node [--backend auto|rex|tmux] [--policy auto|bypass|safe]

Service management (logged-in macOS gui/<uid> user agent):
  install   [--backend auto|rex|tmux] [--policy auto|bypass|safe]
  uninstall
  start
  stop
  status
  logs      [--lines N]
`
}

func nodeLogPath() string {
	return filepath.Join(paths.NodeLocalStateDir(), "node.log")
}

func normalizeNodeBackend(raw string) (string, error) {
	b := strings.ToLower(strings.TrimSpace(cmp.Or(raw, agents.BackendAuto)))
	switch b {
	case agents.BackendAuto, agents.BackendRex, agents.BackendTmux:
		return b, nil
	default:
		return "", fmt.Errorf("invalid --backend %q (expected auto, rex, or tmux)", raw)
	}
}

func buildNodeInstallArgs(instBin, pathEnv, backend string, pol session.Policy) ([]string, string) {
	nodeArgs := []string{instBin, "node", "--backend", backend}
	if pol != "" {
		nodeArgs = append(nodeArgs, "--policy", string(pol))
	}
	var summary string
	switch {
	case backend == agents.BackendTmux:
		summary = "tmux (forced)"
	case backend == agents.BackendRex:
		summary = "rex (forced)"
	case binExistsInPathEnv("rex", pathEnv):
		summary = "auto (agy=app, claude/codex=rex)"
	case binExistsInPathEnv("tmux", pathEnv):
		summary = "auto (agy=app, claude/codex=tmux)"
	default:
		summary = "auto (agy=app; install rex or tmux for claude/codex)"
	}
	return nodeArgs, summary
}

func cmdNode(args []string, cio *IO) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "help":
			_, _ = io.WriteString(cio.Stdout, nodeUsageText())
			return nil
		case "install":
			return cmdNodeInstall(args[1:], cio)
		case "uninstall":
			return cmdNodeUninstall(args[1:], cio)
		case "start":
			return cmdNodeControl(args[1:], true, cio)
		case "stop":
			return cmdNodeControl(args[1:], false, cio)
		case "status":
			return cmdNodeStatus(args[1:], cio)
		case "logs":
			return cmdNodeLogs(args[1:], cio)
		default:
			return fmt.Errorf("unknown node subcommand %q\n\n%s", args[0], nodeUsageText())
		}
	}
	return cmdNodeRun(args, cio)
}

func cmdNodeRun(args []string, cio *IO) error {
	fs := flag.NewFlagSet("node", flag.ContinueOnError)
	backendFlag := fs.String("backend", agents.BackendAuto, "default terminal backend (auto|rex|tmux)")
	policyFlag := fs.String("policy", string(session.PolicyAuto), "fallback permission policy (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet node [--backend auto|rex|tmux] [--policy auto|bypass|safe]")
	}
	backend, err := normalizeNodeBackend(*backendFlag)
	if err != nil {
		return err
	}
	pol, err := session.ParsePolicy(*policyFlag, session.PolicyAuto)
	if err != nil {
		return err
	}
	release, err := node.AcquirePIDLock(paths.NodeLocalStateDir())
	if err != nil {
		return err
	}
	defer release()

	d, err := node.New(node.Opts{
		StateDir:        paths.NodeLocalStateDir(),
		EnableSkillSync: true,
		DefaultBackend:  backend,
		DefaultPolicy:   pol,
		AutoRexCodexApp: true,
		Stdout:          cio.Stdout,
		Stderr:          cio.Stderr,
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return d.Run(ctx)
}

func waitForNodeOnline(api, devName string) (connected, inDefault bool) {
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		var res core.ProvidersResult
		if callErr := client.Call(api, http.MethodGet, "/v1/providers", nil, 3*time.Second, nil, &res); callErr == nil {
			if devName != "" {
				inDefault = slices.Contains(res.Config.DefaultDevices, devName)
			}
			for _, n := range res.Nodes {
				if ((devName != "" && n.Device == devName) || (devName == "" && n.Device != "")) && n.Online {
					return true, inDefault
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false, inDefault
}

func reportNodeReadiness(cio *IO, backendDesc, pathEnv string) {
	var harnesses []string
	for _, h := range []string{"agy", "claude", "codex"} {
		if binExistsInPathEnv(h, pathEnv) {
			harnesses = append(harnesses, h)
		}
	}
	harnessSummary := "none found in PATH"
	if len(harnesses) > 0 {
		harnessSummary = strings.Join(harnesses, ", ")
	}
	cio.info(fmt.Sprintf("readiness: backend=%s · harnesses=%s", backendDesc, harnessSummary))
}

func installNodeLaunchAgent(backendFlag, policyFlag, callerName string) (string, string, error) {
	backend, err := normalizeNodeBackend(backendFlag)
	if err != nil {
		return "", "", err
	}
	var pol session.Policy
	if strings.TrimSpace(policyFlag) != "" {
		pol, err = session.ParsePolicy(policyFlag, "")
		if err != nil {
			return "", "", err
		}
	}
	if err := requireNotRoot(callerName); err != nil {
		return "", "", err
	}
	instBin, err := ensureInstalledSelf()
	if err != nil {
		return "", "", err
	}
	// Uninstall legacy v1 LaunchAgents so only `fleet node` runs per Mac.
	_ = system.UninstallUserAgent(paths.AgentWorkerLabel)
	_ = system.UninstallUserAgent(paths.AgentRelayLabel)
	_ = system.UninstallUserAgent(paths.SlackerWorkerLabel)

	home, _ := os.UserHomeDir()
	pathEnv := session.AugmentedPath(os.Getenv("PATH"), home)
	nodeArgs, backendDesc := buildNodeInstallArgs(instBin, pathEnv, backend, pol)
	if err := system.InstallUserAgent(system.AgentOpts{
		Label:     paths.NodeLabel,
		Args:      nodeArgs,
		LogPath:   nodeLogPath(),
		WorkDir:   home,
		KeepAlive: true,
	}); err != nil {
		return "", "", err
	}
	return backendDesc, pathEnv, nil
}

func cmdNodeInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("node install", flag.ContinueOnError)
	backendFlag := fs.String("backend", agents.BackendAuto, "default terminal backend (auto|rex|tmux)")
	policyFlag := fs.String("policy", "", "fallback permission policy (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet node install [--backend auto|rex|tmux] [--policy auto|bypass|safe]")
	}
	backendDesc, pathEnv, err := installNodeLaunchAgent(*backendFlag, *policyFlag, "node install")
	if err != nil {
		return err
	}
	cio.info("installed and started " + paths.NodeLabel + " (logged-in user agent)")
	if api, aErr := client.ResolveAPI(""); aErr == nil {
		devName := ""
		if n, lErr := client.LoadNode(); lErr == nil {
			devName = n.Name
		}
		connected, _ := waitForNodeOnline(api, devName)
		if connected {
			cio.info(fmt.Sprintf("node online (%s)", cmp.Or(devName, "local")))
		} else {
			cio.info(fmt.Sprintf("node LaunchAgent loaded; waiting for connection (check %s)", nodeLogPath()))
		}
	}
	reportNodeReadiness(cio, backendDesc, pathEnv)
	return nil
}

func cmdNodeUninstall(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("node uninstall", args); err != nil {
		return err
	}
	if err := requireNotRoot("node uninstall"); err != nil {
		return err
	}
	if err := system.UninstallUserAgent(paths.NodeLabel); err != nil {
		return err
	}
	cio.info("uninstalled " + paths.NodeLabel)
	return nil
}

func controlLaunchdService(cmdName, label string, userAgent, start bool, args []string, cio *IO) error {
	action := "stop"
	if start {
		action = "start"
	}
	if len(args) > 0 {
		return fmt.Errorf("usage: fleet %s %s", cmdName, action)
	}
	if userAgent {
		if err := requireNotRoot(cmdName + " " + action); err != nil {
			return err
		}
		if start {
			if err := system.StartUserAgent(label); err != nil {
				return err
			}
			cio.info("started " + label)
			return nil
		}
		if err := system.StopUserAgent(label); err != nil {
			return err
		}
		cio.info("stopped " + label)
		return nil
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("fleet %s %s requires root (run with sudo)", cmdName, action)
	}
	if start {
		if err := system.StartDaemon(label); err != nil {
			return err
		}
		cio.info("started " + label)
		return nil
	}
	if err := system.StopDaemon(label); err != nil {
		return err
	}
	cio.info("stopped " + label)
	return nil
}

func cmdNodeControl(args []string, start bool, cio *IO) error {
	return controlLaunchdService("node", paths.NodeLabel, true, start, args, cio)
}

func cmdNodeStatus(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("node status", args); err != nil {
		return err
	}
	st := "NOT loaded"
	loaded := system.UserAgentLoaded(paths.NodeLabel)
	if loaded {
		st = "loaded"
	}
	cio.printf("%-44s %s\n", paths.NodeLabel+":", st)
	if loaded {
		sockStatus := "ok (connected)"
		if connected, sErr := probeNodeSocketStatus(paths.NodeSocketPath()); sErr != nil {
			sockStatus = fmt.Sprintf("DEGRADED (%v)", sErr)
		} else if !connected {
			sockStatus = "degraded (disconnected)"
		}
		cio.printf("%-44s %s\n", "node.sock:", sockStatus)
		if bSt, ok := probeNodeBrowserSummary(paths.NodeSocketPath()); ok {
			cio.printf("%-44s %s\n", "browser:", bSt)
		}
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		cio.printf("lighthouse: %v\n", err)
		return nil
	}
	var res core.ProvidersResult
	if err := client.Call(api, http.MethodGet, "/v1/providers", nil, 15*time.Second, nil, &res); err != nil {
		cio.printf("lighthouse API: %v\n", err)
		return nil
	}
	if len(res.Nodes) == 0 {
		cio.printf("no fleet nodes connected\n")
		return nil
	}
	rows := [][]string{{"DEVICE", "ONLINE", "HEALTH", "BACKEND", "SESSIONS", "VERSION", "LAST SEEN"}}
	for _, n := range res.Nodes {
		ls := n.LastSeenAt
		health := cmp.Or(n.HealthStatus, "-")
		if n.HealthStatus == "degraded" && len(n.HealthIssues) > 0 {
			health = fmt.Sprintf("DEGRADED (%d)", len(n.HealthIssues))
		}
		rows = append(rows, []string{
			n.Device, fmt.Sprintf("%v", n.Online), health, cmp.Or(n.DefaultBack, "-"),
			fmt.Sprintf("%d", n.LiveSessions), cmp.Or(n.Version, "-"), ago(&ls),
		})
	}
	printTable(cio.Stdout, rows)
	for _, n := range res.Nodes {
		if n.HealthStatus == "degraded" && len(n.HealthIssues) > 0 {
			for _, issue := range n.HealthIssues {
				cio.printf("  %s [%s/%s]: %s\n", n.Device, issue.Severity, issue.Code, issue.Summary)
			}
		}
	}
	return nil
}

func cmdNodeLogs(args []string, cio *IO) error {
	fs := flag.NewFlagSet("node logs", flag.ContinueOnError)
	lines := fs.Int("lines", 80, "number of tail lines to print")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet node logs [--lines N]")
	}
	return tailLocalFile(nodeLogPath(), *lines, cio.Stdout)
}

func tailLocalFile(path string, lines int, w io.Writer) error {
	if lines <= 0 {
		return fmt.Errorf("lines must be positive")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	size := fi.Size()
	if size == 0 {
		return nil
	}
	var lastByte [1]byte
	if _, err := f.ReadAt(lastByte[:], size-1); err != nil {
		return err
	}
	hasTrailingNL := lastByte[0] == '\n'
	pos := size
	if hasTrailingNL {
		pos--
	}
	var start int64
	if pos > 0 {
		const chunkSize = int64(4096)
		buf := make([]byte, chunkSize)
		seen := 0
		for pos > 0 {
			readSize := min(chunkSize, pos)
			pos -= readSize
			if _, err := f.ReadAt(buf[:readSize], pos); err != nil {
				return err
			}
			for i := int(readSize) - 1; i >= 0; i-- {
				if buf[i] == '\n' {
					seen++
					if seen == lines {
						start = pos + int64(i) + 1
						pos = 0
						break
					}
				}
			}
		}
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(w, f); err != nil {
		return err
	}
	if !hasTrailingNL {
		_, err = io.WriteString(w, "\n")
		return err
	}
	return nil
}
