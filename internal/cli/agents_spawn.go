package cli

import (
	"cmp"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/session"
)

type spawnWatchOpts struct {
	Enabled    bool
	SessionSID string
	Events     []string
	Once       bool
}

func registerAgentWatch(api, callerSID, target, targetDev, targetName string, events []string, once, allowPending bool) (*agents.Watch, error) {
	sid, harness, cwd := resolveCLICaller(callerSID)
	body := map[string]any{
		"harness":       harness,
		"cwd":           cwd,
		"target":        target,
		"target_device": targetDev,
		"target_name":   targetName,
		"events":        events,
		"once":          once,
		"allow_pending": allowPending,
	}
	if sid != "" {
		body["session_id"] = sid
	}
	var resp struct {
		Watch agents.Watch `json:"watch"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/sessions/watches", body, 15*time.Second, nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Watch, nil
}

func readSpawnPrompt(cio *IO, promptFlag, promptFile string, useStdin bool) (string, error) {
	if promptFile != "" {
		b, err := os.ReadFile(promptFile)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	if useStdin {
		stdinR := cio.Stdin
		if stdinR == nil {
			stdinR = os.Stdin
		}
		b, err := io.ReadAll(io.LimitReader(stdinR, 512*1024))
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return promptFlag, nil
}

func printSpawnResult(cio *IO, jsonOut bool, res core.SpawnAgentResult, watch *agents.Watch) error {
	if jsonOut {
		if watch != nil {
			return writeJSONOut(cio.Stdout, map[string]any{
				"session_id":    res.SessionID,
				"target_device": res.TargetDevice,
				"harness":       res.Harness,
				"backend":       res.Backend,
				"session_name":  res.SessionName,
				"repo_path":     res.RepoPath,
				"raw_id":        res.RawID,
				"status":        res.Status,
				"worker_online": res.WorkerOnline,
				"session":       res.Session,
				"watch":         watch,
			})
		}
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("spawned %s (harness=%s backend=%s device=%s repo=%s)\n",
		cmp.Or(res.SessionID, res.SessionName), res.Harness, res.Backend, res.TargetDevice, res.RepoPath)
	if watch != nil {
		cio.printf("watching %s -> %s (id=%s)\n", watch.TargetName, watch.WatcherSession, watch.ID)
	}
	return nil
}

func cmdAgentsSpawn(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents spawn", flag.ContinueOnError)
	harness := fs.String("harness", "", "provider/harness (claude|agy|codex)")
	backendFlag := fs.String("backend", "auto", "execution backend (auto|app|rex|tmux)")
	useRex := fs.Bool("rex", false, "shorthand for --backend rex")
	useTmux := fs.Bool("tmux", false, "shorthand for --backend tmux")
	name := fs.String("name", "", "friendly handle")
	device := fs.String("device", "", "target online fleet device")
	repoPath := fs.String("repo", "", "repository name or directory path")
	promptFlag := fs.String("prompt", "", "initial prompt")
	promptFile := fs.String("prompt-file", "", "read initial prompt from file")
	useStdin := fs.Bool("stdin", false, "read initial prompt from stdin")
	policyFlag := fs.String("policy", "auto", "permission policy (auto|bypass|safe)")
	model := fs.String("model", "", "optional model override")
	strategy := fs.String("strategy", "", "routing strategy (least_agents|round_robin)")
	watchFlag := fs.Bool("watch", false, "subscribe caller session to transitions")
	watchOn := fs.String("watch-on", "", "comma-separated watch events")
	watchOnce := fs.Bool("watch-once", false, "remove watch after first transition")
	sessionFlag := fs.String("session", "", "caller session ID for --watch")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	if strings.TrimSpace(*harness) == "" {
		return fmt.Errorf("--harness is required (claude, agy, codex)")
	}
	if *useRex && *useTmux {
		return fmt.Errorf("--rex and --tmux cannot be combined")
	}
	backend := *backendFlag
	if *useRex {
		backend = agents.BackendRex
	} else if *useTmux {
		backend = agents.BackendTmux
	}
	pol, err := session.ParsePolicy(*policyFlag, session.PolicyAuto)
	if err != nil {
		return err
	}
	promptText, err := readSpawnPrompt(cio, *promptFlag, *promptFile, *useStdin)
	if err != nil {
		return err
	}
	var watchEvents []string
	if *watchOn != "" {
		watchEvents = strings.Split(*watchOn, ",")
	}
	watchOpts := spawnWatchOpts{
		Enabled:    *watchFlag,
		SessionSID: *sessionFlag,
		Events:     watchEvents,
		Once:       *watchOnce,
	}

	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res core.SpawnAgentResult
	err = client.Call(api, http.MethodPost, "/v1/sessions/spawn", core.SpawnAgentRequest{
		Source:   "cli",
		Harness:  *harness,
		Backend:  backend,
		Name:     *name,
		Device:   *device,
		Strategy: *strategy,
		Policy:   string(pol),
		Model:    *model,
		RepoPath: *repoPath,
		Prompt:   promptText,
		UseTmux:  backend == agents.BackendTmux,
	}, 30*time.Second, nil, &res)
	if err != nil {
		return writeCapabilityErrorJSONIfRequested(cio.Stdout, *jsonOut, err)
	}
	var watch *agents.Watch
	if watchOpts.Enabled {
		target := cmp.Or(res.SessionID, res.SessionName)
		if w, wErr := registerAgentWatch(api, watchOpts.SessionSID, target, res.TargetDevice, res.SessionName, watchOpts.Events, watchOpts.Once, true); wErr == nil {
			watch = w
		}
	}
	return printSpawnResult(cio, *jsonOut, res, watch)
}

func cmdAgentsClose(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents close", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents close TARGET [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res core.KillAgentResult
	if err := client.Call(api, http.MethodPost, "/v1/sessions/"+url.PathEscape(pos[0])+"/close", map[string]any{}, 30*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("closed %s (%s)\n", res.SessionID, res.Device)
	return nil
}

func cmdAgentsCloseAll(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents close-all", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "confirm closing all matching sessions")
	harness := fs.String("harness", "all", "harness filter (claude|agy|codex|all)")
	device := fs.String("device", "", "device filter")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	if !*yes {
		return fmt.Errorf("refusing to close all sessions without --yes")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res core.KillAllResult
	if err := client.Call(api, http.MethodPost, "/v1/sessions/close-all", map[string]string{
		"harness": *harness,
		"device":  *device,
	}, 30*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("closed %d session(s) (harness=%s)\n", res.Closed, res.Harness)
	return nil
}
