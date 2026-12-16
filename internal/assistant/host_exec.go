package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

// HostExecRequest describes one Seatbelt-sandboxed command execution on the owner host.
type HostExecRequest struct {
	WorkDir          string   `json:"work_dir"`
	Command          string   `json:"command,omitempty"`
	Argv             []string `json:"argv,omitempty"`
	WritablePaths    []string `json:"writable_paths,omitempty"`
	DeniedPaths      []string `json:"denied_paths,omitempty"`
	AllowedHosts     []string `json:"allowed_hosts,omitempty"`
	AllowNetwork     bool     `json:"allow_network,omitempty"`
	TimeoutSec       int      `json:"timeout_sec,omitempty"`
	EgressProxyPort  int      `json:"-"`
	ApprovalID       string   `json:"approval_id,omitempty"`
	ApprovalTicket   string   `json:"approval_ticket,omitempty"`
	ApprovalArgsJSON string   `json:"approval_args_json,omitempty"`
}

// HostExecResult holds stdout/stderr, exit code, and sandboxing metadata from host_exec.
type HostExecResult struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated,omitempty"`
	Sandboxed bool   `json:"sandboxed"`
	ViaSocket bool   `json:"via_socket,omitempty"`
}

// HostExecRunner abstracts macOS Seatbelt host execution for socket bridging and unit tests.
type HostExecRunner interface {
	Available(ctx context.Context) error
	ExecHost(ctx context.Context, req HostExecRequest) (HostExecResult, error)
}

