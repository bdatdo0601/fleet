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

func TestTriageRulesOrderingSimulationAndHitCounters(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID:        "r-custom-first",
		Position:  1,
		Name:      "Escalate prod alerts",
		Enabled:   true,
		Origin:    TriageRuleOriginUser,
		MatchExpr: `severity == "warn" && source == "prod-mon"`,
		Action:    TriageRuleActionEscalateTopic,
		ActionParams: TriageRuleActionParams{
			Channel:    "work",
			Priority:   95,
			NotifyMode: "urgent",
		},
		Reason: "prod alert rule",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID:        "r-custom-second",
		Position:  5,
		Name:      "Broad prod route",
		Enabled:   true,
		Origin:    TriageRuleOriginUser,
		MatchExpr: `source == "prod-mon"`,
		Action:    TriageRuleActionSurfaceBriefing,
	}); err != nil {
		t.Fatal(err)
	}

	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 1001, Type: "infra.alert", Severity: "warn", Source: "prod-mon",
		Subject: "prod:db", Title: "Primary DB latency high",
	}, now)

	st := eng.RunTriageSweep(t.Context(), now.Add(time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if st.InvestigatedCount != 1 {
		t.Fatalf("expected earlier escalate rule to win over later surface rule, got %+v", st)
	}

	rules, _ := eng.store.ListTriageRules()
	var firstHit int
	for _, r := range rules {
		if r.ID == "r-custom-first" {
			firstHit = r.HitCount
		}
	}
	if firstHit < 1 {
		t.Fatalf("expected r-custom-first hit_count >= 1, got %d", firstHit)
	}

	// Simulate dry-run against stored events & packets.
	sim, err := eng.SimulateTriageRule(`source == "prod-mon"`, 10)
	if err != nil {
		t.Fatal(err)
	}
	if mc, _ := sim["match_count"].(int); mc < 1 {
		t.Fatalf("expected SimulateTriageRule to match >=1 packet, got %+v", sim)
	}
}

func TestConversationSubjectCoalescingAndTrustDowngrade(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)

	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 201, Type: "slack.message", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:T1:C10:500.1", Title: "Message 1",
		Payload: makeConvPayload("slack", "T1", "C10", "channel", "", "500.1", "500.1", "message", nil),
	}, now)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 202, Type: "slack.reply", Severity: "warn", Source: "plugin:slacker",
		Subject: "slack:T1:C10:500.2", Title: "Message 2",
		Payload: makeConvPayload("slack", "T1", "C10", "channel", "500.1", "500.1", "500.2", "reply", nil),
	}, now.Add(5*time.Second))

	page, err := eng.store.ListDigestPacketsPage(DigestListOptions{PacketState: PacketStateCollecting, Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("expected both Slack events coalesced by root thread trace_key into 1 packet, got %+v (err=%v)", page, err)
	}
	pkt := page.Items[0]
	if pkt.EventCount != 2 || pkt.Severity != "warn" || pkt.Trusted {
		t.Fatalf("expected EventCount=2, Severity=warn, Trusted=false, got %+v", pkt)
	}
}

