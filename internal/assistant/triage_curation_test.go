package assistant

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestTriagePolicySectionsPreservedAcrossDistill(t *testing.T) {
	t.Parallel()

	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		writeOpenRouterCompletionJSON(w, "## Always Follow\n- Should be ignored\n\n## Learned from Feedback\n- Demote noisy newsletters from rss:promo.example.\n", "stop")
	})

	if _, err := eng.AppendPinnedTriagePolicyRule("Never surface promotions, deals, or advertisements."); err != nil {
		t.Fatal(err)
	}
	distilled, err := eng.DistillTriagePolicy(t.Context(), "manual")
	if err != nil {
		t.Fatal(err)
	}
	pinned, learned := ParseTriagePolicySections(distilled.Markdown)
	if len(pinned) != 1 || pinned[0] != "Never surface promotions, deals, or advertisements." {
		t.Fatalf("expected pinned Always Follow rule preserved verbatim, got pinned=%v md=%q", pinned, distilled.Markdown)
	}
	if !strings.Contains(learned, "Demote noisy newsletters from rss:promo.example.") || strings.Contains(learned, "Should be ignored") {
		t.Fatalf("expected only distilled learned bullets under Learned from Feedback, got learned=%q", learned)
	}
}

func TestMarkNoisePinsPolicyCreatesRuleAndUpdatesPrecision(t *testing.T) {
	t.Parallel()

	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()

	pkt, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:   "rss:ads.example.com:deal-1",
		Category:   "rss",
		Subject:    "rss:ads",
		Title:      "Black Friday 50% off",
		SettleTier: SettleTierConfig{ID: "fast", Label: "Fast", MaxEventsPerPacket: 5},
		Now:        now,
		RawEvent: DigestRawEvent{
			RawEventID: 701,
			EventType:  "rss.synced",
			Source:     "rss",
			Title:      "Black Friday 50% off",
			CreatedAt:  now.Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	br, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-ad-1",
		ChannelID: "general",
		TraceKey:  pkt.TraceKey,
		Category:  "rss",
		Subject:   pkt.Subject,
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Headline:  "Black Friday 50% off",
	}, pkt.ID, BriefingDigestRoleCreated)
	if err != nil {
		t.Fatal(err)
	}
	// Surface a second item from the same source so surfaced >= 2 triggers low_signal with user_noise.
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-ad-2",
		ChannelID: "general",
		TraceKey:  "rss:ads.example.com:deal-2",
		Category:  "rss",
		Subject:   "rss:ads",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Headline:  "Holiday Sale",
	}, "", BriefingDigestRoleCreated); err != nil {
		t.Fatal(err)
	}

	res, err := eng.ExecuteDigestActionWithOptions(t.Context(), br.ID, DigestActionOptions{
		Action:        "mark_noise",
		NoiseCategory: "promo",
		PolicyRule:    "Never surface promotions or ads.",
		MuteSource:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res["action"] != "mark_noise" || res["rule"] == nil {
		t.Fatalf("expected mark_noise response with created rule, got %+v", res)
	}

	gotBr, _ := eng.store.GetBriefingItem(br.ID)
	if gotBr == nil || gotBr.State != BriefingStateDismissed {
		t.Fatalf("expected briefing dismissed after mark_noise, got %+v", gotBr)
	}
	rules, err := eng.store.ListTriageRules()
	if err != nil || len(rules) != 1 || rules[0].Action != TriageRuleActionNoise {
		t.Fatalf("expected 1 Stage 0 noise rule created, got %+v err=%v", rules, err)
	}
	pol := eng.readTriagePolicyMarkdownLocked()
	pinned, _ := ParseTriagePolicySections(pol)
	if len(pinned) != 1 || pinned[0] != "Never surface promotions or ads." {
		t.Fatalf("expected policy rule pinned in TRIAGE_POLICY.md, got %q", pol)
	}
	stats, err := eng.store.ComputeSourceSignalStats(30)
	if err != nil {
		t.Fatal(err)
	}
	sig := lookupPacketSourceSignal(pkt, stats)
	if sig == nil || sig.UserNoise != 1 || sig.RuleCreated != 1 || sig.SignalLabel != "low_signal" {
		t.Fatalf("expected low_signal with user_noise=1 and rule_created=1, got %+v", sig)
	}
}

func TestDropItemPrunesFactAndLinkWithoutClosingBriefing(t *testing.T) {
	t.Parallel()

	eng := openInboxTestEngine(t, &fakeDeps{})
	br, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-rolling-1",
		ChannelID: "general",
		TraceKey:  "rss:daily",
		Category:  "rss",
		Archetype: events.ArchetypeRollingDigest,
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Headline:  "Daily Reading",
		Facts:     []string{"Go GC tuning notes", "Sponsored crypto giveaway"},
		ExternalLinks: []events.EventLink{
			{Rel: "article", Provider: "rss", Label: "Go GC", URL: "https://example.org/gc"},
			{Rel: "article", Provider: "rss", Label: "Promo", URL: "https://example.org/ad"},
		},
	}, "", BriefingDigestRoleCreated)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), br.ID, DigestActionOptions{
		Action:    "drop_item",
		ItemText:  "Sponsored crypto giveaway",
		ItemURL:   "https://example.org/ad",
		ItemTitle: "Sponsored crypto giveaway",
	}); err != nil {
		t.Fatal(err)
	}

	got, err := eng.store.GetBriefingItem(br.ID)
	if err != nil || got == nil {
		t.Fatalf("expected live briefing still present, err=%v", err)
	}
	if got.State != BriefingStateActive {
		t.Fatalf("expected rolling briefing to remain active, got %s", got.State)
	}
	if len(got.Facts) != 1 || got.Facts[0] != "Go GC tuning notes" {
		t.Fatalf("expected only dropped fact removed, got %+v", got.Facts)
	}
	if len(got.ExternalLinks) != 1 || got.ExternalLinks[0].URL != "https://example.org/gc" {
		t.Fatalf("expected only dropped link removed, got %+v", got.ExternalLinks)
	}
	fb, err := eng.store.ListRecentBriefingUserFeedback(10)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(fb, "\n"), "dropped_item") {
		t.Fatalf("expected dropped_item recorded in recent user feedback, got %v", fb)
	}
}

