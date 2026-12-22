package session

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

// CodexManagedBinding records a Fleet-managed Codex TUI session so hooks emitted by
// the shared `codex app-server` daemon correlate back to the owning Rex/tmux handle.
type CodexManagedBinding struct {
	Name       string  `json:"name"`
	Backend    string  `json:"backend"`
	Directory  string  `json:"directory"`
	Policy     string  `json:"policy"`
	StateFile  string  `json:"state_file,omitempty"`
	RexSession string  `json:"rex_session,omitempty"`
	RexBlock   string  `json:"rex_block,omitempty"`
	TmuxPane   string  `json:"tmux_pane,omitempty"`
	PID        int     `json:"pid"`
	RawID      string  `json:"raw_id,omitempty"`
	CreatedAt  float64 `json:"created_at"`
}

var lookupProcCmdFn = func(pid int) string {
	out, err := runCmdCapture("ps", "-o", "command=", "-p", strconv.Itoa(pid))
	if err != nil {
		return ""
	}
	return out
}

var lookupProcPPIDFn = func(pid int) int {
	out, err := runCmdCapture("ps", "-o", "ppid=", "-p", strconv.Itoa(pid))
	if err != nil {
		return 0
	}
	ppid, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || ppid <= 0 {
		return 0
	}
	return ppid
}

func codexHomeDir() string {
	if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".codex")
}

func readCodexAppServerDaemonPID() int {
	home := codexHomeDir()
	if home == "" {
		return 0
	}
	raw, err := os.ReadFile(filepath.Join(home, "app-server-daemon", "daemon.pid"))
	if err != nil {
		return 0
	}
	var info struct {
		PID int `json:"pid"`
	}
	if json.Unmarshal(raw, &info) == nil && info.PID > 0 {
		return info.PID
	}
	if parsed, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil && parsed > 0 {
		return parsed
	}
	return 0
}

func isCodexAppServerCmd(cmdLine string) bool {
	lower := strings.ToLower(cmdLine)
	return strings.Contains(lower, "codex") && strings.Contains(lower, "app-server")
}

func isShellProcessCmd(cmdLine string) bool {
	fields := strings.Fields(cmdLine)
	if len(fields) == 0 {
		return false
	}
	base := strings.ToLower(strings.TrimPrefix(filepath.Base(fields[0]), "-"))
	switch base {
	case "sh", "bash", "zsh", "dash", "fish":
		return true
	default:
		return false
	}
}

// IsCodexAppServerPID reports whether pid belongs to the shared `codex app-server` daemon
// or an intermediate shell wrapper spawned by it.
func IsCodexAppServerPID(pid int) bool {
	if pid <= 1 {
		return false
	}
	daemonPID := readCodexAppServerDaemonPID()
	if daemonPID > 0 && pid == daemonPID {
		return true
	}
	cmdLine := lookupProcCmdFn(pid)
	if isCodexAppServerCmd(cmdLine) {
		return true
	}
	if !isShellProcessCmd(cmdLine) {
		return false
	}
	cur := pid
	for range 4 {
		ppid := lookupProcPPIDFn(cur)
		if ppid <= 1 || ppid == cur {
			return false
		}
		if daemonPID > 0 && ppid == daemonPID {
			return true
		}
		parentCmd := lookupProcCmdFn(ppid)
		if isCodexAppServerCmd(parentCmd) {
			return true
		}
		if !isShellProcessCmd(parentCmd) {
			return false
		}
		cur = ppid
	}
	return false
}

func codexBindingsDir() string {
	return filepath.Join(stateRootFor(HarnessCodex), "bindings")
}

func codexBindingPath(name string) string {
	return filepath.Join(codexBindingsDir(), name+".json")
}

func writeCodexBinding(b CodexManagedBinding) error {
	if b.Name == "" {
		return nil
	}
	if err := os.MkdirAll(codexBindingsDir(), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	_, err = paths.WriteFileAtomic(codexBindingPath(b.Name), append(data, '\n'), 0o600, nil, nil)
	return err
}

func readCodexBindingFile(path string) (CodexManagedBinding, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return CodexManagedBinding{}, false
	}
	var b CodexManagedBinding
	if json.Unmarshal(raw, &b) != nil || b.Name == "" {
		return CodexManagedBinding{}, false
	}
	return b, true
}

