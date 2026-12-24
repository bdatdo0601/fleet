package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBriefingInvestigateAppendsRealUserMessageAndAllowsRepeatClicks(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	nowISO := formatTimerUTC(time.Now().UTC())
	br, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:        "br-inv-fix",
		ChannelID: "general",
		TraceKey:  "gh:org/repo#77",
		Category:  "github",
		Subject:   "org/repo#77",
		Headline:  "PR #77 flaky test",
		Summary:   "Test failed twice on main",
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

	res1, err := eng.ExecuteDigestActionWithOptions(t.Context(), br.ID, DigestActionOptions{
		Action:    "investigate",
		ChannelID: "general",
		Prompt:    "Check why PR #77 test is flaky",
	})
	if err != nil {
		t.Fatalf("first investigate failed: %v", err)
	}
	topicID, _ := res1["topic_id"].(string)
	if topicID == "" {
		t.Fatalf("expected topic_id, got %+v", res1)
	}

	// Second click must not collide on idx_assistant_messages_external.
	res2, err := eng.ExecuteDigestActionWithOptions(t.Context(), br.ID, DigestActionOptions{
		Action:    "investigate",
		ChannelID: "general",
		Note:      "Check race detector too",
	})
	if err != nil {
		t.Fatalf("second investigate failed (possible ExternalID collision): %v", err)
	}
	if res2["message_id"] == res1["message_id"] {
		t.Fatalf("expected distinct user message IDs across investigate clicks: %v vs %v", res1["message_id"], res2["message_id"])
	}

	msgs, err := eng.store.ListMessagesByTopic("general", topicID, 20)
	if err != nil {
		t.Fatal(err)
	}
	var userMsgs []Message
	for _, m := range msgs {
		if m.Role == "user" && m.Source == "briefing_investigate" {
			userMsgs = append(userMsgs, m)
		}
	}
	if len(userMsgs) != 2 {
		t.Fatalf("expected 2 role=user briefing_investigate messages, got %+v", msgs)
	}
	inbox, err := eng.store.ListInbox("queued", 10)
	if err != nil || len(inbox) != 2 {
		t.Fatalf("expected 2 queued chat turns, got %+v err=%v", inbox, err)
	}
	for _, ev := range inbox {
		if ev.Source != "chat" || !strings.Contains(ev.PayloadJSON, `"message_id":`) || !strings.Contains(ev.PayloadJSON, `"content":`) {
			t.Fatalf("expected source=chat with message_id and content, got %+v", ev)
		}
	}
}

func TestDeferredDigestWakesOnMatchingTraceKeyEvent(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	pkt := seedCollectingDigestPacket(t, eng, "ci:org/repo:run-9", "work", "ci", "info", "CI started", "Pending", 1001, t0)
	if err := eng.store.MarkDigestDeferred(pkt.ID, formatTimerUTC(t0.Add(30*time.Minute)), "ci completion", "surface", "llm:router", "wait for result", formatTimerUTC(t0)); err != nil {
		t.Fatal(err)
	}
	def, _ := eng.store.GetDigestPacket(pkt.ID)
	if def.PacketState != PacketStateDeferred || def.DeferUntil == "" {
		t.Fatalf("expected deferred packet, got %+v", def)
	}

	t1 := t0.Add(2 * time.Minute)
	woken, created, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         "ci:org/repo:run-9",
		Category:         "ci",
		Subject:          "ci:org/repo:run-9",
		SuggestedChannel: "work",
		Title:            "CI failed",
		Summary:          "Unit test failed",
		Severity:         "error",
		Trusted:          true,
		SettleTier:       SettleTierConfig{ID: "fast", DebounceSeconds: 60, MaxWaitSeconds: 300, MaxEventsPerPacket: 20},
		RawEvent:         DigestRawEvent{RawEventID: 1002, EventType: "github.ci.failed", Source: "github", Title: "CI failed", CreatedAt: formatTimerUTC(t1)},
		Now:              t1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created || woken.ID != pkt.ID {
		t.Fatalf("expected deferred packet %s reused, got id=%s created=%v", pkt.ID, woken.ID, created)
	}
	if woken.PacketState != PacketStateCollecting || woken.DeferUntil != "" || woken.SettleUntil != formatTimerUTC(t1) {
		t.Fatalf("expected deferred packet woken to collecting with immediate settle_until=%s, got %+v", formatTimerUTC(t1), woken)
	}
}

