package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

type bwrapMount struct {
	Path  string
	IsDir bool
}

func findBwrapBinary() string {
	if p, err := exec.LookPath("bwrap"); err == nil {
		return p
	}
	for _, cand := range []string{"/usr/bin/bwrap", "/usr/local/bin/bwrap"} {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

func relayConnPair(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	copySide := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}
	go copySide(a, b)
	go copySide(b, a)
	wg.Wait()
	_ = a.Close()
	_ = b.Close()
}

// startUnixTCPBridge listens on a host Unix socket and forwards accepted connections strictly to targetAddr.
func startUnixTCPBridge(sockPath, targetAddr string) (func(), error) {
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(sockPath, 0o600)

	var (
		mu     sync.Mutex
		closed bool
		conns  = make(map[net.Conn]struct{})
		wg     sync.WaitGroup
	)
	wg.Go(func() {
		for {
			uConn, err := ln.Accept()
			if err != nil {
				return
			}
			tConn, dErr := net.DialTimeout("tcp", targetAddr, 5*time.Second)
			if dErr != nil {
				_ = uConn.Close()
				continue
			}
			mu.Lock()
			if closed {
				mu.Unlock()
				_ = uConn.Close()
				_ = tConn.Close()
				return
			}
			conns[uConn] = struct{}{}
			conns[tConn] = struct{}{}
			mu.Unlock()

			wg.Go(func() {
				relayConnPair(uConn, tConn)
				mu.Lock()
				delete(conns, uConn)
				delete(conns, tConn)
				mu.Unlock()
			})
		}
	})

	return func() {
		mu.Lock()
		closed = true
		active := make([]net.Conn, 0, len(conns))
		for c := range conns {
			active = append(active, c)
		}
		mu.Unlock()
		_ = ln.Close()
		for _, c := range active {
			_ = c.Close()
		}
		wg.Wait()
		_ = os.Remove(sockPath)
	}, nil
}

type relayForward struct {
	port     int
	sockPath string
}

func parseSandboxRelayArgs(args []string) ([]relayForward, []string, error) {
	var forwards []relayForward
	i := 0
	for i < len(args) {
		if args[i] == "--" {
			i++
			break
		}
		if args[i] != "--forward" {
			return nil, nil, fmt.Errorf("unexpected sandbox-relay argument %q", args[i])
		}
		if i+1 >= len(args) {
			return nil, nil, errors.New("--forward requires PORT=SOCKPATH")
		}
		portStr, sockPath, ok := strings.Cut(args[i+1], "=")
		if !ok || sockPath == "" {
			return nil, nil, fmt.Errorf("invalid --forward spec %q", args[i+1])
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 || port > 65535 {
			return nil, nil, fmt.Errorf("invalid --forward port %q", portStr)
		}
		forwards = append(forwards, relayForward{port: port, sockPath: sockPath})
		i += 2
	}
	if i >= len(args) {
		return nil, nil, errors.New("sandbox-relay requires a target command after --")
	}
	return forwards, args[i:], nil
}

func startRelayTCPListener(fwd relayForward) (func(), error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", fwd.port))
	if err != nil {
		return nil, err
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, dErr := net.DialTimeout("unix", fwd.sockPath, 5*time.Second)
			if dErr != nil {
				_ = c.Close()
				continue
			}
			wg.Go(func() {
				relayConnPair(c, u)
			})
		}
	})
	return func() {
		_ = ln.Close()
		wg.Wait()
	}, nil
}

