// Package paths defines fleet locations and constants, reading environment overrides on each call.
package paths

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	MeshCIDR     = "10.213.0.0/16"
	MeshPrefix   = 16
	LighthouseIP = "10.213.0.1"

	MobileCertHours           = 8760  // phones/tablets: 1 year, re-sign with `fleet set`
	CAHours                   = 43800 // 5 years
	AgentActiveSeconds        = 900
	AgentIdleActiveSeconds    = 3600
	AgentWaitingActiveSeconds = 3600
	AgentOnlineActiveSeconds  = 14400
	AgentRetentionSeconds     = 172800

	LabelPrefix        = "io.github.bdatdo0601.fleet"
	ServeLabel         = LabelPrefix + ".serve"
	SyncLabel          = LabelPrefix + ".sync"
	DDNSLabel          = LabelPrefix + ".ddns"
	SlackerLabel       = LabelPrefix + ".slacker"
	SlackerWorkerLabel = LabelPrefix + ".slacker-worker"
	NodeLabel          = LabelPrefix + ".node"
	AgentWorkerLabel   = LabelPrefix + ".agent-worker"
	AgentRelayLabel    = LabelPrefix + ".agent-relay"
	ObsidianSyncLabel  = LabelPrefix + ".obsidian-sync"
	SandboxAgentLabel  = LabelPrefix + ".sandbox-agent"
	EdgeLabel          = LabelPrefix + ".edge"
	ProxyLabel         = LabelPrefix + ".proxy"
	NebulaLabel        = LabelPrefix + ".nebula"

	SyncIntervalSeconds = 300

	ResolverDir = "/etc/resolver"

	DefaultInstalledBinary = "/usr/local/libexec/fleet/fleet"
	// DefaultReleaseDir holds the verified release (manifest, signature, artifacts) the lighthouse serves.
	DefaultReleaseDir = "/usr/local/libexec/fleet/release"
	// DefaultNebulaEtc is the root-owned directory holding Nebula config, PKI, and fleet.json.
	DefaultNebulaEtc = "/etc/fleet/nebula"
	// NebulaLogPath is where the fleet-managed Nebula LaunchDaemon writes its log.
	NebulaLogPath = "/var/log/fleet-nebula.log"
	// SyncLogPath is where the root `fleet sync` LaunchDaemon writes its log.
	SyncLogPath = "/var/log/fleet-sync.log"
	// EdgeLogPath is where the root `fleet edge` LaunchDaemon writes its log.
	EdgeLogPath         = "/var/log/fleet-edge.log"
	DefaultBrewSymlink  = "/opt/homebrew/bin/fleet"
	DefaultLocalSymlink = "/usr/local/bin/fleet"
	StandardPathEnv     = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	// RootPathEnv is the only PATH a root fleet process uses. Every directory is root-owned and
	// SIP-protected, so a user-writable directory (e.g. /opt/homebrew/bin) can never supply a binary root runs.
	RootPathEnv = "/usr/bin:/bin:/usr/sbin:/sbin"
)

var (
	Groups      = []string{"admin", "managed"}
	Profiles    = []string{"personal", "work"}
	Harnesses   = []string{"claude", "codex", "antigravity"}
	NamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

func envPort(key string, def int) int {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= 65535 {
			return n
		}
	}
	return def
}

// APIPort returns the HTTP API port (FLEET_API_PORT or 7443).
// MeshAPIURL returns the only lighthouse API URL a joined Mac may use: the lighthouse mesh IP.
func MeshAPIURL() string {
	return fmt.Sprintf("http://%s:%d", LighthouseIP, APIPort())
}

func APIPort() int {
	return envPort("FLEET_API_PORT", 7443)
}

// HTTPSPort returns the HTTPS edge proxy port (FLEET_HTTPS_PORT or 443).
func HTTPSPort() int {
	return envPort("FLEET_HTTPS_PORT", 443)
}

