package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

func parseMCPOAuthFromArgs(raw any) *MCPOAuthConfig {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	o := &MCPOAuthConfig{
		Enabled:           true,
		Provider:          strArg(m, "provider"),
		AuthURL:           strArg(m, "auth_url"),
		TokenURL:          strArg(m, "token_url"),
		ClientID:          strArg(m, "client_id"),
		ClientIDOPRef:     strArg(m, "client_id_op_ref"),
		ClientSecret:      strArg(m, "client_secret"),
		ClientSecretOPRef: strArg(m, "client_secret_op_ref"),
		RefreshTokenOPRef: strArg(m, "refresh_token_op_ref"),
		Scopes:            strSliceArg(m, "scopes"),
		RedirectURI:       strArg(m, "redirect_uri"),
		ExtraAuthParams:   strMapArg(m, "extra_auth_params"),
	}
	if en, hasEn := m["enabled"].(bool); hasEn {
		o.Enabled = en
	}
	return o
}

func cloneMCPServerConfig(src MCPServerConfig) MCPServerConfig {
	cp := src
	if src.Args != nil {
		cp.Args = append([]string(nil), src.Args...)
	}
	if src.Env != nil {
		cp.Env = maps.Clone(src.Env)
	}
	if src.EnvRefs != nil {
		cp.EnvRefs = maps.Clone(src.EnvRefs)
	}
	if src.Headers != nil {
		cp.Headers = maps.Clone(src.Headers)
	}
	if src.HeaderRefs != nil {
		cp.HeaderRefs = maps.Clone(src.HeaderRefs)
	}
	if src.RequireApprovalTools != nil {
		cp.RequireApprovalTools = append([]string(nil), src.RequireApprovalTools...)
	}
	if src.FleetTags != nil {
		cp.FleetTags = append([]string(nil), src.FleetTags...)
	}
	if src.FleetRepos != nil {
		cp.FleetRepos = append([]string(nil), src.FleetRepos...)
	}
	if src.RequirePersonal != nil {
		v := *src.RequirePersonal
		cp.RequirePersonal = &v
	}
	if src.OAuth != nil {
		cp.OAuth = copyMCPOAuthConfig(src.OAuth)
	}
	return cp
}

func parseMCPServerFromArgs(args map[string]any, existing *MCPServerConfig) MCPServerConfig {
	srv := MCPServerConfig{
		Enabled:  true,
		LoadMode: MCPLoadModeDefault,
	}
	if existing != nil {
		srv = cloneMCPServerConfig(*existing)
	}
	if v, ok := args["name"]; ok && v != nil {
		srv.Name = strArg(args, "name")
	}
	if _, ok := args["transport"]; ok {
		srv.Transport = strArg(args, "transport")
	}
	if _, ok := args["command"]; ok {
		srv.Command = strArg(args, "command")
	}
	if _, ok := args["args"]; ok {
		srv.Args = strSliceArg(args, "args")
	}
	if _, ok := args["env"]; ok {
		srv.Env = strMapArg(args, "env")
	}
	if _, ok := args["env_refs"]; ok {
		srv.EnvRefs = strMapArg(args, "env_refs")
	}
	if _, ok := args["url"]; ok {
		srv.URL = strArg(args, "url")
	}
	if _, ok := args["headers"]; ok {
		srv.Headers = strMapArg(args, "headers")
	}
	if _, ok := args["header_refs"]; ok {
		srv.HeaderRefs = strMapArg(args, "header_refs")
	}
	if rawOAuth, hasOAuth := args["oauth"]; hasOAuth {
		if rawOAuth == nil {
			srv.OAuth = nil
		} else {
			srv.OAuth = parseMCPOAuthFromArgs(rawOAuth)
		}
	}
	if en, ok := args["enabled"].(bool); ok {
		srv.Enabled = en
	}
	applyMCPExposureArgs(&srv, args, existing == nil)
	return NormalizeMCPServerConfig(srv)
}

func applyMCPExposureArgs(srv *MCPServerConfig, args map[string]any, isNew bool) {
	if _, ok := args["exposure"]; ok {
		srv.Exposure = strArg(args, "exposure")
	}
	if _, ok := args["fleet_tags"]; ok {
		srv.FleetTags = strSliceArg(args, "fleet_tags")
	}
	if _, ok := args["fleet_repos"]; ok {
		srv.FleetRepos = strSliceArg(args, "fleet_repos")
	}
	if rp, ok := args["require_personal"].(bool); ok {
		srv.RequirePersonal = &rp
	}
	if _, ok := args["load_mode"]; ok {
		srv.LoadMode = strArg(args, "load_mode")
	}
	if _, ok := args["approval_policy"]; ok {
		srv.ApprovalPolicy = strArg(args, "approval_policy")
	}
	if _, ok := args["require_approval_tools"]; ok {
		srv.RequireApprovalTools = strSliceArg(args, "require_approval_tools")
	} else if isNew && srv.ApprovalPolicy == "" {
		srv.RequireApprovalTools = []string{"*"}
	}
}

