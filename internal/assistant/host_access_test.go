package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestHostAccessConfigValidationAndDenylist(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	stateRoot := filepath.Join(tmp, "fleet-state")
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	okCfg := HostAccessConfig{
		Enabled: true,
		Paths: []HostPathMount{
			{Name: "logs", Path: stateRoot, Mode: HostPathModeReadOnly, Include: []string{"*.log"}},
			{Name: "cfg", Path: filepath.Join(tmp, "cfg"), Mode: HostPathModeReadWrite},
		},
	}
	if err := ValidateHostAccessConfig(okCfg, stateRoot); err != nil {
		t.Fatalf("expected valid host_access config, got %v", err)
	}

	badConfigs := []HostAccessConfig{
		{Paths: []HostPathMount{{Name: "bad name", Path: tmp}}},
		{Paths: []HostPathMount{{Name: "dup", Path: tmp}, {Name: "dup", Path: tmp}}},
		{Paths: []HostPathMount{{Name: "empty", Path: ""}}},
		{Paths: []HostPathMount{{Name: "root", Path: "/"}}},
		{Paths: []HostPathMount{{Name: "badmode", Path: tmp, Mode: "admin"}}},
		{Paths: []HostPathMount{{Name: "badglob", Path: tmp, Include: []string{"["}}}},
		{Paths: []HostPathMount{{Name: "tok", Path: filepath.Join(stateRoot, "op-service-account.token")}}},
		{Paths: []HostPathMount{{Name: "ssh", Path: "~/.ssh"}}},
	}
	for i, bad := range badConfigs {
		if err := ValidateHostAccessConfig(bad, stateRoot); err == nil {
			t.Fatalf("case %d: expected validation error for %+v", i, bad)
		}
	}
}

