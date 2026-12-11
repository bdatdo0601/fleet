package mcpinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func TestInstallPreservesExistingHandlesEmptyJSONAndUninstalls(t *testing.T) {
	home := t.TempDir()

	// Existing Claude configs (including legacy fleet MCP + custom statusLine)
	_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"fleet":{"command":"old"},"other":{"command":"x"}}}`), 0o644)
	_ = os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(
		`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"existing.sh"}]}]},"statusLine":{"type":"command","command":"node \"/Users/x/.claude/hooks/gsd-statusline.js\""}}`,
	), 0o644)

	// Existing Codex configs (including legacy [mcp_servers.fleet])
	_ = os.MkdirAll(filepath.Join(home, ".codex"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".codex", "hooks.json"), []byte(
		`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"first.sh"}]}]}}`,
	), 0o644)
	_ = os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(
		"[features]\njs_repl = false\n\n"+
			"[hooks.state.\"/Users/x/.codex/hooks.json:session_start:0:0\"]\n"+
			"enabled = true\ntrusted_hash = \"sha256:abc\"\n\n"+
			"[projects.\"/Users/x/repo\"]\ntrust_level = \"trusted\"\n\n"+
			"[mcp_servers.fleet]\ncommand = \"/opt/homebrew/bin/fleet\"\nargs = [\"mcp\", \"serve\", \"--harness\", \"codex\"]\n",
	), 0o644)

	// Antigravity mcp_config.json with legacy fleet MCP + other server, plus stale fleet sidecar and existing config.json
	_ = os.MkdirAll(filepath.Join(home, ".gemini", "config", "sidecars", "fleet"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "config", "mcp_config.json"), []byte(`{"mcpServers":{"fleet":{"command":"old"},"other":{"command":"y"}}}`), 0o644)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "config", "sidecars", "fleet", "sidecar.json"), []byte(`{"command":"old"}`), 0o644)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "config", "config.json"), []byte(
		`{"plugins":{"swarm":{"enabled":true}},"sidecars":{"fleet":{"enabled":true},"swarm/swarm_board":{"projectId":"p1","enabled":true}},"userSettings":{"fastMode":true}}`,
	), 0o644)

	changed, err := Install(InstallOpts{Home: home, BinPath: "/opt/homebrew/bin/fleet"})
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) == 0 {
		t.Fatalf("expected changed files, got none")
	}
	// Idempotent second run
	changed2, err := Install(InstallOpts{Home: home, BinPath: "/opt/homebrew/bin/fleet"})
	if err != nil || len(changed2) != 0 {
		t.Fatalf("expected idempotent second install, got %v, err=%v", changed2, err)
	}
	st := Status(home)
	if !st["claude"] || !st["codex"] || !st["antigravity"] {
		t.Fatalf("unexpected status: %+v", st)
	}
	for _, skillDir := range []string{
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".codex", "skills"),
		filepath.Join(home, ".gemini", "config", "skills"),
	} {
		for _, skillName := range []string{"fleet-agents", "fleet-browser", "fleet-memory"} {
			p := filepath.Join(skillDir, skillName)
			info, err := os.Lstat(p)
			if err != nil {
				t.Fatalf("missing installed skill %s/%s: %v", skillDir, skillName, err)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("expected symlink at %s, got mode %v", p, info.Mode())
			}
			target, err := os.Readlink(p)
			if err != nil || target != filepath.Join(paths.CanonicalSkillsDir(home), skillName) {
				t.Fatalf("unexpected symlink target for %s: %q err=%v", p, target, err)
			}
			if _, err := os.Stat(filepath.Join(p, "SKILL.md")); err != nil {
				t.Fatalf("missing SKILL.md via symlink %s: %v", p, err)
			}
		}
	}

	// Verify Fleet MCP bridge entries were written while preserving other servers.
	clInstallData, _ := loadJSON(filepath.Join(home, ".claude.json"))
	clMCP := subMap(clInstallData, "mcpServers", false)
	clFleet, _ := clMCP["fleet"].(map[string]any)
	if clFleet == nil || clFleet["command"] != "/opt/homebrew/bin/fleet" || clMCP["other"] == nil {
		t.Fatalf("unexpected claude mcpServers after install: %+v", clMCP)
	}
	if clArgs, _ := clFleet["args"].([]any); len(clArgs) != 4 || clArgs[0] != "mcp" || clArgs[1] != "bridge" || clArgs[2] != "--harness" || clArgs[3] != "claude" {
		t.Fatalf("unexpected claude fleet MCP args: %+v", clFleet["args"])
	}
	agyMCPData, _ := loadJSON(filepath.Join(home, ".gemini", "config", "mcp_config.json"))
	agyMCP := subMap(agyMCPData, "mcpServers", false)
	agyFleet, _ := agyMCP["fleet"].(map[string]any)
	if agyFleet == nil || agyFleet["command"] != "/opt/homebrew/bin/fleet" || agyMCP["other"] == nil {
		t.Fatalf("unexpected antigravity mcp_config.json after install: %+v", agyMCP)
	}
	if agyArgs, _ := agyFleet["args"].([]any); len(agyArgs) != 4 || agyArgs[0] != "mcp" || agyArgs[1] != "bridge" || agyArgs[2] != "--harness" || agyArgs[3] != "antigravity" {
		t.Fatalf("unexpected antigravity fleet MCP args: %+v", agyFleet["args"])
	}

	// Verify legacy Antigravity fleet sidecar was removed while preserving other config keys.
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config", "sidecars", "fleet", "sidecar.json")); !os.IsNotExist(err) {
		t.Fatalf("expected stale sidecar.json removed on install, err=%v", err)
	}
	agyCfg, _ := loadJSON(filepath.Join(home, ".gemini", "config", "config.json"))
	agySidecars := subMap(agyCfg, "sidecars", false)
	if agySidecars["swarm/swarm_board"] == nil || agySidecars["fleet"] != nil || subMap(agyCfg, "userSettings", false)["fastMode"] != true {
		t.Fatalf("config.json lost existing keys or retained stale fleet sidecar: %+v", agyCfg)
	}

	// Verify order preservation and crossSessionInbound default
	clSet, _ := loadJSON(filepath.Join(home, ".claude", "settings.json"))
	clHooks := clSet["hooks"].(map[string]any)
	clSS := clHooks["SessionStart"].([]any)
	if clSS[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"] != "existing.sh" {
		t.Fatalf("existing claude hook not preserved at index 0")
	}
	for _, ev := range []string{"SubagentStart", "SubagentStop", "Stop", "StopFailure"} {
		entries, _ := clHooks[ev].([]any)
		if !slices.ContainsFunc(entries, func(g any) bool { return isFleetHookGroup(g, "claude") }) {
			t.Fatalf("expected claude %s hook installed, got %+v", ev, entries)
		}
	}
	clNotifs, _ := clHooks["Notification"].([]any)
	if !slices.ContainsFunc(clNotifs, func(g any) bool {
		m, _ := g.(map[string]any)
		matcher, _ := m["matcher"].(string)
		return isFleetHookGroup(g, "claude") && strings.Contains(matcher, "idle_prompt")
	}) {
		t.Fatalf("expected claude Notification matcher to include idle_prompt, got %+v", clNotifs)
	}
	cxHooksFile, _ := loadJSON(filepath.Join(home, ".codex", "hooks.json"))
	cxHooks := subMap(cxHooksFile, "hooks", false)
	for _, ev := range []string{"SubagentStart", "SubagentStop"} {
		entries, _ := cxHooks[ev].([]any)
		if !slices.ContainsFunc(entries, func(g any) bool { return isFleetHookGroup(g, "codex") }) {
			t.Fatalf("expected codex %s hook installed, got %+v", ev, entries)
		}
	}
	if clSet["crossSessionInbound"] != "accept" {
		t.Fatalf("expected crossSessionInbound=accept default, got %v", clSet["crossSessionInbound"])
	}
	clSL, _ := clSet["statusLine"].(map[string]any)
	if cmd, _ := clSL["command"].(string); !strings.Contains(cmd, shellQuote("/opt/homebrew/bin/fleet")+" statusline claude --wrap ") || !strings.Contains(cmd, "gsd-statusline.js") {
		t.Fatalf("expected wrapped statusLine command, got %+v", clSL)
	}

	cxTOMLBytes, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	cxTOML := string(cxTOMLBytes)
	if !strings.Contains(cxTOML, "hooks = true") || !strings.Contains(cxTOML, "js_repl = false") ||
		!strings.Contains(cxTOML, `trusted_hash = "sha256:abc"`) ||
		!strings.Contains(cxTOML, "[mcp_servers.fleet]") ||
		!strings.Contains(cxTOML, `args = ["mcp", "bridge", "--harness", "codex"]`) {
		t.Fatalf("unexpected codex config.toml:\n%s", cxTOML)
	}

	// Uninstall cleans fleet entries and skills cleanly
	if _, err := Uninstall(home); err != nil {
		t.Fatal(err)
	}
	stAfter := Status(home)
	if stAfter["claude"] || stAfter["codex"] || stAfter["antigravity"] {
		t.Fatalf("expected all uninstalled, got %+v", stAfter)
	}
	for _, skillDir := range []string{
		filepath.Join(home, ".claude", "skills", "fleet-agents"),
		filepath.Join(home, ".codex", "skills", "fleet-memory"),
		filepath.Join(home, ".gemini", "config", "skills", "fleet-slack"),
		filepath.Join(paths.CanonicalSkillsDir(home), "fleet-agents"),
	} {
		if _, err := os.Lstat(skillDir); !os.IsNotExist(err) {
			t.Fatalf("expected skill dir %s removed on uninstall, err=%v", skillDir, err)
		}
	}
	clAfterSet, _ := loadJSON(filepath.Join(home, ".claude", "settings.json"))
	clAfterHooks := subMap(clAfterSet, "hooks", false)
	for _, ev := range []string{"SubagentStart", "SubagentStop"} {
		if clAfterHooks[ev] != nil {
			t.Fatalf("expected claude %s hook removed on uninstall, got %+v", ev, clAfterHooks[ev])
		}
	}
	cxAfterHooksFile, _ := loadJSON(filepath.Join(home, ".codex", "hooks.json"))
	cxAfterHooks := subMap(cxAfterHooksFile, "hooks", false)
	for _, ev := range []string{"SubagentStart", "SubagentStop"} {
		if cxAfterHooks[ev] != nil {
			t.Fatalf("expected codex %s hook removed on uninstall, got %+v", ev, cxAfterHooks[ev])
		}
	}
	clAfterSL, _ := clAfterSet["statusLine"].(map[string]any)
	if clAfterSL["command"] != `node "/Users/x/.claude/hooks/gsd-statusline.js"` {
		t.Fatalf("expected original statusLine command restored on uninstall, got %+v", clAfterSL)
	}
	clData, _ := os.ReadFile(filepath.Join(home, ".claude.json"))
	var clParsed map[string]any
	_ = json.Unmarshal(clData, &clParsed)
	clAfterMCP := clParsed["mcpServers"].(map[string]any)
	if clAfterMCP["fleet"] != nil || clAfterMCP["other"] == nil {
		t.Fatalf("unexpected claude mcpServers after uninstall: %+v", clAfterMCP)
	}
	cxAfterTOML, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if strings.Contains(string(cxAfterTOML), "[mcp_servers.fleet]") || !strings.Contains(string(cxAfterTOML), `trusted_hash = "sha256:abc"`) {
		t.Fatalf("unexpected codex config.toml after uninstall:\n%s", string(cxAfterTOML))
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config", "sidecars", "fleet", "sidecar.json")); !os.IsNotExist(err) {
		t.Fatalf("expected sidecar.json removed on uninstall, err=%v", err)
	}
	agyAfterCfg, _ := loadJSON(filepath.Join(home, ".gemini", "config", "config.json"))
	agyAfterSidecars := subMap(agyAfterCfg, "sidecars", false)
	if agyAfterSidecars["fleet"] != nil || agyAfterSidecars["swarm/swarm_board"] == nil {
		t.Fatalf("unexpected antigravity config.json after uninstall: %+v", agyAfterCfg)
	}

	// Explicit user crossSessionInbound setting is preserved across Install.
	_ = os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"crossSessionInbound":"refuse"}`), 0o644)
	if _, err := Install(InstallOpts{Home: home, BinPath: "/opt/homebrew/bin/fleet"}); err != nil {
		t.Fatal(err)
	}
	clSetRefuse, _ := loadJSON(filepath.Join(home, ".claude", "settings.json"))
	if clSetRefuse["crossSessionInbound"] != "refuse" {
		t.Fatalf("expected explicit crossSessionInbound=refuse preserved, got %v", clSetRefuse["crossSessionInbound"])
	}
}

