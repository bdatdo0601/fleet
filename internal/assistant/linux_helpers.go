package assistant

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func discordIdentifyOS() string {
	return runtime.GOOS
}

func sandboxDoctorLabels() (backend, missingHint string) {
	if runtime.GOOS == "linux" {
		return "bubblewrap", "Install bubblewrap (`sudo apt install bubblewrap`) for native Code Mode"
	}
	return "Seatbelt", "macOS Seatbelt (/usr/bin/sandbox-exec) is required for native Code Mode"
}

func hostAccessExecDoctorHint() string {
	if runtime.GOOS == "linux" {
		return "Install bubblewrap (`sudo apt install bubblewrap`) for host_exec confinement"
	}
	return "Host exec uses Seatbelt confinement on the owner daemon"
}

func defaultOBServiceRunning(label string) bool {
	if runtime.GOOS == "linux" {
		svc := label + ".service"
		return exec.Command("systemctl", "is-active", "--quiet", svc).Run() == nil ||
			exec.Command("systemctl", "--user", "is-active", "--quiet", svc).Run() == nil
	}
	return exec.Command("launchctl", "print", "system/"+label).Run() == nil ||
		exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), label)).Run() == nil
}

// DefaultOBRunningFor reports whether obsidian-headless sync is running for the named vault.
func DefaultOBRunningFor(name, vaultPath string) bool {
	if defaultOBServiceRunning(paths.ObsidianSyncLabelFor(name)) {
		return true
	}
	if name == "" || name == PrimaryVaultName {
		if exec.Command("pgrep", "-f", "ob sync").Run() == nil {
			return true
		}
		return exec.Command("pgrep", "-f", "obsidian-headless").Run() == nil
	}
	return vaultPath != "" && exec.Command("pgrep", "-f", vaultPath).Run() == nil
}
