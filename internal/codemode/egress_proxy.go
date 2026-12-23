package codemode

import (
	"net/netip"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

var (
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
	meshPrefix  = netip.MustParsePrefix(paths.MeshCIDR)
)

// IsBlockedEgressAddr reports whether addr is loopback, private, link-local, CGNAT, Nebula mesh, or non-public.
func IsBlockedEgressAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return true
	}
	return cgnatPrefix.Contains(addr) || meshPrefix.Contains(addr)
}

// HostMatchesAllowlist reports whether host matches the allowlist (empty allowlist permits any host).
func HostMatchesAllowlist(host string, allowlist []string) bool {
	cleanHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if cleanHost == "" {
		return false
	}
	if len(allowlist) == 0 {
		return true
	}
	for _, raw := range allowlist {
		pat := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
		if pat == "" {
			continue
		}
		if pat == "*" || pat == cleanHost {
			return true
		}
		if suffix, ok := strings.CutPrefix(pat, "*."); ok && suffix != "" {
			if cleanHost == suffix || strings.HasSuffix(cleanHost, "."+suffix) {
				return true
			}
		}
	}
	return false
}
