package nebulanet

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/slackhq/nebula"
	"github.com/slackhq/nebula/config"
	"github.com/slackhq/nebula/overlay"
)

const buildVersion = "nebulanet-v1.12.0"

// Tunnel hosts an embedded userspace Nebula node backed by gVisor netstack.
type Tunnel struct {
	ctrl    *nebula.Control
	dev     *netstackDevice
	localIP netip.Addr

	closeOnce sync.Once
	closeErr  error
}

// Start parses a Nebula YAML config string, starts the encrypted overlay in userspace,
// and returns a Tunnel whose DialContext routes traffic over the Nebula mesh.
func Start(configYAML string) (*Tunnel, error) {
	if configYAML == "" {
		return nil, errors.New("nebula config YAML is required")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	cfg := config.NewC(logger)
	if err := cfg.LoadString(configYAML); err != nil {
		return nil, fmt.Errorf("load nebula config: %w", err)
	}

	var dev *netstackDevice
	factory := func(c *config.C, _ *slog.Logger, vpnNetworks []netip.Prefix, _ int) (overlay.Device, error) {
		mtu := c.GetInt("tun.mtu", 1300)
		dnsServers := parseDNSServers(c.GetStringSlice("lighthouse.hosts", nil))
		d, err := newNetstackDevice(vpnNetworks, dnsServers, mtu)
		if err != nil {
			return nil, err
		}
		dev = d
		return d, nil
	}

	ctrl, err := nebula.Main(cfg, false, buildVersion, logger, factory)
	if err != nil {
		if dev != nil {
			_ = dev.Close()
		}
		return nil, fmt.Errorf("init nebula: %w", err)
	}
	if err := ctrl.Start(); err != nil {
		ctrl.Stop()
		_ = ctrl.Wait()
		if dev != nil {
			_ = dev.Close()
		}
		return nil, fmt.Errorf("start nebula: %w", err)
	}
	if dev == nil {
		ctrl.Stop()
		_ = ctrl.Wait()
		return nil, errors.New("nebula started without initializing netstack device")
	}

	return &Tunnel{
		ctrl:    ctrl,
		dev:     dev,
		localIP: dev.localIP,
	}, nil
}

// DialContext opens a TCP or UDP connection inside the Nebula overlay via netstack.
func (t *Tunnel) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if t == nil || t.dev == nil {
		return nil, errors.New("tunnel is closed")
	}
	return t.dev.Net().DialContext(ctx, network, addr)
}

// ListenTCPAddrPort listens on an overlay address inside netstack (primarily for testing).
func (t *Tunnel) ListenTCPAddrPort(addr netip.AddrPort) (net.Listener, error) {
	if t == nil || t.dev == nil {
		return nil, errors.New("tunnel is closed")
	}
	return t.dev.Net().ListenTCPAddrPort(addr)
}

func parseDNSServers(hosts []string) []netip.Addr {
	seen := make(map[netip.Addr]struct{}, len(hosts))
	var out []netip.Addr
	for _, raw := range hosts {
		addr, err := netip.ParseAddr(raw)
		if err != nil || !addr.IsValid() {
			continue
		}
		if _, ok := seen[addr]; ok {
			continue
		}
		seen[addr] = struct{}{}
		out = append(out, addr)
	}
	return out
}

// HTTPClient returns an *http.Client routed through the Nebula netstack tunnel.
// When tlsCAPEM is non-empty, it configures TLS RootCAs to trust that PEM bundle.
func (t *Tunnel) HTTPClient(tlsCAPEM string, timeout time.Duration) (*http.Client, error) {
	if t == nil || t.dev == nil {
		return nil, errors.New("tunnel is closed")
	}
	tr := &http.Transport{
		DialContext:           t.DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          4,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if tlsCAPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(tlsCAPEM)) {
			return nil, errors.New("invalid TLS CA PEM")
		}
		tr.TLSClientConfig = &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}, nil
}

// LocalIP returns the node's Nebula overlay IP address.
func (t *Tunnel) LocalIP() string {
	if t == nil || !t.localIP.IsValid() {
		return ""
	}
	return t.localIP.String()
}

// Close stops Nebula and tears down the userspace netstack device.
func (t *Tunnel) Close() error {
	if t == nil {
		return nil
	}
	t.closeOnce.Do(func() {
		if t.ctrl != nil {
			t.ctrl.Stop()
			_ = t.ctrl.Wait()
		}
		if t.dev != nil {
			t.closeErr = t.dev.Close()
		}
	})
	return t.closeErr
}
