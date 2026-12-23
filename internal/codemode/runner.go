package codemode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ExecRequest describes a single Python or TypeScript Code Mode execution.
type ExecRequest struct {
	Lang        string
	Code        string
	WorkDir     string
	Ephemeral   bool
	Offline     bool
	StateRoot   string
	Timeout     time.Duration
	WallClock   time.Duration
	MaxCalls    int
	Args        map[string]any
	ExtraFiles  map[string][]byte
	ExtraEnv    []string
	PythonBin   string
	BunBin      string
	Dispatcher  Dispatcher
	AllowUnsafe bool
}

// ExecResult summarizes a completed Code Mode execution.
type ExecResult struct {
	ExitCode   int      `json:"exit_code"`
	Stdout     string   `json:"stdout,omitempty"`
	Stderr     string   `json:"stderr,omitempty"`
	HasResult  bool     `json:"has_result,omitempty"`
	Result     any      `json:"result,omitempty"`
	Truncated  bool     `json:"truncated,omitempty"`
	ToolsUsed  []string `json:"tools_used,omitempty"`
	Calls      int      `json:"calls"`
	DurationMs int64    `json:"duration_ms"`
}

func randomTag() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Execute runs Python 3 or Bun TypeScript in a confined sandbox connected to an ephemeral loopback Bridge.
func Execute(ctx context.Context, runner Runner, req ExecRequest) (ExecResult, error) {
	started := time.Now()
	lang, err := NormalizeLang(req.Lang)
	if err != nil {
		return ExecResult{}, err
	}
	if len(req.Code) > MaxSourceBytes {
		return ExecResult{}, &Error{Msg: fmt.Sprintf("code exceeds %d byte limit", MaxSourceBytes), Status: http.StatusBadRequest}
	}
	if strings.TrimSpace(req.Code) == "" {
		return ExecResult{}, &Error{Msg: "code is required", Status: http.StatusBadRequest}
	}
	if runner == nil {
		runner = NewSeatbeltRunner()
	}
	if !req.AllowUnsafe {
		if aErr := runner.Available(ctx); aErr != nil {
			return ExecResult{}, aErr
		}
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultExecTimeout
	}
	timeout = min(timeout, MaxExecTimeout)
	wallClock := req.WallClock
	if wallClock <= 0 {
		wallClock = MaxWallClock
	}

	wallCtx, wallCancel := context.WithTimeout(ctx, wallClock)
	defer wallCancel()
	execCtx, ptimer := NewPausableTimer(wallCtx, timeout)
	defer ptimer.Close()

	var bridge *Bridge
	if req.Dispatcher != nil {
		bridge, err = StartBridge(execCtx, req.Dispatcher, ptimer, req.MaxCalls)
		if err != nil {
			return ExecResult{}, err
		}
		defer bridge.Close()
	}

	workDir, ephem, cleanupWorkDir, err := prepareExecWorkDir(req)
	if err != nil {
		return ExecResult{}, err
	}
	defer cleanupWorkDir()

	tag := randomTag()
	if err := writeExtraFiles(workDir, req.ExtraFiles); err != nil {
		return ExecResult{}, err
	}

	resPath := filepath.Join(workDir, ".fleet_res_"+tag+".json")
	defer func() { _ = os.Remove(resPath) }()
	env, cleanupArgs := prepareBridgeAndArgsEnv(workDir, tag, resPath, req, bridge)
	defer cleanupArgs()

	cmd, extraEnv, cleanup, err := prepareScriptCommand(workDir, tag, lang, req)
	if err != nil {
		return ExecResult{}, err
	}
	defer cleanup()
	env = append(env, extraEnv...)

	opts := LocalExecOpts{
		WorkDir:   workDir,
		Command:   cmd,
		Env:       env,
		Offline:   req.Offline,
		Ephemeral: ephem,
		StateRoot: req.StateRoot,
	}
	if bridge != nil {
		opts.BridgePort = bridge.Port()
		opts.BridgeSocket = bridge.SocketPath()
	}

	raw, err := runner.ExecLocal(execCtx, opts)
	if err != nil {
		return ExecResult{}, err
	}
	out := ExecResult{
		ExitCode:   raw.ExitCode,
		Stdout:     raw.Stdout,
		Stderr:     raw.Stderr,
		Truncated:  raw.Truncated,
		DurationMs: time.Since(started).Milliseconds(),
	}
	if bridge != nil {
		out.ToolsUsed, out.Calls = bridge.Snapshot()
	}
	if data, rErr := os.ReadFile(resPath); rErr == nil && len(data) > 0 {
		var parsed any
		if json.Unmarshal(data, &parsed) == nil {
			out.HasResult = true
			out.Result = parsed
		}
	}
	return out, nil
}

func prepareExecWorkDir(req ExecRequest) (string, bool, func(), error) {
	workDir := strings.TrimSpace(req.WorkDir)
	ephem := req.Ephemeral || workDir == ""
	cleanup := func() {}
	if workDir == "" {
		ed, mErr := os.MkdirTemp("", "fleet-cm-*")
		if mErr != nil {
			return "", false, cleanup, mErr
		}
		workDir = ed
		cleanup = func() { _ = os.RemoveAll(ed) }
	}
	if realDir, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		workDir = realDir
	}
	return workDir, ephem, cleanup, nil
}

