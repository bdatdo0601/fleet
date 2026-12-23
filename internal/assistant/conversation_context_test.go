package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func makeConvPayload(provider, account, channelID, channelType, threadID, rootID, msgID, signal string, extra map[string]any) map[string]any {
	conv := map[string]any{
		"provider":     provider,
		"account":      account,
		"channel_id":   channelID,
		"channel_type": channelType,
		"thread_id":    threadID,
		"root_id":      rootID,
		"message_id":   msgID,
		"signal":       signal,
	}
	maps.Copy(conv, extra)
	return map[string]any{
		"origin_plugin": "slacker",
		"stream_source": "events",
		"conversation":  conv,
	}
}

func startTestConversationReadMCPServer(t *testing.T, onRead func(args map[string]any) map[string]any) (*httptest.Server, []plugins.Manifest) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-03-26",
					"serverInfo":      map[string]any{"name": "slacker", "version": "1.0.0"},
					"capabilities":    map[string]any{},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{{
						"name":        "read_messages",
						"description": "Read conversation messages",
						"inputSchema": map[string]any{"type": "object"},
					}},
				},
			})
		case "tools/call":
			snap := onRead(req.Params.Arguments)
			rawSnap, _ := json.Marshal(snap)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": string(rawSnap)}},
				},
			})
		}
	}))
	t.Cleanup(srv.Close)
	manifests := []plugins.Manifest{{
		Name:         "slacker",
		Version:      "1.0.0",
		Capabilities: []string{plugins.CapabilityConversation},
		MCP: &plugins.MCPConfig{
			URL:       srv.URL,
			Transport: "streamable-http",
			Exposure:  "all_devices",
		},
		Conversation: &plugins.ConversationConfig{
			Provider: "slack",
			ReadTool: "mcp__slacker__read_messages",
		},
	}}
	return srv, manifests
}

func TestTopicConversationBindingsMergeAndLifecycleEvents(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	ch, err := eng.store.UpsertChannel("work", "#work", "Work", "")
	if err != nil {
		t.Fatal(err)
	}

	tThread, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Thread Issue", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	tDM, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "DM Followup", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	tMergeDst, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Merged Dest", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Numeric TS comparison advances last_ts even across digit widths and emits topic.binding.upserted on initial bind.
	eng.bindTopicConversationContexts(tThread.ID, []TopicBinding{{
		Provider:    "slack",
		Account:     "work",
		ChannelID:   "C1",
		ChannelType: "channel",
		RootTS:      "99.9",
		LastTS:      "99.9",
		ReadTool:    "mcp__slacker__read_messages",
	}})
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: tThread.ID, Provider: "slack", Account: "work", ChannelID: "C1", RootTS: "99.9", LastTS: "100.2",
	}); err != nil {
		t.Fatal(err)
	}
	// Earlier TS should not regress last_ts.
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: tThread.ID, Provider: "slack", Account: "work", ChannelID: "C1", RootTS: "99.9", LastTS: "99.8",
	}); err != nil {
		t.Fatal(err)
	}
	bindings, err := eng.store.ListTopicBindings(tThread.ID)
	if err != nil || len(bindings) != 1 || bindings[0].LastTS != "100.2" || bindings[0].ReadTool != "mcp__slacker__read_messages" {
		t.Fatalf("expected last_ts=100.2 and read_tool preserved, got %+v (err=%v)", bindings, err)
	}

	matches, err := eng.store.FindOngoingTopicsByConversation("slack", "work", "C1", "99.9", "100.3")
	if err != nil || len(matches) != 1 || matches[0].TopicID != tThread.ID {
		t.Fatalf("expected thread reply to match tThread, got %+v (err=%v)", matches, err)
	}

	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: tDM.ID, Provider: "slack", Account: "work", ChannelID: "D1", ChannelType: "im", RootTS: "200.1", LastTS: "200.1",
	}); err != nil {
		t.Fatal(err)
	}
	dmMatches, err := eng.store.FindOngoingTopicsByConversation("slack", "work", "D1", "", "200.5")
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

	// Closing tMergeDst emits topic.binding.closed.
	done := TopicStatusDone
	if _, err := eng.UpdateChannelTopic(t.Context(), tMergeDst.ID, TopicPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	var sawUpsert, sawClose bool
	for _, ev := range deps.events {
		switch ev.Type {
		case "topic.binding.upserted":
			sawUpsert = true
		case "topic.binding.closed":
			sawClose = true
		}
	}
	if !sawUpsert || !sawClose {
		t.Fatalf("expected topic.binding.upserted and topic.binding.closed, got %+v", deps.events)
	}
}

