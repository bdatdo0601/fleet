package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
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

Subcommands:
  install [--state-dir DIR] [--setup] [--setup-aws] <manifest-or-dir|github:owner/repo[@tag]|pocket-id>
  setup   [--state-dir DIR] [--setup-aws] [--vault V] [--item I] [--set k=v] <name|github:...|pocket-id>
  update  [--state-dir DIR] [name]
  run     [--state-dir DIR] <name>
  list    [--state-dir DIR] [--json]
  doctor  [--state-dir DIR] [name]
  remove  [--state-dir DIR] <name>

Built-in plugins:
  pocket-id   Passkey-first OIDC identity provider (served at https://auth.<mesh-domain>)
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

func installOrRestartPluginAgent(stateDir string, inst plugins.InstalledPlugin) error {
	if runtime.GOOS != "darwin" || system.IsRoot() {
		return nil
	}
	if inst.Manifest.Service == nil || len(inst.Manifest.Service.Command) == 0 {
		return nil
	}
	binPath := paths.InstalledBinaryPath()
	if _, err := os.Stat(binPath); err != nil {
		if exe, eErr := os.Executable(); eErr == nil {
			binPath = exe
		}
	}
	return system.InstallUserAgent(system.AgentOpts{
		Label:     paths.PluginLabelFor(inst.Manifest.Name),
		Args:      []string{binPath, "plugin", "run", "--state-dir", stateDir, inst.Manifest.Name},
		LogPath:   paths.PluginLogPath(stateDir, inst.Manifest.Name),
		WorkDir:   inst.Dir,
		KeepAlive: true,
	})
}

func printPluginInstallSummary(cio *IO, inst plugins.InstalledPlugin, relState plugins.ReleaseState) {
	cio.info(fmt.Sprintf("installed plugin %s@%s -> %s", inst.Manifest.Name, inst.Manifest.Version, inst.Dir))
	if relState.Tag != "" {
		cio.printf("  release tag:    %s (%s)\n", relState.Tag, relState.Source)
	}
	if inst.Manifest.Edge != nil && inst.Manifest.Edge.Subdomain != "" {
		cio.printf("  edge subdomain: %s (exposure=%s)\n", inst.Manifest.Edge.Subdomain, inst.Manifest.Edge.Exposure)
	}
	if inst.Manifest.Service != nil {
		cio.printf("  upstream:       %s (health=%s)\n", inst.Manifest.Service.Upstream, inst.Manifest.Service.Health)
	}
	if inst.Manifest.MCP != nil {
		cio.printf("  mcp endpoint:   %s (%s)\n", inst.Manifest.MCP.URL, inst.Manifest.MCP.Transport)
	}
	cio.printf("  skills bundled: %d\n", len(inst.SkillDirs))
}

func cmdPluginInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin install", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	doSetup := fs.Bool("setup", false, "run 1Password secret onboarding after install")
	setupAWS := fs.Bool("setup-aws", false, "provision AWS CFN/SSM/IAM credentials into 1Password")
	vault := fs.String("vault", "", "override 1Password vault name")
	item := fs.String("item", "", "override 1Password item title")
	noService := fs.Bool("no-service", false, "skip installing launchd service even if service.command is set")
	nonInteractive := fs.Bool("non-interactive", false, "do not prompt for missing secrets")
	domainFlag := fs.String("domain", "", "mesh domain override for built-in plugins (auto-detected on lighthouse)")
	appURLFlag := fs.String("app-url", "", "explicit APP_URL override for built-in pocket-id plugin")
	overrides := make(kvSetFlag)
	fs.Var(overrides, "set", "override a 1Password field or env value (field=value, repeatable)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin install [options] <manifest-or-dir|github:owner/repo[@tag]|pocket-id>")
	}
	sd := resolvePluginStateDir(*stateDir)
	target := strings.TrimSpace(pos[0])

	var inst plugins.InstalledPlugin
	var relState plugins.ReleaseState
	switch bName, bTag, isBuiltin := plugins.ParseBuiltinRef(target); {
	case isBuiltin:
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		inst, relState, err = plugins.InstallBuiltin(ctx, sd, bName, bTag, plugins.BuiltinInstallOpts{
			Domain: cmp.Or(strings.TrimSpace(*domainFlag), detectMeshDomain(sd)),
			AppURL: *appURLFlag,
		})
		cancel()
	case func() bool { _, _, ok := plugins.ParseSourceRef(target); return ok }():
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		inst, relState, err = plugins.InstallFromRelease(ctx, sd, target, nil)
		cancel()
	default:
		inst, err = plugins.Install(sd, target)
	}
	if err != nil {
		return err
	}
	printPluginInstallSummary(cio, inst, relState)
	if inst.Manifest.Name == plugins.PocketIDPluginName && inst.Manifest.Service != nil {
		if appURL := inst.Manifest.Service.Env["APP_URL"]; strings.HasPrefix(appURL, "https://") {
			cio.printf("  setup URL:      %s/setup\n", appURL)
		}
	}

	if *doSetup || *setupAWS {
		if err := runPluginOnboard(sd, inst, *vault, *item, *setupAWS, false, !*nonInteractive, overrides, cio); err != nil {
			return err
		}
	}
	if !*noService {
		if err := installOrRestartPluginAgent(sd, inst); err != nil {
			return fmt.Errorf("install LaunchAgent: %w", err)
		}
	}
	return nil
}

