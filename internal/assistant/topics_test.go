package assistant

import (
	"context"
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
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestTopicsSchemaMigrationFromLegacyV2(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "legacy-v2.db")
	db, err := registry.OpenSQLite(dbPath, `
		CREATE TABLE assistant_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO assistant_meta(key, value) VALUES ('schema_version', '2');
		CREATE TABLE assistant_channels (
			id TEXT PRIMARY KEY, title TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '', context_epoch INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE assistant_messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT, channel_id TEXT NOT NULL, context_epoch INTEGER NOT NULL DEFAULT 1,
			role TEXT NOT NULL, content TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '',
			prompt_tokens INTEGER NOT NULL DEFAULT 0, cached_tokens INTEGER NOT NULL DEFAULT 0,
			completion_tokens INTEGER NOT NULL DEFAULT 0, cost_usd REAL NOT NULL DEFAULT 0,
			tool_calls_json TEXT NOT NULL DEFAULT '', tool_call_id TEXT NOT NULL DEFAULT '',
			widgets_json TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT '',
			external_id TEXT NOT NULL DEFAULT '', observed INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL
		);
		CREATE TABLE assistant_inbox (
			id INTEGER PRIMARY KEY AUTOINCREMENT, channel_id TEXT NOT NULL, source TEXT NOT NULL,
			dedupe_key TEXT NOT NULL UNIQUE, payload_json TEXT NOT NULL DEFAULT '{}',
			model_override TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'queued',
			error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE assistant_approvals (
			id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, message_id INTEGER NOT NULL DEFAULT 0,
			tool_name TEXT NOT NULL, server_name TEXT NOT NULL DEFAULT '', args_json TEXT NOT NULL DEFAULT '{}',
			summary TEXT NOT NULL DEFAULT '', risk_level TEXT NOT NULL DEFAULT 'write',
			status TEXT NOT NULL DEFAULT 'pending', decision_note TEXT NOT NULL DEFAULT '',
			result_json TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, decided_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE assistant_frontier_grants (
			channel_id TEXT PRIMARY KEY, context_epoch INTEGER NOT NULL, topic_summary TEXT NOT NULL DEFAULT '',
			turns_used INTEGER NOT NULL DEFAULT 0, max_turns INTEGER NOT NULL DEFAULT 5,
			cost_usd REAL NOT NULL DEFAULT 0, max_cost_usd REAL NOT NULL DEFAULT 0.25,
			expires_at TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
	`, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := registry.NowISO()
	if _, err := db.Exec(`INSERT INTO assistant_messages(channel_id, context_epoch, role, content, created_at) VALUES ('general', 1, 'user', 'legacy message', ?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO assistant_frontier_grants(channel_id, context_epoch, topic_summary, expires_at, created_at, updated_at) VALUES ('general', 1, 'legacy grant', ?, ?, ?)`, time.Now().UTC().Add(time.Hour).Format(time.RFC3339), now, now); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore migration failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	msgs, err := st.ListMessages("general", 20)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "legacy message" {
		t.Fatalf("expected legacy v2 message preserved, got %+v (err=%v)", msgs, err)
	}
	grant, err := st.GetActiveTopicFrontierGrant("general", "top-any", 1, time.Now().UTC())
	if err != nil || grant == nil || grant.TopicSummary != "legacy grant" {
		t.Fatalf("expected migrated channel-level grant preserved, got %+v (err=%v)", grant, err)
	}
	top, err := st.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "TLS Cert Renewal"})
	if err != nil || top.Slug != "tls-cert-renewal" {
		t.Fatalf("expected created topic with slug tls-cert-renewal, got %+v (err=%v)", top, err)
	}
}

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

	// Test Smart-Continue routing onto Topic 2 ("second turn on flight").
	if _, _, err := eng.EnqueueUserMessage("general", "second turn on flight", ""); err != nil {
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

	// Leading $slug reopens archived flight topic.
	if _, _, err := eng.EnqueueUserMessage("general", fmt.Sprintf("$%s book cheapest option", flightTopic.Slug), ""); err != nil {
		t.Fatal(err)
	}
	waitMsgs(1)
	reopened, _ := eng.store.GetTopic(flightTopic.ID)
	if reopened == nil || reopened.Status != TopicStatusOngoing {
		t.Fatalf("expected leading $slug to reopen archived topic, got %+v", reopened)
	}
	_ = m2
}

