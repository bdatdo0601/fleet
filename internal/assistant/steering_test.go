package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openSteerTestEngine(t *testing.T, llmURL string, mcpURL string, routingMode string) *Engine {
	t.Helper()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = llmURL
	cfg.APIKey = "sk-test"
	cfg.AutoApprove = true
	cfg.Routing.Mode = routingMode
	if mcpURL != "" {
		cfg.MCPServers = []MCPServerConfig{{
			Name:           "probe",
			Transport:      "http",
			URL:            mcpURL,
			Enabled:        true,
			ApprovalPolicy: MCPApprovalPolicyNone,
		}}
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		eng.Stop()
		_ = eng.Close()
	})
	eng.Start(t.Context())
	return eng
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func findInboxEvent(eng *Engine, id int64) (InboxEvent, bool) {
	items, err := eng.Store().ListInbox("", 50)
	if err != nil {
		return InboxEvent{}, false
	}
	for _, it := range items {
		if it.ID == id {
			return it, true
		}
	}
	return InboxEvent{}, false
}

func TestTopicSteerToolRoundBoundary(t *testing.T) {
	t.Parallel()
	inTool := make(chan struct{})
	releaseTool := make(chan struct{})
	var closeInTool sync.Once

	mcpSrv := newTestMCPServer(t, func(_ string, _ map[string]any) (string, error) {
		closeInTool.Do(func() { close(inTool) })
		<-releaseTool
		return "probe-ok", nil
	})

	var llmCalls atomic.Int32
	var mu sync.Mutex
	var round2Msgs []map[string]any

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if isTopicRefineRequest(req.Messages) {
			writeTopicRefineSSE(w)
			return
		}
		n := llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			tcs := []map[string]any{
				{"index": 0, "id": "call_probe_1", "type": "function", "function": map[string]any{"name": "mcp__probe__ping", "arguments": `{}`}},
			}
			r1, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": tcs}}}})
			_, _ = w.Write([]byte("data: " + string(r1) + "\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		mu.Lock()
		round2Msgs = req.Messages
		mu.Unlock()
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"final-steered-tool-reply\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	eng := openSteerTestEngine(t, mockLLM.URL, mcpSrv.URL, RoutingModeOff)
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	top, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Probe", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "run probe", UserMessageOptions{TopicID: top.ID}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-inTool:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for round 1 tool call")
	}

	steerMsg, steerEv, err := eng.EnqueueUserMessageWithTopic("general", "focus on latency", UserMessageOptions{
		TopicID:      top.ID,
		DeliveryMode: DeliveryModeSteer,
	})
	if err != nil {
		t.Fatal(err)
	}

	close(releaseTool)
	waitForAssistantReply(t, eng, "general", "final-steered-tool-reply", 5*time.Second)

	mu.Lock()
	msgs := round2Msgs
	mu.Unlock()
	toolIdx, steerIdx := -1, -1
	for i, m := range msgs {
		role, _ := m["role"].(string)
		content, _ := m["content"].(string)
		if role == "tool" && strings.Contains(content, "probe-ok") {
			toolIdx = i
		}
		if role == "user" && strings.Contains(content, "focus on latency") {
			steerIdx = i
		}
	}
	if toolIdx < 0 || steerIdx != toolIdx+1 {
		t.Fatalf("expected steered user message right after tool result (toolIdx=%d steerIdx=%d), msgs=%+v", toolIdx, steerIdx, msgs)
	}

	allMsgs, _ := eng.Store().ListMessagesByTopic("general", top.ID, 20)
	var assistantCount int
	var lastAssistant Message
	for _, m := range allMsgs {
		if m.Role == "assistant" {
			assistantCount++
			lastAssistant = m
		}
	}
	if assistantCount != 1 || lastAssistant.ReplyToID != steerMsg.ID {
		t.Fatalf("expected 1 assistant reply linked to steerMsg=%d, got count=%d last=%+v", steerMsg.ID, assistantCount, lastAssistant)
	}

	evRow, ok := findInboxEvent(eng, steerEv.ID)
	if !ok || evRow.Status != "done" || !strings.Contains(evRow.Error, "steered into run") {
		t.Fatalf("expected steered inbox event marked done, got %+v ok=%v", evRow, ok)
	}

	var sawSteeredEvent bool
	drainSub := true
	for drainSub {
		select {
		case ev := <-sub:
			if ev.Type == "run.steered" && ev.TopicID == top.ID {
				sawSteeredEvent = true
			}
		default:
			drainSub = false
		}
	}
	if !sawSteeredEvent {
		t.Fatal("expected run.steered SSE event")
	}
}

