package release

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	keys := []ed25519.PublicKey{pub}
	m := testManifest(42)
	b, _ := json.Marshal(m)
	sig := Sign(b, priv)

	got, err := VerifyWithKeys(b, sig, keys)
	if err != nil || got.Seq != 42 {
		t.Fatalf("VerifyWithKeys = %+v, %v", got, err)
	}
	tampered := bytes.Replace(b, []byte(`"seq":42`), []byte(`"seq":43`), 1)
	if _, err := VerifyWithKeys(tampered, sig, keys); err == nil {
		t.Fatal("expected tampered manifest to fail")
	}
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := VerifyWithKeys(b, sig, []ed25519.PublicKey{otherPub}); err == nil {
		t.Fatal("expected verification with an untrusted key to fail")
	}
	if _, err := VerifyWithKeys(b, sig, []ed25519.PublicKey{}); err == nil {
		t.Fatal("expected an empty trusted key set to fail closed")
	}
	withExtra := bytes.Replace(b, []byte(`{`), []byte(`{"extra":1,`), 1)
	if _, err := VerifyWithKeys(withExtra, Sign(withExtra, priv), keys); err == nil {
		t.Fatal("expected unknown manifest fields to be rejected")
	}
	bad := testManifest(42)
	bad.Artifacts["x"] = Artifact{File: "../evil", SHA256: strings.Repeat("b", 64), Size: 1}
	bb, _ := json.Marshal(bad)
	if _, err := VerifyWithKeys(bb, Sign(bb, priv), keys); err == nil {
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
	if !strings.HasPrefix(Nebula.ZipURL, "https://github.com/slackhq/nebula/releases/download/v"+Nebula.Version+"/") {
		t.Fatalf("nebula zip URL does not match pinned version: %s", Nebula.ZipURL)
	}
	for _, name := range []string{"nebula", "nebula-cert"} {
		a, ok := Nebula.Binaries[name]
		if !ok || len(a.SHA256) != 64 || a.Size <= 0 {
			t.Fatalf("pinned nebula binary %s malformed: %+v", name, a)
		}
	}
}

func TestFetchLatestRejectsUnsignedAndNonHTTPS(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	m := testManifest(7)
	b, _ := json.Marshal(m)
	sig := Sign(b, priv)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "t", "assets": []map[string]string{
				{"name": ManifestFile, "browser_download_url": srv.URL + "/m"},
				{"name": SignatureFile, "browser_download_url": srv.URL + "/s"},
			}})
		case "/m":
			_, _ = w.Write(b)
		case "/s":
			_, _ = w.Write([]byte(sig))
		}
	}))
	defer srv.Close()

	f := &Fetcher{APIBase: srv.URL, Repo: "o/r", AllowHTTP: true, Keys: []ed25519.PublicKey{pub}}
	latest, err := f.FetchLatest(context.Background())
	if err != nil || latest.Manifest.Seq != 7 {
		t.Fatalf("FetchLatest = %+v, %v", latest, err)
	}
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	f.Keys = []ed25519.PublicKey{otherPub}
	if _, err := f.FetchLatest(context.Background()); err == nil {
		t.Fatal("expected untrusted release to fail")
	}
	strict := &Fetcher{APIBase: srv.URL, Repo: "o/r", Keys: []ed25519.PublicKey{pub}}
	if _, err := strict.FetchLatest(context.Background()); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("expected http URL refusal, got %v", err)
	}
}
