package auth

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	// HeaderIdentity carries the short-lived Ed25519-signed Fleet identity JWT.
	HeaderIdentity = "X-Fleet-Identity"
	// HeaderUser carries the verified human subject/email convenience header derived from HeaderIdentity.
	HeaderUser = "X-Fleet-User"
	// HeaderEmail carries the verified email derived from HeaderIdentity.
	HeaderEmail = "X-Fleet-Email"
	// HeaderGroups carries comma-separated verified groups derived from HeaderIdentity.
	HeaderGroups = "X-Fleet-Groups"
	// HeaderSub carries the verified OIDC subject derived from HeaderIdentity.
	HeaderSub = "X-Fleet-Sub"

	// IdentityIssuer is the canonical `iss` claim for core edge identity JWTs.
	IdentityIssuer = "fleet-edge"
	// IdentityJWTTTL is the short lifetime for each minted X-Fleet-Identity header.
	IdentityJWTTTL = 60 * time.Second
)

// DeviceClaims describes the Nebula mesh device attached to a Fleet identity JWT.
type DeviceClaims struct {
	Name    string   `json:"name"`
	IP      string   `json:"ip"`
	Group   string   `json:"group"`
	Profile string   `json:"profile"`
	Tags    []string `json:"tags,omitempty"`
}

// IdentityClaims represents the verified payload inside X-Fleet-Identity.
type IdentityClaims struct {
	Issuer          string       `json:"iss"`
	IssuedAt        int64        `json:"iat"`
	ExpiresAt       int64        `json:"exp"`
	ActorType       string       `json:"actor_type"` // human | machine
	Sub             string       `json:"sub,omitempty"`
	Email           string       `json:"email,omitempty"`
	Groups          []string     `json:"groups,omitempty"`
	AMR             []string     `json:"amr,omitempty"`
	ACR             string       `json:"acr,omitempty"`
	AuthTime        int64        `json:"auth_time,omitempty"`
	Device          DeviceClaims `json:"device"`
	RevocationEpoch uint64       `json:"revocation_epoch,omitempty"`
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
	Kid string `json:"kid,omitempty"`
}

// KeyID computes a stable RFC 7638-style thumbprint ID for an Ed25519 public key.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

// EncodePublicKeyBase64 encodes pub as raw base64url for plugin environment injection.
func EncodePublicKeyBase64(pub ed25519.PublicKey) string {
	return base64.RawURLEncoding.EncodeToString(pub)
}

// DecodePublicKeyBase64 decodes a raw base64url or standard base64 Ed25519 public key.
func DecodePublicKeyBase64(raw string) (ed25519.PublicKey, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty Ed25519 public key")
	}
	b, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil {
		b, err = base64.StdEncoding.DecodeString(trimmed)
		if err != nil {
			return nil, fmt.Errorf("decode public key: %w", err)
		}
	}
	if len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid Ed25519 public key size %d", len(b))
	}
	return ed25519.PublicKey(b), nil
}

// BuildJWKS renders a standard RFC 7517 JWKS document containing pub.
func BuildJWKS(pub ed25519.PublicKey) ([]byte, error) {
	if len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("invalid Ed25519 public key")
	}
	doc := map[string]any{
		"keys": []map[string]string{
			{
				"kty": "OKP",
				"crv": "Ed25519",
				"kid": KeyID(pub),
				"x":   base64.RawURLEncoding.EncodeToString(pub),
				"use": "sig",
				"alg": "EdDSA",
			},
		},
	}
	return json.Marshal(doc)
}

