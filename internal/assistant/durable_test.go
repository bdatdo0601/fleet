package assistant

import (
	"context"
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

func isTopicRefineRequest(msgs []map[string]any) bool {
	if len(msgs) == 0 {
		return false
	}
	s, _ := msgs[0]["content"].(string)
	return strings.Contains(s, "summarizing this conversation topic")
}

func writeTopicRefineSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Test Topic\"}}]}\n\n"))
	_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
}

func waitForAssistantReply(t *testing.T, eng *Engine, channelID, substr string, timeout time.Duration) Message {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		msgs, _ := eng.Store().ListMessages(channelID, 30)
		for _, m := range msgs {
			if m.Role == "assistant" && strings.Contains(m.Content, substr) {
				return m
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	msgs, _ := eng.Store().ListMessages(channelID, 30)
	t.Fatalf("timed out waiting for assistant reply containing %q; messages=%+v", substr, msgs)
	return Message{}
}

func newTestMCPServer(t *testing.T, onCall func(name string, args map[string]any) (string, error)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}},
			})
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "ping", "description": "Ping", "inputSchema": map[string]any{"type": "object"}},
					},
				},
			})
		case "tools/call":
			tName, _ := rpc.Params["name"].(string)
			tArgs, _ := rpc.Params["arguments"].(map[string]any)
			txt, err := onCall(tName, tArgs)
			if err != nil {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc.ID,
					"error": map[string]any{"code": -32000, "message": err.Error()},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": txt}}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDurableTurnResumesMidTurnWithoutReexecutingCompletedTools(t *testing.T) {
	t.Parallel()
	var toolCalls atomic.Int32
	mcpSrv := newTestMCPServer(t, func(_ string, _ map[string]any) (string, error) {
		n := toolCalls.Add(1)
		return fmt.Sprintf("mcp-result-%d", n), nil
	})

	round2InFlight := make(chan struct{})
	var closeOnce sync.Once
	var llmCalls atomic.Int32
	var mu sync.Mutex
	var recoveredReqMsgs []map[string]any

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
				{"index": 0, "id": "call_r1", "type": "function", "function": map[string]any{"name": "mcp__probe__ping", "arguments": `{}`}},
			}
			r1, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": "Calling ping..."}}}})
			r2, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": tcs}}}})
			_, _ = w.Write([]byte("data: " + string(r1) + "\n\n"))
			_, _ = w.Write([]byte("data: " + string(r2) + "\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case 2:
			closeOnce.Do(func() { close(round2InFlight) })
			<-r.Context().Done()
		default:
			mu.Lock()
			recoveredReqMsgs = req.Messages
			mu.Unlock()
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"resumed-after-r1\"}}]}\n\n"))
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
	if _, _, err := eng1.EnqueueUserMessage("general", "run durable", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-round2InFlight:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for round 2 LLM request")
	}
	eng1.Stop()
	_ = eng1.Close()

	if got := toolCalls.Load(); got != 1 {
		t.Fatalf("expected 1 tool call before crash, got %d", got)
	}

	eng2, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()
	eng2.Start(t.Context())
	defer eng2.Stop()

	waitForAssistantReply(t, eng2, "general", "resumed-after-r1", 5*time.Second)

	if got := toolCalls.Load(); got != 1 {
		t.Fatalf("expected completed unsafe tool NOT to re-execute after restart, got %d calls", got)
	}
	mu.Lock()
	msgs := recoveredReqMsgs
	mu.Unlock()
	var sawToolResult bool
	for _, m := range msgs {
		if role, _ := m["role"].(string); role == "tool" {
			if cid, _ := m["tool_call_id"].(string); cid == "call_r1" {
				if content, _ := m["content"].(string); strings.Contains(content, "mcp-result-1") {
					sawToolResult = true
				}
			}
		}
	}
	if !sawToolResult {
		t.Fatalf("expected recovered LLM request to include cached round-1 tool result, got %+v", msgs)
	}
}

