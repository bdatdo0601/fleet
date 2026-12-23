package plugins

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
)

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

func validatePluginTooling(name string, m Manifest) error {
	if err := validateToolProvider(m.ToolProvider); err != nil {
		return err
	}
	if err := validatePacks(m.Packs); err != nil {
		return err
	}
	if err := validateMCPConfig(m.MCP, "mcp"); err != nil {
		return err
	}
	return validateNamedMCPServers(name, m.MCP, m.MCPServers)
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
	if err := validatePluginTooling(name, m); err != nil {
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
	if err := validateWikiConfig(m.Wiki); err != nil {
		return err
	}
	hasUpstream := m.Service != nil && strings.TrimSpace(m.Service.Upstream) != ""
	if err := validateObservabilityConfig(m.Observability, hasUpstream); err != nil {
		return err
	}
	if err := validatePrerequisites(m.Prerequisites); err != nil {
		return err
	}
	if err := validateRunAs(m.RunAs, m.Prerequisites); err != nil {
		return err
	}
	if err := validateManifestActions(m.Actions); err != nil {
		return err
	}
	return nil
}

var actionIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,79}$`)

func validateManifestActions(actions []ActionManifest) error {
	if len(actions) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(actions))
	for i, a := range actions {
		id := strings.ToLower(strings.TrimSpace(a.ID))
		if !actionIDPattern.MatchString(id) {
			return fmt.Errorf("invalid actions[%d].id %q (must match ^[a-z0-9][a-z0-9._-]{1,79}$)", i, a.ID)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("duplicate actions[%d].id %q", i, id)
		}
		seen[id] = struct{}{}
		if strings.TrimSpace(a.Label) == "" {
			return fmt.Errorf("actions[%d].label is required", i)
		}
		if strings.TrimSpace(a.Trigger) == "" {
			return fmt.Errorf("actions[%d].trigger is required", i)
		}
		if strings.TrimSpace(a.TargetRef) == "" {
			return fmt.Errorf("actions[%d].target_ref is required", i)
		}
		switch cmp.Or(strings.ToLower(strings.TrimSpace(a.TargetKind)), "mcp") {
		case "mcp", "http":
		default:
			return fmt.Errorf("actions[%d].target_kind %q must be mcp or http", i, a.TargetKind)
		}
		switch cmp.Or(strings.ToLower(strings.TrimSpace(a.ExecutionPolicy)), "confirm") {
		case "auto", "confirm", "form":
		default:
			return fmt.Errorf("actions[%d].execution_policy %q must be auto, confirm, or form", i, a.ExecutionPolicy)
		}
		switch cmp.Or(strings.ToLower(strings.TrimSpace(a.TranscriptMode)), "compact_log") {
		case "silent_toast", "compact_log":
		default:
			return fmt.Errorf("actions[%d].transcript_mode %q must be silent_toast or compact_log", i, a.TranscriptMode)
		}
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

func validateRunAs(runAs string, prereqs []PrerequisiteSpec) error {
	switch strings.ToLower(strings.TrimSpace(runAs)) {
	case "", PluginRunAsPlugins:
		return nil
	case PluginRunAsOwner:
		for _, pr := range prereqs {
			kind := strings.ToLower(strings.TrimSpace(pr.Kind))
			if kind == PrereqKindMacOSFullDiskAccess || kind == PrereqKindMacOSAutomation {
				return nil
			}
		}
		return errors.New("run_as \"owner\" requires a macos_full_disk_access or macos_automation prerequisite")
	default:
		return fmt.Errorf("unsupported run_as %q (expected %q or %q)", runAs, PluginRunAsPlugins, PluginRunAsOwner)
	}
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

func validateWikiConfig(w *WikiConfig) error {
	if w == nil {
		return nil
	}
	id := strings.ToLower(strings.TrimSpace(w.ID))
	if !paths.NamePattern.MatchString(id) {
		return fmt.Errorf("invalid wiki.id %q (must match %s)", w.ID, paths.NamePattern.String())
	}
	if id == "agent" || id == "primary" {
		return fmt.Errorf("wiki.id %q is reserved", id)
	}
	switch strings.ToLower(strings.TrimSpace(w.TrustProfile)) {
	case "", "personal", "work", "shared":
	default:
		return fmt.Errorf("unsupported wiki.trust_profile %q (expected personal, work, or shared)", w.TrustProfile)
	}
	domain := strings.TrimSpace(w.Domain)
	if domain == "" {
		return errors.New("wiki.domain is required")
	}
	if utf8.RuneCountInString(domain) > 500 {
		return fmt.Errorf("wiki.domain exceeds 500 characters")
	}
	if err := validateLoopbackHTTPURL(w.SearchURL, "wiki.search_url"); err != nil {
		return err
	}
	if strings.TrimSpace(w.IndexURL) != "" {
		if err := validateLoopbackHTTPURL(w.IndexURL, "wiki.index_url"); err != nil {
			return err
		}
	}
	if strings.TrimSpace(w.IngestURL) != "" {
		if err := validateLoopbackHTTPURL(w.IngestURL, "wiki.ingest_url"); err != nil {
			return err
		}
	}
	return nil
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
