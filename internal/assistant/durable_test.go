package assistant

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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

func TestEnsureV2SchemaNeverDropsOnLockedDB(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "assistant.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, Role: "user", Content: "keep-me"}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	locker, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Close() }()
	if _, err := locker.Exec(`BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}

	probe, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close() }()
	_, _ = probe.Exec(`PRAGMA busy_timeout = 1`)
	if err := ensureV2Schema(probe); err == nil {
		t.Fatal("expected ensureV2Schema to return lock error when database is exclusively locked")
	}
	_, _ = locker.Exec(`ROLLBACK`)
	_ = locker.Close()
	_ = probe.Close()

	st2, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()
	msgs, err := st2.ListMessages("general", 10)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "keep-me" {
		t.Fatalf("expected existing v2 table data intact after locked error, got %+v err=%v", msgs, err)
	}
}

func TestSQLiteHygienePartialIndexTriggerAndWildcards(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "assistant.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if _, err := st.AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, Role: "user", Source: "discord", ExternalID: "ext-1", Content: "hi"}); err != nil {
		t.Fatal(err)
	}
	if !st.HasExternalMessage("discord", "ext-1") || st.HasExternalMessage("discord", "") {
		t.Fatal("expected HasExternalMessage to match ext-1 and reject empty external_id")
	}
	var detail string
	err = st.db.QueryRow(
		`EXPLAIN QUERY PLAN SELECT COUNT(*) FROM assistant_messages WHERE source = 'discord' AND external_id = 'ext-1' AND external_id != ''`,
	).Scan(new(int), new(int), new(int), &detail)
	if err != nil || !strings.Contains(detail, "idx_assistant_messages_external") {
		t.Fatalf("expected partial index idx_assistant_messages_external in query plan, got %q err=%v", detail, err)
	}
	if found, err := st.FindMessageByExternalID("discord", "ext-1"); err != nil || found == nil || found.ExternalID != "ext-1" {
		t.Fatalf("expected FindMessageByExternalID hit, found=%+v err=%v", found, err)
	}

	var trigSQL string
	if err := st.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name='vault_chunks_au'`).Scan(&trigSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToUpper(trigSQL), "UPDATE OF VAULT_NAME, REL_PATH, HEADING, TEXT") {
		t.Fatalf("expected column-scoped vault_chunks_au trigger, got: %s", trigSQL)
	}

	if err := st.UpsertSandboxFileMeta("general", "dir_a/one.txt", "", "tool", "", "1"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSandboxFileMeta("general", "dirXa/two.txt", "", "tool", "", "2"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSandboxFileMetaByPrefix("general", "dir_a/"); err != nil {
		t.Fatal(err)
	}
	meta, _ := st.ListSandboxFileMeta("general")
	if _, exists := meta["dir_a/one.txt"]; exists {
		t.Fatal("expected dir_a/one.txt deleted")
	}
	if _, exists := meta["dirXa/two.txt"]; !exists {
		t.Fatal("expected dirXa/two.txt NOT deleted by literal dir_a/ LIKE prefix")
	}
}

func TestResumeExecutedFailedIdempotentAndOriginSource(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	var mcpDenyCalls atomic.Int32
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		if rpc.Method == "tools/call" {
			mcpDenyCalls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{}})
	}))
	defer mcpSrv.Close()

	var seenPrompts []string
	var mu sync.Mutex
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		for _, m := range req.Messages {
			if txt, _ := m["content"].(string); strings.Contains(txt, "[approval_result]") {
				seenPrompts = append(seenPrompts, txt)
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer llmSrv.Close()

	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	evTimer, _, err := eng.store.EnqueueInbox("general", "timer", "timer-1", map[string]any{"content": "check"}, "")
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := eng.store.CreateOrResumeRun(evTimer.ID, "general", "", 1, cfg.Models.DefaultChat)
	if err != nil {
		t.Fatal(err)
	}
	evApr, _, err := eng.store.EnqueueInbox("general", "approval", "apr-ev-1", map[string]any{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.store.ReopenRunForResume(run.ID, evApr.ID); err != nil {
		t.Fatal(err)
	}
	if got := eng.store.GetRunOriginSource(run.ID); got != "timer" {
		t.Fatalf("expected immutable OriginSource=timer after ReopenRunForResume, got %q", got)
	}

	aprExec, _ := eng.store.CreateApproval(Approval{ChannelID: "general", RunID: run.ID, ToolName: "vault_write", Status: "executed"})
	_ = eng.store.SetApprovalResult(aprExec.ID, "executed", `{"ok":true}`)
	if err := eng.handleApprovalResume(t.Context(), eng.Config(), Channel{ID: "general", ContextEpoch: 1}, evApr.ID, map[string]any{"approval_id": aprExec.ID}); err != nil {
		t.Fatal(err)
	}

	evFailSrc, _, _ := eng.store.EnqueueInbox("general", "chat", "chat-fail-1", map[string]any{"content": "try"}, "")
	runFail, _, _ := eng.store.CreateOrResumeRun(evFailSrc.ID, "general", "", 1, cfg.Models.DefaultChat)
	evAprFail, _, _ := eng.store.EnqueueInbox("general", "approval", "apr-ev-2", map[string]any{}, "")
	aprFail, _ := eng.store.CreateApproval(Approval{ChannelID: "general", RunID: runFail.ID, ToolName: "vault_write", Status: "failed"})
	_ = eng.store.SetApprovalResult(aprFail.ID, "failed", "disk full")
	if err := eng.handleApprovalResume(t.Context(), eng.Config(), Channel{ID: "general", ContextEpoch: 1}, evAprFail.ID, map[string]any{"approval_id": aprFail.ID}); err != nil {
		t.Fatal(err)
	}

	evElic, _, _ := eng.store.EnqueueInbox("general", "approval", "apr-ev-3", map[string]any{}, "")
	elicExec, _ := eng.store.CreateApproval(Approval{ChannelID: "general", ToolName: MCPElicitationApprovalTool, UntrustedTurn: true, ArgsJSON: `{"full_tool_name":"mcp__s__act","server_name":"s","request_state":"rs"}`, Status: "executed"})
	_ = eng.store.SetApprovalResult(elicExec.ID, "executed", `{"done":1}`)
	if err := eng.handleMCPElicitationResume(t.Context(), eng.Config(), Channel{ID: "general", ContextEpoch: 1}, evElic.ID, &elicExec, nil, false); err != nil {
		t.Fatal(err)
	}
	if mcpDenyCalls.Load() != 0 {
		t.Fatalf("expected executed elicitation NOT to call MCP cancel/deny, got %d calls", mcpDenyCalls.Load())
	}
	mu.Lock()
	joined := strings.Join(seenPrompts, "\n")
	mu.Unlock()
	if strings.Contains(joined, "denied by user") || !strings.Contains(joined, "executed") || !strings.Contains(joined, "disk full") || !strings.Contains(joined, "mcp__s__act") {
		t.Fatalf("expected idempotent executed/failed summaries without false denial, got:\n%s", joined)
	}
}

func TestRestorePostApprovalPostPausedLimitAndAtomicComplete(t *testing.T) {
	t.Parallel()
	eng, err := Open(filepath.Join(t.TempDir(), "assistant.db"), filepath.Join(t.TempDir(), "assistant.json"), filepath.Join(t.TempDir(), "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// 1. Atomic CompleteRunWithMessage prevents duplicate replies when already completed.
	ev1, _, _ := eng.store.EnqueueInbox("general", "chat", "atomic-1", map[string]any{"content": "hi"}, "")
	run1, _, _ := eng.store.CreateOrResumeRun(ev1.ID, "general", "", 1, "m1")
	m1, dup1, err := eng.store.CompleteRunWithMessage(&run1, RunStatusCompleted, Message{ChannelID: "general", ContextEpoch: 1, Role: "assistant", Content: "final-once"})
	if err != nil || dup1 || m1.ID == 0 {
		t.Fatalf("first CompleteRunWithMessage failed: msg=%+v dup=%v err=%v", m1, dup1, err)
	}
	_, dup2, err := eng.store.CompleteRunWithMessage(&run1, RunStatusCompleted, Message{ChannelID: "general", ContextEpoch: 1, Role: "assistant", Content: "final-twice"})
	if err != nil || !dup2 {
		t.Fatalf("expected second CompleteRunWithMessage on completed run to be duplicate, got dup=%v err=%v", dup2, err)
	}
	msgs, _ := eng.store.ListMessages("general", 10)
	if len(msgs) != 1 || msgs[0].Content != "final-once" {
		t.Fatalf("expected exactly one message saved atomically, got %+v", msgs)
	}

	// 2. Post-approval crash preserves rounds > ResumeRunRound.
	r1Calls, _ := json.Marshal(assistantCallsStepPayload{ToolCalls: []ToolCall{{ID: "c1", Type: "function", Function: ToolCallFunction{Name: "vault_write", Arguments: "{}"}}}})
	r2Calls, _ := json.Marshal(assistantCallsStepPayload{ToolCalls: []ToolCall{{ID: "c2", Type: "function", Function: ToolCallFunction{Name: "vault_read", Arguments: "{}"}}}})
	r2Res, _ := json.Marshal(toolResultStepPayload{Content: "post-approval-round-2-res", Step: ToolStep{CallID: "c2", Name: "vault_read", Status: "ok", Round: 2}})
	steps := []RunStep{
		{Round: 1, Kind: RunStepAssistantCalls, PayloadJSON: string(r1Calls)},
		{Round: 2, Kind: RunStepAssistantCalls, PayloadJSON: string(r2Calls)},
		{Round: 2, Kind: RunStepToolResult, CallID: "c2", PayloadJSON: string(r2Res)},
	}
	tsPostApr := &turnExecState{
		ch:        Channel{ID: "general", ContextEpoch: 1},
		model:     "m1",
		run:       &AssistantRun{ID: run1.ID, Round: 2},
		opts:      turnOptions{ResumeRunRound: 1, ResumeSkipCallID: "c1"},
		msgs:      []ChatMessage{{Role: "user", Content: "go"}, {Role: "assistant", Content: "Paused awaiting your approval: x"}, {Role: "user", Content: "[approval_result] ok"}},
		toolLimit: 5,
	}
	paused, err := eng.restoreDurableRunState(t.Context(), tsPostApr, &toolExecContext{ChannelID: "general"}, steps, true, false)
	if err != nil || paused {
		t.Fatalf("unexpected restore error: paused=%v err=%v", paused, err)
	}
	var sawR2 bool
	for _, m := range tsPostApr.msgs {
		if m.Role == "tool" && m.ToolCallID == "c2" && strings.Contains(fmt.Sprint(m.Content), "post-approval-round-2-res") {
			sawR2 = true
		}
	}
	if !sawR2 {
		t.Fatalf("expected post-approval round 2 tool result in replayed msgs, got %+v", tsPostApr.msgs)
	}

	// 3. Post-paused_limit crash keeps bounded prefix before stop marker and appends post-continue rounds after continue.
	tsLimitCrash := &turnExecState{
		ch:        Channel{ID: "general", ContextEpoch: 1},
		model:     "m1",
		run:       &AssistantRun{ID: run1.ID, Round: 2, PausedLimitRound: 1},
		msgs:      []ChatMessage{{Role: "assistant", Content: "Stopped after reaching max tool rounds (1)"}, {Role: "user", Content: "continue"}},
		toolLimit: 5,
	}
	r1Res, _ := json.Marshal(toolResultStepPayload{Content: "pre-limit-r1", Step: ToolStep{CallID: "c1", Name: "vault_write", Status: "ok", Round: 1}})
	stepsLimit := []RunStep{
		{Round: 1, Kind: RunStepAssistantCalls, PayloadJSON: string(r1Calls)},
		{Round: 1, Kind: RunStepToolResult, CallID: "c1", PayloadJSON: string(r1Res)},
		{Round: 2, Kind: RunStepAssistantCalls, PayloadJSON: string(r2Calls)},
		{Round: 2, Kind: RunStepToolResult, CallID: "c2", PayloadJSON: string(r2Res)},
	}
	if _, err := eng.restoreDurableRunState(t.Context(), tsLimitCrash, &toolExecContext{ChannelID: "general"}, stepsLimit, true, true); err != nil {
		t.Fatal(err)
	}
	if len(tsLimitCrash.msgs) < 4 {
		t.Fatalf("expected both pre-limit and post-limit messages, got %+v", tsLimitCrash.msgs)
	}
	if !strings.Contains(fmt.Sprint(tsLimitCrash.msgs[len(tsLimitCrash.msgs)-1].Content), "post-approval-round-2-res") {
		t.Fatalf("expected post-limit round 2 at tail after continue, got %+v", tsLimitCrash.msgs)
	}
}

func TestOnePasswordStoreScrubsSecretsAndMCPRemoveClonesSlice(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.AutoApprove = false
	cfg.MCPServers = []MCPServerConfig{
		{Name: "srv-a", Transport: "http", URL: "http://127.0.0.1:1"},
		{Name: "srv-b", Transport: "http", URL: "http://127.0.0.1:2"},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	snapBefore := eng.Config()
	if _, err := eng.execMCPRemoveTool(map[string]any{"name": "srv-a"}, `{"name":"srv-a"}`, &toolExecContext{ChannelID: "general", Source: "chat", Config: snapBefore, BypassHITL: true}); err != nil {
		t.Fatal(err)
	}
	if len(snapBefore.MCPServers) != 2 || snapBefore.MCPServers[0].Name != "srv-a" {
		t.Fatalf("expected pre-existing Config().MCPServers slice snapshot unmodified, got %+v", snapBefore.MCPServers)
	}

	rawSecretArgs := `{"vault":"Private","title":"Prod Token","fields":{"api_key":"super-secret-xyz","custom_field":"val-secret-999"}}`
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	_, execErr := eng.executeTool(t.Context(), ToolCall{ID: "op1", Type: "function", Function: ToolCallFunction{Name: "onepassword_store_item", Arguments: rawSecretArgs}}, tctx)
	aprErr, ok := errors.AsType[*approvalRequiredError](execErr)
	if !ok {
		t.Fatalf("expected approvalRequiredError, got %v", execErr)
	}
	if strings.Contains(aprErr.ArgsJSON, "super-secret-xyz") || strings.Contains(aprErr.ArgsJSON, "val-secret-999") {
		t.Fatalf("expected scrubbed ArgsJSON in approvalRequiredError, got %s", aprErr.ArgsJSON)
	}
	if prev := formatToolArgsPreviewForTool("onepassword_store_item", rawSecretArgs); strings.Contains(prev, "super-secret-xyz") || strings.Contains(prev, "val-secret-999") {
		t.Fatalf("expected scrubbed SSE preview, got %s", prev)
	}
	if st, err := eng.executeTool(t.Context(), ToolCall{ID: "op2", Type: "function", Function: ToolCallFunction{Name: "onepassword_store_item", Arguments: aprErr.ArgsJSON}}, &toolExecContext{ChannelID: "general", Source: "approval", BypassHITL: true, ApprovedReplay: true, Config: eng.Config()}); err == nil {
		t.Fatalf("expected redacted restart args to fail loudly instead of writing [redacted], got %s", st)
	}
}

func TestOpenRouterRetryIdleTimeoutAndPrematureEOF(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			n := attempts.Add(1)
			if n == 1 {
				w.Header().Set("Retry-After", "0")
				http.Error(w, "rate limited", http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok-after-retry\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case "/hang/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			select {
			case <-time.After(500 * time.Millisecond):
			case <-r.Context().Done():
			}
		}
	}))
	defer srv.Close()

	cli := newOpenRouterClient()
	cli.retryBaseDelay = 2 * time.Millisecond
	cli.sseIdleTimeout = 50 * time.Millisecond

	res, err := cli.StreamChat(t.Context(), Config{APIKey: "k", BaseURL: srv.URL + "/v1"}, "m", []ChatMessage{{Role: "user", Content: "hi"}}, nil, nil)
	if err != nil || res.Content != "ok-after-retry" || attempts.Load() != 2 {
		t.Fatalf("expected 429 retry success, got res=%+v attempts=%d err=%v", res, attempts.Load(), err)
	}

	_, err = cli.StreamChat(t.Context(), Config{APIKey: "k", BaseURL: srv.URL + "/hang"}, "m", []ChatMessage{{Role: "user", Content: "hi"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "idle timeout") {
		t.Fatalf("expected per-chunk SSE idle timeout error, got %v", err)
	}

	if _, _, err := readChatSSEWithIdleTimeout(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"), 0, nil); err == nil {
		t.Fatal("expected premature-EOF error before [DONE] with empty finish_reason")
	}
}

func TestMCPStdioEnvFilterSetpgidAndBoundedLine(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "secret-key-do-not-leak")
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "ops-secret-do-not-leak")
	t.Setenv("PATH", "/usr/bin:/bin")

	env := filteredMCPParentEnv()
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "OPENROUTER_API_KEY") || strings.Contains(joined, "OP_SERVICE_ACCOUNT_TOKEN") {
		t.Fatalf("expected sensitive parent env vars stripped from filteredMCPParentEnv, got %v", env)
	}
	if !slices.ContainsFunc(env, func(s string) bool { return strings.HasPrefix(s, "PATH=") }) {
		t.Fatalf("expected PATH preserved in filteredMCPParentEnv, got %v", env)
	}

	oversized := strings.Repeat("x", mcpMaxStdioLineBytes+64) + "\n"
	if _, err := readBoundedStdioLine(bufio.NewReader(strings.NewReader(oversized)), mcpMaxStdioLineBytes); err == nil {
		t.Fatal("expected readBoundedStdioLine to reject oversized stdio message")
	}
}

func TestDurableReplaySanitizesInvalidToolCallArgs(t *testing.T) {
	t.Parallel()
	calls := assistantCallsStepPayload{
		Content: "calling tool",
		ToolCalls: []ToolCall{
			{ID: "c1", Type: "function", Function: ToolCallFunction{Name: reportTriageEvidenceToolName, Arguments: `{"findings":[{"briefing_id":"br-1","trace_key":"deadbeef`}},
			{ID: "c2", Type: "function", Function: ToolCallFunction{Name: "vault_read", Arguments: `{"path":"ok.md"}`}},
		},
	}
	results := map[string]toolResultStepPayload{
		"c1": {Content: `{"error":"invalid arguments JSON"}`},
		"c2": {Content: `{"ok":true}`},
	}

	var completeOut reconstructedRun
	if !appendCompleteRoundReplay(&completeOut, 1, calls, results) {
		t.Fatal("expected appendCompleteRoundReplay to succeed")
	}
	if got := completeOut.Msgs[0].ToolCalls[0].Function.Arguments; got != "{}" {
		t.Fatalf("expected complete replay invalid args sanitized to '{}', got %q", got)
	}
	if got := completeOut.Msgs[0].ToolCalls[1].Function.Arguments; got != `{"path":"ok.md"}` {
		t.Fatalf("expected complete replay valid args preserved, got %q", got)
	}

	var siblingOut reconstructedRun
	appendPartialRoundReplay(&siblingOut, 1, calls, results, "c2")
	if len(siblingOut.Msgs) == 0 || len(siblingOut.Msgs[0].ToolCalls) != 1 {
		t.Fatalf("expected 1 sibling tool call replayed, got %+v", siblingOut.Msgs)
	}
	if got := siblingOut.Msgs[0].ToolCalls[0].Function.Arguments; got != "{}" {
		t.Fatalf("expected sibling replay invalid args sanitized to '{}', got %q", got)
	}
}
