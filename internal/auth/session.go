package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// CookieNameParent is the parent-domain SSO cookie used for trusted first-party UIs.
	CookieNameParent = "fleet_sso"
	// CookieNameHost is the host-only SSO cookie used for isolated third-party plugin subdomains.
	CookieNameHost = "__Host-fleet_sso"
	// OIDCStateCookieName stores the encrypted short-lived PKCE state/nonce/verifier during login.
	OIDCStateCookieName = "__Host-fleet_oidc_state"
)

// SessionData is stored encrypted inside the browser SSO cookie.
type SessionData struct {
	Sub              string   `json:"sub"`
	Email            string   `json:"email,omitempty"`
	Groups           []string `json:"groups,omitempty"`
	AMR              []string `json:"amr,omitempty"`
	ACR              string   `json:"acr,omitempty"`
	AuthTime         int64    `json:"auth_time"`
	DeviceName       string   `json:"device_name"`
	DeviceCertID     string   `json:"device_cert_id,omitempty"`
	RevocationEpoch  uint64   `json:"revocation_epoch"`
	RefreshToken     string   `json:"refresh_token,omitempty"`
	AccessExpiresAt  int64    `json:"access_expires_at"`
	SessionExpiresAt int64    `json:"session_expires_at"`
}

// SealJSON encrypts any JSON payload using AES-256-GCM and encodes it as base64url.
func SealJSON(key []byte, v any) (string, error) {
	if len(key) != 32 {
		return "", errors.New("session key must be 32 bytes")
	}
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ciphertext := gcm.Seal(nonce, nonce, plain, nil)
	return base64.RawURLEncoding.EncodeToString(ciphertext), nil
}

// UnsealJSON decrypts a base64url AES-256-GCM token produced by SealJSON into out.
func UnsealJSON(key []byte, raw string, out any) error {
	if len(key) != 32 {
		return errors.New("session key must be 32 bytes")
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("decode sealed payload: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	if len(data) < gcm.NonceSize() {
		return errors.New("sealed payload truncated")
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], nil)
	if err != nil {
		return fmt.Errorf("decrypt sealed payload: %w", err)
	}
	return json.Unmarshal(plain, out)
}

// SealSession encrypts s into an opaque cookie value.
func SealSession(key []byte, s SessionData) (string, error) {
	return SealJSON(key, s)
}

// UnsealSession decrypts an opaque SSO cookie value into SessionData.
func UnsealSession(key []byte, raw string) (SessionData, error) {
	var s SessionData
	if err := UnsealJSON(key, raw, &s); err != nil {
		return SessionData{}, err
	}
	return s, nil
}

// ValidateSessionForDevice verifies expiry, device name, and certificate binding of s.
func ValidateSessionForDevice(s SessionData, deviceName, deviceCertID string, now time.Time) bool {
	return ValidateSessionForDeviceAtEpoch(s, deviceName, deviceCertID, 0, now)
}

// ValidateSessionForDeviceAtEpoch verifies expiry, device binding, and revocation epoch of s.
func ValidateSessionForDeviceAtEpoch(s SessionData, deviceName, deviceCertID string, currentRevocationEpoch uint64, now time.Time) bool {
	if strings.TrimSpace(s.Sub) == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if s.SessionExpiresAt <= now.Unix() {
		return false
	}
	if currentRevocationEpoch > 0 && s.RevocationEpoch < currentRevocationEpoch {
		return false
	}
	if deviceName != "" && !strings.EqualFold(strings.TrimSpace(s.DeviceName), strings.TrimSpace(deviceName)) {
		return false
	}
	if deviceCertID != "" && s.DeviceCertID != "" && s.DeviceCertID != deviceCertID {
		return false
	}
	return true
}

// ReadSessionCookie checks the host cookie first, then parent-domain cookie if allowed.
func ReadSessionCookie(r *http.Request, key []byte, allowParent bool) (SessionData, bool) {
	if r == nil || len(key) != 32 {
		return SessionData{}, false
	}
	if c, err := r.Cookie(CookieNameHost); err == nil {
		if s, uErr := UnsealSession(key, c.Value); uErr == nil {
			return s, true
		}
	}
	if allowParent {
		if c, err := r.Cookie(CookieNameParent); err == nil {
			if s, uErr := UnsealSession(key, c.Value); uErr == nil {
				return s, true
			}
		}
	}
	return SessionData{}, false
}

// WriteSessionCookie writes an HttpOnly, Secure, SameSite=Lax SSO cookie in host or parent scope.
func WriteSessionCookie(w http.ResponseWriter, val, cookieDomain string, hostScoped bool, ttl time.Duration) {
	name := CookieNameParent
	domain := strings.TrimSpace(cookieDomain)
	if hostScoped || domain == "" {
		name = CookieNameHost
		domain = ""
	}
	maxAge := int(ttl.Seconds())
	if maxAge <= 0 {
		maxAge = DefaultSessionTTLDays * 86400
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    val,
		Path:     "/",
		Domain:   domain,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookies expires both host and parent SSO cookies.
func ClearSessionCookies(w http.ResponseWriter, cookieDomain string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieNameHost,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	if d := strings.TrimSpace(cookieDomain); d != "" {
		http.SetCookie(w, &http.Cookie{
			Name:     CookieNameParent,
			Value:    "",
			Path:     "/",
			Domain:   d,
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   true,
			SameSite: http.SameSiteLaxMode,
		})
	}
}
