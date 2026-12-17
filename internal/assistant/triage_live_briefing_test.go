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

func TestTriageDefaultModelsAndSonnetEscalation(t *testing.T) {
	t.Parallel()

	if DefaultTriageModel != "deepseek/deepseek-v4.1-flash-1214" {
		t.Fatalf("expected DefaultTriageModel=deepseek/deepseek-v4.1-flash-1214, got %q", DefaultTriageModel)
	}
	if DefaultTriageBriefingModel != "deepseek/deepseek-v4.1-flash-1214" {
		t.Fatalf("expected DefaultTriageBriefingModel=deepseek/deepseek-v4.1-flash-1214, got %q", DefaultTriageBriefingModel)
	}
	if DefaultTriageBriefingSynthesisModel != "anthropic/claude-sonnet-5.5" {
		t.Fatalf("expected DefaultTriageBriefingSynthesisModel=anthropic/claude-sonnet-5.5, got %q", DefaultTriageBriefingSynthesisModel)
	}

	cfg := DefaultConfig()
	cfg.APIKey = "sk-test"
	tCfg := DefaultEventTriageConfig()

	if got := resolveTriageModelForBatch(cfg, tCfg, "sweep", 45); got != DefaultTriageModel {
		t.Fatalf("expected sweep low-score model=%q, got %q", DefaultTriageModel, got)
	}
	if got := resolveTriageModelForBatch(cfg, tCfg, "briefing", 20); got != DefaultTriageBriefingSynthesisModel {
		t.Fatalf("expected briefing mode model=%q, got %q", DefaultTriageBriefingSynthesisModel, got)
	}
	if got := resolveTriageModelForBatch(cfg, tCfg, "sweep", 75); got != DefaultTriageBriefingSynthesisModel {
		t.Fatalf("expected high-priority sweep model=%q, got %q", DefaultTriageBriefingSynthesisModel, got)
	}

	tCfgOff := tCfg
	tCfgOff.BriefingSynthesisModel = "off"
	if got := resolveTriageModelForBatch(cfg, tCfgOff, "briefing", 95); got != DefaultTriageModel {
		t.Fatalf("expected synthesis='off' to keep base model %q, got %q", DefaultTriageModel, got)
	}

	tCfgPinned := tCfg
	tCfgPinned.Model = "anthropic/claude-haiku-5.5"
	if got := resolveTriageModel(cfg, tCfgPinned); got != "anthropic/claude-haiku-5.5" {
		t.Fatalf("expected explicit triage model override respected, got %q", got)
	}
}

