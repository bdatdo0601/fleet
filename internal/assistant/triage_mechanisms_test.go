package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func TestStreamProfilePrecedenceMatchingAndRollingKeys(t *testing.T) {
	t.Parallel()

	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{
			Plugins: []plugins.Manifest{
				{
					Name:    "hackernews",
					Version: "1.0.0",
					Events: &plugins.EventsConfig{
						StreamProfiles: []events.StreamProfile{
							{
								ID:                 "hackernews",
								Category:           "hackernews",
								Label:              "Hacker News",
								Archetype:          events.ArchetypeRollingDigest,
								GroupKey:           "hackernews",
								GroupLabel:         "Hacker News",
								TrackKind:          "hn",
								TrackBadge:         "HN",
								RollingKeyTemplate: "hn:{date}",
								MatchTypePrefixes:  []string{"hn."},
								SkipJevCorrelation: true,
							},
						},
					},
				},
			},
		}, nil
	})
	if err := eng.ReloadPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}

	cfg := eng.Config()
	cfg.Events.Triage.StreamProfiles = []events.StreamProfile{
		{
			ID:                 "hackernews",
			Category:           "hackernews",
			Label:              "HN Top Stories",
			Archetype:          events.ArchetypeRollingDigest,
			GroupKey:           "hn-custom",
			GroupLabel:         "HN Custom",
			TrackKind:          "hn",
			TrackBadge:         "HN+",
			RollingKeyTemplate: "hn-custom:{date}",
			FYITTLHours:        48,
			MatchTypePrefixes:  []string{"hn."},
			SkipJevCorrelation: true,
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	profiles := eng.ResolveStreamProfiles()
	hnProf := MatchStreamProfileByCategory("hackernews", profiles)
	if hnProf.Label != "HN Top Stories" || hnProf.TrackBadge != "HN+" || hnProf.Source != "user" {
		t.Fatalf("expected user override precedence over plugin profile, got %+v", hnProf)
	}

	matched := MatchStreamProfileForEvent(events.Event{Type: "hn.story"}, profiles)
	if matched.Category != "hackernews" {
		t.Fatalf("expected hn.story to match hackernews profile, got %+v", matched)
	}

	fixedTime := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
	rk := ResolveRollingKey(matched, nil, DigestPacket{Category: "hackernews"}, fixedTime)
	if rk != "hn-custom:2026-12-18" {
		t.Fatalf("unexpected rolling key: %q", rk)
	}
	if gotBadge := TrackKindBadgeLabel("hn", profiles); gotBadge != "HN+" {
		t.Fatalf("expected plugin/user TrackKindBadgeLabel 'HN+', got %q", gotBadge)
	}
}

func TestSourcePrecisionStatsAndLookup(t *testing.T) {
	t.Parallel()

	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()

	// 1. High-signal feed: 2 surfaced, 1 opened -> 50% engagement -> high_signal.
	for i := range 2 {
		tk := "rss:goodblog.dev:post-" + string(rune('1'+i))
		pkt, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
			TraceKey:   tk,
			Category:   "rss",
			Subject:    "rss:goodblog",
			Title:      "Good technical essay",
			SettleTier: SettleTierConfig{ID: "fast", Label: "Fast", MaxEventsPerPacket: 5},
			Now:        now,
			RawEvent: DigestRawEvent{
				RawEventID: int64(100 + i),
				EventType:  "rss.synced",
				Source:     "rss",
				Title:      "Good technical essay",
				CreatedAt:  now.Format(time.RFC3339),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		br, err := eng.store.CreateBriefingItem(BriefingItem{
			ID:        "br-good-" + string(rune('1'+i)),
			ChannelID: "general",
			TraceKey:  tk,
			Category:  "rss",
			State:     BriefingStateActive,
			Urgency:   "fyi",
			Headline:  "Good technical essay",
		}, pkt.ID, BriefingDigestRoleCreated)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := eng.store.RecordEventDecision(EventDecision{
				BriefingID: br.ID,
				DigestID:   pkt.ID,
				Stage:      DecisionStageUser,
				Outcome:    "open_thread",
				ActorType:  ActorTypeUser,
				ActorID:    "user",
				CreatedAt:  now.Format(time.RFC3339),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// 2. Low-signal noisy feed: 3 surfaced, 1 dropped as noise, 0 opened, 1 snoozed + 1 resolved -> low_signal.
	for i := range 4 {
		tk := "rss:noisefeed.io:item-" + string(rune('1'+i))
		pkt, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
			TraceKey:   tk,
			Category:   "rss",
			Subject:    "rss:noisefeed",
			Title:      "Marketing promo",
			SettleTier: SettleTierConfig{ID: "fast", Label: "Fast", MaxEventsPerPacket: 5},
			Now:        now,
			RawEvent: DigestRawEvent{
				RawEventID: int64(200 + i),
				EventType:  "rss.synced",
				Source:     "rss",
				Title:      "Marketing promo",
				CreatedAt:  now.Format(time.RFC3339),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			if err := eng.store.CommitDigestTriageOutcome(pkt.ID, TriageOutcomeDigestOnly, "", "llm:test", "marketing digest only", now.Format(time.RFC3339)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		br, err := eng.store.CreateBriefingItem(BriefingItem{
			ID:        "br-noise-" + string(rune('1'+i)),
			ChannelID: "general",
			TraceKey:  tk,
			Category:  "rss",
			State:     BriefingStateActive,
			Urgency:   "fyi",
			Headline:  "Marketing promo",
		}, pkt.ID, BriefingDigestRoleCreated)
		if err != nil {
			t.Fatal(err)
		}
		outcome := "resolved"
		if i == 0 {
			outcome = "snoozed"
		}
		if _, err := eng.store.RecordEventDecision(EventDecision{
			BriefingID: br.ID,
			DigestID:   pkt.ID,
			Stage:      DecisionStageUser,
			Outcome:    outcome,
			ActorType:  ActorTypeUser,
			ActorID:    "user",
			CreatedAt:  now.Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 3. Read-acknowledged feed: 3 surfaced, 3 user resolved (Done) -> neutral with DismissRate 0.
	for i := range 3 {
		tk := "rss:ackfeed.dev:post-" + string(rune('1'+i))
		pkt, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
			TraceKey:   tk,
			Category:   "rss",
			Subject:    "rss:ackfeed",
			Title:      "Weekly notes",
			SettleTier: SettleTierConfig{ID: "fast", Label: "Fast", MaxEventsPerPacket: 5},
			Now:        now,
			RawEvent: DigestRawEvent{
				RawEventID: int64(300 + i),
				EventType:  "rss.synced",
				Source:     "rss",
				Title:      "Weekly notes",
				CreatedAt:  now.Format(time.RFC3339),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		br, err := eng.store.CreateBriefingItem(BriefingItem{
			ID:        "br-ack-" + string(rune('1'+i)),
			ChannelID: "general",
			TraceKey:  tk,
			Category:  "rss",
			State:     BriefingStateActive,
			Urgency:   "fyi",
			Headline:  "Weekly notes",
		}, pkt.ID, BriefingDigestRoleCreated)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.store.RecordEventDecision(EventDecision{
			BriefingID: br.ID,
			DigestID:   pkt.ID,
			Stage:      DecisionStageUser,
			Outcome:    "resolved",
			ActorType:  ActorTypeUser,
			ActorID:    "user",
			CreatedAt:  now.Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}

	stats, err := eng.store.ComputeSourceSignalStats(30)
	if err != nil {
		t.Fatal(err)
	}
	goodSig := lookupPacketSourceSignal(DigestPacket{Category: "rss", TraceKey: "rss:goodblog.dev:post-9"}, stats)
	if goodSig == nil || goodSig.Surfaced != 2 || goodSig.Opened != 1 || goodSig.SignalLabel != "high_signal" {
		t.Fatalf("unexpected high_signal stats: %+v", goodSig)
	}
	noiseSig := lookupPacketSourceSignal(DigestPacket{Category: "rss", TraceKey: "rss:noisefeed.io:item-9"}, stats)
	if noiseSig == nil || noiseSig.Surfaced != 3 || noiseSig.DigestsWithheld != 1 || noiseSig.Snoozed != 1 || noiseSig.Done != 2 || noiseSig.SignalLabel != "low_signal" {
		t.Fatalf("unexpected low_signal stats: %+v", noiseSig)
	}
	wantNoiseDismiss := 1.0 / 3.0
	if noiseSig.DismissRate < wantNoiseDismiss-0.01 || noiseSig.DismissRate > wantNoiseDismiss+0.01 {
		t.Fatalf("expected noiseSig.DismissRate ≈ %.3f (excluding Done), got %.3f (%+v)", wantNoiseDismiss, noiseSig.DismissRate, noiseSig)
	}
	ackSig := lookupPacketSourceSignal(DigestPacket{Category: "rss", TraceKey: "rss:ackfeed.dev:post-9"}, stats)
	if ackSig == nil || ackSig.Surfaced != 3 || ackSig.Done != 3 || ackSig.DismissRate != 0 || ackSig.SignalLabel != "neutral" {
		t.Fatalf("expected done-only source to stay neutral with DismissRate=0, got %+v", ackSig)
	}
	cnt, err := eng.store.CountRecentUserDecisions(30)
	if err != nil || cnt != 2 {
		t.Fatalf("expected CountRecentUserDecisions=2 (excluding resolved Done decisions), got %d err=%v", cnt, err)
	}
}

func TestSourcePrecisionRankedLowerOverridesPassiveOpens(t *testing.T) {
	t.Parallel()

	addBriefingWithDecisions := func(t *testing.T, eng *Engine, idPrefix, traceKey, category string, count int, decisions map[int][]string) {
		t.Helper()
		now := time.Now().UTC()
		for i := range count {
			brID := fmt.Sprintf("%s-%d", idPrefix, i)
			pkt, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
				TraceKey:   traceKey,
				Category:   category,
				Subject:    idPrefix,
				Title:      "Test signal",
				SettleTier: SettleTierConfig{ID: "fast", Label: "Fast", MaxEventsPerPacket: 5},
				Now:        now,
				RawEvent: DigestRawEvent{
					RawEventID: int64(1000 + i),
					EventType:  category + ".event",
					Source:     category,
					Title:      "Test signal",
					CreatedAt:  now.Format(time.RFC3339),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := eng.store.CreateBriefingItem(BriefingItem{
				ID:        brID,
				ChannelID: "general",
				TraceKey:  traceKey,
				Category:  category,
				State:     BriefingStateActive,
				Urgency:   "action",
				Headline:  "Test signal",
			}, pkt.ID, BriefingDigestRoleCreated); err != nil {
				t.Fatal(err)
			}
			for j, outcome := range decisions[i] {
				ts := now.Add(time.Duration(j) * time.Second).Format(time.RFC3339)
				if _, err := eng.store.RecordEventDecision(EventDecision{
					BriefingID: brID,
					DigestID:   pkt.ID,
					Stage:      DecisionStageUser,
					Outcome:    outcome,
					ActorType:  ActorTypeUser,
					ActorID:    "user",
					CreatedAt:  ts,
				}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	t.Run("cli.auth_expiring 3 surfaced 3 opened 1 rank_lower becomes low_signal", func(t *testing.T) {
		eng := openInboxTestEngine(t, &fakeDeps{})
		addBriefingWithDecisions(t, eng, "gcloud", "cli.auth_expiring:gcloud", "other", 3, map[int][]string{
			0: {"open_thread"},
			1: {"open_thread"},
			2: {"open_thread", "rank_lower"},
		})
		stats, err := eng.store.ComputeSourceSignalStats(30)
		if err != nil {
			t.Fatal(err)
		}
		sig := lookupPacketSourceSignal(DigestPacket{Category: "other", TraceKey: "cli.auth_expiring:gcloud"}, stats)
		if sig == nil || sig.SignalLabel != "low_signal" {
			t.Fatalf("expected low_signal, got %+v", sig)
		}
		wantEng := 2.0 / 3.0
		if sig.EngagementRate < wantEng-0.01 || sig.EngagementRate > wantEng+0.01 {
			t.Fatalf("expected EngagementRate ≈ %.3f, got %.3f (%+v)", wantEng, sig.EngagementRate, sig)
		}
	})

	t.Run("1 surfaced 1 opened and rank_lower becomes low_signal with 0 engagement", func(t *testing.T) {
		eng := openInboxTestEngine(t, &fakeDeps{})
		addBriefingWithDecisions(t, eng, "single", "other:single", "other", 1, map[int][]string{
			0: {"open_thread", "rank_lower"},
		})
		stats, err := eng.store.ComputeSourceSignalStats(30)
		if err != nil {
			t.Fatal(err)
		}
		sig := lookupPacketSourceSignal(DigestPacket{Category: "other", TraceKey: "other:single"}, stats)
		if sig == nil || sig.SignalLabel != "low_signal" || sig.EngagementRate != 0 {
			t.Fatalf("expected low_signal with EngagementRate=0, got %+v", sig)
		}
	})

	t.Run("mixed signal 4 surfaced 4 opened 1 rank_lower becomes neutral", func(t *testing.T) {
		eng := openInboxTestEngine(t, &fakeDeps{})
		addBriefingWithDecisions(t, eng, "mixed", "other:mixed", "other", 4, map[int][]string{
			0: {"open_thread"},
			1: {"open_thread"},
			2: {"open_thread"},
			3: {"open_thread", "rank_lower"},
		})
		stats, err := eng.store.ComputeSourceSignalStats(30)
		if err != nil {
			t.Fatal(err)
		}
		sig := lookupPacketSourceSignal(DigestPacket{Category: "other", TraceKey: "other:mixed"}, stats)
		if sig == nil || sig.SignalLabel != "neutral" {
			t.Fatalf("expected neutral, got %+v", sig)
		}
	})

	t.Run("high engagement healthy source with 1 stray rank_lower stays high_signal", func(t *testing.T) {
		eng := openInboxTestEngine(t, &fakeDeps{})
		decs := map[int][]string{}
		for i := range 15 {
			decs[i] = []string{"open_thread"}
		}
		decs[14] = []string{"open_thread", "rank_lower"}
		addBriefingWithDecisions(t, eng, "healthy", "other:healthy", "other", 20, decs)
		stats, err := eng.store.ComputeSourceSignalStats(30)
		if err != nil {
			t.Fatal(err)
		}
		sig := lookupPacketSourceSignal(DigestPacket{Category: "other", TraceKey: "other:healthy"}, stats)
		if sig == nil || sig.SignalLabel != "high_signal" {
			t.Fatalf("expected high_signal, got %+v", sig)
		}
	})

	t.Run("rank_higher outweighing prior rank_lower stays high_signal", func(t *testing.T) {
		eng := openInboxTestEngine(t, &fakeDeps{})
		addBriefingWithDecisions(t, eng, "boosted", "other:boosted", "other", 3, map[int][]string{
			0: {"open_thread", "rank_lower"},
			1: {"open_thread", "rank_higher"},
			2: {"rank_higher"},
		})
		stats, err := eng.store.ComputeSourceSignalStats(30)
		if err != nil {
			t.Fatal(err)
		}
		sig := lookupPacketSourceSignal(DigestPacket{Category: "other", TraceKey: "other:boosted"}, stats)
		if sig == nil || sig.SignalLabel != "high_signal" {
			t.Fatalf("expected high_signal, got %+v", sig)
		}
	})
}

func TestTriagePolicyDistillSaveOverviewAndPromptInjection(t *testing.T) {
	t.Parallel()

	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		writeOpenRouterCompletionJSON(w, "```markdown\n# Triage Editorial Policy\n\n## Noise & Mute Guidance\n- Demote rss:noisefeed.io alerts.\n```", "stop")
	})

	saved, err := eng.SaveTriagePolicyMarkdown("# Triage Editorial Policy\n- Keep manual deploy approvals urgent.\n")
	if err != nil {
		t.Fatal(err)
	}
	if saved.IsScaffold || !strings.Contains(saved.Markdown, "Keep manual deploy approvals urgent") {
		t.Fatalf("unexpected saved policy summary: %+v", saved)
	}

	distilled, err := eng.DistillTriagePolicy(t.Context(), "manual")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(distilled.Markdown, "```") || !strings.Contains(distilled.Markdown, "Demote rss:noisefeed.io alerts") {
		t.Fatalf("expected stripped clean markdown from distillation, got %+v", distilled)
	}

	overview, err := eng.GetTriageIntelligenceOverview(30)
	if err != nil {
		t.Fatal(err)
	}
	if overview.Policy.Model == "" || len(overview.StreamProfiles) == 0 {
		t.Fatalf("unexpected overview: %+v", overview)
	}

	uCtx := eng.buildTriageUserContext()
	if gotPol, _ := uCtx["distilled_policy"].(string); !strings.Contains(gotPol, "Demote rss:noisefeed.io alerts") {
		t.Fatalf("expected buildTriageUserContext to inject distilled_policy, got %#v", uCtx)
	}
}

func TestCompleteTextJSONSchemaStripsRejectedResponseFormat(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		attempts int
		sawRF    []bool
	)
	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		attempts++
		curAttempt := attempts
		_, hasRF := body["response_format"]
		sawRF = append(sawRF, hasRF)
		mu.Unlock()

		if curAttempt == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"provider does not support response_format json_schema"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeOpenRouterCompletionJSON(w, `{"decisions":[{"digest_id":"dg-1","action":"noise"}]}`, "stop")
	})

	resp, err := eng.llm.completeTriageJSON(
		t.Context(),
		eng.Config(),
		"test/model",
		"system",
		"user",
		1024,
		"fleet_triage_decisions",
		Stage1RouterJSONSchema(false, 1),
	)
	if err != nil {
		t.Fatalf("expected 400 response_format fallback to succeed, got %v", err)
	}
	if attempts != 2 || len(sawRF) != 2 || !sawRF[0] || sawRF[1] {
		t.Fatalf("expected attempt 1 with response_format and attempt 2 without, got attempts=%d sawRF=%v resp=%q", attempts, sawRF, resp)
	}
}

func TestRollingDigestSkipsJevAndConsolidatesByRollingKey(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var sawPaths []string
	var sawStage2RollingKey bool

	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sawPaths = append(sawPaths, r.URL.Path)
		mu.Unlock()

		if strings.Contains(r.URL.Path, "decisions") {
			t.Fatalf("expected JEV correlation skipped for rolling_digest, hit %s", r.URL.Path)
		}

		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		var userMsg string
		for _, m := range msgs {
			if mm, ok := m.(map[string]any); ok && mm["role"] == "user" {
				userMsg, _ = mm["content"].(string)
			}
		}
		var reqPayload struct {
			Packets []struct {
				DigestID   string `json:"digest_id"`
				Archetype  string `json:"archetype"`
				RollingKey string `json:"rolling_key"`
			} `json:"packets"`
			Items []struct {
				DigestID   string `json:"digest_id"`
				Archetype  string `json:"archetype"`
				RollingKey string `json:"rolling_key"`
			} `json:"items"`
		}
		_ = json.Unmarshal([]byte(userMsg), &reqPayload)

		var outBytes []byte
		if len(reqPayload.Packets) > 0 {
			routes := make([]map[string]any, 0, len(reqPayload.Packets))
			for _, pkt := range reqPayload.Packets {
				if pkt.Archetype == events.ArchetypeRollingDigest && pkt.RollingKey != "" {
					mu.Lock()
					sawStage2RollingKey = true
					mu.Unlock()
				}
				routes = append(routes, map[string]any{
					"digest_id": pkt.DigestID,
					"route":     triageRouteSynthesize,
					"channel":   "general",
				})
			}
			outBytes, _ = json.Marshal(map[string]any{"routes": routes})
		} else {
			cards := make([]map[string]any, 0, len(reqPayload.Items))
			for i, pkt := range reqPayload.Items {
				if pkt.Archetype == events.ArchetypeRollingDigest && pkt.RollingKey != "" {
					mu.Lock()
					sawStage2RollingKey = true
					mu.Unlock()
				}
				cards = append(cards, map[string]any{
					"digest_id":       pkt.DigestID,
					"notify_mode":     "silent",
					"urgency":         "fyi",
					"priority_score":  55,
					"priority_reason": "Daily reading digest consolidation",
					"headline":        "Today's Systems Reading (" + string(rune('A'+i)) + ")",
					"summary":         "Synthesized reading highlights across systems engineering feeds.",
					"facts":           []string{"LSM compaction tuning walkthrough"},
				})
			}
			outBytes, _ = json.Marshal(map[string]any{"cards": cards})
		}
		w.Header().Set("Content-Type", "application/json")
		writeOpenRouterCompletionJSON(w, string(outBytes), "stop")
	})

	now := time.Now().UTC()
	rk := "rss:" + now.Format("2006-01-02")
	for i := range 2 {
		if err := eng.routeEventIntoDigestPacket(t.Context(), eng.Config().Events, &EventContext{
			Event: events.Event{
				ID:       int64(500 + i),
				Type:     "rss.synced",
				Source:   "rss-sync",
				Subject:  "rss:feed:" + string(rune('a'+i)),
				Title:    "Reading item",
				Summary:  "Detailed post",
				Severity: "info",
				Items: []events.EventItem{
					{Title: "Essay " + string(rune('A'+i)), URL: "https://example.org/essay", Source: "Systems"},
				},
				TriageHints: &events.EventTriageHints{
					Category:   "rss",
					Archetype:  events.ArchetypeRollingDigest,
					RollingKey: rk,
				},
			},
			Now: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	eng.RunTriageSweep(t.Context(), now.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})

	if !sawStage2RollingKey {
		t.Fatalf("expected Stage 2 packet view to include archetype & rolling_key; paths=%v", sawPaths)
	}
	board, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	var rollingCount int
	for _, b := range board {
		if b.Archetype == events.ArchetypeRollingDigest && b.RollingKey == rk {
			rollingCount++
			if b.DigestCount != 2 {
				t.Fatalf("expected consolidated DigestCount=2 on rolling briefing, got %d (%+v)", b.DigestCount, b)
			}
		}
	}
	if rollingCount != 1 {
		t.Fatalf("expected exactly 1 consolidated rolling briefing for rolling_key=%s, got %d (board=%+v)", rk, rollingCount, board)
	}
}

func TestRunTriageSweepAndDistillResolveAPIKeyOPRef(t *testing.T) {
	t.Parallel()

	var (
		mu          sync.Mutex
		authHeaders []string
	)
	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mu.Unlock()

		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		var sysMsg, userMsg string
		for _, m := range msgs {
			if mm, ok := m.(map[string]any); ok {
				switch mm["role"] {
				case "system":
					sysMsg, _ = mm["content"].(string)
				case "user":
					userMsg, _ = mm["content"].(string)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(sysMsg, "Triage Editorial Policy") {
			writeOpenRouterCompletionJSON(w, "# Triage Editorial Policy\n\n## Signal Boosts\n- Keep CI alerts actionable.\n", "stop")
			return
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
				"digest_id":   pkt.DigestID,
				"action":      "noise",
				"notify_mode": "silent",
				"reason":      "resolved op key worked",
			})
		}
		outBytes, _ := json.Marshal(map[string]any{"decisions": decisions})
		writeOpenRouterCompletionJSON(w, string(outBytes), "stop")
	})

	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref == "op://FleetAgent/OpenRouterAPI/credential" {
			return "sk-or-from-1password", nil
		}
		return "", context.DeadlineExceeded
	})

	cfg := eng.Config()
	cfg.APIKey = ""
	cfg.APIKeyOPRef = "op://FleetAgent/OpenRouterAPI/credential"
	cfg.LocalLLM.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	_, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         "op-ref-test-1",
		Category:         "github",
		Subject:          "github:fleet/app#1",
		SuggestedChannel: "general",
		Title:            "OP ref test packet",
		Severity:         "info",
		SettleTier:       SettleTierConfig{ID: "fast", Label: "Fast", MaxEventsPerPacket: 5},
		Now:              now,
		RawEvent: DigestRawEvent{
			RawEventID: 910,
			EventType:  "github.push",
			Source:     "github",
			Title:      "Push",
			CreatedAt:  now.Format(time.RFC3339),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	st := eng.RunTriageSweep(t.Context(), now.Add(5*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})
	if st.LastError != "" || st.ReviewedCount != 1 {
		t.Fatalf("expected clean triage sweep using resolved 1Password key, got status=%+v", st)
	}

	distilled, err := eng.DistillTriagePolicy(t.Context(), "manual")
	if err != nil || !strings.Contains(distilled.Markdown, "Keep CI alerts actionable") {
		t.Fatalf("expected DistillTriagePolicy using 1Password key to succeed, got %+v err=%v", distilled, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(authHeaders) < 2 {
		t.Fatalf("expected both triage sweep and policy distill LLM calls, got %d (%v)", len(authHeaders), authHeaders)
	}
	for _, h := range authHeaders {
		if h != "Bearer sk-or-from-1password" {
			t.Fatalf("expected Authorization 'Bearer sk-or-from-1password', got %q", h)
		}
	}
}

func TestGetTriageStatusDoesNotInflateCountsAcrossSweeps(t *testing.T) {
	t.Parallel()

	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()
	for i := range 2 {
		if _, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
			TraceKey:         "status-count-" + string(rune('a'+i)),
			Category:         "other",
			Subject:          "subj-" + string(rune('a'+i)),
			SuggestedChannel: "general",
			Title:            "Settling item",
			Severity:         "info",
			SettleTier:       SettleTierConfig{ID: "hold", Label: "Hold", DebounceSeconds: 600, MaxWaitSeconds: 600, MaxEventsPerPacket: 10},
			Now:              now,
			RawEvent: DigestRawEvent{
				RawEventID: int64(920 + i),
				EventType:  "custom.note",
				Source:     "test",
				Title:      "Note",
				CreatedAt:  now.Format(time.RFC3339),
			},
		}); err != nil {
			t.Fatal(err)
		}
	}

	st1 := eng.RunTriageSweep(t.Context(), now, TriageSweepOptions{Mode: "sweep"})
	st2 := eng.RunTriageSweep(t.Context(), now, TriageSweepOptions{Mode: "sweep"})
	stLive := eng.GetTriageStatus()
	if st1.SettlingCount != 2 || st2.SettlingCount != 2 || stLive.SettlingCount != 2 {
		t.Fatalf("expected SettlingCount to remain 2 across sweeps without accumulating, got st1=%d st2=%d live=%d", st1.SettlingCount, st2.SettlingCount, stLive.SettlingCount)
	}
}

func TestBuildGroupingCalibrationSummaryEmptySlicesNotNull(t *testing.T) {
	t.Parallel()

	eng := openInboxTestEngine(t, &fakeDeps{})
	sum, err := eng.store.BuildGroupingCalibrationSummary(50)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	txt := string(raw)
	if !strings.Contains(txt, `"recent_lessons":[]`) || !strings.Contains(txt, `"recent_events":[]`) {
		t.Fatalf("expected empty non-null recent_lessons and recent_events arrays, got %s", txt)
	}
}

func TestTriageDeepSeekOutputBudget(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.APIKey = "test"
	cfg.BaseURL = "https://openrouter.ai/api/v1"
	tCfg := DefaultEventTriageConfig()
	tCfg.Model = "deepseek/deepseek-v4.1-flash-1214"
	batch := []stage2LLMRequestPacket{{Packet: DigestPacket{ID: "dg-1"}}, {Packet: DigestPacket{ID: "dg-2"}}}
	now := time.Now()
	var wantArray string
	wantEffort := "none"
	eng.llm.streamHTTP = &http.Client{Transport: testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Reasoning struct {
				Effort string `json:"effort"`
			} `json:"reasoning"`
			Format *struct {
				JSONSchema struct {
					Schema struct {
						Properties map[string]struct {
							MaxItems int `json:"maxItems"`
						} `json:"properties"`
					} `json:"schema"`
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Reasoning.Effort != wantEffort {
			t.Errorf("reasoning effort = %q, want %q", body.Reasoning.Effort, wantEffort)
		}
		if wantArray != "" {
			if body.Format == nil || body.Format.JSONSchema.Schema.Properties[wantArray].MaxItems != len(batch) {
				t.Errorf("missing %s batch bound", wantArray)
			}
		} else if body.Format != nil {
			t.Error("unexpected response format")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"routes\":[{\"digest_id\":\"dg-1\",\"route\":\"synthesize\"}],\"cards\":[{\"digest_id\":\"dg-1\"}]}"}}]}`))}, nil
	})}
	route := func() {
		t.Helper()
		if routes, err := eng.callStage1RouterLLM(t.Context(), cfg, tCfg, batch, nil, nil, nil, now); err != nil || len(routes) != 1 {
			t.Fatalf("routes=%v err=%v", routes, err)
		}
	}
	tCfg.StructuredOutput = new(true)
	wantArray = "routes"
	route()
	wantArray = "cards"
	if cards, _ := eng.callStage3SynthesizerLLM(t.Context(), cfg, tCfg, batch, nil, nil, nil, now); len(cards) != 1 {
		t.Fatalf("cards=%v", cards)
	}
	tCfg.StructuredOutput = new(false)
	wantArray = ""
	route()
	wantEffort = "low"
	if _, err := eng.llm.CompleteTextStrict(t.Context(), cfg, tCfg.Model, "system", "user", 2048); err != nil {
		t.Fatal(err)
	}
}
