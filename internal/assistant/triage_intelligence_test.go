package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

type triageMemoryV2Fake struct {
	*fakeMemoryV2Deps
	memories string
}

func (f *triageMemoryV2Fake) MemoryTriageContext() (map[string]any, error) {
	return map[string]any{"memories": f.memories}, nil
}

func openTriageTestEngineWithLLM(t *testing.T, handler http.HandlerFunc) *Engine {
	t.Helper()
	llmSrv := httptest.NewServer(handler)
	t.Cleanup(llmSrv.Close)

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	cfg.Events.Triage.SettleTiers = []SettleTierConfig{{
		ID:                 "fast",
		Label:              "Fast",
		MatchExpr:          "true",
		DebounceSeconds:    0,
		MaxWaitSeconds:     0,
		MaxEventsPerPacket: 20,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	return eng
}

func writeOpenRouterCompletionJSON(w http.ResponseWriter, content string, finishReason string) {
	if finishReason == "" {
		finishReason = "stop"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "cmp-test",
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": finishReason,
			"message": map[string]any{
				"role":    "assistant",
				"content": content,
			},
		}},
	})
}

type capturedStage2Request struct {
	Model           string
	MaxTokens       int
	UserRaw         string
	Packets         []map[string]any
	ActiveBriefings []map[string]any
	UserContext     map[string]any
	HasUserContext  bool
}

func decodeStage2Request(r *http.Request) (capturedStage2Request, error) {
	var req struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Messages  []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return capturedStage2Request{}, err
	}
	var userRaw string
	for _, m := range req.Messages {
		if m.Role == "user" {
			userRaw = m.Content
		}
	}
	var rawMap map[string]any
	_ = json.Unmarshal([]byte(userRaw), &rawMap)
	var typed struct {
		Packets         []map[string]any `json:"packets"`
		Items           []map[string]any `json:"items"`
		ActiveBriefings []map[string]any `json:"active_briefings"`
		UserContext     map[string]any   `json:"user_context"`
	}
	_ = json.Unmarshal([]byte(userRaw), &typed)
	_, hasUC := rawMap["user_context"]
	pkts := typed.Packets
	if len(pkts) == 0 {
		pkts = typed.Items
	}
	return capturedStage2Request{
		Model:           req.Model,
		MaxTokens:       req.MaxTokens,
		UserRaw:         userRaw,
		Packets:         pkts,
		ActiveBriefings: typed.ActiveBriefings,
		UserContext:     typed.UserContext,
		HasUserContext:  hasUC,
	}, nil
}

