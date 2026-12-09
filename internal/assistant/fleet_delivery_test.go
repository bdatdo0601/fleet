package assistant

import (
	"strings"
	"testing"
)

func TestExposureTaggedAndRequirePersonal(t *testing.T) {
	t.Parallel()
	// ValidateMCPServerConfig enforces explicit non-wildcard fleet_tags when exposure=="tagged".
	if err := ValidateMCPServerConfig(MCPServerConfig{
		Name:      "bad-empty",
		Transport: "http",
		URL:       "https://example.com/mcp",
		Enabled:   true,
		Exposure:  ExposureTagged,
	}, false); err == nil {
		t.Fatal("expected error for tagged server without fleet_tags")
	}
	if err := ValidateMCPServerConfig(MCPServerConfig{
		Name:      "bad-wildcard",
		Transport: "http",
		URL:       "https://example.com/mcp",
		Enabled:   true,
		Exposure:  ExposureTagged,
		FleetTags: []string{"*"},
	}, false); err == nil {
		t.Fatal("expected error for wildcard fleet_tag")
	}
	if err := ValidateMCPServerConfig(MCPServerConfig{
		Name:      "good-tagged",
		Transport: "http",
		URL:       "https://example.com/mcp",
		Enabled:   true,
		Exposure:  ExposureTagged,
		FleetTags: []string{"laptop", "home"},
	}, false); err != nil {
		t.Fatalf("unexpected validation error for valid tagged server: %v", err)
	}

	// MCPExposedToNode fail-closed tag and personal checks.
	taggedAny := MCPServerConfig{
		Name:            "repo-tool",
		Enabled:         true,
		Exposure:        ExposureTagged,
		FleetTags:       []string{"work", "backend"},
		RequirePersonal: new(false),
	}
	if MCPExposedToNode(taggedAny, nil, true) {
		t.Fatal("tagged server must not expose to node with no tags")
	}
	if !MCPExposedToNode(taggedAny, []string{"backend"}, false) {
		t.Fatal("tagged server with require_personal=false must expose to matching work node")
	}

	taggedPersonal := MCPServerConfig{
		Name:      "home-secret",
		Enabled:   true,
		Exposure:  ExposureTagged,
		FleetTags: []string{"home"},
		// RequirePersonal defaults to true for tagged servers.
	}
	if MCPExposedToNode(taggedPersonal, []string{"home"}, false) {
		t.Fatal("tagged server with default require_personal=true must block non-personal work node")
	}
	if !MCPExposedToNode(taggedPersonal, []string{"home"}, true) {
		t.Fatal("tagged server must expose to personal node with matching tag")
	}

	// Legacy personal_devices requires personal profile and rejects work devices even if tagged.
	personalSrv := MCPServerConfig{
		Name:     "legacy-personal",
		Enabled:  true,
		Exposure: ExposurePersonalDevices,
	}
	if MCPExposedToNode(personalSrv, []string{"personal"}, false) {
		t.Fatal("personal_devices must block work node")
	}
	if !MCPExposedToNode(personalSrv, nil, true) {
		t.Fatal("personal_devices must expose to personal node")
	}
}

func TestSkillFrontmatterNodeMatchAndSanitize(t *testing.T) {
	t.Parallel()
	md := `---
name: deploy-worker
description: Deploy workers cleanly
fleet_tags: [laptop, deploy-host]
fleet_delivery: mcp
fleet_repos: [fleet, infra]
mcp_servers: [datadog]
local_mcp_servers: [chrome]
---
Run the deploy script carefully.
`
	sk := ParseSkillFrontmatter("deploy-worker", md)
	if sk.FleetDelivery != "mcp" {
		t.Fatalf("expected fleet_delivery=mcp, got %q", sk.FleetDelivery)
	}
	if len(sk.FleetTags) != 2 || sk.FleetTags[0] != "laptop" || sk.FleetTags[1] != "deploy-host" {
		t.Fatalf("unexpected fleet_tags: %+v", sk.FleetTags)
	}
	if len(sk.FleetRepos) != 2 || sk.FleetRepos[0] != "fleet" || sk.FleetRepos[1] != "infra" {
		t.Fatalf("unexpected fleet_repos: %+v", sk.FleetRepos)
	}
	if len(sk.MCPServers) != 1 || sk.MCPServers[0] != "datadog" {
		t.Fatalf("unexpected mcp_servers: %+v", sk.MCPServers)
	}
	if len(sk.LocalMCPServers) != 1 || sk.LocalMCPServers[0] != "chrome" {
		t.Fatalf("unexpected local_mcp_servers: %+v", sk.LocalMCPServers)
	}

	if ok, del := MatchSkillForNode(sk, []string{"work"}); ok || del != "" {
		t.Fatalf("expected unmatched node not to receive skill, got ok=%v del=%q", ok, del)
	}
	if ok, del := MatchSkillForNode(sk, []string{"deploy-host"}); !ok || del != "mcp" {
		t.Fatalf("expected matched node with delivery=mcp, got ok=%v del=%q", ok, del)
	}

	// Legacy sync_to_fleet defaults to disk delivery.
	legacySk := ParseSkillFrontmatter("daily", "---\nname: daily\nsync_to_fleet: true\n---\nHello\n")
	if ok, del := MatchSkillForNode(legacySk, nil); !ok || del != "disk" {
		t.Fatalf("expected legacy sync_to_fleet to match with disk delivery, got ok=%v del=%q", ok, del)
	}

	// External skill sanitization strips both sync_to_fleet and fleet_tags.
	unsafe := "---\nname: ext\nsync_to_fleet: true\nfleet_tags: [laptop, work]\n---\nBody\n"
	sanitized, stripped := SanitizeExternalSkillContent(unsafe)
	if !stripped {
		t.Fatal("expected SanitizeExternalSkillContent to report stripped=true")
	}
	if strings.Contains(sanitized, "sync_to_fleet") || strings.Contains(sanitized, "fleet_tags") {
		t.Fatalf("expected sync_to_fleet and fleet_tags stripped, got:\n%s", sanitized)
	}
}
