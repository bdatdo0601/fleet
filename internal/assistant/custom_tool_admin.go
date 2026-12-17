package assistant

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"strings"
)

func customAdminToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("custom_tool_list", "List runtime custom tools in _tools/ with their trust status (approved, unapproved, modified, invalid), SHA-256 digest, and permissions.", schemaObj(map[string]any{})),
		makeToolSpec("custom_tool_read", "Inspect a _tools/<name>/ bundle manifest, entrypoint code, companion file list (or a specific file), and SHA-256 trust status.", schemaObj(map[string]any{
			"name": strProp("Custom tool name"),
			"file": strProp("Optional relative file path inside _tools/<name>/ to read"),
		}, "name")),
		makeToolSpec("custom_tool_write", "Create or update a hot-reloadable runtime custom tool under _tools/<name>/ (direct user chat only; approval-gated; saves SHA-256 trust so custom.<name> is immediately usable).", schemaObj(map[string]any{
			"name":             strProp("Snake_case tool identifier matching ^[a-z][a-z0-9_]{0,47}$"),
			"description":      strProp("Concise description of what the tool does and expects"),
			"lang":             strProp("Runtime language: python (default, run.py) or ts (run.ts)"),
			"code":             strProp("Entrypoint script reading ARGS and returning RESULT/last expression; can call fleet.*, vault.*, mcp.*, creds.*, ui.*"),
			"parameters":       map[string]any{"type": "object", "description": "JSON Schema object describing expected input arguments"},
			"files":            map[string]any{"type": "object", "description": "Optional map of relative companion filenames to UTF-8 text contents"},
			"internet":         boolProp("Allow sandbox egress proxy when running this tool (default false; prompts for approval on run if true)"),
			"require_approval": boolProp("Require HITL approval each time this tool runs (default false)"),
			"allow_background": boolProp("Allow background timer/event turns to run this tool without approval (default false)"),
			"timeout_sec":      intProp("Execution timeout in seconds (default 60, max 300)"),
		}, "name", "description", "code")),
		makeToolSpec("custom_tool_approve", "Inspect and approve an unapproved or externally modified _tools/<name>/ bundle by recording its current SHA-256 digest (direct user chat only; approval-gated).", schemaObj(map[string]any{
			"name": strProp("Custom tool name to trust"),
		}, "name")),
		makeToolSpec("custom_tool_remove", "Delete a _tools/<name>/ custom tool bundle and revoke its trust record (direct user chat only; approval-gated).", schemaObj(map[string]any{
			"name": strProp("Custom tool name to delete"),
		}, "name")),
	}
}

