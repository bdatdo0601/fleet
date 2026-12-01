package system

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

// LegacyNebulaActive reports whether this Mac still runs the Homebrew nebula service (its plist is installed).
// Sync never stops that service; only `fleet nebula switch` replaces it.
func LegacyNebulaActive() bool {
	return len(legacyNebulaLabelsPresent("")) > 0
}

// ActiveNebulaLabel returns the launchd label of the nebula service that is currently in charge.
func ActiveNebulaLabel() string {
	if legacy := legacyNebulaLabelsPresent(""); len(legacy) > 0 {
		return legacy[0]
	}
	return paths.NebulaLabel
}

// MirrorConfigToLegacy writes the root-owned config.yml into the Homebrew nebula directory as a regular file,
// so a still-running Homebrew nebula keeps receiving config and revocation updates (its PKI paths already
// point at paths.NebulaEtc()). It reports whether the mirrored file changed.
func MirrorConfigToLegacy() (bool, error) {
	raw, err := os.ReadFile(filepath.Join(paths.NebulaEtc(), "config.yml"))
	if err != nil {
		return false, err
	}
	uid, gid := rootIDs()
	return paths.WriteFileAtomic(filepath.Join(paths.LegacyNebulaEtc, "config.yml"), raw, 0o644, uid, gid)
}

// ValidateNebulaConfig runs the pinned nebula against the root-owned config in test mode.
func ValidateNebulaConfig() error {
	return ValidateNebulaConfigFile(filepath.Join(paths.NebulaEtc(), "config.yml"))
}

// ValidateNebulaConfigFile runs the pinned nebula against cfg in test mode (no tunnel is created).
func ValidateNebulaConfigFile(cfg string) error {
	out, err := exec.Command(paths.InstalledNebulaPath(), "-test", "-config", cfg).CombinedOutput()
	if err != nil {
		return fmt.Errorf("nebula -test -config %s failed: %w (%s)", cfg, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// SwitchNebula replaces the Homebrew nebula service with the root-owned fleet nebula LaunchDaemon.
// It validates the new config first, then stops the Homebrew service, starts the fleet one, and waits up to
// 45s for healthy(). On failure it rolls back to the Homebrew service, whose plist and mirrored config stay
// in place until the new service is confirmed healthy. It must run as root, detached from any SSH session
// that travels over the mesh (the tunnel drops for a few seconds).
func SwitchNebula(logf func(string, ...any), healthy func() bool) error {
	if !IsRoot() {
		return errors.New("nebula switch must run as root")
	}
	legacy := legacyNebulaLabelsPresent("")
	if len(legacy) == 0 {
		return errors.New("this Mac already runs the fleet nebula service")
	}
	if err := CopyLegacyNebulaFiles(); err != nil {
		return err
	}
	if _, err := EnsureNebula(); err != nil {
		return err
	}
	if err := ValidateNebulaConfig(); err != nil {
		return err
	}
	for _, label := range legacy {
		_, _, _, _ = Sudo(false, "launchctl", "bootout", "system/"+label)
	}
	if err := InstallDaemon(NebulaDaemonOpts()); err != nil {
		return rollbackNebulaSwitch(logf, legacy, err)
	}
	if healthy == nil {
		healthy = NebulaLoaded
	}
	deadline := time.Now().Add(45 * time.Second)
	for !healthy() {
		if time.Now().After(deadline) {
			return rollbackNebulaSwitch(logf, legacy, errors.New("fleet nebula did not bring the mesh up within 45s"))
		}
		time.Sleep(2 * time.Second)
	}
	for _, label := range legacy {
		_ = os.Remove(filepath.Join(LaunchDaemonsDir, label+".plist"))
	}
	for _, f := range nebulaMigrationFiles {
		_ = os.Remove(filepath.Join(paths.LegacyNebulaEtc, f.name))
	}
	logf("switched to the root-owned fleet nebula service (%s); removed the Homebrew nebula service", paths.NebulaLabel)
	return nil
}

func rollbackNebulaSwitch(logf func(string, ...any), legacy []string, cause error) error {
	_, _, _, _ = Sudo(false, "launchctl", "bootout", "system/"+paths.NebulaLabel)
	_ = os.Remove(filepath.Join(LaunchDaemonsDir, paths.NebulaLabel+".plist"))
	for _, label := range legacy {
		_, _, _, _ = Sudo(false, "launchctl", "bootstrap", "system", filepath.Join(LaunchDaemonsDir, label+".plist"))
	}
	logf("nebula switch rolled back to the Homebrew service: %v", cause)
	return fmt.Errorf("nebula switch rolled back: %w", cause)
}
