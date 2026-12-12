// Package plugins manages first-class Fleet plugin manifests, skills, releases, onboarding, and health checks.
package plugins

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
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
	defaultEdgeExposure   = EdgeExposureMeshOnly
	defaultSecretsVault   = "FleetAgent"
	defaultAWSRegion      = "us-east-1"
	maxPluginSkillBytes   = 512 * 1024
	maxPluginSkillFiles   = 64
	maxPluginRuntimeFiles = 4096
	maxPluginRuntimeBytes = 128 << 20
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
	Subdomain      string   `json:"subdomain"`
	Exposure       string   `json:"exposure,omitempty"`
	FrameAncestors []string `json:"frame_ancestors,omitempty"`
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
	EmitsPrefix   string                     `json:"emits_prefix,omitempty"`
	Subscribes    []string                   `json:"subscribes,omitempty"`
	Webhook       string                     `json:"webhook,omitempty"`
	PushSources   []PluginPushSourceConfig   `json:"push_sources,omitempty"`
	PullSources   []PluginPullSourceConfig   `json:"pull_sources,omitempty"`
	StreamSources []PluginStreamSourceConfig `json:"stream_sources,omitempty"`
	Stream        *events.PluginStreamConfig `json:"stream,omitempty"`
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

// CollectionSpec declares one schema-validated JSON document collection stored by Fleet for a plugin.
type CollectionSpec struct {
	Schema       string   `json:"schema"`
	SearchFields []string `json:"search_fields,omitempty"`
	FilterFields []string `json:"filter_fields,omitempty"`
}

// StorageConfig declares plugin-owned document collections persisted by Fleet in SQLite.
type StorageConfig struct {
	Collections map[string]CollectionSpec `json:"collections,omitempty"`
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

// Manifest describes a Fleet plugin loaded from manifest.json.
type Manifest struct {
	Name          string              `json:"name"`
	Version       string              `json:"version"`
	Description   string              `json:"description,omitempty"`
	Source        string              `json:"source,omitempty"`
	AutoUpdate    *bool               `json:"auto_update,omitempty"`
	Capabilities  []string            `json:"capabilities,omitempty"`
	Service       *ServiceConfig      `json:"service,omitempty"`
	Secrets       *SecretsConfig      `json:"secrets,omitempty"`
	AWS           *AWSConfig          `json:"aws,omitempty"`
	Edge          *EdgeConfig         `json:"edge,omitempty"`
	MCP           *MCPConfig          `json:"mcp,omitempty"`
	MCPServers    []NamedMCPConfig    `json:"mcp_servers,omitempty"`
	Events        *EventsConfig       `json:"events,omitempty"`
	Conversation  *ConversationConfig `json:"conversation,omitempty"`
	Storage       *StorageConfig      `json:"storage,omitempty"`
	Config        *ConfigSpec         `json:"config,omitempty"`
	Prerequisites []PrerequisiteSpec  `json:"prerequisites,omitempty"`
	Skills        []string            `json:"skills,omitempty"`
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

func validateLoopbackHTTPURL(raw, field string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%s is required", field)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("%s is invalid: %w", field, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%s must use http or https scheme", field)
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(u.Hostname()), "[]"))
	if host == "" {
		return fmt.Errorf("%s must include a host", field)
	}
	if host == "localhost" {
		return nil
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !addr.Unmap().IsLoopback() {
		return fmt.Errorf("%s must target loopback (localhost, 127.0.0.1, or ::1), got %q", field, u.Hostname())
	}
	return nil
}

// ValidateManifest validates plugin identity, loopback service endpoints, secrets metadata, and edge exposure settings.
func ValidateManifest(m Manifest) error {
	name := strings.ToLower(strings.TrimSpace(m.Name))
	if !paths.NamePattern.MatchString(name) {
		return fmt.Errorf("invalid plugin name %q (must match %s)", m.Name, paths.NamePattern.String())
	}
	if strings.TrimSpace(m.Version) == "" {
		return errors.New("plugin version is required")
	}
	if src := strings.TrimSpace(m.Source); src != "" {
		_, _, okGH := ParseSourceRef(src)
		_, _, okBuiltin := ParseBuiltinRef(src)
		if !okGH && !okBuiltin {
			return fmt.Errorf("invalid plugin source %q (expected github:<owner>/<repo> or builtin:<name>)", m.Source)
		}
	}
	if err := validateCapabilities(m.Capabilities); err != nil {
		return err
	}
	if err := validateServiceConfig(m.Service); err != nil {
		return err
	}
	if err := validateSecretsConfig(m.Secrets); err != nil {
		return err
	}
	if err := validateEdgeConfig(m.Edge, m.Service); err != nil {
		return err
	}
	if err := validateMCPConfig(m.MCP, "mcp"); err != nil {
		return err
	}
	if err := validateNamedMCPServers(name, m.MCP, m.MCPServers); err != nil {
		return err
	}
	if err := validateEventsConfig(m.Events); err != nil {
		return err
	}
	if err := validateConversationConfig(m.Conversation); err != nil {
		return err
	}
	if err := validateStorageConfig(m.Storage); err != nil {
		return err
	}
	if err := validateConfigSpec(m.Config); err != nil {
		return err
	}
	if err := validatePrerequisites(m.Prerequisites); err != nil {
		return err
	}
	return nil
}

