package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/release"
)

func TestCLIReleaseInitTrustAndSetTokenGuard(t *testing.T) {
	t.Run("init-trust generates keys and valid trust json", func(t *testing.T) {
		keyDir := filepath.Join(t.TempDir(), "keys")
		var out, errBuf bytes.Buffer
		cio := &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}

		code := Run([]string{"release", "init-trust", "--repo", "alice/fleet-releases", "--out-dir", keyDir}, cio)
		if code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
		}
		edInfo, err := os.Stat(filepath.Join(keyDir, "fleet-release.key"))
		if err != nil || edInfo.Mode().Perm() != 0o600 {
			t.Fatalf("ed25519 key stat = %v err=%v", edInfo, err)
		}
		mlInfo, err := os.Stat(filepath.Join(keyDir, "fleet-release-mldsa.key"))
		if err != nil || mlInfo.Mode().Perm() != 0o600 {
			t.Fatalf("mldsa key stat = %v err=%v", mlInfo, err)
		}

		dec := json.NewDecoder(strings.NewReader(out.String()))
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			t.Fatalf("decode printed trust json: %v\noutput:\n%s", err, out.String())
		}
		repo, anchor, enabled, err := release.ParseTrustJSON(raw)
		if err != nil || !enabled || repo != "alice/fleet-releases" || len(anchor.Ed25519) != 1 || len(anchor.MLDSA) != 1 {
			t.Fatalf("ParseTrustJSON = repo=%q anchor=%+v enabled=%v err=%v", repo, anchor, enabled, err)
		}
	})

	t.Run("init-trust accepts existing public keys", func(t *testing.T) {
		edPub, _, err := release.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		mlPub, _, err := release.GenerateMLDSAKey()
		if err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		cio := &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}
		code := Run([]string{
			"release", "init-trust",
			"--repo", "alice/fleet",
			"--ed25519-pub", edPub,
			"--mldsa-pub", mlPub,
		}, cio)
		if code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), `"repo": "alice/fleet"`) || !strings.Contains(out.String(), edPub) {
			t.Fatalf("unexpected output:\n%s", out.String())
		}
	})

	t.Run("set-token rejects non-root", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("test runs as root")
		}
		var out, errBuf bytes.Buffer
		cio := &IO{Stdin: strings.NewReader("ghp_test\n"), Stdout: &out, Stderr: &errBuf}
		code := Run([]string{"release", "set-token"}, cio)
		if code == 0 || !strings.Contains(errBuf.String(), "runs as root") {
			t.Fatalf("expected non-root error, got code=%d stderr=%s", code, errBuf.String())
		}
	})
}
