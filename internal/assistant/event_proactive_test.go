package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func (e *Engine) recordOpenDigest(
	ctx context.Context,
	suggestedChannel, subject, title, summary, reason string,
	evs []events.Event,
	severity string,
) (DigestPacket, error) {
	_ = ctx
	_ = reason
	now := time.Now().UTC()
	cat, repo, sessID, sev := inferDigestCategoryAndMeta(evs)
	if severity != "" {
		sev = severity
	}
	subj, traceKey := resolveDigestBatchSubjectAndTrace(subject, evs)
	var pkt DigestPacket
	var err error
	tier := SettleTierConfig{
		ID:                 "immediate",
		Label:              "Test",
		DebounceSeconds:    0,
		MaxWaitSeconds:     0,
		MaxEventsPerPacket: 20,
	}
	if len(evs) == 0 {
		pkt, _, err = e.store.AppendEventToDigestPacket(AppendDigestEventInput{
			TraceKey:         traceKey,
			Category:         cat,
			Subject:          subj,
			SuggestedChannel: suggestedChannel,
			Title:            cmp.Or(title, subject),
			Summary:          summary,
			Severity:         sev,
			Repo:             repo,
			SessionID:        sessID,
			Trusted:          true,
			SettleTier:       tier,
			Now:              now,
		})
		return pkt, err
	}
	for i, ev := range evs {
		t, src := e.evaluateEventTrustWithSource(ev)
		var untrusted []UntrustedEventRef
		if !t {
			untrusted = resolveEventUntrustedRefs(ev, src)
		}
		evSev := strings.ToLower(strings.TrimSpace(ev.Severity))
		if evSev == "" {
			evSev = sev
		}
		rawEv := DigestRawEvent{
			RawEventID:  ev.ID,
			EventType:   ev.Type,
			Source:      ev.Source,
			Actor:       ev.Actor,
			Title:       ev.Title,
			Summary:     ev.Summary,
			Severity:    evSev,
			Trusted:     t,
			TrustSource: src,
			CreatedAt:   cmp.Or(ev.CreatedAt, formatTimerUTC(now)),
		}
		pkt, _, err = e.store.AppendEventToDigestPacket(AppendDigestEventInput{
			TraceKey:         traceKey,
			Category:         cat,
			Subject:          subj,
			SuggestedChannel: suggestedChannel,
			Title:            cmp.Or(title, subject, ev.Title),
			Summary:          cmp.Or(summary, ev.Summary),
			Severity:         cmp.Or(severity, evSev, sev),
			Repo:             repo,
			SessionID:        sessID,
			Trusted:          t,
			UntrustedEvents:  untrusted,
			Bindings: mergeDigestBindings(
				extractConversationBindingsFromEvents([]events.Event{ev}),
				extractOpsBindingsFromEvents([]events.Event{ev}),
			),
			SettleTier: tier,
			RawEvent:   rawEv,
			Now:        now.Add(time.Duration(i) * time.Millisecond),
		})
		if err != nil {
			return pkt, err
		}
	}
	return pkt, nil
}

func extractTriageMockPayload(r *http.Request) ([]map[string]any, map[string]any) {
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	var payload map[string]any
	for _, m := range req.Messages {
		if m.Role == "user" {
			_ = json.Unmarshal([]byte(m.Content), &payload)
		}
	}
	rawPackets, _ := payload["packets"].([]any)
	if len(rawPackets) == 0 {
		rawPackets, _ = payload["items"].([]any)
	}
	packets := make([]map[string]any, 0, len(rawPackets))
	for _, rp := range rawPackets {
		if m, ok := rp.(map[string]any); ok {
			packets = append(packets, m)
		}
	}
	return packets, payload
}

func isStage1MockPayload(payload map[string]any) bool {
	_, ok := payload["packets"]
	return ok
}

func marshalTriageStageMockJSON(payload map[string]any, decs []map[string]any) []byte {
	if isStage1MockPayload(payload) {
		routes := make([]map[string]any, 0, len(decs))
		for _, d := range decs {
			act := strings.ToLower(strVal(d["action"]))
			rt := triageRouteSynthesize
			switch act {
			case "escalate_topic":
				rt = triageRouteEscalateTopic
			case "defer":
				rt = triageRouteDefer
			case "resolve_briefing":
				rt = triageRouteResolve
			case "enrich_digest":
				rt = triageRouteEnrichDigest
			case "recheck_briefing":
				rt = triageRouteRecheckBriefing
			}
			row := map[string]any{
				"digest_id": d["digest_id"],
				"route":     rt,
			}
			for _, k := range []string{"target_briefing_id", "absorb_briefing_ids", "bundle_key", "matched_topic_id", "channel", "reason", "resolution_reason", "defer_minutes", "wait_for", "on_timeout"} {
				if v, ok := d[k]; ok {
					row[k] = v
				}
			}
			routes = append(routes, row)
		}
		raw, _ := json.Marshal(map[string]any{"routes": routes})
		return raw
	}
	cards := make([]map[string]any, 0, len(decs))
	for _, d := range decs {
		card := map[string]any{
			"digest_id":      d["digest_id"],
			"headline":       cmp.Or(strVal(d["headline"]), "Card"),
			"urgency":        cmp.Or(strVal(d["urgency"]), "fyi"),
			"priority_score": 50,
		}
		for _, k := range []string{"summary", "live_status", "priority_score", "priority_reason", "facts", "replace_facts", "open_loops", "keep_item_indices", "notify_mode", "reason", "watch_condition", "next_check_minutes"} {
			if v, ok := d[k]; ok {
				card[k] = v
			}
		}
		cards = append(cards, card)
	}
	raw, _ := json.Marshal(map[string]any{"cards": cards})
	return raw
}

func TestProactiveBatchRoutingDebounceBudgetsAndDecision(t *testing.T) {
	t.Parallel()
	var decisionCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, mockPayload := extractTriageMockPayload(r)
			if isStage1MockPayload(mockPayload) {
				decisionCalls++
			}
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"digest_id": strVal(c["digest_id"]),
					"action":    "escalate_topic",
					"channel":   "general",
					"group_key": strVal(c["subject"]),
					"headline":  "Investigate CI/PR alert",
					"summary":   strVal(c["subject"]),
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	cfg.Events.Triage.SettleTiers = []SettleTierConfig{{
		ID: "fast", Label: "Fast", MatchExpr: "true", DebounceSeconds: 30, MaxWaitSeconds: 120, MaxEventsPerPacket: 25,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	// Two GitHub events coalesce deterministically into one Digest packet with 0 LLM calls.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 10, Type: "github.pr.review_requested", Severity: "warn", Source: "github",
		Subject: "github:org/repo#42", Title: "Review requested on PR #42", Summary: "Add event inbox",
	}, t0)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 11, Type: "github.pr.comment", Severity: "warn", Source: "github",
		Subject: "github:org/repo#42", Title: "Comment on PR #42", Summary: "Please check TestRouter",
	}, t0.Add(5*time.Second))

	// Before settle expires, maybeRunTriageSweep waits without calling the LLM.
	eng.maybeRunTriageSweep(t.Context(), t0.Add(10*time.Second))
	if decisionCalls != 0 {
		t.Fatalf("expected triage sweep to wait for settle window, got calls=%d", decisionCalls)
	}

	// After settle window, sweep fires one batched Triage LLM call and enqueues #general turn(s).
	eng.maybeRunTriageSweep(t.Context(), t0.Add(40*time.Second))
	if decisionCalls != 1 {
		t.Fatalf("expected 1 Triage LLM call after settle window, got %d", decisionCalls)
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) == 0 || inbox[0].ChannelID != "general" || inbox[0].Source != "event" {
		t.Fatalf("expected event inbox item in #general, got %+v", inbox)
	}
	queuedAfterFirst := len(inbox)

	// Without hourly budget cap, another CI failure in the same hour also escalates cleanly.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 12, Type: "github.ci.failed", Severity: "error", Source: "github",
		Subject: "github:org/repo#99", Title: "CI failed #99",
	}, t0.Add(60*time.Second))
	st2 := eng.RunTriageSweep(t.Context(), t0.Add(5*time.Minute), TriageSweepOptions{})
	if st2.InvestigatedCount == 0 {
		t.Fatalf("expected #99 to escalate without hourly budget block, got %+v", st2)
	}
	inboxAfter, _ := eng.store.ListInbox("queued", 10)
	if len(inboxAfter) <= queuedAfterFirst {
		t.Fatalf("expected #99 to enqueue extra inbox wake without hourly cap, got %d vs %d", len(inboxAfter), queuedAfterFirst)
	}
}