func TestPendingBatchConversationDebounceCancelAndContext(t *testing.T) {
	t.Parallel()
	var seenPrompt string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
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
				Cards []struct {
					ID string `json:"id"`
				} `json:"cards"`
			}
			for _, m := range req.Messages {
				seenPrompt += "\n" + m.Content
				if m.Role == "user" {
					_ = json.Unmarshal([]byte(m.Content), &payload)
				}
			}
			decs := make([]map[string]any, 0, len(payload.Packets)+len(payload.Cards))
			for _, p := range payload.Packets {
				decs = append(decs, map[string]any{
					"digest_id": p.DigestID,
					"action":    "noise",
					"reason":    "Resolved by self reply",
				})
			}
			for _, c := range payload.Cards {
				decs = append(decs, map[string]any{
					"id":          c.ID,
					"action":      "handled",
					"channel":     "work",
					"triage_note": "Resolved by self reply",
				})
			}
			rawJSON, _ := json.Marshal(map[string]any{"decisions": decs})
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
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	// 1. Active DM briefing is auto-resolved when an opt-in recovery rule matches a self resolution reaction.
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID: "optin-dm-recovery", Position: 10, Name: "Resolve DM on Self Reaction", Enabled: true, Origin: TriageRuleOriginUser,
		MatchExpr: `has_active_briefing && conv_signal in ["resolved", "completed"]`, Action: TriageRuleActionResolveBriefing,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-alice-dm", ChannelID: "work", TraceKey: "conv:slack:work:d1:d1",
		Category: "slack", Subject: "slack:work:D1:100.1", Severity: "warn",
		State: BriefingStateActive, Urgency: "action", Headline: "DM from Alice",
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	evRes := events.Event{
		ID: 2, Type: "slack.reaction", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:D1:100.1",
		Payload: makeConvPayload("slack", "work", "D1", "im", "", "100.1", "100.1", "reaction", map[string]any{"is_self": true, "is_resolution": true, "reaction": "white_check_mark"}),
	}
	eng.handleBusEventAt(t.Context(), evRes, t0.Add(10*time.Second))
	eng.RunTriageSweep(t.Context(), t0.Add(20*time.Second), TriageSweepOptions{Force: true})
	if openCnt := eng.store.CountActiveBriefingItems(""); openCnt != 0 {
		t.Fatalf("expected active DM briefing resolved by self resolution reaction, got %d", openCnt)
	}

	// 2. DM + self reply coalesce/flow into Triage sweep, seeing both DM and self reply and resolving via Triage.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 3, Type: "slack.dm", Severity: "warn", Source: "plugin:slacker",
		Subject: "slack:work:D2:200.1", Title: "DM from Bob", Summary: "Can you approve?",
		Payload: makeConvPayload("slack", "work", "D2", "im", "", "200.1", "200.1", "dm", map[string]any{"is_dm": true}),
	}, t0.Add(30*time.Second))
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 4, Type: "slack.self", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:D2:200.2", Summary: "Approved!",
		Payload: makeConvPayload("slack", "work", "D2", "im", "", "200.1", "200.2", "self", map[string]any{"is_self": true}),
	}, t0.Add(35*time.Second))
	st := eng.RunTriageSweep(t.Context(), t0.Add(3*time.Minute), TriageSweepOptions{Force: true})
	if st.HandledCount == 0 && st.NoiseCount == 0 {
		t.Fatalf("expected triage sweep to resolve or handle packet, got %+v", st)
	}
	if !strings.Contains(seenPrompt, "DM from Bob") || !strings.Contains(seenPrompt, "Approved!") {
		t.Fatalf("expected Triage prompt to see DM and self reply, got: %s", seenPrompt)
	}
	queued, _ := eng.store.ListInbox("queued", 10)
	if len(queued) != 0 {
		t.Fatalf("expected handled decision to enqueue 0 inbox items, got %+v", queued)
	}
}

