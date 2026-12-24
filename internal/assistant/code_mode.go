package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/codemode"
)

func effectiveCodeMode(cfg Config, sandboxMode string) string {
	if !cfg.Sandbox.Enabled || strings.EqualFold(strings.TrimSpace(sandboxMode), "off") {
		return CodeModeOff
	}
	return NormalizeCodeMode(cfg.Sandbox.CodeMode)
}

func codeModeToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec(
			"tools_search",
			"Search available assistant tools by keyword or namespace (fleet, mcp, mcp_admin, config, skill, custom, custom_admin, action_admin, vault, host, sandbox, creds, timer, ui, util) and see compact Python/TypeScript call signatures plus inactive on-demand MCP server hints. Skip if tool names and args are already known.",
			schemaObj(map[string]any{
				"query":              strProp("Optional search keywords (omit or empty to list top tools and namespace counts)"),
				"namespace":          strProp("Optional namespace filter (e.g. fleet, mcp, mcp_admin, config, skill, custom, custom_admin, action_admin, vault, host, sandbox, creds, timer, ui)"),
				"lang":               strProp("Signature language: python (default) or ts"),
				"limit":              intProp("Max tools to return (default 15, max 40)"),
				"include_interfaces": boolProp("Include full typed parameter interfaces inline (up to 10 matched tools) to avoid a follow-up tools_info round"),
			}),
		),
		makeToolSpec(
			"tools_info",
			"Get full typed Python TypedDict or TypeScript interfaces when compact signatures from tools_search or mcp_activate are not sufficient. Skip if parameter names and types are already clear; batch multiple names in one call.",
			schemaObj(map[string]any{
				"names": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Tool names or call paths (e.g. [\"fleet.list_agents\", \"mcp.gmail.search_messages\", \"mcp_configure\"])",
				},
				"lang": strProp("Interface language: python (default) or ts"),
			}, "names"),
		),
		makeToolSpec(
			"code_exec",
			"Execute Python 3 or Bun TypeScript inside the channel's sandbox workspace (cwd is the workspace root `.` — use relative paths like `in/...` and `out/...`, NOT `/work/...`) with direct programmatic access to Fleet, Vault, MCP, Host, Config, Skill, Credential, UI, and Sandbox file tools. In Python, all namespaces (`fleet`, `mcp`, `mcp_admin`, `skill`, `sandbox`, `creds`, `tools`, etc.) and `tools.parallel(...)` are pre-imported and synchronous (do NOT use `await` or `import tools`). In TypeScript, use `await` and `await Promise.all(...)`. Supports live human approval pause/resume.",
			schemaObj(map[string]any{
				"code":        strProp("Python or TypeScript code to execute. In Python, call pre-imported namespaces synchronously (no await, no import tools) and the final expression (or RESULT variable) is returned; in TypeScript, use await and return ..."),
				"lang":        strProp("Execution language: python (default) or ts"),
				"workdir":     strProp("Relative working directory inside the sandbox workspace (default .)"),
				"timeout_sec": intProp("Script execution timeout in seconds (default 60, max 300; paused while waiting on bridged tool calls and human approvals, capped at 15m wall clock)"),
				"reason":      strProp("Plain-English 1-sentence intention explaining what this script does and why (shown on approval cards)"),
			}, "code"),
		),
	}
}

func buildCodeModePromptSectionForTurn(cfg Config, mode string, disableHostTools bool) string {
	if mode == CodeModeOff {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Code Mode\n")
	if mode == CodeModeOnly {
		b.WriteString("- **Code-only:** 4 top-level tools (`tools_search`, `tools_info`, `code_exec`, `sandbox_reset`). NEVER claim a tool is missing because it is absent from top-level schemas — use `tools_search(include_interfaces=true)` or batch `tools_info` (skip if known) and run in `code_exec` (`python`/`ts`); `sandbox_reset` is top-level only.\n")
	} else {
		b.WriteString("- **Hybrid Code Mode:** call tools directly or batch workflows in `code_exec` (`python` or `ts`).\n")
	}
	hostNs := "`host.*`, "
	if disableHostTools {
		hostNs = ""
	}
	fmt.Fprintf(&b, "- Namespaces: `fleet.*`, `vault.*`, %s`sandbox.*`, `skill.*`, `custom.*`, `custom_admin.*`, `action_admin.*`, `config.*`, `mcp_admin.*`, `mcp.<server>.<tool>`, `creds.*`, `timer.*`, `ui.*`, `util.*`, `tools.<name>(...)`. Hot-reloads apply next line.\n", hostNs)
	fmt.Fprintf(&b, "- Batch discovery, reads, and UI in one `code_exec` (Python: pre-imported sync namespaces + sync `tools.parallel(...)` + `RESULT`, NEVER `await`; TS: `await Promise.all` + `return`; use relative paths `in/...`, `out/...`, `.` — `/work` does not exist on host; `session.*` commits on exit 0; 15m wall cap; <=3 rounds; HITL %ds; include `reason`).\n",
		normalizeSandboxConfig(cfg.Sandbox).CodeApprovalTimeoutSec)
	return b.String()
}

func (e *Engine) dispatchCodeModeTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "tools_search":
		return e.execToolsSearch(ctx, args, tctx)
	case "tools_info":
		return e.execToolsInfo(ctx, args, tctx)
	case "code_exec":
		return e.execCodeExecTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown code mode tool "+name, http.StatusBadRequest)
	}
}