func TestEventsMuteSnoozeAndTopicMatch(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	// Create an ongoing topic mentioning github:org/repo#42 so subject matching resumes it.
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
	}
	topic, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "PR 42 Investigation",
		Summary:      "Checking github:org/repo#42",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertTopicKey(topic.ID, "github:org/repo#42"); err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      topic.ID,
		Role:         "assistant",
		Content:      "Investigating github:org/repo#42 CI logs.",
	})

	if res := eng.RouteDigestPacketToOngoingTopic(DigestPacket{TraceKey: "github:org/repo#42", Subject: "github:org/repo#42"}, ""); res.Topic == nil || res.Topic.ID != topic.ID {
		t.Fatalf("expected narrow key matched topic %q, got %+v", topic.ID, res.Topic)
	}

	// Add temporary defer Triage rule for github.push and verify single-path Digest routes it in Stage 0.
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID: "user-temp-push-defer", Name: "Defer github.push", Enabled: true, Origin: TriageRuleOriginUser,
		MatchExpr: `type == "github.push"`, Action: TriageRuleActionDeferToSchedule,
		ExpiresAt: time.Now().UTC().Add(4 * time.Hour).Format(time.RFC3339),
		Reason:    "noisy branch",
	}); err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 50, Type: "github.push", Severity: "info", Subject: "github:org/repo@main",
	})
	st := eng.RunTriageSweep(t.Context(), time.Now().UTC().Add(time.Minute), TriageSweepOptions{Force: true})
	if st.DeferredCount < 1 {
		t.Fatalf("expected github.push deferred by Stage 0 triage rule, got st=%+v", st)
	}
	if err := eng.store.DeleteTriageRule("user-temp-push-defer"); err != nil {
		t.Fatal(err)
	}
}

func TestEventAwareDigestAndActionPrompt(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	sys := BuildTriageSystemPrompt(eng.Config(), eng.Config().Events.Triage)
	if !strings.Contains(sys, "Stage 1 Triage Router") || !strings.Contains(sys, "Stage 3 Briefing Synthesizer") {
		t.Fatalf("expected structured Stage 1 + Stage 3 triage sections in BuildTriageSystemPrompt")
	}

	// Verify action-biased instructions and output clarity contract are included in system prompt.
	ch, _ := eng.store.GetChannel("general")
	msgs := eng.buildPromptMessages(t.Context(), *ch, nil, nil)
	rawSys, _ := json.Marshal(msgs)
	if len(msgs) == 0 || !strings.Contains(string(rawSys), "Bias to Action") || !strings.Contains(string(rawSys), "Output Format") {
		t.Fatalf("expected Bias to Action and Output Format sections in system prompt")
	}
}

func TestSinglePathRoutingBuiltinRulesAndFlushSlots(t *testing.T) {
	t.Parallel()
	var decisionCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, mockPayload := extractTriageMockPayload(r)
			if isStage1MockPayload(mockPayload) {
				decisionCalls++
			}
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"digest_id": strVal(c["digest_id"]),
					"action":    "noise",
					"channel":   "general",
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
			return
		}
		http.NotFound(w, r)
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
	on := true
	cfg.Events.Triage.ScheduledFlushEnabled = &on
	cfg.Events.Triage.ScheduledFlushTimes = []string{"08:30", "17:30"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	rules, err := eng.store.ListTriageRules()
	if err != nil || len(rules) != 0 {
		t.Fatalf("expected fresh DB to start with 0 triage rules (opt-in), got %+v (err=%v)", rules, err)
	}
	now := time.Now().UTC()

	// 1. Opt-in Stage 0 rules: unowned agent.handoff -> surface_briefing; owned/active-topic agent.handoff -> escalate_topic; routine echoes -> noise.
	for _, r := range []TriageRule{
		{
			ID: "optin-agent-owned", Position: 10, Name: "Agent Handoff & Watch (Active Topic)", Enabled: true, Origin: TriageRuleOriginAgent,
			MatchExpr: `type in ["agent.handoff", "agent.watch"] && has_active_topic`, Action: TriageRuleActionEscalateTopic,
		},
		{
			ID: "optin-agent-unowned", Position: 20, Name: "Agent Alert -> Briefing", Enabled: true, Origin: TriageRuleOriginAgent,
			MatchExpr: `type in ["agent.handoff", "agent.watch"] && !has_active_topic`, Action: TriageRuleActionSurfaceBriefing,
		},
		{
			ID: "optin-gh-defer", Position: 30, Name: "GitHub Push Defer", Enabled: true, Origin: TriageRuleOriginUser,
			MatchExpr: `source == "github" && type == "github.push"`, Action: TriageRuleActionDeferToSchedule,
		},
		{
			ID: "optin-self-echo", Position: 40, Name: "Self Echo Pass", Enabled: true, Origin: TriageRuleOriginUser,
			MatchExpr: `conv_is_self`, Action: TriageRuleActionPassToLLM,
		},
	} {
		if _, uErr := eng.store.UpsertTriageRule(r); uErr != nil {
			t.Fatal(uErr)
		}
	}
	rules, err = eng.store.ListTriageRules()
	if err != nil {
		t.Fatal(err)
	}
	decHandoffUnowned, _ := EvaluateTriageRulesForPacketWithContext(rules, DigestPacket{ID: "p1", Subject: "s4"}, []DigestRawEvent{{EventType: "agent.handoff"}}, nil, nil, TriageRuleEvalContext{}, now)
	if decHandoffUnowned == nil || decHandoffUnowned.Action != TriageRuleActionSurfaceBriefing {
		t.Fatalf("expected unowned agent.handoff opt-in rule -> surface_briefing, got %+v", decHandoffUnowned)
	}
	decHandoffOwned, _ := EvaluateTriageRulesForPacketWithContext(
		rules,
		DigestPacket{ID: "p1b", Subject: "s4", SessionID: "s4"},
		[]DigestRawEvent{{EventType: "agent.handoff"}},
		nil,
		nil,
		TriageRuleEvalContext{Route: TopicRouteResult{Topic: &Topic{ID: "top-active", Status: TopicStatusOngoing}}},
		now,
	)
	if decHandoffOwned == nil || decHandoffOwned.Action != TriageRuleActionEscalateTopic {
		t.Fatalf("expected active-topic agent.handoff opt-in rule -> escalate_topic, got %+v", decHandoffOwned)
	}
	decGHDefer, _ := EvaluateTriageRulesForPacketWithContext(rules, DigestPacket{ID: "p2", Category: "github", Subject: "github:org/repo@main"}, []DigestRawEvent{{EventType: "github.push", Source: "github"}}, nil, nil, TriageRuleEvalContext{}, now)
	if decGHDefer == nil || decGHDefer.Action != TriageRuleActionDeferToSchedule {
		t.Fatalf("expected github.push opt-in rule -> defer_to_schedule, got %+v", decGHDefer)
	}
	decSelfPass, selfConstraints := EvaluateTriageRulesForPacketWithContext(rules, DigestPacket{ID: "p3", Category: "slack", Subject: "slack:C1"}, []DigestRawEvent{{EventType: "slack.self", Source: "plugin:slacker"}}, nil, nil, TriageRuleEvalContext{}, now)
	if decSelfPass != nil || len(selfConstraints.MatchedRuleIDs) == 0 {
		t.Fatalf("expected slack.self opt-in rule -> pass_to_llm constraint, got dec=%+v constraints=%+v", decSelfPass, selfConstraints)
	}
	for _, r := range rules {
		_ = eng.store.DeleteTriageRule(r.ID)
	}
	if !shouldSendDiscordPingForTurnCore(DiscordConfig{}, EventsConfig{}, turnOptions{TriggerSource: "agent_handoff"}, "", nil, false, time.Now(), false) {
		t.Fatal("expected shouldSendDiscordPingForTurnCore true for agent_handoff")
	}

	// 2. Single-path Event -> Digest collects PR event, and Stage 2 noise decision clears pending packets at 0 wakes.
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:org/repo#3", "PR opened", "", "digest", []events.Event{
		{ID: 3, Type: "github.pr.opened", Severity: "info", Subject: "github:org/repo#3", Title: "PR opened"},
	}, "info"); err != nil {
		t.Fatal(err)
	}
	if st := eng.RunTriageSweep(t.Context(), t0.Add(15*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}); st.DirectNotifiedCount != 1 {
		t.Fatalf("expected triage sweep to rank legacy noise packet as low-priority briefing, got %+v", st)
	}
	if decisionCalls != 1 {
		t.Fatalf("expected 1 Stage 2 Triage call, got %d", decisionCalls)
	}
	if eng.store.CountPendingDigests() != 0 {
		t.Fatalf("expected 0 pending digests after triage")
	}

	// 3. NO_REPLY is suppressed for timer, event_batch, and handoff turns.
	for _, src := range []string{"agent_watch", "agent_handoff", "event", "event_batch", "timer"} {
		if !isSilentTurnContent(src, "NO_REPLY") {
			t.Fatalf("expected NO_REPLY recognized for source %q", src)
		}
	}
}