func TestConversationTopicResolutionDeterministicAndSystem1(t *testing.T) {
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

	_, manifests := startTestConversationReadMCPServer(t, func(args map[string]any) map[string]any {
		return map[string]any{
			"account":    "work",
			"channel_id": args["channel"],
			"thread_ts":  args["thread_ts"],
			"messages": []map[string]any{
				{"author_name": "Alice", "ts": "100.1", "text": "Need review on PR #5"},
				{"author_name": "Me", "ts": "100.2", "text": "Looked at it"},
			},
		}
	})

	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{Plugins: manifests}, nil
	})
	if err := eng.ReloadPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ch, _ := eng.store.UpsertChannel("work", "#work", "Work", "")
	makeBoundTopic := func(title, channelID, channelType, rootTS, threadTS string) Topic {
		top, err := eng.store.CreateTopic(Topic{
			ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: title, Status: TopicStatusOngoing, NeedsUser: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.store.UpsertTopicBinding(TopicBinding{
			TopicID: top.ID, Provider: "slack", Account: "work", ChannelID: channelID, ChannelType: channelType,
			ThreadTS: threadTS, RootTS: rootTS, LastTS: rootTS, ReadTool: "mcp__slacker__read_messages",
		}); err != nil {
			t.Fatal(err)
		}
		return top
	}

	// 1. Deterministic close on self :white_check_mark: reaction.
	topReact := makeBoundTopic("React Close", "D10", "im", "10.1", "")
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 101, Type: "slack.reaction", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:D10:10.1",
		Payload: makeConvPayload("slack", "work", "D10", "im", "", "10.1", "10.1", "reaction", map[string]any{"is_self": true, "is_resolution": true, "reaction": "white_check_mark"}),
	})
	gotReact, _ := eng.store.GetTopic(topReact.ID)
	if gotReact.Status != TopicStatusDone || gotReact.NeedsUser {
		t.Fatalf("expected deterministic reaction close, got %+v", gotReact)
	}

	// 2. Deterministic close on triggering message deletion.
	topDel := makeBoundTopic("Delete Close", "C11", "channel", "20.1", "20.1")
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 102, Type: "slack.message_deleted", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:C11:20.1",
		Payload: makeConvPayload("slack", "work", "C11", "channel", "20.1", "20.1", "20.1", "message_deleted", nil),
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
		ID: 103, Type: "slack.reply", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:C12:30.1", Summary: "Thanks, merged!",
		Payload: makeConvPayload("slack", "work", "C12", "channel", "30.1", "30.1", "30.2", "reply", nil),
	})
	gotSysRes, _ := eng.store.GetTopic(topSysRes.ID)
	if gotSysRes.Status != TopicStatusDone || gotSysRes.NeedsUser {
		t.Fatalf("expected System-1 resolved to close topic, got %+v", gotSysRes)
	}
	resMsgs, _ := eng.store.ListMessagesByTopic(ch.ID, topSysRes.ID, 5)
	if len(resMsgs) == 0 || resMsgs[len(resMsgs)-1].Source != "conversation_resolution" {
		t.Fatalf("expected silent conversation_resolution note, got %+v", resMsgs)
	}

	// 4. System-1 high-confidence waiting_other -> keeps ongoing, clears needs_user.
	topWait := makeBoundTopic("System1 Waiting", "D13", "im", "40.1", "")
	nextValue = "waiting_other"
	nextProbs = map[string]float64{"resolved": 0.05, "waiting_other": 0.85, "still_needs_user": 0.05, "ambiguous": 0.05}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 104, Type: "slack.self", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:D13:40.2", Summary: "Can you share the logs?",
		Payload: makeConvPayload("slack", "work", "D13", "im", "", "40.2", "40.2", "self", map[string]any{"is_self": true}),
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
		ID: 105, Type: "slack.reply", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:C14:50.1", Summary: "Ping, still waiting on your review",
		Payload: makeConvPayload("slack", "work", "C14", "channel", "50.1", "50.1", "50.2", "reply", nil),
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
		ID: 106, Type: "slack.reply", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:C15:60.1", Summary: "Maybe done, checking one more thing",
		Payload: makeConvPayload("slack", "work", "C15", "channel", "60.1", "60.1", "60.2", "reply", nil),
	}
	eng.HandleBusEvent(t.Context(), ambigEv)
	eng.HandleBusEvent(t.Context(), ambigEv)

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

