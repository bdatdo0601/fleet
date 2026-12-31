// Package paths defines fleet locations and constants, reading environment overrides on each call.
package paths

import (
	"cmp"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	MeshCIDR     = "10.213.0.0/16"
	MeshPrefix   = 16
	LighthouseIP = "10.213.0.1"

	MobileCertHours           = 8760  // phones/tablets: 1 year default until KMP auto-renewal
	MinMobileCertHours        = 720   // minimum configurable mobile cert lifetime (30 days)
	MacCertHours              = 2160  // workstation Macs: 90 days (auto-renewed via fleet sync)
	CAHours                   = 43800 // 5 years
	AgentActiveSeconds        = 900
	AgentIdleActiveSeconds    = 3600
	AgentWaitingActiveSeconds = 3600
	AgentOnlineActiveSeconds  = 14400
	AgentRetentionSeconds     = 172800

	LabelPrefix             = "io.github.bdatdo0601.fleet"
	ServeLabel              = LabelPrefix + ".serve"
	SyncLabel               = LabelPrefix + ".sync"
	DDNSLabel               = LabelPrefix + ".ddns"
	SlackerLabel            = LabelPrefix + ".slacker"
	SlackerWorkerLabel      = LabelPrefix + ".slacker-worker"
	NodeLabel               = LabelPrefix + ".node"
	AgentWorkerLabel        = LabelPrefix + ".agent-worker"
	AgentRelayLabel         = LabelPrefix + ".agent-relay"
	ObsidianSyncLabel       = LabelPrefix + ".obsidian-sync"
	LegacySandboxAgentLabel = LabelPrefix + ".sandbox-agent"
	AssistantLabel          = LabelPrefix + ".assistant"
	EdgeLabel               = LabelPrefix + ".edge"
	ProxyLabel              = LabelPrefix + ".proxy"
	NebulaLabel             = LabelPrefix + ".nebula"
	VNCLabel                = LabelPrefix + ".vnc"

	DefaultAssistantUser      = "fleet-assistant"
	DefaultAssistantGroup     = "fleet-assistant"
	DefaultAssistantRunDir    = "/var/run/fleet-assistant"
	DefaultHubUser            = "_fleet-hub"
	DefaultHubGroup           = "_fleet-hub"
	DefaultHubStateDir        = "/var/lib/fleet-hub"
	DefaultHubRunDir          = "/var/run/fleet-hub"
	DefaultPluginsUser        = "_fleet-plugins"
	DefaultPluginsGroup       = "_fleet-plugins"
	DefaultPluginsStateDir    = "/var/lib/fleet-plugins"
	DefaultEdgeDir            = "/etc/fleet/edge"
	DefaultNodePolicyPath     = "/etc/fleet/node-policy.json"
	DefaultHubIdentityPubPath = "/etc/fleet/hub-identity.pub"
	HubSocketName             = "hub.sock"

	SyncIntervalSeconds           = 300
	LighthouseSyncIntervalSeconds = 60
	PeerSyncIntervalSeconds       = 900
	FullHousekeepingInterval      = 15 * time.Minute
	PluginSyncInterval            = 5 * time.Minute
	PluginSyncStartupDelay        = 5 * time.Second

	DefaultBrowserPort       = 9222
	DefaultPlaywrightMCPPort = 8931

	ResolverDir = "/etc/resolver"

	DefaultInstalledBinary = "/usr/local/libexec/fleet/fleet"
	// DefaultReleaseDir holds the verified release (manifest, signature, artifacts) the lighthouse serves.
	DefaultReleaseDir = "/usr/local/libexec/fleet/release"
	// DefaultReleaseTokenPath is the root-owned 0600 file holding an optional read-only GitHub token
	// used by the lighthouse to fetch signed releases from a private repository.
	DefaultReleaseTokenPath = "/etc/fleet/release.token"
	// DefaultSyncStatePath is the root-owned file tracking sync housekeeping timestamps, release ETag, and handled request IDs.
	DefaultSyncStatePath = "/etc/fleet/sync-state.json"
	// DefaultNebulaEtc is the root-owned directory holding Nebula config, PKI, and fleet.json.
	DefaultNebulaEtc = "/etc/fleet/nebula"
	// NebulaLogPath is where the fleet-managed Nebula LaunchDaemon writes its log.
	NebulaLogPath = "/var/log/fleet-nebula.log"
	// SyncLogPath is where the root `fleet sync` LaunchDaemon writes its log.
	SyncLogPath = "/var/log/fleet-sync.log"
	// EdgeLogPath is where the root `fleet edge` LaunchDaemon writes its log.
	EdgeLogPath = "/var/log/fleet-edge.log"
	// VNCLogPath is where the boot-level `fleet vnc-agent` LaunchDaemon writes its log when run as root.
	VNCLogPath          = "/var/log/fleet-vnc.log"
	DefaultBrewSymlink  = "/opt/homebrew/bin/fleet"
	DefaultLocalSymlink = "/usr/local/bin/fleet"
	StandardPathEnv     = "/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/local/sbin:/usr/bin:/bin:/usr/sbin:/sbin"
	// RootPathEnv is the only PATH a root fleet process uses. Every directory is root-owned and
	// SIP-protected, so a user-writable directory (e.g. /opt/homebrew/bin) can never supply a binary root runs.
	RootPathEnv = "/usr/bin:/bin:/usr/sbin:/sbin"
)

