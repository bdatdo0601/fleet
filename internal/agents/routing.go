package agents

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// Routing strategy constants for multi-device agent spawns.
const (
	StrategyLeastAgents = "least_agents"
	StrategyRoundRobin  = "round_robin"

	// DefaultWorkspaceRoot is the base directory used for dedicated per-session folders
	// when a non-lighthouse spawn omits repo_path.
	DefaultWorkspaceRoot = "~/workspace"
)

// DefaultSpawnRepoPath returns the dedicated default folder under ~/workspace for sessionName.
func DefaultSpawnRepoPath(sessionName string) string {
	name := strings.TrimSpace(sessionName)
	if name == "" {
		return DefaultWorkspaceRoot
	}
	return path.Join(DefaultWorkspaceRoot, name)
}

// DeviceWorkspace stores per-machine agent spawn defaults such as its workspace root directory.
type DeviceWorkspace struct {
	WorkspaceDir string `json:"workspace_dir,omitempty"`
}

// RoutingConfig persists per-device workspace roots and default spawn pool settings in ~/.fleet/agents.json.
type RoutingConfig struct {
	Devices         map[string]DeviceWorkspace `json:"devices"`
	DefaultDevices  []string                   `json:"default_devices"`
	DefaultStrategy string                     `json:"default_strategy"`
	DefaultPolicy   string                     `json:"default_policy"`
	UpdatedAt       string                     `json:"updated_at,omitempty"`
}

// RoutingConfigUpdate describes partial updates accepted by POST /v1/agents/config.
type RoutingConfigUpdate struct {
	Devices         map[string]DeviceWorkspace `json:"devices"`
	DefaultDevices  *[]string                  `json:"default_devices"`
	DefaultStrategy *string                    `json:"default_strategy"`
	DefaultPolicy   *string                    `json:"default_policy"`
}

// NormalizeStrategy validates and normalizes a multi-device routing strategy.
func NormalizeStrategy(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case "least_agents", "least-agents", "least":
		return StrategyLeastAgents, nil
	case "round_robin", "round-robin", "rr":
		return StrategyRoundRobin, nil
	default:
		return "", newAgentErr(fmt.Sprintf("invalid routing strategy %q (expected least_agents or round_robin)", raw), 400)
	}
}

// NormalizePolicy validates and normalizes a session permission policy ("auto", "bypass", or "safe").
func NormalizePolicy(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "":
		return "", nil
	case "auto", "bypass", "safe":
		return p, nil
	default:
		return "", newAgentErr(fmt.Sprintf("invalid policy %q (expected auto, bypass, or safe)", raw), 400)
	}
}

