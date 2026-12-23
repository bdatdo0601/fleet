package session

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func setupFakeCodexEnv(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")
	t.Setenv("FLEET_CODEX_SKIP_REMOTE_CONTROL", "1")
	t.Setenv("FLEET_CODEX_NO_DAEMON", "1")
	t.Setenv("FLEET_SKIP_AUTO_TRUST", "1")
	t.Setenv("REX_SESSION", "rex-sess-test")
	t.Setenv("REX_BLOCK", "rex-blk-test")

	binDir := t.TempDir()
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return binDir
}

func writeFakeCodexScript(t *testing.T, binDir, scriptBody string) {
	t.Helper()
	codexBin := filepath.Join(binDir, "codex")
	if err := os.WriteFile(codexBin, []byte("#!/bin/sh\n"+scriptBody+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestRunRexWrapperWithExitNormalAndSignal(t *testing.T) {
	const threadID = "01961111-1234-7000-8000-0000000000f1"
	t.Run("normal_exit_invokes_onExit", func(t *testing.T) {
		binDir := setupFakeCodexEnv(t)
		writeFakeCodexScript(t, binDir, `
if [ "$1" = "--help" ]; then exit 0; fi
printf '{"id":"`+threadID+`","directory":"/tmp","pid":"%s","policy":"auto","started":1}\n' "$$" > "$FLEET_SESSION_STATE_FILE"
exit 0
`)
		var exits []RexExitInfo
		var out, errBuf bytes.Buffer
		err := RunRexWrapper(HarnessCodex, "normal-exit", "", PolicyAuto, "", "", func(info RexExitInfo) {
			exits = append(exits, info)
		}, &out, &errBuf)
		if err != nil {
			t.Fatalf("RunRexWrapper returned error: %v", err)
		}
		if len(exits) != 1 {
			t.Fatalf("expected 1 onExit call, got %d", len(exits))
		}
		got := exits[0]
		if got.Harness != HarnessCodex || got.Name != "normal-exit" || got.RawID != threadID ||
			got.PID <= 0 || got.RexSession != "rex-sess-test" || got.RexBlock != "rex-blk-test" || got.FleetKill {
			t.Fatalf("unexpected RexExitInfo: %+v", got)
		}
	})

	t.Run("sigterm_invokes_onExit", func(t *testing.T) {
		binDir := setupFakeCodexEnv(t)
		startedFile := filepath.Join(t.TempDir(), "started")
		writeFakeCodexScript(t, binDir, `
if [ "$1" = "--help" ]; then exit 0; fi
printf '{"id":"`+threadID+`","directory":"/tmp","pid":"%s","policy":"auto","started":1}\n' "$$" > "$FLEET_SESSION_STATE_FILE"
echo "$$" > '`+startedFile+`'
exec sleep 30
`)
		var exits []RexExitInfo
		done := make(chan error, 1)
		go func() {
			var out, errBuf bytes.Buffer
			done <- RunRexWrapper(HarnessCodex, "sig-exit", "", PolicyAuto, "", "", func(info RexExitInfo) {
				exits = append(exits, info)
			}, &out, &errBuf)
		}()

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(startedFile); err == nil {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if _, err := os.Stat(startedFile); err != nil {
			t.Fatal("fake codex child did not start in time")
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("RunRexWrapper did not exit after SIGTERM")
		}
		if len(exits) != 1 || exits[0].RawID != threadID || exits[0].PID <= 0 || exits[0].FleetKill {
			t.Fatalf("unexpected onExit calls after SIGTERM: %+v", exits)
		}
	})
}

func TestRunRexWrapperWithExitSuppressesOnFleetKillAndRestart(t *testing.T) {
	const threadID = "01961111-1234-7000-8000-0000000000f2"

	t.Run("fleet_kill_marker_suppresses_onExit", func(t *testing.T) {
		binDir := setupFakeCodexEnv(t)
		fleetKillPath := filepath.Join(rexStateDir(HarnessCodex), "kill-me.fleet-kill")
		pidFile := filepath.Join(rexStateDir(HarnessCodex), "kill-me.pid")
		writeFakeCodexScript(t, binDir, `
if [ "$1" = "--help" ]; then exit 0; fi
printf '{"id":"`+threadID+`","directory":"/tmp","pid":"%s","policy":"auto","started":1}\n' "$$" > "$FLEET_SESSION_STATE_FILE"
while [ ! -f "`+fleetKillPath+`" ]; do sleep 0.02; done
exit 0
`)
		// Wait for the wrapper to finish cleanup before returning so removeRexStartupFiles
		// does not race ahead of the child observing .fleet-kill.
		rexScript := `#!/bin/sh
i=0
while [ -f "` + pidFile + `" ] && [ "$i" -lt 500 ]; do
  sleep 0.01
  i=$((i + 1))
done
exit 0
`
		rexBin := filepath.Join(binDir, "rex")
		if err := os.WriteFile(rexBin, []byte(rexScript), 0o755); err != nil {
			t.Fatal(err)
		}
		spec, err := GetSpec(HarnessCodex)
		if err != nil {
			t.Fatal(err)
		}

		var exits []RexExitInfo
		done := make(chan error, 1)
		go func() {
			var out, errBuf bytes.Buffer
			done <- RunRexWrapper(HarnessCodex, "kill-me", "", PolicyAuto, "", "", func(info RexExitInfo) {
				exits = append(exits, info)
			}, &out, &errBuf)
		}()

		stateFile := filepath.Join(rexStateDir(HarnessCodex), "kill-me.json")
		ready := false
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			_, stateErr := os.Stat(stateFile)
			_, pidErr := os.Stat(pidFile)
			if stateErr == nil && pidErr == nil {
				ready = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !ready {
			t.Fatalf("timed out waiting for %s and %s before killRexSession", stateFile, pidFile)
		}
		var out bytes.Buffer
		if err := killRexSession(spec, "kill-me", "rex-sess-test", &out); err != nil {
			t.Fatalf("killRexSession failed: %v", err)
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("wrapper did not exit after kill-me.fleet-kill")
		}
		if len(exits) != 0 {
			t.Fatalf("expected onExit suppressed by .fleet-kill marker, got %+v", exits)
		}
	})

	t.Run("upgrade_restart_marker_does_not_invoke_onExit_until_final_exit", func(t *testing.T) {
		binDir := setupFakeCodexEnv(t)
		countFile := filepath.Join(t.TempDir(), "count")
		restartPath := filepath.Join(rexStateDir(HarnessCodex), "restart-me.restart")
		writeFakeCodexScript(t, binDir, `
if [ "$1" = "--help" ]; then exit 0; fi
c=0
if [ -f '`+countFile+`' ]; then c=$(cat '`+countFile+`'); fi
c=$((c + 1))
echo "$c" > '`+countFile+`'
printf '{"id":"`+threadID+`","directory":"/tmp","pid":"%s","policy":"auto","started":%s}\n' "$$" "$c" > "$FLEET_SESSION_STATE_FILE"
if [ "$c" -eq 1 ]; then
  touch "`+restartPath+`"
fi
exit 0
`)
		var exits []RexExitInfo
		var out, errBuf bytes.Buffer
		err := RunRexWrapper(HarnessCodex, "restart-me", "", PolicyAuto, "", "", func(info RexExitInfo) {
			exits = append(exits, info)
		}, &out, &errBuf)
		if err != nil {
			t.Fatalf("RunRexWrapper failed: %v", err)
		}
		rawCount, err := os.ReadFile(countFile)
		if err != nil || strings.TrimSpace(string(rawCount)) != "2" {
			t.Fatalf("expected 2 child runs across restart marker, got %q err=%v", string(rawCount), err)
		}
		if len(exits) != 1 || exits[0].RawID != threadID {
			t.Fatalf("expected exactly 1 onExit call after restart loop finished, got %+v", exits)
		}
	})
}

func TestResolveCodexThreadBindingNoClaim(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "0")

	workDir := t.TempDir()
	unclaimed := CodexManagedBinding{
		Name:      "unclaimed-1",
		Backend:   "rex",
		Directory: workDir,
		Policy:    string(PolicyAuto),
		PID:       os.Getpid(),
		CreatedAt: 100,
	}
	if err := registerCodexBinding(unclaimed); err != nil {
		t.Fatal(err)
	}

	const threadA = "01961111-1234-7000-8000-0000000000e1"
	if _, ok := ResolveCodexThreadBindingCtx(t.Context(), threadA, workDir, "", false); ok {
		t.Fatal("expected allowClaimUnclaimed=false not to claim unclaimed binding")
	}
	if b, ok := readCodexBindingFile(codexBindingPath("unclaimed-1")); !ok || b.RawID != "" {
		t.Fatalf("expected unclaimed binding to remain unclaimed, got %+v ok=%v", b, ok)
	}

	const threadB = "01961111-1234-7000-8000-0000000000e2"
	bound := CodexManagedBinding{
		Name:      "bound-1",
		Backend:   "rex",
		Directory: workDir,
		Policy:    string(PolicyAuto),
		StateFile: filepath.Join(t.TempDir(), "bound-1.json"),
		PID:       os.Getpid(),
		RawID:     threadB,
		CreatedAt: 200,
	}
	if err := registerCodexBinding(bound); err != nil {
		t.Fatal(err)
	}
	got, ok := ResolveCodexThreadBindingCtx(t.Context(), threadB, workDir, "", false)
	if !ok || got.Name != "bound-1" || got.RawID != threadB {
		t.Fatalf("expected exact bound match, got %+v ok=%v", got, ok)
	}
	var st trackedState
	raw, err := os.ReadFile(bound.StateFile)
	if err != nil || json.Unmarshal(raw, &st) != nil || st.ID != threadB {
		t.Fatalf("expected state file synced for bound match, got %s err=%v", string(raw), err)
	}
}

func TestKillRexByRawIDUsesBindingAndBlockInspect(t *testing.T) {
	binDir := setupFakeCodexEnv(t)
	logFile := filepath.Join(t.TempDir(), "rex.log")
	const (
		threadID  = "01961111-1234-7000-8000-0000000000f9"
		sessionID = "session:01961111-1234-7000-8000-0000000000aa"
		blockID   = "block:01961111-1234-7000-8000-0000000000bb"
	)
	// Fake rex returns a renamed session label in `ls` (no `codex-renamed-1` prefix),
	// resolves block -> session on `block inspect`, and logs `kill` calls.
	rexScript := `#!/bin/sh
echo "$*" >> '` + logFile + `'
case "$*" in
  *"ls --json"*)
    printf '{"sessions":[{"label":"user-renamed","session_id":"` + sessionID + `"}]}\n'
    ;;
  *"block inspect ` + blockID + ` --json"*)
    printf '{"session_id":"` + sessionID + `"}\n'
    ;;
  *"kill ` + sessionID + `"*)
    exit 0
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(binDir, "rex"), []byte(rexScript), 0o755); err != nil {
		t.Fatal(err)
	}
	// Register binding only (no rex/*.json file) and omit RexSession so killRexByRawID must use block inspect.
	if err := registerCodexBinding(CodexManagedBinding{
		Name:      "renamed-1",
		Backend:   "rex",
		Directory: t.TempDir(),
		Policy:    string(PolicyAuto),
		RexBlock:  blockID,
		PID:       os.Getpid(),
		RawID:     threadID,
	}); err != nil {
		t.Fatal(err)
	}
	spec, err := GetSpec(HarnessCodex)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !killRexByRawID(spec, threadID, &out) {
		logBytes, _ := os.ReadFile(logFile)
		t.Fatalf("expected killRexByRawID to kill renamed session via block inspect; rex log:\n%s", string(logBytes))
	}
	logBytes, _ := os.ReadFile(logFile)
	if !strings.Contains(string(logBytes), "kill "+sessionID) {
		t.Fatalf("expected rex kill %s in log, got:\n%s", sessionID, string(logBytes))
	}
}
