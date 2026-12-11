package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestResolveTurnRouteBackgroundSpendGuards(t *testing.T) {
	t.Parallel()
	var decisionCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			decisionCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"tier": map[string]any{"value": "frontier", "confidence": 0.99},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := DefaultConfig()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Models.DefaultChat = "thinkingmachines/inkling-2-small"
	cfg.Models.Fast = "anthropic/claude-haiku-5.5"
	cfg.Models.Heartbeat = "anthropic/claude-haiku-5.5"
	cfg.Models.Frontier = "openai/gpt-6.2-sol"

	// Channel configured with "auto" / frontier must NOT escalate automated background turns.
	chAuto := Channel{ID: "work", ContextEpoch: 1, Model: "auto"}
	for _, src := range []string{"event", "event_batch", "agent_watch", "notify_job", "timer"} {
		r := eng.resolveTurnRoute(t.Context(), cfg, chAuto, src, "check status", "", nil, nil, turnOptions{ProactiveDecision: "suggest"})
		if r.Model != cfg.Models.Fast {
			t.Fatalf("source=%s: expected Fast model %q, got %q", src, cfg.Models.Fast, r.Model)
		}
	}

	// Escalate / critical alerts on automated sources use DefaultChat rather than Fast.
	escRoute := eng.resolveTurnRoute(t.Context(), cfg, chAuto, "event_batch", "critical outage", "", nil, nil, turnOptions{ProactiveDecision: "escalate"})
	if escRoute.Model != cfg.Models.DefaultChat {
		t.Fatalf("expected escalate decision to use DefaultChat %q, got %q", cfg.Models.DefaultChat, escRoute.Model)
	}
	critRoute := eng.resolveTurnRoute(t.Context(), cfg, chAuto, "event", "critical outage", "", nil, nil, turnOptions{CriticalSystemAlert: true})
	if critRoute.Model != cfg.Models.DefaultChat {
		t.Fatalf("expected critical alert to use DefaultChat %q, got %q", cfg.Models.DefaultChat, critRoute.Model)
	}

	// Interactive handoff/delegation with ch.Model="auto" uses DefaultChat without calling decideLegacyTier.
	for _, src := range []string{"agent_handoff", "conversation_delegation"} {
		r := eng.resolveTurnRoute(t.Context(), cfg, chAuto, src, "handle handoff", "", nil, nil, turnOptions{})
		if r.Model != cfg.Models.DefaultChat {
			t.Fatalf("source=%s with auto channel: expected DefaultChat %q, got %q", src, cfg.Models.DefaultChat, r.Model)
		}
	}
	if decisionCalls != 0 {
		t.Fatalf("expected 0 legacy tier decision calls for background turns, got %d", decisionCalls)
	}
}

func TestPromptCachePrefixStableAcrossChannelsAndModes(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	_, _ = eng.store.UpsertChannel("work", "#work", "Work", "")
	chGeneral, err := eng.store.GetChannel("general")
	if err != nil || chGeneral == nil {
		t.Fatal(err)
	}
	chWork, err := eng.store.GetChannel("work")
	if err != nil || chWork == nil {
		t.Fatal(err)
	}
	tail := []Message{{Role: "user", Content: "check status"}}

	msgsGenSuggest := eng.buildPromptMessagesForTurn(t.Context(), *chGeneral, tail, DefaultAliases(), "", "", "event_batch", "suggest", "", false, true)
	msgsWorkQuiet := eng.buildPromptMessagesForTurn(t.Context(), *chWork, tail, DefaultAliases(), "", "", "event_batch", "quiet_prep", "", false, true)

	partsA, okA := msgsGenSuggest[0].Content.([]PromptPart)
	partsB, okB := msgsWorkQuiet[0].Content.([]PromptPart)
	if !okA || !okB || len(partsA) < 3 || len(partsA) != len(partsB) {
		t.Fatalf("expected >=3 prompt parts, got %d and %d", len(partsA), len(partsB))
	}
	if partsA[0].Text != partsB[0].Text || partsA[1].Text != partsB[1].Text {
		t.Fatalf("expected cached system prefix parts to be byte-identical across channels and proactive modes")
	}
	dynA := partsA[len(partsA)-1]
	dynB := partsB[len(partsB)-1]
	if dynA.CacheControl != nil || dynB.CacheControl != nil {
		t.Fatalf("expected trailing dynamic header to have nil CacheControl")
	}
	if !strings.Contains(dynA.Text, "Active channel: #general") || !strings.Contains(dynB.Text, "Active channel: #work") {
		t.Fatalf("expected Active channel in trailing dynamic header, got %q and %q", dynA.Text, dynB.Text)
	}
	if !strings.Contains(dynB.Text, "quiet_prep") || strings.Contains(dynA.Text, "quiet_prep") {
		t.Fatalf("expected proactive decision verbosity in trailing dynamic header only")
	}
}

