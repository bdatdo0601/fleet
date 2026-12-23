package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type localProcessSandboxRunner struct {
	*mockSandboxRunner
}

func newLocalProcessSandboxRunner() *localProcessSandboxRunner {
	return &localProcessSandboxRunner{
		mockSandboxRunner: newMockSandboxRunner(),
	}
}

func (r *localProcessSandboxRunner) ExecLocal(ctx context.Context, opts LocalExecOpts) (SandboxRawResult, error) {
	r.mu.Lock()
	r.execCalls = append(r.execCalls, opts)
	r.mu.Unlock()

	args := opts.Command
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = opts.WorkDir
	env := append([]string{}, os.Environ()...)
	env = append(env, opts.Env...)
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return SandboxRawResult{}, err
		}
	}
	return SandboxRawResult{
		ExitCode: exitCode,
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
	}, nil
}

func setupCodeModeTestEngine(t *testing.T, autoApprove bool) (*Engine, *localProcessSandboxRunner, string) {
	t.Helper()
	tmp := t.TempDir()
	vaultDir := filepath.Join(tmp, "vault")
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), vaultDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	runner := newLocalProcessSandboxRunner()
	eng.SetSandboxRunner(runner)

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.AutoApprove = autoApprove
	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	return eng, runner, vaultDir
}