func TestCodexHooksEnabledAndConfigReadError(t *testing.T) {
	if codexHooksEnabled("# hooks = true\n[features]\n# hooks = true\njs_repl = false\n") {
		t.Fatal("commented hooks = true must not count as enabled")
	}
	if codexHooksEnabled("[other]\nhooks = true\n[features]\njs_repl = false\n") {
		t.Fatal("hooks = true outside [features] must not count as enabled")
	}
	if !codexHooksEnabled("[features]\nhooks = true # enabled\n") {
		t.Fatal("expected hooks = true under [features] with trailing comment to be enabled")
	}

	// Non-ErrNotExist error reading .codex/config.toml must fail rather than overwrite.
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".codex", "config.toml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(InstallOpts{Home: home, BinPath: "/opt/homebrew/bin/fleet"}); err == nil {
		t.Fatal("expected Install to fail when config.toml is unreadable/directory")
	}
}

func TestCodexTOMLArrayTablesAndInlineComments(t *testing.T) {
	raw := strings.Join([]string{
		`[features] # inline comment`,
		`js_repl = false`,
		``,
		`[projects."/Users/x/my#repo"] # path with hash`,
		`trust_level = "trusted"`,
		``,
		`[mcp_servers.fleet] # managed`,
		`command = "/old/fleet"`,
		`args = ["mcp", "serve"]`,
		``,
		`[[mcp_servers.extra]] # array of tables after fleet`,
		`name = "keep-me"`,
		``,
		`[other] # trailing comment on table`,
		`keep = true`,
	}, "\n") + "\n"

	updated := updateCodexTOML(raw, "/opt/homebrew/bin/fleet", false)
	if strings.Count(updated, "[features]") != 1 {
		t.Fatalf("expected exactly one [features] section, got:\n%s", updated)
	}
	if strings.Count(updated, "[mcp_servers.fleet]") != 1 {
		t.Fatalf("expected exactly one [mcp_servers.fleet] section, got:\n%s", updated)
	}
	for _, want := range []string{
		`hooks = true`,
		`js_repl = false`,
		`[projects."/Users/x/my#repo"]`,
		`[[mcp_servers.extra]]`,
		`name = "keep-me"`,
		`[other] # trailing comment on table`,
		`keep = true`,
	} {
		if !strings.Contains(updated, want) {
			t.Fatalf("missing %q after updateCodexTOML:\n%s", want, updated)
		}
	}
	if !codexHooksEnabled(updated) || !hasCodexFleetMCP(updated) {
		t.Fatalf("expected codexHooksEnabled and hasCodexFleetMCP true:\n%s", updated)
	}

	removed := updateCodexTOML(updated, "", true)
	if strings.Contains(removed, "[mcp_servers.fleet]") {
		t.Fatalf("expected [mcp_servers.fleet] stripped:\n%s", removed)
	}
	if !strings.Contains(removed, `[[mcp_servers.extra]]`) || !strings.Contains(removed, `name = "keep-me"`) || !strings.Contains(removed, `keep = true`) {
		t.Fatalf("stripTOMLSection corrupted sections following [mcp_servers.fleet]:\n%s", removed)
	}
}