func TestHostFileToolsSecurityAndHITL(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	stateRoot := filepath.Join(tmp, "state")
	cfgDir := filepath.Join(tmp, "configs")
	roDir := filepath.Join(tmp, "ro")
	outsideFile := filepath.Join(tmp, "outside.txt")
	if err := os.MkdirAll(filepath.Join(cfgDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "app.log"), []byte("line1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "op-service-account.token"), []byte("ops_secret_123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "app.toml"), []byte("port = 8080\nkey = \"sk-test-host-secret\"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "bin.dat"), []byte{0x00, 0x01, 0x02}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideFile, []byte("secret-outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outsideFile, filepath.Join(cfgDir, "escape.txt"))
	if err := os.WriteFile(filepath.Join(roDir, "note.txt"), []byte("readonly\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), filepath.Join(stateRoot, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test-host-secret"
	cfg.AutoApprove = true // Must NOT bypass host_edit_file / host_write_file!
	cfg.HostAccess = HostAccessConfig{
		Enabled: true,
		Paths: []HostPathMount{
			{Name: "logs", Path: stateRoot, Mode: HostPathModeReadOnly, Include: []string{"*.log"}},
			{Name: "cfg", Path: cfgDir, Mode: HostPathModeReadWrite},
			{Name: "ro", Path: roDir, Mode: HostPathModeReadOnly},
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Tools registered when enabled with paths.
	specs := eng.buildToolSpecs(context.Background(), "general", "")
	hasEdit := false
	for _, s := range specs {
		if s.Function.Name == "host_edit_file" {
			hasEdit = true
			break
		}
	}
	if !hasEdit {
		t.Fatalf("expected host_edit_file in buildToolSpecs")
	}

	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true}

	// host_list_dir filters out denied secret files and non-matching globs.
	listRaw, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_list_dir", Arguments: `{"mount":"logs"}`},
	}, chatCtx)
	if err != nil {
		t.Fatalf("host_list_dir failed: %v", err)
	}
	if !strings.Contains(listRaw, "app.log") || strings.Contains(listRaw, "op-service-account.token") || strings.Contains(listRaw, "assistant.db") {
		t.Fatalf("unexpected host_list_dir output: %s", listRaw)
	}

	// Direct read of denied file or include-excluded file fails.
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_read_file", Arguments: `{"mount":"logs","path":"op-service-account.token"}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected denied secret file read to fail")
	}
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_read_file", Arguments: `{"mount":"logs","path":"extra.txt"}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected non-matching include glob read to fail")
	}

	// Symlink escape and binary reads are rejected.
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_read_file", Arguments: `{"mount":"cfg","path":"escape.txt"}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected symlink escape to be rejected")
	}
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_read_file", Arguments: `{"mount":"cfg","path":"bin.dat"}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected binary file read to be rejected")
	}

	// host_read_file scrubs known secrets and supports line slicing.
	readRaw, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_read_file", Arguments: `{"mount":"cfg","path":"app.toml","start_line":1,"end_line":2}`},
	}, chatCtx)
	if err != nil {
		t.Fatalf("host_read_file failed: %v", err)
	}
	if strings.Contains(readRaw, "sk-test-host-secret") || !strings.Contains(readRaw, "[REDACTED]") || !strings.Contains(readRaw, "port = 8080") {
		t.Fatalf("expected scrubbed sliced read, got %s", readRaw)
	}

	// Background run cannot edit/write host files.
	bgCtx := &toolExecContext{ChannelID: "briefing", Source: "timer", Config: eng.Config(), BypassHITL: true}
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_edit_file", Arguments: `{"mount":"cfg","path":"app.toml","old_text":"8080","new_text":"9090"}`},
	}, bgCtx); err == nil {
		t.Fatalf("expected background host_edit_file to be forbidden")
	}

	// Read-only mount rejects writes.
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_write_file", Arguments: `{"mount":"ro","path":"note.txt","content":"nope"}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected write to read_only mount to fail")
	}

	// Pre-validation catches missing old_text before asking HITL approval.
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_edit_file", Arguments: `{"mount":"cfg","path":"app.toml","old_text":"missing","new_text":"x"}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected missing old_text error before approval")
	}

	// Valid host_edit_file ALWAYS requires HITL approval even when BypassHITL=true.
	editArgs := `{"mount":"cfg","path":"app.toml","old_text":"port = 8080","new_text":"port = 9090","reason":"update port"}`
	_, editErr := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_edit_file", Arguments: editArgs},
	}, chatCtx)
	aprErr, ok := errors.AsType[*approvalRequiredError](editErr)
	if !ok || aprErr.RiskLevel != "host_write" {
		t.Fatalf("expected approvalRequiredError(host_write), got %v", editErr)
	}

	// Approval execution applies atomic edit preserving mode.
	aprCtx := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true, ApprovedReplay: true}
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_edit_file", Arguments: editArgs},
	}, aprCtx); err != nil {
		t.Fatalf("approved host_edit_file failed: %v", err)
	}
	gotBytes, _ := os.ReadFile(filepath.Join(cfgDir, "app.toml"))
	if !strings.Contains(string(gotBytes), "port = 9090") {
		t.Fatalf("expected updated port = 9090, got %q", string(gotBytes))
	}
	if fi, sErr := os.Stat(filepath.Join(cfgDir, "app.toml")); sErr != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("expected preserved mode 0640, got %v (err=%v)", fi.Mode().Perm(), sErr)
	}

	// host_write_file respects create_only and HITL approval.
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_write_file", Arguments: `{"mount":"cfg","path":"app.toml","content":"x","create_only":true}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected create_only conflict on existing file")
	}
	writeArgs := `{"mount":"cfg","path":"sub/new.conf","content":"hello=1\n","create_only":true}`
	_, wErr := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_write_file", Arguments: writeArgs},
	}, chatCtx)
	if _, ok := errors.AsType[*approvalRequiredError](wErr); !ok {
		t.Fatalf("expected approvalRequiredError for host_write_file, got %v", wErr)
	}
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_write_file", Arguments: writeArgs},
	}, aprCtx); err != nil {
		t.Fatalf("approved host_write_file failed: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(cfgDir, "sub", "new.conf")); string(got) != "hello=1\n" {
		t.Fatalf("unexpected written file contents: %q", string(got))
	}
}

