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
	return hasActiveRexSessionForHarness(ctx, spec, pathEnv)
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