func TestTriageUserContextAndFeedbackInjectedIntoStage2Prompt(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var captured []capturedStage2Request

	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		capReq, err := decodeStage2Request(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		captured = append(captured, capReq)
		mu.Unlock()

		decs := make([]map[string]any, 0, len(capReq.Packets))
		for _, p := range capReq.Packets {
			decs = append(decs, map[string]any{
				"digest_id": p["digest_id"],
				"action":    "noise",
				"reason":    "Filtered by user context",
			})
		}
		raw, _ := json.Marshal(map[string]any{"decisions": decs})
		writeOpenRouterCompletionJSON(w, string(raw), "stop")
	})

	v, err := eng.vault()
	if err != nil {
		t.Fatal(err)
	}
	eng.deps = &triageMemoryV2Fake{
		fakeMemoryV2Deps: &fakeMemoryV2Deps{FleetDeps: eng.deps},
		memories:         "Focus on fleet runtime bugs and database durability; ignore social announcements.",
	}
	if _, err := v.WriteFile("_agent/memory/STREAM_PREFS.md", "Drop marketing newsletters and repetitive cron status emails."); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now().UTC()
	nowISO := formatTimerUTC(t0)
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-ctx-fyi",
		Category:  "mail",
		ChannelID: "general",
		Subject:   "promo:weekly-deals",
		TraceKey:  "email:promo-deals",
		Headline:  "Weekly SaaS promotional digest",
		Severity:  "info",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Trusted:   false,
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-ctx-done",
		Category:  "slack",
		ChannelID: "general",
		Subject:   "slack:T1:C1:done",
		TraceKey:  "slack:T1:C1:done",
		Headline:  "Deploy window reminder",
		Severity:  "info",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Trusted:   true,
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-ctx-noise",
		Category:  "mail",
		ChannelID: "general",
		Subject:   "promo:flash-sale",
		TraceKey:  "email:flash-sale",
		Headline:  "Flash sale 50% off",
		Severity:  "info",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Trusted:   false,
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-ctx-open",
		Category:  "github",
		ChannelID: "general",
		Subject:   "org/app#42",
		TraceKey:  "gh:pr:org/app#42",
		Headline:  "Fix SQLite WAL lock contention",
		Severity:  "warn",
		State:     BriefingStateActive,
		Urgency:   "action",
		Trusted:   true,
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), "br-ctx-done", DigestActionOptions{
		Action:    "done",
		ChannelID: "general",
	}); err != nil {
		t.Fatalf("done failed: %v", err)
	}
	if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), "br-ctx-noise", DigestActionOptions{
		Action:        "mark_noise",
		ChannelID:     "general",
		NoiseCategory: "promo",
	}); err != nil {
		t.Fatalf("mark_noise failed: %v", err)
	}
	if _, _, err := eng.ClearLiveBriefingBoard("fyi", ""); err != nil {
		t.Fatalf("ClearLiveBriefingBoard failed: %v", err)
	}
	if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), "br-ctx-open", DigestActionOptions{
		Action:    "open_thread",
		ChannelID: "general",
	}); err != nil {
		t.Fatalf("open_thread failed: %v", err)
	}

	seedCollectingDigestPacket(t, eng, "email:marketing-1", "general", "mail", "info", "Marketing blast", "Save 20%", 101, t0.Add(-5*time.Second))
	eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})

	mu.Lock()
	if len(captured) < 1 {
		mu.Unlock()
		t.Fatalf("expected Stage 1/3 requests, got %d", len(captured))
	}
	req := captured[len(captured)-1]
	mu.Unlock()

	if !req.HasUserContext {
		t.Fatal("expected user_context field in Stage 2 request")
	}
	if mems, _ := req.UserContext["memories"].(string); !strings.Contains(mems, "database durability") {
		t.Fatalf("expected memories in user_context, got %q", mems)
	}
	if prefs, _ := req.UserContext["stream_preferences"].(string); !strings.Contains(prefs, "marketing newsletters") {
		t.Fatalf("expected stream_preferences in user_context, got %q", prefs)
	}
	fbRaw, _ := json.Marshal(req.UserContext["recent_user_feedback"])
	fbStr := string(fbRaw)
	if !strings.Contains(fbStr, "ranked_lower [low/mail]") || !strings.Contains(fbStr, "opened_thread [action/github]") {
		t.Fatalf("expected both ranked_lower and opened_thread feedback lines, got %s", fbStr)
	}
	if strings.Contains(fbStr, "Deploy window reminder") || strings.Contains(fbStr, "Weekly SaaS promotional digest") || strings.Contains(fbStr, "cleared_from_board") {
		t.Fatalf("expected done and cleared_from_board items excluded from recent_user_feedback, got %s", fbStr)
	}

	// Fresh engine with only scaffold memory and no user feedback omits user_context.
	var muEmpty sync.Mutex
	var emptyCaptured []capturedStage2Request
	engEmpty := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		capReq, _ := decodeStage2Request(r)
		muEmpty.Lock()
		emptyCaptured = append(emptyCaptured, capReq)
		muEmpty.Unlock()
		decs := make([]map[string]any, 0, len(capReq.Packets))
		for _, p := range capReq.Packets {
			decs = append(decs, map[string]any{"digest_id": p["digest_id"], "action": "noise"})
		}
		raw, _ := json.Marshal(map[string]any{"decisions": decs})
		writeOpenRouterCompletionJSON(w, string(raw), "stop")
	})
	vEmpty, err := engEmpty.vault()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vEmpty.WriteFile("_agent/memory/STREAM_PREFS.md", "# Stream Preferences\n\n---\n"); err != nil {
		t.Fatal(err)
	}
	if got := engEmpty.buildTriageUserContext(); got != nil {
		t.Fatalf("expected nil user context for scaffold-only vault memory, got %+v", got)
	}
	seedCollectingDigestPacket(t, engEmpty, "other:scaffold-check", "general", "other", "info", "Status ping", "All good", 102, t0.Add(-5*time.Second))
	engEmpty.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})

	muEmpty.Lock()
	defer muEmpty.Unlock()
	if len(emptyCaptured) < 1 {
		t.Fatalf("expected Stage 1/3 request, got %d", len(emptyCaptured))
	}
	lastEmpty := emptyCaptured[len(emptyCaptured)-1]
	if lastEmpty.HasUserContext {
		t.Fatalf("expected user_context omitted when scaffold-only and no feedback, got %+v", lastEmpty.UserContext)
	}
}

