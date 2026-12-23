package assistant

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

func TestBuildLocalPluginSnapshotAndVaultExtraSkills(t *testing.T) {
	t.Parallel()
	stateRoot := t.TempDir()
	pluginSrc := filepath.Join(t.TempDir(), "big-boi")
	skillSrc := filepath.Join(pluginSrc, "skills", "big-boi")
	if err := os.MkdirAll(filepath.Join(skillSrc, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrc, "SKILL.md"), []byte("---\nname: big-boi\ndescription: Snapshot skill\nmcp_servers: [big-boi]\n---\nUse mcp__big-boi__bigboi_search.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrc, "references", "guide.md"), []byte("Guide body\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "secrets": { "vault": "FleetAgent", "item": "plugin-big-boi", "fields": [{"env":"SECRET_KEY","field":"secret_key","required":true}] },
  "aws": { "region": "us-east-1", "stack_name": "BigBoiStack" },
  "mcp": { "url": "http://127.0.0.1:7810/mcp", "transport": "streamable-http", "tags": ["personal"] },
  "skills": ["./skills/big-boi"]
}`
	if err := os.WriteFile(filepath.Join(pluginSrc, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateRoot, pluginSrc); err != nil {
		t.Fatal(err)
	}
	// Create a symlink inside the installed skill dir after install to verify BuildLocalPluginSnapshot excludes it.
	secretTarget := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secretTarget, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(secretTarget, filepath.Join(stateRoot, "plugins", "big-boi", "skills", "big-boi", "references", "leak.md"))

	snap, err := BuildLocalPluginSnapshot(stateRoot)
	if err != nil {
		t.Fatalf("BuildLocalPluginSnapshot failed: %v", err)
	}
	if len(snap.Plugins) != 1 || snap.Plugins[0].Name != "big-boi" {
		t.Fatalf("unexpected plugins in snapshot: %+v", snap.Plugins)
	}
	if snap.Plugins[0].Secrets != nil || snap.Plugins[0].AWS != nil {
		t.Fatalf("expected Secrets and AWS stripped from snapshot manifest, got Secrets=%+v AWS=%+v", snap.Plugins[0].Secrets, snap.Plugins[0].AWS)
	}
	if len(snap.Skills) != 1 || snap.Skills[0].Slug != "big-boi" {
		t.Fatalf("unexpected skills in snapshot: %+v", snap.Skills)
	}
	if _, leaked := snap.Skills[0].Files["references/leak.md"]; leaked {
		t.Fatalf("expected symlinked file excluded from snapshot")
	}
	if snap.Skills[0].Files["references/guide.md"] != "Guide body\n" {
		t.Fatalf("unexpected companion file content: %+v", snap.Skills[0].Files)
	}

	// Vault ExtraSkills supports ListSkills, GetSkill, ReadSkillFile, and user vault override precedence.
	v, err := OpenVault(filepath.Join(t.TempDir(), "vault"))
	if err != nil {
		t.Fatal(err)
	}
	v.ExtraSkills = append(v.ExtraSkills, snap.Skills...)
	sk, err := v.GetSkill("big-boi")
	if err != nil || sk.Description != "Snapshot skill" || len(sk.Files) != 1 || sk.Files[0] != "references/guide.md" {
		t.Fatalf("GetSkill on ExtraSkills failed: sk=%+v err=%v", sk, err)
	}
	if txt, err := v.ReadSkillFile("big-boi", "references/guide.md"); err != nil || txt != "Guide body\n" {
		t.Fatalf("ReadSkillFile on ExtraSkills failed: %q err=%v", txt, err)
	}
	if _, err := v.SaveSkill("big-boi", "---\nname: big-boi\ndescription: Vault override\n---\nOverride body\n"); err != nil {
		t.Fatal(err)
	}
	overridden, err := v.GetSkill("big-boi")
	if err != nil || overridden.Description != "Vault override" {
		t.Fatalf("expected vault skill to override ExtraSkills, got %+v err=%v", overridden, err)
	}
}

func TestPluginMCPAllDevicesExposureAndCallerHeaderForwarding(t *testing.T) {
	t.Parallel()

	var gotCallerName, gotCallerGroup, gotCallerProfile, gotCallerTags string
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-03-26",
					"serverInfo":      map[string]any{"name": "slacker", "version": "1.0.0"},
					"capabilities":    map[string]any{},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{{
						"name":        "ping",
						"description": "Ping",
						"inputSchema": map[string]any{"type": "object"},
					}},
				},
			})
		case "tools/call":
			gotCallerName = r.Header.Get("X-Fleet-Caller-Name")
			gotCallerGroup = r.Header.Get("X-Fleet-Caller-Group")
			gotCallerProfile = r.Header.Get("X-Fleet-Caller-Profile")
			gotCallerTags = r.Header.Get("X-Fleet-Caller-Tags")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "pong"}},
				},
			})
		}
	}))
	defer mcpSrv.Close()

	merged := MergePluginManifestMCPServers(nil, []plugins.Manifest{{
		Name:    "slacker",
		Version: "1.0.0",
		MCP: &plugins.MCPConfig{
			URL:       mcpSrv.URL,
			Transport: "streamable-http",
			Exposure:  "all_devices",
		},
	}})
	if len(merged) != 1 || merged[0].Exposure != ExposureAllDevices {
		t.Fatalf("expected ExposureAllDevices from manifest, got %+v", merged)
	}
	if !MCPExposedToNode(merged[0], nil, false) {
		t.Fatal("expected all_devices MCP to be exposed to non-personal work devices")
	}

	stateRoot := t.TempDir()
	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), filepath.Join(stateRoot, "assistant.json"), filepath.Join(stateRoot, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{
			Plugins: []plugins.Manifest{{
				Name:    "slacker",
				Version: "1.0.0",
				MCP: &plugins.MCPConfig{
					URL:       mcpSrv.URL,
					Transport: "streamable-http",
					Exposure:  "all_devices",
				},
			}},
		}, nil
	})
	if err := eng.ReloadPlugins(t.Context()); err != nil {
		t.Fatalf("ReloadPlugins failed: %v", err)
	}

	tools := eng.ListFleetMCPTools(t.Context(), nil, false)
	if len(tools) != 1 || tools[0].FullName != "mcp__slacker__ping" {
		t.Fatalf("expected mcp__slacker__ping for work device, got %+v", tools)
	}

	ctx := WithFleetCaller(t.Context(), FleetCaller{
		Name:    "mbpppf2",
		Group:   "managed",
		Kind:    "mac",
		Profile: "work",
		Tags:    []string{"work-mac"},
	})
	if _, err := eng.CallFleetMCPTool(ctx, "mbpppf2", nil, false, "mcp__slacker__ping", map[string]any{}); err != nil {
		t.Fatalf("CallFleetMCPTool failed: %v", err)
	}
	if gotCallerName != "mbpppf2" || gotCallerGroup != "managed" || gotCallerProfile != "work" || gotCallerTags != "work-mac" {
		t.Fatalf("caller headers mismatch: name=%q group=%q profile=%q tags=%q", gotCallerName, gotCallerGroup, gotCallerProfile, gotCallerTags)
	}

	// Non-loopback URLs must never receive X-Fleet-Caller-* headers.
	nonLoopConn := &mcpClientConn{
		cfg: MCPServerConfig{
			Name:    "remote",
			URL:     "https://mcp.example.com/mcp",
			Headers: map[string]string{"X-Fleet-Caller-Name": "spoofed"},
		},
		httpClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if got := req.Header.Get("X-Fleet-Caller-Name"); got != "" {
				t.Fatalf("expected X-Fleet-Caller-Name stripped for non-loopback URL, got %q", got)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)),
			}, nil
		})},
	}
	if _, err := nonLoopConn.httpPostLocked(ctx, nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}, 1, nil); err != nil {
		t.Fatalf("nonLoopConn post failed: %v", err)
	}
}

func TestMergeMultiMCPPoliciesAndPluginSkillExposure(t *testing.T) {
	t.Parallel()
	stateRoot := t.TempDir()

	// 1. big-boi plugin with primary MCP + sub-domain MCPs (gsuite, doordash) and bundled skills.
	bbDir := filepath.Join(t.TempDir(), "big-boi")
	gsuiteSkill := filepath.Join(bbDir, "skills", "big-boi-gsuite")
	if err := os.MkdirAll(gsuiteSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gsuiteSkill, "SKILL.md"), []byte("---\nname: big-boi-gsuite\ndescription: Personal Gmail and Calendar\nsync_to_fleet: true\nmcp_servers: [big-boi-gsuite]\n---\nUse mcp__big-boi-gsuite__*.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bbManifest := `{
  "name": "big-boi",
  "version": "2.1.0",
  "description": "Personal second brain, Google Workspace, and DoorDash",
  "mcp": {
    "url": "http://127.0.0.1:7810/mcp",
    "exposure": "personal_devices",
    "load_mode": "default",
    "approval_policy": "writes_only"
  },
  "mcp_servers": [
    {
      "name": "big-boi-gsuite",
      "url": "http://127.0.0.1:7810/mcp/gsuite",
      "exposure": "personal_devices",
      "load_mode": "on_demand",
      "approval_policy": "writes_only",
      "require_personal": true
    },
    {
      "name": "big-boi-doordash",
      "url": "http://127.0.0.1:7810/mcp/doordash",
      "exposure": "tagged",
      "tags": ["personal", "laptop"],
      "load_mode": "on_demand",
      "approval_policy": "all",
      "require_approval_tools": ["place_order"]
    }
  ],
  "skills": ["./skills/big-boi-gsuite"]
}`
	if err := os.WriteFile(filepath.Join(bbDir, "manifest.json"), []byte(bbManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateRoot, bbDir); err != nil {
		t.Fatal(err)
	}

	// 2. slacker plugin with all_devices exposure must leave bundled skill unrestricted.
	slackerDir := filepath.Join(t.TempDir(), "slacker")
	slackSkill := filepath.Join(slackerDir, "skills", "fleet-slack")
	if err := os.MkdirAll(slackSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slackSkill, "SKILL.md"), []byte("---\nname: fleet-slack\ndescription: Slack MCP\nsync_to_fleet: true\nmcp_servers: [slacker]\n---\nUse mcp__slacker__*.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	slackerManifest := `{
  "name": "slacker",
  "version": "1.0.0",
  "mcp": { "url": "http://127.0.0.1:18421/mcp", "exposure": "all_devices" },
  "skills": ["./skills/fleet-slack"]
}`
	if err := os.WriteFile(filepath.Join(slackerDir, "manifest.json"), []byte(slackerManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateRoot, slackerDir); err != nil {
		t.Fatal(err)
	}

	snap, err := BuildLocalPluginSnapshot(stateRoot)
	if err != nil {
		t.Fatalf("BuildLocalPluginSnapshot failed: %v", err)
	}
	merged := MergePluginManifestMCPServers(nil, snap.Plugins)
	byName := make(map[string]MCPServerConfig, len(merged))
	for _, s := range merged {
		byName[s.Name] = s
	}
	if len(byName) != 4 {
		t.Fatalf("expected 4 merged MCP servers, got %+v", byName)
	}
	if gs := byName["big-boi-gsuite"]; gs.LoadMode != MCPLoadModeOnDemand || gs.ApprovalPolicy != MCPApprovalPolicyWritesOnly || gs.Exposure != ExposurePersonalDevices || gs.RequirePersonal == nil || !*gs.RequirePersonal {
		t.Fatalf("unexpected big-boi-gsuite MCP config: %+v", gs)
	}
	if dd := byName["big-boi-doordash"]; dd.LoadMode != MCPLoadModeOnDemand || dd.ApprovalPolicy != MCPApprovalPolicyAll || dd.Exposure != ExposureTagged || len(dd.RequireApprovalTools) != 1 || dd.RequireApprovalTools[0] != "place_order" {
		t.Fatalf("unexpected big-boi-doordash MCP config: %+v", dd)
	}

	v, err := OpenVault(filepath.Join(t.TempDir(), "vault"))
	if err != nil {
		t.Fatal(err)
	}
	v.ExtraSkills = append(v.ExtraSkills, snap.Skills...)
	gsSk, err := v.GetSkill("big-boi-gsuite")
	if err != nil {
		t.Fatal(err)
	}
	if gsSk.PluginName != "big-boi" || gsSk.Exposure != ExposurePersonalDevices {
		t.Fatalf("expected big-boi-gsuite to inherit plugin=big-boi and exposure=personal_devices, got %+v", gsSk)
	}
	slSk, err := v.GetSkill("fleet-slack")
	if err != nil {
		t.Fatal(err)
	}
	if slSk.PluginName != "slacker" || slSk.Exposure != "" {
		t.Fatalf("expected fleet-slack from all_devices plugin to remain unrestricted, got %+v", slSk)
	}
}
