// Package render formats Nebula configuration files from embedded templates and registry settings.
package render

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/templates"
)

var templateForKind = map[string]string{
	"lighthouse": "lighthouse.yml.tmpl",
	"mac":        "node.yml.tmpl",
}

var placeholderRE = regexp.MustCompile(`@[A-Z_]+@`)

// BlocklistYAML formats revoked certificate fingerprints as a quoted YAML list.
func BlocklistYAML(fingerprints []string) string {
	if len(fingerprints) == 0 {
		return "  blocklist: []"
	}
	var b strings.Builder
	b.WriteString("  blocklist:")
	for _, fp := range fingerprints {
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "", "\n", "").Replace(fp)
		// Quoted: an all-digit fingerprint would otherwise parse as a YAML integer.
		b.WriteString("\n    - \"")
		b.WriteString(escaped)
		b.WriteByte('"')
	}
	return b.String()
}

func validateYAMLSafeValue(label, val string) error {
	if strings.TrimSpace(val) == "" {
		return fmt.Errorf("render %s must not be empty", label)
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("render %s contains invalid control character", label)
		}
	}
	if strings.ContainsAny(val, "\"'\\`#$&*{[]}|<>") || strings.Contains(val, ": ") {
		return fmt.Errorf("render %s contains disallowed YAML characters", label)
	}
	return nil
}

func settingTrue(settings map[string]string, key string) bool {
	return strings.EqualFold(strings.TrimSpace(settings[key]), "true")
}

// OutboundRulesYAML formats default-deny Nebula outbound firewall rules scoped to the device group.
// Every non-lighthouse group gets lighthouse-only access (443, 53, icmp, plus apiPort before TLS is enforced).
// During rolling switchover (sshVNCDisabled == false), admin and workstation may also reach TCP 22/5900.
func OutboundRulesYAML(group string, apiPort int, opts ...bool) string {
	var tlsEnforced, sshVNCDisabled bool
	if len(opts) > 0 {
		tlsEnforced = opts[0]
	}
	if len(opts) > 1 {
		sshVNCDisabled = opts[1]
	}
	g := strings.ToLower(strings.TrimSpace(group))
	var b strings.Builder
	b.WriteString(`    - port: 443
      proto: tcp
      group: lighthouse`)
	if !tlsEnforced && apiPort > 0 {
		fmt.Fprintf(&b, `
    - port: %d
      proto: tcp
      group: lighthouse`, apiPort)
	}
	b.WriteString(`
    - port: 53
      proto: udp
      group: lighthouse
    - port: 53
      proto: tcp
      group: lighthouse
    - port: any
      proto: icmp
      group: lighthouse`)
	if g == "admin" || g == "workstation" || g == "mobile-admin" {
		b.WriteString(`
    - port: 5901-5999
      proto: tcp
      group: lighthouse`)
	}
	if !sshVNCDisabled && (g == "admin" || g == "workstation" || g == "mobile-admin") {
		b.WriteString(`
    - port: 22
      proto: tcp
      host: any
    - port: 5900
      proto: tcp
      host: any`)
	}
	return b.String()
}

// LighthouseOutboundRulesYAML formats outbound firewall rules for the lighthouse.
func LighthouseOutboundRulesYAML(sshVNCDisabled bool) string {
	if sshVNCDisabled {
		return `    - port: any
      proto: icmp
      host: any`
	}
	return `    - port: any
      proto: icmp
      host: any
    - port: 22
      proto: tcp
      host: any
    - port: 5900
      proto: tcp
      host: any`
}

// InboundRulesYAML formats Nebula inbound firewall rules for kind ("lighthouse" or "mac").
func InboundRulesYAML(kind string, apiPort int, tlsEnforced, sshVNCDisabled bool) string {
	var b strings.Builder
	b.WriteString(`    - proto: icmp
      host: any`)
	if !sshVNCDisabled {
		b.WriteString(`
    - port: 22 # SSH (switchover safety; removed when ssh_vnc_disabled=true)
      proto: tcp
      group: admin
    - port: 22 # SSH (switchover safety; removed when ssh_vnc_disabled=true)
      proto: tcp
      group: workstation
    - port: 5900 # Screen Sharing (switchover safety; removed when ssh_vnc_disabled=true)
      proto: tcp
      group: admin
    - port: 5900 # Screen Sharing (switchover safety; removed when ssh_vnc_disabled=true)
      proto: tcp
      group: workstation`)
	}
	if kind == "lighthouse" {
		if !tlsEnforced && apiPort > 0 {
			fmt.Fprintf(&b, `
    - port: %d # fleet API (removed once tls_enforced=true)
      proto: tcp
      host: any`, apiPort)
		}
		b.WriteString(`
    - port: 443 # fleet HTTPS edge proxy (mesh-only TCP; router only forwards UDP 443)
      proto: tcp
      host: any
    - port: 53 # fleet private mesh DNS
      proto: udp
      host: any
    - port: 53 # fleet private mesh DNS over TCP
      proto: tcp
      host: any
    - port: 5901-5999 # leased VNC TCP proxy (caller-IP bound; only listens while Passkey lease active)
      proto: tcp
      group: admin
    - port: 5901-5999
      proto: tcp
      group: workstation
    - port: 5901-5999
      proto: tcp
      group: mobile-admin`)
	}
	return b.String()
}

