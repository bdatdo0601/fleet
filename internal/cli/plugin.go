package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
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
	"github.com/bdatdo0601/fleet/internal/slackerplugin"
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

func shouldManagePluginUserAgent(stateDir string, inst plugins.InstalledPlugin) bool {
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux") || system.IsRoot() {
		return false
	}
	if filepath.Clean(stateDir) != filepath.Clean(paths.StateDir()) {
		return false
	}
	return inst.Manifest.Service != nil && len(inst.Manifest.Service.Command) > 0
}

func installOrRestartPluginAgent(stateDir string, inst plugins.InstalledPlugin) error {
	if !shouldManagePluginUserAgent(stateDir, inst) {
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

func restartPluginAgent(stateDir string, inst plugins.InstalledPlugin) error {
	if !shouldManagePluginUserAgent(stateDir, inst) {
		return nil
	}
	label := paths.PluginLabelFor(inst.Manifest.Name)
	if system.UserAgentLoaded(label) {
		return system.StartUserAgent(label)
	}
	return installOrRestartPluginAgent(stateDir, inst)
}

func printPluginInstallSummary(cio *IO, inst plugins.InstalledPlugin, relState plugins.ReleaseState) {
	cio.info(fmt.Sprintf("installed plugin %s@%s -> %s", inst.Manifest.Name, inst.Manifest.Version, inst.Dir))
	if relState.Tag != "" {
		cio.printf("  release tag:    %s (%s)\n", relState.Tag, relState.Source)
	}
	if len(inst.Manifest.Capabilities) > 0 {
		cio.printf("  capabilities:   %s\n", strings.Join(inst.Manifest.Capabilities, ", "))
	}
	if inst.Manifest.Edge != nil && inst.Manifest.Edge.Subdomain != "" {
		cio.printf("  edge subdomain: %s (exposure=%s)\n", inst.Manifest.Edge.Subdomain, inst.Manifest.Edge.Exposure)
	}
	if inst.Manifest.Service != nil {
		cio.printf("  upstream:       %s (health=%s)\n", inst.Manifest.Service.Upstream, inst.Manifest.Service.Health)
	}
	for _, srv := range inst.Manifest.AllMCPServers() {
		exp := cmp.Or(srv.Exposure, "personal_devices")
		if srv.LoadMode != "" {
			cio.printf("  mcp endpoint:   %s -> %s (%s, exposure=%s, load_mode=%s)\n", srv.Name, srv.URL, srv.Transport, exp, srv.LoadMode)
		} else {
			cio.printf("  mcp endpoint:   %s -> %s (%s, exposure=%s)\n", srv.Name, srv.URL, srv.Transport, exp)
		}
	}
	if inst.Manifest.Events != nil && len(inst.Manifest.Events.StreamSources) > 0 {
		cio.printf("  stream sources: %d\n", len(inst.Manifest.Events.StreamSources))
	}
	cio.printf("  skills bundled: %d\n", len(inst.SkillDirs))
}

func postInstallBuiltinPlugin(sd string, inst plugins.InstalledPlugin, noService bool, cio *IO) plugins.InstalledPlugin {
	if inst.Manifest.Name == plugins.SlackerPluginName {
		migCtx, migCancel := context.WithTimeout(context.Background(), 30*time.Second)
		migRes, mErr := slackerplugin.MigrateLegacy(migCtx, sd, plugins.PluginDataDir(plugins.SlackerPluginName), inst, nil)
		migCancel()
		if mErr != nil {
			cio.printf("  migration warn: %v\n", mErr)
			return inst
		}
		if migRes.Migrated {
			if len(migRes.Profiles) > 0 {
				if pErr := plugins.AddManifestSecretsProfiles(sd, plugins.SlackerPluginName, migRes.Profiles...); pErr == nil {
					if updated, lErr := plugins.LoadOne(sd, plugins.SlackerPluginName); lErr == nil {
						inst = updated
					}
				}
			}
			cio.printf("  migrated legacy slacker.json -> slacker.db (%d channels, %d emojis, profiles=%v)\n",
				migRes.Channels, migRes.Emojis, migRes.Profiles)
			for _, w := range migRes.Warnings {
				cio.printf("  migration warn: %s\n", w)
			}
			if !noService && (runtime.GOOS == "darwin" || runtime.GOOS == "linux") && !system.IsRoot() && system.LaunchdLoaded(paths.SlackerLabel) {
				_ = system.UninstallDaemon(paths.SlackerLabel)
			}
		}
		return inst
	}
	if inst.Manifest.Name == plugins.PocketIDPluginName && inst.Manifest.Service != nil {
		if appURL := inst.Manifest.Service.Env["APP_URL"]; strings.HasPrefix(appURL, "https://") {
			cio.printf("  setup URL:      %s/setup\n", appURL)
		}
	}
	return inst
}

func installPluginTarget(sd, target, domainFlag, appURLFlag string) (plugins.InstalledPlugin, plugins.ReleaseState, error) {
	switch bName, bTag, isBuiltin := plugins.ParseBuiltinRef(target); {
	case isBuiltin:
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		return plugins.InstallBuiltin(ctx, sd, bName, bTag, plugins.BuiltinInstallOpts{
			Domain: cmp.Or(strings.TrimSpace(domainFlag), detectMeshDomain(sd)),
			AppURL: appURLFlag,
		})
	case func() bool { _, _, ok := plugins.ParseSourceRef(target); return ok }():
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		return plugins.InstallFromRelease(ctx, sd, target, nil)
	default:
		inst, err := plugins.Install(sd, target)
		return inst, plugins.ReleaseState{}, err
	}
}

func cmdPluginInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin install", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	doSetup := fs.Bool("setup", false, "run 1Password secret onboarding after install")
	setupAWS := fs.Bool("setup-aws", false, "provision AWS CFN/SSM/IAM credentials into 1Password")
	vault := fs.String("vault", "", "override 1Password vault name")
	item := fs.String("item", "", "override 1Password item title")
	profile := fs.String("profile", "", "optional secrets profile prefix (e.g. work, personal)")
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
	target := strings.TrimSpace(pos[0])
	if strings.TrimSpace(*stateDir) == "" {
		return cmdPluginInstallRemote(
			target,
			*domainFlag,
			*appURLFlag,
			*vault,
			*item,
			*profile,
			*doSetup,
			*setupAWS,
			*noService,
			!*nonInteractive,
			overrides,
			cio,
		)
	}
	sd := resolvePluginStateDir(*stateDir)

	inst, relState, err := installPluginTarget(sd, target, *domainFlag, *appURLFlag)
	if err != nil {
		return err
	}
	printPluginInstallSummary(cio, inst, relState)
	inst = postInstallBuiltinPlugin(sd, inst, *noService, cio)

	if *doSetup || *setupAWS {
		if err := runPluginOnboard(sd, inst, *vault, *item, *profile, *setupAWS, false, !*nonInteractive, overrides, cio); err != nil {
			return err
		}
		if refreshed, rErr := plugins.LoadOne(sd, inst.Manifest.Name); rErr == nil {
			inst = refreshed
		}
	}
	if !*noService {
		if err := installOrRestartPluginAgent(sd, inst); err != nil {
			return fmt.Errorf("install LaunchAgent: %w", err)
		}
	}
	return nil
}

func cmdPluginInstallRemote(
	target, domain, appURL, vault, item, profile string,
	doSetup, setupAWS, noService, interactive bool,
	overrides map[string]string,
	cio *IO,
) error {
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	deferService := noService || doSetup || setupAWS
	var resp struct {
		Plugin  plugins.InstalledPlugin `json:"plugin"`
		Release plugins.ReleaseState    `json:"release"`
	}

	_, _, isBuiltin := plugins.ParseBuiltinRef(target)
	_, _, isGH := plugins.ParseSourceRef(target)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	if isBuiltin || isGH {
		err = client.CallContext(ctx, api, http.MethodPost, "/v1/plugins/install", map[string]any{
			"target":     target,
			"domain":     strings.TrimSpace(domain),
			"app_url":    appURL,
			"no_service": deferService,
		}, 3*time.Minute, nil, &resp)
	} else {
		bundle, _, bErr := plugins.PackLocalBundle(target)
		if bErr != nil {
			return bErr
		}
		path := "/v1/plugins/install"
		if deferService {
			path += "?no_service=1"
		}
		err = client.CallRawContext(ctx, api, http.MethodPost, path, "application/gzip", bytes.NewReader(bundle), 3*time.Minute, nil, &resp)
	}
	if err != nil {
		return err
	}

	printPluginInstallSummary(cio, resp.Plugin, resp.Release)
	if resp.Plugin.Manifest.Name == plugins.PocketIDPluginName && resp.Plugin.Manifest.Service != nil {
		if resolvedAppURL := resp.Plugin.Manifest.Service.Env["APP_URL"]; strings.HasPrefix(resolvedAppURL, "https://") {
			cio.printf("  setup URL:      %s/setup\n", resolvedAppURL)
		}
	}

	if doSetup || setupAWS {
		return runRemotePluginSetup(api, resp.Plugin.Manifest.Name, vault, item, profile, setupAWS, false, interactive, !noService, overrides, cio)
	}
	return nil
}

func runPluginOnboard(
	stateDir string,
	inst plugins.InstalledPlugin,
	vault, item, profile string,
	setupAWS, forceRotate, interactive bool,
	overrides map[string]string,
	cio *IO,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if inst.Manifest.Secrets != nil || len(inst.Manifest.Prerequisites) == 0 {
		sum, err := plugins.OnboardSecrets(ctx, stateDir, inst, plugins.OnboardOpts{
			Vault:       vault,
			Item:        item,
			Profile:     profile,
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
		profNote := ""
		if sum.Profile != "" {
			profNote = " profile=" + sum.Profile
		}
		cio.info(fmt.Sprintf("onboarded op://%s/%s%s (written=%d preserved=%d generated=%d aws=%d)",
			sum.Vault, sum.Item, profNote, len(sum.WrittenFields), len(sum.PreservedFields), len(sum.GeneratedFields), len(sum.AWSFields)))
		if inst.Dir != "" && (strings.TrimSpace(vault) != "" || strings.TrimSpace(item) != "") {
			if uErr := plugins.UpdateManifestSecretsTarget(stateDir, inst.Manifest.Name, vault, item); uErr != nil {
				return fmt.Errorf("persist secrets target override: %w", uErr)
			}
		}
		if inst.Dir != "" && sum.Profile != "" {
			if pErr := plugins.AddManifestSecretsProfiles(stateDir, inst.Manifest.Name, sum.Profile); pErr != nil {
				return fmt.Errorf("persist secrets profile: %w", pErr)
			}
		}
	}

	if len(inst.Manifest.Prerequisites) > 0 {
		prereqs, pErr := plugins.SetupPrerequisites(ctx, inst, plugins.PrereqSetupOpts{
			Interactive: interactive,
			In:          cio.Stdin,
			Out:         cio.Stdout,
		})
		if pErr != nil {
			return pErr
		}
		printPrerequisiteResults(cio, inst.Manifest.Name, prereqs)
	}
	return nil
}

func printPrerequisiteResults(cio *IO, pluginName string, prereqs []plugins.PrerequisiteResult) {
	for _, pr := range prereqs {
		switch pr.Status {
		case plugins.PrereqStatusOK:
			cio.printf("  OK   prereq %s (%s): %s\n", pr.ID, pr.Kind, pr.Detail)
		case plugins.PrereqStatusSkipped:
			cio.printf("  SKIP prereq %s (%s): %s\n", pr.ID, pr.Kind, pr.Detail)
		case plugins.PrereqStatusMissing:
			level := "WARN"
			if !pr.Optional {
				level = "FAIL"
			}
			cio.printf("  %s prereq %s (%s) [%s]: %s\n", level, pr.ID, pr.Kind, pluginName, pr.Detail)
			if pr.Help != "" {
				cio.printf("       hint: %s\n", pr.Help)
			}
		}
	}
}

func isLocalLoopbackAPI(api string) bool {
	u, err := url.Parse(strings.TrimSpace(api))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func cmdPluginSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin setup", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	setupAWS := fs.Bool("setup-aws", false, "provision AWS CFN/SSM/IAM credentials into 1Password")
	vault := fs.String("vault", "", "override 1Password vault name")
	item := fs.String("item", "", "override 1Password item title")
	profile := fs.String("profile", "", "optional secrets profile prefix (e.g. work, personal)")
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
	target := strings.TrimSpace(pos[0])
	if strings.TrimSpace(*stateDir) == "" {
		api, aErr := client.ResolveAPI("")
		if aErr != nil {
			return aErr
		}
		return runRemotePluginSetup(api, target, *vault, *item, *profile, *setupAWS, *forceRotate, !*nonInteractive, true, overrides, cio)
	}
	sd := resolvePluginStateDir(*stateDir)
	var inst plugins.InstalledPlugin
	if bName, _, isBuiltin := plugins.ParseBuiltinRef(target); isBuiltin {
		if existing, lErr := plugins.LoadOne(sd, bName); lErr == nil {
			inst = existing
		} else {
			mf, bErr := plugins.BuiltinManifest(bName, "latest", "")
			if bErr != nil {
				return bErr
			}
			inst = plugins.InstalledPlugin{Manifest: mf}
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
	return runPluginOnboard(sd, inst, *vault, *item, *profile, *setupAWS, *forceRotate, !*nonInteractive, overrides, cio)
}

func runRemotePluginSetup(
	api, target, vault, item, profile string,
	setupAWS, forceRotate, interactive, startService bool,
	overrides map[string]string,
	cio *IO,
) error {
	merged := make(map[string]string, len(overrides))
	maps.Copy(merged, overrides)

	callSetup := func(installPrereqs []string) (plugins.OnboardSummary, []plugins.PrerequisiteResult, error) {
		var resp struct {
			Summary       plugins.OnboardSummary       `json:"summary"`
			Prerequisites []plugins.PrerequisiteResult `json:"prerequisites"`
		}
		err := client.Call(api, http.MethodPost, "/v1/plugins/setup", map[string]any{
			"target":                target,
			"vault":                 vault,
			"item":                  item,
			"profile":               profile,
			"setup_aws":             setupAWS,
			"force_rotate":          forceRotate,
			"overrides":             merged,
			"start_service":         startService,
			"install_prerequisites": installPrereqs,
		}, 3*time.Minute, nil, &resp)
		return resp.Summary, resp.Prerequisites, err
	}

	sum, prereqs, err := callSetup(nil)
	if err != nil {
		if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.StatusCode == http.StatusUnprocessableEntity && interactive && cio.Stdin != nil {
			var missing struct {
				MissingFields []plugins.SecretFieldSpec `json:"missing_fields"`
			}
			if json.Unmarshal(apiErr.RawBody, &missing) == nil && len(missing.MissingFields) > 0 {
				prompted, pErr := plugins.PromptMissingFields(missing.MissingFields, cio.Stdin, cio.Stdout)
				if pErr != nil {
					return pErr
				}
				for k, v := range prompted {
					if strings.TrimSpace(v) != "" {
						merged[k] = v
					}
				}
				sum, prereqs, err = callSetup(nil)
			}
		}
	}
	if err != nil {
		return err
	}
	if sum.Vault != "" || sum.Item != "" {
		profNote := ""
		if sum.Profile != "" {
			profNote = " profile=" + sum.Profile
		}
		cio.info(fmt.Sprintf("onboarded op://%s/%s%s (written=%d preserved=%d generated=%d aws=%d)",
			sum.Vault, sum.Item, profNote, len(sum.WrittenFields), len(sum.PreservedFields), len(sum.GeneratedFields), len(sum.AWSFields)))
	}

	if len(prereqs) > 0 {
		return setupRemotePrerequisites(api, target, prereqs, interactive, cio, callSetup)
	}
	return nil
}

func setupRemotePrerequisites(
	api, target string,
	prereqs []plugins.PrerequisiteResult,
	interactive bool,
	cio *IO,
	callSetup func([]string) (plugins.OnboardSummary, []plugins.PrerequisiteResult, error),
) error {
	if interactive && cio.Stdin != nil && isLocalLoopbackAPI(api) {
		if localInst, lErr := plugins.LoadOne(paths.StateDir(), target); lErr == nil && len(localInst.Manifest.Prerequisites) > 0 {
			pCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			localResults, sErr := plugins.SetupPrerequisites(pCtx, localInst, plugins.PrereqSetupOpts{
				Interactive: true,
				In:          cio.Stdin,
				Out:         cio.Stdout,
			})
			cancel()
			if sErr != nil {
				return sErr
			}
			printPrerequisiteResults(cio, localInst.Manifest.Name, localResults)
			return nil
		}
	}

	if interactive && cio.Stdin != nil {
		var toInstall []string
		reader := bufio.NewReader(cio.Stdin)
		for _, pr := range prereqs {
			if pr.Status != plugins.PrereqStatusMissing || !pr.CanAutoInstall {
				continue
			}
			cio.printf("Install %s on lighthouse via Homebrew (`brew install %s`)? [Y/n]: ", pr.ID, pr.BrewFormula)
			line, _ := reader.ReadString('\n')
			ans := strings.ToLower(strings.TrimSpace(line))
			if ans == "" || ans == "y" || ans == "yes" {
				toInstall = append(toInstall, pr.ID)
			}
		}
		if len(toInstall) > 0 {
			_, updatedPrereqs, iErr := callSetup(toInstall)
			if iErr != nil {
				cio.printf("  [warn] prerequisite install on lighthouse failed: %v\n", iErr)
			} else {
				prereqs = updatedPrereqs
			}
		}
	}
	printPrerequisiteResults(cio, target, prereqs)
	for _, pr := range prereqs {
		if pr.Status == plugins.PrereqStatusMissing && (pr.Kind == plugins.PrereqKindMacOSFullDiskAccess || pr.Kind == plugins.PrereqKindMacOSAutomation) {
			cio.printf("  Note: run `fleet plugin setup %s` directly on the lighthouse macOS GUI session to configure macOS permissions interactively.\n", target)
			break
		}
	}
	return nil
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

func fetchRemotePluginDoctor(target string) ([]server.PluginDoctorEntry, error) {
	api, err := client.ResolveAPI("")
	if err != nil {
		return nil, err
	}
	path := "/v1/plugins/doctor"
	if target != "" {
		path += "?name=" + url.QueryEscape(target)
	}
	var resp struct {
		Healthy bool                       `json:"healthy"`
		Plugins []server.PluginDoctorEntry `json:"plugins"`
	}
	if err := client.Call(api, http.MethodGet, path, nil, 30*time.Second, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Plugins, nil
}

func runLocalPluginDoctor(stateDir, target string) ([]server.PluginDoctorEntry, error) {
	list, err := plugins.LoadAll(resolvePluginStateDir(stateDir))
	if err != nil {
		return nil, err
	}
	if target != "" {
		clean := strings.ToLower(target)
		var filtered []plugins.InstalledPlugin
		for _, p := range list {
			if p.Manifest.Name == clean {
				filtered = append(filtered, p)
			}
		}
		if len(filtered) == 0 {
			return nil, fmt.Errorf("plugin %q is not installed", clean)
		}
		list = filtered
	}
	entries := make([]server.PluginDoctorEntry, 0, len(list))
	for _, p := range list {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		st := plugins.CheckHealth(ctx, p, nil)
		prereqs := plugins.CheckPrerequisites(ctx, p, plugins.PrereqCheckOpts{Passive: true})
		cancel()
		relSt, _ := plugins.LoadReleaseState(p.Dir)
		healthy := st.Healthy
		errMsg := st.Error
		for _, pr := range prereqs {
			if pr.Status == plugins.PrereqStatusMissing && !pr.Optional {
				healthy = false
				if errMsg == "" {
					errMsg = fmt.Sprintf("missing prerequisite %s: %s", pr.ID, pr.Detail)
				}
			}
		}
		entries = append(entries, server.PluginDoctorEntry{
			Name:          st.Name,
			Subdomain:     st.Subdomain,
			HealthURL:     st.HealthURL,
			StatusCode:    st.StatusCode,
			Healthy:       healthy,
			Error:         errMsg,
			ReleaseTag:    relSt.Tag,
			Prerequisites: prereqs,
		})
	}
	return entries, nil
}

func printPluginDoctorEntries(cio *IO, entries []server.PluginDoctorEntry, jsonOut bool) error {
	if jsonOut {
		if entries == nil {
			entries = []server.PluginDoctorEntry{}
		}
		if err := writeJSONOut(cio.Stdout, entries); err != nil {
			return err
		}
		for _, e := range entries {
			if !e.Healthy {
				return errors.New("plugin health check(s) failed")
			}
		}
		return nil
	}
	if len(entries) == 0 {
		cio.printf("no plugins installed\n")
		return nil
	}
	unhealthy := 0
	for _, st := range entries {
		tagNote := ""
		if st.ReleaseTag != "" {
			tagNote = ", release=" + st.ReleaseTag
		}
		if st.Healthy {
			cio.printf("OK   %s (%s%s)\n", st.Name, cmp.Or(st.HealthURL, "no service endpoint"), tagNote)
		} else {
			unhealthy++
			cio.printf("FAIL %s (%s%s): %s\n", st.Name, st.HealthURL, tagNote, st.Error)
		}
		for _, pr := range st.Prerequisites {
			if pr.Status == plugins.PrereqStatusMissing {
				level := "WARN"
				if !pr.Optional {
					level = "FAIL"
				}
				cio.printf("  %s prereq [%s]: %s\n", level, pr.ID, pr.Detail)
			}
		}
	}
	if unhealthy > 0 {
		return fmt.Errorf("%d plugin health check(s) failed", unhealthy)
	}
	return nil
}

func cmdPluginDoctor(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin doctor", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("usage: fleet plugin doctor [--state-dir DIR] [--json] [name]")
	}
	target := ""
	if len(pos) == 1 {
		target = strings.TrimSpace(pos[0])
	}
	var entries []server.PluginDoctorEntry
	if strings.TrimSpace(*stateDir) == "" {
		entries, err = fetchRemotePluginDoctor(target)
	} else {
		entries, err = runLocalPluginDoctor(*stateDir, target)
	}
	if err != nil {
		return err
	}
	return printPluginDoctorEntries(cio, entries, *jsonOut)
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
	if (runtime.GOOS == "darwin" || runtime.GOOS == "linux") && !system.IsRoot() && filepath.Clean(sd) == filepath.Clean(paths.StateDir()) {
		_ = system.UninstallUserAgent(paths.PluginLabelFor(name))
	}
	if err := plugins.Remove(sd, name); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("removed plugin %s", name))
	return nil
}

func cmdPluginRuntime(args []string, _ *IO) error {
	if len(args) == 0 {
		return errors.New("usage: fleet plugin-runtime <name>")
	}
	name := strings.ToLower(strings.TrimSpace(args[0]))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch name {
	case plugins.SlackerPluginName:
		return slackerplugin.Run(ctx)
	default:
		return fmt.Errorf("unknown built-in plugin runtime %q", args[0])
	}
}
