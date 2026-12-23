package session

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	defaultRexStartTimeout   = 20 * time.Second
	defaultRexIdleReadyGrace = 500 * time.Millisecond
	rexCaptureMaxLines       = 6
	rexCaptureMaxRunes       = 400
)

var (
	rexStartPollInterval = 50 * time.Millisecond
	rexChildKillGrace    = 5 * time.Second
)

type rexSession struct {
	Label     string `json:"label"`
	SessionID string `json:"session_id"`
}

func rexInstalled(pathEnv string) bool {
	_, err := lookPathWithEnv("rex", pathEnv)
	return err == nil
}

func rexSessionsFor(spec Spec) []rexSession {
	return rexSessionsForCtx(context.Background(), spec)
}

func rexSessionsForCtx(ctx context.Context, spec Spec) []rexSession {
	out, err := runCmdCaptureCtx(ctx, "rex", "ls", "--json")
	if err != nil {
		return nil
	}
	var resp struct {
		Sessions []rexSession `json:"sessions"`
	}
	if json.Unmarshal([]byte(out), &resp) != nil {
		return nil
	}
	var matched []rexSession
	for _, s := range resp.Sessions {
		if strings.HasPrefix(s.Label, spec.Prefix) && s.SessionID != "" {
			matched = append(matched, s)
		}
	}
	return matched
}

func rexSessionID(spec Spec, label string) string {
	return rexSessionIDCtx(context.Background(), spec, label)
}

func rexSessionIDCtx(ctx context.Context, spec Spec, label string) string {
	for _, s := range rexSessionsForCtx(ctx, spec) {
		if s.Label == label {
			return s.SessionID
		}
	}
	return ""
}

func rexSessionIDForBlock(blockID string) string {
	blockID = strings.TrimSpace(blockID)
	if blockID == "" {
		return ""
	}
	out, err := runCmdCapture("rex", "--autostart=false", "block", "inspect", blockID, "--json")
	if err != nil {
		return ""
	}
	var resp struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal([]byte(out), &resp) != nil {
		return ""
	}
	return strings.TrimSpace(resp.SessionID)
}

func rexBlockFromPIDFile(spec Spec, name string) string {
	if ValidateName(name) != nil {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(rexStateDir(spec.Name), name+".pid"))
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(raw))
	if len(fields) >= 2 {
		return strings.TrimSpace(fields[1])
	}
	return ""
}

func rexSessionExistsByID(sessionID string) (exists, known bool) {
	if sessionID == "" {
		return false, true
	}
	out, err := runCmdCapture("rex", "ls", "--json")
	if err != nil {
		return false, false
	}
	var resp struct {
		Sessions []rexSession `json:"sessions"`
	}
	if json.Unmarshal([]byte(out), &resp) != nil {
		return false, false
	}
	for _, s := range resp.Sessions {
		if s.SessionID == sessionID {
			return true, true
		}
	}
	return false, true
}

func rexSupportsIdleStart(spec Spec) bool {
	return spec.Name == HarnessAgy || spec.Name == HarnessCodex
}

func rexExpectsImmediateSessionStart(spec Spec, prompt, resumeID string) bool {
	switch spec.Name {
	case HarnessAgy:
		return prompt != "" || resumeID != ""
	case HarnessCodex:
		return prompt != ""
	default:
		return true
	}
}

func rexReadyFilePath(spec Spec, name string) string {
	return filepath.Join(rexStateDir(spec.Name), name+".ready")
}

func writeRexReadyFile(path string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_, _ = paths.WriteFileAtomic(path, []byte("ready\n"), 0o600, nil, nil)
}

