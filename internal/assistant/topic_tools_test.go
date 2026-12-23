package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAssistantTopicToolsListReadMergeUpdateResolveAndHeader(t *testing.T) {
	tmp := t.TempDir()
	eng, err := Open(tmp+"/assistant.db", tmp+"/assistant.json", tmp+"/vault", &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	_, _ = eng.store.UpsertChannel("work", "#work", "Work", "")
	genTop, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "DNS Setup", Slug: "dns-setup"})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: genTop.ID, Role: "user", Content: "Check DNS"})
	workAlert1, _ := eng.store.CreateTopic(Topic{ChannelID: "work", ContextEpoch: 1, Title: "API 500 Alert", Slug: "api-500", NeedsUser: true})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "work", ContextEpoch: 1, TopicID: workAlert1.ID, Role: "assistant", Content: "API 500 spike"})
	workAlert2, _ := eng.store.CreateTopic(Topic{ChannelID: "work", ContextEpoch: 1, Title: "DB Timeout Alert", Slug: "db-timeout", NeedsUser: true})
	_, _ = eng.store.AppendMessage(Message{ChannelID: "work", ContextEpoch: 1, TopicID: workAlert2.ID, Role: "assistant", Content: "DB pool exhausted"})

	// Dynamic per-turn topic context line summarizes channel counts without leaking sibling titles.
	chGen, _ := eng.store.GetChannel("general")
	hdr := eng.buildTurnTopicContextLine(*chGen, genTop.ID)
	if !strings.Contains(hdr, "$dns-setup") || !strings.Contains(hdr, "#work: 2 (2 needs_user)") || strings.Contains(hdr, "API 500 Alert") {
		t.Fatalf("unexpected topic context header: %s", hdr)
	}

	// topic_list across all channels + needs_user filter.
	listOut, err := eng.dispatchTopicTool(t.Context(), "topic_list", map[string]any{"needs_user": true}, &toolExecContext{ChannelID: "general", TopicID: genTop.ID})
	if err != nil {
		t.Fatalf("topic_list failed: %v", err)
	}
	listMap := listOut.(map[string]any)
	if listMap["count"] != 2 {
		t.Fatalf("expected 2 needs_user topics across channels, got %+v", listMap)
	}

	// topic_read by $slug across channels.
	readOut, err := eng.dispatchTopicTool(t.Context(), "topic_read", map[string]any{"topic_id": "$api-500"}, &toolExecContext{ChannelID: "general", TopicID: genTop.ID})
	if err != nil {
		t.Fatalf("topic_read failed: %v", err)
	}
	readMap := readOut.(map[string]any)
	if msgs, ok := readMap["messages"].([]map[string]any); !ok || len(msgs) != 1 {
		t.Fatalf("expected 1 message from topic_read, got %+v", readMap)
	}

	// Untrusted event turn cannot call topic_merge or topic_update.
	if _, err := eng.dispatchTopicTool(t.Context(), "topic_merge", map[string]any{
		"source_topic_ids": []any{workAlert1.ID},
		"target_topic_id":  genTop.ID,
	}, &toolExecContext{UntrustedEvent: true}); err == nil {
		t.Fatal("expected topic_merge rejected on UntrustedEvent turn")
	}
	if _, err := eng.dispatchTopicTool(t.Context(), "topic_update", map[string]any{"title": "Hijacked"}, &toolExecContext{TopicID: genTop.ID, UntrustedEvent: true}); err == nil {
		t.Fatal("expected topic_update rejected on UntrustedEvent turn")
	}

	// topic_merge returns absorbed digest inline and sets ReboundTopic if active topic was merged.
	var rebound *Topic
	mergeOut, err := eng.dispatchTopicTool(t.Context(), "topic_merge", map[string]any{
		"source_topic_ids": []any{workAlert1.ID, "$db-timeout"},
		"target_topic_id":  genTop.ID,
		"title":            "Alert Sweep",
		"reason":           "fix all alerts",
	}, &toolExecContext{ChannelID: "work", TopicID: workAlert1.ID, ReboundTopic: &rebound})
	if err != nil {
		t.Fatalf("topic_merge failed: %v", err)
	}
	mergeMap := mergeOut.(map[string]any)
	if mergeMap["merged_count"] != 2 || rebound == nil || rebound.ID != genTop.ID {
		t.Fatalf("unexpected topic_merge result=%+v rebound=%+v", mergeMap, rebound)
	}
	absorbed := mergeMap["absorbed"].([]map[string]any)
	if len(absorbed) != 2 {
		t.Fatalf("expected 2 absorbed digests, got %+v", absorbed)
	}

	// topic_update moves topic to #work and renames.
	if _, err := eng.dispatchTopicTool(t.Context(), "topic_update", map[string]any{
		"topic_id":   genTop.ID,
		"channel_id": "work",
		"title":      "Work Alert Sweep",
		"pinned":     true,
	}, &toolExecContext{ChannelID: "general", TopicID: genTop.ID}); err != nil {
		t.Fatalf("topic_update failed: %v", err)
	}
	updated, _ := eng.store.GetTopic(genTop.ID)
	if updated.ChannelID != "work" || updated.Title != "Work Alert Sweep" || !updated.Pinned {
		t.Fatalf("unexpected updated topic: %+v", updated)
	}

	// Batch topic_resolve marks done.
	resOut, err := eng.dispatchTopicTool(t.Context(), "topic_resolve", map[string]any{
		"topic_ids": []any{genTop.ID},
		"status":    "done",
		"reason":    "all fixed",
	}, &toolExecContext{ChannelID: "work", TopicID: genTop.ID})
	if err != nil {
		t.Fatalf("topic_resolve failed: %v", err)
	}
	if m := resOut.(map[string]any); m["status"] != TopicStatusDone {
		t.Fatalf("expected status=done, got %+v", m)
	}
}

