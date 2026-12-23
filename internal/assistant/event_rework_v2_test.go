package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func seedCollectingDigestPacket(t *testing.T, eng *Engine, subj, chID, cat, sev, title, summary string, evID int64, now time.Time) DigestPacket {
	t.Helper()
	pkt, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         subj,
		Category:         cat,
		Subject:          subj,
		SuggestedChannel: chID,
		Title:            title,
		Summary:          summary,
		Severity:         sev,
		Repo:             "org/app",
		Trusted:          true,
		SettleTier: SettleTierConfig{
			ID: "fast", Label: "Fast", DebounceSeconds: 0, MaxWaitSeconds: 0, MaxEventsPerPacket: 20,
		},
		RawEvent: DigestRawEvent{
			RawEventID: evID,
			EventType:  cat + ".event",
			Source:     cat,
			Title:      title,
			Summary:    summary,
			Severity:   sev,
			Trusted:    true,
			CreatedAt:  formatTimerUTC(now.UTC()),
		},
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return pkt
}

func TestTriageTransientRetryBackoffAndSeverityFallback(t *testing.T) {
	t.Parallel()
	var attempts int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		attempts++
		http.Error(w, "upstream 503", http.StatusServiceUnavailable)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	pktErr := seedCollectingDigestPacket(t, eng, "github:org/repo#1", "work", "github", "error", "Prod error", "Boom", 101, t0.Add(-10*time.Second))
	pktInfo := seedCollectingDigestPacket(t, eng, "other:info", "general", "other", "info", "Routine info", "Ok", 102, t0.Add(-10*time.Second))

	// Attempts 1 & 2 defer packet with defer_until +60s without permanent failure.
	for i := range 2 {
		curT := t0.Add(time.Duration(i*65) * time.Second)
		_ = eng.RunTriageSweep(t.Context(), curT, TriageSweepOptions{Mode: "sweep"})
		gotErr, _ := eng.store.GetDigestPacket(pktErr.ID)
		if gotErr.PacketState != PacketStateDeferred || gotErr.DeferUntil == "" {
			t.Fatalf("attempt %d: expected deferred packet with defer_until set, got %+v", i+1, gotErr)
		}
	}

	// Attempt 3 hits retry budget and falls back deterministically: error->escalate_topic, info->create_briefing.
	_ = eng.RunTriageSweep(t.Context(), t0.Add(130*time.Second), TriageSweepOptions{Mode: "sweep"})
	if attempts < 3 {
		t.Fatalf("expected at least 3 LLM attempts before deterministic fallback, got %d", attempts)
	}
	gotErrFinal, _ := eng.store.GetDigestPacket(pktErr.ID)
	gotInfoFinal, _ := eng.store.GetDigestPacket(pktInfo.ID)
	if gotErrFinal.PacketState != PacketStateTriaged || gotInfoFinal.PacketState != PacketStateTriaged {
		t.Fatalf("expected both packets triaged after fallback: err=%s info=%s", gotErrFinal.PacketState, gotInfoFinal.PacketState)
	}
	if gotErrFinal.TriageOutcome != TriageOutcomeEscalated || gotInfoFinal.TriageOutcome != TriageOutcomeSurfaced {
		t.Fatalf("unexpected fallback outcomes: err=%s info=%s", gotErrFinal.TriageOutcome, gotInfoFinal.TriageOutcome)
	}
}