func hasRexReadyFile(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func rexIdleReadyGrace(timeout time.Duration) time.Duration {
	grace := defaultRexIdleReadyGrace
	if raw := strings.TrimSpace(os.Getenv("FLEET_SESSION_REX_IDLE_GRACE_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			grace = time.Duration(ms) * time.Millisecond
		}
	}
	if half := timeout / 2; half < grace {
		return half
	}
	return grace
}

func rexSessionReady(spec Spec, name string) bool {
	return rexSessionReadyCtx(context.Background(), spec, name)
}

func rexSessionReadyCtx(ctx context.Context, spec Spec, name string) bool {
	if _, ok := rexChildPIDCtx(ctx, spec, name); !ok {
		return false
	}
	stateFile := filepath.Join(rexStateDir(spec.Name), name+".json")
	if st, ok := readTrackedStateFile(stateFile); ok && st.ID != "" {
		return true
	}
	return rexSupportsIdleStart(spec) && hasRexReadyFile(rexReadyFilePath(spec, name))
}

// CodexSessionExistsContext reports whether a named Codex session exists in tmux or Rex.
func CodexSessionExistsContext(ctx context.Context, name string) bool {
	spec, err := GetSpec(HarnessCodex)
	if err != nil {
		return false
	}
	sess := spec.Prefix + name
	if tmuxHasSessionCtx(ctx, "="+sess) {
		return true
	}
	return rexSessionIDCtx(ctx, spec, sess) != "" && rexSessionReadyCtx(ctx, spec, name)
}

func seedIdleRexResumeState(spec Spec, name, resumeID, directory string, pol Policy) {
	if resumeID == "" || spec.Name != HarnessCodex {
		return
	}
	stateFile := filepath.Join(rexStateDir(spec.Name), name+".json")
	if st, ok := readTrackedStateFile(stateFile); ok && st.ID != "" {
		return
	}
	pidStr := ""
	if pid, ok := rexChildPID(spec, name); ok && pid > 0 {
		pidStr = strconv.Itoa(pid)
	}
	_ = writeTrackedStateFile(stateFile, trackedState{
		ID:        resumeID,
		Directory: directory,
		PID:       pidStr,
		Policy:    string(pol),
		Started:   float64(time.Now().UnixNano()) / 1e9,
	})
}

func killRexSessionsByLabel(spec Spec, label string) {
	name := strings.TrimPrefix(label, spec.Prefix)
	for _, s := range rexSessionsFor(spec) {
		if s.Label == label && s.SessionID != "" {
			if name != label {
				markRexFleetKill(spec, name)
			}
			_, _ = runCmdCapture("rex", "kill", s.SessionID)
		}
	}
}

func rexFleetKillFilePath(spec Spec, name string) string {
	return filepath.Join(rexStateDir(spec.Name), name+".fleet-kill")
}

func markRexFleetKill(spec Spec, name string) {
	if ValidateName(name) != nil {
		return
	}
	p := rexFleetKillFilePath(spec, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	_, _ = paths.WriteFileAtomic(p, []byte("1\n"), 0o600, nil, nil)
}

func clearRexFleetKill(spec Spec, name string) {
	if ValidateName(name) != nil {
		return
	}
	_ = os.Remove(rexFleetKillFilePath(spec, name))
}

func hasRexFleetKillFile(spec Spec, name string) bool {
	if ValidateName(name) != nil {
		return false
	}
	_, err := os.Stat(rexFleetKillFilePath(spec, name))
	return err == nil
}

// HasRexRestartMarker reports whether a Rex session has a pending upgrade restart marker.
func HasRexRestartMarker(harness, name string) bool {
	spec, err := GetSpec(harness)
	if err != nil || ValidateName(name) != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(rexStateDir(spec.Name), name+".restart"))
	return err == nil
}

// RexExitInfo describes a Rex-managed wrapper session that exited without a Fleet-initiated kill or upgrade restart.
type RexExitInfo struct {
	Harness    string
	Name       string
	RawID      string
	PID        int
	RexSession string
	RexBlock   string
	FleetKill  bool
}

func rexExitFilePath(spec Spec, name string) string {
	return filepath.Join(rexStateDir(spec.Name), name+".exit")
}

func writeRexExitFile(path, msg string) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_, _ = paths.WriteFileAtomic(path, []byte(msg+"\n"), 0o600, nil, nil)
}

func readRexExitFile(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		return "", false
	}
	return msg, true
}

