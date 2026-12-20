package assistant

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

const sandboxOutputCapBytes = 16 * 1024

// LocalExecOpts describes one native Seatbelt-confined command execution inside the assistant user space.
type LocalExecOpts struct {
	WorkDir      string
	Command      []string
	Env          []string
	Offline      bool
	Ephemeral    bool
	StateRoot    string
	FleetRPCSock string
	BridgePort   int
	ProxyPort    int
	OnStart      func(pgid int)
}

// SandboxRawResult holds exit code and capped stdout/stderr from local execution.
type SandboxRawResult struct {
	ExitCode  int
	Stdout    string
	Stderr    string
	Truncated bool
}

// SandboxExecRequest describes an assistant-requested script or shell execution.
type SandboxExecRequest struct {
	Script          string
	Command         string
	Lang            string
	Workdir         string
	TimeoutSec      int
	Internet        bool
	Offline         bool
	Ephemeral       bool
	AllowedHosts    []string
	Reason          string
	ExtraEnv        []string
	ExternalTimeout bool
	OnStart         func(pgid int, ephemeralDir string)
}

// SandboxExecResult reports execution output, new files under /work/out, and contacted hosts.
type SandboxExecResult struct {
	ExitCode       int      `json:"exit_code"`
	Stdout         string   `json:"stdout"`
	Stderr         string   `json:"stderr"`
	Truncated      bool     `json:"truncated,omitempty"`
	NewFiles       []string `json:"new_files,omitempty"`
	ContactedHosts []string `json:"contacted_hosts,omitempty"`
}

// SandboxFileInfo describes one file inside /work.
type SandboxFileInfo struct {
	Path        string `json:"path"`
	SizeBytes   int64  `json:"size_bytes"`
	IsDir       bool   `json:"is_dir,omitempty"`
	MimeType    string `json:"mime_type,omitempty"`
	ModifiedAt  string `json:"modified_at,omitempty"`
	TopicID     string `json:"topic_id,omitempty"`
	TopicSlug   string `json:"topic_slug,omitempty"`
	TopicTitle  string `json:"topic_title,omitempty"`
	TopicStatus string `json:"topic_status,omitempty"`
	Source      string `json:"source,omitempty"`
	Label       string `json:"label,omitempty"`
}

// SandboxCleanupStats reports deleted files, freed bytes, and removed directories from sandbox cleanup.
type SandboxCleanupStats struct {
	RemovedFiles    int   `json:"removed_files"`
	RemovedBytes    int64 `json:"removed_bytes"`
	RemovedDirs     int   `json:"removed_dirs"`
	ChannelsScanned int   `json:"channels_scanned,omitempty"`
}

// SandboxRunner abstracts Seatbelt command execution so SandboxManager is unit-testable without sandbox-exec.
type SandboxRunner interface {
	Available(ctx context.Context) error
	ExecLocal(ctx context.Context, opts LocalExecOpts) (SandboxRawResult, error)
}

// LocalSeatbeltRunner runs Code Mode and sandbox scripts natively under the assistant user via macOS sandbox-exec.
type LocalSeatbeltRunner struct {
	mu  sync.Mutex
	bin string
}

// NewLocalSeatbeltRunner constructs a native Seatbelt execution runner.
func NewLocalSeatbeltRunner() *LocalSeatbeltRunner {
	return &LocalSeatbeltRunner{}
}

func (r *LocalSeatbeltRunner) findBinary() string {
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

// BuildLocalCodeSeatbeltProfile generates the SBPL profile for native Code Mode / script runs.
func BuildLocalCodeSeatbeltProfile(opts LocalExecOpts) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")

	if opts.Ephemeral {
		appendLocalCodeEphemeralWriteRules(&b, opts.WorkDir)
	}
	appendLocalCodeNetworkRules(&b, opts)
	appendLocalCodeSecretShield(&b, opts)

	return b.String()
}