func TestDurableTurnUnsafeToolInterruptedNotDoubleExecuted(t *testing.T) {
	t.Parallel()
	var toolCalls atomic.Int32
	inTool := make(chan struct{})
	var closeOnce sync.Once
	mcpSrv := newTestMCPServer(t, func(_ string, _ map[string]any) (string, error) {
		toolCalls.Add(1)
		closeOnce.Do(func() { close(inTool) })
		time.Sleep(150 * time.Millisecond)
		return "should-not-commit", nil
	})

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
		if n == 1 {
			tcs := []map[string]any{
				{"index": 0, "id": "call_unsafe", "type": "function", "function": map[string]any{"name": "mcp__probe__ping", "arguments": `{}`}},
			}
			r1, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": tcs}}}})
			_, _ = w.Write([]byte("data: " + string(r1) + "\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		mu.Lock()
		recoveredMsgs = req.Messages
		mu.Unlock()
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"handled-interrupted-unsafe\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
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
	if _, _, err := eng1.EnqueueUserMessage("general", "unsafe mid crash", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inTool:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for unsafe tool start")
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

	waitForAssistantReply(t, eng2, "general", "handled-interrupted-unsafe", 5*time.Second)

	if got := toolCalls.Load(); got != 1 {
		t.Fatalf("expected unsafe tool NOT to re-execute on recovery, got %d calls", got)
	}
	mu.Lock()
	msgs := recoveredMsgs
	mu.Unlock()
	var sawInterrupted bool
	for _, m := range msgs {
		if role, _ := m["role"].(string); role == "tool" {
			if content, _ := m["content"].(string); strings.Contains(content, "interrupted by a daemon restart") {
				sawInterrupted = true
			}
		}
	}
	if !sawInterrupted {
		t.Fatalf("expected interrupted tool result in recovered LLM request, got %+v", msgs)
	}
}

func TestDurableTurnSafeToolReplayedOnCrash(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultDir := filepath.Join(tmp, "vault")

	v, err := OpenVault(vaultDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("Inbox/safe-note.md", "safe-replay-content"); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var recoveredMsgs []map[string]any
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		recoveredMsgs = req.Messages
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"safe-replayed-ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	eng, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Simulate an interrupted inbox event whose round 1 committed a safe vault_read intent with no tool_result yet.
	ev, _, err := eng.store.EnqueueInbox("general", "chat", "safe-replay-1", map[string]any{"content": "read note"}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.store.db.Exec(`UPDATE assistant_inbox SET status = 'running' WHERE id = ?`, ev.ID)
	run, _, err := eng.store.CreateOrResumeRun(ev.ID, "general", "", 1, cfg.Models.DefaultChat)
	if err != nil {
		t.Fatal(err)
	}
	callsBytes, _ := json.Marshal(assistantCallsStepPayload{
		ToolCalls: []ToolCall{{
			ID:       "call_safe_1",
			Type:     "function",
			Function: ToolCallFunction{Name: "vault_read", Arguments: `{"path":"Inbox/safe-note.md"}`},
		}},
	})
	argBytes, _ := json.Marshal(toolIntentStepPayload{Arguments: `{"path":"Inbox/safe-note.md"}`})
	if err := eng.store.RecordRoundIntents(run.ID, 1, string(callsBytes), []RunStep{{
		CallID:         "call_safe_1",
		ToolName:       "vault_read",
		ReplayPolicy:   ReplayPolicySafe,
		PayloadJSON:    string(argBytes),
		IdempotencyKey: run.ID + ":1:call_safe_1",
	}}, run); err != nil {
		t.Fatal(err)
	}

	eng.Start(t.Context())
	defer eng.Stop()

	waitForAssistantReply(t, eng, "general", "safe-replayed-ok", 5*time.Second)

	mu.Lock()
	msgs := recoveredMsgs
	mu.Unlock()
	var sawVaultContent bool
	for _, m := range msgs {
		if role, _ := m["role"].(string); role == "tool" {
			if content, _ := m["content"].(string); strings.Contains(content, "safe-replay-content") {
				sawVaultContent = true
			}
		}
	}
	if !sawVaultContent {
		t.Fatalf("expected safe vault_read intent to re-execute on startup recovery, got %+v", msgs)
	}
}

func TestDurableTurnRestartLimitPreventsCrashLoop(t *testing.T) {
	t.Parallel()
	var llmCalls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		<-r.Context().Done()
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultDir := filepath.Join(tmp, "vault")

	eng, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.maxRunRestartsOverride = 2
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ev, _, err := eng.store.EnqueueInbox("general", "chat", "crash-loop-1", map[string]any{"content": "poison turn"}, "")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate 2 prior restarts (CreateOrResumeRun increments RestartCount to 2 on the 3rd attempt).
	run, _, err := eng.store.CreateOrResumeRun(ev.ID, "general", "", 1, cfg.Models.DefaultChat)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.store.CreateOrResumeRun(ev.ID, "general", "", 1, cfg.Models.DefaultChat); err != nil {
		t.Fatal(err)
	}

	eng.Start(t.Context())
	defer eng.Stop()

	waitForAssistantReply(t, eng, "general", "prevent a crash loop", 4*time.Second)

	if llmCalls.Load() != 0 {
		t.Fatalf("expected crash-loop circuit breaker to stop before calling LLM, got %d calls", llmCalls.Load())
	}
	var status string
	_ = eng.store.db.QueryRow(`SELECT status FROM assistant_runs WHERE id = ?`, run.ID).Scan(&status)
	if status != RunStatusFailed {
		t.Fatalf("expected run status=%q, got %q", RunStatusFailed, status)
	}
}

func TestDurableTurnApprovalResumePreservesPriorRounds(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultDir := filepath.Join(tmp, "vault")

	v, err := OpenVault(vaultDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("Inbox/context.md", "prior-round-secret-clue"); err != nil {
		t.Fatal(err)
	}

	var llmRound atomic.Int32
	var mu sync.Mutex
	var resumedMsgs []map[string]any
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if isTopicRefineRequest(req.Messages) {
			writeTopicRefineSSE(w)
			return
		}
		round := llmRound.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		switch round {
		case 1:
			tcs := []map[string]any{
				{"index": 0, "id": "call_read_1", "type": "function", "function": map[string]any{"name": "vault_read", "arguments": `{"path":"Inbox/context.md"}`}},
			}
			r1, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": tcs}}}})
			_, _ = w.Write([]byte("data: " + string(r1) + "\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case 2:
			tcs := []map[string]any{
				{"index": 0, "id": "call_write_2", "type": "function", "function": map[string]any{"name": "vault_write", "arguments": `{"path":"Projects/Out.md","content":"# Done"}`}},
			}
			r1, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": tcs}}}})
			_, _ = w.Write([]byte("data: " + string(r1) + "\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		default:
			mu.Lock()
			resumedMsgs = req.Messages
			mu.Unlock()
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"approval-with-history\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	eng1, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.AutoApprove = false
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng1.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	sub := eng1.Subscribe()
	eng1.Start(t.Context())
	if _, _, err := eng1.EnqueueUserMessage("general", "read context then write", ""); err != nil {
		t.Fatal(err)
	}

	var aprID string
	deadline := time.After(5 * time.Second)
	for aprID == "" {
		select {
		case ev := <-sub:
			if ev.Type == "approval" {
				if apr, ok := ev.Data.(Approval); ok {
					aprID = apr.ID
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for approval event")
		}
	}
	eng1.Unsubscribe(sub)
	eng1.Stop()
	_ = eng1.Close()

	// Restart daemon before approving.
	eng2, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()
	eng2.Start(t.Context())
	defer eng2.Stop()

	if _, err := eng2.DecideApproval(aprID, true, ""); err != nil {
		t.Fatal(err)
	}
	waitForAssistantReply(t, eng2, "general", "approval-with-history", 5*time.Second)

	mu.Lock()
	msgs := resumedMsgs
	mu.Unlock()
	var sawPriorClue, sawApprovedTool bool
	for _, m := range msgs {
		if role, _ := m["role"].(string); role == "tool" {
			cid, _ := m["tool_call_id"].(string)
			content, _ := m["content"].(string)
			if cid == "call_read_1" && strings.Contains(content, "prior-round-secret-clue") {
				sawPriorClue = true
			}
			if cid == aprID && strings.Contains(content, "Projects/Out.md") {
				sawApprovedTool = true
			}
		}
	}
	if !sawPriorClue || !sawApprovedTool {
		t.Fatalf("expected resumed LLM request to have both prior round tool result (%v) and approved tool result (%v); msgs=%+v", sawPriorClue, sawApprovedTool, msgs)
	}
}

func TestDurableTurnContinueAfterMaxToolRoundsReplaysPriorSteps(t *testing.T) {
	t.Parallel()
	mcpSrv := newTestMCPServer(t, func(_ string, _ map[string]any) (string, error) {
		return "unique-step-output-42", nil
	})

	var llmRound atomic.Int32
	var mu sync.Mutex
	var continueMsgs []map[string]any
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if isTopicRefineRequest(req.Messages) {
			writeTopicRefineSSE(w)
			return
		}
		round := llmRound.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if round <= 2 {
			tcs := []map[string]any{
				{"index": 0, "id": fmt.Sprintf("call_lim_%d", round), "type": "function", "function": map[string]any{"name": "mcp__probe__ping", "arguments": `{}`}},
			}
			r1, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"tool_calls": tcs}}}})
			_, _ = w.Write([]byte("data: " + string(r1) + "\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		mu.Lock()
		continueMsgs = req.Messages
		mu.Unlock()
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"continued-with-raw-steps\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.maxToolRoundsOverride = 2
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.AutoApprove = true
	cfg.Routing.Mode = RoutingModeOff
	cfg.MCPServers = []MCPServerConfig{{Name: "probe", Transport: "http", URL: mcpSrv.URL, Enabled: true, ApprovalPolicy: MCPApprovalPolicyNone}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())
	defer eng.Stop()

	if _, _, err := eng.EnqueueUserMessage("general", "hit limit", ""); err != nil {
		t.Fatal(err)
	}
	waitForAssistantReply(t, eng, "general", "Stopped after reaching max tool rounds (2;", 5*time.Second)

	if _, _, err := eng.EnqueueUserMessage("general", "continue", ""); err != nil {
		t.Fatal(err)
	}
	waitForAssistantReply(t, eng, "general", "continued-with-raw-steps", 5*time.Second)

	mu.Lock()
	msgs := continueMsgs
	mu.Unlock()
	var toolResultCount int
	for _, m := range msgs {
		if role, _ := m["role"].(string); role == "tool" {
			if content, _ := m["content"].(string); strings.Contains(content, "unique-step-output-42") {
				toolResultCount++
			}
		}
	}
	if toolResultCount != 2 {
		t.Fatalf("expected 2 replayed tool results on continue turn, got %d; msgs=%+v", toolResultCount, msgs)
	}
}

func TestDurableCodeModeBridgedCallCacheAndApprovalSurvival(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultDir := filepath.Join(tmp, "vault")

	v, err := OpenVault(vaultDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("Inbox/bridge.md", "bridge-cached-body"); err != nil {
		t.Fatal(err)
	}

	eng1, err := Open(dbPath, cfgPath, vaultDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.AutoApprove = false
	cfg.Sandbox.Enabled = true
	if _, err := eng1.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ev, _, err := eng1.store.EnqueueInbox("general", "chat", "code-cache-1", map[string]any{"content": "run code"}, "")
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := eng1.store.CreateOrResumeRun(ev.ID, "general", "", 1, cfg.Models.DefaultChat)
	if err != nil {
		t.Fatal(err)
	}
	tctx := &toolExecContext{
		ChannelID:    "general",
		Source:       "chat",
		Config:       cfg,
		RunID:        run.ID,
		RunRound:     1,
		ParentCallID: "call_code_1",
		Widgets:      &[]WidgetPayload{},
	}
	b1, err := startCodeToolBridge(t.Context(), eng1, "127.0.0.1", nil, tctx)
	if err != nil {
		t.Fatal(err)
	}
	res1, bErr := b1.invokeTool(t.Context(), "vault_read", map[string]any{"path": "Inbox/bridge.md"})
	b1.Close()
	if bErr != nil {
		t.Fatalf("unexpected bridge error: %+v", bErr)
	}
	if !strings.Contains(fmt.Sprint(res1), "bridge-cached-body") {
		t.Fatalf("expected vault_read body, got %+v", res1)
	}

	// Delete underlying vault file so a second bridge call can ONLY succeed from durable cache!
	if _, err := v.WriteFile("Inbox/bridge.md", "mutated-should-not-read"); err != nil {
		t.Fatal(err)
	}
	b2, err := startCodeToolBridge(t.Context(), eng1, "127.0.0.1", nil, tctx)
	if err != nil {
		t.Fatal(err)
	}
	res2, bErr2 := b2.invokeTool(t.Context(), "vault_read", map[string]any{"path": "Inbox/bridge.md"})
	b2.Close()
	if bErr2 != nil {
		t.Fatalf("unexpected cached bridge error: %+v", bErr2)
	}
	if !strings.Contains(fmt.Sprint(res2), "bridge-cached-body") {
		t.Fatalf("expected cached bridge result, got %+v", res2)
	}

	// Test shutdown-safe Code Mode approval preservation across eng1.Stop() -> eng2.Start().
	sub := eng1.Subscribe()
	eng1.cfgMu.Lock()
	ctx, cancel := context.WithCancel(t.Context())
	eng1.cancel = cancel
	eng1.stopCh = make(chan struct{})
	eng1.stopped = false
	eng1.cfgMu.Unlock()

	b3, err := startCodeToolBridge(ctx, eng1, "127.0.0.1", nil, tctx)
	if err != nil {
		t.Fatal(err)
	}
	doneInvoke := make(chan *codeBridgeErr, 1)
	go func() {
		_, invErr := b3.invokeTool(ctx, "vault_write", map[string]any{"path": "Projects/CodeOut.md", "content": "ok"})
		doneInvoke <- invErr
	}()

	var aprID string
	deadline := time.After(4 * time.Second)
	for aprID == "" {
		select {
		case ev := <-sub:
			if ev.Type == "approval" {
				if apr, ok := ev.Data.(Approval); ok {
					aprID = apr.ID
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for code_bridge approval event")
		}
	}
	eng1.Unsubscribe(sub)
	eng1.Stop()
	b3.Close()
	<-doneInvoke
	_ = eng1.Close()

	eng2, err := Open(dbPath, cfgPath, vaultDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()
	aprAfter, err := eng2.Store().GetApproval(aprID)
	if err != nil {
		t.Fatal(err)
	}
	if aprAfter.Status != "pending" || aprAfter.RunID != run.ID || aprAfter.RunRound != 1 || aprAfter.CallID != "call_code_1:1" {
		t.Fatalf("expected pending Code Mode approval linked to run across shutdown, got %+v", aprAfter)
	}
}

func TestPruneOldRunsPreservesActiveAndPaused(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	st, err := OpenStore(filepath.Join(tmp, "assistant.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	oldISO := "2020-01-01T00:00:00Z"
	newISO := "2099-01-01T00:00:00Z"

	for i, tc := range []struct {
		id     string
		evID   int64
		status string
		ts     string
	}{
		{"run_old_done", 1, RunStatusCompleted, oldISO},
		{"run_old_wait", 2, RunStatusWaitingApproval, oldISO},
		{"run_old_limit", 3, RunStatusPausedLimit, oldISO},
		{"run_new_done", 4, RunStatusCompleted, newISO},
	} {
		_, err := st.db.Exec(
			`INSERT INTO assistant_runs(id, inbox_event_id, channel_id, status, created_at, updated_at)
			 VALUES (?, ?, 'general', ?, ?, ?)`,
			tc.id, tc.evID, tc.status, tc.ts, tc.ts,
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordRunStep(RunStep{
			RunID: tc.id, Round: 1, Seq: i + 1, Kind: RunStepAssistantCalls, PayloadJSON: `{"tool_calls":[]}`, CreatedAt: tc.ts,
		}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := st.PruneOldRuns("2025-01-01T00:00:00Z", "2025-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}

	var countOldDone, countWaitSteps, countLimitSteps, countNewSteps int
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM assistant_runs WHERE id = 'run_old_done'`).Scan(&countOldDone)
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM assistant_run_steps WHERE run_id = 'run_old_wait'`).Scan(&countWaitSteps)
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM assistant_run_steps WHERE run_id = 'run_old_limit'`).Scan(&countLimitSteps)
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM assistant_run_steps WHERE run_id = 'run_new_done'`).Scan(&countNewSteps)
	if countOldDone != 0 || countWaitSteps != 1 || countLimitSteps != 1 || countNewSteps != 1 {
		t.Fatalf("unexpected prune counts: oldDone=%d waitSteps=%d limitSteps=%d newSteps=%d", countOldDone, countWaitSteps, countLimitSteps, countNewSteps)
	}
}
