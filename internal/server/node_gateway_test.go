package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func readWSFrameMatching(t *testing.T, conn *ws.WSConn, pred func(agents.NodeFrame) bool) agents.NodeFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		raw, err := conn.ReadText(ctx)
		if err != nil {
			t.Fatalf("WS ReadText failed: %v", err)
		}
		var fr agents.NodeFrame
		if err := json.Unmarshal(raw, &fr); err != nil {
			t.Fatalf("unmarshal NodeFrame: %v (%s)", err, string(raw))
		}
		if pred(fr) {
			return fr
		}
	}
}

func TestSetTagsAndNodeWSGatewayHandshakeAndDeltas(t *testing.T) {
	t.Parallel()
	f, eng, _, srv, tmp := setupTestAssistantServer(t)
	_, workDev := approveTestDevice(t, f, tmp, "workbox", "mac", "managed")

	eng.Start(t.Context())
	defer eng.Stop()

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Admin installs a tag-scoped skill with delivery=mcp and script instructions.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/skills/gpu-bench", http.MethodPut,
		`{"content":"---\nname: gpu-bench\ndescription: Run GPU benchmark\nfleet_tags: [gpu]\nfleet_delivery: mcp\n---\nRun gpu bench v1.\n"}`,
		nil, ""); st != http.StatusOK {
		t.Fatalf("PUT gpu-bench failed: %d (%s)", st, string(b))
	}

	// 1. Non-admin managed device gets 403 on POST /v1/set-tags.
	f.IdentifyOverride = func(string) *registry.Device { return workDev }
	if st, _, _ := doRawReq(t, srv.URL+"/v1/set-tags", http.MethodPost, `{"name":"workbox","tags":["gpu"]}`, nil, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin set-tags, got %d", st)
	}

	// 2. Connect "workbox" to /v1/node/ws and perform initial hello -> welcome handshake.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"
	conn1, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("DialWS 1 failed: %v", err)
	}
	hello1, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{ProtocolVersion: agents.ProtocolVersionV3, Device: "workbox", Providers: agents.DefaultProviderProfiles()},
	})
	if err := conn1.WriteText(hello1); err != nil {
		t.Fatal(err)
	}
	w1Frame := readWSFrameMatching(t, conn1, func(fr agents.NodeFrame) bool { return fr.Type == "welcome" })
	w1 := w1Frame.Welcome
	if w1 == nil || !w1.SkillsChanged || !w1.CatalogChanged || w1.SkillManifestHash == "" || w1.CatalogHash == "" {
		t.Fatalf("unexpected initial welcome: %+v", w1)
	}
	for _, sk := range w1.Skills {
		if sk.Name == "gpu-bench" {
			t.Fatalf("workbox without gpu tag must not receive gpu-bench: %+v", w1.Skills)
		}
	}
	_ = conn1.Close()

	// 3. Reconnect with matching hashes -> welcome skips skills/catalog payload.
	conn2, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("DialWS 2 failed: %v", err)
	}
	defer func() { _ = conn2.Close() }()
	hello2, _ := json.Marshal(agents.NodeFrame{
		Type: "hello",
		Hello: &agents.NodeHello{
			ProtocolVersion:   agents.ProtocolVersionV3,
			Device:            "workbox",
			Providers:         agents.DefaultProviderProfiles(),
			SkillManifestHash: w1.SkillManifestHash,
			CatalogHash:       w1.CatalogHash,
		},
	})
	if err := conn2.WriteText(hello2); err != nil {
		t.Fatal(err)
	}
	w2Frame := readWSFrameMatching(t, conn2, func(fr agents.NodeFrame) bool { return fr.Type == "welcome" })
	if w2Frame.Welcome == nil || w2Frame.Welcome.SkillsChanged || w2Frame.Welcome.CatalogChanged ||
		len(w2Frame.Welcome.Skills) != 0 || len(w2Frame.Welcome.Tools) != 0 {
		t.Fatalf("expected hash-skipped welcome on unchanged hashes, got %+v", w2Frame.Welcome)
	}

	// 4. Admin grants tag "gpu" via POST /v1/set-tags -> online node receives skills_delta + catalog_delta.
	f.IdentifyOverride = nil
	if st, _, b := doRawReq(t, srv.URL+"/v1/set-tags", http.MethodPost, `{"name":"workbox","tags":["GPU","work"]}`, nil, ""); st != http.StatusOK {
		t.Fatalf("admin POST /v1/set-tags failed: %d (%s)", st, string(b))
	}
	var gotSkills, gotCatalog bool
	for !gotSkills || !gotCatalog {
		fr := readWSFrameMatching(t, conn2, func(fr agents.NodeFrame) bool {
			return fr.Type == "skills_delta" || fr.Type == "catalog_delta"
		})
		if fr.Type == "skills_delta" && fr.SkillsDelta != nil {
			gotSkills = true
			found := false
			for _, sk := range fr.SkillsDelta.Skills {
				if sk.Name == "gpu-bench" && sk.Delivery == "mcp" && strings.Contains(sk.Content, "v1") {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected gpu-bench delivery=mcp in skills_delta after set-tags, got %+v", fr.SkillsDelta.Skills)
			}
		}
		if fr.Type == "catalog_delta" && fr.CatalogDelta != nil {
			gotCatalog = true
		}
	}

	// 5. Updating the skill via HTTP route invokes NotifyCatalogChanged -> node receives updated skills_delta.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/skills/gpu-bench", http.MethodPut,
		`{"content":"---\nname: gpu-bench\ndescription: Run GPU benchmark\nfleet_tags: [gpu]\nfleet_delivery: mcp\n---\nRun gpu bench v2.\n"}`,
		nil, ""); st != http.StatusOK {
		t.Fatalf("PUT gpu-bench v2 failed: %d (%s)", st, string(b))
	}
	frUpdate := readWSFrameMatching(t, conn2, func(fr agents.NodeFrame) bool {
		if fr.Type != "skills_delta" || fr.SkillsDelta == nil {
			return false
		}
		for _, sk := range fr.SkillsDelta.Skills {
			if sk.Name == "gpu-bench" && strings.Contains(sk.Content, "v2") {
				return true
			}
		}
		return false
	})
	if frUpdate.SkillsDelta == nil {
		t.Fatal("expected updated skills_delta frame")
	}
}

