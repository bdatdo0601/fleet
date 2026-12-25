// Package codemode provides the shared Seatbelt/bubblewrap sandbox runner, Secret Shield,
// egress proxy, pausable execution timer, and loopback tool bridge used by both
// internal/toolplane and internal/assistant without circular dependencies.
package codemode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	// DefaultOutputCapBytes limits captured stdout/stderr per execution.
	DefaultOutputCapBytes = 16 * 1024
	// MaxSourceBytes caps inline code_exec source size (64 KiB).
	MaxSourceBytes = 64 * 1024
	// MaxToolCalls caps bridged tool calls per single code_exec run.
	MaxToolCalls = 100
	// DefaultExecTimeout is the default active script execution timeout.
	DefaultExecTimeout = 60 * time.Second
	// MaxExecTimeout is the maximum configurable active execution timeout.
	MaxExecTimeout = 5 * time.Minute
	// MaxWallClock is the absolute wall-clock cap including approval pauses.
	MaxWallClock = 15 * time.Minute
	// MaxParallelCalls caps concurrent bridged calls from one script.
	MaxParallelCalls = 8
)

// Error represents a structured error carrying an HTTP status code.
type Error struct {
	Msg    string
	Status int
}

func (e *Error) Error() string { return e.Msg }

// HTTPStatus returns the HTTP status code associated with this error.
func (e *Error) HTTPStatus() int {
	if e.Status == 0 {
		return http.StatusBadRequest
	}
	return e.Status
}

// LocalExecOpts describes one native Seatbelt/bwrap-confined execution.
type LocalExecOpts struct {
	WorkDir      string
	Command      []string
	Env          []string
	Offline      bool
	Ephemeral    bool
	StateRoot    string
	FleetRPCSock string
	BridgePort   int
	BridgeSocket string
	ProxyPort    int
	OnStart      func(pgid int)
}

// RawResult holds exit code and capped stdout/stderr from local execution.
type RawResult struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Runner executes confined subprocesses on the current host.
type Runner interface {
	Available(ctx context.Context) error
	ExecLocal(ctx context.Context, opts LocalExecOpts) (RawResult, error)
}

// SeatbeltRunner executes scripts using macOS sandbox-exec or Linux bubblewrap.
type SeatbeltRunner struct {
	mu  sync.Mutex
	bin string
}

// NewSeatbeltRunner constructs a native Seatbelt/bwrap execution runner.
func NewSeatbeltRunner() *SeatbeltRunner {
	return &SeatbeltRunner{}
}

// Available verifies sandbox-exec (macOS) or bwrap (Linux) is present.
func (r *SeatbeltRunner) Available(_ context.Context) error {
	if runtime.GOOS == "linux" {
		if findBwrapBinary() == "" {
			return &Error{Msg: "bubblewrap (`bwrap`) binary not found", Status: http.StatusServiceUnavailable}
		}
		return nil
	}
	if r.findBinary() == "" {
		return &Error{Msg: "macOS `sandbox-exec` binary not found", Status: http.StatusServiceUnavailable}
	}
	return nil
}

func (r *SeatbeltRunner) findBinary() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bin != "" {
		return r.bin
	}
	if p, err := exec.LookPath("sandbox-exec"); err == nil {
		r.bin = p
		return p
	}
	if fi, err := os.Stat("/usr/bin/sandbox-exec"); err == nil && !fi.IsDir() {
		r.bin = "/usr/bin/sandbox-exec"
		return r.bin
	}
	return ""
}

func sbQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func appendResolvedPathVariants(dst []string, p string) []string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" || clean == "." {
		return dst
	}
	if !slices.Contains(dst, clean) {
		dst = append(dst, clean)
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" && !slices.Contains(dst, resolved) {
		dst = append(dst, resolved)
	} else if dirResolved, dErr := filepath.EvalSymlinks(filepath.Dir(clean)); dErr == nil && dirResolved != "" {
		joined := filepath.Join(dirResolved, filepath.Base(clean))
		if !slices.Contains(dst, joined) {
			dst = append(dst, joined)
		}
	}
	return dst
}

