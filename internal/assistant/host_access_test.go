package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockHostExecRunner struct {
	availErr error
	calls    []HostExecRequest
	fn       func(HostExecRequest) (HostExecResult, error)
}

func (m *mockHostExecRunner) Available(_ context.Context) error { return m.availErr }

func (m *mockHostExecRunner) ExecHost(_ context.Context, req HostExecRequest) (HostExecResult, error) {
	m.calls = append(m.calls, req)
	if m.fn != nil {
		return m.fn(req)
	}
	return HostExecResult{ExitCode: 0, Stdout: "mock-ok\n", Sandboxed: true}, nil
}

func TestHostAccessConfigValidationAndDenylist(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	stateRoot := filepath.Join(tmp, "fleet-state")
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	okCfg := HostAccessConfig{
		Enabled:             true,
		AllowExec:           true,
		AutoAllowReadExec:   true,
		ExecTimeoutSec:      45,
		AllowedReadCommands: []string{"ls", "git", "rg"},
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
		{AllowedReadCommands: []string{"bad;cmd"}},
	}
	for i, bad := range badConfigs {
		if err := ValidateHostAccessConfig(bad, stateRoot); err == nil {
			t.Fatalf("case %d: expected validation error for %+v", i, bad)
		}
	}

	// Safe vs unsafe read-only argv classification.
	for _, good := range [][]string{
		{"ls", "-la"},
		{"git", "status"},
		{"git", "-C", "/tmp/repo", "diff", "HEAD"},
		{"git", "log", "-n", "5"},
		{"git", "branch", "--list"},
		{"git", "remote", "-v"},
		{"brew", "list"},
		{"brew", "services", "list"},
		{"rg", "needle", "."},
		{"find", ".", "-name", "*.go"},
		{"/usr/bin/uname", "-a"},
	} {
		if !isSafeReadOnlyArgv(good, nil) {
			t.Fatalf("expected safe read-only argv %v", good)
		}
	}

	for _, bad := range [][]string{
		{},
		{"rm", "-rf", "/tmp/x"},
		{"sh", "-c", "ls"},
		{"/tmp/evil/ls"},
		{"git", "-c", "core.fsmonitor=evil", "status"},
		{"git", "--exec-path=/tmp", "status"},
		{"git", "checkout", "main"},
		{"git", "branch", "-D", "main"},
		{"git", "remote", "add", "origin", "https://evil"},
		{"brew", "install", "wget"},
		{"launchctl", "list"},
		{"launchctl", "bootout", "gui/501"},
		{"ps", "-ef"},
		{"find", ".", "-exec", "rm", "{}", ";"},
		{"find", ".", "-delete"},
		{"rg", "--pre", "sh", "foo"},
		{"rg", "--pre=sh", "foo"},
	} {
		if isSafeReadOnlyArgv(bad, nil) {
			t.Fatalf("expected unsafe argv %v to be rejected", bad)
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

func TestSeatbeltProfileAndHostExec(t *testing.T) {
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "work")
	roDir := filepath.Join(tmp, "ro")
	secretFile := filepath.Join(workDir, "secret.token")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte("top-secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Verify SBPL profile ordering (deny rules appear AFTER allow file-write*) and validation.
	prof, err := BuildSeatbeltProfile(HostExecRequest{
		WorkDir:       workDir,
		WritablePaths: []string{workDir},
		DeniedPaths:   []string{secretFile},
		AllowNetwork:  false,
	})
	if err != nil {
		t.Fatalf("BuildSeatbeltProfile failed: %v", err)
	}
	allowIdx := strings.Index(prof, "(allow file-write*")
	denyReadIdx := strings.Index(prof, "(deny file-read*")
	denyWriteIdx := strings.LastIndex(prof, "(deny file-write*")
	if allowIdx < 0 || denyReadIdx < allowIdx || denyWriteIdx < allowIdx || !strings.Contains(prof, "(deny network*)") {
		t.Fatalf("unexpected Seatbelt profile ordering:\n%s", prof)
	}
	if _, err := BuildSeatbeltProfile(HostExecRequest{WritablePaths: []string{"/tmp/bad\nline"}}); err == nil {
		t.Fatalf("expected newline in path to be rejected")
	}

	// 2. Real macOS sandbox-exec integration test.
	if runtime.GOOS == "darwin" {
		localRunner := NewLocalHostExecRunner()
		if err := localRunner.Available(context.Background()); err == nil {
			t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "ops_should_not_leak")
			// Reading denied secret file inside workDir must fail.
			resRead, rErr := localRunner.ExecHost(context.Background(), HostExecRequest{
				WorkDir:     workDir,
				Command:     "cat " + secretFile,
				DeniedPaths: []string{secretFile},
			})
			if rErr != nil {
				t.Fatalf("ExecHost read check failed: %v", rErr)
			}
			if resRead.ExitCode == 0 || strings.Contains(resRead.Stdout, "top-secret-token") {
				t.Fatalf("expected Seatbelt to deny reading %s, got exit=%d stdout=%q stderr=%q", secretFile, resRead.ExitCode, resRead.Stdout, resRead.Stderr)
			}

			// Writing outside WritablePaths (into roDir) must fail; writing inside workDir succeeds; env secret not leaked.
			resWrite, wErr := localRunner.ExecHost(context.Background(), HostExecRequest{
				WorkDir:       workDir,
				Command:       "echo \"$OP_SERVICE_ACCOUNT_TOKEN\"; touch " + filepath.Join(roDir, "blocked") + " 2>&1 || true; echo ok > " + filepath.Join(workDir, "allowed.txt") + " && cat " + filepath.Join(workDir, "allowed.txt"),
				WritablePaths: []string{workDir},
				DeniedPaths:   []string{secretFile},
			})
			if wErr != nil {
				t.Fatalf("ExecHost write check failed: %v", wErr)
			}
			if strings.Contains(resWrite.Stdout, "ops_should_not_leak") {
				t.Fatalf("expected OP_SERVICE_ACCOUNT_TOKEN to be stripped from sanitized env")
			}
			if _, statErr := os.Stat(filepath.Join(roDir, "blocked")); !os.IsNotExist(statErr) {
				t.Fatalf("expected write to roDir to be blocked by Seatbelt")
			}
			if !strings.Contains(resWrite.Stdout, "ok") {
				t.Fatalf("expected write inside WritablePaths to succeed, got stdout=%q stderr=%q", resWrite.Stdout, resWrite.Stderr)
			}
		}
	}

	// 3. Verify Engine host_exec direct-chat, once-only HITL gating, & secret scrubbing.
	stateRoot := filepath.Join(tmp, "state")
	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), filepath.Join(stateRoot, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	mockExec := &mockHostExecRunner{
		fn: func(_ HostExecRequest) (HostExecResult, error) {
			return HostExecResult{ExitCode: 0, Stdout: "out: sk-exec-secret\n", Sandboxed: true}, nil
		},
	}
	eng.SetHostExecRunner(mockExec)

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-exec-secret"
	cfg.AutoApprove = true // Must NOT bypass once-only host_exec!
	cfg.HostAccess = HostAccessConfig{
		Enabled:   true,
		AllowExec: true,
		Paths: []HostPathMount{
			{Name: "ro", Path: roDir, Mode: HostPathModeReadOnly},
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), BypassHITL: true}
	bgCtx := &toolExecContext{ChannelID: "briefing", Source: "timer", Config: eng.Config(), BypassHITL: true}

	// Background run rejected.
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["ls"],"mount":"ro","purpose":"list files"}`},
	}, bgCtx); err == nil {
		t.Fatalf("expected background host_exec to be forbidden")
	}

	// Every host_exec call requires once-only HITL approval even when AutoApprove=true and BypassHITL=true.
	for _, argsJSON := range []string{
		`{"argv":["ls","-la"],"mount":"ro","purpose":"inspect files"}`,
		`{"command":"ls -la","mount":"ro","purpose":"shell ls"}`,
		`{"argv":["ls"],"mount":"ro","network":true,"purpose":"net probe"}`,
		`{"argv":["rm","-f","foo"],"mount":"ro","purpose":"delete temp"}`,
	} {
		_, gErr := eng.executeTool(context.Background(), ToolCall{
			Function: ToolCallFunction{Name: "host_exec", Arguments: argsJSON},
		}, chatCtx)
		aprErr, isApr := errors.AsType[*approvalRequiredError](gErr)
		if !isApr || aprErr.RiskLevel != "host_exec" {
			t.Fatalf("args %s: expected approvalRequiredError(host_exec), got %v", argsJSON, gErr)
		}
	}

	// writable=true with no read_write mounts returns 400.
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["ls"],"mount":"ro","writable":true,"purpose":"write test"}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected error when writable=true with no read_write mounts")
	}

	// Approved replay executes cleanly and scrubs secrets.
	aprCtx := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true, ApprovedReplay: true}
	resJSON, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"echo hi","mount":"ro","network":true,"purpose":"approved echo"}`},
	}, aprCtx)
	if err != nil {
		t.Fatalf("approved host_exec failed: %v", err)
	}
	if strings.Contains(resJSON, "sk-exec-secret") || !strings.Contains(resJSON, "[REDACTED]") {
		t.Fatalf("expected scrubbed host_exec output, got %s", resJSON)
	}
	var parsed HostExecResult
	if err := json.Unmarshal([]byte(resJSON), &parsed); err != nil || !parsed.Sandboxed {
		t.Fatalf("unexpected host_exec JSON result: %s (err=%v)", resJSON, err)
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

	mockExec := &mockHostExecRunner{}
	eng.SetHostExecRunner(mockExec)

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.HostAccess = HostAccessConfig{
		Enabled:           true,
		AllowExec:         true,
		AutoAllowReadExec: true,
		ExecTimeoutSec:    45,
		Paths:             []HostPathMount{{Name: "dots", Path: mountDir, Mode: HostPathModeReadWrite}},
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
	if !view.HostAccess.Enabled || !view.HostAccess.AllowExec || len(view.HostAccess.Paths) != 1 || view.HostAccess.ExecTimeoutSec != 45 {
		t.Fatalf("expected HostAccess preserved on partial config update, got %+v", view.HostAccess)
	}

	// Doctor ok when runner is available.
	repOK := eng.Doctor(context.Background())
	foundOK := false
	for _, c := range repOK.Checks {
		if c.Name == "host_access" && c.Status == "ok" {
			foundOK = true
		}
	}
	if !foundOK {
		t.Fatalf("expected ok host_access check in doctor, got %+v", repOK.Checks)
	}

	// Doctor fails when exec runner is unavailable.
	mockExec.availErr = errors.New("sandbox.sock missing")
	repFail := eng.Doctor(context.Background())
	wantHint := hostAccessExecDoctorHint()
	foundFail := false
	for _, c := range repFail.Checks {
		if c.Name == "host_access" && c.Status == "fail" && c.Hint == wantHint {
			foundFail = true
		}
	}
	if !foundFail {
		t.Fatalf("expected fail host_access check with hint %q, got %+v", wantHint, repFail.Checks)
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
		Enabled:           true,
		AllowExec:         true,
		AutoAllowReadExec: true,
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
		"dotfiles (" + mountDir + ")",
		"CANNOT install/upgrade host packages",
		"`fleet_spawn_agent` on `lighthouse`",
		`skill_read("lighthouse-self-config")`,
	} {
		if !strings.Contains(routing, want) {
			t.Fatalf("expected routing prompt section to contain %q, got:\n%s", want, routing)
		}
	}

	cfgRO := cfg
	cfgRO.HostAccess.Paths = []HostPathMount{{Name: "fleet-logs", Path: tmp, Mode: HostPathModeReadOnly}}
	routingRO := buildToolRoutingPromptSection(cfgRO, lh)
	if !strings.Contains(routingRO, "`/tmp` only (no `read_write` mounts configured)") {
		t.Fatalf("expected read-only mount note in routing section, got:\n%s", routingRO)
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
		"host_exec",
		"Hard Limits of `host_exec`",
		"/opt/homebrew",
		"fleet_spawn_agent",
	} {
		if !strings.Contains(sk.Content, want) {
			t.Fatalf("expected lighthouse-self-config skill to contain %q", want)
		}
	}

	if desc := hostExecToolSpec().Function.Description; !strings.Contains(desc, "/opt/homebrew") || !strings.Contains(desc, "assistant_config_update") {
		t.Fatalf("expected host_exec tool description to state Seatbelt limits, got: %s", desc)
	}
	var spawnDesc string
	for _, sp := range fleetToolSpecs() {
		if sp.Function.Name == "fleet_spawn_agent" {
			spawnDesc = sp.Function.Description
			break
		}
	}
	if !strings.Contains(spawnDesc, "assistant_config_update") || !strings.Contains(spawnDesc, "Seatbelt") {
		t.Fatalf("expected fleet_spawn_agent description to clarify boundaries, got: %s", spawnDesc)
	}
}

func TestHostExecSecurityHardening(t *testing.T) {
	t.Parallel()
	for _, argv := range [][]string{
		{"/usr/bin/../sbin/chown"},
		{"git", "diff", "--no-index", "/etc/passwd", "/etc/hosts"},
		{"git", "branch", "-D", "main"},
		{"git", "-ccore.fsmonitor=evil", "status"},
		{"git", "-cfoo=bar", "log"},
		{"git", "--config-env=core.sshCommand=ENV", "status"},
		{"brew", "info", "/tmp/evil.rb"},
	} {
		if isSafeReadOnlyArgv(argv, nil) {
			t.Fatalf("expected isSafeReadOnlyArgv to reject %v", argv)
		}
	}

	if _, err := BuildSeatbeltProfile(HostExecRequest{AllowNetwork: true}); err == nil {
		t.Fatalf("expected BuildSeatbeltProfile(AllowNetwork) without EgressProxyPort to fail closed")
	}

	prof, err := BuildSeatbeltProfile(HostExecRequest{
		AllowNetwork:    true,
		EgressProxyPort: 43210,
	})
	if err != nil {
		t.Fatalf("BuildSeatbeltProfile(AllowNetwork) failed: %v", err)
	}
	for _, want := range []string{
		"(deny network*)",
		`(allow network-outbound (remote tcp "localhost:43210"))`,
	} {
		if !strings.Contains(prof, want) {
			t.Fatalf("expected Seatbelt profile to contain %q, got:\n%s", want, prof)
		}
	}
	if strings.Contains(prof, "(allow network-outbound)\n") {
		t.Fatalf("expected Seatbelt profile NOT to emit unrestricted (allow network-outbound), got:\n%s", prof)
	}
	if !strings.Contains(prof, "(deny default)") || strings.Contains(prof, "(allow default)") {
		t.Fatalf("expected deny-default Seatbelt profile, got:\n%s", prof)
	}
	for _, forbidden := range []string{"com.apple.SecurityServer", "launchd", "appleevent"} {
		if strings.Contains(strings.ToLower(prof), strings.ToLower(forbidden)) {
			t.Fatalf("expected Seatbelt profile NOT to allow %q, got:\n%s", forbidden, prof)
		}
	}

	// proxy.json must be in hostDeniedPaths, and macOS APFS path checks must be case-insensitive.
	tmp := t.TempDir()
	stateRoot := filepath.Join(tmp, ".fleet")
	denied := hostDeniedPaths(stateRoot)
	if !isDeniedHostPath(filepath.Join(stateRoot, "proxy.json"), denied) {
		t.Fatalf("expected proxy.json to be denied in hostDeniedPaths")
	}
	if runtime.GOOS == "darwin" {
		if !isDeniedHostPath(filepath.Join(stateRoot, "PROXY.JSON"), denied) {
			t.Fatalf("expected case-insensitive APFS check to deny PROXY.JSON")
		}
		home, _ := os.UserHomeDir()
		if home != "" {
			if !isDeniedHostPath(filepath.Join(home, ".SSH", "id_rsa"), denied) {
				t.Fatalf("expected case-insensitive APFS check to deny ~/.SSH/id_rsa")
			}
			if !isDeniedHostPath(filepath.Join(home, ".Fleet", "assistant.json"), denied) {
				t.Fatalf("expected case-insensitive APFS check to deny ~/.Fleet/assistant.json")
			}
		}
	}

	// Real /usr/bin/sandbox-exec integration tests on macOS.
	if runtime.GOOS == "darwin" {
		runner := NewLocalHostExecRunner()
		if err := runner.Available(context.Background()); err != nil {
			t.Skipf("sandbox-exec unavailable: %v", err)
		}
		workDir := filepath.Join(tmp, "work")
		secretDir := filepath.Join(tmp, "secrets")
		outsideDir := filepath.Join(tmp, "outside")
		for _, d := range []string{workDir, secretDir, outsideDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		secretFile := filepath.Join(secretDir, "secret.txt")
		if err := os.WriteFile(secretFile, []byte("top-secret-apfs"), 0o600); err != nil {
			t.Fatal(err)
		}

		for _, argv := range [][]string{
			{"ls", workDir},
			{"git", "--version"},
			{"/bin/sh", "-c", "echo ok"},
		} {
			res, execErr := runner.ExecHost(context.Background(), HostExecRequest{
				WorkDir:     workDir,
				Argv:        argv,
				DeniedPaths: []string{secretDir},
			})
			if execErr != nil || res.ExitCode != 0 {
				t.Fatalf("expected %v to succeed under deny-default Seatbelt, got err=%v exit=%d stderr=%q", argv, execErr, res.ExitCode, res.Stderr)
			}
			if argv[0] == "/bin/sh" && strings.TrimSpace(res.Stdout) != "ok" {
				t.Fatalf("expected 'ok' from /bin/sh, got %q", res.Stdout)
			}
		}

		// Denied path read must fail.
		readRes, err := runner.ExecHost(context.Background(), HostExecRequest{
			WorkDir:     workDir,
			Argv:        []string{"cat", secretFile},
			DeniedPaths: []string{secretDir},
		})
		if err != nil || readRes.ExitCode == 0 || strings.Contains(readRes.Stdout, "top-secret-apfs") {
			t.Fatalf("expected denied path read to fail, got err=%v exit=%d stdout=%q", err, readRes.ExitCode, readRes.Stdout)
		}

		// Write outside mounts/tmp must fail.
		writeTarget := filepath.Join(outsideDir, "blocked.txt")
		writeRes, err := runner.ExecHost(context.Background(), HostExecRequest{
			WorkDir:       workDir,
			Command:       "touch " + writeTarget,
			WritablePaths: []string{workDir},
		})
		if err != nil || writeRes.ExitCode == 0 {
			t.Fatalf("expected write outside mounts to fail, got err=%v exit=%d", err, writeRes.ExitCode)
		}

		// osascript AppleEvents IPC must be denied under deny-default Seatbelt.
		osaRes, err := runner.ExecHost(context.Background(), HostExecRequest{
			WorkDir: workDir,
			Argv:    []string{"osascript", "-e", `tell application "System Events" to count processes`},
		})
		if err != nil || osaRes.ExitCode == 0 {
			t.Fatalf("expected osascript AppleEvents IPC to be denied, got err=%v exit=%d stdout=%q stderr=%q", err, osaRes.ExitCode, osaRes.Stdout, osaRes.Stderr)
		}

		// End-to-end AllowNetwork routing through EgressProxy under Seatbelt.
		upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("proxied:" + r.URL.Path))
		}))
		defer upSrv.Close()
		upAddr := upSrv.Listener.Addr().String()

		directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("direct-bypass"))
		}))
		defer directSrv.Close()

		var lastProxyToken string
		netRunner := &LocalHostExecRunner{
			proxyFactory: func(allowedHosts []string) (*EgressProxy, error) {
				px, pErr := startEgressProxyWithDial(
					"127.0.0.1:0",
					allowedHosts,
					func(_ context.Context, host string) ([]netip.Addr, error) {
						if strings.EqualFold(host, "10.213.0.1") {
							return []netip.Addr{netip.MustParseAddr("10.213.0.1")}, nil
						}
						return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
					},
					func(ctx context.Context, network, _ string) (net.Conn, error) {
						return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, upAddr)
					},
				)
				if pErr != nil {
					return nil, pErr
				}
				lastProxyToken = px.token
				return px, nil
			},
		}

		okRes, err := netRunner.ExecHost(context.Background(), HostExecRequest{
			WorkDir:      workDir,
			Argv:         []string{"curl", "-fsS", "http://api.example.com/ok"},
			AllowNetwork: true,
		})
		if err != nil || okRes.ExitCode != 0 || okRes.Stdout != "proxied:/ok" {
			t.Fatalf("expected proxied curl to succeed, got err=%v exit=%d stdout=%q stderr=%q", err, okRes.ExitCode, okRes.Stdout, okRes.Stderr)
		}

		bypassRes, err := netRunner.ExecHost(context.Background(), HostExecRequest{
			WorkDir:      workDir,
			Argv:         []string{"curl", "-sS", "--max-time", "3", "--noproxy", "*", directSrv.URL + "/direct"},
			AllowNetwork: true,
		})
		if err != nil || bypassRes.ExitCode == 0 || strings.Contains(bypassRes.Stdout, "direct-bypass") {
			t.Fatalf("expected direct localhost bypass to be denied by Seatbelt, got err=%v exit=%d stdout=%q stderr=%q", err, bypassRes.ExitCode, bypassRes.Stdout, bypassRes.Stderr)
		}

		meshRes, err := netRunner.ExecHost(context.Background(), HostExecRequest{
			WorkDir:      workDir,
			Argv:         []string{"curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}", "http://10.213.0.1/v1/status"},
			AllowNetwork: true,
		})
		if err != nil || strings.TrimSpace(meshRes.Stdout) != "403" {
			t.Fatalf("expected mesh IP request to receive 403 from EgressProxy, got err=%v exit=%d stdout=%q stderr=%q", err, meshRes.ExitCode, meshRes.Stdout, meshRes.Stderr)
		}

		envRes, err := netRunner.ExecHost(context.Background(), HostExecRequest{
			WorkDir:      workDir,
			Argv:         []string{"/usr/bin/env"},
			AllowNetwork: true,
		})
		if err != nil || envRes.ExitCode != 0 {
			t.Fatalf("env under AllowNetwork failed: err=%v exit=%d stderr=%q", err, envRes.ExitCode, envRes.Stderr)
		}
		if lastProxyToken == "" || strings.Contains(envRes.Stdout, lastProxyToken) {
			t.Fatalf("expected proxy token to be scrubbed from stdout")
		}
		if !strings.Contains(envRes.Stdout, "HTTP_PROXY=[redacted-proxy-url]") {
			t.Fatalf("expected scrubbed HTTP_PROXY in env output, got:\n%s", envRes.Stdout)
		}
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
		Enabled:   true,
		AllowExec: true,
		Paths:     []HostPathMount{{Name: "ro", Path: roDir, Mode: HostPathModeReadOnly}},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. Tool specs & code catalog include host tools for interactive turns, exclude them for background turns.
	interactiveSpecs := eng.buildToolSpecsForTurn(t.Context(), "general", "", "", false)
	if !slices.ContainsFunc(interactiveSpecs, func(s ToolSpec) bool { return s.Function.Name == "host_exec" }) {
		t.Fatalf("expected interactive toolset to include host_exec")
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
		if strings.Contains(string(b), "host_exec") || strings.Contains(string(b), "host_read_file") {
			t.Fatalf("tools_search(%s) must exclude host tools, got %s", bgSrc, b)
		}

		// Direct calls to every host_* tool must fail fast without triggering approvalRequiredError.
		for _, tc := range []ToolCall{
			{Function: ToolCallFunction{Name: "host_list_dir", Arguments: `{"mount":"ro"}`}},
			{Function: ToolCallFunction{Name: "host_read_file", Arguments: `{"mount":"ro","path":"note.txt"}`}},
			{Function: ToolCallFunction{Name: "host_edit_file", Arguments: `{"mount":"ro","path":"note.txt","old_text":"hello","new_text":"bye"}`}},
			{Function: ToolCallFunction{Name: "host_write_file", Arguments: `{"mount":"ro","path":"note.txt","content":"bye"}`}},
			{Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["ls"],"mount":"ro","purpose":"check"}`}},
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
		for _, ref := range []string{"host.exec", "host.read_file", "host_exec"} {
			if _, bErr := bridge.resolveBridgeToolName(t.Context(), ref); bErr == nil || !strings.Contains(bErr.message, "host tools are not available in background turns") {
				t.Fatalf("expected bridge rejection for %s in %q, got %+v", ref, bgSrc, bErr)
			}
		}
	}

	// 2. End-to-end runAgentTurn: background event_digest omits host tools & host prompt sections; chat turn keeps them.
	workCh, err := eng.Store().GetChannel("work")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.runAgentTurn(t.Context(), eng.Config(), *workCh, "event_digest", "Produce briefing digest", "", turnOptions{TriggerSource: "event_digest"}); err != nil {
		t.Fatalf("background runAgentTurn failed: %v", err)
	}
	genCh, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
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
	if strings.Contains(bgCap.System, "Scoped Host File & Seatbelt Shell Access") {
		t.Fatalf("background system prompt must omit host access section")
	}
	if !strings.Contains(bgCap.System, "custom.briefing_snapshot") {
		t.Fatalf("briefing system prompt should reference custom.briefing_snapshot")
	}
	if !slices.Contains(chatCap.Tools, "host_exec") || !slices.Contains(chatCap.Tools, "host_read_file") {
		t.Fatalf("interactive chat LLM request missing host tools: %v", chatCap.Tools)
	}
}

func TestHostExecOnceOnlyAndWebOnlyApprovals(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	roDir := filepath.Join(tmp, "ro")
	rwDir := filepath.Join(tmp, "rw")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rwDir, 0o755); err != nil {
		t.Fatal(err)
	}

	stateRoot := filepath.Join(tmp, "state")
	deps := &fakeDeps{}
	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), filepath.Join(stateRoot, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	mockExec := &mockHostExecRunner{
		fn: func(_ HostExecRequest) (HostExecResult, error) {
			return HostExecResult{ExitCode: 0, Stdout: "ok\n", Sandboxed: true}, nil
		},
	}
	eng.SetHostExecRunner(mockExec)

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.HostAccess = HostAccessConfig{
		Enabled:   true,
		AllowExec: true,
		Paths: []HostPathMount{
			{Name: "ro", Path: roDir, Mode: HostPathModeReadOnly},
			{Name: "rw", Path: rwDir, Mode: HostPathModeReadWrite},
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	topA, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic A", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	ctxA := &toolExecContext{ChannelID: "general", TopicID: topA.ID, Source: "chat", Config: eng.Config()}

	// 1. Missing purpose is rejected.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["ls"],"mount":"ro"}`},
	}, ctxA); err == nil || !strings.Contains(err.Error(), "purpose is required") {
		t.Fatalf("expected missing purpose error, got %v", err)
	}

	// 2. Even read-only host_exec always requires once-only Web/CLI HITL approval.
	_, tier1Err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"touch test.txt","mount":"rw","writable":true,"purpose":"create scratch file"}`},
	}, ctxA)
	aprTier1, isApr := errors.AsType[*approvalRequiredError](tier1Err)
	if !isApr || !strings.Contains(aprTier1.Summary, "Purpose: create scratch file") {
		t.Fatalf("expected host_exec approval with purpose, got %v", tier1Err)
	}

	// 3. host_exec is Web/CLI-only (never Discord-approvable).
	discPayload := buildApprovalDiscordPayload(Approval{
		ID:        "apr-disc-1",
		ChannelID: "general",
		ToolName:  aprTier1.ToolName,
		ArgsJSON:  aprTier1.ArgsJSON,
		Summary:   aprTier1.Summary,
		RiskLevel: aprTier1.RiskLevel,
	}, "https://fleet.test/#chat/general")
	if comps, _ := discPayload["components"].([]any); len(comps) != 0 {
		t.Fatalf("expected no Discord approval buttons for web-only host_exec, got %+v", discPayload["components"])
	}

	// 4. Attempting to decide a host_exec approval with a non-once scope stays once-only and creates zero grants.
	aprRow, err := eng.Store().CreateApproval(Approval{
		ChannelID: "general",
		TopicID:   topA.ID,
		ToolName:  aprTier1.ToolName,
		ArgsJSON:  aprTier1.ArgsJSON,
		Summary:   aprTier1.Summary,
		RiskLevel: aprTier1.RiskLevel,
		Domain:    "host",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DecideApprovalWithScope(aprRow.ID, true, AuthGrantModeTTL30m, ""); err != nil {
		t.Fatal(err)
	}
	chGen, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	grants, _, err := eng.Store().ListChannelAuthGrants("general", chGen.ContextEpoch, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 0 {
		t.Fatalf("expected zero grants created for once-only host_exec, got %+v", grants)
	}
	// Next host_exec call STILL pauses for approval.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"echo two","mount":"rw","writable":true,"purpose":"second check"}`},
	}, ctxA); !errors.As(err, new(*approvalRequiredError)) {
		t.Fatalf("expected once-only host_exec to still require approval, got %v", err)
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

func TestHostExecOwnerPolicyFailsBeforeApproval(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	roDir := filepath.Join(tmp, "ro")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateRoot := filepath.Join(tmp, "state")
	pol := DefaultOwnerPolicy()
	pol.Capabilities.OwnerHostExec = false
	deps := &fakeDeps{ownerPolicy: &pol}
	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), filepath.Join(stateRoot, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	execCalls := 0
	eng.SetHostExecRunner(&mockHostExecRunner{
		fn: func(_ HostExecRequest) (HostExecResult, error) {
			execCalls++
			return HostExecResult{ExitCode: 0, Stdout: "ok\n", Sandboxed: true}, nil
		},
	})
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.HostAccess = HostAccessConfig{
		Enabled:   true,
		AllowExec: true,
		Paths:     []HostPathMount{{Name: "ro", Path: roDir, Mode: HostPathModeReadOnly}},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	top, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Owner policy", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	call := ToolCall{Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["sw_vers"],"mount":"ro","purpose":"check OS"}`}}
	newCtx := func() *toolExecContext {
		return &toolExecContext{ChannelID: "general", TopicID: top.ID, Source: "chat", Config: eng.Config()}
	}

	// 1. Outside user space, the owner capability is not consulted (no fleet-rpc gate): approval is still requested.
	if _, err := eng.executeTool(t.Context(), call, newCtx()); !isApprovalRequired(err) {
		t.Fatalf("expected approval request outside user space, got %v", err)
	}

	// 2. In user space with owner_host_exec=false, host_exec fails before any approval card.
	eng.SetUserSpaceMode(true)
	_, err = eng.executeTool(t.Context(), call, newCtx())
	if err == nil || isApprovalRequired(err) || !strings.Contains(err.Error(), "owner_host_exec=false") || !strings.Contains(err.Error(), "--owner-host-exec") {
		t.Fatalf("expected owner policy error before approval, got %v", err)
	}

	// 3. An approved replay is also refused while the capability is off, so the runner never runs.
	replay := newCtx()
	replay.ApprovedReplay = true
	if _, err := eng.executeTool(t.Context(), call, replay); err == nil || !strings.Contains(err.Error(), "owner_host_exec=false") {
		t.Fatalf("expected owner policy error on approved replay, got %v", err)
	}
	if execCalls != 0 {
		t.Fatalf("expected host exec runner not called, got %d calls", execCalls)
	}

	// 4. With owner_host_exec=true, the normal once-only approval is requested again.
	deps.mu.Lock()
	pol.Capabilities.OwnerHostExec = true
	deps.ownerPolicy = &pol
	deps.mu.Unlock()
	if _, err := eng.executeTool(t.Context(), call, newCtx()); !isApprovalRequired(err) {
		t.Fatalf("expected approval request with owner_host_exec=true, got %v", err)
	}
}

func isApprovalRequired(err error) bool {
	_, ok := errors.AsType[*approvalRequiredError](err)
	return ok
}