func TestBriefingDigestReconcilesLiveConversationTopics(t *testing.T) {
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

	_, manifests := startTestConversationReadMCPServer(t, func(args map[string]any) map[string]any {
		return map[string]any{
			"account":    "work",
			"channel_id": args["channel"],
			"thread_ts":  args["thread_ts"],
			"messages": []map[string]any{
				{"author_name": "Alice", "ts": "300.1", "text": "Can you restart staging?"},
				{"author_name": "Me", "ts": "300.2", "text": "Restarted, all green now!", "reactions": []map[string]any{{"name": "white_check_mark", "count": 1}}},
			},
		}
	})

	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{Plugins: manifests}, nil
	})
	if err := eng.ReloadPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ch, _ := eng.store.UpsertChannel("work", "#work", "Work", "")
	top, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Staging Restart DM", Status: TopicStatusOngoing, NeedsUser: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: top.ID, Provider: "slack", Account: "work", ChannelID: "D88", ChannelType: "im", RootTS: "300.1", LastTS: "300.1",
	}); err != nil {
		t.Fatal(err)
	}

	if openOpsTopics, err := eng.store.ListNeedsUserTopics("", 12); err == nil {
		_ = eng.reconcileOpenOpsTopics(t.Context(), openOpsTopics)
	}
	reloaded, _ := eng.store.GetTopic(top.ID)
	if reloaded.Status != TopicStatusDone || reloaded.NeedsUser {
		t.Fatalf("expected pre-triage reconciliation to close topic, got %+v", reloaded)
	}
}

func TestTopicResolveToolPreventsNeedsUserReflag(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, _ := eng.store.UpsertChannel("work", "#work", "Work", "")
	top, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Conversation Escalation", Status: TopicStatusOngoing, NeedsUser: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	var topicResolved bool
	tctx := &toolExecContext{
		ChannelID: ch.ID, TopicID: top.ID, Source: "event_batch", Config: eng.Config(),
		Widgets: &[]WidgetPayload{}, TopicResolved: &topicResolved,
	}
	out, err := eng.executeTool(t.Context(), ToolCall{
		ID: "tr-1", Type: "function",
		Function: ToolCallFunction{
			Name:      "topic_resolve",
			Arguments: `{"status":"done","reason":"Already answered"}`,
		},
	}, tctx)
	if err != nil || !strings.Contains(out, `"status":"done"`) || !topicResolved {
		t.Fatalf("expected topic_resolve to close topic and set TopicResolved=true, out=%s err=%v resolved=%v", out, err, topicResolved)
	}

	opts := turnOptions{
		TopicID: top.ID, TriggerSource: "event_batch", ProactiveDecision: "suggest", TopicResolvedInTurn: topicResolved,
	}
	if err := eng.finishTurnSuccess(t.Context(), eng.Config(), ch, "test/model", "Resolved.", StreamUsage{}, nil, opts); err != nil {
		t.Fatal(err)
	}
	reloaded, _ := eng.store.GetTopic(top.ID)
	if reloaded.Status != TopicStatusDone || reloaded.NeedsUser {
		t.Fatalf("expected finishTurnSuccess not to re-flag resolved topic, got %+v", reloaded)
	}
	if shouldSendDiscordPingForTurnCore(DiscordConfig{}, EventsConfig{}, opts, "Resolved", nil, false, time.Now(), false) {
		t.Fatal("expected resolved turn not to ping Discord")
	}
	if shouldIncludeDiscordDismiss(opts) {
		t.Fatal("expected resolved turn not to include Discord Dismiss button")
	}
}

