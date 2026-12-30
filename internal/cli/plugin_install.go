package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/slackerplugin"
	"github.com/bdatdo0601/fleet/internal/system"
)

func shouldManagePluginUserAgent(stateDir string, inst plugins.InstalledPlugin) bool {
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux") || system.IsRoot() {
		return false
	}
	if filepath.Clean(stateDir) != filepath.Clean(paths.StateDir()) {
		return false
	}
	return inst.Manifest.Service != nil && len(inst.Manifest.Service.Command) > 0
}

func shouldUseCorePluginDaemonCLI(name string) bool {
	if !plugins.IsCoreBootPlugin(name) {
		return false
	}
	return system.IsRoot() || system.DaemonInstalled(paths.PluginLabelFor(name)) || system.DaemonInstalled(paths.SyncLabel)
}

func requestCorePluginDaemonCLI(stateDir, name, action string) error {
	req, err := core.RequestPluginDaemonSync(stateDir, name, action, "cli_"+action)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st, err := core.WaitForPluginDaemonStatus(ctx, stateDir, req.ID, 20*time.Second)
	if err != nil {
		return err
	}
	if st != nil && !st.OK {
		return fmt.Errorf("core plugin daemon %s failed for %s: %s", action, name, cmp.Or(st.Error, "unknown error"))
	}
	return nil
}

func installOrRestartPluginAgent(stateDir string, inst plugins.InstalledPlugin) error {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil
	}
	if inst.Manifest.Service == nil || len(inst.Manifest.Service.Command) == 0 {
		return nil
	}
	if shouldUseCorePluginDaemonCLI(inst.Manifest.Name) {
		if system.IsRoot() {
			owner := ""
			if node, nErr := client.LoadNode(); nErr == nil {
				owner = node.Owner
			}
			label := paths.PluginLabelFor(inst.Manifest.Name)
			_, _ = system.UninstallUserAgentForOwner(owner, label)
			return system.InstallPluginDaemon(paths.InstalledBinaryPath(), owner, stateDir, inst.Manifest.Name, inst.Dir)
		}
		if filepath.Clean(stateDir) == filepath.Clean(paths.StateDir()) {
			return requestCorePluginDaemonCLI(stateDir, inst.Manifest.Name, core.PluginDaemonActionReconcile)
		}
	}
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
	if shouldUseCorePluginDaemonCLI(inst.Manifest.Name) {
		if system.IsRoot() {
			label := paths.PluginLabelFor(inst.Manifest.Name)
			if system.LaunchdLoaded(label) {
				return system.StartDaemon(label)
			}
			return installOrRestartPluginAgent(stateDir, inst)
		}
		if filepath.Clean(stateDir) == filepath.Clean(paths.StateDir()) {
			return requestCorePluginDaemonCLI(stateDir, inst.Manifest.Name, core.PluginDaemonActionRestart)
		}
	}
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
