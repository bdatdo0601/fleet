package plugins

import (
	"cmp"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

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
	m.RunAs = strings.ToLower(strings.TrimSpace(m.RunAs))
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
		edge := normalizeEdgeConfig(*m.Edge)
		m.Edge = &edge
	}
	m.ToolProvider = normalizeToolProvider(m.ToolProvider, m.Service)
	m.Packs = normalizePacks(m.Packs, m.Service, m.ToolProvider)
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
	if m.Wiki != nil {
		wk := *m.Wiki
		wk.ID = strings.ToLower(strings.TrimSpace(wk.ID))
		wk.Name = cmp.Or(strings.TrimSpace(wk.Name), wk.ID)
		wk.TrustProfile = cmp.Or(strings.ToLower(strings.TrimSpace(wk.TrustProfile)), "personal")
		wk.Domain = strings.TrimSpace(wk.Domain)
		wk.SearchURL = strings.TrimSpace(wk.SearchURL)
		wk.IndexURL = strings.TrimSpace(wk.IndexURL)
		wk.IngestURL = strings.TrimSpace(wk.IngestURL)
		m.Wiki = &wk
	}
	m.Observability = normalizeObservabilityConfig(m.Observability)
	m.Prerequisites = normalizeManifestPrerequisites(m.Prerequisites)
	m.Actions = normalizeManifestActions(m.Name, m.Actions)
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

func normalizeManifestActions(pluginName string, in []ActionManifest) []ActionManifest {
	if len(in) == 0 {
		return in
	}
	out := make([]ActionManifest, 0, len(in))
	for _, a := range in {
		a.ID = strings.ToLower(strings.TrimSpace(a.ID))
		if a.ID != "" && !strings.Contains(a.ID, ".") && pluginName != "" {
			a.ID = pluginName + "." + a.ID
		}
		a.Label = strings.TrimSpace(a.Label)
		a.Description = strings.TrimSpace(a.Description)
		a.Trigger = strings.TrimSpace(a.Trigger)
		a.UIDSL = strings.TrimSpace(a.UIDSL)
		a.TargetKind = cmp.Or(strings.ToLower(strings.TrimSpace(a.TargetKind)), "mcp")
		a.TargetRef = strings.TrimSpace(a.TargetRef)
		a.ExecutionPolicy = cmp.Or(strings.ToLower(strings.TrimSpace(a.ExecutionPolicy)), "confirm")
		a.TranscriptMode = cmp.Or(strings.ToLower(strings.TrimSpace(a.TranscriptMode)), "compact_log")
		if len(a.Examples) > 0 {
			exs := make([]string, 0, len(a.Examples))
			for _, ex := range a.Examples {
				if trimmed := strings.TrimSpace(ex); trimmed != "" {
					exs = append(exs, trimmed)
				}
			}
			a.Examples = exs
		}
		out = append(out, a)
	}
	return out
}
