package auth

import (
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	// DefaultSSHCertHours is the default ephemeral SSH user certificate lifetime.
	DefaultSSHCertHours = 8
	// MaxSSHCertHours caps ephemeral SSH user certificate lifetimes.
	MaxSSHCertHours = 12
)

// SSHCAKeyPath returns the Ed25519 OpenSSH user CA private key path inside stateDir.
func SSHCAKeyPath(stateDir string) string {
	return filepath.Join(cmp.Or(strings.TrimSpace(stateDir), paths.StateDir()), "ssh-user-ca")
}

// SSHCAPubPath returns the OpenSSH user CA public key path inside stateDir.
func SSHCAPubPath(stateDir string) string {
	return SSHCAKeyPath(stateDir) + ".pub"
}

// EnsureSSHCA loads or creates the Ed25519 OpenSSH user CA keypair in stateDir.
func EnsureSSHCA(stateDir string) (ssh.Signer, string, error) {
	keyPath := SSHCAKeyPath(stateDir)
	pubPath := SSHCAPubPath(stateDir)
	if raw, err := os.ReadFile(keyPath); err == nil {
		signer, pErr := ssh.ParsePrivateKey(raw)
		if pErr != nil {
			return nil, "", fmt.Errorf("parse %s: %w", keyPath, pErr)
		}
		pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
		if _, statErr := os.Stat(pubPath); errors.Is(statErr, os.ErrNotExist) {
			_, _ = paths.WriteFileAtomic(pubPath, []byte(pubLine+"\n"), 0o644, nil, nil)
		}
		return signer, pubLine, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	blk, err := ssh.MarshalPrivateKey(priv, "fleet-ssh-user-ca")
	if err != nil {
		return nil, "", err
	}
	privPEM := pem.EncodeToMemory(blk)
	if _, err := paths.WriteFileAtomic(keyPath, privPEM, 0o600, nil, nil); err != nil {
		return nil, "", err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, "", err
	}
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	if _, err := paths.WriteFileAtomic(pubPath, []byte(pubLine+"\n"), 0o644, nil, nil); err != nil {
		return nil, "", err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, "", err
	}
	return signer, pubLine, nil
}

// LoadSSHCAPub returns the OpenSSH user CA public key line if configured in stateDir.
func LoadSSHCAPub(stateDir string) string {
	raw, err := os.ReadFile(SSHCAPubPath(stateDir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// SignedSSHUserCert holds a freshly minted OpenSSH user certificate.
type SignedSSHUserCert struct {
	Certificate string   `json:"certificate"`
	KeyID       string   `json:"key_id"`
	Principals  []string `json:"principals"`
	ValidAfter  string   `json:"valid_after"`
	ValidBefore string   `json:"valid_before"`
}

// ValidateSSHPrincipal checks that an SSH user certificate principal is a safe, unprivileged POSIX username.
func ValidateSSHPrincipal(principal string) error {
	clean := strings.TrimSpace(principal)
	if clean == "" {
		return errors.New("SSH principal cannot be empty")
	}
	if len(clean) > 32 {
		return fmt.Errorf("SSH principal %q exceeds 32 characters", clean)
	}
	switch strings.ToLower(clean) {
	case "root", "wheel", "sudo", "admin":
		return fmt.Errorf("SSH principal %q is privileged and forbidden", clean)
	}
	for i := range len(clean) {
		c := clean[i]
		if i == 0 {
			if (c < 'a' || c > 'z') && c != '_' {
				return fmt.Errorf("invalid SSH principal %q", clean)
			}
			continue
		}
		isValid := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !isValid {
			return fmt.Errorf("invalid SSH principal %q", clean)
		}
	}
	return nil
}

// SignSSHUserCert signs userAuthorizedKey as a short-lived OpenSSH user certificate.
func SignSSHUserCert(caSigner ssh.Signer, userAuthorizedKey string, principals []string, keyID string, hours int, now time.Time) (SignedSSHUserCert, error) {
	if caSigner == nil {
		return SignedSSHUserCert{}, errors.New("SSH CA signer is required")
	}
	userPub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(userAuthorizedKey)))
	if err != nil {
		return SignedSSHUserCert{}, fmt.Errorf("invalid SSH public key: %w", err)
	}
	var cleanPrincipals []string
	for _, p := range principals {
		trimmed := strings.TrimSpace(p)
		if trimmed != "" {
			if err := ValidateSSHPrincipal(trimmed); err != nil {
				return SignedSSHUserCert{}, err
			}
			cleanPrincipals = append(cleanPrincipals, trimmed)
		}
	}
	if len(cleanPrincipals) == 0 {
		return SignedSSHUserCert{}, errors.New("at least one SSH principal is required")
	}
	if hours <= 0 {
		hours = DefaultSSHCertHours
	}
	if hours > MaxSSHCertHours {
		hours = MaxSSHCertHours
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var serBuf [8]byte
	if _, err := rand.Read(serBuf[:]); err != nil {
		return SignedSSHUserCert{}, err
	}
	validAfter := now.Add(-30 * time.Second)
	validBefore := now.Add(time.Duration(hours) * time.Hour)
	cert := &ssh.Certificate{
		Key:             userPub,
		Serial:          binary.BigEndian.Uint64(serBuf[:]),
		CertType:        ssh.UserCert,
		KeyId:           cmp.Or(strings.TrimSpace(keyID), "fleet-user"),
		ValidPrincipals: cleanPrincipals,
		ValidAfter:      uint64(max(validAfter.Unix(), 0)),
		ValidBefore:     uint64(max(validBefore.Unix(), 0)),
		Extensions: map[string]string{
			"permit-pty":              "",
			"permit-port-forwarding":  "",
			"permit-agent-forwarding": "",
			"permit-user-rc":          "",
		},
	}
	if err := cert.SignCert(rand.Reader, caSigner); err != nil {
		return SignedSSHUserCert{}, fmt.Errorf("sign SSH certificate: %w", err)
	}
	return SignedSSHUserCert{
		Certificate: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert))),
		KeyID:       cert.KeyId,
		Principals:  cleanPrincipals,
		ValidAfter:  validAfter.UTC().Format(time.RFC3339),
		ValidBefore: validBefore.UTC().Format(time.RFC3339),
	}, nil
}