// BuildSeatbeltProfile generates the SBPL profile for native Code Mode / bundle execution.
func BuildSeatbeltProfile(opts LocalExecOpts) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")
	if opts.Ephemeral {
		appendEphemeralWriteRules(&b, opts.WorkDir)
	}
	appendNetworkRules(&b, opts)
	appendSecretShield(&b, opts)
	return b.String()
}

func appendEphemeralWriteRules(b *strings.Builder, workDir string) {
	b.WriteString("(deny file-write* (with no-report))\n")
	b.WriteString("(allow file-write*\n")
	b.WriteString("  (literal \"/dev/null\")\n")
	b.WriteString("  (literal \"/dev/zero\")\n")
	b.WriteString("  (literal \"/dev/dtracehelper\")\n")
	b.WriteString("  (regex #\"^/dev/tty\")\n")
	b.WriteString("  (regex #\"^/dev/fd/\")\n")
	var writeDirs []string
	for _, base := range []string{workDir, "/tmp", "/private/tmp", "/var/tmp", "/private/var/tmp"} {
		writeDirs = appendResolvedPathVariants(writeDirs, base)
	}
	for _, d := range writeDirs {
		fmt.Fprintf(b, "  (subpath %s)\n", sbQuote(d))
	}
	b.WriteString(")\n")
}

func appendNetworkRules(b *strings.Builder, opts LocalExecOpts) {
	allowLocalhostTCPPort := func(port int) {
		if port > 0 && port <= 65535 {
			fmt.Fprintf(b, "(allow network-outbound (remote tcp %s))\n", sbQuote("localhost:"+strconv.Itoa(port)))
		}
	}

	var sockPaths []string
	if sock := strings.TrimSpace(opts.FleetRPCSock); sock != "" {
		sockPaths = appendResolvedPathVariants(sockPaths, sock)
		sockPaths = appendResolvedPathVariants(sockPaths, filepath.Join(filepath.Dir(sock), "assistant.sock"))
		sockPaths = appendResolvedPathVariants(sockPaths, filepath.Join(filepath.Dir(sock), "toolplane.sock"))
	}
	if runDir := strings.TrimSpace(paths.AssistantRunDir()); runDir != "" {
		sockPaths = appendResolvedPathVariants(sockPaths, paths.AssistantSocketPath(runDir))
		sockPaths = appendResolvedPathVariants(sockPaths, paths.FleetRPCSocketPath(runDir))
		sockPaths = appendResolvedPathVariants(sockPaths, paths.ToolPlaneSocketPath(runDir))
	}
	for _, p := range sockPaths {
		fmt.Fprintf(b, "(deny network-outbound (with no-report) (remote unix-socket (path-literal %s)))\n", sbQuote(p))
	}
	b.WriteString("(deny network-outbound (with no-report) (remote unix-socket (regex #\"/(assistant|fleet-rpc|toolplane)\\.sock$\")))\n")

	switch {
	case opts.Offline:
		b.WriteString("(deny network-outbound (with no-report))\n")
		allowLocalhostTCPPort(opts.BridgePort)
	case opts.ProxyPort > 0 && opts.ProxyPort <= 65535:
		b.WriteString("(deny network-outbound (with no-report))\n")
		allowLocalhostTCPPort(opts.ProxyPort)
		allowLocalhostTCPPort(opts.BridgePort)
	default:
		b.WriteString("(deny network-outbound (with no-report) (remote tcp \"localhost:*\"))\n")
		allowLocalhostTCPPort(opts.BridgePort)
	}
}

var allowedExecEnvKeys = map[string]bool{
	"PATH":             true,
	"LANG":             true,
	"LC_ALL":           true,
	"LC_CTYPE":         true,
	"TERM":             true,
	"TZ":               true,
	"USER":             true,
	"LOGNAME":          true,
	"SSL_CERT_FILE":    true,
	"SSL_CERT_DIR":     true,
	"PYTHONIOENCODING": true,
	"BUN_INSTALL":      true,
}

