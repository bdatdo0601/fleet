package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const cmdTimeout = 30 * time.Second

type trackedState struct {
	ID         string  `json:"id"`
	Directory  string  `json:"directory"`
	Transcript string  `json:"transcript"`
	PID        string  `json:"pid,omitempty"`
	Policy     string  `json:"policy,omitempty"`
	Started    float64 `json:"started,omitempty"`
}

func runCmdCapture(name string, args ...string) (string, error) {
	return runCmdCaptureCtx(context.Background(), name, args...)
}

func runCmdCaptureCtx(ctx context.Context, name string, args ...string) (string, error) {
	return runCmdCaptureWithEnv(ctx, AugmentedPath(os.Getenv("PATH"), os.Getenv("HOME")), name, args...)
}

func runCmdCaptureWithEnv(parentCtx context.Context, pathEnv, name string, args ...string) (string, error) {
	bin := name
	if resolved, err := lookPathWithEnv(name, pathEnv); err == nil && resolved != "" {
		bin = resolved
	}
	ctx, cancel := context.WithTimeout(parentCtx, cmdTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = withEnvPath(os.Environ(), pathEnv)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

func parseTrackedState(raw string) (trackedState, bool) {
	if strings.TrimSpace(raw) == "" {
		return trackedState{}, false
	}
	var st trackedState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return trackedState{}, false
	}
	return st, true
}

// SessionExists reports whether a session for harness/name exists in Rex or (for agy) the Antigravity app.
func SessionExists(harness, name string) (bool, string) {
	spec, err := GetSpec(harness)
	if err != nil {
		return false, ""
	}
	session := spec.Prefix + name
	if rexSessionID(spec, session) != "" && rexSessionReady(spec, name) {
		return true, "rex"
	}
	if spec.Name == HarnessAgy {
		if _, ok := agyAppSessionActive(name); ok {
			return true, "app"
		}
	}
	return false, ""
}