func TestExecuteBriefingActionAndSiblingIsolation(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})

	brA, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-act-a", ChannelID: "general", TraceKey: "github:org/repo#10",
		Category: "github", Subject: "github:org/repo#10", Headline: "PR #10 needs review",
		Summary: "Review changes in auth.go", State: BriefingStateActive, Urgency: "action",
		Bindings: []TopicBinding{{Provider: "github", ChannelID: "github:org/repo#10", Subject: "github:org/repo#10"}},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	brB, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-act-b", ChannelID: "general", TraceKey: "slack:work:C2:200.1",
		Category: "slack", Subject: "slack:work:C2:200.1", Headline: "Slack question from Alex",
		Summary: "Are metrics fixed?", State: BriefingStateActive, Urgency: "action",
		Bindings: []TopicBinding{{Provider: "slack", Account: "work", ChannelID: "C2", ThreadTS: "200.1", Subject: "slack:work:C2:200.1"}},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Open thread on brA -> seeds ONLY brA, leaves brB active.
	resOpen, err := eng.ExecuteDigestAction(t.Context(), brA.ID, "open_thread", "general", "", 0, 0)
	if err != nil || resOpen["topic_id"] == "" {
		t.Fatalf("expected open_thread topic created, got res=%+v err=%v", resOpen, err)
	}
	topicIDA := resOpen["topic_id"].(string)
	topMsgs, _ := eng.store.ListTopicContextMessages("general", 1, topicIDA, 10)
	if len(topMsgs) != 1 || !strings.Contains(topMsgs[0].Content, "Review changes in auth.go") || strings.Contains(topMsgs[0].Content, "Are metrics fixed?") {
		t.Fatalf("expected topic seeded with ONLY brA context, got %+v", topMsgs)
	}
	bindingsA, _ := eng.store.ListTopicBindings(topicIDA)
	if len(bindingsA) != 1 || bindingsA[0].Subject != "github:org/repo#10" {
		t.Fatalf("expected ONLY brA binding attached, got %+v", bindingsA)
	}
	gotB, _ := eng.store.GetBriefingItem(brB.ID)
	if gotB.State != BriefingStateActive {
		t.Fatalf("expected sibling brB still active, got %+v", gotB)
	}

	// Investigate on brB -> creates topic + enqueues event_batch turn isolated to brB.
	resInv, err := eng.ExecuteDigestAction(t.Context(), brB.ID, "investigate", "general", "Check grafana too", 0, 0)
	if err != nil || resInv["topic_id"] == "" {
		t.Fatalf("expected investigate action to succeed, got res=%+v err=%v", resInv, err)
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || !strings.Contains(inbox[0].PayloadJSON, "Check grafana too") || strings.Contains(inbox[0].PayloadJSON, "auth.go") {
		t.Fatalf("expected investigate inbox turn isolated to brB, got %+v", inbox)
	}

	// Done and add_rule actions via Triage command APIs.
	_, _ = eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-done", ChannelID: "general", TraceKey: "tr-done", Category: "other", Headline: "Done", State: BriefingStateActive,
	}, "", "")
	if resDone, err := eng.ExecuteDigestAction(t.Context(), "br-done", "done", "", "", 0, 0); err != nil {
		t.Fatalf("done failed: %v", err)
	} else if got, _ := eng.store.GetBriefingItem("br-done"); got.State != BriefingStateResolved {
		t.Fatalf("expected br-done state=resolved, got %+v (res=%+v)", got, resDone)
	}

	_, _ = eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-ign", ChannelID: "general", TraceKey: "slack:work:C2:99", Category: "slack", Subject: "slack:work:C2:99", Headline: "Route Bots", State: BriefingStateActive,
	}, "", "")
	if resRule, err := eng.ExecuteDigestActionWithOptions(t.Context(), "br-ign", DigestActionOptions{
		Action:     "add_rule",
		RuleName:   "Route C2 bot",
		RuleAction: TriageRuleActionSurfaceBriefing,
		MatchExpr:  `subject == "slack:work:C2:99"`,
		Hours:      4,
	}); err != nil {
		t.Fatalf("add_rule failed: %v", err)
	} else if r, ok := resRule["rule"].(TriageRule); !ok || r.Action != TriageRuleActionSurfaceBriefing {
		t.Fatalf("expected add_rule to persist surface_briefing TriageRule, got %+v", resRule)
	}
	if brIgnAfter, _ := eng.store.GetBriefingItem("br-ign"); brIgnAfter.State != BriefingStateDismissed {
		t.Fatalf("expected br-ign dismissed by add_rule, got %+v", brIgnAfter)
	}
}