func TestSinglePathSettleDelayAndSoloActionableTriage(t *testing.T) {
	t.Parallel()
	var decisionCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, mockPayload := extractTriageMockPayload(r)
			if isStage1MockPayload(mockPayload) {
				decisionCalls++
			}
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"digest_id": strVal(c["digest_id"]),
					"action":    "escalate_topic",
					"channel":   "general",
					"headline":  "Actionable alert",
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	cfg.Events.Triage.SettleTiers = []SettleTierConfig{{
		ID: "fast", Label: "Fast", MatchExpr: "true", DebounceSeconds: 30, MaxWaitSeconds: 60, MaxEventsPerPacket: 25,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Single-path ingestion accepts github.workflow_job into collecting packet and opt-in Stage 0 rule routes it with 0 LLM tokens.
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID: "optin-gh-job-defer", Position: 10, Name: "GitHub Job Defer", Enabled: true, Origin: TriageRuleOriginUser,
		MatchExpr: `source == "github" && type == "github.workflow_job.queued"`, Action: TriageRuleActionDeferToSchedule,
	}); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 80, Type: "github.workflow_job.queued", Severity: "info", Source: "github", Subject: "github:org/repo@main", Title: "Job queued",
	}, t0)
	if cnt := eng.store.CountPendingDigests(); cnt != 1 {
		t.Fatalf("expected single-path event ingress to stage 1 collecting packet with 0 ingress bypasses, got %d", cnt)
	}
	stNoise := eng.RunTriageSweep(t.Context(), t0.Add(time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if stNoise.DeferredCount != 1 || decisionCalls != 0 {
		t.Fatalf("expected opt-in GitHub noise rule to drop routine job at 0 LLM calls, st=%+v calls=%d", stNoise, decisionCalls)
	}

	// Solo slack.dm settles after SettleTier debounce and triggers Stage 2 Triage LLM.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 91, Type: "slack.dm", Severity: "warn", Subject: "slack:D1:1", Title: "Slack DM from teammate",
		Payload: makeConvPayload("slack", "work", "D1", "im", "", "1", "1", "dm", map[string]any{"is_dm": true}),
	}, t0.Add(2*time.Minute))
	if stDM := eng.RunTriageSweep(t.Context(), t0.Add(3*time.Minute), TriageSweepOptions{Mode: "sweep", Force: false}); stDM.InvestigatedCount == 0 {
		t.Fatalf("expected settled solo slack.dm to trigger Stage 2 triage escalation, got %+v", stDM)
	}
	if decisionCalls != 1 {
		t.Fatalf("expected 1 Stage 2 Triage call for solo slack.dm, got %d", decisionCalls)
	}
}

func TestTopicNeedsUserLifecycleBriefingRollupAndArchiveGuard(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)

	opsCh, err := eng.store.UpsertChannel("work", "#work", "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	suggestTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		Title:        "Martin Kess DM",
		Summary:      "Martin asked about MTO review time",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	quietTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		Title:        "Quiet Log Check",
		Summary:      "Silent inspection",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	// suggest turn marks needs_user=true; quiet_prep never sets needs_user.
	if err := eng.finishTurnSuccess(t.Context(), eng.Config(), opsCh, "model", "DM needs your reply.", StreamUsage{}, []WidgetPayload{{
		Kind: "choices",
		Data: map[string]any{"choices": []any{map[string]any{"label": "Draft reply", "value": "Draft reply"}}},
	}}, turnOptions{
		TopicID:           suggestTop.ID,
		TriggerSource:     "event_batch",
		ProactiveDecision: "suggest",
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.finishTurnSuccess(t.Context(), eng.Config(), opsCh, "model", "Checked logs.", StreamUsage{}, nil, turnOptions{
		TopicID:           quietTop.ID,
		TriggerSource:     "event_batch",
		ProactiveDecision: "quiet_prep",
	}); err != nil {
		t.Fatal(err)
	}

	gotSuggest, _ := eng.store.GetTopic(suggestTop.ID)
	gotQuiet, _ := eng.store.GetTopic(quietTop.ID)
	if !gotSuggest.NeedsUser {
		t.Fatalf("expected suggest topic to have NeedsUser=true")
	}
	if gotQuiet.NeedsUser {
		t.Fatalf("expected quiet_prep topic to have NeedsUser=false")
	}

	views, err := eng.ListChannelTopics("work", false)
	if err != nil {
		t.Fatal(err)
	}
	var sawNeedsUser bool
	for _, tv := range views {
		if tv.ID == suggestTop.ID {
			if tv.AttentionState != "needs_user" {
				t.Fatalf("expected AttentionState=needs_user, got %q", tv.AttentionState)
			}
			sawNeedsUser = true
		}
	}
	if !sawNeedsUser {
		t.Fatalf("missing suggestTop in ListChannelTopics")
	}

	sc := eng.store.Summary()
	if sc.NeedsUserTopics != 1 || sc.ChannelAttention["work"] != 1 {
		t.Fatalf("unexpected Summary attention counts: %+v", sc)
	}

	// Fresh needs_user topic is protected from 60m auto-archive; >24h old topic is not.
	if !eng.isTopicBlockedForArchive(*gotSuggest) {
		t.Fatal("expected fresh needs_user topic blocked from auto-archive")
	}
	staleTopic := *gotSuggest
	staleTopic.UpdatedAt = time.Now().UTC().Add(-25 * time.Hour).Format(time.RFC3339)
	if eng.isTopicBlockedForArchive(staleTopic) {
		t.Fatal("expected >24h needs_user topic not blocked from auto-archive")
	}

	// User reply clears needs_user=false.
	if _, _, err := eng.EnqueueUserMessageWithTopic("work", "Handle this now", UserMessageOptions{TopicID: suggestTop.ID}); err != nil {
		t.Fatal(err)
	}
	afterReply, _ := eng.store.GetTopic(suggestTop.ID)
	if afterReply.NeedsUser {
		t.Fatal("expected user reply to clear NeedsUser")
	}
	if sc2 := eng.store.Summary(); sc2.NeedsUserTopics != 0 {
		t.Fatalf("expected NeedsUserTopics=0 after reply, got %+v", sc2)
	}

	// Marking status=done also clears needs_user=false.
	tr := true
	if _, err := eng.UpdateChannelTopic(t.Context(), suggestTop.ID, TopicPatch{NeedsUser: &tr}); err != nil {
		t.Fatal(err)
	}
	done := TopicStatusDone
	updatedDone, err := eng.UpdateChannelTopic(t.Context(), suggestTop.ID, TopicPatch{Status: &done})
	if err != nil {
		t.Fatal(err)
	}
	if updatedDone.NeedsUser {
		t.Fatal("expected status=done to clear NeedsUser")
	}
}

func TestEventLogLastAssistantSweepDwellFYISalienceAndMutes(t *testing.T) {
	t.Parallel()
	// 1. formatEventLogLine appends truncated last_assistant excerpt without duplicating summary.
	line := formatEventLogLine(events.Event{
		Type:     "agent.transition",
		Severity: "warn",
		Source:   "agents",
		Title:    "Agent codex-1: waiting_permission",
		Summary:  "codex-1 (codex on laptop) -> waiting_permission",
		Payload:  map[string]any{"last_assistant": "Need approval to push branch\nwith 2 commits"},
	})
	if !strings.Contains(line, "> Need approval to push branch with 2 commits") {
		t.Fatalf("expected last_assistant excerpt in #events line, got %q", line)
	}

	// 2. Compiled Triage rule expr evaluation over event packets.
	dmRule := TriageRule{ID: "r1", Enabled: true, Origin: TriageRuleOriginUser, MatchExpr: `subject startsWith "slack:work:C42"`, Action: TriageRuleActionSurfaceBriefing}
	if prog, err := CompileTriageRuleExpr(dmRule.MatchExpr); err != nil || !prog.Match(TriageRuleEnv{Type: "slack.dm", Subject: "slack:work:C42:100.1"}, nil) {
		t.Fatalf("expected compiled triage rule to match wildcard subject prefix (err=%v)", err)
	}

	// 4. Default dwell is 2m and sweepWaitingAgents includes last_assistant & pending_action.
	defCfg := DefaultEventsConfig()
	if defCfg.WaitingDwellMinutes != 2 {
		t.Fatalf("expected DefaultEventsWaitingDwellMins=2, got %d", defCfg.WaitingDwellMinutes)
	}
	oldStamp := time.Now().UTC().Add(-3 * time.Minute).Format(time.RFC3339)
	deps := &attentionTestDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			return []attentionAgentSnapshot{{
				SessionID:      "laptop:codex:dwell1",
				Device:         "laptop",
				Harness:        "codex",
				Name:           "stuck-job",
				Repo:           "fleet",
				Branch:         "feat/x",
				State:          "waiting_question",
				StateChangedAt: oldStamp,
				UpdatedAt:      oldStamp,
				PendingAction:  map[string]string{"kind": "question", "detail": "Pick deploy target"},
				LastDigest: &struct {
					FinalAssistant string `json:"final_assistant"`
				}{FinalAssistant: "Should I deploy to staging or prod?"},
			}}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	eng.sweepWaitingAgents(defCfg, time.Now().UTC())
	if len(deps.events) != 1 {
		t.Fatalf("expected 1 dwell event after 3m with 2m default dwell, got %d", len(deps.events))
	}
	if deps.events[0].Payload["last_assistant"] != "Should I deploy to staging or prod?" {
		t.Fatalf("expected last_assistant in dwell payload, got %+v", deps.events[0].Payload)
	}

	// 5. fyi batch decision does not set NeedsUser.
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
	}
	fyiTop, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "FYI item"})
	if turnRequiresUserAttention(*ch, turnOptions{TopicID: fyiTop.ID, TriggerSource: "event_batch", ProactiveDecision: "fyi"}, nil) {
		t.Fatal("expected fyi proactive decision not to require user attention")
	}
	if !turnRequiresUserAttention(*ch, turnOptions{TopicID: fyiTop.ID, TriggerSource: "event", EventType: "agent.transition"}, nil) {
		t.Fatal("expected agent.transition event turn to require user attention")
	}
}