func TestLocalComputeSemaphoreCapsConcurrencyAtTwo(t *testing.T) {
	t.Parallel()
	var cur atomic.Int32
	var maxSeen atomic.Int32
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := cur.Add(1)
		for {
			prev := maxSeen.Load()
			if n <= prev || maxSeen.CompareAndSwap(prev, n) {
				break
			}
		}
		time.Sleep(60 * time.Millisecond)
		cur.Add(-1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"local-ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer localSrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.LocalLLM.Enabled = true
	cfg.LocalLLM.BaseURL = localSrv.URL
	cfg.LocalLLM.Model = "qwen3:8b"

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			_, err := eng.llm.StreamChat(t.Context(), cfg, "local/default", []ChatMessage{{Role: "user", Content: "hi"}}, nil, nil)
			if err != nil {
				t.Errorf("StreamChat local failed: %v", err)
			}
		})
	}
	wg.Wait()
	if maxSeen.Load() > 2 {
		t.Fatalf("expected local compute semaphore cap <= 2, observed %d", maxSeen.Load())
	}
	if maxSeen.Load() < 2 {
		t.Fatalf("expected at least 2 concurrent local calls allowed, observed %d", maxSeen.Load())
	}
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

	// Topic A: idle 90m, unpinned, substantive messages -> should archive + observe ONLY Topic A messages.
	topA, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic A Done", Slug: "topic-a", UpdatedAt: oldISO})
	mA1, _ := eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topA.ID, Role: "user", Content: "What is 2+2? Please explain briefly."})
	mA2, _ := eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topA.ID, Role: "assistant", Content: "It is 4. Glad to help!"})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, topA.ID)
	_, _ = eng.store.UpsertFrontierGrant(FrontierGrant{
		ChannelID: "general", TopicID: topA.ID, ContextEpoch: 1, TopicSummary: "A",
		ExpiresAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	})

	// Topic B: pinned -> protected from auto-archive, its unobserved messages MUST remain observed=0!
	topB, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic B Pinned", Slug: "topic-b", Pinned: true, UpdatedAt: oldISO})
	mB1, _ := eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topB.ID, Role: "user", Content: "Ongoing pinned work"})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, topB.ID)

	// Topic C: has pending approval -> protected!
	topC, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic C Approval", Slug: "topic-c", UpdatedAt: oldISO})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, topC.ID)
	_, _ = eng.store.CreateApproval(Approval{ChannelID: "general", TopicID: topC.ID, ToolName: "vault_write", Summary: "pending"})

	// Run pass synchronously -> archives Topic A, leaves Topic B & C ongoing.
	eng.runTopicLifecyclePass(t.Context(), eng.Config(), time.Now().UTC(), false)
	// Wait briefly for async topic observer flush.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gA, _ := eng.store.GetMessageByID(mA1.ID)
		if gA != nil && gA.Observed {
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
	// Only Topic A messages marked observed=1; Topic B remains observed=0!
	gA2, _ := eng.store.GetMessageByID(mA2.ID)
	gB1, _ := eng.store.GetMessageByID(mB1.ID)
	if !gA2.Observed || gB1.Observed {
		t.Fatalf("expected topic-scoped observer isolation (A2.Observed=%v, B1.Observed=%v)", gA2.Observed, gB1.Observed)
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

func TestDiscordTopicCommandsAndMessageReferenceReply(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	var posted []string
	var discMu sync.Mutex
	discSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		discMu.Lock()
		if c, ok := body["content"].(string); ok {
			posted = append(posted, c)
		}
		discMu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprintf("disc-bot-%d", len(posted))})
	}))
	defer discSrv.Close()

	eng.discordMu.Lock()
	eng.discordAPIBase = discSrv.URL
	eng.discordBotUserID = "bot-1"
	eng.discordMu.Unlock()

	top1, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "DNS Fix", Slug: "dns-fix"})
	_, _ = eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: 1, TopicID: top1.ID,
		Role: "user", Content: "check dns", Source: "discord", ExternalID: "disc-msg-100",
	})

	dCfg := DiscordConfig{
		Enabled:          true,
		AuthorizedUserID: "user-1",
		Channels:         map[string]string{"general": "disc-ch-1"},
	}

	// 1. /topics command posts active topics list.
	eng.handleDiscordMessageCreate(t.Context(), "tok", dCfg, discordMessage{
		ID: "disc-cmd-1", ChannelID: "disc-ch-1", Content: "/topics", Author: discordUser{ID: "user-1"},
	})
	discMu.Lock()
	if len(posted) == 0 || !strings.Contains(posted[len(posted)-1], "$dns-fix") {
		discMu.Unlock()
		t.Fatalf("expected /topics output containing $dns-fix, got %v", posted)
	}
	discMu.Unlock()

	// 2. Native Discord reply (message_reference) inherits top1.ID and reply_to_id.
	eng.handleDiscordMessageCreate(t.Context(), "tok", dCfg, discordMessage{
		ID:        "disc-reply-1",
		ChannelID: "disc-ch-1",
		Content:   "try restarting edge",
		Author:    discordUser{ID: "user-1"},
		MessageReference: &struct {
			MessageID string `json:"message_id"`
		}{MessageID: "disc-msg-100"},
	})
	msgs, _ := eng.store.ListMessagesByTopic("general", top1.ID, 10)
	if len(msgs) != 2 || msgs[1].ReplyToID != msgs[0].ID {
		t.Fatalf("expected Discord reply linked to parent message and topic, got %+v", msgs)
	}

	// 3. /done $dns-fix closes the topic.
	eng.handleDiscordMessageCreate(t.Context(), "tok", dCfg, discordMessage{
		ID: "disc-cmd-2", ChannelID: "disc-ch-1", Content: "/done $dns-fix", Author: discordUser{ID: "user-1"},
	})
	gotTop, _ := eng.store.GetTopic(top1.ID)
	if gotTop == nil || gotTop.Status != TopicStatusDone {
		t.Fatalf("expected /done $dns-fix to mark topic done, got %+v", gotTop)
	}

	// 4. Bot mirror records multiple external chunk IDs -> native reply to chunk 2 links to that assistant message & topic!
	mirrorTrue := true
	mirrorCfg := eng.Config()
	mirrorCfg.Discord = dCfg
	mirrorCfg.Discord.BotTokenOPRef = "op://Fleet-Agent/DiscordBot/token"
	mirrorCfg.Discord.MirrorWebTurns = &mirrorTrue
	eng.opReader = func(_ context.Context, _ string) (string, error) { return "tok", nil }
	top2, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Hotel Booking", Slug: "hotel-booking"})
	botMsg, _ := eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: 1, TopicID: top2.ID, Role: "assistant", Content: strings.Repeat("Hotel option details. ", 120),
	})
	discMu.Lock()
	posted = nil
	discMu.Unlock()
	eng.mirrorTurnToDiscord(t.Context(), mirrorCfg, Channel{ID: "general"}, turnOptions{
		TopicID:       top2.ID,
		TriggerSource: "web",
	}, botMsg.ID, botMsg.Content, nil)

	eng.handleDiscordMessageCreate(t.Context(), "tok", dCfg, discordMessage{
		ID:        "disc-reply-bot-chunk",
		ChannelID: "disc-ch-1",
		Content:   "book the second one",
		Author:    discordUser{ID: "user-1"},
		MessageReference: &struct {
			MessageID string `json:"message_id"`
		}{MessageID: "disc-bot-2"},
	})
	top2Msgs, _ := eng.store.ListMessagesByTopic("general", top2.ID, 10)
	if len(top2Msgs) != 2 || top2Msgs[1].ReplyToID != botMsg.ID {
		t.Fatalf("expected reply to mirrored Discord bot chunk 2 to inherit top2 (%s) and reply_to_id=%d, got %+v", top2.ID, botMsg.ID, top2Msgs)
	}

	// 5. /merge $src $dst merges two Discord-visible topics.
	if err := eng.store.TouchTopic(top1.ID, "", true); err != nil {
		t.Fatal(err)
	}
	eng.handleDiscordMessageCreate(t.Context(), "tok", dCfg, discordMessage{
		ID: "disc-cmd-3", ChannelID: "disc-ch-1", Content: "/merge $hotel-booking $dns-fix", Author: discordUser{ID: "user-1"},
	})
	if gone, _ := eng.store.GetTopic(top2.ID); gone != nil {
		t.Fatalf("expected merged source topic %s removed, got %+v", top2.ID, gone)
	}
	if _, err := eng.store.GetTopic(top1.ID); err != nil {
		t.Fatalf("expected target topic %s preserved: %v", top1.ID, err)
	}
}

