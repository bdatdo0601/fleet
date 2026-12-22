package render

import (
	"strings"
	"testing"
)

func TestRenderMobileConfigFull(t *testing.T) {
	cfg, err := RenderMobileConfig(MobileConfigInput{
		Name:  "iphone",
		IP:    "10.213.0.7",
		Group: "admin",
		CA:    "-----BEGIN NEBULA CERTIFICATE-----\nCA_DATA\n-----END NEBULA CERTIFICATE-----\n",
		Cert:  "-----BEGIN NEBULA CERTIFICATE-----\nCERT_DATA\n-----END NEBULA CERTIFICATE-----\n",
		Key:   "-----BEGIN NEBULA X25519 PRIVATE KEY-----\nKEY_DATA\n-----END NEBULA X25519 PRIVATE KEY-----\n",
		Lighthouse: MobileLighthouse{
			IP:         "10.213.0.1",
			Address:    "lh.example.com:443",
			LANAddress: "192.168.1.50:443",
			DNSDomain:  "fleet.example.com",
		},
		Blocklist: []string{"deadbeef"},
		APIPort:   7443,
	})
	if err != nil {
		t.Fatalf("RenderMobileConfig failed: %v", err)
	}
	for _, want := range []string{
		"# Mobile Nebula configuration for iphone (10.213.0.7)",
		"  ca: |\n    -----BEGIN NEBULA CERTIFICATE-----\n    CA_DATA\n    -----END NEBULA CERTIFICATE-----",
		"  cert: |\n    -----BEGIN NEBULA CERTIFICATE-----\n    CERT_DATA\n    -----END NEBULA CERTIFICATE-----",
		"  key: |\n    -----BEGIN NEBULA X25519 PRIVATE KEY-----\n    KEY_DATA\n    -----END NEBULA X25519 PRIVATE KEY-----",
		"  disconnect_invalid: true",
		"  blocklist:\n    - \"deadbeef\"",
		"  \"10.213.0.1\":\n    - \"192.168.1.50:443\"\n    - \"lh.example.com:443\"",
		"  hosts:\n    - \"10.213.0.1\"",
		"  relays:\n    - \"10.213.0.1\"",
		"  drop_local_broadcast: true",
		"  drop_multicast: true",
		"  inactivity_timeout: 15m",
		"    - port: 443\n      proto: tcp\n      group: lighthouse",
		"mobile_nebula:\n  dns_resolvers:\n    - \"10.213.0.1\"\n  match_domains:\n    - \"fleet.example.com\"",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("missing %q in rendered config:\n%s", want, cfg)
		}
	}
}

func TestRenderMobileConfigKeylessAndManaged(t *testing.T) {
	cfg, err := RenderMobileConfig(MobileConfigInput{
		Group: "managed",
		CA:    "-----BEGIN NEBULA CERTIFICATE-----\nCA_DATA\n-----END NEBULA CERTIFICATE-----",
		Lighthouse: MobileLighthouse{
			Address: "lh.example.com:443",
		},
		APIPort: 7443,
	})
	if err != nil {
		t.Fatalf("RenderMobileConfig failed: %v", err)
	}
	if strings.Contains(cfg, "  cert: |") || strings.Contains(cfg, "  key: |") {
		t.Fatalf("keyless template should omit cert and key:\n%s", cfg)
	}
	if strings.Contains(cfg, "mobile_nebula:") {
		t.Fatalf("expected no mobile_nebula section when DNSDomain is empty:\n%s", cfg)
	}
	if !strings.Contains(cfg, "    - port: 7443\n      proto: tcp\n      group: lighthouse") {
		t.Fatalf("expected managed outbound firewall rules:\n%s", cfg)
	}
}

func TestRenderMobileConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		in   MobileConfigInput
	}{
		{
			name: "empty ca",
			in: MobileConfigInput{
				Lighthouse: MobileLighthouse{Address: "lh.example.com:443"},
			},
		},
		{
			name: "control char in key",
			in: MobileConfigInput{
				CA:         "ca",
				Key:        "bad\x00key",
				Lighthouse: MobileLighthouse{Address: "lh.example.com:443"},
			},
		},
		{
			name: "yaml unsafe address",
			in: MobileConfigInput{
				CA:         "ca",
				Lighthouse: MobileLighthouse{Address: "lh.example.com:443\nfoo"},
			},
		},
		{
			name: "invalid group",
			in: MobileConfigInput{
				CA:         "ca",
				Group:      "superadmin",
				Lighthouse: MobileLighthouse{Address: "lh.example.com:443"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := RenderMobileConfig(tc.in); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}