func TestConversationSplitProbabilityAndAmbiguityCooldown(t *testing.T) {
	t.Parallel()
	var nextValue string
	var nextProbs map[string]float64
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"resolution": map[string]any{
						"type": "choice", "choice": nextValue, "probabilities": nextProbs,
					},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer llmSrv.Close()

	_, manifests := startTestConversationReadMCPServer(t, func(_ map[string]any) map[string]any {
		return map[string]any{"messages": []map[string]any{{"ts": "10.2", "text": "Done!"}}}
	})

	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{Plugins: manifests}, nil
	})
	_ = eng.ReloadPlugins(t.Context())
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	ch, _ := eng.store.UpsertChannel("work", "#work", "Work", "")

	// 1. Split probability mass resolves without escalating.
	topSplit, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Split Prob", Status: TopicStatusOngoing, NeedsUser: true})
	_ = eng.store.UpsertTopicBinding(TopicBinding{TopicID: topSplit.ID, Provider: "slack", Account: "work", ChannelID: "C91", ChannelType: "channel", ThreadTS: "10.1", RootTS: "10.1", LastTS: "10.1"})
	nextValue = "resolved"
	nextProbs = map[string]float64{"resolved": 0.47, "waiting_other": 0.30, "still_needs_user": 0.13, "ambiguous": 0.10}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 201, Type: "slack.reply", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:C91:10.1", Summary: "Done",
		Payload: makeConvPayload("slack", "work", "C91", "channel", "10.1", "10.1", "10.2", "reply", nil),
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
			ID: int64(210 + i), Type: "slack.reply", Severity: "info", Source: "plugin:slacker",
			Subject: "slack:work:C92:20.1", Summary: "Checking",
			Payload: makeConvPayload("slack", "work", "C92", "channel", "20.1", "20.1", ts, "reply", nil),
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