// NormalizeDeviceList trims and deduplicates a device name list while preserving order.
func NormalizeDeviceList(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		d := strings.TrimSpace(item)
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeTildePath(raw, field string) (string, error) {
	if raw == "~" {
		return "~", nil
	}
	rest := path.Clean(strings.TrimSuffix(raw[2:], "/"))
	if rest == "." {
		return "~", nil
	}
	if rest == ".." || strings.HasPrefix(rest, "../") {
		return "", newAgentErr(fmt.Sprintf("%s %q cannot escape home directory", field, raw), 400)
	}
	return "~/" + rest, nil
}

// NormalizeWorkspaceDir validates and normalizes a device workspace directory path.
func NormalizeWorkspaceDir(raw string) (string, error) {
	ws := strings.TrimSpace(raw)
	if ws == "" {
		return "", nil
	}
	if ws == "~" || strings.HasPrefix(ws, "~/") {
		return normalizeTildePath(ws, "workspace_dir")
	}
	if !strings.HasPrefix(ws, "/") {
		return "", newAgentErr(fmt.Sprintf("workspace_dir %q must be an absolute or ~/ path", ws), 400)
	}
	return path.Clean(ws), nil
}

func normalizeRoutingConfig(cfg *RoutingConfig) {
	if cfg.Devices == nil {
		cfg.Devices = map[string]DeviceWorkspace{}
	}
	for dev, dc := range cfg.Devices {
		if norm, err := NormalizeWorkspaceDir(dc.WorkspaceDir); err == nil {
			dc.WorkspaceDir = norm
		}
		if dc.WorkspaceDir == "" {
			delete(cfg.Devices, dev)
		} else {
			cfg.Devices[dev] = dc
		}
	}
	cfg.DefaultDevices = NormalizeDeviceList(cfg.DefaultDevices)
	if cfg.DefaultDevices == nil {
		cfg.DefaultDevices = []string{}
	}
	if strat, err := NormalizeStrategy(cfg.DefaultStrategy); err == nil {
		cfg.DefaultStrategy = strat
	}
	if pol, err := NormalizePolicy(cfg.DefaultPolicy); err == nil {
		cfg.DefaultPolicy = pol
	}
	cfg.DefaultStrategy = cmp.Or(cfg.DefaultStrategy, StrategyLeastAgents)
	cfg.DefaultPolicy = cmp.Or(cfg.DefaultPolicy, "auto")
}

// LoadRoutingConfig reads ~/.fleet/agents.json, returning initialized defaults if absent.
func LoadRoutingConfig(cfgPath string) (RoutingConfig, error) {
	cfg := RoutingConfig{
		Devices:         map[string]DeviceWorkspace{},
		DefaultDevices:  []string{},
		DefaultStrategy: StrategyLeastAgents,
		DefaultPolicy:   "auto",
	}
	if cfgPath == "" {
		return cfg, nil
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return cfg, nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("invalid agent routing config %s: %w", cfgPath, err)
	}
	normalizeRoutingConfig(&cfg)
	return cfg, nil
}

// SaveRoutingConfig atomically writes RoutingConfig with 0600 permissions.
func SaveRoutingConfig(cfgPath string, cfg RoutingConfig) error {
	next := RoutingConfig{
		Devices:         maps.Clone(cfg.Devices),
		DefaultDevices:  slices.Clone(cfg.DefaultDevices),
		DefaultStrategy: cfg.DefaultStrategy,
		DefaultPolicy:   cfg.DefaultPolicy,
		UpdatedAt:       cfg.UpdatedAt,
	}
	normalizeRoutingConfig(&next)
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	_, err = paths.WriteFileAtomic(cfgPath, append(b, '\n'), 0o600, nil, nil)
	return err
}

// ApplyRoutingUpdate merges upd onto prev, validating device names, workspace dirs, and defaults.
func ApplyRoutingUpdate(prev RoutingConfig, upd RoutingConfigUpdate, activeDevices map[string]bool) (RoutingConfig, error) {
	next := RoutingConfig{
		Devices:         maps.Clone(prev.Devices),
		DefaultDevices:  slices.Clone(prev.DefaultDevices),
		DefaultStrategy: prev.DefaultStrategy,
		DefaultPolicy:   prev.DefaultPolicy,
		UpdatedAt:       prev.UpdatedAt,
	}
	normalizeRoutingConfig(&next)

	if upd.Devices != nil {
		normalized := make(map[string]DeviceWorkspace, len(upd.Devices))
		for rawDev, dc := range upd.Devices {
			dev := strings.TrimSpace(rawDev)
			if dev == "" {
				return prev, newAgentErr("device name cannot be empty in devices map", 400)
			}
			if len(activeDevices) > 0 && !activeDevices[dev] {
				return prev, newAgentErr(fmt.Sprintf("unknown or revoked device %q in devices", dev), 400)
			}
			ws, err := NormalizeWorkspaceDir(dc.WorkspaceDir)
			if err != nil {
				return prev, err
			}
			if ws != "" {
				normalized[dev] = DeviceWorkspace{WorkspaceDir: ws}
			}
		}
		next.Devices = normalized
	}
	if upd.DefaultDevices != nil {
		devs := NormalizeDeviceList(*upd.DefaultDevices)
		if len(activeDevices) > 0 {
			for _, dev := range devs {
				if !activeDevices[dev] {
					return prev, newAgentErr(fmt.Sprintf("unknown or revoked device %q in default_devices", dev), 400)
				}
			}
		}
		if devs == nil {
			devs = []string{}
		}
		next.DefaultDevices = devs
	}
	if upd.DefaultStrategy != nil {
		strat, err := NormalizeStrategy(*upd.DefaultStrategy)
		if err != nil {
			return prev, err
		}
		next.DefaultStrategy = cmp.Or(strat, StrategyLeastAgents)
	}
	if upd.DefaultPolicy != nil {
		pol, err := NormalizePolicy(*upd.DefaultPolicy)
		if err != nil {
			return prev, err
		}
		next.DefaultPolicy = cmp.Or(pol, "auto")
	}
	next.UpdatedAt = registry.NowISO()
	return next, nil
}

// EffectiveDevices returns explicit if non-empty, otherwise DefaultDevices.
func (c RoutingConfig) EffectiveDevices(explicit []string) []string {
	if devs := NormalizeDeviceList(explicit); len(devs) > 0 {
		return devs
	}
	return NormalizeDeviceList(c.DefaultDevices)
}

// EffectiveStrategy returns explicit if non-empty, otherwise DefaultStrategy (falling back to least_agents).
func (c RoutingConfig) EffectiveStrategy(explicit string) string {
	return cmp.Or(explicit, c.DefaultStrategy, StrategyLeastAgents)
}

// EffectivePolicy returns explicit if non-empty, otherwise DefaultPolicy (falling back to auto).
func (c RoutingConfig) EffectivePolicy(explicit string) string {
	return cmp.Or(explicit, c.DefaultPolicy, "auto")
}

// ResolveRepoPath resolves repoPath on device, joining relative subpaths (or blank) onto the device's workspace_dir.
func (c RoutingConfig) ResolveRepoPath(device, repoPath string) (string, error) {
	repo := strings.TrimSpace(repoPath)
	if repo == "~" || strings.HasPrefix(repo, "~/") {
		return normalizeTildePath(repo, "repo_path")
	}
	if strings.HasPrefix(repo, "/") {
		return path.Clean(repo), nil
	}
	if strings.HasPrefix(repo, "~") {
		return "", newAgentErr(fmt.Sprintf("repo_path %q must use ~/ or an absolute/relative path", repo), 400)
	}
	ws := strings.TrimSpace(c.Devices[device].WorkspaceDir)
	if ws == "" {
		return "", newAgentErr(fmt.Sprintf("device %q has no workspace_dir configured for repo_path %q", device, repo), 400)
	}
	if repo == "" || repo == "." {
		return ws, nil
	}
	clean := filepath.Clean(repo)
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", newAgentErr(fmt.Sprintf("relative repo_path %q cannot escape workspace_dir", repo), 400)
	}
	if clean == "." {
		return ws, nil
	}
	return filepath.Join(ws, clean), nil
}

