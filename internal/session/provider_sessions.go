package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func hasActiveFleetSession(ctx context.Context, tgt providerTarget, pathEnv string) bool {
	if tgt.backend == "app" {
		return hasActiveAgyAppSessions()
	}
	if tgt.backend == "tmux" {
		for _, h := range []string{HarnessClaude, HarnessAgy, HarnessCodex} {
			if spec, err := GetSpec(h); err == nil && hasActiveTmuxSessionForHarness(ctx, spec, pathEnv) {
				return true
			}
		}
		return false
	}
	if tgt.backend == "rex" {
		for _, h := range []string{HarnessClaude, HarnessAgy, HarnessCodex} {
			if spec, err := GetSpec(h); err == nil && hasActiveRexSessionForHarness(ctx, spec, pathEnv) {
				return true
			}
		}
		return false
	}
	spec, err := GetSpec(tgt.harness)
	if err != nil {
		return false
	}
	return hasActiveTmuxSessionForHarness(ctx, spec, pathEnv) || hasActiveRexSessionForHarness(ctx, spec, pathEnv)
}

func hasActiveTmuxSessionForHarness(ctx context.Context, spec Spec, pathEnv string) bool {
	if _, err := lookPathWithEnv("tmux", pathEnv); err != nil {
		return false
	}
	out, err := runCmdCaptureWithEnv(ctx, pathEnv, "tmux", "list-sessions", "-F", "#{session_name}")
	if err != nil {
		return false
	}
	for ln := range strings.SplitSeq(out, "\n") {
		sess := strings.TrimSpace(ln)
		if sess == "" || !strings.HasPrefix(sess, spec.Prefix) {
			continue
		}
		if tmuxSessionHasActivePane(ctx, spec, sess, pathEnv) {
			return true
		}
	}
	return false
}

func tmuxSessionHasActivePane(ctx context.Context, spec Spec, sess, pathEnv string) bool {
	out, err := runCmdCaptureWithEnv(ctx, pathEnv, "tmux", "list-panes", "-s", "-t", "="+sess, "-F", "#{pane_id}\t#{pane_dead}\t#{pane_pid}\t#{pane_current_command}")
	if err != nil {
		return false
	}
	for ln := range strings.SplitSeq(out, "\n") {
		parts := strings.Split(ln, "\t")
		if len(parts) < 3 || parts[1] == "1" {
			continue
		}
		paneID, panePID := parts[0], parts[2]
		if len(parts) >= 4 && spec.MatchesProcess(parts[3]) {
			return true
		}
		if paneOpt, optErr := runCmdCaptureWithEnv(ctx, pathEnv, "tmux", "show-options", "-pqv", "-t", paneID, spec.PaneOption); optErr == nil && strings.TrimSpace(paneOpt) != "" {
			return true
		}
		if mgrOpt, optErr := runCmdCaptureWithEnv(ctx, pathEnv, "tmux", "show-options", "-pqv", "-t", paneID, spec.ManagedOption); optErr == nil && strings.TrimSpace(mgrOpt) == "1" {
			return true
		}
		if processOrDirectChildMatches(ctx, spec, panePID, pathEnv) {
			return true
		}
	}
	return false
}

func processOrDirectChildMatches(ctx context.Context, spec Spec, pidStr, pathEnv string) bool {
	if strings.TrimSpace(pidStr) == "" {
		return false
	}
	if cmdLine, err := runCmdCaptureWithEnv(ctx, pathEnv, "ps", "-o", "command=", "-p", pidStr); err == nil && spec.MatchesProcess(cmdLine) {
		return true
	}
	children, err := runCmdCaptureWithEnv(ctx, pathEnv, "pgrep", "-P", pidStr)
	if err != nil {
		return false
	}
	for child := range strings.SplitSeq(children, "\n") {
		childPID := strings.TrimSpace(child)
		if childPID == "" {
			continue
		}
		if cmdLine, err := runCmdCaptureWithEnv(ctx, pathEnv, "ps", "-o", "command=", "-p", childPID); err == nil && spec.MatchesProcess(cmdLine) {
			return true
		}
	}
	return false
}

func hasActiveRexSessionForHarness(ctx context.Context, spec Spec, pathEnv string) bool {
	if pidFiles, err := filepath.Glob(filepath.Join(rexStateDir(spec.Name), "*.pid")); err == nil {
		for _, p := range pidFiles {
			name := strings.TrimSuffix(filepath.Base(p), ".pid")
			if rexWrapperPIDLiveCtx(ctx, spec, name, pathEnv) {
				return true
			}
		}
	}
	if _, err := lookPathWithEnv("rex", pathEnv); err != nil {
		return false
	}
	out, err := runCmdCaptureWithEnv(ctx, pathEnv, "rex", "--autostart=false", "ls", "--json")
	if err != nil {
		return false
	}
	var resp struct {
		Sessions []rexSession `json:"sessions"`
	}
	if json.Unmarshal([]byte(out), &resp) != nil {
		return false
	}
	for _, s := range resp.Sessions {
		if strings.HasPrefix(s.Label, spec.Prefix) && s.SessionID != "" {
			return true
		}
	}
	return false
}

func rexWrapperPIDLiveCtx(ctx context.Context, spec Spec, name, pathEnv string) bool {
	raw, err := os.ReadFile(filepath.Join(rexStateDir(spec.Name), name+".pid"))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return false
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return false
	}
	cmdLine, err := runCmdCaptureWithEnv(ctx, pathEnv, "ps", "-o", "command=", "-p", strconv.Itoa(pid))
	if err != nil {
		return false
	}
	needle := "__rex-run " + name
	return strings.Contains(cmdLine, needle+" ") || strings.HasSuffix(strings.TrimSpace(cmdLine), needle)
}

func hasActiveAgyAppSessions() bool {
	states := listAppSessionStates()
	if len(states) == 0 {
		return false
	}
	if _, err := discoverAgyHub(); err != nil {
		return false
	}
	for _, st := range states {
		if _, ok := agyAppSessionActive(st.Name); ok {
			return true
		}
	}
	return false
}
