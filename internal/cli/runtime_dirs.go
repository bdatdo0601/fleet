package cli

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

type runtimeDirsDeps struct {
	isRoot          func() bool
	assistantRunDir string
	hubRunDir       string
	lookupUser      func(name string) (uid, gid int, err error)
	lookupGroup     func(name string) (gid int, err error)
	daemonInstalled func(label string) bool
	daemonLoaded    func(label string) bool
	restartService  func(label string) error
	chown           func(path string, uid, gid int) error
	chmod           func(path string, mode os.FileMode) error
}

func defaultRuntimeDirsDeps() runtimeDirsDeps {
	return runtimeDirsDeps{
		isRoot:          system.IsRoot,
		assistantRunDir: paths.AssistantRunDir(),
		hubRunDir:       paths.DefaultHubRunDir,
		lookupUser:      paths.LookupUIDGID,
		lookupGroup: func(name string) (int, error) {
			g, err := user.LookupGroup(name)
			if err != nil {
				return 0, err
			}
			gid, err := strconv.Atoi(g.Gid)
			if err != nil {
				return 0, err
			}
			return gid, nil
		},
		daemonInstalled: system.DaemonInstalled,
		daemonLoaded:    system.LaunchdLoaded,
		restartService:  system.RestartService,
		chown:           os.Chown,
		chmod:           os.Chmod,
	}
}

func dirExists(p string) bool {
	clean := strings.TrimSpace(p)
	if clean == "" {
		return false
	}
	info, err := os.Stat(clean)
	return err == nil && info.IsDir()
}

// ensureRuntimeDir ensures dir exists as a real directory (never a symlink) with the
// expected ownership and mode. It reports whether the directory had to be created.
func ensureRuntimeDir(dir string, uid, gid int, mode os.FileMode, deps runtimeDirsDeps) (bool, error) {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." || clean == "/" {
		return false, fmt.Errorf("invalid runtime dir %q", dir)
	}
	info, err := os.Lstat(clean)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("refusing symlink at %s", clean)
		}
		if !info.IsDir() {
			return false, fmt.Errorf("%s exists and is not a directory", clean)
		}
		wantBits := mode & (os.ModeSticky | os.ModePerm)
		if info.Mode()&(os.ModeSticky|os.ModePerm) != wantBits {
			if cErr := deps.chown(clean, uid, gid); cErr != nil {
				return false, cErr
			}
			if mErr := deps.chmod(clean, mode); mErr != nil {
				return false, mErr
			}
		}
		return false, nil
	}
	if !os.IsNotExist(err) {
		return false, err
	}
	if err := os.MkdirAll(clean, mode.Perm()); err != nil {
		return false, err
	}
	if err := deps.chown(clean, uid, gid); err != nil {
		return true, err
	}
	if err := deps.chmod(clean, mode); err != nil {
		return true, err
	}
	return true, nil
}

// ensureLighthouseRuntimeDirs recreates ephemeral /var/run directories wiped by macOS reboots
// when their corresponding lighthouse daemons are installed, and recovers serve/assistant UDS
// listeners if the runtime dir or sockets were missing.
func ensureLighthouseRuntimeDirs(cio *IO, stamp string, node client.NodeConfig) {
	ensureLighthouseRuntimeDirsWithDeps(cio, stamp, node, defaultRuntimeDirsDeps())
}

func ensureLighthouseRuntimeDirsWithDeps(cio *IO, stamp string, node client.NodeConfig, deps runtimeDirsDeps) {
	if !deps.isRoot() {
		return
	}
	ensureHubRuntimeDir(cio, stamp, deps)
	ensureAssistantRuntimeDir(cio, stamp, node, deps)
}

func ensureHubRuntimeDir(cio *IO, stamp string, deps runtimeDirsDeps) {
	hubDir := strings.TrimSpace(deps.hubRunDir)
	if hubDir == "" {
		return
	}
	hUID, hGID, err := deps.lookupUser(paths.DefaultHubUser)
	if err != nil {
		return
	}
	created, dErr := ensureRuntimeDir(hubDir, hUID, hGID, 0o750, deps)
	if dErr != nil {
		cio.printf("%s hub runtime dir warning (%s): %v\n", stamp, hubDir, dErr)
	} else if created {
		cio.printf("%s recreated %s (uid=%d gid=%d)\n", stamp, hubDir, hUID, hGID)
	}
}

func resolveAssistantRunDirOwnerUID(node client.NodeConfig, deps runtimeDirsDeps) int {
	if owner := strings.TrimSpace(node.Owner); owner != "" {
		if u, _, err := deps.lookupUser(owner); err == nil {
			return u
		}
		return 0
	}
	if u, _, err := deps.lookupUser(paths.DefaultHubUser); err == nil {
		return u
	}
	return 0
}

func ensureAssistantRuntimeDir(cio *IO, stamp string, node client.NodeConfig, deps runtimeDirsDeps) {
	asstDir := strings.TrimSpace(deps.assistantRunDir)
	if asstDir == "" || !deps.daemonInstalled(paths.AssistantLabel) {
		return
	}
	asstGID, err := deps.lookupGroup(paths.DefaultAssistantGroup)
	if err != nil {
		cio.printf("%s assistant runtime dir warning: group %s lookup failed: %v\n", stamp, paths.DefaultAssistantGroup, err)
		return
	}
	ownerUID := resolveAssistantRunDirOwnerUID(node, deps)
	created, dErr := ensureRuntimeDir(asstDir, ownerUID, asstGID, os.ModeSticky|0o770, deps)
	if dErr != nil {
		cio.printf("%s assistant runtime dir warning (%s): %v\n", stamp, asstDir, dErr)
		return
	}
	if created {
		cio.printf("%s recreated %s (owner_uid=%d gid=%d)\n", stamp, asstDir, ownerUID, asstGID)
	}
	recoverAssistantSockets(cio, stamp, asstDir, created, deps)
}

func recoverAssistantSockets(cio *IO, stamp, asstDir string, created bool, deps runtimeDirsDeps) {
	missingServeSock := !fileExists(paths.FleetRPCSocketPath(asstDir)) || !fileExists(paths.ToolPlaneSocketPath(asstDir))
	missingAsstSock := !fileExists(paths.AssistantSocketPath(asstDir))
	restartedServe := false
	if (created || missingServeSock) && deps.daemonLoaded(paths.ServeLabel) {
		if rErr := deps.restartService(paths.ServeLabel); rErr != nil {
			cio.printf("%s restart %s warning: %v\n", stamp, paths.ServeLabel, rErr)
		} else {
			restartedServe = true
			cio.printf("%s restarted %s (restored assistant runtime dir/sockets)\n", stamp, paths.ServeLabel)
		}
	}
	if (created || (restartedServe && missingAsstSock)) && deps.daemonLoaded(paths.AssistantLabel) {
		if rErr := deps.restartService(paths.AssistantLabel); rErr != nil {
			cio.printf("%s restart %s warning: %v\n", stamp, paths.AssistantLabel, rErr)
		} else {
			cio.printf("%s restarted %s (restored assistant runtime dir)\n", stamp, paths.AssistantLabel)
		}
	}
}
