package mcpinstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigureSharedBrowserIdempotentAndPreservesConfigs(t *testing.T) {
	home := t.TempDir()

	// Seed Claude config with unrelated server and old chrome_devtools.
	_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{
  "mcpServers": {
    "linear-server": {"type": "sse", "url": "https://mcp.linear.app/sse"},
    "chrome_devtools": {"command": "npx", "args": ["-y", "chrome-devtools-mcp@latest", "--autoConnect"]}
  },
  "userId": "u1"
}`), 0o600)

	// Seed Codex config with features, comments, and hook trust hashes.
	_ = os.MkdirAll(filepath.Join(home, ".codex"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(
		"# preserve me\n[features]\nhooks = true\n\n"+
			"[hooks.state.\"/Users/x/.codex/hooks.json:session_start:0:0\"]\n"+
			"enabled = true\ntrusted_hash = \"sha256:abc\"\n\n"+
			"[mcp_servers.chrome_devtools]\ncommand = \"npx\"\nargs = [\"-y\", \"chrome-devtools-mcp@latest\", \"--autoConnect\"]\n",
	), 0o600)

	// Seed Antigravity mcp_config.json.
	_ = os.MkdirAll(filepath.Join(home, ".gemini", "config"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "config", "mcp_config.json"), []byte(`{
  "mcpServers": {
    "fleet": {"command": "/opt/homebrew/bin/fleet", "args": ["mcp", "bridge", "--harness", "antigravity"]},
    "packet-prod": {"url": "https://takeoff-mcp.purplefish.com/mcp"}
  }
}`), 0o600)

	// Seed Playwright MCP config.
	_ = os.MkdirAll(filepath.Join(home, ".config", "playwright-mcp"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".config", "playwright-mcp", "config.json"), []byte(`{
  "browser": {
    "browserName": "chromium",
    "isolated": true,
    "launchOptions": {
      "channel": "chrome",
      "headless": false,
      "args": ["--remote-debugging-port=9222"]
    }
  },
  "server": {"host": "127.0.0.1", "port": 8932},
  "outputDir": "/tmp/pw-out"
}`), 0o600)

	changed, err := ConfigureSharedBrowser(BrowserSetupOpts{Home: home, Port: 9222})
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 4 {
		t.Fatalf("expected 4 updated files, got %d: %v", len(changed), changed)
	}

	// Idempotent second call.
	changed2, err := ConfigureSharedBrowser(BrowserSetupOpts{Home: home, Port: 9222})
	if err != nil {
		t.Fatal(err)
	}
	if len(changed2) != 0 {
		t.Fatalf("expected idempotent second ConfigureSharedBrowser call, got %v", changed2)
	}

	// Verify Playwright MCP config.
	pwData, err := loadJSON(filepath.Join(home, ".config", "playwright-mcp", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	pwBrowser := subMap(pwData, "browser", false)
	if pwBrowser["cdpEndpoint"] != "http://127.0.0.1:9222" {
		t.Fatalf("unexpected cdpEndpoint: %+v", pwBrowser)
	}
	if _, hasLaunch := pwBrowser["launchOptions"]; hasLaunch {
		t.Fatalf("expected launchOptions removed from playwright config, got %+v", pwBrowser)
	}
	if pwData["outputDir"] != "/tmp/pw-out" {
		t.Fatalf("lost outputDir in playwright config: %+v", pwData)
	}

	// Verify Claude config.
	clData, _ := loadJSON(filepath.Join(home, ".claude.json"))
	if clData["userId"] != "u1" {
		t.Fatalf("lost userId in .claude.json")
	}
	clMCP := subMap(clData, "mcpServers", false)
	if clMCP["linear-server"] == nil {
		t.Fatalf("lost linear-server in .claude.json")
	}
	if pwMCP, _ := clMCP["playwright"].(map[string]any); pwMCP == nil || pwMCP["url"] != "http://127.0.0.1:8932/mcp" {
		t.Fatalf("unexpected claude playwright config: %+v", clMCP["playwright"])
	}
	if cdMCP, _ := clMCP["chrome_devtools"].(map[string]any); cdMCP == nil || !strings.Contains(strings.Join(toStringSlice(cdMCP["args"]), " "), chromeDevToolsMCPPackage+" --browserUrl http://127.0.0.1:9222") {
		t.Fatalf("unexpected claude chrome_devtools config: %+v", clMCP["chrome_devtools"])
	}

	// Verify Antigravity config.
	agyData, _ := loadJSON(filepath.Join(home, ".gemini", "config", "mcp_config.json"))
	agyMCP := subMap(agyData, "mcpServers", false)
	if agyMCP["fleet"] == nil || agyMCP["packet-prod"] == nil {
		t.Fatalf("lost existing servers in antigravity mcp_config.json: %+v", agyMCP)
	}
	if agyMCP["chrome_devtools"] == nil || agyMCP["playwright"] == nil {
		t.Fatalf("missing browser servers in antigravity mcp_config.json: %+v", agyMCP)
	}
	if agyCD, _ := agyMCP["chrome_devtools"].(map[string]any); !strings.Contains(strings.Join(toStringSlice(agyCD["args"]), " "), chromeDevToolsMCPPackage) {
		t.Fatalf("expected pinned %s in antigravity config: %+v", chromeDevToolsMCPPackage, agyCD)
	}

	// Verify Codex config preserves comments and trust hash.
	codexRaw, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	codexTxt := string(codexRaw)
	for _, want := range []string{
		"# preserve me",
		`trusted_hash = "sha256:abc"`,
		`[mcp_servers.chrome_devtools]`,
		`args = ["-y", "` + chromeDevToolsMCPPackage + `", "--browserUrl", "http://127.0.0.1:9222"]`,
		`[mcp_servers.playwright]`,
		`url = "http://127.0.0.1:8932/mcp"`,
	} {
		if !strings.Contains(codexTxt, want) {
			t.Fatalf("missing %q in codex config.toml:\n%s", want, codexTxt)
		}
	}
	if strings.Contains(codexTxt, "chrome-devtools-mcp@latest") {
		t.Fatalf("codex config.toml must not use @latest:\n%s", codexTxt)
	}
}

func TestInstallSyncsSharedBrowserOnlyWhenEnabled(t *testing.T) {
	home := t.TempDir()
	_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{}}`), 0o600)

	if _, err := Install(InstallOpts{Home: home, BinPath: "/opt/homebrew/bin/fleet"}); err != nil {
		t.Fatal(err)
	}
	cl1, _ := loadJSON(filepath.Join(home, ".claude.json"))
	if subMap(cl1, "mcpServers", false)["chrome_devtools"] != nil {
		t.Fatalf("Install should not add chrome_devtools when browser.json is absent")
	}

	stateDir := filepath.Join(home, ".local", "state", "fleet-node")
	_ = os.MkdirAll(stateDir, 0o755)
	_ = os.WriteFile(filepath.Join(stateDir, "browser.json"), []byte(`{"enabled":true,"port":9224}`), 0o600)

	if _, err := Install(InstallOpts{Home: home, BinPath: "/opt/homebrew/bin/fleet"}); err != nil {
		t.Fatal(err)
	}
	cl2, _ := loadJSON(filepath.Join(home, ".claude.json"))
	cd, _ := subMap(cl2, "mcpServers", false)["chrome_devtools"].(map[string]any)
	if cd == nil || !strings.Contains(strings.Join(toStringSlice(cd["args"]), " "), "http://127.0.0.1:9224") {
		t.Fatalf("expected Install to sync chrome_devtools when browser.json enabled, got %+v", cd)
	}
}

func toStringSlice(raw any) []string {
	arr, _ := raw.([]any)
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