func TestConversationSelfFallbackAckEmojisAndLastReadClear(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	var mu sync.Mutex
	var lastReadResp string
	_, manifests := startTestConversationReadMCPServer(t, func(args map[string]any) map[string]any {
		mu.Lock()
		lr := lastReadResp
		mu.Unlock()
		return map[string]any{
			"account":    "work",
			"channel_id": args["channel"],
			"thread_ts":  args["thread_ts"],
			"last_read":  lr,
			"messages":   []map[string]any{{"ts": "100.1", "text": "Can you check this?"}},
		}
	})

	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{Plugins: manifests}, nil
	})
	_ = eng.ReloadPlugins(t.Context())
	ch, _ := eng.store.UpsertChannel("work", "#work", "Work", "")

	// 1. self reply clears NeedsUser even when System-1 API key is unconfigured.
	topSelf, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Self Fallback", Status: TopicStatusOngoing, NeedsUser: true,
	})
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: topSelf.ID, Provider: "slack", Account: "work", ChannelID: "D77", ChannelType: "im", RootTS: "50.1", LastTS: "50.1",
	})
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 301, Type: "slack.self", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:work:D77:50.2",
		Payload: makeConvPayload("slack", "work", "D77", "im", "", "50.2", "50.2", "self", map[string]any{"is_self": true}),
	})
	gotSelf, _ := eng.store.GetTopic(topSelf.ID)
	if gotSelf.NeedsUser || gotSelf.Status != TopicStatusOngoing {
		t.Fatalf("expected self signal without System-1 to clear NeedsUser, got %+v", gotSelf)
	}

	// 2. Ack emojis (+1, thumbsup, ok_hand) deterministically close bound topics.
	for i, emoji := range []string{"+1", "thumbsup", "ok_hand"} {
		topAck, _ := eng.store.CreateTopic(Topic{
			ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Ack " + emoji, Status: TopicStatusOngoing, NeedsUser: true,
		})
		ts := "60." + string(rune('1'+i))
		_ = eng.store.UpsertTopicBinding(TopicBinding{
			TopicID: topAck.ID, Provider: "slack", Account: "work", ChannelID: "C77", ChannelType: "channel", RootTS: ts, LastTS: ts,
		})
		eng.HandleBusEvent(t.Context(), events.Event{
			ID: int64(310 + i), Type: "slack.reaction", Severity: "info", Source: "plugin:slacker",
			Subject: "slack:work:C77:" + ts,
			Payload: makeConvPayload("slack", "work", "C77", "channel", "", ts, ts, "reaction", map[string]any{"is_self": true, "is_resolution": true, "reaction": emoji}),
		})
		gotAck, _ := eng.store.GetTopic(topAck.ID)
		if gotAck.Status != TopicStatusDone || gotAck.NeedsUser {
			t.Fatalf("expected %s reaction to close topic, got %+v", emoji, gotAck)
		}
	}

	// 3. last_read reconciliation clears NeedsUser when topic is >=30m old and caught up.
	mu.Lock()
	lastReadResp = "100.5"
	mu.Unlock()
	topOldRead, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Caught up old", Status: TopicStatusOngoing, NeedsUser: true,
		UpdatedAt: now.Add(-45 * time.Minute).Format(time.RFC3339),
	})
	bOld := TopicBinding{
		TopicID: topOldRead.ID, Provider: "slack", Account: "work", ChannelID: "C88", ChannelType: "channel", RootTS: "100.1", LastTS: "100.1",
	}
	_ = eng.store.UpsertTopicBinding(bOld)
	eng.reconcileConversationTopicBinding(t.Context(), bOld)
	gotOldRead, _ := eng.store.GetTopic(topOldRead.ID)
	if gotOldRead.NeedsUser {
		t.Fatalf("expected caught-up >=30m topic to clear NeedsUser, got %+v", gotOldRead)
	}

	// Fresh (<30m) topic must stay NeedsUser=true even if last_read >= LastTS.
	topFreshRead, _ := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Caught up fresh", Status: TopicStatusOngoing, NeedsUser: true,
		UpdatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
	})
	bFresh := TopicBinding{
		TopicID: topFreshRead.ID, Provider: "slack", Account: "work", ChannelID: "C89", ChannelType: "channel", RootTS: "100.1", LastTS: "100.1",
	}
	_ = eng.store.UpsertTopicBinding(bFresh)
	eng.reconcileConversationTopicBinding(t.Context(), bFresh)
	gotFreshRead, _ := eng.store.GetTopic(topFreshRead.ID)
	if !gotFreshRead.NeedsUser {
		t.Fatalf("expected fresh <30m topic to keep NeedsUser=true, got %+v", gotFreshRead)
	}
}

