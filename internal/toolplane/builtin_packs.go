package toolplane

import (
	"context"
	"encoding/json"
	"fmt"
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

func (svc *Service) invokeMemoryTool(p Principal, id string, args map[string]any) (any, error) {
	switch id {
	case "memory.search":
		return svc.memory.Search(memory.SearchFilter{
			Query:            strFrom(args, "query"),
			Scope:            strFrom(args, "scope"),
			IncludeGraphHops: true,
			Limit:            intFrom(args, "limit", 20),
		})
	case "memory.get":
		return svc.memory.Get(strFrom(args, "scope"), strFrom(args, "key"), false)
	case "memory.set":
		var pinned *bool
		if raw, ok := args["pinned"].(bool); ok {
			pinned = &raw
		} else if strings.EqualFold(strFrom(args, "tier"), "always") {
			v := true
			pinned = &v
		}
		return svc.memory.Upsert(memory.UpsertParams{
			Scope:     strFrom(args, "scope"),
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
		err := svc.memory.Delete(strFrom(args, "scope"), strFrom(args, "key"), false, p.Device, string(p.Kind), p.SessionID, "toolplane delete")
		return map[string]any{"ok": err == nil}, err
	default:
		return nil, newErr(404, "unknown_tool", "unknown built-in tool "+id)
	}
}

func (svc *Service) invokeEventsTool(p Principal, id string, args map[string]any) (any, error) {
	switch id {
	case "events.list":
		evs, err := svc.events.List(events.Filter{TypePrefix: strFrom(args, "type"), Limit: intFrom(args, "limit", 25)})
		return map[string]any{"events": evs}, err
	case "events.emit":
		ev, dedup, err := svc.events.Publish(events.Event{
			Type:     strFrom(args, "type"),
			Severity: strFrom(args, "severity"),
			Source:   "toolplane:" + string(p.Kind),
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
		b, _ := json.Marshal(args)
		var g SessionGrant
		if err := json.Unmarshal(b, &g); err != nil {
			return nil, err
		}
		saved, err := svc.store.UpsertGrant(g)
		if err == nil {
			_ = svc.ReloadCatalog(ctx)
		}
		return saved, err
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

func (svc *Service) invokePolicyUpsert(ctx context.Context, p Principal, tool ToolDef, args map[string]any) (any, error) {
	rawCedar := strFrom(args, "cedar")
	if err := ValidateCedar(rawCedar); err != nil {
		return nil, err
	}
	id := strFrom(args, "id")
	oldCedar := ""
	if existing, lErr := svc.store.ListPolicies(); lErr == nil {
		for _, r := range existing {
			if r.ID == id {
				oldCedar = r.Cedar
				break
			}
		}
	}
	if p.Kind == PrincipalAssistant && IsRelaxation(oldCedar, rawCedar) {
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
			Metadata:      map[string]any{"old_cedar": oldCedar, "new_cedar": rawCedar},
		})
		if err != nil {
			return nil, err
		}
		return nil, &ApprovalRequiredError{Approval: apr}
	}
	en := true
	if b, ok := args["enabled"].(bool); ok {
		en = b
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
	if p.Kind == PrincipalAssistant {
		if existing, lErr := svc.store.ListPolicies(); lErr == nil {
			for _, r := range existing {
				if r.ID == id && strings.Contains(strings.ToLower(r.Cedar), "forbid") {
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
						Summary:       fmt.Sprintf("Remove forbid Cedar policy %q", id),
						Reason:        "removing a forbid policy requires Web/Passkey approval",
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