func TestInstallQuotesBinPathWithSpacesAndApostrophes(t *testing.T) {
	home := t.TempDir()
	binPath := "/Users/Test User/o'hare/fleet"
	quoted := shellQuote(binPath)

	if _, err := Install(InstallOpts{Home: home, BinPath: binPath, ForceAll: true}); err != nil {
		t.Fatal(err)
	}

	// Claude hooks + statusLine quote cmdBin.
	clSet, _ := loadJSON(filepath.Join(home, ".claude", "settings.json"))
	clHooks := subMap(clSet, "hooks", false)
	clSS := clHooks["SessionStart"].([]any)
	clCmd := clSS[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
	if clCmd != quoted+" agent-hook --harness claude" {
		t.Fatalf("expected quoted claude hook command %q, got %q", quoted+" agent-hook --harness claude", clCmd)
	}
	clSL := subMap(clSet, "statusLine", false)
	if clSL["command"] != quoted+statusLineMarker {
		t.Fatalf("expected quoted statusLine command %q, got %v", quoted+statusLineMarker, clSL["command"])
	}

	// Codex hooks quote cmdBin.
	cxHooksFile, _ := loadJSON(filepath.Join(home, ".codex", "hooks.json"))
	cxSS := subMap(cxHooksFile, "hooks", false)["SessionStart"].([]any)
	cxCmd := cxSS[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
	if cxCmd != quoted+" agent-hook --harness codex" {
		t.Fatalf("expected quoted codex hook command %q, got %q", quoted+" agent-hook --harness codex", cxCmd)
	}

	// Antigravity hooks quote cmdBin.
	agyHooks, _ := loadJSON(filepath.Join(home, ".gemini", "config", "hooks.json"))
	agySS := subMap(agyHooks, "fleet", false)["SessionStart"].([]any)
	agyCmd := agySS[0].(map[string]any)["command"].(string)
	if agyCmd != quoted+" agent-hook --harness antigravity" {
		t.Fatalf("expected quoted antigravity hook command %q, got %q", quoted+" agent-hook --harness antigravity", agyCmd)
	}
}