func TestBuildChatRequestBodyAutomaticAnthropicCaching(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	msgs := []ChatMessage{
		{Role: "system", Content: []PromptPart{{Type: "text", Text: "sys", CacheControl: map[string]any{"type": "ephemeral"}}}},
		{Role: "user", Content: "hello"},
	}

	claudeStream := buildChatRequestBody(cfg, DefaultOpenRouterURL, "anthropic/claude-haiku-5.5", msgs, nil, true, 1024, false)
	if _, ok := claudeStream["cache_control"].(map[string]any); !ok {
		t.Fatalf("expected top-level cache_control for streaming Anthropic model, got %+v", claudeStream["cache_control"])
	}
	sentMsgs, ok := claudeStream["messages"].([]ChatMessage)
	if !ok || sentMsgs[1].Content != "hello" {
		t.Fatalf("expected plain string message content preserved, got %+v", claudeStream["messages"])
	}

	claudeNonStream := buildChatRequestBody(cfg, DefaultOpenRouterURL, "anthropic/claude-haiku-5.5", msgs, nil, false, 1024, false)
	if _, exists := claudeNonStream["cache_control"]; exists {
		t.Fatalf("expected non-streaming call to omit top-level cache_control")
	}

	otherModel := buildChatRequestBody(cfg, DefaultOpenRouterURL, "thinkingmachines/inkling-2-small", msgs, nil, true, 1024, false)
	if _, exists := otherModel["cache_control"]; exists {
		t.Fatalf("expected non-Anthropic model to omit top-level cache_control")
	}

	localModel := buildChatRequestBody(cfg, DefaultLocalLLMURL, "qwen3:8b", msgs, nil, true, 1024, true)
	if _, exists := localModel["cache_control"]; exists {
		t.Fatalf("expected local model to omit top-level cache_control")
	}
}