func buildExecEnv(opts LocalExecOpts) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || !allowedExecEnvKeys[k] {
			continue
		}
		env = append(env, kv)
	}
	if opts.Ephemeral && opts.WorkDir != "" {
		env = append(env, "HOME="+opts.WorkDir)
	} else if opts.StateRoot != "" {
		if homeDir := filepath.Dir(opts.StateRoot); homeDir != "" && homeDir != "." {
			env = append(env, "HOME="+homeDir)
		}
	}
	envDir := os.TempDir()
	if opts.Ephemeral && opts.WorkDir != "" {
		envDir = opts.WorkDir
		env = append(env, "TMPDIR="+opts.WorkDir)
	}
	env = append(env,
		"PYTHONUNBUFFERED=1",
		"PYTHONDONTWRITEBYTECODE=1",
		"MPLCONFIGDIR="+filepath.Join(envDir, ".mplconfig"),
		"BUN_INSTALL_CACHE_DIR="+filepath.Join(envDir, ".bun-cache"),
	)
	return append(env, opts.Env...)
}

type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len() < c.limit {
		avail := c.limit - c.buf.Len()
		if len(p) > avail {
			c.buf.Write(p[:avail])
			c.truncated = true
		} else {
			c.buf.Write(p)
		}
	} else if len(p) > 0 {
		c.truncated = true
	}
	return len(p), nil
}

// ExecLocal executes Command under Seatbelt (macOS) or bubblewrap (Linux) confinement.
func (r *SeatbeltRunner) ExecLocal(ctx context.Context, opts LocalExecOpts) (RawResult, error) {
	if runtime.GOOS == "linux" {
		return r.execLocalLinux(ctx, opts)
	}
	sbBin := r.findBinary()
	if sbBin == "" {
		return RawResult{}, &Error{Msg: "macOS `sandbox-exec` binary not found", Status: http.StatusServiceUnavailable}
	}
	if len(opts.Command) == 0 {
		return RawResult{}, &Error{Msg: "command is required", Status: http.StatusBadRequest}
	}
	profile := BuildSeatbeltProfile(opts)
	args := make([]string, 0, 2+len(opts.Command))
	args = append(args, "-p", profile)
	args = append(args, opts.Command...)

	cmd := exec.CommandContext(ctx, sbBin, args...)
	if opts.WorkDir != "" {
		cmd.Dir = opts.WorkDir
	}
	cmd.Env = buildExecEnv(opts)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 500 * time.Millisecond

	stdout := &cappedBuffer{limit: DefaultOutputCapBytes}
	stderr := &cappedBuffer{limit: DefaultOutputCapBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Start()
	if err == nil {
		if opts.OnStart != nil && cmd.Process != nil {
			opts.OnStart(cmd.Process.Pid)
		}
		err = cmd.Wait()
	}
	exitCode := 0
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return RawResult{}, err
		}
	}
	return RawResult{
		ExitCode:  exitCode,
		Stdout:    stdout.buf.String(),
		Stderr:    stderr.buf.String(),
		Truncated: stdout.truncated || stderr.truncated,
	}, nil
}

// ResolvePythonBinary finds a usable python3 interpreter.
func ResolvePythonBinary(stateRoot, configured string) string {
	for _, cand := range []string{
		strings.TrimSpace(configured),
		func() string {
			if stateRoot == "" {
				return ""
			}
			return filepath.Join(filepath.Dir(stateRoot), ".local", "venv", "bin", "python3")
		}(),
		func() string {
			if stateRoot == "" {
				return ""
			}
			return filepath.Join(stateRoot, "venv", "bin", "python3")
		}(),
	} {
		if cand == "" {
			continue
		}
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

// ResolveBunBinary finds a usable bun runtime binary for TypeScript execution.
func ResolveBunBinary(configured string) string {
	if clean := strings.TrimSpace(configured); clean != "" {
		if fi, err := os.Stat(clean); err == nil && !fi.IsDir() {
			return clean
		}
	}
	if p, err := exec.LookPath("bun"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, ".bun", "bin", "bun")
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	for _, cand := range []string{"/opt/homebrew/bin/bun", "/usr/local/bin/bun", "/usr/bin/bun"} {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

// NormalizeLang canonicalizes a code execution language ("python" or "ts").
func NormalizeLang(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "python", "python3", "py":
		return "python", nil
	case "ts", "typescript", "js", "javascript":
		return "ts", nil
	default:
		return "", &Error{Msg: fmt.Sprintf("unsupported lang %q (use python or ts)", raw), Status: http.StatusBadRequest}
	}
}
