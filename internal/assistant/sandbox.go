package assistant

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sandboxOutputCapBytes    = 16 * 1024
	defaultSandboxUpstreamOS = "ghcr.io/astral-sh/uv:python3.13-bookworm-slim"

	sandboxBaseSteps = `
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get -o Acquire::ForceIPv4=true update && apt-get install -y -o Acquire::ForceIPv4=true -o Acquire::Retries=3 --no-install-recommends \
    ca-certificates \
    curl \
    file \
    fonts-dejavu-core \
    jq \
    libffi8 \
    libgdk-pixbuf-2.0-0 \
    libpango-1.0-0 \
    libpangocairo-1.0-0 \
    pandoc \
    poppler-utils \
    ripgrep \
    shared-mime-info \
    sqlite3 \
    tesseract-ocr \
    unzip \
    zip \
    && rm -rf /var/lib/apt/lists/*

RUN UV_COMPILE_BYTECODE=0 UV_LINK_MODE=copy uv pip install --system --no-cache \
    pypdf \
    pdfplumber \
    pymupdf \
    weasyprint \
    reportlab \
    python-docx \
    openpyxl \
    python-pptx \
    pandas \
    duckdb \
    matplotlib \
    pillow \
    tabulate

RUN BUN_INSTALL=/usr/local curl -fsSL https://bun.sh/install | bash \
    && chmod 755 /usr/local/bin/bun
`

	sandboxFooter = `
RUN groupadd -g 1000 sandbox && useradd -m -u 1000 -g 1000 -s /bin/sh sandbox \
    && mkdir -p /work/in /work/out && chown -R sandbox:sandbox /work

USER sandbox
WORKDIR /work
ENV HOME=/tmp MPLCONFIGDIR=/tmp/matplotlib BUN_INSTALL_CACHE_DIR=/tmp/bun-cache TMPDIR=/tmp
`

	// DefaultSandboxContainerfile defines the pre-baked document, data, OCR, and chart toolkit for the assistant sandbox.
	DefaultSandboxContainerfile = "FROM " + defaultSandboxUpstreamOS + "\n" + sandboxBaseSteps + sandboxFooter
)

// RenderCustomContainerfile builds a single-stage Containerfile directly from an upstream base image
// so BuildKit caches base layers without triggering local FROM oci-layout HTTP 500 lookups.
func RenderCustomContainerfile(baseImage string, profiles, extraApt, extraPip []string) (string, error) {
	base := strings.TrimSpace(baseImage)
	if base == "" || base == DefaultSandboxBaseImage {
		base = defaultSandboxUpstreamOS
	}
	if strings.ContainsAny(base, "\r\n\t ") {
		return "", newErr(fmt.Sprintf("invalid base image %q", base), http.StatusBadRequest)
	}
	normProfiles := make([]string, len(profiles))
	for i, p := range profiles {
		normProfiles[i] = strings.ToLower(strings.TrimSpace(p))
	}
	normProfiles = normalizeStringList(normProfiles)
	if err := ValidateSandboxProfiles(normProfiles); err != nil {
		return "", err
	}
	var aptClean, pipClean []string
	for _, raw := range normalizeStringList(extraApt) {
		if err := ValidateAptPackageName(raw); err != nil {
			return "", err
		}
		aptClean = append(aptClean, raw)
	}
	for _, raw := range normalizeStringList(extraPip) {
		if err := ValidatePipPackageSpec(raw); err != nil {
			return "", err
		}
		pipClean = append(pipClean, raw)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "FROM %s\n", base)
	b.WriteString(sandboxBaseSteps)
	writeSandboxProfileLayers(&b, normProfiles)
	if len(aptClean) > 0 {
		fmt.Fprintf(&b, "RUN apt-get -o Acquire::ForceIPv4=true update && apt-get install -y -o Acquire::ForceIPv4=true -o Acquire::Retries=3 --no-install-recommends %s && rm -rf /var/lib/apt/lists/*\n", strings.Join(aptClean, " "))
	}
	if len(pipClean) > 0 {
		quoted := make([]string, len(pipClean))
		for i, p := range pipClean {
			quoted[i] = strconv.Quote(p)
		}
		fmt.Fprintf(&b, "RUN UV_COMPILE_BYTECODE=0 UV_LINK_MODE=copy uv pip install --system --no-cache %s\n", strings.Join(quoted, " "))
	}
	b.WriteString(sandboxFooter)
	return b.String(), nil
}

