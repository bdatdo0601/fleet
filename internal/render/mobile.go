package render

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

// MobileLighthouse describes the lighthouse endpoint and optional mesh DNS domain for a Mobile Nebula config.
type MobileLighthouse struct {
	IP         string
	Address    string
	LANAddress string
	DNSDomain  string
}

// MobileConfigInput supplies certificates, keys, and lighthouse metadata for RenderMobileConfig.
type MobileConfigInput struct {
	Name           string
	IP             string
	Group          string
	CA             string
	Cert           string
	Key            string
	Lighthouse     MobileLighthouse
	Blocklist      []string
	APIPort        int
	TLSEnforced    bool
	SSHVNCDisabled bool
}

func validatePEMBlock(label, raw string) (string, error) {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")
	if norm == "" {
		return "", fmt.Errorf("render %s must not be empty", label)
	}
	for _, r := range norm {
		if (r < 0x20 && r != '\n') || r == 0x7f {
			return "", fmt.Errorf("render %s contains invalid control character", label)
		}
	}
	return norm, nil
}

func writeIndentedPEM(b *strings.Builder, field, pem string) {
	b.WriteString("  ")
	b.WriteString(field)
	b.WriteString(": |\n")
	for line := range strings.SplitSeq(pem, "\n") {
		b.WriteString("    ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
}

func validateOptionalPEM(label, raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	return validatePEMBlock(label, raw)
}

func normalizeMobileConfigInput(in MobileConfigInput) (MobileConfigInput, error) {
	var err error
	if in.CA, err = validatePEMBlock("ca", in.CA); err != nil {
		return MobileConfigInput{}, err
	}
	if in.Cert, err = validateOptionalPEM("cert", in.Cert); err != nil {
		return MobileConfigInput{}, err
	}
	if in.Key, err = validateOptionalPEM("key", in.Key); err != nil {
		return MobileConfigInput{}, err
	}

	in.Lighthouse.IP = cmp.Or(strings.TrimSpace(in.Lighthouse.IP), paths.LighthouseIP)
	in.Lighthouse.Address = strings.TrimSpace(in.Lighthouse.Address)
	in.Lighthouse.LANAddress = strings.TrimSpace(in.Lighthouse.LANAddress)
	in.Lighthouse.DNSDomain = strings.TrimSpace(in.Lighthouse.DNSDomain)

	for _, item := range []struct {
		label    string
		val      string
		required bool
	}{
		{"lighthouse_ip", in.Lighthouse.IP, true},
		{"lighthouse_address", in.Lighthouse.Address, true},
		{"lighthouse_lan_address", in.Lighthouse.LANAddress, false},
		{"dns_domain", in.Lighthouse.DNSDomain, false},
	} {
		if item.val == "" && !item.required {
			continue
		}
		if err := validateYAMLSafeValue(item.label, item.val); err != nil {
			return MobileConfigInput{}, err
		}
	}
	for i, fp := range in.Blocklist {
		if err := validateYAMLSafeValue(fmt.Sprintf("blocklist[%d]", i), fp); err != nil {
			return MobileConfigInput{}, err
		}
	}

	in.Group = cmp.Or(strings.TrimSpace(in.Group), "admin")
	if !paths.ValidGroup(in.Group) {
		return MobileConfigInput{}, fmt.Errorf("render mobile group invalid: %q", in.Group)
	}
	if in.APIPort <= 0 {
		in.APIPort = paths.APIPort()
	}
	return in, nil
}

func writeMobileHeader(b *strings.Builder, name, ip string) {
	name = strings.TrimSpace(name)
	ip = strings.TrimSpace(ip)
	switch {
	case name != "" && ip != "":
		fmt.Fprintf(b, "# Mobile Nebula configuration for %s (%s)\n\n", name, ip)
	case name != "":
		fmt.Fprintf(b, "# Mobile Nebula configuration for %s\n\n", name)
	default:
		b.WriteString("# Mobile Nebula configuration template\n\n")
	}
}

// RenderMobileConfig builds a Mobile Nebula YAML configuration.
// When Cert and Key are empty, it produces a keyless template suitable for keep-key-on-phone import.
func RenderMobileConfig(in MobileConfigInput) (string, error) {
	cfg, err := normalizeMobileConfigInput(in)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	writeMobileHeader(&b, cfg.Name, cfg.IP)

	b.WriteString("pki:\n")
	writeIndentedPEM(&b, "ca", cfg.CA)
	if cfg.Cert != "" {
		writeIndentedPEM(&b, "cert", cfg.Cert)
	}
	if cfg.Key != "" {
		writeIndentedPEM(&b, "key", cfg.Key)
	}
	b.WriteString("  disconnect_invalid: true\n")
	b.WriteString(BlocklistYAML(cfg.Blocklist))
	b.WriteString("\n\nstatic_host_map:\n")
	lhIP := cfg.Lighthouse.IP
	lhAddr := cfg.Lighthouse.Address
	lanAddr := cfg.Lighthouse.LANAddress
	fmt.Fprintf(&b, "  %q:\n", lhIP)
	if lanAddr != "" && lanAddr != lhAddr {
		fmt.Fprintf(&b, "    - %q\n", lanAddr)
	}
	fmt.Fprintf(&b, "    - %q\n", lhAddr)

	fmt.Fprintf(&b, `
static_map:
  cadence: 30s

lighthouse:
  am_lighthouse: false
  interval: 60
  hosts:
    - %q

listen:
  host: "::"
  port: 0

punchy:
  punch: true
  respond: true

relay:
  relays:
    - %q
  am_relay: false
  use_relays: %t

tun:
  disabled: false
  drop_local_broadcast: true
  drop_multicast: true
  mtu: 1300

tunnels:
  drop_inactive: true
  inactivity_timeout: 15m

logging:
  level: info
  format: text

firewall:
  outbound_action: drop
  inbound_action: drop
  outbound:
%s
  inbound:
    - port: any
      proto: icmp
      host: any
`, lhIP, lhIP, !cfg.SSHVNCDisabled, OutboundRulesYAML(cfg.Group, cfg.APIPort, cfg.TLSEnforced, cfg.SSHVNCDisabled))

	if cfg.Lighthouse.DNSDomain != "" {
		fmt.Fprintf(&b, "\nmobile_nebula:\n  dns_resolvers:\n    - %q\n  match_domains:\n    - %q\n", lhIP, cfg.Lighthouse.DNSDomain)
	}
	return b.String(), nil
}
