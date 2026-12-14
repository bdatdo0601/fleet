package system

import (
	"os"
	"path/filepath"
	"runtime"
)

// EnsureSyncDaemonCurrent ensures the installed root sync LaunchDaemon / systemd units match the
// running binary's schedule (--scheduled and 60s/900s interval), triggering a detached reload only
// when the unit definition on disk actually changed.
func EnsureSyncDaemonCurrent(binPath, workDir string, isLighthouse bool, watchPaths ...string) (bool, error) {
	opts := buildSyncDaemonOpts(binPath, workDir, isLighthouse, true, watchPaths...)
	if runtime.GOOS == "linux" {
		return ensureSystemdDaemonCurrent(opts)
	}
	plistPath := filepath.Join(LaunchDaemonsDir, opts.Label+".plist")
	return ensureLaunchdDaemonCurrent(opts, plistPath, WriteRootFile, ReloadDaemonDetached)
}

func ensureLaunchdDaemonCurrent(
	opts DaemonOpts,
	plistPath string,
	writeFn func(path, content string, mode os.FileMode) (bool, error),
	reloadFn func(label, plistPath string) error,
) (bool, error) {
	plist, err := BuildDaemonPlist(opts)
	if err != nil {
		return false, err
	}
	changed, err := writeFn(plistPath, plist, 0o644)
	if err != nil || !changed {
		return changed, err
	}
	if reloadFn != nil {
		if err := reloadFn(opts.Label, plistPath); err != nil {
			return true, err
		}
	}
	return true, nil
}

func ensureSystemdDaemonCurrent(opts DaemonOpts) (bool, error) {
	changed, err := writeSystemdUnits(opts)
	if err != nil || !changed {
		return changed, err
	}
	if err := reloadSystemdDaemonDetached(opts.Label, opts.KeepAlive, opts.Interval > 0, len(opts.WatchPaths) > 0); err != nil {
		return true, err
	}
	return true, nil
}
