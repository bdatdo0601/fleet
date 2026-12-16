package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func openMockTopicsEngine(t *testing.T, baseURL string) *Engine {
	t.Helper()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = baseURL
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	return eng
}

func TestTopicLifecycleScheduleEmitterAndThreeTiers(t *testing.T) {
	var seenBoardHints atomic.Bool
	var hygieneHits atomic.Int32

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			var req struct {
				State map[string]any `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if _, ok := req.State["other_open_topics"]; ok {
				seenBoardHints.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"should_archive":{"type":"noul","noul":0.85}}}`))
		case "/chat/completions":
			var req struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			sys := ""
			user := ""
			if len(req.Messages) > 0 {
				sys = req.Messages[0].Content
			}
			if len(req.Messages) > 1 {
				user = req.Messages[len(req.Messages)-1].Content
			}
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(sys, "conservative board hygiene") {
				hygieneHits.Add(1)
				// Pick two topics whose titles start with "Dup Alert" and merge first into second,
				// plus archive "Superseded" if present.
				var open []struct {
					ID    string `json:"id"`
					Title string `json:"title"`
				}
				rawJSON := strings.TrimPrefix(user, "Open topics:\n")
				_ = json.Unmarshal([]byte(rawJSON), &open)
				var dupIDs []string
				var supersededID string
				for _, item := range open {
					if strings.HasPrefix(item.Title, "Dup Alert") {
						dupIDs = append(dupIDs, item.ID)
					}
					if strings.HasPrefix(item.Title, "Superseded") {
						supersededID = item.ID
					}
				}
				plan := map[string]any{"merges": []any{}, "archives": []any{}}
				if len(dupIDs) >= 2 {
					plan["merges"] = []map[string]any{{
						"source_ids": []string{dupIDs[0]},
						"target_id":  dupIDs[1],
						"title":      "Merged Alert Hub",
						"reason":     "duplicate alerts",
					}}
				}
				if supersededID != "" {
					plan["archives"] = []map[string]any{{
						"topic_id": supersededID,
						"reason":   "superseded",
					}}
				}
				b, _ := json.Marshal(plan)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": string(b)}}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "- 🟢 Observed"}}},
			})
		}
	}))
	defer mockLLM.Close()

	eng := openMockTopicsEngine(t, mockLLM.URL)
	_, _ = eng.store.UpsertChannel("work", "#work", "Work", "")

	now := time.Now().UTC()
	oldOrphanISO := now.Add(-15 * time.Minute).Format(time.RFC3339)
	staleNeedsISO := now.Add(-6 * time.Hour).Format(time.RFC3339)

	// Tier 0: Empty orphan (> 5m old) -> pruned; empty with approval -> preserved.
	orphanTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Empty Orphan", Slug: "empty-orphan"})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET created_at = ?, updated_at = ? WHERE id = ?`, oldOrphanISO, oldOrphanISO, orphanTop.ID)

	aprTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Pending Approval Empty", Slug: "pending-apr"})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET created_at = ?, updated_at = ? WHERE id = ?`, oldOrphanISO, oldOrphanISO, aprTop.ID)
	_, _ = eng.store.CreateApproval(Approval{ChannelID: "general", TopicID: aprTop.ID, ToolName: "vault_write", Summary: "apr"})

	// Tier 1: Stale needs_user (> 4h old) -> decayed to archived + records archive_unused feedback.
	staleTop, _ := eng.store.CreateTopic(Topic{ChannelID: "work", ContextEpoch: 1, Title: "Stale Alert", Slug: "stale-alert", NeedsUser: true})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "work", ContextEpoch: 1, TopicID: staleTop.ID, Role: "assistant", Content: "CI failed hours ago"})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, staleNeedsISO, staleTop.ID)

	// Tier 2: Board hygiene topics (dup alerts across channels + superseded + pinned).
	dup1, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Dup Alert One", Slug: "dup-one"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: dup1.ID, Role: "user", Content: "alert 1"})
	dup2, _ := eng.store.CreateTopic(Topic{ChannelID: "work", ContextEpoch: 1, Title: "Dup Alert Two", Slug: "dup-two"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "work", ContextEpoch: 1, TopicID: dup2.ID, Role: "user", Content: "alert 2"})
	supTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Superseded Thread", Slug: "superseded"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: supTop.ID, Role: "user", Content: "old"})
	pinnedTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Pinned Important", Slug: "pinned-imp", Pinned: true})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: pinnedTop.ID, Role: "user", Content: "keep"})

	// Trigger manually (simulates Tidy / Run now) and verify report + all 3 tiers.
	report, err := eng.TriggerTopicLifecycleNow(t.Context())
	if err != nil {
		t.Fatalf("TriggerTopicLifecycleNow failed: %v", err)
	}
	if report.OrphansPruned != 1 || report.Decayed != 1 || report.Merged != 1 || report.Archived < 1 {
		t.Fatalf("unexpected lifecycle report: %+v", report)
	}
	if !seenBoardHints.Load() || hygieneHits.Load() != 1 {
		t.Fatalf("expected board hints in Tier 1 and hygiene call in Tier 2, got hints=%v hygiene=%d", seenBoardHints.Load(), hygieneHits.Load())
	}
	if _, err := eng.store.GetTopic(orphanTop.ID); err == nil {
		t.Fatalf("expected orphan topic %s deleted", orphanTop.ID)
	}
	if _, err := eng.store.GetTopic(aprTop.ID); err != nil {
		t.Fatalf("expected approval-bearing topic %s preserved, err=%v", aprTop.ID, err)
	}
	gotStale, _ := eng.store.GetTopic(staleTop.ID)
	if gotStale.Status != TopicStatusArchived {
		t.Fatalf("expected stale needs_user topic archived, got %+v", gotStale)
	}
	gotDup1, err1 := eng.store.GetTopic(dup1.ID)
	gotDup2, err2 := eng.store.GetTopic(dup2.ID)
	var surviving Topic
	switch {
	case err1 == nil && gotDup1 != nil && err2 != nil:
		surviving = *gotDup1
	case err2 == nil && gotDup2 != nil && err1 != nil:
		surviving = *gotDup2
	default:
		t.Fatalf("expected one of dup1/dup2 merged into the other, err1=%v err2=%v", err1, err2)
	}
	if surviving.Title != "Merged Alert Hub" {
		t.Fatalf("expected merged topic title 'Merged Alert Hub', got %+v", surviving)
	}
	gotSup, _ := eng.store.GetTopic(supTop.ID)
	if gotSup.Status != TopicStatusArchived {
		t.Fatalf("expected superseded topic archived, got %+v", gotSup)
	}
	gotPin, _ := eng.store.GetTopic(pinnedTop.ID)
	if gotPin.Status != TopicStatusOngoing {
		t.Fatalf("expected pinned topic preserved, got %+v", gotPin)
	}

	// Verify curation feedback recorded and SchedulesView surfaces builtin:topic_lifecycle with LastRunAt.
	fb, _ := eng.store.ListStreamFeedback(20)
	foundDecay := false
	for _, item := range fb {
		if strings.HasPrefix(item.PatternKey, "topic_curation|archive_unused|") {
			foundDecay = true
		}
	}
	if !foundDecay {
		t.Fatalf("expected archive_unused curation feedback recorded, got %+v", fb)
	}
	sv, err := eng.ListSchedules(false)
	if err != nil {
		t.Fatalf("ListSchedules failed: %v", err)
	}
	var lc *BuiltinSchedule
	for i := range sv.Builtin {
		if sv.Builtin[i].ID == "builtin:topic_lifecycle" {
			lc = &sv.Builtin[i]
		}
	}
	if lc == nil || lc.LastRunAt == "" {
		t.Fatalf("expected builtin:topic_lifecycle with LastRunAt populated, got %+v", lc)
	}

	// Verify Scheduler -> Event Filter Stream integration via maybeEmitTopicLifecycleEvent.
	// Reset last run meta and invoke maybeEmitTopicLifecycleEvent.
	_ = eng.store.SetMeta(metaKeyTopicLifecycleLastRun, "")
	eng.maybeEmitTopicLifecycleEvent(t.Context(), eng.Config(), now.Add(time.Minute))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if v, _, _ := eng.store.GetMeta(metaKeyTopicLifecycleLastRun); v != "" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected periodic schedule.topic_lifecycle event to update %s", fmt.Sprint(metaKeyTopicLifecycleLastRun))
}

