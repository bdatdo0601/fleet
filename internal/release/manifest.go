// Package release defines signed fleet release manifests, their trust anchor, and verified artifact downloads.
//
// CI builds every release, writes manifest.json, and signs its exact bytes with dual Ed25519 + ML-DSA-87
// keys held only as GitHub Actions secrets. Every Mac (lighthouse included) installs a fleet binary only
// after both signatures verify against public keys compiled into the binary it is already running (trust.json).
package release

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// SchemaVersion is the manifest format version this binary understands.
const SchemaVersion = 1

// ManifestFile, SignatureFile, and MLDSASignatureFile are the release asset names CI publishes.
const (
	ManifestFile       = "manifest.json"
	SignatureFile      = "manifest.json.sig"
	MLDSASignatureFile = "manifest.json.mldsa.sig"
)

// TrustAnchor holds the trusted public keys required to verify a release manifest.
type TrustAnchor struct {
	Ed25519 []ed25519.PublicKey
	MLDSA   []*mldsa.PublicKey
}

// Artifact describes one file in a release.
type Artifact struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest describes one signed release.
type Manifest struct {
	Schema  int    `json:"schema"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	// Seq orders releases (the release commit's Unix time). Clients refuse a manifest whose Seq is
	// lower than the Seq compiled into the running binary, which blocks replay of older signed releases.
	Seq       int64               `json:"seq"`
	BuiltAt   string              `json:"built_at"`
	Artifacts map[string]Artifact `json:"artifacts"`
}

var (
	artifactFileRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	sha256HexRE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// FleetArtifactKey returns the manifest key for the fleet binary on osName/arch.
func FleetArtifactKey(osName, arch string) string {
	return "fleet/" + osName + "/" + arch
}

// Validate checks structural invariants that every consumer relies on.
func (m *Manifest) Validate() error {
	if m.Schema != SchemaVersion {
		return fmt.Errorf("unsupported release manifest schema %d (want %d)", m.Schema, SchemaVersion)
	}
	if m.Seq <= 0 {
		return errors.New("release manifest has no seq")
	}
	if strings.TrimSpace(m.Commit) == "" {
		return errors.New("release manifest has no commit")
	}
	if len(m.Artifacts) == 0 {
		return errors.New("release manifest lists no artifacts")
	}
	for key, a := range m.Artifacts {
		if !artifactFileRE.MatchString(a.File) {
			return fmt.Errorf("release artifact %s has invalid file name %q", key, a.File)
		}
		if !sha256HexRE.MatchString(a.SHA256) {
			return fmt.Errorf("release artifact %s has invalid sha256", key)
		}
		if a.Size <= 0 || a.Size > MaxArtifactBytes {
			return fmt.Errorf("release artifact %s has invalid size %d", key, a.Size)
		}
	}
	return nil
}

// Artifact returns the artifact stored under key.
func (m *Manifest) Artifact(key string) (Artifact, bool) {
	a, ok := m.Artifacts[key]
	return a, ok
}

// ShortCommit returns the first 7 characters of the commit.
func (m *Manifest) ShortCommit() string {
	if len(m.Commit) > 7 {
		return m.Commit[:7]
	}
	return m.Commit
}

// CheckNotOlder refuses m when it is older than the release the caller already runs (currentSeq).
// A currentSeq of 0 means the running binary is a local or dev build, which accepts any release.
func (m *Manifest) CheckNotOlder(currentSeq int64) error {
	if currentSeq > 0 && m.Seq < currentSeq {
		return fmt.Errorf("release %s (seq %d) is older than the running release (seq %d); refusing downgrade", m.ShortCommit(), m.Seq, currentSeq)
	}
	return nil
}

// GenerateKey returns a new signing key pair encoded for trust.json (public) and the CI secret (private seed).
func GenerateKey() (publicB64, privateB64 string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(priv.Seed()), nil
}

// ParsePrivateKey decodes a base64 ed25519 seed produced by GenerateKey.
func ParsePrivateKey(text string) (ed25519.PrivateKey, error) {
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid release signing key (expected base64 ed25519 seed)")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// ParsePublicKey decodes a base64 ed25519 public key.
func ParsePublicKey(text string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("invalid release public key (expected base64 ed25519 public key)")
	}
	return ed25519.PublicKey(raw), nil
}

// Sign returns the base64 signature over the exact manifest bytes.
func Sign(manifestBytes []byte, priv ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, manifestBytes))
}

// GenerateMLDSAKey returns a new ML-DSA-87 signing key pair encoded for trust.json (public)
// and the CI secret (32-byte private seed).
func GenerateMLDSAKey() (publicB64, privateB64 string, err error) {
	priv, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), base64.StdEncoding.EncodeToString(priv.Bytes()), nil
}

// ParseMLDSAPrivateKey decodes a base64 ML-DSA-87 seed produced by GenerateMLDSAKey.
func ParseMLDSAPrivateKey(text string) (*mldsa.PrivateKey, error) {
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil || len(seed) != mldsa.PrivateKeySize {
		return nil, errors.New("invalid release ML-DSA signing key (expected base64 ML-DSA-87 seed)")
	}
	return mldsa.NewPrivateKey(mldsa.MLDSA87(), seed)
}

// ParseMLDSAPublicKey decodes a base64 ML-DSA-87 public key.
func ParseMLDSAPublicKey(text string) (*mldsa.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil || len(raw) != mldsa.MLDSA87().PublicKeySize() {
		return nil, errors.New("invalid release ML-DSA public key (expected base64 ML-DSA-87 public key)")
	}
	return mldsa.NewPublicKey(mldsa.MLDSA87(), raw)
}

// SignMLDSA returns the base64 deterministic ML-DSA-87 signature over the exact manifest bytes.
func SignMLDSA(manifestBytes []byte, priv *mldsa.PrivateKey) (string, error) {
	sig, err := priv.SignDeterministic(manifestBytes, nil)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

func verifyEd25519Sig(manifestBytes []byte, sigText string, keys []ed25519.PublicKey) bool {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigText))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	for _, k := range keys {
		if ed25519.Verify(k, manifestBytes, sig) {
			return true
		}
	}
	return false
}

func verifyMLDSASig(manifestBytes []byte, sigText string, keys []*mldsa.PublicKey) bool {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigText))
	if err != nil || len(sig) != mldsa.MLDSA87().SignatureSize() {
		return false
	}
	for _, k := range keys {
		if k != nil && mldsa.Verify(k, manifestBytes, sig, nil) == nil {
			return true
		}
	}
	return false
}

// VerifyWithKeys checks both edSigText (Ed25519) and mldsaSigText (ML-DSA-87) over manifestBytes
// against anchor (nil: the compiled-in trust anchor), then parses and validates the manifest.
func VerifyWithKeys(manifestBytes []byte, edSigText, mldsaSigText string, anchor *TrustAnchor) (*Manifest, error) {
	if anchor == nil {
		anchor = TrustedAnchor()
	}
	if anchor == nil || len(anchor.Ed25519) == 0 || len(anchor.MLDSA) == 0 {
		return nil, errors.New("release trust anchor is incomplete (requires Ed25519 and ML-DSA keys)")
	}
	if !verifyEd25519Sig(manifestBytes, edSigText, anchor.Ed25519) {
		return nil, errors.New("release manifest Ed25519 signature failed verification")
	}
	if !verifyMLDSASig(manifestBytes, mldsaSigText, anchor.MLDSA) {
		return nil, errors.New("release manifest ML-DSA-87 signature failed verification")
	}
	dec := json.NewDecoder(bytes.NewReader(manifestBytes))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("decode release manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}
