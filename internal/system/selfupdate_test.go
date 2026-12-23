package system

import (
	"crypto/ed25519"
	"crypto/mldsa"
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
func signTestRelease(t *testing.T, priv ed25519.PrivateKey, mlPriv *mldsa.PrivateKey, seq int64, files map[string]string) ([]byte, string, string) {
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
	mlSig, err := release.SignMLDSA(b, mlPriv)
	if err != nil {
		t.Fatal(err)
	}
	return b, release.Sign(b, priv), mlSig
}

type fakeGitHub struct {
	srv          *httptest.Server
	manifest     []byte
	sig          string
	mldsaSig     string
	etag         string
	latestReqs   int
	downloadReqs int
	assets       map[string][]byte
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{assets: map[string][]byte{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/releases/latest":
			g.latestReqs++
			if g.etag != "" && r.Header.Get("If-None-Match") == g.etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if g.etag != "" {
				w.Header().Set("ETag", g.etag)
			}
			type asset struct {
				Name string `json:"name"`
				URL  string `json:"browser_download_url"`
			}
			assets := []asset{
				{release.ManifestFile, g.srv.URL + "/dl/" + release.ManifestFile},
				{release.SignatureFile, g.srv.URL + "/dl/" + release.SignatureFile},
				{release.MLDSASignatureFile, g.srv.URL + "/dl/" + release.MLDSASignatureFile},
			}
			for name := range g.assets {
				assets = append(assets, asset{name, g.srv.URL + "/dl/" + name})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "main-test", "assets": assets})
		case r.URL.Path == "/dl/"+release.ManifestFile:
			g.downloadReqs++
			_, _ = w.Write(g.manifest)
		case r.URL.Path == "/dl/"+release.SignatureFile:
			g.downloadReqs++
			_, _ = w.Write([]byte(g.sig))
		case r.URL.Path == "/dl/"+release.MLDSASignatureFile:
			g.downloadReqs++
			_, _ = w.Write([]byte(g.mldsaSig))
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			g.downloadReqs++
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

func (g *fakeGitHub) publish(t *testing.T, priv ed25519.PrivateKey, mlPriv *mldsa.PrivateKey, seq int64, files map[string]string) {
	t.Helper()
	g.manifest, g.sig, g.mldsaSig = signTestRelease(t, priv, mlPriv, seq, files)
	g.etag = `"seq-` + time.Unix(seq, 0).UTC().Format("20060102150405") + `"`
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
	t.Parallel()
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

	hostKey := release.FleetArtifactKey(runtime.GOOS, runtime.GOARCH)
	otherArch := "amd64"
	if runtime.GOARCH == "amd64" {
		otherArch = "arm64"
	}
	files := map[string]string{hostKey: v2, release.FleetArtifactKey(runtime.GOOS, otherArch): other}

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	mlPriv, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	anchor := &release.TrustAnchor{Ed25519: []ed25519.PublicKey{pub}, MLDSA: []*mldsa.PublicKey{mlPriv.PublicKey()}}
	gh := newFakeGitHub(t)
	gh.publish(t, priv, mlPriv, 200, files)
	fetcher := &release.Fetcher{APIBase: gh.srv.URL, Repo: "o/r", AllowHTTP: true, Anchor: anchor}
	base := LighthouseUpdateOpts{
		StateDir:           filepath.Join(tmp, "state"),
		TargetBin:          targetBin,
		SymlinkPath:        symlinkPath,
		ReleaseDir:         releaseDir,
		Fetcher:            fetcher,
		HealthcheckTimeout: 50 * time.Millisecond,
		SkipDaemonControl:  true,
	}

	// A release signed by an untrusted Ed25519 or ML-DSA key is refused before anything is downloaded or installed.
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	gh.publish(t, otherPriv, mlPriv, 200, files)
	if updated, err := UpdateLighthouseFromRelease(base); err == nil || updated {
		t.Fatalf("expected untrusted Ed25519 release to be refused, got updated=%v err=%v", updated, err)
	}
	otherMLPriv, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	gh.publish(t, priv, otherMLPriv, 200, files)
	if updated, err := UpdateLighthouseFromRelease(base); err == nil || updated {
		t.Fatalf("expected untrusted ML-DSA release to be refused, got updated=%v err=%v", updated, err)
	}
	gh.publish(t, priv, mlPriv, 200, files)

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
	published, err := release.ReadPublished(releaseDir, anchor)
	if err != nil || published == nil || published.Manifest == nil || published.Manifest.Seq != 200 {
		t.Fatalf("expected published verified release seq 200, got %+v err=%v", published, err)
	}
	for _, key := range []string{hostKey, release.FleetArtifactKey(runtime.GOOS, otherArch)} {
		a := published.Manifest.Artifacts[key]
		if !release.FileMatches(filepath.Join(releaseDir, a.File), a) {
			t.Fatalf("published artifact %s does not match manifest", key)
		}
	}

	// Same release again is a no-op.
	if updated, err := UpdateLighthouseFromRelease(healthy); err != nil || updated {
		t.Fatalf("expected no-op for unchanged release, got updated=%v err=%v", updated, err)
	}

	// An older signed release is refused (replay/downgrade).
	gh.publish(t, priv, mlPriv, 150, files)
	if updated, err := UpdateLighthouseFromRelease(healthy); err == nil || updated || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected downgrade refusal, got updated=%v err=%v", updated, err)
	}
}

func TestRunAsOwnerInputPassesStdin(t *testing.T) {
	t.Parallel()
	if IsRoot() {
		t.Skip("test runs as a normal user")
	}
	out, _, err := RunAsOwnerInput("", "", nil, 5*time.Second, []byte("hello\n"), "/bin/cat")
	if err != nil || out != "hello\n" {
		t.Fatalf("RunAsOwnerInput stdin = %q err=%v", out, err)
	}
}

func TestRootTrustedPath(t *testing.T) {
	t.Parallel()
	if !RootTrustedPath("/usr/bin") {
		t.Fatal("expected /usr/bin to be root-trusted")
	}
	if RootTrustedPath(t.TempDir()) {
		t.Fatal("expected a user temp dir not to be root-trusted")
	}
	if RootTrustedPath("/tmp") {
		t.Fatal("expected world-writable /tmp not to be root-trusted")
	}

	// Non-root file matching exact artifact hash+size must still fail nebulaBinaryTrustedAndMatches.
	userBin := filepath.Join(t.TempDir(), "nebula")
	payload := []byte("matching-binary-bytes")
	if err := os.WriteFile(userBin, payload, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	want := release.Artifact{
		File:   "nebula",
		SHA256: hex.EncodeToString(sum[:]),
		Size:   int64(len(payload)),
	}
	if nebulaBinaryTrustedAndMatches(userBin, want) {
		t.Fatal("expected non-root binary to fail nebulaBinaryTrustedAndMatches even with valid hash")
	}
}

func TestStageReleaseArtifactsReadableByOwnerUnderRestrictiveUmask(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "v2")
	writeScript(t, bin, "echo 'fleet 0.1.0 (v2)'")
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	mlPriv, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	anchor := &release.TrustAnchor{Ed25519: []ed25519.PublicKey{pub}, MLDSA: []*mldsa.PublicKey{mlPriv.PublicKey()}}
	gh := newFakeGitHub(t)
	gh.publish(t, priv, mlPriv, 300, map[string]string{release.FleetArtifactKey(runtime.GOOS, runtime.GOARCH): bin})
	fetcher := &release.Fetcher{APIBase: gh.srv.URL, Repo: "o/r", AllowHTTP: true, Anchor: anchor}
	latest, err := fetcher.FetchLatestIfChanged(t.Context(), "")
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
	a := latest.Manifest.Artifacts[release.FleetArtifactKey(runtime.GOOS, runtime.GOARCH)]
	if fi, err := os.Stat(filepath.Join(stage, a.File)); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("staged binary perm = %v err=%v, want 0755", fi.Mode().Perm(), err)
	}
}

func TestRestartStaleDaemonsSkipsJobsThatAreNotLoaded(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "fleet")
	writeScript(t, bin, "true")
	restarted, err := RestartStaleDaemons(bin, "io.github.bdatdo0601.fleet.test-not-loaded-"+strings.ReplaceAll(t.Name(), "/", "-"))
	if err != nil || len(restarted) != 0 {
		t.Fatalf("RestartStaleDaemons on an unloaded job = %v, %v; want nothing restarted", restarted, err)
	}
	if launchdJobOlderThan("system/io.github.bdatdo0601.fleet.test-not-loaded", filepath.Join(t.TempDir(), "missing")) {
		t.Fatal("expected false for a missing binary")
	}
}

