package plugins

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ToolProviderConfig declares how a daemon plugin exposes tools to the Fleet Tool Plane.
type ToolProviderConfig struct {
	Protocol    string `json:"protocol"`               // mcp-http | mcp-stdio
	Endpoint    string `json:"endpoint,omitempty"`     // loopback URL or path relative to service.upstream
	RefreshPath string `json:"refresh_path,omitempty"` // optional push refresh endpoint
}

// PackTagSelector defines a boolean tag expression for Skill Pack exposure.
type PackTagSelector struct {
	Any []string `json:"any,omitempty"`
	All []string `json:"all,omitempty"`
	Not []string `json:"not,omitempty"`
}

// PackExposureConfig declares default Cedar exposure metadata for one Skill Pack.
type PackExposureConfig struct {
	Profile string          `json:"profile,omitempty"` // personal | work | any
	Tags    PackTagSelector `json:"tags"`
	Repos   []string        `json:"repos,omitempty"`
}

// PackApprovalRule declares a single tool approval override inside a pack manifest.
type PackApprovalRule struct {
	Tool   string `json:"tool"`
	When   string `json:"when,omitempty"`   // optional Cedar condition on context.args
	Action string `json:"action,omitempty"` // allow | ask | deny
}

// PackApprovalConfig declares default approval posture for tools inside a Skill Pack.
type PackApprovalConfig struct {
	Default              string             `json:"default,omitempty"` // never | writes_only | always
	RequireApprovalTools []string           `json:"require_approval_tools,omitempty"`
	Rules                []PackApprovalRule `json:"rules,omitempty"`
}

// PackManifest declares one independently filterable Skill Pack provided by a plugin.
type PackManifest struct {
	Slug        string             `json:"slug"`
	Description string             `json:"description,omitempty"`
	SkillDir    string             `json:"skill_dir,omitempty"`
	Endpoint    string             `json:"endpoint,omitempty"`
	MatchTools  []string           `json:"match_tools,omitempty"`
	Exposure    PackExposureConfig `json:"exposure"`
	Approval    PackApprovalConfig `json:"approval"`
	OS          []string           `json:"os,omitempty"`
}

var packSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func normalizeToolProvider(tp *ToolProviderConfig, svc *ServiceConfig) *ToolProviderConfig {
	if tp == nil {
		return nil
	}
	out := *tp
	out.Protocol = cmp.Or(strings.ToLower(strings.TrimSpace(out.Protocol)), "mcp-http")
	out.Endpoint = strings.TrimSpace(out.Endpoint)
	if out.Endpoint != "" && strings.HasPrefix(out.Endpoint, "/") && svc != nil && svc.Upstream != "" {
		out.Endpoint = strings.TrimRight(svc.Upstream, "/") + out.Endpoint
	}
	out.RefreshPath = strings.TrimSpace(out.RefreshPath)
	return &out
}

func normalizePacks(packs []PackManifest, svc *ServiceConfig, tp *ToolProviderConfig) []PackManifest {
	if len(packs) == 0 {
		return nil
	}
	out := make([]PackManifest, 0, len(packs))
	for _, pk := range packs {
		pk.Slug = strings.ToLower(strings.TrimSpace(pk.Slug))
		pk.Description = strings.TrimSpace(pk.Description)
		pk.SkillDir = strings.TrimPrefix(strings.TrimSpace(pk.SkillDir), "./")
		pk.Endpoint = strings.TrimSpace(pk.Endpoint)
		if pk.Endpoint != "" && strings.HasPrefix(pk.Endpoint, "/") && svc != nil && svc.Upstream != "" {
			pk.Endpoint = strings.TrimRight(svc.Upstream, "/") + pk.Endpoint
		} else if pk.Endpoint == "" && tp != nil && tp.Endpoint != "" {
			pk.Endpoint = tp.Endpoint
		}
		pk.MatchTools = normalizeStringList(pk.MatchTools)
		pk.OS = normalizeStringList(pk.OS)
		pk.Exposure.Profile = cmp.Or(strings.ToLower(strings.TrimSpace(pk.Exposure.Profile)), "personal")
		pk.Exposure.Tags.Any = normalizeStringList(pk.Exposure.Tags.Any)
		pk.Exposure.Tags.All = normalizeStringList(pk.Exposure.Tags.All)
		pk.Exposure.Tags.Not = normalizeStringList(pk.Exposure.Tags.Not)
		pk.Exposure.Repos = normalizeStringList(pk.Exposure.Repos)
		pk.Approval.Default = cmp.Or(strings.ToLower(strings.TrimSpace(pk.Approval.Default)), "writes_only")
		pk.Approval.RequireApprovalTools = normalizeStringList(pk.Approval.RequireApprovalTools)
		for i := range pk.Approval.Rules {
			pk.Approval.Rules[i].Tool = strings.TrimSpace(pk.Approval.Rules[i].Tool)
			pk.Approval.Rules[i].When = strings.TrimSpace(pk.Approval.Rules[i].When)
			pk.Approval.Rules[i].Action = cmp.Or(strings.ToLower(strings.TrimSpace(pk.Approval.Rules[i].Action)), "ask")
		}
		out = append(out, pk)
	}
	return out
}