func TestHostAccessDoctorAndConfigMerge(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	stateRoot := filepath.Join(tmp, "state")
	mountDir := filepath.Join(tmp, "dots")
	if err := os.MkdirAll(mountDir, 0o755); err != nil {
		t.Fatal(err)
	}
	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), filepath.Join(stateRoot, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// Disabled by default -> doctor skips host_access.
	repSkip := eng.Doctor(context.Background())
	foundSkip := false
	for _, c := range repSkip.Checks {
		if c.Name == "host_access" && c.Status == "skip" {
			foundSkip = true
		}
	}
	if !foundSkip {
		t.Fatalf("expected skipped host_access check in doctor, got %+v", repSkip.Checks)
	}

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.HostAccess = HostAccessConfig{
		Enabled: true,
		Paths:   []HostPathMount{{Name: "dots", Path: mountDir, Mode: HostPathModeReadWrite}},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Partial UpdateConfig omitting HostAccess preserves existing HostAccess settings.
	partial := DefaultConfig()
	partial.Enabled = true
	partial.APIKey = "sk-test"
	partial.HostAccess = HostAccessConfig{}
	view, err := eng.UpdateConfig(partial, false)
	if err != nil {
		t.Fatal(err)
	}
	if !view.HostAccess.Enabled || len(view.HostAccess.Paths) != 1 {
		t.Fatalf("expected HostAccess preserved on partial config update, got %+v", view.HostAccess)
	}

	// Doctor ok when mounted directory exists.
	repOK := eng.Doctor(context.Background())
	foundOK := false
	for _, c := range repOK.Checks {
		if c.Name == "host_access" && c.Status == "ok" && c.Detail == "1 mount(s)" {
			foundOK = true
		}
	}
	if !foundOK {
		t.Fatalf("expected ok host_access check in doctor, got %+v", repOK.Checks)
	}

	// Doctor warns when a mounted directory is missing.
	if err := os.RemoveAll(mountDir); err != nil {
		t.Fatal(err)
	}
	repWarn := eng.Doctor(context.Background())
	foundWarn := false
	for _, c := range repWarn.Checks {
		if c.Name == "host_access" && c.Status == "warn" {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("expected warn host_access check for missing mount dir, got %+v", repWarn.Checks)
	}
}

func TestToolRoutingPromptAndSkillGuidance(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	mountDir := filepath.Join(tmp, "dotfiles")
	if err := os.MkdirAll(mountDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.Sandbox.Enabled = true
	cfg.HostAccess = HostAccessConfig{
		Enabled: true,
		Paths: []HostPathMount{
			{Name: "dotfiles", Path: mountDir, Mode: HostPathModeReadWrite},
			{Name: "fleet-logs", Path: tmp, Mode: HostPathModeReadOnly},
		},
	}
	lh := LighthouseWorkerStatus{Device: "lighthouse", WorkerOnline: true}

	routing := buildToolRoutingPromptSection(cfg, lh)
	for _, want := range []string{
		"## Execution & Tool Routing",
		"assistant_config_update",
		"mcp_configure",
		"Scoped Host File Mounts",
		"no shell execution",
		"`fleet_spawn_agent` on `lighthouse`",
		`skill_read("lighthouse-self-config")`,
		"User-Space Sandbox",
	} {
		if !strings.Contains(routing, want) {
			t.Fatalf("expected routing prompt section to contain %q, got:\n%s", want, routing)
		}
	}
	if strings.Contains(routing, "host_exec") {
		t.Fatalf("routing prompt section must not reference host_exec:\n%s", routing)
	}

	v, err := OpenVault(filepath.Join(tmp, "vault"))
	if err != nil {
		t.Fatal(err)
	}
	sk, err := v.GetSkill("lighthouse-self-config")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Decision Matrix",
		"assistant_config_update",
		"Scoped Host File Access Boundaries",
		"fleet_spawn_agent",
	} {
		if !strings.Contains(sk.Content, want) {
			t.Fatalf("expected lighthouse-self-config skill to contain %q", want)
		}
	}
	if strings.Contains(sk.Content, "host_exec") {
		t.Fatalf("lighthouse-self-config skill must not reference host_exec")
	}

	var spawnDesc string
	for _, sp := range fleetToolSpecs() {
		if sp.Function.Name == "fleet_spawn_agent" {
			spawnDesc = sp.Function.Description
			break
		}
	}
	if !strings.Contains(spawnDesc, "assistant_config_update") || !strings.Contains(spawnDesc, "user-space sandbox") {
		t.Fatalf("expected fleet_spawn_agent description to clarify boundaries, got: %s", spawnDesc)
	}
	if strings.Contains(spawnDesc, "host_exec") {
		t.Fatalf("fleet_spawn_agent description must not reference host_exec: %s", spawnDesc)
	}
}

func TestBackgroundTurnsExcludeAndRejectHostTools(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	roDir := filepath.Join(tmp, "ro")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roDir, "note.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	type llmCapture struct {
		Tools  []string
		System string
	}
	var capMu sync.Mutex
	var captures []llmCapture
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.1}}}`))
		case "/api/v1/chat/completions":
			var req struct {
				Messages []json.RawMessage `json:"messages"`
				Tools    []ToolSpec        `json:"tools"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			names := make([]string, 0, len(req.Tools))
			for _, sp := range req.Tools {
				names = append(names, sp.Function.Name)
			}
			sysStr := ""
			if len(req.Messages) > 0 {
				sysStr = string(req.Messages[0])
			}
			capMu.Lock()
			captures = append(captures, llmCapture{Tools: names, System: sysStr})
			capMu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	stateRoot := filepath.Join(tmp, "state")
	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), filepath.Join(stateRoot, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL + "/api/v1"
	cfg.APIKey = "sk-test-bg"
	cfg.Sandbox.CodeMode = CodeModeHybrid
	cfg.HostAccess = HostAccessConfig{
		Enabled: true,
		Paths:   []HostPathMount{{Name: "ro", Path: roDir, Mode: HostPathModeReadOnly}},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. Tool specs & code catalog include host file tools for interactive turns, exclude them for background turns.
	interactiveSpecs := eng.buildToolSpecsForTurn(t.Context(), "general", "", "", false)
	if slices.ContainsFunc(interactiveSpecs, func(s ToolSpec) bool { return s.Function.Name == "host_exec" }) {
		t.Fatalf("host_exec must not be exposed in interactive toolset")
	}
	if !slices.ContainsFunc(interactiveSpecs, func(s ToolSpec) bool { return s.Function.Name == "host_read_file" }) {
		t.Fatalf("expected interactive toolset to include host_read_file")
	}

	bgSpecs := eng.buildToolSpecsForTurn(t.Context(), "briefing", "", "", true)
	for _, s := range bgSpecs {
		if strings.HasPrefix(s.Function.Name, "host_") {
			t.Fatalf("unexpected host tool %q in background toolset", s.Function.Name)
		}
	}

	for _, bgSrc := range []string{"event_digest", "event", "event_batch", "timer"} {
		tctxBG := &toolExecContext{ChannelID: "briefing", Source: bgSrc, Config: eng.Config(), BypassHITL: false}
		searchRes, sErr := eng.execToolsSearch(t.Context(), map[string]any{"query": "host"}, tctxBG)
		if sErr != nil {
			t.Fatalf("tools_search for %s failed: %v", bgSrc, sErr)
		}
		b, _ := json.Marshal(searchRes)
		if strings.Contains(string(b), "host_read_file") {
			t.Fatalf("tools_search(%s) must exclude host tools, got %s", bgSrc, b)
		}

		// Direct calls to every host_* tool must fail fast without triggering approvalRequiredError.
		for _, tc := range []ToolCall{
			{Function: ToolCallFunction{Name: "host_list_dir", Arguments: `{"mount":"ro"}`}},
			{Function: ToolCallFunction{Name: "host_read_file", Arguments: `{"mount":"ro","path":"note.txt"}`}},
			{Function: ToolCallFunction{Name: "host_edit_file", Arguments: `{"mount":"ro","path":"note.txt","old_text":"hello","new_text":"bye"}`}},
			{Function: ToolCallFunction{Name: "host_write_file", Arguments: `{"mount":"ro","path":"note.txt","content":"bye"}`}},
		} {
			_, execErr := eng.executeTool(t.Context(), tc, tctxBG)
			if execErr == nil {
				t.Fatalf("expected %s to fail in background source %q", tc.Function.Name, bgSrc)
			}
			if _, isApr := errors.AsType[*approvalRequiredError](execErr); isApr {
				t.Fatalf("%s in background source %q must fail fast, not raise approvalRequiredError: %v", tc.Function.Name, bgSrc, execErr)
			}
			if !strings.Contains(execErr.Error(), "host tools are not available in background turns") {
				t.Fatalf("unexpected error for %s in %q: %v", tc.Function.Name, bgSrc, execErr)
			}
		}

		// code_bridge must also reject host.* / host_* in background turns.
		bridge := &codeToolBridge{eng: eng, tctx: tctxBG}
		for _, ref := range []string{"host.read_file", "host_read_file"} {
			if _, bErr := bridge.resolveBridgeToolName(t.Context(), ref); bErr == nil || !strings.Contains(bErr.message, "host tools are not available in background turns") {
				t.Fatalf("expected bridge rejection for %s in %q, got %+v", ref, bgSrc, bErr)
			}
		}
	}

	// 2. End-to-end runAgentTurn: background event_digest omits host tools & host prompt sections; chat turn keeps them.
	genCh, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.runAgentTurn(t.Context(), eng.Config(), *genCh, "event_digest", "Produce briefing digest", "", turnOptions{TriggerSource: "event_digest"}); err != nil {
		t.Fatalf("background runAgentTurn failed: %v", err)
	}
	if err := eng.runAgentTurn(t.Context(), eng.Config(), *genCh, "chat", "Check host", cfg.Models.DefaultChat, turnOptions{TriggerSource: "web"}); err != nil {
		t.Fatalf("interactive runAgentTurn failed: %v", err)
	}

	capMu.Lock()
	defer capMu.Unlock()
	if len(captures) != 2 {
		t.Fatalf("expected 2 LLM captures, got %d", len(captures))
	}
	bgCap, chatCap := captures[0], captures[1]
	for _, name := range bgCap.Tools {
		if strings.HasPrefix(name, "host_") {
			t.Fatalf("background LLM request unexpectedly included %q", name)
		}
	}
	if strings.Contains(bgCap.System, "Scoped Host File Access") {
		t.Fatalf("background system prompt must omit host access section")
	}
	if !strings.Contains(bgCap.System, "custom.briefing_snapshot") {
		t.Fatalf("briefing system prompt should reference custom.briefing_snapshot")
	}
	if slices.Contains(chatCap.Tools, "host_exec") || !slices.Contains(chatCap.Tools, "host_read_file") {
		t.Fatalf("unexpected interactive chat LLM request host tools: %v", chatCap.Tools)
	}
}

func TestHostRequestPathAccessTool(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	stateRoot := filepath.Join(tmp, "state")
	vaultDir := filepath.Join(tmp, "vault")
	targetDir := filepath.Join(tmp, "Obsidian", "Notes")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	deps := &fakeDeps{}
	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), filepath.Join(stateRoot, "assistant.json"), vaultDir, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true}
	bgCtx := &toolExecContext{ChannelID: "general", Source: "timer", Config: eng.Config(), BypassHITL: true}

	// Background / untrusted calls are rejected.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_request_path_access", Arguments: `{"path":"` + targetDir + `","mode":"read_only","reason":"read notes"}`},
	}, bgCtx); err == nil {
		t.Fatal("expected background host_request_path_access rejected")
	}

	// Secret directories are rejected upfront.
	for _, secret := range []string{"~", "~/.ssh", "~/.fleet", "/"} {
		if _, err := eng.executeTool(t.Context(), ToolCall{
			Function: ToolCallFunction{Name: "host_request_path_access", Arguments: `{"path":"` + secret + `","mode":"read_only","reason":"bad"}`},
		}, chatCtx); err == nil || strings.Contains(err.Error(), "approval required") {
			t.Fatalf("expected secret path %q rejected upfront without approval prompt, got %v", secret, err)
		}
	}

	// Direct chat requires once-only web-only HITL approval (even when BypassHITL=true).
	_, gErr := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_request_path_access", Arguments: `{"path":"` + targetDir + `","mode":"read_write","reason":"update notes"}`},
	}, chatCtx)
	aprErr, isApr := errors.AsType[*approvalRequiredError](gErr)
	if !isApr || aprErr.RiskLevel != "host_acl_grant" {
		t.Fatalf("expected approvalRequiredError(host_acl_grant), got %v", gErr)
	}
	discPayload := buildApprovalDiscordPayload(Approval{
		ID: "apr-acl-1", ChannelID: "general", ToolName: aprErr.ToolName, ArgsJSON: aprErr.ArgsJSON, Summary: aprErr.Summary, RiskLevel: aprErr.RiskLevel,
	}, "")
	if comps, _ := discPayload["components"].([]any); len(comps) != 0 {
		t.Fatalf("expected no Discord buttons for web-only host_acl_grant, got %+v", comps)
	}

	// Approval replay calls deps.GrantHostPathACL.
	aprCtx := &toolExecContext{
		ChannelID:      "general",
		Source:         "approval",
		ApprovedReplay: true,
		ApprovalID:     "apr-acl-1",
		ApprovalTicket: "hmac-ticket-1",
		Config:         eng.Config(),
		BypassHITL:     true,
	}
	resJSON, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_request_path_access", Arguments: `{"path":"` + targetDir + `","mode":"read_write","reason":"update notes"}`},
	}, aprCtx)
	if err != nil {
		t.Fatalf("approved host_request_path_access failed: %v", err)
	}
	if !strings.Contains(resJSON, `"granted":true`) || len(deps.aclGrants) != 1 || deps.aclGrants[0].Mode != HostPathModeReadWrite {
		t.Fatalf("expected ACL grant recorded, res=%s grants=%+v", resJSON, deps.aclGrants)
	}

	// Ancestor dirs of protected roots, system subtrees, and symlinked host_write_file escapes are rejected.
	ownerHome := filepath.Join(tmp, "owner-home")
	ownerFleetState := filepath.Join(ownerHome, ".fleet")
	if !isDeniedACLRequestPath(ownerFleetState, ownerHome) {
		t.Fatalf("expected ancestor %q of stateRoot %q to be denied for ACL request", ownerHome, ownerFleetState)
	}
	if !isDeniedACLRequestPath(stateRoot, "/Library/Preferences") {
		t.Fatalf("expected /Library subtree path to be denied")
	}
	outsideRootDir := filepath.Join(tmp, "outside-root")
	escapeParent := filepath.Join(vaultDir, "..", "configs-openroot")
	_ = os.MkdirAll(outsideRootDir, 0o755)
	_ = os.MkdirAll(escapeParent, 0o755)
	_ = os.Symlink(outsideRootDir, filepath.Join(escapeParent, "linkdir"))
	cfgRoot := eng.Config()
	cfgRoot.Enabled = true
	cfgRoot.HostAccess = HostAccessConfig{
		Enabled: true,
		Paths:   []HostPathMount{{Name: "rootmount", Path: escapeParent, Mode: HostPathModeReadWrite}},
	}
	if _, err := eng.UpdateConfig(cfgRoot, false); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_write_file", Arguments: `{"mount":"rootmount","path":"linkdir/pwn.txt","content":"nope"}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected OpenRoot host_write_file through symlinked directory to fail")
	}
}