func TestTopicBoardHygieneErrorBackoffAndBudget(t *testing.T) {
	t.Parallel()
	var (
		failMode  atomic.Bool
		hits      atomic.Int32
		badBudget atomic.Int32
	)
	failMode.Store(true)

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"should_archive":{"type":"noul","noul":0.1}}}`))
			return
		}
		var req struct {
			MaxTokens int `json:"max_tokens"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "conservative board hygiene") {
			hits.Add(1)
			if req.MaxTokens != topicHygieneMaxTokens {
				badBudget.Store(int32(req.MaxTokens))
			}
			if failMode.Load() {
				_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"not valid json"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"merges\":[],\"archives\":[]}"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"- 🟢 Ok"}}]}`))
	}))
	defer mockLLM.Close()

	eng := openMockTopicsEngine(t, mockLLM.URL)
	for i := range defaultTopicBoardSoftCap + 2 {
		top, err := eng.store.CreateTopic(Topic{
			ChannelID:    "general",
			ContextEpoch: 1,
			Title:        fmt.Sprintf("Open Topic %d", i),
			Slug:         fmt.Sprintf("open-topic-%d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = eng.store.AppendMessage(Message{
			ChannelID: "general", ContextEpoch: 1, TopicID: top.ID, Role: "user", Content: "msg",
		})
	}

	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	// 1. Failing non-manual pass records metaKeyTopicHygieneLastError and uses topicHygieneMaxTokens (1024).
	eng.runTopicLifecyclePass(t.Context(), eng.Config(), t0, false)
	if hits.Load() != 1 {
		t.Fatalf("expected 1 hygiene call, got %d", hits.Load())
	}
	if bad := badBudget.Load(); bad != 0 {
		t.Fatalf("expected max_tokens=%d, got %d", topicHygieneMaxTokens, bad)
	}
	if errAt, _, _ := eng.store.GetMeta(metaKeyTopicHygieneLastError); errAt == "" {
		t.Fatalf("expected %s populated after hygiene failure", metaKeyTopicHygieneLastError)
	}
	if lastRun, _, _ := eng.store.GetMeta(metaKeyTopicHygieneLastRun); lastRun != "" {
		t.Fatalf("expected %s unset after hygiene failure, got %q", metaKeyTopicHygieneLastRun, lastRun)
	}

	// 2. Non-manual pass 2m later is skipped during 15m error backoff.
	eng.runTopicLifecyclePass(t.Context(), eng.Config(), t0.Add(2*time.Minute), false)
	if hits.Load() != 1 {
		t.Fatalf("expected hygiene skipped during 15m error backoff, got %d calls", hits.Load())
	}

	// 3. After backoff expires and LLM recovers, hygiene runs, sets LastRun, and clears LastError.
	failMode.Store(false)
	eng.runTopicLifecyclePass(t.Context(), eng.Config(), t0.Add(16*time.Minute), false)
	if hits.Load() != 2 {
		t.Fatalf("expected hygiene retry after 15m error backoff, got %d calls", hits.Load())
	}
	if errAt, _, _ := eng.store.GetMeta(metaKeyTopicHygieneLastError); errAt != "" {
		t.Fatalf("expected %s cleared after success, got %q", metaKeyTopicHygieneLastError, errAt)
	}
	if lastRun, _, _ := eng.store.GetMeta(metaKeyTopicHygieneLastRun); lastRun == "" {
		t.Fatalf("expected %s set after success", metaKeyTopicHygieneLastRun)
	}

	// 4. Manual trigger bypasses error backoff.
	_ = eng.store.SetMeta(metaKeyTopicHygieneLastError, t0.Add(16*time.Minute).Format(time.RFC3339))
	if _, err := eng.TriggerTopicLifecycleNow(t.Context()); err != nil {
		t.Fatalf("TriggerTopicLifecycleNow failed: %v", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected manual trigger to bypass error backoff, got %d calls", hits.Load())
	}
}
