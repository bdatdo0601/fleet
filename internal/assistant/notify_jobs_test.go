package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestNotifyJobsStoreCRUDExpiryAndPrune(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()

	// Validation: missing title/description/interval rejected.
	if _, err := eng.CreateNotifyJob(NotifyJob{Description: "x"}); err == nil {
		t.Fatal("expected error for missing title")
	}
	if _, err := eng.CreateNotifyJob(NotifyJob{Title: "x"}); err == nil {
		t.Fatal("expected error for missing description")
	}
	if _, err := eng.CreateNotifyJob(NotifyJob{Title: "x", Description: "y", Mode: NotifyJobModeSchedule}); err == nil {
		t.Fatal("expected error for schedule mode without interval_seconds")
	}

	// Create indefinite event job.
	j1, err := eng.CreateNotifyJob(NotifyJob{
		Title:       "Slack deploy failures",
		Description: "Notify me on any Slack message about deployment failure",
		Mode:        NotifyJobModeEvent,
		Sources:     []string{"Slack", "slack"},
		Indefinite:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if j1.ID == "" || !j1.Indefinite || j1.AutoExpire || j1.NextRelevanceAt != "" || len(j1.Sources) != 1 || j1.Sources[0] != "slack" {
		t.Fatalf("unexpected created indefinite job: %+v", j1)
	}

	// Create time-limited schedule job (interval < 60s clamps to 60s).
	pastExp := formatTimerUTC(now.Add(-5 * time.Minute))
	j2, err := eng.CreateNotifyJob(NotifyJob{
		Title:           "Shaw packets",
		Description:     "Check for Shaw packets",
		Mode:            NotifyJobModeHybrid,
		Sources:         []string{"external"},
		IntervalSeconds: 15,
		ExpiresAt:       pastExp,
		AutoExpire:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if j2.IntervalSeconds != notifyJobMinIntervalSeconds || j2.NextRelevanceAt == "" {
		t.Fatalf("expected clamped interval=60 and next_relevance_at, got %+v", j2)
	}

	// Update job title & priority.
	newTitle := "Slack deployment failures"
	newPrio := "urgent"
	updated, err := eng.UpdateNotifyJob(j1.ID, NotifyJobPatch{Title: &newTitle, Priority: &newPrio})
	if err != nil || updated.Title != newTitle || updated.Priority != "urgent" {
		t.Fatalf("update failed: %+v (err=%v)", updated, err)
	}

	// ListActiveNotifyJobs expires j2 automatically since expires_at is in the past.
	active := eng.ListActiveNotifyJobs()
	if len(active) != 1 || active[0].ID != j1.ID {
		t.Fatalf("expected only %s active after j2 expiry, got %+v", j1.ID, active)
	}
	all, err := eng.ListNotifyJobs(true)
	if err != nil || len(all) != 2 {
		t.Fatalf("expected 2 total jobs with include_inactive=true, got %+v (err=%v)", all, err)
	}

	// Prune inactive jobs older than cutoff.
	futureCutoff := formatTimerUTC(now.Add(time.Hour))
	if err := eng.store.PruneInactiveNotifyJobs(futureCutoff); err != nil {
		t.Fatal(err)
	}
	afterPrune, _ := eng.ListNotifyJobs(true)
	if len(afterPrune) != 1 || afterPrune[0].ID != j1.ID {
		t.Fatalf("expected expired job pruned, remaining: %+v", afterPrune)
	}

	// Delete active job.
	if err := eng.DeleteNotifyJob(j1.ID); err != nil {
		t.Fatal(err)
	}
	if rem := eng.ListActiveNotifyJobs(); len(rem) != 0 {
		t.Fatalf("expected 0 active jobs after delete, got %+v", rem)
	}
}

func TestNotifyJobsEventMatchingWithJevAndSacredDiscordDelivery(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var decCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			var req struct {
				State struct {
					Event map[string]any `json:"event"`
				} `json:"state"`
				Questions map[string]any `json:"questions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			decCalls++
			mu.Unlock()
			txt := strings.ToLower(strings.TrimSpace(strVal(req.State.Event["summary"]) + " " + strVal(req.State.Event["title"])))
			answers := map[string]any{}
			for qid := range req.Questions {
				prob := 0.05
				if strings.Contains(txt, "deploy") && strings.Contains(txt, "fail") {
					prob = 0.92
				}
				answers[qid] = map[string]any{"noul": prob}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			w.Header().Set("Content-Type", "text/event-stream")
			payload, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{
					"delta":         map[string]any{"content": "Deploy failed in #ops — prod rollout rolled back."},
					"finish_reason": "stop",
				}},
			})
			_, _ = w.Write([]byte("data: " + string(payload) + "\n\ndata: [DONE]\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		llmSrv.Config.Handler.ServeHTTP(w, r)
	}, disc)
	cfg := eng.Config()
	cfg.Enabled = true
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "test-key"
	cfg.Routing.Mode = RoutingModeOff
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Discord.Enabled = true
	cfg.Discord.AuthorizedUserID = "222222222222222222"
	cfg.Discord.Channels = map[string]string{
		"general":   "777777777777777777",
		"fleet-ops": "666666666666666666",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())
	defer eng.Stop()
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	// Example 1: "notify me on any Slack message about deployment failure indefinitely"
	job, err := eng.CreateNotifyJob(NotifyJob{
		Title:       "Slack deploy failures",
		Description: "Notify me on any Slack message about deployment failure",
		Mode:        NotifyJobModeEvent,
		Sources:     []string{"slack"},
		ChannelID:   "general",
		Indefinite:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unrelated GitHub event -> filtered out without calling Jev!
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:        10,
		Type:      "github.push",
		Severity:  "info",
		Source:    "github",
		Subject:   "org/repo",
		DedupeKey: "gh-10",
		Title:     "Push to main",
	})
	mu.Lock()
	callsAfterGH := decCalls
	mu.Unlock()
	if callsAfterGH != 0 {
		t.Fatalf("expected 0 Jev calls for filtered github.push, got %d", callsAfterGH)
	}

	// 2. Unrelated Slack message ("Lunch?") -> Jev returns 0.05 -> no ping, no wake.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:        11,
		Type:      "slack.message",
		Severity:  "info",
		Source:    "slack:socket:work",
		Actor:     "U123",
		Subject:   "slack:work:C1:1.0",
		DedupeKey: "sl-11",
		Title:     "#random",
		Summary:   "Anyone want tacos for lunch?",
	})
	mu.Lock()
	callsAfterChatter := decCalls
	mu.Unlock()
	if callsAfterChatter != 1 {
		t.Fatalf("expected 1 Jev call for slack chatter, got %d", callsAfterChatter)
	}

	// 3. Matching low-salience Slack deployment failure -> Jev matches (0.92), wakes turn, notifies Discord #general loudly!
	eng.HandleBusEvent(t.Context(), events.Event{
		ID:        12,
		Type:      "slack.message",
		Severity:  "info",
		Source:    "slack:socket:work",
		Actor:     "deploy-bot",
		Subject:   "slack:work:C9:2.0",
		DedupeKey: "sl-12",
		Title:     "#ops",
		Summary:   "Deployment failed on prod-api v42",
		Payload:   map[string]any{"account": "work", "channel_id": "C9", "ts": "2.0"},
	})

	pingPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return p.ChannelID == cfg.Discord.Channels["general"] && strings.Contains(c, "Notify: Slack deploy failures")
	})
	if flags, _ := pingPost.Payload["flags"].(float64); int(flags) != 0 {
		t.Fatalf("expected loud notification (no flags: 4096) for matched notify job, got %v", pingPost.Payload["flags"])
	}

	// Wait briefly for finalizeMatchedNotifyJobs background update.
	deadline := time.Now().Add(3 * time.Second)
	var updatedJob *NotifyJob
	for time.Now().Before(deadline) {
		updatedJob, _ = eng.store.GetNotifyJob(job.ID)
		if updatedJob != nil && updatedJob.TriggerCount >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if updatedJob == nil || updatedJob.TriggerCount != 1 || updatedJob.LastMatchedAt == "" {
		t.Fatalf("expected trigger_count=1 and last_matched_at set, got %+v", updatedJob)
	}

	// Outbox item created for Web alerts and marked delivered after Discord Bot ping.
	var outbox []OutboxItem
	outboxDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(outboxDeadline) {
		outbox, _ = eng.store.ListOutbox(10, false)
		if len(outbox) > 0 && outbox[0].Delivered {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(outbox) == 0 || !outbox[0].Delivered {
		t.Fatalf("expected delivered outbox record for web toast/alert, got %+v", outbox)
	}
}

func TestNotifyJobsHybridScheduleSilentNO_REPLYAndAutoRetirement(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var replyQueue []string
	relProb := 0.90

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			var req struct {
				Questions map[string]any `json:"questions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			p := relProb
			mu.Unlock()
			answers := map[string]any{}
			for qid := range req.Questions {
				answers[qid] = map[string]any{"noul": p}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			mu.Lock()
			reply := SilentTurnToken
			if len(replyQueue) > 0 {
				reply = replyQueue[0]
				replyQueue = replyQueue[1:]
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			payload, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{
					"delta":         map[string]any{"content": reply},
					"finish_reason": "stop",
				}},
			})
			_, _ = w.Write([]byte("data: " + string(payload) + "\n\ndata: [DONE]\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	var sessMu sync.Mutex
	sessState := "working"
	deps := &attentionTestDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			sessMu.Lock()
			st := sessState
			sessMu.Unlock()
			return []map[string]any{{
				"session_id": "laptop:codex:s1",
				"name":       "packet-worker",
				"state":      st,
			}}, nil
		},
	}

	eng := openInboxTestEngine(t, deps)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "test-key"
	cfg.Routing.Mode = RoutingModeOff
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Discord.Enabled = false
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Example 2: 3-hour Shaw packets hybrid poll (first run NO_REPLY, second run real match).
	shawJob, err := eng.CreateNotifyJob(NotifyJob{
		Title:           "Shaw packets",
		Description:     "For next 3 hours, keep me posted with packets from Shaw",
		Mode:            NotifyJobModeHybrid,
		Sources:         []string{"external"},
		ChannelID:       "general",
		IntervalSeconds: 600,
		AlwaysNotify:    false,
		ExpiresAt:       formatTimerUTC(time.Now().UTC().Add(3 * time.Hour)),
		AutoExpire:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Make it immediately due.
	now := time.Now().UTC()
	_ = eng.store.MarkNotifyJobChecked(shawJob.ID, formatTimerUTC(now.Add(-11*time.Minute)), formatTimerUTC(now.Add(-time.Second)))

	mu.Lock()
	replyQueue = []string{SilentTurnToken, "New packet #9912 from Shaw received."}
	mu.Unlock()

	eng.dispatchDueNotifyJobs(t.Context(), now)
	queued, _ := eng.store.ListInbox("queued", 10)
	if len(queued) != 1 || queued[0].Source != "notify_job" {
		t.Fatalf("expected 1 queued notify_job inbox event, got %+v", queued)
	}
	if err := eng.processInboxEvent(t.Context(), queued[0]); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.FinishInbox(queued[0].ID, "done", "")

	gotShaw1, _ := eng.store.GetNotifyJob(shawJob.ID)
	if gotShaw1.TriggerCount != 0 {
		t.Fatalf("expected NO_REPLY tick not to increment trigger_count, got %+v", gotShaw1)
	}
	if msgs, _ := eng.store.ListMessages("general", 10); len(msgs) != 0 {
		t.Fatalf("expected NO_REPLY tick to stay silent in #general, got %+v", msgs)
	}

	// Second tick produces real match.
	t2 := now.Add(11 * time.Minute)
	_ = eng.store.MarkNotifyJobChecked(shawJob.ID, formatTimerUTC(now), formatTimerUTC(t2.Add(-time.Second)))
	eng.dispatchDueNotifyJobs(t.Context(), t2)
	queued2, _ := eng.store.ListInbox("queued", 10)
	if len(queued2) != 1 {
		t.Fatalf("expected 2nd queued notify_job event, got %+v", queued2)
	}
	if err := eng.processInboxEvent(t.Context(), queued2[0]); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.FinishInbox(queued2[0].ID, "done", "")
	// Wait briefly for background finalizeMatchedNotifyJobs.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		gotShaw2, _ := eng.store.GetNotifyJob(shawJob.ID)
		if gotShaw2 != nil && gotShaw2.TriggerCount == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	gotShaw2, _ := eng.store.GetNotifyJob(shawJob.ID)
	if gotShaw2.TriggerCount != 1 {
		t.Fatalf("expected trigger_count=1 after real match, got %+v", gotShaw2)
	}

	// Example 3: 30-minute Fleet session summary auto-retires when bound session closes.
	sessJob, err := eng.CreateNotifyJob(NotifyJob{
		Title:           "Monitor packet-worker",
		Description:     "Monitor works of fleet session agent closely and give summary every 30 minutes",
		Mode:            NotifyJobModeSchedule,
		ChannelID:       "fleet-ops",
		SessionID:       "laptop:codex:s1",
		IntervalSeconds: 1800,
		AlwaysNotify:    true,
		AutoExpire:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.sweepNotifyJobs(t.Context(), now, 1)
	if cur, _ := eng.store.GetNotifyJob(sessJob.ID); cur.Status != NotifyJobStatusActive {
		t.Fatalf("expected job active while session working, got %+v", cur)
	}
	sessMu.Lock()
	sessState = "closed"
	sessMu.Unlock()
	eng.sweepNotifyJobs(t.Context(), now.Add(time.Minute), 1)
	if cur, _ := eng.store.GetNotifyJob(sessJob.ID); cur.Status != NotifyJobStatusCompleted || cur.StatusReason != "Monitored session ended" {
		t.Fatalf("expected job auto-completed on closed session, got %+v", cur)
	}

	// Jev periodic relevance auto-retirement when prob < 0.35.
	_, err = eng.store.db.Exec(`UPDATE assistant_notify_jobs SET next_relevance_at = ? WHERE id = ?`, formatTimerUTC(now.Add(-time.Minute)), shawJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	relProb = 0.20
	mu.Unlock()
	eng.sweepNotifyJobs(t.Context(), now.Add(2*time.Minute), 2)
	if cur, _ := eng.store.GetNotifyJob(shawJob.ID); cur.Status != NotifyJobStatusExpired || !strings.Contains(cur.StatusReason, "no longer relevant") {
		t.Fatalf("expected Jev relevance check to auto-retire job, got %+v", cur)
	}
}

func TestFleetNotifyJobToolPermissionsAndLifecycle(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat"}

	// Direct chat can create, list, update, complete, and remove without approval.
	res, err := eng.dispatchTool(t.Context(), "fleet_notify_job", map[string]any{
		"action":           "create",
		"title":            "Agent summary",
		"description":      "Summarize laptop codex work every 30m",
		"interval_minutes": 30.0,
		"always_notify":    true,
		"duration_hours":   3.0,
	}, "", chatCtx)
	if err != nil {
		t.Fatal(err)
	}
	created := res.(map[string]any)["job"].(NotifyJob)
	if created.Mode != NotifyJobModeSchedule || created.IntervalSeconds != 1800 || !created.AlwaysNotify || created.ExpiresAt == "" {
		t.Fatalf("unexpected created tool job: %+v", created)
	}

	// Untrusted event turns can list, but are forbidden from mutating jobs.
	eventCtx := &toolExecContext{ChannelID: "fleet-ops", Source: "event"}
	if _, err := eng.dispatchTool(t.Context(), "fleet_notify_job", map[string]any{"action": "list"}, "", eventCtx); err != nil {
		t.Fatalf("expected list allowed in event turn, got %v", err)
	}
	for _, act := range []string{"create", "update", "complete", "remove"} {
		if _, err := eng.dispatchTool(t.Context(), "fleet_notify_job", map[string]any{"action": act, "id": created.ID}, "", eventCtx); err == nil {
			t.Fatalf("expected 403 for action=%s in untrusted event turn", act)
		}
	}

	// notify_job turn can complete its job, but cannot create or remove.
	njCtx := &toolExecContext{ChannelID: "general", Source: "notify_job"}
	if _, err := eng.dispatchTool(t.Context(), "fleet_notify_job", map[string]any{"action": "create", "title": "x", "description": "y"}, "", njCtx); err == nil {
		t.Fatal("expected 403 for create in notify_job turn")
	}
	if _, err := eng.dispatchTool(t.Context(), "fleet_notify_job", map[string]any{"action": "complete", "id": created.ID, "reason": "Task finished"}, "", njCtx); err != nil {
		t.Fatalf("expected complete allowed in notify_job turn, got %v", err)
	}
	got, _ := eng.store.GetNotifyJob(created.ID)
	if got.Status != NotifyJobStatusCompleted || got.StatusReason != "Task finished" {
		t.Fatalf("expected completed job, got %+v", got)
	}
}

func TestNotifyJobRoutingActionsAndAutoTopicMatching(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var decCalls int
	matchTargetTopicID := ""

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			State struct {
				Event      map[string]any `json:"event"`
				OpenTopics []any          `json:"open_topics"`
			} `json:"state"`
			Questions map[string]any `json:"questions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		decCalls++
		tid := matchTargetTopicID
		mu.Unlock()

		answers := map[string]any{}
		for qid := range req.Questions {
			if qid == "idle_status" {
				answers[qid] = map[string]any{
					"choice":        "terminal_complete",
					"probabilities": map[string]float64{"terminal_complete": 0.94},
				}
				continue
			}
			if qid == "matched_topic" {
				if tid != "" {
					answers[qid] = map[string]any{
						"choice":        tid,
						"probabilities": map[string]float64{tid: 0.91, "none": 0.04},
					}
				} else {
					answers[qid] = map[string]any{
						"choice":        "none",
						"probabilities": map[string]float64{"none": 0.95},
					}
				}
				continue
			}
			answers[qid] = map[string]any{"noul": 0.93}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	genCh, _ := eng.store.GetChannel("general")
	topCtx, _ := eng.store.CreateTopic(Topic{
		ChannelID: genCh.ID, ContextEpoch: genCh.ContextEpoch,
		Title: "Frontend Auth PR", Summary: "Waiting on auth PR updates", Status: TopicStatusOngoing, NeedsUser: true,
	})
	opsCh, _ := eng.store.GetChannel("work")
	topResolve, _ := eng.store.CreateTopic(Topic{
		ChannelID: opsCh.ID, ContextEpoch: opsCh.ContextEpoch,
		Title: "Deploy Verification", Summary: "Wait for smoke test session", Status: TopicStatusOngoing, NeedsUser: true,
	})

	// 1. Validate routing_action constraints and auto topic persistence (not retired by sweepBoundNotifyJobs).
	if _, err := eng.CreateNotifyJob(NotifyJob{
		Title: "Bad action", Description: "x", Mode: NotifyJobModeSchedule, IntervalSeconds: 60, RoutingAction: NotifyJobActionAttachContext,
	}); err == nil {
		t.Fatal("expected schedule mode to reject attach_context routing_action")
	}
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat"}
	res, err := eng.dispatchTool(t.Context(), "fleet_notify_job", map[string]any{
		"action":         "create",
		"title":          "Attach PR context",
		"description":    "Attach frontend auth PR events to matching open topic",
		"mode":           "event",
		"routing_action": "attach_context",
		"sources":        []any{"github"},
		"topic_id":       "auto",
		"indefinite":     true,
	}, "", chatCtx)
	if err != nil {
		t.Fatal(err)
	}
	ctxJob := res.(map[string]any)["job"].(NotifyJob)
	if ctxJob.RoutingAction != NotifyJobActionAttachContext || ctxJob.TopicID != NotifyJobTopicAuto {
		t.Fatalf("unexpected auto attach_context job: %+v", ctxJob)
	}
	eng.sweepBoundNotifyJobs(formatTimerUTC(time.Now().UTC()))
	if stillActive, _ := eng.store.GetNotifyJob(ctxJob.ID); stillActive.Status != NotifyJobStatusActive {
		t.Fatalf("expected topic_id=auto job NOT retired by sweepBoundNotifyJobs, got %+v", stillActive)
	}

	// 2. routing_action=attach_context + topic_id=auto matches open topic in 1 Jev call, appends silent note, 0 inbox turns.
	mu.Lock()
	matchTargetTopicID = topCtx.ID
	mu.Unlock()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 801, Type: "github.pr.comment", Severity: "info", Source: "github",
		Subject: "github:org/frontend#19", Title: "Review comment on PR #19", Summary: "LGTM with minor nit",
		Payload: map[string]any{"repo": "org/frontend"},
	})
	mu.Lock()
	callsAfterAttach := decCalls
	mu.Unlock()
	if callsAfterAttach != 1 {
		t.Fatalf("expected single Jev call for job + auto topic match, got %d", callsAfterAttach)
	}
	msgs, _ := eng.store.ListMessagesByTopic(genCh.ID, topCtx.ID, 10)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "Attach PR context") {
		t.Fatalf("expected silent context note appended to matched topic, got %+v", msgs)
	}
	if updatedJob, _ := eng.store.GetNotifyJob(ctxJob.ID); updatedJob.TriggerCount != 1 {
		t.Fatalf("expected TriggerCount=1 after attach_context, got %+v", updatedJob)
	}
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected 0 inbox wakes on attach_context, got %+v", inbox)
	}
	_ = eng.DeleteNotifyJob(ctxJob.ID)

	// 3. routing_action=resolve resolves matched topic silently.
	resJob, err := eng.CreateNotifyJob(NotifyJob{
		Title: "Auto-resolve smoke test", Description: "Resolve deploy topic when smoke test session finishes",
		Mode: NotifyJobModeEvent, RoutingAction: NotifyJobActionResolve, Sources: []string{"agent"}, TopicID: NotifyJobTopicAuto, Indefinite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	matchTargetTopicID = topResolve.ID
	mu.Unlock()
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 802, Type: "agent.transition", Severity: "info", Source: "agents", Subject: "laptop:claude:smoke-1",
		Title: "Smoke tests done", Summary: "All smoke tests green",
		Payload: map[string]any{"session_id": "laptop:claude:smoke-1", "old_state": "working", "new_state": "idle", "last_assistant": "Smoke suite passed."},
	})
	eng.FlushPendingIdleChecks(t.Context(), time.Now().Add(40*time.Second))
	gotResolve, _ := eng.store.GetTopic(topResolve.ID)
	if gotResolve.Status != TopicStatusDone || gotResolve.NeedsUser {
		t.Fatalf("expected routing_action=resolve to mark topic done, got %+v", gotResolve)
	}
	_ = eng.DeleteNotifyJob(resJob.ID)

	// 4. routing_action=ignore suppresses matching event before Lane-2 batching.
	ignJob, err := eng.CreateNotifyJob(NotifyJob{
		Title: "Ignore noisy bot", Description: "Ignore CI flake warnings from staging",
		Mode: NotifyJobModeEvent, RoutingAction: NotifyJobActionIgnore, Sources: []string{"github"}, Indefinite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 803, Type: "github.ci.failed", Severity: "error", Source: "github", Subject: "github:org/repo@staging", Title: "Staging flake",
	})
	eng.routerMu.Lock()
	batchAfterIgnore := len(eng.pendingBatch)
	eng.routerMu.Unlock()
	if batchAfterIgnore != 0 {
		t.Fatalf("expected ignored event not to enter pendingBatch, got %d", batchAfterIgnore)
	}
	if updatedIgn, _ := eng.store.GetNotifyJob(ignJob.ID); updatedIgn.TriggerCount != 1 {
		t.Fatalf("expected ignore job TriggerCount=1, got %+v", updatedIgn)
	}
	_ = eng.DeleteNotifyJob(ignJob.ID)

	// 5. routing_action=wake enqueues turn without forcing sacred Discord ping under opt_in policy.
	wakeJob, err := eng.CreateNotifyJob(NotifyJob{
		Title: "Wake on slack mention", Description: "Wake topic on mention",
		Mode: NotifyJobModeEvent, RoutingAction: NotifyJobActionWake, Sources: []string{"slack"}, ChannelID: "general", Indefinite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 804, Type: "slack.mention", Severity: "warn", Source: "slack:socket:work", Subject: "slack:work:C1:9.0", Title: "Mention",
	})
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].Source != "event" {
		t.Fatalf("expected wake job to enqueue event turn, got %+v", inbox)
	}
	matchedJobs := extractMatchedNotifyJobs(map[string]any{"matched_notify_jobs": []MatchedNotifyJob{{
		ID: wakeJob.ID, Title: wakeJob.Title, RoutingAction: NotifyJobActionWake,
	}}})
	cfgOptIn := eng.Config()
	cfgOptIn.Discord.Channels = map[string]string{"general": "777777777777777777"}
	cfgOptIn.Events.Alerting.DefaultPolicy.DiscordPing = "opt_in"
	daytime := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	dWake := eng.resolveTurnDiscordDelivery(t.Context(), cfgOptIn, *genCh, turnOptions{
		TriggerSource: "event", MatchedNotifyJobs: matchedJobs,
	}, "Handled mention", nil, false, daytime)
	if dWake.Notify {
		t.Fatalf("expected routing_action=wake NOT to force loud notification under opt_in, got %+v", dWake)
	}
	dNotify := eng.resolveTurnDiscordDelivery(t.Context(), cfgOptIn, *genCh, turnOptions{
		TriggerSource: "event", MatchedNotifyJobs: []MatchedNotifyJob{{ID: wakeJob.ID, Title: wakeJob.Title, RoutingAction: NotifyJobActionNotify}},
	}, "Alert", nil, false, daytime)
	if !dNotify.Notify {
		t.Fatalf("expected routing_action=notify to force loud notification under opt_in, got %+v", dNotify)
	}
}
