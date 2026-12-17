package core

import (
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/ddns"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

// TLSConfig loads the stored TLS + private mesh DNS configuration, or nil if unconfigured.
func (f *Fleet) TLSConfig() (*tlsdns.Config, error) {
	domain, ok, err := f.Registry.Setting("tls_domain")
	if err != nil || !ok || domain == "" {
		return nil, err
	}
	get := func(key string) (string, error) {
		v, _, gErr := f.Registry.Setting(key)
		return v, gErr
	}
	zoneID, err := get("tls_zone_id")
	if err != nil {
		return nil, err
	}
	profile, err := get("tls_profile")
	if err != nil {
		return nil, err
	}
	email, err := get("tls_email")
	if err != nil {
		return nil, err
	}
	nsRaw, err := get("tls_nameservers")
	if err != nil {
		return nil, err
	}
	pubAStr, err := get("tls_public_a")
	if err != nil {
		return nil, err
	}
	privDNSStr, err := get("tls_private_dns")
	if err != nil {
		return nil, err
	}
	stagingStr, err := get("tls_staging")
	if err != nil {
		return nil, err
	}
	var ns []string
	if nsRaw != "" {
		ns = strings.Split(nsRaw, ",")
	}
	return &tlsdns.Config{
		Domain:      domain,
		ZoneID:      zoneID,
		Profile:     profile,
		Email:       email,
		Nameservers: ns,
		PublicA:     pubAStr != "false",
		PrivateDNS:  privDNSStr != "false",
		Staging:     stagingStr == "true",
	}, nil
}

// SetTLS persists TLS + private mesh DNS settings in fleet.db.
func (f *Fleet) SetTLS(cfg tlsdns.Config) error {
	return f.finishTLSChange(f.Registry.SetSettings(map[string]string{
		"tls_domain":      cfg.Domain,
		"tls_zone_id":     cfg.ZoneID,
		"tls_profile":     cfg.Profile,
		"tls_email":       cfg.Email,
		"tls_nameservers": strings.Join(cfg.Nameservers, ","),
		"tls_public_a":    strconv.FormatBool(cfg.PublicA),
		"tls_private_dns": strconv.FormatBool(cfg.PrivateDNS),
		"tls_staging":     strconv.FormatBool(cfg.Staging),
	}))
}

// ClearTLS disables TLS + private mesh DNS configuration in fleet.db.
func (f *Fleet) ClearTLS() error {
	return f.finishTLSChange(f.Registry.SetSettings(map[string]string{
		"tls_domain":      "",
		"tls_zone_id":     "",
		"tls_profile":     "",
		"tls_email":       "",
		"tls_nameservers": "",
		"tls_public_a":    "",
		"tls_private_dns": "",
		"tls_staging":     "",
	}))
}

// DNSRecords builds the authoritative private mesh DNS snapshot from active devices in fleet.db.
func (f *Fleet) DNSRecords() (tlsdns.DNSSnapshot, error) {
	cfg, err := f.TLSConfig()
	if err != nil {
		return tlsdns.DNSSnapshot{}, err
	}
	if cfg == nil || cfg.Domain == "" || !cfg.PrivateDNS {
		return tlsdns.DNSSnapshot{
			Enabled:      false,
			LighthouseIP: paths.LighthouseIP,
			Records:      map[string]string{},
		}, nil
	}
	devs, err := f.Registry.Devices()
	if err != nil {
		return tlsdns.DNSSnapshot{}, err
	}
	records := map[string]string{
		cfg.Domain:          paths.LighthouseIP,
		"ns1." + cfg.Domain: paths.LighthouseIP,
	}
	for _, d := range devs {
		if !d.Active() || d.Name == "" || d.IP == "" {
			continue
		}
		records[strings.ToLower(d.Name)+"."+cfg.Domain] = d.IP
	}
	if installedPlugins, pErr := plugins.LoadAll(f.Root); pErr == nil {
		for _, p := range installedPlugins {
			if p.Manifest.Edge == nil || p.Manifest.Edge.Subdomain == "" {
				continue
			}
			fqdn := strings.ToLower(p.Manifest.Edge.Subdomain) + "." + cfg.Domain
			if _, exists := records[fqdn]; !exists {
				records[fqdn] = paths.LighthouseIP
			}
		}
	}
	return tlsdns.DNSSnapshot{
		Domain:       cfg.Domain,
		Enabled:      true,
		LighthouseIP: paths.LighthouseIP,
		Records:      records,
	}, nil
}

// DDNSConfig loads the stored Route 53 configuration, or nil if unconfigured.
func (f *Fleet) DDNSConfig() (*ddns.Route53, error) {
	zone, ok, err := f.Registry.Setting("ddns_zone_id")
	if err != nil || !ok || zone == "" {
		return nil, err
	}
	name, _, err := f.Registry.Setting("ddns_name")
	if err != nil {
		return nil, err
	}
	prof, _, err := f.Registry.Setting("ddns_profile")
	if err != nil {
		return nil, err
	}
	nsRaw, _, err := f.Registry.Setting("ddns_nameservers")
	if err != nil {
		return nil, err
	}
	var ns []string
	if nsRaw != "" {
		ns = strings.Split(nsRaw, ",")
	}
	return &ddns.Route53{
		Name:        name,
		ZoneID:      zone,
		Profile:     prof,
		Nameservers: ns,
	}, nil
}

// SetDDNS stores Route 53 DDNS configuration in fleet.db.
func (f *Fleet) SetDDNS(cfg ddns.Route53) error {
	return f.Registry.SetSettings(map[string]string{
		"ddns_name":        cfg.Name,
		"ddns_zone_id":     cfg.ZoneID,
		"ddns_profile":     cfg.Profile,
		"ddns_nameservers": strings.Join(cfg.Nameservers, ","),
	})
}
