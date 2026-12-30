package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/server"
	"github.com/bdatdo0601/fleet/internal/system"
)

func isFleetRuntimePlugin(inst plugins.InstalledPlugin) bool {
	if inst.Manifest.Service == nil || len(inst.Manifest.Service.Command) == 0 {
		return false
	}
	return filepath.Base(strings.TrimSpace(inst.Manifest.Service.Command[0])) == "fleet"
}

func restartStaleFleetPlugins(cio *IO, stamp, owner, stateDir string) {
	installed, err := plugins.LoadAll(stateDir)
	if err != nil {
		return
	}
	binPath := paths.InstalledBinaryPath()
	for _, inst := range installed {
		if !isFleetRuntimePlugin(inst) {
			continue
		}
		label := paths.PluginLabelFor(inst.Manifest.Name)
		if plugins.IsCoreBootPlugin(inst.Manifest.Name) && system.DaemonInstalled(label) {
			continue
		}
		if restarted, rErr := system.RestartStaleUserAgent(owner, label, binPath); rErr != nil {
			cio.printf("%s plugin %s restart warning: %v\n", stamp, inst.Manifest.Name, rErr)
		} else if restarted {
			cio.printf("%s restarted %s (binary updated)\n", stamp, label)
		}
	}
}

func warnMissingPluginPrerequisites(cio *IO, stamp, stateDir string) {
	installed, lErr := plugins.LoadAll(stateDir)
	if lErr != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	shellPath := plugins.CachedLoginShellPath()
	for _, inst := range installed {
		for _, pr := range plugins.CheckPrerequisites(ctx, inst, plugins.PrereqCheckOpts{Passive: true, ShellPath: shellPath}) {
			if pr.Status != plugins.PrereqStatusMissing {
				continue
			}
			cio.printf("%s plugin %s prerequisite warning [%s]: %s — run 'fleet plugin setup %s' to configure\n",
				stamp, inst.Manifest.Name, pr.ID, pr.Detail, inst.Manifest.Name)
		}
	}
}

func syncInstalledPluginsViaAPI(cio *IO, stamp, apiURL, stateDir string) {
	if strings.TrimSpace(apiURL) != "" {
		var resp struct {
			Results []server.PluginUpdateEntry `json:"results"`
		}
		if err := client.Call(apiURL, http.MethodPost, "/v1/plugins/update", map[string]string{}, 2*time.Minute, nil, &resp); err == nil {
			for _, r := range resp.Results {
				if r.Error != "" {
					cio.printf("%s plugin %s update warning: %s\n", stamp, r.Name, r.Error)
					continue
				}
				if r.SkippedReason != "" {
					cio.printf("%s skipped plugin %s (%s -> %s): %s\n", stamp, r.Name, cmp.Or(r.OldTag, "local"), cmp.Or(r.NewTag, "latest"), r.SkippedReason)
					continue
				}
				if !r.Updated {
					continue
				}
				cio.printf("%s updated plugin %s (%s -> %s)\n", stamp, r.Name, cmp.Or(r.OldTag, "local"), r.NewTag)
			}
			warnMissingPluginPrerequisites(cio, stamp, stateDir)
			return
		}
	}
	syncInstalledPlugins(cio, stamp, stateDir)
}

func cmdPluginCheck(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin check", flag.ContinueOnError)
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("usage: fleet plugin check [name]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	name := ""
	if len(pos) == 1 {
		name = strings.TrimSpace(pos[0])
	}
	var res struct {
		OK              bool `json:"ok"`
		Triggered       bool `json:"triggered"`
		CooldownSeconds int  `json:"cooldown_seconds"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/plugins/check", map[string]string{
		"name":   name,
		"reason": "cli_plugin_check",
	}, 10*time.Second, nil, &res); err != nil {
		return err
	}
	if res.Triggered {
		cio.printf("plugin update check triggered on lighthouse\n")
	} else {
		cio.printf("plugin update check already queued (cooldown %ds remaining)\n", res.CooldownSeconds)
	}
	return nil
}
