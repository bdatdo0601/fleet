package auth

import (
	"cmp"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// RexLeaseTicket is an Ed25519-signed capability ticket granting a target Mac permission
// to open an outbound yamux tunnel for a specific lease and service ("rex" or "vnc").
type RexLeaseTicket struct {
	LeaseID        string `json:"lease_id"`
	Service        string `json:"service,omitempty"`
	TargetDevice   string `json:"target_device"`
	CallerDevice   string `json:"caller_device"`
	CallerSub      string `json:"caller_sub"`
	AuthMode       string `json:"auth_mode"`
	IssuedAt       int64  `json:"iat"`
	ExpiresAt      int64  `json:"exp"`
	IdleTimeoutSec int    `json:"idle_timeout_sec"`
}

// AuthPresetTicket is an Ed25519-signed single-use ticket authorizing a scoped CLI auth refresh preset
// inside a temporary local Rex block without opening a general shell lease.
type AuthPresetTicket struct {
	ID           string `json:"id"`
	TargetDevice string `json:"target_device"`
	CallerDevice string `json:"caller_device"`
	CallerSub    string `json:"caller_sub"`
	Preset       string `json:"preset"`
	IssuedAt     int64  `json:"iat"`
	ExpiresAt    int64  `json:"exp"`
}

func signPrefixedJSON(priv ed25519.PrivateKey, prefix string, v any) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("invalid Ed25519 private key")
	}
	body, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	bodyB64 := base64.RawURLEncoding.EncodeToString(body)
	msg := append([]byte(prefix+"\x00"), []byte(bodyB64)...)
	sig := ed25519.Sign(priv, msg)
	return bodyB64 + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func verifyPrefixedJSON(pub ed25519.PublicKey, prefix, token string, out any) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("invalid Ed25519 public key")
	}
	bodyB64, sigB64, ok := strings.Cut(strings.TrimSpace(token), ".")
	if !ok || bodyB64 == "" || sigB64 == "" {
		return errors.New("malformed signed ticket")
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid ticket signature encoding")
	}
	msg := append([]byte(prefix+"\x00"), []byte(bodyB64)...)
	if !ed25519.Verify(pub, msg, sig) {
		return errors.New("ticket signature verification failed")
	}
	body, err := base64.RawURLEncoding.DecodeString(bodyB64)
	if err != nil {
		return fmt.Errorf("decode ticket payload: %w", err)
	}
	return json.Unmarshal(body, out)
}

// SignRexTicket signs a RexLeaseTicket with the Hub's Ed25519 private key.
func SignRexTicket(priv ed25519.PrivateKey, t RexLeaseTicket) (string, error) {
	if t.LeaseID == "" || t.TargetDevice == "" || t.ExpiresAt <= 0 {
		return "", errors.New("incomplete rex lease ticket")
	}
	return signPrefixedJSON(priv, "fleet-rex-ticket-v1", t)
}

// VerifyRexTicket validates signature, target device binding, and expiry of a signed RexLeaseTicket.
func VerifyRexTicket(pub ed25519.PublicKey, token, expectedTarget string, now time.Time) (RexLeaseTicket, error) {
	var t RexLeaseTicket
	if err := verifyPrefixedJSON(pub, "fleet-rex-ticket-v1", token, &t); err != nil {
		return RexLeaseTicket{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if t.ExpiresAt <= now.Unix() {
		return RexLeaseTicket{}, errors.New("rex lease ticket expired")
	}
	if expectedTarget != "" && !strings.EqualFold(t.TargetDevice, expectedTarget) {
		return RexLeaseTicket{}, fmt.Errorf("rex lease ticket targets %q, not %q", t.TargetDevice, expectedTarget)
	}
	if t.LeaseID == "" {
		return RexLeaseTicket{}, errors.New("missing lease_id in ticket")
	}
	t.Service = cmp.Or(strings.ToLower(strings.TrimSpace(t.Service)), "rex")
	return t, nil
}

// VerifyServiceTicket validates a signed lease ticket and enforces exact service scoping ("rex" or "vnc").
func VerifyServiceTicket(pub ed25519.PublicKey, token, expectedTarget, expectedService string, now time.Time) (RexLeaseTicket, error) {
	t, err := VerifyRexTicket(pub, token, expectedTarget, now)
	if err != nil {
		return RexLeaseTicket{}, err
	}
	want := cmp.Or(strings.ToLower(strings.TrimSpace(expectedService)), "rex")
	if !strings.EqualFold(t.Service, want) {
		return RexLeaseTicket{}, fmt.Errorf("ticket is scoped to service %q, not %q", t.Service, want)
	}
	return t, nil
}

// SignAuthPresetTicket signs an AuthPresetTicket with the Hub's Ed25519 private key.
func SignAuthPresetTicket(priv ed25519.PrivateKey, t AuthPresetTicket) (string, error) {
	if t.ID == "" || t.TargetDevice == "" || t.Preset == "" || t.ExpiresAt <= 0 {
		return "", errors.New("incomplete auth preset ticket")
	}
	return signPrefixedJSON(priv, "fleet-auth-preset-v1", t)
}

// VerifyAuthPresetTicket validates signature, target device binding, and expiry of a signed AuthPresetTicket.
func VerifyAuthPresetTicket(pub ed25519.PublicKey, token, expectedTarget string, now time.Time) (AuthPresetTicket, error) {
	var t AuthPresetTicket
	if err := verifyPrefixedJSON(pub, "fleet-auth-preset-v1", token, &t); err != nil {
		return AuthPresetTicket{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if t.ExpiresAt <= now.Unix() {
		return AuthPresetTicket{}, errors.New("auth preset ticket expired")
	}
	if expectedTarget != "" && !strings.EqualFold(t.TargetDevice, expectedTarget) {
		return AuthPresetTicket{}, fmt.Errorf("auth preset ticket targets %q, not %q", t.TargetDevice, expectedTarget)
	}
	return t, nil
}