func TestStartedBeforeBinaryIgnoresSubsecondInstallTime(t *testing.T) {
	t.Parallel()
	installed := time.Date(2026, 12, 1, 12, 0, 52, 400_000_000, time.Local)
	sameSecond := time.Date(2026, 12, 1, 12, 0, 52, 0, time.Local) // ps lstart has whole seconds
	if startedBeforeBinary(sameSecond, installed) {
		t.Fatal("a process started in the install's second must not count as stale")
	}
	if !startedBeforeBinary(installed.Add(-2*time.Second).Truncate(time.Second), installed) {
		t.Fatal("a process started before the install must count as stale")
	}
	if startedBeforeBinary(installed.Add(3*time.Second).Truncate(time.Second), installed) {
		t.Fatal("a process started after the install must not count as stale")
	}
}

func TestReadReleaseTokenAndDisabledOTA(t *testing.T) {
	t.Setenv("FLEET_RELEASE_TOKEN", "")
	tokPath := filepath.Join(t.TempDir(), "release.token")
	if got := readReleaseToken(tokPath); got != "" {
		t.Fatalf("missing token file = %q, want empty", got)
	}
	if err := os.WriteFile(tokPath, []byte("  ghp_secret123 \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readReleaseToken(tokPath); got != "ghp_secret123" {
		t.Fatalf("readReleaseToken(file) = %q, want ghp_secret123", got)
	}
	t.Setenv("FLEET_RELEASE_TOKEN", "ghp_env_override")
	if got := readReleaseToken(tokPath); got != "ghp_env_override" {
		t.Fatalf("readReleaseToken(env) = %q, want ghp_env_override", got)
	}

	if !release.UpdatesEnabled() {
		updated, err := UpdateLighthouseFromRelease(LighthouseUpdateOpts{
			StateDir:          t.TempDir(),
			TargetBin:         filepath.Join(t.TempDir(), "fleet"),
			SkipDaemonControl: true,
		})
		if err != nil || updated {
			t.Fatalf("expected disabled OTA lighthouse update to be a no-op, got updated=%v err=%v", updated, err)
		}
		updated, err = UpdateClientFromRelease(ClientUpdateOpts{
			APIURL:        "http://127.0.0.1:1",
			ManifestBytes: []byte(`{}`),
		})
		if err != nil || updated {
			t.Fatalf("expected disabled OTA client update to be a no-op, got updated=%v err=%v", updated, err)
		}
	}
}

func TestUpdateLighthouseFromReleaseETagAndFallback(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	v1 := filepath.Join(tmp, "v1")
	v2 := filepath.Join(tmp, "v2")
	writeScript(t, v1, "echo 'fleet 0.1.0 (v1)'")
	writeScript(t, v2, "echo 'fleet 0.1.0 (v2)'")

	targetBin := filepath.Join(tmp, "libexec", "fleet")
	symlinkPath := filepath.Join(tmp, "bin", "fleet")
	releaseDir := filepath.Join(tmp, "libexec", "release")
	if _, err := InstallBinaryAtomic(v1, targetBin, symlinkPath); err != nil {
		t.Fatal(err)
	}

	hostKey := release.FleetArtifactKey(runtime.GOOS, runtime.GOARCH)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	mlPriv, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	anchor := &release.TrustAnchor{Ed25519: []ed25519.PublicKey{pub}, MLDSA: []*mldsa.PublicKey{mlPriv.PublicKey()}}
	gh := newFakeGitHub(t)
	gh.publish(t, priv, mlPriv, 400, map[string]string{hostKey: v2})
	fetcher := &release.Fetcher{APIBase: gh.srv.URL, Repo: "o/r", AllowHTTP: true, Anchor: anchor}

	// Failed health check must NOT advance ETag.
	var savedETag string
	failOpts := LighthouseUpdateOpts{
		StateDir:           filepath.Join(tmp, "state"),
		TargetBin:          targetBin,
		SymlinkPath:        symlinkPath,
		ReleaseDir:         releaseDir,
		Fetcher:            fetcher,
		HealthcheckTimeout: 20 * time.Millisecond,
		SkipDaemonControl:  true,
		HealthcheckFn:      func(string) bool { return false },
		OnETag:             func(etag string) { savedETag = etag },
	}
	if updated, err := UpdateLighthouseFromRelease(failOpts); err == nil || updated {
		t.Fatalf("expected failure on unhealthy restart, got updated=%v err=%v", updated, err)
	}
	if savedETag != "" {
		t.Fatalf("expected OnETag not called on failed update, got %q", savedETag)
	}

	// Healthy update saves ETag.
	okOpts := failOpts
	okOpts.HealthcheckFn = func(string) bool { return true }
	updated, err := UpdateLighthouseFromRelease(okOpts)
	if err != nil || !updated {
		t.Fatalf("expected healthy update, got updated=%v err=%v", updated, err)
	}
	if savedETag != gh.etag {
		t.Fatalf("expected savedETag=%q, got %q", gh.etag, savedETag)
	}

	// Next check with matching IfNoneMatch gets 304 and skips artifact/manifest downloads.
	dlBefore := gh.downloadReqs
	okOpts.IfNoneMatch = savedETag
	updated, err = UpdateLighthouseFromRelease(okOpts)
	if err != nil || updated {
		t.Fatalf("expected 304 no-op, got updated=%v err=%v", updated, err)
	}
	if gh.downloadReqs != dlBefore {
		t.Fatalf("expected 0 extra asset downloads on 304, got %d", gh.downloadReqs-dlBefore)
	}

	// Missing local releaseDir bypasses IfNoneMatch and republishes.
	if err := os.RemoveAll(releaseDir); err != nil {
		t.Fatal(err)
	}
	updated, err = UpdateLighthouseFromRelease(okOpts)
	if err != nil || !updated {
		t.Fatalf("expected republish when releaseDir missing despite matching ETag, got updated=%v err=%v", updated, err)
	}
}

func TestWaitHealthySendsEdgeTokenOnStrictLoopback(t *testing.T) {
	t.Parallel()
	const wantTok = "strict-health-edge-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sync" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Fleet-Edge-Token") != wantTok || r.Header.Get("X-Fleet-Client-IP") != "127.0.0.1" {
			http.Error(w, "direct loopback access requires edge proxy token", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	emptyDir := t.TempDir()
	if waitHealthy(srv.URL, emptyDir, true, 100*time.Millisecond, nil) {
		t.Fatal("expected waitHealthy to fail when edge.token is missing")
	}

	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "edge.token"), []byte("wrong-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if waitHealthy(srv.URL, badDir, true, 100*time.Millisecond, nil) {
		t.Fatal("expected waitHealthy to fail when edge.token mismatches")
	}

	goodDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(goodDir, "edge.token"), []byte(wantTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !waitHealthy(srv.URL, goodDir, true, time.Second, nil) {
		t.Fatal("expected waitHealthy to succeed with matching stateDir/edge.token")
	}
}