func pickNextCyclic(allDevices, candidates []string, lastDevice string) string {
	if len(candidates) == 0 {
		return ""
	}
	candSet := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		candSet[c] = true
	}
	idx := -1
	for i, d := range allDevices {
		if d == lastDevice {
			idx = i
			break
		}
	}
	for offset := 1; offset <= len(allDevices); offset++ {
		d := allDevices[(idx+offset)%len(allDevices)]
		if candSet[d] {
			return d
		}
	}
	return candidates[0]
}

func trackedPathMatchesTarget(tp TrackedPath, resolvedTarget string) bool {
	normTarget := NormalizeTrackedPath(resolvedTarget)
	if normTarget == "" {
		return false
	}
	normTracked := NormalizeTrackedPath(tp.Path)
	if normTracked == normTarget {
		return true
	}
	if tTracked, tTarget := ToTildePath(normTracked), ToTildePath(normTarget); tTracked != "" && tTarget != "" && tTracked == tTarget {
		return true
	}
	return false
}

func narrowCandidatesByTrackedPath(cfg RoutingConfig, candidates []string, repoPath string, hub *Hub) []string {
	if hub == nil || len(candidates) <= 1 || strings.TrimSpace(repoPath) == "" {
		return candidates
	}
	// Only narrow when repoPath looks like a specific repo/subpath (not "." or "~").
	trimmed := strings.TrimSpace(repoPath)
	if trimmed == "." || trimmed == "~" {
		return candidates
	}
	allPaths, err := hub.ListPaths("", "")
	if err != nil || len(allPaths) == 0 {
		return candidates
	}
	byDevice := map[string][]TrackedPath{}
	for _, tp := range allPaths {
		byDevice[tp.Device] = append(byDevice[tp.Device], tp)
	}
	var matched []string
	for _, dev := range candidates {
		resolved, rErr := cfg.ResolveRepoPath(dev, trimmed)
		if rErr != nil {
			continue
		}
		targetBase := path.Base(NormalizeTrackedPath(resolved))
		found := false
		for _, tp := range byDevice[dev] {
			if trackedPathMatchesTarget(tp, resolved) {
				found = true
				break
			}
			// Also allow explicit repo match when subpath wasn't relative to workspace_dir.
			if !strings.Contains(trimmed, "/") && targetBase != "" && strings.EqualFold(tp.Repo, targetBase) {
				found = true
				break
			}
		}
		if found {
			matched = append(matched, dev)
		}
	}
	if len(matched) > 0 && len(matched) < len(candidates) {
		return matched
	}
	return candidates
}

