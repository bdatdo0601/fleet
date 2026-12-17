// Package session provides native Go session management for claude, agy, and codex across Rex and tmux.
package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

// Harness identifiers for managed terminal sessions.
const (
	HarnessClaude = "claude"
	HarnessAgy    = "agy"
	HarnessCodex  = "codex"
)

// Policy controls approval/sandbox flags when launching or resuming a session.
type Policy string

const (
	PolicyBypass Policy = "bypass"
	PolicyAuto   Policy = "auto"
	PolicySafe   Policy = "safe"
)

// Spec defines per-harness constants and launch rules.
type Spec struct {
	Name               string
	DisplayName        string
	Prefix             string
	Binary             string
	PaneOption         string
	ExitOption         string
	ManagedOption      string
	RequiresTranscript bool
	UsesExternalHook   bool
}

var (
	// ErrTmuxRequired is returned when tmux is needed for a session operation but not found on PATH.
	ErrTmuxRequired = errors.New("tmux is required (macOS: brew install tmux)")

	nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	uuidRE = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)
	agyRE  = regexp.MustCompile(`(^|[\s/])(agy|antigravity)([\s]|$)`)
	cdxRE  = regexp.MustCompile(`(^|[\s/])codex([\s]|$)`)
)

// NormalizeHarness maps CLI harness names/aliases to canonical session harness names.
func NormalizeHarness(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude":
		return HarnessClaude, true
	case "agy", "antigravity":
		return HarnessAgy, true
	case "codex":
		return HarnessCodex, true
	default:
		return "", false
	}
}

// GetSpec returns the Spec for a canonical or aliased harness name.
func GetSpec(raw string) (Spec, error) {
	h, ok := NormalizeHarness(raw)
	if !ok {
		return Spec{}, fmt.Errorf("unknown harness %q (expected claude, agy, or codex)", raw)
	}
	switch h {
	case HarnessClaude:
		return Spec{
			Name:               HarnessClaude,
			DisplayName:        "Claude",
			Prefix:             "claude-",
			Binary:             "claude",
			PaneOption:         "@claude_session",
			ExitOption:         "@claude_exit_option",
			ManagedOption:      "@claude_managed",
			RequiresTranscript: true,
		}, nil
	case HarnessAgy:
		return Spec{
			Name:             HarnessAgy,
			DisplayName:      "agy",
			Prefix:           "agy-",
			Binary:           "agy",
			PaneOption:       "@agy_session",
			ExitOption:       "@agy_exit_option",
			ManagedOption:    "@agy_managed",
			UsesExternalHook: true,
		}, nil
	default:
		return Spec{
			Name:             HarnessCodex,
			DisplayName:      "Codex",
			Prefix:           "codex-",
			Binary:           "codex",
			PaneOption:       "@codex_session",
			ExitOption:       "@codex_exit_option",
			ManagedOption:    "@codex_managed",
			UsesExternalHook: true,
		}, nil
	}
}

// ParsePolicy validates and normalizes a session policy string.
func ParsePolicy(raw string, def Policy) (Policy, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "" {
		return def, nil
	}
	switch Policy(p) {
	case PolicyBypass, PolicyAuto, PolicySafe:
		return Policy(p), nil
	default:
		return "", fmt.Errorf("invalid policy %q (expected auto, bypass, or safe)", raw)
	}
}

// ValidateName checks that name is safe for tmux/Rex session naming.
func ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return errors.New("invalid name; use letters, digits, underscores and hyphens, starting with a letter or digit")
	}
	return nil
}

// ValidateUUID checks that id is a valid UUID conversation/session identifier.
func ValidateUUID(id string) error {
	if !uuidRE.MatchString(id) {
		return errors.New("invalid conversation ID; expected a UUID")
	}
	return nil
}

// MatchesProcess reports whether a process command line belongs to the harness binary itself.
func (s Spec) MatchesProcess(cmdLine string) bool {
	trimmed := strings.TrimSpace(cmdLine)
	if trimmed == "" || strings.Contains(trimmed, "__rex-run") || strings.Contains(trimmed, "__exec-prompt") {
		return false
	}
	switch s.Name {
	case HarnessClaude:
		return strings.Contains(trimmed, "claude") && !strings.Contains(trimmed, "claude-session")
	case HarnessAgy:
		return agyRE.MatchString(trimmed) && !strings.Contains(trimmed, "agy-session")
	case HarnessCodex:
		return cdxRE.MatchString(trimmed) && !strings.Contains(trimmed, "codex-session") && !strings.Contains(trimmed, "app-server")
	default:
		return false
	}
}

