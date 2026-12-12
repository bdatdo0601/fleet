package release

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testManifest(seq int64) Manifest {
	return Manifest{
		Schema:  SchemaVersion,
		Version: "0.1.0",
		Commit:  "0123456789abcdef0123456789abcdef01234567",
		Seq:     seq,
		BuiltAt: "2026-12-01T00:00:00Z",
		Artifacts: map[string]Artifact{
			FleetArtifactKey("darwin", "arm64"): {File: "fleet-darwin-arm64", SHA256: strings.Repeat("a", 64), Size: 10},
		},
	}
}

func TestEmbeddedTrustAnchorParses(t *testing.T) {
	repo, err := TrustedRepo()
	if err != nil || repo == "" {
		t.Fatalf("trust.json must parse: repo=%q err=%v", repo, err)
	}
	anchor := TrustedAnchor()
	if len(anchor.Ed25519) == 0 || len(anchor.MLDSA) == 0 {
		t.Fatalf("expected embedded Ed25519 and ML-DSA keys in trust.json, got %+v", anchor)
	}
}

func TestSignVerifyRejectsTamperUnknownKeyAndUnknownFields(t *testing.T) {
	pubB64, privB64, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicKey(pubB64)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := ParsePrivateKey(privB64)
	if err != nil {
		t.Fatal(err)
	}
	mlPubB64, mlPrivB64, err := GenerateMLDSAKey()
	if err != nil {
		t.Fatal(err)
	}
	mlPub, err := ParseMLDSAPublicKey(mlPubB64)
	if err != nil {
		t.Fatal(err)
	}
	mlPriv, err := ParseMLDSAPrivateKey(mlPrivB64)
	if err != nil {
		t.Fatal(err)
	}
	anchor := &TrustAnchor{Ed25519: []ed25519.PublicKey{pub}, MLDSA: []*mldsa.PublicKey{mlPub}}
	m := testManifest(42)
	b, _ := json.Marshal(m)
	sig := Sign(b, priv)
	mlSig, err := SignMLDSA(b, mlPriv)
	if err != nil {
		t.Fatal(err)
	}

	got, err := VerifyWithKeys(b, sig, mlSig, anchor)
	if err != nil || got.Seq != 42 {
		t.Fatalf("VerifyWithKeys = %+v, %v", got, err)
	}
	// Missing or invalid ML-DSA signature must fail closed even when Ed25519 is valid.
	if _, err := VerifyWithKeys(b, sig, "", anchor); err == nil {
		t.Fatal("expected missing ML-DSA signature to fail")
	}
	if _, err := VerifyWithKeys(b, sig, "invalid", anchor); err == nil {
		t.Fatal("expected invalid ML-DSA signature to fail")
	}
	// Missing or invalid Ed25519 signature must fail closed even when ML-DSA is valid.
	if _, err := VerifyWithKeys(b, "", mlSig, anchor); err == nil {
		t.Fatal("expected missing Ed25519 signature to fail")
	}
	tampered := bytes.Replace(b, []byte(`"seq":42`), []byte(`"seq":43`), 1)
	if _, err := VerifyWithKeys(tampered, sig, mlSig, anchor); err == nil {
		t.Fatal("expected tampered manifest to fail")
	}
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := VerifyWithKeys(b, sig, mlSig, &TrustAnchor{Ed25519: []ed25519.PublicKey{otherPub}, MLDSA: anchor.MLDSA}); err == nil {
		t.Fatal("expected verification with an untrusted Ed25519 key to fail")
	}
	otherMLPriv, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	if _, err := VerifyWithKeys(b, sig, mlSig, &TrustAnchor{Ed25519: anchor.Ed25519, MLDSA: []*mldsa.PublicKey{otherMLPriv.PublicKey()}}); err == nil {
		t.Fatal("expected verification with an untrusted ML-DSA key to fail")
	}
	if _, err := VerifyWithKeys(b, sig, mlSig, &TrustAnchor{}); err == nil {
		t.Fatal("expected an empty trusted key set to fail closed")
	}
	withExtra := bytes.Replace(b, []byte(`{`), []byte(`{"extra":1,`), 1)
	withExtraML, _ := SignMLDSA(withExtra, mlPriv)
	if _, err := VerifyWithKeys(withExtra, Sign(withExtra, priv), withExtraML, anchor); err == nil {
		t.Fatal("expected unknown manifest fields to be rejected")
	}
	bad := testManifest(42)
	bad.Artifacts["x"] = Artifact{File: "../evil", SHA256: strings.Repeat("b", 64), Size: 1}
	bb, _ := json.Marshal(bad)
	bbML, _ := SignMLDSA(bb, mlPriv)
	if _, err := VerifyWithKeys(bb, Sign(bb, priv), bbML, anchor); err == nil {
		t.Fatal("expected path-like artifact file names to be rejected")
	}
}