var (
	Groups             = []string{"workstation", "mobile-admin", "mobile-watch", "admin", "managed"}
	Profiles           = []string{"personal", "work"}
	Harnesses          = []string{"claude", "codex", "antigravity"}
	HarnessSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	NamePattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

// ReserveRexPrefix reports whether name collides with the reserved rex- subdomain namespace.
func ReserveRexPrefix(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "rex-")
}

// ReserveVNCPrefix reports whether name collides with the reserved vnc- subdomain namespace.
func ReserveVNCPrefix(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "vnc-")
}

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

// PluginsDir returns the directory storing installed Fleet plugin manifests and bundled skills.
func PluginsDir(stateDir string) string {
	return filepath.Join(cmp.Or(strings.TrimSpace(stateDir), StateDir()), "plugins")
}

// ToolPlaneDir returns the root directory for Fleet Tool Plane state.
func ToolPlaneDir(stateDir string) string {
	return filepath.Join(cmp.Or(strings.TrimSpace(stateDir), StateDir()), "toolplane")
}

// ToolPlaneDBPath returns the path to toolplane.db inside stateDir.
func ToolPlaneDBPath(stateDir string) string {
	return filepath.Join(ToolPlaneDir(stateDir), "toolplane.db")
}

// ToolPlanePacksDir returns the directory storing Bundle and Connector Skill Packs.
func ToolPlanePacksDir(stateDir string) string {
	return filepath.Join(ToolPlaneDir(stateDir), "packs")
}

// ToolPlaneDataDir returns the directory storing per-pack SQLite databases.
func ToolPlaneDataDir(stateDir string) string {
	return filepath.Join(ToolPlaneDir(stateDir), "data")
}

// ToolPlaneSocketPath returns the Unix domain socket path for Tool Plane RPC.
func ToolPlaneSocketPath(runDir string) string {
	if v := strings.TrimSpace(os.Getenv("FLEET_TOOLPLANE_SOCK")); v != "" {
		return v
	}
	base := cmp.Or(strings.TrimSpace(runDir), AssistantRunDir())
	return filepath.Join(base, "toolplane.sock")
}

// VaultDir returns the default primary Obsidian vault directory owned by fleet serve.
func VaultDir(stateDir string) string {
	return filepath.Join(cmp.Or(strings.TrimSpace(stateDir), StateDir()), "assistant-vault")
}

// EdgeTokenPath returns the shared secret file authenticating loopback edge proxy requests.
func EdgeTokenPath(stateDir string) string {
	return filepath.Join(stateDir, "edge.token")
}

// ProxyConfigPath returns the lighthouse outbound WireGuard proxy configuration file path.
func ProxyConfigPath(stateDir string) string {
	return filepath.Join(stateDir, "proxy.json")
}

// AdminTokenPath returns the shared secret file authenticating local-host admin requests to `fleet serve`.
func AdminTokenPath(stateDir string) string {
	return filepath.Join(stateDir, "admin.token")
}

// AssistantPolicyPath returns the owner-controlled assistant policy file (capabilities, POSIX ACLs, event trust).
func AssistantPolicyPath(stateDir string) string {
	return filepath.Join(stateDir, "assistant-policy.json")
}

// AssistantOwnerRPCTokenPath returns the owner's copy of the assistant RPC bearer token.
func AssistantOwnerRPCTokenPath(stateDir string) string {
	return filepath.Join(stateDir, "assistant-rpc.token")
}

// AssistantApprovalKeyPath returns the HMAC key path used to sign single-use owner approval tickets.
func AssistantApprovalKeyPath(stateDir string) string {
	return filepath.Join(stateDir, "assistant-approval.key")
}

// AssistantStateDirForUser returns FLEET_ASSISTANT_STATE_DIR if set, otherwise <user_home>/.fleet-assistant.
func AssistantStateDirForUser(username string) string {
	if v := os.Getenv("FLEET_ASSISTANT_STATE_DIR"); v != "" {
		return v
	}
	if h := HomeForUser(username); h != "" {
		return filepath.Join(h, ".fleet-assistant")
	}
	return filepath.Join(homeDir(), ".fleet-assistant")
}

// AssistantLogPath returns the isolated assistant daemon's log path, resolved from any user's process.
func AssistantLogPath() string {
	return filepath.Join(AssistantStateDirForUser(DefaultAssistantUser), "assistant.log")
}

// AssistantRunDir returns FLEET_ASSISTANT_RUN_DIR if set, otherwise DefaultAssistantRunDir.
func AssistantRunDir() string {
	if v := os.Getenv("FLEET_ASSISTANT_RUN_DIR"); v != "" {
		return v
	}
	return DefaultAssistantRunDir
}