func TestUnifiedAgentTransitionTopicMatchingAndTriage(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var decCalls int
	var lastSysPrompt string
	nextAction := "create_briefing"
	nextTopicID := ""

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			var req struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			var sysTxt string
			var payload map[string]any
			for _, m := range req.Messages {
				switch m.Role {
				case "system":
					sysTxt = m.Content
				case "user":
					_ = json.Unmarshal([]byte(m.Content), &payload)
				}
			}
			rawPkts, _ := payload["packets"].([]any)
			if len(rawPkts) == 0 {
				rawPkts, _ = payload["items"].([]any)
			}
			mu.Lock()
			if isStage1MockPayload(payload) {
				decCalls++
			} else {
				lastSysPrompt = sysTxt
			}
			act := nextAction
			tid := nextTopicID
			mu.Unlock()
			decs := make([]map[string]any, 0, len(rawPkts))
			for _, rp := range rawPkts {
				c, _ := rp.(map[string]any)
				decs = append(decs, map[string]any{
					"digest_id":        strVal(c["digest_id"]),
					"action":           act,
					"channel":          "general",
					"matched_topic_id": tid,
					"headline":         "Agent completion update",
					"summary":          strVal(c["subject"]),
				})
			}
			rawJSON := marshalTriageStageMockJSON(payload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	cfg.Events.Triage.TriageInstructions = "Treat auth-api PR updates as urgent."
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	genCh, _ := eng.store.GetChannel("general")
	authTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    genCh.ID,
		ContextEpoch: genCh.ContextEpoch,
		Title:        "Auth API Refresh Token Fix",
		Summary:      "Fix JWT refresh rotation in auth-api",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	opsCh, _ := eng.store.UpsertChannel("work", "#work", "Work", "")
	opsTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		Title:        "Billing Worker Migration",
		Summary:      "Run migration on billing-worker",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. agent.transition (non-idle or idle) flows through Digest -> Stage 2 Triage with TriageInstructions in system prompt.
	mu.Lock()
	nextAction = "create_briefing"
	nextTopicID = authTop.ID
	mu.Unlock()

	t0 := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 701, Type: "agent.idle_notice", Severity: "info", Source: "agents", Subject: "laptop:codex:auth-1",
		Title: "Agent auth-fix finished", Summary: "Implemented refresh token rotation and unit tests pass.",
		Payload: map[string]any{"origin_trusted": true, "session_id": "laptop:codex:auth-1", "repo": "auth-api"},
	}, t0)
	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(70*time.Second), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount > 0; !flushed {
		t.Fatal("expected agent completion digest to flush on triage sweep")
	}
	mu.Lock()
	calls1 := decCalls
	sys1 := lastSysPrompt
	mu.Unlock()
	if calls1 != 1 || !strings.Contains(sys1, "Treat auth-api PR updates as urgent.") {
		t.Fatalf("expected 1 Triage call with TriageInstructions in system prompt, calls=%d sys=%q", calls1, sys1)
	}

	// 2. escalate_topic decision wakes matched open topic authTop.
	mu.Lock()
	nextAction = "escalate_topic"
	nextTopicID = authTop.ID
	mu.Unlock()
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 702, Type: "agent.idle_notice", Severity: "warn", Source: "agents", Subject: "laptop:codex:auth-2",
		Title:   "CI failed on lint check",
		Payload: map[string]any{"origin_trusted": true, "session_id": "laptop:codex:auth-1"},
	}, t0.Add(80*time.Second))
	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(150*time.Second), TriageSweepOptions{Mode: "sweep", Force: true}).InvestigatedCount > 0; !flushed {
		t.Fatal("expected second event to escalate")
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].ChannelID != "general" || inbox[0].TopicID != authTop.ID {
		t.Fatalf("expected escalate_topic to wake #general authTop, got %+v", inbox)
	}

	// 3. legacy noise decision coerces to a low-priority silent Briefing without waking System-2.
	mu.Lock()
	nextAction = "noise"
	nextTopicID = opsTop.ID
	mu.Unlock()
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 703, Type: "agent.idle_notice", Severity: "info", Source: "agents", Subject: "laptop:claude:billing-1",
		Title: "Migration finished cleanly.",
	}, t0.Add(160*time.Second))
	if st3 := eng.RunTriageSweep(t.Context(), t0.Add(220*time.Second), TriageSweepOptions{Mode: "sweep", Force: true}); st3.DirectNotifiedCount == 0 {
		t.Fatalf("expected legacy noise packet ranked low and handled, got %+v", st3)
	}
	if eng.store.CountPendingDigests() != 0 {
		t.Fatalf("expected 0 pending digests remaining")
	}
}