func TestStage1JevFastPathAndRouterSplitRetry(t *testing.T) {
	t.Parallel()
	var routerCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"route_fast": map[string]any{
						"value":         "enrich_digest",
						"probabilities": map[string]float64{"enrich_digest": 0.93, "synthesize": 0.05, "needs_router_llm": 0.02},
					},
				},
			})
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
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		routerCalls.Add(1)
		if len(payload.Packets) >= 2 {
			writeOpenRouterCompletionJSON(w, `{"routes":[{"digest_id":"trunc`, "length")
			return
		}
		routes := make([]map[string]any, 0, len(payload.Packets))
		for _, p := range payload.Packets {
			routes = append(routes, map[string]any{"digest_id": p.DigestID, "route": triageRouteSynthesize, "channel": "general"})
		}
		raw, _ := json.Marshal(map[string]any{"routes": routes})
		writeOpenRouterCompletionJSON(w, string(raw), "stop")
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Models.Decision = DefaultDecisionModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	cfg = eng.Config()
	tCfg := normalizeEventTriageConfig(cfg.Events.Triage)
	now := time.Now().UTC()

	// 1. High-confidence Jev fast-path avoids router LLM completely.
	fastPkt := seedCollectingDigestPacket(t, eng, "gh:pr:fast", "general", "github", "info", "PR update", "Minor pointer", 2001, now)
	dec, ok := eng.tryStage1JevFastPath(t.Context(), cfg, stage2LLMRequestPacket{Packet: fastPkt}, tCfg)
	if !ok || dec.Route != triageRouteEnrichDigest || dec.ActorType != ActorTypeJev {
		t.Fatalf("expected Jev fast-path enrich_digest, got ok=%v dec=%+v", ok, dec)
	}

	// 2. Truncated router batch splits 2 -> 1 + 1 and succeeds.
	p1 := seedCollectingDigestPacket(t, eng, "other:s1", "general", "other", "info", "One", "Body", 2002, now)
	p2 := seedCollectingDigestPacket(t, eng, "other:s2", "general", "other", "info", "Two", "Body", 2003, now)
	res, err := eng.routeStage1LLMWithSplit(t.Context(), cfg, tCfg, []stage2LLMRequestPacket{{Packet: p1}, {Packet: p2}}, nil, nil, nil, now, 0)
	if err != nil || len(res) != 2 {
		t.Fatalf("expected split-retry to resolve both packets, got res=%+v err=%v", res, err)
	}
	if routerCalls.Load() < 3 {
		t.Fatalf("expected truncated call + split calls, got %d", routerCalls.Load())
	}
}