func writeSandboxProfileLayers(b *strings.Builder, profiles []string) {
	for _, p := range profiles {
		switch p {
		case "media":
			b.WriteString("RUN apt-get -o Acquire::ForceIPv4=true update && apt-get install -y -o Acquire::ForceIPv4=true -o Acquire::Retries=3 --no-install-recommends ffmpeg && rm -rf /var/lib/apt/lists/*\n")
		case "office":
			b.WriteString("RUN apt-get -o Acquire::ForceIPv4=true update && apt-get install -y -o Acquire::ForceIPv4=true -o Acquire::Retries=3 --no-install-recommends libreoffice-writer libreoffice-calc libreoffice-impress && rm -rf /var/lib/apt/lists/*\n")
		case "browser":
			b.WriteString("RUN apt-get -o Acquire::ForceIPv4=true update && apt-get install -y -o Acquire::ForceIPv4=true -o Acquire::Retries=3 --no-install-recommends chromium fonts-liberation && rm -rf /var/lib/apt/lists/*\n")
			b.WriteString("RUN UV_COMPILE_BYTECODE=0 UV_LINK_MODE=copy uv pip install --system --no-cache playwright\n")
			b.WriteString("ENV PLAYWRIGHT_BROWSERS_PATH=/usr/bin CHROMIUM_PATH=/usr/bin/chromium\n")
		}
	}
}

// SandboxStartOpts describes container launch arguments passed to a SandboxRunner.
type SandboxStartOpts struct {
	Name     string
	Image    string
	Network  string
	CPUs     int
	MemoryMB int
	WorkDir  string
}

// SandboxExecOpts describes a single command execution inside a running sandbox container.
type SandboxExecOpts struct {
	Name    string
	WorkDir string
	Command []string
	Env     []string
}

// SandboxRawResult holds exit code and capped stdout/stderr from container exec.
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

// SandboxBuildResult reports built sandbox images and installed custom packages.
type SandboxBuildResult struct {
	BaseImage        string   `json:"base_image"`
	Image            string   `json:"image"`
	Network          string   `json:"network"`
	BaseRebuilt      bool     `json:"base_rebuilt"`
	Profiles         []string `json:"profiles,omitempty"`
	ExtraAptPackages []string `json:"extra_apt_packages,omitempty"`
	ExtraPipPackages []string `json:"extra_pip_packages,omitempty"`
}

// SandboxRunner abstracts container CLI operations so SandboxManager is unit-testable without a VM host.
type SandboxRunner interface {
	FindBinary() string
	SystemStatus(ctx context.Context) error
	NetworkExists(ctx context.Context, name string) bool
	EnsureNetwork(ctx context.Context, name, subnet string) (string, error)
	ImageExists(ctx context.Context, image string) bool
	BuildImage(ctx context.Context, tag, containerfilePath, contextDir string, cpus, memoryMB int, noCache bool) (string, error)
	StartContainer(ctx context.Context, opts SandboxStartOpts) error
	ExecContainer(ctx context.Context, opts SandboxExecOpts) (SandboxRawResult, error)
	StopRemoveContainer(ctx context.Context, name string) error
}

// AppleContainerRunner executes Apple's `container` CLI (macOS 26+).
type AppleContainerRunner struct {
	mu  sync.Mutex
	bin string
}