func withCodexBindingsLock(fn func() error) error {
	dir := codexBindingsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lockPath := filepath.Join(dir, ".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func registerCodexBinding(b CodexManagedBinding) error {
	if strings.TrimSpace(b.Name) == "" {
		return nil
	}
	if b.Directory != "" {
		b.Directory = canonicalPath(b.Directory)
	}
	if b.CreatedAt == 0 {
		b.CreatedAt = float64(time.Now().UnixNano()) / 1e9
	}
	return withCodexBindingsLock(func() error {
		return writeCodexBinding(b)
	})
}

func registerTmuxCodexBinding(spec Spec, name, target, directory, resumeID string, pol Policy) {
	if spec.Name != HarnessCodex || strings.TrimSpace(name) == "" {
		return
	}
	paneID, _ := tmuxDisplay(target, "#{pane_id}")
	panePID := 0
	if panePIDStr, err := tmuxDisplay(target, "#{pane_pid}"); err == nil {
		panePID, _ = strconv.Atoi(strings.TrimSpace(panePIDStr))
	}
	_ = registerCodexBinding(CodexManagedBinding{
		Name:      name,
		Backend:   "tmux",
		Directory: directory,
		Policy:    string(pol),
		TmuxPane:  paneID,
		PID:       panePID,
		RawID:     resumeID,
	})
}

func removeCodexBinding(name string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	_ = withCodexBindingsLock(func() error {
		_ = os.Remove(codexBindingPath(name))
		return nil
	})
}

func clearAllCodexBindings() {
	_ = withCodexBindingsLock(func() error {
		entries, _ := os.ReadDir(codexBindingsDir())
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".json") {
				_ = os.Remove(filepath.Join(codexBindingsDir(), ent.Name()))
			}
		}
		return nil
	})
}

// LookupCodexBindingByName returns the active managed binding for a Fleet Codex session name, if alive.
func LookupCodexBindingByName(name string) (CodexManagedBinding, bool) {
	if strings.TrimSpace(name) == "" {
		return CodexManagedBinding{}, false
	}
	var out CodexManagedBinding
	var ok bool
	_ = withCodexBindingsLock(func() error {
		b, found := readCodexBindingFile(codexBindingPath(name))
		if !found {
			return nil
		}
		if b.PID > 1 && !hookPIDAlive(b.PID) {
			_ = os.Remove(codexBindingPath(name))
			return nil
		}
		out = b
		ok = true
		return nil
	})
	return out, ok
}

func syncCodexBindingStateCtx(ctx context.Context, b CodexManagedBinding, rawID, cwd, transcript string) {
	if rawID == "" {
		return
	}
	spec, err := GetSpec(HarnessCodex)
	if err != nil {
		return
	}
	pol := cmp.Or(b.Policy, string(PolicyAuto))
	dir := cmp.Or(cwd, b.Directory)
	switch b.Backend {
	case "rex":
		if b.StateFile == "" {
			return
		}
		existing, hasExisting := readTrackedStateFile(b.StateFile)
		if hasExisting && existing.ID == rawID && (transcript == "" || existing.Transcript == transcript) && existing.PID == strconv.Itoa(b.PID) {
			return
		}
		started := b.CreatedAt
		if hasExisting && existing.Started > 0 {
			started = existing.Started
		}
		if started == 0 {
			started = float64(time.Now().UnixNano()) / 1e9
		}
		_ = writeTrackedStateFile(b.StateFile, trackedState{
			ID:         rawID,
			Directory:  dir,
			Transcript: cmp.Or(transcript, existing.Transcript),
			PID:        strconv.Itoa(b.PID),
			Policy:     pol,
			Started:    started,
		})
	case "tmux":
		if b.TmuxPane == "" {
			return
		}
		existing, hasExisting := parseTrackedState(tmuxShowPaneOptionCtx(ctx, b.TmuxPane, spec.PaneOption))
		if hasExisting && existing.ID == rawID && (transcript == "" || existing.Transcript == transcript) && existing.PID == strconv.Itoa(b.PID) {
			return
		}
		data, mErr := json.Marshal(trackedState{
			ID:         rawID,
			Directory:  dir,
			Transcript: cmp.Or(transcript, existing.Transcript),
			PID:        strconv.Itoa(b.PID),
			Policy:     pol,
		})
		if mErr == nil {
			_ = tmuxSetPaneOptionCtx(ctx, b.TmuxPane, spec.PaneOption, string(data))
		}
	}
}

func loadAliveCodexBindingsLocked() []CodexManagedBinding {
	entries, err := os.ReadDir(codexBindingsDir())
	if err != nil {
		return nil
	}
	alive := make([]CodexManagedBinding, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		p := filepath.Join(codexBindingsDir(), ent.Name())
		b, ok := readCodexBindingFile(p)
		if !ok {
			continue
		}
		if b.PID > 1 && !hookPIDAlive(b.PID) {
			_ = os.Remove(p)
			continue
		}
		alive = append(alive, b)
	}
	slices.SortFunc(alive, func(a, b CodexManagedBinding) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.Name, b.Name))
	})
	return alive
}

