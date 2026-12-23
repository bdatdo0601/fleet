package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func installScriptPath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatalf("resolve install.sh: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("missing install.sh at %s: %v", p, err)
	}
	return p
}

func runInstallScript(t *testing.T, script string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestInstallScript(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("install.sh supports darwin/linux only")
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("install.sh supports amd64/arm64 only")
	}
	script := installScriptPath(t)
	asset := fmt.Sprintf("fleet-%s-%s", runtime.GOOS, runtime.GOARCH)
	payload := []byte("#!/bin/sh\necho \"fleet test-ver\"\n")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	t.Run("help", func(t *testing.T) {
		t.Parallel()
		out, err := runInstallScript(t, script, nil, "--help")
		if err != nil {
			t.Fatalf("--help failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "--repo OWNER/REPO") || !strings.Contains(out, "--from-source") {
			t.Fatalf("unexpected --help output: %s", out)
		}
	})

	t.Run("sha256sums_valid", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/" + asset:
				_, _ = w.Write(payload)
			case "/SHA256SUMS":
				_, _ = fmt.Fprintf(w, "%s  %s\n", hexSum, asset)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tmp := t.TempDir()
		instDir := filepath.Join(tmp, "libexec")
		binDir := filepath.Join(tmp, "bin")
		out, err := runInstallScript(t, script, []string{"FLEET_RELEASE_BASE_URL=" + srv.URL},
			"--no-sudo", "--install-dir", instDir, "--bin-dir", binDir)
		if err != nil {
			t.Fatalf("install with SHA256SUMS failed: %v\n%s", err, out)
		}
		installed := filepath.Join(instDir, "fleet")
		got, err := exec.Command(installed, "version").CombinedOutput()
		if err != nil || strings.TrimSpace(string(got)) != "fleet test-ver" {
			t.Fatalf("installed binary check failed: err=%v out=%q", err, string(got))
		}
		linkTarget, err := os.Readlink(filepath.Join(binDir, "fleet"))
		if err != nil || linkTarget != installed {
			t.Fatalf("expected symlink %s -> %s, got %q err=%v", filepath.Join(binDir, "fleet"), installed, linkTarget, err)
		}
	})

	t.Run("manifest_fallback_valid", func(t *testing.T) {
		t.Parallel()
		manifest, err := json.Marshal(map[string]any{
			"schema": 1,
			"artifacts": map[string]any{
				runtime.GOOS + "-" + runtime.GOARCH: map[string]any{
					"file":   asset,
					"sha256": hexSum,
					"size":   len(payload),
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/" + asset:
				_, _ = w.Write(payload)
			case "/manifest.json":
				_, _ = w.Write(manifest)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tmp := t.TempDir()
		instDir := filepath.Join(tmp, "libexec")
		binDir := filepath.Join(tmp, "bin")
		out, err := runInstallScript(t, script, []string{"FLEET_RELEASE_BASE_URL=" + srv.URL},
			"--no-sudo", "--install-dir", instDir, "--bin-dir", binDir)
		if err != nil {
			t.Fatalf("install with manifest.json failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "verified "+asset+" (manifest.json)") {
			t.Fatalf("expected manifest.json verification message, got:\n%s", out)
		}
	})

	t.Run("checksum_mismatch_fails", func(t *testing.T) {
		t.Parallel()
		badSum := strings.Repeat("0", 64)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/" + asset:
				_, _ = w.Write(payload)
			case "/SHA256SUMS":
				_, _ = fmt.Fprintf(w, "%s  %s\n", badSum, asset)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tmp := t.TempDir()
		instDir := filepath.Join(tmp, "libexec")
		binDir := filepath.Join(tmp, "bin")
		out, err := runInstallScript(t, script, []string{"FLEET_RELEASE_BASE_URL=" + srv.URL},
			"--no-sudo", "--install-dir", instDir, "--bin-dir", binDir)
		if err == nil {
			t.Fatalf("expected checksum mismatch failure, got success:\n%s", out)
		}
		if !strings.Contains(out, "SHA-256 mismatch") {
			t.Fatalf("expected SHA-256 mismatch message, got:\n%s", out)
		}
		if _, statErr := os.Stat(filepath.Join(instDir, "fleet")); !os.IsNotExist(statErr) {
			t.Fatalf("expected no binary installed on mismatch, statErr=%v", statErr)
		}
	})

	t.Run("missing_checksums_fails_closed", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/"+asset {
				_, _ = w.Write(payload)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		tmp := t.TempDir()
		instDir := filepath.Join(tmp, "libexec")
		binDir := filepath.Join(tmp, "bin")
		out, err := runInstallScript(t, script, []string{"FLEET_RELEASE_BASE_URL=" + srv.URL},
			"--no-sudo", "--install-dir", instDir, "--bin-dir", binDir)
		if err == nil {
			t.Fatalf("expected missing checksum failure, got success:\n%s", out)
		}
		if !strings.Contains(out, "no SHA-256 checksum found") {
			t.Fatalf("expected missing checksum message, got:\n%s", out)
		}
	})
}
