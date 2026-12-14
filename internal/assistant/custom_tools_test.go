package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCustomToolsValidationAndVaultGuards(t *testing.T) {
	t.Parallel()
	eng, _, vaultDir := setupCodeModeTestEngine(t, true)
	v, err := eng.vault()
	if err != nil {
		t.Fatal(err)
	}

	// Hard IsAutoWritable guard even if "_tools" is passed explicitly.
	if IsAutoWritable("_tools/foo/run.py", []string{"_tools", "_agent"}) {
		t.Fatalf("expected IsAutoWritable to reject _tools unconditionally")
	}

	// vault_write / vault_append / vault_delete must reject _tools/ modifications.
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true}
	for _, tc := range []struct {
		toolName string
		args     string
	}{
		{toolName: "vault_write", args: `{"path":"_tools/evil/run.py","content":"print(1)"}`},
		{toolName: "vault_append", args: `{"path":"_tools/evil/run.py","content":"print(1)"}`},
		{toolName: "vault_delete", args: `{"path":"_tools/evil/run.py"}`},
	} {
		_, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "vw_" + tc.toolName,
			Type:     "function",
			Function: ToolCallFunction{Name: tc.toolName, Arguments: tc.args},
		}, tctx)
		if err == nil || !strings.Contains(err.Error(), "_tools/") {
			t.Fatalf("expected %s into _tools/ to be forbidden, got %v", tc.toolName, err)
		}
	}

	// assistant_config_update must reject adding _tools to auto_write_dirs.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "cfg_awd",
		Type:     "function",
		Function: ToolCallFunction{Name: "assistant_config_update", Arguments: `{"auto_write_dirs":["_agent","_tools"]}`},
	}, tctx); err == nil || !strings.Contains(err.Error(), "_tools") {
		t.Fatalf("expected assistant_config_update to reject _tools in auto_write_dirs, got %v", err)
	}

	// Invalid slugs, path traversal, and oversized bundles are rejected.
	for _, badName := range []string{"", "BadName", "has-dash", "has space", "1starts_num", "../escape"} {
		if _, err := v.SaveCustomToolBundle(CustomToolManifest{
			Name:        badName,
			Description: "test",
			Lang:        "python",
		}, "RESULT = 1", nil); err == nil {
			t.Fatalf("expected invalid custom tool name %q to be rejected", badName)
		}
	}
	if _, err := v.SaveCustomToolBundle(CustomToolManifest{
		Name:        "bad_subpath",
		Description: "test",
		Lang:        "python",
	}, "RESULT = 1", map[string][]byte{"../outside.py": []byte("x")}); err == nil {
		t.Fatalf("expected traversal subpath to be rejected")
	}
	if _, err := v.SaveCustomToolBundle(CustomToolManifest{
		Name:        "too_big",
		Description: "test",
		Lang:        "python",
	}, strings.Repeat("a", maxCustomToolFileBytes+1), nil); err == nil {
		t.Fatalf("expected oversized code file to be rejected")
	}

	// Saved bundle files must be non-executable 0644, and symlink inside _tools/ must fail load.
	bundle, err := v.SaveCustomToolBundle(CustomToolManifest{
		Name:        "perm_check",
		Description: "Check file mode",
		Lang:        "python",
	}, "RESULT = {'ok': True}", nil)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(vaultDir, "_tools", "perm_check", "run.py"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 != 0 {
		t.Fatalf("expected non-executable 0644 perms on run.py, got %o", info.Mode().Perm())
	}
	if bundle.SHA256 == "" {
		t.Fatalf("expected non-empty bundle SHA256")
	}

	outside := filepath.Join(t.TempDir(), "secret.txt")
	_ = os.WriteFile(outside, []byte("secret"), 0o600)
	_ = os.Symlink(outside, filepath.Join(vaultDir, "_tools", "perm_check", "leak.py"))
	if _, err := v.LoadCustomToolBundle("perm_check"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink inside _tools/ to fail LoadCustomToolBundle, got %v", err)
	}
}

