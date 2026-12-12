package assistant

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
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

// Available checks whether macOS sandbox-exec is present.
func (r *LocalSeatbeltRunner) Available(_ context.Context) error {
	if r.findBinary() == "" {
		return newErr("macOS `sandbox-exec` binary not found at /usr/bin/sandbox-exec", http.StatusServiceUnavailable)
	}
	return nil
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

func appendLocalCodeSecretShield(b *strings.Builder, opts LocalExecOpts) {
	// Secret Shield: always prevent scripts from reading or mutating sensitive state/tokens/sockets/ssh keys.
	var deniedLiterals []string
	if strings.TrimSpace(opts.StateRoot) != "" {
		secretNames := []string{
			"rpc.token",
			"assistant.db",
			"assistant.db-wal",
			"assistant.db-shm",
			"assistant.db-journal",
			"assistant.json",
			"slacker.json",
			"op-service-account.token",
			"admin.token",
			"edge.token",
			"assistant-approval.key",
			"assistant-rpc.token",
			"ca.key",
			"fleet.db",
			"fleet.db-wal",
			"fleet.db-shm",
			"fleet.db-journal",
		}
		for _, name := range secretNames {
			deniedLiterals = appendResolvedPathVariants(deniedLiterals, filepath.Join(opts.StateRoot, name))
		}
	}
	if sock := strings.TrimSpace(opts.FleetRPCSock); sock != "" {
		deniedLiterals = appendResolvedPathVariants(deniedLiterals, sock)
		deniedLiterals = appendResolvedPathVariants(deniedLiterals, filepath.Join(filepath.Dir(sock), "assistant.sock"))
	}
	var deniedSubpaths []string
	for _, home := range []string{paths.HomeForUser(""), func() string { h, _ := os.UserHomeDir(); return h }()} {
		if h := strings.TrimSpace(home); h != "" && h != "/" {
			deniedSubpaths = appendResolvedPathVariants(deniedSubpaths, filepath.Join(h, ".ssh"))
		}
	}
	b.WriteString("(deny file-read* file-write* (with no-report)\n")
	for _, p := range deniedLiterals {
		fmt.Fprintf(b, "  (literal %s)\n", sbQuote(p))
	}
	for _, d := range deniedSubpaths {
		fmt.Fprintf(b, "  (subpath %s)\n", sbQuote(d))
	}
	b.WriteString("  (regex #\"/(assistant|fleet-rpc)\\.sock$\")\n")
	b.WriteString("  (regex #\"/\\.ssh(/|$)\")\n")
	b.WriteString("  (regex #\"/\\.fleet(-assistant)?/(op-service-account\\.token|admin\\.token|edge\\.token|assistant-approval\\.key|assistant-rpc\\.token|rpc\\.token|slacker\\.json|ca\\.key|fleet\\.db(-wal|-shm|-journal)?|assistant\\.db(-wal|-shm|-journal)?|assistant\\.json)$\")\n")
	b.WriteString(")\n")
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

// ExecLocal executes Command inside Seatbelt confinement with WorkDir as the working directory.
func (r *LocalSeatbeltRunner) ExecLocal(ctx context.Context, opts LocalExecOpts) (SandboxRawResult, error) {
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
		ExitCode:  exitCode,
		Stdout:    stdout.buf.String(),
		Stderr:    stderr.buf.String(),
		Truncated: stdout.truncated || stderr.truncated,
	}, nil
}

// SandboxManager manages per-channel workspaces, ephemeral untrusted workdirs, and native Seatbelt execution.
type SandboxManager struct {
	mu           sync.Mutex
	rootDir      string
	stateRoot    string
	fleetRPCSock string
	runner       SandboxRunner
}

// NewSandboxManager creates a SandboxManager rooted at rootDir using runner (or LocalSeatbeltRunner by default).
func NewSandboxManager(rootDir string, runner SandboxRunner) *SandboxManager {
	if runner == nil {
		runner = NewLocalSeatbeltRunner()
	}
	stateRoot := ""
	if rootDir != "" {
		stateRoot = filepath.Dir(rootDir)
	}
	return &SandboxManager{
		rootDir:   rootDir,
		stateRoot: stateRoot,
		runner:    runner,
	}
}

// SetPaths configures the assistant state root and owner fleet-rpc.sock path for Seatbelt Secret Shield rules.
func (m *SandboxManager) SetPaths(stateRoot, fleetRPCSock string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(stateRoot) != "" {
		m.stateRoot = stateRoot
	}
	if strings.TrimSpace(fleetRPCSock) != "" {
		m.fleetRPCSock = fleetRPCSock
	}
}

func (m *SandboxManager) getRunnerAndPaths() (SandboxRunner, string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runner, m.stateRoot, m.fleetRPCSock
}

// WorkDir ensures and returns the host /work directory for channelID.
func (m *SandboxManager) WorkDir(channelID string) (string, error) {
	safeCh := SanitizeFileName(cmp.Or(strings.TrimSpace(channelID), "general"))
	workDir := filepath.Join(m.rootDir, safeCh, "work")
	for _, sub := range []string{"in", "out"} {
		if err := os.MkdirAll(filepath.Join(workDir, sub), 0o755); err != nil {
			return "", err
		}
	}
	return workDir, nil
}

// CleanupStaleEphemeralWorkDirs sweeps leftover untrusted ephemeral directories after an unclean shutdown.
func (m *SandboxManager) CleanupStaleEphemeralWorkDirs() {
	if m == nil || m.rootDir == "" {
		return
	}
	ephemBase := filepath.Join(m.rootDir, ".ephemeral")
	entries, err := os.ReadDir(ephemBase)
	if err != nil {
		return
	}
	for _, ent := range entries {
		_ = os.RemoveAll(filepath.Join(ephemBase, ent.Name()))
	}
}

// openWorkRoot returns a symlink-jailed *os.Root for channelID's /work directory.
func (m *SandboxManager) openWorkRoot(channelID string) (*os.Root, error) {
	workDir, err := m.WorkDir(channelID)
	if err != nil {
		return nil, err
	}
	if realWork, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		workDir = realWork
	}
	return os.OpenRoot(workDir)
}