func validateCodeExecLang(rawLang string) (string, error) {
	clean := strings.ToLower(cmp.Or(strings.TrimSpace(rawLang), "python"))
	switch clean {
	case "python", "python3":
		return "python", nil
	case "ts", "typescript", "js", "javascript":
		return "ts", nil
	default:
		return "", newErr(fmt.Sprintf("unsupported code_exec lang %q (use python or ts)", rawLang), http.StatusBadRequest)
	}
}

var codeExecCallRe = regexp.MustCompile(`\b(?:mcp\.[a-zA-Z0-9_]+\.[a-zA-Z0-9_]+|(?:fleet|vault|sandbox|host|skill|custom|custom_admin|action_admin|config|mcp_admin|creds|timer|ui|util|tools)\.[a-zA-Z0-9_]+)\s*\(`)

func extractCodeExecToolCalls(code string) []string {
	matches := codeExecCallRe.FindAllString(code, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	out := make([]string, 0, len(matches))
	for _, raw := range matches {
		name := strings.TrimSpace(strings.TrimSuffix(raw, "("))
		if name == "" || name == "tools.parallel" || name == "tools.sleep" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func summarizeCodeExecIntent(lang, code, reason, source string) string {
	cleanReason := truncateText(strings.TrimSpace(reason), 140)
	calls := extractCodeExecToolCalls(code)
	callsStr := ""
	if len(calls) > 0 {
		shown := calls
		suffix := ""
		if len(calls) > 4 {
			shown = calls[:4]
			suffix = fmt.Sprintf(" +%d more", len(calls)-4)
		}
		callsStr = strings.Join(shown, ", ") + suffix
	}
	if cleanReason != "" {
		if callsStr != "" {
			return fmt.Sprintf("%s (calls: %s)", cleanReason, callsStr)
		}
		return cleanReason
	}
	if callsStr != "" {
		if !isDirectChatSource(source) && strings.TrimSpace(source) != "" {
			return fmt.Sprintf("Run %s script calling %s during %s", lang, callsStr, strings.TrimSpace(source))
		}
		return fmt.Sprintf("Run %s script calling %s", lang, callsStr)
	}
	if !isDirectChatSource(source) && strings.TrimSpace(source) != "" {
		return fmt.Sprintf("Run %s code_exec during %s run", lang, strings.TrimSpace(source))
	}
	return fmt.Sprintf("Run %s code_exec", lang)
}

func (e *Engine) execCodeExecTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if !tctx.Config.Sandbox.Enabled {
		return nil, newErr("sandbox is disabled; enable it in Assistant Settings", http.StatusBadRequest)
	}
	if strings.EqualFold(strings.TrimSpace(tctx.SandboxMode), "off") {
		return nil, newErr("sandbox is disabled for this turn", http.StatusBadRequest)
	}
	if e.sandbox == nil && e.ToolPlane() == nil {
		return nil, newErr("sandbox manager unavailable", http.StatusServiceUnavailable)
	}
	code := strArg(args, "code")
	if strings.TrimSpace(code) == "" {
		return nil, newErr("code is required", http.StatusBadRequest)
	}
	lang, err := validateCodeExecLang(strArg(args, "lang"))
	if err != nil {
		return nil, err
	}
	if err := e.checkCodeExecHITL(lang, code, rawArgs, tctx, strArg(args, "reason")); err != nil {
		return nil, err
	}

	timeoutSec := intArg(args, "timeout_sec", defaultCodeExecTimeout)
	if timeoutSec <= 0 {
		timeoutSec = defaultCodeExecTimeout
	}
	maxT := tctx.Config.Sandbox.MaxTimeoutSec
	if maxT <= 0 {
		maxT = DefaultSandboxMaxTimeoutSec
	}
	timeoutSec = min(timeoutSec, maxT)
	untrusted := isUntrustedEventTurn(tctx)

	if e.sandbox == nil {
		return e.execCodeExecViaCodeMode(ctx, lang, code, timeoutSec, untrusted, tctx)
	}

	tag := randomScriptTag()
	runnerScript := pythonCodeShimSource
	if lang == "ts" {
		runnerScript = buildTypeScriptRunnerScript("./.fleet_code_shim_"+tag+".ts", code)
	}

	wallCtx, wallCancel := context.WithTimeout(ctx, maxCodeExecWallClock)
	defer wallCancel()
	timerCtx, timer := newPausableTimer(wallCtx, time.Duration(timeoutSec)*time.Second)
	defer timer.Close()

	var bridge *codeToolBridge
	var capturedWorkDir string
	var capturedEnv []string
	var fileCleanup func()
	defer func() {
		if fileCleanup != nil {
			fileCleanup()
		}
	}()

	started := time.Now()
	req := SandboxExecRequest{
		Script:          runnerScript,
		Lang:            lang,
		Workdir:         strArg(args, "workdir"),
		TimeoutSec:      timeoutSec,
		Offline:         untrusted && !e.effectiveUntrustedAllowNetwork(tctx.Config),
		Ephemeral:       untrusted,
		Reason:          strArg(args, "reason"),
		ExternalTimeout: true,
		OnStart:         e.stepCleanupStartHook(tctx),
	}
	res, err := e.sandbox.ExecWithBridge(timerCtx, tctx.Config.Sandbox, tctx.ChannelID, req, func(bridgeCtx context.Context, gatewayIP, workDir string) ([]string, func(), error) {
		b, bErr := startCodeToolBridge(bridgeCtx, e, gatewayIP, timer, tctx)
		if bErr != nil {
			return nil, nil, bErr
		}
		fEnv, fCleanup, fErr := prepareCodeExecutionFiles(workDir, tag, lang, code)
		if fErr != nil {
			b.Close()
			return nil, nil, fErr
		}
		bridge = b
		capturedWorkDir = workDir
		capturedEnv = fEnv
		fileCleanup = fCleanup
		extra := make([]string, 0, len(fEnv)+2)
		extra = append(extra,
			"FLEET_TOOL_BRIDGE_URL="+b.URL(),
			"FLEET_TOOL_BRIDGE_TOKEN="+b.Token(),
		)
		extra = append(extra, fEnv...)
		return extra, b.Close, nil
	})
	if err != nil {
		return nil, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	e.commitCodeSessionIfClean(timerCtx, bridge, res.ExitCode, tctx)
	durMs := time.Since(started).Milliseconds()
	return e.buildCodeExecResult(tctx, lang, code, res, durMs, bridge, capturedWorkDir, capturedEnv), nil
}

func (e *Engine) checkCodeExecHITL(lang, code, rawArgs string, tctx *toolExecContext, reason string) error {
	intentSummary := summarizeCodeExecIntent(lang, code, reason, tctx.Source)
	if isDirectChatSource(tctx.Source) {
		rule := effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "sandbox_exec")
		if rule != hitlActionDeny && rule != hitlActionAsk {
			return nil
		}
		return e.checkToolHITL(tctx, "sandbox_exec", "code_exec", intentSummary, cmp.Or(rawArgs, "{}"))
	}
	if !isApprovedReplay(tctx) {
		return e.checkToolHITL(tctx, "sandbox_exec", "code_exec", intentSummary, cmp.Or(rawArgs, "{}"))
	}
	return nil
}

func (e *Engine) execCodeExecViaCodeMode(ctx context.Context, lang, code string, timeoutSec int, untrusted bool, tctx *toolExecContext) (any, error) {
	cmRes, cmErr := codemode.Execute(ctx, nil, codemode.ExecRequest{
		Lang:       lang,
		Code:       code,
		Offline:    untrusted && !e.effectiveUntrustedAllowNetwork(tctx.Config),
		Ephemeral:  untrusted,
		Timeout:    time.Duration(timeoutSec) * time.Second,
		Dispatcher: e.newCompositeDispatcher(tctx),
	})
	if cmErr != nil {
		return nil, cmErr
	}
	return map[string]any{
		"exit_code":   cmRes.ExitCode,
		"stdout":      cmRes.Stdout,
		"stderr":      cmRes.Stderr,
		"has_result":  cmRes.HasResult,
		"result":      cmRes.Result,
		"truncated":   cmRes.Truncated,
		"tools_used":  cmRes.ToolsUsed,
		"tool_calls":  cmRes.Calls,
		"duration_ms": cmRes.DurationMs,
	}, nil
}

func (e *Engine) commitCodeSessionIfClean(timerCtx context.Context, bridge *codeToolBridge, exitCode int, tctx *toolExecContext) {
	if bridge != nil && timerCtx.Err() == nil && exitCode == 0 {
		e.warnErr("commit code session data failed", bridge.CommitSessionDraft(), "channel_id", tctx.ChannelID, "topic_id", tctx.TopicID)
	}
}

func (b *codeToolBridge) URL() string {
	return "http://" + b.listener.Addr().String()
}

func (b *codeToolBridge) Token() string {
	return b.token
}

func truncateErrorTail(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return "..." + s[len(s)-maxLen:]
}

func (e *Engine) buildCodeExecResult(
	tctx *toolExecContext,
	lang, code string,
	res SandboxExecResult,
	durMs int64,
	bridge *codeToolBridge,
	capturedWorkDir string,
	capturedEnv []string,
) map[string]any {
	hasResult, resultVal := readCodeResultFile(capturedWorkDir, capturedEnv)
	var toolsUsed []string
	var toolCalls int
	var bridgeWidgets []WidgetPayload
	var bridgeMedia []ContentPart
	if bridge != nil {
		toolsUsed, toolCalls, bridgeWidgets, bridgeMedia = bridge.Snapshot()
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
		_ = e.store.UpsertSandboxFileMeta(tctx.ChannelID, rel, tctx.TopicID, "code_exec", "", "")
	}
	e.recordCodeRunWidget(tctx, lang, code, res, durMs, toolsUsed, toolCalls)
	if toolCalls > 0 {
		e.log().Info("code_exec completed with bridged tool calls",
			"channel_id", tctx.ChannelID,
			"topic_id", tctx.TopicID,
			"run_id", tctx.RunID,
			"round", tctx.Round,
			"lang", lang,
			"exit_code", res.ExitCode,
			"duration_ms", durMs,
			"inner_tool_calls", toolCalls,
			"tools_used", toolsUsed,
		)
	}
	autoPublished := e.autoPublishSandboxImages(tctx, res.NewFiles)

	out := map[string]any{
		"lang":                 lang,
		"exit_code":            res.ExitCode,
		"stdout":               res.Stdout,
		"stderr":               res.Stderr,
		"truncated":            res.Truncated,
		"tools_used":           toolsUsed,
		"tool_calls":           toolCalls,
		"new_files":            res.NewFiles,
		"auto_published_files": autoPublished,
	}
	if hasResult {
		out["result"] = resultVal
	}
	return out
}

func (e *Engine) recordCodeRunWidget(
	tctx *toolExecContext,
	lang, code string,
	res SandboxExecResult,
	durMs int64,
	toolsUsed []string,
	toolCalls int,
) {
	if tctx == nil || tctx.Widgets == nil {
		return
	}
	data := map[string]any{
		"lang":        lang,
		"code":        truncateText(strings.TrimSpace(code), 4000),
		"exit_code":   res.ExitCode,
		"duration_ms": durMs,
		"stdout":      truncateText(res.Stdout, 4000),
		"stderr":      truncateText(res.Stderr, 4000),
		"truncated":   res.Truncated,
		"new_files":   res.NewFiles,
	}
	if len(toolsUsed) > 0 {
		data["tools_used"] = toolsUsed
	}
	if toolCalls > 0 {
		data["tool_calls"] = toolCalls
	}
	*tctx.Widgets = append(*tctx.Widgets, WidgetPayload{
		Kind:  "sandbox_run",
		Title: fmt.Sprintf("%s · %dms", lang, durMs),
		Data:  data,
	})
}

func (e *Engine) logCodeBridgeCall(tctx *toolExecContext, runID, callID, toolName, status string, durMs int64, innerCount int) {
	if e == nil || tctx == nil {
		return
	}
	e.log().Debug("code_exec bridged tool call",
		"channel_id", tctx.ChannelID,
		"topic_id", tctx.TopicID,
		"run_id", runID,
		"round", tctx.Round,
		"call_id", callID,
		"tool", toolName,
		"status", status,
		"duration_ms", durMs,
		"inner_tool_calls", innerCount,
	)
}
