package assistant

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func randomScriptTag() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// SandboxBridgeReadyFunc prepares host-side bridge resources once the workspace directory is ready.
type SandboxBridgeReadyFunc func(ctx context.Context, gatewayIP, workDir string) (extraEnv []string, cleanup func(), err error)

// ResolvePythonBinary finds the assistant venv Python binary or falls back to system python3.
func ResolvePythonBinary(stateRoot, configured string) string {
	if clean := expandHomePath(configured); clean != "" {
		if fi, err := os.Stat(clean); err == nil && !fi.IsDir() {
			return clean
		}
	}
	var cands []string
	if stateRoot != "" {
		homeDir := filepath.Dir(stateRoot)
		cands = append(cands,
			filepath.Join(homeDir, ".local", "venv", "bin", "python3"),
			filepath.Join(stateRoot, "venv", "bin", "python3"),
		)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands, filepath.Join(home, ".local", "venv", "bin", "python3"))
	}
	for _, cand := range cands {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	if p, err := exec.LookPath("python3"); err == nil {
		return p
	}
	for _, cand := range []string{"/opt/homebrew/bin/python3", "/usr/local/bin/python3", "/usr/bin/python3"} {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

// ResolveBunBinary finds the bun runtime binary for TypeScript Code Mode.
func ResolveBunBinary(configured string) string {
	if clean := expandHomePath(configured); clean != "" {
		if fi, err := os.Stat(clean); err == nil && !fi.IsDir() {
			return clean
		}
	}
	if p, err := exec.LookPath("bun"); err == nil {
		return p
	}
	var cands []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands, filepath.Join(home, ".bun", "bin", "bun"))
	}
	cands = append(cands, "/opt/homebrew/bin/bun", "/usr/local/bin/bun", "/usr/bin/bun")
	for _, cand := range cands {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

// Exec runs an inline script or shell command inside the assistant workspace.
func (m *SandboxManager) Exec(ctx context.Context, cfg SandboxConfig, channelID string, req SandboxExecRequest) (SandboxExecResult, error) {
	return m.ExecWithBridge(ctx, cfg, channelID, req, nil)
}

// ExecWithBridge runs a script under macOS Seatbelt with an optional loopback tool-bridge setup callback.
func (m *SandboxManager) ExecWithBridge(ctx context.Context, cfg SandboxConfig, channelID string, req SandboxExecRequest, onReady SandboxBridgeReadyFunc) (SandboxExecResult, error) {
	if !cfg.Enabled {
		return SandboxExecResult{}, newErr("sandbox is disabled; enable it in Assistant Settings", http.StatusBadRequest)
	}
	runner, stateRoot, fleetRPCSock := m.getRunnerAndPaths()
	if err := runner.Available(ctx); err != nil {
		return SandboxExecResult{}, err
	}
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")

	var workDir string
	var ephemCleanup func()
	if req.Ephemeral {
		ephemBase := filepath.Join(m.rootDir, ".ephemeral")
		if err := os.MkdirAll(ephemBase, 0o755); err != nil {
			return SandboxExecResult{}, err
		}
		ed, err := os.MkdirTemp(ephemBase, "run-*")
		if err != nil {
			return SandboxExecResult{}, err
		}
		for _, sub := range []string{"in", "out"} {
			_ = os.MkdirAll(filepath.Join(ed, sub), 0o755)
		}
		workDir = ed
		if req.OnStart != nil {
			req.OnStart(0, ed)
		}
		ephemCleanup = func() { _ = os.RemoveAll(ed) }
	} else {
		var err error
		workDir, err = m.WorkDir(channelID)
		if err != nil {
			return SandboxExecResult{}, err
		}
	}
	if ephemCleanup != nil {
		defer ephemCleanup()
	}

	execWorkdir := workDir
	if wd := strings.TrimSpace(req.Workdir); wd != "" {
		cleanWD, wErr := cleanWorkRelPath(wd)
		if wErr != nil {
			return SandboxExecResult{}, wErr
		}
		full, jErr := resolveJailedPath(workDir, cleanWD, "symlink escapes sandbox /work")
		if jErr != nil {
			return SandboxExecResult{}, jErr
		}
		execWorkdir = full
	}

	envVars, proxy, envCleanup, err := prepareLocalExecEnv(ctx, workDir, req, onReady)
	if err != nil {
		return SandboxExecResult{}, err
	}
	if proxy != nil {
		defer func() { _ = proxy.Close() }()
	}
	if envCleanup != nil {
		defer envCleanup()
	}

	cmdArgs, cleanup, err := prepareLocalSandboxCommand(stateRoot, cfg, workDir, req)
	if err != nil {
		return SandboxExecResult{}, err
	}
	if cleanup != nil {
		defer cleanup()
	}

	return m.runLocalCommand(ctx, runner, stateRoot, fleetRPCSock, execWorkdir, workDir, cmdArgs, envVars, cfg, req, proxy)
}

func prepareLocalExecEnv(ctx context.Context, workDir string, req SandboxExecRequest, onReady SandboxBridgeReadyFunc) (envVars []string, proxy *EgressProxy, cleanup func(), err error) {
	envVars = append(envVars, req.ExtraEnv...)
	if !req.Offline {
		proxy, err = StartEgressProxy("127.0.0.1:0", req.AllowedHosts, nil)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("start sandbox egress proxy: %w", err)
		}
		pURL := proxy.ProxyURL()
		envVars = append(envVars,
			"HTTP_PROXY="+pURL, "HTTPS_PROXY="+pURL,
			"http_proxy="+pURL, "https_proxy="+pURL,
			"NO_PROXY=localhost,127.0.0.1", "no_proxy=localhost,127.0.0.1",
		)
	}
	if onReady != nil {
		bridgeEnv, bridgeCleanup, bErr := onReady(ctx, "127.0.0.1", workDir)
		if bErr != nil {
			if proxy != nil {
				_ = proxy.Close()
			}
			return nil, nil, nil, bErr
		}
		envVars = append(envVars, bridgeEnv...)
		cleanup = bridgeCleanup
	}
	return envVars, proxy, cleanup, nil
}

func extractLoopbackPortFromEnv(env []string, key string) int {
	prefix := key + "="
	for _, kv := range env {
		if !strings.HasPrefix(kv, prefix) {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(strings.TrimPrefix(kv, prefix)))
		if err != nil {
			continue
		}
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			continue
		}
		if port, err := strconv.Atoi(u.Port()); err == nil && port > 0 && port <= 65535 {
			return port
		}
	}
	return 0
}