func TestTriageRichRSSPayloadSanitizationAndExternalLinks(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var captured []capturedStage2Request

	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		capReq, err := decodeStage2Request(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		captured = append(captured, capReq)
		mu.Unlock()

		decs := make([]map[string]any, 0, len(capReq.Packets))
		for _, p := range capReq.Packets {
			cat, _ := p["category"].(string)
			headline := "Weekly Team Mail Summary"
			if cat == "rss" {
				headline = "Systems Reading: SQLite WAL Tuning"
			}
			decs = append(decs, map[string]any{
				"digest_id":   p["digest_id"],
				"action":      "create_briefing",
				"notify_mode": "silent",
				"channel":     "general",
				"urgency":     "fyi",
				"headline":    headline,
				"group_label": "Reading & RSS",
			})
		}
		raw, _ := json.Marshal(map[string]any{"decisions": decs})
		writeOpenRouterCompletionJSON(w, string(raw), "stop")
	})

	t0 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	evRSS := events.Event{
		SchemaVersion: "fleet.event.v1",
		ID:            201,
		Type:          "bigboi.interest.synced",
		Kind:          "activity",
		Severity:      "info",
		Source:        "bigboi",
		Subject:       "interest:rss",
		Title:         "Interest &amp; Sync &#39;1&#39;\u200c\u200b",
		Summary:       "Synced\u200c\u200b\u00a01 article &#39;WAL&#39; &amp; locks",
		CreatedAt:     formatTimerUTC(t0),
		OccurredAt:    formatTimerUTC(t0),
		Payload: map[string]any{
			"newCount": 1,
			"sources": []any{
				map[string]any{"name": "Systems &amp; DB Blog"},
			},
			"items": []any{
				map[string]any{
					"sourceName": "Systems &amp; DB Blog",
					"title":      "SQLite &amp; Go &#39;WAL&#39;\u200c Guide",
					"summary":    "Avoid lock contention\u200b &amp; tune checkpoints",
					"url":        "https://example.com/posts/go-sqlite",
					"tags":       []any{"sqlite", "go"},
				},
			},
		},
	}
	evMail := events.Event{
		SchemaVersion: "fleet.event.v1",
		ID:            202,
		Type:          "gmail.message.received",
		Kind:          "activity",
		Severity:      "info",
		Source:        "gmail",
		Subject:       "email:thread-202",
		Title:         "Weekly &amp; Architecture Notes &#39;Q4&#39;\u200c",
		Summary:       "Preheader\u200c\u200b\u00a0padding &amp; key takeaways &#39;inside&#39;",
		CreatedAt:     formatTimerUTC(t0),
		OccurredAt:    formatTimerUTC(t0),
		Payload: map[string]any{
			"from":            "alice@example.com",
			"untrusted_event": true,
		},
	}

	eng.handleBusEventAt(t.Context(), evRSS, t0)
	eng.handleBusEventAt(t.Context(), evMail, t0)

	page, err := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var rssPkt, mailPkt *DigestPacket
	for i := range page.Items {
		switch page.Items[i].Category {
		case "rss":
			rssPkt = &page.Items[i]
		case "mail":
			mailPkt = &page.Items[i]
		}
	}
	if rssPkt == nil {
		t.Fatalf("expected ingested rss packet, got %+v", page.Items)
	}
	if mailPkt == nil {
		t.Fatalf("expected ingested mail packet, got %+v", page.Items)
	}
	if strings.Contains(rssPkt.Summary, "&amp;") || strings.Contains(rssPkt.Summary, "&#39;") || strings.Contains(rssPkt.Summary, "\u200c") || strings.Contains(rssPkt.Summary, "\u200b") {
		t.Fatalf("expected cleaned rss packet summary, got %q", rssPkt.Summary)
	}
	if !strings.Contains(rssPkt.Summary, "'WAL' & locks") {
		t.Fatalf("expected unescaped rss summary content, got %q", rssPkt.Summary)
	}
	if strings.Contains(mailPkt.Summary, "\u200c") || strings.Contains(mailPkt.Summary, "&amp;") || strings.Contains(mailPkt.Summary, "&#39;") {
		t.Fatalf("expected cleaned mail summary, got %q", mailPkt.Summary)
	}
	var foundArticleLink bool
	for _, l := range rssPkt.ExternalLinks {
		if l.URL == "https://example.com/posts/go-sqlite" {
			foundArticleLink = true
		}
	}
	if !foundArticleLink {
		t.Fatalf("expected article URL extracted onto rssPkt.ExternalLinks, got %+v", rssPkt.ExternalLinks)
	}

	eng.RunTriageSweep(t.Context(), t0.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})

	mu.Lock()
	if len(captured) < 1 {
		mu.Unlock()
		t.Fatalf("expected Stage 1/3 requests, got %d", len(captured))
	}
	req := captured[len(captured)-1]
	mu.Unlock()

	var sawRSSDetails bool
	for _, p := range req.Packets {
		if p["category"] != "rss" {
			continue
		}
		rawEvents, _ := p["events"].([]any)
		if len(rawEvents) == 0 {
			continue
		}
		reMap, _ := rawEvents[0].(map[string]any)
		det, _ := reMap["details"].(map[string]any)
		items, _ := det["items"].([]any)
		if len(items) == 0 {
			continue
		}
		item0, _ := items[0].(map[string]any)
		titleStr, _ := item0["title"].(string)
		sumStr, _ := item0["summary"].(string)
		if strings.Contains(titleStr, "<untrusted_event_data>") &&
			strings.Contains(titleStr, "SQLite & Go 'WAL' Guide") &&
			strings.Contains(sumStr, "<untrusted_event_data>") &&
			!strings.Contains(sumStr, "\u200b") {
			sawRSSDetails = true
		}
	}
	if !sawRSSDetails {
		t.Fatalf("expected cleaned, fenced RSS details.items in Stage 2 packet payload: %s", req.UserRaw)
	}

	live, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	var rssBrief *BriefingItem
	for i := range live {
		if live[i].Category == "rss" {
			rssBrief = &live[i]
		}
	}
	if rssBrief == nil {
		t.Fatalf("expected live rss briefing, got %+v", live)
	}
	if strings.Contains(rssBrief.Summary, "&amp;") || strings.Contains(rssBrief.Summary, "\u200c") {
		t.Fatalf("expected sanitized briefing summary fallback, got %q", rssBrief.Summary)
	}
	var linkPreserved bool
	for _, l := range rssBrief.ExternalLinks {
		if l.URL == "https://example.com/posts/go-sqlite" {
			linkPreserved = true
		}
	}
	if !linkPreserved {
		t.Fatalf("expected RSS article link preserved on BriefingItem, got %+v", rssBrief.ExternalLinks)
	}
}