func TestAgentNotifyStatesConfigAndRouting(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultPath := filepath.Join(tmp, "vault")

	eng, err := Open(dbPath, cfgPath, vaultPath, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Default includes idle, waiting_permission, waiting_question (and excludes closed/working/waiting_process).
	defStates := eng.Config().Events.Proactive.AgentNotifyStates
	if !slices.Equal(defStates, []string{"idle", "waiting_permission", "waiting_question"}) {
		t.Fatalf("unexpected default agent_notify_states: %+v", defStates)
	}

	// 2. Validation rejects unknown states.
	badCfg := eng.Config()
	badCfg.Events.Proactive.AgentNotifyStates = []string{"idle", "bogus"}
	if _, err := eng.UpdateConfig(badCfg, false); err == nil {
		t.Fatal("expected invalid agent_notify_states value to fail validation")
	}

	// 3. Single-path routing maps target channel via ChannelRoutes + reloads AgentNotifyStates [].
	cfg := eng.Config()
	cfg.Events.Proactive.AgentNotifyStates = []string{"idle", "closed", "working", "waiting_process"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatalf("UpdateConfig custom agent_notify_states failed: %v", err)
	}
	emptyCfg := eng.Config()
	emptyCfg.Events.Proactive.AgentNotifyStates = []string{}
	if _, err := eng.UpdateConfig(emptyCfg, false); err != nil {
		t.Fatalf("UpdateConfig empty agent_notify_states failed: %v", err)
	}
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	eng2, err := Open(dbPath, cfgPath, vaultPath, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()
	reloaded := eng2.Config().Events.Proactive.AgentNotifyStates
	if reloaded == nil || len(reloaded) != 0 {
		t.Fatalf("expected empty agent_notify_states [] to persist across reload, got %#v", reloaded)
	}
}

func TestChannelRoutesValidationAndTargetResolution(t *testing.T) {
	t.Parallel()
	cfg := DefaultEventsConfig()
	cfg.ChannelRoutes = []EventChannelRoute{
		{EventPrefix: "slack.", ChannelID: "work"},
		{Repo: "iron-fillet", ChannelID: "work"},
		{Repo: "bdatdo0601/fleet", ChannelID: "fleet-ops"},
	}
	if err := ValidateEventsConfig(cfg); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
	norm := normalizeEventsConfig(cfg)

	slackEv := events.Event{Type: "slack.mention", Severity: "warn", Source: "slack:socket:purplefish", Subject: "slack:purplefish:C123:1700.1"}
	if ch := resolveEventTargetChannel(norm, slackEv); ch != "work" {
		t.Fatalf("expected slack.mention -> work, got %s", ch)
	}

	workPR := events.Event{Type: "github.ci.failed", Severity: "error", Source: "github", Subject: "github:purplefish-ai/iron-fillet#15801"}
	if ch := resolveEventTargetChannel(norm, workPR); ch != "work" {
		t.Fatalf("expected iron-fillet PR -> work, got %s", ch)
	}

	workAgent := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "mbpppf2:codex:1",
		Payload: map[string]any{"session_id": "mbpppf2:codex:1", "old_state": "working", "new_state": "idle", "repo": "iron-fillet", "last_assistant": "Done"},
	}
	if ch := resolveEventTargetChannel(norm, workAgent); ch != "work" {
		t.Fatalf("expected iron-fillet agent -> work, got %s", ch)
	}

	fleetAgent := events.Event{
		Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:agy:2",
		Payload: map[string]any{"session_id": "laptop:agy:2", "old_state": "working", "new_state": "idle", "repo": "fleet", "last_assistant": "Done"},
	}
	if ch := resolveEventTargetChannel(norm, fleetAgent); ch != "fleet-ops" {
		t.Fatalf("expected fleet agent -> fleet-ops, got %s", ch)
	}

	hinted := events.Event{Type: "slack.mention", Severity: "warn", ChannelHint: "general", Subject: "slack:purplefish:C123:1700.2"}
	if ch := resolveEventTargetChannel(norm, hinted); ch != "general" {
		t.Fatalf("expected ChannelHint to override ChannelRoutes, got %q", ch)
	}

	// Validation errors for ChannelRoutes.
	for _, bad := range []EventsConfig{
		func() EventsConfig {
			c := DefaultEventsConfig()
			c.ChannelRoutes = []EventChannelRoute{{EventPrefix: "slack.", ChannelID: "events"}}
			return c
		}(),
		func() EventsConfig {
			c := DefaultEventsConfig()
			c.ChannelRoutes = []EventChannelRoute{{ChannelID: "work"}}
			return c
		}(),
	} {
		if err := ValidateEventsConfig(bad); err == nil {
			t.Fatalf("expected ValidateEventsConfig error for %+v", bad)
		}
	}
}

func TestProactiveBatchPartitioningAndTopicIsolation(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var triages [][]string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"idle_status": map[string]any{"choice": "terminal_complete", "probabilities": map[string]float64{"terminal_complete": 0.95}},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			cards, mockPayload := extractTriageMockPayload(r)
			var subjs []string
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				subj := strVal(c["subject"])
				subjs = append(subjs, subj)
				act := "escalate_topic"
				ch := strVal(c["default_channel"])
				if strings.Contains(strings.ToLower(subj), "c07tcn6eb6e") {
					act = "noise"
				}
				decs = append(decs, map[string]any{
					"digest_id": strVal(c["digest_id"]),
					"action":    act,
					"channel":   ch,
					"group_key": subj,
					"headline":  subj,
					"summary":   subj,
				})
			}
			mu.Lock()
			if isStage1MockPayload(mockPayload) {
				triages = append(triages, subjs)
			}
			mu.Unlock()
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	if _, err := eng.store.UpsertChannel("work", "#work", "Work Slack & iron-fillet", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.ChannelRoutes = []EventChannelRoute{
		{EventPrefix: "slack.", ChannelID: "work"},
		{Repo: "iron-fillet", ChannelID: "work"},
		{Repo: "bdatdo0601/fleet", ChannelID: "fleet-ops"},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "work", "slack:purplefish:C0AMXGAV47L:179675.100", "Mention in #fillet-packet-review", "", "slack", []events.Event{{
		ID: 201, Type: "slack.mention", Severity: "warn", Source: "slack:socket:purplefish",
		Subject: "slack:purplefish:C0AMXGAV47L:179675.100", Title: "Mention in #fillet-packet-review",
		Payload: makeConvPayload("slack", "purplefish", "C0AMXGAV47L", "channel", "179675.100", "179675.100", "179675.100", "mention", map[string]any{"is_mention": true}),
	}}, "warn"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#88", "CI failed on PR #88", "", "github", []events.Event{{
		ID: 202, Type: "github.ci.failed", Severity: "error", Source: "github",
		Subject: "github:bdatdo0601/fleet#88", Title: "CI failed on PR #88",
	}}, "error"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.recordOpenDigest(t.Context(), "work", "slack:purplefish:C07TCN6EB6E:179676.200", "Minor note", "", "slack", []events.Event{{
		ID: 203, Type: "slack.message", Severity: "info", Source: "slack:socket:purplefish",
		Subject: "slack:purplefish:C07TCN6EB6E:179676.200", Title: "Minor note",
		Payload: makeConvPayload("slack", "purplefish", "C07TCN6EB6E", "channel", "179676.200", "179676.200", "179676.200", "message", nil),
	}}, "info"); err != nil {
		t.Fatal(err)
	}

	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(45*time.Second), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount > 0; !flushed {
		t.Fatal("expected forced triage sweep to review all 3 cards")
	}

	mu.Lock()
	gotTriages := slices.Clone(triages)
	mu.Unlock()
	if len(gotTriages) != 1 || len(gotTriages[0]) != 3 {
		t.Fatalf("expected 1 batched triage sweep reviewing 3 cards, got %+v", gotTriages)
	}

	inbox, err := eng.store.ListInbox("queued", 10)
	if err != nil || len(inbox) != 2 {
		t.Fatalf("expected 2 queued event_batch items (#work and #general), got %+v (%v)", inbox, err)
	}
	byChannel := map[string]InboxEvent{}
	for _, item := range inbox {
		byChannel[item.ChannelID] = item
	}
	if byChannel["work"].ChannelID != "work" || byChannel["general"].ChannelID != "general" {
		t.Fatalf("expected separate routed channels #work and #general, got %+v", byChannel)
	}
	if !strings.Contains(byChannel["work"].PayloadJSON, "conversation_bindings") || strings.Contains(byChannel["work"].PayloadJSON, "github:bdatdo0601/fleet#88") {
		t.Fatalf("expected #work batch payload isolated to Slack event, got %s", byChannel["work"].PayloadJSON)
	}
	if !strings.Contains(byChannel["general"].PayloadJSON, "ops_bindings") || strings.Contains(byChannel["general"].PayloadJSON, "C0AMXGAV47L") {
		t.Fatalf("expected #general batch payload isolated to GitHub event, got %s", byChannel["general"].PayloadJSON)
	}

	if pendingLen := eng.store.CountPendingDigests(); pendingLen != 0 {
		t.Fatalf("expected 0 pending digests after triage, got %d", pendingLen)
	}
	if handledPage, _ := eng.store.ListDigestPacketsPage(DigestListOptions{Outcome: TriageOutcomeSurfaced, Limit: 10}); len(handledPage.Items) == 0 {
		t.Fatalf("expected minor note coerced to surfaced low-priority briefing, got %+v", handledPage.Items)
	}
}

func TestIsSpecificTopicSubjectSubstringSafety(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch == nil {
		t.Fatalf("expected #general channel: %v", err)
	}
	top, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "PR #88 CI Investigation", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertTopicKey(top.ID, "github:bdatdo0601/fleet#88"); err != nil {
		t.Fatal(err)
	}

	// Bare repo trace/subject must NOT hijack topic bound to github:bdatdo0601/fleet#88.
	if res := eng.RouteDigestPacketToOngoingTopic(DigestPacket{TraceKey: "github:bdatdo0601/fleet", Subject: "github:bdatdo0601/fleet"}, ""); res.Topic != nil {
		t.Fatalf("expected bare repo trace_key not to match PR #88 topic %q, got %+v", top.ID, res.Topic)
	}

	// Exact trace key for PR #88 DOES match topic bound to github:bdatdo0601/fleet#88.
	if res := eng.RouteDigestPacketToOngoingTopic(DigestPacket{TraceKey: "github:bdatdo0601/fleet#88", Subject: "github:bdatdo0601/fleet#88"}, ""); res.Topic == nil || res.Topic.ID != top.ID {
		t.Fatalf("expected exact PR trace_key to match topic %q, got %+v", top.ID, res.Topic)
	}
}

