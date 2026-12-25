package server

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/system"
)

// CoreLayerStatus reports which Layer 1 (Fleet Core) capabilities are active.
type CoreLayerStatus struct {
	Ready               bool `json:"ready"`
	TLS                 bool `json:"tls"`
	Auth                bool `json:"auth"`
	AuthPluginInstalled bool `json:"auth_plugin_installed"`
	Observability       bool `json:"observability"`
	ToolPlane           bool `json:"toolplane"`
	Events              bool `json:"events"`
	Memory              bool `json:"memory"`
}

// AssistantLayerStatus reports whether Layer 2 (Fleet Assistant) is installed, running, and configured.
type AssistantLayerStatus struct {
	Installed  bool `json:"installed"`
	Running    bool `json:"running"`
	Enabled    bool `json:"enabled"`
	Configured bool `json:"configured"`
}

// PluginsLayerStatus summarizes installed Layer 3 domain plugins (excluding Core built-ins
// pocket-id and observability, which are reported under CoreLayerStatus).
type PluginsLayerStatus struct {
	Installed int      `json:"installed"`
	Names     []string `json:"names"`
}

// LayersSummary groups runtime readiness across Fleet's three modular setup layers.
type LayersSummary struct {
	Core      CoreLayerStatus      `json:"core"`
	Assistant AssistantLayerStatus `json:"assistant"`
	Plugins   PluginsLayerStatus   `json:"plugins"`
}

var (
	assistantDaemonInstalledFn = func() bool {
		return system.DaemonInstalled(paths.AssistantLabel)
	}
	mkdirAllForUDS = os.MkdirAll
)

func isUnprovisionedAssistantRunDirErr(socketPath string, err error) bool {
	if err == nil {
		return false
	}
	if !os.IsPermission(err) && !errors.Is(err, syscall.EROFS) {
		return false
	}
	return filepath.Clean(filepath.Dir(socketPath)) == filepath.Clean(paths.DefaultAssistantRunDir)
}

func ensureAssistantSocketDir(socketPath string, perm os.FileMode, label string, logW io.Writer) (bool, error) {
	dir := filepath.Dir(socketPath)
	if err := mkdirAllForUDS(dir, perm); err != nil {
		if isUnprovisionedAssistantRunDirErr(socketPath, err) {
			if logW == nil {
				logW = os.Stderr
			}
			_, _ = fmt.Fprintf(logW, "assistant runtime dir %s not provisioned; skipping %s (run 'fleet setup assistant' to enable Layer 2)\n", dir, label)
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func isCoreBuiltinPlugin(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case plugins.PocketIDPluginName, plugins.ObservabilityPluginName:
		return true
	default:
		return false
	}
}

func boolFromSummary(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func buildLayersSummary(fleet *core.Fleet, asstSummary map[string]any, asstRunning bool) LayersSummary {
	summary := LayersSummary{
		Core: CoreLayerStatus{
			Ready:     true,
			ToolPlane: true,
			Events:    fleet != nil && fleet.Events != nil,
			Memory:    fleet != nil && fleet.Memory != nil,
		},
		Assistant: AssistantLayerStatus{
			Running:    asstRunning,
			Enabled:    boolFromSummary(asstSummary, "enabled"),
			Configured: boolFromSummary(asstSummary, "configured"),
		},
		Plugins: PluginsLayerStatus{
			Names: []string{},
		},
	}

	if fleet != nil {
		if tlsCfg, err := fleet.TLSConfig(); err == nil && tlsCfg != nil && strings.TrimSpace(tlsCfg.Domain) != "" {
			summary.Core.TLS = true
		}
		if authCfg, err := auth.LoadConfig(fleet.Root); err == nil && authCfg.Enabled {
			summary.Core.Auth = true
		}
		if _, err := plugins.LoadOne(fleet.Root, plugins.PocketIDPluginName); err == nil {
			summary.Core.AuthPluginInstalled = true
		}
		if _, err := plugins.LoadOne(fleet.Root, plugins.ObservabilityPluginName); err == nil {
			summary.Core.Observability = true
		}
		if installed, err := plugins.LoadAll(fleet.Root); err == nil {
			names := make([]string, 0, len(installed))
			for _, p := range installed {
				if isCoreBuiltinPlugin(p.Manifest.Name) {
					continue
				}
				names = append(names, p.Manifest.Name)
			}
			sort.Strings(names)
			summary.Plugins.Names = names
			summary.Plugins.Installed = len(names)
		}
	}

	sockExists := false
	if _, err := os.Stat(paths.AssistantSocketPath(paths.AssistantRunDir())); err == nil {
		sockExists = true
	}
	summary.Assistant.Installed = asstRunning || sockExists || assistantDaemonInstalledFn()
	return summary
}