func TestCheckNotOlder(t *testing.T) {
	m := testManifest(100)
	if err := m.CheckNotOlder(0); err != nil {
		t.Fatalf("dev build must accept any release: %v", err)
	}
	if err := m.CheckNotOlder(100); err != nil {
		t.Fatalf("same seq must be accepted: %v", err)
	}
	if err := m.CheckNotOlder(101); err == nil {
		t.Fatal("older release must be refused")
	}
}

func TestWriteVerifiedRejectsMismatch(t *testing.T) {
	dir := t.TempDir()
	data := []byte("hello world")
	sum := sha256.Sum256(data)
	good := Artifact{File: "f", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	dst := filepath.Join(dir, "f")
	if err := WriteVerified(bytes.NewReader(data), good, dst); err != nil || !FileMatches(dst, good) {
		t.Fatalf("WriteVerified good = %v", err)
	}
	bad := good
	bad.SHA256 = strings.Repeat("0", 64)
	dst2 := filepath.Join(dir, "g")
	if err := WriteVerified(bytes.NewReader(data), bad, dst2); err == nil {
		t.Fatal("expected sha mismatch")
	}
	if _, err := os.Stat(dst2); !os.IsNotExist(err) {
		t.Fatal("mismatched download must not be left in place")
	}
	if err := WriteVerified(bytes.NewReader(append(data, '!')), good, dst2); err == nil {
		t.Fatal("expected oversize body to fail")
	}
}

func buildNebulaZip(t *testing.T, files map[string][]byte) ([]byte, NebulaPin) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	pin := NebulaPin{Version: "test", Binaries: map[string]Artifact{}}
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
		sum := sha256.Sum256(data)
		pin.Binaries[name] = Artifact{File: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	}
	_ = zw.Close()
	zsum := sha256.Sum256(buf.Bytes())
	pin.ZipSHA256 = hex.EncodeToString(zsum[:])
	return buf.Bytes(), pin
}

func TestExtractNebulaVerifiesZipAndBinaries(t *testing.T) {
	zipBytes, pin := buildNebulaZip(t, map[string][]byte{"nebula": []byte("neb"), "nebula-cert": []byte("cert")})
	out, err := ExtractNebula(zipBytes, pin, t.TempDir())
	if err != nil || len(out) != 2 {
		t.Fatalf("ExtractNebula = %v, %v", out, err)
	}
	badZip := NebulaPin{Version: pin.Version, ZipSHA256: strings.Repeat("0", 64), Binaries: pin.Binaries}
	if _, err := ExtractNebula(zipBytes, badZip, t.TempDir()); err == nil {
		t.Fatal("expected zip sha mismatch")
	}
	missing := NebulaPin{Version: pin.Version, ZipSHA256: pin.ZipSHA256, Binaries: map[string]Artifact{"nebula": pin.Binaries["nebula"], "other": {File: "other", SHA256: strings.Repeat("1", 64), Size: 1}}}
	if _, err := ExtractNebula(zipBytes, missing, t.TempDir()); err == nil {
		t.Fatal("expected missing pinned binary to fail")
	}
}

