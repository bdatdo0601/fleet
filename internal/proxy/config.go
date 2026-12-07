// Package proxy implements the outbound WireGuard UDP forwarder for DDoS-shielded lighthouse ingress.
package proxy

import (
	"cmp"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	DefaultProvider         = "lightsail"
	DefaultStackName        = "fleet-udp-proxy"
	DefaultBundleID         = "nano_3_0"
	DefaultTunnelClientIP   = "10.99.0.2"
	DefaultTunnelServerIP   = "10.99.0.1"
	DefaultTunnelPort       = 443
	DefaultWireGuardPort    = 51820
	DefaultKeepaliveSeconds = 25
	DefaultMTU              = 1420
	DefaultPerIPRateLimit   = 15
	DefaultGlobalRateLimit  = 100
	DefaultMaxMbitPerSec    = 25
	wgKeyBytes              = 32
)

// Config stores the lighthouse outbound WireGuard proxy configuration (~/.fleet/proxy.json).
type Config struct {
	Enabled          bool   `json:"enabled"`
	Provider         string `json:"provider,omitempty"`
	StackName        string `json:"stack_name,omitempty"`
	AWSRegion        string `json:"aws_region,omitempty"`
	AWSProfile       string `json:"aws_profile,omitempty"`
	PublicHost       string `json:"public_host,omitempty"`
	Route53ZoneID    string `json:"route53_zone_id,omitempty"`
	Endpoint         string `json:"endpoint"`
	ServerPublicKey  string `json:"server_public_key"`
	ClientPrivateKey string `json:"client_private_key"`
	ClientPublicKey  string `json:"client_public_key"`
	TunnelClientIP   string `json:"tunnel_client_ip"`
	TunnelServerIP   string `json:"tunnel_server_ip"`
	TunnelPort       int    `json:"tunnel_port"`
	LocalTarget      string `json:"local_target"`
	KeepaliveSeconds int    `json:"keepalive_seconds"`
	MTU              int    `json:"mtu"`
}

// View is a redacted representation of Config safe to return in status JSON without private keys.
type View struct {
	Enabled          bool   `json:"enabled"`
	Provider         string `json:"provider,omitempty"`
	StackName        string `json:"stack_name,omitempty"`
	AWSRegion        string `json:"aws_region,omitempty"`
	AWSProfile       string `json:"aws_profile,omitempty"`
	PublicHost       string `json:"public_host,omitempty"`
	Route53ZoneID    string `json:"route53_zone_id,omitempty"`
	Endpoint         string `json:"endpoint"`
	ServerPublicKey  string `json:"server_public_key"`
	ClientPublicKey  string `json:"client_public_key"`
	HasPrivateKey    bool   `json:"has_private_key"`
	TunnelClientIP   string `json:"tunnel_client_ip"`
	TunnelServerIP   string `json:"tunnel_server_ip"`
	TunnelPort       int    `json:"tunnel_port"`
	LocalTarget      string `json:"local_target"`
	KeepaliveSeconds int    `json:"keepalive_seconds"`
	MTU              int    `json:"mtu"`
}

// Redact returns a View of cfg without ClientPrivateKey.
func (c Config) Redact() View {
	return View{
		Enabled:          c.Enabled,
		Provider:         c.Provider,
		StackName:        c.StackName,
		AWSRegion:        c.AWSRegion,
		AWSProfile:       c.AWSProfile,
		PublicHost:       c.PublicHost,
		Route53ZoneID:    c.Route53ZoneID,
		Endpoint:         c.Endpoint,
		ServerPublicKey:  c.ServerPublicKey,
		ClientPublicKey:  c.ClientPublicKey,
		HasPrivateKey:    strings.TrimSpace(c.ClientPrivateKey) != "",
		TunnelClientIP:   c.TunnelClientIP,
		TunnelServerIP:   c.TunnelServerIP,
		TunnelPort:       c.TunnelPort,
		LocalTarget:      c.LocalTarget,
		KeepaliveSeconds: c.KeepaliveSeconds,
		MTU:              c.MTU,
	}
}

// GenerateKeypair generates a WireGuard X25519 private/public keypair in standard base64 encoding.
func GenerateKeypair() (privB64, pubB64 string, err error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate X25519 key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(priv.Bytes()),
		base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()),
		nil
}

