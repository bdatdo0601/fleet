package cli

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/system"
	"github.com/bdatdo0601/fleet/internal/worker"
)

func agentWorkerLogPath() string {
	return filepath.Join(paths.AgentWorkerLocalStateDir(), "worker.log")
}

func cmdAgentsWorker(args []string, cio *IO) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "install":
			return cmdAgentsWorkerInstall(args[1:], cio)
		case "start":
			return cmdAgentsWorkerControl(args[1:], true, cio)
		case "stop":
			return cmdAgentsWorkerControl(args[1:], false, cio)
		case "status":
			return cmdAgentsWorkerStatus(args[1:], cio)
		case "logs":
			return cmdAgentsWorkerLogs(args[1:], cio)
		}
	}
	return runAgentWorkerCLI(args, cio)
}

func runAgentWorkerCLI(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents worker", flag.ContinueOnError)
	once := fs.Bool("once", false, "poll once and exit")
	pollTimeout := fs.Float64("poll-timeout", 30.0, "long-poll seconds per request")
	useRex := fs.Bool("use-rex", false, "force Rex for launched sessions")
	useTmux := fs.Bool("use-tmux", false, "force tmux for launched sessions")
	policyFlag := fs.String("policy", "", "fallback permission policy when job policy is unset (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents worker [--once] [--poll-timeout S] [--use-rex | --use-tmux] [--policy auto|bypass|safe]")
	}
	if *useRex && *useTmux {
		return fmt.Errorf("--use-rex and --use-tmux cannot be combined")
	}
	pol, err := session.ParsePolicy(*policyFlag, session.PolicyAuto)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return worker.RunWorker(ctx, worker.Opts{
		Once:             *once,
		PollTimeout:      *pollTimeout,
		UseRex:           *useRex,
		UseTmux:          *useTmux,
		Policy:           pol,
		RefreshShellPath: true,
		Stdout:           cio.Stdout,
		Stderr:           cio.Stderr,
	})
}

func cmdAgentsWorkerInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents worker install", flag.ContinueOnError)
	useRex := fs.Bool("use-rex", false, "force Rex for spawned sessions")
	useTmux := fs.Bool("use-tmux", false, "force tmux instead of Rex for spawned sessions")
	policyFlag := fs.String("policy", "", "fallback permission policy (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents worker install [--use-rex | --use-tmux] [--policy auto|bypass|safe]")
	}
	if *useRex && *useTmux {
		return fmt.Errorf("--use-rex and --use-tmux cannot be combined")
	}
	var pol session.Policy
	if strings.TrimSpace(*policyFlag) != "" {
		pol, err = session.ParsePolicy(*policyFlag, "")
		if err != nil {
			return err
		}
	}
	if err := requireNotRoot("agents worker install"); err != nil {
		return err
	}
	instBin, err := ensureInstalledSelf()
	if err != nil {
		return err
	}
	// Remove legacy slacker-worker LaunchAgent if present so only one worker runs per Mac.
	_ = system.UninstallUserAgent(paths.SlackerWorkerLabel)

	home, _ := os.UserHomeDir()
	pathEnv := session.AugmentedPath(os.Getenv("PATH"), home)
	workerArgs, backend := buildWorkerInstallArgs(instBin, pathEnv, *useRex, *useTmux, pol)
	if err := system.InstallUserAgent(system.AgentOpts{
		Label:     paths.AgentWorkerLabel,
		Args:      workerArgs,
		LogPath:   agentWorkerLogPath(),
		WorkDir:   home,
		KeepAlive: true,
	}); err != nil {
		return err
	}
	cio.info("installed and started " + paths.AgentWorkerLabel + " (logged-in user agent)")
	reportWorkerReadiness(cio, backend, pathEnv)
	return nil
}

func controlLaunchdService(cmdName, label string, isUserAgent, start bool, args []string, cio *IO) error {
	verb := "stop"
	if start {
		verb = "start"
	}
	if err := parseFlagsNoPositional(cmdName+" "+verb, args); err != nil {
		return err
	}
	var err error
	switch {
	case isUserAgent && start:
		err = system.StartUserAgent(label)
	case isUserAgent:
		err = system.StopUserAgent(label)
	case start:
		err = system.StartDaemon(label)
	default:
		err = system.StopDaemon(label)
	}
	if err != nil {
		return err
	}
	if start {
		cio.info("started " + label)
	} else {
		cio.info("stopped " + label)
	}
	return nil
}

func cmdAgentsWorkerControl(args []string, start bool, cio *IO) error {
	return controlLaunchdService("agents worker", paths.AgentWorkerLabel, true, start, args, cio)
}

