package system

import (
	"context"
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
	pin, err := release.NebulaForHost()
	if err != nil {
		return false
	}
	for name, want := range pin.Binaries {
		p := installedNebulaFile(name)
		if !nebulaBinaryTrustedAndMatches(p, want) {
			return false
		}
	}
	return true
}

func nebulaBinaryTrustedAndMatches(path string, want release.Artifact) bool {
	return RootTrustedPath(path) && release.FileMatches(path, want)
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
	pin, err := release.NebulaForHost()
	if err != nil {
		return false, err
	}
	if NebulaBinariesCurrent() {
		return false, nil
	}
	libexec := filepath.Dir(paths.InstalledBinaryPath())
	var stage string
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
		fmt.Printf("==> downloading nebula %s (pinned, sha256-verified)\n", pin.Version)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	files, err := nebulaFetcher.FetchNebula(ctx, pin, stage)
	if err != nil {
		return false, fmt.Errorf("fetch nebula %s: %w", pin.Version, err)
	}
	for name, src := range files {
		if err := installRootExecutable(src, installedNebulaFile(name)); err != nil {
			return false, err
		}
	}
	FirewallAllow(paths.InstalledNebulaPath())
	return true, nil
}

// installRootExecutable atomically installs src at dst as root:wheel (macOS) or root:root (Linux) 0755.
func installRootExecutable(src, dst string) error {
	if IsRoot() {
		return copyFileAtomic(src, dst)
	}
	if _, _, _, err := Sudo(true, "mkdir", "-p", filepath.Dir(dst)); err != nil {
		return err
	}
	tmp := dst + ".new." + randomSuffix()
	if _, _, _, err := Sudo(true, "install", "-m", "755", "-o", "root", "-g", rootGroupName(), src, tmp); err != nil {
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

// ValidateNebulaConfigFile runs the pinned nebula against cfg in test mode (no tunnel is created).
func ValidateNebulaConfigFile(cfg string) error {
	out, err := exec.Command(paths.InstalledNebulaPath(), "-test", "-config", cfg).CombinedOutput()
	if err != nil {
		return fmt.Errorf("nebula -test -config %s failed: %w (%s)", cfg, err, strings.TrimSpace(string(out)))
	}
	return nil
}
