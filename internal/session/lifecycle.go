package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ErrDirectoryNotFound indicates that Start rejected the directory before launching a session.
var ErrDirectoryNotFound = errors.New("directory does not exist")

// ErrSessionExists indicates a session with the requested harness and name is already active.
var ErrSessionExists = errors.New("session already exists")

type sessionExistsError struct {
	harness string
	name    string
}

func (e sessionExistsError) Error() string {
	return fmt.Sprintf("session '%s' already exists. Attach with: fleet session %s attach %s", e.name, e.harness, e.name)
}

func (e sessionExistsError) Is(target error) bool {
	return target == ErrSessionExists
}

// StartOpts configures Start.
type StartOpts struct {
	Harness    string
	Name       string
	Directory  string
	UseRex     bool
	Worktree   bool
	NoWorktree bool
	Attach     bool
	ResumeID   string
	Model      string
	Policy     Policy
	Prompt     string
	SelfBin    string
	Stdout     io.Writer
	Stderr     io.Writer
}

func ensureCodexRemoteControl(codexBin string, stderr io.Writer) {
	if os.Getenv("FLEET_CODEX_SKIP_REMOTE_CONTROL") == "1" {
		return
	}
	stderr = cmp.Or(stderr, io.Discard)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, codexBin, "remote-control", "start").CombinedOutput()
	if err == nil {
		return
	}
	detail := strings.TrimSpace(string(out))
	if detail == "" {
		detail = err.Error()
	}
	_, _ = fmt.Fprintf(stderr, "fleet session codex: remote-control start failed: %s\n", detail)
	lower := strings.ToLower(detail)
	if strings.Contains(lower, "errored") || strings.Contains(lower, "409") || strings.Contains(lower, "already online") {
		_, _ = fmt.Fprintln(stderr, "Disable Remote Control in Codex Desktop (Settings -> Connections / Remote Control) so the shared CLI daemon can connect.")
	}
}

func writePromptTempFile(harness, name, prompt string) (string, error) {
	dir := filepath.Join(stateRootFor(harness), "prompts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, name+"-*.txt")
	if err != nil {
		return "", err
	}
	p := f.Name()
	if _, err := f.WriteString(prompt); err != nil {
		_ = f.Close()
		_ = os.Remove(p)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(p)
		return "", err
	}
	_ = os.Chmod(p, 0o600)
	return p, nil
}

func resolveDirectory(raw string) (string, error) {
	dir := strings.TrimSpace(raw)
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if dir == "~" {
				dir = home
			} else {
				dir = filepath.Join(home, dir[2:])
			}
		}
	}
	fi, err := os.Stat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%w: %s", ErrDirectoryNotFound, raw)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

func validateStartOpts(opts StartOpts) (Spec, string, error) {
	spec, err := GetSpec(opts.Harness)
	if err != nil {
		return Spec{}, "", err
	}
	if err := ValidateName(opts.Name); err != nil {
		return Spec{}, "", err
	}
	if opts.Worktree && opts.NoWorktree {
		return Spec{}, "", errors.New("--worktree and --no-worktree cannot be combined")
	}
	directory, err := resolveDirectory(opts.Directory)
	if err != nil {
		return Spec{}, "", err
	}
	if opts.ResumeID != "" {
		if err := ValidateUUID(opts.ResumeID); err != nil {
			return Spec{}, "", err
		}
	}
	if m := strings.TrimSpace(opts.Model); m != "" && strings.HasPrefix(m, "-") {
		return Spec{}, "", fmt.Errorf("invalid model %q", opts.Model)
	}
	if exists, _ := SessionExists(spec.Name, opts.Name); exists {
		return Spec{}, "", sessionExistsError{harness: spec.Name, name: opts.Name}
	}
	return spec, directory, nil
}

func prepareStartBackend(spec Spec, pathEnv string) (harnessBin string, err error) {
	if isUpgradeLockActive(upgradeLockPath(spec.Name)) {
		return "", errors.New("an upgrade is running; wait for it to finish before starting sessions")
	}
	harnessBin, err = lookPathWithEnv(spec.Binary, pathEnv)
	if err != nil {
		return "", fmt.Errorf("%s is required. Install %s and sign in first", spec.Binary, spec.DisplayName)
	}
	if !rexInstalled(pathEnv) {
		return "", ErrRexRequired
	}
	return harnessBin, nil
}

func effectiveStartPolicy(opts StartOpts) Policy {
	if opts.Policy != "" {
		return opts.Policy
	}
	if opts.Prompt != "" {
		return PolicySafe
	}
	return PolicyAuto
}

