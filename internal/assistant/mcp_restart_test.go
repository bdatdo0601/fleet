package assistant

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestHelperDynamicMCPProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("GO_WANT_DYNAMIC_MCP_HELPER") != "1" {
		t.Log("dynamic mcp helper process idle")
		return
	}
	toolsPath := os.Getenv("TEST_MCP_TOOLS_FILE")
	rawTools, _ := os.ReadFile(toolsPath)
	var toolNames []string
	for part := range strings.SplitSeq(string(rawTools), ",") {
		if clean := strings.TrimSpace(part); clean != "" {
			toolNames = append(toolNames, clean)
		}
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			writeHelperJSON(req.ID, map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}})
		case "tools/list":
			tools := make([]map[string]any, 0, len(toolNames))
			for _, name := range toolNames {
				tools = append(tools, map[string]any{
					"name":        name,
					"description": "Dynamic tool " + name,
					"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				})
			}
			writeHelperJSON(req.ID, map[string]any{"tools": tools})
		case "tools/call":
			writeHelperJSON(req.ID, map[string]any{
				"pid":    os.Getpid(),
				"secret": os.Getenv("TEST_DYN_SECRET"),
				"tool":   req.Params["name"],
			})
		}
	}
}

func TestMCPManagerRestartStdioProcess(t *testing.T) {
	t.Setenv("GO_WANT_DYNAMIC_MCP_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	toolsFile := filepath.Join(t.TempDir(), "tools.txt")
	if err := os.WriteFile(toolsFile, []byte("v1_tool"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_MCP_TOOLS_FILE", toolsFile)

	var secretMu sync.Mutex
	curSecret := "v1"
	mgr := NewMCPManager([]MCPServerConfig{{
		Name:    "dyn",
		Command: exe,
		Args:    []string{"-test.run=^TestHelperDynamicMCPProcess$"},
		EnvRefs: map[string]string{"TEST_DYN_SECRET": "op://Fleet-Agent/Dyn/secret"},
		Enabled: true,
	}}, func(_ context.Context, _ string) (string, error) {
		secretMu.Lock()
		defer secretMu.Unlock()
		return curSecret, nil
	})
	defer mgr.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tools := mgr.ListTools(ctx)
	if len(tools) != 1 || tools[0].FullName != "mcp__dyn__v1_tool" {
		t.Fatalf("unexpected initial tools: %+v", tools)
	}
	res1, err := mgr.CallTool(ctx, "mcp__dyn__v1_tool", map[string]any{})
	if err != nil {
		t.Fatalf("initial CallTool failed: %v", err)
	}
	m1, _ := res1.(map[string]any)
	pid1, _ := m1["pid"].(float64)
	if pid1 == 0 || m1["secret"] != "v1" {
		t.Fatalf("unexpected initial call output: %+v", res1)
	}

	// Simulate upgraded MCP binary/capabilities and rotated secret.
	if err := os.WriteFile(toolsFile, []byte("v1_tool,v2_new_tool"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretMu.Lock()
	curSecret = "v2"
	secretMu.Unlock()

	restartRes, err := mgr.RestartServer(ctx, "dyn")
	if err != nil {
		t.Fatalf("RestartServer failed: %v", err)
	}
	if restartRes.Status != "restarted" || !restartRes.WasConnected || restartRes.PreviousToolCount != 1 || restartRes.ToolCount != 2 {
		t.Fatalf("unexpected restart result: %+v", restartRes)
	}
	if !slices.Equal(restartRes.AddedTools, []string{"v2_new_tool"}) || len(restartRes.RemovedTools) != 0 {
		t.Fatalf("unexpected tool diff: added=%v removed=%v", restartRes.AddedTools, restartRes.RemovedTools)
	}

	res2, err := mgr.CallTool(ctx, "mcp__dyn__v2_new_tool", map[string]any{})
	if err != nil {
		t.Fatalf("post-restart CallTool failed: %v", err)
	}
	m2, _ := res2.(map[string]any)
	pid2, _ := m2["pid"].(float64)
	if pid2 == 0 || pid2 == pid1 || m2["secret"] != "v2" || m2["tool"] != "v2_new_tool" {
		t.Fatalf("expected new PID and secret v2 after restart, got %+v (pid1=%.0f)", res2, pid1)
	}
}

func TestEngineRestartHTTPServerMidTurnAndEventRouting(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	curTools := []string{"ping"}
	var initCount atomic.Int32

	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64          `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			n := initCount.Add(1)
			w.Header().Set("Mcp-Session-Id", fmt.Sprintf("sess-%d", n))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2024-11-05"},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			mu.Lock()
			list := append([]string(nil), curTools...)
			mu.Unlock()
			items := make([]map[string]any, 0, len(list))
			for _, name := range list {
				items = append(items, map[string]any{
					"name":        name,
					"description": "Ext tool " + name,
					"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"tools": items},
			})
		case "tools/call":
			toolName, _ := req.Params["name"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "called:" + toolName}},
				},
			})
		}
	}))
	defer extSrv.Close()

	var llmMu sync.Mutex
	var seenToolSets [][]string
	var round atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/alpha/decisions" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.1}}}`))
			return
		}
		var req struct {
			Messages []ChatMessage `json:"messages"`
			Tools    []ToolSpec    `json:"tools"`
			Stream   bool          `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"KEEP"}}]}`))
			return
		}
		var names []string
		for _, ts := range req.Tools {
			names = append(names, ts.Function.Name)
		}
		llmMu.Lock()
		seenToolSets = append(seenToolSets, names)
		llmMu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch round.Add(1) {
		case 1:
			// Enable new capability right before mcp_restart runs.
			mu.Lock()
			curTools = []string{"ping", "new_capability"}
			mu.Unlock()
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_rst\",\"type\":\"function\",\"function\":{\"name\":\"mcp_restart\",\"arguments\":\"{\\\"name\\\":\\\"ext\\\"}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
		case 2:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_new\",\"type\":\"function\",\"function\":{\"name\":\"mcp__ext__new_capability\",\"arguments\":\"{}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
		default:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Restarted and ran new_capability.\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	deps := &fakeDeps{}
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	cfg.MCPServers = []MCPServerConfig{{
		Name: "ext", Transport: "http", URL: extSrv.URL, Enabled: true, LoadMode: MCPLoadModeDefault, ApprovalPolicy: MCPApprovalPolicyNone,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	eng.Start(t.Context())
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "pick up new ext capability", UserMessageOptions{}); err != nil {
		t.Fatal(err)
	}
	ev := waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "run.ended" {
			return false
		}
		d, _ := ev.Data.(map[string]any)
		m, ok := d["message"].(Message)
		return ok && strings.Contains(m.Content, "Restarted and ran new_capability.")
	})
	_ = ev

	llmMu.Lock()
	if len(seenToolSets) < 3 {
		llmMu.Unlock()
		t.Fatalf("expected at least 3 LLM rounds, got %d", len(seenToolSets))
	}
	if slices.Contains(seenToolSets[0], "mcp__ext__new_capability") {
		llmMu.Unlock()
		t.Fatalf("round 1 should not yet expose new_capability: %v", seenToolSets[0])
	}
	if !slices.Contains(seenToolSets[1], "mcp__ext__new_capability") {
		llmMu.Unlock()
		t.Fatalf("round 2 after mcp_restart should expose new_capability: %v", seenToolSets[1])
	}
	llmMu.Unlock()

	if initCount.Load() < 2 {
		t.Fatalf("expected at least 2 MCP initialize handshakes across restart, got %d", initCount.Load())
	}

	// Verify mcp.restarted audit event was published and routes to events_only.
	deps.mu.Lock()
	var sawRestartEv bool
	for _, pe := range deps.events {
		if pe.Type == "mcp.restarted" && pe.Subject == "ext" {
			sawRestartEv = true
		}
	}
	deps.mu.Unlock()
	if !sawRestartEv {
		t.Fatalf("expected mcp.restarted event to be published")
	}
	sink, _, _, _, _, _ := eng.decideIngressOutcome(EventsConfig{}, events.Event{Type: "mcp.restarted", Severity: "info"}, time.Now().UTC())
	if sink != IngressSinkNoise {
		t.Fatalf("expected mcp.restarted sink %q, got %q", IngressSinkNoise, sink)
	}
}

