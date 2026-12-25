package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	upgradePollInterval     = 100 * time.Millisecond
	upgradeSlowPollInterval = 200 * time.Millisecond
)

func isUpgradeLockActive(lockDir string) bool {
	info, err := os.Stat(lockDir)
	if err != nil || !info.IsDir() {
		return false
	}
	pidBytes, err := os.ReadFile(filepath.Join(lockDir, "pid"))
	if err != nil {
		if time.Since(info.ModTime()) > 5*time.Second {
			_ = os.RemoveAll(lockDir)
			return false
		}
		return true
	}
	pid, pErr := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if pErr != nil || pid <= 0 {
		_ = os.RemoveAll(lockDir)
		return false
	}
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		_ = os.RemoveAll(lockDir)
		return false
	}
	return true
}

// IsUpgradeActive reports whether an upgrade lock is currently active for harness.
func IsUpgradeActive(harness string) bool {
	spec, err := GetSpec(harness)
	if err != nil {
		return false
	}
	return isUpgradeLockActive(upgradeLockPath(spec.Name))
}

func acquireUpgradeLock(lockDir string) (func(), error) {
	_ = isUpgradeLockActive(lockDir)
	if err := os.Mkdir(lockDir, 0o755); err != nil {
		return nil, fmt.Errorf("another upgrade is running. If it was interrupted without cleanup, remove %s", lockDir)
	}
	_ = os.WriteFile(filepath.Join(lockDir, "pid"), fmt.Appendf(nil, "%d\n", os.Getpid()), 0o644)
	var removed atomic.Bool
	return func() {
		if removed.CompareAndSwap(false, true) {
			_ = os.RemoveAll(lockDir)
		}
	}, nil
}

func loadAtomicSignal(p *atomic.Pointer[os.Signal]) os.Signal {
	if sp := p.Load(); sp != nil {
		return *sp
	}
	return nil
}

type rexUpgradeTarget struct {
	name     string
	pid      int
	stopping bool
}

// Upgrade stops all tracked Rex sessions for harness, upgrades the harness CLI, and resumes every session in place.
func Upgrade(harness, selfBin string, stdout, stderr io.Writer) (upgradeErr error) {
	stdout = cmp.Or(stdout, io.Discard)
	stderr = cmp.Or(stderr, io.Discard)
	spec, err := GetSpec(harness)
	if err != nil {
		return err
	}
	pathEnv := AugmentedPath(os.Getenv("PATH"), os.Getenv("HOME"))
	if spec.Name == HarnessClaude {
		if _, err := lookPathWithEnv("brew", pathEnv); err != nil {
			return errors.New("homebrew is required for upgrade")
		}
	}
	harnessBin, err := lookPathWithEnv(spec.Binary, pathEnv)
	if err != nil {
		return fmt.Errorf("%s is required. Install %s and sign in first", spec.Binary, spec.DisplayName)
	}

	stateRoot := stateRootFor(spec.Name)
	if err := os.MkdirAll(stateRoot, 0o755); err != nil {
		return err
	}
	removeLock, err := acquireUpgradeLock(upgradeLockPath(spec.Name))
	if err != nil {
		return err
	}
	defer removeLock()

	rexTargets, err := collectRexUpgradeTargets(spec)
	if err != nil {
		return err
	}

	self := resolveSelfBin(selfBin)
	if spec.Name == HarnessAgy && len(rexTargets) > 0 {
		if err := EnsureAgyHook(self, ""); err != nil {
			return err
		}
	}

	restartStarted := float64(time.Now().Unix())
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var interruptedSig atomic.Pointer[os.Signal]
	go func() {
		select {
		case s := <-sigCh:
			interruptedSig.Store(&s)
			cancel()
		case <-ctx.Done():
		}
	}()

	defer func() {
		restoreAllSessions(spec, restartStarted, rexTargets, removeLock, stdout, stderr, &upgradeErr)
	}()

	if err := stopTargetsForUpgrade(ctx, spec, rexTargets, stdout); err != nil {
		upgradeErr = err
		return upgradeErr
	}
	if ctx.Err() != nil {
		upgradeErr = signalErr(loadAtomicSignal(&interruptedSig))
		return upgradeErr
	}
	if err := runHarnessUpgradeCmd(ctx, spec, harnessBin, pathEnv, stdout, stderr); err != nil {
		if sig := loadAtomicSignal(&interruptedSig); sig != nil {
			upgradeErr = signalErr(sig)
		} else {
			upgradeErr = err
		}
		return upgradeErr
	}
	return
}

