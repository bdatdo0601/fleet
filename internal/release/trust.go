package release

import (
	"crypto/ed25519"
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
// (see `fleet release keygen`), then set the FLEET_RELEASE_SIGNING_KEY Actions secret.
//
//go:embed trust.json
var trustJSON []byte

type trustFile struct {
	Repo string   `json:"repo"`
	Keys []string `json:"keys"`
}

var (
	trustOnce sync.Once
	trustRepo string
	trustKeys []ed25519.PublicKey
	trustErr  error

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

// CurrentSeq returns the release Seq compiled into this binary, or 0 for local/dev builds.
func CurrentSeq() int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(version.ReleaseSeq), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