func removeRexStartupFiles(spec Spec, name string) {
	rDir := rexStateDir(spec.Name)
	for _, p := range []string{
		filepath.Join(rDir, name+".pid"),
		filepath.Join(rDir, name+".json"),
		filepath.Join(rDir, name+".json.tmp"),
		filepath.Join(rDir, name+".restart"),
		filepath.Join(rDir, name+".exit"),
		rexFleetKillFilePath(spec, name),
		rexReadyFilePath(spec, name),
	} {
		_ = os.Remove(p)
	}
	if spec.Name == HarnessCodex {
		removeCodexBinding(name)
	}
}

func rexStartTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("FLEET_SESSION_REX_START_TIMEOUT_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return defaultRexStartTimeout
}

func summarizeRexCapture(raw string) string {
	var lines []string
	for ln := range strings.SplitSeq(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(ln)
		if trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) > rexCaptureMaxLines {
		lines = lines[len(lines)-rexCaptureMaxLines:]
	}
	joined := strings.Join(lines, " | ")
	r := []rune(joined)
	if len(r) > rexCaptureMaxRunes {
		joined = string(r[:rexCaptureMaxRunes]) + "..."
	}
	return joined
}

func rexCaptureSnippet(sessionID, blockID string) string {
	args := []string{"capture", "--trim"}
	if sessionID != "" {
		args = append(args, "-s", sessionID)
	}
	if blockID != "" {
		args = append(args, "-b", blockID)
	}
	out, err := runCmdCapture("rex", args...)
	if err != nil {
		return ""
	}
	return summarizeRexCapture(out)
}

func cleanupFailedRexStart(spec Spec, name, sessionID string) {
	if sessionID != "" {
		markRexFleetKill(spec, name)
		_, _ = runCmdCapture("rex", "kill", sessionID)
	}
	removeRexStartupFiles(spec, name)
}

func pollRexSessionStartOnce(spec Spec, name, sessionID, stateFile, exitFile string) (done bool, err error) {
	if msg, ok := readRexExitFile(exitFile); ok {
		cleanupFailedRexStart(spec, name, sessionID)
		return true, fmt.Errorf("%s session %q exited before SessionStart: %s", spec.DisplayName, name, msg)
	}
	exists, known := rexSessionExistsByID(sessionID)
	if st, ok := readTrackedStateFile(stateFile); ok && st.ID != "" && (!known || exists) {
		if msg, eok := readRexExitFile(exitFile); eok {
			cleanupFailedRexStart(spec, name, sessionID)
			return true, fmt.Errorf("%s session %q exited before SessionStart: %s", spec.DisplayName, name, msg)
		}
		return true, nil
	}
	if known && !exists {
		msg, ok := readRexExitFile(exitFile)
		if !ok {
			time.Sleep(rexStartPollInterval)
			msg, ok = readRexExitFile(exitFile)
		}
		removeRexStartupFiles(spec, name)
		if ok {
			return true, fmt.Errorf("%s session %q exited before SessionStart: %s", spec.DisplayName, name, msg)
		}
		return true, fmt.Errorf("%s session %q exited immediately before SessionStart", spec.DisplayName, name)
	}
	return false, nil
}

func failRexStartTimeout(spec Spec, name, sessionID, blockID string, timeout time.Duration, reason string) error {
	snippet := rexCaptureSnippet(sessionID, blockID)
	cleanupFailedRexStart(spec, name, sessionID)
	if snippet != "" {
		return fmt.Errorf("%s session %q timed out after %s %s: %s", spec.DisplayName, name, timeout.Round(time.Millisecond), reason, snippet)
	}
	return fmt.Errorf("%s session %q timed out after %s %s", spec.DisplayName, name, timeout.Round(time.Millisecond), reason)
}

