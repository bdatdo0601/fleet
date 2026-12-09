package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestTopicSlackBindingsAndMerge(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("work")
	if err != nil {
		t.Fatal(err)
	}

	tThread, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Thread Issue",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	tDM, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "DM Followup",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	tMergeDst, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Merged Dest",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Root message starts without thread_ts; numeric TS comparison advances last_ts even across digit widths.
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:     tThread.ID,
		Provider:    "slack",
		Account:     "work",
		ChannelID:   "C1",
		ChannelType: "channel",
		RootTS:      "99.9",
		LastTS:      "99.9",
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:   tThread.ID,
		Provider:  "slack",
		Account:   "work",
		ChannelID: "C1",
		RootTS:    "99.9",
		LastTS:    "100.2",
	}); err != nil {
		t.Fatal(err)
	}
	// Earlier TS should not regress last_ts.
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:   tThread.ID,
		Provider:  "slack",
		Account:   "work",
		ChannelID: "C1",
		RootTS:    "99.9",
		LastTS:    "99.8",
	}); err != nil {
		t.Fatal(err)
	}
	bindings, err := eng.store.ListTopicBindings(tThread.ID)
	if err != nil || len(bindings) != 1 || bindings[0].LastTS != "100.2" {
		t.Fatalf("expected last_ts=100.2, got %+v (err=%v)", bindings, err)
	}

	// Reply in thread (thread_ts="99.9") matches root_ts="99.9".
	matches, err := eng.store.FindOngoingTopicsBySlackBinding("work", "C1", "99.9", "100.3")
	if err != nil || len(matches) != 1 || matches[0].TopicID != tThread.ID {
		t.Fatalf("expected thread reply to match tThread, got %+v (err=%v)", matches, err)
	}

	// DM fallback matches open DM binding on same channel with newer message TS.
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:     tDM.ID,
		Provider:    "slack",
		Account:     "work",
		ChannelID:   "D1",
		ChannelType: "im",
		RootTS:      "200.1",
		LastTS:      "200.1",
	}); err != nil {
		t.Fatal(err)
	}
	dmMatches, err := eng.store.FindOngoingTopicsBySlackBinding("work", "D1", "", "200.5")
	if err != nil || len(dmMatches) != 1 || dmMatches[0].TopicID != tDM.ID {
		t.Fatalf("expected DM fallback match, got %+v (err=%v)", dmMatches, err)
	}

	// MergeTopics moves bindings from tThread into tMergeDst.
	if _, err := eng.store.MergeTopics(tThread.ID, tMergeDst.ID); err != nil {
		t.Fatalf("MergeTopics failed: %v", err)
	}
	dstBindings, err := eng.store.ListTopicBindings(tMergeDst.ID)
	if err != nil || len(dstBindings) != 1 || dstBindings[0].RootTS != "99.9" {
		t.Fatalf("expected merged topic bindings, got %+v (err=%v)", dstBindings, err)
	}
}

