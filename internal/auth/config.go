// Package auth implements Fleet core OIDC SSO, Ed25519 identity JWTs,
// encrypted session cookies, SSH user certificate authority, and CLI admin sessions.
package auth

import (
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	// DefaultSessionTTLDays is the rolling browser SSO session lifetime.
	DefaultSessionTTLDays = 14
	// DefaultCLIAdminSessionTTLMinutes is the default short-lived CLI admin session lifetime.
	DefaultCLIAdminSessionTTLMinutes = 60
)

// Config configures Fleet core edge authentication persisted at ~/.fleet/auth.json.
type Config struct {
	Enabled                   bool   `json:"enabled"`
	Issuer                    string `json:"issuer,omitempty"`
	ClientID                  string `json:"client_id,omitempty"`
	ClientSecret              string `json:"client_secret,omitempty"`
	SessionTTLDays            int    `json:"session_ttl_days,omitempty"`
	CookieDomain              string `json:"cookie_domain,omitempty"`
	RequireCLIAdminSession    bool   `json:"require_cli_admin_session,omitempty"`
	CLIAdminSessionTTLMinutes int    `json:"cli_admin_session_ttl_minutes,omitempty"`
}

// RedactedConfig is safe to expose via status APIs without ClientSecret.
type RedactedConfig struct {
	Enabled                   bool   `json:"enabled"`
	Issuer                    string `json:"issuer,omitempty"`
	ClientID                  string `json:"client_id,omitempty"`
	HasClientSecret           bool   `json:"has_client_secret,omitempty"`
	SessionTTLDays            int    `json:"session_ttl_days,omitempty"`
	CookieDomain              string `json:"cookie_domain,omitempty"`
	RequireCLIAdminSession    bool   `json:"require_cli_admin_session,omitempty"`
	CLIAdminSessionTTLMinutes int    `json:"cli_admin_session_ttl_minutes,omitempty"`
}

// Redact returns a secret-free view of c.
func (c Config) Redact() RedactedConfig {
	n := c.Normalized()
	return RedactedConfig{
		Enabled:                   n.Enabled,
		Issuer:                    n.Issuer,
		ClientID:                  n.ClientID,
		HasClientSecret:           strings.TrimSpace(n.ClientSecret) != "",
		SessionTTLDays:            n.SessionTTLDays,
		CookieDomain:              n.CookieDomain,
		RequireCLIAdminSession:    n.RequireCLIAdminSession,
		CLIAdminSessionTTLMinutes: n.CLIAdminSessionTTLMinutes,
	}
}

// Normalized returns c with trimmed fields and default TTLs applied.
func (c Config) Normalized() Config {
	c.Issuer = strings.TrimRight(strings.TrimSpace(c.Issuer), "/")
	c.ClientID = strings.TrimSpace(c.ClientID)
	c.ClientSecret = strings.TrimSpace(c.ClientSecret)
	c.CookieDomain = strings.ToLower(strings.TrimSpace(c.CookieDomain))
	if c.SessionTTLDays <= 0 {
		c.SessionTTLDays = DefaultSessionTTLDays
	}
	if c.CLIAdminSessionTTLMinutes <= 0 {
		c.CLIAdminSessionTTLMinutes = DefaultCLIAdminSessionTTLMinutes
	}
	return c
}

// ConfigPath returns the auth configuration file path inside stateDir.
func ConfigPath(stateDir string) string {
	return filepath.Join(cmp.Or(strings.TrimSpace(stateDir), paths.StateDir()), "auth.json")
}

// IdentityKeyPath returns the Ed25519 private key path used to sign X-Fleet-Identity JWTs.
func IdentityKeyPath(stateDir string) string {
	return filepath.Join(cmp.Or(strings.TrimSpace(stateDir), paths.StateDir()), "identity.key")
}

// SessionKeyPath returns the 32-byte AES-256-GCM key path for edge SSO cookies.
func SessionKeyPath(stateDir string) string {
	return filepath.Join(cmp.Or(strings.TrimSpace(stateDir), paths.StateDir()), "edge-session.key")
}

// LoadConfig loads auth.json from stateDir; missing file returns zero-value Config with nil error.
func LoadConfig(stateDir string) (Config, error) {
	raw, err := os.ReadFile(ConfigPath(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Config{}.Normalized(), nil
		}
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", ConfigPath(stateDir), err)
	}
	return cfg.Normalized(), nil
}

// SaveConfig validates and atomically persists auth.json (0600) in stateDir.
func SaveConfig(stateDir string, cfg Config) (Config, error) {
	cfg = cfg.Normalized()
	if cfg.Enabled {
		if cfg.Issuer == "" || cfg.ClientID == "" {
			return Config{}, errors.New("issuer and client_id are required when edge auth is enabled")
		}
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return Config{}, err
	}
	data = append(data, '\n')
	if _, err := paths.WriteFileAtomic(ConfigPath(stateDir), data, 0o600, nil, nil); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// EnsureIdentityKey loads or generates the core Ed25519 signing keypair in stateDir/identity.key.
func EnsureIdentityKey(stateDir string) (ed25519.PrivateKey, ed25519.PublicKey, error) {
	p := IdentityKeyPath(stateDir)
	if raw, err := os.ReadFile(p); err == nil {
		return parseEd25519PrivatePEM(raw)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	if _, err := paths.WriteFileAtomic(p, pemBytes, 0o600, nil, nil); err != nil {
		return nil, nil, err
	}
	return priv, pub, nil
}

// LoadIdentityKey reads an existing Ed25519 identity keypair without creating one.
func LoadIdentityKey(stateDir string) (ed25519.PrivateKey, ed25519.PublicKey, error) {
	raw, err := os.ReadFile(IdentityKeyPath(stateDir))
	if err != nil {
		return nil, nil, err
	}
	return parseEd25519PrivatePEM(raw)
}

func parseEd25519PrivatePEM(raw []byte) (ed25519.PrivateKey, ed25519.PublicKey, error) {
	blk, _ := pem.Decode(raw)
	if blk == nil {
		return nil, nil, errors.New("invalid identity.key PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse identity.key: %w", err)
	}
	priv, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, nil, errors.New("identity.key is not an Ed25519 private key")
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, nil, errors.New("derive Ed25519 public key failed")
	}
	return priv, pub, nil
}

// EnsureSessionKey loads or generates the 32-byte AES-256-GCM key at stateDir/edge-session.key.
func EnsureSessionKey(stateDir string) ([]byte, error) {
	p := SessionKeyPath(stateDir)
	if raw, err := os.ReadFile(p); err == nil {
		key, dErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if dErr == nil && len(key) == 32 {
			return key, nil
		}
		return nil, errors.New("invalid edge-session.key length")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	enc := base64.StdEncoding.EncodeToString(key) + "\n"
	if _, err := paths.WriteFileAtomic(p, []byte(enc), 0o600, nil, nil); err != nil {
		return nil, err
	}
	return key, nil
}