func hostExecToolSpec() ToolSpec {
	return makeToolSpec("host_exec", "Run a quick command on the lighthouse host ONLY inside a macOS Seatbelt sandbox (direct user chat only; secret paths are kernel-denied). Prefer argv without shell for Tier-0 read-only checks. IMPORTANT: writable=true ONLY allows writes to /tmp and configured read_write host_access mounts — Seatbelt kernel-denies writes to /opt/homebrew, ~/.local/bin, ~/.nvm, unmounted repos, and LaunchAgents, so NEVER use host_exec for package installs/upgrades (use fleet_spawn_agent on the lighthouse) or assistant.json edits (use assistant_config_update).", schemaObj(map[string]any{
		"argv": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Direct command + args without shell (e.g. [\"git\",\"status\"]); eligible for auto-allow when auto_allow_read_exec is enabled",
		},
		"command":     strProp("Shell command via /bin/sh -c (alternative to argv; always requires HITL approval)"),
		"mount":       strProp("Optional host_access mount name for working directory"),
		"subpath":     strProp("Optional relative subdirectory inside mount"),
		"writable":    boolProp("Allow writes strictly inside /tmp and configured read_write host_access mounts (always requires HITL approval; does NOT unlock /opt/homebrew, ~/.local/bin, ~/.nvm, or LaunchAgents)"),
		"network":     boolProp("Allow outbound network access (always requires HITL approval; does not relax the Seatbelt write jail)"),
		"timeout_sec": intProp("Execution timeout in seconds (default 30, max 120)"),
		"purpose":     strProp("Required short explanation of why this host command is needed (shown in approval card, notifications, and grant log)"),
		"reason":      strProp("Optional extra detail shown in the approval card"),
	}, "purpose"))
}

func sbplQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

func validateSBPLPath(p string) error {
	if strings.ContainsAny(p, "\x00\r\n") {
		return newErr("invalid control character in sandbox path", http.StatusBadRequest)
	}
	return nil
}

func appendCanonicalPathForms(dst []string, seen map[string]struct{}, p string) []string {
	clean, resolved := canonicalizeHostPath(p)
	for _, cand := range []string{clean, resolved} {
		if cand == "" {
			continue
		}
		if _, ok := seen[cand]; ok {
			continue
		}
		seen[cand] = struct{}{}
		dst = append(dst, cand)
	}
	return dst
}

// BuildSeatbeltProfile generates a deny-default macOS Seatbelt (.sb) profile for CLI tools:
// allows minimal process/sysctl/Mach lookup and reads on non-denied paths, restricts writes to
// /dev/{null,zero,tty,dtracehelper}, /tmp, /private/tmp, and WritablePaths, restricts outbound
// network unless AllowNetwork is set, and denies DeniedPaths LAST (last-match-wins).
func BuildSeatbeltProfile(req HostExecRequest) (string, error) {
	for _, p := range req.WritablePaths {
		if err := validateSBPLPath(p); err != nil {
			return "", err
		}
	}
	for _, p := range req.DeniedPaths {
		if err := validateSBPLPath(p); err != nil {
			return "", err
		}
	}
	if req.AllowNetwork && (req.EgressProxyPort <= 0 || req.EgressProxyPort > 65535) {
		return "", newErr("allow_network requires a valid local egress proxy port", http.StatusBadRequest)
	}

	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(deny default)\n")
	b.WriteString("(allow process-exec)\n")
	b.WriteString("(allow process-fork)\n")
	b.WriteString("(allow signal (target self))\n")
	b.WriteString("(allow sysctl-read)\n")
	b.WriteString("(allow file-ioctl\n")
	for _, dev := range []string{"/dev/null", "/dev/zero", "/dev/tty", "/dev/dtracehelper"} {
		fmt.Fprintf(&b, "  (literal %s)\n", sbplQuote(dev))
	}
	b.WriteString(")\n")
	// Minimal safe Mach/shm lookups for CLI tools; explicitly omit SecurityServer, launchd, and AppleEvents.
	b.WriteString("(allow mach-lookup\n")
	for _, svc := range []string{
		"com.apple.system.logger",
		"com.apple.system.notification_center",
		"com.apple.system.opendirectoryd.libinfo",
		"com.apple.system.DirectoryService.libinfo_v1",
		"com.apple.bsd.dirhelper",
		"com.apple.cfprefsd.agent",
		"com.apple.cfprefsd.daemon",
		"com.apple.logd",
		"com.apple.diagnosticd",
	} {
		fmt.Fprintf(&b, "  (global-name %s)\n", sbplQuote(svc))
	}
	b.WriteString(")\n")
	b.WriteString("(allow ipc-posix-shm-read*\n")
	b.WriteString("  (ipc-posix-name \"apple.shm.notification_center\")\n")
	b.WriteString("  (ipc-posix-name-prefix \"apple.cfprefs.\")\n")
	b.WriteString(")\n")
	b.WriteString("(allow file-read*)\n")
	b.WriteString("(allow file-write*\n")
	for _, dev := range []string{"/dev/null", "/dev/zero", "/dev/tty", "/dev/dtracehelper"} {
		fmt.Fprintf(&b, "  (literal %s)\n", sbplQuote(dev))
	}
	b.WriteString("  (subpath \"/tmp\")\n")
	b.WriteString("  (subpath \"/private/tmp\")\n")

	writeSeen := make(map[string]struct{}, len(req.WritablePaths)*2)
	var writeForms []string
	for _, wp := range req.WritablePaths {
		writeForms = appendCanonicalPathForms(writeForms, writeSeen, wp)
	}
	appendSBPLPathRules(&b, writeForms)
	b.WriteString(")\n")

	appendSBPLNetworkRules(&b, req)

	denySeen := make(map[string]struct{}, len(req.DeniedPaths)*2)
	var denyForms []string
	for _, dp := range req.DeniedPaths {
		denyForms = appendCanonicalPathForms(denyForms, denySeen, dp)
	}
	if len(denyForms) > 0 {
		b.WriteString("(deny file-read*\n")
		appendSBPLPathRules(&b, denyForms)
		b.WriteString(")\n")
		b.WriteString("(deny file-write*\n")
		appendSBPLPathRules(&b, denyForms)
		b.WriteString(")\n")
	}
	return b.String(), nil
}

func appendSBPLPathRules(b *strings.Builder, pathsList []string) {
	for _, p := range pathsList {
		q := sbplQuote(p)
		fmt.Fprintf(b, "  (literal %s)\n  (subpath %s)\n", q, q)
	}
}

func appendSBPLNetworkRules(b *strings.Builder, req HostExecRequest) {
	b.WriteString("(deny network*)\n")
	if !req.AllowNetwork {
		return
	}
	// Route all allowed host_exec outbound traffic exclusively through the ephemeral localhost EgressProxy,
	// blocking 10.213.0.1:443, all mesh/private/direct IPs, other localhost ports, and Unix sockets.
	fmt.Fprintf(b, "(allow network-outbound (remote tcp %s))\n", sbplQuote("localhost:"+strconv.Itoa(req.EgressProxyPort)))
}

// LocalHostExecRunner executes host_exec commands locally inside macOS sandbox-exec.
type LocalHostExecRunner struct {
	proxyFactory func(allowedHosts []string) (*EgressProxy, error)
}

// NewLocalHostExecRunner returns a LocalHostExecRunner backed by /usr/bin/sandbox-exec.
func NewLocalHostExecRunner() *LocalHostExecRunner { return &LocalHostExecRunner{} }

func findSeatbeltBinary() string {
	if fi, err := os.Stat("/usr/bin/sandbox-exec"); err == nil && !fi.IsDir() {
		return "/usr/bin/sandbox-exec"
	}
	if p, err := exec.LookPath("sandbox-exec"); err == nil {
		return p
	}
	return ""
}

// Available verifies that a supported kernel sandbox binary (macOS sandbox-exec or Linux bwrap) is present.
func (r *LocalHostExecRunner) Available(_ context.Context) error {
	switch runtime.GOOS {
	case "darwin":
		if findSeatbeltBinary() == "" {
			return newErr("macOS sandbox-exec binary not found; refusing unsandboxed host_exec", http.StatusServiceUnavailable)
		}
		return nil
	case "linux":
		if findBwrapBinary() == "" {
			return newErr("Linux bubblewrap (bwrap) binary not found; refusing unsandboxed host_exec", http.StatusServiceUnavailable)
		}
		return nil
	default:
		return newErr("host_exec sandboxing is only supported on macOS and Linux", http.StatusServiceUnavailable)
	}
}

func buildSanitizedHostEnv() []string {
	home, _ := os.UserHomeDir()
	username := ""
	if u, err := user.Current(); err == nil && u.Username != "" {
		username = u.Username
	} else {
		username = strings.TrimSpace(os.Getenv("USER"))
	}
	pathList := []string{}
	if home != "" {
		pathList = append(pathList, filepath.Join(home, ".local", "bin"))
	}
	pathList = append(pathList, paths.StandardPathEnv)

	env := []string{
		"PATH=" + paths.MergePathEnv(pathList...),
		"TMPDIR=/tmp",
		"LANG=en_US.UTF-8",
		"LC_ALL=en_US.UTF-8",
		"TERM=dumb",
		"NO_COLOR=1",
		"GIT_TERMINAL_PROMPT=0",
	}
	if home != "" {
		env = append(env, "HOME="+home)
	}
	if username != "" {
		env = append(env, "USER="+username, "LOGNAME="+username)
	}
	return env
}

func (r *LocalHostExecRunner) startEgressProxy(req HostExecRequest) (*EgressProxy, error) {
	if !req.AllowNetwork {
		return nil, nil
	}
	if r.proxyFactory != nil {
		return r.proxyFactory(req.AllowedHosts)
	}
	return StartEgressProxy("127.0.0.1:0", req.AllowedHosts, nil)
}

func appendHostProxyEnv(env []string, proxyURL string) []string {
	return append(env,
		"HTTP_PROXY="+proxyURL,
		"HTTPS_PROXY="+proxyURL,
		"ALL_PROXY="+proxyURL,
		"http_proxy="+proxyURL,
		"https_proxy="+proxyURL,
		"all_proxy="+proxyURL,
		"NO_PROXY=",
		"no_proxy=",
	)
}

func scrubHostProxyToken(s string, px *EgressProxy) string {
	if px == nil || s == "" {
		return s
	}
	if u := px.ProxyURL(); u != "" {
		s = strings.ReplaceAll(s, u, "[redacted-proxy-url]")
	}
	if px.token != "" {
		s = strings.ReplaceAll(s, px.token, "[redacted]")
	}
	return s
}

// ExecHost runs req inside macOS Seatbelt (or Linux bubblewrap) with sanitized environment, timeout kill, and capped output.
func (r *LocalHostExecRunner) ExecHost(ctx context.Context, req HostExecRequest) (HostExecResult, error) {
	if err := r.Available(ctx); err != nil {
		return HostExecResult{}, err
	}
	if runtime.GOOS == "linux" {
		return r.execHostLinux(ctx, req)
	}
	sbBin := findSeatbeltBinary()
	if (req.Command == "" && len(req.Argv) == 0) || (req.Command != "" && len(req.Argv) > 0) {
		return HostExecResult{}, newErr("exactly one of command or argv is required", http.StatusBadRequest)
	}
	px, err := r.startEgressProxy(req)
	if err != nil {
		return HostExecResult{}, fmt.Errorf("start host_exec egress proxy: %w", err)
	}
	if px != nil {
		defer func() { _ = px.Close() }()
		req.EgressProxyPort = px.Port()
	}
	profile, err := BuildSeatbeltProfile(req)
	if err != nil {
		return HostExecResult{}, err
	}
	workDir := strings.TrimSpace(req.WorkDir)
	if workDir == "" {
		workDir, _ = os.UserHomeDir()
	}
	if fi, sErr := os.Stat(workDir); sErr != nil || !fi.IsDir() {
		return HostExecResult{}, newErr(fmt.Sprintf("host_exec working directory %q does not exist", workDir), http.StatusBadRequest)
	}

	timeoutSec := min(max(cmp.Or(req.TimeoutSec, DefaultHostExecTimeoutSec), 1), MaxHostExecTimeoutSec)
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	args := []string{"-p", profile, "--"}
	if len(req.Argv) > 0 {
		args = append(args, req.Argv...)
	} else {
		args = append(args, "/bin/sh", "-c", req.Command)
	}

	cmd := exec.CommandContext(runCtx, sbBin, args...)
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

func (e *Engine) resolveHostExecWorkDir(cfg HostAccessConfig, mountName, subpath string) (string, error) {
	denied := hostDeniedPaths(e.stateRoot)
	var workDir string
	if mountName != "" {
		_, _, full, err := resolveHostMountPath(cfg, e.stateRoot, mountName, cmp.Or(subpath, "."), false, true)
		if err != nil {
			return "", err
		}
		workDir = full
	} else {
		if subpath != "" {
			return "", newErr("mount is required when subpath is specified", http.StatusBadRequest)
		}
		if len(cfg.Paths) > 0 {
			workDir = ResolveVaultRoot(cfg.Paths[0].Path, "")
		} else {
			workDir, _ = os.UserHomeDir()
		}
	}
	if isDeniedHostPath(workDir, denied) {
		return "", newErr("host_exec working directory is blocked by secret policy", http.StatusForbidden)
	}
	return workDir, nil
}

func collectHostWritablePaths(cfg HostAccessConfig, stateRoot string) ([]string, error) {
	denied := hostDeniedPaths(stateRoot)
	var writable []string
	for _, m := range cfg.Paths {
		if m.Mode != HostPathModeReadWrite {
			continue
		}
		root := ResolveVaultRoot(m.Path, "")
		if isDeniedHostPath(root, denied) {
			continue
		}
		writable = append(writable, root)
	}
	if len(writable) == 0 {
		return nil, newErr("writable=true requested, but no read_write host_access mounts are configured", http.StatusBadRequest)
	}
	return writable, nil
}

type hostExecApprovalMeta struct {
	Tier           string `json:"tier"`
	Mount          string `json:"mount,omitempty"`
	WorkDir        string `json:"work_dir,omitempty"`
	Writable       bool   `json:"writable"`
	Network        bool   `json:"network"`
	CommandPreview string `json:"command_preview"`
	Purpose        string `json:"purpose"`
}

func formatHostExecCommandPreview(argv []string, command string) string {
	cmdText := strings.TrimSpace(command)
	if len(argv) > 0 {
		cmdText = strings.Join(argv, " ")
	}
	return truncateText(cmdText, 120)
}

func formatHostExecSummary(meta hostExecApprovalMeta) string {
	flags := []string{cmp.Or(meta.Tier, "tier1"), "ro", "offline"}
	if meta.Writable {
		flags[1] = "rw"
	}
	if meta.Network {
		flags[2] = "net"
	}
	loc := cmp.Or(meta.Mount, meta.WorkDir)
	summary := fmt.Sprintf("Run host_exec [%s] in %s: %s", strings.Join(flags, ","), loc, truncateText(meta.CommandPreview, 80))
	if meta.Purpose != "" {
		summary += " — Purpose: " + truncateText(meta.Purpose, 60)
	}
	return summary
}

func buildHostExecApprovalArgsJSON(args map[string]any, rawArgs string, meta hostExecApprovalMeta) string {
	enriched := make(map[string]any, len(args)+1)
	maps.Copy(enriched, args)
	enriched["_host_exec_meta"] = meta
	if b, err := json.Marshal(enriched); err == nil {
		return string(b)
	}
	return cmp.Or(rawArgs, "{}")
}

func extractHostExecApprovalMeta(argsJSON string) (hostExecApprovalMeta, bool) {
	var parsed map[string]any
	if json.Unmarshal([]byte(cmp.Or(argsJSON, "{}")), &parsed) != nil || parsed == nil {
		return hostExecApprovalMeta{}, false
	}
	var meta hostExecApprovalMeta
	if rawMeta, ok := parsed["_host_exec_meta"]; ok && rawMeta != nil {
		if b, mErr := json.Marshal(rawMeta); mErr == nil {
			_ = json.Unmarshal(b, &meta)
		}
	}
	if meta.CommandPreview == "" {
		meta.CommandPreview = formatHostExecCommandPreview(strSliceArg(parsed, "argv"), strArg(parsed, "command"))
	}
	if meta.Purpose == "" {
		meta.Purpose = strings.TrimSpace(cmp.Or(strArg(parsed, "purpose"), strArg(parsed, "reason")))
	}
	if meta.Mount == "" {
		meta.Mount = strArg(parsed, "mount")
		if sub := strArg(parsed, "subpath"); sub != "" && meta.Mount != "" {
			meta.Mount += ":" + sub
		}
	}
	if meta.Tier == "" {
		meta.Writable = boolArg(parsed, "writable")
		meta.Network = boolArg(parsed, "network")
		meta.Tier = "tier1"
	}
	return meta, true
}

func (e *Engine) getHostExecRunner() HostExecRunner {
	e.cfgMu.RLock()
	r := e.hostExec
	e.cfgMu.RUnlock()
	if r != nil {
		return r
	}
	return NewLocalHostExecRunner()
}

func applyHostGitSafetyFlags(argv []string, tier0 bool) []string {
	if !tier0 || len(argv) == 0 || filepath.Base(argv[0]) != "git" {
		return argv
	}
	out := make([]string, 0, len(argv)+8)
	out = append(out, argv[0], "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "diff.external=", "-c", "core.pager=cat")
	return append(out, argv[1:]...)
}

func (e *Engine) execHostExecTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if err := ensureDirectChatHostTool(tctx); err != nil {
		return nil, err
	}
	if !tctx.Config.HostAccess.AllowExec {
		return nil, newErr("host_exec is disabled; enable host_access.allow_exec in Assistant Settings or Permissions", http.StatusForbidden)
	}
	if err := e.ensureOwnerHostExecAllowed(); err != nil {
		return nil, err
	}
	purpose := strings.TrimSpace(strArg(args, "purpose"))
	if purpose == "" {
		return nil, newErr("purpose is required for host_exec", http.StatusBadRequest)
	}
	argv := strSliceArg(args, "argv")
	command := strArg(args, "command")
	if (command == "" && len(argv) == 0) || (command != "" && len(argv) > 0) {
		return nil, newErr("provide either argv or command (not both)", http.StatusBadRequest)
	}
	mountName := strArg(args, "mount")
	subpath := strArg(args, "subpath")
	workDir, err := e.resolveHostExecWorkDir(tctx.Config.HostAccess, mountName, subpath)
	if err != nil {
		return nil, err
	}
	writable := boolArg(args, "writable")
	network := boolArg(args, "network")
	var writablePaths []string
	if writable {
		writablePaths, err = collectHostWritablePaths(tctx.Config.HostAccess, e.stateRoot)
		if err != nil {
			return nil, err
		}
	}

	readOnlyTier0Equiv := len(argv) > 0 && command == "" && !writable && !network &&
		isSafeReadOnlyArgv(argv, tctx.Config.HostAccess.AllowedReadCommands)
	tierLabel := "tier1"
	if readOnlyTier0Equiv {
		tierLabel = "tier0"
	}
	mountDisplay := mountName
	if subpath != "" && mountDisplay != "" {
		mountDisplay += ":" + subpath
	}
	cmdPreview := formatHostExecCommandPreview(argv, command)
	meta := hostExecApprovalMeta{
		Tier:           tierLabel,
		Mount:          mountDisplay,
		WorkDir:        workDir,
		Writable:       writable,
		Network:        network,
		CommandPreview: cmdPreview,
		Purpose:        truncateText(purpose, 240),
	}

	tier0, err := e.authorizeHostExec(args, rawArgs, tctx, meta, readOnlyTier0Equiv)
	if err != nil {
		return nil, err
	}

	execArgv := applyHostGitSafetyFlags(argv, tier0)

	timeoutSec := intArg(args, "timeout_sec", tctx.Config.HostAccess.ExecTimeoutSec)
	timeoutSec = min(max(cmp.Or(timeoutSec, DefaultHostExecTimeoutSec), 1), MaxHostExecTimeoutSec)
	res, err := e.getHostExecRunner().ExecHost(ctx, HostExecRequest{
		WorkDir:          workDir,
		Command:          command,
		Argv:             execArgv,
		WritablePaths:    writablePaths,
		DeniedPaths:      hostDeniedPaths(e.stateRoot),
		AllowNetwork:     network,
		TimeoutSec:       timeoutSec,
		ApprovalID:       tctx.ApprovalID,
		ApprovalTicket:   tctx.ApprovalTicket,
		ApprovalArgsJSON: cmp.Or(tctx.ApprovalArgsJSON, rawArgs),
	})
	if err != nil {
		return nil, err
	}
	res.Stdout = e.scrubKnownSecrets(res.Stdout)
	res.Stderr = e.scrubKnownSecrets(res.Stderr)
	return res, nil
}

// ownerHostExecDisabledMsg tells the model and the owner how to re-enable host_exec when owner policy disables it.
const ownerHostExecDisabledMsg = "host_exec is disabled by owner policy (owner_host_exec=false); do not retry. " +
	"The owner can enable it in Assistant Permissions > Boundary & Grants (Owner Host Exec) " +
	"or with `fleet assistant setup --owner-host-exec=true`"

// ensureOwnerHostExecAllowed fails before any HITL approval card when the owner policy disables owner_host_exec.
// In user-space mode `fleet serve` still enforces the capability on /rpc/v1/host/exec; this check only avoids asking
// the owner to approve a call that the server would reject. When the policy cannot be read, the server decides.
func (e *Engine) ensureOwnerHostExecAllowed() error {
	if !e.isUserSpaceMode() {
		return nil
	}
	pol, ok := e.effectiveOwnerPolicy()
	if !ok || pol.Capabilities.OwnerHostExec {
		return nil
	}
	return newErr(ownerHostExecDisabledMsg, http.StatusForbidden)
}

func (e *Engine) authorizeHostExec(args map[string]any, rawArgs string, tctx *toolExecContext, meta hostExecApprovalMeta, readOnlyTier0Equiv bool) (bool, error) {
	if isApprovedReplay(tctx) {
		return readOnlyTier0Equiv, nil
	}
	dec := e.EvaluateHITL(tctx.Config, tctx, "host_exec", "host_exec")
	if dec.Action == hitlActionDeny {
		return false, newErr("action host_exec (host_exec) is denied by HITL policy", http.StatusForbidden)
	}
	return false, &approvalRequiredError{
		ToolName:    "host_exec",
		Summary:     formatHostExecSummary(meta),
		RiskLevel:   "host_exec",
		ArgsJSON:    buildHostExecApprovalArgsJSON(args, rawArgs, meta),
		HITLReason:  dec.Reason,
		HITLRule:    dec.Rule,
		EffectClass: dec.EffectClass,
	}
}