func TestFlushProactiveBatchDuringQuietHoursPreservesPriority(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, mockPayload := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"digest_id": strVal(c["digest_id"]),
					"action":    "escalate_topic",
					"channel":   "general",
					"headline":  strVal(c["subject"]),
					"summary":   "Critical error escalated",
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "23:00"
	cfg.Events.QuietHoursEnd = "07:00"
	respectQuiet := false
	cfg.Events.Triage.RespectQuietHours = &respectQuiet
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 9, 0, 15, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#99", "CI failed on PR #99", "", "github", []events.Event{{
		ID:       901,
		Type:     "github.ci.failed",
		Severity: "error",
		Source:   "github:webhook",
		Subject:  "github:bdatdo0601/fleet#99",
		Title:    "CI failed on PR #99",
		Summary:  "test job failed",
		Payload:  map[string]any{"repo": "bdatdo0601/fleet"},
	}}, "error"); err != nil {
		t.Fatal(err)
	}

	if flushed := eng.RunTriageSweep(t.Context(), t0.Add(3*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount > 0; !flushed {
		t.Fatal("expected quiet-hours triage sweep to escalate high-priority item")
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 {
		t.Fatalf("expected 1 queued inbox turn preserving priority during quiet hours, got %d (%+v)", len(inbox), inbox)
	}
	if pending := eng.store.CountPendingDigests(); pending != 0 {
		t.Fatalf("expected 0 pending digests after triage, got %d", pending)
	}
	items, _ := eng.store.ListLiveBriefingItems("")
	if len(items) != 1 || items[0].Subject != "github:bdatdo0601/fleet#99" || items[0].State != BriefingStateActive {
		t.Fatalf("expected active Briefing item for PR #99, got %+v", items)
	}
}

func TestFlushProactiveBatchWakeCapDefersToDigest(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, mockPayload := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"digest_id": strVal(c["digest_id"]),
					"action":    "escalate_topic",
					"channel":   "general",
					"headline":  strVal(c["subject"]),
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#101", "CI failed #101", "", "github", []events.Event{{
		ID: 911, Type: "github.ci.failed", Severity: "error", Subject: "github:bdatdo0601/fleet#101", Title: "CI failed #101",
	}}, "error"); err != nil {
		t.Fatal(err)
	}
	if eng.RunTriageSweep(t.Context(), t0.Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected first sweep to escalate #101")
	}

	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#102", "CI failed #102", "", "github", []events.Event{{
		ID: 912, Type: "github.ci.failed", Severity: "error", Subject: "github:bdatdo0601/fleet#102", Title: "CI failed #102",
	}}, "error"); err != nil {
		t.Fatal(err)
	}
	if eng.RunTriageSweep(t.Context(), t0.Add(5*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected wake-cap deferral sweep to review #102")
	}

	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 2 {
		t.Fatalf("expected both #101 and #102 queued without hourly cap, got %d", len(inbox))
	}
	escalatedItems, _ := eng.store.ListLiveBriefingItems("")
	has101 := slices.ContainsFunc(escalatedItems, func(d BriefingItem) bool {
		return d.Subject == "github:bdatdo0601/fleet#101" && d.State == BriefingStateActive
	})
	has102 := slices.ContainsFunc(escalatedItems, func(d BriefingItem) bool {
		return d.Subject == "github:bdatdo0601/fleet#102" && d.State == BriefingStateActive
	})
	if !has101 || !has102 || eng.store.CountPendingDigests() != 0 {
		t.Fatalf("expected both #101 and #102 investigating in briefing board with 0 pending digests, got %+v", escalatedItems)
	}
}

func TestSubThresholdBatchJevCatchesActionableMergedPRAndHaikuSummary(t *testing.T) {
	t.Parallel()
	nextAction := "escalate_topic"
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, mockPayload := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"digest_id": strVal(c["digest_id"]),
					"action":    nextAction,
					"channel":   "general",
					"headline":  "Triage PR Summary",
					"summary":   "Compact triage summary.",
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:       921,
		Type:     "github.pr.comment",
		Severity: "info",
		Source:   "github:webhook",
		Subject:  "github:bdatdo0601/fleet#104",
		Title:    "PR #104 comment",
		Summary:  "Please check race condition",
		Payload:  map[string]any{"repo": "bdatdo0601/fleet"},
	})
	if eng.RunTriageSweep(t.Context(), t0.Add(20*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected triage sweep to process sub-threshold github.pr.comment")
	}
	inbox1, _ := eng.store.ListInbox("queued", 10)
	if len(inbox1) != 1 {
		t.Fatalf("expected 1 queued inbox turn when Triage flagged investigate, got %d", len(inbox1))
	}
	if eng.store.CountPendingDigests() != 0 {
		t.Fatalf("expected 0 pending digests when #104 escalated to inbox")
	}
	items1, _ := eng.store.ListLiveBriefingItems("")
	if len(items1) != 1 || items1[0].Subject != "github:bdatdo0601/fleet#104" || items1[0].State != BriefingStateActive {
		t.Fatalf("expected 1 active briefing item for #104, got %+v", items1)
	}

	nextAction = "create_briefing"
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:       922,
		Type:     "github.pr.merged",
		Severity: "info",
		Source:   "github:webhook",
		Subject:  "github:bdatdo0601/fleet#105",
		Title:    "PR #105 merged",
		Summary:  "Merged feat/digest",
		Payload:  map[string]any{"repo": "bdatdo0601/fleet"},
	})
	if eng.RunTriageSweep(t.Context(), t0.Add(40*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected github.pr.merged sweep to run")
	}
	inbox2, _ := eng.store.ListInbox("queued", 10)
	if len(inbox2) != 1 {
		t.Fatalf("expected no new inbox turn for github.pr.merged create_briefing, got %d", len(inbox2))
	}
	items2, _ := eng.store.ListLiveBriefingItems("")
	has105 := slices.ContainsFunc(items2, func(d BriefingItem) bool {
		return d.Subject == "github:bdatdo0601/fleet#105" && d.Headline == "Triage PR Summary"
	})
	if !has105 {
		t.Fatalf("expected Triage-summarized Briefing item for #105 merged PR, got %+v", items2)
	}
}

func TestBatchReopensRecentDoneTopicAndSkipsStaleDone(t *testing.T) {
	t.Parallel()
	nextAction := "escalate_topic"
	var doneID string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, mockPayload := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"digest_id":        strVal(c["digest_id"]),
					"action":           nextAction,
					"channel":          "general",
					"matched_topic_id": doneID,
					"headline":         strVal(c["subject"]),
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	doneTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "PR 109 Topic",
		Status:       TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	doneID = doneTop.ID
	if _, err := eng.store.AppendMessage(Message{
		ChannelID:    "general",
		ContextEpoch: 1,
		TopicID:      doneTop.ID,
		Role:         "assistant",
		Content:      "Merged PR #109 into main.",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#109", "PR #109 merged", "", "github", []events.Event{{
		ID: 1201, Type: "github.pr.merged", Subject: "github:bdatdo0601/fleet#109", Title: "PR #109 merged", Summary: "PR #109 closed",
	}}, "info"); err != nil {
		t.Fatal(err)
	}
	eng.RunTriageSweep(t.Context(), time.Now(), TriageSweepOptions{Force: true})

	reloaded, err := eng.store.GetTopic(doneTop.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Status != TopicStatusDone {
		t.Fatalf("expected escalate_topic never to reopen done topic, got status=%q", reloaded.Status)
	}
	ongoingTopics, _ := eng.store.ListTopics("general", 1, false)
	var contTop *Topic
	for i := range ongoingTopics {
		if ongoingTopics[i].ContinuedFromTopicID == doneTop.ID {
			contTop = &ongoingTopics[i]
			break
		}
	}
	if contTop == nil || contTop.Status != TopicStatusOngoing {
		t.Fatalf("expected escalate_topic to create ongoing continuation topic from %s, got %+v", doneTop.ID, ongoingTopics)
	}
	inboxItems, _ := eng.store.ListInbox("", 20)
	if !slices.ContainsFunc(inboxItems, func(it InboxEvent) bool { return it.TopicID == contTop.ID }) {
		t.Fatalf("expected escalate_topic to enqueue turn on continuation topic %s, got %+v", contTop.ID, inboxItems)
	}

	// Stale done topic (>7d old) matched by narrow key must NOT be reopened or linked as predecessor.
	staleDone, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Stale Done Topic",
		Status:       TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = eng.store.UpsertTopicKey(staleDone.ID, "github:bdatdo0601/fleet#110")
	oldISO := formatTimerUTC(time.Now().UTC().Add(-8 * 24 * time.Hour))
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET status = 'done', updated_at = ? WHERE id = ?`, oldISO, staleDone.ID)
	doneID = ""
	if _, err := eng.store.AppendMessage(Message{
		ChannelID:    "general",
		ContextEpoch: 1,
		TopicID:      staleDone.ID,
		Role:         "assistant",
		Content:      "Old completed work.",
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET status = 'done', updated_at = ? WHERE id = ?`, oldISO, staleDone.ID)

	nextAction = "escalate_topic"
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:bdatdo0601/fleet#110", "PR #110 followup", "", "github", []events.Event{{
		ID: 1202, Type: "github.pr.comment", Subject: "github:bdatdo0601/fleet#110", Title: "PR #110 comment",
	}}, "warn"); err != nil {
		t.Fatal(err)
	}
	eng.RunTriageSweep(t.Context(), time.Now().Add(time.Minute), TriageSweepOptions{Force: true})

	reloadedStale, _ := eng.store.GetTopic(staleDone.ID)
	if reloadedStale.Status != TopicStatusDone {
		t.Fatalf("expected escalate_topic not to reopen stale (>7d) done topic, got status=%q", reloadedStale.Status)
	}
	msgs, _ := eng.store.ListMessagesByTopic("general", staleDone.ID, 10)
	if len(msgs) != 1 {
		t.Fatalf("expected escalate_topic not to append messages to stale done topic, got %d", len(msgs))
	}
	ongoingAfterStale, _ := eng.store.ListTopics("general", 1, false)
	for _, ot := range ongoingAfterStale {
		if ot.ContinuedFromTopicID == staleDone.ID {
			t.Fatalf("expected stale (>7d) done topic %s not linked as predecessor, got %+v", staleDone.ID, ot)
		}
	}
}

