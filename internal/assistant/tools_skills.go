package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
)

const maxActivatedMCPSignatures = 25

type activatedMCPInfo struct {
	Name       string   `json:"name"`
	Status     string   `json:"status"`
	ToolCount  int      `json:"tool_count,omitempty"`
	Tools      []string `json:"tools,omitempty"`
	Signatures []string `json:"signatures,omitempty"`
	Error      string   `json:"error,omitempty"`
	NextStep   string   `json:"next_step,omitempty"`
}

type skillReadResult struct {
	Skill
	ActivatedMCPServers []activatedMCPInfo `json:"activated_mcp_servers,omitempty"`
}

func (e *Engine) activateAndLoadMCPServers(ctx context.Context, tctx *toolExecContext, requested []string) []activatedMCPInfo {
	if len(requested) == 0 {
		return nil
	}
	byName := make(map[string]MCPServerConfig)
	for _, raw := range e.EffectiveMCPServers() {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name != "" {
			byName[srv.Name] = srv
		}
	}
	var channelID, topicID string
	var widgets *[]WidgetPayload
	var toolsDirty *atomic.Bool
	if tctx != nil {
		channelID = tctx.ChannelID
		topicID = tctx.TopicID
		widgets = tctx.Widgets
		toolsDirty = tctx.ToolsDirty
	}
	seen := make(map[string]bool, len(requested))
	out := make([]activatedMCPInfo, 0, len(requested))
	for _, rawName := range requested {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		srv, ok := byName[name]
		if !ok {
			out = append(out, activatedMCPInfo{Name: name, Status: "not_found", Error: fmt.Sprintf("MCP server %q not configured", name)})
			continue
		}
		if !srv.Enabled {
			out = append(out, activatedMCPInfo{Name: name, Status: "disabled", Error: fmt.Sprintf("MCP server %q is disabled", name)})
			continue
		}
		if e.mcp == nil {
			out = append(out, activatedMCPInfo{Name: name, Status: "error", Error: "MCP manager unavailable"})
			continue
		}
		if srv.OAuth != nil && srv.OAuth.Enabled && e.mcp.OAuth() != nil && !e.mcp.OAuth().TokenStatus(srv.Name).Authorized && srv.OAuth.RefreshTokenOPRef == "" {
			if widgets != nil {
				appendWidget(widgets, buildMCPOAuthWidget(srv, MCPOAuthStatus{}))
			}
			out = append(out, activatedMCPInfo{
				Name:     srv.Name,
				Status:   "oauth_required",
				NextStep: fmt.Sprintf("Use the in-chat Connect OAuth card, click Connect OAuth in Settings, or run 'fleet assistant mcp-auth %s' on your Mac.", srv.Name),
			})
			continue
		}
		e.activateMCPServers(channelID, topicID, []string{srv.Name})
		if toolsDirty != nil {
			toolsDirty.Store(true)
		}
		conn, err := e.mcp.ensureConn(ctx, srv.Name)
		if err != nil {
			out = append(out, activatedMCPInfo{Name: srv.Name, Status: "error", Error: err.Error()})
			continue
		}
		tools := conn.snapshotTools()
		toolNames := make([]string, 0, len(tools))
		sigs := make([]string, 0, min(len(tools), maxActivatedMCPSignatures))
		for _, t := range tools {
			toolNames = append(toolNames, t.RemoteName)
			if len(sigs) < maxActivatedMCPSignatures {
				ns, method, callPath := splitToolNamespace(t.FullName)
				sigs = append(sigs, formatCompactSignature(codeCatalogEntry{
					Name:       t.FullName,
					Namespace:  ns,
					Method:     method,
					CallPath:   callPath,
					Parameters: t.InputSchema,
				}, "python"))
			}
		}
		out = append(out, activatedMCPInfo{
			Name:       srv.Name,
			Status:     "active",
			ToolCount:  len(tools),
			Tools:      toolNames,
			Signatures: sigs,
		})
	}
	return out
}

func (e *Engine) execSkillReadTool(ctx context.Context, v *Vault, args map[string]any, tctx *toolExecContext) (any, error) {
	slug := strArg(args, "name")
	if file := strArg(args, "file"); file != "" {
		content, err := v.ReadSkillFile(slug, file)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"name": slug, "file": file, "content": content}
		if sk, gErr := v.GetSkill(slug); gErr == nil && len(sk.MCPServers) > 0 {
			if activated := e.activateAndLoadMCPServers(ctx, tctx, sk.MCPServers); len(activated) > 0 {
				out["activated_mcp_servers"] = activated
			}
		}
		return out, nil
	}
	sk, err := v.GetSkill(slug)
	if err != nil {
		return nil, err
	}
	if len(sk.MCPServers) == 0 {
		return sk, nil
	}
	activated := e.activateAndLoadMCPServers(ctx, tctx, sk.MCPServers)
	return skillReadResult{Skill: sk, ActivatedMCPServers: activated}, nil
}