func TestConversationDelegationRoutingTrustAndImmediateWake(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.AutoApprove = true
	cfg.Events.ChannelRoutes = []EventChannelRoute{
		{EventPrefix: "slack.", Source: "plugin:slacker", ChannelID: "work"},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	workCh, err := eng.store.UpsertChannel("work", "Work", "Work triage", "")
	if err != nil {
		t.Fatal(err)
	}

	delegPayload := makeConvPayload("slack", "work", "C55", "channel", "", "800.1", "800.1", "delegation", map[string]any{
		"channel_name":          "eng-ops",
		"is_self":               true,
		"is_mention":            true,
		"is_delegation":         true,
		"authorized_delegation": true,
		"read_tool":             "mcp__slacker__read_messages",
		"send_tool":             "mcp__slacker__send_message",
	})
	delegPayload["origin_plugin"] = "slacker"
	delegPayload["stream_source"] = "events"
	delegPayload["reply_thread_ts"] = "800.1"
	delegPayload["request"] = "check staging deploy"

	deleg1 := events.Event{
		ID: 401, Type: "slack.delegation", Severity: "warn", Source: "plugin:slacker", Actor: "UADMIN",
		Subject: "slack:work:C55:800.1", Title: "Slack bot delegation in #eng-ops (work)",
		Summary: "<@UBOT> check staging deploy", Payload: delegPayload,
	}
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID: "user-delegation-escalate", Position: 15, Name: "Authorized Delegation Escalate", Enabled: true, Origin: TriageRuleOriginUser,
		MatchExpr: `type == "slack.delegation"`, Action: TriageRuleActionEscalateTopic,
		ActionParams: TriageRuleActionParams{Priority: 85, NotifyMode: "notify"},
	}); err != nil {
		t.Fatal(err)
	}
	eng.HandleBusEvent(t.Context(), deleg1)
	if cnt := eng.store.CountPendingDigests(); cnt != 1 {
		t.Fatalf("expected delegation packet staged in assistant_digests, got pending=%d", cnt)
	}
	eng.RunTriageSweep(t.Context(), time.Now().UTC().Add(time.Minute), TriageSweepOptions{Force: true})

	inbox, err := eng.store.ListInbox("queued", 10)
	if err != nil || len(inbox) != 1 {
		t.Fatalf("expected 1 queued inbox item after triage escalation, got %+v err=%v", inbox, err)
	}
	if inbox[0].ChannelID != "work" || inbox[0].Source != "conversation_delegation" {
		t.Fatalf("expected #work source=conversation_delegation, got %+v", inbox[0])
	}
	if !strings.Contains(inbox[0].PayloadJSON, `"untrusted_event":false`) ||
		!strings.Contains(inbox[0].PayloadJSON, `"conversation_bindings"`) ||
		!strings.Contains(inbox[0].PayloadJSON, "check staging deploy") ||
		!strings.Contains(inbox[0].PayloadJSON, "mcp__slacker__send_message") {
		t.Fatalf("unexpected conversation_delegation payload: %s", inbox[0].PayloadJSON)
	}

	// Bind an ongoing topic on thread 900.1 and send delegation -> resumes bound topic via binding match.
	boundTop, err := eng.store.CreateTopic(Topic{
		ChannelID: workCh.ID, ContextEpoch: workCh.ContextEpoch, Title: "Staging Deploy", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertTopicBinding(TopicBinding{
		TopicID: boundTop.ID, Provider: "slack", Account: "work", ChannelID: "C55", ChannelType: "channel", ThreadTS: "900.1", RootTS: "900.1", LastTS: "900.1",
	}); err != nil {
		t.Fatal(err)
	}
	deleg2 := deleg1
	deleg2.ID = 402
	deleg2.Subject = "slack:work:C55:900.2"
	deleg2.Payload = makeConvPayload("slack", "work", "C55", "channel", "900.1", "900.1", "900.2", "delegation", map[string]any{
		"channel_name": "eng-ops", "is_self": true, "is_delegation": true, "authorized_delegation": true,
		"read_tool": "mcp__slacker__read_messages", "send_tool": "mcp__slacker__send_message",
	})
	deleg2.Payload["origin_plugin"] = "slacker"
	deleg2.Payload["stream_source"] = "events"
	deleg2.Payload["reply_thread_ts"] = "900.1"
	deleg2.Payload["request"] = "also check logs"
	eng.HandleBusEvent(t.Context(), deleg2)
	eng.RunTriageSweep(t.Context(), time.Now().UTC().Add(2*time.Minute), TriageSweepOptions{Force: true})
	inbox2, _ := eng.store.ListInbox("queued", 10)
	if len(inbox2) != 2 || inbox2[0].TopicID != boundTop.ID || inbox2[0].Source != "conversation_delegation" {
		t.Fatalf("expected second delegation to resume bound topic %s, got %+v", boundTop.ID, inbox2)
	}

	// Explicit untrusted rule downgrades source to "event" and wraps prompt.
	cfg2 := eng.Config()
	cfg2.Events.TrustRules = []EventTrustRule{{Source: "plugin:slacker", Type: "slack.delegation", Trust: "untrusted"}}
	if _, err := eng.UpdateConfig(cfg2, false); err != nil {
		t.Fatal(err)
	}
	deleg3 := deleg1
	deleg3.ID = 403
	deleg3.Subject = "slack:work:C56:900.1"
	deleg3.Payload = makeConvPayload("slack", "work", "C56", "channel", "", "900.1", "900.1", "delegation", map[string]any{
		"is_self": true, "is_delegation": true, "authorized_delegation": true,
	})
	deleg3.Payload["origin_plugin"] = "slacker"
	deleg3.Payload["stream_source"] = "events"
	deleg3.Payload["request"] = "untrusted request"
	eng.HandleBusEvent(t.Context(), deleg3)
	eng.RunTriageSweep(t.Context(), time.Now().UTC().Add(3*time.Minute), TriageSweepOptions{Force: true})
	inbox3, _ := eng.store.ListInbox("queued", 10)
	if len(inbox3) != 3 || inbox3[0].Source != "event" || !strings.Contains(inbox3[0].PayloadJSON, `"untrusted_event":true`) || !strings.Contains(inbox3[0].PayloadJSON, "untrusted_event_data") {
		t.Fatalf("expected untrusted downgrade for overridden delegation, got %+v", inbox3[0])
	}

	if isDirectChatSource("conversation_delegation") {
		t.Fatal("expected conversation_delegation not to be treated as direct chat for once-only host tools")
	}
	if isUntrustedEventTurn(&toolExecContext{Source: "conversation_delegation", UntrustedEvent: false, UntrustedEventSet: true}) {
		t.Fatal("expected trusted conversation_delegation turn not to be treated as untrusted")
	}
	if !eng.effectiveCtxAutoApprove(eng.Config(), &toolExecContext{Source: "conversation_delegation", UntrustedEvent: false, UntrustedEventSet: true}) {
		t.Fatalf("expected effectiveCtxAutoApprove=true for trusted conversation_delegation when AutoApprove=true")
	}
}

func TestConversationReconcileAmbiguityRoutesThroughHandleBusEvent(t *testing.T) {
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

	_, manifests := startTestConversationReadMCPServer(t, func(args map[string]any) map[string]any {
		return map[string]any{
			"account":    "work",
			"channel_id": args["channel"],
			"thread_ts":  args["thread_ts"],
			"messages":   []map[string]any{{"user": "U9", "author_name": "Dana", "ts": "950.2", "text": "Maybe check tomorrow?"}},
		}
	})

	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.SetPluginLoader(func(_ context.Context) (PluginSnapshot, error) {
		return PluginSnapshot{Plugins: manifests}, nil
	})
	_ = eng.ReloadPlugins(t.Context())
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	workCh, _ := eng.store.UpsertChannel("work", "#work", "Work", "")
	top, err := eng.store.CreateTopic(Topic{
		ChannelID: workCh.ID, ContextEpoch: workCh.ContextEpoch,
		Title: "Ambiguous check", Status: TopicStatusOngoing, NeedsUser: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := TopicBinding{
		TopicID: top.ID, Provider: "slack", Account: "work", ChannelID: "C95", ChannelType: "channel",
		ThreadTS: "950.1", RootTS: "950.1", LastTS: "950.1", Subject: "slack:work:C95:950.1",
		ReadTool: "mcp__slacker__read_messages",
	}
	if err := eng.store.UpsertTopicBinding(binding); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID: "user-escalate-reconcile", Name: "Escalate ambiguous reconcile", Enabled: true, Origin: TriageRuleOriginUser,
		MatchExpr: `type == "conversation.reconcile_ambiguous"`, Action: TriageRuleActionEscalateTopic,
		ActionParams: TriageRuleActionParams{Priority: 80},
	}); err != nil {
		t.Fatal(err)
	}
	binding.LastTS = "950.1"
	_ = eng.store.UpsertTopicBinding(binding)
	eng.reconcileConversationTopicBinding(t.Context(), binding)
	eng.RunTriageSweep(t.Context(), time.Now().UTC().Add(time.Minute), TriageSweepOptions{Force: true})

	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].TopicID != top.ID || !strings.Contains(inbox[0].PayloadJSON, `"untrusted_event":true`) {
		t.Fatalf("expected conversation.reconcile_ambiguous to enqueue untrusted topic wake, got %+v", inbox)
	}
	evMsgs, _ := eng.store.ListMessages("events", 20)
	if !slices.ContainsFunc(evMsgs, func(m Message) bool { return strings.Contains(m.Content, "conversation.reconcile_ambiguous") }) {
		t.Fatalf("expected conversation.reconcile_ambiguous logged to #events, got %+v", evMsgs)
	}
}