func TestExplicitChannelRouteIsolatesFuzzyTopicCandidatesAndPreservesBindings(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.Events.ChannelRoutes = []EventChannelRoute{{EventPrefix: "slack.", ChannelID: "work"}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	genTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "General Ongoing Thread",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	slackBatch := []events.Event{{
		ID:      1301,
		Type:    "slack.message",
		Subject: "slack:purplefish:C0AMXGAV47L:1796825614.346509",
		Title:   "Slack message in C0AMXGAV47L",
		Payload: makeConvPayload("slack", "purplefish", "C0AMXGAV47L", "channel", "", "1796825614.346509", "1796825614.346509", "message", nil),
	}}
	if ch := explicitEventTargetChannel(eng.Config().Events, slackBatch[0]); ch != "work" {
		t.Fatalf("expected slack.* routed to #work, got %q", ch)
	}
	if ch := explicitEventTargetChannel(eng.Config().Events, events.Event{
		Type: "agent.transition", Subject: "laptop:antigravity:abc", Title: "Agent abc idle",
	}); ch != "" {
		t.Fatalf("expected unrouted event to return empty explicit channel, got %q", ch)
	}

	// Deterministic bound Slack thread still resolves cross-channel.
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:   genTop.ID,
		Provider:  "slack",
		Account:   "purplefish",
		ChannelID: "C0AMXGAV47L",
		ThreadTS:  "1796825614.346509",
		RootTS:    "1796825614.346509",
	}); err != nil {
		t.Fatal(err)
	}
	matches, err := eng.store.FindOngoingTopicsByConversation("slack", "purplefish", "C0AMXGAV47L", "1796825614.346509", "1796825614.346509")
	if err != nil || len(matches) == 0 || matches[0].TopicID != genTop.ID {
		t.Fatalf("expected explicit Slack binding to resolve cross-channel topic %s, got %+v (err=%v)", genTop.ID, matches, err)
	}
}

func TestAppendSilentTopicNoteDedupeAndCleanEventTopicTitles(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	top, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Silent Dedupe",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	note := "**Matched Event Update**\n- `session-1` -> `idle`: Done"
	eng.appendSilentTopicNote(top, "event_context", note)
	eng.appendSilentTopicNote(top, "event_context", note)
	msgs, _ := eng.store.ListMessagesByTopic("general", top.ID, 10)
	if len(msgs) != 1 {
		t.Fatalf("expected duplicate consecutive silent note to be suppressed, got %d messages", len(msgs))
	}

	if shouldRefineTopicTitle(&Topic{ID: "t", Title: "PR #109 opened"}, 1, false) {
		t.Fatal("expected non-forced 1-message topic not to trigger title refinement")
	}
	if !shouldRefineTopicTitle(&Topic{ID: "t", Title: "PR #109 opened"}, 1, true) {
		t.Fatal("expected forced 1-message autonomous topic to qualify for title refinement")
	}
	ch, _ := eng.store.GetChannel("general")
	topTitle, topSummary := buildDeterministicDigestSummary([]events.Event{{Type: "github.pr.opened", Title: "PR #109 opened (bdatdo0601/fleet)"}}, "PR #109 opened (bdatdo0601/fleet)", "")
	payload := map[string]any{
		"topic_title":   topTitle,
		"topic_summary": topSummary,
	}
	tid, title, _ := eng.resolveChatOrNonChatTopic(t.Context(), eng.Config(), *ch, InboxEvent{Source: "event_batch"}, payload, "Proactive Event Batch (1 events)", 0)
	if tid == "" || strings.Contains(title, "[event_batch]") || strings.Contains(title, "Proactive Event Batch") {
		t.Fatalf("expected clean initial topic title for event_batch, got id=%q title=%q", tid, title)
	}
}

func TestWaitingWatchSuppressesDwellSweepAndTriageWakeCap(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var jevCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			mu.Lock()
			jevCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "ops_turn", "prob": 0.92},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			cards, mockPayload := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				act := "escalate_topic"
				sev := strVal(c["severity"])
				if rawEvs, ok := c["events"].([]any); ok && len(rawEvs) > 0 {
					if first, ok := rawEvs[0].(map[string]any); ok && strVal(first["type"]) == "agent.transition" && sev != "error" && sev != "critical" {
						act = "noise"
					}
				}
				decs = append(decs, map[string]any{
					"digest_id": strVal(c["digest_id"]),
					"action":    act,
					"channel":   "general",
					"headline":  strVal(c["subject"]),
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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
	cfg.Events.WaitingDwellMinutes = 2
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. agent.watch waiting_permission on a topic-owned session records watch alert and suppresses 2m dwell sweep.
	workCh, err := eng.store.UpsertChannel("work", "#work", "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	activeTop, err := eng.store.CreateTopic(Topic{
		ChannelID: workCh.ID, ContextEpoch: workCh.ContextEpoch, Title: "Wait Worker Task", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.AttachSessionToTopic("laptop:claude:wait-1", activeTop.ID, "test", true); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().UTC()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1501, Type: "agent.watch", Severity: "info", Source: "agents", Subject: "laptop:claude:wait-1", ChannelHint: "work",
		Payload: map[string]any{
			"origin_trusted": true,
			"explicit_watch": true,
			"session_id":     "laptop:claude:wait-1",
			"new_state":      "waiting_permission",
		},
	})
	eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})
	snaps := []sweepAgentSnapshot{{
		SessionID:      "laptop:claude:wait-1",
		Device:         "laptop",
		Harness:        "claude",
		Name:           "wait-worker",
		State:          "waiting_permission",
		StateChangedAt: t0.Add(-5 * time.Minute).Format(time.RFC3339),
		Summary:        "Needs permission for rm",
	}}
	eng.sweepWaitingAgentsFromSnapshots(eng.Config().Events, snaps, t0)
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 1 {
		t.Fatalf("expected only 1 inbox wake (no duplicate dwell sweep), got %d", len(inbox))
	}

	// Leaving waiting state clears watch alert so a later waiting dwell triggers normally.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1502, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:wait-1",
		Payload: map[string]any{"session_id": "laptop:claude:wait-1", "old_state": "waiting_permission", "new_state": "working"},
	})
	eng.routerMu.Lock()
	_, stillWatched := eng.waitingWatchAlerted["laptop:claude:wait-1"]
	eng.routerMu.Unlock()
	if stillWatched {
		t.Fatal("expected waitingWatchAlerted cleared when session left waiting state")
	}

	// 2. Triage escalates both jobs cleanly without hourly deferral.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1503, Type: "agent.job", Severity: "error", Source: "agents", Subject: "job-1", Title: "Job 1 failed",
		Payload: map[string]any{"status": "failed"},
	})
	eng.RunTriageSweep(t.Context(), t0.Add(time.Minute), TriageSweepOptions{Force: true})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 1504, Type: "agent.job", Severity: "error", Source: "agents", Subject: "job-2", Title: "Job 2 failed",
		Payload: map[string]any{"status": "failed"},
	})
	eng.RunTriageSweep(t.Context(), t0.Add(2*time.Minute), TriageSweepOptions{Force: true})
	inboxAfter, _ := eng.store.ListInbox("queued", 10)
	if len(inboxAfter) != 3 { // 1 watch + 2 job triages
		t.Fatalf("expected both routeTriage jobs queued without hourly cap, got %d (%+v)", len(inboxAfter), inboxAfter)
	}
}