func (e *Engine) dispatchCustomToolAdmin(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "custom_tool_list":
		summaries, _ := e.listCustomToolSummaries()
		return map[string]any{"tools": summaries, "count": len(summaries)}, nil
	case "custom_tool_read":
		return e.execCustomToolRead(args)
	case "custom_tool_write":
		return e.execCustomToolWrite(ctx, args, rawArgs, tctx)
	case "custom_tool_approve":
		return e.execCustomToolApprove(ctx, args, rawArgs, tctx)
	case "custom_tool_remove":
		return e.execCustomToolRemove(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown custom admin tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execCustomToolRead(args map[string]any) (any, error) {
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	bundle, err := v.LoadCustomToolBundle(strArg(args, "name"))
	if err != nil {
		return nil, err
	}
	status := customToolStatusUnapproved
	if e.store != nil {
		if trust, ok, _ := e.store.GetCustomToolTrust(bundle.Manifest.Name); ok {
			if customToolTrustMatches(bundle, trust) {
				status = customToolStatusApproved
			} else {
				status = customToolStatusModified
			}
		}
	}
	if fileRel := strings.TrimSpace(strArg(args, "file")); fileRel != "" {
		clean := filepath.ToSlash(filepath.Clean(fileRel))
		data, ok := bundle.Files[clean]
		if !ok {
			return nil, newErr(fmt.Sprintf("file %q not found in custom tool %q", fileRel, bundle.Manifest.Name), http.StatusNotFound)
		}
		return map[string]any{
			"name":    bundle.Manifest.Name,
			"file":    clean,
			"content": string(data),
			"status":  status,
			"sha256":  bundle.SHA256,
		}, nil
	}
	summary := customToolBundleSummary(bundle, status)
	return map[string]any{
		"summary":    summary,
		"manifest":   bundle.Manifest,
		"entrypoint": bundle.EntrypointRel,
		"code":       bundle.EntrypointCode,
	}, nil
}

func parseCustomToolWriteInput(args map[string]any) (CustomToolManifest, string, map[string][]byte, error) {
	var params map[string]any
	if rawParams, ok := args["parameters"].(map[string]any); ok {
		params = rawParams
	}
	extraFiles := make(map[string][]byte)
	if rawFiles, ok := args["files"].(map[string]any); ok {
		for k, val := range rawFiles {
			s, isStr := val.(string)
			if !isStr {
				return CustomToolManifest{}, "", nil, newErr(fmt.Sprintf("companion file %q must be a UTF-8 string", k), http.StatusBadRequest)
			}
			extraFiles[k] = []byte(s)
		}
	}
	manifest := CustomToolManifest{
		Name:            strArg(args, "name"),
		Description:     strArg(args, "description"),
		Lang:            cmp.Or(strArg(args, "lang"), "python"),
		Parameters:      params,
		Internet:        boolArg(args, "internet"),
		RequireApproval: boolArg(args, "require_approval"),
		AllowBackground: boolArg(args, "allow_background"),
		TimeoutSec:      intArg(args, "timeout_sec", defaultCodeExecTimeout),
	}
	return manifest, strArg(args, "code"), extraFiles, nil
}

func markToolsDirty(tctx *toolExecContext) {
	if tctx != nil && tctx.ToolsDirty != nil {
		tctx.ToolsDirty.Store(true)
	}
}

func (e *Engine) execCustomToolWrite(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("custom_tool_write is only allowed during direct user chat", http.StatusForbidden)
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	manifest, code, extraFiles, err := parseCustomToolWriteInput(args)
	if err != nil {
		return nil, err
	}
	norm, files, err := buildCustomToolBundleMap(manifest, code, extraFiles)
	if err != nil {
		return nil, err
	}
	previewHash := ComputeCustomToolHash(files)
	if err := e.checkToolHITL(tctx, "custom_tool", "custom_tool_write", fmt.Sprintf("Save & trust custom %s tool %q (sha256=%s, internet=%v, allow_background=%v)", norm.Lang, norm.Name, truncateText(previewHash, 12), norm.Internet, norm.AllowBackground), cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	bundle, err := v.SaveCustomToolBundle(norm, code, extraFiles)
	if err != nil {
		return nil, err
	}
	if e.store != nil {
		if err := e.store.UpsertCustomToolTrust(CustomToolTrust{
			Name:            bundle.Manifest.Name,
			ContentSHA256:   bundle.SHA256,
			Lang:            bundle.Manifest.Lang,
			Internet:        bundle.Manifest.Internet,
			RequireApproval: bundle.Manifest.RequireApproval,
			AllowBackground: bundle.Manifest.AllowBackground,
			ApprovedBy:      cmp.Or(tctx.Source, "chat"),
		}); err != nil {
			return nil, err
		}
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: update custom tool "+bundle.Manifest.Name)
	markToolsDirty(tctx)
	return customToolBundleSummary(bundle, customToolStatusApproved), nil
}

func (e *Engine) execCustomToolApprove(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("custom_tool_approve is only allowed during direct user chat", http.StatusForbidden)
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	bundle, err := v.LoadCustomToolBundle(strArg(args, "name"))
	if err != nil {
		return nil, err
	}
	if isApprovedReplay(tctx) {
		if err := verifyApprovedCustomToolBundleHash(bundle.SHA256, cmp.Or(tctx.ApprovalArgsJSON, rawArgs), bundle.Manifest.Name); err != nil {
			return nil, err
		}
	}
	pinnedArgs := buildPinnedCustomToolApproveArgs(args, rawArgs, bundle)
	if err := e.checkToolHITL(tctx, "custom_tool", "custom_tool_approve", fmt.Sprintf("Approve custom %s tool %q (sha256=%s, internet=%v, allow_background=%v)", bundle.Manifest.Lang, bundle.Manifest.Name, truncateText(bundle.SHA256, 12), bundle.Manifest.Internet, bundle.Manifest.AllowBackground), pinnedArgs); err != nil {
		return nil, err
	}
	if e.store != nil {
		if err := e.store.UpsertCustomToolTrust(CustomToolTrust{
			Name:            bundle.Manifest.Name,
			ContentSHA256:   bundle.SHA256,
			Lang:            bundle.Manifest.Lang,
			Internet:        bundle.Manifest.Internet,
			RequireApproval: bundle.Manifest.RequireApproval,
			AllowBackground: bundle.Manifest.AllowBackground,
			ApprovedBy:      cmp.Or(tctx.Source, "chat"),
		}); err != nil {
			return nil, err
		}
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: approve custom tool "+bundle.Manifest.Name)
	markToolsDirty(tctx)
	return customToolBundleSummary(bundle, customToolStatusApproved), nil
}

func buildPinnedCustomToolApproveArgs(args map[string]any, rawArgs string, bundle *CustomToolBundle) string {
	enriched := make(map[string]any, len(args)+2)
	maps.Copy(enriched, args)
	enriched["name"] = bundle.Manifest.Name
	enriched["expected_sha256"] = bundle.SHA256
	if b, err := json.Marshal(enriched); err == nil {
		return string(b)
	}
	return cmp.Or(rawArgs, "{}")
}

func verifyApprovedCustomToolBundleHash(actualSHA256, rawArgs, toolName string) error {
	var parsed map[string]any
	if strings.TrimSpace(rawArgs) == "" || json.Unmarshal([]byte(rawArgs), &parsed) != nil || parsed == nil {
		return newErr(fmt.Sprintf("custom tool %q approval missing expected_sha256", toolName), http.StatusConflict)
	}
	expected := strings.ToLower(strings.TrimSpace(strArg(parsed, "expected_sha256")))
	actual := strings.ToLower(strings.TrimSpace(actualSHA256))
	if expected == "" || len(expected) != len(actual) || subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) != 1 {
		return newErr(fmt.Sprintf("custom tool %q bundle SHA-256 changed since approval prompt; re-run approval for updated hash", toolName), http.StatusConflict)
	}
	return nil
}

func (e *Engine) execCustomToolRemove(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("custom_tool_remove is only allowed during direct user chat", http.StatusForbidden)
	}
	cleanName, err := validateCustomToolName(strArg(args, "name"))
	if err != nil {
		return nil, err
	}
	if err := e.checkToolHITL(tctx, "custom_tool", "custom_tool_remove", fmt.Sprintf("Remove custom tool %q", cleanName), cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	if err := v.RemoveCustomTool(cleanName); err != nil {
		return nil, err
	}
	if e.store != nil {
		_ = e.store.DeleteCustomToolTrust(cleanName)
	}
	v.MaybeGitCommitContext(ctx, tctx.Config.GitAutoCommit, "assistant: remove custom tool "+cleanName)
	markToolsDirty(tctx)
	return map[string]any{"removed": cleanName}, nil
}