// DNSPort returns the private mesh DNS port (FLEET_DNS_PORT or 53).
func DNSPort() int {
	return envPort("FLEET_DNS_PORT", 53)
}

// TLSDir returns the directory storing ACME account and TLS certificate files.
func TLSDir(stateDir string) string {
	return filepath.Join(stateDir, "tls")
}

// EdgeTokenPath returns the shared secret file authenticating loopback edge proxy requests.
func EdgeTokenPath(stateDir string) string {
	return filepath.Join(stateDir, "edge.token")
}

// ProxyConfigPath returns the lighthouse outbound WireGuard proxy configuration file path.
func ProxyConfigPath(stateDir string) string {
	return filepath.Join(stateDir, "proxy.json")
}

// SandboxSocketPath returns the Unix domain socket path for the gui/<uid> sandbox LaunchAgent bridge.
func SandboxSocketPath(stateDir string) string {
	return filepath.Join(stateDir, "sandbox.sock")
}

func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	return os.Getenv("HOME")
}

// HomeForUser returns the home directory for the given username, or empty string if unknown.
func HomeForUser(username string) string {
	if username == "" {
		return ""
	}
	u, err := user.Lookup(username)
	if err != nil {
		return ""
	}
	return u.HomeDir
}

// StateDir returns the lighthouse-only state directory (~/.fleet or FLEET_STATE_DIR).
func StateDir() string {
	if v := os.Getenv("FLEET_STATE_DIR"); v != "" {
		return v
	}
	return filepath.Join(homeDir(), ".fleet")
}

// StateDirForOwner returns FLEET_STATE_DIR if set, otherwise <owner_home>/.fleet (falling back to StateDir).
func StateDirForOwner(owner string) string {
	if v := os.Getenv("FLEET_STATE_DIR"); v != "" {
		return v
	}
	if h := HomeForUser(owner); h != "" {
		return filepath.Join(h, ".fleet")
	}
	return StateDir()
}

// CacheDir returns the per-user fleet cache directory (~/.fleet-cache or FLEET_CACHE_DIR).
func CacheDir() string {
	if v := os.Getenv("FLEET_CACHE_DIR"); v != "" {
		return v
	}
	return filepath.Join(homeDir(), ".fleet-cache")
}

// CacheDirForOwner returns FLEET_CACHE_DIR if set, otherwise <owner_home>/.fleet-cache (falling back to CacheDir).
func CacheDirForOwner(owner string) string {
	if v := os.Getenv("FLEET_CACHE_DIR"); v != "" {
		return v
	}
	if h := HomeForUser(owner); h != "" {
		return filepath.Join(h, ".fleet-cache")
	}
	return CacheDir()
}

// NebulaEtc returns the root-owned directory the fleet nebula service loads config and PKI from.
func NebulaEtc() string {
	if v := os.Getenv("FLEET_NEBULA_ETC"); v != "" {
		return v
	}
	return DefaultNebulaEtc
}

// ReleaseDir returns the root-owned directory holding the verified release the lighthouse serves.
func ReleaseDir() string {
	if v := os.Getenv("FLEET_RELEASE_DIR"); v != "" {
		return v
	}
	return DefaultReleaseDir
}

// InstalledNebulaPath returns the root-owned nebula binary run by the fleet nebula LaunchDaemon.
func InstalledNebulaPath() string {
	return filepath.Join(filepath.Dir(InstalledBinaryPath()), "nebula")
}

// InstalledNebulaCertPath returns the root-owned nebula-cert binary installed beside nebula.
func InstalledNebulaCertPath() string {
	return filepath.Join(filepath.Dir(InstalledBinaryPath()), "nebula-cert")
}

// NodeFile returns the per-machine fleet identity file path.
func NodeFile() string {
	return filepath.Join(NebulaEtc(), "fleet.json")
}

