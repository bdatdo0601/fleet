package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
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
			"Search available assistant tools by keyword or namespace (fleet, mcp, mcp_admin, config, skill, vault, host, sandbox, creds, timer, ui, util) and see compact Python/TypeScript call signatures plus inactive on-demand MCP server hints.",
			schemaObj(map[string]any{
				"query":     strProp("Optional search keywords (omit or empty to list top tools and namespace counts)"),
				"namespace": strProp("Optional namespace filter (e.g. fleet, mcp, mcp_admin, config, skill, vault, host, sandbox, creds, timer, ui)"),
				"lang":      strProp("Signature language: python (default) or ts"),
				"limit":     intProp("Max tools to return (default 15, max 40)"),
			}),
		),
		makeToolSpec(
			"tools_info",
			"Get full typed Python TypedDict or TypeScript interfaces and parameter documentation for specific tools before calling them in code_exec.",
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
			"Execute Python 3 or Bun TypeScript inside the channel's isolated sandbox micro-VM (/work) with direct programmatic access to Fleet, Vault, MCP, Host, Config, Skill, Credential, UI, and Sandbox file tools. Supports parallel calls (tools.parallel in Python; await Promise.all in TypeScript) and live human approval pause/resume.",
			schemaObj(map[string]any{
				"code":        strProp("Python or TypeScript code to execute. In Python, the final expression (or RESULT variable) is returned; in TypeScript, use await and return ..."),
				"lang":        strProp("Execution language: python (default) or ts"),
				"workdir":     strProp("Relative working directory inside /work (default .)"),
				"timeout_sec": intProp("Execution timeout in seconds (default 60, max 300; paused automatically while waiting on human approvals)"),
				"reason":      strProp("Short reason shown if approval is required"),
			}, "code"),
		),
	}
}

func buildCodeModePromptSection(cfg Config, mode string) string {
	if mode == CodeModeOff {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Code Mode (Programmatic Tool Calling)\n")
	if mode == CodeModeOnly {
		b.WriteString("- **Code-only tool calling is active**: instead of 70+ individual tool schemas, use `tools_search` -> `tools_info` -> `code_exec` to discover and run tools in Python (`lang=\"python\"`, default) or TypeScript/Bun (`lang=\"ts\"`).\n")
		b.WriteString("- Call `sandbox_install_packages` and `sandbox_reset` directly as top-level tools when needed (never inside `code_exec`).\n")
	} else {
		b.WriteString("- **Hybrid Code Mode is active**: you may call tools directly or batch multi-step workflows, loops, parallel calls, and local data filtering inside `code_exec` (`python` or `ts`).\n")
	}
	b.WriteString("- **Available namespaces inside `code_exec`**: `fleet.*`, `vault.*`, `host.*`, `sandbox.*`, `skill.*`, `config.*` (`assistant_config_*`), `mcp_admin.*` (`mcp_list`/`activate`/`configure`/`restart`/`test`/`remove`/`oauth_connect`), `mcp.<server>.<tool>`, `creds.*` (`onepassword_*`/`credential_list_aliases`/`http_request_with_credential`), `timer.*`, `ui.*` (`render_a2ui`/`render_card`/`render_widget`), and `util.*` (including `util.topic_resolve(status=\"done\", reason=\"...\")` — or flat `tools.<tool_name>(...)`).\n")
	b.WriteString("- **Self-configuration works in code**: configure/activate MCP servers via `mcp_admin.list()` / `mcp_admin.activate(name=...)` / `mcp_admin.configure(...)` and immediately call `mcp.<server>.<tool>(...)` on the next line; inspect/update assistant settings via `config.get()` / `config.update(...)`.\n")
	b.WriteString("- **Python vs TypeScript**: in Python (`lang=\"python\"`), calls are synchronous (`fleet.list_agents()`), use `tools.parallel(...)` for concurrency, and the final expression (or `RESULT`) is returned; in TypeScript (`lang=\"ts\"`), all tool calls return Promises (`await fleet.list_agents()`), use `await Promise.all([...])`, and `return` the summary object.\n")
	fmt.Fprintf(&b, "- **Live approvals**: approval-gated calls inside `code_exec` pause the script (up to %ds) while the user approves/denies in Web UI or Discord, then resume in place; catch `ToolError` if denied or timed out.\n",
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

func (e *Engine) execCodeExecTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if !tctx.Config.Sandbox.Enabled {
		return nil, newErr("sandbox is disabled; enable it in Assistant Settings", http.StatusBadRequest)
	}
	if strings.EqualFold(strings.TrimSpace(tctx.SandboxMode), "off") {
		return nil, newErr("sandbox is disabled for this turn", http.StatusBadRequest)
	}
	if e.sandbox == nil {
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
	if !tctx.BypassHITL && tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, &approvalRequiredError{
			ToolName:  "code_exec",
			Summary:   fmt.Sprintf("Run %s code_exec during %s run", lang, cmp.Or(tctx.Source, "background")),
			RiskLevel: "sandbox_exec",
			ArgsJSON:  cmp.Or(rawArgs, "{}"),
		}
	}

	timeoutSec := intArg(args, "timeout_sec", defaultCodeExecTimeout)
	if timeoutSec <= 0 {
		timeoutSec = defaultCodeExecTimeout
	}
	timeoutSec = min(timeoutSec, DefaultSandboxMaxTimeoutSec)

	tag := randomScriptTag()
	runnerScript := pythonCodeShimSource
	if lang == "ts" {
		runnerScript = buildTypeScriptRunnerScript("./.fleet_code_shim_"+tag+".ts", code)
	}

	timerCtx, timer := newPausableTimer(ctx, time.Duration(timeoutSec)*time.Second)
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
		Reason:          strArg(args, "reason"),
		ExternalTimeout: true,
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
	durMs := time.Since(started).Milliseconds()
	return e.buildCodeExecResult(tctx, lang, code, res, durMs, bridge, capturedWorkDir, capturedEnv), nil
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