func validatePrerequisites(prereqs []PrerequisiteSpec) error {
	if len(prereqs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(prereqs))
	for i, pr := range prereqs {
		id := strings.ToLower(strings.TrimSpace(pr.ID))
		if !paths.NamePattern.MatchString(id) {
			return fmt.Errorf("invalid prerequisites[%d].id %q (must match %s)", i, pr.ID, paths.NamePattern.String())
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("duplicate prerequisite id %q", pr.ID)
		}
		seen[id] = struct{}{}
		if err := validateOSList(pr.OS, fmt.Sprintf("prerequisites[%d].os", i)); err != nil {
			return err
		}
		kind := strings.ToLower(strings.TrimSpace(pr.Kind))
		switch kind {
		case PrereqKindBinary:
			name := strings.TrimSpace(pr.Name)
			if !prereqBinaryNamePattern.MatchString(name) {
				return fmt.Errorf("invalid prerequisites[%d].name %q for binary prerequisite", i, pr.Name)
			}
			if f := strings.TrimSpace(pr.BrewFormula); f != "" && !prereqBrewFormulaPattern.MatchString(f) {
				return fmt.Errorf("invalid prerequisites[%d].brew_formula %q", i, pr.BrewFormula)
			}
		case PrereqKindMacOSFullDiskAccess:
			if p := strings.TrimSpace(pr.ProbePath); p != "" && strings.Contains(p, "..") {
				return fmt.Errorf("invalid prerequisites[%d].probe_path %q (must not contain ..)", i, pr.ProbePath)
			}
		case PrereqKindMacOSAutomation:
			app := strings.TrimSpace(pr.App)
			if !prereqMacAppPattern.MatchString(app) {
				return fmt.Errorf("invalid prerequisites[%d].app %q for macos_automation prerequisite", i, pr.App)
			}
		default:
			return fmt.Errorf("unsupported prerequisites[%d].kind %q (expected binary, macos_full_disk_access, or macos_automation)", i, pr.Kind)
		}
	}
	return nil
}

func validateConfigSpec(cfg *ConfigSpec) error {
	if cfg == nil {
		return nil
	}
	if err := validateSchemaRelPath(cfg.Schema, "config.schema"); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.ReloadURL) != "" {
		if err := validateLoopbackHTTPURL(cfg.ReloadURL, "config.reload_url"); err != nil {
			return err
		}
	}
	return nil
}

func validateCapabilities(caps []string) error {
	for _, raw := range caps {
		clean := strings.ToLower(strings.TrimSpace(raw))
		switch clean {
		case CapabilitySpawn, CapabilityTrackedPaths, CapabilityConversation:
		default:
			return fmt.Errorf("unsupported capability %q (expected spawn, tracked_paths, or conversation)", raw)
		}
	}
	return nil
}

func validateConversationConfig(conv *ConversationConfig) error {
	if conv == nil {
		return nil
	}
	prov := strings.ToLower(strings.TrimSpace(conv.Provider))
	if !paths.NamePattern.MatchString(prov) {
		return fmt.Errorf("invalid conversation.provider %q", conv.Provider)
	}
	if rt := strings.TrimSpace(conv.ReadTool); rt != "" && strings.ContainsAny(rt, " \t\r\n") {
		return fmt.Errorf("invalid conversation.read_tool %q", conv.ReadTool)
	}
	return nil
}

func validateServiceConfig(svc *ServiceConfig) error {
	if svc == nil {
		return nil
	}
	if err := validateLoopbackHTTPURL(svc.Upstream, "service.upstream"); err != nil {
		return err
	}
	if len(svc.Command) > 0 && strings.TrimSpace(svc.Command[0]) == "" {
		return errors.New("service.command[0] must not be empty")
	}
	for k := range svc.Env {
		if !envVarPattern.MatchString(strings.TrimSpace(k)) {
			return fmt.Errorf("invalid service.env key %q", k)
		}
	}
	return nil
}

func validateSecretsConfig(sec *SecretsConfig) error {
	if sec == nil {
		return nil
	}
	for _, p := range sec.Profiles {
		clean := strings.ToLower(strings.TrimSpace(p))
		if !profileNamePattern.MatchString(clean) {
			return fmt.Errorf("invalid secrets.profiles entry %q (expected lowercase alphanumeric, _, or -)", p)
		}
	}
	for _, f := range sec.Fields {
		if !envVarPattern.MatchString(strings.TrimSpace(f.Env)) {
			return fmt.Errorf("invalid secrets.fields env var %q", f.Env)
		}
		if !fieldNamePattern.MatchString(strings.TrimSpace(f.Field)) {
			return fmt.Errorf("invalid secrets.fields 1Password field %q", f.Field)
		}
		switch strings.TrimSpace(f.Generate) {
		case "", "hex32":
		default:
			return fmt.Errorf("unsupported secrets.fields generate %q (expected hex32)", f.Generate)
		}
	}
	return nil
}

var frameAncestorHostRe = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)

func validateFrameAncestorOrigin(raw string) error {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" || !strings.HasPrefix(norm, "https://") || strings.ContainsAny(norm, " \t\r\n;") {
		return fmt.Errorf("invalid edge.frame_ancestors entry %q (expected https://host origin)", raw)
	}
	u, err := url.Parse(norm)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid edge.frame_ancestors entry %q (must be a clean https origin without path or query)", raw)
	}
	host := u.Host
	if portIdx := strings.LastIndex(host, ":"); portIdx != -1 {
		host = host[:portIdx]
	}
	rest := strings.TrimPrefix(host, "*.")
	if rest == "" || !frameAncestorHostRe.MatchString(rest) {
		return fmt.Errorf("invalid edge.frame_ancestors host in %q", raw)
	}
	return nil
}

