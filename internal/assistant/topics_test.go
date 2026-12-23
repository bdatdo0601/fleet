package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestTopicDollarSlugParsingAndSafety(t *testing.T) {
	t.Parallel()
	topics := []Topic{
		{ID: "top-1", Slug: "tls-fix", Title: "TLS Fix"},
		{ID: "top-2", Slug: "flight-search", Title: "Flight Search"},
	}

	// Currency, env vars, and code spans must never trigger topic routing or cross-references.
	p1 := parseTopicInput("Check $50 budget, $0.25 fee, $HOME path, `$tls-fix` and ```\n$flight-search\n```", topics, DefaultAliases())
	if p1.TargetTopic != nil || len(p1.ReferencedIDs) != 0 || p1.ForceNew {
		t.Fatalf("expected no topic triggers for currency/env/code, got %+v", p1)
	}

	// Leading $slug targets that topic and strips leading token.
	p2 := parseTopicInput("/sol $tls-fix try DNS-01 instead", topics, DefaultAliases())
	if p2.TargetTopic == nil || p2.TargetTopic.ID != "top-1" || p2.CleanedText != "/sol try DNS-01 instead" {
		t.Fatalf("unexpected leading $slug parse: %+v", p2)
	}

	// Mid-message $slug collects read-only references without setting TargetTopic.
	p3 := parseTopicInput("Compare $tls-fix with $flight-search for tomorrow", topics, DefaultAliases())
	if p3.TargetTopic != nil || len(p3.ReferencedIDs) != 2 || p3.ReferencedIDs[0] != "top-1" || p3.ReferencedIDs[1] != "top-2" {
		t.Fatalf("unexpected mid-message $slug refs: %+v", p3)
	}

	// /new <prompt> forces a new topic and strips /new.
	p4 := parseTopicInput("/new plan Japan itinerary", topics, DefaultAliases())
	if !p4.ForceNew || p4.CleanedText != "plan Japan itinerary" {
		t.Fatalf("unexpected /new parse: %+v", p4)
	}
}