func TestTopicSteerNoToolCallRoundInterception(t *testing.T) {
	t.Parallel()
	inRound1 := make(chan struct{})
	releaseRound1 := make(chan struct{})
	var closeR1 sync.Once

	var llmCalls atomic.Int32
	var mu sync.Mutex
	var round2Msgs []map[string]any

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if isTopicRefineRequest(req.Messages) {
			writeTopicRefineSSE(w)
			return
		}
		n := llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			closeR1.Do(func() { close(inRound1) })
			<-releaseRound1
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"initial-draft\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		mu.Lock()
		round2Msgs = req.Messages
		mu.Unlock()
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"pivoted-after-draft\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	eng := openSteerTestEngine(t, mockLLM.URL, "", RoutingModeOff)
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	top, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Draft", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "write plan", UserMessageOptions{TopicID: top.ID}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-inRound1:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for round 1")
	}

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "make it shorter", UserMessageOptions{
		TopicID:      top.ID,
		DeliveryMode: DeliveryModeSteer,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, "queued steer row", func() bool {
		return eng.Store().CountQueuedInbox("general") == 1
	})

	close(releaseRound1)
	waitForAssistantReply(t, eng, "general", "pivoted-after-draft", 5*time.Second)

	mu.Lock()
	msgs := round2Msgs
	mu.Unlock()
	if len(msgs) < 3 {
		t.Fatalf("expected round 2 messages to include prior assistant + steer, got %+v", msgs)
	}
	prevAsst := msgs[len(msgs)-2]
	lastUsr := msgs[len(msgs)-1]
	if prevAsst["role"] != "assistant" || !strings.Contains(fmt.Sprint(prevAsst["content"]), "initial-draft") {
		t.Fatalf("expected intercepted round 1 assistant text, got %+v", prevAsst)
	}
	if lastUsr["role"] != "user" || !strings.Contains(fmt.Sprint(lastUsr["content"]), "make it shorter") {
		t.Fatalf("expected steered user text at tail, got %+v", lastUsr)
	}

	var sawTurnRound, sawSteered bool
	drain := true
	for drain {
		select {
		case ev := <-sub:
			if ev.Type == "run.round" && ev.TopicID == top.ID {
				sawTurnRound = true
			}
			if ev.Type == "run.steered" && ev.TopicID == top.ID {
				sawSteered = true
			}
		default:
			drain = false
		}
	}
	if !sawTurnRound || !sawSteered {
		t.Fatalf("expected run.round (%v) and run.steered (%v)", sawTurnRound, sawSteered)
	}
}

func TestTopicSteerQueueModeIsolation(t *testing.T) {
	t.Parallel()
	inRound1 := make(chan struct{})
	releaseRound1 := make(chan struct{})
	var closeR1 sync.Once
	var llmCalls atomic.Int32

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if isTopicRefineRequest(req.Messages) {
			writeTopicRefineSSE(w)
			return
		}
		n := llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			closeR1.Do(func() { close(inRound1) })
			<-releaseRound1
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"turn-one-done\"}}]}\n\n"))
		} else {
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"turn-%d-done\"}}]}\n\n", n)
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	eng := openSteerTestEngine(t, mockLLM.URL, "", RoutingModeOff)
	top, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Queue", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "first", UserMessageOptions{TopicID: top.ID}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inRound1:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for turn 1")
	}

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "explicit queue", UserMessageOptions{
		TopicID:      top.ID,
		DeliveryMode: DeliveryModeQueue,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "default omitted", UserMessageOptions{
		TopicID: top.ID,
	}); err != nil {
		t.Fatal(err)
	}

	close(releaseRound1)
	waitForAssistantReply(t, eng, "general", "turn-one-done", 5*time.Second)
	waitForAssistantReply(t, eng, "general", "turn-3-done", 5*time.Second)

	if got := llmCalls.Load(); got != 3 {
		t.Fatalf("expected 3 separate LLM turns when queue/default mode used, got %d", got)
	}
}

