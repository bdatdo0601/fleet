package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/server"
	"github.com/bdatdo0601/fleet/internal/system"
)

type kvSetFlag map[string]string

func (k kvSetFlag) String() string {
	return ""
}

func (k kvSetFlag) Set(raw string) error {
	key, val, ok := strings.Cut(raw, "=")
	if !ok || strings.TrimSpace(key) == "" {
		return fmt.Errorf("expected key=value, got %q", raw)
	}
	k[strings.TrimSpace(key)] = val
	return nil
}

func pluginUsageText() string {
	return `usage: fleet plugin <subcommand> [options]

Manage fleet-wide plugins on the lighthouse over the mesh API (use --state-dir for local/offline mode).

Subcommands:
  install [--state-dir DIR] [--setup] [--setup-aws] [--profile ID] <manifest-or-dir|github:owner/repo[@tag]|pocket-id>
  setup   [--state-dir DIR] [--setup-aws] [--vault V] [--item I] [--profile ID] [--set k=v] <name|github:...|pocket-id>
  update  [--state-dir DIR] [name]
  check   [name]
  config  get|set [--state-dir DIR] ... <name>
  restart [--state-dir DIR] <name>
  run     [--state-dir DIR] <name>
  list    [--state-dir DIR] [--json]
  doctor  [--state-dir DIR] [--json] [name]
  remove  [--state-dir DIR] <name>

Built-in plugins:
  pocket-id   Passkey-first OIDC identity provider (served at https://auth.<mesh-domain>)
  slacker     Multi-account Slack Socket Mode, reaction dispatch & MCP (https://slacker.<mesh-domain>)
`
}

func detectMeshDomain(stateDir string) string {
	if envDom := strings.TrimSpace(os.Getenv("FLEET_DOMAIN")); envDom != "" {
		return envDom
	}
	dbFile := filepath.Join(stateDir, "fleet.db")
	if _, err := os.Stat(dbFile); err == nil {
		if fl, oErr := core.Open(stateDir); oErr == nil {
			defer func() { _ = fl.Close() }()
			if cfg, cErr := fl.TLSConfig(); cErr == nil && cfg != nil && cfg.Domain != "" {
				return cfg.Domain
			}
		}
	}
	return ""
}

func resolvePluginStateDir(raw string) string {
	return cmp.Or(strings.TrimSpace(raw), paths.StateDir())
}

func cmdPlugin(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		cio.printf("%s", pluginUsageText())
		return nil
	}
	handlers := map[string]func([]string, *IO) error{
		"install": cmdPluginInstall,
		"setup":   cmdPluginSetup,
		"update":  cmdPluginUpdate,
		"check":   cmdPluginCheck,
		"config":  cmdPluginConfig,
		"restart": cmdPluginRestart,
		"run":     cmdPluginRun,
		"list":    cmdPluginList,
		"doctor":  cmdPluginDoctor,
		"remove":  cmdPluginRemove,
	}
	sub, rest := args[0], args[1:]
	fn, ok := handlers[sub]
	if !ok {
		return fmt.Errorf("unknown plugin subcommand %q\n\n%s", sub, pluginUsageText())
	}
	return fn(rest, cio)
}

func cmdPluginUpdate(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin update", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("usage: fleet plugin update [--state-dir DIR] [name]")
	}
	if strings.TrimSpace(*stateDir) == "" {
		api, aErr := client.ResolveAPI("")
		if aErr != nil {
			return aErr
		}
		name := ""
		if len(pos) == 1 {
			name = strings.TrimSpace(pos[0])
		}
		var resp struct {
			Results []server.PluginUpdateEntry `json:"results"`
		}
		if cErr := client.Call(api, http.MethodPost, "/v1/plugins/update", map[string]string{"name": name}, 3*time.Minute, nil, &resp); cErr != nil {
			return cErr
		}
		for _, r := range resp.Results {
			if r.Error != "" {
				return fmt.Errorf("update plugin %s: %s", r.Name, r.Error)
			}
			switch {
			case r.Updated:
				cio.info(fmt.Sprintf("updated plugin %s (%s -> %s)", r.Name, cmp.Or(r.OldTag, "local"), r.NewTag))
			case r.SkippedReason != "":
				cio.printf("skipped: %s (%s -> %s: %s)\n", r.Name, cmp.Or(r.OldTag, "local"), cmp.Or(r.NewTag, "latest"), r.SkippedReason)
			default:
				cio.printf("up to date: %s (%s)\n", r.Name, cmp.Or(r.NewTag, "unversioned"))
			}
		}
		return nil
	}
	sd := resolvePluginStateDir(*stateDir)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	var results []plugins.UpdateResult
	if len(pos) == 1 {
		res, uErr := plugins.UpdatePlugin(ctx, sd, pos[0], nil)
		if uErr != nil {
			return uErr
		}
		results = []plugins.UpdateResult{res}
	} else {
		results, err = plugins.UpdateAll(ctx, sd, nil)
		if err != nil {
			return err
		}
	}
	for _, r := range results {
		if r.Err != nil {
			return fmt.Errorf("update plugin %s: %w", r.Name, r.Err)
		}
		switch {
		case r.Updated:
			cio.info(fmt.Sprintf("updated plugin %s (%s -> %s)", r.Name, cmp.Or(r.OldTag, "local"), r.NewTag))
			if sErr := installOrRestartPluginAgent(sd, r.Plugin); sErr != nil {
				return fmt.Errorf("restart plugin %s service: %w", r.Name, sErr)
			}
		case r.SkippedReason != "":
			cio.printf("skipped: %s (%s -> %s: %s)\n", r.Name, cmp.Or(r.OldTag, "local"), cmp.Or(r.NewTag, "latest"), r.SkippedReason)
		default:
			cio.printf("up to date: %s (%s)\n", r.Name, cmp.Or(r.NewTag, "unversioned"))
		}
	}
	return nil
}

