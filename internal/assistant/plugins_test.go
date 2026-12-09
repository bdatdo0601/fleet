package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

func TestNormalizeMCPServerConfigAcceptsStreamableHTTP(t *testing.T) {
	t.Parallel()
	norm := NormalizeMCPServerConfig(MCPServerConfig{
		Name:      "big-boi",
		Transport: "streamable-http",
		URL:       "http://127.0.0.1:7810/mcp",
		Enabled:   true,
	})
	if norm.Transport != "http" {
		t.Fatalf("expected transport http, got %q", norm.Transport)
	}
}

func TestPluginMCPAndSkillAutoDiscovery(t *testing.T) {
	t.Parallel()
	stateRoot := t.TempDir()
	pluginSrc := filepath.Join(t.TempDir(), "big-boi")
	skillSrc := filepath.Join(pluginSrc, "skills", "big-boi")
	if err := os.MkdirAll(filepath.Join(skillSrc, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrc, "SKILL.md"), []byte("---\nname: big-boi\ndescription: Plugin studio skill\nmcp_servers: [big-boi]\n---\nUse mcp__big-boi__* tools.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrc, "references", "guide.md"), []byte("Companion doc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "service": { "upstream": "http://127.0.0.1:7810", "health": "/healthz" },
  "edge": { "subdomain": "bigboi", "exposure": "mesh_only" },
  "mcp": { "url": "http://127.0.0.1:7810/mcp", "transport": "streamable-http", "tags": ["personal"] },
  "skills": ["./skills/big-boi"]
}`
	if err := os.WriteFile(filepath.Join(pluginSrc, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateRoot, pluginSrc); err != nil {
		t.Fatal(err)
	}

	// Second plugin to verify vault skills and explicit MCP config override precedence.
	pluginTwoSrc := filepath.Join(t.TempDir(), "custom-ov")
	skillTwoSrc := filepath.Join(pluginTwoSrc, "skills", "override-skill")
	if err := os.MkdirAll(skillTwoSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillTwoSrc, "SKILL.md"), []byte("---\nname: override-skill\ndescription: plugin fallback\n---\nFallback\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifestTwo := `{
  "name": "custom-ov",
  "version": "1.0.0",
  "mcp": { "url": "http://127.0.0.1:9111/mcp", "transport": "streamable-http" },
  "skills": ["./skills/override-skill"]
}`
	if err := os.WriteFile(filepath.Join(pluginTwoSrc, "manifest.json"), []byte(manifestTwo), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateRoot, pluginTwoSrc); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(stateRoot, "assistant.json")
	cfg := DefaultConfig()
	cfg.MCPServers = []MCPServerConfig{{
		Name:      "custom-ov",
		Transport: "http",
		URL:       "http://127.0.0.1:9999/user-override",
		Enabled:   true,
	}}
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	vaultDir := filepath.Join(stateRoot, "assistant-vault")
	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer func() { _ = eng.Close() }()

	// Vault skill with the same slug overrides plugin skill.
	v, err := eng.Vault()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveSkill("override-skill", "---\nname: override-skill\ndescription: user vault override\n---\nUser vault body\n"); err != nil {
		t.Fatal(err)
	}

	skills, err := v.ListSkills()
	if err != nil {
		t.Fatal(err)
	}
	foundBigBoi := false
	for _, sk := range skills {
		if sk.Name == "big-boi" {
			foundBigBoi = true
			if sk.Description != "Plugin studio skill" {
				t.Fatalf("unexpected big-boi skill description: %q", sk.Description)
			}
		}
		if sk.Name == "override-skill" && sk.Description != "user vault override" {
			t.Fatalf("expected user vault skill to override plugin skill, got %q", sk.Description)
		}
	}
	if !foundBigBoi {
		t.Fatalf("expected big-boi skill in ListSkills: %+v", skills)
	}

	companion, err := v.ReadSkillFile("big-boi", "references/guide.md")
	if err != nil || !strings.Contains(companion, "Companion doc") {
		t.Fatalf("ReadSkillFile failed: %q err=%v", companion, err)
	}

	effective := eng.EffectiveMCPServers()
	byName := make(map[string]MCPServerConfig, len(effective))
	for _, srv := range effective {
		byName[srv.Name] = srv
	}
	bb, ok := byName["big-boi"]
	if !ok || bb.Transport != "http" || bb.URL != "http://127.0.0.1:7810/mcp" || bb.Exposure != ExposurePersonalDevices {
		t.Fatalf("unexpected big-boi MCP server entry: %+v ok=%v", bb, ok)
	}
	ov, ok := byName["custom-ov"]
	if !ok || ov.URL != "http://127.0.0.1:9999/user-override" {
		t.Fatalf("expected explicit user MCP config to override plugin MCP, got %+v ok=%v", ov, ok)
	}
}
