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
	"sync/atomic"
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
	aprCtx := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true}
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

			// 3. Verify SocketHostExecRunner routes over a real gui/<uid> Unix socket bridge.
			sockDir := tmp
			if len(filepath.Join(sockDir, "sb.sock")) > 96 {
				var mkErr error
				sockDir, mkErr = os.MkdirTemp("", "fhe-")
				if mkErr != nil {
					t.Fatal(mkErr)
				}
				t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
			}
			sockPath := filepath.Join(sockDir, "sb.sock")
			sCtx, sCancel := context.WithCancel(context.Background())
			defer sCancel()
			errCh := make(chan error, 1)
			go func() {
				errCh <- RunSandboxAgent(sCtx, sockPath, NewAppleContainerRunner())
			}()
			deadline := time.Now().Add(3 * time.Second)
			for {
				select {
				case aErr := <-errCh:
					t.Fatalf("RunSandboxAgent exited early (sock=%s): %v", sockPath, aErr)
				default:
				}
				if PingSandboxAgent(context.Background(), sockPath) == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("sandbox agent socket %s did not become ready", sockPath)
				}
				time.Sleep(20 * time.Millisecond)
			}
			sockRunner := NewSocketHostExecRunner(sockPath, localRunner)
			if err := sockRunner.Available(context.Background()); err != nil {
				t.Fatalf("SocketHostExecRunner.Available failed: %v", err)
			}
			sockRes, err := sockRunner.ExecHost(context.Background(), HostExecRequest{
				WorkDir: workDir,
				Argv:    []string{"/bin/echo", "via-sock"},
			})
			if err != nil {
				t.Fatalf("SocketHostExecRunner.ExecHost failed: %v", err)
			}
			if !sockRes.ViaSocket || !sockRes.Sandboxed || !strings.Contains(sockRes.Stdout, "via-sock") {
				t.Fatalf("unexpected socket host_exec result: %+v", sockRes)
			}
			sCancel()
			<-errCh
		}
	}

	// 4. Verify SocketHostExecRunner refuses root fallback when socket is absent.
	rootRunner := NewSocketHostExecRunner(filepath.Join(tmp, "missing.sock"), &mockHostExecRunner{})
	rootRunner.euidFn = func() int { return 0 }
	if err := rootRunner.Available(context.Background()); err == nil || !strings.Contains(err.Error(), "refuses to run as root") {
		t.Fatalf("expected root refusal on missing socket, got %v", err)
	}
	if _, err := rootRunner.ExecHost(context.Background(), HostExecRequest{WorkDir: workDir, Argv: []string{"ls"}}); err == nil {
		t.Fatalf("expected ExecHost root refusal on missing socket")
	}

	// 5. Verify Engine host_exec Tier-0/Tier-1 approval & scrubbing.
	jevSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":{"host_exec_safety":{"type":"choice","choice":"safe_readonly","confidence":0.95}}}`))
	}))
	defer jevSrv.Close()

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
	cfg.BaseURL = jevSrv.URL + "/api/v1"
	cfg.APIKey = "sk-exec-secret"
	cfg.AutoApprove = true // Must NOT bypass Tier-1 host_exec!
	cfg.HostAccess = HostAccessConfig{
		Enabled:           true,
		AllowExec:         true,
		AutoAllowReadExec: true,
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

	// Tier-0 read-only argv auto-allows (when jev classifies safe_readonly) and scrubs secrets.
	tier0Out, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["ls","-la"],"mount":"ro","purpose":"inspect files"}`},
	}, chatCtx)
	if err != nil {
		t.Fatalf("Tier-0 host_exec failed: %v", err)
	}
	if strings.Contains(tier0Out, "sk-exec-secret") || !strings.Contains(tier0Out, "[REDACTED]") {
		t.Fatalf("expected scrubbed Tier-0 output, got %s", tier0Out)
	}

	// writable=true with no read_write mounts returns 400.
	if _, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["ls"],"mount":"ro","writable":true,"purpose":"write test"}`},
	}, chatCtx); err == nil {
		t.Fatalf("expected error when writable=true with no read_write mounts")
	}

	// Shell command or network=true always pauses for HITL approval even with BypassHITL=true and jev safe.
	for _, argsJSON := range []string{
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

	// Approved Tier-1 executes cleanly.
	aprCtx := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true}
	resJSON, err := eng.executeTool(context.Background(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"echo hi","mount":"ro","network":true,"purpose":"approved echo"}`},
	}, aprCtx)
	if err != nil {
		t.Fatalf("approved host_exec failed: %v", err)
	}
	var parsed HostExecResult
	if err := json.Unmarshal([]byte(resJSON), &parsed); err != nil || !parsed.Sandboxed {
		t.Fatalf("unexpected host_exec JSON result: %s (err=%v)", resJSON, err)
	}
}

func TestHostAccessDoctorAndConfigMerge(t *testing.T) {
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
	foundFail := false
	for _, c := range repFail.Checks {
		if c.Name == "host_access" && c.Status == "fail" && strings.Contains(c.Hint, "sandbox-install") {
			foundFail = true
		}
	}
	if !foundFail {
		t.Fatalf("expected fail host_access check with sandbox-install hint, got %+v", repFail.Checks)
	}
}

func TestToolRoutingPromptAndSkillGuidance(t *testing.T) {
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
		"sandbox_install_packages",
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
		"sandbox_install_packages",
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
	for _, argv := range [][]string{
		{"/usr/bin/../sbin/chown"},
		{"git", "diff", "--no-index", "/etc/passwd", "/etc/hosts"},
		{"git", "branch", "-D", "main"},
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

	for _, bgSrc := range []string{"heartbeat", "event_digest", "event", "event_batch", "timer"} {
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
	briefCh, err := eng.Store().GetChannel("briefing")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.runAgentTurn(t.Context(), eng.Config(), *briefCh, "event_digest", "Produce briefing digest", "", turnOptions{TriggerSource: "event_digest"}); err != nil {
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

func TestHostExecPurposeJevAndGrants(t *testing.T) {
	tmp := t.TempDir()
	roDir := filepath.Join(tmp, "ro")
	rwDir := filepath.Join(tmp, "rw")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rwDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var jevMode atomic.Int32 // 0=safe_readonly, 1=needs_review, 2=timeout
	jevSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch jevMode.Load() {
		case 1:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"host_exec_safety":{"type":"choice","choice":"needs_review","confidence":0.91}}}`))
		case 2:
			select {
			case <-time.After(700 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"host_exec_safety":{"type":"choice","choice":"safe_readonly","confidence":0.99}}}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"host_exec_safety":{"type":"choice","choice":"safe_readonly","confidence":0.96}}}`))
		}
	}))
	defer jevSrv.Close()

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

	nowVal := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	eng.SetNowFunc(func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return nowVal
	})
	advanceTime := func(d time.Duration) {
		nowMu.Lock()
		nowVal = nowVal.Add(d)
		nowMu.Unlock()
	}

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = jevSrv.URL + "/api/v1"
	cfg.APIKey = "sk-test-jev"
	cfg.Routing.DecisionTimeoutMS = 50
	cfg.HostAccess = HostAccessConfig{
		Enabled:           true,
		AllowExec:         true,
		AutoAllowReadExec: true,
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
	topB, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic B", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	ctxA := &toolExecContext{ChannelID: "general", TopicID: topA.ID, Source: "chat", Config: eng.Config()}
	ctxB := &toolExecContext{ChannelID: "general", TopicID: topB.ID, Source: "chat", Config: eng.Config()}

	// 1. Missing purpose is rejected.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["ls"],"mount":"ro"}`},
	}, ctxA); err == nil || !strings.Contains(err.Error(), "purpose is required") {
		t.Fatalf("expected missing purpose error, got %v", err)
	}

	// 2. jev safe_readonly + read-only Tier-0 argv => auto-approves.
	jevMode.Store(0)
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["ls","-la"],"mount":"ro","purpose":"check workspace logs"}`},
	}, ctxA); err != nil {
		t.Fatalf("expected jev safe read-only Tier-0 to auto-approve, got %v", err)
	}

	// 3. jev safe_readonly on writable/shell Tier-1 => STILL requires approval, displays purpose + jev verdict.
	_, tier1Err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"touch test.txt","mount":"rw","writable":true,"purpose":"create scratch file"}`},
	}, ctxA)
	aprTier1, isApr := errors.AsType[*approvalRequiredError](tier1Err)
	if !isApr || !strings.Contains(aprTier1.Summary, "Purpose: create scratch file") || !strings.Contains(aprTier1.Summary, "jev: safe_readonly") {
		t.Fatalf("expected Tier-1 approval with purpose and jev verdict, got %v", tier1Err)
	}
	discPayload := buildApprovalDiscordPayload(Approval{
		ID:        "apr-disc-1",
		ChannelID: "general",
		ToolName:  aprTier1.ToolName,
		ArgsJSON:  aprTier1.ArgsJSON,
		Summary:   aprTier1.Summary,
		RiskLevel: aprTier1.RiskLevel,
	}, "https://fleet.test/#chat/general")
	discJSON, _ := json.Marshal(discPayload)
	for _, want := range []string{"Allow 30m", "Allow session", "create scratch file", "safe_readonly", "touch test.txt"} {
		if !strings.Contains(string(discJSON), want) {
			t.Fatalf("expected Discord approval payload to include %q, got %s", want, discJSON)
		}
	}

	// 4. jev timeout => fail-closed (approval required even for read-only Tier-0 argv).
	jevMode.Store(2)
	_, timeoutErr := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"argv":["ls"],"mount":"ro","purpose":"list after timeout"}`},
	}, ctxA)
	aprTimeout, isApr := errors.AsType[*approvalRequiredError](timeoutErr)
	if !isApr || !strings.Contains(aprTimeout.Summary, "timeout (fail-closed)") {
		t.Fatalf("expected jev timeout to fail closed with approvalRequiredError, got %v", timeoutErr)
	}

	// 5. Grant "ttl_30m": approves subsequent Tier-1 calls, logs start/call, expires after 30 minutes.
	jevMode.Store(1) // needs_review
	_, needRevErr := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"echo one","mount":"rw","writable":true,"purpose":"run build check"}`},
	}, ctxA)
	aprNeedRev, _ := errors.AsType[*approvalRequiredError](needRevErr)
	aprRow, err := eng.Store().CreateApproval(Approval{
		ChannelID: "general",
		TopicID:   topA.ID,
		ToolName:  aprNeedRev.ToolName,
		ArgsJSON:  aprNeedRev.ArgsJSON,
		Summary:   aprNeedRev.Summary,
		RiskLevel: aprNeedRev.RiskLevel,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DecideApprovalWithScope(aprRow.ID, true, HostExecScopeTTL30m, ""); err != nil {
		t.Fatal(err)
	}
	if g := eng.ActiveTopicHostExecGrant("general", topA.ID); g == nil || g.Mode != HostExecScopeTTL30m || g.Purpose != "run build check" {
		t.Fatalf("expected active ttl_30m grant with purpose, got %+v", g)
	}
	// Covered call executes without approval while within 30m.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"echo two","mount":"rw","writable":true,"purpose":"second check"}`},
	}, ctxA); err != nil {
		t.Fatalf("expected ttl_30m grant to cover second call, got %v", err)
	}
	// Topic B must NOT inherit Topic A's grant.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"echo other","mount":"rw","writable":true,"purpose":"other topic"}`},
	}, ctxB); !errors.As(err, new(*approvalRequiredError)) {
		t.Fatalf("expected Topic B not to inherit Topic A grant, got %v", err)
	}
	// Advance 31 minutes -> grant expires, logs grant_ended, and requires approval again.
	advanceTime(31 * time.Minute)
	if g := eng.ActiveTopicHostExecGrant("general", topA.ID); g != nil {
		t.Fatalf("expected ttl_30m grant expired after 31m, got %+v", g)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"echo three","mount":"rw","writable":true,"purpose":"after expiry"}`},
	}, ctxA); !errors.As(err, new(*approvalRequiredError)) {
		t.Fatalf("expected approval required after ttl_30m expiry, got %v", err)
	}

	// 6. Grant "session": lasts across time until topic closed / revoked / reset.
	aprSess, err := eng.Store().CreateApproval(Approval{
		ChannelID: "general",
		TopicID:   topA.ID,
		ToolName:  "host_exec",
		ArgsJSON:  aprNeedRev.ArgsJSON,
		Summary:   aprNeedRev.Summary,
		RiskLevel: "host_exec",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DecideApprovalWithScope(aprSess.ID, true, HostExecScopeSession, ""); err != nil {
		t.Fatal(err)
	}
	advanceTime(2 * time.Hour)
	if _, err := eng.executeTool(t.Context(), ToolCall{
		Function: ToolCallFunction{Name: "host_exec", Arguments: `{"command":"echo sess","mount":"rw","writable":true,"purpose":"session work"}`},
	}, ctxA); err != nil {
		t.Fatalf("expected session grant to remain active across hours, got %v", err)
	}
	// Closing the topic ends the session grant.
	closedStatus := TopicStatusDone
	if _, err := eng.UpdateChannelTopic(t.Context(), topA.ID, TopicPatch{Status: &closedStatus}); err != nil {
		t.Fatal(err)
	}
	if g := eng.ActiveTopicHostExecGrant("general", topA.ID); g != nil {
		t.Fatalf("expected session grant revoked when topic closed, got %+v", g)
	}

	// Verify audit events were logged for grant_started, grant_call, and grant_ended.
	evTypes := map[string]bool{}
	for _, ev := range deps.events {
		evTypes[ev.Type] = true
	}
	for _, wantEv := range []string{"host_exec.grant_started", "host_exec.grant_call", "host_exec.grant_ended"} {
		if !evTypes[wantEv] {
			t.Fatalf("expected audit event %q in %+v", wantEv, evTypes)
		}
	}
}
