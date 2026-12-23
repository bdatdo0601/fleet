// Package plugins manages first-class Fleet plugin manifests, skills, releases, onboarding, and health checks.
package plugins

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	manifestFileName    = "manifest.json"
	skillsSubdir        = "skills"
	runtimeSubdir       = "runtime"
	defaultHealthPath   = "/healthz"
	defaultMCPTransport = "streamable-http"
	// EdgeExposureMeshOnly exposes the plugin subdomain to all mesh peers.
	EdgeExposureMeshOnly = "mesh_only"
	// EdgeExposureAdminOnly restricts the plugin subdomain to loopback and active admin mesh peers.
	EdgeExposureAdminOnly = "admin_only"
	defaultEdgeExposure   = EdgeExposureAdminOnly
	defaultSecretsVault   = "FleetAgent"
	// PluginRunAsPlugins runs the plugin daemon under the unprivileged _fleet-plugins user (default).
	PluginRunAsPlugins = "plugins"
	// PluginRunAsOwner opts a macOS TCC/Aqua plugin into running under the logged-in owner user.
	PluginRunAsOwner      = "owner"
	defaultAWSRegion      = "us-east-1"
	maxPluginSkillBytes   = 512 * 1024
	maxPluginSkillFiles   = 64
	maxPluginRuntimeFiles = 4096
	maxPluginRuntimeBytes = 256 << 20
	defaultHealthTimeout  = 3 * time.Second
)

var (
	reservedSubdomains = map[string]bool{
		"fleet":     true,
		"ns1":       true,
		"www":       true,
		"localhost": true,
	}
	envVarPattern            = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	fieldNamePattern         = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	profileNamePattern       = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	prereqBinaryNamePattern  = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	prereqBrewFormulaPattern = regexp.MustCompile(`^[a-zA-Z0-9._/@-]+$`)
	prereqMacAppPattern      = regexp.MustCompile(`^[a-zA-Z0-9 ._-]+$`)
)

const (
	// CapabilitySpawn grants a plugin permission to trigger session spawns via plugin.action.spawn events.
	CapabilitySpawn = "spawn"
	// CapabilityTrackedPaths grants a plugin permission to register tracked repo paths via plugin.action.tracked_paths events.
	CapabilityTrackedPaths = "tracked_paths"
	// CapabilityConversation grants a plugin permission to integrate external conversation threads and delegations with the assistant.
	CapabilityConversation = "conversation"

	// PrereqKindBinary checks for an executable binary (with optional Homebrew auto-install).
	PrereqKindBinary = "binary"
	// PrereqKindMacOSFullDiskAccess checks read access to a protected macOS path (e.g. ~/Library/Messages/chat.db).
	PrereqKindMacOSFullDiskAccess = "macos_full_disk_access"
	// PrereqKindMacOSAutomation checks/guides macOS Automation permission for controlling an app via AppleScript.
	PrereqKindMacOSAutomation = "macos_automation"

	defaultIMessageProbePath = "~/Library/Messages/chat.db"
)

// PrerequisiteSpec declares a host binary or OS permission prerequisite for a plugin.
type PrerequisiteSpec struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"` // binary | macos_full_disk_access | macos_automation
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description,omitempty"`
	OS          []string `json:"os,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
	BrewFormula string   `json:"brew_formula,omitempty"`
	ProbePath   string   `json:"probe_path,omitempty"`
	App         string   `json:"app,omitempty"`
	Help        string   `json:"help,omitempty"`
}

// ServiceConfig defines the plugin's loopback HTTP backend, supervised command, and health endpoint.
type ServiceConfig struct {
	Upstream string            `json:"upstream"`
	Health   string            `json:"health,omitempty"`
	Command  []string          `json:"command,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
}

// SecretFieldSpec declares a 1Password item field mapped to a plugin runtime environment variable.
type SecretFieldSpec struct {
	Env         string `json:"env"`
	Field       string `json:"field"`
	Required    bool   `json:"required,omitempty"`
	Generate    string `json:"generate,omitempty"`
	Provider    string `json:"provider,omitempty"`
	Concealed   *bool  `json:"concealed,omitempty"`
	Description string `json:"description,omitempty"`
}

