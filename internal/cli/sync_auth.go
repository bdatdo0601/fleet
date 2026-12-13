package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/system"
)

var validateSSHDConfigFn = func() error {
	sshdBin := "/usr/sbin/sshd"
	if _, err := os.Stat(sshdBin); err != nil {
		if found, lErr := exec.LookPath("sshd"); lErr == nil {
			sshdBin = found
		} else {
			return nil
		}
	}
	out, err := exec.Command(sshdBin, "-t").CombinedOutput()
	if err != nil {
		return fmt.Errorf("sshd -t failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func syncSSHUserCA(cio *IO, stamp, sshCAPub string) {
	syncSSHUserCAToDirs(cio, stamp, sshCAPub, "/etc/ssh", "/etc/ssh/sshd_config.d", system.WriteRootFile, validateSSHDConfigFn)
}

func syncSSHUserCAToDirs(
	cio *IO,
	stamp, sshCAPub, sshEtcDir, sshdDropInDir string,
	writeFn func(path, content string, mode os.FileMode) (bool, error),
	validateFn func() error,
) {
	caLine := strings.TrimSpace(sshCAPub)
	if caLine == "" {
		return
	}
	if info, err := os.Stat(sshdDropInDir); err != nil || !info.IsDir() {
		return
	}
	caPubPath := filepath.Join(sshEtcDir, "fleet_user_ca.pub")
	dropInPath := filepath.Join(sshdDropInDir, "90-fleet.conf")
	prevDropIn, hadPrev := readFileIfExists(dropInPath)

	wroteCA, err := writeFn(caPubPath, caLine+"\n", 0o644)
	if err != nil {
		cio.printf("%s ssh user CA sync warning: %v\n", stamp, err)
		return
	}
	dropInContent := fmt.Sprintf("TrustedUserCAKeys %s\n", caPubPath)
	wroteDropIn, err := writeFn(dropInPath, dropInContent, 0o644)
	if err != nil {
		cio.printf("%s ssh user CA drop-in warning: %v\n", stamp, err)
		return
	}
	if !wroteCA && !wroteDropIn {
		return
	}
	if validateFn != nil {
		if vErr := validateFn(); vErr != nil {
			cio.printf("%s ssh user CA validation failed (%v); rolling back %s\n", stamp, vErr, dropInPath)
			if hadPrev {
				_, _ = writeFn(dropInPath, prevDropIn, 0o644)
			} else {
				_ = os.Remove(dropInPath)
			}
			return
		}
	}
	cio.printf("%s updated SSH TrustedUserCAKeys (%s)\n", stamp, dropInPath)
}

func readFileIfExists(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(raw), true
}