func TestSmartContinueCrossRefsAndConcurrentChannelTopics(t *testing.T) {
	t.Parallel()
	if maxConcurrentWorkers != 8 || maxParallelToolCalls != 12 || maxConcurrentLocalCompute != 2 {
		t.Fatalf("unexpected concurrency defaults: workers=%d tools=%d local=%d",
			maxConcurrentWorkers, maxParallelToolCalls, maxConcurrentLocalCompute)
	}

	var mu sync.Mutex
	var chatPrompts []string
	barrierReady := make(chan struct{})
	barrierOnce := sync.Once{}
	topic1Entered := make(chan struct{}, 2)
	topic2Entered := make(chan struct{}, 2)
	releaseTopic1 := make(chan struct{})
	var releaseOnce sync.Once
	var activeCount atomic.Int32
	var maxObservedConcurrent atomic.Int32

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			var req struct {
				State map[string]any `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			msg, _ := req.State["user_message"].(string)
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(msg, "second turn on flight") {
				// Route explicitly to the flight topic ID from ongoing_topics.
				rawTopics, _ := req.State["ongoing_topics"].([]any)
				var flightID string
				for _, item := range rawTopics {
					m, _ := item.(map[string]any)
					if slug, _ := m["slug"].(string); strings.Contains(slug, "flight") {
						flightID, _ = m["id"].(string)
					}
				}
				_, _ = fmt.Fprintf(w, `{"answers":{"target_topic":{"type":"choice","choice":%q,"confidence":0.91},"needs_frontier":{"type":"noul","noul":0.10}}}`, flightID)
				return
			}
			_, _ = w.Write([]byte(`{"answers":{"target_topic":{"type":"choice","choice":"new_topic","confidence":0.92},"needs_frontier":{"type":"noul","noul":0.10}}}`))

		case "/chat/completions":
			var req struct {
				Messages []ChatMessage `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			lastUser := ""
			for _, v := range slices.Backward(req.Messages) {
				if v.Role == "user" {
					lastUser, _ = v.Content.(string)
					break
				}
			}
			mu.Lock()
			chatPrompts = append(chatPrompts, lastUser)
			mu.Unlock()

			cur := activeCount.Add(1)
			for {
				prev := maxObservedConcurrent.Load()
				if cur <= prev || maxObservedConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer activeCount.Add(-1)

			if strings.Contains(lastUser, "slow dns task") && !strings.Contains(lastUser, "TRANSCRIPT") {
				select {
				case topic1Entered <- struct{}{}:
				default:
				}
				<-releaseTopic1
			} else if strings.Contains(lastUser, "parallel flight lookup") && !strings.Contains(lastUser, "TRANSCRIPT") && !strings.Contains(lastUser, "[Cross-topic") {
				select {
				case topic2Entered <- struct{}{}:
				default:
				}
				barrierOnce.Do(func() { close(barrierReady) })
			}

			w.Header().Set("Content-Type", "text/event-stream")
			chunk, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{
					{"delta": map[string]any{"content": fmt.Sprintf("ok:%s", lastUser)}},
				},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()
	defer releaseOnce.Do(func() { close(releaseTopic1) })

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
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
	eng.Start(t.Context())

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	waitMsgs := func(want int) {
		t.Helper()
		dl := time.After(5 * time.Second)
		got := 0
		for got < want {
			select {
			case ev := <-sub:
				if ev.Type == "run.ended" {
					if m, _ := ev.Data.(map[string]any); m["status"] == "completed" {
						got++
					}
				}
			case <-dl:
				t.Fatalf("timed out waiting for %d run.ended(completed) events (got %d)", want, got)
			}
		}
	}

	// Start slow Topic 1 in #general, wait until it is inside mockLLM.
	m1, _, err := eng.EnqueueUserMessage("general", "slow dns task", "")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-topic1Entered:
	case <-time.After(3 * time.Second):
		t.Fatal("topic 1 did not enter LLM")
	}

	// Start Topic 2 in the SAME channel (#general) via /new while Topic 1 is still blocked -> must run concurrently!
	m2, _, err := eng.EnqueueUserMessage("general", "/new parallel flight lookup", "")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-barrierReady:
	case <-time.After(3 * time.Second):
		t.Fatal("topic 2 did not run concurrently with topic 1 in #general")
	}
	if maxObservedConcurrent.Load() < 2 {
		t.Fatalf("expected >= 2 concurrent topic workers in #general, got %d", maxObservedConcurrent.Load())
	}

	// Also queue an untagged Smart-Continue follow-up targeting Topic 1 while Topic 1 is busy -> must re-queue & wait until Topic 1 finishes!
	// First wait for Topic 2 to finish so we have clean count.
	waitMsgs(1)

	// Re-open Topic 1 vs release it: send explicit reply to m1 while Topic 1 is still blocked -> queued behind Topic 1!
	_, _, err = eng.EnqueueUserMessageWithTopic("general", "follow up on slow dns", UserMessageOptions{ReplyToID: m1.ID})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if runs := eng.ActiveRunsForChannel("general"); len(runs) != 1 || eng.store.CountQueuedInbox("general") != 1 {
		t.Fatalf("expected 1 active run and 1 queued turn on same topic, runs=%+v queued=%d", runs, eng.store.CountQueuedInbox("general"))
	}

	// Release Topic 1 -> Topic 1 + queued follow-up both complete in order!
	releaseOnce.Do(func() { close(releaseTopic1) })
	waitMsgs(2)

	// Test Smart-Continue routing onto Topic 2 ("second turn on flight") via pre-send ComposerAssist.
	assistRes, aErr := eng.ComposerAssist(t.Context(), ComposerAssistRequest{Channel: "general", Draft: "second turn on flight"})
	if aErr != nil {
		t.Fatal(aErr)
	}
	if assistRes.Topic == nil || assistRes.Topic.TopicID == "" {
		t.Fatalf("expected ComposerAssist to route second turn onto flight topic, got %+v", assistRes.Topic)
	}
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "second turn on flight", UserMessageOptions{TopicID: assistRes.Topic.TopicID}); err != nil {
		t.Fatal(err)
	}
	waitMsgs(1)

	// Verify flight topic has both turns & DNS topic has its turns.
	chObj, _ := eng.store.GetChannel("general")
	topics, _ := eng.store.ListTopics("general", chObj.ContextEpoch, true)
	var flightTopic Topic
	for _, top := range topics {
		if strings.Contains(top.Slug, "flight") {
			flightTopic = top
		}
	}
	if flightTopic.ID == "" {
		t.Fatalf("expected flight topic, got %+v", topics)
	}
	flightMsgs, _ := eng.store.ListMessagesByTopic("general", flightTopic.ID, 20)
	if len(flightMsgs) < 4 {
		t.Fatalf("expected >= 4 messages in flight topic after Smart-Continue, got %d (%+v)", len(flightMsgs), flightMsgs)
	}

	// Archive flight topic, then reference it mid-message via $slug AND reopen via leading $slug.
	archStatus := TopicStatusArchived
	if _, err := eng.UpdateChannelTopic(t.Context(), flightTopic.ID, TopicPatch{Status: &archStatus}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessage("general", fmt.Sprintf("Summarize $%s into my plan", flightTopic.Slug), ""); err != nil {
		t.Fatal(err)
	}
	waitMsgs(1)

	mu.Lock()
	lastPrompt := chatPrompts[len(chatPrompts)-1]
	mu.Unlock()
	if !strings.Contains(lastPrompt, "[Cross-topic context referenced via $slug]") || !strings.Contains(lastPrompt, flightTopic.Title) {
		t.Fatalf("expected cross-topic $slug context injected in prompt, got: %q", lastPrompt)
	}

	// Leading $slug never reopens archived flight topic; it creates an ongoing continuation topic.
	if _, _, err := eng.EnqueueUserMessage("general", fmt.Sprintf("$%s book cheapest option", flightTopic.Slug), ""); err != nil {
		t.Fatal(err)
	}
	waitMsgs(1)
	stillArchived, _ := eng.store.GetTopic(flightTopic.ID)
	if stillArchived == nil || stillArchived.Status != TopicStatusArchived {
		t.Fatalf("expected leading $slug to keep archived topic archived, got %+v", stillArchived)
	}
	ongoingNow, _ := eng.store.ListTopics("general", 1, false)
	var contTopic *Topic
	for i := range ongoingNow {
		if ongoingNow[i].ContinuedFromTopicID == flightTopic.ID {
			contTopic = &ongoingNow[i]
			break
		}
	}
	if contTopic == nil || contTopic.Status != TopicStatusOngoing {
		t.Fatalf("expected ongoing continuation topic from %s, got %+v", flightTopic.ID, ongoingNow)
	}
	_ = m2
}

