package system

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncSSHPQCWritesAndIsIdempotent(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	sshdDir := filepath.Join(tmp, "sshd_config.d")
	sshDir := filepath.Join(tmp, "ssh_config.d")

	calls := 0
	runCmd := func(_ []string, name string, args ...string) ([]byte, error) {
		calls++
		if name == "ssh" && len(args) == 2 && args[0] == "-Q" && args[1] == "kex" {
			return []byte("curve25519-sha256\nsntrup761x25519-sha512\nmlkem768x25519-sha256\n"), nil
		}
		return nil, errors.New("unexpected command")
	}

	changed, kexCSV, err := syncSSHPQC(sshdDir, sshDir, runCmd)
	if err != nil {
		t.Fatalf("syncSSHPQC failed: %v", err)
	}
	if !changed {
		t.Fatal("expected first syncSSHPQC call to write configs")
	}
	wantCSV := "mlkem768x25519-sha256,sntrup761x25519-sha512"
	if kexCSV != wantCSV {
		t.Fatalf("kexCSV = %q, want %q", kexCSV, wantCSV)
	}

	sshdRaw, err := os.ReadFile(filepath.Join(sshdDir, fleetSSHPQCFile))
	if err != nil {
		t.Fatal(err)
	}
	wantSSHD := fleetSSHHeader + "KexAlgorithms " + wantCSV + "\n"
	if string(sshdRaw) != wantSSHD {
		t.Fatalf("sshd config = %q, want %q", string(sshdRaw), wantSSHD)
	}

	sshRaw, err := os.ReadFile(filepath.Join(sshDir, fleetSSHPQCFile))
	if err != nil {
		t.Fatal(err)
	}
	wantSSH := fleetSSHHeader + "Host 10.213.*\n  KexAlgorithms " + wantCSV + "\n"
	if string(sshRaw) != wantSSH {
		t.Fatalf("ssh config = %q, want %q", string(sshRaw), wantSSH)
	}

	// Second run is a no-op.
	changed2, _, err := syncSSHPQC(sshdDir, sshDir, runCmd)
	if err != nil || changed2 {
		t.Fatalf("expected second syncSSHPQC to be no-op, changed=%v err=%v", changed2, err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 ssh -Q kex calls, got %d", calls)
	}
}

func TestSyncSSHPQCSkipsWhenUnsupportedAndRefusesNonFleetFiles(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	sshdDir := filepath.Join(tmp, "sshd_config.d")
	sshDir := filepath.Join(tmp, "ssh_config.d")

	noPQC := func(_ []string, _ string, _ ...string) ([]byte, error) {
		return []byte("curve25519-sha256\necdh-sha2-nistp256\n"), nil
	}
	changed, summary, err := syncSSHPQC(sshdDir, sshDir, noPQC)
	if err != nil || changed || summary != "" {
		t.Fatalf("expected no-op when no PQ kex supported, got changed=%v summary=%q err=%v", changed, summary, err)
	}
	if _, statErr := os.Stat(filepath.Join(sshdDir, fleetSSHPQCFile)); !os.IsNotExist(statErr) {
		t.Fatalf("expected no sshd drop-in created, err=%v", statErr)
	}

	// Refuse to overwrite a pre-existing file without the fleet header.
	if err := os.MkdirAll(sshdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(sshdDir, fleetSSHPQCFile)
	if err := os.WriteFile(custom, []byte("# user custom\nKexAlgorithms curve25519-sha256\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	withPQC := func(_ []string, _ string, _ ...string) ([]byte, error) {
		return []byte("mlkem768x25519-sha256\n"), nil
	}
	if _, _, err := syncSSHPQC(sshdDir, sshDir, withPQC); err == nil || !strings.Contains(err.Error(), "non-fleet") {
		t.Fatalf("expected non-fleet refusal, got %v", err)
	}
}
