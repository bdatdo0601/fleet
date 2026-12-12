package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

// PluginSkillBundle holds a read-only skill bundle loaded from an installed plugin.
type PluginSkillBundle struct {
	Slug            string            `json:"slug"`
	PluginName      string            `json:"plugin_name"`
	Exposure        string            `json:"exposure,omitempty"`
	RequirePersonal *bool             `json:"require_personal,omitempty"`
	Content         string            `json:"content"`
	Files           map[string]string `json:"files,omitempty"`
}

// PluginSnapshot captures installed plugin manifests (redacted of secrets/AWS metadata) and skill bundles.
type PluginSnapshot struct {
	Plugins []plugins.Manifest  `json:"plugins"`
	Skills  []PluginSkillBundle `json:"skills,omitempty"`
}

// PluginLoaderFunc fetches the current PluginSnapshot from owner state (locally or via fleet-rpc.sock).
type PluginLoaderFunc func(ctx context.Context) (PluginSnapshot, error)

// BuildLocalPluginSnapshot loads installed plugins from stateDir and packages sanitized manifests and skill bundles.
func BuildLocalPluginSnapshot(stateDir string) (PluginSnapshot, error) {
	if strings.TrimSpace(stateDir) == "" {
		return PluginSnapshot{}, nil
	}
	installed, err := plugins.LoadAll(stateDir)
	if err != nil {
		return PluginSnapshot{}, err
	}
	snap := PluginSnapshot{
		Plugins: make([]plugins.Manifest, 0, len(installed)),
	}
	seenSkills := make(map[string]bool)
	for _, p := range installed {
		mf := p.Manifest
		// Never forward 1Password secret specs or AWS provisioning metadata to fleet-assistant.
		mf.Secrets = nil
		mf.AWS = nil
		snap.Plugins = append(snap.Plugins, mf)

		for _, dir := range p.SkillDirs {
			slug := strings.ToLower(strings.TrimSpace(filepath.Base(dir)))
			if !skillSlugRE.MatchString(slug) || seenSkills[slug] {
				continue
			}
			content, rErr := readExtraSkillFile(dir, "SKILL.md")
			if rErr != nil {
				continue
			}
			totalBytes := len(content)
			var files map[string]string
			for _, rel := range listFilesInSkillDir(dir) {
				if len(files)+1 >= maxSkillBundleFiles {
					break
				}
				txt, fErr := readExtraSkillFile(dir, rel)
				if fErr != nil || totalBytes+len(txt) > maxSkillBundleBytes {
					continue
				}
				totalBytes += len(txt)
				if files == nil {
					files = make(map[string]string)
				}
				files[rel] = txt
			}
			seenSkills[slug] = true
			snap.Skills = append(snap.Skills, PluginSkillBundle{
				Slug:       slug,
				PluginName: p.Manifest.Name,
				Exposure:   defaultPluginSkillScope(p.Manifest),
				Content:    content,
				Files:      files,
			})
		}
	}
	return snap, nil
}