func TestWorkerTrustIsolationZeroHITLAndDirectEnrichStage3(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"auto_exec": map[string]any{
						"value":         "defer_to_user",
						"probabilities": map[string]float64{"defer_to_user": 0.70, "safe_to_auto_run": 0.30},
					},
				},
			})
			return
		}
		writeOpenRouterCompletionJSON(w, `{}`, "stop")
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Models.Decision = DefaultDecisionModel
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	// 1. Trust-isolated batching creates 2 separate inbox jobs when mixing trusted and untrusted Digests.
	dgTrusted := seedCollectingDigestPacket(t, eng, "sys:t1", "general", "infra", "info", "Trusted node ping", "Check disk", 3001, now)
	dgUntrusted, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey: "slack:ext:u1", Category: "slack", Subject: "ext", SuggestedChannel: "general",
		Title: "External mention", Summary: "Check thread", Severity: "info", Trusted: false,
		SettleTier: SettleTierConfig{ID: "fast", MaxEventsPerPacket: 10},
		RawEvent:   DigestRawEvent{RawEventID: 3002, EventType: "slack.mention", Source: "slack", Title: "External", Trusted: false, CreatedAt: formatTimerUTC(now)},
		Now:        now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.EnqueueDigestEnrichJobs(t.Context(), []DigestPacket{dgTrusted, dgUntrusted}, nil, "test batch"); err != nil {
		t.Fatal(err)
	}
	jobs, _ := eng.store.ListInbox("queued", 10)
	if len(jobs) != 2 {
		t.Fatalf("expected 2 trust-isolated worker jobs, got %+v", jobs)
	}

	// 2. Untrusted turn excludes execute_briefing_action; trusted auto turn includes it.
	untrustedTools := eng.buildTurnToolsForDecision(t.Context(), "general", turnOptions{
		TriggerSource:  briefingEnrichSource,
		Visibility:     WorkerVisibilitySilent,
		ApprovalPolicy: ApprovalPolicyReadOnly,
		UntrustedEvent: true,
		RequiredTool:   reportTriageEvidenceToolName,
	}, true)
	trustedTools := eng.buildTurnToolsForDecision(t.Context(), "general", turnOptions{
		TriggerSource:  briefingRecheckSource,
		Visibility:     WorkerVisibilitySilent,
		ApprovalPolicy: ApprovalPolicyAuto,
		RequiredTool:   reportTriageEvidenceToolName,
	}, true)
	hasExec := func(specs []ToolSpec) bool {
		return slices.ContainsFunc(specs, func(s ToolSpec) bool { return s.Function.Name == executeBriefingActionToolName })
	}
	if hasExec(untrustedTools) {
		t.Fatal("expected execute_briefing_action excluded on untrusted worker turn")
	}
	if !hasExec(trustedTools) {
		t.Fatal("expected execute_briefing_action exposed on trusted auto worker turn")
	}

	// 3. Trusted execute_briefing_action fails closed (skipped_requires_user) when Jev confidence < 0.90.
	if _, err := eng.store.UpsertAction(ComposerAction{
		ID: "auto_ping", Source: ActionSourceCustom, Enabled: true, Label: "Auto Ping",
		Trigger: "ping", TargetKind: ActionTargetBuiltin, TargetRef: "noop", ExecutionPolicy: ActionPolicyAuto,
	}); err != nil {
		t.Fatal(err)
	}
	resAny, err := eng.execExecuteBriefingActionTool(t.Context(), map[string]any{
		"action_id": "auto_ping",
		"reason":    "routine verification",
	}, &toolExecContext{ChannelID: "general", ApprovalPolicy: ApprovalPolicyAuto})
	if err != nil {
		t.Fatal(err)
	}
	if res, _ := resAny.(map[string]any); res["status"] != "skipped_requires_user" {
		t.Fatalf("expected skipped_requires_user on low Jev confidence, got %+v", resAny)
	}

	// 4. Direct Stage 3 handoff promotes enriching trusted digest to Briefing (forcing idle worker_status)
	// and enforces requires_confirm=true on untrusted suggested actions.
	eng.applyWorkerFindingToStage3(t.Context(), triageEvidenceFindingItem{
		DigestID:           dgUntrusted.ID,
		Headline:           "External mention needs reply",
		Summary:            "Alice asked for sign-off",
		RecommendedOutcome: "create_briefing",
		ProposedActions:    []BriefingSuggestedAction{{ID: "p1", Kind: "action", Label: "Approve", ActionID: "auto_ping"}},
	}, "run-u1")
	uAfter, _ := eng.store.GetDigestPacket(dgUntrusted.ID)
	if uAfter.PacketState != PacketStateTriaged || uAfter.WorkerStatus != "" || uAfter.TriageOutcome != TriageOutcomeSurfaced {
		t.Fatalf("expected untrusted digest triaged with cleared worker overlay, got %+v", uAfter)
	}
	live, _ := eng.store.ListLiveBriefingItems("")
	var created *BriefingItem
	for i := range live {
		if live[i].TraceKey == dgUntrusted.TraceKey {
			created = &live[i]
		}
	}
	if created == nil || len(created.SuggestedActions) == 0 || !created.SuggestedActions[0].RequiresConfirm {
		t.Fatalf("expected untrusted briefing suggested action forced to requires_confirm=true, got %+v", created)
	}

	eng.applyWorkerFindingToStage3(t.Context(), triageEvidenceFindingItem{
		DigestID:           dgTrusted.ID,
		Headline:           "Routine node ping",
		Summary:            "Healthy",
		RecommendedOutcome: "digest_only",
	}, "run-t1")
	tAfter, _ := eng.store.GetDigestPacket(dgTrusted.ID)
	if tAfter.PacketState != PacketStateTriaged || tAfter.TriageOutcome != TriageOutcomeDigestOnly || tAfter.WorkerStatus != "" {
		t.Fatalf("expected trusted digest committed as digest_only with cleared worker overlay, got %+v", tAfter)
	}
}