// NewAppleContainerRunner constructs a runner backed by Apple's `container` CLI.
func NewAppleContainerRunner() *AppleContainerRunner {
	return &AppleContainerRunner{}
}

func (r *AppleContainerRunner) binary() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bin != "" {
		return r.bin
	}
	return r.findBinaryLocked()
}

// FindBinary locates Apple's `container` CLI in PATH or standard Homebrew locations.
func (r *AppleContainerRunner) FindBinary() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.findBinaryLocked()
}

func (r *AppleContainerRunner) findBinaryLocked() string {
	if p, err := exec.LookPath("container"); err == nil {
		r.bin = p
		return p
	}
	for _, cand := range []string{"/opt/homebrew/bin/container", "/usr/local/bin/container"} {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			r.bin = cand
			return cand
		}
	}
	return ""
}

// SystemStatus verifies that `container system status` succeeds.
func (r *AppleContainerRunner) SystemStatus(ctx context.Context) error {
	bin := r.binary()
	if bin == "" {
		return newErr("Apple `container` CLI not found (install with `brew install container`)", http.StatusServiceUnavailable)
	}
	out, err := exec.CommandContext(ctx, bin, "system", "status").CombinedOutput()
	if err != nil {
		return newErr(fmt.Sprintf("container system is not running (%s): %s", err, strings.TrimSpace(string(out))), http.StatusServiceUnavailable)
	}
	return nil
}

// NetworkExists checks whether a named container network exists locally.
func (r *AppleContainerRunner) NetworkExists(ctx context.Context, name string) bool {
	bin := r.binary()
	if bin == "" {
		return false
	}
	return exec.CommandContext(ctx, bin, "network", "inspect", name).Run() == nil
}

// EnsureNetwork inspects or creates an internal host-only vmnet network and returns its gateway IP.
func (r *AppleContainerRunner) EnsureNetwork(ctx context.Context, name, subnet string) (string, error) {
	bin := r.binary()
	if bin == "" {
		return "", newErr("Apple `container` CLI not found", http.StatusServiceUnavailable)
	}
	if out, err := exec.CommandContext(ctx, bin, "network", "inspect", name).CombinedOutput(); err == nil {
		return parseNetworkGateway(out, subnet), nil
	}
	out, err := exec.CommandContext(ctx, bin, "network", "create", "--internal", "--subnet", subnet, name).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("create internal container network %q: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	inspOut, _ := exec.CommandContext(ctx, bin, "network", "inspect", name).CombinedOutput()
	return parseNetworkGateway(inspOut, subnet), nil
}

func parseNetworkGateway(raw []byte, fallbackSubnet string) string {
	if len(raw) > 0 {
		var items []map[string]any
		if json.Unmarshal(raw, &items) == nil && len(items) > 0 {
			if gw := findGatewayString(items[0]); gw != "" {
				return gw
			}
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil {
			if gw := findGatewayString(obj); gw != "" {
				return gw
			}
		}
	}
	if pfx, err := netip.ParsePrefix(fallbackSubnet); err == nil && pfx.Addr().Is4() {
		return pfx.Addr().Next().String()
	}
	return "192.168.127.1"
}

func findGatewayString(m map[string]any) string {
	for k, v := range m {
		if strings.Contains(strings.ToLower(k), "gateway") {
			if s, ok := v.(string); ok {
				if addr, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil && addr.IsValid() {
					return addr.String()
				}
			}
		}
		if sub, ok := v.(map[string]any); ok {
			if gw := findGatewayString(sub); gw != "" {
				return gw
			}
		}
	}
	return ""
}

// ImageExists checks whether image tag is present locally in `container image ls`.
func (r *AppleContainerRunner) ImageExists(ctx context.Context, image string) bool {
	bin := r.binary()
	if bin == "" {
		return false
	}
	return exec.CommandContext(ctx, bin, "image", "inspect", image).Run() == nil
}

func truncateTailText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return "..." + string(runes[len(runes)-maxLen:])
}

func (r *AppleContainerRunner) startBuilderWithDNS(ctx context.Context, bin string, cpus, memoryMB int) error {
	args := []string{
		"builder", "start",
		"--cpus", strconv.Itoa(max(cpus, 4)),
		"--memory", fmt.Sprintf("%dM", max(memoryMB, 4096)),
		"--dns", "1.1.1.1",
		"--dns", "8.8.8.8",
	}
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (r *AppleContainerRunner) ensureBuilderDNS(ctx context.Context, bin string, cpus, memoryMB int) {
	out, err := exec.CommandContext(ctx, bin, "builder", "status").CombinedOutput()
	if err == nil && !strings.Contains(strings.ToLower(string(out)), "not running") {
		return
	}
	if startErr := r.startBuilderWithDNS(ctx, bin, cpus, memoryMB); startErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "sandbox builder start warning: %v\n", startErr)
	}
}