// SecretsConfig declares the 1Password vault/item, optional profile prefixes, and fields for plugin onboarding and supervision.
type SecretsConfig struct {
	Vault    string            `json:"vault,omitempty"`
	Item     string            `json:"item,omitempty"`
	Profiles []string          `json:"profiles,omitempty"`
	Fields   []SecretFieldSpec `json:"fields,omitempty"`
}

// AWSConfig declares optional CloudFormation, SSM, and IAM provisioning metadata for onboarding.
type AWSConfig struct {
	Region          string `json:"region,omitempty"`
	StackName       string `json:"stack_name,omitempty"`
	IAMUser         string `json:"iam_user,omitempty"`
	PolicyARNOutput string `json:"policy_arn_output,omitempty"`
}

// EdgeConfig defines how `fleet edge` and mesh DNS expose a plugin subdomain.
type EdgeConfig struct {
	Subdomain                string          `json:"subdomain"`
	Exposure                 string          `json:"exposure,omitempty"`
	FrameAncestors           []string        `json:"frame_ancestors,omitempty"`
	AllowParentDomainFraming bool            `json:"allow_parent_domain_framing,omitempty"`
	Auth                     *EdgeAuthConfig `json:"auth,omitempty"`
}

// MCPConfig defines a plugin-hosted MCP server endpoint, exposure scope, and policy defaults.
type MCPConfig struct {
	URL                  string   `json:"url"`
	Transport            string   `json:"transport,omitempty"`
	Exposure             string   `json:"exposure,omitempty"`
	OS                   []string `json:"os,omitempty"`
	Tags                 []string `json:"tags,omitempty"`
	RequirePersonal      *bool    `json:"require_personal,omitempty"`
	Repos                []string `json:"repos,omitempty"`
	LoadMode             string   `json:"load_mode,omitempty"`
	ApprovalPolicy       string   `json:"approval_policy,omitempty"`
	RequireApprovalTools []string `json:"require_approval_tools,omitempty"`
}

// NamedMCPConfig defines an additional named plugin-hosted MCP server endpoint.
type NamedMCPConfig struct {
	Name string `json:"name"`
	MCPConfig
}

// PluginStreamSourceConfig declares a loopback SSE event stream owned by a plugin.
type PluginStreamSourceConfig struct {
	Name           string   `json:"name"`
	URL            string   `json:"url"`
	Enabled        *bool    `json:"enabled,omitempty"`
	DefaultChannel string   `json:"default_channel,omitempty"`
	OS             []string `json:"os,omitempty"`
}

// EventsConfig declares plugin event prefixes, subscriptions, webhook target, and plugin-owned inbox/stream sources.
type EventsConfig struct {
	EmitsPrefix    string                     `json:"emits_prefix,omitempty"`
	Subscribes     []string                   `json:"subscribes,omitempty"`
	Webhook        string                     `json:"webhook,omitempty"`
	PushSources    []PluginPushSourceConfig   `json:"push_sources,omitempty"`
	PullSources    []PluginPullSourceConfig   `json:"pull_sources,omitempty"`
	StreamSources  []PluginStreamSourceConfig `json:"stream_sources,omitempty"`
	Stream         *events.PluginStreamConfig `json:"stream,omitempty"`
	StreamProfiles []events.StreamProfile     `json:"stream_profiles,omitempty"`
}

// PluginPushSourceConfig declares a plugin-owned push webhook source merged into Fleet's inbox.
type PluginPushSourceConfig struct {
	Name               string `json:"name"`
	Kind               string `json:"kind,omitempty"` // plugin_webhook
	Enabled            *bool  `json:"enabled,omitempty"`
	WebhookSecretOPRef string `json:"webhook_secret_op_ref,omitempty"`
	AllowUnsigned      bool   `json:"allow_unsigned,omitempty"`
	ForwardURL         string `json:"forward_url,omitempty"`
	ForwardOnly        bool   `json:"forward_only,omitempty"`
	DefaultChannel     string `json:"default_channel,omitempty"`
}