func (e *Engine) execMCPListTool(ctx context.Context, cfg Config) any {
	servers := e.effectiveMCPServersForConfig(cfg)
	var statuses []MCPServerStatus
	if e.mcp != nil {
		statuses = e.mcp.ListServerStatuses(ctx, servers)
	}
	skillBindings := map[string][]string{}
	if v, err := e.vault(); err == nil && v != nil {
		if skills, sErr := v.ListSkills(); sErr == nil {
			for _, sk := range skills {
				for _, srvName := range sk.MCPServers {
					skillBindings[srvName] = appendUniqueString(skillBindings[srvName], sk.Name)
				}
			}
			for srvName := range skillBindings {
				slices.Sort(skillBindings[srvName])
			}
		}
	}
	return map[string]any{"servers": redactMCPServers(servers), "statuses": statuses, "skill_bindings": skillBindings}
}

func (e *Engine) execMCPTestTool(ctx context.Context, cfg Config, name string) (any, error) {
	srvName := strings.ToLower(name)
	for _, srv := range e.effectiveMCPServersForConfig(cfg) {
		if srv.Name != srvName {
			continue
		}
		if e.mcp == nil {
			return nil, newErr("MCP manager unavailable", http.StatusServiceUnavailable)
		}
		tools, err := e.mcp.TestServer(ctx, srv)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(tools))
		for _, t := range tools {
			names = append(names, t.RemoteName)
		}
		return map[string]any{"name": srv.Name, "transport": srv.Transport, "tool_count": len(tools), "tools": names}, nil
	}
	return nil, newErr(fmt.Sprintf("MCP server %q not found", srvName), http.StatusNotFound)
}

func (e *Engine) dispatchMCPManageTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	cfg := e.Config()
	switch name {
	case "mcp_list":
		return e.execMCPListTool(ctx, cfg), nil
	case "mcp_activate":
		var names []string
		if single := strArg(args, "name"); single != "" {
			names = append(names, single)
		}
		names = append(names, strSliceArg(args, "names")...)
		if len(names) == 0 {
			return nil, newErr("name or names is required", http.StatusBadRequest)
		}
		return map[string]any{"activated": e.activateAndLoadMCPServers(ctx, tctx, names)}, nil
	case "mcp_test":
		return e.execMCPTestTool(ctx, cfg, strArg(args, "name"))
	case "mcp_restart":
		return e.execMCPRestartTool(ctx, args, tctx)
	case "mcp_configure":
		return e.execMCPConfigureTool(ctx, args, rawArgs, tctx)
	case "mcp_remove":
		return e.execMCPRemoveTool(args, rawArgs, tctx)
	case "mcp_oauth_connect":
		return e.execMCPOAuthConnectTool(args, tctx)
	default:
		return nil, newErr("unknown MCP tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) resolveMCPRestartTargets(args map[string]any, tctx *toolExecContext) (targets []string, explicitSet map[string]bool, byName map[string]MCPServerConfig, activeSet map[string]bool, err error) {
	explicitSet = make(map[string]bool)
	var explicit []string
	addExplicit := func(raw string) {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" || explicitSet[clean] {
			return
		}
		explicitSet[clean] = true
		explicit = append(explicit, clean)
	}
	addExplicit(strArg(args, "name"))
	for _, s := range strSliceArg(args, "names") {
		addExplicit(s)
	}
	all := boolArg(args, "all")
	if !all && len(explicit) == 0 {
		return nil, nil, nil, nil, newErr("name, names, or all=true is required", http.StatusBadRequest)
	}
	byName = make(map[string]MCPServerConfig)
	for _, raw := range e.EffectiveMCPServers() {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name != "" {
			byName[srv.Name] = srv
		}
	}
	if tctx != nil {
		activeSet = e.activeMCPServerSet(tctx.ChannelID, tctx.TopicID)
	}
	if !all {
		return explicit, explicitSet, byName, activeSet, nil
	}
	seen := make(map[string]bool)
	for name, srv := range byName {
		if !srv.Enabled {
			continue
		}
		isDefault := NormalizeMCPLoadMode(srv.LoadMode) == MCPLoadModeDefault
		isConnected := e.mcp != nil && e.mcp.IsConnected(name)
		if isDefault || isConnected || activeSet[name] {
			targets = append(targets, name)
			seen[name] = true
		}
	}
	slices.Sort(targets)
	for _, name := range explicit {
		if !seen[name] {
			targets = append(targets, name)
			seen[name] = true
		}
	}
	return targets, explicitSet, byName, activeSet, nil
}

