package toolplane

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/vault"
)

func (svc *Service) registerBuiltinPacks() []Pack {
	var packs []Pack
	if svc.vault != nil {
		packs = append(packs, Pack{
			Slug:        "fleet-vault",
			Title:       "Fleet Vault",
			Description: "Primary Obsidian vault notes, directives (SOUL/STYLE), and compiled wiki pages",
			Runtime:     RuntimeBuiltin,
			Enabled:     true,
			TrustStatus: "trusted",
			Exposure:    ExposureSpec{Profile: "personal"},
			Approval:    ApprovalDefaultSpec{Default: "writes_only"},
			Tools: []ToolDef{
				{ID: "vault.list", Pack: "fleet-vault", Name: "list", Description: "List files in the primary vault", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"prefix": strSchema("Optional folder prefix")})},
				{ID: "vault.search", Pack: "fleet-vault", Name: "search", Description: "Search Markdown notes in the vault", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"query": strSchema("Search query"), "limit": intSchema("Max results")}, "query")},
				{ID: "vault.read", Pack: "fleet-vault", Name: "read", Description: "Read a vault Markdown file", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"path": strSchema("Relative path")}, "path")},
				{ID: "vault.write", Pack: "fleet-vault", Name: "write", Description: "Write a vault Markdown file", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"path": strSchema("Relative path"), "content": strSchema("Markdown content")}, "path", "content")},
				{ID: "vault.append", Pack: "fleet-vault", Name: "append", Description: "Append text to a vault file", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"path": strSchema("Relative path"), "content": strSchema("Text to append")}, "path", "content")},
				{ID: "vault.delete", Pack: "fleet-vault", Name: "delete", Description: "Delete a vault file", Effect: EffectMutation, Destructive: true, InputSchema: objSchema(map[string]any{"path": strSchema("Relative path")}, "path")},
			},
		})
	}
	if svc.memory != nil {
		packs = append(packs, Pack{
			Slug:        "fleet-memory",
			Title:       "Fleet Memory",
			Description: "Shared cross-harness FTS5 memory store scoped by global, repo, and device",
			Runtime:     RuntimeBuiltin,
			Enabled:     true,
			TrustStatus: "trusted",
			Exposure:    ExposureSpec{Profile: "any"},
			Approval:    ApprovalDefaultSpec{Default: "never"},
			Tools: []ToolDef{
				{ID: "memory.search", Pack: "fleet-memory", Name: "search", Description: "Search shared Fleet memories", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"query": strSchema("Search query"), "scope": strSchema("Optional scope"), "limit": intSchema("Max results")})},
				{ID: "memory.get", Pack: "fleet-memory", Name: "get", Description: "Read one memory entry", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"scope": strSchema("Scope"), "key": strSchema("Key")}, "scope", "key")},
				{ID: "memory.set", Pack: "fleet-memory", Name: "set", Description: "Create or update a memory entry", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"scope": strSchema("Scope"), "key": strSchema("Key"), "content": strSchema("Content"), "kind": strSchema("Kind"), "tier": strSchema("always | searchable")}, "scope", "key", "content")},
				{ID: "memory.delete", Pack: "fleet-memory", Name: "delete", Description: "Delete a memory entry", Effect: EffectMutation, Destructive: true, InputSchema: objSchema(map[string]any{"scope": strSchema("Scope"), "key": strSchema("Key")}, "scope", "key")},
			},
		})
	}
	if svc.events != nil {
		packs = append(packs, Pack{
			Slug:        "fleet-events",
			Title:       "Fleet Events",
			Description: "Query and emit structured events on the Fleet Event Bus",
			Runtime:     RuntimeBuiltin,
			Enabled:     true,
			TrustStatus: "trusted",
			Exposure:    ExposureSpec{Profile: "any"},
			Approval:    ApprovalDefaultSpec{Default: "never"},
			Tools: []ToolDef{
				{ID: "events.list", Pack: "fleet-events", Name: "list", Description: "List recent Event Bus records", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"type": strSchema("Optional type"), "limit": intSchema("Max results")})},
				{ID: "events.emit", Pack: "fleet-events", Name: "emit", Description: "Publish an event to the Event Bus", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"type": strSchema("Event type"), "severity": strSchema("info | warn | error"), "title": strSchema("Title"), "summary": strSchema("Summary")}, "type", "title")},
			},
		})
	}
	packs = append(packs,
		Pack{
			Slug:        "fleet-1password",
			Title:       "1Password",
			Description: "Metadata-only 1Password vault inspection and HITL-gated item/account binding",
			Runtime:     RuntimeBuiltin,
			Enabled:     true,
			TrustStatus: "trusted",
			Exposure:    ExposureSpec{Profile: "personal"},
			Approval:    ApprovalDefaultSpec{Default: "writes_only"},
			Tools: []ToolDef{
				{ID: "op.list_vaults", Pack: "fleet-1password", Name: "list_vaults", Description: "List accessible 1Password vaults (no secrets)", Effect: EffectQuery, InputSchema: objSchema(map[string]any{})},
				{ID: "op.list_items", Pack: "fleet-1password", Name: "list_items", Description: "List 1Password item metadata (no secrets)", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"vault": strSchema("Optional vault name")})},
				{ID: "op.get_item_meta", Pack: "fleet-1password", Name: "get_item_meta", Description: "Get field labels and op:// references (never secret values)", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"item": strSchema("Item title or ID"), "vault": strSchema("Optional vault")}, "item")},
				{ID: "op.store_item", Pack: "fleet-1password", Name: "store_item", Description: "Create a 1Password item (HITL gated)", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"vault": strSchema("Vault"), "title": strSchema("Title"), "category": strSchema("Category"), "fields": map[string]any{"type": "object"}}, "vault", "title")},
				{ID: "op.bind_account", Pack: "fleet-1password", Name: "bind_account", Description: "Bind an op:// reference to a Tool Plane Account", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"id": strSchema("Account ID"), "provider_id": strSchema("Provider ID"), "label": strSchema("Label"), "op_ref": strSchema("op://Vault/Item/field")}, "id", "provider_id", "op_ref")},
			},
		},
		Pack{
			Slug:        "fleet-policy",
			Title:       "Cedar Policy & Grants",
			Description: "Inspect, simulate, and manage Tool Plane Cedar policies, Session Grants, and Jev guard settings",
			Runtime:     RuntimeBuiltin,
			Enabled:     true,
			TrustStatus: "trusted",
			Exposure:    ExposureSpec{Profile: "personal"},
			Approval:    ApprovalDefaultSpec{Default: "writes_only"},
			Tools: []ToolDef{
				{ID: "policy.list", Pack: "fleet-policy", Name: "list", Description: "List stored Cedar policies", Effect: EffectQuery, InputSchema: objSchema(map[string]any{})},
				{ID: "policy.simulate", Pack: "fleet-policy", Name: "simulate", Description: "Simulate Cedar decision for a principal, tool, and args", Effect: EffectQuery, InputSchema: objSchema(map[string]any{"principal": map[string]any{"type": "object"}, "tool_id": strSchema("Tool ID"), "args": map[string]any{"type": "object"}}, "tool_id")},
				{ID: "policy.upsert", Pack: "fleet-policy", Name: "upsert", Description: "Create or update a named Cedar policy (relaxations require Web approval)", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"id": strSchema("Policy ID"), "description": strSchema("Description"), "cedar": strSchema("Cedar policy text"), "enabled": map[string]any{"type": "boolean"}}, "id", "cedar")},
				{ID: "policy.remove", Pack: "fleet-policy", Name: "remove", Description: "Delete a Cedar policy by ID", Effect: EffectMutation, Destructive: true, InputSchema: objSchema(map[string]any{"id": strSchema("Policy ID")}, "id")},
				{ID: "grant.list", Pack: "fleet-policy", Name: "grant_list", Description: "List named Session Grants", Effect: EffectQuery, InputSchema: objSchema(map[string]any{})},
				{ID: "grant.upsert", Pack: "fleet-policy", Name: "grant_upsert", Description: "Create or update a named Session Grant", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"id": strSchema("Grant ID"), "description": strSchema("Description"), "packs": map[string]any{"type": "array"}, "effects": map[string]any{"type": "array"}, "allow_code_exec": map[string]any{"type": "boolean"}}, "id")},
				{ID: "grant.revoke", Pack: "fleet-policy", Name: "grant_revoke", Description: "Revoke a Session Grant immediately", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"id": strSchema("Grant ID")}, "id")},
				{ID: "policy.jev_config", Pack: "fleet-policy", Name: "jev_config", Description: "Read or update Jev fast risk guard settings", Effect: EffectMutation, InputSchema: objSchema(map[string]any{"enabled": map[string]any{"type": "boolean"}, "model": strSchema("Model"), "guarded_tools": map[string]any{"type": "array"}})},
			},
		},
	)
	for i := range packs {
		packs[i].ToolCount = len(packs[i].Tools)
		packs[i].ReadOnly = allToolsReadOnly(packs[i].Tools)
	}
	return packs
}