func TestTriageIntraSweepBundleKeyAndCrossSweepRollingRSS(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var sweepNum int

	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		capReq, err := decodeStage2Request(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(capReq.Packets) == 0 {
			// Skip JEV correlation calls against /chat/completions when counting Stage 2 sweeps.
			writeOpenRouterCompletionJSON(w, `{"verdict":"none"}`, "stop")
			return
		}
		isStage1 := strings.Contains(capReq.UserRaw, `"packets"`)
		var curSweep int
		mu.Lock()
		if isStage1 {
			sweepNum++
		}
		curSweep = sweepNum
		mu.Unlock()

		var raw []byte
		if isStage1 {
			routes := make([]map[string]any, 0, len(capReq.Packets))
			if curSweep == 1 {
				for _, p := range capReq.Packets {
					routes = append(routes, map[string]any{
						"digest_id":  p["digest_id"],
						"route":      triageRouteSynthesize,
						"bundle_key": "rss-daily",
						"channel":    "general",
					})
				}
			} else {
				if len(capReq.ActiveBriefings) != 1 {
					http.Error(w, fmt.Sprintf("expected 1 active briefing on sweep 2, got %d", len(capReq.ActiveBriefings)), http.StatusInternalServerError)
					return
				}
				targetID, _ := capReq.ActiveBriefings[0]["id"].(string)
				for _, p := range capReq.Packets {
					routes = append(routes, map[string]any{
						"digest_id":          p["digest_id"],
						"route":              triageRouteSynthesize,
						"target_briefing_id": targetID,
					})
				}
			}
			raw, _ = json.Marshal(map[string]any{"routes": routes})
		} else {
			cards := make([]map[string]any, 0, len(capReq.Packets))
			if curSweep == 1 {
				for _, p := range capReq.Packets {
					cards = append(cards, map[string]any{
						"digest_id":      p["digest_id"],
						"notify_mode":    "silent",
						"urgency":        "fyi",
						"priority_score": 40,
						"headline":       "Daily AI & Systems Reading",
						"summary":        "Curated Go runtime and SQLite notes.",
						"facts":          []string{"Go GC tuning note"},
						"track_label":    "Reading & RSS",
						"group_key":      "rss",
						"group_label":    "Reading & RSS",
					})
				}
			} else {
				for _, p := range capReq.Packets {
					cards = append(cards, map[string]any{
						"digest_id":      p["digest_id"],
						"replace_facts":  true,
						"facts":          []string{"New: SQLite vector indexing post"},
						"headline":       "Daily AI & Systems Reading",
						"urgency":        "fyi",
						"priority_score": 45,
						"track_label":    "Reading & RSS",
						"notify_mode":    "silent",
					})
				}
			}
			raw, _ = json.Marshal(map[string]any{"cards": cards})
		}
		writeOpenRouterCompletionJSON(w, string(raw), "stop")
	})

	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	tier := SettleTierConfig{ID: "fast", Label: "Fast", DebounceSeconds: 0, MaxWaitSeconds: 0, MaxEventsPerPacket: 20}
	for i, subj := range []string{"interest:source:src-1", "interest:source:src-2"} {
		if _, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
			TraceKey:         subj,
			Category:         "rss",
			Subject:          subj,
			SuggestedChannel: "general",
			Title:            fmt.Sprintf("RSS Sync %d", i+1),
			Summary:          fmt.Sprintf("Raw sync %d body", i+1),
			Severity:         "info",
			Trusted:          false,
			SettleTier:       tier,
			RawEvent: DigestRawEvent{
				RawEventID: int64(301 + i),
				EventType:  "bigboi.interest.synced",
				Source:     "bigboi",
				Title:      fmt.Sprintf("RSS Sync %d", i+1),
				Summary:    fmt.Sprintf("Raw sync %d body", i+1),
				Severity:   "info",
				Trusted:    false,
				CreatedAt:  formatTimerUTC(t0),
			},
			Now: t0,
		}); err != nil {
			t.Fatal(err)
		}
	}

	eng.RunTriageSweep(t.Context(), t0.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})

	live1, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	if len(live1) != 1 {
		t.Fatalf("expected 2 intra-sweep RSS packets bundled into 1 Briefing, got %d: %+v", len(live1), live1)
	}
	br := live1[0]
	if br.GroupKey != "rss" || br.GroupLabel != "Reading & RSS" {
		t.Fatalf("expected group rss / Reading & RSS, got %q / %q", br.GroupKey, br.GroupLabel)
	}
	digests1, err := eng.store.ListBriefingDigests(br.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(digests1) != 2 {
		t.Fatalf("expected 2 linked digests on bundled briefing, got %d", len(digests1))
	}

	// Sweep 2: 3rd RSS sync arrives; update omits headline/summary and sets replace_facts=true.
	t1 := t0.Add(time.Hour)
	if _, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         "interest:source:src-3",
		Category:         "rss",
		Subject:          "interest:source:src-3",
		SuggestedChannel: "general",
		Title:            "Raw RSS feed dump header should NOT overwrite",
		Summary:          "Raw RSS unedited summary should NOT overwrite synthesis",
		Severity:         "info",
		Trusted:          false,
		SettleTier:       tier,
		RawEvent: DigestRawEvent{
			RawEventID: 303,
			EventType:  "bigboi.interest.synced",
			Source:     "bigboi",
			Title:      "Raw RSS feed dump",
			Summary:    "Raw summary",
			Severity:   "info",
			Trusted:    false,
			CreatedAt:  formatTimerUTC(t1),
		},
		Now: t1,
	}); err != nil {
		t.Fatal(err)
	}

	eng.RunTriageSweep(t.Context(), t1.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})

	live2, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	if len(live2) != 1 || live2[0].ID != br.ID {
		t.Fatalf("expected 1 rolling briefing %s, got %+v", br.ID, live2)
	}
	updated := live2[0]
	if updated.Headline != "Daily AI & Systems Reading" {
		t.Fatalf("expected existing synthesized Headline preserved, got %q", updated.Headline)
	}
	if updated.Summary != "Curated Go runtime and SQLite notes." {
		t.Fatalf("expected existing synthesized Summary preserved, got %q", updated.Summary)
	}
	if !slices.Equal(updated.Facts, []string{"New: SQLite vector indexing post"}) {
		t.Fatalf("expected replace_facts to replace stale facts, got %+v", updated.Facts)
	}
	var rssTracks int
	for _, tr := range updated.Tracks {
		if tr.Kind == "rss" {
			rssTracks++
		}
	}
	if rssTracks != 1 {
		t.Fatalf("expected existing RSS track reused (1 rss track), got %d (%+v)", rssTracks, updated.Tracks)
	}
}

