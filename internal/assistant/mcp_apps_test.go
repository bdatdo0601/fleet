package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPAppsResourceDiscoveryAttachAndReadOnlyProxy(t *testing.T) {
	t.Parallel()
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64          `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2024-11-05"},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "metrics_view",
							"description": "Inspect metrics panel",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"service": map[string]any{"type": "string"}}},
							"annotations": map[string]any{"readOnlyHint": true, "destructiveHint": false},
							"_meta":       map[string]any{"ui": map[string]any{"resourceUri": "ui://demo/panel"}},
						},
						{
							"name":        "service_restart",
							"description": "Restart a service",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
							"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true},
						},
					},
				},
			})
		case "tools/call":
			toolName, _ := req.Params["name"].(string)
			args, _ := req.Params["arguments"].(map[string]any)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"service": args["service"],
					"tool":    toolName,
					"ok":      true,
				},
			})
		case "resources/read":
			uri, _ := req.Params["uri"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"contents": []map[string]any{{
						"uri":      uri,
						"mimeType": "text/html",
						"text":     `<div id="panel">Live Metrics</div><script>window.fleet.submit("refresh", {ok:true}, "Refresh");</script>`,
					}},
				},
			})
		}
	}))
	defer mcpSrv.Close()

	eng := openTestAssistantEngine(t, nil)
	cfg := eng.Config()
	cfg.Enabled = true
	cfg.MCPServers = []MCPServerConfig{{
		Name:           "demo",
		Transport:      "http",
		URL:            mcpSrv.URL,
		Enabled:        true,
		ApprovalPolicy: MCPApprovalPolicyWritesOnly,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ext, ok := eng.mcp.FindTool(t.Context(), "mcp__demo__metrics_view")
	if !ok || ext.UIResourceURI != "ui://demo/panel" || !ext.ReadOnly || ext.RequireApproval {
		t.Fatalf("unexpected discovered MCP App tool metadata: ok=%v ext=%+v", ok, ext)
	}

	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Widgets: &widgets}
	rawCall, _ := json.Marshal(map[string]any{"service": "api"})
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "mcp_1",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp__demo__metrics_view", Arguments: string(rawCall)},
	}, tctx); err != nil {
		t.Fatalf("dispatchExternalMCPTool failed: %v", err)
	}
	if len(widgets) != 1 || widgets[0].Kind != "html" || !strings.Contains(widgets[0].HTML, "Live Metrics") {
		t.Fatalf("expected attached MCP App HTML widget, got %+v", widgets)
	}
	wData, _ := widgets[0].Data.(map[string]any)
	if wData["mcp_app"] != true || wData["server"] != "demo" || wData["resource_uri"] != "ui://demo/panel" {
		t.Fatalf("unexpected mcp_app metadata: %+v", wData)
	}

	// Persist message with the MCP App widget and a non-MCP widget to test CallWidgetMCPTool guards.
	msg, err := eng.Store().AppendMessage(Message{
		ChannelID: "general",
		Role:      "assistant",
		Content:   "Metrics panel attached.",
		Widgets: []WidgetPayload{
			widgets[0],
			{Kind: "html", Title: "Plain", HTML: "<div>plain</div>"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Allowed: read-only, non-approval tool on bound server.
	proxyRes, err := eng.CallWidgetMCPTool(t.Context(), "general", msg.ID, 0, "metrics_view", map[string]any{"service": "worker"})
	if err != nil {
		t.Fatalf("CallWidgetMCPTool read-only failed: %v", err)
	}
	resMap, _ := proxyRes.(map[string]any)
	if resMap["service"] != "worker" || resMap["ok"] != true {
		t.Fatalf("unexpected CallWidgetMCPTool result: %+v", proxyRes)
	}

	// Denied: write/approval tool on bound server.
	if _, err := eng.CallWidgetMCPTool(t.Context(), "general", msg.ID, 0, "service_restart", nil); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected write/approval tool rejected with read-only error, got %v", err)
	}

	// Denied: non-MCP-App widget index.
	if _, err := eng.CallWidgetMCPTool(t.Context(), "general", msg.ID, 1, "metrics_view", nil); err == nil {
		t.Fatalf("expected non-MCP-App widget rejected")
	}

	// Denied: out-of-range widget index and invalid/cross-server tool name.
	if _, err := eng.CallWidgetMCPTool(t.Context(), "general", msg.ID, 9, "metrics_view", nil); err == nil {
		t.Fatalf("expected out-of-range widget index rejected")
	}
	if _, err := eng.CallWidgetMCPTool(t.Context(), "general", msg.ID, 0, "other__tool", nil); err == nil {
		t.Fatalf("expected invalid tool name rejected")
	}
}