func TestPerPartitionTimersTrustIsolationAndBiasPreservation(t *testing.T) {
	t.Parallel()
	var topID string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			cards, mockPayload := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				decs = append(decs, map[string]any{
					"digest_id":        strVal(c["digest_id"]),
					"action":           "escalate_topic",
					"channel":          "work",
					"matched_topic_id": topID,
					"headline":         strVal(c["subject"]),
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.TrustRules = []EventTrustRule{{Source: "trusted-ci", Type: "*", Trust: "trusted"}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ch, _ := eng.store.GetChannel("general")
	top, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "PR #55", Status: TopicStatusOngoing})
	topID = top.ID
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: top.ID, Provider: "github", Account: "org/repo", ChannelID: "github:org/repo#55", ChannelType: "pr", Subject: "github:org/repo#55",
	})
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: top.ID, Provider: "slack", Account: "work", ChannelID: "C55", ChannelType: "channel", ThreadTS: "55.1", RootTS: "55.1", Subject: "slack:work:C55:55.1",
	})

	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:org/repo#55", "Trusted CI failed", "", "github", []events.Event{{
		ID: 1601, Type: "github.ci.failed", Severity: "error", Source: "trusted-ci", Subject: "github:org/repo#55", Title: "Trusted CI failed",
	}}, "error"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.recordOpenDigest(t.Context(), "general", "slack:work:C55:55.1", "Trusted Slack mention", "", "slack", []events.Event{{
		ID: 1602, Type: "slack.mention", Severity: "warn", Source: "trusted-ci", Subject: "slack:work:C55:55.1", Title: "Trusted Slack mention",
		Payload: makeConvPayload("slack", "work", "C55", "channel", "55.1", "55.1", "55.1", "mention", map[string]any{"is_mention": true}),
	}}, "warn"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.recordOpenDigest(t.Context(), "general", "github:org/repo#55-untrusted", "Untrusted comment", "", "github", []events.Event{{
		ID: 1603, Type: "github.pr.comment", Severity: "info", Source: "github:webhook", Subject: "github:org/repo#55", Title: "Untrusted comment",
	}}, "info"); err != nil {
		t.Fatal(err)
	}

	if eng.RunTriageSweep(t.Context(), t0.Add(20*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true}).ReviewedCount == 0 {
		t.Fatal("expected triage sweep to flush trusted and untrusted cards")
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 2 {
		t.Fatalf("expected 2 separate inbox turns (trusted + untrusted isolated), got %+v", inbox)
	}
	var hasTrusted, hasUntrusted bool
	for _, it := range inbox {
		if it.TopicID != top.ID {
			t.Fatalf("expected topic %s, got %+v", top.ID, it)
		}
		if strings.Contains(it.PayloadJSON, `"untrusted_event":false`) {
			hasTrusted = true
		}
		if strings.Contains(it.PayloadJSON, `"untrusted_event":true`) {
			hasUntrusted = true
		}
	}
	if !hasTrusted || !hasUntrusted {
		t.Fatalf("expected strict trust isolation across inbox turns, got %+v", inbox)
	}
}

func TestGitHubReleasesAndFallbackDecisionDefaults(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	decInfo := buildDeterministicFallbackDecision(stage2LLMRequestPacket{Packet: DigestPacket{ID: "info-1", Severity: "info"}}, DefaultEventTriageConfig())
	decWarn := buildDeterministicFallbackDecision(stage2LLMRequestPacket{Packet: DigestPacket{ID: "warn-1", Severity: "warn"}}, DefaultEventTriageConfig())
	decErr := buildDeterministicFallbackDecision(stage2LLMRequestPacket{Packet: DigestPacket{ID: "err-1", Severity: "error"}}, DefaultEventTriageConfig())
	if decInfo.Decision.Action != "create_briefing" || decInfo.Decision.Urgency != "fyi" {
		t.Fatalf("expected offline fallback for info to create FYI briefing, got %+v", decInfo.Decision)
	}
	if decWarn.Decision.Action != "create_briefing" || decWarn.Decision.Urgency != "action" {
		t.Fatalf("expected offline fallback for warn to create action briefing, got %+v", decWarn.Decision)
	}
	if decErr.Decision.Action != "escalate_topic" {
		t.Fatalf("expected offline fallback for error to escalate_topic, got %+v", decErr.Decision)
	}
	_ = eng
}

func TestWakeBudgetEnforcedForTriagedIdleAndSlackAmbiguity(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "ops_turn", "prob": 0.9},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			cards, mockPayload := extractTriageMockPayload(r)
			decs := make([]map[string]any, 0, len(cards))
			for _, c := range cards {
				act := "escalate_topic"
				sev := strVal(c["severity"])
				if rawEvs, ok := c["events"].([]any); ok && len(rawEvs) > 0 {
					if first, ok := rawEvs[0].(map[string]any); ok && strVal(first["type"]) == "agent.transition" && sev != "error" && sev != "critical" {
						act = "noise"
					}
				}
				decs = append(decs, map[string]any{
					"digest_id": strVal(c["digest_id"]),
					"action":    act,
					"channel":   "general",
					"headline":  strVal(c["subject"]),
				})
			}
			rawJSON := marshalTriageStageMockJSON(mockPayload, decs)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(rawJSON)}}},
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

	now := time.Now().UTC()
	// First triaged idle event wakes inbox.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID:       2201,
		Type:     "agent.transition",
		Severity: "error",
		Source:   "agents",
		Subject:  "mac:claude:s1",
		Title:    "Agent s1 failed",
		Payload:  map[string]any{"session_id": "mac:claude:s1", "old_state": "working", "new_state": "idle"},
	}, now)
	eng.RunTriageSweep(t.Context(), now.Add(time.Minute), TriageSweepOptions{Force: true})
	inbox1, _ := eng.store.ListInbox("queued", 10)
	if len(inbox1) != 1 {
		t.Fatalf("expected first triaged idle event to wake inbox, got %+v", inbox1)
	}

	// Conversation reconcile_ambiguous escalates deterministically at ingress; second triaged idle event also escalates without hourly cap.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID:          2202,
		Type:        "slack.mention",
		Severity:    "warn",
		Source:      "slack:socket:work",
		Subject:     "slack:work:C10:100.1",
		ChannelHint: "general",
		Title:       "Ambiguous Slack update",
		Payload:     makeConvPayload("slack", "work", "C10", "channel", "100.1", "100.1", "100.1", "reconcile_ambiguous", nil),
	}, now.Add(2*time.Minute))
	eng.handleBusEventAt(t.Context(), events.Event{
		ID:       2203,
		Type:     "agent.transition",
		Severity: "error",
		Source:   "agents",
		Subject:  "mac:claude:s2",
		Title:    "Agent s2 failed",
		Payload:  map[string]any{"session_id": "mac:claude:s2", "old_state": "working", "new_state": "idle"},
	}, now.Add(3*time.Minute))
	eng.RunTriageSweep(t.Context(), now.Add(5*time.Minute), TriageSweepOptions{Force: true})
	inbox3, _ := eng.store.ListInbox("queued", 10)
	if len(inbox3) != 3 {
		t.Fatalf("expected all 3 escalated events queued without hourly cap, got %d (%+v)", len(inbox3), inbox3)
	}
}

func TestBigBoiGitHubEventsCategoryAndSettleTier(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	prEv := events.Event{Type: "bigboi.github.pr.merged", Severity: "info", Source: "plugin:big-boi"}
	cat, _, _, _ := inferDigestCategoryAndMeta([]events.Event{prEv})
	if cat != "github" {
		t.Fatalf("expected bigboi.github.pr.merged digest category \"github\", got %q", cat)
	}
	tier := resolveSettleTierForEvent(DefaultEventTriageConfig(), prEv, DigestPacket{Category: cat}, nil)
	if tier.ID != "fast" {
		t.Fatalf("expected github category to match fast settle tier, got %+v", tier)
	}
	_ = eng
}