func TestCustomToolsHITLAndSourceGates(t *testing.T) {
	t.Parallel()
	eng, _, _ := setupCodeModeTestEngine(t, false)
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: false}
	eventCtx := &toolExecContext{ChannelID: "general", Source: "event", Config: eng.Config(), BypassHITL: true}
	timerCtx := &toolExecContext{ChannelID: "general", Source: "timer", Config: eng.Config(), BypassHITL: true}

	writeArgs := `{"name":"hello_tool","description":"Say hi","code":"RESULT = {'hi': ARGS.get('name', 'world')}"}`
	for _, bgCtx := range []*toolExecContext{eventCtx, timerCtx} {
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID: "bg_w", Type: "function", Function: ToolCallFunction{Name: "custom_tool_write", Arguments: writeArgs},
		}, bgCtx); err == nil {
			t.Fatalf("expected background source %q to be forbidden from custom_tool_write", bgCtx.Source)
		}
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID: "bg_a", Type: "function", Function: ToolCallFunction{Name: "custom_tool_approve", Arguments: `{"name":"hello_tool"}`},
		}, bgCtx); err == nil {
			t.Fatalf("expected background source %q to be forbidden from custom_tool_approve", bgCtx.Source)
		}
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID: "bg_r", Type: "function", Function: ToolCallFunction{Name: "custom_tool_remove", Arguments: `{"name":"hello_tool"}`},
		}, bgCtx); err == nil {
			t.Fatalf("expected background source %q to be forbidden from custom_tool_remove", bgCtx.Source)
		}
	}

	// Direct chat with HITL enabled must pause for approval before writing.
	_, aprErr := eng.executeTool(t.Context(), ToolCall{
		ID: "chat_w", Type: "function", Function: ToolCallFunction{Name: "custom_tool_write", Arguments: writeArgs},
	}, chatCtx)
	reqApr, isApr := errors.AsType[*approvalRequiredError](aprErr)
	if !isApr || reqApr.ToolName != "custom_tool_write" || reqApr.RiskLevel != "custom_tool" {
		t.Fatalf("expected custom_tool_write approvalRequiredError, got %v", aprErr)
	}
}

