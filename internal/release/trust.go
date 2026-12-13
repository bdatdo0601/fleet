package release

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/version"
)

// trustJSON is the release trust anchor. By default in git it is empty (OTA updates disabled).
// Official/fork CI builds populate it from the FLEET_RELEASE_TRUST_JSON repository variable
// (generated via `fleet release init-trust`) and sign releases with FLEET_RELEASE_SIGNING_KEY
// and FLEET_RELEASE_SIGNING_KEY_MLDSA Actions secrets.
//
//go:embed trust.json
var trustJSON []byte

// ErrUpdatesDisabled is returned when no release trust anchor was compiled into this binary.
var ErrUpdatesDisabled = errors.New("signed binary updates are disabled (no release trust anchor compiled in)")

type trustFile struct {
	Repo      string   `json:"repo"`
	Keys      []string `json:"keys"`
	MLDSAKeys []string `json:"mldsa_keys"`
}

var (
	trustOnce      sync.Once
	trustRepo      string
	trustKeys      []ed25519.PublicKey
	trustMLDSAKeys []*mldsa.PublicKey
	trustEnabled   bool
	trustErr       error

	repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

// ParseTrustJSON parses and validates a trust.json payload.
// An all-empty trust.json (empty repo, no keys) is valid and returns enabled=false.
func ParseTrustJSON(raw []byte) (repo string, anchor *TrustAnchor, enabled bool, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var tf trustFile
	if err := dec.Decode(&tf); err != nil {
		return "", nil, false, fmt.Errorf("parse release trust.json: %w", err)
	}
	repo = strings.TrimSpace(tf.Repo)
	if repo == "" && len(tf.Keys) == 0 && len(tf.MLDSAKeys) == 0 {
		return "", &TrustAnchor{}, false, nil
	}
	if !repoRE.MatchString(repo) {
		return "", nil, false, fmt.Errorf("release trust.json has invalid repo %q", tf.Repo)
	}
	if len(tf.Keys) == 0 || len(tf.MLDSAKeys) == 0 {
		return "", nil, false, errors.New("release trust.json must specify both Ed25519 keys and ML-DSA-87 keys when enabled")
	}
	edKeys := make([]ed25519.PublicKey, 0, len(tf.Keys))
	for _, k := range tf.Keys {
		pub, err := ParsePublicKey(k)
		if err != nil {
			return "", nil, false, err
		}
		edKeys = append(edKeys, pub)
	}
	mldsaKeys := make([]*mldsa.PublicKey, 0, len(tf.MLDSAKeys))
	for _, k := range tf.MLDSAKeys {
		pub, err := ParseMLDSAPublicKey(k)
		if err != nil {
			return "", nil, false, err
		}
		mldsaKeys = append(mldsaKeys, pub)
	}
	return repo, &TrustAnchor{Ed25519: edKeys, MLDSA: mldsaKeys}, true, nil
}

// FormatTrustJSON validates and formats a non-empty trust.json document for FLEET_RELEASE_TRUST_JSON.
func FormatTrustJSON(repo string, ed25519Keys, mldsaKeys []string) ([]byte, error) {
	tf := trustFile{
		Repo:      strings.TrimSpace(repo),
		Keys:      ed25519Keys,
		MLDSAKeys: mldsaKeys,
	}
	b, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	_, _, enabled, err := ParseTrustJSON(b)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, errors.New("release trust.json cannot be empty")
	}
	return b, nil
}

func loadTrust() {
	repo, anchor, enabled, err := ParseTrustJSON(trustJSON)
	if err != nil {
		trustErr = err
		return
	}
	trustRepo = repo
	trustKeys = anchor.Ed25519
	trustMLDSAKeys = anchor.MLDSA
	trustEnabled = enabled
}

// UpdatesEnabled reports whether a valid release trust anchor was compiled into this binary.
func UpdatesEnabled() bool {
	trustOnce.Do(loadTrust)
	return trustErr == nil && trustEnabled
}

// TrustedRepo returns the GitHub owner/name that publishes signed releases.
func TrustedRepo() (string, error) {
	trustOnce.Do(loadTrust)
	if trustErr != nil {
		return "", trustErr
	}
	if !trustEnabled {
		return "", ErrUpdatesDisabled
	}
	return trustRepo, nil
}

// TrustedKeys returns the ed25519 public keys allowed to sign releases. It is empty when disabled or malformed.
func TrustedKeys() []ed25519.PublicKey {
	trustOnce.Do(loadTrust)
	if trustErr != nil || !trustEnabled {
		return nil
	}
	return trustKeys
}

// TrustedMLDSAKeys returns the ML-DSA-87 public keys allowed to sign releases. It is empty when disabled or malformed.
func TrustedMLDSAKeys() []*mldsa.PublicKey {
	trustOnce.Do(loadTrust)
	if trustErr != nil || !trustEnabled {
		return nil
	}
	return trustMLDSAKeys
}

// TrustedAnchor returns the compiled-in dual Ed25519 + ML-DSA-87 trust anchor.
func TrustedAnchor() *TrustAnchor {
	return &TrustAnchor{
		Ed25519: TrustedKeys(),
		MLDSA:   TrustedMLDSAKeys(),
	}
}

// CurrentSeq returns the release Seq compiled into this binary, or 0 for local/dev builds.
func CurrentSeq() int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(version.ReleaseSeq), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