func TestHostDeniedPathsIncludesFleetSecretsAndPlugins(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	ownerHome := filepath.Join(tmp, "home")
	stateRoot := filepath.Join(tmp, "custom-state")
	homeFleet := filepath.Join(ownerHome, ".fleet")

	denied := HostDeniedPaths(ownerHome, stateRoot)
	wantNames := []string{
		"admin.token",
		"assistant-approval.key",
		"assistant-rpc.token",
		"rpc.token",
		"assistant-policy.json",
		"identity.key",
		"edge-session.key",
		"ssh-user-ca",
		"ssh-user-ca.pub",
		"auth.json",
		"proxy.json",
		"ca.key",
		"fleet.db",
		"assistant.sock",
		"fleet-rpc.sock",
		"plugins",
	}
	for _, root := range []string{stateRoot, homeFleet} {
		for _, name := range wantNames {
			wantPath := filepath.Join(root, name)
			if !slices.Contains(denied, wantPath) {
				t.Fatalf("expected HostDeniedPaths to include %q", wantPath)
			}
			if !IsDeniedHostPath(wantPath, denied) {
				t.Fatalf("expected IsDeniedHostPath(%q) to return true", wantPath)
			}
		}
		nestedPluginFile := filepath.Join(root, "plugins", "slacker", "manifest.json")
		if !IsDeniedHostPath(nestedPluginFile, denied) {
			t.Fatalf("expected IsDeniedHostPath(%q) to block files under plugins dir", nestedPluginFile)
		}
	}
	if !IsDeniedHostPath(filepath.Join(homeFleet, "custom-secret.pem"), denied) {
		t.Fatalf("expected IsDeniedHostPath to block arbitrary files under ~/.fleet")
	}
}