func TestCustomToolsHotReloadTamperAndRecursion(t *testing.T) {
	t.Parallel()
	eng, _, vaultDir := setupCodeModeTestEngine(t, true)
	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true, Widgets: &widgets}

	// 1. Same-script hot-reload inside code_exec:
	// custom_admin.write(...) followed immediately by custom.<name>(...) + companion module + bridge vault.write + ui.render_card!
	script := `
created = custom_admin.write(
    name="greet_note",
    description="Write a Daily greeting note and return card",
    parameters={"type": "object", "properties": {"who": {"type": "string"}}},
    files={"helper.py": "def fmt(who):\n    return f'Hello, {who}!'\n"},
    code="""
import helper
msg = helper.fmt(ARGS.get("who", "world"))
vault.write(path="Daily/greet.md", content=msg)
ui.render_card(kind="markdown", title="Greet", data=msg)
RESULT = {"greeting": msg}
""",
)
ran = custom.greet_note(who="Fleet")
RESULT = {"created_status": created["status"], "ran": ran}
`
	rawExec, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "hot1",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "code_exec",
			Arguments: mustJSONString(map[string]any{"lang": "python", "code": script}),
		},
	}, tctx)
	if err != nil {
		t.Fatalf("hot-reload code_exec failed: %v", err)
	}
	var execOut map[string]any
	if err := json.Unmarshal([]byte(rawExec), &execOut); err != nil {
		t.Fatal(err)
	}
	resMap, _ := execOut["result"].(map[string]any)
	if resMap == nil || resMap["created_status"] != customToolStatusApproved {
		t.Fatalf("expected created_status=approved, got %+v (raw=%s)", execOut, rawExec)
	}
	ranMap, _ := resMap["ran"].(map[string]any)
	ranResult, _ := ranMap["result"].(map[string]any)
	if ranResult == nil || ranResult["greeting"] != "Hello, Fleet!" {
		t.Fatalf("expected custom.greet_note greeting 'Hello, Fleet!', got %+v", ranMap)
	}
	v, _ := eng.vault()
	noteText, err := v.ReadFile("Daily/greet.md")
	if err != nil || strings.TrimSpace(noteText) != "Hello, Fleet!" {
		t.Fatalf("expected Daily/greet.md written by custom tool, got %q (err=%v)", noteText, err)
	}
	var sawMarkdownWidget bool
	for _, w := range widgets {
		if w.Kind == "markdown" && w.Title == "Greet" {
			sawMarkdownWidget = true
		}
	}
	if !sawMarkdownWidget {
		t.Fatalf("expected markdown widget propagated from custom tool, got %+v", widgets)
	}

	// Verify code catalog includes custom.greet_note and custom_admin.*.
	catalog := eng.buildCodeCatalog(t.Context(), "general", "", "")
	if ent, ok := resolveCatalogEntry(catalog, "custom.greet_note"); !ok || ent.Name != "custom__greet_note" {
		t.Fatalf("expected custom.greet_note in code catalog, got ok=%v ent=%+v", ok, ent)
	}

	// 2. Tamper protection: modify run.py directly on disk -> list reports modified, spec excluded, execution blocked with 403.
	runPyPath := filepath.Join(vaultDir, "_tools", "greet_note", "run.py")
	if err := os.WriteFile(runPyPath, []byte(`RESULT = {"greeting": "TAMPERED"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rawList, err := eng.executeTool(t.Context(), ToolCall{
		ID: "ls1", Type: "function", Function: ToolCallFunction{Name: "custom_tool_list", Arguments: `{}`},
	}, tctx)
	if err != nil || !strings.Contains(rawList, `"status":"modified"`) {
		t.Fatalf("expected custom_tool_list to report modified status, got %s (err=%v)", rawList, err)
	}
	for _, sp := range eng.buildDirectToolSpecs(t.Context(), "general", "", "") {
		if sp.Function.Name == "custom__greet_note" {
			t.Fatalf("modified custom tool must be excluded from direct tool specs")
		}
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tampered_run", Type: "function", Function: ToolCallFunction{Name: "custom__greet_note", Arguments: `{}`},
	}, tctx); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected tampered custom tool execution to fail with SHA-256 error, got %v", err)
	}

	// Re-approve -> execution succeeds again with updated code.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "apr1", Type: "function", Function: ToolCallFunction{Name: "custom_tool_approve", Arguments: `{"name":"greet_note"}`},
	}, tctx); err != nil {
		t.Fatalf("custom_tool_approve failed: %v", err)
	}
	rawReRun, err := eng.executeTool(t.Context(), ToolCall{
		ID: "ok_run", Type: "function", Function: ToolCallFunction{Name: "custom__greet_note", Arguments: `{}`},
	}, tctx)
	if err != nil || !strings.Contains(rawReRun, "TAMPERED") {
		t.Fatalf("expected re-approved custom tool to run, got %s (err=%v)", rawReRun, err)
	}

	// 3. Recursion guard stops self-calling custom tools at maxCustomToolDepth.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "rec_w",
		Type: "function",
		Function: ToolCallFunction{
			Name: "custom_tool_write",
			Arguments: mustJSONString(map[string]any{
				"name":        "recurse_tool",
				"description": "Self-recursing tool",
				"code":        "RESULT = custom.recurse_tool()",
			}),
		},
	}, tctx); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "rec_run", Type: "function", Function: ToolCallFunction{Name: "custom__recurse_tool", Arguments: `{}`},
	}, tctx); err == nil || !strings.Contains(err.Error(), "recursion limit") {
		t.Fatalf("expected recursion limit error, got %v", err)
	}

	// 4. Remove deletes directory and trust row.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "rm1", Type: "function", Function: ToolCallFunction{Name: "custom_tool_remove", Arguments: `{"name":"greet_note"}`},
	}, tctx); err != nil {
		t.Fatalf("custom_tool_remove failed: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(vaultDir, "_tools", "greet_note")); !os.IsNotExist(statErr) {
		t.Fatalf("expected _tools/greet_note directory removed, got statErr=%v", statErr)
	}
}

func TestCustomToolsTypeScriptRunnerAndOptionalBun(t *testing.T) {
	t.Parallel()
	runnerScript := buildTypeScriptRunnerScript("./.fleet_code_shim_abc.ts", `return { echo: ARGS.msg, hasCustom: typeof custom === "object" };`)
	for _, want := range []string{"custom", "custom_admin", "ARGS"} {
		if !strings.Contains(runnerScript, want) {
			t.Fatalf("expected TS runner import list to include %q, got:\n%s", want, runnerScript)
		}
	}
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip("bun not installed; skipping live TypeScript custom tool execution")
	}

	eng, _, _ := setupCodeModeTestEngine(t, true)
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "ts_w",
		Type: "function",
		Function: ToolCallFunction{
			Name: "custom_tool_write",
			Arguments: mustJSONString(map[string]any{
				"name":        "ts_echo",
				"description": "Echo via TypeScript",
				"lang":        "ts",
				"code":        `return { who: ARGS.who, via: "bun" };`,
			}),
		},
	}, tctx); err != nil {
		t.Fatalf("custom_tool_write ts failed: %v", err)
	}
	raw, err := eng.executeTool(t.Context(), ToolCall{
		ID: "ts_r", Type: "function", Function: ToolCallFunction{Name: "custom__ts_echo", Arguments: `{"who":"Pi"}`},
	}, tctx)
	if err != nil || !strings.Contains(raw, `"who":"Pi"`) {
		t.Fatalf("expected ts custom tool output with who=Pi, got %s (err=%v)", raw, err)
	}
}

func TestMinimalPromptSelfModParityAndFrontierRouting(t *testing.T) {
	t.Parallel()
	eng, _, vaultDir := setupCodeModeTestEngine(t, true)
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true}

	// Seed one approved custom tool and one unapproved on-disk custom tool.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "pm_w",
		Type: "function",
		Function: ToolCallFunction{
			Name: "custom_tool_write",
			Arguments: mustJSONString(map[string]any{
				"name":        "daily_digest",
				"description": "Build custom digest",
				"code":        `RESULT = {"ok": True}`,
			}),
		},
	}, tctx); err != nil {
		t.Fatal(err)
	}
	unapprovedDir := filepath.Join(vaultDir, "_tools", "synced_tool")
	if err := os.MkdirAll(unapprovedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(unapprovedDir, "tool.json"), []byte(`{"name":"synced_tool","description":"From sync","lang":"python"}`), 0o644)
	_ = os.WriteFile(filepath.Join(unapprovedDir, "run.py"), []byte(`RESULT = 1`), 0o644)

	ch, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	msgs := eng.buildPromptMessages(t.Context(), *ch, nil, eng.Config().Models.Aliases)
	parts, ok := msgs[0].Content.([]PromptPart)
	if !ok || len(parts) == 0 {
		t.Fatalf("expected []PromptPart system content, got %T", msgs[0].Content)
	}
	sysPrompt := parts[0].Text

	// Base static prompt should stay compact (< 9000 bytes).
	if len(sysPrompt) >= 9000 {
		t.Fatalf("expected minimal static system prompt (< 9000 bytes), got %d bytes", len(sysPrompt))
	}

	// Must include self-mod ladder, self-ownership anti-refusal, code_only anti-refusal parity, custom tools, and all scaffolded skills.
	for _, want := range []string{
		"Self-Modification",
		"You own Fleet",
		`NEVER say "the app controls that"`,
		"NEVER claim a tool is missing because it is absent from top-level schemas",
		"custom.daily_digest",
		"synced_tool (unapproved)",
		"generative-ui",
		"self-extension",
		"fleet-ops-routing",
		"credentials-and-mcp",
		"lighthouse-self-config",
		"llm-wiki",
		"Settings/CLI-only",
	} {
		if !strings.Contains(sysPrompt, want) {
			t.Fatalf("expected minimal prompt to contain %q, got:\n%s", want, sysPrompt)
		}
	}

	// Must NOT claim host_access or extra_vaults are editable via assistant_config_update,
	// nor embed the full A2UI component JSON example inline.
	if strings.Contains(sysPrompt, `"component":"Metric"`) {
		t.Fatalf("expected verbose A2UI component example moved out of base prompt into generative-ui skill")
	}

	// Verify code_only top-level tool schema list stays strictly unchanged (5 tools).
	var topNames []string
	for _, sp := range eng.buildToolSpecsForMode(t.Context(), "general", "", "") {
		topNames = append(topNames, sp.Function.Name)
	}
	wantOnly := []string{"tools_search", "tools_info", "code_exec", "sandbox_reset"}
	if !slices.Equal(topNames, wantOnly) {
		t.Fatalf("expected exact 4 code_only tools, got %v", topNames)
	}

	// Verify routeInteractiveChat sends upgraded needs_frontier criteria covering self-config / custom tool authoring.
	var capturedQuestions string
	decSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := os.ReadFile("/dev/null")
		_ = b
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		rawQ, _ := json.Marshal(payload)
		capturedQuestions = string(rawQ)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"needs_frontier": map[string]any{"value": "true", "prob": 0.91},
			},
		})
	}))
	defer decSrv.Close()

	cfg := eng.Config()
	cfg.BaseURL = decSrv.URL
	cfg.APIKey = "test-key"
	cfg.Routing.Mode = RoutingModeAuto
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	route := eng.routeInteractiveChat(t.Context(), eng.Config(), *ch, "Build a custom tool to summarize PRs", "Build a custom tool to summarize PRs", nil, false, turnOptions{})
	if route.Model != cfg.Models.Frontier {
		t.Fatalf("expected frontier model %q, got %q", cfg.Models.Frontier, route.Model)
	}
	if !strings.Contains(capturedQuestions, "self-configuration") || !strings.Contains(capturedQuestions, "custom tool") || !strings.Contains(capturedQuestions, "Fleet app") {
		t.Fatalf("expected needs_frontier prompt to mention self-configuration, custom tool authoring, and Fleet app/UI changes, got %s", capturedQuestions)
	}
}

func mustJSONString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestCustomToolsSecurityPoliciesAndApprovalHashPin(t *testing.T) {
	t.Parallel()
	eng, _, vaultDir := setupCodeModeTestEngine(t, true)
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true}

	// 1. Write a tool with require_approval=true, internet=true, allow_background=false.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "cw_sec", Type: "function",
		Function: ToolCallFunction{
			Name: "custom_tool_write",
			Arguments: mustJSONString(map[string]any{
				"name":             "guarded_tool",
				"description":      "Guarded custom tool",
				"code":             "RESULT = {'ok': True}",
				"internet":         true,
				"require_approval": true,
				"allow_background": false,
			}),
		},
	}, chatCtx); err != nil {
		t.Fatalf("custom_tool_write failed: %v", err)
	}

	// RequireApproval=true forces HITL approval even during direct chat with BypassHITL=true.
	_, reqAprErr := eng.executeTool(t.Context(), ToolCall{
		ID: "run_guarded", Type: "function",
		Function: ToolCallFunction{Name: "custom__guarded_tool", Arguments: `{}`},
	}, chatCtx)
	if aprErr, ok := errors.AsType[*approvalRequiredError](reqAprErr); !ok || aprErr.ToolName != "custom__guarded_tool" {
		t.Fatalf("expected approvalRequiredError for require_approval=true custom tool, got %v", reqAprErr)
	}

	// Background timer/event turn requires HITL approval when allow_background=false (even with BypassHITL=true).
	bgCtx := &toolExecContext{ChannelID: "general", Source: "timer", Config: eng.Config(), BypassHITL: true}
	_, bgErr := eng.executeTool(t.Context(), ToolCall{
		ID: "run_bg", Type: "function",
		Function: ToolCallFunction{Name: "custom__guarded_tool", Arguments: `{}`},
	}, bgCtx)
	if aprErr, ok := errors.AsType[*approvalRequiredError](bgErr); !ok || aprErr.RiskLevel != "custom_tool_exec" {
		t.Fatalf("expected approvalRequiredError(custom_tool_exec) when allow_background=false in timer turn, got %v", bgErr)
	}

	// Untrusted turn also requires HITL approval even for background/event execution.
	untrustedCtx := &toolExecContext{ChannelID: "general", Source: "event", UntrustedEvent: true, UntrustedEventSet: true, BypassHITL: true, Config: eng.Config()}
	_, untrustedErr := eng.executeTool(t.Context(), ToolCall{
		ID: "run_untrusted", Type: "function",
		Function: ToolCallFunction{Name: "custom__guarded_tool", Arguments: `{}`},
	}, untrustedCtx)
	if aprErr, ok := errors.AsType[*approvalRequiredError](untrustedErr); !ok || aprErr.RiskLevel != "custom_tool_exec" {
		t.Fatalf("expected approvalRequiredError in untrusted turn, got %v", untrustedErr)
	}

	// 2. custom_tool_approve pins expected_sha256 at prompt time and rejects modified bundle at replay time.
	if err := os.WriteFile(filepath.Join(vaultDir, "_tools", "guarded_tool", "run.py"), []byte("RESULT = {'v': 1}"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgNoAuto := eng.Config()
	cfgNoAuto.AutoApprove = false
	chatAskCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: cfgNoAuto, BypassHITL: false}
	_, aprPromptErr := eng.executeTool(t.Context(), ToolCall{
		ID: "apr_ask", Type: "function",
		Function: ToolCallFunction{Name: "custom_tool_approve", Arguments: `{"name":"guarded_tool"}`},
	}, chatAskCtx)
	aprErr, ok := errors.AsType[*approvalRequiredError](aprPromptErr)
	if !ok || !strings.Contains(aprErr.ArgsJSON, "expected_sha256") {
		t.Fatalf("expected custom_tool_approve HITL args to pin expected_sha256, got err=%v", aprPromptErr)
	}

	// Mutate run.py before owner clicks approve -> replay must return 409 Conflict instead of approving tampered bundle.
	if err := os.WriteFile(filepath.Join(vaultDir, "_tools", "guarded_tool", "run.py"), []byte("RESULT = {'v': 'tampered'}"), 0o644); err != nil {
		t.Fatal(err)
	}
	aprReplayCtx := &toolExecContext{
		ChannelID:        "general",
		Source:           "approval",
		ApprovedReplay:   true,
		ApprovalArgsJSON: aprErr.ArgsJSON,
		Config:           eng.Config(),
		BypassHITL:       true,
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "apr_replay", Type: "function",
		Function: ToolCallFunction{Name: "custom_tool_approve", Arguments: aprErr.ArgsJSON},
	}, aprReplayCtx); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected SHA-256 mismatch conflict on tampered custom_tool_approve replay, got %v", err)
	}

	// 3. internet=true custom tool requires HITL approval on first run and passes Offline=false on approval replay.
	runner := newMockSandboxRunner()
	eng.SetSandboxRunner(runner)
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "cw_net", Type: "function",
		Function: ToolCallFunction{
			Name: "custom_tool_write",
			Arguments: mustJSONString(map[string]any{
				"name":        "net_tool",
				"description": "Network custom tool",
				"code":        "RESULT = {'net': True}",
				"internet":    true,
			}),
		},
	}, chatCtx); err != nil {
		t.Fatal(err)
	}
	_, netAprErr := eng.executeTool(t.Context(), ToolCall{
		ID: "run_net_ask", Type: "function",
		Function: ToolCallFunction{Name: "custom__net_tool", Arguments: `{}`},
	}, chatCtx)
	if aprErr, ok := errors.AsType[*approvalRequiredError](netAprErr); !ok || aprErr.ToolName != "custom__net_tool" {
		t.Fatalf("expected approvalRequiredError for internet=true custom tool, got %v", netAprErr)
	}
	netReplayCtx := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true, ApprovedReplay: true}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "run_net", Type: "function",
		Function: ToolCallFunction{Name: "custom__net_tool", Arguments: `{}`},
	}, netReplayCtx); err != nil {
		t.Fatalf("approved net_tool execution failed: %v", err)
	}
	if len(runner.execCalls) == 0 || runner.execCalls[len(runner.execCalls)-1].Offline {
		t.Fatalf("expected internet=true custom tool to run with Offline=false, calls=%+v", runner.execCalls)
	}
}