// PluginPullSourceConfig declares a plugin-owned scheduled pull adapter merged into Fleet's inbox.
type PluginPullSourceConfig struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"` // plugin_pull | rss | assistant
	Enabled         *bool  `json:"enabled,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
	URL             string `json:"url,omitempty"`
	TokenOPRef      string `json:"token_op_ref,omitempty"`
	DefaultChannel  string `json:"default_channel,omitempty"`
	Prompt          string `json:"prompt,omitempty"`
}

// ConversationConfig declares external conversation provider integration metadata for assistant reconciliation.
type ConversationConfig struct {
	Provider string `json:"provider"`
	ReadTool string `json:"read_tool,omitempty"`
}

// ConfigSpec declares a schema-validated JSON configuration document for a plugin.
type ConfigSpec struct {
	Schema    string `json:"schema"`
	ReloadURL string `json:"reload_url,omitempty"`
}

// WikiConfig declares a plugin-owned Obsidian/Markdown wiki participating in Fleet's multi-wiki federation.
type WikiConfig struct {
	ID           string `json:"id"`
	Name         string `json:"name,omitempty"`
	TrustProfile string `json:"trust_profile,omitempty"` // "personal" | "work" | "shared"
	Domain       string `json:"domain"`
	SearchURL    string `json:"search_url"`
	IndexURL     string `json:"index_url,omitempty"`
	IngestURL    string `json:"ingest_url,omitempty"`
}

// ActionManifest declares a composer quick action exposed by a Fleet plugin.
type ActionManifest struct {
	ID              string         `json:"id"`
	Label           string         `json:"label"`
	Description     string         `json:"description,omitempty"`
	Trigger         string         `json:"trigger"`
	Examples        []string       `json:"examples,omitempty"`
	When            map[string]any `json:"when,omitempty"`
	InputSchema     map[string]any `json:"input_schema,omitempty"`
	ExtractFields   map[string]any `json:"extract_fields,omitempty"`
	UIDSL           string         `json:"ui_dsl,omitempty"`
	TargetKind      string         `json:"target_kind,omitempty"`      // mcp | http
	TargetRef       string         `json:"target_ref"`                 // mcp.<server>.<tool> or HTTP path
	ExecutionPolicy string         `json:"execution_policy,omitempty"` // auto | confirm | form
	TranscriptMode  string         `json:"transcript_mode,omitempty"`  // silent_toast | compact_log
}

// Manifest describes a Fleet plugin loaded from manifest.json.
type Manifest struct {
	Name          string               `json:"name"`
	Version       string               `json:"version"`
	Description   string               `json:"description,omitempty"`
	Source        string               `json:"source,omitempty"`
	AutoUpdate    *bool                `json:"auto_update,omitempty"`
	RunAs         string               `json:"run_as,omitempty"`
	Capabilities  []string             `json:"capabilities,omitempty"`
	Service       *ServiceConfig       `json:"service,omitempty"`
	Secrets       *SecretsConfig       `json:"secrets,omitempty"`
	AWS           *AWSConfig           `json:"aws,omitempty"`
	Edge          *EdgeConfig          `json:"edge,omitempty"`
	ToolProvider  *ToolProviderConfig  `json:"tool_provider,omitempty"`
	Packs         []PackManifest       `json:"packs,omitempty"`
	MCP           *MCPConfig           `json:"mcp,omitempty"`
	MCPServers    []NamedMCPConfig     `json:"mcp_servers,omitempty"`
	Events        *EventsConfig        `json:"events,omitempty"`
	Conversation  *ConversationConfig  `json:"conversation,omitempty"`
	Storage       *StorageConfig       `json:"storage,omitempty"`
	Config        *ConfigSpec          `json:"config,omitempty"`
	Wiki          *WikiConfig          `json:"wiki,omitempty"`
	Observability *ObservabilityConfig `json:"observability,omitempty"`
	Prerequisites []PrerequisiteSpec   `json:"prerequisites,omitempty"`
	Skills        []string             `json:"skills,omitempty"`
	Actions       []ActionManifest     `json:"actions,omitempty"`
}

// HasCapability reports whether m declares the given capability name.
func (m Manifest) HasCapability(capName string) bool {
	want := strings.ToLower(strings.TrimSpace(capName))
	if want == "" {
		return false
	}
	for _, c := range m.Capabilities {
		if strings.EqualFold(strings.TrimSpace(c), want) {
			return true
		}
	}
	return false
}

// AutoUpdateEnabled reports whether `fleet sync` should automatically update this plugin from Source.
func (m Manifest) AutoUpdateEnabled() bool {
	return strings.TrimSpace(m.Source) != "" && (m.AutoUpdate == nil || *m.AutoUpdate)
}

// SupportsOS reports whether goos is allowed by the given OS allowlist (empty allows all OSes).
func SupportsOS(allowed []string, goos string) bool {
	if len(allowed) == 0 {
		return true
	}
	target := strings.ToLower(strings.TrimSpace(goos))
	if target == "" {
		return false
	}
	for _, entry := range allowed {
		if strings.EqualFold(strings.TrimSpace(entry), target) {
			return true
		}
	}
	return false
}

// SupportsCurrentOS reports whether runtime.GOOS is allowed by the given OS allowlist.
func SupportsCurrentOS(allowed []string) bool {
	return SupportsOS(allowed, runtime.GOOS)
}

// AllMCPServers returns the plugin's primary MCP server (named m.Name) followed by any additional mcp_servers entries.
func (m Manifest) AllMCPServers() []NamedMCPConfig {
	var out []NamedMCPConfig
	if m.MCP != nil && strings.TrimSpace(m.MCP.URL) != "" {
		out = append(out, NamedMCPConfig{
			Name:      strings.ToLower(strings.TrimSpace(m.Name)),
			MCPConfig: *m.MCP,
		})
	}
	for _, srv := range m.MCPServers {
		if strings.TrimSpace(srv.URL) == "" {
			continue
		}
		srv.Name = strings.ToLower(strings.TrimSpace(srv.Name))
		out = append(out, srv)
	}
	return out
}

// ActiveMCPServersForOS returns all declared MCP servers eligible to run on goos.
func (m Manifest) ActiveMCPServersForOS(goos string) []NamedMCPConfig {
	all := m.AllMCPServers()
	if len(all) == 0 {
		return nil
	}
	out := make([]NamedMCPConfig, 0, len(all))
	for _, srv := range all {
		if SupportsOS(srv.OS, goos) {
			out = append(out, srv)
		}
	}
	return out
}

// HasMCP reports whether the plugin declares at least one MCP server endpoint.
func (m Manifest) HasMCP() bool {
	return len(m.AllMCPServers()) > 0
}

// InstalledPlugin represents a validated plugin installed under stateDir/plugins/<name>.
type InstalledPlugin struct {
	Manifest  Manifest `json:"manifest"`
	Dir       string   `json:"dir"`
	SkillDirs []string `json:"skill_dirs,omitempty"`
}

// HealthStatus summarizes live manifest and HTTP upstream health for one installed plugin.
type HealthStatus struct {
	Name       string `json:"name"`
	Healthy    bool   `json:"healthy"`
	StatusCode int    `json:"status_code,omitempty"`
	HealthURL  string `json:"health_url,omitempty"`
	Subdomain  string `json:"subdomain,omitempty"`
	Error      string `json:"error,omitempty"`
}

// CheckHealth queries the plugin's declared loopback health endpoint and returns its status.
func CheckHealth(ctx context.Context, p InstalledPlugin, client *http.Client) HealthStatus {
	st := HealthStatus{
		Name: p.Manifest.Name,
	}
	if p.Manifest.Edge != nil {
		st.Subdomain = p.Manifest.Edge.Subdomain
	}
	if p.Manifest.Service == nil || p.Manifest.Service.Upstream == "" {
		st.Healthy = true
		return st
	}
	if client == nil {
		client = &http.Client{Timeout: defaultHealthTimeout}
	}
	healthPath := cmp.Or(p.Manifest.Service.Health, defaultHealthPath)
	st.HealthURL = strings.TrimRight(p.Manifest.Service.Upstream, "/") + healthPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, st.HealthURL, nil)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	resp, err := client.Do(req)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	st.StatusCode = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		st.Healthy = true
		return st
	}
	st.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	return st
}
