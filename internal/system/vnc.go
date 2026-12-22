package system

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	// VNCAnchorName is the macOS pf anchor name used by `fleet vnc harden-firewall`.
	VNCAnchorName = "com.fleet.vnc"
	// VNCAnchorPath is the pf anchor file path blocking non-loopback TCP 5900.
	VNCAnchorPath = "/etc/pf.anchors/com.fleet.vnc"
)

func buildVNCDaemonOpts(binPath, username, workDir string) DaemonOpts {
	if binPath == "" {
		binPath = paths.InstalledBinaryPath()
	}
	user := strings.TrimSpace(username)
	if user == "root" {
		user = ""
	}
	logPath := paths.VNCLogPath
	if user != "" {
		if home := paths.HomeForUser(user); home != "" {
			logPath = filepath.Join(home, "Library", "Caches", "fleet", "vnc-agent.log")
		}
	}
	if workDir == "" || !RootTrustedPath(workDir) {
		workDir = filepath.Dir(binPath)
	}
	return DaemonOpts{
		Label:     paths.VNCLabel,
		Args:      []string{binPath, "vnc-agent"},
		User:      user,
		KeepAlive: true,
		LogPath:   logPath,
		WorkDir:   workDir,
	}
}

// EnsureVNCDaemonCurrent installs or updates the boot-level `fleet vnc-agent` LaunchDaemon if its plist/unit changed.
// Because it is a LaunchDaemon (not a LaunchAgent), it runs at the macOS login window after reboot.
func EnsureVNCDaemonCurrent(binPath, username, workDir string) (bool, error) {
	opts := buildVNCDaemonOpts(binPath, username, workDir)
	if runtime.GOOS == "linux" {
		unitPath := filepath.Join(SystemdSystemDir, systemdServiceName(opts.Label))
		want, err := BuildSystemdServiceUnit(opts)
		if err != nil {
			return false, err
		}
		if cur, rErr := os.ReadFile(unitPath); rErr == nil && string(cur) == want {
			return false, nil
		}
		return true, InstallDaemon(opts)
	}
	plistPath := filepath.Join(LaunchDaemonsDir, opts.Label+".plist")
	want, err := BuildDaemonPlist(opts)
	if err != nil {
		return false, err
	}
	if cur, err := os.ReadFile(plistPath); err == nil && string(cur) == want {
		return false, nil
	}
	return true, InstallDaemon(opts)
}

// RenderVNCFirewallAnchor renders the macOS pf rule that blocks non-loopback TCP 5900.
func RenderVNCFirewallAnchor() string {
	return "# Managed by fleet vnc harden-firewall\n" +
		"block drop in quick on ! lo0 proto tcp to any port 5900\n"
}

// InstallVNCFirewallAnchor writes the pf anchor file and loads it into macOS pf when dryRun is false.
func InstallVNCFirewallAnchor(dryRun bool) (string, error) {
	rule := RenderVNCFirewallAnchor()
	if dryRun {
		return rule, nil
	}
	if !IsRoot() {
		return rule, fmt.Errorf("fleet vnc harden-firewall must run as root (use sudo or --dry-run)")
	}
	if runtime.GOOS != "darwin" {
		return rule, fmt.Errorf("pf firewall hardening is only supported on macOS")
	}
	if _, err := WriteRootFile(VNCAnchorPath, rule, 0o644); err != nil {
		return rule, err
	}
	const pfConfPath = "/etc/pf.conf"
	anchorLine := fmt.Sprintf("anchor %q", VNCAnchorName)
	loadLine := fmt.Sprintf("load anchor %q from %q", VNCAnchorName, VNCAnchorPath)
	raw, err := os.ReadFile(pfConfPath)
	if err != nil {
		return rule, fmt.Errorf("read %s: %w", pfConfPath, err)
	}
	content := string(raw)
	changed := false
	if !strings.Contains(content, anchorLine) {
		if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		content += anchorLine + "\n"
		changed = true
	}
	if !strings.Contains(content, loadLine) {
		content += loadLine + "\n"
		changed = true
	}
	if changed {
		if _, err := WriteRootFile(pfConfPath, content, 0o644); err != nil {
			return rule, err
		}
	}
	if out, err := runCmdTimeout(nil, "pfctl", "-f", pfConfPath); err != nil {
		return rule, fmt.Errorf("reload pf: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	_, _ = runCmdTimeout(nil, "pfctl", "-E")
	return rule, nil
}