func prepareBridgeAndArgsEnv(workDir, tag, resPath string, req ExecRequest, bridge *Bridge) ([]string, func()) {
	env := append([]string{"FLEET_CODE_RESULT_PATH=" + resPath}, req.ExtraEnv...)
	if bridge != nil {
		env = append(env,
			"FLEET_TOOL_BRIDGE_URL="+bridge.URL(),
			"FLEET_TOOL_BRIDGE_TOKEN="+bridge.Token(),
		)
		if sock := bridge.SocketPath(); sock != "" {
			env = append(env, "FLEET_TOOL_BRIDGE_SOCKET="+sock)
		}
	}
	if req.Args == nil {
		return env, func() {}
	}
	argsPath := filepath.Join(workDir, ".fleet_args_"+tag+".json")
	if b, mErr := json.Marshal(req.Args); mErr == nil {
		_ = os.WriteFile(argsPath, b, 0o644)
		env = append(env, "FLEET_CUSTOM_TOOL_ARGS_PATH="+argsPath)
	}
	return env, func() { _ = os.Remove(argsPath) }
}

func writeExtraFiles(workDir string, files map[string][]byte) error {
	for rel, data := range files {
		clean := filepath.Clean(filepath.FromSlash(rel))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean) {
			return &Error{Msg: fmt.Sprintf("unsafe extra file path %q", rel), Status: http.StatusBadRequest}
		}
		dest := filepath.Join(workDir, clean)
		if mErr := os.MkdirAll(filepath.Dir(dest), 0o755); mErr != nil {
			return mErr
		}
		if wErr := os.WriteFile(dest, data, 0o644); wErr != nil {
			return wErr
		}
	}
	return nil
}

func prepareScriptCommand(workDir, tag, lang string, req ExecRequest) ([]string, []string, func(), error) {
	if lang == "ts" {
		bunBin := ResolveBunBinary(req.BunBin)
		if bunBin == "" {
			return nil, nil, func() {}, &Error{Msg: "bun runtime not found for TypeScript Code Mode", Status: http.StatusServiceUnavailable}
		}
		shimName := ".fleet_shim_" + tag + ".ts"
		shimPath := filepath.Join(workDir, shimName)
		entryPath := filepath.Join(workDir, ".fleet_entry_"+tag+".ts")
		cleanup := func() { _ = os.Remove(shimPath); _ = os.Remove(entryPath) }
		if wErr := os.WriteFile(shimPath, []byte(tsShimSource), 0o644); wErr != nil {
			return nil, nil, cleanup, wErr
		}
		if wErr := os.WriteFile(entryPath, []byte(buildTSWrapper("./"+shimName, req.Code)), 0o644); wErr != nil {
			return nil, nil, cleanup, wErr
		}
		return []string{bunBin, "run", entryPath}, nil, cleanup, nil
	}
	pyBin := ResolvePythonBinary(req.StateRoot, req.PythonBin)
	if pyBin == "" {
		return nil, nil, func() {}, &Error{Msg: "python3 runtime not found for Python Code Mode", Status: http.StatusServiceUnavailable}
	}
	shimPath := filepath.Join(workDir, ".fleet_shim_"+tag+".py")
	userPath := filepath.Join(workDir, ".fleet_user_"+tag+".py")
	cleanup := func() { _ = os.Remove(shimPath); _ = os.Remove(userPath) }
	if wErr := os.WriteFile(shimPath, []byte(pythonShimSource), 0o644); wErr != nil {
		return nil, nil, cleanup, wErr
	}
	if wErr := os.WriteFile(userPath, []byte(req.Code), 0o644); wErr != nil {
		return nil, nil, cleanup, wErr
	}
	return []string{pyBin, shimPath}, []string{"FLEET_USER_SCRIPT_PATH=" + userPath}, cleanup, nil
}

func buildTSWrapper(shimImport, userCode string) string {
	var imports, body []string
	inHeader := true
	for line := range strings.SplitSeq(strings.ReplaceAll(userCode, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if inHeader && (trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "import ")) {
			if strings.HasPrefix(trimmed, "import ") {
				imports = append(imports, line)
				continue
			}
		} else {
			inHeader = false
		}
		body = append(body, line)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "import { ToolError, tools, skills, ctxFetch as fetch, fleet, vault, memory, events, op, policy, grant, host, sandbox, ui, timer, util, custom, mcp, ARGS, __writeResult } from %q;\n", shimImport)
	for _, imp := range imports {
		b.WriteString(imp)
		b.WriteByte('\n')
	}
	b.WriteString("const __main = async (): Promise<unknown> => {\n")
	b.WriteString(strings.Join(body, "\n"))
	b.WriteString("\n};\n")
	b.WriteString("try {\n  const __res = await __main();\n  await __writeResult(__res);\n} catch (err) {\n  console.error(err instanceof Error ? (err.stack || err.message) : String(err));\n  process.exit(1);\n}\n")
	return b.String()
}