func TestTopicReassignRequeueSilentAbortAndGuards(t *testing.T) {
	var roundCalls atomic.Int32
	var mu sync.Mutex
	var seenTopics []string

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			var req struct {
				Questions []DecisionQuestion `json:"questions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			answers := map[string]any{}
			for _, q := range req.Questions {
				switch q.ID {
				case "target_topic":
					// Intentionally misroute initial user message into a new topic!
					answers[q.ID] = map[string]any{"type": "choice", "choice": "new_topic", "probs": map[string]float64{"new_topic": 0.90}}
				case "needs_frontier":
					answers[q.ID] = map[string]any{"type": "noul", "noul": 0.1}
				case "is_compound_multi_topic":
					answers[q.ID] = map[string]any{"type": "noul", "noul": 0.05}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		case "/chat/completions":
			var req struct {
				Stream   bool `json:"stream"`
				Messages []struct {
					Role    string `json:"role"`
					Content any    `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"KEEP"},"finish_reason":"stop"}]}`))
				return
			}
			lastUser := ""
			for _, v := range slices.Backward(req.Messages) {
				if v.Role == "user" {
					lastUser, _ = v.Content.(string)
					break
				}
			}
			mu.Lock()
			seenTopics = append(seenTopics, lastUser)
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			n := roundCalls.Add(1)
			if n == 1 {
				// Misrouted turn calls topic_reassign -> target existing topic $tokyo-trip.
				tc, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{{
						"delta": map[string]any{
							"tool_calls": []map[string]any{{
								"index": 0,
								"id":    "call_reassign_1",
								"type":  "function",
								"function": map[string]any{
									"name":      "topic_reassign",
									"arguments": `{"target_topic_id":"$tokyo-trip","reason":"belongs to Tokyo trip"}`,
								},
							}},
						},
					}},
				})
				_, _ = w.Write([]byte("data: " + string(tc) + "\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
				return
			}
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Reassigned reply: booked hotel!\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	eng := openMockTopicsEngine(t, mockLLM.URL)
	eng.Start(t.Context())
	defer eng.Stop()

	tokyo, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Tokyo Trip", Slug: "tokyo-trip"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, TopicID: tokyo.ID, Role: "user", Content: "Planning Tokyo trip"})

	// Send user message; Jev intentionally creates a wrong new topic, assistant calls topic_reassign -> requeues in $tokyo-trip.
	msg, _, err := eng.EnqueueUserMessage("general", "Actually check hotels near Shibuya too", "")
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	var finalReply string
	for time.Now().Before(deadline) {
		msgs, _ := eng.store.ListMessagesByTopic("general", tokyo.ID, 20)
		for _, m := range msgs {
			if m.Role == "assistant" && strings.Contains(m.Content, "booked hotel!") {
				finalReply = m.Content
				break
			}
		}
		if finalReply != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalReply == "" {
		t.Fatalf("expected reassigned turn to complete in target topic %s", tokyo.ID)
	}

	// Verify the temporary misrouted empty topic was deleted and only Tokyo Trip + no stray reply exist.
	topics, _ := eng.store.ListTopics("general", 1, true)
	if len(topics) != 1 || topics[0].ID != tokyo.ID {
		t.Fatalf("expected empty misrouted topic pruned leaving only %s, got %+v", tokyo.ID, topics)
	}
	movedMsg, _ := eng.store.GetMessageByID(msg.ID)
	if movedMsg.TopicID != tokyo.ID {
		t.Fatalf("expected user message moved to %s, got %+v", tokyo.ID, movedMsg)
	}

	// Unit-check topic_reassign guard rails: max 1 bounce, side effects ran, untrusted event.
	if _, err := eng.dispatchTopicTool(t.Context(), "topic_reassign", map[string]any{
		"new_topic": true, "reason": "loop",
	}, &toolExecContext{Source: "chat", ChannelID: "general", TopicID: tokyo.ID, UserMessageID: msg.ID, ReassignCount: 1}); err == nil {
		t.Fatal("expected ReassignCount>=1 rejected")
	}
	var se atomic.Bool
	se.Store(true)
	if _, err := eng.dispatchTopicTool(t.Context(), "topic_reassign", map[string]any{
		"new_topic": true, "reason": "late",
	}, &toolExecContext{Source: "chat", ChannelID: "general", TopicID: tokyo.ID, UserMessageID: msg.ID, HasSideEffects: &se}); err == nil {
		t.Fatal("expected topic_reassign rejected after side-effecting tool ran")
	}
	if _, err := eng.dispatchTopicTool(t.Context(), "topic_reassign", map[string]any{
		"new_topic": true, "reason": "untrusted",
	}, &toolExecContext{Source: "chat", ChannelID: "general", TopicID: tokyo.ID, UserMessageID: msg.ID, UntrustedEvent: true}); err == nil {
		t.Fatal("expected topic_reassign rejected on UntrustedEvent")
	}
}
