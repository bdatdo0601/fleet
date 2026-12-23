package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTriageDefaultModelsAndOnDemandCompaction(t *testing.T) {
	t.Parallel()

	if DefaultTriageModel != "deepseek/deepseek-v4.1-flash-1214" {
		t.Fatalf("expected DefaultTriageModel=deepseek/deepseek-v4.1-flash-1214, got %q", DefaultTriageModel)
	}
	if DefaultTriageCompactionModel != "google/gemini-2.5-flash" {
		t.Fatalf("expected DefaultTriageCompactionModel=google/gemini-2.5-flash, got %q", DefaultTriageCompactionModel)
	}
	if DefaultTriageResearchModel != "anthropic/claude-sonnet-5.5" {
		t.Fatalf("expected DefaultTriageResearchModel=anthropic/claude-sonnet-5.5, got %q", DefaultTriageResearchModel)
	}

	cfg := DefaultConfig()
	cfg.APIKey = "sk-test"
	tCfg := DefaultEventTriageConfig()
	if got := resolveTriageModel(cfg, tCfg); got != DefaultTriageModel {
		t.Fatalf("expected triage model=%q, got %q", DefaultTriageModel, got)
	}
	if got := resolveCompactionModel(cfg, tCfg); got != DefaultTriageCompactionModel {
		t.Fatalf("expected compaction model=%q, got %q", DefaultTriageCompactionModel, got)
	}
	if got := resolveResearchModel(cfg, tCfg); got != DefaultTriageResearchModel {
		t.Fatalf("expected research model=%q, got %q", DefaultTriageResearchModel, got)
	}

	// Verify compaction skips small packets and compacts large packets when enabled.
	var compactCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		compactCalls++
		summaryJSON, _ := json.Marshal(PacketSummary{
			Headline:   "4 CI/thread updates from ops",
			Facts:      []string{"Alice pushed fix at 10:01"},
			OpenLoops:  []PacketOpenLoop{{Ask: "Approve deploy", Owner: "user"}},
			Actors:     []string{"alice"},
			SignalHint: "request",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(summaryJSON)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cCfg := eng.Config()
	cCfg.BaseURL = llmSrv.URL + "/v1"
	cCfg.APIKey = "sk-test"
	if _, err := eng.UpdateConfig(cCfg, false); err != nil {
		t.Fatal(err)
	}

	smallPkt := seedCollectingDigestPacket(t, eng, "slack:small:1", "general", "slack", "info", "Small update", "Short body", 1, time.Now().UTC())
	_, _, usedSmall := eng.compactDigestPacketOnDemand(t.Context(), eng.Config(), DefaultEventTriageConfig(), &smallPkt)
	if usedSmall || compactCalls != 0 {
		t.Fatalf("expected small 1-event packet to skip compaction, used=%v calls=%d", usedSmall, compactCalls)
	}

	now := time.Now().UTC()
	var bigPkt DigestPacket
	for i := range 5 {
		bigPkt = seedCollectingDigestPacket(t, eng, "slack:big:1", "general", "slack", "warn", "Bursty update", "Verbose message text "+strings.Repeat("x", 350), int64(10+i), now)
	}
	_, summary, usedBig := eng.compactDigestPacketOnDemand(t.Context(), eng.Config(), DefaultEventTriageConfig(), &bigPkt)
	if !usedBig || summary == nil || compactCalls != 1 || summary.Headline == "" {
		t.Fatalf("expected 5-event bursty packet to run on-demand compaction, used=%v calls=%d summary=%+v", usedBig, compactCalls, summary)
	}
}

func TestSinglePassTriagePrioritizesAllPackets(t *testing.T) {
	t.Parallel()
	var (
		mu             sync.Mutex
		chatSeenCards  []string
		chatUsedModels []string
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Packets []struct {
				DigestID string `json:"digest_id"`
				Subject  string `json:"subject"`
			} `json:"packets"`
			Items []struct {
				DigestID string `json:"digest_id"`
				Subject  string `json:"subject"`
			} `json:"items"`
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		mu.Lock()
		chatUsedModels = append(chatUsedModels, req.Model)
		var raw []byte
		if len(payload.Packets) > 0 {
			routes := make([]map[string]any, 0, len(payload.Packets))
			for _, p := range payload.Packets {
				chatSeenCards = append(chatSeenCards, p.DigestID)
				routes = append(routes, map[string]any{
					"digest_id": p.DigestID,
					"route":     triageRouteSynthesize,
					"channel":   "work",
				})
			}
			raw, _ = json.Marshal(map[string]any{"routes": routes})
		} else {
			cards := make([]map[string]any, 0, len(payload.Items))
			for _, p := range payload.Items {
				score := 55
				if strings.Contains(p.Subject, "#9") {
					score = 90
				}
				urg, notify := "action", "notify"
				if strings.Contains(p.Subject, "noise") {
					urg, score, notify = "low", 10, "silent"
				}
				cards = append(cards, map[string]any{
					"digest_id":      p.DigestID,
					"notify_mode":    notify,
					"priority_score": score,
					"urgency":        urg,
					"headline":       "Action needed for " + p.Subject,
					"summary":        "Concrete summary for " + p.Subject,
					"live_status":    "Needs decision",
				})
			}
			raw, _ = json.Marshal(map[string]any{"cards": cards})
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.APIKey = "sk-test"
	cfg.Events.Alerting.SmartPingGate = new(false)
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	pNoise := seedCollectingDigestPacket(t, eng, "slack:C1:noise", "general", "slack", "info", "Bot status ping", "Routine heartbeat", 1, now.Add(-4*time.Minute))
	_ = seedCollectingDigestPacket(t, eng, "calendar:evt-9", "general", "calendar", "info", "Flight departure changed", "Gate B14", 2, now.Add(-3*time.Minute))
	_ = seedCollectingDigestPacket(t, eng, "github:org/repo#9", "work", "github", "error", "Production approval ask", "Need deploy approval", 3, now.Add(-5*time.Minute))
	_ = seedCollectingDigestPacket(t, eng, "github:org/repo#10", "work", "github", "warn", "Follow-up docs PR", "Review wording", 4, now.Add(-1*time.Minute))

	st := eng.RunTriageSweep(t.Context(), now, TriageSweepOptions{Mode: "sweep", Force: true})
	if st.DirectNotifiedCount != 4 {
		t.Fatalf("expected 4 ranked briefings (no mute/noise drop), got %+v", st)
	}

	mu.Lock()
	gotSeen := append([]string(nil), chatSeenCards...)
	gotModels := append([]string(nil), chatUsedModels...)
	mu.Unlock()
	if len(gotSeen) != 4 || len(gotModels) < 1 || gotModels[0] != DefaultTriageModel {
		t.Fatalf("expected single-pass triage over 4 packets using %q, seen=%v models=%v", DefaultTriageModel, gotSeen, gotModels)
	}

	noisePkt, _ := eng.store.GetDigestPacket(pNoise.ID)
	if noisePkt.PacketState != PacketStateTriaged || noisePkt.TriageOutcome != TriageOutcomeSurfaced {
		t.Fatalf("expected legacy noise action coerced to surfaced low-priority briefing, got %+v", noisePkt)
	}

	// Verify ListLiveBriefingItems orders higher priority_score ahead of newer-updated lower priority_score within same urgency tier.
	live, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	hiIdx, loIdx := -1, -1
	for i, it := range live {
		switch it.Subject {
		case "github:org/repo#9":
			hiIdx = i
		case "github:org/repo#10":
			loIdx = i
		}
	}
	if hiIdx < 0 || loIdx < 0 || hiIdx > loIdx {
		t.Fatalf("expected high-priority #9 (%d) sorted before lower-priority #10 (%d): %+v", hiIdx, loIdx, live)
	}
	if live[hiIdx].PriorityScore < 85 {
		t.Fatalf("expected #9 priority_score>=85, got %d", live[hiIdx].PriorityScore)
	}
}

func TestTriageUpdateIntoActiveBriefingAndSemanticAutoClear(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Packets []struct {
				DigestID string `json:"digest_id"`
				Subject  string `json:"subject"`
			} `json:"packets"`
			Items []struct {
				DigestID string `json:"digest_id"`
				Subject  string `json:"subject"`
			} `json:"items"`
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		var raw []byte
		if len(payload.Packets) > 0 {
			routes := make([]map[string]any, 0, len(payload.Packets))
			for _, p := range payload.Packets {
				if p.Subject == "github:org/repo#42" {
					routes = append(routes, map[string]any{
						"digest_id":          p.DigestID,
						"route":              triageRouteSynthesize,
						"target_briefing_id": "br-act-merge",
						"channel":            "work",
					})
				} else {
					routes = append(routes, map[string]any{
						"digest_id":          p.DigestID,
						"route":              triageRouteResolve,
						"target_briefing_id": "br-act-clear",
						"resolution_reason":  "Staging deploy finished and smoke suite passed",
						"channel":            "work",
					})
				}
			}
			raw, _ = json.Marshal(map[string]any{"routes": routes})
		} else {
			cards := make([]map[string]any, 0, len(payload.Items))
			for _, p := range payload.Items {
				cards = append(cards, map[string]any{
					"digest_id":          p.DigestID,
					"notify_mode":        "notify",
					"urgency":            "action",
					"headline":           "PR #42 CI failed on web-lint after rebase",
					"summary":            "Latest commit pushed fixes but Biome flagged formatting.",
					"live_status":        "CI failed",
					"priority_score":     82,
					"facts":              []string{"Biome check failed after rebase"},
					"watch_condition":    "PR #42 CI passes",
					"next_check_minutes": 20,
				})
			}
			raw, _ = json.Marshal(map[string]any{"cards": cards})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.APIKey = "sk-test"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	past := formatTimerUTC(now.Add(-15 * time.Second))
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-act-merge", ChannelID: "work", TraceKey: "gh:pr:42", Category: "github", Subject: "github:org/repo#42",
		Headline: "PR #42 awaiting CI", Summary: "Initial PR open", Severity: "info", State: BriefingStateActive,
		Urgency: "fyi", LiveStatus: "CI running", PriorityScore: 40, CreatedAt: past, UpdatedAt: past,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-act-clear", ChannelID: "work", TraceKey: "ci:staging", Category: "ci", Subject: "ci:staging",
		Headline: "Staging deploy delayed", Summary: "Waiting on smoke check.", Severity: "warn", State: BriefingStateActive,
		Urgency: "action", PriorityScore: 70, CreatedAt: past, UpdatedAt: past,
	}, "", ""); err != nil {
		t.Fatal(err)
	}

	_ = seedCollectingDigestPacket(t, eng, "github:org/repo#42", "work", "github", "error", "PR #42 check failed", "Biome check failed", 21, now.Add(-10*time.Second))
	_ = seedCollectingDigestPacket(t, eng, "ci:staging-done", "work", "ci", "info", "Staging smoke green", "All checks passed", 22, now.Add(-10*time.Second))

	st := eng.RunTriageSweep(t.Context(), now, TriageSweepOptions{Mode: "sweep", Force: true})
	if st.HandledCount < 2 {
		t.Fatalf("expected >=2 handled decisions (update_briefing + resolve_briefing), got %+v", st)
	}

	merged, _ := eng.store.GetBriefingItem("br-act-merge")
	if merged.Headline != "PR #42 CI failed on web-lint after rebase" ||
		merged.LiveStatus != "CI failed" ||
		merged.WatchCondition != "PR #42 CI passes" ||
		merged.PriorityScore != 82 ||
		merged.DigestCount != 1 {
		t.Fatalf("expected in-place merged briefing update + linked digest, got %+v", merged)
	}

	cleared, _ := eng.store.GetBriefingItem("br-act-clear")
	if cleared.State != BriefingStateResolved || cleared.ResolutionReason == "" {
		t.Fatalf("expected semantic auto-clear on br-act-clear, got %+v", cleared)
	}

	board, err := eng.GetLiveBriefingBoard(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(board.RecentlyCleared) == 0 || board.RecentlyCleared[0].ID != "br-act-clear" {
		t.Fatalf("expected br-act-clear in RecentlyCleared, got %+v", board.RecentlyCleared)
	}
}

func TestResearchBriefingActionAndSchedulerDrivenRecurringWatch(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Packets []struct {
				DigestID string `json:"digest_id"`
			} `json:"packets"`
			Items []struct {
				DigestID string `json:"digest_id"`
			} `json:"items"`
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		if len(payload.Packets) == 0 && len(payload.Items) == 0 {
			http.Error(w, "missing packets", http.StatusBadRequest)
			return
		}
		var raw []byte
		if len(payload.Packets) > 0 {
			raw, _ = json.Marshal(map[string]any{
				"routes": []map[string]any{{
					"digest_id":   payload.Packets[0].DigestID,
					"route":       triageRouteEnrichDigest,
					"channel":     "work",
					"worker_goal": "Check PR #55 checks and approvals in Slack & CI",
				}},
			})
		} else {
			raw, _ = json.Marshal(map[string]any{
				"cards": []map[string]any{{
					"digest_id":          payload.Items[0].DigestID,
					"notify_mode":        "silent",
					"urgency":            "action",
					"headline":           "Checking deploy PR status in Slack & CI",
					"summary":            "Gathering recent replies before interrupting.",
					"live_status":        "Researching…",
					"priority_score":     58,
					"watch_condition":    "PR #55 checks green and approved",
					"next_check_minutes": 30,
				}},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.APIKey = "sk-test"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Events.Triage.WatchMaxChecks = 2
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now().UTC().Truncate(time.Second)
	_ = seedCollectingDigestPacket(t, eng, "slack:C9:t1", "work", "slack", "error", "Deploy question in #ops", "Wait for CI + Alice", 31, t0.Add(-10*time.Second))

	st := eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})
	if st.DirectNotifiedCount != 1 {
		t.Fatalf("expected urgent enrich_digest to surface 1 briefing + worker overlay, got %+v", st)
	}

	live, _ := eng.store.ListLiveBriefingItems("")
	if len(live) != 1 || live[0].State != BriefingStateWatching || live[0].WorkerStatus != WorkerStatusQueued || live[0].WatchMaxChecks != 2 {
		t.Fatalf("unexpected research_briefing item state: %+v", live)
	}
	br := live[0]

	// Read-only research worker queued silently with configured ResearchModel.
	inboxItems, err := eng.store.ListInbox("", 20)
	if err != nil {
		t.Fatal(err)
	}
	var synthEv *InboxEvent
	for i := range inboxItems {
		if inboxItems[i].Source == briefingRecheckSource {
			synthEv = &inboxItems[i]
			break
		}
	}
	if synthEv == nil || synthEv.ModelOverride != DefaultTriageResearchModel {
		t.Fatalf("expected silent briefing_recheck worker job with model=%q, got %+v", DefaultTriageResearchModel, inboxItems)
	}
	_ = eng.store.FinishInbox(synthEv.ID, "done", "")

	// Worker reports findings via report_triage_evidence -> emits triage.research_finding Digest packet.
	res, eErr := eng.execReportTriageEvidence(t.Context(), map[string]any{
		"findings": []map[string]any{
			{
				"briefing_id":         br.ID,
				"trace_key":           br.TraceKey,
				"headline":            "PR #55 failed integration test",
				"facts":               []string{"CI run #22 failed"},
				"recommended_outcome": "update_briefing",
			},
		},
	}, nil)
	if eErr != nil {
		t.Fatalf("execReportTriageEvidence failed: %v", eErr)
	}
	if m := res.(map[string]any); m["ok"] != true {
		t.Fatalf("unexpected execReportTriageEvidence result: %+v", res)
	}
	brAfter, gErr := eng.store.GetBriefingItem(br.ID)
	if gErr != nil || brAfter == nil || brAfter.Headline != "PR #55 failed integration test" {
		t.Fatalf("expected br updated directly by applyWorkerFindingToStage3, got %+v err=%v", brAfter, gErr)
	}

	// Scheduler tick past next_check_at (50m later) triggers briefing_recheck up to watch_max_checks.
	_ = eng.store.AdvanceBriefingWatchCheck(br.ID, formatTimerUTC(t0.Add(45*time.Minute)), formatTimerUTC(t0.Add(1*time.Minute)), false)
	recheckDue, _ := eng.store.ListDueWatchingBriefings(t0.Add(50*time.Minute), 8)
	if len(recheckDue) != 1 || recheckDue[0].ID != br.ID {
		t.Fatalf("expected %s due for recheck at +50m, got %+v", br.ID, recheckDue)
	}
	eng.enqueueDueBriefingRechecks(t.Context(), formatTimerUTC(t0.Add(50*time.Minute)))
	afterRecheckInbox, _ := eng.store.ListInbox("", 20)
	foundRecheck := false
	for _, ev := range afterRecheckInbox {
		if ev.Source == briefingRecheckSource {
			foundRecheck = true
			break
		}
	}
	if !foundRecheck {
		t.Fatalf("expected scheduler wake to enqueue briefing_recheck job, got %+v", afterRecheckInbox)
	}

	// Reaching watch_max_checks=2 expires watch and excludes item from future ListDueWatchingBriefings.
	_ = eng.store.AdvanceBriefingWatchCheck(br.ID, "", formatTimerUTC(t0.Add(51*time.Minute)), true)
	capped, _ := eng.store.ListDueWatchingBriefings(t0.Add(120*time.Minute), 8)
	for _, it := range capped {
		if it.ID == br.ID {
			t.Fatalf("expected %s with check_count==watch_max_checks(2) excluded from future rechecks", br.ID)
		}
	}
}

func TestUpdateBriefingReplacesOpenLoops(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	tCfg := DefaultEventTriageConfig()
	now := time.Now().UTC()
	nowISO := formatTimerUTC(now)

	pkt := seedCollectingDigestPacket(t, eng, "github:org/repo#274", "general", "github", "info", "PR #274 CI", "CI running", 101, now)
	pkt.PacketSummary = &PacketSummary{
		Headline:  "PR #274 CI running",
		OpenLoops: []PacketOpenLoop{{Ask: "Stale packet summary loop", Owner: "unclear"}},
	}

	createdPrep := prepareBriefingMutation(pkt, triageDecisionItem{
		Action:    "create_briefing",
		Urgency:   "fyi",
		Headline:  "PR #274 CI running",
		Summary:   "Initial CI run started.",
		OpenLoops: []PacketOpenLoop{{Ask: "Old job check", Owner: "other"}, {Ask: "Wait for merge", Owner: "other"}},
	}, tCfg, now)
	created, _, err := eng.persistBriefingMutation(t.Context(), tCfg, nil, pkt, triageDecisionItem{
		Action:   "create_briefing",
		Headline: "PR #274 CI running",
		Summary:  "Initial CI run started.",
	}, createdPrep, "general", nowISO)
	if err != nil {
		t.Fatalf("create briefing failed: %v", err)
	}
	if len(created.OpenLoops) != 2 {
		t.Fatalf("expected 2 initial loops, got %+v", created.OpenLoops)
	}

	// Explicit non-empty open_loops replaces prior loops instead of appending.
	pkt2 := seedCollectingDigestPacket(t, eng, "github:org/repo#274", "general", "github", "info", "PR #274 CI update", "One job left", 102, now.Add(time.Minute))
	updateDec := triageDecisionItem{
		Action:    "update_briefing",
		Urgency:   "fyi",
		Headline:  "PR #274 CI update",
		Summary:   "One job left.",
		OpenLoops: []PacketOpenLoop{{Ask: "Complete squash merge", Owner: "other"}},
	}
	updatePrep := prepareBriefingMutation(pkt2, updateDec, tCfg, now.Add(time.Minute))
	if !updatePrep.replaceLoops {
		t.Fatalf("expected replaceLoops=true when dec.OpenLoops is explicitly present")
	}
	updated, _, err := eng.persistBriefingMutation(t.Context(), tCfg, &created, pkt2, updateDec, updatePrep, "general", formatTimerUTC(now.Add(time.Minute)))
	if err != nil {
		t.Fatalf("update briefing failed: %v", err)
	}
	if len(updated.OpenLoops) != 1 || updated.OpenLoops[0].Ask != "Complete squash merge" {
		t.Fatalf("expected stale loops replaced, got %+v", updated.OpenLoops)
	}

	// Explicit empty open_loops slice clears remaining loops and ignores pkt.PacketSummary.OpenLoops.
	pkt3 := seedCollectingDigestPacket(t, eng, "github:org/repo#274", "general", "github", "info", "PR #274 done", "All clear", 103, now.Add(2*time.Minute))
	pkt3.PacketSummary = &PacketSummary{
		Headline:  "PR #274 done",
		OpenLoops: []PacketOpenLoop{{Ask: "Should not resurrect", Owner: "unclear"}},
	}
	clearDec := triageDecisionItem{
		Action:    "update_briefing",
		Urgency:   "fyi",
		Headline:  "PR #274 done",
		Summary:   "All clear.",
		OpenLoops: []PacketOpenLoop{},
	}
	clearPrep := prepareBriefingMutation(pkt3, clearDec, tCfg, now.Add(2*time.Minute))
	if !clearPrep.replaceLoops || len(clearPrep.loops) != 0 {
		t.Fatalf("expected explicit empty open_loops to clear without packet summary fallback, got replace=%v loops=%+v", clearPrep.replaceLoops, clearPrep.loops)
	}
	cleared, _, err := eng.persistBriefingMutation(t.Context(), tCfg, &updated, pkt3, clearDec, clearPrep, "general", formatTimerUTC(now.Add(2*time.Minute)))
	if err != nil {
		t.Fatalf("clear briefing loops failed: %v", err)
	}
	if len(cleared.OpenLoops) != 0 {
		t.Fatalf("expected 0 open loops after clear, got %+v", cleared.OpenLoops)
	}
}
