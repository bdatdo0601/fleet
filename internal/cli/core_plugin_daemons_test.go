package cli

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func TestReconcileCorePluginDaemonsMigratesAndHandlesRequests(t *testing.T) {
	stateDir := t.TempDir()
	pocketInst := plugins.InstalledPlugin{
		Dir:      filepath.Join(stateDir, "plugins", plugins.PocketIDPluginName),
		Manifest: plugins.BuiltinPocketIDManifest("v3.5.0", "https://auth.fleet.example.com"),
	}
	obsInst := plugins.InstalledPlugin{
		Dir:      filepath.Join(stateDir, "plugins", plugins.ObservabilityPluginName),
		Manifest: plugins.BuiltinObservabilityManifest("v1.159.0"),
	}

	installedDaemons := map[string]bool{}
	loadedDaemons := map[string]bool{}
	legacyAgents := map[string]bool{
		paths.PluginLabelFor(plugins.PocketIDPluginName):      true,
		paths.PluginLabelFor(plugins.ObservabilityPluginName): true,
	}
	var actions []string

	deps := corePluginDaemonDeps{
		isRoot:  func() bool { return true },
		binPath: "/usr/local/libexec/fleet/fleet",
		loadPlugin: func(_ string, name string) (plugins.InstalledPlugin, error) {
			switch name {
			case plugins.PocketIDPluginName:
				return pocketInst, nil
			case plugins.ObservabilityPluginName:
				return obsInst, nil
			default:
				return plugins.InstalledPlugin{}, errors.New("not installed")
			}
		},
		daemonInstalled: func(label string) bool { return installedDaemons[label] },
		daemonLoaded:    func(label string) bool { return loadedDaemons[label] },
		installPluginDaemon: func(_, _, _, name, _ string) error {
			label := paths.PluginLabelFor(name)
			actions = append(actions, "install-daemon:"+name)
			installedDaemons[label] = true
			loadedDaemons[label] = true
			return nil
		},
		restartService: func(label string) error {
			actions = append(actions, "restart-daemon:"+label)
			return nil
		},
		restartStaleDaemons: func(_ string, labels ...string) ([]string, error) {
			actions = append(actions, "check-stale:"+labels[0])
			return nil, nil
		},
		uninstallDaemon: func(label string) error {
			actions = append(actions, "uninstall-daemon:"+label)
			delete(installedDaemons, label)
			delete(loadedDaemons, label)
			return nil
		},
		uninstallUserAgentOwner: func(_, label string) (bool, error) {
			if legacyAgents[label] {
				actions = append(actions, "uninstall-agent:"+label)
				delete(legacyAgents, label)
				return true, nil
			}
			return false, nil
		},
		ownerIDs: func(string) (*int, *int) { return nil, nil },
	}

	node := client.NodeConfig{Owner: "alice", StateDir: stateDir}
	var out bytes.Buffer

	// 1. First pass migrates both legacy LaunchAgents BEFORE installing LaunchDaemons.
	reconcileCorePluginDaemonsWithDeps(&IO{Stdout: &out, Stderr: &out}, "ts", node, deps)
	wantFirst := []string{
		"uninstall-agent:" + paths.PluginLabelFor(plugins.PocketIDPluginName),
		"install-daemon:" + plugins.PocketIDPluginName,
		"uninstall-agent:" + paths.PluginLabelFor(plugins.ObservabilityPluginName),
		"install-daemon:" + plugins.ObservabilityPluginName,
	}
	if !slices.Equal(actions, wantFirst) {
		t.Fatalf("migration actions = %v, want %v", actions, wantFirst)
	}

	// 2. Second pass is steady-state (only checks stale fleet runtime binary for observability).
	actions = nil
	reconcileCorePluginDaemonsWithDeps(&IO{Stdout: &out, Stderr: &out}, "ts", node, deps)
	wantSteady := []string{"check-stale:" + paths.PluginLabelFor(plugins.ObservabilityPluginName)}
	if !slices.Equal(actions, wantSteady) {
		t.Fatalf("steady actions = %v, want %v", actions, wantSteady)
	}

	// 3. Pending restart request for pocket-id restarts the LaunchDaemon and records status.
	req, err := core.RequestPluginDaemonSync(stateDir, plugins.PocketIDPluginName, core.PluginDaemonActionRestart, "manual")
	if err != nil {
		t.Fatal(err)
	}
	actions = nil
	reconcileCorePluginDaemonsWithDeps(&IO{Stdout: &out, Stderr: &out}, "ts", node, deps)
	wantRestart := []string{
		"restart-daemon:" + paths.PluginLabelFor(plugins.PocketIDPluginName),
		"check-stale:" + paths.PluginLabelFor(plugins.ObservabilityPluginName),
	}
	if !slices.Equal(actions, wantRestart) {
		t.Fatalf("restart actions = %v, want %v", actions, wantRestart)
	}
	if pending, pErr := core.PendingPluginDaemonRequest(stateDir); pErr != nil || pending != nil {
		t.Fatalf("expected restart request %s marked handled, got pending=%+v err=%v", req.ID, pending, pErr)
	}

	// 4. Pending uninstall request for observability uninstalls LaunchDaemon even before manifest removal.
	unReq, err := core.RequestPluginDaemonSync(stateDir, plugins.ObservabilityPluginName, core.PluginDaemonActionUninstall, "remove")
	if err != nil {
		t.Fatal(err)
	}
	actions = nil
	reconcileCorePluginDaemonsWithDeps(&IO{Stdout: &out, Stderr: &out}, "ts", node, deps)
	wantUninstall := []string{
		"uninstall-daemon:" + paths.PluginLabelFor(plugins.ObservabilityPluginName),
	}
	if !slices.Equal(actions, wantUninstall) {
		t.Fatalf("uninstall actions = %v, want %v", actions, wantUninstall)
	}
	if pending, pErr := core.PendingPluginDaemonRequest(stateDir); pErr != nil || pending != nil {
		t.Fatalf("expected uninstall request %s marked handled, got pending=%+v err=%v", unReq.ID, pending, pErr)
	}
}
