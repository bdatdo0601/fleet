package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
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
		Action:        "rank_lower",
		NoiseCategory: "promo",
		PolicyRule:    "Rank promotions and ads as low priority.",
		MuteSource:    true, // ignored — muting removed
	})
	if err != nil {
		t.Fatal(err)
	}
	if res["action"] != "rank_lower" || res["rule"] != nil {
		t.Fatalf("expected rank_lower response without creating a mute rule, got %+v", res)
	}

	gotBr, _ := eng.store.GetBriefingItem(br.ID)
	if gotBr == nil || gotBr.Urgency != "low" || gotBr.PriorityScore != 15 {
		t.Fatalf("expected briefing ranked low (score=15) after rank_lower, got %+v", gotBr)
	}
	rules, err := eng.store.ListTriageRules()
	if err != nil || len(rules) != 0 {
		t.Fatalf("expected 0 Stage 0 mute rules created, got %+v err=%v", rules, err)
	}
	pol := eng.readTriagePolicyMarkdownLocked()
	pinned, _ := ParseTriagePolicySections(pol)
	if len(pinned) != 1 || pinned[0] != "Rank promotions and ads as low priority." {
		t.Fatalf("expected policy rule pinned in TRIAGE_POLICY.md, got %q", pol)
	}
	stats, err := eng.store.ComputeSourceSignalStats(30)
	if err != nil {
		t.Fatal(err)
	}
	sig := lookupPacketSourceSignal(pkt, stats)
	if sig == nil || sig.RankedLower != 1 || sig.SignalLabel != "low_signal" {
		t.Fatalf("expected low_signal with ranked_lower=1, got %+v", sig)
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
			Items []struct {
				DigestID string `json:"digest_id"`
			} `json:"items"`
		}
		_ = json.Unmarshal([]byte(userMsg), &reqPayload)
		var outBytes []byte
		if len(reqPayload.Packets) > 0 {
			routes := make([]map[string]any, 0, len(reqPayload.Packets))
			for _, pkt := range reqPayload.Packets {
				routes = append(routes, map[string]any{
					"digest_id": pkt.DigestID,
					"route":     triageRouteSynthesize,
					"channel":   "general",
				})
			}
			outBytes, _ = json.Marshal(map[string]any{"routes": routes})
		} else {
			cards := make([]map[string]any, 0, len(reqPayload.Items))
			for _, pkt := range reqPayload.Items {
				cards = append(cards, map[string]any{
					"digest_id":         pkt.DigestID,
					"notify_mode":       "silent",
					"urgency":           "fyi",
					"priority_score":    60,
					"headline":          "Mixed digest: compilers & storage",
					"summary":           "Two relevant systems essays kept; sponsored ad dropped.",
					"facts":             []string{"Compiler pass essay", "Storage engine notes"},
					"keep_item_indices": []int{0, 2},
				})
			}
			outBytes, _ = json.Marshal(map[string]any{"cards": cards})
		}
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

