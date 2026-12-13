package auth

import (
	"cmp"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	// HeaderCLISession carries a short-lived Ed25519-signed CLI admin session token.
	HeaderCLISession = "X-Fleet-CLI-Session"
	cliSessionIssuer = "fleet-cli-session"
)

// CLISessionClaims represents an ephemeral admin CLI session bound to device and revocation epoch.
type CLISessionClaims struct {
	Issuer          string `json:"iss"`
	DeviceName      string `json:"device_name"`
	Subject         string `json:"sub,omitempty"`
	RevocationEpoch uint64 `json:"revocation_epoch"`
	IssuedAt        int64  `json:"iat"`
	ExpiresAt       int64  `json:"exp"`
}

// CLISessionTokenPath returns the per-user cached CLI admin session token path.
func CLISessionTokenPath() string {
	return filepath.Join(paths.CacheDir(), "cli-session.token")
}

// SignCLISessionToken mints a short-lived Ed25519 CLI admin session token.
func SignCLISessionToken(priv ed25519.PrivateKey, deviceName, subject string, revEpoch uint64, ttl time.Duration, now time.Time) (string, int64, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", 0, errors.New("invalid Ed25519 private key")
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return "", 0, errors.New("invalid Ed25519 public key")
	}
	if strings.TrimSpace(deviceName) == "" {
		return "", 0, errors.New("device_name is required")
	}
	if ttl <= 0 {
		ttl = DefaultCLIAdminSessionTTLMinutes * time.Minute
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	exp := now.Add(ttl).Unix()
	hdrBytes, err := json.Marshal(jwtHeader{Alg: "EdDSA", Typ: "JWT", Kid: KeyID(pub)})
	if err != nil {
		return "", 0, err
	}
	claimBytes, err := json.Marshal(CLISessionClaims{
		Issuer:          cliSessionIssuer,
		DeviceName:      strings.TrimSpace(deviceName),
		Subject:         cmp.Or(strings.TrimSpace(subject), strings.TrimSpace(deviceName)),
		RevocationEpoch: revEpoch,
		IssuedAt:        now.Unix(),
		ExpiresAt:       exp,
	})
	if err != nil {
		return "", 0, err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(claimBytes)
	sig := ed25519.Sign(priv, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), exp, nil
}

// VerifyCLISessionToken validates a short-lived CLI admin session token against pub, deviceName, and epoch.
func VerifyCLISessionToken(token string, pub ed25519.PublicKey, wantDevice string, minEpoch uint64, now time.Time) (CLISessionClaims, error) {
	if len(pub) != ed25519.PublicKeySize {
		return CLISessionClaims{}, errors.New("invalid verification key")
	}
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return CLISessionClaims{}, errors.New("malformed CLI session token")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return CLISessionClaims{}, err
	}
	if !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig) {
		return CLISessionClaims{}, errors.New("invalid CLI session signature")
	}
	claimRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return CLISessionClaims{}, err
	}
	var claims CLISessionClaims
	if err := json.Unmarshal(claimRaw, &claims); err != nil {
		return CLISessionClaims{}, err
	}
	if claims.Issuer != cliSessionIssuer {
		return CLISessionClaims{}, errors.New("unexpected CLI session issuer")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if claims.ExpiresAt <= 0 || now.Unix() > claims.ExpiresAt+5 {
		return CLISessionClaims{}, errors.New("CLI session expired")
	}
	if wantDevice != "" && !strings.EqualFold(claims.DeviceName, strings.TrimSpace(wantDevice)) {
		return CLISessionClaims{}, fmt.Errorf("CLI session bound to device %q, not %q", claims.DeviceName, wantDevice)
	}
	if minEpoch > 0 && claims.RevocationEpoch < minEpoch {
		return CLISessionClaims{}, errors.New("CLI session superseded by revocation")
	}
	return claims, nil
}

// SaveCLISessionToken writes a cached CLI admin session token to CLISessionTokenPath (0600).
func SaveCLISessionToken(tok string) error {
	trimmed := strings.TrimSpace(tok)
	if trimmed == "" {
		return errors.New("empty CLI session token")
	}
	_, err := paths.WriteFileAtomic(CLISessionTokenPath(), []byte(trimmed+"\n"), 0o600, nil, nil)
	return err
}

// ReadCLISessionToken reads the cached CLI admin session token if present.
func ReadCLISessionToken() string {
	raw, err := os.ReadFile(CLISessionTokenPath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}
