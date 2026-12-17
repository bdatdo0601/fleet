package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

func TestFederatedWikiDiscoveryParallelSearchAndProactiveHints(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	v, err := eng.Vault()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("wiki/concepts/k8s.md", "# Kubernetes\nAlex discussed Kubernetes autoscaling at length.\n"); err != nil {
		t.Fatal(err)
	}
	eng.SyncAllVaultIndexes(t.Context())

	personalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/wiki/search" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wiki_id": "personal",
			"name":    "Personal Notes",
			"hits": []map[string]any{
				{
					"path":    "Auto/People/Alex Chen.md",
					"heading": "Recent Touchpoints",
					"snippet": "Alex Chen prefers Friday coffee to discuss Kubernetes.",
					"score":   8.5,
				},
				{
					"path":    "Auto/Index.md",
					"heading": "Index",
					"snippet": "Should be filtered as meta file.",
					"score":   9.0,
				},
			},
		})
	}))
	defer personalSrv.Close()

	// Broken work wiki must fail open without blocking personal or agent hits.
	brokenWorkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "downstream unavailable", http.StatusInternalServerError)
	}))
	defer brokenWorkSrv.Close()

	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{
			Plugins: []plugins.Manifest{
				{
					Name:    "big-boi",
					Version: "2.0.0",
					Wiki: &plugins.WikiConfig{
						ID:           "personal",
						Name:         "Personal Notes",
						TrustProfile: "personal",
						Domain:       "Personal notes, people, daily logs, career.",
						SearchURL:    personalSrv.URL + "/internal/wiki/search",
					},
				},
				{
					Name:    "work-kb",
					Version: "1.0.0",
					Wiki: &plugins.WikiConfig{
						ID:           "work",
						Name:         "Work Wiki",
						TrustProfile: "work",
						Domain:       "Work projects and engineering docs.",
						SearchURL:    brokenWorkSrv.URL + "/search",
					},
				},
			},
		}, nil
	})
	if err := eng.ReloadPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}

	wikis := eng.RegisteredWikis()
	if len(wikis) != 3 || wikis[0].ID != "agent" || wikis[1].ID != "personal" || wikis[2].ID != "work" {
		t.Fatalf("unexpected registered wikis: %+v", wikis)
	}

	// Trust profile "work" must exclude "personal".
	workEligible := EligibleWikisForProfile(wikis, "work")
	for _, w := range workEligible {
		if w.ID == "personal" {
			t.Fatalf("work trust profile must not include personal wiki: %+v", workEligible)
		}
	}

	// Parallel search merges agent + personal while ignoring Auto/Index.md and failing open on work-kb 500.
	hits := eng.SearchFederatedWikis(t.Context(), "Kubernetes Alex", nil, "", 5)
	if len(hits) != 2 {
		t.Fatalf("expected 2 merged hits (agent + personal), got %+v", hits)
	}

	// Proactive turn block formats source wiki IDs cleanly.
	block := eng.buildTurnWikiBlock(t.Context(), "What did Alex say about Kubernetes?")
	if !strings.Contains(block, "[agent: wiki/concepts/k8s.md") || !strings.Contains(block, "[personal: Auto/People/Alex Chen.md") {
		t.Fatalf("expected both [agent: ...] and [personal: ...] in turn wiki block, got:\n%s", block)
	}

	// Tool dispatch wiki_search returns hits + registered wikis.
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	toolRes, err := eng.dispatchVaultTool(t.Context(), "wiki_search", map[string]any{"query": "Kubernetes"}, `{"query":"Kubernetes"}`, tctx)
	if err != nil {
		t.Fatalf("wiki_search tool failed: %v", err)
	}
	resMap := toolRes.(map[string]any)
	if len(resMap["hits"].([]FederatedWikiHit)) != 2 {
		t.Fatalf("expected 2 hits from wiki_search tool, got %+v", resMap)
	}
}

