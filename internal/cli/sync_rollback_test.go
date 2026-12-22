package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
)

func TestApplySyncedFilesWithRollbackRestoresOnUnreachableLighthouse(t *testing.T) {
	etc := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etc)
	t.Setenv("FLEET_INSTALL_BIN", filepath.Join(t.TempDir(), "missing-bin"))

	oldCfg := "pki:\n  ca: /ca.crt\nfirewall:\n  outbound:\n    - port: any\n"
	newCfg := "pki:\n  ca: /ca.crt\nfirewall:\n  outbound:\n    - port: 443\n"
	if err := os.WriteFile(filepath.Join(etc, "config.yml"), []byte(oldCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	origTimeout := rollbackProbeTimeout
	origInterval := rollbackProbeInterval
	origSleep := rollbackSleepFn
	rollbackProbeTimeout = 10 * time.Millisecond
	rollbackProbeInterval = 1 * time.Millisecond
	rollbackSleepFn = func(time.Duration) {}
	defer func() {
		rollbackProbeTimeout = origTimeout
		rollbackProbeInterval = origInterval
		rollbackSleepFn = origSleep
	}()

	writeTestFile := func(path, content string, mode os.FileMode) (bool, error) {
		return paths.WriteFileAtomic(path, []byte(content), mode, nil, nil)
	}
	var reloads int
	var outBuf bytes.Buffer
	cio := &IO{Stdin: strings.NewReader(""), Stdout: &outBuf, Stderr: &outBuf}
	err := applySyncedFilesWithOpts(cio, "2026-12-13T00:00:00", core.SyncResult{
		Name:   "office",
		CA:     "CA-PEM",
		Cert:   "CERT-PEM",
		Config: &newCfg,
	}, syncRollbackOpts{
		apiURL: "http://10.213.0.1:7443",
		reloadFn: func(*IO, string, bool) string {
			reloads++
			return " (reloaded nebula)"
		},
		probeFn: func(string) error {
			return errors.New("connection refused")
		},
		writeFileFn: writeTestFile,
	})
	if err != nil {
		t.Fatalf("applySyncedFilesWithOpts: %v", err)
	}
	if reloads != 2 {
		t.Fatalf("expected 2 reloads (apply + rollback), got %d", reloads)
	}
	gotCfg, err := os.ReadFile(filepath.Join(etc, "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCfg) != oldCfg {
		t.Fatalf("expected rolled-back config.yml %q, got %q", oldCfg, string(gotCfg))
	}
	bakCfg, err := os.ReadFile(filepath.Join(etc, "config.yml.bak"))
	if err != nil || string(bakCfg) != oldCfg {
		t.Fatalf("expected config.yml.bak=%q, got %q err=%v", oldCfg, string(bakCfg), err)
	}

	// Succeeding probe keeps newCfg.
	err = applySyncedFilesWithOpts(cio, "2026-12-13T00:00:01", core.SyncResult{
		Name:   "office",
		CA:     "CA-PEM",
		Cert:   "CERT-PEM",
		Config: &newCfg,
	}, syncRollbackOpts{
		apiURL: "http://10.213.0.1:7443",
		reloadFn: func(*IO, string, bool) string {
			return ""
		},
		probeFn:     func(string) error { return nil },
		writeFileFn: writeTestFile,
	})
	if err != nil {
		t.Fatalf("applySyncedFilesWithOpts success: %v", err)
	}
	gotCfg2, _ := os.ReadFile(filepath.Join(etc, "config.yml"))
	if string(gotCfg2) != newCfg {
		t.Fatalf("expected newCfg kept when probe succeeds, got %q", string(gotCfg2))
	}
	if !strings.Contains(strings.Join(syncWatchPaths("nobody", t.TempDir()), ","), core.SyncNowReqFile) {
		t.Fatalf("expected sync-now.req in watch paths")
	}
}

func TestApplySyncedFilesWithRollbackRestoresCertsAndCA(t *testing.T) {
	etc := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etc)
	t.Setenv("FLEET_INSTALL_BIN", filepath.Join(t.TempDir(), "missing-bin"))

	oldCA := "OLD-CA-PEM"
	oldCert := "OLD-CERT-PEM"
	oldCfg := "pki:\n  ca: /ca.crt\n"
	for name, content := range map[string]string{
		"ca.crt":     oldCA,
		"host.crt":   oldCert,
		"config.yml": oldCfg,
	} {
		if err := os.WriteFile(filepath.Join(etc, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	origTimeout := rollbackProbeTimeout
	origInterval := rollbackProbeInterval
	origSleep := rollbackSleepFn
	rollbackProbeTimeout = 10 * time.Millisecond
	rollbackProbeInterval = 1 * time.Millisecond
	rollbackSleepFn = func(time.Duration) {}
	defer func() {
		rollbackProbeTimeout = origTimeout
		rollbackProbeInterval = origInterval
		rollbackSleepFn = origSleep
	}()

	writeTestFile := func(path, content string, mode os.FileMode) (bool, error) {
		return paths.WriteFileAtomic(path, []byte(content), mode, nil, nil)
	}
	var outBuf bytes.Buffer
	cio := &IO{Stdin: strings.NewReader(""), Stdout: &outBuf, Stderr: &outBuf}

	// 1. Broken host.crt alone triggers rollback and reload.
	reloads := 0
	err := applySyncedFilesWithOpts(cio, "2026-12-22T00:00:00", core.SyncResult{
		Name:   "office",
		CA:     oldCA,
		Cert:   "BROKEN-CERT-PEM",
		Config: &oldCfg,
	}, syncRollbackOpts{
		apiURL: "http://10.213.0.1:7443",
		reloadFn: func(*IO, string, bool) string {
			reloads++
			return " (reloaded nebula)"
		},
		probeFn:     func(string) error { return errors.New("handshake failed") },
		writeFileFn: writeTestFile,
	})
	if err != nil {
		t.Fatalf("broken host.crt rollback: %v", err)
	}
	if reloads != 2 {
		t.Fatalf("expected 2 reloads for host.crt rollback, got %d", reloads)
	}
	if got, _ := os.ReadFile(filepath.Join(etc, "host.crt")); string(got) != oldCert {
		t.Fatalf("expected host.crt rolled back to %q, got %q", oldCert, string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(etc, "host.crt.bak")); string(got) != oldCert {
		t.Fatalf("expected host.crt.bak=%q, got %q", oldCert, string(got))
	}

	// 2. Broken ca.crt alone triggers rollback and reload.
	reloads = 0
	err = applySyncedFilesWithOpts(cio, "2026-12-22T00:00:01", core.SyncResult{
		Name:   "office",
		CA:     "BROKEN-CA-PEM",
		Cert:   oldCert,
		Config: &oldCfg,
	}, syncRollbackOpts{
		apiURL: "http://10.213.0.1:7443",
		reloadFn: func(*IO, string, bool) string {
			reloads++
			return " (reloaded nebula)"
		},
		probeFn:     func(string) error { return errors.New("ca mismatch") },
		writeFileFn: writeTestFile,
	})
	if err != nil {
		t.Fatalf("broken ca.crt rollback: %v", err)
	}
	if reloads != 2 {
		t.Fatalf("expected 2 reloads for ca.crt rollback, got %d", reloads)
	}
	if got, _ := os.ReadFile(filepath.Join(etc, "ca.crt")); string(got) != oldCA {
		t.Fatalf("expected ca.crt rolled back to %q, got %q", oldCA, string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(etc, "ca.crt.bak")); string(got) != oldCA {
		t.Fatalf("expected ca.crt.bak=%q, got %q", oldCA, string(got))
	}
}