func TestTopicAutoArchiveDecisionBackoffAndTopicScopedObserver(t *testing.T) {
	t.Parallel()
	var archiveDecision atomic.Value
	archiveDecision.Store(0.90)

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			p := archiveDecision.Load().(float64)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"answers":{"should_archive":{"type":"noul","noul":%v}}}`, p)
		case "/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": "- 🟢 Observed concluded topic A"}},
				},
			})
		}
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	deps := &fakeDeps{}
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

	oldISO := time.Now().UTC().Add(-90 * time.Minute).Format(time.RFC3339)

	// Topic A: idle 90m, unpinned, substantive messages -> should archive + enqueue extraction ONLY for Topic A.
	topA, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic A Done", Slug: "topic-a", UpdatedAt: oldISO})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topA.ID, Role: "user", Content: "What is 2+2? Please explain briefly."})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topA.ID, Role: "assistant", Content: "It is 4. Glad to help!"})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, topA.ID)
	_, _ = eng.store.UpsertFrontierGrant(FrontierGrant{
		ChannelID: "general", TopicID: topA.ID, ContextEpoch: 1, TopicSummary: "A",
		ExpiresAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	})

	// Topic B: pinned -> protected from auto-archive, must NOT enqueue extraction!
	topB, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic B Pinned", Slug: "topic-b", Pinned: true, UpdatedAt: oldISO})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topB.ID, Role: "user", Content: "Ongoing pinned work"})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, topB.ID)

	// Topic C: has pending approval -> protected!
	topC, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic C Approval", Slug: "topic-c", UpdatedAt: oldISO})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, topC.ID)
	_, _ = eng.store.CreateApproval(Approval{ChannelID: "general", TopicID: topC.ID, ToolName: "vault_write", Summary: "pending"})

	// Run pass synchronously -> archives Topic A, leaves Topic B & C ongoing.
	eng.runTopicLifecyclePass(t.Context(), eng.Config(), time.Now().UTC(), false)
	// Wait briefly for async topic extraction enqueue.
	var jobs []MemoryExtractionJob
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		jobs, _ = eng.store.ListMemoryExtractions("", 20)
		foundA := false
		for _, j := range jobs {
			if j.TopicID == topA.ID {
				foundA = true
				break
			}
		}
		if foundA {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	gotA, _ := eng.store.GetTopic(topA.ID)
	gotB, _ := eng.store.GetTopic(topB.ID)
	gotC, _ := eng.store.GetTopic(topC.ID)
	if gotA.Status != TopicStatusArchived || gotB.Status != TopicStatusOngoing || gotC.Status != TopicStatusOngoing {
		t.Fatalf("unexpected statuses: A=%s B=%s C=%s", gotA.Status, gotB.Status, gotC.Status)
	}
	// Grant for Topic A was revoked.
	if gGrant, _ := eng.store.GetActiveTopicFrontierGrant("general", topA.ID, 1, time.Now().UTC()); gGrant != nil {
		t.Fatalf("expected Topic A frontier grant revoked on auto-archive, got %+v", gGrant)
	}
	// Only Topic A enqueued an extraction job; pinned Topic B did not.
	var hasA, hasB bool
	for _, j := range jobs {
		if j.TopicID == topA.ID {
			hasA = true
		}
		if j.TopicID == topB.ID {
			hasB = true
		}
	}
	if !hasA || hasB {
		t.Fatalf("expected topic-scoped extraction isolation (hasA=%v, hasB=%v, jobs=%+v)", hasA, hasB, jobs)
	}

	// Topic D: Decisions says keep open (0.20) -> stays ongoing with archive_check_count=1 and next_archive_check_at set.
	archiveDecision.Store(0.20)
	topD, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic D Active", Slug: "topic-d", UpdatedAt: oldISO})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, topD.ID)
	eng.runTopicLifecyclePass(t.Context(), eng.Config(), time.Now().UTC(), false)
	gotD, _ := eng.store.GetTopic(topD.ID)
	if gotD.Status != TopicStatusOngoing || gotD.ArchiveCheckCount != 1 || gotD.NextArchiveCheckAt == "" {
		t.Fatalf("expected Topic D kept open with backoff, got %+v", gotD)
	}
}

func TestCompoundAskAutoSplitParallelAndIsolated(t *testing.T) {
	t.Parallel()
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"target_topic":{"type":"choice","choice":"new_topic","confidence":0.90},"is_compound_multi_topic":{"type":"noul","noul":0.91},"needs_frontier":{"type":"noul","noul":0.10}}}`))
		case "/chat/completions":
			var req struct {
				Stream   bool          `json:"stream"`
				Messages []ChatMessage `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "text/event-stream")
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{
						"message": map[string]any{
							"content": `{"parts":[{"topic_id":"new_topic","title":"Tokyo Flights","text":"Check Tokyo flights for June"},{"topic_id":"new_topic","title":"Renew TLS Cert","text":"Renew the home TLS certificate"}]}`,
						},
					}},
				})
				return
			}
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"split-reply\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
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
	eng.Start(t.Context())

	_, _ = eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Existing Warm Topic", Slug: "warm-topic"})
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	promptText := "Check Tokyo flights for June and also renew the home TLS certificate"
	assistRes, err := eng.ComposerAssist(t.Context(), ComposerAssistRequest{Channel: "general", Draft: promptText})
	if err != nil {
		t.Fatal(err)
	}
	if assistRes.Topic == nil || !assistRes.Topic.IsCompoundSplit {
		t.Fatalf("expected pre-send ComposerAssist to detect compound split, got %+v", assistRes.Topic)
	}
	parentMsg, _, err := eng.EnqueueUserMessageWithTopic("general", promptText, UserMessageOptions{SplitCompound: true})
	if err != nil {
		t.Fatal(err)
	}

	dl := time.After(5 * time.Second)
	doneCount := 0
	for doneCount < 2 {
		select {
		case ev := <-sub:
			if ev.Type == "run.ended" {
				if m, _ := ev.Data.(map[string]any); m["status"] == "completed" {
					doneCount++
				}
			}
		case <-dl:
			t.Fatalf("timed out waiting for 2 split run.ended(completed) replies, got %d", doneCount)
		}
	}

	updatedParent, _ := eng.store.GetMessageByID(parentMsg.ID)
	hasSplitWidget := false
	for _, w := range updatedParent.Widgets {
		if w.Kind == "topic_split" {
			hasSplitWidget = true
		}
	}
	if !hasSplitWidget || updatedParent.TopicID != "" {
		t.Fatalf("expected topic_split widget and empty topic_id on parent msg %d, got topic_id=%q widgets=%+v", parentMsg.ID, updatedParent.TopicID, updatedParent.Widgets)
	}

	// Unified All view hides internal `source=split` rows (1 parent + 2 replies = 3), while each split topic sees its isolated turn + reply.
	allMsgs, _ := eng.store.ListMessagesByTopic("general", "", 20)
	for _, m := range allMsgs {
		if m.Source == "split" {
			t.Fatalf("expected source=split hidden from unified view, found %+v", m)
		}
	}
	topics, _ := eng.store.ListTopics("general", 1, false)
	if len(topics) < 3 {
		t.Fatalf("expected 2 newly split topics created, got %+v", topics)
	}
	for _, top := range topics {
		if strings.Contains(top.Slug, "warm") {
			continue
		}
		tMsgs, _ := eng.store.ListMessagesByTopic("general", top.ID, 10)
		if len(tMsgs) != 2 || tMsgs[0].Source != "split" || tMsgs[1].Role != "assistant" {
			t.Fatalf("expected exactly 2 isolated messages in split topic %s, got %+v", top.Slug, tMsgs)
		}
		if strings.Contains(top.Slug, "flight") && strings.Contains(tMsgs[0].Content, "TLS") {
			t.Fatalf("expected flight topic isolated from TLS prompt, got %q", tMsgs[0].Content)
		}
		if strings.Contains(top.Slug, "tls") && strings.Contains(tMsgs[0].Content, "Tokyo") {
			t.Fatalf("expected TLS topic isolated from Tokyo prompt, got %q", tMsgs[0].Content)
		}
	}
}

func TestTopicModelPersistenceMergeAndTurnRouting(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. CreateTopic, UpdateTopic, GetTopic, ListTopics preserve Model and clear back to "".
	topA, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Model A",
		Model:        "google/gemini-4-neon",
	})
	if err != nil {
		t.Fatal(err)
	}
	if topA.Model != "google/gemini-4-neon" {
		t.Fatalf("expected created topic model google/gemini-4-neon, got %q", topA.Model)
	}
	gotA, err := eng.store.GetTopic(topA.ID)
	if err != nil || gotA.Model != "google/gemini-4-neon" {
		t.Fatalf("GetTopic expected model google/gemini-4-neon, got %+v err=%v", gotA, err)
	}
	list, err := eng.store.ListTopics("general", 1, true)
	if err != nil || len(list) != 1 || list[0].Model != "google/gemini-4-neon" {
		t.Fatalf("ListTopics expected model google/gemini-4-neon, got %+v err=%v", list, err)
	}

	autoModel := "auto"
	updA, err := eng.store.UpdateTopic(topA.ID, TopicPatch{Model: &autoModel})
	if err != nil || updA.Model != "auto" {
		t.Fatalf("UpdateTopic to auto failed: %+v err=%v", updA, err)
	}
	clearModel := ""
	updA, err = eng.store.UpdateTopic(topA.ID, TopicPatch{Model: &clearModel})
	if err != nil || updA.Model != "" {
		t.Fatalf("UpdateTopic clear failed: %+v err=%v", updA, err)
	}

	// 2. MergeTopics preserves dst.Model, or inherits src.Model when dst.Model == "".
	srcWithModel, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Src", Model: "anthropic/claude-opus-5.5"})
	dstEmpty, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Dst Empty"})
	mergedEmptyDst, err := eng.store.MergeTopics(srcWithModel.ID, dstEmpty.ID)
	if err != nil || mergedEmptyDst.Model != "anthropic/claude-opus-5.5" {
		t.Fatalf("expected dst to inherit src model on merge, got %+v err=%v", mergedEmptyDst, err)
	}

	srcOther, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Src Other", Model: "openai/gpt-6.2-sol"})
	dstKeep, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Dst Keep", Model: "google/gemini-4-neon"})
	mergedKeep, err := eng.store.MergeTopics(srcOther.ID, dstKeep.ID)
	if err != nil || mergedKeep.Model != "google/gemini-4-neon" {
		t.Fatalf("expected dst to keep its own model on merge, got %+v err=%v", mergedKeep, err)
	}

	// 3. resolveTurnRoute uses Topic.Model for chat/approval, overrides Channel.Model, yields to /directive and explicit override, and ignores timer.
	ch := Channel{ID: "general", ContextEpoch: 1, Model: "anthropic/claude-haiku-5.5"}
	if r := eng.resolveTurnRoute(t.Context(), cfg, ch, "chat", "continue debugging", "", nil, nil, turnOptions{TopicID: mergedKeep.ID}); r.Model != "google/gemini-4-neon" {
		t.Fatalf("expected chat route to use Topic.Model over Channel.Model, got %q", r.Model)
	}
	if r := eng.resolveTurnRoute(t.Context(), cfg, ch, "approval", "approved", "", nil, nil, turnOptions{TopicID: mergedKeep.ID}); r.Model != "google/gemini-4-neon" {
		t.Fatalf("expected approval route to use Topic.Model, got %q", r.Model)
	}
	if r := eng.resolveTurnRoute(t.Context(), cfg, ch, "chat", "override once", "openai/gpt-6.2-astra", nil, nil, turnOptions{TopicID: mergedKeep.ID}); r.Model != "openai/gpt-6.2-astra" {
		t.Fatalf("expected explicit override to beat Topic.Model, got %q", r.Model)
	}
	if r := eng.resolveTurnRoute(t.Context(), cfg, ch, "chat", "/haiku quick question", "", nil, nil, turnOptions{TopicID: mergedKeep.ID}); r.Model != "anthropic/claude-haiku-5.5" {
		t.Fatalf("expected slash directive to beat Topic.Model, got %q", r.Model)
	}
	if r := eng.resolveTurnRoute(t.Context(), cfg, ch, "timer", "check build", "", nil, nil, turnOptions{TopicID: mergedKeep.ID}); r.Model != "anthropic/claude-haiku-5.5" {
		t.Fatalf("expected timer route NOT to use interactive Topic.Model, got %q", r.Model)
	}

	// 4. Auto-created topic via ForceNewTopic inherits opts.ModelOverride.
	msg, ev, err := eng.EnqueueUserMessageWithTopic("general", "Investigate DNS failure", UserMessageOptions{
		ModelOverride: "anthropic/claude-sonnet-5.5",
		ForceNewTopic: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if msg.TopicID == "" || ev.TopicID == "" {
		t.Fatalf("expected ForceNewTopic to assign topic ID, got msg=%+v ev=%+v", msg, ev)
	}
	autoCreated, err := eng.store.GetTopic(msg.TopicID)
	if err != nil || autoCreated.Model != "anthropic/claude-sonnet-5.5" {
		t.Fatalf("expected auto-created topic to inherit ModelOverride, got %+v err=%v", autoCreated, err)
	}
}

func parseTopicInput(text string, topics []Topic, aliases map[string]string) parsedTopicInput {
	return parseTopicInputWithAliases(text, topics, nil, aliases)
}

func TestListAllTopicsAcrossChannels(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	if _, err := eng.store.UpsertChannel("work", "Work", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.UpsertChannel("events", "Events", "", ""); err != nil {
		t.Fatal(err)
	}

	// Pre-reset general topic in epoch 1 should be excluded after ResetChannel bumps epoch to 2.
	oldEpochTop, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Old Epoch Topic"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ResetChannel("general", true); err != nil {
		t.Fatal(err)
	}
	genCh, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}

	genOpen, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: genCh.ContextEpoch,
		Title:        "General Open",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	genDone, err := eng.store.CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: genCh.ContextEpoch,
		Title:        "General Done",
		Status:       TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	workNeeds, err := eng.store.CreateTopic(Topic{
		ChannelID:    "work",
		ContextEpoch: 1,
		Title:        "Work Action Needed",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	workPinned, err := eng.store.CreateTopic(Topic{
		ChannelID:    "work",
		ContextEpoch: 1,
		Title:        "Work Pinned",
		Status:       TopicStatusOngoing,
		Pinned:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	eventsTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    "events",
		ContextEpoch: 1,
		Title:        "Events Ignored",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	ongoing, err := eng.ListAllTopics(false)
	if err != nil {
		t.Fatalf("ListAllTopics(false) failed: %v", err)
	}
	if len(ongoing) != 3 {
		t.Fatalf("expected 3 ongoing topics across general+work, got %d (%+v)", len(ongoing), ongoing)
	}
	if ongoing[0].ID != workNeeds.ID || ongoing[1].ID != workPinned.ID || ongoing[2].ID != genOpen.ID {
		t.Fatalf("unexpected ordering in ListAllTopics(false): [%s, %s, %s]", ongoing[0].ID, ongoing[1].ID, ongoing[2].ID)
	}

	allWithArchived, err := eng.ListAllTopics(true)
	if err != nil {
		t.Fatalf("ListAllTopics(true) failed: %v", err)
	}
	seen := make(map[string]bool, len(allWithArchived))
	for _, tv := range allWithArchived {
		seen[tv.ID] = true
	}
	if !seen[genDone.ID] {
		t.Fatalf("expected archived/done topic %s in ListAllTopics(true)", genDone.ID)
	}
	if seen[oldEpochTop.ID] {
		t.Fatalf("expected pre-reset epoch topic %s excluded from ListAllTopics", oldEpochTop.ID)
	}
	if seen[eventsTop.ID] {
		t.Fatalf("expected #events topic %s excluded from ListAllTopics", eventsTop.ID)
	}
}

func TestCrossChannelMergeBatchMove(t *testing.T) {
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	_, _ = eng.store.UpsertChannel("work", "#work", "Work", "")
	srcGen, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "General Alert", Slug: "gen-alert"})
	if err != nil {
		t.Fatal(err)
	}
	srcWork, err := eng.store.CreateTopic(Topic{ChannelID: "work", ContextEpoch: 1, Title: "Work Alert", Slug: "work-alert"})
	if err != nil {
		t.Fatal(err)
	}
	dstWork, err := eng.store.CreateTopic(Topic{ChannelID: "work", ContextEpoch: 1, Title: "Incident Hub", Slug: "incident-hub"})
	if err != nil {
		t.Fatal(err)
	}

	mGen, _ := eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: srcGen.ID, Role: "user", Content: "CI broken on general"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "work", ContextEpoch: 1, TopicID: srcWork.ID, Role: "user", Content: "CI broken on work"})
	ev1, _, _ := eng.store.EnqueueInboxTopic("general", srcGen.ID, "chat", "dedupe-run-1", map[string]any{"content": "x"}, "")
	run1, _, err := eng.store.CreateOrResumeRun(ev1.ID, "general", srcGen.ID, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = eng.store.FinishRun(run1.ID, RunStatusCompleted)

	if _, err := eng.UpsertTimer(Timer{
		ID: "tmr-src-gen", ChannelID: "general", TopicID: srcGen.ID,
		Name: "Check CI", Prompt: "Check CI", ScheduleKind: "interval", IntervalSeconds: 300, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.UpsertAuthGrant(AuthGrant{
		ChannelID: "general", TopicID: srcGen.ID, Domain: "vault", ContextEpoch: 1, Mode: AuthGrantModeTopic,
	})
	_, _ = eng.store.db.Exec(
		`INSERT INTO assistant_sandbox_files(channel_id, rel_path, topic_id, source, file_id, label, updated_at) VALUES ('general', 'shared.txt', ?, 'upload', 'f1', 'shared', ?)`,
		srcGen.ID, registry.NowISO(),
	)
	_, _ = eng.store.db.Exec(
		`INSERT INTO assistant_sandbox_files(channel_id, rel_path, topic_id, source, file_id, label, updated_at) VALUES ('work', 'shared.txt', ?, 'upload', 'f2', 'existing', ?)`,
		dstWork.ID, registry.NowISO(),
	)

	merged, mergedSources, err := eng.MergeTopicsBatch(t.Context(), []string{srcGen.ID, srcWork.ID}, dstWork.ID, "All Alerts Unified")
	if err != nil {
		t.Fatalf("MergeTopicsBatch failed: %v", err)
	}
	if len(mergedSources) != 2 || merged.ChannelID != "work" || merged.Title != "All Alerts Unified" {
		t.Fatalf("unexpected merged topic: %+v sources=%d", merged, len(mergedSources))
	}

	gotMsg, _ := eng.store.GetMessageByID(mGen.ID)
	if gotMsg.TopicID != dstWork.ID || gotMsg.ChannelID != "work" {
		t.Fatalf("expected cross-channel message moved to work/%s, got %+v", dstWork.ID, gotMsg)
	}
	var runCh, runTop string
	if qErr := eng.store.db.QueryRow(`SELECT channel_id, topic_id FROM assistant_runs WHERE id = ?`, run1.ID).Scan(&runCh, &runTop); qErr != nil || runTop != dstWork.ID || runCh != "work" {
		t.Fatalf("expected run moved to work/%s, got %s/%s err=%v", dstWork.ID, runCh, runTop, qErr)
	}
	if activeAuth, _, _ := eng.store.GetActiveAuthGrant("work", dstWork.ID, "vault", 1, time.Now().UTC()); activeAuth != nil {
		t.Fatalf("expected source auth grant NOT widened onto target topic, got %+v", activeAuth)
	}
	if resolved, rErr := eng.store.FindTopicByRefAnyChannel("$gen-alert"); rErr != nil || resolved.ID != dstWork.ID {
		t.Fatalf("expected alias $gen-alert to resolve to %s, got %+v err=%v", dstWork.ID, resolved, rErr)
	}

	// Verify merge receipt widget message appended.
	dstMsgs, _ := eng.store.ListMessagesByTopic("work", dstWork.ID, 20)
	hasReceipt := false
	for _, m := range dstMsgs {
		if m.Source == "topic_merge" && len(m.Widgets) > 0 && m.Widgets[0].Kind == "topic_merge" {
			hasReceipt = true
		}
	}
	if !hasReceipt {
		t.Fatalf("expected topic_merge receipt message in dst topic, got %+v", dstMsgs)
	}

	// Move topic across channels to #general.
	moved, err := eng.MoveTopicToChannel(t.Context(), dstWork.ID, "general")
	if err != nil {
		t.Fatalf("MoveTopicToChannel failed: %v", err)
	}
	if moved.ChannelID != "general" {
		t.Fatalf("expected moved channel=general, got %+v", moved)
	}

	// Closing topic works cleanly across moved topic.
	done := TopicStatusDone
	if _, err := eng.UpdateChannelTopic(t.Context(), dstWork.ID, TopicPatch{Status: &done}); err != nil {
		t.Fatalf("UpdateChannelTopic(done) failed: %v", err)
	}
}