// RenderForDevice builds a Nebula config for kind ("lighthouse" or "mac") and device group.
func RenderForDevice(kind, group string, settings map[string]string, blocklist []string, pkiDir string) (string, error) {
	tmpl, ok := templateForKind[kind]
	if !ok {
		return "", fmt.Errorf("no Nebula config for kind %q", kind)
	}
	raw, err := templates.FS.ReadFile(tmpl)
	if err != nil {
		return "", fmt.Errorf("read template %s: %w", tmpl, err)
	}
	if pkiDir == "" {
		pkiDir = paths.NebulaEtc()
	}
	lhHost := strings.TrimSpace(settings["lighthouse_host"])
	lhPort := strings.TrimSpace(settings["lighthouse_port"])
	lanIP := strings.TrimSpace(settings["lighthouse_lan_ip"])
	if lanIP == "" {
		lanIP = lhHost
	}
	if err := validateYAMLSafeValue("pki_dir", pkiDir); err != nil {
		return "", err
	}
	if strings.ContainsAny(pkiDir, " \t") {
		return "", fmt.Errorf("render pki_dir contains whitespace")
	}
	if kind == "mac" || lhHost != "" {
		if err := validateYAMLSafeValue("lighthouse_host", lhHost); err != nil {
			return "", err
		}
	}
	if err := validateYAMLSafeValue("lighthouse_port", lhPort); err != nil {
		return "", err
	}
	portNum, pErr := strconv.Atoi(lhPort)
	if pErr != nil || portNum < 1 || portNum > 65535 {
		return "", fmt.Errorf("render lighthouse_port invalid: %q", lhPort)
	}
	if kind == "mac" || lanIP != "" {
		if err := validateYAMLSafeValue("lighthouse_lan_ip", lanIP); err != nil {
			return "", err
		}
	}
	for i, fp := range blocklist {
		if err := validateYAMLSafeValue(fmt.Sprintf("blocklist[%d]", i), fp); err != nil {
			return "", err
		}
	}
	apiPort := paths.APIPort()
	tlsEnforced := settingTrue(settings, "tls_enforced")
	sshVNCDisabled := settingTrue(settings, "ssh_vnc_disabled")
	relayFlag := "true"
	if sshVNCDisabled {
		relayFlag = "false"
	}
	replacements := []string{
		"@NEBULA_ETC@", pkiDir,
		"@LIGHTHOUSE_IP@", paths.LighthouseIP,
		"@LIGHTHOUSE_HOST@", lhHost,
		"@LIGHTHOUSE_PORT@", lhPort,
		"@LIGHTHOUSE_LAN_IP@", lanIP,
		"@API_PORT@", strconv.Itoa(apiPort),
		"@BLOCKLIST@", BlocklistYAML(blocklist),
		"@OUTBOUND_RULES@", OutboundRulesYAML(group, apiPort, tlsEnforced, sshVNCDisabled),
		"@LIGHTHOUSE_OUTBOUND@", LighthouseOutboundRulesYAML(sshVNCDisabled),
		"@INBOUND_RULES@", InboundRulesYAML(kind, apiPort, tlsEnforced, sshVNCDisabled),
		"@RELAY_AM@", relayFlag,
		"@RELAY_USE@", relayFlag,
	}
	text := strings.NewReplacer(replacements...).Replace(string(raw))
	if leftovers := placeholderRE.FindAllString(text, -1); len(leftovers) > 0 {
		return "", fmt.Errorf("unrendered placeholders in %s: %v", tmpl, leftovers)
	}
	return text, nil
}

var reloadableSections = map[string]bool{
	"pki":      true,
	"firewall": true,
	"logging":  true,
}

func splitTopLevelYAML(src string) (map[string]string, bool) {
	sections := make(map[string]string)
	var curKey string
	var curLines []string
	flush := func() {
		if curKey != "" {
			sections[curKey] = strings.Join(curLines, "\n")
		}
	}
	norm := strings.ReplaceAll(src, "\r\n", "\n")
	for line := range strings.SplitSeq(norm, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			key, _, ok := strings.Cut(trimmed, ":")
			key = strings.TrimSpace(key)
			if !ok || key == "" {
				return nil, false
			}
			flush()
			curKey = key
			curLines = []string{strings.TrimRight(line, " \t")}
			continue
		}
		if curKey == "" {
			return nil, false
		}
		curLines = append(curLines, strings.TrimRight(line, " \t"))
	}
	flush()
	if len(sections) == 0 {
		return nil, false
	}
	return sections, true
}

// ConfigChangeRequiresRestart reports whether changing from oldYAML to newYAML
// modifies anything outside Nebula's SIGHUP-reloadable sections (pki, firewall, logging).
func ConfigChangeRequiresRestart(oldYAML, newYAML string) bool {
	if strings.TrimSpace(oldYAML) == "" {
		return true
	}
	oldSec, okOld := splitTopLevelYAML(oldYAML)
	newSec, okNew := splitTopLevelYAML(newYAML)
	if !okOld || !okNew {
		return true
	}
	for k, v := range oldSec {
		if reloadableSections[k] {
			continue
		}
		if nv, exists := newSec[k]; !exists || nv != v {
			return true
		}
	}
	for k := range newSec {
		if reloadableSections[k] {
			continue
		}
		if _, exists := oldSec[k]; !exists {
			return true
		}
	}
	return false
}