func (e *Engine) dispatchSkillTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "skill_list":
		v, err := e.vault()
		if err != nil {
			return nil, err
		}
		return v.ListSkills()
	case "skill_read":
		v, err := e.vault()
		if err != nil {
			return nil, err
		}
		return e.execSkillReadTool(ctx, v, args, tctx)
	case "skill_write":
		if tctx.Source != "chat" && tctx.Source != "approval" {
			return nil, newErr("skill_write is only allowed during direct user chat", http.StatusForbidden)
		}
		v, err := e.vault()
		if err != nil {
			return nil, err
		}
		sk, err := v.SaveSkill(strArg(args, "name"), strArg(args, "content"))
		if err != nil {
			return nil, err
		}
		v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: update skill "+sk.Name)
		return sk, nil
	case "skill_search":
		q := strArg(args, "query")
		results, err := e.SearchSkills(ctx, q, intArg(args, "limit", 8))
		if err != nil {
			return nil, err
		}
		return map[string]any{"query": q, "results": results, "count": len(results)}, nil
	case "skill_fetch":
		return e.execSkillFetchTool(ctx, args)
	case "skill_install":
		return e.execSkillInstallTool(ctx, args, tctx)
	case "skill_remove":
		return e.execSkillRemoveTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown skill tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execSkillFetchTool(ctx context.Context, args map[string]any) (any, error) {
	bundle, err := e.FetchSkill(ctx, strArg(args, "source"), strArg(args, "skill"), strArg(args, "ref"), strArg(args, "slug"))
	if err != nil {
		return nil, err
	}
	content := bundle.Content
	truncated := false
	if len(content) > 16*1024 {
		content = content[:16*1024]
		truncated = true
	}
	return map[string]any{
		"slug":                   bundle.Slug,
		"name":                   bundle.Name,
		"description":            bundle.Description,
		"content":                content,
		"truncated":              truncated,
		"files":                  bundle.Files,
		"skipped_files":          bundle.SkippedFiles,
		"has_scripts":            bundle.HasScripts,
		"sync_to_fleet_stripped": bundle.SyncToFleetStripped,
		"provenance":             bundle.Provenance,
	}, nil
}

func (e *Engine) execSkillInstallTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("skill_install is only allowed during direct user chat", http.StatusForbidden)
	}
	source := strArg(args, "source")
	skill := strArg(args, "skill")
	ref := strArg(args, "ref")
	slug := strArg(args, "slug")
	overwrite := boolArg(args, "overwrite")

	bundle, err := e.FetchSkill(ctx, source, skill, ref, slug)
	if err != nil {
		return nil, err
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	_, existingErr := v.GetSkill(bundle.Slug)
	exists := existingErr == nil
	if !overwrite && exists {
		return nil, newErr(fmt.Sprintf("skill %q already exists; set overwrite=true to update", bundle.Slug), http.StatusConflict)
	}
	pinnedRef := cmp.Or(bundle.Provenance.CommitSHA, ref)
	pinnedArgs := map[string]any{
		"source":    source,
		"overwrite": overwrite,
		"slug":      bundle.Slug,
	}
	if skill != "" {
		pinnedArgs["skill"] = skill
	}
	if pinnedRef != "" {
		pinnedArgs["ref"] = pinnedRef
	}
	rawPinned, _ := json.Marshal(pinnedArgs)
	verb := "Install"
	if exists {
		verb = "Update"
	}
	var meta []string
	if bundle.Provenance.CommitSHA != "" {
		shortSHA := bundle.Provenance.CommitSHA
		if len(shortSHA) > 7 {
			shortSHA = shortSHA[:7]
		}
		meta = append(meta, "commit "+shortSHA)
	}
	meta = append(meta, fmt.Sprintf("%d file(s)", len(bundle.Files)+1))
	if bundle.HasScripts {
		meta = append(meta, "includes scripts — sandbox only")
	}
	if err := e.checkToolHITL(tctx, "skill_install", "skill_install", fmt.Sprintf("%s skill %q from %s (%s)", verb, bundle.Slug, bundle.Provenance.Source, strings.Join(meta, ", ")), string(rawPinned)); err != nil {
		if aprErr, ok := errors.AsType[*approvalRequiredError](err); ok {
			aprErr.ServerName = bundle.Slug
		}
		return nil, err
	}

	sk, err := v.SaveSkillBundle(bundle.Slug, bundle.Content, bundle.ExtraFiles, &bundle.Provenance)
	if err != nil {
		return nil, err
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: install skill "+sk.Name)
	e.NotifyCatalogChanged()
	return map[string]any{
		"status":                 "installed",
		"skill":                  sk,
		"files_installed":        len(bundle.Files) + 1,
		"skipped_files":          bundle.SkippedFiles,
		"has_scripts":            bundle.HasScripts,
		"sync_to_fleet_stripped": bundle.SyncToFleetStripped,
	}, nil
}

func (e *Engine) execSkillRemoveTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("skill_remove is only allowed during direct user chat", http.StatusForbidden)
	}
	name := strings.TrimSpace(strArg(args, "name"))
	if !skillSlugRE.MatchString(name) {
		return nil, newErr("invalid skill name", http.StatusBadRequest)
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	if _, err := v.GetSkill(name); err != nil {
		return nil, err
	}
	if err := e.checkToolHITL(tctx, "skill_remove", "skill_remove", fmt.Sprintf("Remove skill %q from _skills/", name), cmp.Or(rawArgs, "{}")); err != nil {
		if aprErr, ok := errors.AsType[*approvalRequiredError](err); ok {
			aprErr.ServerName = name
		}
		return nil, err
	}
	if err := v.DeleteSkill(name); err != nil {
		return nil, err
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: remove skill "+name)
	e.NotifyCatalogChanged()
	return map[string]any{"status": "removed", "name": name}, nil
}