func TestPendingBatchSlackDebounceCancelAndContext(t *testing.T) {
	t.Parallel()
	var seenBatchEvents []string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			var body struct {
				State struct {
					Events []map[string]any `json:"events"`
				} `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, ev := range body.State.Events {
				if tp, _ := ev["type"].(string); tp != "" {
					seenBatchEvents = append(seenBatchEvents, tp)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"action": map[string]any{"value": "sleep", "prob": 0.95},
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
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive = EventProactiveConfig{
		BatchDebounceSeconds: 120,
		BatchMaxWaitMinutes:  10,
		SalienceThreshold:    5.0,
		MaxWakesPerHour:      4,
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	// 1. DM buffered, then cancelled immediately by self :white_check_mark: reaction.
	eng.enqueueProactiveBatch(events.Event{
		ID: 1, Type: "slack.dm", Severity: "warn", Source: "slack:socket:work",
		Subject: "slack:work:D1:100.1", Title: "DM from Alice",
		Payload: map[string]any{"account": "work", "channel_id": "D1", "channel_type": "im", "ts": "100.1"},
	}, t0)
	if !eng.handlePendingBatchSlackUpdate(events.Event{
		ID: 2, Type: "slack.reaction", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:D1:100.1",
		Payload: map[string]any{"account": "work", "channel_id": "D1", "ts": "100.1", "self": true, "is_resolution": true, "reaction": "white_check_mark"},
	}, t0.Add(10*time.Second)) {
		t.Fatal("expected self resolution reaction to cancel buffered DM")
	}
	eng.routerMu.Lock()
	batchLen := len(eng.pendingBatch)
	eng.routerMu.Unlock()
	if batchLen != 0 {
		t.Fatalf("expected pendingBatch cleared after cancel, got %d", batchLen)
	}

	// 2. DM buffered, then self reply attaches to pendingBatch and System-1 sees both events and returns sleep.
	eng.enqueueProactiveBatch(events.Event{
		ID: 3, Type: "slack.dm", Severity: "warn", Source: "slack:socket:work",
		Subject: "slack:work:D2:200.1", Title: "DM from Bob", Summary: "Can you approve?",
		Payload: map[string]any{"account": "work", "channel_id": "D2", "channel_type": "im", "ts": "200.1"},
	}, t0)
	if !eng.handlePendingBatchSlackUpdate(events.Event{
		ID: 4, Type: "slack.self", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:D2:200.2", Summary: "Approved!",
		Payload: map[string]any{"account": "work", "channel_id": "D2", "channel_type": "im", "ts": "200.2", "self": true},
	}, t0.Add(20*time.Second)) {
		t.Fatal("expected self reply to attach to pendingBatch")
	}
	if !eng.FlushProactiveBatchIfReady(t.Context(), t0.Add(3*time.Minute), false) {
		t.Fatal("expected batch flush to run")
	}
	if len(seenBatchEvents) != 2 || seenBatchEvents[0] != "slack.dm" || seenBatchEvents[1] != "slack.self" {
		t.Fatalf("expected System-1 to see [slack.dm, slack.self], got %+v", seenBatchEvents)
	}
	queued, _ := eng.store.ListInbox("queued", 10)
	if len(queued) != 0 {
		t.Fatalf("expected sleep decision to enqueue 0 inbox items, got %+v", queued)
	}
}

func TestSlackTopicResolutionDeterministicAndSystem1(t *testing.T) {
	t.Parallel()
	var nextValue string
	var nextProbs map[string]float64
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"resolution": map[string]any{
						"choice":        nextValue,
						"probabilities": nextProbs,
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{
		slackReadFn: func(_ context.Context, _, channel, threadTS, _, _ string, _ int) (any, error) {
			return map[string]any{
				"account":    "work",
				"channel_id": channel,
				"thread_ts":  threadTS,
				"messages": []map[string]any{
					{"author_name": "Alice", "ts": "100.1", "text": "Need review on PR #5"},
					{"author_name": "Me", "ts": "100.2", "text": "Looked at it"},
				},
			}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ch, _ := eng.store.GetChannel("work")
	makeBoundTopic := func(title, channelID, channelType, rootTS, threadTS string) Topic {
		top, err := eng.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        title,
			Status:       TopicStatusOngoing,
			NeedsUser:    true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.store.UpsertTopicBinding(TopicBinding{
			TopicID:     top.ID,
			Provider:    "slack",
			Account:     "work",
			ChannelID:   channelID,
			ChannelType: channelType,
			ThreadTS:    threadTS,
			RootTS:      rootTS,
			LastTS:      rootTS,
		}); err != nil {
			t.Fatal(err)
		}
		return top
	}

	// 1. Deterministic close on self :white_check_mark: reaction.
	topReact := makeBoundTopic("React Close", "D10", "im", "10.1", "")
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 101, Type: "slack.reaction", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:D10:10.1",
		Payload: map[string]any{"account": "work", "channel_id": "D10", "ts": "10.1", "self": true, "is_resolution": true, "reaction": "white_check_mark"},
	})
	gotReact, _ := eng.store.GetTopic(topReact.ID)
	if gotReact.Status != TopicStatusDone || gotReact.NeedsUser {
		t.Fatalf("expected deterministic reaction close, got %+v", gotReact)
	}

	// 2. Deterministic close on triggering message deletion.
	topDel := makeBoundTopic("Delete Close", "C11", "channel", "20.1", "20.1")
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 102, Type: "slack.message_deleted", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:C11:20.1",
		Payload: map[string]any{"account": "work", "channel_id": "C11", "deleted_ts": "20.1", "thread_ts": "20.1"},
	})
	gotDel, _ := eng.store.GetTopic(topDel.ID)
	if gotDel.Status != TopicStatusDone || gotDel.NeedsUser {
		t.Fatalf("expected deterministic delete close, got %+v", gotDel)
	}

	// 3. System-1 high-confidence resolved -> marks done + silent note.
	topSysRes := makeBoundTopic("System1 Resolved", "C12", "channel", "30.1", "30.1")
	nextValue = "resolved"
	nextProbs = map[string]float64{"resolved": 0.90, "waiting_other": 0.05, "still_needs_user": 0.03, "ambiguous": 0.02}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 103, Type: "slack.reply", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:C12:30.1", Summary: "Thanks, merged!",
		Payload: map[string]any{"account": "work", "channel_id": "C12", "thread_ts": "30.1", "ts": "30.2"},
	})
	gotSysRes, _ := eng.store.GetTopic(topSysRes.ID)
	if gotSysRes.Status != TopicStatusDone || gotSysRes.NeedsUser {
		t.Fatalf("expected System-1 resolved to close topic, got %+v", gotSysRes)
	}
	resMsgs, _ := eng.store.ListMessagesByTopic(ch.ID, topSysRes.ID, 5)
	if len(resMsgs) == 0 || resMsgs[len(resMsgs)-1].Source != "slack_resolution" {
		t.Fatalf("expected silent slack_resolution note, got %+v", resMsgs)
	}

	// 4. System-1 high-confidence waiting_other -> keeps ongoing, clears needs_user.
	topWait := makeBoundTopic("System1 Waiting", "D13", "im", "40.1", "")
	nextValue = "waiting_other"
	nextProbs = map[string]float64{"resolved": 0.05, "waiting_other": 0.85, "still_needs_user": 0.05, "ambiguous": 0.05}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 104, Type: "slack.self", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:D13:40.2", Summary: "Can you share the logs?",
		Payload: map[string]any{"account": "work", "channel_id": "D13", "channel_type": "im", "ts": "40.2", "self": true},
	})
	gotWait, _ := eng.store.GetTopic(topWait.ID)
	if gotWait.Status != TopicStatusOngoing || gotWait.NeedsUser {
		t.Fatalf("expected waiting_other to keep ongoing and clear needs_user, got %+v", gotWait)
	}

	// 5. System-1 still_needs_user -> keeps ongoing and needs_user=true.
	topStill := makeBoundTopic("System1 Still Needs", "C14", "channel", "50.1", "50.1")
	nextValue = "still_needs_user"
	nextProbs = map[string]float64{"resolved": 0.05, "waiting_other": 0.05, "still_needs_user": 0.85, "ambiguous": 0.05}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 105, Type: "slack.reply", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:C14:50.1", Summary: "Ping, still waiting on your review",
		Payload: map[string]any{"account": "work", "channel_id": "C14", "thread_ts": "50.1", "ts": "50.2"},
	})
	gotStill, _ := eng.store.GetTopic(topStill.ID)
	if gotStill.Status != TopicStatusOngoing || !gotStill.NeedsUser {
		t.Fatalf("expected still_needs_user to preserve needs_user=true, got %+v", gotStill)
	}

	// 6. System-1 high ambiguity -> keeps needs_user=true and escalates once (deduped by TS) to topic inbox.
	topAmbig := makeBoundTopic("System1 Ambiguous", "C15", "channel", "60.1", "60.1")
	nextValue = "resolved"
	nextProbs = map[string]float64{"resolved": 0.55, "waiting_other": 0.10, "still_needs_user": 0.05, "ambiguous": 0.30}
	ambigEv := events.Event{
		ID: 106, Type: "slack.reply", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:C15:60.1", Summary: "Maybe done, checking one more thing",
		Payload: map[string]any{"account": "work", "channel_id": "C15", "thread_ts": "60.1", "ts": "60.2"},
	}
	eng.HandleBusEvent(t.Context(), ambigEv)
	eng.HandleBusEvent(t.Context(), ambigEv) // Duplicate event for same TS should dedupe.

	gotAmbig, _ := eng.store.GetTopic(topAmbig.ID)
	if gotAmbig.Status != TopicStatusOngoing || !gotAmbig.NeedsUser {
		t.Fatalf("expected ambiguous outcome to keep topic ongoing & needs_user=true, got %+v", gotAmbig)
	}
	queued, _ := eng.store.ListInbox("queued", 20)
	ambigCount := 0
	for _, q := range queued {
		if q.TopicID == topAmbig.ID && q.Source == "event" {
			ambigCount++
		}
	}
	if ambigCount != 1 {
		t.Fatalf("expected 1 deduplicated escalation inbox turn for topAmbig, got %d (%+v)", ambigCount, queued)
	}
}

func TestBriefingDigestReconcilesLiveSlackTopics(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"resolution": map[string]any{
						"choice":        "resolved",
						"probabilities": map[string]float64{"resolved": 0.92, "waiting_other": 0.04, "still_needs_user": 0.02, "ambiguous": 0.02},
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{
		slackReadFn: func(_ context.Context, _, channel, threadTS, _, _ string, _ int) (any, error) {
			return map[string]any{
				"account":    "work",
				"channel_id": channel,
				"thread_ts":  threadTS,
				"messages": []map[string]any{
					{"author_name": "Alice", "ts": "300.1", "text": "Can you restart staging?"},
					{"author_name": "Me", "ts": "300.2", "text": "Restarted, all green now!", "reactions": []map[string]any{{"name": "white_check_mark", "count": 1}}},
				},
			}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ch, _ := eng.store.GetChannel("work")
	top, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Staging Restart DM",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:     top.ID,
		Provider:    "slack",
		Account:     "work",
		ChannelID:   "D88",
		ChannelType: "im",
		RootTS:      "300.1",
		LastTS:      "300.1",
	}); err != nil {
		t.Fatal(err)
	}

	prompt, _, ok := eng.buildBriefingDigestPrompt(eng.Config(), time.Now())
	if ok || prompt != "" {
		t.Fatalf("expected resolved Slack topic to be excluded from briefing digest, got ok=%v prompt=%q", ok, prompt)
	}
	reloaded, _ := eng.store.GetTopic(top.ID)
	if reloaded.Status != TopicStatusDone || reloaded.NeedsUser {
		t.Fatalf("expected pre-briefing reconciliation to close topic, got %+v", reloaded)
	}
}

func TestTopicResolveToolPreventsNeedsUserReflag(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, _ := eng.store.GetChannel("work")
	top, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Slack Escalation",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}

	var topicResolved bool
	tctx := &toolExecContext{
		ChannelID:     ch.ID,
		TopicID:       top.ID,
		Source:        "event_batch",
		Config:        eng.Config(),
		Widgets:       &[]WidgetPayload{},
		TopicResolved: &topicResolved,
	}
	out, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "tr-1",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "topic_resolve",
			Arguments: `{"status":"done","reason":"Already answered in Slack"}`,
		},
	}, tctx)
	if err != nil || !strings.Contains(out, `"status":"done"`) || !topicResolved {
		t.Fatalf("expected topic_resolve to close topic and set TopicResolved=true, out=%s err=%v resolved=%v", out, err, topicResolved)
	}

	opts := turnOptions{
		TopicID:             top.ID,
		TriggerSource:       "event_batch",
		ProactiveDecision:   "suggest",
		TopicResolvedInTurn: topicResolved,
	}
	if err := eng.finishTurnSuccess(t.Context(), eng.Config(), *ch, "test/model", "Resolved in Slack.", StreamUsage{}, nil, opts); err != nil {
		t.Fatal(err)
	}
	reloaded, _ := eng.store.GetTopic(top.ID)
	if reloaded.Status != TopicStatusDone || reloaded.NeedsUser {
		t.Fatalf("expected finishTurnSuccess not to re-flag resolved topic, got %+v", reloaded)
	}
	if shouldSendDiscordPingForTurn(DiscordConfig{PingChannelID: "P1"}, EventsConfig{}, opts, "Resolved", nil, false, time.Now()) {
		t.Fatal("expected resolved turn not to ping Discord")
	}
	if shouldIncludeDiscordDismiss(opts) {
		t.Fatal("expected resolved turn not to include Discord Dismiss button")
	}
}

func TestSlackSplitProbabilityAndAmbiguityCooldown(t *testing.T) {
	t.Parallel()
	var nextValue string
	var nextProbs map[string]float64
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"resolution": map[string]any{
						"type":          "choice",
						"choice":        nextValue,
						"probabilities": nextProbs,
					},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{
		slackReadFn: func(_ context.Context, _, _, _, _, _ string, _ int) (any, error) {
			return map[string]any{"messages": []map[string]any{{"ts": "10.2", "text": "Done!"}}}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	ch, _ := eng.store.GetChannel("work")

	// 1. Split probability mass (resolved=0.47, waiting_other=0.30, still=0.13, ambig=0.10) resolves without escalating.
	topSplit, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Split Prob", Status: TopicStatusOngoing, NeedsUser: true})
	_ = eng.store.UpsertTopicBinding(TopicBinding{TopicID: topSplit.ID, Provider: "slack", Account: "work", ChannelID: "C91", ChannelType: "channel", ThreadTS: "10.1", RootTS: "10.1", LastTS: "10.1"})
	nextValue = "resolved"
	nextProbs = map[string]float64{"resolved": 0.47, "waiting_other": 0.30, "still_needs_user": 0.13, "ambiguous": 0.10}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 201, Type: "slack.reply", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:C91:10.1", Summary: "Done",
		Payload: map[string]any{"account": "work", "channel_id": "C91", "thread_ts": "10.1", "ts": "10.2"},
	})
	gotSplit, _ := eng.store.GetTopic(topSplit.ID)
	if gotSplit.Status != TopicStatusDone || gotSplit.NeedsUser {
		t.Fatalf("expected split resolved+waiting_other probability to mark topic done, got %+v", gotSplit)
	}

	// 2. Rapid-fire ambiguous replies on same topic with distinct TS respect 5m cooldown.
	topCool, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Ambig Cooldown", Status: TopicStatusOngoing, NeedsUser: true})
	_ = eng.store.UpsertTopicBinding(TopicBinding{TopicID: topCool.ID, Provider: "slack", Account: "work", ChannelID: "C92", ChannelType: "channel", ThreadTS: "20.1", RootTS: "20.1", LastTS: "20.1"})
	nextValue = "ambiguous"
	nextProbs = map[string]float64{"resolved": 0.35, "waiting_other": 0.10, "still_needs_user": 0.20, "ambiguous": 0.35}
	for i, ts := range []string{"20.2", "20.3", "20.4"} {
		eng.HandleBusEvent(t.Context(), events.Event{
			ID: int64(210 + i), Type: "slack.reply", Severity: "info", Source: "slack:socket:work",
			Subject: "slack:work:C92:20.1", Summary: "Checking",
			Payload: map[string]any{"account": "work", "channel_id": "C92", "thread_ts": "20.1", "ts": ts},
		})
	}
	queued, _ := eng.store.ListInbox("queued", 30)
	coolCount := 0
	for _, q := range queued {
		if q.TopicID == topCool.ID && q.Source == "event" {
			coolCount++
		}
	}
	if coolCount != 1 {
		t.Fatalf("expected 5m ambiguity escalation cooldown to enqueue 1 turn across 3 rapid replies, got %d", coolCount)
	}
}

func TestSlackSelfFallbackAckEmojisAndLastReadClear(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	var lastReadResp string
	deps := &fakeDeps{
		slackReadFn: func(_ context.Context, _, channel, threadTS, _, _ string, _ int) (any, error) {
			return map[string]any{
				"account":    "work",
				"channel_id": channel,
				"thread_ts":  threadTS,
				"last_read":  lastReadResp,
				"messages": []map[string]any{
					{"ts": "100.1", "text": "Can you check this?"},
				},
			}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	ch, _ := eng.store.GetChannel("work")

	// 1. slack.self clears NeedsUser even when System-1 API key is unconfigured.
	topSelf, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Self Fallback", Status: TopicStatusOngoing, NeedsUser: true,
	})
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: topSelf.ID, Provider: "slack", Account: "work",
		ChannelID: "D77", ChannelType: "im", RootTS: "50.1", LastTS: "50.1",
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 301, Type: "slack.self", Severity: "info", Source: "slack:socket:work",
		Subject: "slack:work:D77:50.2",
		Payload: map[string]any{"account": "work", "channel_id": "D77", "channel_type": "im", "ts": "50.2", "self": true},
	})
	gotSelf, _ := eng.store.GetTopic(topSelf.ID)
	if gotSelf.NeedsUser || gotSelf.Status != TopicStatusOngoing {
		t.Fatalf("expected slack.self without System-1 to clear NeedsUser, got %+v", gotSelf)
	}

	// 2. Ack emojis (+1, thumbsup, ok_hand) deterministically close bound topics.
	for i, emoji := range []string{"+1", "thumbsup", "ok_hand"} {
		topAck, _ := eng.store.CreateTopic(Topic{
			ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
			Title: "Ack " + emoji, Status: TopicStatusOngoing, NeedsUser: true,
		})
		ts := "60." + string(rune('1'+i))
		_ = eng.store.UpsertTopicBinding(TopicBinding{
			TopicID: topAck.ID, Provider: "slack", Account: "work",
			ChannelID: "C77", ChannelType: "channel", RootTS: ts, LastTS: ts,
		})
		eng.HandleBusEvent(t.Context(), events.Event{
			ID: int64(310 + i), Type: "slack.reaction", Severity: "info", Source: "slack:socket:work",
			Subject: "slack:work:C77:" + ts,
			Payload: map[string]any{"account": "work", "channel_id": "C77", "ts": ts, "self": true, "is_resolution": true, "reaction": emoji},
		})
		gotAck, _ := eng.store.GetTopic(topAck.ID)
		if gotAck.Status != TopicStatusDone || gotAck.NeedsUser {
			t.Fatalf("expected %s reaction to close topic, got %+v", emoji, gotAck)
		}
	}

	// 3. last_read reconciliation clears NeedsUser when topic is >=30m old and caught up.
	lastReadResp = "100.5"
	topOldRead, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Caught up old", Status: TopicStatusOngoing, NeedsUser: true,
		UpdatedAt: now.Add(-45 * time.Minute).Format(time.RFC3339),
	})
	bOld := TopicBinding{
		TopicID: topOldRead.ID, Provider: "slack", Account: "work",
		ChannelID: "C88", ChannelType: "channel", RootTS: "100.1", LastTS: "100.1",
	}
	_ = eng.store.UpsertTopicBinding(bOld)
	eng.reconcileSlackTopicBinding(t.Context(), bOld)
	gotOldRead, _ := eng.store.GetTopic(topOldRead.ID)
	if gotOldRead.NeedsUser {
		t.Fatalf("expected caught-up >=30m topic to clear NeedsUser, got %+v", gotOldRead)
	}

	// Fresh (<30m) topic must stay NeedsUser=true even if last_read >= LastTS.
	topFreshRead, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch,
		Title: "Caught up fresh", Status: TopicStatusOngoing, NeedsUser: true,
		UpdatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
	})
	bFresh := TopicBinding{
		TopicID: topFreshRead.ID, Provider: "slack", Account: "work",
		ChannelID: "C89", ChannelType: "channel", RootTS: "100.1", LastTS: "100.1",
	}
	_ = eng.store.UpsertTopicBinding(bFresh)
	eng.reconcileSlackTopicBinding(t.Context(), bFresh)
	gotFreshRead, _ := eng.store.GetTopic(topFreshRead.ID)
	if !gotFreshRead.NeedsUser {
		t.Fatalf("expected fresh <30m topic to keep NeedsUser=true, got %+v", gotFreshRead)
	}
}

func TestSlackDelegationRoutingTrustAndImmediateWake(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.AutoApprove = true
	cfg.Events.Proactive.ImmediateDebounceSec = 60
	cfg.Events.ChannelRoutes = []EventChannelRoute{
		{EventPrefix: "slack.", Source: "slack:socket:work", ChannelID: "work"},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	workCh, err := eng.store.UpsertChannel("work", "Work", "Work Slack delegations", "")
	if err != nil {
		t.Fatal(err)
	}

	deleg1 := events.Event{
		ID:       401,
		Type:     "slack.delegation",
		Severity: "warn",
		Source:   "slack:socket:work",
		Actor:    "UADMIN",
		Subject:  "slack:work:C55:800.1",
		Title:    "Slack bot delegation in #eng-ops (work)",
		Summary:  "<@UBOT> check staging deploy",
		Payload: map[string]any{
			"account":         "work",
			"channel_id":      "C55",
			"channel_name":    "eng-ops",
			"channel_type":    "channel",
			"ts":              "800.1",
			"reply_thread_ts": "800.1",
			"self":            true,
			"bot_mention":     true,
			"request":         "check staging deploy",
		},
	}
	eng.HandleBusEvent(t.Context(), deleg1)

	// 1. Routed directly (not buffered in pendingBatch) as trusted slack_delegation with slack_bindings.
	if len(eng.pendingBatch) != 0 {
		t.Fatalf("expected slack.delegation to bypass pendingBatch, got %d", len(eng.pendingBatch))
	}
	inbox, err := eng.store.ListInbox("queued", 10)
	if err != nil || len(inbox) != 1 {
		t.Fatalf("expected 1 queued inbox item, got %+v err=%v", inbox, err)
	}
	if inbox[0].ChannelID != "work" || inbox[0].Source != "slack_delegation" {
		t.Fatalf("expected #work source=slack_delegation, got %+v", inbox[0])
	}
	if !strings.Contains(inbox[0].PayloadJSON, `"untrusted_event":false`) ||
		!strings.Contains(inbox[0].PayloadJSON, `"slack_bindings"`) ||
		!strings.Contains(inbox[0].PayloadJSON, "check staging deploy") ||
		!strings.Contains(inbox[0].PayloadJSON, "fleet_slack_send") {
		t.Fatalf("unexpected slack_delegation payload: %s", inbox[0].PayloadJSON)
	}

	// 2. Bind an ongoing topic to the thread and send a consecutive delegation: wakes immediately (not debounced) and resumes topic.
	boundTop, err := eng.store.CreateTopic(Topic{
		ChannelID:    workCh.ID,
		ContextEpoch: workCh.ContextEpoch,
		Title:        "Staging Deploy",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:     boundTop.ID,
		Provider:    "slack",
		Account:     "work",
		ChannelID:   "C55",
		ChannelType: "channel",
		RootTS:      "800.1",
		LastTS:      "800.1",
	}); err != nil {
		t.Fatal(err)
	}
	deleg2 := deleg1
	deleg2.ID = 402
	deleg2.Payload = map[string]any{
		"account":         "work",
		"channel_id":      "C55",
		"channel_name":    "eng-ops",
		"channel_type":    "channel",
		"ts":              "800.2",
		"thread_ts":       "800.1",
		"reply_thread_ts": "800.1",
		"self":            true,
		"bot_mention":     true,
		"request":         "also check logs",
	}
	eng.HandleBusEvent(t.Context(), deleg2)
	inbox2, _ := eng.store.ListInbox("queued", 10)
	if len(inbox2) != 2 || inbox2[0].TopicID != boundTop.ID || inbox2[0].Source != "slack_delegation" {
		t.Fatalf("expected second delegation to wake immediately onto bound topic %s, got %+v", boundTop.ID, inbox2)
	}

	// 3. Explicit untrusted rule downgrades source to "event" and wraps prompt in <untrusted_event_data>.
	cfg2 := eng.Config()
	cfg2.Events.TrustRules = []EventTrustRule{{Source: "slack:socket:*", Type: "slack.delegation", Trust: "untrusted"}}
	if _, err := eng.UpdateConfig(cfg2, false); err != nil {
		t.Fatal(err)
	}
	deleg3 := deleg1
	deleg3.ID = 403
	deleg3.Subject = "slack:work:C56:900.1"
	deleg3.Payload = map[string]any{
		"account":         "work",
		"channel_id":      "C56",
		"ts":              "900.1",
		"reply_thread_ts": "900.1",
		"self":            true,
		"bot_mention":     true,
		"request":         "untrusted request",
	}
	eng.HandleBusEvent(t.Context(), deleg3)
	inbox3, _ := eng.store.ListInbox("queued", 10)
	if len(inbox3) != 3 || inbox3[0].Source != "event" || !strings.Contains(inbox3[0].PayloadJSON, `"untrusted_event":true`) || !strings.Contains(inbox3[0].PayloadJSON, "untrusted_event_data") {
		t.Fatalf("expected untrusted downgrade for overridden delegation, got %+v", inbox3[0])
	}

	// 4. Verify direct chat vs event turn helpers on slack_delegation.
	if isDirectChatSource("slack_delegation") {
		t.Fatal("expected slack_delegation not to be treated as direct chat for once-only host tools")
	}
	if isUntrustedEventTurn(&toolExecContext{Source: "slack_delegation", UntrustedEvent: false, UntrustedEventSet: true}) {
		t.Fatal("expected trusted slack_delegation turn not to be treated as untrusted")
	}
	if !eng.effectiveCtxAutoApprove(eng.Config(), &toolExecContext{Source: "slack_delegation", UntrustedEvent: false, UntrustedEventSet: true}) {
		t.Fatalf("expected effectiveCtxAutoApprove=true for trusted slack_delegation when AutoApprove=true (ch=%v)", workCh.ID)
	}
}

func TestSlackReconcileAmbiguityRoutesThroughHandleBusEvent(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"resolution": map[string]any{
					"choice":        "ambiguous",
					"probabilities": map[string]float64{"ambiguous": 0.85, "resolved": 0.05, "waiting_other": 0.05, "still_needs_user": 0.05},
				},
			},
		})
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{
		slackReadFn: func(_ context.Context, _, channel, threadTS, _, _ string, _ int) (any, error) {
			return map[string]any{
				"account":    "work",
				"channel_id": channel,
				"thread_ts":  threadTS,
				"messages": []map[string]any{
					{"user": "U9", "author_name": "Dana", "ts": "950.2", "text": "Maybe check tomorrow?"},
				},
			}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	workCh, _ := eng.store.GetChannel("work")
	top, err := eng.store.CreateTopic(Topic{
		ChannelID: workCh.ID, ContextEpoch: workCh.ContextEpoch,
		Title: "Ambiguous Slack check", Status: TopicStatusOngoing, NeedsUser: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := TopicBinding{
		TopicID:     top.ID,
		Provider:    "slack",
		Account:     "work",
		ChannelID:   "C95",
		ChannelType: "channel",
		ThreadTS:    "950.1",
		RootTS:      "950.1",
		LastTS:      "950.1",
		Subject:     "slack:work:C95:950.1",
	}
	if err := eng.store.UpsertTopicBinding(binding); err != nil {
		t.Fatal(err)
	}

	// 1. Muted slack.reconcile_ambiguous suppresses wake even when System-1 says ambiguous.
	if _, err := eng.AddEventMute(EventMuteRule{Pattern: "slack.reconcile_ambiguous", Subject: "slack:work:C95:950.1"}); err != nil {
		t.Fatal(err)
	}
	eng.reconcileSlackTopicBinding(t.Context(), binding)
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected muted slack.reconcile_ambiguous suppressed by HandleBusEvent, got %+v", inbox)
	}

	// 2. After unmuting, ambiguity routes through HandleBusEvent -> #events audit log + untrusted inbox wakeup.
	if _, _, err := eng.RemoveEventMute("", "slack.reconcile_ambiguous", "", ""); err != nil {
		t.Fatal(err)
	}
	binding.LastTS = "950.1"
	_ = eng.store.UpsertTopicBinding(binding)
	eng.reconcileSlackTopicBinding(t.Context(), binding)

	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].TopicID != top.ID || !strings.Contains(inbox[0].PayloadJSON, `"untrusted_event":true`) {
		t.Fatalf("expected slack.reconcile_ambiguous to enqueue untrusted topic wake, got %+v", inbox)
	}
	evMsgs, _ := eng.store.ListMessages("events", 20)
	if !slices.ContainsFunc(evMsgs, func(m Message) bool { return strings.Contains(m.Content, "slack.reconcile_ambiguous") }) {
		t.Fatalf("expected slack.reconcile_ambiguous logged to #events, got %+v", evMsgs)
	}
}