func TestCodeBridgeAuthGuard(t *testing.T) {
	t.Parallel()
	eng, _, _ := setupCodeModeTestEngine(t, true)
	timerCtx, pt := newPausableTimer(t.Context(), 5*time.Second)
	defer pt.Close()
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	bridge, err := startCodeToolBridge(timerCtx, eng, "127.0.0.1", pt, tctx)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()

	req, _ := http.NewRequest(http.MethodPost, bridge.URL()+"/v1/call", strings.NewReader(`{"tool":"config.get","args":{}}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	reqWrong, _ := http.NewRequest(http.MethodPost, bridge.URL()+"/v1/call", strings.NewReader(`{"tool":"config.get","args":{}}`))
	reqWrong.Header.Set("Content-Type", "application/json")
	reqWrong.Header.Set("Authorization", "Bearer wrong-token")
	respWrong, err := http.DefaultClient.Do(reqWrong)
	if err != nil {
		t.Fatal(err)
	}
	_ = respWrong.Body.Close()
	if respWrong.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", respWrong.StatusCode)
	}
}

func TestCodeModePythonExecutionMCPActivationAndGuards(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available in PATH")
	}
	eng, _, _ := setupCodeModeTestEngine(t, true)
	var mcpCalls atomic.Int32
	srv := newMockHTTPMCPServer(t, "ping", `{"pong":true}`, &mcpCalls)
	defer srv.Close()

	cfg := eng.Config()
	cfg.MCPServers = []MCPServerConfig{{
		Name:      "ondemand_echo",
		Transport: "http",
		URL:       srv.URL,
		Enabled:   true,
		LoadMode:  MCPLoadModeOnDemand,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	var widgets []WidgetPayload
	var steps []ToolStep
	var stepsMu sync.Mutex
	var toolsDirty atomic.Bool
	tctx := &toolExecContext{
		ChannelID:  "general",
		Source:     "chat",
		Model:      DefaultChatModel,
		Round:      1,
		Config:     eng.Config(),
		BypassHITL: true,
		Widgets:    &widgets,
		Steps:      &steps,
		StepsMu:    &stepsMu,
		Published:  &publishedPathTracker{},
		ToolsDirty: &toolsDirty,
	}

	script := `
cfg_info = config.get()
mcp_admin.activate(name="ondemand_echo")
ping_res = mcp.ondemand_echo.ping()
par = tools.parallel(
    ("vault_write", {"path": "_agent/notes/a.md", "content": "alpha"}),
    ("vault_write", {"path": "_agent/notes/b.md", "content": "beta"}),
)
ui.render_card(kind="key_value", title="Summary", data={"status": "ok"})

errors_seen = {}
for bad_name in ("code_exec", "sandbox_exec", "sandbox_reset"):
    try:
        tools.call(bad_name, {})
    except ToolError as exc:
        errors_seen[bad_name] = exc.code

print("done-from-py")
{"has_models": "models" in cfg_info.get("config", {}), "ping": ping_res, "par_len": len(par), "errors": errors_seen}
`
	argsJSON, _ := json.Marshal(map[string]any{"code": script, "lang": "python"})
	rawOut, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "cm-py-1",
		Type:     "function",
		Function: ToolCallFunction{Name: "code_exec", Arguments: string(argsJSON)},
	}, tctx)
	if err != nil {
		t.Fatalf("code_exec python failed: %v", err)
	}

	var out struct {
		ExitCode  int            `json:"exit_code"`
		Stdout    string         `json:"stdout"`
		Stderr    string         `json:"stderr"`
		ToolsUsed []string       `json:"tools_used"`
		ToolCalls int            `json:"tool_calls"`
		Result    map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(rawOut), &out); err != nil {
		t.Fatalf("decode code_exec output failed: %v (%s)", err, rawOut)
	}
	if out.ExitCode != 0 {
		t.Fatalf("expected exit_code 0, got %d stderr=%s", out.ExitCode, out.Stderr)
	}
	if !strings.Contains(out.Stdout, "done-from-py") {
		t.Fatalf("expected stdout done-from-py, got %q", out.Stdout)
	}
	if out.Result["has_models"] != true || out.Result["par_len"] != float64(2) {
		t.Fatalf("unexpected python result: %+v", out.Result)
	}
	errMap, _ := out.Result["errors"].(map[string]any)
	if errMap["code_exec"] != "forbidden_tool" || errMap["sandbox_reset"] != "direct_only_tool" {
		t.Fatalf("expected guard errors, got %+v", errMap)
	}
	if !slices.Contains(out.ToolsUsed, "mcp__ondemand_echo__ping") || !slices.Contains(out.ToolsUsed, "assistant_config_get") {
		t.Fatalf("unexpected tools_used: %v", out.ToolsUsed)
	}
	if len(steps) < 5 {
		t.Fatalf("expected bridged ToolSteps recorded, got %d", len(steps))
	}
	hasCard := false
	hasRunWidget := false
	for _, w := range widgets {
		if w.Kind == "key_value" {
			hasCard = true
		}
		if w.Kind == "sandbox_run" {
			hasRunWidget = true
		}
	}
	if !hasCard || !hasRunWidget {
		t.Fatalf("expected both key_value and sandbox_run widgets, got %+v", widgets)
	}

	// Verify run.tool SSE events were emitted for bridged calls with inner=true.
	startEv := waitForAssistantEvent(t, sub, 2*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "run.tool" {
			return false
		}
		m, _ := ev.Data.(map[string]any)
		return m["state"] == "start"
	})
	if startData, _ := startEv.Data.(map[string]any); startData["inner"] != true {
		t.Fatalf("expected bridged run.tool(start) inner=true, got %+v", startEv.Data)
	}
	doneEv := waitForAssistantEvent(t, sub, 2*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "run.tool" {
			return false
		}
		m, _ := ev.Data.(map[string]any)
		return m["state"] == "done"
	})
	if doneData, _ := doneEv.Data.(map[string]any); doneData["inner"] != true {
		t.Fatalf("expected bridged run.tool(done) inner=true, got %+v", doneEv.Data)
	}
	for _, st := range steps {
		if !st.Inner {
			t.Fatalf("expected bridged ToolStep %q to have Inner=true", st.Name)
		}
	}

	// Nested code_exec calls (> 50) must NOT hit a call limit, while still recording observability counters & logs.
	var logBuf bytes.Buffer
	prevLogger := eng.logger
	eng.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	defer func() { eng.logger = prevLogger }()

	stepsBefore := len(steps)
	manyCallsScript := `
count = 0
for i in range(55):
    res = config.get()
    if "config" in res:
        count += 1
{"count": count}
`
	manyCallsArgs, _ := json.Marshal(map[string]any{"code": manyCallsScript, "lang": "python"})
	manyCallsRaw, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "cm-py-many",
		Type:     "function",
		Function: ToolCallFunction{Name: "code_exec", Arguments: string(manyCallsArgs)},
	}, tctx)
	if err != nil {
		t.Fatalf("many-calls code_exec failed: %v", err)
	}
	var manyOut struct {
		ExitCode  int            `json:"exit_code"`
		ToolCalls int            `json:"tool_calls"`
		Result    map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(manyCallsRaw), &manyOut); err != nil {
		t.Fatalf("decode many-calls output failed: %v (%s)", err, manyCallsRaw)
	}
	if manyOut.ExitCode != 0 || manyOut.Result["count"] != float64(55) || manyOut.ToolCalls != 55 {
		t.Fatalf("expected 55 nested calls to succeed and be tracked, got %+v raw=%s", manyOut, manyCallsRaw)
	}
	if len(steps)-stepsBefore != 55 {
		t.Fatalf("expected 55 inner ToolSteps appended, got %d", len(steps)-stepsBefore)
	}
	logOut := logBuf.String()
	if !strings.Contains(logOut, `"code_exec completed with bridged tool calls"`) || !strings.Contains(logOut, `"inner_tool_calls":55`) {
		t.Fatalf("expected observability summary log with inner_tool_calls=55, got %s", logOut)
	}
	if !strings.Contains(logOut, `"code_exec bridged tool call"`) {
		t.Fatalf("expected per-call debug observability log, got %s", logOut)
	}

	stopSummary := buildMaxToolRoundsStopContent(1000, []ToolStep{
		{CallID: "top_1", Name: "code_exec", Status: "ok", Round: 1},
		{CallID: "in_1", Name: "config.get", Status: "ok", Round: 1, Inner: true},
		{CallID: "in_2", Name: "config.get", Status: "ok", Round: 1, Inner: true},
		{CallID: "top_2", Name: "vault_read", Status: "ok", Round: 2},
	}, nil)
	if !strings.Contains(stopSummary, "Stopped after reaching max tool rounds (1000; 2 tool call(s) executed; 2 inner code call(s)).") {
		t.Fatalf("unexpected stop summary excluding inner calls from top-level count: %s", stopSummary)
	}
	if strings.Contains(stopSummary, "config.get") {
		t.Fatalf("expected Last tool calls in stop summary to exclude inner calls, got: %s", stopSummary)
	}
}

func TestCodeModeLiveBlockingApprovals(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available in PATH")
	}

	t.Run("approve_in_place_without_inbox_enqueue", func(t *testing.T) {
		t.Parallel()
		eng, _, _ := setupCodeModeTestEngine(t, false)
		sub := eng.Subscribe()
		defer eng.Unsubscribe(sub)

		var widgets []WidgetPayload
		tctx := &toolExecContext{
			ChannelID: "general",
			Source:    "chat",
			Config:    eng.Config(),
			Widgets:   &widgets,
			Published: &publishedPathTracker{},
		}

		script := `
vault.write(path="Projects/LiveApproved.md", content="# Approved In Place")
doc = vault.read(path="Projects/LiveApproved.md")
{"content": doc.get("content", "")}
`
		argsJSON, _ := json.Marshal(map[string]any{"code": script, "lang": "python"})

		doneCh := make(chan string, 1)
		errCh := make(chan error, 1)
		go func() {
			out, err := eng.executeTool(t.Context(), ToolCall{
				ID:       "cm-apr-ok",
				Type:     "function",
				Function: ToolCallFunction{Name: "code_exec", Arguments: string(argsJSON)},
			}, tctx)
			if err != nil {
				errCh <- err
				return
			}
			doneCh <- out
		}()

		ev := waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
			return ev.Type == "approval"
		})
		apr, ok := ev.Data.(Approval)
		if !ok || apr.ID == "" {
			t.Fatalf("expected Approval payload, got %#v", ev.Data)
		}
		waitForAssistantEvent(t, sub, 2*time.Second, func(ev StreamEvent) bool {
			if ev.Type != "run.updated" {
				return false
			}
			r, ok := ev.Data.(ActiveRun)
			return ok && r.Phase == "approval" && r.ApprovalID == apr.ID
		})

		if _, err := eng.DecideApproval(apr.ID, true, "ok"); err != nil {
			t.Fatalf("DecideApproval failed: %v", err)
		}

		select {
		case err := <-errCh:
			t.Fatalf("code_exec failed after approval: %v", err)
		case out := <-doneCh:
			if !strings.Contains(out, "# Approved In Place") {
				t.Fatalf("expected approved write readback in output, got %s", out)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for approved code_exec to finish")
		}

		// Confirm DecideApprovalWithScope woke the waiter directly without enqueuing an approval inbox item.
		pending := eng.store.CountQueuedInbox("general")
		if pending != 0 {
			t.Fatalf("expected 0 pending inbox items after in-place live approval, got %d", pending)
		}
	})

	t.Run("deny_in_place", func(t *testing.T) {
		t.Parallel()
		eng, _, _ := setupCodeModeTestEngine(t, false)
		sub := eng.Subscribe()
		defer eng.Unsubscribe(sub)

		tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Published: &publishedPathTracker{}}
		script := `
try:
    vault.write(path="Projects/Denied.md", content="nope")
    res = {"status": "unexpected_ok"}
except ToolError as exc:
    res = {"status": "caught", "code": exc.code}
res
`
		argsJSON, _ := json.Marshal(map[string]any{"code": script, "lang": "python"})
		doneCh := make(chan string, 1)
		errCh := make(chan error, 1)
		go func() {
			out, err := eng.executeTool(t.Context(), ToolCall{
				ID:       "cm-apr-deny",
				Type:     "function",
				Function: ToolCallFunction{Name: "code_exec", Arguments: string(argsJSON)},
			}, tctx)
			if err != nil {
				errCh <- err
				return
			}
			doneCh <- out
		}()

		ev := waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
			return ev.Type == "approval"
		})
		apr := ev.Data.(Approval)
		if _, err := eng.DecideApproval(apr.ID, false, "not now"); err != nil {
			t.Fatalf("DecideApproval deny failed: %v", err)
		}

		select {
		case err := <-errCh:
			t.Fatalf("code_exec failed on deny: %v", err)
		case out := <-doneCh:
			if !strings.Contains(out, `"code":"approval_denied"`) {
				t.Fatalf("expected approval_denied in output, got %s", out)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for denied code_exec")
		}
	})

	t.Run("timeout_and_pausable_timer", func(t *testing.T) {
		t.Parallel()
		eng, _, _ := setupCodeModeTestEngine(t, false)
		eng.codeApprovalTimeoutOverride = 200 * time.Millisecond
		sub := eng.Subscribe()
		defer eng.Unsubscribe(sub)

		tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Published: &publishedPathTracker{}}
		script := `
try:
    vault.write(path="Projects/Timeout.md", content="x")
    res = {"code": "unexpected_ok"}
except ToolError as exc:
    res = {"code": exc.code, "apr_id": exc.approval_id}
res
`
		argsJSON, _ := json.Marshal(map[string]any{"code": script, "lang": "python"})
		rawOut, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "cm-apr-timeout",
			Type:     "function",
			Function: ToolCallFunction{Name: "code_exec", Arguments: string(argsJSON)},
		}, tctx)
		if err != nil {
			t.Fatalf("timeout code_exec failed: %v", err)
		}
		if !strings.Contains(rawOut, `"code":"approval_timeout"`) {
			t.Fatalf("expected approval_timeout, got %s", rawOut)
		}

		// Approval row should be denied and late DecideApproval must fail with conflict.
		ev := waitForAssistantEvent(t, sub, 2*time.Second, func(ev StreamEvent) bool {
			return ev.Type == "approval_decided"
		})
		decApr := ev.Data.(Approval)
		if decApr.Status != "denied" {
			t.Fatalf("expected timed-out approval status=denied, got %q", decApr.Status)
		}
		if _, err := eng.DecideApproval(decApr.ID, true, "too late"); err == nil {
			t.Fatal("expected late DecideApproval after timeout to fail")
		}

		// Verify pausableTimer pauses during approval wait (200ms budget survives 350ms pause).
		ptCtx, pt := newPausableTimer(t.Context(), 200*time.Millisecond)
		defer pt.Close()
		time.Sleep(50 * time.Millisecond)
		pt.Pause()
		time.Sleep(350 * time.Millisecond)
		if ptCtx.Err() != nil {
			t.Fatalf("expected pausableTimer not to fire while paused, got %v", ptCtx.Err())
		}
		pt.Resume()
		if ptCtx.Err() != nil {
			t.Fatalf("expected remaining ~150ms after resume, got %v", ptCtx.Err())
		}
		time.Sleep(220 * time.Millisecond)
		if ptCtx.Err() == nil {
			t.Fatal("expected pausableTimer to expire after resume")
		}
	})

	t.Run("context_cancellation_unblocks_approval", func(t *testing.T) {
		t.Parallel()
		eng, _, _ := setupCodeModeTestEngine(t, false)
		sub := eng.Subscribe()
		defer eng.Unsubscribe(sub)

		tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Published: &publishedPathTracker{}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		argsJSON, _ := json.Marshal(map[string]any{
			"code": `vault.write(path="Projects/Cancel.md", content="x")`,
			"lang": "python",
		})
		errCh := make(chan error, 1)
		go func() {
			_, err := eng.executeTool(ctx, ToolCall{
				ID:       "cm-apr-cancel",
				Type:     "function",
				Function: ToolCallFunction{Name: "code_exec", Arguments: string(argsJSON)},
			}, tctx)
			errCh <- err
		}()

		ev := waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
			return ev.Type == "approval"
		})
		apr := ev.Data.(Approval)
		cancel()

		select {
		case err := <-errCh:
			if err == nil {
				t.Fatal("expected error on context cancellation")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for cancelled code_exec")
		}

		stored, gErr := eng.store.GetApproval(apr.ID)
		if gErr != nil || stored.Status != "denied" {
			t.Fatalf("expected cancelled approval marked denied, got %+v (err=%v)", stored, gErr)
		}
	})
}

func TestCodeBridgeWaitForLiveApprovalAutoApprovePrecedence(t *testing.T) {
	t.Parallel()
	eng, _, _ := setupCodeModeTestEngine(t, false)
	cfg := eng.Config()
	cfg.AutoApprove = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	localCtx := &toolExecContext{
		ChannelID:     "general",
		Source:        "chat",
		TriggerSource: "web",
		Config:        DefaultConfig(), // stale context before live AutoApprove=true
		BypassHITL:    false,
		Published:     &publishedPathTracker{},
	}
	bridge := &codeToolBridge{eng: eng, tctx: localCtx}

	resStr, bErr := bridge.waitForLiveApproval(t.Context(), &approvalRequiredError{
		ToolName:  "vault_write",
		Summary:   "Write Projects/CodeAutoPrecedence.md",
		RiskLevel: "vault_write",
		ArgsJSON:  `{"path":"Projects/CodeAutoPrecedence.md","content":"# Bridged Auto"}`,
	}, localCtx, "cc-auto-1")
	if bErr != nil {
		t.Fatalf("expected bridged auto-approve precedence to succeed without HITL, got %v", bErr)
	}
	if !strings.Contains(resStr, "saved") {
		t.Fatalf("expected saved result from auto-approved bridged write, got %s", resStr)
	}
	if pend, err := eng.Store().ListApprovals("pending", 10); err != nil || len(pend) != 0 {
		t.Fatalf("expected 0 pending approvals for auto-approved bridged call, got %+v (%v)", pend, err)
	}
	select {
	case ev := <-sub:
		if ev.Type == "approval" {
			t.Fatalf("unexpected HITL event emitted under auto-approve precedence: %+v", ev)
		}
		if ev.Type == "run.updated" {
			if r, ok := ev.Data.(ActiveRun); ok && r.Phase == "approval" {
				t.Fatalf("unexpected HITL approval run.updated emitted under auto-approve precedence: %+v", ev)
			}
		}
	default:
	}

	// Mandatory host_write inside waitForLiveApproval must still surface HITL even when AutoApprove=true.
	if eng.canAutoApprovePendingChallenge(eng.Config(), &approvalRequiredError{
		ToolName:  "host_write_file",
		RiskLevel: "host_write",
		ArgsJSON:  `{"mount":"work","path":"x.txt","content":"1"}`,
	}, true, "web") {
		t.Fatal("expected host_write inside code_bridge not to auto-approve")
	}
}
