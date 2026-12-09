package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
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
		Hello: &agents.NodeHello{Device: "workbox", Providers: agents.DefaultProviderProfiles()},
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