// MergePluginManifestInboxSources appends plugin-owned push_sources and pull_sources from manifests
// without overwriting any explicitly configured user inbox source of the same name.
func MergePluginManifestInboxSources(in EventInboxConfig, manifests []plugins.Manifest) EventInboxConfig {
	out := normalizeEventInboxConfig(in)
	if len(manifests) == 0 {
		return out
	}
	if out.Sources != nil {
		out.Sources = maps.Clone(out.Sources)
	}
	if out.PullSources != nil {
		out.PullSources = slices.Clone(out.PullSources)
	}
	seenPull := make(map[string]bool, len(out.PullSources))
	for _, ps := range out.PullSources {
		if k := strings.ToLower(strings.TrimSpace(ps.Name)); k != "" {
			seenPull[k] = true
		}
	}
	for _, mf := range manifests {
		if mf.Events == nil {
			continue
		}
		for _, ps := range mf.Events.PushSources {
			key := strings.ToLower(strings.TrimSpace(ps.Name))
			if key == "" {
				continue
			}
			if _, exists := out.Sources[key]; exists {
				continue
			}
			if out.Sources == nil {
				out.Sources = make(map[string]InboxSourceConfig)
			}
			out.Sources[key] = InboxSourceConfig{
				Kind:               cmp.Or(ps.Kind, "plugin_webhook"),
				PluginName:         mf.Name,
				Enabled:            cloneBoolPtr(ps.Enabled, nil),
				WebhookSecretOPRef: ps.WebhookSecretOPRef,
				AllowUnsigned:      ps.AllowUnsigned,
				ForwardURL:         ps.ForwardURL,
				ForwardOnly:        ps.ForwardOnly,
				DefaultChannel:     ps.DefaultChannel,
			}
		}
		for _, ps := range mf.Events.PullSources {
			key := strings.ToLower(strings.TrimSpace(ps.Name))
			if key == "" || seenPull[key] {
				continue
			}
			seenPull[key] = true
			interval := ps.IntervalMinutes
			if interval <= 0 {
				interval = DefaultPullSourceIntervalMinutes
			}
			out.PullSources = append(out.PullSources, PullSourceConfig{
				Name:            key,
				Kind:            ps.Kind,
				PluginName:      mf.Name,
				Enabled:         cloneBoolPtr(ps.Enabled, nil),
				IntervalMinutes: interval,
				TokenOPRef:      ps.TokenOPRef,
				URL:             ps.URL,
				DefaultChannel:  ps.DefaultChannel,
				Prompt:          ps.Prompt,
			})
		}
	}
	return normalizeEventInboxConfig(out)
}

func defaultPluginSkillScope(mf plugins.Manifest) string {
	servers := mf.ActiveMCPServersForOS(runtime.GOOS)
	if len(servers) == 0 {
		servers = mf.AllMCPServers()
	}
	if len(servers) == 0 {
		return ""
	}
	allAssistantOnly := true
	for _, srv := range servers {
		exp := assistantExposureOrDefault(srv.Exposure)
		if exp == ExposureAllDevices {
			return ""
		}
		if exp == ExposureTagged && srv.RequirePersonal != nil && !*srv.RequirePersonal {
			return ""
		}
		if exp != ExposureAssistantOnly {
			allAssistantOnly = false
		}
	}
	if allAssistantOnly {
		return ExposureAssistantOnly
	}
	return ExposurePersonalDevices
}

func assistantExposureOrDefault(raw string) string {
	return NormalizeExposure(cmp.Or(raw, ExposurePersonalDevices))
}

// MergePluginManifestMCPServers appends enabled MCPServerConfig entries from manifests
// without overwriting any explicitly configured MCP server of the same name.
func MergePluginManifestMCPServers(servers []MCPServerConfig, manifests []plugins.Manifest) []MCPServerConfig {
	out := normalizeMCPServers(servers)
	if len(manifests) == 0 {
		return out
	}
	seen := make(map[string]bool, len(out))
	for _, s := range out {
		if s.Name != "" {
			seen[s.Name] = true
		}
	}
	for _, mf := range manifests {
		for _, srv := range mf.ActiveMCPServersForOS(runtime.GOOS) {
			name := strings.ToLower(strings.TrimSpace(srv.Name))
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, NormalizeMCPServerConfig(MCPServerConfig{
				Name:                 name,
				Transport:            srv.Transport,
				URL:                  srv.URL,
				Enabled:              true,
				Exposure:             cmp.Or(srv.Exposure, ExposurePersonalDevices),
				FleetTags:            srv.Tags,
				RequirePersonal:      cloneBoolPtr(srv.RequirePersonal, nil),
				FleetRepos:           srv.Repos,
				LoadMode:             srv.LoadMode,
				ApprovalPolicy:       srv.ApprovalPolicy,
				RequireApprovalTools: srv.RequireApprovalTools,
			}))
		}
	}
	return out
}

func pluginSnapshotFingerprint(snap PluginSnapshot) string {
	b, err := json.Marshal(snap)
	if err != nil {
		return ""
	}
	return string(b)
}