func TestFreeformReplyAndCompoundSplitLazyTopicSeeding(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"target_topic": map[string]any{
						"choice":        "triage:dg-free-1",
						"probabilities": map[string]float64{"triage:dg-free-1": 0.91, "triage:dg-free-2": 0.04, "new_topic": 0.05},
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"content": `{"parts":[{"topic_id":"triage:dg-free-2","title":"Slack outage follow-up","text":"Check the outage alerts thread"},{"topic_id":"new_topic","title":"Grocery reminder","text":"Buy coffee beans"}]}`,
					},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	bMsg, _ := eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: 1, Role: "assistant", Source: "triage", Content: "Briefing",
	})
	_, _ = eng.store.CreateBriefingItem(BriefingItem{
		ID: "dg-free-1", ChannelID: "general", TraceKey: "github:org/repo#77", Category: "github", Subject: "github:org/repo#77",
		Headline: "Dependabot PR #77", Summary: "Secret token bump info only", State: BriefingStateActive, Urgency: "fyi",
		BriefingMessageID: bMsg.ID, Trusted: false,
		Bindings: []TopicBinding{{Provider: "github", ChannelID: "github:org/repo#77", Subject: "github:org/repo#77"}},
	}, "", "")
	_, _ = eng.store.CreateBriefingItem(BriefingItem{
		ID: "dg-free-2", ChannelID: "general", TraceKey: "slack:work:C9:900.1", Category: "slack", Subject: "slack:work:C9:900.1",
		Headline: "Outage alerts thread", Summary: "Redis latency spike", State: BriefingStateActive, Urgency: "action",
		BriefingMessageID: bMsg.ID, Trusted: true,
		Bindings: []TopicBinding{{Provider: "slack", Account: "work", ChannelID: "C9", ThreadTS: "900.1", Subject: "slack:work:C9:900.1"}},
	}, "", "")

	ch, _ := eng.store.GetChannel("general")
	assistRes, aErr := eng.ComposerAssist(t.Context(), ComposerAssistRequest{
		Channel:   "general",
		Draft:     "Please look closer at PR #77",
		ReplyToID: bMsg.ID,
	})
	if aErr != nil {
		t.Fatal(aErr)
	}
	if assistRes.Topic == nil || assistRes.Topic.Mode != "briefing" || assistRes.Topic.BriefingDigestID != "dg-free-1" {
		t.Fatalf("expected pre-send ComposerAssist to match briefing dg-free-1, got %+v", assistRes.Topic)
	}
	payload := map[string]any{"reply_to_id": bMsg.ID, "briefing_digest_id": assistRes.Topic.BriefingDigestID}
	resolvedID, _, split := eng.resolveChatOrNonChatTopic(
		t.Context(), cfg, *ch, InboxEvent{ID: 1, ChannelID: "general", Source: "chat"}, payload, "Please look closer at PR #77", 0,
	)
	if split || resolvedID == "" {
		t.Fatalf("expected single dedicated topic for matched briefing item dg-free-1, got split=%v id=%q", split, resolvedID)
	}
	if strArg(payload, "triage_seed_digest_id") != "dg-free-1" || payload["untrusted_event"] != true {
		t.Fatalf("expected payload seeded with dg-free-1 and untrusted_event=true, got %+v", payload)
	}
	topBindings, _ := eng.store.ListTopicBindings(resolvedID)
	if len(topBindings) != 1 || topBindings[0].Subject != "github:org/repo#77" {
		t.Fatalf("expected ONLY dg-free-1 binding attached to new topic, got %+v", topBindings)
	}
	tail := []Message{{Role: "user", Content: "Please look closer at PR #77"}}
	msgs := eng.prepareTurnMessages(t.Context(), cfg, *ch, tail, "chat", "Please look closer at PR #77", turnOptions{
		TopicID: resolvedID, InboxPayload: payload,
	})
	var combined strings.Builder
	for _, m := range msgs {
		_, _ = fmt.Fprint(&combined, m.Content)
	}
	if !strings.Contains(combined.String(), "Secret token bump info only") || strings.Contains(combined.String(), "Redis latency spike") {
		t.Fatalf("expected turn context seeded ONLY with dg-free-1 (no sibling leakage), got %q", combined.String())
	}

	// Compound split matching virtual triage:dg-free-2 alongside a standalone new_topic.
	briefingCands := eng.loadBriefingDigestCandidates(*ch, bMsg.ID)
	if ok := eng.dispatchCompoundSplit(t.Context(), cfg, *ch, InboxEvent{ChannelID: "general", Source: "chat"}, map[string]any{}, "Check the outage alerts thread and also remind me to buy coffee beans", 0, nil, briefingCands); !ok {
		t.Fatal("expected dispatchCompoundSplit to succeed")
	}
	splitInbox, _ := eng.store.ListInbox("queued", 10)
	if len(splitInbox) != 2 {
		t.Fatalf("expected 2 compound split inbox items, got %+v", splitInbox)
	}
	var seededOutageTopID, otherTopID string
	for _, it := range splitInbox {
		if strings.Contains(it.PayloadJSON, "Check the outage alerts thread") {
			seededOutageTopID = it.TopicID
		} else {
			otherTopID = it.TopicID
		}
	}
	if seededOutageTopID == "" || otherTopID == "" {
		t.Fatalf("expected split topics for both parts, got %+v", splitInbox)
	}
	outageMsgs, _ := eng.store.ListTopicContextMessages("general", 1, seededOutageTopID, 10)
	if !slices.ContainsFunc(outageMsgs, func(m Message) bool {
		return strings.Contains(fmt.Sprint(m.Content), "Redis latency spike") && !strings.Contains(fmt.Sprint(m.Content), "Secret token bump")
	}) {
		t.Fatalf("expected outage split topic seeded ONLY with dg-free-2, got %+v", outageMsgs)
	}
	outageBindings, _ := eng.store.ListTopicBindings(seededOutageTopID)
	if len(outageBindings) != 1 || outageBindings[0].Subject != "slack:work:C9:900.1" {
		t.Fatalf("expected dg-free-2 binding attached to outage split topic, got %+v", outageBindings)
	}
	otherBindings, _ := eng.store.ListTopicBindings(otherTopID)
	if len(otherBindings) != 0 {
		t.Fatalf("expected 0 bindings on unrelated split topic, got %+v", otherBindings)
	}
}