func TestInternalNodeBundleSuppressesGatedMCPSkillsAndRespectsPersonalProfile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	eng, err := assistant.Open(filepath.Join(dir, "assistant.db"), filepath.Join(dir, "assistant.json"), filepath.Join(dir, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	eng.SetPluginLoader(func(_ context.Context) (assistant.PluginSnapshot, error) {
		return assistant.PluginSnapshot{
			Plugins: []plugins.Manifest{
				{
					Name:    "big-boi",
					Version: "2.1.0",
					MCP: &plugins.MCPConfig{
						URL:      "http://127.0.0.1:19991/mcp",
						Exposure: "personal_devices",
					},
				},
				{
					Name:    "slacker",
					Version: "1.0.0",
					MCP: &plugins.MCPConfig{
						URL:      "http://127.0.0.1:19992/mcp",
						Exposure: "all_devices",
					},
				},
			},
			Skills: []assistant.PluginSkillBundle{
				{
					Slug:       "big-boi-gsuite",
					PluginName: "big-boi",
					Exposure:   assistant.ExposurePersonalDevices,
					Content:    "---\nname: big-boi-gsuite\ndescription: Personal Google Workspace\nsync_to_fleet: true\nmcp_servers: [big-boi]\n---\nGsuite\n",
				},
				{
					Slug:       "fleet-slack",
					PluginName: "slacker",
					Content:    "---\nname: fleet-slack\ndescription: Slack tools\nsync_to_fleet: true\nmcp_servers: [slacker]\n---\nSlack\n",
				},
			},
		}, nil
	})
	if err := eng.ReloadPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}

	v, err := eng.Vault()
	if err != nil {
		t.Fatal(err)
	}
	// Vault skill whose required MCP is gated to personal_devices (even without explicit exposure on skill)
	if _, err := v.SaveSkill("gated-personal-mcp", "---\nname: gated-personal-mcp\ndescription: Needs big-boi MCP\nsync_to_fleet: true\nmcp_servers: [big-boi]\n---\nBody\n"); err != nil {
		t.Fatal(err)
	}
	// Vault skill whose required MCP is unknown/unconfigured still reports missing_mcps
	if _, err := v.SaveSkill("unknown-mcp-skill", "---\nname: unknown-mcp-skill\ndescription: Needs unconfigured MCP\nsync_to_fleet: true\nmcp_servers: [unconfigured-srv]\n---\nBody\n"); err != nil {
		t.Fatal(err)
	}

	handler := internalNodeBundleHandler(eng)

	// Work node (personal=false): suppresses big-boi-gsuite and gated-personal-mcp; keeps fleet-slack and unknown-mcp-skill (with missing_mcps).
	workRec := httptest.NewRecorder()
	workReq := httptest.NewRequest(http.MethodGet, "/internal/v1/node/bundle?personal=false&tags=work", nil)
	if err := handler(workRec, workReq, nil); err != nil {
		t.Fatalf("work bundle handler failed: %v", err)
	}
	var workBundle nodeBundlePayload
	if err := json.Unmarshal(workRec.Body.Bytes(), &workBundle); err != nil {
		t.Fatal(err)
	}
	workSkills := make(map[string]agents.SkillBundle, len(workBundle.Skills))
	for _, sk := range workBundle.Skills {
		workSkills[sk.Name] = sk
	}
	if _, ok := workSkills["big-boi-gsuite"]; ok {
		t.Fatal("work node must not receive personal big-boi-gsuite skill")
	}
	if _, ok := workSkills["gated-personal-mcp"]; ok {
		t.Fatal("work node must not receive skill whose only required MCP is gated off")
	}
	if _, ok := workSkills["fleet-slack"]; !ok {
		t.Fatal("work node should receive all_devices fleet-slack skill")
	}
	if unk, ok := workSkills["unknown-mcp-skill"]; !ok || len(unk.MissingMCPs) != 1 || unk.MissingMCPs[0] != "unconfigured-srv" {
		t.Fatalf("expected unknown-mcp-skill with MissingMCPs=[unconfigured-srv], got %+v ok=%v", unk, ok)
	}

	// Personal node (personal=true): receives big-boi-gsuite and gated-personal-mcp.
	persRec := httptest.NewRecorder()
	persReq := httptest.NewRequest(http.MethodGet, "/internal/v1/node/bundle?personal=true&tags=personal", nil)
	if err := handler(persRec, persReq, nil); err != nil {
		t.Fatalf("personal bundle handler failed: %v", err)
	}
	var persBundle nodeBundlePayload
	if err := json.Unmarshal(persRec.Body.Bytes(), &persBundle); err != nil {
		t.Fatal(err)
	}
	persSkills := make(map[string]bool, len(persBundle.Skills))
	for _, sk := range persBundle.Skills {
		persSkills[sk.Name] = true
	}
	if !persSkills["big-boi-gsuite"] || !persSkills["gated-personal-mcp"] || !persSkills["fleet-slack"] {
		t.Fatalf("expected personal node to receive big-boi-gsuite, gated-personal-mcp, and fleet-slack, got %+v", persSkills)
	}
}