func (svc *Service) invokeBuiltinTool(ctx context.Context, p Principal, tool ToolDef, args map[string]any) (any, error) {
	switch {
	case strings.HasPrefix(tool.ID, "vault."):
		return svc.invokeVaultTool(tool.ID, args)
	case strings.HasPrefix(tool.ID, "memory."):
		return svc.invokeMemoryTool(p, tool.ID, args)
	case strings.HasPrefix(tool.ID, "events."):
		return svc.invokeEventsTool(p, tool.ID, args)
	case strings.HasPrefix(tool.ID, "op."):
		return svc.invokeOPTool(ctx, tool.ID, args)
	case strings.HasPrefix(tool.ID, "policy."), strings.HasPrefix(tool.ID, "grant."):
		return svc.invokePolicyTool(ctx, p, tool, args)
	default:
		return nil, newErr(404, "unknown_tool", "unknown built-in tool "+tool.ID)
	}
}

func (svc *Service) invokeVaultTool(id string, args map[string]any) (any, error) {
	switch id {
	case "vault.list":
		return svc.vault.ListFilesWithPrefix(strFrom(args, "prefix"), "", 500)
	case "vault.search":
		return svc.vault.SearchWithOptions(strFrom(args, "query"), intFrom(args, "limit", 15), vault.VaultSearchOptions{})
	case "vault.read":
		text, err := svc.vault.ReadFile(strFrom(args, "path"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": strFrom(args, "path"), "content": text}, nil
	case "vault.write":
		rel, err := svc.vault.WriteFile(strFrom(args, "path"), strFrom(args, "content"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "path": rel}, nil
	case "vault.append":
		rel, err := svc.vault.AppendFile(strFrom(args, "path"), strFrom(args, "content"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "path": rel}, nil
	case "vault.delete":
		rel, err := svc.vault.DeleteFile(strFrom(args, "path"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "path": rel}, nil
	default:
		return nil, newErr(404, "unknown_tool", "unknown built-in tool "+id)
	}
}

func isAdminPrincipal(p Principal) bool {
	if p.Kind == PrincipalAdmin || p.Kind == PrincipalAssistant {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(p.Group)) {
	case "admin", "workstation", "mobile-admin", "lighthouse":
		return true
	}
	return false
}

func isForbiddenManagedMemoryScope(p Principal, rawScope string) bool {
	if isAdminPrincipal(p) {
		return false
	}
	norm, err := memory.NormalizeScope(strings.TrimSpace(rawScope))
	if err != nil {
		return false
	}
	if norm == "assistant" || strings.HasPrefix(norm, "channel:") {
		return true
	}
	if dev, ok := strings.CutPrefix(norm, "device:"); ok {
		return strings.TrimSpace(p.Device) == "" || !strings.EqualFold(dev, strings.TrimSpace(p.Device))
	}
	return false
}

func (svc *Service) invokeMemoryTool(p Principal, id string, args map[string]any) (any, error) {
	switch id {
	case "memory.search":
		reqScope := strFrom(args, "scope")
		if reqScope != "" && isForbiddenManagedMemoryScope(p, reqScope) {
			return nil, newErr(403, "forbidden_scope", "managed devices cannot access restricted memory scope")
		}
		items, err := svc.memory.Search(memory.SearchFilter{
			Query:            strFrom(args, "query"),
			Scope:            reqScope,
			IncludeGraphHops: true,
			Limit:            intFrom(args, "limit", 20),
		})
		if err != nil || isAdminPrincipal(p) {
			return items, err
		}
		filtered := make([]memory.Item, 0, len(items))
		for _, it := range items {
			if !isForbiddenManagedMemoryScope(p, it.Scope) {
				filtered = append(filtered, it)
			}
		}
		return filtered, nil
	case "memory.get":
		scope := strFrom(args, "scope")
		if isForbiddenManagedMemoryScope(p, scope) {
			return nil, newErr(403, "forbidden_scope", "managed devices cannot access restricted memory scope")
		}
		return svc.memory.Get(scope, strFrom(args, "key"), false)
	case "memory.set":
		scope := strFrom(args, "scope")
		if isForbiddenManagedMemoryScope(p, scope) {
			return nil, newErr(403, "forbidden_scope", "managed devices cannot write to restricted memory scope")
		}
		var pinned *bool
		if raw, ok := args["pinned"].(bool); ok {
			pinned = &raw
		} else if strings.EqualFold(strFrom(args, "tier"), "always") {
			v := true
			pinned = &v
		}
		return svc.memory.Upsert(memory.UpsertParams{
			Scope:     scope,
			Key:       strFrom(args, "key"),
			Summary:   strFrom(args, "summary"),
			Body:      strFrom(args, "content"),
			Kind:      strFrom(args, "kind"),
			Pinned:    pinned,
			Device:    p.Device,
			Harness:   string(p.Kind),
			SessionID: p.SessionID,
		})
	case "memory.delete":
		scope := strFrom(args, "scope")
		if isForbiddenManagedMemoryScope(p, scope) {
			return nil, newErr(403, "forbidden_scope", "managed devices cannot delete from restricted memory scope")
		}
		err := svc.memory.Delete(scope, strFrom(args, "key"), false, p.Device, string(p.Kind), p.SessionID, "toolplane delete")
		return map[string]any{"ok": err == nil}, err
	default:
		return nil, newErr(404, "unknown_tool", "unknown built-in tool "+id)
	}
}

func (svc *Service) invokeEventsTool(p Principal, id string, args map[string]any) (any, error) {
	switch id {
	case "events.list":
		filter := events.Filter{TypePrefix: strFrom(args, "type"), Limit: intFrom(args, "limit", 25)}
		if !isAdminPrincipal(p) {
			filter.Source = "device:" + strings.TrimSpace(p.Device)
		}
		evs, err := svc.events.List(filter)
		return map[string]any{"events": evs}, err
	case "events.emit":
		evType := strings.TrimSpace(strFrom(args, "type"))
		sev := events.NormalizeSeverity(strFrom(args, "severity"))
		src := "toolplane:" + string(p.Kind)
		if !isAdminPrincipal(p) {
			if !strings.HasPrefix(strings.ToLower(evType), "external.") {
				return nil, newErr(403, "forbidden_event_type", "managed devices may only publish external.* events")
			}
			if sev == "critical" {
				return nil, newErr(403, "forbidden_event_severity", "managed devices cannot publish critical events")
			}
			evType = strings.ToLower(evType)
			src = "device:" + strings.TrimSpace(p.Device)
		}
		ev, dedup, err := svc.events.Publish(events.Event{
			Type:     evType,
			Severity: sev,
			Source:   src,
			Title:    strFrom(args, "title"),
			Summary:  strFrom(args, "summary"),
		})
		return map[string]any{"event": ev, "deduped": dedup}, err
	default:
		return nil, newErr(404, "unknown_tool", "unknown built-in tool "+id)
	}
}

func (svc *Service) invokeOPTool(ctx context.Context, id string, args map[string]any) (any, error) {
	switch id {
	case "op.list_vaults":
		return svc.op.ListVaults(ctx)
	case "op.list_items":
		return svc.op.ListItems(ctx, strFrom(args, "vault"))
	case "op.get_item_meta":
		return svc.op.GetItemMeta(ctx, strFrom(args, "item"), strFrom(args, "vault"))
	case "op.store_item":
		fields := map[string]string{}
		if raw, ok := args["fields"].(map[string]any); ok {
			for k, v := range raw {
				fields[k] = fmt.Sprint(v)
			}
		}
		return svc.op.StoreItem(ctx, strFrom(args, "vault"), strFrom(args, "title"), strFrom(args, "category"), fields)
	case "op.bind_account":
		return svc.store.SaveAccount(Account{
			ID:         strFrom(args, "id"),
			ProviderID: strFrom(args, "provider_id"),
			Label:      strFrom(args, "label"),
			OPRef:      strFrom(args, "op_ref"),
		})
	default:
		return nil, newErr(404, "unknown_tool", "unknown built-in tool "+id)
	}
}

func (svc *Service) invokePolicyTool(ctx context.Context, p Principal, tool ToolDef, args map[string]any) (any, error) {
	switch tool.ID {
	case "policy.list":
		return svc.store.ListPolicies()
	case "policy.simulate":
		var simP Principal
		if pm, ok := args["principal"].(map[string]any); ok {
			b, _ := json.Marshal(pm)
			_ = json.Unmarshal(b, &simP)
		} else {
			simP = p
		}
		simArgs, _ := args["args"].(map[string]any)
		return svc.Simulate(simP, strFrom(args, "tool_id"), simArgs, nil), nil
	case "policy.upsert":
		return svc.invokePolicyUpsert(ctx, p, tool, args)
	case "policy.remove":
		return svc.invokePolicyRemove(ctx, p, tool, args)
	case "grant.list":
		return svc.store.ListGrants()
	case "grant.upsert":
		return svc.invokeGrantUpsert(ctx, p, tool, args)
	case "grant.revoke":
		g, ok, err := svc.store.GetGrant(strFrom(args, "id"))
		if err != nil || !ok {
			return nil, newErr(404, "not_found", "grant not found")
		}
		g.Revoked = true
		saved, err := svc.store.UpsertGrant(g)
		if err == nil {
			_ = svc.ReloadCatalog(ctx)
		}
		return saved, err
	case "policy.jev_config":
		return svc.invokePolicyJevConfig(args), nil
	default:
		return nil, newErr(404, "unknown_tool", "unknown built-in tool "+tool.ID)
	}
}

func isGrantRelaxation(existing *SessionGrant, next SessionGrant) bool {
	if next.AllowCodeExec {
		if existing == nil || !existing.AllowCodeExec {
			return true
		}
	}
	if existing == nil {
		return false
	}
	if existing.Revoked && !next.Revoked {
		return true
	}
	// Narrowing requires preserving or restricting packs, effects, tools_allow, and keeping all existing tools_deny.
	if len(existing.Packs) > 0 && (len(next.Packs) == 0 || slices.ContainsFunc(next.Packs, func(p string) bool { return !slices.Contains(existing.Packs, p) })) {
		return true
	}
	if len(existing.Effects) > 0 && !slices.Contains(existing.Effects, "mutation") && (len(next.Effects) == 0 || slices.Contains(next.Effects, "mutation")) {
		return true
	}
	if len(existing.ToolsAllow) > 0 && (len(next.ToolsAllow) == 0 || slices.ContainsFunc(next.ToolsAllow, func(t string) bool { return !slices.Contains(existing.ToolsAllow, t) })) {
		return true
	}
	for _, denied := range existing.ToolsDeny {
		if !slices.Contains(next.ToolsDeny, denied) {
			return true
		}
	}
	return false
}

func (svc *Service) invokeGrantUpsert(ctx context.Context, p Principal, tool ToolDef, args map[string]any) (any, error) {
	b, _ := json.Marshal(args)
	var g SessionGrant
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, err
	}
	if p.Kind == PrincipalAssistant && !isHumanApproved(ctx) {
		var existingPtr *SessionGrant
		if cur, ok, gErr := svc.store.GetGrant(g.ID); gErr == nil && ok {
			existingPtr = &cur
		}
		if isGrantRelaxation(existingPtr, g) {
			argsBytes, _ := json.Marshal(args)
			apr, err := svc.approvals.Create(Approval{
				PrincipalKind: p.Kind,
				PrincipalID:   p.ID,
				ChannelID:     p.Channel,
				TopicID:       p.TopicID,
				RunID:         p.RunID,
				ToolID:        tool.ID,
				Pack:          tool.Pack,
				ArgsJSON:      string(argsBytes),
				Summary:       fmt.Sprintf("Relax SessionGrant %q", g.ID),
				Reason:        "grant relaxation requires Web/Passkey approval",
				WebOnly:       true,
			})
			if err != nil {
				return nil, err
			}
			return nil, &ApprovalRequiredError{Approval: apr}
		}
	}
	saved, err := svc.store.UpsertGrant(g)
	if err == nil {
		_ = svc.ReloadCatalog(ctx)
	}
	return saved, err
}

func (svc *Service) invokePolicyUpsert(ctx context.Context, p Principal, tool ToolDef, args map[string]any) (any, error) {
	rawCedar := strFrom(args, "cedar")
	if err := ValidateCedar(rawCedar); err != nil {
		return nil, err
	}
	id := strFrom(args, "id")
	en := true
	if b, ok := args["enabled"].(bool); ok {
		en = b
	}
	var existingRule *PolicyRule
	if existing, lErr := svc.store.ListPolicies(); lErr == nil {
		for _, r := range existing {
			if r.ID == id {
				cp := r
				existingRule = &cp
				break
			}
		}
	}
	oldCedar := ""
	if existingRule != nil {
		oldCedar = existingRule.Cedar
	}
	disablingRule := existingRule != nil && existingRule.Enabled && !en
	needsApproval := IsRelaxation(oldCedar, rawCedar) || disablingRule
	if p.Kind == PrincipalAssistant && !isHumanApproved(ctx) && needsApproval {
		argsBytes, _ := json.Marshal(args)
		apr, err := svc.approvals.Create(Approval{
			PrincipalKind: p.Kind,
			PrincipalID:   p.ID,
			ChannelID:     p.Channel,
			TopicID:       p.TopicID,
			RunID:         p.RunID,
			ToolID:        tool.ID,
			Pack:          tool.Pack,
			ArgsJSON:      string(argsBytes),
			Summary:       fmt.Sprintf("Relax Cedar policy %q", id),
			Reason:        "policy relaxation requires Web/Passkey approval",
			WebOnly:       true,
			Metadata:      map[string]any{"old_cedar": oldCedar, "new_cedar": rawCedar, "enabled": en},
		})
		if err != nil {
			return nil, err
		}
		return nil, &ApprovalRequiredError{Approval: apr}
	}
	rule, err := svc.store.UpsertPolicy(PolicyRule{
		ID:          id,
		Description: strFrom(args, "description"),
		Cedar:       rawCedar,
		Source:      string(p.Kind),
		Enabled:     en,
		CreatedBy:   string(p.Kind) + ":" + p.ID,
	})
	if err != nil {
		return nil, err
	}
	_ = svc.ReloadCatalog(ctx)
	return rule, nil
}

func (svc *Service) invokePolicyRemove(ctx context.Context, p Principal, tool ToolDef, args map[string]any) (any, error) {
	id := strFrom(args, "id")
	if p.Kind == PrincipalAssistant && !isHumanApproved(ctx) {
		if existing, lErr := svc.store.ListPolicies(); lErr == nil {
			for _, r := range existing {
				if r.ID == id {
					argsBytes, _ := json.Marshal(args)
					apr, err := svc.approvals.Create(Approval{
						PrincipalKind: p.Kind,
						PrincipalID:   p.ID,
						ChannelID:     p.Channel,
						TopicID:       p.TopicID,
						RunID:         p.RunID,
						ToolID:        tool.ID,
						Pack:          tool.Pack,
						ArgsJSON:      string(argsBytes),
						Summary:       fmt.Sprintf("Remove Cedar policy %q", id),
						Reason:        "removing a Cedar policy requires Web/Passkey approval",
						WebOnly:       true,
						Metadata:      map[string]any{"old_cedar": r.Cedar},
					})
					if err != nil {
						return nil, err
					}
					return nil, &ApprovalRequiredError{Approval: apr}
				}
			}
		}
	}
	if err := svc.store.DeletePolicy(id); err != nil {
		return nil, err
	}
	_ = svc.ReloadCatalog(ctx)
	return map[string]any{"ok": true}, nil
}

func (svc *Service) invokePolicyJevConfig(args map[string]any) JevConfig {
	cfg := svc.store.LoadJevConfig()
	if b, ok := args["enabled"].(bool); ok {
		cfg.Enabled = b
	}
	if m := strFrom(args, "model"); m != "" {
		cfg.Model = m
	}
	if gt, ok := args["guarded_tools"].([]any); ok {
		var next []string
		for _, item := range gt {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
				next = append(next, s)
			}
		}
		cfg.GuardedTools = next
	}
	_ = svc.store.SaveJevConfig(cfg)
	return cfg
}

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strSchema(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func intSchema(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func strFrom(m map[string]any, k string) string {
	v, ok := m[k]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func intFrom(m map[string]any, k string, def int) int {
	v, ok := m[k]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return def
	}
}

func allToolsReadOnly(tools []ToolDef) bool {
	if len(tools) == 0 {
		return true
	}
	for _, t := range tools {
		if t.Effect != EffectQuery {
			return false
		}
	}
	return true
}