func cmdAgentsWorkerStatus(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("agents worker status", args); err != nil {
		return err
	}
	st := "NOT loaded"
	if system.UserAgentLoaded(paths.AgentWorkerLabel) {
		st = "loaded"
	}
	cio.printf("%-44s %s\n", paths.AgentWorkerLabel+":", st)
	if system.UserAgentLoaded(paths.SlackerWorkerLabel) {
		cio.printf("%-44s loaded (legacy; run `fleet agents worker install` to migrate)\n", paths.SlackerWorkerLabel+":")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res struct {
		Workers []agents.WorkerStatus `json:"workers"`
		Counts  map[string]int        `json:"counts"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/agents/workers", nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	cio.printf("jobs: queued=%d · claimed=%d · launched=%d · failed=%d\n",
		res.Counts["queued"], res.Counts["claimed"], res.Counts["launched"], res.Counts["failed"])
	for _, w := range res.Workers {
		ts := cmp.Or(w.LastPollAt, w.UpdatedAt)
		cio.printf("  %-18s online=%v connected=%v last_poll=%s err=%s\n", w.Device, w.Online, w.Connected, ago(&ts), cmp.Or(w.LastError, "-"))
	}
	return nil
}

func cmdAgentsWorkerLogs(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents worker logs", flag.ContinueOnError)
	lines := fs.Int("lines", 100, "number of lines")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents worker logs [--lines N]")
	}
	if *lines <= 0 {
		return fmt.Errorf("--lines must be positive")
	}
	p := agentWorkerLogPath()
	if _, statErr := os.Stat(p); os.IsNotExist(statErr) {
		legacy := slackerWorkerLogPath()
		if _, lErr := os.Stat(legacy); lErr == nil {
			p = legacy
		}
	}
	if err := tailLocalFile(p, *lines, cio.Stdout); err != nil {
		return fmt.Errorf("read %s: %w", p, err)
	}
	return nil
}

func cmdAgentsJobs(args []string, cio *IO) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "inspect":
			return cmdAgentsJobInspect(args[1:], cio)
		case "retry":
			return cmdAgentsJobAction(args[1:], "retry", cio)
		case "cancel":
			return cmdAgentsJobAction(args[1:], "cancel", cio)
		case "cleanup":
			return cmdAgentsJobsCleanup(args[1:], cio)
		}
	}
	fs := flag.NewFlagSet("agents jobs", flag.ContinueOnError)
	device := fs.String("device", "", "filter by target device")
	status := fs.String("status", "", "filter by status")
	source := fs.String("source", "", "filter by source (ui, cli, assistant, slack, api)")
	limit := fs.Int("limit", 50, "max rows")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents jobs [--device D] [--status S] [--source SRC] [--limit N] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	q.Set("limit", strconv.Itoa(*limit))
	if *device != "" {
		q.Set("device", *device)
	}
	if *status != "" {
		q.Set("status", *status)
	}
	if *source != "" {
		q.Set("source", *source)
	}
	var resp struct {
		Jobs []agents.Job `json:"jobs"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/agents/jobs?"+q.Encode(), nil, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	if len(resp.Jobs) == 0 {
		cio.printf("no agent jobs\n")
		return nil
	}
	rows := [][]string{{"ID", "SOURCE", "ACTION", "SESSION", "TARGET", "HARNESS", "STATUS", "BACKEND", "ERROR", "UPDATED"}}
	for _, j := range resp.Jobs {
		up := j.UpdatedAt
		rows = append(rows, []string{
			j.ID,
			cmp.Or(j.Source, "api"),
			cmp.Or(j.Action, "spawn"),
			j.SessionName,
			j.TargetDevice,
			j.Harness,
			j.Status,
			cmp.Or(j.Backend, "-"),
			agents.TruncateRunes(cmp.Or(j.Error, "-"), 48),
			ago(&up),
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func cmdAgentsJobInspect(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents jobs inspect", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents jobs inspect JOB_ID [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Job agents.Job `json:"job"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/agents/jobs/"+url.PathEscape(pos[0]), nil, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	j := resp.Job
	cio.printf("id:       %s\n", j.ID)
	cio.printf("source:   %s · action=%s · status=%s\n", j.Source, j.Action, j.Status)
	cio.printf("target:   %s · harness=%s · session=%s\n", j.TargetDevice, j.Harness, j.SessionName)
	cio.printf("repo:     %s\n", cmp.Or(j.RepoPath, "-"))
	cio.printf("backend:  %s · attempts=%d\n", cmp.Or(j.Backend, "-"), j.AttemptCount)
	if j.Error != "" {
		cio.printf("error:    %s\n", j.Error)
	}
	return nil
}

func cmdAgentsJobAction(args []string, action string, cio *IO) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: fleet agents jobs %s JOB_ID", action)
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Job agents.Job `json:"job"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/agents/jobs/"+url.PathEscape(args[0])+"/"+action, map[string]any{}, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	cio.printf("%s -> %s\n", resp.Job.ID, resp.Job.Status)
	return nil
}

func cmdAgentsJobsCleanup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents jobs cleanup", flag.ContinueOnError)
	olderThan := fs.String("older-than", "", "only prune terminal jobs older than duration (e.g. 168h)")
	yes := fs.Bool("yes", false, "skip confirmation prompt")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents jobs cleanup [--older-than 168h] [--yes]")
	}
	if !*yes {
		if err := cio.confirm("Prune terminal agent jobs from lighthouse agents.db?"); err != nil {
			return err
		}
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res struct {
		PrunedJobs    int64 `json:"pruned_jobs"`
		PrunedWorkers int64 `json:"pruned_workers"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/agents/jobs/cleanup", map[string]any{
		"older_than":   *olderThan,
		"all_terminal": *olderThan == "",
	}, 15*time.Second, nil, &res); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("pruned %d terminal job(s) and %d stale worker row(s)", res.PrunedJobs, res.PrunedWorkers))
	return nil
}

func printAgentsRouting(cio *IO, cfg agents.RoutingConfig) {
	defDevs := "-"
	if len(cfg.DefaultDevices) > 0 {
		defDevs = strings.Join(cfg.DefaultDevices, ",")
	}
	cio.printf("default_routing: strategy=%s policy=%s devices=%s\n",
		cmp.Or(cfg.DefaultStrategy, agents.StrategyLeastAgents),
		cmp.Or(cfg.DefaultPolicy, string(session.PolicyAuto)),
		defDevs)
	cio.printf("workspaces:      %d\n", len(cfg.Devices))
	for _, dev := range slices.Sorted(maps.Keys(cfg.Devices)) {
		cio.printf("  %s -> %s\n", dev, cfg.Devices[dev].WorkspaceDir)
	}
}

func applyAgentsRoutingDefault(args []string, payload map[string]any) error {
	fs := flag.NewFlagSet("agents routing default", flag.ContinueOnError)
	devicesFlag := fs.String("devices", "", "comma-separated default devices")
	clearDevices := fs.Bool("clear-devices", false, "clear default devices")
	strategyFlag := fs.String("strategy", "", "default routing strategy (least_agents|round_robin)")
	policyFlag := fs.String("policy", "", "default permission policy (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || (*devicesFlag == "" && !*clearDevices && *strategyFlag == "" && *policyFlag == "") {
		return fmt.Errorf("usage: fleet agents routing default [--devices D1,D2] [--clear-devices] [--strategy least_agents|round_robin] [--policy auto|bypass|safe]")
	}
	if *clearDevices {
		payload["default_devices"] = []string{}
	} else if *devicesFlag != "" {
		devs := parseCommaList(*devicesFlag)
		if len(devs) == 0 {
			return fmt.Errorf("--devices must include at least one device name (use --clear-devices to clear)")
		}
		payload["default_devices"] = devs
	}
	if *strategyFlag != "" {
		strat, sErr := agents.NormalizeStrategy(*strategyFlag)
		if sErr != nil {
			return sErr
		}
		payload["default_strategy"] = strat
	}
	if *policyFlag != "" {
		pol, polErr := agents.NormalizePolicy(*policyFlag)
		if polErr != nil {
			return polErr
		}
		payload["default_policy"] = pol
	}
	return nil
}

func cmdAgentsRouting(args []string, cio *IO) error {
	if len(args) == 0 {
		args = []string{"ls"}
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var cur struct {
		Config agents.RoutingConfig `json:"config"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/agents/config", nil, 15*time.Second, nil, &cur); err != nil {
		return err
	}
	cfg := cur.Config
	if cfg.Devices == nil {
		cfg.Devices = map[string]agents.DeviceWorkspace{}
	}
	payload := map[string]any{}
	switch args[0] {
	case "ls":
		if err := parseFlagsNoPositional("agents routing ls", args[1:]); err != nil {
			return err
		}
		printAgentsRouting(cio, cfg)
		return nil
	case "workspace":
		switch {
		case len(args) == 3 && args[1] == "rm":
			delete(cfg.Devices, strings.TrimSpace(args[2]))
		case len(args) == 3:
			dev := strings.TrimSpace(args[1])
			dir := strings.TrimSpace(args[2])
			if dev == "" || dir == "" {
				return fmt.Errorf("usage: fleet agents routing workspace DEVICE DIR | rm DEVICE")
			}
			cfg.Devices[dev] = agents.DeviceWorkspace{WorkspaceDir: dir}
		default:
			return fmt.Errorf("usage: fleet agents routing workspace DEVICE DIR | rm DEVICE")
		}
		payload["devices"] = cfg.Devices
	case "default":
		if err := applyAgentsRoutingDefault(args[1:], payload); err != nil {
			return err
		}
	default:
		return fmt.Errorf("usage: fleet agents routing <ls|workspace|default>")
	}

	var updated struct {
		Config agents.RoutingConfig `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/agents/config", payload, 15*time.Second, nil, &updated); err != nil {
		return err
	}
	printAgentsRouting(cio, updated.Config)
	return nil
}
