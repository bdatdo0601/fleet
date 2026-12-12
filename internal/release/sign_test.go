package release

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"os"
	"path/filepath"
	"testing"
)

func TestSignDirSuccessAndVerification(t *testing.T) {
	pubB64, privB64, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicKey(pubB64)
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
	anchor := &TrustAnchor{
		Ed25519: []ed25519.PublicKey{pub},
		MLDSA:   []*mldsa.PublicKey{mlPub},
	}

	dir := t.TempDir()
	for _, name := range []string{"fleet-darwin-arm64", "fleet-darwin-amd64", "fleet-linux-arm64", "fleet-linux-amd64"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("binary-"+name), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	m, err := SignDir(SignDirOptions{
		Dir:         dir,
		Commit:      "0123456789abcdef0123456789abcdef01234567",
		Seq:         1796676208,
		BuiltAt:     "2026-12-07T15:43:28-05:00",
		Ed25519Key:  privB64,
		MLDSAKey:    mlPrivB64,
		TrustAnchor: anchor,
	})
	if err != nil {
		t.Fatalf("SignDir failed: %v", err)
	}
	if m.Seq != 1796676208 || m.ShortCommit() != "0123456" {
		t.Fatalf("unexpected manifest: %+v", m)
	}

	mBytes, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	edSig, err := os.ReadFile(filepath.Join(dir, SignatureFile))
	if err != nil {
		t.Fatal(err)
	}
	mlSig, err := os.ReadFile(filepath.Join(dir, MLDSASignatureFile))
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyWithKeys(mBytes, string(edSig), string(mlSig), anchor)
	if err != nil {
		t.Fatalf("VerifyWithKeys failed: %v", err)
	}
	if len(got.Artifacts) != 4 {
		t.Fatalf("expected 4 artifacts, got %d", len(got.Artifacts))
	}
}

func TestSignDirRejectsMissingBinaryAndUntrustedKey(t *testing.T) {
	_, privB64, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	_, mlPrivB64, err := GenerateMLDSAKey()
	if err != nil {
		t.Fatal(err)
	}

	// Missing fleet-linux-amd64 must fail before writing any output files.
	missingDir := t.TempDir()
	for _, name := range []string{"fleet-darwin-arm64", "fleet-darwin-amd64", "fleet-linux-arm64"} {
		if err := os.WriteFile(filepath.Join(missingDir, name), []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SignDir(SignDirOptions{
		Dir:         missingDir,
		Commit:      "abcdef0",
		Seq:         42,
		BuiltAt:     "2026-12-07T15:43:28Z",
		Ed25519Key:  privB64,
		MLDSAKey:    mlPrivB64,
		TrustAnchor: &TrustAnchor{},
	}); err == nil {
		t.Fatal("expected error when fleet-linux-amd64 is missing")
	}

	// Untrusted signing key must be rejected before writing manifest files.
	untrustedDir := t.TempDir()
	for _, name := range []string{"fleet-darwin-arm64", "fleet-darwin-amd64", "fleet-linux-arm64", "fleet-linux-amd64"} {
		if err := os.WriteFile(filepath.Join(untrustedDir, name), []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	otherPubB64, _, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	otherPub, err := ParsePublicKey(otherPubB64)
	if err != nil {
		t.Fatal(err)
	}
	mlPubB64, _, err := GenerateMLDSAKey()
	if err != nil {
		t.Fatal(err)
	}
	mlPub, err := ParseMLDSAPublicKey(mlPubB64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SignDir(SignDirOptions{
		Dir:         untrustedDir,
		Commit:      "abcdef0",
		Seq:         42,
		BuiltAt:     "2026-12-07T15:43:28Z",
		Ed25519Key:  privB64,
		MLDSAKey:    mlPrivB64,
		TrustAnchor: &TrustAnchor{Ed25519: []ed25519.PublicKey{otherPub}, MLDSA: []*mldsa.PublicKey{mlPub}},
	}); err == nil {
		t.Fatal("expected error for untrusted key")
	}
	for _, f := range []string{ManifestFile, SignatureFile, MLDSASignatureFile} {
		if _, err := os.Stat(filepath.Join(untrustedDir, f)); !os.IsNotExist(err) {
			t.Fatalf("expected %s not written on verification failure, stat err=%v", f, err)
		}
	}
}