func validateEdgeConfig(edge *EdgeConfig, svc *ServiceConfig) error {
	if edge == nil {
		return nil
	}
	sub := strings.ToLower(strings.TrimSpace(edge.Subdomain))
	if sub != "" {
		if !paths.NamePattern.MatchString(sub) {
			return fmt.Errorf("invalid edge.subdomain %q", edge.Subdomain)
		}
		if reservedSubdomains[sub] {
			return fmt.Errorf("edge.subdomain %q is reserved", sub)
		}
		if svc == nil || strings.TrimSpace(svc.Upstream) == "" {
			return errors.New("edge.subdomain requires service.upstream to be set")
		}
	}
	exp := strings.ToLower(strings.TrimSpace(edge.Exposure))
	switch exp {
	case "", defaultEdgeExposure, EdgeExposureAdminOnly:
	default:
		return fmt.Errorf("unsupported edge.exposure %q (expected %q or %q)", edge.Exposure, defaultEdgeExposure, EdgeExposureAdminOnly)
	}
	for _, fa := range edge.FrameAncestors {
		if err := validateFrameAncestorOrigin(fa); err != nil {
			return err
		}
	}
	return nil
}

func validateHTTPURL(raw, field string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%s is required", field)
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%s must be a valid http:// or https:// URL", field)
	}
	return nil
}

func validatePluginOPRef(raw, field string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if !strings.HasPrefix(trimmed, "op://") {
		return fmt.Errorf("invalid %s %q (must start with op://)", field, raw)
	}
	return nil
}

func validateEventsConfig(ev *EventsConfig) error {
	if ev == nil {
		return nil
	}
	if strings.TrimSpace(ev.Webhook) != "" {
		if err := validateLoopbackHTTPURL(ev.Webhook, "events.webhook"); err != nil {
			return err
		}
	}
	if err := validatePluginPushSources(ev.PushSources); err != nil {
		return err
	}
	if err := validatePluginPullSources(ev.PullSources); err != nil {
		return err
	}
	if err := validatePluginStreamSources(ev.StreamSources); err != nil {
		return err
	}
	if ev.Stream != nil {
		if _, err := events.CompilePluginStream(*ev.Stream); err != nil {
			return err
		}
	}
	return nil
}

func validatePluginPushSources(sources []PluginPushSourceConfig) error {
	seenPush := make(map[string]struct{}, len(sources))
	for i, ps := range sources {
		name := strings.ToLower(strings.TrimSpace(ps.Name))
		if !paths.NamePattern.MatchString(name) {
			return fmt.Errorf("invalid events.push_sources[%d].name %q", i, ps.Name)
		}
		if _, dup := seenPush[name]; dup {
			return fmt.Errorf("invalid duplicate events.push_sources name %q", ps.Name)
		}
		seenPush[name] = struct{}{}
		kind := cmp.Or(strings.ToLower(strings.TrimSpace(ps.Kind)), "plugin_webhook")
		if kind != "plugin_webhook" {
			return fmt.Errorf("unsupported events.push_sources[%d].kind %q (expected plugin_webhook)", i, ps.Kind)
		}
		if err := validatePluginOPRef(ps.WebhookSecretOPRef, fmt.Sprintf("events.push_sources[%d].webhook_secret_op_ref", i)); err != nil {
			return err
		}
		if strings.TrimSpace(ps.ForwardURL) != "" {
			if err := validateLoopbackHTTPURL(ps.ForwardURL, fmt.Sprintf("events.push_sources[%d].forward_url", i)); err != nil {
				return err
			}
		} else if ps.ForwardOnly {
			return fmt.Errorf("events.push_sources[%d].forward_only requires forward_url", i)
		}
	}
	return nil
}

func validatePluginPullSources(sources []PluginPullSourceConfig) error {
	seenPull := make(map[string]struct{}, len(sources))
	for i, ps := range sources {
		name := strings.ToLower(strings.TrimSpace(ps.Name))
		if !paths.NamePattern.MatchString(name) {
			return fmt.Errorf("invalid events.pull_sources[%d].name %q", i, ps.Name)
		}
		if _, dup := seenPull[name]; dup {
			return fmt.Errorf("invalid duplicate events.pull_sources name %q", ps.Name)
		}
		seenPull[name] = struct{}{}
		kind := strings.ToLower(strings.TrimSpace(ps.Kind))
		switch kind {
		case "plugin_pull":
			if err := validateLoopbackHTTPURL(ps.URL, fmt.Sprintf("events.pull_sources[%d].url", i)); err != nil {
				return err
			}
		case "rss":
			if err := validateHTTPURL(ps.URL, fmt.Sprintf("events.pull_sources[%d].url", i)); err != nil {
				return err
			}
		case "assistant":
			if strings.TrimSpace(ps.Prompt) == "" {
				return fmt.Errorf("events.pull_sources[%d].prompt is required for assistant kind", i)
			}
		default:
			return fmt.Errorf("unsupported events.pull_sources[%d].kind %q (expected plugin_pull, rss, or assistant)", i, ps.Kind)
		}
		if err := validatePluginOPRef(ps.TokenOPRef, fmt.Sprintf("events.pull_sources[%d].token_op_ref", i)); err != nil {
			return err
		}
	}
	return nil
}