func TestBriefingDoneIsReadAckAndFutureEventResurfaces(t *testing.T) {
	t.Parallel()

	var (
		mu          sync.Mutex
		capturedSys string
		capturedReq capturedStage2Request
		sawReq      bool
	)
	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var sysMsg, userRaw string
		for _, m := range body.Messages {
			switch m.Role {
			case "system":
				sysMsg = m.Content
			case "user":
				userRaw = m.Content
			}
		}
		var parsed struct {
			Packets []map[string]any `json:"packets"`
			Items   []map[string]any `json:"items"`
		}
		_ = json.Unmarshal([]byte(userRaw), &parsed)
		if len(parsed.Packets) == 0 && len(parsed.Items) == 0 {
			writeOpenRouterCompletionJSON(w, `{"verdict":"none"}`, "stop")
			return
		}
		var outBytes []byte
		if len(parsed.Packets) > 0 {
			mu.Lock()
			capturedReq = capturedStage2Request{UserRaw: userRaw, Packets: parsed.Packets}
			sawReq = true
			mu.Unlock()
			routes := make([]map[string]any, 0, len(parsed.Packets))
			for _, p := range parsed.Packets {
				routes = append(routes, map[string]any{
					"digest_id": p["digest_id"],
					"route":     triageRouteSynthesize,
					"channel":   "general",
				})
			}
			outBytes, _ = json.Marshal(map[string]any{"routes": routes})
		} else {
			mu.Lock()
			capturedSys = sysMsg
			mu.Unlock()
			cards := make([]map[string]any, 0, len(parsed.Items))
			for _, p := range parsed.Items {
				cards = append(cards, map[string]any{
					"digest_id":      p["digest_id"],
					"notify_mode":    "notify",
					"urgency":        "action",
					"priority_score": 78,
					"headline":       "Alice replied in #eng with follow-up",
					"summary":        "A new reply arrived after you acknowledged the earlier card.",
				})
			}
			outBytes, _ = json.Marshal(map[string]any{"cards": cards})
		}
		w.Header().Set("Content-Type", "application/json")
		writeOpenRouterCompletionJSON(w, string(outBytes), "stop")
	})

	now := time.Now().UTC()
	var lastTraceKey string
	for i := range 6 {
		tk := fmt.Sprintf("slack:team1:c_eng:%d", i+1)
		lastTraceKey = tk
		br, err := eng.store.CreateBriefingItem(BriefingItem{
			ID:        fmt.Sprintf("br-ack-%d", i+1),
			ChannelID: "general",
			TraceKey:  tk,
			Category:  "slack",
			Subject:   "slack:team1:c_eng",
			State:     BriefingStateActive,
			Urgency:   "fyi",
			Headline:  fmt.Sprintf("Thread update %d", i+1),
			CreatedAt: formatTimerUTC(now),
			UpdatedAt: formatTimerUTC(now),
		}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), br.ID, DigestActionOptions{
			Action: "done",
		}); err != nil {
			t.Fatal(err)
		}
	}

	stats, err := eng.store.ComputeSourceSignalStats(30)
	if err != nil {
		t.Fatal(err)
	}
	sig := lookupPacketSourceSignal(DigestPacket{Category: "slack", TraceKey: lastTraceKey}, stats)
	if sig == nil || sig.Done != 6 || sig.DismissRate != 0 || sig.SignalLabel != "neutral" {
		t.Fatalf("expected Done=6 with DismissRate=0 and neutral signal, got %+v", sig)
	}
	fb, err := eng.store.ListRecentBriefingUserFeedback(20)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(fb, "\n"), "Thread update") {
		t.Fatalf("expected done items excluded from ListRecentBriefingUserFeedback, got %v", fb)
	}
	cnt, err := eng.store.CountRecentUserDecisions(30)
	if err != nil || cnt != 0 {
		t.Fatalf("expected CountRecentUserDecisions=0 after 6 Done clicks, got %d err=%v", cnt, err)
	}
	overview, err := eng.GetTriageIntelligenceOverview(30)
	if err != nil || overview.Policy.NeedsDistill {
		t.Fatalf("expected NeedsDistill=false after 6 Done clicks, got %+v err=%v", overview.Policy, err)
	}

	// ClearLiveBriefingBoard transitions items to BriefingStateResolved (read ack) and excludes from feedback.
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-clear-ack",
		ChannelID: "general",
		TraceKey:  "slack:team1:c_clear",
		Category:  "slack",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Headline:  "Board clear item",
		CreatedAt: formatTimerUTC(now),
		UpdatedAt: formatTimerUTC(now),
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.ClearLiveBriefingBoard("fyi", ""); err != nil {
		t.Fatal(err)
	}
	clearedBr, err := eng.store.GetBriefingItem("br-clear-ack")
	if err != nil || clearedBr == nil || clearedBr.State != BriefingStateAcknowledged {
		t.Fatalf("expected ClearLiveBriefingBoard to acknowledge as caught-up, got %+v err=%v", clearedBr, err)
	}
	if got := buildPriorClosedBriefingView(clearedBr)["closure_kind"]; got != "user_acknowledged" {
		t.Fatalf("expected closure_kind=user_acknowledged for board clear, got %v", got)
	}
	fbAfterClear, _ := eng.store.ListRecentBriefingUserFeedback(20)
	if strings.Contains(strings.Join(fbAfterClear, "\n"), "Board clear item") {
		t.Fatalf("expected cleared item excluded from feedback, got %v", fbAfterClear)
	}

	// Legacy dismissed row with resolved_by="user" & reason="cleared_from_board" stays user_acknowledged and excluded.
	legacyBr, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-legacy-clear",
		ChannelID: "general",
		TraceKey:  "slack:team1:c_legacy",
		Category:  "slack",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Headline:  "Legacy cleared card",
		CreatedAt: formatTimerUTC(now),
		UpdatedAt: formatTimerUTC(now),
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	legacyClosed, err := eng.store.ResolveBriefingItem(legacyBr.ID, BriefingStateDismissed, "user", "cleared_from_board", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := buildPriorClosedBriefingView(&legacyClosed)["closure_kind"]; got != "user_acknowledged" {
		t.Fatalf("expected legacy cleared_from_board classified as user_acknowledged, got %v", got)
	}
	fbAfterLegacy, _ := eng.store.ListRecentBriefingUserFeedback(20)
	if strings.Contains(strings.Join(fbAfterLegacy, "\n"), "Legacy cleared card") {
		t.Fatalf("expected legacy cleared_from_board excluded from feedback, got %v", fbAfterLegacy)
	}

	// Legacy mark_noise aliases to rank_lower: card stays active as low priority instead of dismissing.
	noiseBr, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-noise-explicit",
		ChannelID: "general",
		TraceKey:  "mail:ads:1",
		Category:  "mail",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Headline:  "Newsletter promo",
		CreatedAt: formatTimerUTC(now),
		UpdatedAt: formatTimerUTC(now),
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), noiseBr.ID, DigestActionOptions{
		Action:        "mark_noise",
		NoiseCategory: "promo",
	}); err != nil {
		t.Fatal(err)
	}
	rankedNoise, _ := eng.store.GetBriefingItem(noiseBr.ID)
	if rankedNoise == nil || rankedNoise.State != BriefingStateActive || rankedNoise.Urgency != "low" || rankedNoise.PriorityScore != 15 {
		t.Fatalf("expected mark_noise briefing kept active as low priority (15), got %+v", rankedNoise)
	}
	fbAfterRank, _ := eng.store.ListRecentBriefingUserFeedback(20)
	if !strings.Contains(strings.Join(fbAfterRank, "\n"), "ranked_lower [low/mail]") {
		t.Fatalf("expected ranked_lower feedback for mark_noise alias, got %v", fbAfterRank)
	}

	// New event on the same trace_key as a Done briefing resurfaces cleanly with user_acknowledged context.
	seedCollectingDigestPacket(t, eng, lastTraceKey, "general", "slack", "warn", "Alice follow-up", "Can you take a look again?", 999, now.Add(time.Minute))
	eng.RunTriageSweep(t.Context(), now.Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})

	mu.Lock()
	defer mu.Unlock()
	if !sawReq {
		t.Fatal("expected Stage 2 request for follow-up event after Done")
	}
	if !strings.Contains(capturedSys, `closure_kind="user_acknowledged"`) || !strings.Contains(capturedSys, "read acknowledgment") {
		t.Fatalf("expected system prompt to document user_acknowledged read acknowledgment, got %s", capturedSys)
	}
	pkt0 := capturedReq.Packets[0]
	priorView, _ := pkt0["prior_closed_briefing"].(map[string]any)
	if priorView["closure_kind"] != "user_acknowledged" {
		t.Fatalf("expected prior_closed_briefing.closure_kind=user_acknowledged, got %+v", priorView)
	}
	sigView, _ := pkt0["source_signal"].(map[string]any)
	if sigView["signal_label"] != "neutral" || sigView["dismiss_rate"] != float64(0) {
		t.Fatalf("expected neutral source_signal with dismiss_rate=0, got %+v", sigView)
	}
	live, err := eng.store.ListLiveBriefingItems("")
	if err != nil || len(live) != 2 || live[0].TraceKey != lastTraceKey || live[1].ID != noiseBr.ID {
		t.Fatalf("expected new event to resurface as live briefing, got %+v err=%v", live, err)
	}
}