// PendingDir returns the directory holding keys generated by `fleet join` while waiting for approval.
func PendingDir() string {
	if v := os.Getenv("FLEET_PENDING_DIR"); v != "" {
		return v
	}
	return filepath.Join(homeDir(), ".fleet-join")
}

// InstalledBinaryPath returns the root-owned installed Go binary location.
func InstalledBinaryPath() string {
	if v := os.Getenv("FLEET_INSTALL_BIN"); v != "" {
		return v
	}
	return DefaultInstalledBinary
}

// SymlinkPath returns the PATH symlink pointing to InstalledBinaryPath.
func SymlinkPath() string {
	if v := os.Getenv("FLEET_BIN_SYMLINK"); v != "" {
		return v
	}
	if info, err := os.Stat(filepath.Dir(DefaultBrewSymlink)); err == nil && info.IsDir() {
		return DefaultBrewSymlink
	}
	return DefaultLocalSymlink
}

// LauncherPath returns the executable path to write into agent MCP and hook configs.
// Prefers /opt/homebrew/bin/fleet when present to preserve existing Codex hook trust hashes.
func LauncherPath() string {
	if v := os.Getenv("FLEET_BIN"); v != "" {
		return v
	}
	if _, err := os.Stat(DefaultBrewSymlink); err == nil {
		return DefaultBrewSymlink
	}
	sym := SymlinkPath()
	if _, err := os.Stat(sym); err == nil {
		return sym
	}
	inst := InstalledBinaryPath()
	if _, err := os.Stat(inst); err == nil {
		return inst
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		return exe
	}
	return DefaultBrewSymlink
}

// ValidHarness reports whether name is a supported agent harness.
func ValidHarness(name string) bool {
	return slices.Contains(Harnesses, name)
}

// ValidGroup reports whether group is a supported device group.
func ValidGroup(group string) bool {
	return slices.Contains(Groups, group)
}

// ValidProfile reports whether profile is a supported device trust profile ("personal" or "work").
func ValidProfile(profile string) bool {
	return slices.Contains(Profiles, profile)
}

// LocalStateRoot returns XDG_STATE_HOME if set, otherwise ~/.local/state.
func LocalStateRoot() string {
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return v
	}
	return filepath.Join(homeDir(), ".local", "state")
}

// SessionStateDir returns the per-harness session state directory under LocalStateRoot.
func SessionStateDir(harness string) string {
	return filepath.Join(LocalStateRoot(), "fleet-session", harness)
}

// SlackerLocalStateDir returns the legacy local worker state directory under LocalStateRoot.
func SlackerLocalStateDir() string {
	return filepath.Join(LocalStateRoot(), "fleet-slacker")
}

// AgentWorkerLocalStateDir returns the legacy local agent worker state directory under LocalStateRoot.
func AgentWorkerLocalStateDir() string {
	return filepath.Join(LocalStateRoot(), "fleet-worker")
}

// NodeLocalStateDir returns the local fleet node daemon state directory under LocalStateRoot.
func NodeLocalStateDir() string {
	return filepath.Join(LocalStateRoot(), "fleet-node")
}

// NodeSocketPath returns the local Unix domain socket path for `fleet node` hook & control RPCs.
func NodeSocketPath() string {
	if v := os.Getenv("FLEET_NODE_SOCK"); v != "" {
		return v
	}
	return filepath.Join(CacheDir(), "node.sock")
}

// AgentRelayStateDir returns the local agent relay state directory under LocalStateRoot.
func AgentRelayStateDir() string {
	return filepath.Join(LocalStateRoot(), "fleet-relay")
}

// ObsidianSyncLabelFor returns the LaunchAgent label for the primary ("agent") or a named extra vault.
func ObsidianSyncLabelFor(name string) string {
	clean := strings.ToLower(strings.TrimSpace(name))
	if clean == "" || clean == "agent" {
		return ObsidianSyncLabel
	}
	return ObsidianSyncLabel + "." + clean
}
