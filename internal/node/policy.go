package node

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

// NodePolicy mirrors the root-owned /etc/fleet/node-policy.json local enforcement policy.
type NodePolicy struct {
	Version                  int      `json:"version"`
	AllowRexTunnel           bool     `json:"allow_rex_tunnel"`
	MaxRexLeaseTTLMinutes    int      `json:"max_rex_lease_ttl_minutes"`
	MaxRexIdleTimeoutMinutes int      `json:"max_rex_idle_timeout_minutes"`
	RexSocketPath            string   `json:"rex_socket_path"`
	AllowedAuthPresets       []string `json:"allowed_auth_presets"`
	AuthPresetTTLMinutes     int      `json:"auth_preset_ttl_minutes"`
}

// DefaultNodePolicy returns the safe default local policy used when node-policy.json is absent.
func DefaultNodePolicy() NodePolicy {
	return NodePolicy{
		Version:                  1,
		AllowRexTunnel:           true,
		MaxRexLeaseTTLMinutes:    720,
		MaxRexIdleTimeoutMinutes: 60,
		AllowedAuthPresets:       []string{"gcloud", "gcloud-adc", "gh", "aws-sso"},
		AuthPresetTTLMinutes:     10,
	}
}

// LoadNodePolicy loads and validates path (defaults to paths.DefaultNodePolicyPath).
// When the file exists on Unix and is group- or world-writable, it fails closed with AllowRexTunnel=false.
func LoadNodePolicy(path string) (NodePolicy, error) {
	p := cmp.Or(strings.TrimSpace(path), paths.DefaultNodePolicyPath)
	info, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultNodePolicy(), nil
		}
		return NodePolicy{AllowRexTunnel: false}, fmt.Errorf("stat node policy %s: %w", p, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0 {
		return NodePolicy{AllowRexTunnel: false}, fmt.Errorf("node policy %s is group/world writable (mode %04o); failing closed", p, info.Mode().Perm())
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return NodePolicy{AllowRexTunnel: false}, fmt.Errorf("read node policy %s: %w", p, err)
	}
	pol := DefaultNodePolicy()
	if err := json.Unmarshal(raw, &pol); err != nil {
		return NodePolicy{AllowRexTunnel: false}, fmt.Errorf("parse node policy %s: %w", p, err)
	}
	if pol.Version <= 0 {
		pol.Version = 1
	}
	if pol.MaxRexLeaseTTLMinutes <= 0 {
		pol.MaxRexLeaseTTLMinutes = 720
	}
	if pol.MaxRexIdleTimeoutMinutes <= 0 {
		pol.MaxRexIdleTimeoutMinutes = 60
	}
	if pol.AuthPresetTTLMinutes <= 0 {
		pol.AuthPresetTTLMinutes = 10
	}
	return pol, nil
}

// ClampLease clamps requested TTL and idle timeout to this node's policy ceilings.
func (p NodePolicy) ClampLease(ttl, idle time.Duration) (clampedTTL, clampedIdle time.Duration) {
	maxTTL := time.Duration(p.MaxRexLeaseTTLMinutes) * time.Minute
	maxIdle := time.Duration(p.MaxRexIdleTimeoutMinutes) * time.Minute
	if maxTTL <= 0 {
		maxTTL = 720 * time.Minute
	}
	if maxIdle <= 0 {
		maxIdle = 60 * time.Minute
	}
	if ttl <= 0 || ttl > maxTTL {
		ttl = maxTTL
	}
	if idle <= 0 || idle > maxIdle {
		idle = maxIdle
	}
	if idle > ttl {
		idle = ttl
	}
	return ttl, idle
}

// AllowsPreset reports whether preset is explicitly permitted by local policy.
func (p NodePolicy) AllowsPreset(preset string) bool {
	target := strings.ToLower(strings.TrimSpace(preset))
	if target == "" {
		return false
	}
	return slices.ContainsFunc(p.AllowedAuthPresets, func(item string) bool {
		return strings.EqualFold(strings.TrimSpace(item), target)
	})
}

// EffectiveRexSocketPath returns the configured Rex Unix socket path or macOS default for homeDir.
func (p NodePolicy) EffectiveRexSocketPath(homeDir string) string {
	if s := strings.TrimSpace(p.RexSocketPath); s != "" {
		return s
	}
	h := strings.TrimSpace(homeDir)
	if h == "" {
		if uh, err := os.UserHomeDir(); err == nil {
			h = uh
		}
	}
	return filepath.Join(h, "Library", "Application Support", "rex", "server.sock")
}
