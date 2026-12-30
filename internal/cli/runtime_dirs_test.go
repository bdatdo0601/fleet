package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
)

func TestEnsureLighthouseRuntimeDirsCoreOnlyNoOp(t *testing.T) {
	tmp := t.TempDir()
	asstDir := filepath.Join(tmp, "fleet-assistant")
	hubDir := filepath.Join(tmp, "fleet-hub")
	var restarts []string
	deps := runtimeDirsDeps{
		isRoot:          func() bool { return true },
		assistantRunDir: asstDir,
		hubRunDir:       hubDir,
		lookupUser:      func(string) (int, int, error) { return 0, 0, errors.New("not found") },
		lookupGroup:     func(string) (int, error) { return 451, nil },
		daemonInstalled: func(string) bool { return false },
		daemonLoaded:    func(string) bool { return true },
		restartService:  func(label string) error { restarts = append(restarts, label); return nil },
		chown:           func(string, int, int) error { return nil },
		chmod:           os.Chmod,
	}
	var out bytes.Buffer
	ensureLighthouseRuntimeDirsWithDeps(&IO{Stdout: &out, Stderr: &out}, "ts", client.NodeConfig{Owner: "alice"}, deps)
	if _, err := os.Stat(asstDir); !os.IsNotExist(err) {
		t.Fatalf("expected Core-only lighthouse not to create %s", asstDir)
	}
	if len(restarts) != 0 {
		t.Fatalf("expected no restarts on Core-only lighthouse, got %v", restarts)
	}
}

func TestEnsureLighthouseRuntimeDirsRecreatesAfterReboot(t *testing.T) {
	tmp := t.TempDir()
	asstDir := filepath.Join(tmp, "fleet-assistant")
	hubDir := filepath.Join(tmp, "fleet-hub")
	var restarts []string
	var chowns []string
	deps := runtimeDirsDeps{
		isRoot:          func() bool { return true },
		assistantRunDir: asstDir,
		hubRunDir:       hubDir,
		lookupUser: func(name string) (int, int, error) {
			switch name {
			case "alice":
				return 501, 20, nil
			case paths.DefaultHubUser:
				return 490, 490, nil
			default:
				return 0, 0, errors.New("unknown user")
			}
		},
		lookupGroup: func(name string) (int, error) {
			if name == paths.DefaultAssistantGroup {
				return 451, nil
			}
			return 0, errors.New("unknown group")
		},
		daemonInstalled: func(label string) bool { return label == paths.AssistantLabel },
		daemonLoaded:    func(string) bool { return true },
		restartService:  func(label string) error { restarts = append(restarts, label); return nil },
		chown: func(p string, uid, gid int) error {
			chowns = append(chowns, filepath.Base(p)+":"+strconv.Itoa(uid)+":"+strconv.Itoa(gid))
			return nil
		},
		chmod: os.Chmod,
	}
	var out bytes.Buffer
	ensureLighthouseRuntimeDirsWithDeps(&IO{Stdout: &out, Stderr: &out}, "ts", client.NodeConfig{Owner: "alice"}, deps)

	// Both dirs created with expected modes.
	asstInfo, err := os.Lstat(asstDir)
	if err != nil {
		t.Fatalf("expected %s to be created: %v", asstDir, err)
	}
	if got := asstInfo.Mode() & (os.ModeSticky | os.ModePerm); got != os.ModeSticky|0o770 {
		t.Fatalf("assistant dir mode = %v, want sticky|0770", got)
	}
	hubInfo, err := os.Lstat(hubDir)
	if err != nil {
		t.Fatalf("expected %s to be created: %v", hubDir, err)
	}
	if got := hubInfo.Mode() & os.ModePerm; got != 0o750 {
		t.Fatalf("hub dir mode = %v, want 0750", got)
	}
	wantRestarts := []string{paths.ServeLabel, paths.AssistantLabel}
	if !slices.Equal(restarts, wantRestarts) {
		t.Fatalf("restarts = %v, want %v", restarts, wantRestarts)
	}
	if len(chowns) != 2 {
		t.Fatalf("expected 2 chowns, got %v", chowns)
	}

	// Second pass once all sockets exist is a pure no-op.
	for _, sock := range []string{
		paths.FleetRPCSocketPath(asstDir),
		paths.ToolPlaneSocketPath(asstDir),
		paths.AssistantSocketPath(asstDir),
	} {
		if err := os.WriteFile(sock, nil, 0o660); err != nil {
			t.Fatal(err)
		}
	}
	restarts = nil
	chowns = nil
	ensureLighthouseRuntimeDirsWithDeps(&IO{Stdout: &out, Stderr: &out}, "ts", client.NodeConfig{Owner: "alice"}, deps)
	if len(restarts) != 0 || len(chowns) != 0 {
		t.Fatalf("expected steady-state no-op, got restarts=%v chowns=%v", restarts, chowns)
	}

	// Missing serve UDS socket with existing dir restarts serve (and assistant when assistant.sock also missing).
	if err := os.Remove(paths.ToolPlaneSocketPath(asstDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(paths.AssistantSocketPath(asstDir)); err != nil {
		t.Fatal(err)
	}
	restarts = nil
	ensureLighthouseRuntimeDirsWithDeps(&IO{Stdout: &out, Stderr: &out}, "ts", client.NodeConfig{Owner: "alice"}, deps)
	if !slices.Equal(restarts, wantRestarts) {
		t.Fatalf("missing sockets restarts = %v, want %v", restarts, wantRestarts)
	}
}

func TestEnsureLighthouseRuntimeDirsRejectsSymlink(t *testing.T) {
	tmp := t.TempDir()
	realDir := filepath.Join(tmp, "real")
	if err := os.MkdirAll(realDir, 0o750); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(tmp, "fleet-assistant")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	var restarts []string
	deps := runtimeDirsDeps{
		isRoot:          func() bool { return true },
		assistantRunDir: linkDir,
		lookupUser:      func(string) (int, int, error) { return 501, 20, nil },
		lookupGroup:     func(string) (int, error) { return 451, nil },
		daemonInstalled: func(label string) bool { return label == paths.AssistantLabel },
		daemonLoaded:    func(string) bool { return true },
		restartService:  func(label string) error { restarts = append(restarts, label); return nil },
		chown:           func(string, int, int) error { t.Fatal("must not chown symlink"); return nil },
		chmod:           func(string, os.FileMode) error { t.Fatal("must not chmod symlink"); return nil },
	}
	var out bytes.Buffer
	ensureLighthouseRuntimeDirsWithDeps(&IO{Stdout: &out, Stderr: &out}, "ts", client.NodeConfig{Owner: "alice"}, deps)
	if !strings.Contains(out.String(), "refusing symlink") {
		t.Fatalf("expected symlink refusal warning, got %q", out.String())
	}
	if len(restarts) != 0 {
		t.Fatalf("expected no restarts on symlink refusal, got %v", restarts)
	}
}