func prepareLaunchSetup(spec Spec, opts StartOpts, directory, self string) (string, Policy, error) {
	if shouldUseWorktree(opts) {
		var err error
		directory, err = ensureSessionWorktree(directory, opts.Name, opts.Stderr)
		if err != nil {
			return "", "", err
		}
	}
	if spec.Name == HarnessAgy {
		if err := EnsureAgyHook(self, ""); err != nil {
			return "", "", err
		}
	}
	pol := effectiveStartPolicy(opts)
	if os.Getenv("FLEET_SKIP_AUTO_TRUST") != "1" {
		if tErr := EnsureDirectoryTrusted(spec.Name, directory); tErr != nil {
			_, _ = fmt.Fprintf(opts.Stderr, "fleet session %s: warning: could not pre-trust %s: %v\n", spec.Name, directory, tErr)
		}
	}
	return directory, pol, nil
}

// Start launches a new detached or attached session in the Antigravity app (agy default) or Rex.
func Start(opts StartOpts) (string, error) {
	opts.Stdout = cmp.Or(opts.Stdout, io.Discard)
	opts.Stderr = cmp.Or(opts.Stderr, io.Discard)
	spec, directory, err := validateStartOpts(opts)
	if err != nil {
		return "", err
	}
	if spec.Name == HarnessAgy && !opts.UseRex && !opts.Worktree {
		if isUpgradeLockActive(upgradeLockPath(spec.Name)) {
			return "", errors.New("an upgrade is running; wait for it to finish before starting sessions")
		}
		if err := startAgyAppSession(opts, directory); err != nil {
			return "", err
		}
		return "app", nil
	}
	if spec.Name == HarnessAgy && !opts.UseRex && opts.Worktree {
		_, _ = fmt.Fprintln(opts.Stderr, "fleet session agy: --worktree uses Rex CLI backend because Antigravity app sessions bind by project.")
	}

	pathEnv := AugmentedPath(os.Getenv("PATH"), os.Getenv("HOME"))
	if _, err := prepareStartBackend(spec, pathEnv); err != nil {
		return "", err
	}
	self := resolveSelfBin(opts.SelfBin)
	directory, pol, err := prepareLaunchSetup(spec, opts, directory, self)
	if err != nil {
		return "", err
	}

	if err := startRexSession(spec, opts, directory, self, pathEnv, pol); err != nil {
		return "", err
	}
	return "rex", nil
}

func awaitRexSessionStart(spec Spec, opts StartOpts, directory string, pol Policy, sessionID, blockID string) error {
	expectsHook := rexExpectsImmediateSessionStart(spec, opts.Prompt, opts.ResumeID)
	if opts.Attach {
		if !expectsHook {
			writeRexReadyFile(rexReadyFilePath(spec, opts.Name))
			seedIdleRexResumeState(spec, opts.Name, opts.ResumeID, directory, pol)
		}
		return nil
	}
	if expectsHook {
		return waitForRexSessionStart(spec, opts.Name, sessionID, blockID, rexStartTimeout())
	}
	if err := waitForRexIdleStart(spec, opts.Name, sessionID, blockID, rexStartTimeout()); err != nil {
		return err
	}
	seedIdleRexResumeState(spec, opts.Name, opts.ResumeID, directory, pol)
	return nil
}

func appendModelArgs(harness string, args []string, model string) []string {
	m := strings.TrimSpace(model)
	if m == "" {
		return args
	}
	out := make([]string, 0, len(args)+2)
	if harness == HarnessCodex && len(args) > 0 && args[0] == "resume" {
		out = append(out, args[0], "--model", m)
		return append(out, args[1:]...)
	}
	out = append(out, "--model", m)
	return append(out, args...)
}

