package plugins

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// PluginTrustFileName is the filename under stateDir storing per-repo plugin trust policies.
	PluginTrustFileName = "plugin-trust.json"

	// UnsignedAutoUpdateSkipReason is returned when AutoUpdate is enabled for an unsigned, unpinned plugin repo.
	UnsignedAutoUpdateSkipReason = "unsigned plugin; manual approval required"
)

// PluginTrustPolicy specifies cryptographic verification or exact pinning requirements for one GitHub owner/repo.
type PluginTrustPolicy struct {
	TrustedKeys   []string `json:"trusted_keys,omitempty"`
	PinnedTag     string   `json:"pinned_tag,omitempty"`
	PinnedSHA256  string   `json:"pinned_sha256,omitempty"`
	AllowUnsigned bool     `json:"allow_unsigned,omitempty"`
}

// HasTrustedKeys reports whether p defines at least one non-empty Ed25519 public key.
func (p PluginTrustPolicy) HasTrustedKeys() bool {
	for _, k := range p.TrustedKeys {
		if strings.TrimSpace(k) != "" {
			return true
		}
	}
	return false
}

// HasPin reports whether p pins both an exact tag and an exact SHA-256 digest.
func (p PluginTrustPolicy) HasPin() bool {
	return strings.TrimSpace(p.PinnedTag) != "" && strings.TrimSpace(p.PinnedSHA256) != ""
}

// MatchesPin reports whether tag and sha256Hex match the policy's exact pin.
func (p PluginTrustPolicy) MatchesPin(tag, sha256Hex string) bool {
	if !p.HasPin() {
		return false
	}
	return strings.TrimSpace(tag) == strings.TrimSpace(p.PinnedTag) &&
		strings.EqualFold(strings.TrimSpace(sha256Hex), strings.TrimSpace(p.PinnedSHA256))
}

// PluginTrustStore maps GitHub owner/repo strings to their PluginTrustPolicy.
type PluginTrustStore map[string]PluginTrustPolicy

// PluginTrustStorePath returns <stateDir>/plugin-trust.json.
func PluginTrustStorePath(stateDir string) string {
	return filepath.Join(stateDir, PluginTrustFileName)
}

// LoadPluginTrustStore loads <stateDir>/plugin-trust.json. If the file does not exist, an empty store and nil error are returned.
func LoadPluginTrustStore(stateDir string) (PluginTrustStore, error) {
	raw, err := os.ReadFile(PluginTrustStorePath(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PluginTrustStore{}, nil
		}
		return nil, err
	}
	var store PluginTrustStore
	if err := json.Unmarshal(raw, &store); err != nil {
		return nil, fmt.Errorf("parse %s: %w", PluginTrustFileName, err)
	}
	if store == nil {
		store = PluginTrustStore{}
	}
	return store, nil
}

// Lookup returns the trust policy for repo using case-insensitive owner/repo matching.
func (s PluginTrustStore) Lookup(repo string) (PluginTrustPolicy, bool) {
	if len(s) == 0 {
		return PluginTrustPolicy{}, false
	}
	clean := strings.TrimSpace(repo)
	if clean == "" {
		return PluginTrustPolicy{}, false
	}
	if pol, ok := s[clean]; ok {
		return pol, true
	}
	for k, pol := range s {
		if strings.EqualFold(strings.TrimSpace(k), clean) {
			return pol, true
		}
	}
	return PluginTrustPolicy{}, false
}

func decodeBase64Any(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty base64 value")
	}
	encodings := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		if b, err := enc.DecodeString(trimmed); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64 encoding")
}

func parseEd25519PublicKey(encoded string) (ed25519.PublicKey, error) {
	raw, err := decodeBase64Any(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode Ed25519 public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid Ed25519 public key length %d (expected %d)", len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

func parseEd25519Signature(sigBytes []byte) ([]byte, error) {
	if len(sigBytes) == ed25519.SignatureSize {
		return sigBytes, nil
	}
	decoded, err := decodeBase64Any(string(sigBytes))
	if err != nil {
		return nil, fmt.Errorf("decode Ed25519 signature: %w", err)
	}
	if len(decoded) != ed25519.SignatureSize {
		return nil, fmt.Errorf("invalid Ed25519 signature length %d (expected %d)", len(decoded), ed25519.SignatureSize)
	}
	return decoded, nil
}

// VerifySHA256SumsSignature verifies a raw or base64-encoded Ed25519 signature over sumsBytes against any key in trustedKeys.
func VerifySHA256SumsSignature(sumsBytes, sigBytes []byte, trustedKeys []string) error {
	if len(trustedKeys) == 0 {
		return errors.New("no trusted Ed25519 public keys configured")
	}
	if len(sigBytes) == 0 {
		return errors.New("empty SHA256SUMS signature")
	}
	sig, err := parseEd25519Signature(sigBytes)
	if err != nil {
		return err
	}
	var parsedAny bool
	var lastKeyErr error
	for _, rawKey := range trustedKeys {
		if strings.TrimSpace(rawKey) == "" {
			continue
		}
		pub, kErr := parseEd25519PublicKey(rawKey)
		if kErr != nil {
			lastKeyErr = kErr
			continue
		}
		parsedAny = true
		if ed25519.Verify(pub, sumsBytes, sig) {
			return nil
		}
	}
	if !parsedAny && lastKeyErr != nil {
		return lastKeyErr
	}
	if !parsedAny {
		return errors.New("no valid trusted Ed25519 public keys configured")
	}
	return errors.New("SHA256SUMS.sig verification failed: signature does not match any trusted key")
}

func (f *ReleaseFetcher) effectiveTrustStore(stateDir string) (PluginTrustStore, error) {
	if f != nil && f.TrustStore != nil {
		return *f.TrustStore, nil
	}
	if strings.TrimSpace(stateDir) == "" {
		return nil, nil
	}
	return LoadPluginTrustStore(stateDir)
}

func (f *ReleaseFetcher) trustPolicy(repo string, store PluginTrustStore) (PluginTrustPolicy, bool) {
	if store != nil {
		return store.Lookup(repo)
	}
	if f != nil && f.TrustStore != nil {
		return f.TrustStore.Lookup(repo)
	}
	return PluginTrustPolicy{}, false
}

func shouldSkipUnsignedAutoUpdate(f *ReleaseFetcher, pol PluginTrustPolicy, hasPol bool) bool {
	if f == nil || !f.AutoUpdate {
		return false
	}
	if !hasPol {
		return true
	}
	return !pol.HasTrustedKeys() && !pol.HasPin() && !pol.AllowUnsigned
}

func findReleaseSigAsset(assets []ghReleaseAsset) (ghReleaseAsset, bool) {
	for _, a := range assets {
		if a.Name == "SHA256SUMS.sig" && a.URL != "" {
			return a, true
		}
	}
	return ghReleaseAsset{}, false
}
