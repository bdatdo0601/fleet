package assistant

import (
	"context"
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

	"github.com/bdatdo0601/fleet/internal/events"
)

func (e *Engine) recordOpenDigest(
	ctx context.Context,
	suggestedChannel, subject, title, summary, reason string,
	evs []events.Event,
	severity string,
) (DigestItem, error) {
	return e.recordOpenDigestWithPriorityAt(ctx, suggestedChannel, subject, title, summary, reason, "", evs, severity, time.Time{})
}

func (e *Engine) loadCandidateOpenTopics(limit int, channelFilter string) (map[string]Topic, []map[string]any) {
	if e == nil || e.store == nil {
		return nil, nil
	}
	var topics []Topic
	var err error
	if cleanCh := strings.TrimSpace(channelFilter); cleanCh != "" {
		ch, cErr := e.store.GetChannel(cleanCh)
		if cErr != nil || ch == nil {
			return nil, nil
		}
		topics, err = e.store.ListTopics(ch.ID, ch.ContextEpoch, false)
		if limit > 0 && len(topics) > limit {
			topics = topics[:limit]
		}
	} else {
		topics, err = e.store.ListOngoingTopicsAllChannels(limit)
	}
	if err != nil || len(topics) == 0 {
		return nil, nil
	}
	candMap, topicList, _ := e.buildCandidateTopicViews(topics)
	return candMap, topicList
}

func TestTriageTransientRetryBackoffAndSeverityFallback(t *testing.T) {
	t.Parallel()
	var attempts int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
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
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	_, err := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-retry-err", Category: "github", SuggestedChannel: "work", Subject: "github:org/repo#1",
		Title: "Prod error", Summary: "Boom", Severity: "error", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(t0.Add(-5 * time.Second)),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-retry-info", Category: "other", SuggestedChannel: "general", Subject: "other:info",
		Title: "Routine info", Summary: "Ok", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(t0.Add(-5 * time.Second)),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Attempts 1 & 2 defer settle_until +60s and stay open without failing into wrong bucket.
	for i := range 2 {
		curT := t0.Add(time.Duration(i*65) * time.Second)
		st := eng.RunTriageSweep(t.Context(), curT, TriageSweepOptions{Mode: "sweep"})
		if st.ReviewedCount != 0 {
			t.Fatalf("attempt %d: expected transient retry deferral without resolution, got %+v", i+1, st)
		}
		gotErr, _ := eng.store.GetDigestItem("dg-retry-err")
		if gotErr.Status != DigestStatusOpen || gotErr.SettleUntil == "" {
			t.Fatalf("attempt %d: expected open card with re-armed settle_until, got %+v", i+1, gotErr)
		}
	}

	// Attempt 3 hits retry budget and resolves deterministically by severity: error->investigate, info->review.
	st3 := eng.RunTriageSweep(t.Context(), t0.Add(130*time.Second), TriageSweepOptions{Mode: "sweep"})
	if st3.ReviewedCount != 2 || st3.InvestigatedCount != 1 || st3.DirectNotifiedCount != 1 {
		t.Fatalf("attempt 3: expected severity fallback resolution (1 investigate, 1 review), got %+v", st3)
	}
	if attempts < 3 {
		t.Fatalf("expected at least 3 LLM attempts before deterministic fallback, got %d", attempts)
	}
	gotErrFinal, _ := eng.store.GetDigestItem("dg-retry-err")
	gotInfoFinal, _ := eng.store.GetDigestItem("dg-retry-info")
	if gotErrFinal.Status != DigestStatusInvestigating || gotInfoFinal.Status != DigestStatusNotified || gotInfoFinal.BriefingGroupKey != reviewGroup {
		t.Fatalf("unexpected final statuses: err=%s info=%s", gotErrFinal.Status, gotInfoFinal.Status)
	}
}

