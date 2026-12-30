package cli

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/system"
)

type corePluginDaemonDeps struct {
	isRoot                  func() bool
	binPath                 string
	loadPlugin              func(stateDir, name string) (plugins.InstalledPlugin, error)
	daemonInstalled         func(label string) bool
	daemonLoaded            func(label string) bool
	installPluginDaemon     func(binPath, username, stateDir, pluginName, workDir string) error
	restartService          func(label string) error
	restartStaleDaemons     func(binPath string, labels ...string) ([]string, error)
	uninstallDaemon         func(label string) error
	uninstallUserAgentOwner func(owner, label string) (bool, error)
	ownerIDs                func(owner string) (*int, *int)
}

func defaultCorePluginDaemonDeps() corePluginDaemonDeps {
	return corePluginDaemonDeps{
		isRoot:                  system.IsRoot,
		binPath:                 paths.InstalledBinaryPath(),
		loadPlugin:              plugins.LoadOne,
		daemonInstalled:         system.DaemonInstalled,
		daemonLoaded:            system.LaunchdLoaded,
		installPluginDaemon:     system.InstallPluginDaemon,
		restartService:          system.RestartService,
		restartStaleDaemons:     system.RestartStaleDaemons,
		uninstallDaemon:         system.UninstallDaemon,
		uninstallUserAgentOwner: system.UninstallUserAgentForOwner,
		ownerIDs:                system.OwnerIDs,
	}
}

func corePluginRequestDirs(node client.NodeConfig) []string {
	var dirs []string
	if strings.TrimSpace(node.StateDir) != "" {
		dirs = append(dirs, node.StateDir)
	}
	if strings.TrimSpace(paths.DefaultHubRunDir) != "" && paths.DefaultHubRunDir != node.StateDir {
		dirs = append(dirs, paths.DefaultHubRunDir)
	}
	return dirs
}

func findPendingPluginDaemonRequest(node client.NodeConfig) (reqDir string, req *core.PluginDaemonRequest, err error) {
	for _, dir := range corePluginRequestDirs(node) {
		r, pErr := core.PendingPluginDaemonRequest(dir)
		if pErr != nil {
			return dir, nil, pErr
		}
		if r != nil {
			return dir, r, nil
		}
	}
	return "", nil, nil
}

// reconcileCorePluginDaemons ensures Layer 1 core built-in plugins (pocket-id, observability)
// run as boot-level LaunchDaemons (migrating away from GUI-only LaunchAgents automatically)
// and processes any pending lifecycle request written by non-root `fleet serve`.
func reconcileCorePluginDaemons(cio *IO, stamp string, node client.NodeConfig) {
	reconcileCorePluginDaemonsWithDeps(cio, stamp, node, defaultCorePluginDaemonDeps())
}

func reconcileCorePluginDaemonsWithDeps(cio *IO, stamp string, node client.NodeConfig, deps corePluginDaemonDeps) {
	if !deps.isRoot() {
		return
	}
	stateDir := strings.TrimSpace(node.StateDir)
	if stateDir == "" && strings.TrimSpace(node.Owner) != "" {
		stateDir = paths.StateDirForOwner(node.Owner)
	}
	if stateDir == "" {
		return
	}

	reqDir, req, reqErr := findPendingPluginDaemonRequest(node)
	if reqErr != nil {
		cio.printf("%s core plugin daemon request warning: %v\n", stamp, reqErr)
	}

	var reqHandleErr error
	for _, name := range plugins.CoreBootPlugins {
		targeted := req != nil && req.Plugin == name
		action := ""
		if targeted {
			action = req.Action
		}
		if err := reconcileOneCorePluginDaemon(cio, stamp, node.Owner, stateDir, name, action, deps); err != nil {
			cio.printf("%s core plugin %s daemon warning: %v\n", stamp, name, err)
			if targeted {
				reqHandleErr = err
			}
		}
	}

	if req != nil && reqDir != "" {
		st := core.PluginDaemonStatus{
			HandledID: req.ID,
			HandledAt: registry.NowISO(),
			Plugin:    req.Plugin,
			Action:    req.Action,
			OK:        reqHandleErr == nil,
		}
		if reqHandleErr != nil {
			st.Error = reqHandleErr.Error()
		}
		uid, gid := deps.ownerIDs(node.Owner)
		if recErr := core.RecordPluginDaemonStatus(reqDir, st, uid, gid); recErr != nil {
			cio.printf("%s core plugin daemon status warning: %v\n", stamp, recErr)
		}
	}
}

func reconcileOneCorePluginDaemon(
	cio *IO,
	stamp, owner, stateDir, name, reqAction string,
	deps corePluginDaemonDeps,
) error {
	label := paths.PluginLabelFor(name)

	if reqAction == core.PluginDaemonActionUninstall {
		return uninstallCorePluginServices(cio, stamp, owner, name, label, deps)
	}

	inst, err := deps.loadPlugin(stateDir, name)
	if err != nil || inst.Manifest.Service == nil || len(inst.Manifest.Service.Command) == 0 {
		if deps.daemonInstalled(label) || deps.daemonLoaded(label) {
			return uninstallCorePluginServices(cio, stamp, owner, name, label, deps)
		}
		return nil
	}

	// Stop and remove any legacy per-user LaunchAgent BEFORE bootstrapping the LaunchDaemon
	// so listening ports and database locks are released cleanly.
	if removed, uErr := deps.uninstallUserAgentOwner(owner, label); uErr != nil {
		cio.printf("%s legacy plugin LaunchAgent %s cleanup warning: %v\n", stamp, label, uErr)
	} else if removed {
		cio.printf("%s migrated %s from LaunchAgent to boot LaunchDaemon\n", stamp, label)
	}

	needInstall := !deps.daemonInstalled(label) || !deps.daemonLoaded(label) || reqAction == core.PluginDaemonActionReconcile
	if needInstall {
		if err := deps.installPluginDaemon(deps.binPath, owner, stateDir, name, inst.Dir); err != nil {
			return err
		}
		cio.printf("%s ensured boot LaunchDaemon %s\n", stamp, label)
		return nil
	}

	if reqAction == core.PluginDaemonActionRestart {
		if err := deps.restartService(label); err != nil {
			return err
		}
		cio.printf("%s restarted boot LaunchDaemon %s\n", stamp, label)
		return nil
	}

	if isFleetRuntimePlugin(inst) {
		if restarted, rErr := deps.restartStaleDaemons(deps.binPath, label); rErr != nil {
			return fmt.Errorf("restart stale %s: %w", label, rErr)
		} else if len(restarted) > 0 {
			cio.printf("%s restarted %s (binary updated)\n", stamp, cmp.Or(strings.Join(restarted, ", "), label))
		}
	}
	return nil
}

func uninstallCorePluginServices(cio *IO, stamp, owner, name, label string, deps corePluginDaemonDeps) error {
	_, _ = deps.uninstallUserAgentOwner(owner, label)
	if !deps.daemonInstalled(label) && !deps.daemonLoaded(label) {
		return nil
	}
	if err := deps.uninstallDaemon(label); err != nil {
		return fmt.Errorf("uninstall %s daemon: %w", name, err)
	}
	cio.printf("%s uninstalled boot LaunchDaemon %s\n", stamp, label)
	return nil
}
