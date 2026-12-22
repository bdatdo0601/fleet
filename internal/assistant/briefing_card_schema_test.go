package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestWatchConditionSanitizerStripsCoTLeakAndStutterTail(t *testing.T) {
	t.Parallel()
	poisoned := `Surface if Jayson provides the weld/FW-TP error detail. Keep group_key conv:slack:purplefish:c0amxgav47l. Output strict JSON only. End of rationale. Write the decision now. Final. End. Stop. Go. Emit. Done. Output JSON only. Now. Actually output. Right. Here it is.`
	got := polishBriefingWatchCondition(poisoned)
	if got == "" || len([]rune(got)) > maxBriefingWatchConditionRunes {
		t.Fatalf("expected sanitized watch_condition <= %d chars, got %d: %q", maxBriefingWatchConditionRunes, len([]rune(got)), got)
	}
	for _, banned := range []string{"Keep group_key", "Output strict JSON", "End of rationale", "Final. End. Stop"} {
		if strings.Contains(got, banned) {
			t.Fatalf("expected %q stripped from watch_condition, got %q", banned, got)
		}
	}
	if !strings.Contains(got, "Jayson") {
		t.Fatalf("expected leading trigger preserved, got %q", got)
	}
}

func TestDedupeBriefingExternalLinksCollapsesSameProviderAndLabel(t *testing.T) {
	t.Parallel()
	var links []events.EventLink
	for i := 1; i <= 9; i++ {
		links = append(links, events.EventLink{
			Rel:      "thread",
			Provider: "slack",
			Label:    "Slack #fillet-packet-review",
			URL:      "https://slack.example/archives/C1/" + string(rune('0'+i)),
		})
	}
	links = append(links,
		events.EventLink{Rel: "article", Provider: "rss", Label: "Post A", URL: "https://example.com/a"},
		events.EventLink{Rel: "article", Provider: "rss", Label: "Post A", URL: "https://example.com/b"},
	)
	got := dedupeBriefingExternalLinks(links, 8)
	slackCount := 0
	lastSlackURL := ""
	rssCount := 0
	for _, l := range got {
		if l.Provider == "slack" {
			slackCount++
			lastSlackURL = l.URL
		}
		if l.Provider == "rss" {
			rssCount++
		}
	}
	if slackCount != 1 || lastSlackURL != "https://slack.example/archives/C1/9" {
		t.Fatalf("expected 1 Slack link pointing to latest URL, got count=%d url=%q", slackCount, lastSlackURL)
	}
	if rssCount != 2 {
		t.Fatalf("expected distinct RSS article URLs kept separate, got %d", rssCount)
	}
}

func TestStage0RejectsNoiseRuleAndMigrationCleansLegacyRows(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		Name:      "Legacy mute",
		Enabled:   true,
		MatchExpr: `category == "mail"`,
		Action:    "noise",
	}); err == nil {
		t.Fatal("expected UpsertTriageRule to reject noise action")
	}

	// Seed legacy noise rule + poisoned briefing row and re-run migration helper.
	if _, err := eng.store.db.Exec(
		`INSERT INTO assistant_triage_rules(id, position, name, enabled, origin, match_expr, action, action_params_json, reason, expires_at, hit_count, last_hit_at, created_at, updated_at)
		 VALUES ('legacy-noise-1', 10, 'Old Mute', 1, 'user', 'category == "mail"', 'noise', '{}', '', '', 0, '', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	poisonWatch := `Await Jayson reply. Output strict JSON only. Final. End. Stop. Go. Emit. Done.`
	dupLinks := `[{"rel":"thread","provider":"slack","label":"Slack #eng","url":"https://slack.example/1"},{"rel":"thread","provider":"slack","label":"Slack #eng","url":"https://slack.example/2"}]`
	if _, err := eng.store.db.Exec(
		`INSERT INTO assistant_briefing_items(id, channel_id, category, state, urgency, headline, watch_condition, external_links_json, created_at, updated_at)
		 VALUES ('br-poison', 'general', 'slack', 'watching', 'action', 'Thread', ?, ?, '2026-12-20T00:00:00Z', '2026-12-20T00:00:00Z')`,
		poisonWatch, dupLinks,
	); err != nil {
		t.Fatal(err)
	}
	if err := migrateV7RemoveNoiseAndSanitizeBriefings(eng.store.db); err != nil {
		t.Fatal(err)
	}
	rules, _ := eng.store.ListTriageRules()
	if len(rules) != 0 {
		t.Fatalf("expected legacy noise rule deleted by migration, got %+v", rules)
	}
	br, _ := eng.store.GetBriefingItem("br-poison")
	if br == nil || strings.Contains(br.WatchCondition, "Output strict JSON") || len(br.ExternalLinks) != 1 {
		t.Fatalf("expected poisoned briefing cleaned by migration, got %+v", br)
	}
}

func TestCardSchemaAndClairicPolishAndLowPriorityEviction(t *testing.T) {
	t.Parallel()
	clairicCalled := false
	var gotFields map[string]any
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/extractions") {
			clairicCalled = true
			var body struct {
				Fields map[string]any `json:"fields"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode extractions body: %v", err)
			}
			gotFields = body.Fields
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"watch_condition": map[string]any{"field": "watch_condition", "value": "Reply from Jayson with error detail", "p_null": 0.05},
					"summary":         map[string]any{"field": "summary", "value": "ISO drawing still needs Place on canvas while awaiting Jayson's error detail.", "p_null": 0.02},
				},
			})
			return
		}
		http.Error(w, "unexpected endpoint "+r.URL.Path, http.StatusNotFound)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Models.Extraction = "cloudflare/clairic"

	dec := triageDecisionItem{
		Action: "update_briefing",
		Card: &BriefingCardDraft{
			Headline:       "ISO drawing workflow",
			Summary:        "Long update. Output strict JSON only. End of rationale.",
			StatusPill:     "Waiting on Jayson",
			NextStep:       "Confirm error detail",
			WatchCondition: "Reply from Jayson. Output strict JSON only. Final. End. Stop. Go. Emit.",
		},
	}
	pkt := DigestPacket{ID: "dg-c1", Title: "ISO thread", Summary: "Jayson update", EventCount: 2}
	applyBriefingCardDraft(&dec)
	eng.polishBriefingCardWithClairic(t.Context(), cfg, pkt, nil, &dec)
	sanitizePreparedCardFields(&dec)
	if !clairicCalled {
		t.Fatal("expected Clairic polish called for reasoning-leaked card")
	}
	if len(gotFields) != 2 || gotFields["summary"] == nil || gotFields["watch_condition"] == nil {
		t.Fatalf("expected only summary and watch_condition requested, got %#v", gotFields)
	}
	if dec.WatchCondition != "Reply from Jayson with error detail" || dec.LiveStatus != "Waiting on Jayson" {
		t.Fatalf("unexpected polished card fields: %+v", dec)
	}

	// Verify board overflow evicts low-priority items before higher-ranked FYI items.
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	_, _ = eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-fyi-high", ChannelID: "general", Category: "rss", State: BriefingStateActive,
		Urgency: "fyi", PriorityScore: 55, Headline: "Important reading", CreatedAt: formatTimerUTC(now.Add(-time.Hour)), UpdatedAt: formatTimerUTC(now.Add(-time.Hour)),
	}, "", "")
	_, _ = eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-low-new", ChannelID: "general", Category: "mail", State: BriefingStateActive,
		Urgency: "low", PriorityScore: 20, Headline: "Promo email", CreatedAt: formatTimerUTC(now), UpdatedAt: formatTimerUTC(now),
	}, "", "")
	_, ov, err := eng.store.ExpireAndCapBriefingBoard(now, 1, BoardOverflowDropOldest)
	if err != nil || ov != 1 {
		t.Fatalf("expected 1 overflow eviction, got ov=%d err=%v", ov, err)
	}
	lowAfter, _ := eng.store.GetBriefingItem("br-low-new")
	fyiAfter, _ := eng.store.GetBriefingItem("br-fyi-high")
	if lowAfter.State != BriefingStateExpired || fyiAfter.State != BriefingStateActive {
		t.Fatalf("expected low-priority item evicted before FYI item, got low=%s fyi=%s", lowAfter.State, fyiAfter.State)
	}
}