func TestMixedDigestKeepItemIndicesFiltersExternalLinks(t *testing.T) {
	t.Parallel()

	var sawIndexedItems bool
	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		var userMsg string
		for _, m := range msgs {
			if mm, ok := m.(map[string]any); ok && mm["role"] == "user" {
				userMsg, _ = mm["content"].(string)
			}
		}
		if strings.Contains(userMsg, `"index":0`) && strings.Contains(userMsg, `"index":1`) && strings.Contains(userMsg, `"index":2`) {
			sawIndexedItems = true
		}
		var reqPayload struct {
			Packets []struct {
				DigestID string `json:"digest_id"`
			} `json:"packets"`
		}
		_ = json.Unmarshal([]byte(userMsg), &reqPayload)
		decisions := make([]map[string]any, 0, len(reqPayload.Packets))
		for _, pkt := range reqPayload.Packets {
			decisions = append(decisions, map[string]any{
				"digest_id":         pkt.DigestID,
				"action":            "create_briefing",
				"notify_mode":       "silent",
				"urgency":           "fyi",
				"priority_score":    60,
				"headline":          "Mixed digest: compilers & storage",
				"summary":           "Two relevant systems essays kept; sponsored ad dropped.",
				"facts":             []string{"Compiler pass essay", "Storage engine notes"},
				"keep_item_indices": []int{0, 2},
			})
		}
		outBytes, _ := json.Marshal(map[string]any{"decisions": decisions})
		w.Header().Set("Content-Type", "application/json")
		writeOpenRouterCompletionJSON(w, string(outBytes), "stop")
	})

	now := time.Now().UTC()
	if err := eng.routeEventIntoDigestPacket(t.Context(), eng.Config().Events, &EventContext{
		Event: events.Event{
			ID:       801,
			Type:     "rss.synced",
			Source:   "rss-sync",
			Subject:  "rss:mixed-feed",
			Title:    "Mixed reading sync",
			Severity: "info",
			Items: []events.EventItem{
				{Title: "Compiler pass", URL: "https://example.org/compiler", Source: "Systems"},
				{Title: "Buy VPN 80% off", URL: "https://ads.example.org/vpn", Source: "Sponsor"},
				{Title: "Storage engine", URL: "https://example.org/storage", Source: "DB Blog"},
			},
			TriageHints: &events.EventTriageHints{
				Category:   "rss",
				Archetype:  events.ArchetypeRollingDigest,
				RollingKey: "rss:" + now.Format("2006-01-02"),
			},
		},
		Now: now,
	}); err != nil {
		t.Fatal(err)
	}

	eng.RunTriageSweep(t.Context(), now.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})

	if !sawIndexedItems {
		t.Fatal("expected Stage 2 prompt items[] to include 0-based index fields")
	}
	board, err := eng.store.ListLiveBriefingItems("")
	if err != nil || len(board) != 1 {
		t.Fatalf("expected 1 briefing item, got len=%d err=%v", len(board), err)
	}
	urls := make(map[string]bool, len(board[0].ExternalLinks))
	for _, l := range board[0].ExternalLinks {
		urls[l.URL] = true
	}
	if !urls["https://example.org/compiler"] || !urls["https://example.org/storage"] || urls["https://ads.example.org/vpn"] {
		t.Fatalf("expected kept item URLs only without dropped ad URL, got %+v", board[0].ExternalLinks)
	}
}
