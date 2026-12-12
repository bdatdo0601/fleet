package release

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/version"
)

// SignDirOptions configures signing a release artifact directory into manifest.json and dual signatures.
type SignDirOptions struct {
	Dir         string
	Commit      string
	Seq         int64
	BuiltAt     string
	Ed25519Key  string
	MLDSAKey    string
	TrustAnchor *TrustAnchor // nil uses embedded trust.json
}

// ReleaseTargets lists every platform binary included in a signed fleet release.
var ReleaseTargets = []struct {
	OS   string
	Arch string
}{
	{OS: "darwin", Arch: "arm64"},
	{OS: "darwin", Arch: "amd64"},
	{OS: "linux", Arch: "arm64"},
	{OS: "linux", Arch: "amd64"},
}

// SignDir builds, verifies against TrustAnchor, and writes manifest.json, manifest.json.sig,
// and manifest.json.mldsa.sig for all darwin and linux fleet binaries in opts.Dir.
func SignDir(opts SignDirOptions) (*Manifest, error) {
	dir := strings.TrimSpace(opts.Dir)
	commit := strings.TrimSpace(opts.Commit)
	builtAt := strings.TrimSpace(opts.BuiltAt)
	if dir == "" || commit == "" || opts.Seq <= 0 || builtAt == "" {
		return nil, errors.New("dir, commit, seq (> 0), and built-at are required")
	}
	priv, err := ParsePrivateKey(opts.Ed25519Key)
	if err != nil {
		return nil, err
	}
	mldsaPriv, err := ParseMLDSAPrivateKey(opts.MLDSAKey)
	if err != nil {
		return nil, err
	}
	m := Manifest{
		Schema:    SchemaVersion,
		Version:   version.Version,
		Commit:    commit,
		Seq:       opts.Seq,
		BuiltAt:   builtAt,
		Artifacts: map[string]Artifact{},
	}
	for _, target := range ReleaseTargets {
		name := fmt.Sprintf("fleet-%s-%s", target.OS, target.Arch)
		a, err := describeArtifact(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		m.Artifacts[FleetArtifactKey(target.OS, target.Arch)] = a
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	mBytes, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	mBytes = append(mBytes, '\n')
	sig := Sign(mBytes, priv)
	mldsaSig, err := SignMLDSA(mBytes, mldsaPriv)
	if err != nil {
		return nil, err
	}
	pub, _ := priv.Public().(ed25519.PublicKey)
	if _, err := VerifyWithKeys(mBytes, sig, mldsaSig, opts.TrustAnchor); err != nil {
		return nil, fmt.Errorf("signed manifest does not verify against internal/release/trust.json (ed25519=%s mldsa=%s): %w",
			base64.StdEncoding.EncodeToString(pub),
			base64.StdEncoding.EncodeToString(mldsaPriv.PublicKey().Bytes()),
			err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), mBytes, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, SignatureFile), []byte(sig+"\n"), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, MLDSASignatureFile), []byte(mldsaSig+"\n"), 0o644); err != nil {
		return nil, err
	}
	return &m, nil
}

func describeArtifact(path string) (Artifact, error) {
	f, err := os.Open(path)
	if err != nil {
		return Artifact{}, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return Artifact{}, err
	}
	return Artifact{File: filepath.Base(path), SHA256: hex.EncodeToString(h.Sum(nil)), Size: n}, nil
}
