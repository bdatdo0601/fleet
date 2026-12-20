package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
)

func (e *Engine) execRoleListTool(args map[string]any) (any, error) {
	roles, err := e.ListAgentRoles(strArg(args, "repo_path"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"roles": roles}, nil
}

func (e *Engine) execRoleReadTool(args map[string]any) (any, error) {
	role, err := e.ResolveAgentRole(strArg(args, "slug"), strArg(args, "repo_path"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"role": role}, nil
}

func (e *Engine) execRoleSaveTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("role_save is forbidden during untrusted event turns", http.StatusForbidden)
	}
	slug := strArg(args, "slug")
	content := strArg(args, "content")
	if err := e.checkToolHITL(tctx, "role_save", "role_save", fmt.Sprintf("Save agent role _agents/%s.md", slug), cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	role, err := e.SaveVaultAgentRoleContext(ctx, slug, content)
	if err != nil {
		return nil, err
	}
	return map[string]any{"role": role}, nil
}

func (e *Engine) execRoleDeleteTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("role_delete is forbidden during untrusted event turns", http.StatusForbidden)
	}
	slug := strArg(args, "slug")
	if err := e.checkToolHITL(tctx, "role_delete", "role_delete", fmt.Sprintf("Delete agent role _agents/%s.md", slug), cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	if err := e.DeleteVaultAgentRoleContext(ctx, slug); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "slug": slug}, nil
}
