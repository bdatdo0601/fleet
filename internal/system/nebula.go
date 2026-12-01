package system

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/release"
)

// nebulaFetcher is replaced in tests.
var nebulaFetcher = &release.Fetcher{}

// RootTrustedPath reports whether p and every ancestor directory are owned by root and not writable
// by group or others. Only such paths may hold files that root executes or trusts.
func RootTrustedPath(p string) bool {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false
	}
	for cur := resolved; ; cur = filepath.Dir(cur) {
		fi, err := os.Stat(cur)
		if err != nil {
			return false
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || fi.Mode().Perm()&0o022 != 0 {
			return false
		}
		if parent := filepath.Dir(cur); parent == cur {
			return true
		}
	}
}

// NebulaBinariesCurrent reports whether the root-owned nebula and nebula-cert match the compiled-in pin.
func NebulaBinariesCurrent() bool {
	for name, want := range release.Nebula.Binaries {
		if !release.FileMatches(installedNebulaFile(name), want) {
			return false
		}
	}
	return true
}

func installedNebulaFile(name string) string {
	if name == "nebula-cert" {
		return paths.InstalledNebulaCertPath()
	}
	return paths.InstalledNebulaPath()
}

// EnsureNebula installs the pinned upstream nebula and nebula-cert into the root-owned fleet libexec
// directory when they are missing or differ from the pin. It reports whether anything changed.
// Non-root callers (fleet init / fleet join) install through sudo.
func EnsureNebula() (bool, error) {
	if NebulaBinariesCurrent() {
		return false, nil
	}
	libexec := filepath.Dir(paths.InstalledBinaryPath())
	var stage string
	var err error
	if IsRoot() {
		uid, gid := rootIDs()
		if err := paths.EnsureDir(libexec, 0o755, uid, gid); err != nil {
			return false, err
		}
		stage, err = os.MkdirTemp(libexec, ".nebula-stage-*")
	} else {
		stage, err = os.MkdirTemp("", "fleet-nebula-*")
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if !IsRoot() {
		fmt.Printf("==> downloading nebula %s (pinned, sha256-verified)\n", release.Nebula.Version)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	files, err := nebulaFetcher.FetchNebula(ctx, release.Nebula, stage)
	if err != nil {
		return false, fmt.Errorf("fetch nebula %s: %w", release.Nebula.Version, err)
	}
	for name, src := range files {
		if err := installRootExecutable(src, installedNebulaFile(name)); err != nil {
			return false, err
		}
	}
	FirewallAllow(paths.InstalledNebulaPath())
	return true, nil
}

// installRootExecutable atomically installs src at dst as root:wheel 0755.
func installRootExecutable(src, dst string) error {
	if IsRoot() {
		return copyFileAtomic(src, dst)
	}
	if _, _, _, err := Sudo(true, "mkdir", "-p", filepath.Dir(dst)); err != nil {
		return err
	}
	tmp := dst + ".new." + randomSuffix()
	if _, _, _, err := Sudo(true, "install", "-m", "755", "-o", "root", "-g", "wheel", src, tmp); err != nil {
		return err
	}
	if _, _, _, err := Sudo(true, "mv", "-f", tmp, dst); err != nil {
		_, _, _, _ = Sudo(false, "rm", "-f", tmp)
		return err
	}
	return nil
}

// NebulaDaemonOpts returns the fleet-managed nebula LaunchDaemon definition.
func NebulaDaemonOpts() DaemonOpts {
	return DaemonOpts{
		Label:     paths.NebulaLabel,
		Args:      []string{paths.InstalledNebulaPath(), "-config", filepath.Join(paths.NebulaEtc(), "config.yml")},
		KeepAlive: true,
		LogPath:   paths.NebulaLogPath,
		WorkDir:   paths.NebulaEtc(),
	}
}

// StartNebula installs the pinned nebula binaries and the fleet nebula LaunchDaemon, then (re)starts it.
func StartNebula() error {
	if _, err := EnsureNebula(); err != nil {
		return err
	}
	return InstallDaemon(NebulaDaemonOpts())
}

// NebulaLoaded reports whether the fleet nebula LaunchDaemon is loaded.
func NebulaLoaded() bool {
	return LaunchdLoaded(paths.NebulaLabel)
}

// legacyNebulaLabelsPresent returns Homebrew nebula LaunchDaemon labels that still have a plist installed.
func legacyNebulaLabelsPresent(daemonsDir string) []string {
	if daemonsDir == "" {
		daemonsDir = LaunchDaemonsDir
	}
	var out []string
	for _, label := range paths.LegacyNebulaLabels {
		if _, err := os.Stat(filepath.Join(daemonsDir, label+".plist")); err == nil {
			out = append(out, label)
		}
	}
	return out
}

var nebulaMigrationFiles = []struct {
	name string
	mode os.FileMode
}{
	{"ca.crt", 0o644},
	{"host.crt", 0o644},
	{"host.key", 0o600},
	{"config.yml", 0o644},
	{"fleet.json", 0o644},
}

// nebulaMigrationBackoff spaces out retries after a rolled-back migration (each attempt drops the tunnel briefly).
const nebulaMigrationBackoff = time.Hour

func nebulaMigrationFailedMarker() string {
	return filepath.Join(paths.NebulaEtc(), ".migration-failed")
}

// NebulaMigrationBackoffActive reports whether a recent migration attempt failed and the retry should wait.
func NebulaMigrationBackoffActive() bool {
	fi, err := os.Stat(nebulaMigrationFailedMarker())
	return err == nil && time.Since(fi.ModTime()) < nebulaMigrationBackoff
}

// NeedsNebulaMigration reports whether this Mac still runs nebula from the Homebrew prefix.
func NeedsNebulaMigration() bool {
	if len(legacyNebulaLabelsPresent("")) > 0 {
		return true
	}
	_, legacyErr := os.Stat(filepath.Join(paths.LegacyNebulaEtc, "config.yml"))
	_, newErr := os.Stat(filepath.Join(paths.NebulaEtc(), "config.yml"))
	return legacyErr == nil && errors.Is(newErr, os.ErrNotExist)
}

// CopyLegacyNebulaFiles copies config, PKI, and fleet.json from the Homebrew prefix into the root-owned
// paths.NebulaEtc(), skipping files that already exist there. It is idempotent and does not touch services,
// so root sync runs it before reading fleet.json: a Mac that just installed this binary must find its node
// file at the new location even if the nebula download or service swap fails afterwards.
func CopyLegacyNebulaFiles() error {
	if !IsRoot() {
		return errors.New("nebula migration must run as root")
	}
	uid, gid := rootIDs()
	return copyNebulaFiles(paths.LegacyNebulaEtc, paths.NebulaEtc(), uid, gid)
}

// copyNebulaFiles copies each migration file from legacyDir to newEtc (owned by uid/gid when set),
// skipping files already present in newEtc and refusing anything that is not a regular file.
// PKI paths inside config.yml are rewritten from legacyDir to newEtc.
func copyNebulaFiles(legacyDir, newEtc string, uid, gid *int) error {
	if err := paths.EnsureDir(newEtc, 0o755, uid, gid); err != nil {
		return err
	}
	for _, f := range nebulaMigrationFiles {
		dst := filepath.Join(newEtc, f.name)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		src := filepath.Join(legacyDir, f.name)
		fi, err := os.Lstat(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("refusing to migrate %s: not a regular file", src)
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		content := string(raw)
		if f.name == "config.yml" {
			content = strings.ReplaceAll(content, legacyDir, newEtc)
		}
		if _, err := paths.WriteFileAtomic(dst, []byte(content), f.mode, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

// MigrateLegacyNebula moves this Mac from the Homebrew nebula service (user-writable prefix) to the
// root-owned fleet nebula LaunchDaemon. It copies config and PKI into paths.NebulaEtc(), installs the
// pinned nebula, swaps the services, and rolls back to Homebrew nebula if the new tunnel does not come up.
// It must run as root. healthy reports whether the mesh is up (nil: wait for the daemon to be running).
func MigrateLegacyNebula(logf func(string, ...any), healthy func() bool) error {
	if err := CopyLegacyNebulaFiles(); err != nil {
		return err
	}
	if _, err := EnsureNebula(); err != nil {
		return err
	}
	newEtc := paths.NebulaEtc()
	if _, err := os.Stat(filepath.Join(newEtc, "config.yml")); err != nil {
		return fmt.Errorf("no nebula config to migrate: %w", err)
	}

	legacy := legacyNebulaLabelsPresent("")
	for _, label := range legacy {
		_, _, _, _ = Sudo(false, "launchctl", "bootout", "system/"+label)
	}
	if err := InstallDaemon(NebulaDaemonOpts()); err != nil {
		return rollbackNebulaMigration(logf, legacy, err)
	}
	if healthy == nil {
		healthy = NebulaLoaded
	}
	deadline := time.Now().Add(45 * time.Second)
	for !healthy() {
		if time.Now().After(deadline) {
			return rollbackNebulaMigration(logf, legacy, errors.New("fleet nebula did not bring the mesh up within 45s"))
		}
		time.Sleep(2 * time.Second)
	}
	for _, label := range legacy {
		_ = os.Remove(filepath.Join(LaunchDaemonsDir, label+".plist"))
	}
	for _, f := range nebulaMigrationFiles {
		_ = os.Remove(filepath.Join(paths.LegacyNebulaEtc, f.name))
	}
	_ = os.Remove(nebulaMigrationFailedMarker())
	logf("migrated nebula to %s (root-owned) and removed the Homebrew nebula service", newEtc)
	return nil
}

func rollbackNebulaMigration(logf func(string, ...any), legacy []string, cause error) error {
	_, _, _, _ = Sudo(false, "launchctl", "bootout", "system/"+paths.NebulaLabel)
	_ = os.Remove(filepath.Join(LaunchDaemonsDir, paths.NebulaLabel+".plist"))
	for _, label := range legacy {
		_, _, _, _ = Sudo(false, "launchctl", "bootstrap", "system", filepath.Join(LaunchDaemonsDir, label+".plist"))
	}
	_, _ = WriteRootFile(nebulaMigrationFailedMarker(), cause.Error()+"\n", 0o644)
	logf("nebula migration rolled back to the Homebrew service (retry in %s): %v", nebulaMigrationBackoff, cause)
	return fmt.Errorf("nebula migration rolled back: %w", cause)
}