func cmdPluginRun(args []string, _ *IO) error {
	fs := flag.NewFlagSet("plugin run", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin run [--state-dir DIR] <name>")
	}
	sd := resolvePluginStateDir(*stateDir)
	inst, err := plugins.LoadOne(sd, pos[0])
	if err != nil {
		return err
	}
	if strings.TrimSpace(os.Getenv("FLEET_DOMAIN")) == "" {
		if dom := detectMeshDomain(sd); dom != "" {
			_ = os.Setenv("FLEET_DOMAIN", dom)
		}
	}
	argv, err := plugins.ResolveServiceCommand(inst)
	if err != nil {
		return err
	}
	binPath, err := exec.LookPath(argv[0])
	if err != nil {
		return fmt.Errorf("plugin %q executable %q not found in PATH: %w", inst.Manifest.Name, argv[0], err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	env, err := plugins.ResolveServiceEnv(ctx, sd, inst, nil)
	cancel()
	if err != nil {
		return err
	}
	env = injectPluginAuthEnv(sd, env)
	return syscall.Exec(binPath, argv, env)
}

func cmdPluginList(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin list", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	var list []plugins.InstalledPlugin
	if strings.TrimSpace(*stateDir) == "" {
		api, aErr := client.ResolveAPI("")
		if aErr != nil {
			return aErr
		}
		var resp struct {
			Plugins []plugins.InstalledPlugin `json:"plugins"`
		}
		if cErr := client.Call(api, http.MethodGet, "/v1/plugins", nil, 15*time.Second, nil, &resp); cErr != nil {
			return cErr
		}
		list = resp.Plugins
	} else {
		list, err = plugins.LoadAll(resolvePluginStateDir(*stateDir))
		if err != nil {
			return err
		}
	}
	if list == nil {
		list = []plugins.InstalledPlugin{}
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, list)
	}
	if len(list) == 0 {
		cio.printf("no plugins installed\n")
		return nil
	}
	tw := tabwriter.NewWriter(cio.Stdout, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tVERSION\tSOURCE\tSUBDOMAIN\tUPSTREAM\tSKILLS")
	for _, p := range list {
		sub, up, src := "-", "-", cmp.Or(p.Manifest.Source, "local")
		if p.Manifest.Edge != nil && p.Manifest.Edge.Subdomain != "" {
			sub = p.Manifest.Edge.Subdomain
		}
		if p.Manifest.Service != nil && p.Manifest.Service.Upstream != "" {
			up = p.Manifest.Service.Upstream
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\n",
			p.Manifest.Name, p.Manifest.Version, src, sub, up, len(p.SkillDirs))
	}
	return tw.Flush()
}

func cmdPluginConfig(args []string, cio *IO) error {
	usage := `usage: fleet plugin config <get|set> [options] <name>
  fleet plugin config get [--state-dir DIR] [--json] <name>
  fleet plugin config set [--state-dir DIR] (--file PATH | --json-data JSON) <name>`
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		cio.printf("%s\n", usage)
		return nil
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "get":
		return cmdPluginConfigGet(rest, cio)
	case "set":
		return cmdPluginConfigSet(rest, cio)
	default:
		return fmt.Errorf("unknown plugin config subcommand %q\n%s", sub, usage)
	}
}

func cmdPluginConfigGet(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin config get", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin config get [--state-dir DIR] [--json] <name>")
	}
	name := strings.ToLower(strings.TrimSpace(pos[0]))
	var state plugins.PluginConfigState
	if strings.TrimSpace(*stateDir) == "" {
		api, aErr := client.ResolveAPI("")
		if aErr != nil {
			return aErr
		}
		if cErr := client.Call(api, http.MethodGet, "/v1/plugins/"+url.PathEscape(name)+"/config", nil, 15*time.Second, nil, &state); cErr != nil {
			return cErr
		}
	} else {
		sd := resolvePluginStateDir(*stateDir)
		inst, lErr := plugins.LoadOne(sd, name)
		if lErr != nil {
			return lErr
		}
		state, err = plugins.LoadPluginConfig(sd, inst)
		if err != nil {
			return err
		}
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, state)
	}
	return writeJSONOut(cio.Stdout, state.Config)
}

