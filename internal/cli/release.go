package cli

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/release"
	"github.com/bdatdo0601/fleet/internal/version"
)

const (
	releaseSigningKeyEnv      = "FLEET_RELEASE_SIGNING_KEY"
	releaseMLDSASigningKeyEnv = "FLEET_RELEASE_SIGNING_KEY_MLDSA"
)

func cmdRelease(args []string, cio *IO) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleet release <keygen|sign>")
	}
	switch args[0] {
	case "keygen":
		return cmdReleaseKeygen(args[1:], cio)
	case "sign":
		return cmdReleaseSign(args[1:], cio)
	default:
		return fmt.Errorf("unknown release command %q (expected keygen or sign)", args[0])
	}
}

// cmdReleaseKeygen writes a new private signing key to a 0600 file and prints only the public key.
func cmdReleaseKeygen(args []string, cio *IO) error {
	fs := flag.NewFlagSet("release keygen", flag.ContinueOnError)
	out := fs.String("out", "", "write the private key seed to this new file (mode 0600)")
	alg := fs.String("alg", "ed25519", "signing algorithm (ed25519 or mldsa87)")
	if _, err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	if *out == "" {
		return fmt.Errorf("usage: fleet release keygen [--alg ed25519|mldsa87] --out PRIVATE_KEY_FILE")
	}
	var (
		pub, priv          string
		err                error
		trustField, envVar string
	)
	switch strings.ToLower(strings.TrimSpace(*alg)) {
	case "ed25519":
		pub, priv, err = release.GenerateKey()
		trustField = "keys"
		envVar = releaseSigningKeyEnv
	case "mldsa87":
		pub, priv, err = release.GenerateMLDSAKey()
		trustField = "mldsa_keys"
		envVar = releaseMLDSASigningKeyEnv
	default:
		return fmt.Errorf("unsupported algorithm %q (expected ed25519 or mldsa87)", *alg)
	}
	if err != nil {
		return err
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(f, priv+"\n"); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	cio.printf("public key: %s\n", pub)
	cio.printf("private key written to %s\n\n", *out)
	cio.printf("Next:\n  1. Add the public key to internal/release/trust.json %q.\n", trustField)
	cio.printf("  2. gh secret set %s < %s\n  3. Delete %s after storing it in your password manager.\n", envVar, *out, *out)
	return nil
}

// cmdReleaseSign writes manifest.json, manifest.json.sig, and manifest.json.mldsa.sig for --dir (CI only).
func cmdReleaseSign(args []string, cio *IO) error {
	fs := flag.NewFlagSet("release sign", flag.ContinueOnError)
	dir := fs.String("dir", "", "directory holding fleet-darwin-arm64 and fleet-darwin-amd64")
	commit := fs.String("commit", "", "release commit SHA")
	seq := fs.Int64("seq", 0, "release sequence (the commit's Unix time)")
	builtAt := fs.String("built-at", "", "release build time (RFC 3339)")
	if _, err := parseFlagsInterspersed(fs, args); err != nil {
		return err
	}
	if *dir == "" || *commit == "" || *seq <= 0 || *builtAt == "" {
		return fmt.Errorf("usage: fleet release sign --dir DIR --commit SHA --seq UNIX_TIME --built-at RFC3339 (keys in $%s and $%s)", releaseSigningKeyEnv, releaseMLDSASigningKeyEnv)
	}
	priv, err := release.ParsePrivateKey(os.Getenv(releaseSigningKeyEnv))
	if err != nil {
		return fmt.Errorf("%s: %w", releaseSigningKeyEnv, err)
	}
	mldsaPriv, err := release.ParseMLDSAPrivateKey(os.Getenv(releaseMLDSASigningKeyEnv))
	if err != nil {
		return fmt.Errorf("%s: %w", releaseMLDSASigningKeyEnv, err)
	}
	m := release.Manifest{
		Schema:    release.SchemaVersion,
		Version:   version.Version,
		Commit:    strings.TrimSpace(*commit),
		Seq:       *seq,
		BuiltAt:   strings.TrimSpace(*builtAt),
		Artifacts: map[string]release.Artifact{},
	}
	for _, arch := range []string{"arm64", "amd64"} {
		name := "fleet-darwin-" + arch
		a, err := describeArtifact(filepath.Join(*dir, name))
		if err != nil {
			return err
		}
		m.Artifacts[release.FleetArtifactKey("darwin", arch)] = a
	}
	if err := m.Validate(); err != nil {
		return err
	}
	mBytes, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	mBytes = append(mBytes, '\n')
	sig := release.Sign(mBytes, priv)
	mldsaSig, err := release.SignMLDSA(mBytes, mldsaPriv)
	if err != nil {
		return err
	}
	pub, _ := priv.Public().(ed25519.PublicKey)
	if _, err := release.VerifyWithKeys(mBytes, sig, mldsaSig, nil); err != nil {
		return fmt.Errorf("signed manifest does not verify against internal/release/trust.json (ed25519=%s mldsa=%s): %w",
			base64.StdEncoding.EncodeToString(pub),
			base64.StdEncoding.EncodeToString(mldsaPriv.PublicKey().Bytes()),
			err)
	}
	if err := os.WriteFile(filepath.Join(*dir, release.ManifestFile), mBytes, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*dir, release.SignatureFile), []byte(sig+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*dir, release.MLDSASignatureFile), []byte(mldsaSig+"\n"), 0o644); err != nil {
		return err
	}
	cio.printf("signed release %s (seq %d) in %s\n", m.ShortCommit(), m.Seq, *dir)
	return nil
}

func describeArtifact(path string) (release.Artifact, error) {
	f, err := os.Open(path)
	if err != nil {
		return release.Artifact{}, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return release.Artifact{}, err
	}
	return release.Artifact{File: filepath.Base(path), SHA256: hex.EncodeToString(h.Sum(nil)), Size: n}, nil
}