func appendLocalCodeEphemeralWriteRules(b *strings.Builder, workDir string) {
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

func appendLocalCodeNetworkRules(b *strings.Builder, opts LocalExecOpts) {
	allowLocalhostTCPPort := func(port int) {
		if port > 0 && port <= 65535 {
			fmt.Fprintf(b, "(allow network-outbound (remote tcp %s))\n", sbQuote("localhost:"+strconv.Itoa(port)))
		}
	}

	var sockPaths []string
	if sock := strings.TrimSpace(opts.FleetRPCSock); sock != "" {
		sockPaths = appendResolvedPathVariants(sockPaths, sock)
		sockPaths = appendResolvedPathVariants(sockPaths, filepath.Join(filepath.Dir(sock), "assistant.sock"))
	}
	if runDir := strings.TrimSpace(paths.AssistantRunDir()); runDir != "" {
		sockPaths = appendResolvedPathVariants(sockPaths, paths.AssistantSocketPath(runDir))
		sockPaths = appendResolvedPathVariants(sockPaths, paths.FleetRPCSocketPath(runDir))
	}
	for _, p := range sockPaths {
		fmt.Fprintf(b, "(deny network-outbound (with no-report) (remote unix-socket (path-literal %s)))\n", sbQuote(p))
	}
	b.WriteString("(deny network-outbound (with no-report) (remote unix-socket (regex #\"/assistant\\.sock$\")))\n")
	b.WriteString("(deny network-outbound (with no-report) (remote unix-socket (regex #\"/fleet-rpc\\.sock$\")))\n")

	// Emit TCP rules after unix-socket denies so later (deny network-outbound ...) rules do not override allowLocalhostTCPPort.
	switch {
	case opts.Offline:
		b.WriteString("(deny network-outbound (with no-report))\n")
		allowLocalhostTCPPort(opts.BridgePort)
	case opts.ProxyPort > 0 && opts.ProxyPort <= 65535:
		b.WriteString("(deny network-outbound (with no-report))\n")
		allowLocalhostTCPPort(opts.ProxyPort)
		allowLocalhostTCPPort(opts.BridgePort)
	default:
		// SBPL only permits "*" or "localhost" in (remote tcp ...); "localhost:*" covers 127.0.0.1 and ::1.
		b.WriteString("(deny network-outbound (with no-report) (remote tcp \"localhost:*\"))\n")
		allowLocalhostTCPPort(opts.BridgePort)
	}
}

var strippedSubprocessEnvKeys = map[string]bool{
	"OP_SERVICE_ACCOUNT_TOKEN": true,
	"FLEET_ADMIN_TOKEN":        true,
	"FLEET_EDGE_TOKEN":         true,
	"OPENROUTER_API_KEY":       true,
	"ANTHROPIC_API_KEY":        true,
	"OPENAI_API_KEY":           true,
	"DISCORD_BOT_TOKEN":        true,
}

func buildLocalExecEnv(opts LocalExecOpts) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || strippedSubprocessEnvKeys[k] {
			continue
		}
		if strings.HasPrefix(k, "FLEET_") {
			continue
		}
		env = append(env, kv)
	}
	if opts.StateRoot != "" {
		homeDir := filepath.Dir(opts.StateRoot)
		if homeDir != "" && homeDir != "." {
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
	env = append(env, opts.Env...)
	return env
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

// ExecLocal executes Command inside Seatbelt (macOS) or bubblewrap (Linux) confinement with WorkDir as the working directory.
func (r *LocalSeatbeltRunner) ExecLocal(ctx context.Context, opts LocalExecOpts) (SandboxRawResult, error) {
	if runtime.GOOS == "linux" {
		return r.execLocalLinux(ctx, opts)
	}
	sbBin := r.findBinary()
	if sbBin == "" {
		return SandboxRawResult{}, newErr("macOS `sandbox-exec` binary not found", http.StatusServiceUnavailable)
	}
	if len(opts.Command) == 0 {
		return SandboxRawResult{}, newErr("command is required", http.StatusBadRequest)
	}
	profile := BuildLocalCodeSeatbeltProfile(opts)
	args := make([]string, 0, 2+len(opts.Command))
	args = append(args, "-p", profile)
	args = append(args, opts.Command...)

	cmd := exec.CommandContext(ctx, sbBin, args...)
	if opts.WorkDir != "" {
		cmd.Dir = opts.WorkDir
	}
	cmd.Env = buildLocalExecEnv(opts)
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
			return SandboxRawResult{}, err
		}
	}
	return SandboxRawResult{
		ExitCode:  exitCode,
		Stdout:    stdout.buf.String(),
		Stderr:    stderr.buf.String(),
		Truncated: stdout.truncated || stderr.truncated,
	}, nil
}