func TestAppendCollapsedDigestSummaryIncludesItemsAndEscalatedCount(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.appendCollapsedDigestSummaryMessage([]digestSummaryEntry{
		{DigestID: "dg-1", Category: "github", Title: "PR #42 CI failed", Outcome: "escalated", Reason: "urgent failure"},
		{DigestID: "dg-2", Category: "slack", Title: "Deploy question", Outcome: "deferred", Reason: "waiting for reply"},
	})
	msgs, err := eng.store.ListMessages("general", 10)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("expected 1 digest_summary message, got %+v err=%v", msgs, err)
	}
	msg := msgs[0]
	if msg.Source != "digest_summary" {
		t.Fatalf("expected source=digest_summary, got %q", msg.Source)
	}
	if !strings.Contains(msg.Content, "Triaged 2 digests · 1 deferred, 1 escalated") || !strings.Contains(msg.Content, "PR #42 CI failed") {
		t.Fatalf("expected headline with escalated count and item titles, got %q", msg.Content)
	}
	if len(msg.Widgets) != 1 || msg.Widgets[0].Kind != "digest_summary_items" {
		t.Fatalf("expected digest_summary_items widget, got %+v", msg.Widgets)
	}
}

func TestWorkerSurfacingIdempotentPerDigestAndTraceKey(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()
	traceKey := "email:dat.b.do@gmail.com:1a2a804702d2140c"

	dg, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         traceKey,
		Category:         "mail",
		Subject:          "USPS Informed Delivery Daily Digest",
		SuggestedChannel: "general",
		Title:            "USPS Informed Delivery",
		Summary:          "7 mailpieces arriving today",
		Severity:         "info",
		Trusted:          false,
		SettleTier:       SettleTierConfig{ID: "fast", MaxEventsPerPacket: 10},
		RawEvent: DigestRawEvent{
			RawEventID: 96772,
			EventType:  "email.received",
			Source:     "gmail",
			Title:      "USPS Informed Delivery",
			Trusted:    false,
			CreatedAt:  formatTimerUTC(now),
		},
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.MarkDigestsEnriching([]string{dg.ID}, "run-060c146797d7", "Inspect email"); err != nil {
		t.Fatal(err)
	}

	const nFindings = 7
	tctx := &toolExecContext{ChannelID: "general", RunID: "run-060c146797d7"}
	for i := 1; i <= nFindings; i++ {
		res, callErr := eng.execReportTriageEvidence(t.Context(), map[string]any{
			"findings": []map[string]any{{
				"digest_id":           dg.ID,
				"headline":            fmt.Sprintf("USPS mailpiece %d arriving today", i),
				"summary":             fmt.Sprintf("Mailpiece %d summary", i),
				"facts":               []string{fmt.Sprintf("Mailpiece %d scanned", i)},
				"recommended_outcome": "create_briefing",
			}},
		}, tctx)
		if callErr != nil {
			t.Fatalf("execReportTriageEvidence #%d failed: %v", i, callErr)
		}
		if m, _ := res.(map[string]any); m["ok"] != true {
			t.Fatalf("expected ok=true on finding #%d, got %+v", i, res)
		}
	}

	live, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 1 {
		t.Fatalf("expected exactly 1 live briefing for %s after %d surfaced findings, got %d: %+v", traceKey, nFindings, len(live), live)
	}
	br := live[0]
	if br.TraceKey != traceKey {
		t.Fatalf("expected briefing trace_key=%q, got %q", traceKey, br.TraceKey)
	}
	if br.DigestCount != 1 {
		t.Fatalf("expected digest_count=1 for single digest, got %d", br.DigestCount)
	}
	if len(br.Facts) != nFindings {
		t.Fatalf("expected %d accumulated facts on reused briefing, got %d: %+v", nFindings, len(br.Facts), br.Facts)
	}

	decisions, err := eng.store.ListEventDecisionsByDigest(dg.ID)
	if err != nil {
		t.Fatal(err)
	}
	var surfacedCnt, updatedCnt int
	for _, d := range decisions {
		if d.BriefingID != br.ID {
			t.Fatalf("expected all decisions to reference %s, got %+v", br.ID, d)
		}
		switch d.Outcome {
		case TriageOutcomeSurfaced:
			surfacedCnt++
		case TriageOutcomeUpdatedBriefing:
			updatedCnt++
		}
	}
	if surfacedCnt != 1 || updatedCnt != nFindings-1 {
		t.Fatalf("expected 1 surfaced and %d updated_briefing decisions, got surfaced=%d updated=%d", nFindings-1, surfacedCnt, updatedCnt)
	}

	dgAfter, err := eng.store.GetDigestPacket(dg.ID)
	if err != nil || dgAfter == nil {
		t.Fatalf("GetDigestPacket failed: %v", err)
	}
	if dgAfter.PacketState != PacketStateTriaged || dgAfter.TriageOutcome != TriageOutcomeSurfaced || dgAfter.BriefingID != br.ID {
		t.Fatalf("expected triaged surfaced digest linked to %s, got %+v", br.ID, dgAfter)
	}

	// Second digest with the same trace_key (including concurrent worker calls) reuses the same active briefing.
	dg2, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         traceKey,
		Category:         "mail",
		Subject:          "USPS Informed Delivery Daily Digest",
		SuggestedChannel: "general",
		Title:            "USPS Informed Delivery follow-up",
		Summary:          "Package out for delivery",
		Severity:         "info",
		Trusted:          false,
		SettleTier:       SettleTierConfig{ID: "fast", MaxEventsPerPacket: 10},
		RawEvent: DigestRawEvent{
			RawEventID: 96773,
			EventType:  "email.received",
			Source:     "gmail",
			Title:      "USPS Informed Delivery follow-up",
			Trusted:    false,
			CreatedAt:  formatTimerUTC(now.Add(time.Minute)),
		},
		Now: now.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			eng.applyWorkerFindingToStage3(t.Context(), triageEvidenceFindingItem{
				DigestID:           dg2.ID,
				Headline:           "USPS package out for delivery",
				Facts:              []string{fmt.Sprintf("Concurrent update %d", idx)},
				RecommendedOutcome: "create_briefing",
			}, "run-concurrent")
		}(i)
	}
	wg.Wait()

	liveAfter, err := eng.store.ListLiveBriefingItems("")
	if err != nil {
		t.Fatal(err)
	}
	if len(liveAfter) != 1 || liveAfter[0].ID != br.ID {
		t.Fatalf("expected still 1 live briefing %s after concurrent trace_key updates, got %+v", br.ID, liveAfter)
	}
	if liveAfter[0].DigestCount != 2 {
		t.Fatalf("expected digest_count=2 after second digest linked, got %d", liveAfter[0].DigestCount)
	}
}
