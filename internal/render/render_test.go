package render

import (
	"regexp"
	"strings"
	"testing"
)

func TestBlocklistEntriesAreQuoted(t *testing.T) {
	got := BlocklistYAML([]string{"0123"})
	if !strings.Contains(got, `- "0123"`) {
		t.Fatalf("expected quoted fingerprint, got %q", got)
	}
	if strings.TrimSpace(BlocklistYAML(nil)) != "blocklist: []" {
		t.Fatalf("unexpected empty blocklist: %q", BlocklistYAML(nil))
	}
}

func TestAllPlaceholdersRendered(t *testing.T) {
	settings := map[string]string{
		"lighthouse_host": "home.example.com",
		"lighthouse_port": "443",
	}
	re := regexp.MustCompile(`@[A-Z_]+@`)
	for _, kind := range []string{"lighthouse", "mac"} {
		out, err := RenderForDevice(kind, "admin", settings, nil, "")
		if err != nil {
			t.Fatalf("render %s: %v", kind, err)
		}
		if re.MatchString(out) {
			t.Fatalf("leftover placeholders in %s:\n%s", kind, out)
		}
		if !strings.Contains(out, "drop_inactive: true") || !strings.Contains(out, "inactivity_timeout: 15m") {
			t.Fatalf("expected 15m inactive tunnel cleanup in %s:\n%s", kind, out)
		}
		if !strings.Contains(out, "drop_local_broadcast: true") || !strings.Contains(out, "drop_multicast: true") {
			t.Fatalf("expected broadcast/multicast drop enabled in %s:\n%s", kind, out)
		}
		if kind == "lighthouse" {
			for _, want := range []string{"port: 443", "port: 53", "proto: udp", "proto: tcp"} {
				if !strings.Contains(out, want) {
					t.Fatalf("expected %q in lighthouse config:\n%s", want, out)
				}
			}
		}
	}
	out, err := RenderForDevice("mac", "admin", settings, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "home.example.com:443") {
		t.Fatalf("expected host:port in mac config")
	}

	lanSettings := map[string]string{
		"lighthouse_host":   "home.example.com",
		"lighthouse_port":   "443",
		"lighthouse_lan_ip": "192.168.1.50",
	}
	lanOut, err := RenderForDevice("mac", "admin", lanSettings, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	lanIdx := strings.Index(lanOut, "192.168.1.50:443")
	hostIdx := strings.Index(lanOut, "home.example.com:443")
	if lanIdx < 0 || hostIdx < 0 || lanIdx > hostIdx {
		t.Fatalf("expected LAN IP before public host in static_host_map:\n%s", lanOut)
	}
}

func TestConfigChangeRequiresRestart(t *testing.T) {
	settings := map[string]string{
		"lighthouse_host": "home.example.com",
		"lighthouse_port": "443",
	}
	base, err := RenderForDevice("mac", "admin", settings, nil, "")
	if err != nil {
		t.Fatal(err)
	}

	// Blocklist-only (pki) change can be SIGHUP-reloaded.
	withBlocklist, err := RenderForDevice("mac", "admin", settings, []string{"deadbeef"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if ConfigChangeRequiresRestart(base, withBlocklist) {
		t.Fatal("expected blocklist change not to require restart")
	}

	// Firewall change can be SIGHUP-reloaded.
	withFirewall := strings.Replace(base, "port: 22 # SSH", "port: 2222 # SSH", 1)
	if ConfigChangeRequiresRestart(base, withFirewall) {
		t.Fatal("expected firewall change not to require restart")
	}

	// Logging level change can be SIGHUP-reloaded.
	withLogging := strings.Replace(base, "level: info", "level: debug", 1)
	if ConfigChangeRequiresRestart(base, withLogging) {
		t.Fatal("expected logging change not to require restart")
	}

	// Empty old config requires restart.
	if !ConfigChangeRequiresRestart("", base) {
		t.Fatal("expected empty oldYAML to require restart")
	}

	// Adding tunnels section requires restart.
	withoutTunnels := strings.Replace(base, "tunnels:\n  drop_inactive: true\n  inactivity_timeout: 15m\n\n", "", 1)
	if !ConfigChangeRequiresRestart(withoutTunnels, base) {
		t.Fatal("expected adding tunnels section to require restart")
	}

	// Non-reloadable section changes require restart.
	for _, tc := range []struct {
		name string
		old  string
		new  string
	}{
		{"relay", "use_relays: true", "use_relays: false"},
		{"punchy", "respond: true", "respond: false"},
		{"lighthouse", "interval: 60", "interval: 30"},
		{"listen", "port: 0", "port: 4242"},
		{"tun", "mtu: 1300", "mtu: 1400"},
	} {
		modified := strings.Replace(base, tc.old, tc.new, 1)
		if modified == base {
			t.Fatalf("test setup %s did not modify base config", tc.name)
		}
		if !ConfigChangeRequiresRestart(base, modified) {
			t.Fatalf("expected %s change to require restart", tc.name)
		}
	}
}

func TestRenderRejectsYAMLInjectionInputs(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings map[string]string
		extra    string
	}{
		{"newline_host", map[string]string{"lighthouse_host": "evil.com\nfirewall:\n  outbound: []", "lighthouse_port": "443"}, ""},
		{"quote_host", map[string]string{"lighthouse_host": `home.example.com": {}`, "lighthouse_port": "443"}, ""},
		{"bad_port", map[string]string{"lighthouse_host": "home.example.com", "lighthouse_port": "443\npki: {}"}, ""},
		{"bad_lan_ip", map[string]string{"lighthouse_host": "home.example.com", "lighthouse_port": "443", "lighthouse_lan_ip": "192.168.1.50 # injected"}, ""},
		{"bad_extra_host", map[string]string{"lighthouse_host": "home.example.com", "lighthouse_port": "443"}, "extra.example.com\nfoo: bar"},
	} {
		if _, err := RenderForDevice("mac", "admin", tc.settings, nil, tc.extra); err == nil {
			t.Fatalf("%s: expected Render to reject YAML injection input", tc.name)
		}
	}
}

func TestRenderDisconnectInvalidAndManagedOutboundScope(t *testing.T) {
	settings := map[string]string{
		"lighthouse_host": "home.example.com",
		"lighthouse_port": "443",
	}
	lh, err := RenderForDevice("lighthouse", "lighthouse", settings, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lh, "disconnect_invalid: true") {
		t.Fatalf("expected disconnect_invalid: true in lighthouse config:\n%s", lh)
	}

	adminCfg, err := RenderForDevice("mac", "admin", settings, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(adminCfg, "disconnect_invalid: true") {
		t.Fatalf("expected disconnect_invalid: true in admin mac config:\n%s", adminCfg)
	}
	if !strings.Contains(adminCfg, "host: any") {
		t.Fatalf("expected unrestricted outbound for admin mac:\n%s", adminCfg)
	}

	managedCfg, err := RenderForDevice("mac", "managed", settings, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(managedCfg, "group: lighthouse") || strings.Contains(managedCfg, "outbound:\n    - port: any\n      proto: any\n      host: any") {
		t.Fatalf("expected managed outbound restricted to lighthouse:\n%s", managedCfg)
	}
	if ConfigChangeRequiresRestart(adminCfg, managedCfg) {
		t.Fatal("expected firewall outbound change to be SIGHUP-reloadable without restart")
	}

	// Hardened mode: ssh_vnc_disabled=true and tls_enforced=true remove 22, 5900, 7443, and relays.
	hardenedSettings := map[string]string{
		"lighthouse_host":  "home.example.com",
		"lighthouse_port":  "443",
		"tls_enforced":     "true",
		"ssh_vnc_disabled": "true",
	}
	lhHard, err := RenderForDevice("lighthouse", "lighthouse", hardenedSettings, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbid := range []string{"port: 22", "port: 5900", "port: 7443", "am_relay: true", "use_relays: true"} {
		if strings.Contains(lhHard, forbid) {
			t.Fatalf("hardened lighthouse config must not contain %q:\n%s", forbid, lhHard)
		}
	}
	if !strings.Contains(lhHard, "port: 5901-5999") {
		t.Fatalf("hardened lighthouse config must allow leased VNC TCP proxy range 5901-5999:\n%s", lhHard)
	}
	wsHard, err := RenderForDevice("mac", "workstation", hardenedSettings, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbid := range []string{"port: 22", "port: 5900", "port: 7443", "use_relays: true", "proto: any"} {
		if strings.Contains(wsHard, forbid) {
			t.Fatalf("hardened workstation config must not contain %q:\n%s", forbid, wsHard)
		}
	}
	if !strings.Contains(wsHard, "port: 5901-5999") {
		t.Fatalf("hardened workstation config must allow leased VNC TCP proxy range 5901-5999 to lighthouse:\n%s", wsHard)
	}
}