func validateOSList(values []string, field string) error {
	for i, raw := range values {
		clean := strings.ToLower(strings.TrimSpace(raw))
		switch clean {
		case "darwin", "linux", "windows":
		default:
			return fmt.Errorf("unsupported %s[%d] %q (expected darwin, linux, or windows)", field, i, raw)
		}
	}
	return nil
}

func validatePluginStreamSources(sources []PluginStreamSourceConfig) error {
	seen := make(map[string]struct{}, len(sources))
	for i, ss := range sources {
		name := strings.ToLower(strings.TrimSpace(ss.Name))
		if !paths.NamePattern.MatchString(name) {
			return fmt.Errorf("invalid events.stream_sources[%d].name %q", i, ss.Name)
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("invalid duplicate events.stream_sources name %q", ss.Name)
		}
		seen[name] = struct{}{}
		if err := validateLoopbackHTTPURL(ss.URL, fmt.Sprintf("events.stream_sources[%d].url", i)); err != nil {
			return err
		}
		if err := validateOSList(ss.OS, fmt.Sprintf("events.stream_sources[%d].os", i)); err != nil {
			return err
		}
	}
	return nil
}

func validateMCPConfig(mcpCfg *MCPConfig, prefix string) error {
	if mcpCfg == nil {
		return nil
	}
	if err := validateLoopbackHTTPURL(mcpCfg.URL, prefix+".url"); err != nil {
		return err
	}
	if err := validateOSList(mcpCfg.OS, prefix+".os"); err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(mcpCfg.Exposure)) {
	case "", "personal_devices", "all_devices", "assistant_only":
	case "tagged":
		if len(mcpCfg.Tags) == 0 {
			return fmt.Errorf("%s.exposure=\"tagged\" requires at least one %s.tags entry", prefix, prefix)
		}
	default:
		return fmt.Errorf("unsupported %s.exposure %q (expected personal_devices, all_devices, tagged, or assistant_only)", prefix, mcpCfg.Exposure)
	}
	tr := strings.ToLower(strings.TrimSpace(mcpCfg.Transport))
	switch tr {
	case "", defaultMCPTransport, "streamable_http", "http", "sse":
	default:
		return fmt.Errorf("unsupported %s.transport %q (expected streamable-http, http, or sse)", prefix, mcpCfg.Transport)
	}
	switch strings.ToLower(strings.TrimSpace(mcpCfg.LoadMode)) {
	case "", "default", "on_demand":
	default:
		return fmt.Errorf("unsupported %s.load_mode %q (expected default or on_demand)", prefix, mcpCfg.LoadMode)
	}
	switch strings.ToLower(strings.TrimSpace(mcpCfg.ApprovalPolicy)) {
	case "", "writes_only", "all", "none":
		return nil
	default:
		return fmt.Errorf("unsupported %s.approval_policy %q (expected writes_only, all, or none)", prefix, mcpCfg.ApprovalPolicy)
	}
}

func validateNamedMCPServers(pluginName string, primary *MCPConfig, servers []NamedMCPConfig) error {
	if len(servers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(servers)+1)
	if primary != nil && strings.TrimSpace(primary.URL) != "" {
		seen[strings.ToLower(strings.TrimSpace(pluginName))] = struct{}{}
	}
	for i := range servers {
		srv := servers[i]
		name := strings.ToLower(strings.TrimSpace(srv.Name))
		if !paths.NamePattern.MatchString(name) {
			return fmt.Errorf("invalid mcp_servers[%d].name %q (must match %s)", i, srv.Name, paths.NamePattern.String())
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("duplicate MCP server name %q in mcp_servers[%d]", name, i)
		}
		seen[name] = struct{}{}
		cfg := srv.MCPConfig
		if err := validateMCPConfig(&cfg, fmt.Sprintf("mcp_servers[%d]", i)); err != nil {
			return err
		}
	}
	return nil
}

func normalizeMCPConfig(mc MCPConfig) MCPConfig {
	mc.URL = strings.TrimSpace(mc.URL)
	mc.Transport = cmp.Or(strings.ToLower(strings.TrimSpace(mc.Transport)), defaultMCPTransport)
	mc.Exposure = strings.ToLower(strings.TrimSpace(mc.Exposure))
	mc.OS = normalizeStringList(mc.OS)
	mc.Tags = normalizeStringList(mc.Tags)
	mc.Repos = normalizeStringList(mc.Repos)
	mc.LoadMode = strings.ToLower(strings.TrimSpace(mc.LoadMode))
	mc.ApprovalPolicy = strings.ToLower(strings.TrimSpace(mc.ApprovalPolicy))
	mc.RequireApprovalTools = normalizeStringList(mc.RequireApprovalTools)
	if mc.RequirePersonal != nil {
		v := *mc.RequirePersonal
		mc.RequirePersonal = &v
	}
	return mc
}

func normalizeStringList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		val := strings.ToLower(strings.TrimSpace(raw))
		if val == "" {
			continue
		}
		if _, ok := seen[val]; ok {
			continue
		}
		seen[val] = struct{}{}
		out = append(out, val)
	}
	return out
}