func waitForRexSessionStart(spec Spec, name, sessionID, blockID string, timeout time.Duration) error {
	stateFile := filepath.Join(rexStateDir(spec.Name), name+".json")
	exitFile := rexExitFilePath(spec, name)
	deadline := time.Now().Add(timeout)
	for {
		if done, err := pollRexSessionStartOnce(spec, name, sessionID, stateFile, exitFile); done {
			return err
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(rexStartPollInterval)
	}
	if done, err := pollRexSessionStartOnce(spec, name, sessionID, stateFile, exitFile); done {
		return err
	}
	return failRexStartTimeout(spec, name, sessionID, blockID, timeout, "waiting for SessionStart (stuck on startup prompt or blocked before hook)")
}

func checkRexIdleChild(spec Spec, name, sessionID, stateFile, exitFile, readyFile string, grace time.Duration, childSeenAt *time.Time) (done bool, err error) {
	if done, err := pollRexSessionStartOnce(spec, name, sessionID, stateFile, exitFile); done {
		return true, err
	}
	_, childAlive := rexChildPID(spec, name)
	if !childAlive {
		*childSeenAt = time.Time{}
		return false, nil
	}
	if childSeenAt.IsZero() {
		*childSeenAt = time.Now()
		return false, nil
	}
	if time.Since(*childSeenAt) < grace {
		return false, nil
	}
	if done, err := pollRexSessionStartOnce(spec, name, sessionID, stateFile, exitFile); done {
		return true, err
	}
	if _, stillAlive := rexChildPID(spec, name); stillAlive {
		writeRexReadyFile(readyFile)
		return true, nil
	}
	*childSeenAt = time.Time{}
	return false, nil
}

func waitForRexIdleStart(spec Spec, name, sessionID, blockID string, timeout time.Duration) error {
	stateFile := filepath.Join(rexStateDir(spec.Name), name+".json")
	exitFile := rexExitFilePath(spec, name)
	readyFile := rexReadyFilePath(spec, name)
	grace := rexIdleReadyGrace(timeout)
	deadline := time.Now().Add(timeout)
	var childSeenAt time.Time
	for {
		if done, err := checkRexIdleChild(spec, name, sessionID, stateFile, exitFile, readyFile, grace, &childSeenAt); done {
			return err
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(rexStartPollInterval)
	}
	if done, err := pollRexSessionStartOnce(spec, name, sessionID, stateFile, exitFile); done {
		return err
	}
	if !childSeenAt.IsZero() {
		if _, stillAlive := rexChildPID(spec, name); stillAlive {
			writeRexReadyFile(readyFile)
			return nil
		}
	}
	return failRexStartTimeout(spec, name, sessionID, blockID, timeout, "waiting for process startup")
}

func recordRexEarlyExit(stateFile, readyFile, exitFile string, interrupted bool, retErr error) {
	if interrupted || hasRexReadyFile(readyFile) {
		return
	}
	if st, ok := readTrackedStateFile(stateFile); ok && st.ID != "" {
		return
	}
	msg := "exited with status 0 before SessionStart"
	if retErr != nil {
		msg = retErr.Error()
	}
	if snippet := rexCaptureSnippet(os.Getenv("REX_SESSION"), os.Getenv("REX_BLOCK")); snippet != "" {
		msg += ": " + snippet
	}
	writeRexExitFile(exitFile, msg)
}

func rexWrapperPID(spec Spec, name string) (int, string, bool) {
	return rexWrapperPIDCtx(context.Background(), spec, name)
}

func rexWrapperPIDCtx(ctx context.Context, spec Spec, name string) (int, string, bool) {
	pidPath := filepath.Join(rexStateDir(spec.Name), name+".pid")
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		return 0, "", false
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, "", false
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return 0, "", false
	}
	block := ""
	if len(fields) > 1 {
		block = fields[1]
	}
	cmdLine, err := runCmdCaptureCtx(ctx, "ps", "-o", "command=", "-p", strconv.Itoa(pid))
	if err != nil {
		return 0, "", false
	}
	needle := "__rex-run " + name
	if !strings.Contains(cmdLine, needle+" ") && !strings.HasSuffix(strings.TrimSpace(cmdLine), needle) {
		return 0, "", false
	}
	return pid, block, true
}

func rexChildPID(spec Spec, name string) (int, bool) {
	return rexChildPIDCtx(context.Background(), spec, name)
}

func rexChildPIDCtx(ctx context.Context, spec Spec, name string) (int, bool) {
	wrapperPID, _, ok := rexWrapperPIDCtx(ctx, spec, name)
	if !ok {
		return 0, false
	}
	out, err := runCmdCaptureCtx(ctx, "pgrep", "-P", strconv.Itoa(wrapperPID))
	if err != nil {
		return 0, false
	}
	for ln := range strings.SplitSeq(out, "\n") {
		pidStr := strings.TrimSpace(ln)
		if pidStr == "" {
			continue
		}
		pid, err := strconv.Atoi(pidStr)
		if err != nil || pid <= 0 {
			continue
		}
		cmdLine, err := runCmdCaptureCtx(ctx, "ps", "-o", "command=", "-p", pidStr)
		if err != nil {
			continue
		}
		if spec.MatchesProcess(cmdLine) {
			return pid, true
		}
	}
	return 0, false
}

func rexShow(spec Spec, sessionID string, stderr io.Writer) bool {
	stderr = cmp.Or(stderr, io.Discard)
	out, err := runCmdCapture("rex", "client", "ls", "--json")
	if err != nil {
		return false
	}
	var resp struct {
		Clients []struct {
			ClientID string `json:"client_id"`
			Info     struct {
				Kind string `json:"kind"`
			} `json:"info"`
		} `json:"clients"`
	}
	if json.Unmarshal([]byte(out), &resp) != nil {
		return false
	}
	pathEnv := AugmentedPath(os.Getenv("PATH"), os.Getenv("HOME"))
	rexBin := "rex"
	if resolved, err := lookPathWithEnv("rex", pathEnv); err == nil && resolved != "" {
		rexBin = resolved
	}
	shown := false
	for _, cl := range resp.Clients {
		if cl.Info.Kind != "app" || cl.ClientID == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), cmdTimeout)
		cmd := exec.CommandContext(ctx, rexBin, "-C", cl.ClientID, "do", "session.select", "session_id="+sessionID)
		cmd.Env = withEnvPath(os.Environ(), pathEnv)
		resOut, rErr := cmd.CombinedOutput()
		cancel()
		text := string(resOut)
		if rErr == nil && !strings.Contains(text, "Error:") {
			shown = true
		} else if strings.Contains(text, "not accepting actions") {
			_, _ = fmt.Fprintf(stderr, "fleet session %s: to let it switch sessions, turn on Remote Control in Rex Settings, under Rex Server.\n", spec.Name)
		}
	}
	return shown
}