func (e *Engine) execMCPRestartTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	targets, explicitSet, byName, activeSet, err := e.resolveMCPRestartTargets(args, tctx)
	if err != nil {
		return nil, err
	}
	results := make([]MCPRestartResult, 0, len(targets))
	for _, name := range targets {
		srv, ok := byName[name]
		if !ok {
			results = append(results, MCPRestartResult{
				Name:   name,
				Status: "not_found",
				Error:  fmt.Sprintf("MCP server %q not configured", name),
			})
			continue
		}
		if !srv.Enabled {
			results = append(results, MCPRestartResult{
				Name:      srv.Name,
				Transport: srv.Transport,
				LoadMode:  NormalizeMCPLoadMode(srv.LoadMode),
				Status:    "disabled",
				Error:     fmt.Sprintf("MCP server %q is disabled", srv.Name),
			})
			continue
		}
		res, rErr := e.RestartMCPServer(ctx, srv.Name)
		if tctx != nil && tctx.ToolsDirty != nil {
			tctx.ToolsDirty.Store(true)
		}
		if res.Status == "oauth_required" && tctx != nil && tctx.Widgets != nil {
			appendWidget(tctx.Widgets, buildMCPOAuthWidget(srv, MCPOAuthStatus{}))
		}
		if rErr != nil {
			res.Name = srv.Name
			res.Transport = srv.Transport
			res.LoadMode = NormalizeMCPLoadMode(srv.LoadMode)
			res.Status = "error"
			res.Error = rErr.Error()
			results = append(results, res)
			continue
		}
		if res.Status == "restarted" && tctx != nil {
			switch {
			case NormalizeMCPLoadMode(srv.LoadMode) == MCPLoadModeDefault:
				res.ActiveInTopic = true
			case explicitSet[srv.Name]:
				e.activateMCPServers(tctx.ChannelID, tctx.TopicID, []string{srv.Name})
				res.ActiveInTopic = true
			default:
				res.ActiveInTopic = activeSet[srv.Name]
			}
		}
		results = append(results, res)
	}
	res := map[string]any{"restarted": results}
	e.NotifyCatalogChanged()
	return res, nil
}

func buildMCPOAuthWidget(srv MCPServerConfig, st MCPOAuthStatus) WidgetPayload {
	provider := ""
	var scopes []string
	redirectURI := ""
	if srv.OAuth != nil {
		provider = srv.OAuth.Provider
		scopes = append([]string(nil), srv.OAuth.Scopes...)
		redirectURI = srv.OAuth.RedirectURI
	}
	return WidgetPayload{
		Kind:  "mcp_oauth",
		Title: "Connect " + srv.Name,
		Data: map[string]any{
			"server":       srv.Name,
			"provider":     provider,
			"url":          srv.URL,
			"scopes":       scopes,
			"redirect_uri": redirectURI,
			"authorized":   st.Authorized,
			"expires_at":   st.ExpiresAt,
			"cli_command":  "fleet assistant mcp-auth " + srv.Name,
		},
	}
}

func (e *Engine) execMCPOAuthConnectTool(args map[string]any, tctx *toolExecContext) (any, error) {
	srv, err := e.findMCPServer(strArg(args, "name"))
	if err != nil {
		return nil, err
	}
	if srv.OAuth == nil || !srv.OAuth.Enabled {
		return nil, newErr(fmt.Sprintf("MCP server %q does not have OAuth enabled", srv.Name), http.StatusBadRequest)
	}
	var st MCPOAuthStatus
	if e.mcp != nil && e.mcp.OAuth() != nil {
		st = e.mcp.OAuth().TokenStatus(srv.Name)
	}
	if tctx != nil {
		appendWidget(tctx.Widgets, buildMCPOAuthWidget(srv, st))
	}
	return map[string]any{
		"attached":    true,
		"server":      srv.Name,
		"provider":    srv.OAuth.Provider,
		"authorized":  st.Authorized,
		"expires_at":  st.ExpiresAt,
		"scopes":      srv.OAuth.Scopes,
		"cli_command": "fleet assistant mcp-auth " + srv.Name,
	}, nil
}