func TestClassifyTurnRichContextSmartContinueBiasAndAutoRefs(t *testing.T) {
	t.Parallel()
	var sawState atomic.Value
	var mode atomic.Value
	mode.Store("weak_new")

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/alpha/decisions" {
			return
		}
		var req struct {
			State map[string]any `json:"state"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sawState.Store(req.State)
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load().(string) {
		case "weak_new":
			// Low-confidence new_topic on a short reply when assistant asked a question -> Smart-Continue bias keeps most recent topic!
			_, _ = w.Write([]byte(`{"answers":{"target_topic":{"type":"choice","choice":"new_topic","confidence":0.52}}}`))
		case "auto_refs":
			rawTopics, _ := req.State["ongoing_topics"].([]any)
			var firstID, secondID string
			if len(rawTopics) >= 2 {
				firstID, _ = rawTopics[0].(map[string]any)["id"].(string)
				secondID, _ = rawTopics[1].(map[string]any)["id"].(string)
			}
			_, _ = fmt.Fprintf(w,
				`{"answers":{"target_topic":{"type":"choice","choice":%q,"confidence":0.64,"probabilities":{%q:0.64,%q:0.28,"new_topic":0.08}}}}`,
				firstID, firstID, secondID,
			)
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

	topOld, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Flight Dates", Slug: "flight-dates"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topOld.ID, Role: "assistant", Content: "Outbound May 10, return May 20."})
	time.Sleep(15 * time.Millisecond)

	topRecent, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Tokyo Airbnb", Slug: "tokyo-airbnb"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topRecent.ID, Role: "user", Content: "Find hotels in Shibuya"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topRecent.ID, Role: "assistant", Content: "Should I pick option A or option B?"})

	ch, _ := eng.store.GetChannel("general")
	ongoing, _ := eng.store.ListTopics("general", 1, false)

	res1 := eng.classifyTurnWithTopicsAndBriefings(t.Context(), eng.Config(), *ch, "option B please", ongoing, nil, false, false)
	if res1.TopicID != topRecent.ID {
		t.Fatalf("expected weak new_topic on short answer to stay on %s, got %q", topRecent.ID, res1.TopicID)
	}
	stMap, _ := sawState.Load().(map[string]any)
	rawOngoing, _ := stMap["ongoing_topics"].([]any)
	if len(rawOngoing) != 2 {
		t.Fatalf("expected 2 ongoing topics in classifier state, got %+v", rawOngoing)
	}
	firstState, _ := rawOngoing[0].(map[string]any)
	if asked, _ := firstState["assistant_asked_question"].(bool); !asked {
		t.Fatalf("expected assistant_asked_question=true in classifier state, got %+v", firstState)
	}
	recentTurns, _ := firstState["recent_turns"].([]any)
	if len(recentTurns) < 2 {
		t.Fatalf("expected user+assistant recent_turns passed to classifier, got %+v", recentTurns)
	}

	mode.Store("auto_refs")
	res2 := eng.classifyTurnWithTopicsAndBriefings(t.Context(), eng.Config(), *ch, "check stays for those travel dates", ongoing, nil, false, false)
	if res2.TopicID != topRecent.ID || len(res2.ReferencedTopicIDs) != 1 || res2.ReferencedTopicIDs[0] != topOld.ID {
		t.Fatalf("expected primary=%s with auto secondary ref=%s, got %+v", topRecent.ID, topOld.ID, res2)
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

	parentMsg, _, err := eng.EnqueueUserMessage("general", "Check Tokyo flights for June and also renew the home TLS certificate", "")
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

func TestMergeTopicsTransactionalAndSlugAlias(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	topA, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Old DNS Thread", Slug: "old-dns", Pinned: true})
	topB, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Main Infra", Slug: "main-infra"})
	mA, _ := eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topA.ID, Role: "user", Content: "check dns"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: topB.ID, Role: "user", Content: "check caddy"})
	_, _ = eng.store.UpsertFrontierGrant(FrontierGrant{
		ChannelID: "general", TopicID: topA.ID, ContextEpoch: 1, TopicSummary: "A",
		ExpiresAt: time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339),
	})

	merged, _, err := eng.MergeTopicsBatch(t.Context(), []string{topA.ID}, topB.ID, "")
	if err != nil {
		t.Fatalf("MergeTopicsBatch failed: %v", err)
	}
	if !merged.Pinned || merged.ID != topB.ID {
		t.Fatalf("expected pinned preserved on target %s, got %+v", topB.ID, merged)
	}
	if gone, _ := eng.store.GetTopic(topA.ID); gone != nil {
		t.Fatalf("expected source topic deleted, got %+v", gone)
	}
	movedMsg, _ := eng.store.GetMessageByID(mA.ID)
	if movedMsg.TopicID != topB.ID {
		t.Fatalf("expected mA moved to %s, got %s", topB.ID, movedMsg.TopicID)
	}
	if grant, _ := eng.store.GetActiveTopicFrontierGrant("general", topB.ID, 1, time.Now().UTC()); grant == nil {
		t.Fatalf("expected source frontier grant migrated to target topic")
	}

	// Typing the deleted source `$old-dns` still routes cleanly to topB via assistant_topic_aliases!
	mAfter, _, err := eng.EnqueueUserMessage("general", "$old-dns follow up question", "")
	if err != nil {
		t.Fatal(err)
	}
	if mAfter.TopicID != topB.ID {
		t.Fatalf("expected merged alias $old-dns to route to %s, got %s", topB.ID, mAfter.TopicID)
	}
}

func setupTitleEvolutionTestEngine(t *testing.T, step *atomic.Int32) (*Engine, func()) {
	t.Helper()
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			n := step.Add(1)
			titleOut := "KEEP"
			switch n {
			case 1:
				titleOut = "Docker Networking"
			case 2:
				titleOut = "Postgres Pool Timeout"
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": titleOut}}},
			})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		mockLLM.Close()
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = mockLLM.URL
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		_ = eng.Close()
		mockLLM.Close()
		t.Fatal(err)
	}
	eng.Start(t.Context())
	return eng, func() {
		_ = eng.Close()
		mockLLM.Close()
	}
}

func waitTopicCondition(t *testing.T, eng *Engine, topicID string, pred func(*Topic) bool) *Topic {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if top, _ := eng.store.GetTopic(topicID); top != nil && pred(top) {
			return top
		}
		time.Sleep(20 * time.Millisecond)
	}
	top, _ := eng.store.GetTopic(topicID)
	t.Fatalf("timed out waiting for topic %s condition, got %+v", topicID, top)
	return nil
}

func TestProgressiveTopicTitleEvolutionKeepLockAndSlugAlias(t *testing.T) {
	t.Parallel()
	if !shouldRefineTopicTitle(&Topic{ID: "t", Title: "Quick fix"}, 2, false) ||
		shouldRefineTopicTitle(&Topic{ID: "t", Title: "Quick fix", TitleRefined: true, TitleMsgCount: 2}, 2, false) ||
		!shouldRefineTopicTitle(&Topic{ID: "t", Title: "Quick fix", TitleRefined: true, TitleMsgCount: 2}, 4, false) ||
		!shouldRefineTopicTitle(&Topic{ID: "t", Title: "This is a truncated opening…"}, 2, false) ||
		!shouldRefineTopicTitle(&Topic{ID: "t", Title: "Quick fix"}, 4, false) ||
		shouldRefineTopicTitle(&Topic{ID: "t", Title: "Docker Networking", TitleRefined: true, TitleMsgCount: 4}, 6, false) ||
		!shouldRefineTopicTitle(&Topic{ID: "t", Title: "Docker Networking", TitleRefined: true, TitleMsgCount: 4}, 10, false) ||
		!shouldRefineTopicTitle(&Topic{ID: "t", Title: "Docker Networking", TitleRefined: true, TitleMsgCount: 10}, 20, false) ||
		!shouldRefineTopicTitle(&Topic{ID: "t", Title: "Docker Networking", TitleRefined: true, TitleMsgCount: 20}, 32, false) ||
		shouldRefineTopicTitle(&Topic{ID: "t", TitleLocked: true}, 20, true) {
		t.Fatalf("unexpected shouldRefineTopicTitle checkpoint behavior")
	}

	var step atomic.Int32
	eng, cleanup := setupTitleEvolutionTestEngine(t, &step)
	defer cleanup()
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)
	waitDone := func() {
		t.Helper()
		dl := time.After(4 * time.Second)
		for {
			select {
			case ev := <-sub:
				if ev.Type == "run.ended" {
					if m, _ := ev.Data.(map[string]any); m["status"] == "completed" {
						return
					}
				}
			case <-dl:
				t.Fatal("timed out waiting for run.ended(completed)")
			}
		}
	}

	// 1. Long truncated prompt creates `$long-slug` -> turn 1 (msgCount=2) refines to Docker Networking (`$docker-networking`) & aliases old slug.
	m1, _, err := eng.EnqueueUserMessage("general", "quick question about our local container setup bridging localhost ports cleanly across services", "")
	if err != nil {
		t.Fatal(err)
	}
	waitDone()
	m1Loaded, _ := eng.store.GetMessageByID(m1.ID)
	topID := m1Loaded.TopicID
	top1 := waitTopicCondition(t, eng, topID, func(top *Topic) bool { return top.Title == "Docker Networking" })
	if top1.Slug != "docker-networking" || top1.TitleMsgCount != 2 {
		t.Fatalf("expected turn-1 title evolution to Docker Networking, got %+v", top1)
	}

	// 2. Reach 4 messages (turn 2) -> evolves to Postgres Pool Timeout (`$postgres-pool-timeout`), aliasing `$docker-networking`.
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "actually it is postgres pool timeout on checkout", UserMessageOptions{TopicID: topID}); err != nil {
		t.Fatal(err)
	}
	waitDone()
	top2 := waitTopicCondition(t, eng, topID, func(top *Topic) bool { return top.Title == "Postgres Pool Timeout" })
	if top2.Slug != "postgres-pool-timeout" || top2.TitleMsgCount != 4 {
		t.Fatalf("expected checkpoint-4 evolution to Postgres Pool Timeout, got %+v", top2)
	}

	// Old slug `$docker-networking` still routes cleanly to topID!
	mAlias, _, err := eng.EnqueueUserMessage("general", "$docker-networking verify connection string", "")
	if err != nil || mAlias.TopicID != topID {
		t.Fatalf("expected old slug alias $docker-networking to route to %s, got msg=%+v err=%v", topID, mAlias, err)
	}
	waitDone()

	// 3. Force KEEP check -> preserves title & updated_at, advancing TitleMsgCount.
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = '2026-11-28T01:00:00Z' WHERE id = ?`, topID)
	eng.maybeRefineTopicTitle(t.Context(), eng.Config(), Channel{ID: "general"}, topID, true)
	topKeep := waitTopicCondition(t, eng, topID, func(top *Topic) bool { return top.TitleMsgCount >= 6 })
	if topKeep.Title != "Postgres Pool Timeout" || topKeep.UpdatedAt != "2026-11-28T01:00:00Z" {
		t.Fatalf("expected KEEP check to preserve title and updated_at, got %+v", topKeep)
	}

	// 4. Manual rename locks title and derives slug.
	customTitle := "Prod PG Incident"
	locked := true
	if _, err := eng.UpdateChannelTopic(t.Context(), topID, TopicPatch{Title: &customTitle, TitleLocked: &locked}); err != nil {
		t.Fatal(err)
	}
	topLocked, _ := eng.store.GetTopic(topID)
	if !topLocked.TitleLocked || topLocked.Slug != "prod-pg-incident" {
		t.Fatalf("expected locked manual rename with derived slug, got %+v", topLocked)
	}
}

