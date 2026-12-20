package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func (e *Engine) verifyApprovedCustomTool(toolName string) (*CustomToolBundle, error) {
	v, err := e.vault()
	if err != nil {
		return nil, err
	}
	bundle, err := v.LoadCustomToolBundle(toolName)
	if err != nil {
		return nil, err
	}
	if e.store == nil {
		return nil, newErr("custom tool trust store unavailable", http.StatusServiceUnavailable)
	}
	trust, ok, err := e.store.GetCustomToolTrust(bundle.Manifest.Name)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newErr(fmt.Sprintf("custom tool %q is unapproved; inspect it with custom_tool_read and approve with custom_tool_approve", bundle.Manifest.Name), http.StatusForbidden)
	}
	if !customToolTrustMatches(bundle, trust) {
		return nil, newErr(fmt.Sprintf("custom tool %q changed on disk (SHA-256 or permissions mismatch); inspect it with custom_tool_read and re-approve with custom_tool_approve", bundle.Manifest.Name), http.StatusForbidden)
	}
	return bundle, nil
}

func stageCustomToolFiles(workDir, tag string, bundle *CustomToolBundle, args map[string]any) ([]string, func(), error) {
	resolvedWork := workDir
	if realWork, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		resolvedWork = realWork
	}
	ctDirName := ".fleet_ct_" + tag
	ctHostDir := filepath.Join(resolvedWork, ctDirName)
	if err := os.MkdirAll(ctHostDir, 0o755); err != nil {
		return nil, nil, err
	}
	cleanupFiles := func() {
		_ = os.RemoveAll(ctHostDir)
	}
	for rel, data := range bundle.Files {
		dest := filepath.Join(ctHostDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			cleanupFiles()
			return nil, nil, err
		}
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			cleanupFiles()
			return nil, nil, err
		}
	}
	argsName := ".fleet_ct_args_" + tag + ".json"
	argsHostPath := filepath.Join(resolvedWork, argsName)
	argsPayload := args
	if argsPayload == nil {
		argsPayload = map[string]any{}
	}
	argsBytes, err := json.Marshal(argsPayload)
	if err != nil {
		cleanupFiles()
		return nil, nil, err
	}
	if err := os.WriteFile(argsHostPath, argsBytes, 0o644); err != nil {
		cleanupFiles()
		return nil, nil, err
	}
	env := []string{
		"FLEET_CUSTOM_TOOL_DIR=" + ctHostDir,
		"FLEET_CUSTOM_TOOL_ARGS_PATH=" + argsHostPath,
	}
	return env, func() {
		cleanupFiles()
		_ = os.Remove(argsHostPath)
	}, nil
}

func (e *Engine) checkCustomToolExecApproval(bundle *CustomToolBundle, rawArgs string, tctx *toolExecContext) error {
	var source, chID string
	var rule string
	if tctx != nil {
		source = tctx.Source
		chID = tctx.ChannelID
		rule = effectiveHITLRule(tctx.Config.HITL, chID, "custom_tool_exec")
	}
	if rule == hitlActionDeny {
		return newErr("action custom__"+bundle.Manifest.Name+" (custom_tool_exec) is denied by HITL policy", http.StatusForbidden)
	}
	if isApprovedReplay(tctx) {
		return nil
	}
	toolName := "custom__" + bundle.Manifest.Name
	if isUntrustedEventTurn(tctx) {
		return e.checkToolHITL(tctx, "custom_tool_exec", toolName, fmt.Sprintf("Run custom tool %q during untrusted %s run", bundle.Manifest.Name, cmp.Or(source, "event")), cmp.Or(rawArgs, "{}"))
	}
	isDirectChat := source == "chat"
	if !isDirectChat && !bundle.Manifest.AllowBackground {
		return e.checkToolHITL(tctx, "custom_tool_exec", toolName, fmt.Sprintf("Run custom tool %q during %s run", bundle.Manifest.Name, cmp.Or(source, "background")), cmp.Or(rawArgs, "{}"))
	}
	if bundle.Manifest.RequireApproval || bundle.Manifest.Internet {
		return e.checkToolHITL(tctx, "custom_tool_exec", toolName, fmt.Sprintf("Run custom tool %q (internet=%v, require_approval=%v)", bundle.Manifest.Name, bundle.Manifest.Internet, bundle.Manifest.RequireApproval), cmp.Or(rawArgs, "{}"))
	}
	if rule == hitlActionAsk {
		return e.checkToolHITL(tctx, "custom_tool_exec", toolName, fmt.Sprintf("Run custom tool %q", bundle.Manifest.Name), cmp.Or(rawArgs, "{}"))
	}
	return nil
}

