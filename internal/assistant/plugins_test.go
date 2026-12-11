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

func TestCheckMCPDoctorIncludesPluginMCPServers(t *testing.T) {
	t.Parallel()
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-03-26",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "big-boi", "version": "2.0.0"},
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
						"name":        "bigboi_search",
						"description": "Search",
						"inputSchema": map[string]any{"type": "object"},
					}},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32601, "message": "method not found"},
			})
		}
	}))
	defer mcpSrv.Close()

	stateRoot := t.TempDir()
	eng, err := Open(filepath.Join(stateRoot, "assistant.db"), filepath.Join(stateRoot, "assistant.json"), filepath.Join(stateRoot, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{
			Plugins: []plugins.Manifest{{
				Name:    "big-boi",
				Version: "2.0.0",
				MCP: &plugins.MCPConfig{
					URL:       mcpSrv.URL,
					Transport: "streamable-http",
					Tags:      []string{"personal"},
				},
			}},
		}, nil
	})
	if err := eng.ReloadPlugins(t.Context()); err != nil {
		t.Fatalf("ReloadPlugins failed: %v", err)
	}

	chk := eng.checkMCPDoctor(t.Context(), eng.Config())
	if chk.Status != "ok" || !strings.Contains(chk.Detail, "1 external MCP server(s) enabled") || !strings.Contains(chk.Detail, "1 tool(s) ready") {
		t.Fatalf("unexpected checkMCPDoctor result for plugin MCP: %+v", chk)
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