func TestTriageNeverReopensRecentDoneTopicAndBatchesDirectNotify(t *testing.T) {
	t.Parallel()
	var seenClosedTopic bool
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		rawBody := req.Messages[len(req.Messages)-1].Content
		if strings.Contains(rawBody, "org/app CI tracking") {
			seenClosedTopic = true
		}
		var payload struct {
			Packets         []map[string]any `json:"packets"`
			Items           []map[string]any `json:"items"`
			CandidateTopics []map[string]any `json:"candidate_topics"`
		}
		_ = json.Unmarshal([]byte(rawBody), &payload)
		var rawResp []byte
		if len(payload.Packets) > 0 {
			routes := make([]map[string]any, 0, len(payload.Packets))
			for _, p := range payload.Packets {
				routes = append(routes, map[string]any{
					"digest_id": p["digest_id"],
					"route":     triageRouteEscalateTopic,
					"channel":   "work",
				})
			}
			rawResp, _ = json.Marshal(map[string]any{"routes": routes})
		} else {
			cards := make([]map[string]any, 0, len(payload.Items))
			for _, p := range payload.Items {
				cards = append(cards, map[string]any{
					"digest_id":      p["digest_id"],
					"notify_mode":    "notify",
					"headline":       fmt.Sprintf("Build update %v", p["digest_id"]),
					"summary":        "Status changed",
					"urgency":        "action",
					"priority_score": 80,
				})
			}
			rawResp, _ = json.Marshal(map[string]any{"cards": cards})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": string(rawResp)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	workCh, _ := eng.store.UpsertChannel("work", "#work", "Work", "")
	doneTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    workCh.ID,
		ContextEpoch: workCh.ContextEpoch,
		Title:        "org/app CI tracking",
		Status:       TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Now().UTC()
	p1 := seedCollectingDigestPacket(t, eng, "github:org/app#1", "general", "github", "info", "Build update 1", "Status changed", 201, t0.Add(-5*time.Second))
	p2 := seedCollectingDigestPacket(t, eng, "github:org/app#2", "general", "github", "info", "Build update 2", "Status changed", 202, t0.Add(-5*time.Second))

	st := eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})
	if st.InvestigatedCount != 2 {
		t.Fatalf("expected 2 escalated packets into new topics, got %+v", st)
	}
	if seenClosedTopic {
		t.Fatal("expected LLM candidate_topics NOT to include closed done topic")
	}
	stillClosed, err := eng.store.GetTopic(doneTop.ID)
	if err != nil || stillClosed == nil || stillClosed.Status != TopicStatusDone {
		t.Fatalf("expected done topic to remain closed (no automatic revival), got %+v (err=%v)", stillClosed, err)
	}
	outbox, _ := eng.store.ListOutbox(5, false)
	if len(outbox) == 0 {
		t.Fatalf("expected rolled-up outbox delivery notification, got none (p1=%s p2=%s)", p1.ID, p2.ID)
	}
}