func normalizeManifest(m Manifest) Manifest {
	m.Name = strings.ToLower(strings.TrimSpace(m.Name))
	m.Version = strings.TrimSpace(m.Version)
	m.Description = strings.TrimSpace(m.Description)
	m.Source = strings.TrimSpace(m.Source)
	m.Capabilities = normalizeStringList(m.Capabilities)
	if m.Service != nil {
		svc := *m.Service
		svc.Upstream = strings.TrimRight(strings.TrimSpace(svc.Upstream), "/")
		svc.Health = cmp.Or(strings.TrimSpace(svc.Health), defaultHealthPath)
		if !strings.HasPrefix(svc.Health, "/") {
			svc.Health = "/" + svc.Health
		}
		m.Service = &svc
	}
	if m.Secrets != nil {
		sec := *m.Secrets
		sec.Vault = cmp.Or(strings.TrimSpace(sec.Vault), defaultSecretsVault)
		sec.Item = cmp.Or(strings.TrimSpace(sec.Item), "plugin-"+m.Name)
		sec.Profiles = normalizeStringList(sec.Profiles)
		m.Secrets = &sec
	}
	if m.AWS != nil {
		aw := *m.AWS
		aw.Region = cmp.Or(strings.TrimSpace(aw.Region), defaultAWSRegion)
		aw.StackName = strings.TrimSpace(aw.StackName)
		aw.IAMUser = strings.TrimSpace(aw.IAMUser)
		aw.PolicyARNOutput = strings.TrimSpace(aw.PolicyARNOutput)
		m.AWS = &aw
	}
	if m.Edge != nil {
		edge := *m.Edge
		edge.Subdomain = strings.ToLower(strings.TrimSpace(edge.Subdomain))
		edge.Exposure = cmp.Or(strings.ToLower(strings.TrimSpace(edge.Exposure)), defaultEdgeExposure)
		if len(edge.FrameAncestors) > 0 {
			seen := make(map[string]struct{}, len(edge.FrameAncestors))
			cleaned := make([]string, 0, len(edge.FrameAncestors))
			for _, fa := range edge.FrameAncestors {
				norm := strings.ToLower(strings.TrimSpace(fa))
				if norm == "" {
					continue
				}
				if _, ok := seen[norm]; ok {
					continue
				}
				seen[norm] = struct{}{}
				cleaned = append(cleaned, norm)
			}
			edge.FrameAncestors = cleaned
		}
		m.Edge = &edge
	}
	if m.MCP != nil {
		mc := normalizeMCPConfig(*m.MCP)
		m.MCP = &mc
	}
	if len(m.MCPServers) > 0 {
		next := make([]NamedMCPConfig, 0, len(m.MCPServers))
		for _, srv := range m.MCPServers {
			srv.Name = strings.ToLower(strings.TrimSpace(srv.Name))
			srv.MCPConfig = normalizeMCPConfig(srv.MCPConfig)
			next = append(next, srv)
		}
		m.MCPServers = next
	}
	if m.Conversation != nil {
		conv := *m.Conversation
		conv.Provider = strings.ToLower(strings.TrimSpace(conv.Provider))
		conv.ReadTool = strings.TrimSpace(conv.ReadTool)
		m.Conversation = &conv
	}
	m.Events = normalizeManifestEvents(m.Events)
	m.Storage = normalizeStorageConfig(m.Storage)
	if m.Config != nil {
		cfg := *m.Config
		cfg.Schema = filepath.ToSlash(filepath.Clean(strings.TrimSpace(cfg.Schema)))
		cfg.ReloadURL = strings.TrimSpace(cfg.ReloadURL)
		m.Config = &cfg
	}
	m.Prerequisites = normalizeManifestPrerequisites(m.Prerequisites)
	return m
}

func normalizeManifestPrerequisites(in []PrerequisiteSpec) []PrerequisiteSpec {
	if len(in) == 0 {
		return in
	}
	next := make([]PrerequisiteSpec, 0, len(in))
	for _, pr := range in {
		pr.ID = strings.ToLower(strings.TrimSpace(pr.ID))
		pr.Kind = strings.ToLower(strings.TrimSpace(pr.Kind))
		pr.Name = strings.TrimSpace(pr.Name)
		pr.Description = strings.TrimSpace(pr.Description)
		pr.OS = normalizeStringList(pr.OS)
		pr.BrewFormula = strings.TrimSpace(pr.BrewFormula)
		pr.ProbePath = strings.TrimSpace(pr.ProbePath)
		pr.App = strings.TrimSpace(pr.App)
		pr.Help = strings.TrimSpace(pr.Help)
		if (pr.Kind == PrereqKindMacOSFullDiskAccess || pr.Kind == PrereqKindMacOSAutomation) && len(pr.OS) == 0 {
			pr.OS = []string{"darwin"}
		}
		if pr.Kind == PrereqKindMacOSFullDiskAccess && pr.ProbePath == "" {
			pr.ProbePath = defaultIMessageProbePath
		}
		next = append(next, pr)
	}
	return next
}