func cmdPluginConfigSet(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin config set", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	filePath := fs.String("file", "", "path to JSON config file")
	jsonData := fs.String("json-data", "", "inline JSON config object")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin config set [--state-dir DIR] (--file PATH | --json-data JSON) <name>")
	}
	if (strings.TrimSpace(*filePath) == "") == (strings.TrimSpace(*jsonData) == "") {
		return errors.New("specify exactly one of --file or --json-data")
	}
	var rawBytes []byte
	if strings.TrimSpace(*filePath) != "" {
		rawBytes, err = os.ReadFile(strings.TrimSpace(*filePath))
		if err != nil {
			return fmt.Errorf("read config file: %w", err)
		}
	} else {
		rawBytes = []byte(*jsonData)
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBytes, &payload); err != nil || payload == nil {
		return errors.New("config payload must be a valid JSON object")
	}

	name := strings.ToLower(strings.TrimSpace(pos[0]))
	if strings.TrimSpace(*stateDir) == "" {
		api, aErr := client.ResolveAPI("")
		if aErr != nil {
			return aErr
		}
		var resp struct {
			Plugin      string         `json:"plugin"`
			Config      map[string]any `json:"config"`
			UpdatedAt   string         `json:"updated_at"`
			Reloaded    bool           `json:"reloaded"`
			ReloadError string         `json:"reload_error"`
		}
		if cErr := client.Call(api, http.MethodPut, "/v1/plugins/"+url.PathEscape(name)+"/config", map[string]any{"config": payload}, 15*time.Second, nil, &resp); cErr != nil {
			return cErr
		}
		cio.info(fmt.Sprintf("updated config for %s (reloaded=%v)", resp.Plugin, resp.Reloaded))
		if resp.ReloadError != "" {
			cio.printf("  reload warning: %s\n", resp.ReloadError)
		}
		return nil
	}

	sd := resolvePluginStateDir(*stateDir)
	inst, err := plugins.LoadOne(sd, name)
	if err != nil {
		return err
	}
	saved, err := plugins.SavePluginConfig(sd, inst, payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	reloaded, reloadErr := plugins.NotifyPluginConfigReload(ctx, inst, saved, nil)
	cancel()
	cio.info(fmt.Sprintf("updated config for %s (reloaded=%v)", saved.Plugin, reloaded))
	if reloadErr != "" {
		cio.printf("  reload warning: %s\n", reloadErr)
	}
	return nil
}

func cmdPluginRestart(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin restart", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin restart [--state-dir DIR] <name>")
	}
	name := strings.ToLower(strings.TrimSpace(pos[0]))
	if strings.TrimSpace(*stateDir) == "" {
		api, aErr := client.ResolveAPI("")
		if aErr != nil {
			return aErr
		}
		if cErr := client.Call(api, http.MethodPost, "/v1/plugins/"+url.PathEscape(name)+"/restart", nil, 30*time.Second, nil, nil); cErr != nil {
			return cErr
		}
		cio.info(fmt.Sprintf("restarted plugin %s", name))
		return nil
	}
	sd := resolvePluginStateDir(*stateDir)
	inst, err := plugins.LoadOne(sd, name)
	if err != nil {
		return err
	}
	if inst.Manifest.Service == nil || len(inst.Manifest.Service.Command) == 0 {
		return fmt.Errorf("plugin %q does not define a runnable service", inst.Manifest.Name)
	}
	if err := restartPluginAgent(sd, inst); err != nil {
		return fmt.Errorf("restart plugin %s service: %w", inst.Manifest.Name, err)
	}
	cio.info(fmt.Sprintf("restarted plugin %s", inst.Manifest.Name))
	return nil
}

func cmdPluginRemove(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin remove", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin remove [--state-dir DIR] <name>")
	}
	name := strings.ToLower(strings.TrimSpace(pos[0]))
	if strings.TrimSpace(*stateDir) == "" {
		api, aErr := client.ResolveAPI("")
		if aErr != nil {
			return aErr
		}
		if cErr := client.Call(api, http.MethodDelete, "/v1/plugins/"+url.PathEscape(name), nil, 30*time.Second, nil, nil); cErr != nil {
			return cErr
		}
		cio.info(fmt.Sprintf("removed plugin %s", name))
		return nil
	}
	sd := resolvePluginStateDir(*stateDir)
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if shouldUseCorePluginDaemonCLI(name) {
			if system.IsRoot() {
				_ = system.UninstallDaemon(paths.PluginLabelFor(name))
			} else if filepath.Clean(sd) == filepath.Clean(paths.StateDir()) {
				_ = requestCorePluginDaemonCLI(sd, name, core.PluginDaemonActionUninstall)
			}
		} else if !system.IsRoot() && filepath.Clean(sd) == filepath.Clean(paths.StateDir()) {
			_ = system.UninstallUserAgent(paths.PluginLabelFor(name))
		}
	}
	if err := plugins.Remove(sd, name); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("removed plugin %s", name))
	return nil
}