func TestMCPRestartToolOnDemandAllAndErrors(t *testing.T) {
	t.Parallel()
	var coreHits, activeODHits, dormantODHits atomic.Int32
	coreSrv := newMockHTTPMCPServer(t, "core_ping", "ok", &coreHits)
	defer coreSrv.Close()
	activeODSrv := newMockHTTPMCPServer(t, "od_active", "ok", &activeODHits)
	defer activeODSrv.Close()
	dormantODSrv := newMockHTTPMCPServer(t, "od_dormant", "ok", &dormantODHits)
	defer dormantODSrv.Close()

	var failOnce atomic.Bool
	failOnce.Store(false)
	flakySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failOnce.Load() {
			http.Error(w, "server restarting failure", http.StatusInternalServerError)
			return
		}
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05"}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"tools": []map[string]any{{"name": "flaky_op", "inputSchema": map[string]any{"type": "object"}}}},
			})
		}
	}))
	defer flakySrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.MCPServers = []MCPServerConfig{
		{Name: "core", Transport: "http", URL: coreSrv.URL, Enabled: true, LoadMode: MCPLoadModeDefault, ApprovalPolicy: MCPApprovalPolicyNone},
		{Name: "od_active", Transport: "http", URL: activeODSrv.URL, Enabled: true, LoadMode: MCPLoadModeOnDemand, ApprovalPolicy: MCPApprovalPolicyNone},
		{Name: "od_dormant", Transport: "http", URL: dormantODSrv.URL, Enabled: true, LoadMode: MCPLoadModeOnDemand, ApprovalPolicy: MCPApprovalPolicyNone},
		{Name: "disabled_srv", Transport: "http", URL: coreSrv.URL, Enabled: false, LoadMode: MCPLoadModeDefault},
		{Name: "flaky", Transport: "http", URL: flakySrv.URL, Enabled: true, LoadMode: MCPLoadModeOnDemand, ApprovalPolicy: MCPApprovalPolicyNone},
		{
			Name: "gcal", Transport: "http", URL: "https://calendarmcp.googleapis.com/mcp/v1", Enabled: true, LoadMode: MCPLoadModeOnDemand,
			OAuth: &MCPOAuthConfig{Enabled: true, Provider: "google", ClientID: "cid", ClientSecretOPRef: "op://Vault/GCal/secret"},
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Restart", Slug: "restart"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Restarting an explicit on_demand server activates it in the topic and exposes its tools.
	var dirty atomic.Bool
	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "general", TopicID: top.ID, Source: "chat", Config: eng.Config(), Widgets: &widgets, ToolsDirty: &dirty}

	out, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "r1",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_restart", Arguments: `{"name":"od_active"}`},
	}, tctx)
	if err != nil {
		t.Fatalf("mcp_restart od_active failed: %v", err)
	}
	if !dirty.Swap(false) {
		t.Fatalf("expected ToolsDirty=true after mcp_restart")
	}
	if !strings.Contains(out, `"status":"restarted"`) || !strings.Contains(out, `"active_in_topic":true`) {
		t.Fatalf("unexpected mcp_restart output: %s", out)
	}
	specs := eng.buildToolSpecs(t.Context(), "general", top.ID)
	var hasODActive bool
	for _, s := range specs {
		if s.Function.Name == "mcp__od_active__od_active" {
			hasODActive = true
		}
	}
	if !hasODActive {
		t.Fatalf("expected mcp__od_active__od_active to be exposed after explicit mcp_restart")
	}

	// 2. all=true restarts core + od_active without waking od_dormant or failing on gcal/flaky.
	dormantBefore := dormantODHits.Load()
	outAll, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "r2",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_restart", Arguments: `{"all":true}`},
	}, tctx)
	if err != nil {
		t.Fatalf("mcp_restart all=true failed: %v", err)
	}
	if dormantODHits.Load() != dormantBefore {
		t.Fatalf("expected all=true not to wake dormant on_demand server, got %d hits", dormantODHits.Load())
	}
	if !strings.Contains(outAll, `"name":"core"`) || !strings.Contains(outAll, `"name":"od_active"`) || strings.Contains(outAll, `"name":"od_dormant"`) {
		t.Fatalf("unexpected all=true output: %s", outAll)
	}

	// 3. OAuth-unauthorized server returns oauth_required and attaches widget.
	widgets = nil
	outOAuth, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "r3",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_restart", Arguments: `{"names":["gcal","disabled_srv","missing_srv"]}`},
	}, tctx)
	if err != nil {
		t.Fatalf("mcp_restart batch failed: %v", err)
	}
	if !strings.Contains(outOAuth, `"status":"oauth_required"`) || !strings.Contains(outOAuth, `"status":"disabled"`) || !strings.Contains(outOAuth, `"status":"not_found"`) {
		t.Fatalf("unexpected batch statuses: %s", outOAuth)
	}
	if len(widgets) != 1 || widgets[0].Kind != "mcp_oauth" {
		t.Fatalf("expected mcp_oauth widget, got %+v", widgets)
	}

	// 4. Failing restart evicts stale cached connection cleanly.
	if _, err := eng.mcp.ensureConn(t.Context(), "flaky"); err != nil {
		t.Fatalf("initial flaky ensureConn failed: %v", err)
	}
	if !eng.mcp.IsConnected("flaky") {
		t.Fatalf("expected flaky to be connected initially")
	}
	failOnce.Store(true)
	outFail, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "r4",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_restart", Arguments: `{"name":"flaky"}`},
	}, tctx)
	if err != nil {
		t.Fatalf("expected structured error result, got tool error: %v", err)
	}
	if !strings.Contains(outFail, `"status":"error"`) {
		t.Fatalf("expected error status in output: %s", outFail)
	}
	if eng.mcp.IsConnected("flaky") {
		t.Fatalf("expected failed restart to evict stale connection")
	}
}