func validateToolProvider(tp *ToolProviderConfig) error {
	if tp == nil {
		return nil
	}
	switch tp.Protocol {
	case "mcp-http", "mcp-stdio":
	default:
		return fmt.Errorf("invalid tool_provider.protocol %q (expected mcp-http or mcp-stdio)", tp.Protocol)
	}
	if tp.Protocol == "mcp-http" && tp.Endpoint != "" && !strings.HasPrefix(tp.Endpoint, "/") {
		if err := validateLoopbackHTTPURL(tp.Endpoint, "tool_provider.endpoint"); err != nil {
			return err
		}
	}
	return nil
}

func validatePacks(packs []PackManifest) error {
	if len(packs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(packs))
	for i, pk := range packs {
		if !packSlugPattern.MatchString(pk.Slug) {
			return fmt.Errorf("invalid packs[%d].slug %q", i, pk.Slug)
		}
		if seen[pk.Slug] {
			return fmt.Errorf("duplicate packs[%d].slug %q", i, pk.Slug)
		}
		seen[pk.Slug] = true
		if pk.Endpoint != "" && !strings.HasPrefix(pk.Endpoint, "/") {
			if err := validateLoopbackHTTPURL(pk.Endpoint, fmt.Sprintf("packs[%d].endpoint", i)); err != nil {
				return err
			}
		}
		if strings.Contains(pk.SkillDir, "..") {
			return fmt.Errorf("packs[%d].skill_dir must stay inside plugin dir", i)
		}
		switch pk.Exposure.Profile {
		case "", "personal", "work", "any":
		default:
			return fmt.Errorf("invalid packs[%d].exposure.profile %q (expected personal, work, or any)", i, pk.Exposure.Profile)
		}
		switch pk.Approval.Default {
		case "", "never", "writes_only", "always":
		default:
			return fmt.Errorf("invalid packs[%d].approval.default %q (expected never, writes_only, or always)", i, pk.Approval.Default)
		}
		for j, r := range pk.Approval.Rules {
			if strings.TrimSpace(r.Tool) == "" {
				return errors.New("approval rule tool is required")
			}
			switch r.Action {
			case "allow", "ask", "deny":
			default:
				return fmt.Errorf("invalid packs[%d].approval.rules[%d].action %q", i, j, r.Action)
			}
		}
	}
	return nil
}

// EffectivePacks returns the plugin's declared Manifest v2 packs, or synthesizes packs from legacy mcp/mcp_servers if absent.
func (m Manifest) EffectivePacks() []PackManifest {
	if len(m.Packs) > 0 {
		return m.Packs
	}
	var out []PackManifest
	for _, srv := range m.AllMCPServers() {
		profile := "personal"
		switch strings.ToLower(strings.TrimSpace(srv.Exposure)) {
		case "all_devices":
			profile = "any"
		case "tagged":
			if srv.RequirePersonal != nil && !*srv.RequirePersonal {
				profile = "any"
			}
		}
		ap := "writes_only"
		switch strings.ToLower(strings.TrimSpace(srv.ApprovalPolicy)) {
		case "none":
			ap = "never"
		case "all":
			ap = "always"
		}
		out = append(out, PackManifest{
			Slug:     srv.Name,
			Endpoint: srv.URL,
			OS:       srv.OS,
			Exposure: PackExposureConfig{
				Profile: profile,
				Tags:    PackTagSelector{Any: srv.Tags},
				Repos:   srv.Repos,
			},
			Approval: PackApprovalConfig{
				Default:              ap,
				RequireApprovalTools: srv.RequireApprovalTools,
			},
		})
	}
	return out
}