func TestTriageReopensRecentDoneTopicAndBatchesDirectNotify(t *testing.T) {
	t.Parallel()
	var seenCandidateKeys bool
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
		if strings.Contains(rawBody, "recent_group_keys") && strings.Contains(rawBody, "repo:org/app") {
			seenCandidateKeys = true
		}
		var payload struct {
			Cards []DigestItem `json:"cards"`
		}
		_ = json.Unmarshal([]byte(rawBody), &payload)
		decs := make([]map[string]any, 0, len(payload.Cards))
		for _, c := range payload.Cards {
			decs = append(decs, map[string]any{
				"id":      c.ID,
				"action":  "direct_notify",
				"channel": "work",
				"title":   c.Title,
				"summary": c.Summary,
			})
		}
		rawResp, _ := json.Marshal(map[string]any{"decisions": decs})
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
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	workCh, _ := eng.store.GetChannel("work")
	doneTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    workCh.ID,
		ContextEpoch: workCh.ContextEpoch,
		Title:        "org/app CI tracking",
		Status:       TopicStatusDone,
		GroupKey:     "repo:org/app",
	})
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Now().UTC()
	for _, id := range []string{"dg-reopen-1", "dg-reopen-2"} {
		if _, err := eng.store.UpsertDigestItem(DigestItem{
			ID: id, Category: "github", SuggestedChannel: "general", Subject: "github:org/app#" + id,
			Repo: "org/app", Title: "Build update " + id, Summary: "Status changed", Severity: "info",
			Status: DigestStatusOpen, EventCount: 1, SettleUntil: formatTimerUTC(t0.Add(-time.Second)),
		}); err != nil {
			t.Fatal(err)
		}
	}

	st := eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})
	if st.DirectNotifiedCount != 2 {
		t.Fatalf("expected 2 direct_notify cards batched into reopened topic, got %+v", st)
	}
	if !seenCandidateKeys {
		t.Fatal("expected LLM triage payload to include recent_group_keys for org/app")
	}
	reopened, err := eng.store.GetTopic(doneTop.ID)
	if err != nil || reopened == nil || reopened.Status != TopicStatusOngoing {
		t.Fatalf("expected <24h done topic reopened to ongoing, got %+v (err=%v)", reopened, err)
	}
	msgs, _ := eng.store.ListMessagesByTopic(workCh.ID, doneTop.ID, 10)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "dg-reopen-1") || !strings.Contains(msgs[0].Content, "dg-reopen-2") {
		t.Fatalf("expected 1 combined triage message posted to reopened topic, got %+v", msgs)
	}
}

func TestUnifiedJevNotificationGateTracksLoudPingsAndTrace(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var sawRecentPings float64
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if qs, ok := req["questions"].(map[string]any); ok {
				for id, raw := range qs {
					q, _ := raw.(map[string]any)
					switch q["type"] {
					case "noul", "choice", "score", "box":
					default:
						w.WriteHeader(http.StatusBadRequest)
						_, _ = fmt.Fprintf(w, `{"error":{"message":"invalid_union: questions.%s.type %v"}}`, id, q["type"])
						return
					}
				}
			}
			if st, ok := req["state"].(map[string]any); ok {
				mu.Lock()
				if v, ok := st["recent_loud_pings_15m"].(float64); ok {
					sawRecentPings = v
				}
				mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"alert_level": map[string]any{"choice": "notify", "confidence": 0.9},
				},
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
	cfg.Discord.Enabled = true
	cfg.Discord.BotTokenOPRef = "op://Vault/Discord/token"
	cfg.Discord.AuthorizedUserID = "111222333444555666"
	cfg.Discord.Channels = map[string]string{"work": "222222222222222222"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	eng.recordLoudPing(t0.Add(-2 * time.Minute))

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

	mu.Lock()
	gotPings := sawRecentPings
	mu.Unlock()
	if gotPings < 1 {
		t.Fatalf("expected recent_loud_pings_15m >= 1 in Jev notification gate state, got %v", gotPings)
	}
	outbox, _ := eng.store.ListOutbox(5, false)
	if len(outbox) == 0 || outbox[0].NotifyAction != "notify" || outbox[0].NotifyActor != "jev:notify_gate" || !strings.Contains(outbox[0].NotifyReason, "jev:notify conf=0.90") || !strings.Contains(outbox[0].NotifyReason, "actionable") {
		t.Fatalf("expected persisted notify decision on outbox row, got %+v", outbox)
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
	// With only bg remaining and allowBackground=false, nothing claims.
	evBlocked, err := eng.store.ClaimNextInboxWithLimits(nil, false)
	if err != nil || evBlocked != nil {
		t.Fatalf("expected background item withheld when allowBackground=false, got %+v (err=%v)", evBlocked, err)
	}
	// With allowBackground=true, bg item claims.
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

func TestTriageMaxPendingDigestsRespectsRetryBackoff(t *testing.T) {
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
		if maybeHandleMockDigestSynthesis(w, r) {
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
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Triage.MaxPendingDigests = DefaultTriageMaxPendingDigests
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for i := range 12 {
		if _, err := eng.store.UpsertDigestItem(DigestItem{
			ID:               fmt.Sprintf("dg-storm-%02d", i),
			Category:         "github",
			SuggestedChannel: "work",
			Subject:          fmt.Sprintf("github:org/repo#%d", i),
			Title:            fmt.Sprintf("Item %d", i),
			Summary:          "Update",
			Severity:         "info",
			Status:           DigestStatusOpen,
			EventCount:       1,
			SettleUntil:      formatTimerUTC(t0.Add(-5 * time.Second)),
		}); err != nil {
			t.Fatal(err)
		}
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