// SignIdentityJWT mints a short-lived Ed25519 JWT carrying claims.
func SignIdentityJWT(priv ed25519.PrivateKey, claims IdentityClaims, now time.Time) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("invalid Ed25519 private key")
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return "", errors.New("invalid Ed25519 public key")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if claims.Issuer == "" {
		claims.Issuer = IdentityIssuer
	}
	if claims.IssuedAt == 0 {
		claims.IssuedAt = now.Unix()
	}
	if claims.ExpiresAt == 0 {
		claims.ExpiresAt = now.Add(IdentityJWTTTL).Unix()
	}
	if claims.ActorType == "" {
		claims.ActorType = "machine"
	}
	hdrBytes, err := json.Marshal(jwtHeader{
		Alg: "EdDSA",
		Typ: "JWT",
		Kid: KeyID(pub),
	})
	if err != nil {
		return "", err
	}
	claimBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(claimBytes)
	sig := ed25519.Sign(priv, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// VerifyIdentityJWT verifies signature, issuer, and expiry of an Ed25519 X-Fleet-Identity token.
func VerifyIdentityJWT(token string, pub ed25519.PublicKey, now time.Time) (IdentityClaims, error) {
	if len(pub) != ed25519.PublicKeySize {
		return IdentityClaims{}, errors.New("invalid verification key")
	}
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return IdentityClaims{}, errors.New("malformed JWT")
	}
	hdrRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return IdentityClaims{}, fmt.Errorf("decode JWT header: %w", err)
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrRaw, &hdr); err != nil {
		return IdentityClaims{}, fmt.Errorf("parse JWT header: %w", err)
	}
	if hdr.Alg != "EdDSA" {
		return IdentityClaims{}, fmt.Errorf("unsupported JWT alg %q", hdr.Alg)
	}
	if hdr.Kid != "" {
		wantKid := KeyID(pub)
		if subtle.ConstantTimeCompare([]byte(hdr.Kid), []byte(wantKid)) != 1 {
			return IdentityClaims{}, errors.New("unknown JWT kid")
		}
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return IdentityClaims{}, fmt.Errorf("decode JWT signature: %w", err)
	}
	if !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig) {
		return IdentityClaims{}, errors.New("invalid JWT signature")
	}
	claimRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return IdentityClaims{}, fmt.Errorf("decode JWT claims: %w", err)
	}
	var claims IdentityClaims
	if err := json.Unmarshal(claimRaw, &claims); err != nil {
		return IdentityClaims{}, fmt.Errorf("parse JWT claims: %w", err)
	}
	if claims.Issuer != IdentityIssuer {
		return IdentityClaims{}, fmt.Errorf("unexpected JWT issuer %q", claims.Issuer)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowUnix := now.Unix()
	if claims.ExpiresAt <= 0 || nowUnix > claims.ExpiresAt+5 {
		return IdentityClaims{}, errors.New("JWT expired")
	}
	if claims.IssuedAt > nowUnix+30 {
		return IdentityClaims{}, errors.New("JWT issued in the future")
	}
	return claims, nil
}

// VerifyIdentityHeader extracts and verifies X-Fleet-Identity from r if present.
func VerifyIdentityHeader(r *http.Request, pub ed25519.PublicKey, now time.Time) (IdentityClaims, bool, error) {
	if r == nil {
		return IdentityClaims{}, false, nil
	}
	tok := strings.TrimSpace(r.Header.Get(HeaderIdentity))
	if tok == "" {
		return IdentityClaims{}, false, nil
	}
	claims, err := VerifyIdentityJWT(tok, pub, now)
	if err != nil {
		return IdentityClaims{}, true, err
	}
	return claims, true, nil
}

// StripIdentityHeaders removes untrusted caller-supplied identity headers before proxy forwarding.
func StripIdentityHeaders(h http.Header) {
	if h == nil {
		return
	}
	h.Del(HeaderIdentity)
	h.Del(HeaderUser)
	h.Del(HeaderEmail)
	h.Del(HeaderGroups)
	h.Del(HeaderSub)
}

// StripCallerHeaders removes untrusted X-Fleet-Caller-* headers before edge proxy forwarding.
func StripCallerHeaders(h http.Header) {
	if h == nil {
		return
	}
	h.Del("X-Fleet-Caller-Name")
	h.Del("X-Fleet-Caller-Group")
	h.Del("X-Fleet-Caller-Kind")
	h.Del("X-Fleet-Caller-Profile")
	h.Del("X-Fleet-Caller-Tags")
}

// IsProxiedRequest reports whether r carries reverse-proxy forwarding headers.
func IsProxiedRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	return strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Fleet-Client-IP")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Forwarded-For")) != ""
}

// LoadPluginAuthFromEnv reads FLEET_AUTH_REQUIRED and FLEET_IDENTITY_PUBKEY from the environment.
func LoadPluginAuthFromEnv() (required bool, pub ed25519.PublicKey, err error) {
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("FLEET_AUTH_REQUIRED")), "true") {
		return false, nil, nil
	}
	pub, err = DecodePublicKeyBase64(os.Getenv("FLEET_IDENTITY_PUBKEY"))
	if err != nil {
		return true, nil, fmt.Errorf("FLEET_AUTH_REQUIRED=true requires valid FLEET_IDENTITY_PUBKEY: %w", err)
	}
	return true, pub, nil
}

// RequireIdentityMiddleware enforces a valid X-Fleet-Identity JWT on all paths except skipPaths.
func RequireIdentityMiddleware(pub ed25519.PublicKey, skipPaths []string, next http.Handler) http.Handler {
	skip := make(map[string]bool, len(skipPaths))
	for _, p := range skipPaths {
		skip[p] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if skip[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		claims, present, err := VerifyIdentityHeader(r, pub, time.Now().UTC())
		if !present || err != nil || claims.Device.Name == "" {
			http.Error(w, "unauthorized: valid X-Fleet-Identity required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// WrapPluginAuthFromEnv wraps next with RequireIdentityMiddleware when FLEET_AUTH_REQUIRED=true
// and FLEET_IDENTITY_PUBKEY is set in the plugin process environment.
func WrapPluginAuthFromEnv(next http.Handler, skipPaths ...string) (http.Handler, error) {
	required, pub, err := LoadPluginAuthFromEnv()
	if !required {
		return next, nil
	}
	if err != nil {
		return nil, err
	}
	return RequireIdentityMiddleware(pub, skipPaths, next), nil
}