func cleanWorkRelPath(rawPath string) (string, error) {
	if strings.ContainsRune(rawPath, 0) {
		return "", newErr("invalid sandbox path", http.StatusBadRequest)
	}
	trimmed := strings.TrimSpace(rawPath)
	trimmed = strings.TrimPrefix(trimmed, "/work/")
	if trimmed == "/work" || trimmed == "" || trimmed == "." {
		trimmed = "."
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, `\`) {
		return "", newErr("sandbox path must stay inside /work", http.StatusBadRequest)
	}
	clean := filepath.Clean(trimmed)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", newErr("sandbox path traversal rejected", http.StatusBadRequest)
	}
	return clean, nil
}

func mkdirAllInRoot(root *os.Root, relDir string) error {
	clean := filepath.Clean(relDir)
	if clean == "" || clean == "." {
		return nil
	}
	parts := strings.Split(clean, string(filepath.Separator))
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur = filepath.Join(cur, p)
		}
		if err := root.Mkdir(cur, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

func writeFileInRoot(root *os.Root, relPath string, data []byte, mode os.FileMode) error {
	if dir := filepath.Dir(relPath); dir != "." && dir != "" {
		if err := mkdirAllInRoot(root, dir); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(relPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, wErr := f.Write(data)
	cErr := f.Close()
	if wErr != nil {
		return wErr
	}
	return cErr
}

// ResolveWorkPath resolves a relative or /work-prefixed path safely inside the channel workspace.
func (m *SandboxManager) ResolveWorkPath(channelID, rawPath string) (abs, cleanRel string, err error) {
	workDir, err := m.WorkDir(channelID)
	if err != nil {
		return "", "", err
	}
	clean, err := cleanWorkRelPath(rawPath)
	if err != nil {
		return "", "", err
	}
	full, err := resolveJailedPath(workDir, clean, "symlink escapes sandbox /work")
	if err != nil {
		return "", "", err
	}
	return full, filepath.ToSlash(clean), nil
}

// ListFiles lists files inside /work (or a relative subdirectory such as in or out).
func (m *SandboxManager) ListFiles(channelID, relDir string) ([]SandboxFileInfo, error) {
	absDir, cleanRel, err := m.ResolveWorkPath(channelID, cmp.Or(strings.TrimSpace(relDir), "."))
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []SandboxFileInfo{}, nil
		}
		return nil, err
	}
	out := make([]SandboxFileInfo, 0, len(entries))
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".fleet_run_") {
			continue
		}
		info, iErr := ent.Info()
		if iErr != nil {
			continue
		}
		rel := ent.Name()
		if cleanRel != "." {
			rel = cleanRel + "/" + ent.Name()
		}
		item := SandboxFileInfo{
			Path:       rel,
			SizeBytes:  info.Size(),
			IsDir:      ent.IsDir(),
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
		}
		if !ent.IsDir() {
			item.MimeType = detectFileMIME(ent.Name(), "", readHeadSample(filepath.Join(absDir, ent.Name()), 256))
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// ListWorkSubdirFiles recursively lists regular files inside /work/<subdir> sorted newest-first.
func (m *SandboxManager) ListWorkSubdirFiles(channelID, subdir string) ([]SandboxFileInfo, error) {
	absSub, cleanSub, err := m.ResolveWorkPath(channelID, cmp.Or(strings.TrimSpace(subdir), "."))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(absSub); err != nil {
		if os.IsNotExist(err) {
			return []SandboxFileInfo{}, nil
		}
		return nil, err
	}
	type timedFile struct {
		info    SandboxFileInfo
		modUnix int64
	}
	var items []timedFile
	walkErr := filepath.WalkDir(absSub, func(path string, d os.DirEntry, wErr error) error {
		if wErr != nil && !os.IsNotExist(wErr) {
			return wErr
		}
		if wErr == nil && d != nil {
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() && !strings.HasPrefix(d.Name(), ".fleet_run_") {
				if fi, iErr := d.Info(); iErr == nil && fi.Mode().IsRegular() {
					if rel, rErr := filepath.Rel(absSub, path); rErr == nil {
						relSlash := filepath.ToSlash(rel)
						if cleanSub != "." {
							relSlash = cleanSub + "/" + relSlash
						}
						items = append(items, timedFile{
							info: SandboxFileInfo{
								Path:       relSlash,
								SizeBytes:  fi.Size(),
								MimeType:   detectFileMIME(d.Name(), "", readHeadSample(path, 256)),
								ModifiedAt: fi.ModTime().UTC().Format(time.RFC3339),
							},
							modUnix: fi.ModTime().UnixNano(),
						})
					}
				}
			}
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].modUnix != items[j].modUnix {
			return items[i].modUnix > items[j].modUnix
		}
		return items[i].info.Path < items[j].info.Path
	})
	out := make([]SandboxFileInfo, len(items))
	for i := range items {
		out[i] = items[i].info
	}
	return out, nil
}

// ReadTextFile reads UTF-8 text from a file inside /work up to maxBytes.
func (m *SandboxManager) ReadTextFile(channelID, relPath string, maxBytes int) (string, int64, bool, error) {
	clean, err := cleanWorkRelPath(relPath)
	if err != nil {
		return "", 0, false, err
	}
	if maxBytes <= 0 || maxBytes > 256*1024 {
		maxBytes = 64 * 1024
	}
	root, err := m.openWorkRoot(channelID)
	if err != nil {
		return "", 0, false, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return "", 0, false, newErr(fmt.Sprintf("sandbox file %q not found", relPath), http.StatusNotFound)
		}
		return "", 0, false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", 0, false, err
	}
	if info.IsDir() {
		return "", 0, false, newErr(fmt.Sprintf("%q is a directory", relPath), http.StatusBadRequest)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return "", 0, false, err
	}
	truncated := len(data) > maxBytes
	if truncated {
		data = data[:maxBytes]
	}
	return string(data), info.Size(), truncated, nil
}

// WriteTextFile writes UTF-8 content inside /work.
func (m *SandboxManager) WriteTextFile(channelID, relPath, content string) (string, error) {
	clean, err := cleanWorkRelPath(relPath)
	if err != nil {
		return "", err
	}
	cleanRel := filepath.ToSlash(clean)
	if cleanRel == "." {
		return "", newErr("file path is required", http.StatusBadRequest)
	}
	root, err := m.openWorkRoot(channelID)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if err := writeFileInRoot(root, clean, []byte(content), 0o644); err != nil {
		return "", err
	}
	return cleanRel, nil
}

func snapshotDirMtimes(dir string) map[string]int64 {
	out := make(map[string]int64)
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		if info, iErr := d.Info(); iErr == nil {
			if rel, rErr := filepath.Rel(dir, path); rErr == nil {
				out[filepath.ToSlash(rel)] = info.ModTime().UnixNano()
			}
		}
		return nil
	})
	return out
}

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
	cands = append(cands, "/opt/homebrew/bin/bun", "/usr/local/bin/bun")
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

// Reset optionally clears /work/out for channelID.
func (m *SandboxManager) Reset(_ context.Context, channelID string, clearOutput bool) error {
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")
	if clearOutput {
		workDir, err := m.WorkDir(channelID)
		if err != nil {
			return err
		}
		outDir := filepath.Join(workDir, "out")
		_ = os.RemoveAll(outDir)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// Close is a no-op retained for lifecycle parity during engine shutdown.
func (m *SandboxManager) Close(_ context.Context) {}

type pruneChannelTarget struct {
	metaKey string
	dirName string
}

func listPruneChannelTargets(rootDir, onlyChannel string) []pruneChannelTarget {
	if cleanOnly := strings.TrimSpace(onlyChannel); cleanOnly != "" {
		return []pruneChannelTarget{{metaKey: cleanOnly, dirName: SanitizeFileName(cleanOnly)}}
	}
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil
	}
	out := make([]pruneChannelTarget, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		out = append(out, pruneChannelTarget{metaKey: ent.Name(), dirName: ent.Name()})
	}
	return out
}

func pruneOldFilesInSubdir(workDir, sub string, cutoff time.Time, stats *SandboxCleanupStats) []string {
	subDir := filepath.Join(workDir, sub)
	subFI, sErr := os.Stat(subDir)
	if sErr != nil || !subFI.IsDir() {
		return nil
	}
	var subdirs []string
	var removed []string
	_ = filepath.WalkDir(subDir, func(path string, d os.DirEntry, wErr error) error {
		if wErr == nil && d != nil {
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if path != subDir {
					subdirs = append(subdirs, path)
				}
				return nil
			}
			if !strings.HasPrefix(d.Name(), ".fleet_run_") {
				if info, iErr := d.Info(); iErr == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
					if os.Remove(path) == nil {
						stats.RemovedFiles++
						stats.RemovedBytes += info.Size()
						if rel, rErr := filepath.Rel(workDir, path); rErr == nil {
							removed = append(removed, filepath.ToSlash(rel))
						}
					}
				}
			}
		}
		return nil
	})
	sort.Slice(subdirs, func(i, j int) bool { return len(subdirs[i]) > len(subdirs[j]) })
	for _, d := range subdirs {
		if os.Remove(d) == nil {
			stats.RemovedDirs++
		}
	}
	return removed
}

// PruneOldFiles removes regular files older than maxAge inside /work/in and /work/out across all or one channel.
func (m *SandboxManager) PruneOldFiles(now time.Time, maxAge time.Duration, onlyChannel string) (SandboxCleanupStats, map[string][]string) {
	var stats SandboxCleanupStats
	if maxAge <= 0 {
		return stats, nil
	}
	cutoff := now.Add(-maxAge)
	channels := listPruneChannelTargets(m.rootDir, onlyChannel)
	removedByChannel := make(map[string][]string)
	for _, ch := range channels {
		workDir := filepath.Join(m.rootDir, ch.dirName, "work")
		fi, err := os.Stat(workDir)
		if err != nil || !fi.IsDir() {
			continue
		}
		stats.ChannelsScanned++
		for _, sub := range []string{"in", "out"} {
			if rels := pruneOldFilesInSubdir(workDir, sub, cutoff, &stats); len(rels) > 0 {
				removedByChannel[ch.metaKey] = append(removedByChannel[ch.metaKey], rels...)
			}
		}
	}
	return stats, removedByChannel
}

// ClearWorkSubdirs empties /work/in and/or /work/out for channelID while preserving both directories.
func (m *SandboxManager) ClearWorkSubdirs(channelID string, clearIn, clearOut bool) (SandboxCleanupStats, error) {
	var stats SandboxCleanupStats
	if !clearIn && !clearOut {
		return stats, nil
	}
	safeCh := SanitizeFileName(cmp.Or(strings.TrimSpace(channelID), "general"))
	workDir := filepath.Join(m.rootDir, safeCh, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return stats, err
	}
	if realWork, rErr := filepath.EvalSymlinks(workDir); rErr == nil {
		workDir = realWork
	}
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return stats, err
	}
	defer func() { _ = root.Close() }()

	targets := make([]string, 0, 2)
	if clearIn {
		targets = append(targets, "in")
	}
	if clearOut {
		targets = append(targets, "out")
	}
	for _, sub := range targets {
		if err := clearWorkSubdirInRoot(root, sub, &stats); err != nil {
			return stats, err
		}
	}
	stats.ChannelsScanned = 1
	return stats, nil
}

func clearWorkSubdirInRoot(root *os.Root, sub string, stats *SandboxCleanupStats) error {
	fi, err := root.Lstat(sub)
	if err != nil {
		if os.IsNotExist(err) {
			return root.Mkdir(sub, 0o755)
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		if rmErr := root.Remove(sub); rmErr != nil && !os.IsNotExist(rmErr) {
			return rmErr
		}
		return root.Mkdir(sub, 0o755)
	}
	if err := removeDirContents(root, sub, stats); err != nil {
		return err
	}
	if err := root.Mkdir(sub, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func removeDirContents(root *os.Root, relDir string, stats *SandboxCleanupStats) error {
	fi, err := root.Lstat(relDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if rmErr := root.Remove(relDir); rmErr != nil && !os.IsNotExist(rmErr) {
			return rmErr
		}
		return nil
	}
	f, err := root.Open(relDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	entries, readErr := f.ReadDir(-1)
	_ = f.Close()
	if readErr != nil {
		return readErr
	}
	for _, ent := range entries {
		childRel := filepath.Join(relDir, ent.Name())
		if ent.Type()&os.ModeSymlink != 0 {
			if rmErr := root.Remove(childRel); rmErr != nil && !os.IsNotExist(rmErr) {
				return rmErr
			}
			continue
		}
		if ent.IsDir() {
			if err := removeDirContents(root, childRel, stats); err != nil {
				return err
			}
			if rmErr := root.Remove(childRel); rmErr != nil && !os.IsNotExist(rmErr) {
				return rmErr
			}
			stats.RemovedDirs++
			continue
		}
		var sz int64
		if info, iErr := ent.Info(); iErr == nil && info.Mode().IsRegular() {
			sz = info.Size()
		}
		if rmErr := root.Remove(childRel); rmErr != nil && !os.IsNotExist(rmErr) {
			return rmErr
		}
		stats.RemovedFiles++
		stats.RemovedBytes += sz
	}
	return nil
}

func pruneEmptyParentDirs(stopDir, startDir string) int {
	stopClean := filepath.Clean(stopDir)
	cur := filepath.Clean(startDir)
	removed := 0
	for cur != stopClean && strings.HasPrefix(cur, stopClean+string(filepath.Separator)) {
		if os.Remove(cur) != nil {
			break
		}
		removed++
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return removed
}
