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

	// Verify SchedulesView surfaces builtin:topic_lifecycle with LastRunAt.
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

func TestTopicLifecyclePeriodicGuardsAgainstPrematureAutoClose(t *testing.T) {
	t.Parallel()
	if DefaultTopicAutoArchiveMinutes != 60 {
		t.Fatalf("expected DefaultTopicAutoArchiveMinutes=60, got %d", DefaultTopicAutoArchiveMinutes)
	}

	var hygieneHits atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"should_archive":{"type":"noul","noul":0.95}}}`))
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
				var open []struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal([]byte(strings.TrimPrefix(user, "Open topics:\n")), &open)
				archives := make([]map[string]any, 0, len(open))
				for _, item := range open {
					archives = append(archives, map[string]any{"topic_id": item.ID, "reason": "aggressive cleanup"})
				}
				b, _ := json.Marshal(map[string]any{"merges": []any{}, "archives": archives})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": string(b)}}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "ok"}}},
			})
		}
	}))
	defer mockLLM.Close()

	deps := &opsReconcileDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			return []opsAgentSnapshot{
				{SessionID: "laptop:codex:live-1", Device: "laptop", Name: "live-1", State: "working"},
			}, nil
		},
	}
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = mockLLM.URL
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	fiveMinAgo := formatTimerUTC(now.Add(-5 * time.Minute))
	fortyFiveMinAgo := formatTimerUTC(now.Add(-45 * time.Minute))
	ninetyMinAgo := formatTimerUTC(now.Add(-90 * time.Minute))
	sixHoursAgo := formatTimerUTC(now.Add(-6 * time.Hour))
	twoHoursLater := formatTimerUTC(now.Add(2 * time.Hour))

	// Create 10 recent topics (> defaultTopicBoardSoftCap=8) that must not be touched by periodic Tier 2.
	var freshIDs []string
	for i := range 10 {
		top, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: fmt.Sprintf("Fresh Topic %d", i)})
		_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: top.ID, Role: "user", Content: "working on this", CreatedAt: fiveMinAgo})
		_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, fiveMinAgo, top.ID)
		freshIDs = append(freshIDs, top.ID)
	}

	// Idle 45m (< 60m default) -> must remain ongoing.
	idle45, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Idle 45m"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: idle45.ID, Role: "user", Content: "still thinking", CreatedAt: fortyFiveMinAgo})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, fortyFiveMinAgo, idle45.ID)

	// Deferred needs_user topic (6h old, deferred +2h) -> must survive Tier 1 decay and Tier 2 hygiene.
	deferredNeeds, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Deferred Needs User", NeedsUser: true, DeferredUntil: twoHoursLater})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: deferredNeeds.ID, Role: "assistant", Content: "waiting on you", CreatedAt: sixHoursAgo})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, sixHoursAgo, deferredNeeds.ID)

	// Idle 90m topic owning a live working session -> must survive Tier 1 & Tier 2.
	liveSessionTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Live Session Topic"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: liveSessionTop.ID, Role: "user", Content: "run agent", CreatedAt: ninetyMinAgo})
	if err := eng.AttachSessionToTopic("laptop:codex:live-1", liveSessionTop.ID, "test", false); err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, ninetyMinAgo, liveSessionTop.ID)

	// Empty topic created 15m ago with a deferred_until -> must survive orphan pruning.
	deferredOrphan, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Deferred Empty", DeferredUntil: twoHoursLater})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET created_at = ?, updated_at = ? WHERE id = ?`, fortyFiveMinAgo, fortyFiveMinAgo, deferredOrphan.ID)

	// Old topic receives a fresh message via AppendMessage -> updated_at bumps so Tier 1 leaves it ongoing.
	bumpedTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Bumped By AppendMessage"})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, ninetyMinAgo, bumpedTop.ID)
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: bumpedTop.ID, Role: "assistant", Content: "new progress"})

	report := eng.runTopicLifecyclePass(t.Context(), eng.Config(), now, false)
	if hygieneHits.Load() != 0 {
		t.Fatalf("expected periodic Tier 2 hygiene skipped when all topics are fresh/protected, got hits=%d report=%+v", hygieneHits.Load(), report)
	}
	for _, id := range append(freshIDs, idle45.ID, deferredNeeds.ID, liveSessionTop.ID, deferredOrphan.ID, bumpedTop.ID) {
		got, gErr := eng.store.GetTopic(id)
		if gErr != nil || got == nil || got.Status != TopicStatusOngoing {
			t.Fatalf("expected protected topic %s to remain ongoing, got=%+v err=%v", id, got, gErr)
		}
	}
}