func TestTopicSteerGuardrails(t *testing.T) {
	t.Parallel()
	inRound1 := make(chan struct{})
	releaseRound1 := make(chan struct{})
	var closeR1 sync.Once
	var llmCalls atomic.Int32

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if isTopicRefineRequest(req.Messages) {
			writeTopicRefineSSE(w)
			return
		}
		n := llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			closeR1.Do(func() { close(inRound1) })
			<-releaseRound1
		}
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"guard-turn-%d\"}}]}\n\n", n)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	eng := openSteerTestEngine(t, mockLLM.URL, "", RoutingModeOff)
	top, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Guard", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "base turn", UserMessageOptions{TopicID: top.ID}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inRound1:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for base turn")
	}

	// Conflicting ModelOverride and /opus directive must NOT steer mid-turn.
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "switch model", UserMessageOptions{
		TopicID:       top.ID,
		DeliveryMode:  DeliveryModeSteer,
		ModelOverride: "anthropic/claude-opus-4.6",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "/opus escalate", UserMessageOptions{
		TopicID:      top.ID,
		DeliveryMode: DeliveryModeSteer,
	}); err != nil {
		t.Fatal(err)
	}

	close(releaseRound1)
	waitForAssistantReply(t, eng, "general", "guard-turn-3", 5*time.Second)

	// Also verify UntrustedEvent turns reject steering directly.
	ch, _ := eng.Store().GetChannel("general")
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "cannot steer untrusted", UserMessageOptions{
		TopicID:      top.ID,
		DeliveryMode: DeliveryModeSteer,
	}); err != nil {
		t.Fatal(err)
	}
	tsUntrusted := &turnExecState{
		cfg:   eng.Config(),
		ch:    *ch,
		model: eng.Config().Models.DefaultChat,
		opts:  turnOptions{TopicID: top.ID, UntrustedEvent: true},
	}
	if eng.drainTopicSteerMessages(t.Context(), tsUntrusted, 1, "") {
		t.Fatal("expected untrusted turn to refuse steering drain")
	}
}