// SelectTargetDevice chooses the target device and resolved repo_path using online node preference,
// tracked-path affinity, least_agents (with round-robin tie-breaking) or round_robin scheduling,
// and per-device workspace_dir.
func SelectTargetDevice(
	cfg RoutingConfig,
	scope string,
	explicitDevices []string,
	explicitStrategy string,
	repoPath string,
	hub *Hub,
	onlineOverride map[string]bool,
) (device, resolvedRepo, usedScope string, err error) {
	allDevices := cfg.EffectiveDevices(explicitDevices)
	if len(allDevices) == 0 {
		return "", "", "", newAgentErr("no target devices or default_devices configured", 400)
	}

	online := onlineOverride
	if online == nil && hub != nil {
		online, _ = hub.OnlineNodes()
	}
	candidates := allDevices
	if len(online) > 0 {
		var filtered []string
		for _, d := range allDevices {
			if online[d] {
				filtered = append(filtered, d)
			}
		}
		if len(filtered) > 0 {
			candidates = filtered
		}
	}

	candidates = narrowCandidatesByTrackedPath(cfg, candidates, repoPath, hub)

	usedScope = cmp.Or(scope, "default")
	var lastDevice string
	if hub != nil {
		lastDevice, _ = hub.GetLastDevice(usedScope)
	}

	var picked string
	strategy := cfg.EffectiveStrategy(explicitStrategy)
	switch {
	case len(candidates) == 1:
		picked = candidates[0]
	case strategy == StrategyRoundRobin:
		picked = pickNextCyclic(allDevices, candidates, lastDevice)
	default:
		liveCounts := map[string]int{}
		if hub != nil {
			if sessions, sErr := hub.ListSessions("", "", "", "", false); sErr == nil {
				for _, s := range sessions {
					if s.Device != "" {
						liveCounts[s.Device]++
					}
				}
			}
		}
		minLoad := -1
		var tied []string
		for _, d := range candidates {
			load := liveCounts[d]
			if minLoad == -1 || load < minLoad {
				minLoad = load
				tied = []string{d}
			} else if load == minLoad {
				tied = append(tied, d)
			}
		}
		picked = pickNextCyclic(allDevices, tied, lastDevice)
	}

	resolvedRepo, err = cfg.ResolveRepoPath(picked, repoPath)
	if err != nil {
		return "", "", "", err
	}
	return picked, resolvedRepo, usedScope, nil
}
