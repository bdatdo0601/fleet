package system

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/release"
)

// signTestRelease builds and signs a manifest whose artifacts are the given key -> local file paths.
func signTestRelease(t *testing.T, priv ed25519.PrivateKey, seq int64, files map[string]string) ([]byte, string) {
	t.Helper()
	m := release.Manifest{
		Schema:    release.SchemaVersion,
		Version:   "0.1.0",
		Commit:    "0123456789abcdef0123456789abcdef01234567",
		Seq:       seq,
		BuiltAt:   time.Unix(seq, 0).UTC().Format(time.RFC3339),
		Artifacts: map[string]release.Artifact{},
	}
	for key, p := range files {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		name := strings.ReplaceAll(key, "/", "-")
		m.Artifacts[key] = release.Artifact{File: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b, release.Sign(b, priv)
}

type fakeGitHub struct {
	srv      *httptest.Server
	manifest []byte
	sig      string
	assets   map[string][]byte
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{assets: map[string][]byte{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/releases/latest":
			type asset struct {
				Name string `json:"name"`
				URL  string `json:"browser_download_url"`
			}
			assets := []asset{
				{release.ManifestFile, g.srv.URL + "/dl/" + release.ManifestFile},
				{release.SignatureFile, g.srv.URL + "/dl/" + release.SignatureFile},
			}
			for name := range g.assets {
				assets = append(assets, asset{name, g.srv.URL + "/dl/" + name})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "main-test", "assets": assets})
		case r.URL.Path == "/dl/"+release.ManifestFile:
			_, _ = w.Write(g.manifest)
		case r.URL.Path == "/dl/"+release.SignatureFile:
			_, _ = w.Write([]byte(g.sig))
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			b, ok := g.assets[strings.TrimPrefix(r.URL.Path, "/dl/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGitHub) publish(t *testing.T, priv ed25519.PrivateKey, seq int64, files map[string]string) {
	t.Helper()
	g.manifest, g.sig = signTestRelease(t, priv, seq, files)
	g.assets = map[string][]byte{}
	for key, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		g.assets[strings.ReplaceAll(key, "/", "-")] = b
	}
}

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateLighthouseFromReleaseVerifiesInstallsAndPublishes(t *testing.T) {
	tmp := t.TempDir()
	v1 := filepath.Join(tmp, "v1")
	v2 := filepath.Join(tmp, "v2")
	other := filepath.Join(tmp, "other-arch")
	writeScript(t, v1, "echo 'fleet 0.1.0 (v1)'")
	writeScript(t, v2, "echo 'fleet 0.1.0 (v2)'")
	writeScript(t, other, "echo 'fleet 0.1.0 (other arch)'")

	targetBin := filepath.Join(tmp, "libexec", "fleet")
	symlinkPath := filepath.Join(tmp, "bin", "fleet")
	releaseDir := filepath.Join(tmp, "libexec", "release")
	if _, err := InstallBinaryAtomic(v1, targetBin, symlinkPath); err != nil {
		t.Fatal(err)
	}

	hostKey := release.FleetArtifactKey("darwin", runtime.GOARCH)
	otherArch := "amd64"
	if runtime.GOARCH == "amd64" {
		otherArch = "arm64"
	}
	files := map[string]string{hostKey: v2, release.FleetArtifactKey("darwin", otherArch): other}

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	gh := newFakeGitHub(t)
	gh.publish(t, priv, 200, files)
	fetcher := &release.Fetcher{APIBase: gh.srv.URL, Repo: "o/r", AllowHTTP: true, Keys: []ed25519.PublicKey{pub}}
	base := LighthouseUpdateOpts{
		StateDir:           filepath.Join(tmp, "state"),
		TargetBin:          targetBin,
		SymlinkPath:        symlinkPath,
		ReleaseDir:         releaseDir,
		Fetcher:            fetcher,
		HealthcheckTimeout: 50 * time.Millisecond,
		SkipDaemonControl:  true,
	}

	// A release signed by an untrusted key is refused before anything is downloaded or installed.
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	gh.publish(t, otherPriv, 200, files)
	if updated, err := UpdateLighthouseFromRelease(base); err == nil || updated {
		t.Fatalf("expected untrusted release to be refused, got updated=%v err=%v", updated, err)
	}
	gh.publish(t, priv, 200, files)

	// A failing health check rolls back and publishes nothing.
	failing := base
	failing.HealthcheckFn = func(string) bool { return false }
	if updated, err := UpdateLighthouseFromRelease(failing); err == nil || updated {
		t.Fatalf("expected rollback on failed health check, got updated=%v err=%v", updated, err)
	}
	if out, _ := exec.Command(targetBin, "version").CombinedOutput(); !strings.Contains(string(out), "(v1)") {
		t.Fatalf("expected v1 after rollback, got %q", out)
	}
	if _, err := os.Stat(filepath.Join(releaseDir, release.ManifestFile)); !os.IsNotExist(err) {
		t.Fatalf("expected no published manifest after rollback, err=%v", err)
	}

	healthy := base
	healthy.HealthcheckFn = func(string) bool { return true }
	updated, err := UpdateLighthouseFromRelease(healthy)
	if err != nil || !updated {
		t.Fatalf("expected healthy update, got updated=%v err=%v", updated, err)
	}
	if out, _ := exec.Command(targetBin, "version").CombinedOutput(); !strings.Contains(string(out), "(v2)") {
		t.Fatalf("expected v2 installed, got %q", out)
	}
	m, _, _, err := release.ReadPublished(releaseDir, []ed25519.PublicKey{pub})
	if err != nil || m == nil || m.Seq != 200 {
		t.Fatalf("expected published verified release seq 200, got %+v err=%v", m, err)
	}
	for _, key := range []string{hostKey, release.FleetArtifactKey("darwin", otherArch)} {
		a := m.Artifacts[key]
		if !release.FileMatches(filepath.Join(releaseDir, a.File), a) {
			t.Fatalf("published artifact %s does not match manifest", key)
		}
	}

	// Same release again is a no-op.
	if updated, err := UpdateLighthouseFromRelease(healthy); err != nil || updated {
		t.Fatalf("expected no-op for unchanged release, got updated=%v err=%v", updated, err)
	}

	// An older signed release is refused (replay/downgrade).
	gh.publish(t, priv, 150, files)
	if updated, err := UpdateLighthouseFromRelease(healthy); err == nil || updated || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected downgrade refusal, got updated=%v err=%v", updated, err)
	}
}

func TestRunAsOwnerInputPassesStdin(t *testing.T) {
	if IsRoot() {
		t.Skip("test runs as a normal user")
	}
	out, _, err := RunAsOwnerInput("", "", nil, 5*time.Second, []byte("hello\n"), "/bin/cat")
	if err != nil || out != "hello\n" {
		t.Fatalf("RunAsOwnerInput stdin = %q err=%v", out, err)
	}
}

func TestRootTrustedPath(t *testing.T) {
	if !RootTrustedPath("/usr/bin") {
		t.Fatal("expected /usr/bin to be root-trusted")
	}
	if RootTrustedPath(t.TempDir()) {
		t.Fatal("expected a user temp dir not to be root-trusted")
	}
	if RootTrustedPath("/tmp") {
		t.Fatal("expected world-writable /tmp not to be root-trusted")
	}
}

func TestStageReleaseArtifactsReadableByOwnerUnderRestrictiveUmask(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "v2")
	writeScript(t, bin, "echo 'fleet 0.1.0 (v2)'")
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	gh := newFakeGitHub(t)
	gh.publish(t, priv, 300, map[string]string{release.FleetArtifactKey("darwin", runtime.GOARCH): bin})
	fetcher := &release.Fetcher{APIBase: gh.srv.URL, Repo: "o/r", AllowHTTP: true, Keys: []ed25519.PublicKey{pub}}
	latest, err := fetcher.FetchLatest(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	stage, err := stageReleaseArtifacts(t.Context(), fetcher, latest, filepath.Join(tmp, "libexec", "release"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if fi, err := os.Stat(stage); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("stage dir perm = %v err=%v, want 0755", fi.Mode().Perm(), err)
	}
	a := latest.Manifest.Artifacts[release.FleetArtifactKey("darwin", runtime.GOARCH)]
	if fi, err := os.Stat(filepath.Join(stage, a.File)); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("staged binary perm = %v err=%v, want 0755", fi.Mode().Perm(), err)
	}
}

func TestCopyNebulaFilesMovesNodeIdentityAndRewritesPKIPaths(t *testing.T) {
	tmp := t.TempDir()
	legacy := filepath.Join(tmp, "homebrew", "etc", "nebula")
	newEtc := filepath.Join(tmp, "etc", "fleet", "nebula")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"fleet.json": `{"name":"laptop","api":"http://10.213.0.1:7443","owner":"me"}`,
		"ca.crt":     "CA",
		"host.crt":   "CERT",
		"host.key":   "KEY",
		"config.yml": "pki:\n  ca: " + legacy + "/ca.crt\n  key: " + legacy + "/host.key\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(legacy, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A file already at the new location is kept, not overwritten.
	if err := os.MkdirAll(newEtc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newEtc, "host.crt"), []byte("NEWER"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := copyNebulaFiles(legacy, newEtc, nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(newEtc, "fleet.json")); err != nil || string(b) != files["fleet.json"] {
		t.Fatalf("fleet.json not copied: %q err=%v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(newEtc, "host.crt")); string(b) != "NEWER" {
		t.Fatalf("existing host.crt overwritten: %q", b)
	}
	cfg, _ := os.ReadFile(filepath.Join(newEtc, "config.yml"))
	if strings.Contains(string(cfg), legacy) || !strings.Contains(string(cfg), newEtc+"/ca.crt") {
		t.Fatalf("config.yml PKI paths not rewritten:\n%s", cfg)
	}
	if fi, err := os.Stat(filepath.Join(newEtc, "host.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("host.key mode = %v err=%v, want 0600", fi.Mode().Perm(), err)
	}

	// Symlinks in the user-writable legacy directory are refused.
	legacy2 := filepath.Join(tmp, "legacy2")
	_ = os.MkdirAll(legacy2, 0o755)
	_ = os.Symlink("/etc/hosts", filepath.Join(legacy2, "ca.crt"))
	if err := copyNebulaFiles(legacy2, filepath.Join(tmp, "new2"), nil, nil); err == nil {
		t.Fatal("expected symlinked legacy file to be refused")
	}
}