// RunSandboxRelay binds localhost forward listeners inside an isolated network namespace,
// relays them over Unix sockets to host proxies, and runs the target command.
func RunSandboxRelay(args []string) int {
	forwards, targetCmd, err := parseSandboxRelayArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "sandbox-relay: %v\n", err)
		return 127
	}
	var closers []func()
	closeAll := func() {
		for _, fn := range slices.Backward(closers) {
			fn()
		}
	}
	for _, fwd := range forwards {
		stopFn, lErr := startRelayTCPListener(fwd)
		if lErr != nil {
			closeAll()
			_, _ = fmt.Fprintf(os.Stderr, "sandbox-relay: listen 127.0.0.1:%d: %v\n", fwd.port, lErr)
			return 127
		}
		closers = append(closers, stopFn)
	}

	cmd := exec.Command(targetCmd[0], targetCmd[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	runErr := cmd.Run()
	closeAll()
	if runErr == nil {
		return 0
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
		return exitErr.ExitCode()
	}
	_, _ = fmt.Fprintf(os.Stderr, "sandbox-relay: %v\n", runErr)
	return 127
}

func collectBwrapDeniedMounts(deniedPaths []string) []bwrapMount {
	seen := make(map[string]struct{}, len(deniedPaths)*2)
	var forms []string
	for _, dp := range deniedPaths {
		forms = appendCanonicalPathForms(forms, seen, dp)
	}
	sort.Slice(forms, func(i, j int) bool {
		if len(forms[i]) != len(forms[j]) {
			return len(forms[i]) < len(forms[j])
		}
		return forms[i] < forms[j]
	})

	var mounts []bwrapMount
	var coveredDirs []string
	for _, p := range forms {
		if isCoveredByDir(p, coveredDirs) {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if fi.IsDir() {
			mounts = append(mounts, bwrapMount{Path: p, IsDir: true})
			coveredDirs = append(coveredDirs, p)
			continue
		}
		mounts = append(mounts, bwrapMount{Path: p, IsDir: false})
	}
	return mounts
}

func isCoveredByDir(candidate string, dirs []string) bool {
	for _, d := range dirs {
		if candidate == d || strings.HasPrefix(candidate, d+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func appendBwrapBaseArgs(args []string, unshareNet bool) []string {
	args = append(args,
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
	)
	if fi, err := os.Stat("/var/tmp"); err == nil && fi.IsDir() {
		args = append(args, "--tmpfs", "/var/tmp")
	}
	args = append(args,
		"--unshare-pid",
		"--unshare-ipc",
		"--unshare-uts",
	)
	if unshareNet {
		args = append(args, "--unshare-net")
	}
	return append(args, "--die-with-parent", "--new-session")
}

func appendBwrapRelayArgs(args []string, relayDir string, forwardSpecs []string, selfExe string, targetCmd []string) []string {
	if len(forwardSpecs) == 0 {
		return append(args, append([]string{"--"}, targetCmd...)...)
	}
	args = append(args, "--bind", relayDir, relayDir)
	if strings.HasPrefix(selfExe, "/tmp/") || strings.HasPrefix(selfExe, "/var/tmp/") {
		args = append(args, "--ro-bind", selfExe, selfExe)
	}
	args = append(args, "--", selfExe, "sandbox-relay")
	for _, spec := range forwardSpecs {
		args = append(args, "--forward", spec)
	}
	args = append(args, "--")
	return append(args, targetCmd...)
}

func appendBwrapDeniedMounts(args []string, mounts []bwrapMount) []string {
	for _, m := range mounts {
		if m.IsDir {
			args = append(args, "--tmpfs", m.Path)
		} else {
			args = append(args, "--ro-bind", "/dev/null", m.Path)
		}
	}
	return args
}

// BuildHostExecBwrapArgs builds bubblewrap arguments for Linux host_exec sandboxing.
func BuildHostExecBwrapArgs(req HostExecRequest, workDir, relayDir string, forwardSpecs []string, selfExe string) ([]string, error) {
	for _, p := range req.WritablePaths {
		if err := validateSBPLPath(p); err != nil {
			return nil, err
		}
	}
	for _, p := range req.DeniedPaths {
		if err := validateSBPLPath(p); err != nil {
			return nil, err
		}
	}
	if req.AllowNetwork && (req.EgressProxyPort <= 0 || req.EgressProxyPort > 65535) {
		return nil, newErr("allow_network requires a valid local egress proxy port", http.StatusBadRequest)
	}

	args := appendBwrapBaseArgs(nil, true)
	writeSeen := make(map[string]struct{}, len(req.WritablePaths)*2)
	var writeForms []string
	for _, wp := range req.WritablePaths {
		writeForms = appendCanonicalPathForms(writeForms, writeSeen, wp)
	}
	for _, wp := range writeForms {
		if _, err := os.Stat(wp); err == nil {
			args = append(args, "--bind", wp, wp)
		}
	}
	args = appendBwrapDeniedMounts(args, collectBwrapDeniedMounts(req.DeniedPaths))
	if workDir != "" {
		args = append(args, "--chdir", workDir)
	}
	var targetCmd []string
	if len(req.Argv) > 0 {
		targetCmd = req.Argv
	} else {
		targetCmd = []string{"/bin/sh", "-c", req.Command}
	}
	return appendBwrapRelayArgs(args, relayDir, forwardSpecs, selfExe, targetCmd), nil
}

// BuildLocalCodeBwrapArgs builds bubblewrap arguments for Linux Code Mode / script execution.
func BuildLocalCodeBwrapArgs(opts LocalExecOpts, relayDir string, forwardSpecs []string, selfExe string, unshareNet bool) ([]string, error) {
	if len(opts.Command) == 0 {
		return nil, newErr("command is required", http.StatusBadRequest)
	}
	args := appendBwrapBaseArgs(nil, unshareNet)
	if strings.TrimSpace(opts.WorkDir) != "" {
		for _, wd := range appendResolvedPathVariants(nil, opts.WorkDir) {
			if _, err := os.Stat(wd); err == nil {
				args = append(args, "--bind", wd, wd)
			}
		}
	}
	var secretCandidates []string
	if strings.TrimSpace(opts.StateRoot) != "" {
		for _, name := range localCodeSecretNames() {
			secretCandidates = appendResolvedPathVariants(secretCandidates, filepath.Join(opts.StateRoot, name))
		}
		for _, sub := range localCodeSecretSubdirs() {
			secretCandidates = appendResolvedPathVariants(secretCandidates, filepath.Join(opts.StateRoot, sub))
		}
	}
	if sock := strings.TrimSpace(opts.FleetRPCSock); sock != "" {
		secretCandidates = appendResolvedPathVariants(secretCandidates, sock)
		secretCandidates = appendResolvedPathVariants(secretCandidates, filepath.Join(filepath.Dir(sock), "assistant.sock"))
	}
	for _, home := range []string{paths.HomeForUser(""), func() string { h, _ := os.UserHomeDir(); return h }()} {
		if h := strings.TrimSpace(home); h != "" && h != "/" {
			secretCandidates = appendResolvedPathVariants(secretCandidates, filepath.Join(h, ".ssh"))
			secretCandidates = appendResolvedPathVariants(secretCandidates, filepath.Join(h, ".gnupg"))
			homeFleet := filepath.Join(h, ".fleet")
			if !isWorkDirInside(opts.WorkDir, homeFleet) {
				secretCandidates = appendResolvedPathVariants(secretCandidates, homeFleet)
			}
		}
	}
	args = appendBwrapDeniedMounts(args, collectBwrapDeniedMounts(secretCandidates))
	if strings.TrimSpace(opts.WorkDir) != "" {
		args = append(args, "--chdir", opts.WorkDir)
	}
	return appendBwrapRelayArgs(args, relayDir, forwardSpecs, selfExe, opts.Command), nil
}

func extractLocalhostProxyPorts(env []string) []int {
	portSet := make(map[int]struct{})
	for _, kv := range env {
		k, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "FLEET_TOOL_BRIDGE_URL", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy":
			u, err := url.Parse(strings.TrimSpace(val))
			if err != nil {
				continue
			}
			host := strings.ToLower(u.Hostname())
			if host != "127.0.0.1" && host != "localhost" {
				continue
			}
			port, pErr := strconv.Atoi(u.Port())
			if pErr == nil && port > 0 && port <= 65535 {
				portSet[port] = struct{}{}
			}
		}
	}
	ports := make([]int, 0, len(portSet))
	for p := range portSet {
		ports = append(ports, p)
	}
	sort.Ints(ports)
	return ports
}

func hasLocalhostHTTPProxy(env []string) bool {
	for _, kv := range env {
		k, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if k != "HTTP_PROXY" && k != "HTTPS_PROXY" && k != "http_proxy" && k != "https_proxy" {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(val))
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if (host == "127.0.0.1" || host == "localhost") && u.Port() != "" {
			return true
		}
	}
	return false
}

func setupBwrapPortForwards(ports []int) (relayDir string, specs []string, cleanup func(), err error) {
	if len(ports) == 0 {
		return "", nil, func() {}, nil
	}
	dir, err := os.MkdirTemp("", "fr-*")
	if err != nil {
		return "", nil, nil, err
	}
	var closers []func()
	cleanupAll := func() {
		for _, fn := range slices.Backward(closers) {
			fn()
		}
		_ = os.RemoveAll(dir)
	}
	for _, port := range ports {
		sockPath := filepath.Join(dir, fmt.Sprintf("p%d.sock", port))
		stopFn, bErr := startUnixTCPBridge(sockPath, fmt.Sprintf("127.0.0.1:%d", port))
		if bErr != nil {
			cleanupAll()
			return "", nil, nil, bErr
		}
		closers = append(closers, stopFn)
		specs = append(specs, fmt.Sprintf("%d=%s", port, sockPath))
	}
	return dir, specs, cleanupAll, nil
}

func (r *LocalHostExecRunner) execHostLinux(ctx context.Context, req HostExecRequest) (HostExecResult, error) {
	bwrapBin := findBwrapBinary()
	if bwrapBin == "" {
		return HostExecResult{}, newErr("Linux bubblewrap (bwrap) binary not found; refusing unsandboxed host_exec", http.StatusServiceUnavailable)
	}
	if (req.Command == "" && len(req.Argv) == 0) || (req.Command != "" && len(req.Argv) > 0) {
		return HostExecResult{}, newErr("exactly one of command or argv is required", http.StatusBadRequest)
	}
	px, err := r.startEgressProxy(req)
	if err != nil {
		return HostExecResult{}, fmt.Errorf("start host_exec egress proxy: %w", err)
	}
	var ports []int
	if px != nil {
		defer func() { _ = px.Close() }()
		req.EgressProxyPort = px.Port()
		ports = []int{px.Port()}
	}
	workDir := strings.TrimSpace(req.WorkDir)
	if workDir == "" {
		workDir, _ = os.UserHomeDir()
	}
	if fi, sErr := os.Stat(workDir); sErr != nil || !fi.IsDir() {
		return HostExecResult{}, newErr(fmt.Sprintf("host_exec working directory %q does not exist", workDir), http.StatusBadRequest)
	}

	relayDir, forwardSpecs, relayCleanup, err := setupBwrapPortForwards(ports)
	if err != nil {
		return HostExecResult{}, fmt.Errorf("setup host_exec sandbox relay: %w", err)
	}
	defer relayCleanup()

	selfExe, _ := os.Executable()
	if len(forwardSpecs) > 0 && selfExe == "" {
		return HostExecResult{}, errors.New("cannot resolve fleet executable for sandbox-relay")
	}
	args, err := BuildHostExecBwrapArgs(req, workDir, relayDir, forwardSpecs, selfExe)
	if err != nil {
		return HostExecResult{}, err
	}

	timeoutSec := min(max(cmp.Or(req.TimeoutSec, DefaultHostExecTimeoutSec), 1), MaxHostExecTimeoutSec)
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bwrapBin, args...)
	cmd.Dir = workDir
	cmd.Stdin = nil
	cmd.Env = buildSanitizedHostEnv()
	if px != nil {
		cmd.Env = appendHostProxyEnv(cmd.Env, px.ProxyURL())
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 500 * time.Millisecond

	stdout := &cappedBuffer{limit: HostExecOutputCapBytes}
	stderr := &cappedBuffer{limit: HostExecOutputCapBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return HostExecResult{}, runErr
		}
	}
	return HostExecResult{
		ExitCode:  exitCode,
		Stdout:    scrubHostProxyToken(stdout.buf.String(), px),
		Stderr:    scrubHostProxyToken(stderr.buf.String(), px),
		Truncated: stdout.truncated || stderr.truncated,
		Sandboxed: true,
	}, nil
}

// Available checks whether the platform sandbox binary (macOS sandbox-exec or Linux bwrap) is present.
func (r *LocalSeatbeltRunner) Available(_ context.Context) error {
	switch runtime.GOOS {
	case "darwin":
		if r.findBinary() == "" {
			return newErr("macOS `sandbox-exec` binary not found at /usr/bin/sandbox-exec", http.StatusServiceUnavailable)
		}
		return nil
	case "linux":
		if findBwrapBinary() == "" {
			return newErr("Linux bubblewrap (`bwrap`) binary not found", http.StatusServiceUnavailable)
		}
		return nil
	default:
		return newErr("native Code Mode sandboxing is only supported on macOS and Linux", http.StatusServiceUnavailable)
	}
}

func (r *LocalSeatbeltRunner) execLocalLinux(ctx context.Context, opts LocalExecOpts) (SandboxRawResult, error) {
	bwrapBin := findBwrapBinary()
	if bwrapBin == "" {
		return SandboxRawResult{}, newErr("Linux bubblewrap (bwrap) binary not found", http.StatusServiceUnavailable)
	}
	if len(opts.Command) == 0 {
		return SandboxRawResult{}, newErr("command is required", http.StatusBadRequest)
	}

	env := buildLocalExecEnv(opts)
	unshareNet := opts.Offline || hasLocalhostHTTPProxy(env)
	var (
		relayDir     string
		forwardSpecs []string
		relayCleanup = func() {}
	)
	if unshareNet {
		ports := extractLocalhostProxyPorts(env)
		var err error
		relayDir, forwardSpecs, relayCleanup, err = setupBwrapPortForwards(ports)
		if err != nil {
			return SandboxRawResult{}, fmt.Errorf("setup code sandbox relay: %w", err)
		}
	}
	defer relayCleanup()

	selfExe, _ := os.Executable()
	if len(forwardSpecs) > 0 && selfExe == "" {
		return SandboxRawResult{}, errors.New("cannot resolve fleet executable for sandbox-relay")
	}
	args, err := BuildLocalCodeBwrapArgs(opts, relayDir, forwardSpecs, selfExe, unshareNet)
	if err != nil {
		return SandboxRawResult{}, err
	}

	cmd := exec.CommandContext(ctx, bwrapBin, args...)
	if opts.WorkDir != "" {
		cmd.Dir = opts.WorkDir
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 500 * time.Millisecond

	stdout := &cappedBuffer{limit: sandboxOutputCapBytes}
	stderr := &cappedBuffer{limit: sandboxOutputCapBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Start()
	if runErr == nil {
		if opts.OnStart != nil && cmd.Process != nil {
			opts.OnStart(cmd.Process.Pid)
		}
		runErr = cmd.Wait()
	}
	exitCode := 0
	if runErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return SandboxRawResult{}, runErr
		}
	}
	return SandboxRawResult{
		ExitCode:  exitCode,
		Stdout:    stdout.buf.String(),
		Stderr:    stderr.buf.String(),
		Truncated: stdout.truncated || stderr.truncated,
	}, nil
}