func TestTriageDeferAndRuleSuggestionLifecycle(t *testing.T) {
	t.Parallel()
	var step int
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
		var resp map[string]any
		if len(payload.Packets) > 0 {
			step++
			if step == 1 {
				resp = map[string]any{
					"routes": []map[string]any{{
						"digest_id":     payload.Packets[0].DigestID,
						"route":         triageRouteDefer,
						"defer_minutes": 10,
						"wait_for":      "ci completion",
						"on_timeout":    "surface",
						"reason":        "Waiting for CI result",
					}},
				}
			} else {
				resp = map[string]any{
					"routes": []map[string]any{{
						"digest_id": payload.Packets[0].DigestID,
						"route":     triageRouteSynthesize,
						"channel":   "work",
					}},
					"rule_suggestions": []map[string]any{{
						"digest_id":  payload.Packets[0].DigestID,
						"name":       "Defer green deploy info",
						"match_expr": `source == "deploy" && severity == "info"`,
						"action":     TriageRuleActionDeferToSchedule,
						"reason":     "Routine info ping",
					}},
				}
			}
		} else {
			resp = map[string]any{
				"cards": []map[string]any{{
					"digest_id":      payload.Items[0].DigestID,
					"notify_mode":    "silent",
					"urgency":        "fyi",
					"priority_score": 40,
					"headline":       "Deploy completed",
					"summary":        "All green",
				}},
			}
		}
		raw, _ := json.Marshal(resp)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	on := true
	cfg.Events.Triage.SuggestRules = &on
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	pkt := seedCollectingDigestPacket(t, eng, "deploy:stage", "work", "deploy", "info", "Deploy started", "Stage deploy", 601, t0.Add(-5*time.Second))

	st1 := eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})
	if st1.DeferredCount != 1 {
		t.Fatalf("expected 1 deferred packet, got %+v", st1)
	}
	deferredPkt, _ := eng.store.GetDigestPacket(pkt.ID)
	if deferredPkt.PacketState != PacketStateDeferred || deferredPkt.DeferCount != 1 {
		t.Fatalf("expected packet in deferred state with defer_count=1, got %+v", deferredPkt)
	}

	// Once defer_until passes, next sweep re-evaluates packet -> creates briefing + saves RuleSuggestion.
	st2 := eng.RunTriageSweep(t.Context(), t0.Add(11*time.Minute), TriageSweepOptions{Mode: "sweep"})
	if st2.DirectNotifiedCount != 1 {
		t.Fatalf("expected due deferred packet re-triaged, got %+v", st2)
	}

	sugs, _ := eng.store.ListTriageRuleSuggestions("pending", 10)
	if len(sugs) != 1 || sugs[0].Action != TriageRuleActionDeferToSchedule {
		t.Fatalf("expected 1 pending rule suggestion saved, got %+v", sugs)
	}
	acceptedRule, _, aErr := eng.store.AcceptTriageRuleSuggestion(sugs[0].ID)
	if aErr != nil || acceptedRule.ID == "" {
		t.Fatalf("AcceptTriageRuleSuggestion failed: %v", aErr)
	}
}

func TestTriageDoesNotRetryNonRetryable4xx(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		attempts int
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		attempts++
		mu.Unlock()
		http.Error(w, `{"error":{"message":"No endpoints found matching your data policy (Zero data retention)"}}`, http.StatusNotFound)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	pkt := seedCollectingDigestPacket(t, eng, "other:zdr", "general", "other", "info", "ZDR mismatch", "Policy mismatch", 701, t0.Add(-5*time.Second))

	_ = eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})
	mu.Lock()
	gotAttempts := attempts
	mu.Unlock()
	if gotAttempts != 1 {
		t.Fatalf("expected 1 LLM attempt for non-retryable 404, got %d", gotAttempts)
	}
	got, err := eng.store.GetDigestPacket(pkt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PacketState != PacketStateTriaged || got.TriageOutcome != TriageOutcomeSurfaced {
		t.Fatalf("expected immediate deterministic fallback surfacing on non-retryable 404, got %+v", got)
	}
}