func (r *AppleContainerRunner) runContainerBuild(ctx context.Context, bin string, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var outBuf bytes.Buffer
	mw := io.MultiWriter(os.Stderr, &outBuf)
	cmd.Stdout = mw
	cmd.Stderr = mw
	err := cmd.Run()
	return outBuf.String(), err
}

// BuildImage builds an OCI image tag from containerfilePath using `container build` while streaming progress.
func (r *AppleContainerRunner) BuildImage(ctx context.Context, tag, containerfilePath, contextDir string, cpus, memoryMB int, noCache bool) (string, error) {
	bin := r.binary()
	if bin == "" {
		return "", newErr("Apple `container` CLI not found", http.StatusServiceUnavailable)
	}
	buildCPUs := max(cpus, 4)
	buildMemMB := max(memoryMB, 4096)
	args := []string{
		"build",
		"-t", tag,
		"-f", containerfilePath,
		"-c", strconv.Itoa(buildCPUs),
		"-m", fmt.Sprintf("%dM", buildMemMB),
		"--dns", "1.1.1.1",
		"--dns", "8.8.8.8",
		"--progress", "plain",
	}
	if noCache {
		args = append(args, "--no-cache")
	}
	args = append(args, contextDir)

	r.ensureBuilderDNS(ctx, bin, buildCPUs, buildMemMB)
	out, err := r.runContainerBuild(ctx, bin, args)
	if err != nil && strings.Contains(out, "Temporary failure resolving") {
		_, _ = fmt.Fprintf(os.Stderr, "sandbox build DNS failure detected; recreating builder with --dns 1.1.1.1 --dns 8.8.8.8...\n")
		_ = exec.CommandContext(ctx, bin, "builder", "delete", "--force").Run()
		if startErr := r.startBuilderWithDNS(ctx, bin, buildCPUs, buildMemMB); startErr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "sandbox builder restart warning: %v\n", startErr)
		}
		out, err = r.runContainerBuild(ctx, bin, args)
	}
	if err != nil {
		return out, fmt.Errorf("container build %s failed: %w\n%s", tag, err, truncateTailText(out, 1800))
	}
	return out, nil
}

// StartContainer starts a hardened, offline micro-VM container with bounded resources.
func (r *AppleContainerRunner) StartContainer(ctx context.Context, opts SandboxStartOpts) error {
	bin := r.binary()
	if bin == "" {
		return newErr("Apple `container` CLI not found", http.StatusServiceUnavailable)
	}
	_ = exec.CommandContext(ctx, bin, "rm", "-f", opts.Name).Run()
	args := []string{
		"run", "-d",
		"--name", opts.Name,
		"--network", opts.Network,
		"--no-dns",
		"--cpus", strconv.Itoa(max(opts.CPUs, 1)),
		"--memory", fmt.Sprintf("%dM", max(opts.MemoryMB, 256)),
		"--read-only",
		"--cap-drop", "ALL",
		"--user", "1000:1000",
		"--tmpfs", "/tmp",
		"-v", opts.WorkDir + ":/work",
		"-w", "/work",
		opts.Image,
		"sleep", "infinity",
	}
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("container run %s failed: %w (%s)", opts.Name, err, strings.TrimSpace(string(out)))
	}
	return nil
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