func (e *Engine) execMCPConfigureTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("mcp_configure is only allowed during direct user chat", http.StatusForbidden)
	}
	cur := e.Config()
	name := strings.ToLower(strArg(args, "name"))
	var existing *MCPServerConfig
	for i := range cur.MCPServers {
		if cur.MCPServers[i].Name == name {
			existing = &cur.MCPServers[i]
			break
		}
	}
	srv := parseMCPServerFromArgs(args, existing)
	if err := ValidateMCPServerConfig(srv, true); err != nil {
		return nil, err
	}
	target := cmp.Or(srv.URL, strings.TrimSpace(srv.Command+" "+strings.Join(srv.Args, " ")))
	verb := "Configure"
	if existing != nil {
		verb = "Update"
	}
	if err := e.checkToolHITL(tctx, "mcp_config", "mcp_configure", fmt.Sprintf("%s %s MCP server %q (%s, load_mode=%s)", verb, srv.Transport, srv.Name, target, srv.LoadMode), cmp.Or(rawArgs, "{}")); err != nil {
		if aprErr, ok := errors.AsType[*approvalRequiredError](err); ok {
			aprErr.ServerName = srv.Name
		}
		return nil, err
	}
	e.configWriteMu.Lock()
	cur = e.Config()
	nextServers := make([]MCPServerConfig, 0, len(cur.MCPServers)+1)
	replaced := false
	for _, s := range cur.MCPServers {
		if s.Name == srv.Name {
			nextServers = append(nextServers, srv)
			replaced = true
		} else {
			nextServers = append(nextServers, s)
		}
	}
	if !replaced {
		nextServers = append(nextServers, srv)
	}
	cur.MCPServers = nextServers
	_, err := e.updateConfigLocked(cur, false)
	e.configWriteMu.Unlock()
	if err != nil {
		return nil, err
	}
	tctx.Config = e.Config()
	if tctx.ToolsDirty != nil {
		tctx.ToolsDirty.Store(true)
	}
	e.NotifyCatalogChanged()
	res := map[string]any{"status": "saved", "server": redactMCPServers([]MCPServerConfig{srv})[0]}
	e.populateConfiguredMCPResult(ctx, srv, tctx, res)
	return res, nil
}

func (e *Engine) populateConfiguredMCPResult(ctx context.Context, srv MCPServerConfig, tctx *toolExecContext, res map[string]any) {
	if !srv.Enabled || e.mcp == nil {
		return
	}
	if srv.OAuth != nil && srv.OAuth.Enabled && e.mcp.OAuth() != nil && !e.mcp.OAuth().TokenStatus(srv.Name).Authorized && srv.OAuth.RefreshTokenOPRef == "" {
		res["oauth_required"] = true
		res["next_step"] = fmt.Sprintf("Use the in-chat Connect OAuth card, click Connect OAuth in Settings, or run 'fleet assistant mcp-auth %s' on your Mac.", srv.Name)
		if tctx != nil {
			appendWidget(tctx.Widgets, buildMCPOAuthWidget(srv, MCPOAuthStatus{}))
		}
		return
	}
	tCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tools, tErr := e.mcp.TestServer(tCtx, srv)
	if tErr != nil {
		res["test_error"] = tErr.Error()
		return
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.RemoteName)
	}
	res["discovered_tools"] = names
}

func (e *Engine) execMCPRemoveTool(args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("mcp_remove is only allowed during direct user chat", http.StatusForbidden)
	}
	name := strings.ToLower(strArg(args, "name"))
	if name == "" {
		return nil, newErr("MCP server name is required", http.StatusBadRequest)
	}
	if err := e.checkToolHITL(tctx, "mcp_config", "mcp_remove", fmt.Sprintf("Remove MCP server %q", name), cmp.Or(rawArgs, "{}")); err != nil {
		if aprErr, ok := errors.AsType[*approvalRequiredError](err); ok {
			aprErr.ServerName = name
		}
		return nil, err
	}
	e.configWriteMu.Lock()
	cur := e.Config()
	idx := slices.IndexFunc(cur.MCPServers, func(s MCPServerConfig) bool { return s.Name == name })
	if idx < 0 {
		e.configWriteMu.Unlock()
		return nil, newErr(fmt.Sprintf("MCP server %q not found", name), http.StatusNotFound)
	}
	cur.MCPServers = slices.Clone(cur.MCPServers)
	cur.MCPServers = slices.Delete(cur.MCPServers, idx, idx+1)
	_, err := e.updateConfigLocked(cur, false)
	e.configWriteMu.Unlock()
	if err != nil {
		return nil, err
	}
	_ = e.RevokeMCPOAuth(name)
	tctx.Config = e.Config()
	if tctx.ToolsDirty != nil {
		tctx.ToolsDirty.Store(true)
	}
	e.NotifyCatalogChanged()
	return map[string]any{"status": "removed", "name": name}, nil
}