func (m *SandboxManager) runLocalCommand(
	ctx context.Context,
	runner SandboxRunner,
	stateRoot, fleetRPCSock string,
	execWorkdir, workDir string,
	cmdArgs, envVars []string,
	cfg SandboxConfig,
	req SandboxExecRequest,
	proxy *EgressProxy,
) (SandboxExecResult, error) {
	outDir := filepath.Join(workDir, "out")
	before := snapshotDirMtimes(outDir)

	runCtx := ctx
	if !req.ExternalTimeout {
		timeoutSec := req.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = 30
		}
		maxT := cfg.MaxTimeoutSec
		if maxT <= 0 {
			maxT = DefaultSandboxMaxTimeoutSec
		}
		timeoutSec = min(timeoutSec, maxT)
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		defer cancel()
	}

	var proxyPort int
	if proxy != nil {
		proxyPort = proxy.Port()
	}
	var onStart func(pgid int)
	if req.OnStart != nil {
		ephDir := ""
		if req.Ephemeral {
			ephDir = workDir
		}
		onStart = func(pgid int) {
			req.OnStart(pgid, ephDir)
		}
	}
	raw, execErr := runner.ExecLocal(runCtx, LocalExecOpts{
		WorkDir:      execWorkdir,
		Command:      cmdArgs,
		Env:          envVars,
		Offline:      req.Offline,
		Ephemeral:    req.Ephemeral,
		StateRoot:    stateRoot,
		FleetRPCSock: fleetRPCSock,
		BridgePort:   extractLoopbackPortFromEnv(envVars, "FLEET_TOOL_BRIDGE_URL"),
		ProxyPort:    proxyPort,
		OnStart:      onStart,
	})
	if execErr != nil {
		return SandboxExecResult{}, execErr
	}

	var newFiles []string
	if !req.Ephemeral {
		after := snapshotDirMtimes(outDir)
		for rel, mt := range after {
			if prev, ok := before[rel]; !ok || prev != mt {
				newFiles = append(newFiles, "out/"+rel)
			}
		}
		sort.Strings(newFiles)
	}

	res := SandboxExecResult{
		ExitCode:  raw.ExitCode,
		Stdout:    raw.Stdout,
		Stderr:    raw.Stderr,
		Truncated: raw.Truncated,
		NewFiles:  newFiles,
	}
	if proxy != nil {
		res.ContactedHosts = proxy.ContactedHosts()
	}
	return res, nil
}

func prepareLocalSandboxCommand(stateRoot string, cfg SandboxConfig, workDir string, req SandboxExecRequest) (cmdArgs []string, cleanup func(), err error) {
	if script := strings.TrimSpace(req.Script); script != "" {
		lang := strings.ToLower(cmp.Or(strings.TrimSpace(req.Lang), "python"))
		var ext, interp, subcmd string
		switch lang {
		case "python", "python3":
			ext = ".py"
			interp = ResolvePythonBinary(stateRoot, cfg.PythonBin)
			if interp == "" {
				return nil, nil, newErr("python3 binary not found; run `fleet assistant user update` to install the Python environment", http.StatusServiceUnavailable)
			}
		case "sh", "bash":
			ext, interp = ".sh", "/bin/sh"
		case "ts", "typescript", "js", "javascript":
			ext, subcmd = ".ts", "run"
			interp = ResolveBunBinary(cfg.BunBin)
			if interp == "" {
				return nil, nil, newErr("bun binary not found; install bun for TypeScript Code Mode", http.StatusServiceUnavailable)
			}
		default:
			return nil, nil, newErr(fmt.Sprintf("unsupported script lang %q (use python, ts, or sh)", req.Lang), http.StatusBadRequest)
		}
		resolvedWork := workDir
		if rw, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
			resolvedWork = rw
		}
		name := ".fleet_run_" + randomScriptTag() + ext
		hostScript := filepath.Join(resolvedWork, name)
		if wErr := os.WriteFile(hostScript, []byte(req.Script), 0o644); wErr != nil {
			return nil, nil, wErr
		}
		if subcmd != "" {
			return []string{interp, subcmd, hostScript}, func() { _ = os.Remove(hostScript) }, nil
		}
		return []string{interp, hostScript}, func() { _ = os.Remove(hostScript) }, nil
	}
	command := strings.TrimSpace(req.Command)
	if command == "" {
		return nil, nil, newErr("either script or command is required", http.StatusBadRequest)
	}
	return []string{"/bin/sh", "-c", command}, nil, nil
}