func TestBackgroundTurnRoundLimitAndSynthesis(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	vaultDir := filepath.Join(tmp, "vault")
	v, err := OpenVault(vaultDir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= defaultBackgroundMaxToolRounds; i++ {
		if _, err := v.WriteFile(fmt.Sprintf("Inbox/check-%d.md", i), fmt.Sprintf("status=ok-%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var roundTools []int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Tools []ToolSpec `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		roundTools = append(roundTools, len(req.Tools))
		callIdx := len(roundTools)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if callIdx <= defaultBackgroundMaxToolRounds {
			chunk, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    fmt.Sprintf("call_vault_%d", callIdx),
							"type":  "function",
							"function": map[string]any{
								"name":      "vault_read",
								"arguments": fmt.Sprintf("{\"path\":\"Inbox/check-%d.md\"}", callIdx),
							},
						}},
					},
				}},
			})
			_, _ = w.Write([]byte("data: " + string(chunk) + "\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		chunk, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{
				"delta": map[string]any{"content": "Synthesized summary after tool cap."},
			}},
		})
		_, _ = w.Write([]byte("data: " + string(chunk) + "\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer llmSrv.Close()

	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	if got := eng.effectiveMaxToolRoundsForTurn("event_batch", "fyi"); got != 1 {
		t.Fatalf("expected fyi round limit=1, got %d", got)
	}
	if got := eng.effectiveMaxToolRoundsForTurn("event_batch", "quiet_prep"); got != defaultQuietPrepMaxToolRounds {
		t.Fatalf("expected quiet_prep round limit=%d, got %d", defaultQuietPrepMaxToolRounds, got)
	}
	if got := eng.effectiveMaxToolRoundsForTurn("event_batch", "suggest"); got != defaultBackgroundMaxToolRounds {
		t.Fatalf("expected event_batch round limit=%d, got %d", defaultBackgroundMaxToolRounds, got)
	}
	if got := eng.effectiveMaxToolRoundsForTurn("agent_handoff", ""); got != defaultDelegatedMaxToolRounds {
		t.Fatalf("expected agent_handoff round limit=%d, got %d", defaultDelegatedMaxToolRounds, got)
	}
	if got := eng.effectiveMaxToolRoundsForTurn("chat", ""); got != maxToolRounds {
		t.Fatalf("expected chat round limit=%d, got %d", maxToolRounds, got)
	}

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.AutoApprove = true
	cfg.Sandbox.CodeMode = CodeModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	inboxEv, _, err := eng.store.EnqueueInboxTopic("general", "", "event_batch", "cap-test-1", map[string]any{
		"prompt":   "Investigate batch",
		"decision": "suggest",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := eng.store.ClaimNextInbox()
	if err != nil || claimed == nil || claimed.ID != inboxEv.ID {
		t.Fatalf("expected claimed inbox %d, got %+v err=%v", inboxEv.ID, claimed, err)
	}
	if err := eng.processInboxEvent(t.Context(), *claimed); err != nil {
		t.Fatalf("processInboxEvent failed: %v", err)
	}

	mu.Lock()
	gotTools := append([]int(nil), roundTools...)
	mu.Unlock()
	if len(gotTools) != defaultBackgroundMaxToolRounds+1 {
		t.Fatalf("expected %d tool rounds + 1 synthesis call, got %d (%v)", defaultBackgroundMaxToolRounds, len(gotTools), gotTools)
	}
	if gotTools[len(gotTools)-1] != 0 {
		t.Fatalf("expected final synthesis call to omit tools, got %d tools", gotTools[len(gotTools)-1])
	}

	msgs, _ := eng.store.ListMessages("general", 10)
	if len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Content, "Synthesized summary after tool cap.") {
		t.Fatalf("expected synthesized summary posted to #general, got %+v", msgs)
	}
	for _, w := range msgs[len(msgs)-1].Widgets {
		if w.Kind == "choices" && w.Title == "Resume" {
			t.Fatalf("expected no Resume/Continue widget on completed background synthesis turn")
		}
	}
	var runStatus string
	if err := eng.store.db.QueryRow(`SELECT status FROM assistant_runs WHERE inbox_event_id = ?`, inboxEv.ID).Scan(&runStatus); err != nil || runStatus != RunStatusCompleted {
		t.Fatalf("expected completed run status, got %q err=%v", runStatus, err)
	}

	// Verify loadTurnTail bounds background tails to 12 vs 40 for chat.
	ch, _ := eng.store.GetChannel("general")
	top, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: ch.ContextEpoch, Title: "Tail check"})
	for range 20 {
		_, _ = eng.store.AppendMessage(Message{ChannelID: "general", ContextEpoch: ch.ContextEpoch, TopicID: top.ID, Role: "user", Content: "m"})
	}
	bgTail, _, err := eng.loadTurnTail(*ch, "event_batch", turnOptions{TopicID: top.ID}, nil)
	if err != nil || len(bgTail) != 12 {
		t.Fatalf("expected background tail length=12, got %d err=%v", len(bgTail), err)
	}
	chatTail, _, err := eng.loadTurnTail(*ch, "chat", turnOptions{TopicID: top.ID}, nil)
	if err != nil || len(chatTail) != 20 {
		t.Fatalf("expected chat tail length=20 (cap 40), got %d err=%v", len(chatTail), err)
	}
}
