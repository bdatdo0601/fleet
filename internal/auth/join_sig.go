package auth

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// JoinEnvelope holds the authenticated metadata fields inside a FLEET JOIN RESPONSE block.
type JoinEnvelope struct {
	Name         string `json:"name"`
	IP           string `json:"ip"`
	API          string `json:"api"`
	DNSDomain    string `json:"dns_domain,omitempty"`
	CAID         string `json:"ca_id"`
	ConfigSHA256 string `json:"config_sha256,omitempty"`
}

// ConfigSHA256 returns the lowercase hex SHA-256 digest of a Nebula YAML config.
func ConfigSHA256(cfg string) string {
	sum := sha256.Sum256([]byte(cfg))
	return hex.EncodeToString(sum[:])
}

func canonicalJoinEnvelope(env JoinEnvelope) ([]byte, error) {
	env.Name = strings.TrimSpace(env.Name)
	env.IP = strings.TrimSpace(env.IP)
	env.API = strings.TrimSpace(env.API)
	env.DNSDomain = strings.ToLower(strings.TrimSpace(env.DNSDomain))
	env.CAID = strings.TrimSpace(env.CAID)
	env.ConfigSHA256 = strings.ToLower(strings.TrimSpace(env.ConfigSHA256))
	payload, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	return append([]byte("fleet-join-v1\x00"), payload...), nil
}

// SignJoinEnvelope signs env with the Hub's Ed25519 identity private key and returns base64url signature.
func SignJoinEnvelope(priv ed25519.PrivateKey, env JoinEnvelope) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("invalid Ed25519 private key")
	}
	msg, err := canonicalJoinEnvelope(env)
	if err != nil {
		return "", err
	}
	sig := ed25519.Sign(priv, msg)
	return base64.RawURLEncoding.EncodeToString(sig), nil
}

// VerifyJoinEnvelope verifies sigB64 over env against the Hub's Ed25519 public key.
func VerifyJoinEnvelope(pub ed25519.PublicKey, env JoinEnvelope, sigB64 string) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("invalid Ed25519 public key")
	}
	sig, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil {
		return fmt.Errorf("decode join envelope signature: %w", err)
	}
	if len(sig) != ed25519.SignatureSize {
		return errors.New("invalid join envelope signature length")
	}
	msg, err := canonicalJoinEnvelope(env)
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, msg, sig) {
		return errors.New("join envelope signature verification failed")
	}
	return nil
}