func normalizeManifestEvents(in *EventsConfig) *EventsConfig {
	if in == nil {
		return nil
	}
	ev := *in
	ev.EmitsPrefix = strings.TrimSpace(ev.EmitsPrefix)
	ev.Webhook = strings.TrimSpace(ev.Webhook)
	if len(ev.PushSources) > 0 {
		push := make([]PluginPushSourceConfig, 0, len(ev.PushSources))
		for _, ps := range ev.PushSources {
			ps.Name = strings.ToLower(strings.TrimSpace(ps.Name))
			ps.Kind = cmp.Or(strings.ToLower(strings.TrimSpace(ps.Kind)), "plugin_webhook")
			ps.WebhookSecretOPRef = strings.TrimSpace(ps.WebhookSecretOPRef)
			ps.ForwardURL = strings.TrimSpace(ps.ForwardURL)
			ps.DefaultChannel = strings.TrimSpace(ps.DefaultChannel)
			push = append(push, ps)
		}
		ev.PushSources = push
	}
	if len(ev.PullSources) > 0 {
		pull := make([]PluginPullSourceConfig, 0, len(ev.PullSources))
		for _, ps := range ev.PullSources {
			ps.Name = strings.ToLower(strings.TrimSpace(ps.Name))
			ps.Kind = strings.ToLower(strings.TrimSpace(ps.Kind))
			ps.URL = strings.TrimSpace(ps.URL)
			ps.TokenOPRef = strings.TrimSpace(ps.TokenOPRef)
			ps.DefaultChannel = strings.TrimSpace(ps.DefaultChannel)
			ps.Prompt = strings.TrimSpace(ps.Prompt)
			pull = append(pull, ps)
		}
		ev.PullSources = pull
	}
	if len(ev.StreamSources) > 0 {
		streams := make([]PluginStreamSourceConfig, 0, len(ev.StreamSources))
		for _, ss := range ev.StreamSources {
			ss.Name = strings.ToLower(strings.TrimSpace(ss.Name))
			ss.URL = strings.TrimSpace(ss.URL)
			ss.DefaultChannel = strings.TrimSpace(ss.DefaultChannel)
			ss.OS = normalizeStringList(ss.OS)
			streams = append(streams, ss)
		}
		ev.StreamSources = streams
	}
	if ev.Stream != nil {
		norm := events.NormalizePluginStreamConfig(*ev.Stream)
		ev.Stream = &norm
	}
	return &ev
}

func resolveManifestSource(manifestOrDirPath string) (string, string, error) {
	clean := filepath.Clean(strings.TrimSpace(manifestOrDirPath))
	if clean == "" || clean == "." && manifestOrDirPath == "" {
		return "", "", errors.New("manifest path is required")
	}
	abs, err := filepath.Abs(clean)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", "", err
	}
	if info.IsDir() {
		manifestPath := filepath.Join(abs, manifestFileName)
		if _, err := os.Stat(manifestPath); err != nil {
			return "", "", fmt.Errorf("plugin manifest not found in %s: %w", abs, err)
		}
		return abs, manifestPath, nil
	}
	return filepath.Dir(abs), abs, nil
}

func resolveSkillSourceDir(sourceRoot, rel string) (string, error) {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" {
		return "", errors.New("empty skill path in manifest")
	}
	if filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("skill path %q must be relative to plugin directory", rel)
	}
	target := filepath.Clean(filepath.Join(sourceRoot, trimmed))
	rootWithSep := filepath.Clean(sourceRoot) + string(filepath.Separator)
	if target != filepath.Clean(sourceRoot) && !strings.HasPrefix(target, rootWithSep) {
		return "", fmt.Errorf("skill path %q escapes plugin directory", rel)
	}
	info, err := os.Stat(filepath.Join(target, "SKILL.md"))
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("skill directory %q is missing SKILL.md", rel)
	}
	return target, nil
}

func copyTreeBounded(srcDir, dstDir string, maxFiles int, maxFileBytes, maxTotalBytes int64, skipHidden bool) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	count := 0
	var totalBytes int64
	return filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed in plugin bundle (%s)", path)
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil || rel == "." {
			return err
		}
		if skipHidden && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		dst := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		count++
		if count > maxFiles {
			return fmt.Errorf("plugin directory %s exceeds %d file limit", filepath.Base(srcDir), maxFiles)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if maxFileBytes > 0 && info.Size() > maxFileBytes {
			return fmt.Errorf("file %s exceeds %d byte limit", rel, maxFileBytes)
		}
		totalBytes += info.Size()
		if maxTotalBytes > 0 && totalBytes > maxTotalBytes {
			return fmt.Errorf("plugin directory %s exceeds %d byte total limit", filepath.Base(srcDir), maxTotalBytes)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		return os.WriteFile(dst, data, mode)
	})
}

func installedSkillDirs(pluginDir string) []string {
	skillsRoot := filepath.Join(pluginDir, skillsSubdir)
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		cand := filepath.Join(skillsRoot, ent.Name())
		if info, sErr := os.Stat(filepath.Join(cand, "SKILL.md")); sErr == nil && !info.IsDir() {
			dirs = append(dirs, cand)
		}
	}
	slices.Sort(dirs)
	return dirs
}

// LoadAll reads and returns all valid installed plugins from stateDir/plugins.
func LoadAll(stateDir string) ([]InstalledPlugin, error) {
	pluginsRoot := paths.PluginsDir(stateDir)
	entries, err := os.ReadDir(pluginsRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []InstalledPlugin
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		pDir := filepath.Join(pluginsRoot, ent.Name())
		raw, err := os.ReadFile(filepath.Join(pDir, manifestFileName))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read plugin %q manifest: %w", ent.Name(), err)
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("parse plugin %q manifest: %w", ent.Name(), err)
		}
		m = normalizeManifest(m)
		if err := ValidateManifest(m); err != nil {
			return nil, fmt.Errorf("invalid installed plugin %q: %w", ent.Name(), err)
		}
		out = append(out, InstalledPlugin{
			Manifest:  m,
			Dir:       pDir,
			SkillDirs: installedSkillDirs(pDir),
		})
	}
	slices.SortFunc(out, func(a, b InstalledPlugin) int {
		return cmp.Compare(a.Manifest.Name, b.Manifest.Name)
	})
	return out, nil
}