func TestTriageBatchChunkingAndStrictTruncationSplitRecovery(t *testing.T) {
	t.Parallel()

	t.Run("chunking_8_plus_2_refreshes_board", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var batchSizes []int
		var secondBatchBoardCount int

		eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
			capReq, err := decodeStage2Request(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if len(capReq.Packets) == 0 {
				writeOpenRouterCompletionJSON(w, `{"verdict":"none"}`, "stop")
				return
			}
			isStage1 := strings.Contains(capReq.UserRaw, `"packets"`)
			if isStage1 {
				mu.Lock()
				batchSizes = append(batchSizes, len(capReq.Packets))
				if len(batchSizes) == 2 {
					secondBatchBoardCount = len(capReq.ActiveBriefings)
				}
				mu.Unlock()

				routes := make([]map[string]any, 0, len(capReq.Packets))
				for _, p := range capReq.Packets {
					routes = append(routes, map[string]any{
						"digest_id": p["digest_id"],
						"route":     triageRouteSynthesize,
						"channel":   "general",
					})
				}
				raw, _ := json.Marshal(map[string]any{"routes": routes})
				writeOpenRouterCompletionJSON(w, string(raw), "stop")
				return
			}
			cards := make([]map[string]any, 0, len(capReq.Packets))
			for _, p := range capReq.Packets {
				cards = append(cards, map[string]any{
					"digest_id":      p["digest_id"],
					"notify_mode":    "silent",
					"urgency":        "fyi",
					"priority_score": 40,
					"headline":       fmt.Sprintf("Synthesized %v", p["digest_id"]),
					"summary":        "Concise briefing summary",
				})
			}
			raw, _ := json.Marshal(map[string]any{"cards": cards})
			writeOpenRouterCompletionJSON(w, string(raw), "stop")
		})

		t0 := time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)
		for i := range 10 {
			seedCollectingDigestPacket(
				t, eng,
				fmt.Sprintf("infra:host-%02d", i),
				"general", "infra", "info",
				fmt.Sprintf("Host %d check", i), "Check ok",
				int64(400+i), t0.Add(time.Duration(i)*time.Millisecond),
			)
		}

		eng.RunTriageSweep(t.Context(), t0.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})

		mu.Lock()
		gotSizes := slices.Clone(batchSizes)
		gotBoard2 := secondBatchBoardCount
		mu.Unlock()

		if !slices.Equal(gotSizes, []int{8, 2}) {
			t.Fatalf("expected sequential Stage 2 batch sizes [8 2], got %v", gotSizes)
		}
		if gotBoard2 != 8 {
			t.Fatalf("expected batch 2 to see 8 briefings created by batch 1, got %d", gotBoard2)
		}
		live, err := eng.store.ListLiveBriefingItems("")
		if err != nil {
			t.Fatal(err)
		}
		if len(live) != 10 {
			t.Fatalf("expected 10 live briefings after 2 chunks, got %d", len(live))
		}
	})

	t.Run("truncation_splits_4_into_2_plus_2_without_fallback", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var callSizes []int
		var fourMaxTokens []int

		eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
			capReq, err := decodeStage2Request(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if len(capReq.Packets) == 0 {
				writeOpenRouterCompletionJSON(w, `{"verdict":"none"}`, "stop")
				return
			}
			isStage1 := strings.Contains(capReq.UserRaw, `"packets"`)
			if isStage1 {
				mu.Lock()
				callSizes = append(callSizes, len(capReq.Packets))
				if len(capReq.Packets) == 4 {
					fourMaxTokens = append(fourMaxTokens, capReq.MaxTokens)
				}
				mu.Unlock()

				if len(capReq.Packets) == 4 {
					writeOpenRouterCompletionJSON(w, `{"routes":[{"digest_id":"partial"`, "length")
					return
				}
				routes := make([]map[string]any, 0, len(capReq.Packets))
				for _, p := range capReq.Packets {
					routes = append(routes, map[string]any{
						"digest_id": p["digest_id"],
						"route":     triageRouteSynthesize,
						"channel":   "general",
					})
				}
				raw, _ := json.Marshal(map[string]any{"routes": routes})
				writeOpenRouterCompletionJSON(w, string(raw), "stop")
				return
			}
			cards := make([]map[string]any, 0, len(capReq.Packets))
			for _, p := range capReq.Packets {
				cards = append(cards, map[string]any{
					"digest_id":      p["digest_id"],
					"notify_mode":    "silent",
					"urgency":        "fyi",
					"priority_score": 40,
					"headline":       "Synthesized split card",
					"summary":        "Recovered cleanly from truncation split.",
				})
			}
			raw, _ := json.Marshal(map[string]any{"cards": cards})
			writeOpenRouterCompletionJSON(w, string(raw), "stop")
		})

		t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
		pktIDs := make([]string, 0, 4)
		for i := range 4 {
			pkt := seedCollectingDigestPacket(
				t, eng,
				fmt.Sprintf("other:split-%d", i),
				"general", "other", "info",
				fmt.Sprintf("Raw title %d", i), fmt.Sprintf("Raw body %d", i),
				int64(450+i), t0.Add(time.Duration(i)*time.Millisecond),
			)
			pktIDs = append(pktIDs, pkt.ID)
		}

		eng.RunTriageSweep(t.Context(), t0.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})

		mu.Lock()
		gotSizes := slices.Clone(callSizes)
		gotFourMax := slices.Clone(fourMaxTokens)
		mu.Unlock()
		if !slices.Equal(gotFourMax, []int{2160, 4320}) {
			t.Fatalf("expected length-retry max_tokens [2160 4320] before split, got %v", gotFourMax)
		}
		if !slices.Equal(gotSizes, []int{4, 4, 2, 2}) {
			t.Fatalf("expected length-retry then split-retry call sizes [4 4 2 2], got %v", gotSizes)
		}

		for _, id := range pktIDs {
			got, gErr := eng.store.GetDigestPacket(id)
			if gErr != nil || got == nil {
				t.Fatalf("missing packet %s: %v", id, gErr)
			}
			if got.PacketState != PacketStateTriaged || !strings.HasPrefix(got.TriageActor, ActorTypeLLM+":") {
				t.Fatalf("expected packet %s triaged by LLM without fallback, got state=%s actor=%s outcome=%s", id, got.PacketState, got.TriageActor, got.TriageOutcome)
			}
		}
		live, err := eng.store.ListLiveBriefingItems("")
		if err != nil {
			t.Fatal(err)
		}
		if len(live) != 4 {
			t.Fatalf("expected 4 synthesized briefings, got %d", len(live))
		}
		for _, b := range live {
			if b.Headline != "Synthesized split card" {
				t.Fatalf("expected LLM synthesized headline, got fallback/other %q", b.Headline)
			}
		}
	})
}

