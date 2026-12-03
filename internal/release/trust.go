package release

import (
	"crypto/ed25519"
	"crypto/mldsa"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/version"
)

// trustJSON is the release trust anchor. Forks replace repo and keys with their own
// (see `fleet release keygen`), then set the FLEET_RELEASE_SIGNING_KEY and
// FLEET_RELEASE_SIGNING_KEY_MLDSA Actions secrets.
//
//go:embed trust.json
var trustJSON []byte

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
	trustErr       error

	repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

func loadTrust() {
	var tf trustFile
	if err := json.Unmarshal(trustJSON, &tf); err != nil {
		trustErr = fmt.Errorf("parse release trust.json: %w", err)
		return
	}
	if !repoRE.MatchString(tf.Repo) {
		trustErr = fmt.Errorf("release trust.json has invalid repo %q", tf.Repo)
		return
	}
	trustRepo = tf.Repo
	for _, k := range tf.Keys {
		pub, err := ParsePublicKey(k)
		if err != nil {
			trustErr = err
			return
		}
		trustKeys = append(trustKeys, pub)
	}
	for _, k := range tf.MLDSAKeys {
		pub, err := ParseMLDSAPublicKey(k)
		if err != nil {
			trustErr = err
			return
		}
		trustMLDSAKeys = append(trustMLDSAKeys, pub)
	}
}

// TrustedRepo returns the GitHub owner/name that publishes signed releases.
func TrustedRepo() (string, error) {
	trustOnce.Do(loadTrust)
	return trustRepo, trustErr
}

// TrustedKeys returns the ed25519 public keys allowed to sign releases. It is empty on a malformed trust.json.
func TrustedKeys() []ed25519.PublicKey {
	trustOnce.Do(loadTrust)
	if trustErr != nil {
		return nil
	}
	return trustKeys
}

// TrustedMLDSAKeys returns the ML-DSA-87 public keys allowed to sign releases. It is empty on a malformed trust.json.
func TrustedMLDSAKeys() []*mldsa.PublicKey {
	trustOnce.Do(loadTrust)
	if trustErr != nil {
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