func signalErr(sig os.Signal) error {
	if sig == nil {
		return errors.New("upgrade interrupted")
	}
	return fmt.Errorf("upgrade interrupted by %s", sig)
}

func validateTranscriptForUpgrade(spec Spec, sessionLabel, transcript string) error {
	if spec.RequiresTranscript {
		if transcript == "" {
			return fmt.Errorf("missing transcript path in %s", sessionLabel)
		}
		if _, err := os.Stat(transcript); err != nil {
			return fmt.Errorf("no saved conversation for %s yet. Send a message in %s before upgrading", sessionLabel, spec.DisplayName)
		}
		return nil
	}
	if transcript != "" {
		if _, err := os.Stat(transcript); err != nil {
			return fmt.Errorf("no saved conversation for %s yet. Send a message in %s before upgrading", sessionLabel, spec.DisplayName)
		}
	}
	return nil
}

func collectRexUpgradeTargets(spec Spec) ([]*rexUpgradeTarget, error) {
	var targets []*rexUpgradeTarget
	rDir := rexStateDir(spec.Name)
	curBlock := os.Getenv("REX_BLOCK")
	for _, rs := range rexSessionsFor(spec) {
		rexName := strings.TrimPrefix(rs.Label, spec.Prefix)
		pid, ok := rexChildPID(spec, rexName)
		if !ok {
			continue
		}
		_, block, _ := rexWrapperPID(spec, rexName)
		if curBlock != "" && block == curBlock {
			return nil, fmt.Errorf("run upgrade from a separate terminal, outside the %s panes being restarted", spec.DisplayName)
		}
		st, ok := readTrackedStateFile(filepath.Join(rDir, rexName+".json"))
		if !ok {
			return nil, fmt.Errorf("conversation tracking is not ready in Rex session %s. Open it to complete %s's startup prompts first", rexName, spec.DisplayName)
		}
		if st.ID == "" {
			return nil, fmt.Errorf("missing conversation ID in Rex session %s", rexName)
		}
		if st.Directory != "" {
			if fi, err := os.Stat(st.Directory); err != nil || !fi.IsDir() {
				return nil, fmt.Errorf("directory no longer exists: %s", st.Directory)
			}
		}
		if err := validateTranscriptForUpgrade(spec, "Rex session "+rexName, st.Transcript); err != nil {
			return nil, err
		}
		targets = append(targets, &rexUpgradeTarget{
			name: rexName,
			pid:  pid,
		})
	}
	return targets, nil
}

func stopTargetsForUpgrade(ctx context.Context, spec Spec, rexTargets []*rexUpgradeTarget, stdout io.Writer) error {
	rDir := rexStateDir(spec.Name)
	for _, rt := range rexTargets {
		_, _ = fmt.Fprintf(stdout, "Stopping %s (rex)\n", rt.name)
		_ = os.WriteFile(filepath.Join(rDir, rt.name+".restart"), nil, 0o644)
		rt.stopping = true
		_ = syscall.Kill(rt.pid, syscall.SIGTERM)
	}

	deadline := time.Now().Add(30 * time.Second)
	for _, rt := range rexTargets {
		for syscall.Kill(rt.pid, 0) == nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%s did not stop within 30 seconds; upgrade cancelled. Wait for it to exit and rerun fleet session %s upgrade", spec.DisplayName, spec.Name)
			}
			time.Sleep(upgradePollInterval)
		}
	}
	return nil
}

func useBrewCask(ctx context.Context, binPath, caskName, pathEnv string) bool {
	brewBin, err := lookPathWithEnv("brew", pathEnv)
	if err != nil {
		return false
	}
	out, err := runCmdCaptureWithEnv(ctx, pathEnv, "brew", "--prefix")
	if err != nil {
		return false
	}
	prefix := strings.TrimSpace(out)
	if prefix == "" || !strings.HasPrefix(binPath, strings.TrimRight(prefix, "/")+"/") {
		return false
	}
	cmdCtx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, brewBin, "list", "--cask", caskName)
	cmd.Env = withEnvPath(os.Environ(), pathEnv)
	return cmd.Run() == nil
}