func TestTriageAbsorbFragmentedBriefingsAndSafetyGuardrails(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var targetUpdateBriefing string
	var absorbList []string

	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		capReq, err := decodeStage2Request(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		curTarget := targetUpdateBriefing
		curAbsorb := slices.Clone(absorbList)
		mu.Unlock()

		var raw []byte
		if strings.Contains(capReq.UserRaw, `"packets"`) {
			routes := make([]map[string]any, 0, len(capReq.Packets))
			for _, p := range capReq.Packets {
				r := map[string]any{
					"digest_id":          p["digest_id"],
					"route":              triageRouteSynthesize,
					"target_briefing_id": curTarget,
					"channel":            "general",
				}
				if len(curAbsorb) > 0 {
					r["absorb_briefing_ids"] = curAbsorb
				}
				routes = append(routes, r)
			}
			raw, _ = json.Marshal(map[string]any{"routes": routes})
		} else {
			cards := make([]map[string]any, 0, len(capReq.Packets))
			for _, p := range capReq.Packets {
				cards = append(cards, map[string]any{
					"digest_id":      p["digest_id"],
					"notify_mode":    "silent",
					"urgency":        "fyi",
					"priority_score": 45,
					"headline":       "Consolidated RSS Reading",
					"summary":        "Merged fragmented feeds cleanly.",
				})
			}
			raw, _ = json.Marshal(map[string]any{"cards": cards})
		}
		writeOpenRouterCompletionJSON(w, string(raw), "stop")
	})

	t0 := time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC)
	nowISO := formatTimerUTC(t0)

	br1, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-rss-1",
		Category:  "rss",
		ChannelID: "general",
		Subject:   "interest:rss:1",
		TraceKey:  "interest:rss:1",
		Headline:  "Feed A fragment",
		Summary:   "Feed A summary",
		Severity:  "info",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Trusted:   false,
		GroupKey:  "rss",
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	br2, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-rss-2",
		Category:  "rss",
		ChannelID: "general",
		Subject:   "interest:rss:2",
		TraceKey:  "interest:rss:2",
		Headline:  "Feed B fragment",
		Summary:   "Feed B summary",
		Severity:  "info",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Trusted:   false,
		GroupKey:  "rss",
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	brExcluded, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-rss-excl",
		Category:  "rss",
		ChannelID: "general",
		Subject:   "interest:rss:excluded",
		TraceKey:  "interest:rss:excluded",
		Headline:  "Excluded RSS briefing",
		Summary:   "Must stay separate",
		Severity:  "info",
		State:     BriefingStateActive,
		Urgency:   "fyi",
		Trusted:   false,
		GroupKey:  "rss",
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	brTrusted, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-trusted-pr",
		Category:  "github",
		ChannelID: "general",
		Subject:   "github:org/app#99",
		TraceKey:  "gh:pr:org/app#99",
		Headline:  "Trusted PR #99",
		Summary:   "Verified repository PR",
		Severity:  "warn",
		State:     BriefingStateActive,
		Urgency:   "action",
		Trusted:   true,
		CreatedAt: nowISO,
		UpdatedAt: nowISO,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.store.RecordBriefingExclusion(br1.TraceKey, brExcluded.TraceKey, "user_split"); err != nil {
		t.Fatal(err)
	}

	// Step A: Update br1 with 3rd untrusted RSS packet requesting absorb of br2, brExcluded, and brTrusted.
	mu.Lock()
	targetUpdateBriefing = br1.ID
	absorbList = []string{br2.ID, brExcluded.ID, brTrusted.ID}
	mu.Unlock()

	tier := SettleTierConfig{ID: "fast", Label: "Fast", DebounceSeconds: 0, MaxWaitSeconds: 0, MaxEventsPerPacket: 20}
	if _, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         "interest:rss:3",
		Category:         "rss",
		Subject:          "interest:rss:3",
		SuggestedChannel: "general",
		Title:            "RSS Sync 3",
		Summary:          "New RSS sync item",
		Severity:         "info",
		Trusted:          false,
		SettleTier:       tier,
		RawEvent: DigestRawEvent{
			RawEventID: 501,
			EventType:  "bigboi.interest.synced",
			Source:     "bigboi",
			Title:      "RSS Sync 3",
			Summary:    "New RSS sync item",
			Severity:   "info",
			Trusted:    false,
			CreatedAt:  nowISO,
		},
		Now: t0,
	}); err != nil {
		t.Fatal(err)
	}

	eng.RunTriageSweep(t.Context(), t0.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})

	gotBr1, _ := eng.store.GetBriefingItem(br1.ID)
	gotBr2, _ := eng.store.GetBriefingItem(br2.ID)
	gotExcl, _ := eng.store.GetBriefingItem(brExcluded.ID)
	gotTrusted, _ := eng.store.GetBriefingItem(brTrusted.ID)

	if gotBr1 == nil || gotBr1.State != BriefingStateActive || gotBr1.Headline != "Consolidated RSS Reading" {
		t.Fatalf("expected br1 consolidated active, got %+v", gotBr1)
	}
	if gotBr2 == nil || gotBr2.State == BriefingStateActive {
		t.Fatalf("expected fragmented br2 absorbed out of active board, got %+v", gotBr2)
	}
	if gotExcl == nil || gotExcl.State != BriefingStateActive {
		t.Fatalf("expected excluded briefing brExcluded NOT absorbed, got %+v", gotExcl)
	}
	if gotTrusted == nil || gotTrusted.State != BriefingStateActive {
		t.Fatalf("expected trusted briefing brTrusted NOT absorbed by untrusted packet, got %+v", gotTrusted)
	}

	// Step B: Untrusted packet directly attempts update_briefing onto trusted brTrusted;
	// UntrustedSemanticSuggestOnly must block direct mutation and record a suggestion instead.
	mu.Lock()
	targetUpdateBriefing = brTrusted.ID
	absorbList = nil
	mu.Unlock()

	t1 := t0.Add(time.Minute)
	if _, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         "interest:rss:untrusted-attack",
		Category:         "rss",
		Subject:          "interest:rss:untrusted-attack",
		SuggestedChannel: "general",
		Title:            "Untrusted mention of PR #99",
		Summary:          "Third-party blog referencing org/app#99",
		Severity:         "info",
		Trusted:          false,
		SettleTier:       tier,
		RawEvent: DigestRawEvent{
			RawEventID: 502,
			EventType:  "bigboi.interest.synced",
			Source:     "bigboi",
			Title:      "Untrusted mention of PR #99",
			Summary:    "Third-party blog referencing org/app#99",
			Severity:   "info",
			Trusted:    false,
			CreatedAt:  formatTimerUTC(t1),
		},
		Now: t1,
	}); err != nil {
		t.Fatal(err)
	}

	eng.RunTriageSweep(t.Context(), t1.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})

	gotTrustedAfter, _ := eng.store.GetBriefingItem(brTrusted.ID)
	if gotTrustedAfter == nil || gotTrustedAfter.Headline != "Trusted PR #99" {
		t.Fatalf("expected brTrusted headline untouched by untrusted update_briefing, got %+v", gotTrustedAfter)
	}
	liveAfter, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	var sawSuggestedToTrusted bool
	for _, b := range liveAfter {
		if b.TraceKey == "interest:rss:untrusted-attack" {
			for _, sug := range b.SuggestedLinks {
				if sug.TargetBriefingID == brTrusted.ID {
					sawSuggestedToTrusted = true
				}
			}
		}
	}
	if !sawSuggestedToTrusted {
		t.Fatalf("expected untrusted target update downgraded to link suggestion toward %s, live=%+v", brTrusted.ID, liveAfter)
	}
}