// ManagedCodexTerminal describes a live Fleet-managed Codex Rex or tmux terminal on disk.
type ManagedCodexTerminal struct {
	Name       string
	Backend    string
	RawID      string
	Transcript string
	RexSession string
	RexBlock   string
	PID        int
}

func aliveCodexRexBindingsByRawID(rawID string) []CodexManagedBinding {
	if rawID == "" {
		return nil
	}
	var out []CodexManagedBinding
	_ = withCodexBindingsLock(func() error {
		for _, b := range loadAliveCodexBindingsLocked() {
			if b.Backend == "rex" && b.RawID == rawID {
				out = append(out, b)
			}
		}
		return nil
	})
	return out
}

func collectLiveRexCodexTerminalsCtx(ctx context.Context, byName map[string]ManagedCodexTerminal) {
	spec, err := GetSpec(HarnessCodex)
	if err != nil {
		return
	}
	rDir := rexStateDir(spec.Name)
	entries, err := os.ReadDir(rDir)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(ent.Name(), ".json")
		if ValidateName(name) != nil {
			continue
		}
		st, ok := readTrackedStateFile(filepath.Join(rDir, ent.Name()))
		if !ok || ValidateUUID(st.ID) != nil {
			continue
		}
		if cur, exists := byName[name]; exists {
			if cur.RawID == st.ID && cur.Transcript == "" && st.Transcript != "" {
				cur.Transcript = st.Transcript
				byName[name] = cur
			}
			continue
		}
		_, rexBlk, wrapperAlive := rexWrapperPIDCtx(ctx, spec, name)
		pid, _ := strconv.Atoi(strings.TrimSpace(st.PID))
		if !wrapperAlive && (pid <= 1 || !hookPIDAlive(pid)) {
			continue
		}
		byName[name] = ManagedCodexTerminal{
			Name:       name,
			Backend:    "rex",
			RawID:      st.ID,
			Transcript: st.Transcript,
			RexBlock:   rexBlk,
			PID:        pid,
		}
	}
}

