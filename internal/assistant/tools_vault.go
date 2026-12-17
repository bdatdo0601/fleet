package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
)

func (e *Engine) dispatchVaultTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "vault_list":
		return e.ListVaultFilesWithPrefix(strArg(args, "vault"), strArg(args, "prefix"), strArg(args, "query"), intArg(args, "limit", 100))
	case "vault_search":
		return e.SearchVaultsWithOptions(ctx, strArg(args, "vault"), strArg(args, "query"), intArg(args, "limit", 15), VaultSearchOptions{
			PathPrefix: strArg(args, "path_prefix"),
			IncludeRaw: boolArg(args, "include_raw"),
		})
	case "vault_read":
		v, mount, err := e.ResolveVault(strArg(args, "vault"))
		if err != nil {
			return nil, err
		}
		rel := strArg(args, "path")
		content, err := v.ReadFile(rel)
		if err != nil {
			return nil, err
		}
		return map[string]string{"vault": mount.Name, "path": rel, "content": content}, nil
	case "vault_append", "vault_write":
		return e.execVaultWriteTool(ctx, name, args, rawArgs, tctx)
	case "vault_delete":
		return e.execVaultDeleteTool(ctx, args, rawArgs, tctx)
	default:
		if strings.HasPrefix(name, "wiki_") {
			return e.dispatchWikiTool(ctx, name, args, tctx)
		}
		return nil, newErr("unknown vault tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) prepareVaultMutation(args map[string]any, tctx *toolExecContext) (*Vault, VaultTarget, string, string, error) {
	v, mount, err := e.ResolveVault(strArg(args, "vault"))
	if err != nil {
		return nil, VaultTarget{}, "", "", err
	}
	if mount.ReadOnly {
		return nil, VaultTarget{}, "", "", newErr(fmt.Sprintf("vault %q is read-only", mount.Name), http.StatusForbidden)
	}
	norm, full, err := v.ResolveRel(strArg(args, "path"))
	if err != nil {
		return nil, VaultTarget{}, "", "", err
	}
	if norm == "_tools" || strings.HasPrefix(norm, "_tools/") {
		return nil, VaultTarget{}, "", "", newErr("_tools/ cannot be modified with vault_write/vault_append/vault_delete; use custom_tool_write or custom_tool_remove", http.StatusForbidden)
	}
	if isUntrustedEventTurn(tctx) && (norm == "_agent" || strings.HasPrefix(norm, "_agent/") || norm == "_skills" || strings.HasPrefix(norm, "_skills/")) {
		return nil, VaultTarget{}, "", "", newErr("modifying _agent/ or _skills/ is forbidden during event-triggered turns", http.StatusForbidden)
	}
	return v, mount, norm, full, nil
}

func (e *Engine) execVaultWriteTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	v, mount, norm, _, err := e.prepareVaultMutation(args, tctx)
	if err != nil {
		return nil, err
	}
	if !IsAutoWritable(norm, mount.AutoWriteDirs) {
		if err := e.checkToolHITL(tctx, "vault_write", name, fmt.Sprintf("Modify protected note %s:%s", mount.Name, norm), cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
	} else if effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "vault_write") == hitlActionDeny {
		return nil, newErr("action "+name+" (vault_write) is denied by HITL policy", http.StatusForbidden)
	}
	var wErr error
	if name == "vault_append" {
		norm, wErr = v.AppendFile(norm, strArg(args, "content"))
	} else {
		norm, wErr = v.WriteFile(norm, strArg(args, "content"))
	}
	if wErr != nil {
		return nil, wErr
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: update "+norm)
	_ = e.SyncVaultIndex(ctx, mount.Name, v.Root, tctx.Config.Embeddings)
	return map[string]string{"vault": mount.Name, "path": norm, "status": "saved"}, nil
}

func (e *Engine) execVaultDeleteTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	v, mount, norm, full, err := e.prepareVaultMutation(args, tctx)
	if err != nil {
		return nil, err
	}
	if err := checkDeletableFile(norm, full); err != nil {
		return nil, err
	}
	if !IsAutoWritable(norm, mount.AutoWriteDirs) {
		if err := e.checkToolHITL(tctx, "vault_delete", "vault_delete", fmt.Sprintf("Delete protected note %s:%s", mount.Name, norm), cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
	} else if effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "vault_delete") == hitlActionDeny {
		return nil, newErr("action vault_delete (vault_delete) is denied by HITL policy", http.StatusForbidden)
	}
	deletedPath, err := v.DeleteFile(norm)
	if err != nil {
		return nil, err
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: delete "+deletedPath)
	_ = e.SyncVaultIndex(ctx, mount.Name, v.Root, tctx.Config.Embeddings)
	return map[string]string{"vault": mount.Name, "path": deletedPath, "status": "deleted"}, nil
}