func currentWorkingDir() string {
	cwd, _ := os.Getwd()
	return cwd
}

func readPromptFileIfSet(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	_ = os.Remove(path)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func prepareRexEnvAndHook(spec Spec, self string, stderr io.Writer) (string, string, error) {
	pathEnv := AugmentedPath(os.Getenv("PATH"), os.Getenv("HOME"))
	bin, err := lookPathWithEnv(spec.Binary, pathEnv)
	if err != nil {
		return "", "", fmt.Errorf("%s is required. Install %s and sign in first", spec.Binary, spec.DisplayName)
	}
	switch spec.Name {
	case HarnessAgy:
		if err := EnsureAgyHook(self, ""); err != nil {
			return "", "", err
		}
	case HarnessCodex:
		ensureCodexRemoteControl(bin, stderr)
	}
	return bin, pathEnv, nil
}

func runRexChild(spec Spec, bin, pathEnv string, args []string, name, curResume string, pol Policy, stateFile string, sigCh <-chan os.Signal, stdout, stderr io.Writer) (int, bool, error) {
	cmd := exec.Command(bin, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Env = append(withEnvPath(os.Environ(), pathEnv),
		"FLEET_SESSION_TARGET=rex",
		"FLEET_SESSION_NAME="+name,
		"FLEET_SESSION_POLICY="+string(pol),
		"FLEET_SESSION_STATE_FILE="+stateFile,
		"AGY_SESSION_TARGET=rex",
		"AGY_SESSION_NAME="+name,
		"AGY_SESSION_STATE_FILE="+stateFile,
	)
	if err := cmd.Start(); err != nil {
		return 0, false, err
	}
	childPID := 0
	if cmd.Process != nil {
		childPID = cmd.Process.Pid
	}
	if spec.Name == HarnessCodex && childPID > 0 {
		_ = registerCodexBinding(CodexManagedBinding{
			Name:       name,
			Backend:    "rex",
			Directory:  currentWorkingDir(),
			Policy:     string(pol),
			StateFile:  stateFile,
			RexSession: os.Getenv("REX_SESSION"),
			RexBlock:   os.Getenv("REX_BLOCK"),
			PID:        childPID,
			RawID:      curResume,
		})
	}
	doneCh := make(chan error, 1)
	go func() { doneCh <- cmd.Wait() }()

	select {
	case sig := <-sigCh:
		waitInterruptedRexChild(cmd.Process, sig, sigCh, doneCh)
		return childPID, true, fmt.Errorf("interrupted by %s", sig)
	case runErr := <-doneCh:
		return childPID, false, runErr
	}
}

func waitInterruptedRexChild(proc *os.Process, sig os.Signal, sigCh <-chan os.Signal, doneCh <-chan error) {
	if proc != nil {
		_ = proc.Signal(sig)
	}
	timer := time.NewTimer(rexChildKillGrace)
	defer timer.Stop()
	select {
	case err := <-doneCh:
		_ = err
		return
	case <-sigCh:
	case <-timer.C:
	}
	if proc != nil {
		_ = proc.Kill()
	}
	select {
	case err := <-doneCh:
		_ = err
	case <-time.After(2 * time.Second):
	}
}

func pendingSignal(sigCh <-chan os.Signal) (os.Signal, bool) {
	select {
	case sig := <-sigCh:
		return sig, true
	default:
		return nil, false
	}
}

func isRexWrapperOwner(pidFile, expectedOwner string) bool {
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) == strings.TrimSpace(expectedOwner)
}

func snapshotRexExitInfo(spec Spec, name, stateFile, curResume string, childPID int) RexExitInfo {
	fleetKill := hasRexFleetKillFile(spec, name)
	rawID := ""
	if st, ok := readTrackedStateFile(stateFile); ok && st.ID != "" {
		rawID = st.ID
	}
	rexSession := strings.TrimSpace(os.Getenv("REX_SESSION"))
	rexBlock := strings.TrimSpace(os.Getenv("REX_BLOCK"))
	if spec.Name == HarnessCodex {
		if b, ok := readCodexBindingFile(codexBindingPath(name)); ok {
			rawID = cmp.Or(rawID, b.RawID)
			rexSession = cmp.Or(rexSession, b.RexSession)
			rexBlock = cmp.Or(rexBlock, b.RexBlock)
			if childPID <= 0 && b.PID > 0 {
				childPID = b.PID
			}
		}
	}
	rawID = cmp.Or(rawID, curResume)
	return RexExitInfo{
		Harness:    spec.Name,
		Name:       name,
		RawID:      rawID,
		PID:        childPID,
		RexSession: rexSession,
		RexBlock:   rexBlock,
		FleetKill:  fleetKill,
	}
}

func cleanupRexWrapperOwner(spec Spec, name, pidFile, pidOwner, stateFile, marker, exitFile, readyFile, curResume string, childPID int, interrupted bool, retErr error, onExit func(RexExitInfo)) {
	if !isRexWrapperOwner(pidFile, pidOwner) {
		return
	}
	info := snapshotRexExitInfo(spec, name, stateFile, curResume, childPID)
	recordRexEarlyExit(stateFile, readyFile, exitFile, interrupted, retErr)
	for _, p := range []string{pidFile, stateFile, stateFile + ".tmp", marker, readyFile, rexFleetKillFilePath(spec, name)} {
		_ = os.Remove(p)
	}
	if spec.Name == HarnessCodex {
		removeCodexBinding(name)
	}
	if onExit != nil && !info.FleetKill {
		onExit(info)
	}
}

// RunRexWrapper executes the internal `__rex-run` supervision loop and invokes onExit
// if the wrapper exits without a Fleet-initiated kill marker or an upgrade restart loop.
func RunRexWrapper(harness, name, resumeID string, policy Policy, promptFile, selfBin string, onExit func(RexExitInfo), stdout, stderr io.Writer) (retErr error) {
	stdout = cmp.Or(stdout, io.Discard)
	stderr = cmp.Or(stderr, io.Discard)
	spec, err := GetSpec(harness)
	if err != nil {
		return err
	}
	if err := ValidateName(name); err != nil {
		return err
	}
	rDir := rexStateDir(spec.Name)
	if err := os.MkdirAll(rDir, 0o755); err != nil {
		return err
	}
	pidFile := filepath.Join(rDir, name+".pid")
	stateFile := filepath.Join(rDir, name+".json")
	marker := filepath.Join(rDir, name+".restart")
	exitFile := rexExitFilePath(spec, name)
	readyFile := rexReadyFilePath(spec, name)
	_ = os.Remove(exitFile)
	pidOwner := fmt.Sprintf("%d %s", os.Getpid(), os.Getenv("REX_BLOCK"))
	if err := os.WriteFile(pidFile, []byte(pidOwner+"\n"), 0o644); err != nil {
		return err
	}
	interrupted := false
	curResume := resumeID
	lastChildPID := 0
	defer func() {
		cleanupRexWrapperOwner(spec, name, pidFile, pidOwner, stateFile, marker, exitFile, readyFile, curResume, lastChildPID, interrupted, retErr, onExit)
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	pol := cmp.Or(policy, PolicyAuto)
	model := strings.TrimSpace(os.Getenv("FLEET_SESSION_MODEL"))
	prompt, err := readPromptFileIfSet(promptFile)
	if err != nil {
		return err
	}
	if curResume != "" && spec.Name == HarnessAgy {
		cwd, _ := os.Getwd()
		_ = writeTrackedStateFile(stateFile, trackedState{
			ID:        curResume,
			Directory: cwd,
			Policy:    string(pol),
			Started:   float64(time.Now().UnixNano()) / 1e9,
		})
	}

	self := resolveSelfBin(selfBin)
	lockDir := upgradeLockPath(spec.Name)

	for {
		bin, pathEnv, err := prepareRexEnvAndHook(spec, self, stderr)
		if err != nil {
			return err
		}
		args, err := buildHarnessArgs(spec, harnessLaunchOpts{
			Name:       name,
			Directory:  currentWorkingDir(),
			HarnessBin: bin,
			PathEnv:    pathEnv,
			SelfBin:    self,
			ResumeID:   curResume,
			Prompt:     prompt,
			Policy:     pol,
		})
		if err != nil {
			return err
		}
		args = appendModelArgs(spec.Name, args, model)
		prompt = ""

		if sig, ok := pendingSignal(sigCh); ok {
			interrupted = true
			return signalErr(sig)
		}

		var runErr error
		lastChildPID, interrupted, runErr = runRexChild(spec, bin, pathEnv, args, name, curResume, pol, stateFile, sigCh, stdout, stderr)
		if interrupted {
			return runErr
		}
		if _, mErr := os.Stat(marker); mErr != nil {
			return runErr
		}
		_ = os.Remove(marker)
		if ok, sig := waitForLockRelease(lockDir, sigCh, stdout, spec.Name); !ok {
			interrupted = true
			return signalErr(sig)
		}

		curResume = ""
		if st, ok := readTrackedStateFile(stateFile); ok && st.ID != "" {
			curResume = st.ID
			if st.Policy != "" {
				if parsed, pErr := ParsePolicy(st.Policy, pol); pErr == nil {
					pol = parsed
				}
			}
			if st.Directory != "" {
				_ = os.Chdir(st.Directory)
			}
		} else {
			_, _ = fmt.Fprintf(stderr, "fleet session %s: no saved conversation to resume; starting a new one.\n", spec.Name)
		}
	}
}

func waitForLockRelease(lockDir string, sigCh <-chan os.Signal, stdout io.Writer, harness string) (bool, os.Signal) {
	if !isUpgradeLockActive(lockDir) {
		return true, nil
	}
	stdout = cmp.Or(stdout, io.Discard)
	_, _ = fmt.Fprintf(stdout, "Waiting for fleet session %s upgrade to finish...\n", harness)
	for {
		if !isUpgradeLockActive(lockDir) {
			return true, nil
		}
		select {
		case sig := <-sigCh:
			return false, sig
		case <-time.After(250 * time.Millisecond):
		}
	}
}