// PublicKeyFromPrivate derives the base64 WireGuard public key from a base64 private key.
func PublicKeyFromPrivate(privB64 string) (string, error) {
	raw, err := decodeBase64Key(privB64)
	if err != nil {
		return "", fmt.Errorf("invalid private key: %w", err)
	}
	priv, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return "", fmt.Errorf("parse X25519 private key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), nil
}

// Base64KeyToHex decodes a base64-encoded 32-byte WireGuard key to lowercase hex for UAPI IPC.
func Base64KeyToHex(b64 string) (string, error) {
	raw, err := decodeBase64Key(b64)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func decodeBase64Key(b64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, err
	}
	if len(raw) != wgKeyBytes {
		return nil, fmt.Errorf("expected %d-byte key, got %d", wgKeyBytes, len(raw))
	}
	return raw, nil
}

// NormalizeConfig fills missing defaults on cfg without mutating valid overrides.
func NormalizeConfig(cfg Config) Config {
	cfg.Provider = cmp.Or(strings.TrimSpace(cfg.Provider), DefaultProvider)
	cfg.StackName = strings.TrimSpace(cfg.StackName)
	cfg.AWSRegion = strings.TrimSpace(cfg.AWSRegion)
	cfg.AWSProfile = strings.TrimSpace(cfg.AWSProfile)
	cfg.PublicHost = strings.TrimRight(strings.ToLower(strings.TrimSpace(cfg.PublicHost)), ".")
	cfg.Route53ZoneID = strings.TrimSpace(cfg.Route53ZoneID)
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	cfg.ServerPublicKey = strings.TrimSpace(cfg.ServerPublicKey)
	cfg.ClientPrivateKey = strings.TrimSpace(cfg.ClientPrivateKey)
	cfg.ClientPublicKey = strings.TrimSpace(cfg.ClientPublicKey)
	cfg.TunnelClientIP = cmp.Or(strings.TrimSpace(cfg.TunnelClientIP), DefaultTunnelClientIP)
	cfg.TunnelServerIP = cmp.Or(strings.TrimSpace(cfg.TunnelServerIP), DefaultTunnelServerIP)
	if cfg.TunnelPort <= 0 {
		cfg.TunnelPort = DefaultTunnelPort
	}
	cfg.LocalTarget = cmp.Or(strings.TrimSpace(cfg.LocalTarget), net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.TunnelPort)))
	if cfg.KeepaliveSeconds <= 0 {
		cfg.KeepaliveSeconds = DefaultKeepaliveSeconds
	}
	if cfg.MTU <= 0 {
		cfg.MTU = DefaultMTU
	}
	return cfg
}

func validateHostPort(raw, field string) error {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(raw))
	if err != nil || strings.TrimSpace(host) == "" {
		return fmt.Errorf("%s must be host:port (%q)", field, raw)
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("%s port %q is out of range 1..65535", field, portStr)
	}
	return nil
}

// ValidateConfig checks that all required fields and cryptographic keys in cfg are valid.
func ValidateConfig(cfg Config) error {
	cfg = NormalizeConfig(cfg)
	if err := validateHostPort(cfg.Endpoint, "endpoint"); err != nil {
		return err
	}
	if _, err := decodeBase64Key(cfg.ServerPublicKey); err != nil {
		return fmt.Errorf("server_public_key: %w", err)
	}
	if _, err := decodeBase64Key(cfg.ClientPrivateKey); err != nil {
		return fmt.Errorf("client_private_key: %w", err)
	}
	if cAddr, err := netip.ParseAddr(cfg.TunnelClientIP); err != nil || !cAddr.Is4() {
		return fmt.Errorf("tunnel_client_ip %q must be an IPv4 address", cfg.TunnelClientIP)
	}
	if sAddr, err := netip.ParseAddr(cfg.TunnelServerIP); err != nil || !sAddr.Is4() {
		return fmt.Errorf("tunnel_server_ip %q must be an IPv4 address", cfg.TunnelServerIP)
	}
	if cfg.TunnelPort < 1 || cfg.TunnelPort > 65535 {
		return fmt.Errorf("tunnel_port %d out of range 1..65535", cfg.TunnelPort)
	}
	if err := validateHostPort(cfg.LocalTarget, "local_target"); err != nil {
		return err
	}
	return nil
}

// LoadConfig reads proxy.json from path, returning (nil, nil) if the file does not exist.
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	norm := NormalizeConfig(cfg)
	return &norm, nil
}

// SaveConfig atomically writes cfg to path with 0600 permissions (creating parent dirs at 0700).
func SaveConfig(path string, cfg Config) error {
	norm := NormalizeConfig(cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = paths.WriteFileAtomic(path, data, 0o600, nil, nil)
	return err
}
