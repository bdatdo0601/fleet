package cli

import (
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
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
		if restarted, rErr := system.RestartStaleUserAgent(owner, label, binPath); rErr != nil {
			cio.printf("%s plugin %s restart warning: %v\n", stamp, inst.Manifest.Name, rErr)
		} else if restarted {
			cio.printf("%s restarted %s (binary updated)\n", stamp, label)
		}
	}
}