func TestTriageCompactionFallbackToTriageModel(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var requestedModels []string

	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		requestedModels = append(requestedModels, req.Model)
		mu.Unlock()

		if req.Model == "google/gemini-2.5-flash" {
			http.Error(w, `{"error":{"message":"No endpoints found matching your data policy"}}`, http.StatusNotFound)
			return
		}
		writeOpenRouterCompletionJSON(w, `{"headline":"Compacted RSS Digest","facts":["Key Go 1.25 improvement"],"open_loops":[],"actors":["bigboi"],"signal_hint":"medium"}`, "stop")
	})

	cfg := eng.Config()
	cfg.Events.Triage.CompactionMode = CompactionModeAlways
	cfg.Events.Triage.CompactionModel = "google/gemini-2.5-flash"
	cfg.Events.Triage.Model = "deepseek/deepseek-v4.1-flash-1214"
	cfg.Events.Triage.CompactMinEvents = 2
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	cfg = eng.Config()

	t0 := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	var pkt DigestPacket
	var err error
	for i := range 3 {
		pkt = seedCollectingDigestPacket(
			t, eng,
			"interest:rss:compact",
			"general", "rss", "info",
			"RSS Batch", fmt.Sprintf("Article %d notes", i+1),
			int64(601+i), t0.Add(time.Duration(i)*time.Second),
		)
	}

	loadedPkt, gErr := eng.store.GetDigestPacket(pkt.ID)
	if gErr != nil || loadedPkt == nil || len(loadedPkt.RawEvents) != 3 {
		t.Fatalf("expected packet with 3 raw events loaded, got pkt=%+v err=%v", loadedPkt, gErr)
	}
	_, summary, ok := eng.compactDigestPacketOnDemand(t.Context(), cfg, cfg.Events.Triage, loadedPkt)
	if !ok || summary == nil {
		t.Fatalf("expected compaction fallback to succeed, got ok=%v summary=%+v err=%v", ok, summary, err)
	}
	if summary.Headline != "Compacted RSS Digest" {
		t.Fatalf("unexpected compacted headline: %q", summary.Headline)
	}
	mu.Lock()
	gotModels := slices.Clone(requestedModels)
	mu.Unlock()
	if !slices.Equal(gotModels, []string{"google/gemini-2.5-flash", "deepseek/deepseek-v4.1-flash-1214"}) {
		t.Fatalf("expected compaction fallback model sequence [google/gemini-2.5-flash deepseek/deepseek-v4.1-flash-1214], got %v", gotModels)
	}
}