// LoadOne reads and returns a single installed plugin by name.
func LoadOne(stateDir, name string) (InstalledPlugin, error) {
	clean := strings.ToLower(strings.TrimSpace(name))
	if !paths.NamePattern.MatchString(clean) {
		return InstalledPlugin{}, fmt.Errorf("invalid plugin name %q", name)
	}
	all, err := LoadAll(stateDir)
	if err != nil {
		return InstalledPlugin{}, err
	}
	for _, p := range all {
		if p.Manifest.Name == clean {
			return p, nil
		}
	}
	return InstalledPlugin{}, fmt.Errorf("plugin %q is not installed", clean)
}

func readAndValidateManifest(manifestOrDirPath string) (string, Manifest, error) {
	srcRoot, manifestPath, err := resolveManifestSource(manifestOrDirPath)
	if err != nil {
		return "", Manifest{}, err
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", Manifest{}, fmt.Errorf("parse plugin manifest: %w", err)
	}
	m = normalizeManifest(m)
	if err := ValidateManifest(m); err != nil {
		return "", Manifest{}, err
	}
	return srcRoot, m, nil
}

func checkEdgeSubdomainAvailable(stateDir string, m Manifest) error {
	if m.Edge == nil || m.Edge.Subdomain == "" {
		return nil
	}
	existing, err := LoadAll(stateDir)
	if err != nil {
		return err
	}
	for _, ex := range existing {
		if ex.Manifest.Name != m.Name && ex.Manifest.Edge != nil && ex.Manifest.Edge.Subdomain == m.Edge.Subdomain {
			return fmt.Errorf("edge subdomain %q is already claimed by plugin %q", m.Edge.Subdomain, ex.Manifest.Name)
		}
	}
	return nil
}

func resolveSkillDirs(srcRoot string, relSkills []string) ([]string, error) {
	out := make([]string, 0, len(relSkills))
	for _, relSkill := range relSkills {
		sd, err := resolveSkillSourceDir(srcRoot, relSkill)
		if err != nil {
			return nil, err
		}
		out = append(out, sd)
	}
	return out, nil
}

func stagePluginDir(manifestOrDirPath, dstDir string) (Manifest, error) {
	srcRoot, m, err := readAndValidateManifest(manifestOrDirPath)
	if err != nil {
		return Manifest{}, err
	}
	return stagePluginFromManifest(srcRoot, m, dstDir)
}

func stagePluginFromManifest(srcRoot string, m Manifest, dstDir string) (Manifest, error) {
	resolvedSkills, err := resolveSkillDirs(srcRoot, m.Skills)
	if err != nil {
		return Manifest{}, err
	}

	installedRelSkills := make([]string, 0, len(resolvedSkills))
	for _, srcSkillDir := range resolvedSkills {
		slug := filepath.Base(srcSkillDir)
		if err := copyTreeBounded(srcSkillDir, filepath.Join(dstDir, skillsSubdir, slug), maxPluginSkillFiles, maxPluginSkillBytes, 0, true); err != nil {
			return Manifest{}, err
		}
		installedRelSkills = append(installedRelSkills, "./"+skillsSubdir+"/"+slug)
	}
	m.Skills = installedRelSkills

	srcRuntime := filepath.Join(srcRoot, runtimeSubdir)
	if info, sErr := os.Stat(srcRuntime); sErr == nil && info.IsDir() {
		if err := copyTreeBounded(srcRuntime, filepath.Join(dstDir, runtimeSubdir), maxPluginRuntimeFiles, 0, maxPluginRuntimeBytes, false); err != nil {
			return Manifest{}, err
		}
	}
	if err := copyAndValidateSchemas(srcRoot, dstDir, m.Storage, m.Config); err != nil {
		return Manifest{}, err
	}

	outBytes, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return Manifest{}, err
	}
	outBytes = append(outBytes, '\n')
	if err := os.WriteFile(filepath.Join(dstDir, manifestFileName), outBytes, 0o600); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Install validates a manifest and installs the plugin, skills, and optional runtime directory under stateDir/plugins/<name>.
