package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func (d *Daemon) callGatewaySkill(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[struct {
		Action    string `json:"action"`
		Slug      string `json:"slug"`
		Name      string `json:"name"`
		File      string `json:"file"`
		SessionID string `json:"session_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	slug := strings.TrimSpace(cmp.Or(a.Slug, a.Name))
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if action == "" {
		if slug != "" {
			action = "read"
		} else {
			action = "list"
		}
	}
	switch action {
	case "list":
		return d.callGatewaySkillList(d.callerRepoSlug(ctx, meta, a.SessionID)), nil
	case "read":
		return d.callGatewaySkillRead(slug, a.File)
	default:
		return nil, fmt.Errorf("unknown fleet_skill action %q", action)
	}
}

func (d *Daemon) callGatewaySkillList(callerRepo string) map[string]any {
	d.gatewayMu.RLock()
	skillsCopy := make([]agents.SkillBundle, 0, len(d.skills))
	for _, sk := range d.skills {
		skillsCopy = append(skillsCopy, sk)
	}
	effTags := slices.Clone(d.effectiveTags)
	d.gatewayMu.RUnlock()

	type skillSummary struct {
		Name            string   `json:"name"`
		Description     string   `json:"description,omitempty"`
		Delivery        string   `json:"delivery"`
		Core            bool     `json:"core,omitempty"`
		Repos           []string `json:"repos,omitempty"`
		MCPServers      []string `json:"mcp_servers,omitempty"`
		LocalMCPServers []string `json:"local_mcp_servers,omitempty"`
		MissingMCPs     []string `json:"missing_mcps,omitempty"`
		Files           []string `json:"files,omitempty"`
	}
	slices.SortFunc(skillsCopy, func(x, y agents.SkillBundle) int {
		rx := callerRepo != "" && slices.Contains(x.Repos, callerRepo)
		ry := callerRepo != "" && slices.Contains(y.Repos, callerRepo)
		if rx != ry {
			if rx {
				return -1
			}
			return 1
		}
		return strings.Compare(x.Name, y.Name)
	})
	items := make([]skillSummary, 0, len(skillsCopy))
	for _, sk := range skillsCopy {
		files := make([]string, 0, len(sk.Files))
		for _, f := range sk.Files {
			files = append(files, f.Path)
		}
		items = append(items, skillSummary{
			Name:            sk.Name,
			Description:     sk.Description,
			Delivery:        sk.Delivery,
			Core:            sk.Core,
			Repos:           sk.Repos,
			MCPServers:      sk.MCPServers,
			LocalMCPServers: sk.LocalMCPServers,
			MissingMCPs:     sk.MissingMCPs,
			Files:           files,
		})
	}
	return map[string]any{"effective_tags": effTags, "skills": items}
}

func (d *Daemon) callGatewaySkillRead(slug, reqFile string) (any, error) {
	if slug == "" {
		return nil, errors.New("slug is required for action='read'")
	}
	d.gatewayMu.RLock()
	sk, ok := d.skills[slug]
	toolsCopy := slices.Clone(d.tools)
	d.gatewayMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("skill %q is not synced to this node", slug)
	}
	files := make([]string, 0, len(sk.Files))
	for _, f := range sk.Files {
		files = append(files, f.Path)
	}
	content := sk.Content
	targetFile := "SKILL.md"
	if rel := strings.TrimSpace(reqFile); rel != "" && rel != "SKILL.md" {
		clean := filepath.ToSlash(filepath.Clean(rel))
		found := false
		for _, f := range sk.Files {
			if f.Path == clean {
				content = f.Content
				targetFile = clean
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("file %q not found in skill %q", rel, slug)
		}
	}
	mcpTools := make([]agents.ToolCatalogEntry, 0)
	if len(sk.MCPServers) > 0 {
		want := make(map[string]bool, len(sk.MCPServers))
		for _, s := range sk.MCPServers {
			want[strings.ToLower(s)] = true
		}
		for _, t := range toolsCopy {
			if want[strings.ToLower(t.ServerName)] {
				mcpTools = append(mcpTools, t)
			}
		}
	}
	return map[string]any{
		"name":              sk.Name,
		"description":       sk.Description,
		"delivery":          sk.Delivery,
		"bundle_dir":        filepath.Join(d.effectiveSkillsDir(), slug),
		"file":              targetFile,
		"files":             files,
		"content":           content,
		"mcp_servers":       sk.MCPServers,
		"local_mcp_servers": sk.LocalMCPServers,
		"missing_mcps":      sk.MissingMCPs,
		"mcp_tools":         mcpTools,
	}, nil
}

func (d *Daemon) listSkillResources() []map[string]any {
	d.gatewayMu.RLock()
	defer d.gatewayMu.RUnlock()
	names := make([]string, 0, len(d.skills))
	for k := range d.skills {
		names = append(names, k)
	}
	slices.Sort(names)
	out := make([]map[string]any, 0, len(names))
	for _, k := range names {
		sk := d.skills[k]
		out = append(out, map[string]any{
			"uri":         "fleet://skills/" + sk.Name,
			"name":        sk.Name,
			"description": sk.Description,
			"mimeType":    "text/markdown",
		})
	}
	return out
}

func (d *Daemon) readSkillResource(uri string) ([]map[string]any, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(uri), "fleet://skills/")
	if !ok || rest == "" {
		return nil, fmt.Errorf("invalid resource URI %q", uri)
	}
	slug, rel, hasRel := strings.Cut(rest, "/")
	d.gatewayMu.RLock()
	sk, found := d.skills[slug]
	d.gatewayMu.RUnlock()
	if !found {
		return nil, fmt.Errorf("skill %q not found", slug)
	}
	text := sk.Content
	if hasRel && rel != "" && rel != "SKILL.md" {
		matched := false
		for _, f := range sk.Files {
			if f.Path == rel {
				text = f.Content
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("skill file %q not found", rel)
		}
	}
	return []map[string]any{{
		"uri":      uri,
		"mimeType": "text/markdown",
		"text":     text,
	}}, nil
}