func TestDeliveryPolicyAppliesTriageNotifyModeAndLoudTracking(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Discord.Enabled = true
	cfg.Discord.BotTokenOPRef = "op://Vault/Discord/token"
	cfg.Discord.AuthorizedUserID = "111222333444555666"
	cfg.Discord.Channels = map[string]string{"work": "222222222222222222"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	eng.recordLoudPing(t0.Add(-2 * time.Minute))
	if len(eng.recentLoudPings) < 1 {
		t.Fatalf("expected recorded loud ping, got %d", len(eng.recentLoudPings))
	}

	item, err := eng.store.AddOutboxWithOptions(OutboxInput{
		ChannelID:     "work",
		Priority:      "normal",
		Title:         "Action needed",
		Body:          "Please review PR #9",
		Actionable:    true,
		TimeSensitive: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.dispatchOutboxNotificationAt(t.Context(), item, t0)

	outbox, _ := eng.store.ListOutbox(5, false)
	if len(outbox) == 0 || outbox[0].NotifyAction != string(NotifyActionNotify) {
		t.Fatalf("expected persisted notify decision without Jev gate override, got %+v", outbox)
	}
}

func TestInboxPriorityPoolRetriesAndPruning(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})

	// 1. Background items are skipped when allowBackground=false, while interactive chat still claims.
	_, _, _ = eng.store.EnqueueInboxTopic("general", "top-bg-1", "event_batch", "bg-1", map[string]any{"prompt": "bg"}, "")
	_, _, _ = eng.store.EnqueueInboxTopic("work", "top-chat-1", "chat", "chat-1", map[string]any{"content": "hi"}, "")

	ev1, err := eng.store.ClaimNextInboxWithLimits(nil, false)
	if err != nil || ev1 == nil || ev1.Source != "chat" {
		t.Fatalf("expected interactive chat item prioritized & allowed when bg full, got %+v (err=%v)", ev1, err)
	}
	evBlocked, err := eng.store.ClaimNextInboxWithLimits(nil, false)
	if err != nil || evBlocked != nil {
		t.Fatalf("expected background item withheld when allowBackground=false, got %+v (err=%v)", evBlocked, err)
	}
	evBg, err := eng.store.ClaimNextInboxWithLimits(nil, true)
	if err != nil || evBg == nil || evBg.Source != "event_batch" {
		t.Fatalf("expected background item claimed when allowBackground=true, got %+v (err=%v)", evBg, err)
	}

	// 2. Bounded auto-retry up to maxInboxTransientRetries=2, then exhausted + manual RetryInboxItem + failure trace.
	for wantAttempt := 1; wantAttempt <= maxInboxTransientRetries; wantAttempt++ {
		att, requeued, rErr := eng.store.RequeueInboxForRetry(evBg.ID, "http 503", maxInboxTransientRetries)
		if rErr != nil || !requeued || att != wantAttempt {
			t.Fatalf("attempt %d: expected requeued=true att=%d, got att=%d requeued=%v err=%v", wantAttempt, wantAttempt, att, requeued, rErr)
		}
		claimed, _ := eng.store.ClaimNextInboxWithLimits(nil, true)
		if claimed == nil || claimed.Attempts != wantAttempt {
			t.Fatalf("expected reclaimed item with attempts=%d, got %+v", wantAttempt, claimed)
		}
	}
	if _, requeued, _ := eng.store.RequeueInboxForRetry(evBg.ID, "http 503", maxInboxTransientRetries); requeued {
		t.Fatal("expected RequeueInboxForRetry to return false once attempts == maxInboxTransientRetries")
	}
	if err := eng.store.FinishInbox(evBg.ID, "failed", "http 503"); err != nil {
		t.Fatal(err)
	}
	eng.recordInboxFailureTrace(*evBg, map[string]any{"trigger_digest_id": "dg-fail-trace"}, "top-bg-1", errors.New("fatal worker failure"))
	decs, _ := eng.store.ListEventDecisionsByDigest("dg-fail-trace")
	if !slices.ContainsFunc(decs, func(d EventDecision) bool { return d.Stage == DecisionStageInbox && d.Outcome == "failed" }) {
		t.Fatalf("expected stage=inbox outcome=failed trace, got %+v", decs)
	}

	retried, err := eng.RetryInboxItem(evBg.ID)
	if err != nil || retried.Status != "queued" || retried.Attempts != 0 {
		t.Fatalf("expected RetryInboxItem to reset status=queued attempts=0, got %+v (err=%v)", retried, err)
	}

	// 3. Old terminal items are pruned cleanly without removing active queued rows.
	oldEv, _, _ := eng.store.EnqueueInboxTopic("general", "", "event", "old-done", map[string]any{}, "")
	_ = eng.store.FinishInbox(oldEv.ID, "done", "")
	_, _ = eng.store.db.Exec(`UPDATE assistant_inbox SET updated_at = '2020-01-01T00:00:00Z' WHERE id = ?`, oldEv.ID)
	pruned, pErr := eng.store.PruneOldInboxItems("2025-01-01T00:00:00Z")
	if pErr != nil || pruned != 1 {
		t.Fatalf("expected 1 old terminal inbox row pruned, got pruned=%d err=%v", pruned, pErr)
	}
}

func TestTriageMaxPendingPacketsRespectsRetryBackoff(t *testing.T) {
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
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"not json"}}]}`))
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Events.Triage.MaxPendingPackets = DefaultTriageMaxPendingPackets
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for i := range 12 {
		seedCollectingDigestPacket(t, eng, fmt.Sprintf("github:org/repo#%d", i), "work", "github", "info", fmt.Sprintf("Item %d", i), "Update", int64(300+i), t0.Add(-5*time.Second))
	}

	// First sweep hits MaxPendingReached and fails -> arms 60s retry backoff.
	eng.maybeRunTriageSweep(t.Context(), t0)
	// Subsequent ticks within 60s must be skipped despite MaxPendingReached=true.
	eng.maybeRunTriageSweep(t.Context(), t0.Add(2*time.Second))
	eng.maybeRunTriageSweep(t.Context(), t0.Add(30*time.Second))

	mu.Lock()
	duringBackoff := attempts
	mu.Unlock()
	if duringBackoff != 1 {
		t.Fatalf("expected 1 LLM attempt during 60s backoff, got %d", duringBackoff)
	}

	// Once past 60s backoff, maybeRunTriageSweep resumes.
	eng.maybeRunTriageSweep(t.Context(), t0.Add(61*time.Second))
	mu.Lock()
	afterBackoff := attempts
	mu.Unlock()
	if afterBackoff != 2 {
		t.Fatalf("expected 2nd LLM attempt after 60s backoff expired, got %d", afterBackoff)
	}
}
