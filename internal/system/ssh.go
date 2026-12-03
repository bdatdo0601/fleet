package system

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	fleetSSHHeader   = "# managed by fleet\n"
	fleetSSHPQCFile  = "201-fleet-pqc.conf"
	defaultSSHDDir   = "/etc/ssh/sshd_config.d"
	defaultSSHDir    = "/etc/ssh/ssh_config.d"
	defaultSSHDBin   = "/usr/sbin/sshd"
	defaultMeshHosts = "10.213.*"
)

// PreferredSSHPQCKex lists post-quantum SSH key exchange algorithms in preference order.
var PreferredSSHPQCKex = []string{
	"mlkem768x25519-sha256",
	"mlkem768nistp256-sha256",
	"sntrup761x25519-sha512",
}

type sshCmdFn func(env []string, name string, args ...string) ([]byte, error)

func intersectSSHKex(rawOutput string) []string {
	supported := make(map[string]bool)
	for line := range strings.SplitSeq(rawOutput, "\n") {
		if k := strings.TrimSpace(line); k != "" {
			supported[k] = true
		}
	}
	var out []string
	for _, alg := range PreferredSSHPQCKex {
		if supported[alg] && !slices.Contains(out, alg) {
			out = append(out, alg)
		}
	}
	return out
}

func writeFleetSSHConfig(dir, content string, isSystemDir bool) (bool, string, error) {
	if err := ensureRootDir(dir); err != nil {
		return false, "", err
	}
	target := filepath.Join(dir, fleetSSHPQCFile)
	if raw, err := os.ReadFile(target); err == nil {
		if !strings.HasPrefix(string(raw), fleetSSHHeader) {
			return false, "", fmt.Errorf("refusing to overwrite non-fleet SSH config %s", target)
		}
	} else if !os.IsNotExist(err) {
		return false, "", err
	}
	var (
		wrote bool
		err   error
	)
	if IsRoot() || isSystemDir {
		wrote, err = WriteRootFile(target, content, 0o644)
	} else {
		wrote, err = paths.WriteFileAtomic(target, []byte(content), 0o644, nil, nil)
	}
	return wrote, target, err
}

// SyncSSHPQC writes post-quantum KexAlgorithms drop-ins for sshd and ssh (scoped to 10.213.*)
// using the supported subset of PreferredSSHPQCKex.
func SyncSSHPQC(sshdDir, sshDir string) (bool, string, error) {
	return syncSSHPQC(sshdDir, sshDir, runCmdTimeout)
}

func syncSSHPQC(sshdDir, sshDir string, runCmd sshCmdFn) (bool, string, error) {
	if runCmd == nil {
		runCmd = runCmdTimeout
	}
	out, err := runCmd(nil, "ssh", "-Q", "kex")
	if err != nil {
		return false, "", fmt.Errorf("ssh -Q kex failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	kex := intersectSSHKex(string(out))
	if len(kex) == 0 {
		return false, "", nil
	}
	kexCSV := strings.Join(kex, ",")
	changed := false

	if sshdDir != "" {
		sshdContent := fmt.Sprintf("%sKexAlgorithms %s\n", fleetSSHHeader, kexCSV)
		isSystem := sshdDir == defaultSSHDDir
		wrote, target, err := writeFleetSSHConfig(sshdDir, sshdContent, isSystem)
		if err != nil {
			return false, "", err
		}
		if wrote && isSystem {
			if tOut, tErr := runCmd(nil, defaultSSHDBin, "-t"); tErr != nil {
				_ = removeRootFile(target)
				return false, "", fmt.Errorf("sshd -t rejected %s: %w (%s)", target, tErr, strings.TrimSpace(string(tOut)))
			}
		}
		changed = changed || wrote
	}

	if sshDir != "" {
		sshContent := fmt.Sprintf("%sHost %s\n  KexAlgorithms %s\n", fleetSSHHeader, defaultMeshHosts, kexCSV)
		wrote, _, err := writeFleetSSHConfig(sshDir, sshContent, sshDir == defaultSSHDir)
		if err != nil {
			return changed, "", err
		}
		changed = changed || wrote
	}

	if !changed {
		return false, "", nil
	}
	return true, kexCSV, nil
}