func TestJevWikiRouterAndMultiLabelQuerySelection(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()

	var ingestedCount atomic.Int32
	personalIngestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/wiki/ingest" {
			http.NotFound(w, r)
			return
		}
		ingestedCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wiki_id": "personal",
			"status":  "saved",
			"path":    "Inbox/Trip Ideas.md",
		})
	}))
	defer personalIngestSrv.Close()

	openRouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req struct {
			State     map[string]any            `json:"state"`
			Questions map[string]map[string]any `json:"questions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		if _, isMulti := req.Questions["wikis"]; isMulti {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"wikis": map[string]any{
						"choice": "personal",
						"probabilities": map[string]float64{
							"agent":    0.45,
							"personal": 0.62,
							"work":     0.12,
							"books":    0.05,
							"recipes":  0.03,
						},
					},
				},
			})
			return
		}

		excerpt := strings.ToLower(req.State["excerpt"].(string))
		choice := "personal"
		conf := 0.88
		switch {
		case strings.Contains(excerpt, "ambiguous"):
			conf = 0.60
		case strings.Contains(excerpt, "spam"):
			choice = "ignore"
			conf = 0.92
		case strings.Contains(excerpt, "systemd"):
			choice = "agent"
			conf = 0.90
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"target_wiki": map[string]any{
					"choice":     choice,
					"confidence": conf,
					"probabilities": map[string]float64{
						choice: conf,
					},
				},
			},
		})
	}))
	defer openRouterSrv.Close()

	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := eng.Config()
	cfg.APIKey = "test-key"
	cfg.BaseURL = openRouterSrv.URL + "/api/v1"
	cfg.Models.Decision = "typesafe/jev-1.16"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{
			Plugins: []plugins.Manifest{
				{
					Name:    "big-boi",
					Version: "2.0.0",
					Wiki: &plugins.WikiConfig{
						ID:           "personal",
						Name:         "Personal Notes",
						TrustProfile: "personal",
						Domain:       "Personal life, people, trips, groceries.",
						SearchURL:    personalIngestSrv.URL + "/internal/wiki/search",
						IngestURL:    personalIngestSrv.URL + "/internal/wiki/ingest",
					},
				},
			},
		}, nil
	})
	if err := eng.ReloadPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}

	// 1. Tier 0 hard source prefix rule routes bigboi.imessage.* to personal without Jev.
	r1, err := eng.RouteWikiItem(t.Context(), WikiRouteRequest{
		Title:   "Coffee chat",
		Content: "Meet Sam Friday",
		Source:  "bigboi.imessage.message",
		Apply:   true,
	}, false)
	if err != nil || r1.DecisionSource != "rule" || r1.TargetWiki != "personal" || r1.Status != "ingested" {
		t.Fatalf("unexpected Tier 0 route result: %+v err=%v", r1, err)
	}

	// 2. Tier 1 Jev routes personal capture >= 0.75 and ingests via IngestURL.
	r2, err := eng.RouteWikiItem(t.Context(), WikiRouteRequest{
		Title:   "Trip Ideas",
		Content: "Book Kyoto flights for spring",
		Apply:   true,
	}, false)
	if err != nil || r2.DecisionSource != "jev" || r2.Status != "ingested" || r2.Path != "Inbox/Trip Ideas.md" {
		t.Fatalf("unexpected Jev personal ingest result: %+v err=%v", r2, err)
	}
	if ingestedCount.Load() != 2 {
		t.Fatalf("expected 2 ingest HTTP calls, got %d", ingestedCount.Load())
	}

	// 3. Tier 1 Jev routes technical note >= 0.75 into primary agent Inbox/.
	r3, err := eng.RouteWikiItem(t.Context(), WikiRouteRequest{
		Title:   "Systemd watchdog",
		Content: "Restart systemd service on healthcheck failure",
		Apply:   true,
	}, false)
	if err != nil || r3.TargetWiki != "agent" || r3.Status != "ingested" || !strings.HasPrefix(r3.Path, "Inbox/") {
		t.Fatalf("unexpected agent wiki ingest result: %+v err=%v", r3, err)
	}

	// 4. Mid confidence (0.60) returns needs_review; untrusted turn also returns needs_review.
	r4, err := eng.RouteWikiItem(t.Context(), WikiRouteRequest{
		Title:   "Mixed note",
		Content: "Ambiguous reminder",
		Apply:   true,
	}, false)
	if err != nil || r4.Status != "needs_review" {
		t.Fatalf("expected needs_review for 0.60 confidence, got %+v err=%v", r4, err)
	}
	rUntrusted, err := eng.RouteWikiItem(t.Context(), WikiRouteRequest{
		Title:   "External event",
		Content: "Book Kyoto flights",
		Apply:   true,
	}, true)
	if err != nil || rUntrusted.Status != "needs_review" {
		t.Fatalf("expected needs_review on untrusted turn, got %+v err=%v", rUntrusted, err)
	}

	// 5. Spam routes to ignore.
	r5, err := eng.RouteWikiItem(t.Context(), WikiRouteRequest{
		Title:   "Spam",
		Content: "Promotional spam discount",
		Apply:   true,
	}, false)
	if err != nil || r5.Status != "ignored" {
		t.Fatalf("expected ignored status, got %+v err=%v", r5, err)
	}

	// 6. Multi-label Jev selection when > 4 eligible wikis exist selects prob >= 0.30.
	fiveWikis := []FederatedWiki{
		{ID: "agent", Domain: "Ops"},
		{ID: "personal", Domain: "Personal"},
		{ID: "work", Domain: "Work"},
		{ID: "books", Domain: "Books"},
		{ID: "recipes", Domain: "Recipes"},
	}
	selected := eng.SelectWikisForQuery(t.Context(), "Alex Kubernetes", fiveWikis)
	if len(selected) != 2 || selected[0].ID != "agent" || selected[1].ID != "personal" {
		t.Fatalf("expected [agent, personal] selected via multi-label Jev, got %+v", selected)
	}
}