func TestTopicBindsSpawnedSessionsAndMatchesWatches(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	deps := &fakeDeps{}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	ch, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	topA, err := eng.Store().CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: ch.ContextEpoch,
		Title:        "Iron Fillet Issues",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	topB, err := eng.Store().CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: ch.ContextEpoch,
		Title:        "Unrelated Dinner Plans",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	tctx := &toolExecContext{ChannelID: "general", TopicID: topA.ID, Source: "chat", Config: eng.Config(), BypassHITL: true}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "sp-bind-1",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "fleet_spawn_agent",
			Arguments: `{"harness":"claude","device":"laptop","repo_path":"~/workspace/acme-app","name":"issue-sweep","prompt":"triage"}`,
		},
	}, tctx); err != nil {
		t.Fatalf("fleet_spawn_agent failed: %v", err)
	}

	reloadedA, err := eng.Store().GetTopic(topA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(reloadedA.ActiveSessions, "laptop/issue-sweep") {
		t.Fatalf("expected laptop/issue-sweep bound to topic ActiveSessions, got %+v", reloadedA.ActiveSessions)
	}

	// topicMatchesWatch matches via explicit w.TopicID first, and via ActiveSessions when TopicID is blank.
	if !topicMatchesWatch(*reloadedA, "", AgentWatchInfo{TopicID: topA.ID, TargetName: "other"}) {
		t.Fatalf("expected explicit TopicID watch to match topA")
	}
	if topicMatchesWatch(topB, "", AgentWatchInfo{TopicID: topA.ID, TargetName: "Dinner"}) {
		t.Fatalf("expected explicit TopicID watch NOT to match topB even with matching text")
	}
	if !topicMatchesWatch(*reloadedA, "", AgentWatchInfo{TargetDevice: "laptop", TargetName: "issue-sweep"}) {
		t.Fatalf("expected ActiveSessions match without TopicID")
	}

	// formatTopicSnapshot exposes active_sessions in classification state.
	_, stateObj, _ := formatTopicSnapshot(*reloadedA, nil, 0, time.Now().UTC(), 0)
	if _, ok := stateObj["active_sessions"]; !ok {
		t.Fatalf("expected active_sessions in formatTopicSnapshot stateObj: %+v", stateObj)
	}
}