func TestCardPolishSkipsCleanUpdatesAndURLOnlyLengthAndHonorsTimeout(t *testing.T) {
	t.Parallel()
	calls := 0
	delay := time.Duration(0)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/extractions") {
			http.Error(w, "unexpected endpoint "+r.URL.Path, http.StatusNotFound)
			return
		}
		calls++
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"watch_condition": map[string]any{"field": "watch_condition", "value": "Reply from CI owner", "p_null": 0.05},
			},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Models.Extraction = "cloudflare/clairic"
	cfg.Routing.DecisionTimeoutMS = 500

	// 1. Routine update_briefing with empty summary and existing summary skips Clairic.
	dec1 := triageDecisionItem{Action: "update_briefing", Headline: "PR #12 update"}
	pkt1 := DigestPacket{ID: "dg-u1", Title: "PR #12", Summary: "New commit pushed", EventCount: 3}
	existing := &BriefingItem{ID: "br-u1", Summary: "Existing summary."}
	eng.polishBriefingCardWithClairic(t.Context(), cfg, pkt1, existing, &dec1)
	if calls != 0 {
		t.Fatalf("expected 0 Clairic calls for update with existing summary, got %d", calls)
	}

	// 2. Summary exceeding maxBriefingSummaryRunes solely due to long URLs skips Clairic.
	longURL := "https://example.com/" + strings.Repeat("a", 400)
	dec2 := triageDecisionItem{
		Action:   "create_briefing",
		Headline: "Release notes",
		Summary:  "Check the latest release notes at [notes](" + longURL + ") for details.",
	}
	eng.polishBriefingCardWithClairic(t.Context(), cfg, DigestPacket{ID: "dg-u2", EventCount: 1}, nil, &dec2)
	if calls != 0 {
		t.Fatalf("expected 0 Clairic calls for URL-only overlength summary, got %d", calls)
	}

	// 3. Card needing polish completes even when server delay exceeds DecisionTimeoutMS (500ms).
	delay = 600 * time.Millisecond
	dec3 := triageDecisionItem{
		Action:         "update_briefing",
		Headline:       "CI failure",
		WatchCondition: "Wait for CI owner reply. Output strict JSON only.",
	}
	eng.polishBriefingCardWithClairic(t.Context(), cfg, DigestPacket{ID: "dg-u3", EventCount: 1}, existing, &dec3)
	if calls != 1 {
		t.Fatalf("expected 1 Clairic call for reasoning-leaked watch_condition, got %d", calls)
	}
	if dec3.WatchCondition != "Reply from CI owner" {
		t.Fatalf("expected polished watch_condition despite 600ms > 500ms DecisionTimeoutMS, got %q", dec3.WatchCondition)
	}
}