func TestTopicSteerAutoRoutedMessage(t *testing.T) {
	t.Parallel()
	inTool := make(chan struct{})
	releaseTool := make(chan struct{})
	var closeTool sync.Once

	mcpSrv := newTestMCPServer(t, func(_ string, _ map[string]any) (string, error) {
		closeTool.Do(func() { close(inTool) })
		<-releaseTool
		return "auto-tool-ok", nil
	})

	var targetTopicID string
	var llmCalls atomic.Int32
	var mu sync.Mutex
	var round2Msgs []map[string]any

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			var req struct {
				State map[string]any `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			msg, _ := req.State["user_message"].(string)
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(msg, "auto routed steer") {
				_, _ = fmt.Fprintf(w, `{"answers":{"target_topic":{"type":"choice","choice":%q,"confidence":0.95},"needs_frontier":{"type":"noul","noul":0.10}}}`, targetTopicID)
				return
			}
			_, _ = w.Write([]byte(`{"answers":{"target_topic":{"type":"choice","choice":"new_topic","confidence":0.95},"needs_frontier":{"type":"noul","noul":0.10}}}`))
		case "/chat/completions":
			var req struct {
				Messages []map[string]any `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if isTopicRefineRequest(req.Messages) {
				writeTopicRefineSSE(w)
				return
			}
			n := llmCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				tcs := []map[string]any{
					{"index": 0, "id": "call_auto_1", "type": "function", "function": map[string]any{"name": "mcp__probe__ping", "arguments": `{}`}},
				}
				r1, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": tcs}}}})
				_, _ = w.Write([]byte("data: " + string(r1) + "\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
				return
			}
			mu.Lock()
			round2Msgs = req.Messages
			mu.Unlock()
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"auto-routed-steered-done\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	eng := openSteerTestEngine(t, mockLLM.URL, mcpSrv.URL, RoutingModeHybrid)
	top, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Busy Target", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	targetTopicID = top.ID

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "start busy work", UserMessageOptions{TopicID: top.ID}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inTool:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for tool")
	}

	// Send without TopicID; classifier routes to targetTopicID, requeues onto busy topic, and active run drains it.
	_, autoEv, err := eng.EnqueueUserMessageWithTopic("general", "auto routed steer", UserMessageOptions{
		DeliveryMode: DeliveryModeSteer,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 3*time.Second, "auto-routed steer requeued with topic_id", func() bool {
		ev, ok := findInboxEvent(eng, autoEv.ID)
		return ok && ev.TopicID == top.ID && ev.Status == "queued"
	})

	close(releaseTool)
	waitForAssistantReply(t, eng, "general", "auto-routed-steered-done", 5*time.Second)

	mu.Lock()
	msgs := round2Msgs
	mu.Unlock()
	var sawAutoSteer bool
	for _, m := range msgs {
		if m["role"] == "user" && strings.Contains(fmt.Sprint(m["content"]), "auto routed steer") {
			sawAutoSteer = true
		}
	}
	if !sawAutoSteer {
		t.Fatalf("expected auto-routed steer in round 2 msgs, got %+v", msgs)
	}
}

func TestTopicSteerDurableCrashRecovery(t *testing.T) {
	t.Parallel()
	inTool := make(chan struct{})
	releaseTool := make(chan struct{})
	var closeTool sync.Once
	mcpSrv := newTestMCPServer(t, func(_ string, _ map[string]any) (string, error) {
		closeTool.Do(func() { close(inTool) })
		<-releaseTool
		return "crash-tool-ok", nil
	})

	round2InFlight := make(chan struct{})
	var closeR2 sync.Once
	var llmCalls atomic.Int32
	var mu sync.Mutex
	var recoveredMsgs []map[string]any

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if isTopicRefineRequest(req.Messages) {
			writeTopicRefineSSE(w)
			return
		}
		n := llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			tcs := []map[string]any{
				{"index": 0, "id": "call_crash_1", "type": "function", "function": map[string]any{"name": "mcp__probe__ping", "arguments": `{}`}},
			}
			r1, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": tcs}}}})
			_, _ = w.Write([]byte("data: " + string(r1) + "\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case 2:
			closeR2.Do(func() { close(round2InFlight) })
			<-r.Context().Done()
		default:
			mu.Lock()
			recoveredMsgs = req.Messages
			mu.Unlock()
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"recovered-with-steer\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultDir := filepath.Join(tmp, "vault")

	eng1, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.AutoApprove = true
	cfg.Routing.Mode = RoutingModeOff
	cfg.MCPServers = []MCPServerConfig{{Name: "probe", Transport: "http", URL: mcpSrv.URL, Enabled: true, ApprovalPolicy: MCPApprovalPolicyNone}}
	if _, err := eng1.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng1.Start(t.Context())

	top, err := eng1.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Crash", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng1.EnqueueUserMessageWithTopic("general", "initial crash task", UserMessageOptions{TopicID: top.ID}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inTool:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for round 1 tool")
	}

	if _, _, err := eng1.EnqueueUserMessageWithTopic("general", "steer before crash", UserMessageOptions{
		TopicID:      top.ID,
		DeliveryMode: DeliveryModeSteer,
	}); err != nil {
		t.Fatal(err)
	}
	close(releaseTool)

	select {
	case <-round2InFlight:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for round 2 after steer")
	}
	eng1.Stop()
	_ = eng1.Close()

	eng2, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()
	eng2.Start(t.Context())
	defer eng2.Stop()

	waitForAssistantReply(t, eng2, "general", "recovered-with-steer", 5*time.Second)

	mu.Lock()
	msgs := recoveredMsgs
	mu.Unlock()
	var steerCount, toolIdx, steerIdx int
	toolIdx, steerIdx = -1, -1
	for i, m := range msgs {
		content := fmt.Sprint(m["content"])
		if m["role"] == "tool" && strings.Contains(content, "crash-tool-ok") {
			toolIdx = i
		}
		if m["role"] == "user" && strings.Contains(content, "steer before crash") {
			steerCount++
			steerIdx = i
		}
	}
	if steerCount != 1 || toolIdx < 0 || steerIdx != toolIdx+1 {
		t.Fatalf("expected steer replayed exactly once after tool result (steerCount=%d toolIdx=%d steerIdx=%d), msgs=%+v", steerCount, toolIdx, steerIdx, msgs)
	}
}

func TestQueuedFollowUpReorderedAfterPreviousReply(t *testing.T) {
	t.Parallel()
	inTurn1 := make(chan struct{})
	releaseTurn1 := make(chan struct{})
	var closeT1 sync.Once

	var llmCalls atomic.Int32
	var mu sync.Mutex
	var turn1Msgs, turn2Msgs []map[string]any

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if isTopicRefineRequest(req.Messages) {
			writeTopicRefineSSE(w)
			return
		}
		n := llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			mu.Lock()
			turn1Msgs = req.Messages
			mu.Unlock()
			closeT1.Do(func() { close(inTurn1) })
			<-releaseTurn1
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Draft edits below. Want me to apply 1+3?\"}}]}\n\n"))
		} else {
			mu.Lock()
			turn2Msgs = req.Messages
			mu.Unlock()
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Tightened draft without applying.\"}}]}\n\n"))
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	eng := openSteerTestEngine(t, mockLLM.URL, "", RoutingModeOff)
	top, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Portfolio", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Store().AppendMessage(Message{
		ChannelID:    "general",
		ContextEpoch: 1,
		TopicID:      top.ID,
		Role:         "assistant",
		Content:      "Want me to draft specific portfolio edits?",
	}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "Yeah", UserMessageOptions{TopicID: top.ID}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inTurn1:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for turn 1")
	}

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "Make sure they are concise", UserMessageOptions{
		TopicID:      top.ID,
		DeliveryMode: DeliveryModeQueue,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, "queued message stored", func() bool {
		return eng.Store().CountQueuedInbox("general") == 1
	})

	close(releaseTurn1)
	waitForAssistantReply(t, eng, "general", "Draft edits below", 5*time.Second)
	waitForAssistantReply(t, eng, "general", "Tightened draft without applying", 5*time.Second)

	mu.Lock()
	m1 := turn1Msgs
	m2 := turn2Msgs
	mu.Unlock()

	for _, m := range m1 {
		if strings.Contains(fmt.Sprint(m["content"]), "Make sure they are concise") {
			t.Fatalf("expected turn 1 NOT to see later queued user message, got %+v", m1)
		}
	}

	if len(m2) < 4 {
		t.Fatalf("expected turn 2 history to contain prior messages + reordered prompt, got %+v", m2)
	}
	last := m2[len(m2)-1]
	prev := m2[len(m2)-2]
	prevUser := m2[len(m2)-3]
	if prevUser["role"] != "user" || !strings.Contains(fmt.Sprint(prevUser["content"]), "Yeah") {
		t.Fatalf("expected 'Yeah' before turn 1 reply, got %+v", m2)
	}
	if prev["role"] != "assistant" || !strings.Contains(fmt.Sprint(prev["content"]), "Want me to apply 1+3?") {
		t.Fatalf("expected turn 1 reply before queued follow-up, got %+v", m2)
	}
	lastContent := fmt.Sprint(last["content"])
	if last["role"] != "user" || !strings.Contains(lastContent, "Make sure they are concise") || !strings.Contains(lastContent, "Timing note:") {
		t.Fatalf("expected reordered queued user message with Timing note at tail, got %+v", last)
	}
}