func TestTopicAutoArchiveResolvesOPRefKeyAndClosesBriefingTopics(t *testing.T) {
	t.Parallel()
	var decisionHits atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			if r.Header.Get("Authorization") != "Bearer sk-op-resolved" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			decisionHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"should_archive":{"type":"noul","noul":0.85}}}`))
		case "/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "- 🟢 Observed"}}},
			})
		}
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref == "op://FleetAgent/OpenRouter/credential" {
			return "sk-op-resolved", nil
		}
		return "", fmt.Errorf("unexpected ref: %s", ref)
	})

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = ""
	cfg.APIKeyOPRef = "op://FleetAgent/OpenRouter/credential"
	cfg.BaseURL = mockLLM.URL
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	oldISO := time.Now().UTC().Add(-45 * time.Minute).Format(time.RFC3339)
	genTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Chart usage", Slug: "chart-usage"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: genTop.ID, Role: "user", Content: "Chart my usage"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: genTop.ID, Role: "assistant", Content: "Here is your chart."})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, genTop.ID)

	_, _ = eng.store.UpsertChannel("briefing", "#briefing", "Briefing", "")
	briefTop, _ := eng.store.CreateTopic(Topic{ChannelID: "briefing", ContextEpoch: 1, Title: "Morning Digest", Slug: "morning-digest"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "briefing", ContextEpoch: 1, TopicID: briefTop.ID, Role: "assistant", Content: "All CI green."})
	_, _ = eng.store.db.Exec(`UPDATE assistant_topics SET updated_at = ? WHERE id = ?`, oldISO, briefTop.ID)

	// Pass raw e.Config() (APIKey=="", APIKeyOPRef set) just like runTick does in production.
	eng.runTopicLifecyclePass(t.Context(), eng.Config(), time.Now().UTC(), false)

	if decisionHits.Load() == 0 {
		t.Fatal("expected runTopicLifecyclePass to resolve APIKeyOPRef and call Decisions API")
	}
	gotGen, _ := eng.store.GetTopic(genTop.ID)
	gotBrief, _ := eng.store.GetTopic(briefTop.ID)
	if gotGen.Status != TopicStatusArchived {
		t.Fatalf("expected general topic archived via resolved OP key, got %+v", gotGen)
	}
	if gotBrief.Status != TopicStatusDone {
		t.Fatalf("expected non-needs_user briefing topic deterministically marked done, got %+v", gotBrief)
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

	// 3. resolveTurnRoute uses Topic.Model for chat/approval, overrides Channel.Model, yields to /directive and explicit override, and ignores timer/heartbeat.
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
	if r := eng.resolveTurnRoute(t.Context(), cfg, ch, "heartbeat", "tick", "", nil, nil, turnOptions{TopicID: mergedKeep.ID}); r.Model != "anthropic/claude-haiku-5.5" {
		t.Fatalf("expected heartbeat route NOT to use interactive Topic.Model, got %q", r.Model)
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

func TestTopicTitleLengthLimitsAndUTF8(t *testing.T) {
	t.Parallel()
	initLong := makeInitialTopicTitle("Please investigate why the production Kubernetes ingress controller drops WebSocket connections", nil)
	if !strings.HasSuffix(initLong, "…") {
		t.Fatalf("expected truncated initial title to end with ellipsis, got %q", initLong)
	}
	if runes := utf8.RuneCountInString(strings.TrimSuffix(initLong, "…")); runes > maxInitialTopicTitleRunes {
		t.Fatalf("expected initial title prefix <= %d runes, got %d (%q)", maxInitialTopicTitleRunes, runes, initLong)
	}
	if !utf8.ValidString(initLong) {
		t.Fatalf("expected valid UTF-8 initial title, got %q", initLong)
	}

	initUTF8 := makeInitialTopicTitle("Kiểm tra lỗi kết nối cơ sở dữ liệu PostgreSQL trên máy chủ sản xuất ngay lập tức", nil)
	if !utf8.ValidString(initUTF8) || !strings.HasSuffix(initUTF8, "…") {
		t.Fatalf("expected valid UTF-8 truncated initial title, got %q", initUTF8)
	}
	if runes := utf8.RuneCountInString(strings.TrimSuffix(initUTF8, "…")); runes > maxInitialTopicTitleRunes {
		t.Fatalf("expected UTF-8 initial title prefix <= %d runes, got %d (%q)", maxInitialTopicTitleRunes, runes, initUTF8)
	}

	if title, keep := cleanRefinedTopicTitle("KEEP"); !keep || title != "" {
		t.Fatalf("expected KEEP to return keep=true, got title=%q keep=%v", title, keep)
	}
	if title, keep := cleanRefinedTopicTitle(`"Docker Networking"`); keep || title != "Docker Networking" {
		t.Fatalf("expected short refined title to stay intact, got title=%q keep=%v", title, keep)
	}
	if title, keep := cleanRefinedTopicTitle("\n  \"Docker Networking\"\n\nExtra explanation"); keep || title != "Docker Networking" {
		t.Fatalf("expected multiline refined title to use first non-empty line, got title=%q keep=%v", title, keep)
	}

	refinedLong, keep := cleanRefinedTopicTitle("Investigating Kubernetes Ingress WebSocket Disconnections Across Production Clusters")
	if keep {
		t.Fatalf("expected long refined title not to be treated as KEEP")
	}
	if !utf8.ValidString(refinedLong) || utf8.RuneCountInString(refinedLong) > maxRefinedTopicTitleRunes {
		t.Fatalf("expected refined title <= %d valid UTF-8 runes, got %d (%q)", maxRefinedTopicTitleRunes, utf8.RuneCountInString(refinedLong), refinedLong)
	}

	refinedUTF8, keep := cleanRefinedTopicTitle("Khắc phục sự cố kết nối cơ sở dữ liệu PostgreSQL trên cụm máy chủ sản xuất")
	if keep || !utf8.ValidString(refinedUTF8) || utf8.RuneCountInString(refinedUTF8) > maxRefinedTopicTitleRunes {
		t.Fatalf("expected refined UTF-8 title <= %d valid runes, got %d (%q)", maxRefinedTopicTitleRunes, utf8.RuneCountInString(refinedUTF8), refinedUTF8)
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

func TestCrossChannelMergeBatchMoveAndNotifyJobSync(t *testing.T) {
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
	njFinite, err := eng.CreateNotifyJob(NotifyJob{
		Title: "Finite Job", Description: "Watch CI", Mode: NotifyJobModeEvent, ChannelID: "general", TopicID: srcGen.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	njIndef, err := eng.CreateNotifyJob(NotifyJob{
		Title: "Indefinite Job", Description: "Always watch", Mode: NotifyJobModeEvent, ChannelID: "work", TopicID: dstWork.ID, Indefinite: true,
	})
	if err != nil {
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
	gotJob, _ := eng.store.GetNotifyJob(njFinite.ID)
	if gotJob.TopicID != dstWork.ID || gotJob.ChannelID != "work" {
		t.Fatalf("expected notify job moved to work/%s, got %+v", dstWork.ID, gotJob)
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
	gotJobAfterMove, _ := eng.store.GetNotifyJob(njFinite.ID)
	if gotJobAfterMove.ChannelID != "general" {
		t.Fatalf("expected notify job channel moved to general, got %+v", gotJobAfterMove)
	}

	// Closing topic retires non-indefinite notify job while preserving indefinite=true job.
	done := TopicStatusDone
	if _, err := eng.UpdateChannelTopic(t.Context(), dstWork.ID, TopicPatch{Status: &done}); err != nil {
		t.Fatalf("UpdateChannelTopic(done) failed: %v", err)
	}
	retiredJob, _ := eng.store.GetNotifyJob(njFinite.ID)
	keptJob, _ := eng.store.GetNotifyJob(njIndef.ID)
	if retiredJob.Status != NotifyJobStatusCompleted || keptJob.Status != NotifyJobStatusActive {
		t.Fatalf("expected finite job completed and indefinite job active, got finite=%s indef=%s", retiredJob.Status, keptJob.Status)
	}
}

func TestTopicTitleRefineTokenBudgetAndFailureBackoff(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var failCalls atomic.Bool
	failCalls.Store(true)
	var mu sync.Mutex
	var maxTokensSeen []int

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MaxTokens int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		maxTokensSeen = append(maxTokensSeen, req.MaxTokens)
		mu.Unlock()
		calls.Add(1)
		if failCalls.Load() {
			http.Error(w, "upstream error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"content": "Postgres Connection Fix"},
			}},
		})
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	var nowNano atomic.Int64
	nowNano.Store(time.Date(2026, 12, 9, 22, 0, 0, 0, time.UTC).UnixNano())
	eng.SetNowFunc(func() time.Time { return time.Unix(0, nowNano.Load()).UTC() })

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = mockLLM.URL
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())

	top, err := eng.Store().CreateTopic(Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Initial placeholder title…",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Store().AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: top.ID, Role: "user", Content: "Fix postgres connection pool timeout"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Store().AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: top.ID, Role: "assistant", Content: "Investigating postgres pool settings."}); err != nil {
		t.Fatal(err)
	}

	waitRefineIdle := func(expectedCalls int32) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			eng.titleMu.Lock()
			busy := eng.titleRefining[top.ID]
			eng.titleMu.Unlock()
			if calls.Load() >= expectedCalls && !busy {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for title refine idle (calls=%d, expected>=%d)", calls.Load(), expectedCalls)
	}

	// 1. First failure records backoff and uses topicTitleRefineMaxTokens (1024).
	eng.maybeRefineTopicTitle(t.Context(), eng.Config(), Channel{ID: "general"}, top.ID, false)
	waitRefineIdle(1)

	// 2. Immediate non-forced retry is skipped during backoff.
	failCalls.Store(false)
	eng.maybeRefineTopicTitle(t.Context(), eng.Config(), Channel{ID: "general"}, top.ID, false)
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected backoff to suppress immediate retry, got %d calls", got)
	}

	// 3. Advancing past topicTitleRefineErrorBackoff allows retry, updates title, and clears backoff.
	nowNano.Store(time.Unix(0, nowNano.Load()).Add(6 * time.Minute).UnixNano())
	eng.maybeRefineTopicTitle(t.Context(), eng.Config(), Channel{ID: "general"}, top.ID, false)
	updated := waitTopicCondition(t, eng, top.ID, func(cur *Topic) bool {
		return cur.Title == "Postgres Connection Fix" && cur.TitleRefined
	})
	if updated.Slug != "postgres-connection-fix" {
		t.Fatalf("unexpected updated slug: %+v", updated)
	}
	waitRefineIdle(2)

	// 4. force=true bypasses backoff after a forced failure.
	failCalls.Store(true)
	eng.maybeRefineTopicTitle(t.Context(), eng.Config(), Channel{ID: "general"}, top.ID, true)
	waitRefineIdle(3)
	failCalls.Store(false)
	eng.maybeRefineTopicTitle(t.Context(), eng.Config(), Channel{ID: "general"}, top.ID, true)
	waitRefineIdle(4)

	mu.Lock()
	defer mu.Unlock()
	if len(maxTokensSeen) != 4 {
		t.Fatalf("expected 4 LLM calls, got %d (%v)", len(maxTokensSeen), maxTokensSeen)
	}
	for i, mt := range maxTokensSeen {
		if mt != topicTitleRefineMaxTokens {
			t.Fatalf("call %d sent max_tokens=%d, want %d", i, mt, topicTitleRefineMaxTokens)
		}
	}
}

func TestListMessagesByTopicDecodesWidgetsChronologically(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(filepath.Join(t.TempDir(), "assistant.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	m1, err := st.AppendMessage(Message{
		ChannelID:    "work",
		ContextEpoch: 1,
		TopicID:      "top-w1",
		Role:         "user",
		Content:      "first",
	})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := st.AppendMessage(Message{
		ChannelID:    "work",
		ContextEpoch: 1,
		TopicID:      "top-w1",
		Role:         "assistant",
		Content:      "second",
		Widgets: []WidgetPayload{{
			Kind: "tool_steps",
			Data: map[string]any{"tool_calls": 2},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := st.ListMessagesByTopic("work", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != m1.ID || got[1].ID != m2.ID {
		t.Fatalf("expected chronological order [%d, %d], got %+v", m1.ID, m2.ID, got)
	}
	if len(got[1].Widgets) != 1 || got[1].Widgets[0].Kind != "tool_steps" {
		t.Fatalf("expected decoded widgets on second message, got %+v", got[1].Widgets)
	}
}