func TestBriefingGroupKeyNormalizationLegacyTraceKeys(t *testing.T) {
	t.Parallel()

	eng := openInboxTestEngine(t, &fakeDeps{})
	nowISO := formatTimerUTC(time.Now().UTC())

	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:         "br-legacy-rss",
		Category:   "other",
		ChannelID:  "general",
		Subject:    "interest:source:src-123",
		TraceKey:   "interest:source:src-123",
		Headline:   "Systems Reading",
		Severity:   "info",
		State:      BriefingStateActive,
		Urgency:    "fyi",
		GroupKey:   "bigboi.interest.synced:src-123",
		GroupLabel: "bigboi.interest.synced:src-123",
		CreatedAt:  nowISO,
		UpdatedAt:  nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:         "br-legacy-mail",
		Category:   "mail",
		ChannelID:  "general",
		Subject:    "email:thread:abc",
		TraceKey:   "email:thread:abc",
		Headline:   "Quarterly Roadmap Email",
		Severity:   "info",
		State:      BriefingStateActive,
		Urgency:    "fyi",
		GroupKey:   "email:thread:abc",
		GroupLabel: "email:thread:abc",
		CreatedAt:  nowISO,
		UpdatedAt:  nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}

	live, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]BriefingItem, len(live))
	for _, item := range live {
		byID[item.ID] = item
	}
	rssItem, ok := byID["br-legacy-rss"]
	if !ok {
		t.Fatalf("missing br-legacy-rss in live board: %+v", live)
	}
	if rssItem.GroupKey != "rss" || rssItem.GroupLabel != "Reading & RSS" {
		t.Fatalf("expected legacy RSS group key/label normalized to rss / Reading & RSS, got %q / %q", rssItem.GroupKey, rssItem.GroupLabel)
	}
	mailItem, ok := byID["br-legacy-mail"]
	if !ok {
		t.Fatalf("missing br-legacy-mail in live board: %+v", live)
	}
	if mailItem.GroupKey != "mail" || mailItem.GroupLabel != "Mail" {
		t.Fatalf("expected legacy mail group key/label normalized to mail / Mail, got %q / %q", mailItem.GroupKey, mailItem.GroupLabel)
	}
}