func startRexSession(spec Spec, opts StartOpts, directory, self, pathEnv string, pol Policy) error {
	session := spec.Prefix + opts.Name
	// validateStartOpts already confirmed no ready session exists with this name;
	// clear any leftover dead or stuck pre-SessionStart Rex session so reuse succeeds cleanly.
	killRexSessionsByLabel(spec, session)
	removeRexStartupFiles(spec, opts.Name)
	var promptFile string
	if opts.Prompt != "" {
		var err error
		promptFile, err = writePromptTempFile(spec.Name, opts.Name, opts.Prompt)
		if err != nil {
			return err
		}
	}

	rexArgs := []string{
		"new", session, "-c", directory, "--window", opts.Name, "--json", "--",
		"env", "PATH=" + pathEnv, "FLEET_SESSION_POLICY=" + string(pol),
	}
	if shellEnv := os.Getenv("SHELL"); shellEnv != "" {
		rexArgs = append(rexArgs, "SHELL="+shellEnv)
	}
	if os.Getenv("FLEET_SKIP_AUTO_TRUST") == "1" {
		rexArgs = append(rexArgs, "FLEET_SKIP_AUTO_TRUST=1")
	}
	if m := strings.TrimSpace(opts.Model); m != "" {
		rexArgs = append(rexArgs, "FLEET_SESSION_MODEL="+m)
	}
	rexArgs = append(rexArgs,
		self, "session", spec.Name, "__rex-run", opts.Name, "--policy", string(pol),
	)
	if promptFile != "" {
		rexArgs = append(rexArgs, "--prompt-file", promptFile)
	}
	if opts.ResumeID != "" {
		rexArgs = append(rexArgs, opts.ResumeID)
	}

	out, err := runCmdCapture("rex", rexArgs...)
	if err != nil {
		if promptFile != "" {
			_ = os.Remove(promptFile)
		}
		return fmt.Errorf("rex new failed; is the Rex app running? (%w)", err)
	}
	var created struct {
		SessionID      string `json:"session_id"`
		InitialWindows []struct {
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.SessionID == "" {
		if promptFile != "" {
			_ = os.Remove(promptFile)
		}
		return fmt.Errorf("unexpected rex new --json output: %s", strings.TrimSpace(out))
	}
	var blockID string
	if len(created.InitialWindows) > 0 && len(created.InitialWindows[0].BlockIDs) > 0 {
		blockID = created.InitialWindows[0].BlockIDs[0]
	}
	if err := awaitRexSessionStart(spec, opts, directory, pol, created.SessionID, blockID); err != nil {
		if promptFile != "" {
			_ = os.Remove(promptFile)
		}
		return err
	}
	if blockID != "" {
		if _, sErr := runCmdCapture("rex", "split", "-s", created.SessionID, "-b", blockID,
			"--split=right", "--ratio", "35", "--focus=false", "--label", "terminal", "-c", directory); sErr != nil {
			_, _ = fmt.Fprintf(opts.Stderr, "fleet session %s: could not open the terminal pane; %s is running.\n", spec.Name, spec.DisplayName)
		}
	}
	_, _ = fmt.Fprintf(opts.Stdout, "Started Rex session %s in %s\n", opts.Name, directory)
	if opts.Attach && rexShow(spec, created.SessionID, opts.Stderr) {
		return nil
	}
	_, _ = fmt.Fprintf(opts.Stdout, "Show it: fleet session %s attach %s (or the Rex session picker, Shift-Cmd-K)\n", spec.Name, opts.Name)
	_, _ = fmt.Fprintf(opts.Stdout, "Open it once to complete any %s login, trust or Remote Control prompts.\n", spec.DisplayName)
	return nil
}

// Attach selects a Rex session or opens the Antigravity app for an app session.
func Attach(harness, name string, stderr io.Writer) error {
	stderr = cmp.Or(stderr, io.Discard)
	spec, err := GetSpec(harness)
	if err != nil {
		return err
	}
	if err := ValidateName(name); err != nil {
		return err
	}
	session := spec.Prefix + name
	if rexID := rexSessionID(spec, session); rexID != "" {
		if !rexShow(spec, rexID, stderr) {
			return fmt.Errorf("could not show '%s' in Rex; open it from the Rex session picker (Shift-Cmd-K)", name)
		}
		return nil
	}
	if spec.Name == HarnessAgy {
		if st, ok := agyAppSessionActive(name); ok {
			if hub, hErr := discoverAgyHub(); hErr == nil {
				if conv, gErr := agyGetConversation(hub, st.ConversationID); gErr == nil && conv.Annotations.Archived {
					_ = agyUpdateConversationArchived(hub, st.ConversationID, false)
				}
			}
			return openAgyAppFn()
		}
	}
	return fmt.Errorf("no session named '%s'. Run fleet session %s list", name, spec.Name)
}

// List prints all active Rex and (for agy) Antigravity app sessions for harness.
func List(harness string, stdout io.Writer) error {
	stdout = cmp.Or(stdout, io.Discard)
	spec, err := GetSpec(harness)
	if err != nil {
		return err
	}
	found := false
	for _, rs := range rexSessionsFor(spec) {
		rexName := strings.TrimPrefix(rs.Label, spec.Prefix)
		if _, ok := rexChildPID(spec, rexName); ok {
			_, _ = fmt.Fprintf(stdout, "%s (rex)\n", rexName)
			found = true
		}
	}
	if spec.Name == HarnessAgy {
		for _, st := range listAppSessionStates() {
			if _, ok := agyAppSessionActive(st.Name); ok {
				_, _ = fmt.Fprintf(stdout, "%s (app)\n", st.Name)
				found = true
			}
		}
	}
	if !found {
		_, _ = fmt.Fprintf(stdout, "No %s sessions. Start one: fleet session %s start NAME DIRECTORY\n", spec.DisplayName, spec.Name)
	}
	return nil
}

// Kill terminates one Rex session or archives an Antigravity app session by exact name.
func Kill(harness, name string, stdout io.Writer) error {
	stdout = cmp.Or(stdout, io.Discard)
	spec, err := GetSpec(harness)
	if err != nil {
		return err
	}
	if err := ValidateName(name); err != nil {
		return err
	}
	session := spec.Prefix + name
	if rexID := rexSessionID(spec, session); rexID != "" {
		return killRexSession(spec, name, rexID, stdout)
	}
	if spec.Name == HarnessAgy {
		if st, ok := agyAppSessionActive(name); ok {
			hub, hErr := discoverAgyHub()
			if hErr == nil {
				if uErr := agyUpdateConversationArchived(hub, st.ConversationID, true); uErr != nil && !isConnectNotFound(uErr) {
					return uErr
				}
				removeAppSessionState(name)
				_, _ = fmt.Fprintf(stdout, "Killed %s (app) (archived in Antigravity)\n", name)
				return nil
			}
			removeAppSessionState(name)
			_, _ = fmt.Fprintf(stdout, "Removed local session %s (app); Antigravity app is not running so it was not archived remotely\n", name)
			return nil
		}
	}
	return fmt.Errorf("no session named '%s'. Run fleet session %s list", name, spec.Name)
}

func killAllRexSessions(spec Spec, stdout, stderr io.Writer) (found bool, deferredName, deferredID string) {
	curRex := os.Getenv("REX_SESSION")
	for _, rs := range rexSessionsFor(spec) {
		rexName := strings.TrimPrefix(rs.Label, spec.Prefix)
		found = true
		if curRex != "" && rs.SessionID == curRex {
			deferredName = rexName
			deferredID = rs.SessionID
			continue
		}
		markRexFleetKill(spec, rexName)
		if _, err := runCmdCapture("rex", "kill", rs.SessionID); err == nil {
			_, _ = fmt.Fprintf(stdout, "Killed %s (rex)\n", rexName)
		} else {
			clearRexFleetKill(spec, rexName)
			_, _ = fmt.Fprintf(stderr, "fleet session %s: could not kill Rex session %s\n", spec.Name, rexName)
		}
	}
	return found, deferredName, deferredID
}

func killAllAgyAppSessions(spec Spec, stdout, stderr io.Writer) bool {
	appStates := listAppSessionStates()
	if len(appStates) == 0 {
		return false
	}
	hub, hubErr := discoverAgyHub()
	for _, st := range appStates {
		if hubErr == nil {
			if uErr := agyUpdateConversationArchived(hub, st.ConversationID, true); uErr != nil && !isConnectNotFound(uErr) {
				_, _ = fmt.Fprintf(stderr, "fleet session %s: could not archive Antigravity session %s: %v\n", spec.Name, st.Name, uErr)
			}
		} else {
			_, _ = fmt.Fprintf(stderr, "fleet session %s: Antigravity app is not running; removed local session %s without archiving remotely\n", spec.Name, st.Name)
		}
		removeAppSessionState(st.Name)
		_, _ = fmt.Fprintf(stdout, "Killed %s (app)\n", st.Name)
	}
	return true
}

// KillAll terminates all Rex sessions (and archives Antigravity app sessions) belonging to harness, deferring the caller's own session to last.
func KillAll(harness string, stdout, stderr io.Writer) error {
	stdout = cmp.Or(stdout, io.Discard)
	stderr = cmp.Or(stderr, io.Discard)
	spec, err := GetSpec(harness)
	if err != nil {
		return err
	}
	found, deferredRexName, deferredRexID := killAllRexSessions(spec, stdout, stderr)
	if spec.Name == HarnessAgy && killAllAgyAppSessions(spec, stdout, stderr) {
		found = true
	}

	if deferredRexID != "" {
		_, _ = fmt.Fprintf(stdout, "Killing %s (rex)\n", deferredRexName)
		markRexFleetKill(spec, deferredRexName)
		if _, err := runCmdCapture("rex", "kill", deferredRexID); err != nil {
			clearRexFleetKill(spec, deferredRexName)
		}
	}
	if spec.Name == HarnessCodex {
		clearAllCodexBindings()
	}
	if !found {
		_, _ = fmt.Fprintf(stdout, "No %s sessions.\n", spec.DisplayName)
	}
	return nil
}