func TestBatchedJevCrossCardPrioritizationAndFastNoiseDrop(t *testing.T) {
	t.Parallel()
	var (
		mu             sync.Mutex
		decisionCalls  int
		chatSeenCards  []string
		chatUsedModels []string
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			var decReq struct {
				Questions map[string]any `json:"questions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&decReq)
			if _, hasDisp := decReq.Questions["disp_dg-hi"]; hasDisp {
				mu.Lock()
				decisionCalls++
				mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"disp_dg-noise": map[string]any{
						"choice":        "noise",
						"confidence":    0.94,
						"probabilities": map[string]float64{"noise": 0.94, "handled": 0.03, "fyi": 0.03},
					},
					"pri_dg-noise": map[string]any{
						"choice":        "ignore",
						"confidence":    0.92,
						"probabilities": map[string]float64{"critical": 0.0, "high": 0.0, "medium": 0.02, "low": 0.08, "ignore": 0.90},
					},
					"disp_dg-cal-notice": map[string]any{
						"choice":        "noise",
						"confidence":    0.96,
						"probabilities": map[string]float64{"noise": 0.96, "action": 0.04},
					},
					"pri_dg-cal-notice": map[string]any{
						"choice":        "medium",
						"confidence":    0.72,
						"probabilities": map[string]float64{"critical": 0.05, "high": 0.15, "medium": 0.60, "low": 0.20, "ignore": 0.0},
					},
					"disp_dg-hi": map[string]any{
						"choice":        "action",
						"confidence":    0.88,
						"probabilities": map[string]float64{"action": 0.88, "fyi": 0.12},
					},
					"pri_dg-hi": map[string]any{
						"choice":        "critical",
						"confidence":    0.84,
						"probabilities": map[string]float64{"critical": 0.60, "high": 0.30, "medium": 0.10, "low": 0.0, "ignore": 0.0},
					},
					"disp_dg-lo": map[string]any{
						"choice":        "action",
						"confidence":    0.81,
						"probabilities": map[string]float64{"action": 0.81, "fyi": 0.19},
					},
					"pri_dg-lo": map[string]any{
						"choice":        "medium",
						"confidence":    0.75,
						"probabilities": map[string]float64{"critical": 0.0, "high": 0.20, "medium": 0.70, "low": 0.10, "ignore": 0.0},
					},
					"top_card": map[string]any{
						"choice":        "dg-hi",
						"confidence":    0.89,
						"probabilities": map[string]float64{"dg-hi": 0.89, "dg-lo": 0.11},
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if maybeHandleMockDigestSynthesis(w, r) {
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
				Cards []struct {
					ID            string `json:"id"`
					PriorityScore int    `json:"priority_score"`
				} `json:"cards"`
			}
			for _, m := range req.Messages {
				if m.Role == "user" {
					_ = json.Unmarshal([]byte(m.Content), &payload)
				}
			}
			mu.Lock()
			chatUsedModels = append(chatUsedModels, req.Model)
			decs := make([]map[string]any, 0, len(payload.Cards))
			for _, c := range payload.Cards {
				chatSeenCards = append(chatSeenCards, c.ID)
				decs = append(decs, map[string]any{
					"id":               c.ID,
					"action":           "direct_notify",
					"channel":          "work",
					"urgency":          "action",
					"title":            "Card " + c.ID,
					"brief_line":       "Action needed for " + c.ID,
					"summary":          "Concrete summary for " + c.ID,
					"suggested_action": "Respond to " + c.ID,
					"live_status":      "Needs decision",
				})
			}
			mu.Unlock()
			raw, _ := json.Marshal(map[string]any{"decisions": decs})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(raw)}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.APIKey = "sk-test"
	cfg.Models.Decision = DefaultDecisionModel
	cfg.Events.Alerting.SmartPingGate = new(false)
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	past := formatTimerUTC(now.Add(-10 * time.Second))
	seed := []DigestItem{
		{ID: "dg-noise", Category: "slack", SuggestedChannel: "general", Subject: "slack:C1:noise", Title: "Bot status ping", Summary: "Routine heartbeat", Severity: "info", Status: DigestStatusOpen, EventCount: 1, SettleUntil: past, UpdatedAt: formatTimerUTC(now.Add(-4 * time.Minute))},
		{ID: "dg-cal-notice", Category: "calendar", TraceKey: "calendar:evt-9", SuggestedChannel: "general", Subject: "calendar:evt-9", Title: "Flight departure changed", Summary: "Gate changed to B14", Severity: "info", Status: DigestStatusOpen, EventCount: 1, SettleUntil: past, UpdatedAt: formatTimerUTC(now.Add(-3 * time.Minute))},
		{ID: "dg-hi", Category: "github", SuggestedChannel: "work", Subject: "github:org/repo#9", Title: "Production approval ask", Summary: "Need deploy approval", Severity: "warn", Status: DigestStatusOpen, EventCount: 1, SettleUntil: past, UpdatedAt: formatTimerUTC(now.Add(-5 * time.Minute))},
		{ID: "dg-lo", Category: "github", SuggestedChannel: "work", Subject: "github:org/repo#10", Title: "Follow-up docs PR", Summary: "Review wording", Severity: "warn", Status: DigestStatusOpen, EventCount: 1, SettleUntil: past, UpdatedAt: formatTimerUTC(now.Add(-1 * time.Minute))},
	}
	for _, it := range seed {
		if _, err := eng.store.UpsertDigestItem(it); err != nil {
			t.Fatal(err)
		}
	}

	st := eng.RunTriageSweep(t.Context(), now, TriageSweepOptions{Mode: "sweep"})
	if st.NoiseCount != 1 || st.DirectNotifiedCount != 3 {
		t.Fatalf("expected 1 fast-dropped noise and 3 notified cards, got %+v", st)
	}

	mu.Lock()
	gotDecCalls := decisionCalls
	gotSeen := append([]string(nil), chatSeenCards...)
	gotModels := append([]string(nil), chatUsedModels...)
	mu.Unlock()

	if gotDecCalls != 1 {
		t.Fatalf("expected 1 batched Decisions call, got %d", gotDecCalls)
	}
	for _, id := range gotSeen {
		if id == "dg-noise" {
			t.Fatalf("expected dg-noise fast-dropped before Stage 2, saw %v", gotSeen)
		}
	}
	if !strings.Contains(strings.Join(gotSeen, ","), "dg-cal-notice") {
		t.Fatalf("expected protected importantNotice dg-cal-notice to survive fast-drop, saw %v", gotSeen)
	}
	if len(gotModels) != 1 || gotModels[0] != DefaultTriageBriefingSynthesisModel {
		t.Fatalf("expected high-priority batch (>=75) to escalate synthesis model to %q, got %v", DefaultTriageBriefingSynthesisModel, gotModels)
	}

	noiseItem, _ := eng.store.GetDigestItem("dg-noise")
	if noiseItem.Status != DigestStatusNoise || noiseItem.ReadSource != "jev_triage" {
		t.Fatalf("expected dg-noise archived via jev_triage, got status=%s read_source=%s", noiseItem.Status, noiseItem.ReadSource)
	}

	// Verify ListLiveBriefingItems orders higher priority_score ahead of newer-updated lower priority_score within same urgency tier.
	live, err := eng.store.ListLiveBriefingItems(24)
	if err != nil {
		t.Fatal(err)
	}
	hiIdx, loIdx := -1, -1
	for i, it := range live {
		switch it.ID {
		case "dg-hi":
			hiIdx = i
		case "dg-lo":
			loIdx = i
		}
	}
	if hiIdx < 0 || loIdx < 0 || hiIdx > loIdx {
		t.Fatalf("expected older high-priority dg-hi (%d) sorted before newer lower-priority dg-lo (%d): %+v", hiIdx, loIdx, live)
	}
	if live[hiIdx].PriorityScore < 85 {
		t.Fatalf("expected dg-hi priority_score boosted from Jev probs + top_card, got %d", live[hiIdx].PriorityScore)
	}
}

func TestTriageMergeIntoActiveBriefingUpdatesFieldsAndSemanticAutoClear(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			http.NotFound(w, r)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if maybeHandleMockDigestSynthesis(w, r) {
				return
			}
			raw, _ := json.Marshal(map[string]any{
				"decisions": []map[string]any{
					{
						"id":                   "dg-new-merge",
						"action":               "direct_notify",
						"merge_into_digest_id": "dg-act-merge",
						"channel":              "work",
						"urgency":              "action",
						"title":                "PR #42 failing lint on CI",
						"brief_line":           "PR #42 CI failed on web-lint after rebase",
						"summary":              "Latest commit pushed fixes but Biome flagged formatting.",
						"suggested_action":     "Run make fmt and push",
						"live_status":          "CI failed",
						"priority_score":       82,
						"priority_reason":      "CI regression on open PR",
						"watch_condition":      "PR #42 CI passes",
						"next_check_minutes":   20,
						"triage_note":          "Updated active briefing with CI failure",
					},
					{
						"id":                  "dg-new-clear",
						"action":              "handled",
						"resolve_briefing_id": "dg-act-clear",
						"resolution_reason":   "Staging deploy finished and smoke suite passed",
						"channel":             "work",
						"title":               "Deploy verification",
						"summary":             "Smoke tests green.",
						"triage_note":         "Resolved prior alert",
					},
				},
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(raw)}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.APIKey = "sk-test"
	cfg.Events.Triage.JevScoringEnabled = new(false)
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	past := formatTimerUTC(now.Add(-15 * time.Second))
	for _, it := range []DigestItem{
		{ID: "dg-act-merge", Category: "github", SuggestedChannel: "work", Subject: "github:org/repo#42", TraceKey: "gh:pr:42", Title: "PR #42 opened", BriefingLine: "PR #42 awaiting CI", Summary: "Initial PR open", Severity: "info", Status: DigestStatusNotified, BriefingUrgency: "fyi", LiveStatus: "CI running", PriorityScore: 40, EventCount: 1, CreatedAt: past, UpdatedAt: past},
		{ID: "dg-act-clear", Category: "ci", SuggestedChannel: "work", Subject: "ci:staging", Title: "Staging deploy slow", BriefingLine: "Staging deploy delayed", Summary: "Waiting on smoke check.", Severity: "warn", Status: DigestStatusNotified, BriefingUrgency: "action", PriorityScore: 70, EventCount: 1, CreatedAt: past, UpdatedAt: past},
		{ID: "dg-new-merge", Category: "github", SuggestedChannel: "work", Subject: "github:org/repo#42", TraceKey: "gh:pr:42", Title: "PR #42 check failed", Summary: "Biome check failed", Severity: "error", Status: DigestStatusOpen, EventCount: 1, SettleUntil: past, CreatedAt: past, UpdatedAt: past},
		{ID: "dg-new-clear", Category: "ci", SuggestedChannel: "work", Subject: "ci:staging-done", Title: "Staging smoke green", Summary: "All checks passed", Severity: "info", Status: DigestStatusOpen, EventCount: 1, SettleUntil: past, CreatedAt: past, UpdatedAt: past},
	} {
		if _, err := eng.store.UpsertDigestItem(it); err != nil {
			t.Fatal(err)
		}
	}

	st := eng.RunTriageSweep(t.Context(), now, TriageSweepOptions{Mode: "sweep"})
	if st.HandledCount != 2 {
		t.Fatalf("expected 2 handled outcomes (merged + resolved), got %+v", st)
	}

	merged, _ := eng.store.GetDigestItem("dg-act-merge")
	if merged.BriefingLine != "PR #42 CI failed on web-lint after rebase" ||
		merged.LiveStatus != "CI failed" ||
		merged.WatchCondition != "PR #42 CI passes" ||
		merged.BriefingSuggestedAction != "Run make fmt and push" ||
		merged.PriorityScore != 82 ||
		merged.EventCount < 2 {
		t.Fatalf("expected in-place merged briefing update, got %+v", merged)
	}

	cleared, _ := eng.store.GetDigestItem("dg-act-clear")
	if cleared.Status != DigestStatusHandled || cleared.ReadSource != "triage_auto_clear" || cleared.LiveStatus != "Resolved" {
		t.Fatalf("expected semantic auto-clear on dg-act-clear, got %+v", cleared)
	}

	board, err := eng.GetLiveBriefingBoard(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(board.RecentlyCleared) == 0 || board.RecentlyCleared[0].DigestID != "dg-act-clear" {
		t.Fatalf("expected dg-act-clear in RecentlyCleared, got %+v", board.RecentlyCleared)
	}
}

func TestResearchBriefActionAndSchedulerDrivenRecurringWatch(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			// Used for post-worker Jev re-scoring.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"pri_card": map[string]any{
						"choice":        "critical",
						"confidence":    0.91,
						"probabilities": map[string]float64{"critical": 0.70, "high": 0.25, "medium": 0.05},
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if maybeHandleMockDigestSynthesis(w, r) {
				return
			}
			raw, _ := json.Marshal(map[string]any{
				"decisions": []map[string]any{
					{
						"id":                 "dg-res-1",
						"action":             "research_brief",
						"channel":            "work",
						"urgency":            "action",
						"title":              "Check deploy PR status",
						"brief_line":         "Checking deploy PR status in Slack & CI",
						"summary":            "Gathering recent replies before interrupting.",
						"suggested_action":   "Review findings once research finishes",
						"live_status":        "Researching…",
						"priority_score":     58,
						"priority_reason":    "deploy pending",
						"watch_condition":    "PR #55 checks green and approved",
						"next_check_minutes": 30,
						"watch_max_checks":   2,
					},
				},
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(raw)}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/api/v1"
	cfg.APIKey = "sk-test"
	cfg.Events.Triage.JevScoringEnabled = new(false)
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now().UTC().Truncate(time.Second)
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-res-1", Category: "slack", SuggestedChannel: "work", Subject: "slack:C9:t1",
		Title: "Deploy question in #ops", Summary: "Wait for CI + Alice", Severity: "warn",
		Status: DigestStatusOpen, EventCount: 1, SettleUntil: formatTimerUTC(t0.Add(-5 * time.Second)),
		CreatedAt: formatTimerUTC(t0.Add(-1 * time.Minute)), UpdatedAt: formatTimerUTC(t0.Add(-1 * time.Minute)),
	}); err != nil {
		t.Fatal(err)
	}

	st := eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep"})
	if st.DirectNotifiedCount != 1 {
		t.Fatalf("expected research_brief to surface 1 live card, got %+v", st)
	}

	card, _ := eng.store.GetDigestItem("dg-res-1")
	if card.Status != DigestStatusNotified || card.BriefingState != "researching" || card.LiveStatus != "Researching…" || card.WatchMaxChecks != 2 || card.EscalatedTopicID != "" {
		t.Fatalf("unexpected research_brief card state: %+v", card)
	}
	topics, _ := eng.store.ListTopics("work", 1, true)
	for _, top := range topics {
		if strings.Contains(top.Title, "Deploy question") {
			t.Fatalf("expected research_brief not to create chat topic, found %+v", top)
		}
	}

	inboxItems, err := eng.store.ListInbox("", 20)
	if err != nil {
		t.Fatal(err)
	}
	var synthEv *InboxEvent
	for i := range inboxItems {
		if inboxItems[i].Source == briefingSynthesizeSource {
			synthEv = &inboxItems[i]
			break
		}
	}
	if synthEv == nil {
		t.Fatalf("expected silent briefing_synthesize worker job queued, got %+v", inboxItems)
	}
	if synthEv.ModelOverride != DefaultTriageBriefingModel {
		t.Fatalf("expected briefing worker model=%q, got %q", DefaultTriageBriefingModel, synthEv.ModelOverride)
	}
	_ = eng.store.FinishInbox(synthEv.ID, "done", "")

	// Enable Jev for post-worker re-scoring when worker commits an update with custom next_check_minutes=45.
	cfg.Events.Triage.JevScoringEnabled = new(true)
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	if _, cErr := eng.execCommitBriefingUpdates(t.Context(), map[string]any{
		"updates": []map[string]any{
			{
				"digest_id":          "dg-res-1",
				"expected_revision":  card.Revision,
				"outcome":            "update",
				"brief_line":         "PR #55 failed integration test; Alice asked for hotfix",
				"summary":            "CI run #22 failed on integration suite.",
				"suggested_action":   "Push hotfix commit",
				"live_status":        "CI failed · recheck 45m",
				"watch_condition":    "Wait for hotfix CI green",
				"next_check_minutes": 45,
			},
		},
	}, nil); cErr != nil {
		t.Fatalf("execCommitBriefingUpdates failed: %v", cErr)
	}

	afterWorker, _ := eng.store.GetDigestItem("dg-res-1")
	if afterWorker.PriorityScore < 85 || afterWorker.BriefingCheckCount != 1 {
		t.Fatalf("expected Jev re-scored priority>=85 and check_count=1, got %+v", afterWorker)
	}

	// Scheduler tick past next_check_at (50m later) with 0 open digests triggers briefing_recheck independently.
	eng.maybeRunDueBriefingRechecks(t.Context(), t0.Add(50*time.Minute))
	recheckDue, _ := eng.store.ListDueBriefingRecheckItems(formatTimerUTC(t0.Add(50*time.Minute)), 8)
	if len(recheckDue) != 1 || recheckDue[0].ID != "dg-res-1" {
		t.Fatalf("expected dg-res-1 due for recheck at +50m, got %+v", recheckDue)
	}
	afterRecheckInbox, _ := eng.store.ListInbox("", 20)
	foundRecheck := false
	for _, ev := range afterRecheckInbox {
		if ev.Source == briefingRecheckSource {
			foundRecheck = true
			break
		}
	}
	if !foundRecheck {
		t.Fatalf("expected independent scheduler wake to enqueue briefing_recheck job, got %+v", afterRecheckInbox)
	}

	// Commit check #2 reaching watch_max_checks=2 -> item is excluded from future ListDueBriefingRecheckItems.
	if _, cErr := eng.execCommitBriefingUpdates(t.Context(), map[string]any{
		"updates": []map[string]any{
			{
				"digest_id":          "dg-res-1",
				"expected_revision":  afterWorker.Revision,
				"outcome":            "update",
				"live_status":        "Max checks reached",
				"next_check_minutes": 15,
			},
		},
	}, nil); cErr != nil {
		t.Fatalf("second execCommitBriefingUpdates failed: %v", cErr)
	}
	capped, _ := eng.store.ListDueBriefingRecheckItems(formatTimerUTC(t0.Add(120*time.Minute)), 8)
	for _, it := range capped {
		if it.ID == "dg-res-1" {
			t.Fatalf("expected dg-res-1 with check_count==watch_max_checks(2) excluded from future rechecks")
		}
	}
}

func TestBriefingStarIntegrationWithJevWorkerAndBoard(t *testing.T) {
	t.Parallel()

	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC().Truncate(time.Second)
	nowISO := formatTimerUTC(now)

	flaggedBrief := &DigestBrief{
		Situation:    "Alice asked <@U01234567> in C01234567 about prod cutover.",
		Task:         "Confirm cutover window in C01234567.",
		CurrentState: "needs_reply",
		StateDetail:  "Waiting on reply in C01234567",
		Revision:     1,
	}
	plainItem := DigestItem{
		ID:               "dg-star-drop",
		Category:         "slack",
		SuggestedChannel: "general",
		Subject:          "slack:C999:noise",
		Title:            "Routine status heartbeat",
		Summary:          "All green",
		Severity:         "info",
		Status:           DigestStatusOpen,
		EventCount:       1,
		CreatedAt:        nowISO,
		UpdatedAt:        nowISO,
	}
	flaggedItem := DigestItem{
		ID:               "dg-star-keep",
		Category:         "slack",
		SuggestedChannel: "work",
		Subject:          "slack:T1:C01234567:ts1",
		Title:            "Cutover question",
		Summary:          "Alice asked about prod cutover.",
		Severity:         "info",
		Status:           DigestStatusOpen,
		EventCount:       1,
		Brief:            flaggedBrief,
		CreatedAt:        nowISO,
		UpdatedAt:        nowISO,
	}
	var err error
	if plainItem, err = eng.store.UpsertDigestItem(plainItem); err != nil {
		t.Fatal(err)
	}
	if flaggedItem, err = eng.store.UpsertDigestItem(flaggedItem); err != nil {
		t.Fatal(err)
	}

	var st TriageStatus
	surviving := eng.applyJevFastNoiseDrop(
		[]DigestItem{plainItem, flaggedItem},
		map[string]jevCardScore{
			"dg-star-drop": {Disposition: "noise", Confidence: 0.95, PriorityScore: 5, PriorityTier: "ignore"},
			"dg-star-keep": {Disposition: "noise", Confidence: 0.95, PriorityScore: 70, PriorityTier: "high"},
		},
		nowISO,
		&st,
	)
	if len(surviving) != 1 || surviving[0].ID != "dg-star-keep" || st.NoiseCount != 1 {
		t.Fatalf("expected needs_reply STAR card protected from fast noise drop, got surviving=%+v status=%+v", surviving, st)
	}
	if score := fallbackPriorityScoreForItem(flaggedItem, "fyi"); score != 70 {
		t.Fatalf("expected needs_reply fallback priority=70, got %d", score)
	}

	chs, uids := collectSlackLookupInputsForItem(flaggedItem)
	if len(chs) != 1 || chs[0] != "C01234567" || len(uids) != 1 || uids[0] != "U01234567" {
		t.Fatalf("expected Slack IDs extracted from STAR brief, got chs=%v uids=%v", chs, uids)
	}
	resolved := applySlackDisplayNamesToItems(
		[]DigestItem{flaggedItem},
		map[string]map[string]string{"C01234567": {"display": "#prod-ops"}},
		map[string]string{"U01234567": "alice"},
	)
	ctxJSON := eng.buildBriefingWorkerContext(t.Context(), resolved)
	if !strings.Contains(ctxJSON, "#prod-ops") || !strings.Contains(ctxJSON, "@alice") || !strings.Contains(ctxJSON, `"brief":`) {
		t.Fatalf("expected worker context to contain STAR brief with resolved Slack tokens, got %s", ctxJSON)
	}

	boardActive := DigestItem{
		ID:               "dg-star-board",
		Category:         "slack",
		SuggestedChannel: "work",
		Subject:          "slack:T1:C09876543:ts2",
		Title:            "Rollout approval needed",
		Summary:          "Confirm rollback threshold before deploy.",
		Severity:         "info",
		Status:           DigestStatusNotified,
		BriefingUrgency:  "action",
		BriefingLine:     "Confirm rollback threshold",
		PriorityScore:    82,
		EventCount:       1,
		Brief:            flaggedBrief,
		CreatedAt:        nowISO,
		UpdatedAt:        nowISO,
	}
	if _, err := eng.store.UpsertDigestItem(boardActive); err != nil {
		t.Fatal(err)
	}
	board, err := eng.GetLiveBriefingBoard(now)
	if err != nil {
		t.Fatalf("GetLiveBriefingBoard failed: %v", err)
	}
	if len(board.Items) != 1 || board.Items[0].Brief == nil || board.Items[0].LiveStatus != "Waiting on reply in C01234567" {
		t.Fatalf("expected live briefing item with STAR brief and derived LiveStatus, got %+v", board.Items)
	}

	state := eng.buildJevBatchState(eng.Config(), []DigestItem{flaggedItem}, []DigestItem{boardActive}, "sweep")
	rawState, _ := json.Marshal(state)
	if !strings.Contains(string(rawState), `"brief_state":"needs_reply"`) || !strings.Contains(string(rawState), `"brief_detail":"Waiting on reply in C01234567"`) {
		t.Fatalf("expected active_briefings STAR state attached to Jev state, got %s", rawState)
	}
}