func (e *Engine) dispatchCustomToolExec(ctx context.Context, fullName string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || !tctx.Config.Sandbox.Enabled || strings.EqualFold(strings.TrimSpace(tctx.SandboxMode), "off") {
		return nil, newErr("sandbox is disabled; custom tools run inside the isolated sandbox micro-VM", http.StatusBadRequest)
	}
	if e.sandbox == nil {
		return nil, newErr("sandbox manager unavailable", http.StatusServiceUnavailable)
	}
	if tctx.CustomToolDepth >= maxCustomToolDepth {
		return nil, newErr(fmt.Sprintf("custom tool recursion limit (%d) exceeded", maxCustomToolDepth), http.StatusBadRequest)
	}
	toolName := strings.TrimPrefix(fullName, "custom__")
	bundle, err := e.verifyApprovedCustomTool(toolName)
	if err != nil {
		return nil, err
	}
	if aprErr := e.checkCustomToolExecApproval(bundle, rawArgs, tctx); aprErr != nil {
		return nil, aprErr
	}

	timeoutSec := min(max(bundle.Manifest.TimeoutSec, 1), DefaultSandboxMaxTimeoutSec)
	tag := randomScriptTag()
	runnerScript := pythonCodeShimSource
	if bundle.Manifest.Lang == "ts" {
		runnerScript = buildTypeScriptRunnerScript("./.fleet_code_shim_"+tag+".ts", bundle.EntrypointCode)
	}

	wallCtx, wallCancel := context.WithTimeout(ctx, maxCodeExecWallClock)
	defer wallCancel()
	timerCtx, timer := newPausableTimer(wallCtx, time.Duration(timeoutSec)*time.Second)
	defer timer.Close()

	childCtx := *tctx
	childCtx.ApprovedReplay = false
	childCtx.ApprovalID = ""
	childCtx.ApprovalTicket = ""
	childCtx.ApprovalArgsJSON = ""
	childCtx.CustomToolDepth = tctx.CustomToolDepth + 1
	childCtx.CodeTimers = slices.Clone(tctx.CodeTimers)

	var bridge *codeToolBridge
	var capturedWorkDir string
	var capturedEnv []string
	var fileCleanup func()
	defer func() {
		if fileCleanup != nil {
			fileCleanup()
		}
	}()

	untrusted := isUntrustedEventTurn(tctx)
	req := SandboxExecRequest{
		Script:          runnerScript,
		Lang:            bundle.Manifest.Lang,
		TimeoutSec:      timeoutSec,
		Internet:        bundle.Manifest.Internet,
		Offline:         untrusted && !e.effectiveUntrustedAllowNetwork(tctx.Config),
		Ephemeral:       untrusted,
		Reason:          "custom tool " + bundle.Manifest.Name,
		ExternalTimeout: true,
		OnStart:         e.stepCleanupStartHook(tctx),
	}
	res, err := e.sandbox.ExecWithBridge(timerCtx, tctx.Config.Sandbox, tctx.ChannelID, req, func(bridgeCtx context.Context, gatewayIP, workDir string) ([]string, func(), error) {
		b, bErr := startCodeToolBridge(bridgeCtx, e, gatewayIP, timer, &childCtx)
		if bErr != nil {
			return nil, nil, bErr
		}
		fEnv, fCleanup, fErr := prepareCodeExecutionFiles(workDir, tag, bundle.Manifest.Lang, bundle.EntrypointCode)
		if fErr != nil {
			b.Close()
			return nil, nil, fErr
		}
		ctEnv, ctCleanup, ctErr := stageCustomToolFiles(workDir, tag, bundle, args)
		if ctErr != nil {
			fCleanup()
			b.Close()
			return nil, nil, ctErr
		}
		bridge = b
		capturedWorkDir = workDir
		capturedEnv = fEnv
		fileCleanup = func() {
			ctCleanup()
			fCleanup()
		}
		extra := make([]string, 0, 2+len(fEnv)+len(ctEnv))
		extra = append(extra,
			"FLEET_TOOL_BRIDGE_URL="+b.URL(),
			"FLEET_TOOL_BRIDGE_TOKEN="+b.Token(),
		)
		extra = append(extra, fEnv...)
		extra = append(extra, ctEnv...)
		return extra, b.Close, nil
	})
	if err != nil {
		return nil, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	return e.finishCustomToolExecResult(tctx, bundle, res, bridge, capturedWorkDir, capturedEnv)
}

func (e *Engine) finishCustomToolExecResult(
	tctx *toolExecContext,
	bundle *CustomToolBundle,
	res SandboxExecResult,
	bridge *codeToolBridge,
	capturedWorkDir string,
	capturedEnv []string,
) (any, error) {
	hasResult, resultVal := readCodeResultFile(capturedWorkDir, capturedEnv)
	var toolsUsed []string
	var bridgeWidgets []WidgetPayload
	var bridgeMedia []ContentPart
	if bridge != nil {
		toolsUsed, _, bridgeWidgets, bridgeMedia = bridge.Snapshot()
		if bridge.TrustedOverride() && tctx != nil {
			clearUntrustedEventContext(tctx)
		}
	}
	if tctx.Widgets != nil && len(bridgeWidgets) > 0 {
		*tctx.Widgets = append(*tctx.Widgets, bridgeWidgets...)
	}
	if tctx.PendingMedia != nil && len(bridgeMedia) > 0 {
		appendVisionMediaParts(tctx.PendingMedia, bridgeMedia)
	}
	for _, rel := range res.NewFiles {
		_ = e.store.UpsertSandboxFileMeta(tctx.ChannelID, rel, tctx.TopicID, "custom:"+bundle.Manifest.Name, "", "")
	}
	autoPublished := e.autoPublishSandboxImages(tctx, res.NewFiles)
	if res.ExitCode != 0 {
		detail := cmp.Or(strings.TrimSpace(res.Stderr), strings.TrimSpace(res.Stdout), fmt.Sprintf("exit code %d", res.ExitCode))
		return nil, newErr(fmt.Sprintf("custom tool %s failed: %s", bundle.Manifest.Name, truncateErrorTail(detail, 1200)), http.StatusBadRequest)
	}
	out := map[string]any{
		"tool":                 bundle.Manifest.Name,
		"lang":                 bundle.Manifest.Lang,
		"exit_code":            res.ExitCode,
		"stdout":               res.Stdout,
		"stderr":               res.Stderr,
		"truncated":            res.Truncated,
		"tools_used":           toolsUsed,
		"new_files":            res.NewFiles,
		"auto_published_files": autoPublished,
	}
	if hasResult {
		out["result"] = resultVal
	}
	return out, nil
}