func TestPinnedNebulaIsWellFormed(t *testing.T) {
	for _, tc := range []struct {
		goos, goarch, format string
	}{
		{"darwin", "arm64", "zip"},
		{"darwin", "amd64", "zip"},
		{"linux", "amd64", "tar.gz"},
		{"linux", "arm64", "tar.gz"},
	} {
		pin, err := NebulaForPlatform(tc.goos, tc.goarch)
		if err != nil {
			t.Fatalf("NebulaForPlatform(%s, %s) failed: %v", tc.goos, tc.goarch, err)
		}
		if pin.Format != tc.format {
			t.Fatalf("NebulaForPlatform(%s, %s).Format = %q, want %q", tc.goos, tc.goarch, pin.Format, tc.format)
		}
		if !strings.HasPrefix(pin.ZipURL, "https://github.com/slackhq/nebula/releases/download/v"+pin.Version+"/") {
			t.Fatalf("nebula archive URL does not match pinned version: %s", pin.ZipURL)
		}
		if len(pin.ZipSHA256) != 64 {
			t.Fatalf("nebula archive sha256 malformed: %q", pin.ZipSHA256)
		}
		for _, name := range []string{"nebula", "nebula-cert"} {
			a, ok := pin.Binaries[name]
			if !ok || len(a.SHA256) != 64 || a.Size <= 0 {
				t.Fatalf("pinned nebula binary %s/%s %s malformed: %+v", tc.goos, tc.goarch, name, a)
			}
		}
	}
	if _, err := NebulaForPlatform("windows", "amd64"); err == nil {
		t.Fatal("expected unsupported platform error")
	}
}

func buildNebulaTarGz(t *testing.T, files map[string][]byte) ([]byte, NebulaPin) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	pin := NebulaPin{Version: "test", Format: "tar.gz", Binaries: map[string]Artifact{}}
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o755,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(name, "/") && !strings.HasPrefix(name, "..") {
			sum := sha256.Sum256(data)
			pin.Binaries[name] = Artifact{File: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	zsum := sha256.Sum256(buf.Bytes())
	pin.ZipSHA256 = hex.EncodeToString(zsum[:])
	return buf.Bytes(), pin
}

func TestExtractNebulaTarGzVerifiesArchiveAndRejectsTraversal(t *testing.T) {
	tgzBytes, pin := buildNebulaTarGz(t, map[string][]byte{
		"./nebula":      []byte("linux-neb"),
		"nebula-cert":   []byte("linux-cert"),
		"../evil":       []byte("nope"),
		"subdir/nested": []byte("ignored"),
	})
	// Re-compute pin for ./nebula normalized to "nebula".
	nebSum := sha256.Sum256([]byte("linux-neb"))
	certSum := sha256.Sum256([]byte("linux-cert"))
	pin.Binaries = map[string]Artifact{
		"nebula":      {File: "nebula", SHA256: hex.EncodeToString(nebSum[:]), Size: 9},
		"nebula-cert": {File: "nebula-cert", SHA256: hex.EncodeToString(certSum[:]), Size: 10},
	}

	outDir := t.TempDir()
	out, err := ExtractNebula(tgzBytes, pin, outDir)
	if err != nil || len(out) != 2 {
		t.Fatalf("ExtractNebula tar.gz = %v, %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(outDir), "evil")); !os.IsNotExist(err) {
		t.Fatalf("traversal entry must not be extracted")
	}

	badTgz := NebulaPin{Version: pin.Version, Format: "tar.gz", ZipSHA256: strings.Repeat("0", 64), Binaries: pin.Binaries}
	if _, err := ExtractNebula(tgzBytes, badTgz, t.TempDir()); err == nil {
		t.Fatal("expected tar.gz sha mismatch")
	}

	missing := NebulaPin{
		Version:   pin.Version,
		Format:    "tar.gz",
		ZipSHA256: pin.ZipSHA256,
		Binaries:  map[string]Artifact{"nebula": pin.Binaries["nebula"], "other": {File: "other", SHA256: strings.Repeat("1", 64), Size: 1}},
	}
	if _, err := ExtractNebula(tgzBytes, missing, t.TempDir()); err == nil {
		t.Fatal("expected missing pinned binary to fail")
	}
}

func TestFetchLatestRejectsUnsignedAndNonHTTPS(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	mlPriv, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	anchor := &TrustAnchor{Ed25519: []ed25519.PublicKey{pub}, MLDSA: []*mldsa.PublicKey{mlPriv.PublicKey()}}
	m := testManifest(7)
	b, _ := json.Marshal(m)
	sig := Sign(b, priv)
	mlSig, _ := SignMLDSA(b, mlPriv)
	includeMLDSA := true
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/releases/latest":
			assets := []map[string]string{
				{"name": ManifestFile, "browser_download_url": srv.URL + "/m"},
				{"name": SignatureFile, "browser_download_url": srv.URL + "/s"},
			}
			if includeMLDSA {
				assets = append(assets, map[string]string{"name": MLDSASignatureFile, "browser_download_url": srv.URL + "/ms"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "t", "assets": assets})
		case "/m":
			_, _ = w.Write(b)
		case "/s":
			_, _ = w.Write([]byte(sig))
		case "/ms":
			_, _ = w.Write([]byte(mlSig))
		}
	}))
	defer srv.Close()

	f := &Fetcher{APIBase: srv.URL, Repo: "o/r", AllowHTTP: true, Anchor: anchor}
	latest, err := f.FetchLatest(context.Background())
	if err != nil || latest.Manifest.Seq != 7 {
		t.Fatalf("FetchLatest = %+v, %v", latest, err)
	}
	includeMLDSA = false
	if _, err := f.FetchLatest(context.Background()); err == nil {
		t.Fatal("expected release missing ML-DSA signature asset to fail")
	}
	includeMLDSA = true
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	f.Anchor = &TrustAnchor{Ed25519: []ed25519.PublicKey{otherPub}, MLDSA: anchor.MLDSA}
	if _, err := f.FetchLatest(context.Background()); err == nil {
		t.Fatal("expected untrusted release to fail")
	}
	strict := &Fetcher{APIBase: srv.URL, Repo: "o/r", Anchor: anchor}
	if _, err := strict.FetchLatest(context.Background()); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("expected http URL refusal, got %v", err)
	}
}