func TestTriageDecisionMaxTokensAndTruncatedStrictRejection(t *testing.T) {
	t.Parallel()
	if triageMinBatchMaxTokens != 4096 || triageMaxBatchMaxTokens != 8192 {
		t.Fatalf("expected triage batch bounds [4096, 8192], got [%d, %d]", triageMinBatchMaxTokens, triageMaxBatchMaxTokens)
	}
	if maxCompleteTextLengthRetryCap != 16384 {
		t.Fatalf("expected maxCompleteTextLengthRetryCap=16384, got %d", maxCompleteTextLengthRetryCap)
	}
	for _, tc := range []struct {
		cards int
		want  int
	}{
		{cards: 1, want: 4096},
		{cards: 3, want: 4096},
		{cards: 4, want: 4400},
		{cards: 8, want: 6400},
		{cards: 20, want: 8192},
	} {
		if got := triageMaxTokensForBatch(tc.cards); got != tc.want {
			t.Fatalf("triageMaxTokensForBatch(%d) = %d, want %d", tc.cards, got, tc.want)
		}
	}

	clampedCfg := DefaultConfig()
	clampedCfg.Compaction.ModelContextWindows = map[string]int{
		DefaultTriageModel: 3072,
	}
	if got := triageBatchMaxTokens(clampedCfg, DefaultTriageModel, 8); got != 3072 {
		t.Fatalf("expected triageBatchMaxTokens clamped to model context window 3072, got %d", got)
	}
	localCfg := DefaultConfig()
	localCfg.LocalLLM.Enabled = true
	localCfg.LocalLLM.NumCtx = 4096
	if got := triageBatchMaxTokens(localCfg, "local/qwen3:8b", 8); got != 4096 {
		t.Fatalf("expected triageBatchMaxTokens clamped to local num_ctx 4096, got %d", got)
	}

	var (
		mu      sync.Mutex
		mode    string
		maxSeen []int
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
			Messages  []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		maxSeen = append(maxSeen, body.MaxTokens)
		curMode := mode
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if curMode == "retry_succeeds" && len(maxSeen) == 2 {
			var payload struct {
				Packets []struct {
					DigestID string `json:"digest_id"`
				} `json:"packets"`
			}
			for _, m := range body.Messages {
				if m.Role == "user" {
					_ = json.Unmarshal([]byte(m.Content), &payload)
				}
			}
			raw, _ := json.Marshal(map[string]any{
				"routes": []map[string]any{{
					"digest_id": payload.Packets[0].DigestID,
					"route":     triageRouteSynthesize,
					"channel":   "general",
					"reason":    "Recovered on retry",
				}},
			})
			writeOpenRouterCompletionJSON(w, string(raw), "stop")
			return
		}
		_, _ = w.Write([]byte(`{"provider":"DeepSeek","choices":[{"finish_reason":"length","message":{"content":"","reasoning":"thinking..."}}],"usage":{"prompt_tokens":500,"completion_tokens":2048,"completion_tokens_details":{"reasoning_tokens":2048}}}`))
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	cfg.Events.Triage.Model = DefaultTriageModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	cfg = eng.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	pkt := seedCollectingDigestPacket(t, eng, "other:trunc", "general", "other", "info", "Large packet", "Body", 801, now)
	queue := []stage2LLMRequestPacket{{Packet: pkt}}

	// 1. When 2048 truncates due to reasoning spend, retry doubles to 4096 and succeeds.
	mu.Lock()
	mode = "retry_succeeds"
	maxSeen = nil
	mu.Unlock()
	routes, err := eng.callStage1RouterLLM(t.Context(), cfg, tCfg, queue, nil, nil, nil, now)
	if err != nil || len(routes) != 1 || routes[pkt.ID].Reason != "Recovered on retry" {
		t.Fatalf("expected length retry recovery at 4096, got routes=%+v err=%v", routes, err)
	}
	mu.Lock()
	gotMax := slices.Clone(maxSeen)
	mu.Unlock()
	if !slices.Equal(gotMax, []int{2048, 4096}) {
		t.Fatalf("expected max_tokens [2048 4096], got %v", gotMax)
	}

	// 2. When both 2048 and 4096 exhaust on length, strict completion surfaces empty/truncated error.
	mu.Lock()
	mode = "always_length"
	maxSeen = nil
	mu.Unlock()
	_, err = eng.callStage1RouterLLM(t.Context(), cfg, tCfg, queue, nil, nil, nil, now)
	if err == nil || !strings.Contains(err.Error(), "empty content") {
		t.Fatalf("expected empty content error when doubled retry still truncates, got %v", err)
	}
	mu.Lock()
	gotMax = slices.Clone(maxSeen)
	mu.Unlock()
	if !slices.Equal(gotMax, []int{2048, 4096}) {
		t.Fatalf("expected max_tokens [2048 4096] on always_length, got %v", gotMax)
	}
}