// OPServiceAccountTokenPath returns the owner's 1Password service-account token path inside stateDir.
func OPServiceAccountTokenPath(stateDir string) string {
	return filepath.Join(stateDir, "op-service-account.token")
}

// AssistantRPCTokenPath returns the assistant user's copy of the RPC bearer token.
func AssistantRPCTokenPath(assistantStateDir string) string {
	return filepath.Join(assistantStateDir, "rpc.token")
}

// AssistantSocketPath returns the Unix domain socket path where `fleet assistant serve` listens.
func AssistantSocketPath(runDir string) string {
	return filepath.Join(runDir, "assistant.sock")
}

// FleetRPCSocketPath returns the Unix domain socket path where `fleet serve` exposes scoped FleetDeps/OP/owner RPCs.
func FleetRPCSocketPath(runDir string) string {
	return filepath.Join(runDir, "fleet-rpc.sock")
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

// ReleaseTokenPath returns the root-owned path for the optional private-release GitHub token.
func ReleaseTokenPath() string {
	if v := strings.TrimSpace(os.Getenv("FLEET_RELEASE_TOKEN_FILE")); v != "" {
		return v
	}
	return DefaultReleaseTokenPath
}

// SyncStatePath returns the root-owned path for persisted sync state (housekeeping, ETag, handled IDs).
func SyncStatePath() string {
	if v := strings.TrimSpace(os.Getenv("FLEET_SYNC_STATE_PATH")); v != "" {
		return v
	}
	return DefaultSyncStatePath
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
	if runtime.GOOS != "darwin" {
		return DefaultLocalSymlink
	}
	return DefaultBrewSymlink
}

// ValidHarness reports whether name is a valid canonical agent harness slug.
func ValidHarness(name string) bool {
	return HarnessSlugPattern.MatchString(name)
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

// SessionProviderUpdateStatePath returns the owner-local state file for throttled session provider updates.
func SessionProviderUpdateStatePath() string {
	return filepath.Join(LocalStateRoot(), "fleet-session", "provider-updates.json")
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

// CanonicalSkillsDir returns the single local canonical directory for Fleet-managed skill bundles.
func CanonicalSkillsDir(home string) string {
	if strings.TrimSpace(home) == "" {
		home = homeDir()
	}
	return filepath.Join(home, ".local", "share", "fleet", "skills")
}

// HarnessSkillDir returns the skill folder for one agent harness under home.
func HarnessSkillDir(home, harness string) string {
	if strings.TrimSpace(home) == "" {
		home = homeDir()
	}
	switch harness {
	case "claude":
		return filepath.Join(home, ".claude", "skills")
	case "codex":
		return filepath.Join(home, ".codex", "skills")
	case "antigravity":
		return filepath.Join(home, ".gemini", "config", "skills")
	default:
		return ""
	}
}

// ObsidianSyncLabelFor returns the LaunchAgent label for the primary ("agent") or a named extra vault.
func ObsidianSyncLabelFor(name string) string {
	clean := strings.ToLower(strings.TrimSpace(name))
	if clean == "" || clean == "agent" {
		return ObsidianSyncLabel
	}
	return ObsidianSyncLabel + "." + clean
}

// PluginLabelFor returns the per-user LaunchAgent label for a named plugin.
func PluginLabelFor(name string) string {
	clean := strings.ToLower(strings.TrimSpace(name))
	if clean == "" {
		return LabelPrefix + ".plugin"
	}
	return LabelPrefix + ".plugin." + clean
}

// PluginLogPath returns the log file path under stateDir/plugins for a named plugin.
func PluginLogPath(stateDir, name string) string {
	clean := strings.ToLower(strings.TrimSpace(name))
	if clean == "" {
		clean = "plugin"
	}
	return filepath.Join(PluginsDir(stateDir), clean+".log")
}

// BrowserPort returns the shared agent Chrome CDP port (FLEET_BROWSER_PORT or 9222).
func BrowserPort() int {
	return envPort("FLEET_BROWSER_PORT", DefaultBrowserPort)
}

// BrowserProfileDir returns the non-default Chrome user-data-dir used by the Fleet-managed shared browser.
func BrowserProfileDir() string {
	if v := strings.TrimSpace(os.Getenv("FLEET_BROWSER_PROFILE_DIR")); v != "" {
		return v
	}
	return filepath.Join(NodeLocalStateDir(), "chrome-profile")
}

// BrowserConfigPath returns the persisted shared-browser configuration path inside stateDir.
func BrowserConfigPath(stateDir string) string {
	return filepath.Join(cmp.Or(strings.TrimSpace(stateDir), NodeLocalStateDir()), "browser.json")
}

// BrowserStatePath returns the persisted shared-browser runtime state path inside stateDir.
func BrowserStatePath(stateDir string) string {
	return filepath.Join(cmp.Or(strings.TrimSpace(stateDir), NodeLocalStateDir()), "browser-state.json")
}