// ManagedCodexTerminalsCtx returns live Fleet-managed Codex terminals discovered from bindings and rex state files.
func ManagedCodexTerminalsCtx(ctx context.Context) []ManagedCodexTerminal {
	byName := make(map[string]ManagedCodexTerminal)
	_ = withCodexBindingsLock(func() error {
		for _, b := range loadAliveCodexBindingsLocked() {
			if ValidateUUID(b.RawID) != nil || ValidateName(b.Name) != nil {
				continue
			}
			transcript := ""
			if b.StateFile != "" {
				if st, ok := readTrackedStateFile(b.StateFile); ok && st.ID == b.RawID {
					transcript = st.Transcript
				}
			}
			byName[b.Name] = ManagedCodexTerminal{
				Name:       b.Name,
				Backend:    b.Backend,
				RawID:      b.RawID,
				Transcript: transcript,
				RexSession: b.RexSession,
				RexBlock:   b.RexBlock,
				PID:        b.PID,
			}
		}
		return nil
	})
	collectLiveRexCodexTerminalsCtx(ctx, byName)
	out := make([]ManagedCodexTerminal, 0, len(byName))
	for _, t := range byName {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b ManagedCodexTerminal) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

// HasManagedCodexTerminalByRawIDCtx reports whether a live Fleet-managed Codex terminal exists on disk for rawID.
func HasManagedCodexTerminalByRawIDCtx(ctx context.Context, rawID string) bool {
	if ValidateUUID(rawID) != nil {
		return false
	}
	for _, t := range ManagedCodexTerminalsCtx(ctx) {
		if t.RawID == rawID {
			return true
		}
	}
	return false
}

// ManagedCodexThreadIDs snapshots live Rex and tmux bindings before kill-all removes them.
func ManagedCodexThreadIDs() []string {
	var ids []string
	_ = withCodexBindingsLock(func() error {
		for _, b := range loadAliveCodexBindingsLocked() {
			if b.RawID != "" {
				ids = append(ids, b.RawID)
			}
		}
		return nil
	})
	return ids
}

// ResolveCodexHookContext matches a Codex hook payload back to its Fleet-managed session binding,
// atomically claiming an unclaimed binding in the same working directory on first hook arrival.
func ResolveCodexHookContext(rawID, cwd, transcript string) (CodexManagedBinding, bool) {
	return ResolveCodexThreadBindingCtx(context.Background(), rawID, cwd, transcript, true)
}

// ResolveCodexThreadBindingCtx matches a Codex thread ID back to its alive Fleet-managed session binding.
// When allowClaimUnclaimed is true, an unclaimed binding in the same canonical working directory is claimed.
func ResolveCodexThreadBindingCtx(ctx context.Context, rawID, cwd, transcript string, allowClaimUnclaimed bool) (CodexManagedBinding, bool) {
	var matched CodexManagedBinding
	var found bool
	_ = withCodexBindingsLock(func() error {
		alive := loadAliveCodexBindingsLocked()
		if rawID != "" {
			for _, b := range alive {
				if b.RawID == rawID {
					syncCodexBindingStateCtx(ctx, b, rawID, cwd, transcript)
					matched = b
					found = true
					return nil
				}
			}
		}
		if !allowClaimUnclaimed || rawID == "" || strings.HasPrefix(rawID, "pid-") || strings.TrimSpace(cwd) == "" {
			return nil
		}
		wantDir := canonicalPath(cwd)
		for _, b := range alive {
			if b.RawID != "" || canonicalPath(b.Directory) != wantDir {
				continue
			}
			b.RawID = rawID
			if err := writeCodexBinding(b); err != nil {
				return err
			}
			syncCodexBindingStateCtx(ctx, b, rawID, cwd, transcript)
			matched = b
			found = true
			return nil
		}
		return nil
	})
	return matched, found
}

// HasCodexBindingForThreadOrUnclaimedDir reports whether a live Fleet-managed Rex/tmux
// Codex binding already owns threadID or is waiting unclaimed for cwd.
func HasCodexBindingForThreadOrUnclaimedDir(threadID, cwd string) bool {
	wantDir := ""
	if strings.TrimSpace(cwd) != "" {
		wantDir = canonicalPath(cwd)
	}
	found := false
	_ = withCodexBindingsLock(func() error {
		for _, b := range loadAliveCodexBindingsLocked() {
			if threadID != "" && b.RawID == threadID {
				found = true
				return nil
			}
			if wantDir != "" && b.RawID == "" && canonicalPath(b.Directory) == wantDir {
				found = true
				return nil
			}
		}
		return nil
	})
	return found
}

// CodexTranscriptArchived confirms the active rollout moved to Codex's archive.
// An unreadable or missing transcript alone is never evidence of an archive.
func CodexTranscriptArchived(threadID, transcript string) bool {
	if transcript == "" || ValidateUUID(threadID) != nil {
		return false
	}
	name := filepath.Base(transcript)
	if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, "-"+threadID+".jsonl") {
		return false
	}
	home := codexHomeDir()
	if home == "" || !strings.HasPrefix(filepath.Clean(transcript), filepath.Join(home, "sessions")+string(filepath.Separator)) {
		return false
	}
	if _, err := os.Stat(transcript); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	info, err := os.Stat(filepath.Join(home, "archived_sessions", name))
	return err == nil && info.Mode().IsRegular()
}

func codexStateDBArchived(threadID string) bool {
	if ValidateUUID(threadID) != nil {
		return false
	}
	home := codexHomeDir()
	if home == "" {
		return false
	}
	dbPath := filepath.Join(home, "state_5.sqlite")
	if _, err := os.Stat(dbPath); err != nil {
		return false
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(dbPath),
		RawQuery: "mode=ro&_pragma=busy_timeout(1000)",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return false
	}
	defer func() { _ = db.Close() }()
	var archived int
	if err := db.QueryRow(`SELECT archived FROM threads WHERE id = ? LIMIT 1`, threadID).Scan(&archived); err != nil {
		return false
	}
	return archived != 0
}

// CodexThreadArchivedOnDisk confirms a Codex thread was archived, checking the rollout file
// move, Codex's state DB, and (when transcript is unknown) archived_sessions vs sessions.
func CodexThreadArchivedOnDisk(threadID, transcript string) bool {
	if ValidateUUID(threadID) != nil {
		return false
	}
	if transcript != "" {
		if CodexTranscriptArchived(threadID, transcript) {
			return true
		}
		return codexStateDBArchived(threadID)
	}
	if codexStateDBArchived(threadID) {
		return true
	}
	home := codexHomeDir()
	if home == "" {
		return false
	}
	archMatches, _ := filepath.Glob(filepath.Join(home, "archived_sessions", "rollout-*-"+threadID+".jsonl"))
	hasArchived := false
	for _, p := range archMatches {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			hasArchived = true
			break
		}
	}
	if !hasArchived {
		return false
	}
	activeMatches, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+threadID+".jsonl"))
	return len(activeMatches) == 0
}