func runHarnessUpgradeCmd(ctx context.Context, spec Spec, harnessBin, pathEnv string, stdout, stderr io.Writer) error {
	brewBin, _ := lookPathWithEnv("brew", pathEnv)
	brewBin = cmp.Or(brewBin, "brew")
	var cmd *exec.Cmd
	switch spec.Name {
	case HarnessClaude:
		_, _ = fmt.Fprintln(stdout, "Running: brew upgrade claude-code@latest")
		cmd = exec.CommandContext(ctx, brewBin, "upgrade", "claude-code@latest")
	case HarnessAgy:
		if useBrewCask(ctx, harnessBin, "antigravity-cli", pathEnv) {
			_, _ = fmt.Fprintln(stdout, "Running: brew upgrade --cask antigravity-cli")
			cmd = exec.CommandContext(ctx, brewBin, "upgrade", "--cask", "antigravity-cli")
		} else {
			_, _ = fmt.Fprintf(stdout, "Running: %s update\n", harnessBin)
			cmd = exec.CommandContext(ctx, harnessBin, "update")
		}
	case HarnessCodex:
		if useBrewCask(ctx, harnessBin, "codex", pathEnv) {
			_, _ = fmt.Fprintln(stdout, "Running: brew upgrade --cask codex")
			cmd = exec.CommandContext(ctx, brewBin, "upgrade", "--cask", "codex")
		} else {
			_, _ = fmt.Fprintf(stdout, "Running: %s update\n", harnessBin)
			cmd = exec.CommandContext(ctx, harnessBin, "update")
		}
	}
	cmd.Env = withEnvPath(os.Environ(), pathEnv)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second
	return cmd.Run()
}

func restoreAllSessions(
	spec Spec,
	restartStarted float64,
	rexTargets []*rexUpgradeTarget,
	removeLock func(),
	stdout, stderr io.Writer,
	outErr *error,
) {
	var restoreErrs []error
	removeLock()
	for _, rt := range rexTargets {
		if !rt.stopping {
			continue
		}
		if err := waitRexResume(spec, rt, restartStarted, stdout, stderr); err != nil {
			restoreErrs = append(restoreErrs, err)
		}
	}
	if *outErr == nil && len(restoreErrs) > 0 {
		*outErr = errors.Join(restoreErrs...)
	}
}

func waitRexResume(spec Spec, rt *rexUpgradeTarget, restartStarted float64, stdout, stderr io.Writer) error {
	rDir := rexStateDir(spec.Name)
	statePath := filepath.Join(rDir, rt.name+".json")
	deadline := time.Now().Add(60 * time.Second)

	if spec.Name == HarnessClaude {
		for time.Now().Before(deadline) {
			if _, ok := rexChildPID(spec, rt.name); ok {
				if st, sOK := readTrackedStateFile(statePath); sOK && st.Started >= restartStarted {
					_, _ = fmt.Fprintf(stdout, "Resumed %s (rex)\n", rt.name)
					return nil
				}
			}
			if _, _, wOK := rexWrapperPID(spec, rt.name); !wOK {
				break
			}
			time.Sleep(upgradeSlowPollInterval)
		}
		_, _ = fmt.Fprintf(stderr, "fleet session %s: Rex session %s has not resumed yet; open it in Rex to check for startup prompts or errors.\n", spec.Name, rt.name)
		return fmt.Errorf("rex session %s did not resume", rt.name)
	}

	newPID := 0
	for time.Now().Before(deadline) {
		if cand, ok := rexChildPID(spec, rt.name); ok && cand != rt.pid {
			newPID = cand
			break
		}
		if _, _, wOK := rexWrapperPID(spec, rt.name); !wOK {
			break
		}
		time.Sleep(upgradeSlowPollInterval)
	}
	ready := false
	if newPID > 0 {
		ticks := resumeGraceTenths()
		for range ticks {
			if st, sOK := readTrackedStateFile(statePath); sOK && st.Started >= restartStarted {
				ready = true
				break
			}
			if syscall.Kill(newPID, 0) != nil {
				break
			}
			if _, _, wOK := rexWrapperPID(spec, rt.name); !wOK {
				break
			}
			time.Sleep(upgradePollInterval)
		}
		if !ready && syscall.Kill(newPID, 0) == nil {
			if _, _, wOK := rexWrapperPID(spec, rt.name); wOK {
				ready = true
			}
		}
	}
	if ready {
		_, _ = fmt.Fprintf(stdout, "Resumed %s (rex)\n", rt.name)
		return nil
	}
	_, _ = fmt.Fprintf(stderr, "fleet session %s: Rex session %s has not resumed yet; open it in Rex to check for startup prompts or errors.\n", spec.Name, rt.name)
	return fmt.Errorf("rex session %s did not resume", rt.name)
}
