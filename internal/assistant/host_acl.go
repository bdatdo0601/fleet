package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

func hostRequestPathAccessToolSpec() ToolSpec {
	return makeToolSpec(
		"host_request_path_access",
		"Request one-time human approval (Web Console or CLI only) to grant the assistant macOS POSIX ACL access to an owner host directory (e.g. an Obsidian vault or project folder). Direct chat only; secret directories (.ssh, .fleet, Keychains, etc.) are forbidden.",
		schemaObj(map[string]any{
			"path":   strProp("Absolute host directory path (or ~/... relative to owner home)"),
			"mode":   strProp("Access mode: read_only (default) or read_write"),
			"reason": strProp("Clear explanation of why access to this directory is needed"),
		}, "path", "reason"),
	)
}

func isDeniedACLRequestPath(stateRoot, rawPath string) bool {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || trimmed == "~" || trimmed == "/" {
		return true
	}
	if after, ok := strings.CutPrefix(trimmed, "~/"); ok {
		rest := filepath.ToSlash(filepath.Clean(after))
		restCmp := strings.ToLower(rest)
		for _, prefix := range []string{
			".fleet", ".fleet-cache", ".ssh", ".gnupg", ".aws", ".kube",
			".netrc", ".git-credentials", ".npmrc", ".pypirc", ".docker",
			".config/gh", "Library/Keychains", "Library/Cookies",
			"Library/Application Support/1Password", "Library/Group Containers",
		} {
			pCmp := strings.ToLower(prefix)
			// Match equal, descendant, AND ancestor (e.g. ~/Library or ~/.config), case-insensitively.
			if restCmp == pCmp || strings.HasPrefix(restCmp, pCmp+"/") || strings.HasPrefix(pCmp, restCmp+"/") {
				return true
			}
		}
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		cleanHome, resolvedHome := canonicalizeHostPath(home)
		cleanTarget, resolvedTarget := canonicalizeHostPath(ResolveVaultRoot(trimmed, ""))
		if cleanTarget == cleanHome || (resolvedHome != "" && resolvedTarget == resolvedHome) {
			return true
		}
	}
	if _, err := system.ValidateACLPath(stateRoot, home, trimmed); err != nil {
		return true
	}
	candClean, candResolved := canonicalizeHostPath(ResolveVaultRoot(trimmed, ""))
	for _, d := range hostDeniedPaths(stateRoot) {
		dClean, dResolved := canonicalizeHostPath(d)
		if isPathEqualOrUnder(candClean, dClean) || isPathEqualOrUnder(candResolved, dResolved) ||
			isPathEqualOrUnder(dClean, candClean) || isPathEqualOrUnder(dResolved, candResolved) {
			return true
		}
	}
	return false
}

func (e *Engine) execHostRequestPathAccessTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if err := ensureDirectChatHostTool(tctx); err != nil {
		return nil, err
	}
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("host_request_path_access is forbidden during untrusted event turns", http.StatusForbidden)
	}
	rawPath := strings.TrimSpace(strArg(args, "path"))
	reason := strings.TrimSpace(strArg(args, "reason"))
	mode := strings.ToLower(strings.TrimSpace(cmp.Or(strArg(args, "mode"), HostPathModeReadOnly)))
	if rawPath == "" {
		return nil, newErr("path is required", http.StatusBadRequest)
	}
	if reason == "" {
		return nil, newErr("reason is required", http.StatusBadRequest)
	}
	if mode != HostPathModeReadOnly && mode != HostPathModeReadWrite {
		return nil, newErr(fmt.Sprintf("invalid mode %q (expected read_only or read_write)", mode), http.StatusBadRequest)
	}
	if isDeniedACLRequestPath(e.stateRoot, rawPath) {
		return nil, newErr("requested path targets a protected or secret directory", http.StatusForbidden)
	}
	if e.deps == nil {
		return nil, newErr("fleet host RPC dependencies unavailable", http.StatusServiceUnavailable)
	}

	if tctx.Source != "approval" {
		summary := fmt.Sprintf("Grant %s POSIX ACL (%s) on %s — %s", paths.DefaultAssistantUser, mode, rawPath, truncateText(reason, 100))
		if err := e.checkToolHITL(tctx, "host_acl_grant", "host_request_path_access", summary, cmp.Or(rawArgs, "{}")); err != nil {
			return nil, err
		}
	}

	effectiveArgs := cmp.Or(tctx.ApprovalArgsJSON, rawArgs, "{}")
	// Normalize non-~/ relative segments when already absolute.
	if filepath.IsAbs(rawPath) {
		rawPath = filepath.Clean(rawPath)
	}
	grant, err := e.deps.GrantHostPathACL(ctx, rawPath, mode, reason, tctx.ApprovalID, tctx.ApprovalTicket, effectiveArgs)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"granted": true,
		"grant":   grant,
	}, nil
}