// ExecContainer executes one command inside an already-running container.
func (r *AppleContainerRunner) ExecContainer(ctx context.Context, opts SandboxExecOpts) (SandboxRawResult, error) {
	bin := r.binary()
	if bin == "" {
		return SandboxRawResult{}, newErr("Apple `container` CLI not found", http.StatusServiceUnavailable)
	}
	args := []string{"exec"}
	for _, kv := range opts.Env {
		args = append(args, "-e", kv)
	}
	if opts.WorkDir != "" {
		args = append(args, "-w", opts.WorkDir)
	}
	args = append(args, opts.Name)
	args = append(args, opts.Command...)

	cmd := exec.CommandContext(ctx, bin, args...)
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

// StopRemoveContainer stops and removes a sandbox container.
func (r *AppleContainerRunner) StopRemoveContainer(ctx context.Context, name string) error {
	bin := r.binary()
	if bin == "" {
		return nil
	}
	_ = exec.CommandContext(ctx, bin, "stop", name).Run()
	_ = exec.CommandContext(ctx, bin, "rm", "-f", name).Run()
	return nil
}

type activeSandbox struct {
	channelID     string
	containerName string
	image         string
	network       string
	gatewayIP     string
	lastUsed      time.Time
	inFlight      int
}

// SandboxManager manages scale-to-zero per-channel sandbox micro-VMs and workspace staging.
type SandboxManager struct {
	mu      sync.Mutex
	rootDir string
	runner  SandboxRunner
	active  map[string]*activeSandbox
}

// NewSandboxManager creates a SandboxManager rooted at rootDir using runner (or AppleContainerRunner by default).
func NewSandboxManager(rootDir string, runner SandboxRunner) *SandboxManager {
	if runner == nil {
		runner = NewAppleContainerRunner()
	}
	return &SandboxManager{
		rootDir: rootDir,
		runner:  runner,
		active:  make(map[string]*activeSandbox),
	}
}

func (m *SandboxManager) setRunner(r SandboxRunner) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r != nil {
		m.runner = r
	}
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

// ResolveWorkPath resolves a relative or /work-prefixed path safely inside the channel sandbox workspace.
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

func (m *SandboxManager) ensureActiveMapLocked() {
	if m.active == nil {
		m.active = make(map[string]*activeSandbox)
	}
}

func (m *SandboxManager) evictLRULocked(ctx context.Context, maxActive int) error {
	for len(m.active) >= maxActive {
		var oldest *activeSandbox
		for _, cand := range m.active {
			if cand.inFlight > 0 {
				continue
			}
			if oldest == nil || cand.lastUsed.Before(oldest.lastUsed) {
				oldest = cand
			}
		}
		if oldest == nil {
			return newErr("all sandbox container slots are currently busy executing commands", http.StatusConflict)
		}
		_ = m.runner.StopRemoveContainer(ctx, oldest.containerName)
		delete(m.active, oldest.channelID)
	}
	return nil
}

func (m *SandboxManager) ensureActiveLocked(ctx context.Context, cfg SandboxConfig, channelID string) (*activeSandbox, error) {
	m.ensureActiveMapLocked()
	norm := normalizeSandboxConfig(cfg)
	if cur, ok := m.active[channelID]; ok {
		if cur.image == norm.Image && cur.network == norm.Network {
			cur.lastUsed = time.Now()
			return cur, nil
		}
		if cur.inFlight > 0 {
			return nil, newErr("sandbox container is currently busy executing another command", http.StatusConflict)
		}
		_ = m.runner.StopRemoveContainer(ctx, cur.containerName)
		delete(m.active, channelID)
	}
	if err := m.evictLRULocked(ctx, norm.MaxActive); err != nil {
		return nil, err
	}
	if err := m.runner.SystemStatus(ctx); err != nil {
		return nil, err
	}
	if !m.runner.ImageExists(ctx, norm.Image) {
		return nil, newErr(fmt.Sprintf("sandbox image %q is not built yet — run `fleet assistant sandbox-build` or click Build Sandbox Image in Settings", norm.Image), http.StatusFailedDependency)
	}
	gw, err := m.runner.EnsureNetwork(ctx, norm.Network, DefaultSandboxSubnet)
	if err != nil {
		return nil, err
	}
	workDir, err := m.WorkDir(channelID)
	if err != nil {
		return nil, err
	}
	cName := "fleet-sb-" + SanitizeFileName(channelID)
	if err := m.runner.StartContainer(ctx, SandboxStartOpts{
		Name:     cName,
		Image:    norm.Image,
		Network:  norm.Network,
		CPUs:     norm.CPUs,
		MemoryMB: norm.MemoryMB,
		WorkDir:  workDir,
	}); err != nil {
		return nil, err
	}
	act := &activeSandbox{
		channelID:     channelID,
		containerName: cName,
		image:         norm.Image,
		network:       norm.Network,
		gatewayIP:     gw,
		lastUsed:      time.Now(),
	}
	m.active[channelID] = act
	return act, nil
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

// SandboxBridgeReadyFunc prepares host-side bridge resources once the sandbox container and gateway IP are active.
type SandboxBridgeReadyFunc func(ctx context.Context, gatewayIP, workDir string) (extraEnv []string, cleanup func(), err error)

// Exec runs an inline script or shell command inside the channel sandbox micro-VM.
func (m *SandboxManager) Exec(ctx context.Context, cfg SandboxConfig, channelID string, req SandboxExecRequest) (SandboxExecResult, error) {
	return m.ExecWithBridge(ctx, cfg, channelID, req, nil)
}

// ExecWithBridge runs a script inside the channel sandbox micro-VM with an optional host-side bridge setup callback.
func (m *SandboxManager) ExecWithBridge(ctx context.Context, cfg SandboxConfig, channelID string, req SandboxExecRequest, onReady SandboxBridgeReadyFunc) (SandboxExecResult, error) {
	if !cfg.Enabled {
		return SandboxExecResult{}, newErr("sandbox is disabled; enable it in Assistant Settings", http.StatusBadRequest)
	}
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")

	m.mu.Lock()
	act, err := m.ensureActiveLocked(ctx, cfg, channelID)
	if err != nil {
		m.mu.Unlock()
		return SandboxExecResult{}, err
	}
	act.inFlight++
	containerName := act.containerName
	gatewayIP := cmp.Or(act.gatewayIP, "192.168.127.1")
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		act.inFlight--
		act.lastUsed = time.Now()
		m.mu.Unlock()
	}()

	workDir, execWorkdir, err := m.resolveExecWorkdir(channelID, req.Workdir)
	if err != nil {
		return SandboxExecResult{}, err
	}
	envVars, proxy, envCleanup, err := prepareSandboxExecEnv(ctx, gatewayIP, workDir, req, onReady)
	if err != nil {
		return SandboxExecResult{}, err
	}
	if proxy != nil {
		defer func() { _ = proxy.Close() }()
	}
	if envCleanup != nil {
		defer envCleanup()
	}

	cmdArgs, cleanup, err := prepareSandboxCommand(workDir, req)
	if err != nil {
		return SandboxExecResult{}, err
	}
	if cleanup != nil {
		defer cleanup()
	}

	return m.runContainerCommand(ctx, containerName, execWorkdir, workDir, cmdArgs, envVars, req, proxy)
}

func (m *SandboxManager) resolveExecWorkdir(channelID, workdir string) (workDir, execWorkdir string, err error) {
	workDir, err = m.WorkDir(channelID)
	if err != nil {
		return "", "", err
	}
	execWorkdir = "/work"
	if wd := strings.TrimSpace(workdir); wd != "" {
		_, cleanWD, wdErr := m.ResolveWorkPath(channelID, wd)
		if wdErr != nil {
			return "", "", wdErr
		}
		if cleanWD != "." {
			execWorkdir = "/work/" + cleanWD
		}
	}
	return workDir, execWorkdir, nil
}

func prepareSandboxExecEnv(ctx context.Context, gatewayIP, workDir string, req SandboxExecRequest, onReady SandboxBridgeReadyFunc) (envVars []string, proxy *EgressProxy, cleanup func(), err error) {
	envVars = append(envVars, req.ExtraEnv...)
	if req.Internet {
		proxy, err = StartEgressProxy(net.JoinHostPort(gatewayIP, "0"), req.AllowedHosts, nil)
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
		bridgeEnv, bridgeCleanup, bErr := onReady(ctx, gatewayIP, workDir)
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

func (m *SandboxManager) runContainerCommand(
	ctx context.Context,
	containerName, execWorkdir, workDir string,
	cmdArgs, envVars []string,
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
		timeoutSec = min(timeoutSec, DefaultSandboxMaxTimeoutSec)
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		defer cancel()
	}

	raw, execErr := m.runner.ExecContainer(runCtx, SandboxExecOpts{
		Name:    containerName,
		WorkDir: execWorkdir,
		Command: cmdArgs,
		Env:     envVars,
	})
	if execErr != nil {
		return SandboxExecResult{}, execErr
	}

	after := snapshotDirMtimes(outDir)
	var newFiles []string
	for rel, mt := range after {
		if prev, ok := before[rel]; !ok || prev != mt {
			newFiles = append(newFiles, "out/"+rel)
		}
	}
	sort.Strings(newFiles)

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

func prepareSandboxCommand(workDir string, req SandboxExecRequest) (cmdArgs []string, cleanup func(), err error) {
	if script := strings.TrimSpace(req.Script); script != "" {
		lang := strings.ToLower(cmp.Or(strings.TrimSpace(req.Lang), "python"))
		var ext, interp, subcmd string
		switch lang {
		case "python", "python3":
			ext, interp = ".py", "python3"
		case "sh", "bash":
			ext, interp = ".sh", "sh"
		case "ts", "typescript", "js", "javascript":
			ext, interp, subcmd = ".ts", "bun", "run"
		default:
			return nil, nil, newErr(fmt.Sprintf("unsupported script lang %q (use python, ts, or sh)", req.Lang), http.StatusBadRequest)
		}
		name := ".fleet_run_" + randomScriptTag() + ext
		hostScript := filepath.Join(workDir, name)
		if wErr := os.WriteFile(hostScript, []byte(req.Script), 0o644); wErr != nil {
			return nil, nil, wErr
		}
		if subcmd != "" {
			return []string{interp, subcmd, "/work/" + name}, func() { _ = os.Remove(hostScript) }, nil
		}
		return []string{interp, "/work/" + name}, func() { _ = os.Remove(hostScript) }, nil
	}
	command := strings.TrimSpace(req.Command)
	if command == "" {
		return nil, nil, newErr("either script or command is required", http.StatusBadRequest)
	}
	return []string{"sh", "-c", command}, nil, nil
}

// BuildImages ensures the offline network exists and builds a single-stage sandbox OCI image with BuildKit layer caching.
func (m *SandboxManager) BuildImages(ctx context.Context, cfg SandboxConfig, rebuildBase bool) (SandboxBuildResult, error) {
	norm := normalizeSandboxConfig(cfg)
	if err := validateSandboxPackages(norm); err != nil {
		return SandboxBuildResult{}, err
	}
	if err := m.runner.SystemStatus(ctx); err != nil {
		return SandboxBuildResult{}, err
	}
	if _, err := m.runner.EnsureNetwork(ctx, norm.Network, DefaultSandboxSubnet); err != nil {
		return SandboxBuildResult{}, err
	}
	if err := os.MkdirAll(m.rootDir, 0o755); err != nil {
		return SandboxBuildResult{}, err
	}
	tmpDir, err := os.MkdirTemp(m.rootDir, ".build-*")
	if err != nil {
		return SandboxBuildResult{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	cfBody, err := RenderCustomContainerfile("", norm.Profiles, norm.ExtraAptPackages, norm.ExtraPipPackages)
	if err != nil {
		return SandboxBuildResult{}, err
	}
	cfPath := filepath.Join(tmpDir, "Containerfile")
	if err := os.WriteFile(cfPath, []byte(cfBody), 0o644); err != nil {
		return SandboxBuildResult{}, err
	}
	buildMemMB := max(norm.MemoryMB, 4096)
	if len(norm.Profiles) > 0 {
		for _, p := range norm.Profiles {
			if p == "browser" || p == "office" {
				buildMemMB = max(buildMemMB, 6144)
				break
			}
		}
	}
	if _, err := m.runner.BuildImage(ctx, norm.Image, cfPath, tmpDir, max(norm.CPUs, 4), buildMemMB, rebuildBase); err != nil {
		return SandboxBuildResult{}, err
	}

	m.mu.Lock()
	var toStop []string
	for chID, act := range m.active {
		toStop = append(toStop, act.containerName)
		delete(m.active, chID)
	}
	m.mu.Unlock()
	for _, cName := range toStop {
		_ = m.runner.StopRemoveContainer(ctx, cName)
	}

	return SandboxBuildResult{
		BaseImage:        defaultSandboxUpstreamOS,
		Image:            norm.Image,
		Network:          norm.Network,
		BaseRebuilt:      rebuildBase,
		Profiles:         append([]string(nil), norm.Profiles...),
		ExtraAptPackages: append([]string(nil), norm.ExtraAptPackages...),
		ExtraPipPackages: append([]string(nil), norm.ExtraPipPackages...),
	}, nil
}

// Reset stops/removes any active container for channelID and optionally clears /work/out and temp files.
func (m *SandboxManager) Reset(ctx context.Context, channelID string, clearOutput bool) error {
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")
	cName := "fleet-sb-" + SanitizeFileName(channelID)

	m.mu.Lock()
	if act, ok := m.active[channelID]; ok {
		cName = act.containerName
		delete(m.active, channelID)
	}
	m.mu.Unlock()

	_ = m.runner.StopRemoveContainer(ctx, cName)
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

// ReapIdle stops and removes active sandbox containers when idle for >= idleMinutes.
func (m *SandboxManager) ReapIdle(ctx context.Context, idleMinutes int) {
	if idleMinutes <= 0 {
		idleMinutes = DefaultSandboxIdleMinutes
	}
	threshold := time.Duration(idleMinutes) * time.Minute
	m.mu.Lock()
	var expired []string
	for chID, act := range m.active {
		if act.inFlight > 0 || time.Since(act.lastUsed) < threshold {
			continue
		}
		expired = append(expired, act.containerName)
		delete(m.active, chID)
	}
	m.mu.Unlock()
	for _, cName := range expired {
		_ = m.runner.StopRemoveContainer(ctx, cName)
	}
}

// Close stops and removes all active sandbox containers during shutdown.
func (m *SandboxManager) Close(ctx context.Context) {
	m.mu.Lock()
	var toStop []string
	for chID, act := range m.active {
		toStop = append(toStop, act.containerName)
		delete(m.active, chID)
	}
	m.mu.Unlock()
	for _, cName := range toStop {
		_ = m.runner.StopRemoveContainer(ctx, cName)
	}
}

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