func Install(stateDir, manifestOrDirPath string) (InstalledPlugin, error) {
	srcRoot, m, err := readAndValidateManifest(manifestOrDirPath)
	if err != nil {
		return InstalledPlugin{}, err
	}
	if err := checkEdgeSubdomainAvailable(stateDir, m); err != nil {
		return InstalledPlugin{}, err
	}

	pluginsRoot := paths.PluginsDir(stateDir)
	if err := os.MkdirAll(pluginsRoot, 0o755); err != nil {
		return InstalledPlugin{}, err
	}
	tmpDir, err := os.MkdirTemp(pluginsRoot, ".install-"+m.Name+"-*")
	if err != nil {
		return InstalledPlugin{}, err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	m, err = stagePluginFromManifest(srcRoot, m, tmpDir)
	if err != nil {
		return InstalledPlugin{}, err
	}

	destDir := filepath.Join(pluginsRoot, m.Name)
	if prevState, sErr := os.ReadFile(filepath.Join(destDir, releaseStateFileName)); sErr == nil {
		_ = os.WriteFile(filepath.Join(tmpDir, releaseStateFileName), prevState, 0o600)
	}
	if err := os.RemoveAll(destDir); err != nil {
		return InstalledPlugin{}, err
	}
	if err := os.Rename(tmpDir, destDir); err != nil {
		return InstalledPlugin{}, err
	}
	cleanupTmp = false

	return InstalledPlugin{
		Manifest:  m,
		Dir:       destDir,
		SkillDirs: installedSkillDirs(destDir),
	}, nil
}

// PackLocalBundle validates and stages a local plugin manifest or directory into a gzipped tar archive.
func PackLocalBundle(manifestOrDirPath string) ([]byte, Manifest, error) {
	tmpDir, err := os.MkdirTemp("", "fleet-plugin-pack-*")
	if err != nil {
		return nil, Manifest{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	m, err := stagePluginDir(manifestOrDirPath, tmpDir)
	if err != nil {
		return nil, Manifest{}, err
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	walkErr := filepath.WalkDir(tmpDir, func(path string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed in plugin bundle (%s)", path)
		}
		rel, rErr := filepath.Rel(tmpDir, path)
		if rErr != nil || rel == "." {
			return rErr
		}
		posixRel := filepath.ToSlash(rel)
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{
				Name:     posixRel + "/",
				Mode:     0o755,
				Typeflag: tar.TypeDir,
			})
		}
		info, iErr := d.Info()
		if iErr != nil {
			return iErr
		}
		data, rErr := os.ReadFile(path)
		if rErr != nil {
			return rErr
		}
		mode := int64(0o644)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:     posixRel,
			Mode:     mode,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		if buf.Len() > maxReleaseTarBytes {
			return fmt.Errorf("plugin bundle exceeds %d byte limit", maxReleaseTarBytes)
		}
		return nil
	})
	if walkErr != nil {
		_ = tw.Close()
		_ = gz.Close()
		return nil, Manifest{}, walkErr
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return nil, Manifest{}, err
	}
	if err := gz.Close(); err != nil {
		return nil, Manifest{}, err
	}
	if buf.Len() > maxReleaseTarBytes {
		return nil, Manifest{}, fmt.Errorf("plugin bundle exceeds %d byte limit", maxReleaseTarBytes)
	}
	return buf.Bytes(), m, nil
}

// InstallFromBundle validates and installs a plugin from a gzipped tar archive stream.
func InstallFromBundle(stateDir string, r io.Reader) (InstalledPlugin, error) {
	if r == nil {
		return InstalledPlugin{}, errors.New("plugin bundle stream is required")
	}
	tmpDir, err := os.MkdirTemp("", "fleet-plugin-bundle-*")
	if err != nil {
		return InstalledPlugin{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	tarPath := filepath.Join(tmpDir, "bundle.tar.gz")
	out, err := os.OpenFile(tarPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return InstalledPlugin{}, err
	}
	n, copyErr := io.Copy(out, io.LimitReader(r, maxReleaseTarBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return InstalledPlugin{}, copyErr
	}
	if closeErr != nil {
		return InstalledPlugin{}, closeErr
	}
	if n > maxReleaseTarBytes {
		return InstalledPlugin{}, fmt.Errorf("plugin bundle exceeds %d byte limit", maxReleaseTarBytes)
	}

	extractDir := filepath.Join(tmpDir, "extract")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return InstalledPlugin{}, err
	}
	extractedRoot, err := extractTarGzSafe(tarPath, extractDir)
	if err != nil {
		return InstalledPlugin{}, err
	}
	return Install(stateDir, extractedRoot)
}

// UpdateManifestSecretsTarget persists custom --vault / --item overrides into an installed plugin manifest.
func UpdateManifestSecretsTarget(stateDir, name, vault, item string) error {
	if strings.TrimSpace(vault) == "" && strings.TrimSpace(item) == "" {
		return nil
	}
	inst, err := LoadOne(stateDir, name)
	if err != nil {
		return err
	}
	if inst.Manifest.Secrets == nil {
		return nil
	}
	if v := strings.TrimSpace(vault); v != "" {
		inst.Manifest.Secrets.Vault = v
	}
	if it := strings.TrimSpace(item); it != "" {
		inst.Manifest.Secrets.Item = it
	}
	return persistManifestSource(inst.Dir, inst.Manifest)
}

// AddManifestSecretsProfiles merges profile names into an installed plugin manifest's secrets.profiles list.
func AddManifestSecretsProfiles(stateDir, name string, profiles ...string) error {
	norm := normalizeStringList(profiles)
	if len(norm) == 0 {
		return nil
	}
	for _, p := range norm {
		if !profileNamePattern.MatchString(p) {
			return fmt.Errorf("invalid secrets profile %q", p)
		}
	}
	inst, err := LoadOne(stateDir, name)
	if err != nil {
		return err
	}
	if inst.Manifest.Secrets == nil {
		return fmt.Errorf("plugin %q does not declare a secrets schema", inst.Manifest.Name)
	}
	merged := append(slices.Clone(inst.Manifest.Secrets.Profiles), norm...)
	inst.Manifest.Secrets.Profiles = normalizeStringList(merged)
	return persistManifestSource(inst.Dir, inst.Manifest)
}

// Remove deletes an installed plugin directory from stateDir/plugins/<name>.
func Remove(stateDir, name string) error {
	clean := strings.ToLower(strings.TrimSpace(name))
	if !paths.NamePattern.MatchString(clean) {
		return fmt.Errorf("invalid plugin name %q", name)
	}
	destDir := filepath.Join(paths.PluginsDir(stateDir), clean)
	if _, err := os.Stat(destDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("plugin %q is not installed", clean)
		}
		return err
	}
	return os.RemoveAll(destDir)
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