// AugmentedPath returns basePath with standard user/Homebrew bin directories appended if present.
func AugmentedPath(basePath, home string) string {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	parts := []string{}
	if basePath != "" {
		parts = append(parts, strings.Split(basePath, string(os.PathListSeparator))...)
	}
	cands := []string{
		filepath.Join(home, ".local", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/home/linuxbrew/.linuxbrew/bin",
	}
	for _, dir := range cands {
		if dir == "" || slices.Contains(parts, dir) {
			continue
		}
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			parts = append(parts, dir)
		}
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

func withEnvPath(environ []string, pathEnv string) []string {
	out := make([]string, 0, len(environ)+1)
	replaced := false
	for _, kv := range environ {
		if strings.HasPrefix(kv, "PATH=") {
			if !replaced {
				out = append(out, "PATH="+pathEnv)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, "PATH="+pathEnv)
	}
	return out
}

func lookPathWithEnv(name, pathEnv string) (string, error) {
	if strings.Contains(name, string(os.PathSeparator)) {
		return filepath.Abs(name)
	}
	for dir := range strings.SplitSeq(pathEnv, string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return filepath.Abs(cand)
		}
	}
	return exec.LookPath(name)
}

func resolveSelfBin(override string) string {
	if override != "" {
		if abs, err := filepath.Abs(override); err == nil {
			return abs
		}
		return override
	}
	if v := strings.TrimSpace(os.Getenv("FLEET_SESSION_SELF_BIN")); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		if abs, aErr := filepath.Abs(exe); aErr == nil {
			return abs
		}
		return exe
	}
	return paths.LauncherPath()
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func stateRootFor(harness string) string {
	// Respect legacy XDG_STATE_HOME/<harness>-session lock/rex layout if FLEET_SESSION_LEGACY_STATE=1,
	// otherwise use paths.SessionStateDir(harness).
	if os.Getenv("FLEET_SESSION_LEGACY_STATE") == "1" {
		return filepath.Join(paths.LocalStateRoot(), harness+"-session")
	}
	return paths.SessionStateDir(harness)
}

func upgradeLockPath(harness string) string {
	return filepath.Join(stateRootFor(harness), "upgrade.lock")
}

func rexStateDir(harness string) string {
	return filepath.Join(stateRootFor(harness), "rex")
}

func resumeGraceTenths() int {
	raw := strings.TrimSpace(os.Getenv("AGY_SESSION_RESUME_GRACE_TENTHS"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("FLEET_SESSION_RESUME_GRACE_TENTHS"))
	}
	if raw == "" {
		return 10
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 10
	}
	return n
}

func buildClaudeSettingsJSON(selfBin string, disabledMCPServers []string) (string, error) {
	hookCmd := shellQuote(selfBin) + " session claude __hook"
	payload := map[string]any{
		"hooks": map[string]any{
			"SessionStart": []any{
				map[string]any{
					"hooks": []any{
						map[string]any{
							"type":    "command",
							"command": hookCmd,
						},
					},
				},
			},
		},
	}
	if len(disabledMCPServers) > 0 {
		payload["disabledMcpjsonServers"] = disabledMCPServers
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func buildClaudeArgs(name, directory, selfBin, resumeID, prompt string, pol Policy) ([]string, error) {
	var disabledMCP []string
	if strings.TrimSpace(directory) != "" {
		disabledMCP = DiscoverUnapprovedClaudeMCPServers(directory)
	}
	settingsJSON, err := buildClaudeSettingsJSON(selfBin, disabledMCP)
	if err != nil {
		return nil, err
	}
	var args []string
	switch pol {
	case PolicySafe:
		args = append(args, "--permission-mode", "manual")
	case PolicyBypass:
		args = append(args, "--dangerously-skip-permissions")
	default:
		args = append(args, "--permission-mode", "auto")
	}
	args = append(args, "--remote-control", name, "--settings", settingsJSON)
	if resumeID != "" {
		args = append(args, "--resume", resumeID)
	}
	if prompt != "" {
		args = append(args, "--", prompt)
	}
	return args, nil
}

const agyAutoSettingsJSON = `{"enableTerminalSandbox":true,"toolPermission":"proceed-in-sandbox"}`

func buildAgyArgs(resumeID, prompt string, pol Policy) []string {
	var args []string
	switch pol {
	case PolicySafe:
		args = append(args, "--sandbox", "--mode", "plan")
	case PolicyBypass:
		args = append(args, "--dangerously-skip-permissions")
	default:
		// --mode auto is unavailable on business/enterprise Google accounts and silently downgrades to manual default mode.
		// Use accept-edits + sandboxed tool execution instead, which works across personal and work accounts.
		args = append(args, "--mode", "accept-edits", "--sandbox", "--settings", agyAutoSettingsJSON)
	}
	args = append(args, "--remote-control")
	if resumeID != "" {
		args = append(args, "--conversation", resumeID)
	}
	if prompt != "" {
		args = append(args, "--prompt-interactive="+prompt)
	}
	return args
}

const (
	codexHookTrustFlag  = "--dangerously-bypass-hook-trust"
	codexRemoteFlag     = "--remote"
	codexRemoteUnixAddr = "unix://"
	codexProbeTimeout   = 3 * time.Second
)

// CodexAppServerControlSock returns the path to the local Codex app-server control socket.
func CodexAppServerControlSock() string {
	codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexHome == "" {
		home, _ := os.UserHomeDir()
		if home == "" {
			return ""
		}
		codexHome = filepath.Join(home, ".codex")
	}
	return filepath.Join(codexHome, "app-server-control", "app-server-control.sock")
}

func codexHelpOutput(codexBin, pathEnv string) string {
	if strings.TrimSpace(codexBin) == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, codexBin, "--help")
	if pathEnv != "" {
		cmd.Env = withEnvPath(os.Environ(), pathEnv)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	return string(out)
}

func codexBypassHookTrustFromHelp(helpOut string) bool {
	if os.Getenv("FLEET_SKIP_AUTO_TRUST") == "1" {
		return false
	}
	return strings.Contains(helpOut, codexHookTrustFlag)
}

func codexAppServerSocketListening(sock string) bool {
	conn, err := net.DialTimeout("unix", sock, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func codexShouldUseRemoteDaemonFromHelp(helpOut string) bool {
	if os.Getenv("FLEET_CODEX_SKIP_REMOTE_CONTROL") == "1" || os.Getenv("FLEET_CODEX_NO_DAEMON") == "1" {
		return false
	}
	sock := CodexAppServerControlSock()
	if sock == "" || !codexAppServerSocketListening(sock) {
		return false
	}
	return strings.Contains(helpOut, codexRemoteFlag)
}

func buildCodexArgs(resumeID, prompt string, pol Policy, bypassHookTrust, useRemoteDaemon bool) []string {
	var args []string
	if resumeID != "" {
		args = append(args, "resume")
	}
	if useRemoteDaemon {
		args = append(args, codexRemoteFlag, codexRemoteUnixAddr)
	}
	if bypassHookTrust {
		args = append(args, codexHookTrustFlag)
	}
	switch pol {
	case PolicySafe:
		args = append(args, "-s", "workspace-write", "-a", "on-request")
	case PolicyBypass:
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	default:
		args = append(args, "--approve-for-me")
	}
	if resumeID != "" {
		if prompt != "" {
			args = append(args, "--", resumeID, prompt)
		} else {
			args = append(args, "--", resumeID)
		}
	} else if prompt != "" {
		args = append(args, "--", prompt)
	}
	return args
}

// ValidateRawSessionID verifies a harness session or conversation ID cannot inject CLI flags or path traversals.
func ValidateRawSessionID(id string) error {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || trimmed != id || strings.HasPrefix(trimmed, "-") || strings.Contains(trimmed, "..") {
		return fmt.Errorf("invalid session id %q", id)
	}
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' || r == ':' {
			continue
		}
		return fmt.Errorf("invalid character %q in session id %q", r, id)
	}
	return nil
}

type harnessLaunchOpts struct {
	Name       string
	Directory  string
	HarnessBin string
	PathEnv    string
	SelfBin    string
	ResumeID   string
	Prompt     string
	Policy     Policy
}

func buildHarnessArgs(spec Spec, opts harnessLaunchOpts) ([]string, error) {
	if opts.ResumeID != "" {
		if err := ValidateRawSessionID(opts.ResumeID); err != nil {
			return nil, err
		}
	}
	pol := cmp.Or(opts.Policy, PolicyAuto)
	switch spec.Name {
	case HarnessClaude:
		return buildClaudeArgs(opts.Name, opts.Directory, opts.SelfBin, opts.ResumeID, opts.Prompt, pol)
	case HarnessAgy:
		return buildAgyArgs(opts.ResumeID, opts.Prompt, pol), nil
	case HarnessCodex:
		helpOut := codexHelpOutput(opts.HarnessBin, opts.PathEnv)
		bypass := codexBypassHookTrustFromHelp(helpOut)
		useRemote := codexShouldUseRemoteDaemonFromHelp(helpOut)
		return buildCodexArgs(opts.ResumeID, opts.Prompt, pol, bypass, useRemote), nil
	default:
		return nil, fmt.Errorf("unsupported harness %q", spec.Name)
	}
}