func runPluginOnboard(
	stateDir string,
	inst plugins.InstalledPlugin,
	vault, item string,
	setupAWS, forceRotate, interactive bool,
	overrides map[string]string,
	cio *IO,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sum, err := plugins.OnboardSecrets(ctx, stateDir, inst, plugins.OnboardOpts{
		Vault:       vault,
		Item:        item,
		SetupAWS:    setupAWS,
		ForceRotate: forceRotate,
		Interactive: interactive,
		Overrides:   overrides,
		In:          cio.Stdin,
		Out:         cio.Stdout,
	})
	if err != nil {
		return err
	}
	cio.info(fmt.Sprintf("onboarded op://%s/%s (written=%d preserved=%d generated=%d aws=%d)",
		sum.Vault, sum.Item, len(sum.WrittenFields), len(sum.PreservedFields), len(sum.GeneratedFields), len(sum.AWSFields)))
	if inst.Dir != "" && (strings.TrimSpace(vault) != "" || strings.TrimSpace(item) != "") {
		if uErr := plugins.UpdateManifestSecretsTarget(stateDir, inst.Manifest.Name, vault, item); uErr != nil {
			return fmt.Errorf("persist secrets target override: %w", uErr)
		}
	}
	return nil
}

func cmdPluginSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin setup", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	setupAWS := fs.Bool("setup-aws", false, "provision AWS CFN/SSM/IAM credentials into 1Password")
	vault := fs.String("vault", "", "override 1Password vault name")
	item := fs.String("item", "", "override 1Password item title")
	forceRotate := fs.Bool("force-rotate", false, "rotate generated/IAM credentials even if already present")
	nonInteractive := fs.Bool("non-interactive", false, "do not prompt for missing secrets")
	overrides := make(kvSetFlag)
	fs.Var(overrides, "set", "override a 1Password field or env value (field=value, repeatable)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin setup [options] <name|github:owner/repo[@tag]>")
	}
	sd := resolvePluginStateDir(*stateDir)
	target := strings.TrimSpace(pos[0])
	var inst plugins.InstalledPlugin
	if _, _, isBuiltin := plugins.ParseBuiltinRef(target); isBuiltin {
		if existing, lErr := plugins.LoadOne(sd, plugins.PocketIDPluginName); lErr == nil {
			inst = existing
		} else {
			inst = plugins.InstalledPlugin{Manifest: plugins.BuiltinPocketIDManifest("latest", "")}
		}
	} else if _, _, isGH := plugins.ParseSourceRef(target); isGH {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		m, mErr := plugins.FetchReleaseManifest(ctx, target, nil)
		cancel()
		if mErr != nil {
			return mErr
		}
		inst = plugins.InstalledPlugin{Manifest: m}
	} else {
		inst, err = plugins.LoadOne(sd, target)
		if err != nil {
			return err
		}
	}
	return runPluginOnboard(sd, inst, *vault, *item, *setupAWS, *forceRotate, !*nonInteractive, overrides, cio)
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
		if r.Updated {
			cio.info(fmt.Sprintf("updated plugin %s (%s -> %s)", r.Name, cmp.Or(r.OldTag, "local"), r.NewTag))
			if sErr := installOrRestartPluginAgent(sd, r.Plugin); sErr != nil {
				return fmt.Errorf("restart plugin %s service: %w", r.Name, sErr)
			}
		} else {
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
	list, err := plugins.LoadAll(resolvePluginStateDir(*stateDir))
	if err != nil {
		return err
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

func cmdPluginDoctor(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin doctor", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("usage: fleet plugin doctor [--state-dir DIR] [name]")
	}
	list, err := plugins.LoadAll(resolvePluginStateDir(*stateDir))
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		target := strings.ToLower(strings.TrimSpace(pos[0]))
		var filtered []plugins.InstalledPlugin
		for _, p := range list {
			if p.Manifest.Name == target {
				filtered = append(filtered, p)
			}
		}
		if len(filtered) == 0 {
			return fmt.Errorf("plugin %q is not installed", target)
		}
		list = filtered
	}
	if len(list) == 0 {
		cio.printf("no plugins installed\n")
		return nil
	}
	unhealthy := 0
	for _, p := range list {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		st := plugins.CheckHealth(ctx, p, nil)
		cancel()
		relSt, _ := plugins.LoadReleaseState(p.Dir)
		tagNote := ""
		if relSt.Tag != "" {
			tagNote = ", release=" + relSt.Tag
		}
		if st.Healthy {
			cio.printf("OK   %s (%s%s)\n", st.Name, cmp.Or(st.HealthURL, "no service endpoint"), tagNote)
		} else {
			unhealthy++
			cio.printf("FAIL %s (%s%s): %s\n", st.Name, st.HealthURL, tagNote, st.Error)
		}
	}
	if unhealthy > 0 {
		return fmt.Errorf("%d plugin health check(s) failed", unhealthy)
	}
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
	sd := resolvePluginStateDir(*stateDir)
	name := strings.ToLower(strings.TrimSpace(pos[0]))
	if runtime.GOOS == "darwin" && !system.IsRoot() {
		_ = system.UninstallUserAgent(paths.PluginLabelFor(name))
	}
	if err := plugins.Remove(sd, name); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("removed plugin %s", name))
	return nil
}