func TestFetcherRedirectsAndMaxArtifactSizeGuards(t *testing.T) {
	f := &Fetcher{Repo: "o/r"}
	ghOrig, _ := url.Parse("https://github.com/o/r/releases/download/v1/fleet")
	ghCDN, _ := url.Parse("https://objects.githubusercontent.com/github-production-release-asset/123")
	evilTarget, _ := url.Parse("https://evil.example.com/fleet")
	sameHost, _ := url.Parse("https://github.com/other/path")
	if !f.isTrustedRedirectHost(ghOrig, ghCDN) || !f.isTrustedRedirectHost(ghOrig, sameHost) {
		t.Fatal("expected github CDN and same-host redirects to be trusted")
	}
	if f.isTrustedRedirectHost(ghOrig, evilTarget) {
		t.Fatal("expected third-party redirect host to be rejected")
	}

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/asset", http.StatusFound)
	}))
	defer redirSrv.Close()

	httpFetcher := &Fetcher{Repo: "o/r", AllowHTTP: true}
	dst := filepath.Join(t.TempDir(), "asset")
	art := Artifact{File: "asset", SHA256: strings.Repeat("a", 64), Size: 4}
	if err := httpFetcher.DownloadArtifact(context.Background(), redirSrv.URL+"/asset", art, dst); err == nil || !strings.Contains(err.Error(), "untrusted host") {
		t.Fatalf("expected untrusted redirect host rejection, got %v", err)
	}
	oversized := Artifact{File: "big", SHA256: strings.Repeat("b", 64), Size: MaxArtifactBytes + 1}
	if err := httpFetcher.DownloadArtifact(context.Background(), redirSrv.URL+"/big", oversized, dst); err == nil || !strings.Contains(err.Error(), "invalid size") {
		t.Fatalf("expected MaxArtifactBytes rejection, got %v", err)
	}
}
