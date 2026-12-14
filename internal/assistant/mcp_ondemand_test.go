package assistant

import (
	"context"
	"encoding/json"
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

func newMockHTTPMCPServer(t *testing.T, toolName, resultText string, reqCount *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reqCount != nil {
			reqCount.Add(1)
		}
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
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
					"tools": []map[string]any{{
						"name":        toolName,
						"description": "Mock tool " + toolName,
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
					}},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": resultText}},
				},
			})
		}
	}))
}

func waitForAssistantEvent(t *testing.T, sub chan StreamEvent, timeout time.Duration, match func(StreamEvent) bool) StreamEvent {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-sub:
			if match(ev) {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for assistant stream event")
		}
	}
}

func TestMCPLoadModeConfigNormalizeValidate(t *testing.T) {
	t.Parallel()
	if got := NormalizeMCPLoadMode(""); got != MCPLoadModeDefault {
		t.Fatalf("expected default, got %q", got)
	}
	if got := NormalizeMCPLoadMode(" ON_DEMAND "); got != MCPLoadModeOnDemand {
		t.Fatalf("expected on_demand, got %q", got)
	}
	if got := NormalizeMCPLoadMode("something_else"); got != MCPLoadModeDefault {
		t.Fatalf("expected fallback default, got %q", got)
	}

	norm := NormalizeMCPServerConfig(MCPServerConfig{Name: "Stripe", Transport: "http", URL: "https://mcp.stripe.com"})
	if norm.LoadMode != MCPLoadModeDefault {
		t.Fatalf("expected default load_mode, got %q", norm.LoadMode)
	}

	if err := ValidateMCPServerConfig(MCPServerConfig{
		Name: "stripe", Transport: "http", URL: "https://mcp.stripe.com", LoadMode: MCPLoadModeOnDemand,
	}, true); err != nil {
		t.Fatalf("expected valid on_demand config, got %v", err)
	}
	if err := ValidateMCPServerConfig(MCPServerConfig{
		Name: "stripe", Transport: "http", URL: "https://mcp.stripe.com", LoadMode: "lazy_bogus",
	}, true); err == nil {
		t.Fatalf("expected invalid load_mode to be rejected")
	}
}

func TestParseSkillFrontmatterMCPServers(t *testing.T) {
	t.Parallel()
	inline := `---
name: stripe-ops
description: Audit billing
tags: [finance, ops]
mcp_servers: [Stripe, billing, stripe, "linear"]
---
# Body`
	sk1 := ParseSkillFrontmatter("stripe-ops", inline)
	if !slices.Equal(sk1.MCPServers, []string{"stripe", "billing", "linear"}) {
		t.Fatalf("unexpected inline mcp_servers: %#v", sk1.MCPServers)
	}
	if !slices.Equal(sk1.Tags, []string{"finance", "ops"}) {
		t.Fatalf("unexpected tags: %#v", sk1.Tags)
	}

	multiline := `---
name: multi-ops
description: Multi-line lists
mcp_servers:
  - "GitHub"
  - github
  - Sentry
tags:
  - eng
---
Body`
	sk2 := ParseSkillFrontmatter("multi-ops", multiline)
	if !slices.Equal(sk2.MCPServers, []string{"github", "sentry"}) {
		t.Fatalf("unexpected multiline mcp_servers: %#v", sk2.MCPServers)
	}
	if !slices.Equal(sk2.Tags, []string{"eng"}) {
		t.Fatalf("unexpected multiline tags: %#v", sk2.Tags)
	}
}

func TestOnDemandMCPNotLoadedByDefaultAndLoadedViaSkillRead(t *testing.T) {
	t.Parallel()
	var coreHits, billingHits atomic.Int32
	coreSrv := newMockHTTPMCPServer(t, "core_ping", "pong", &coreHits)
	defer coreSrv.Close()
	billingSrv := newMockHTTPMCPServer(t, "list_invoices", "inv_123", &billingHits)
	defer billingSrv.Close()

	var mu sync.Mutex
	var seenToolSets [][]string
	var mode atomic.Int32 // 1 = normal turn, 2 = skill_read -> billing call, 3 = follow-up turn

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
		mu.Lock()
		seenToolSets = append(seenToolSets, names)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		lastIsTool := len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].Role == "tool"
		hasBillingTool := slices.Contains(names, "mcp__billing__list_invoices")
		switch mode.Load() {
		case 1:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Core only reply.\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		case 2:
			if !lastIsTool {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_sk\",\"type\":\"function\",\"function\":{\"name\":\"skill_read\",\"arguments\":\"{\\\"name\\\":\\\"stripe-ops\\\"}\"}}]}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			} else if hasBillingTool && !strings.Contains(fmt.Sprint(req.Messages[len(req.Messages)-1].Content), "inv_123") {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_bill\",\"type\":\"function\",\"function\":{\"name\":\"mcp__billing__list_invoices\",\"arguments\":\"{}\"}}]}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			} else {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Invoice inv_123 ready.\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			}
		case 3:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Follow-up reply.\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	cfg.MCPServers = []MCPServerConfig{
		{Name: "core", Transport: "http", URL: coreSrv.URL, Enabled: true, LoadMode: MCPLoadModeDefault, ApprovalPolicy: MCPApprovalPolicyNone},
		{Name: "billing", Transport: "http", URL: billingSrv.URL, Enabled: true, LoadMode: MCPLoadModeOnDemand, ApprovalPolicy: MCPApprovalPolicyNone},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	v, err := eng.vault()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveSkill("stripe-ops", "---\nname: stripe-ops\ndescription: Billing ops\nmcp_servers: [billing]\n---\nUse mcp__billing__list_invoices."); err != nil {
		t.Fatal(err)
	}

	top1, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic 1", Slug: "topic-1"})
	if err != nil {
		t.Fatal(err)
	}
	top2, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic 2", Slug: "topic-2"})
	if err != nil {
		t.Fatal(err)
	}

	eng.Start(t.Context())
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	// 1. Normal turn on topic 1: billing must NOT be exposed or contacted.
	mode.Store(1)
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "hello", UserMessageOptions{TopicID: top1.ID}); err != nil {
		t.Fatal(err)
	}
	waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool { return ev.Type == "run.ended" && ev.TopicID == top1.ID })
	if billingHits.Load() != 0 {
		t.Fatalf("expected 0 billing HTTP hits before skill_read, got %d", billingHits.Load())
	}
	if coreHits.Load() == 0 {
		t.Fatalf("expected default server core to be connected")
	}

	// 2. Turn on topic 1 calling skill_read("stripe-ops") -> dynamically exposes mcp__billing__list_invoices on next round.
	mode.Store(2)
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "check invoices", UserMessageOptions{TopicID: top1.ID}); err != nil {
		t.Fatal(err)
	}
	ev := waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "run.ended" || ev.TopicID != top1.ID {
			return false
		}
		d, _ := ev.Data.(map[string]any)
		m, ok := d["message"].(Message)
		return ok && strings.Contains(m.Content, "inv_123")
	})
	_ = ev

	// 3. Follow-up turn on topic 1 keeps billing sticky; turn on topic 2 does NOT expose billing.
	mode.Store(3)
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "follow up", UserMessageOptions{TopicID: top1.ID}); err != nil {
		t.Fatal(err)
	}
	waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "run.ended" || ev.TopicID != top1.ID {
			return false
		}
		d, _ := ev.Data.(map[string]any)
		m, ok := d["message"].(Message)
		return ok && strings.Contains(m.Content, "Follow-up")
	})

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "other topic", UserMessageOptions{TopicID: top2.ID}); err != nil {
		t.Fatal(err)
	}
	waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
		return ev.Type == "run.ended" && ev.TopicID == top2.ID
	})

	mu.Lock()
	defer mu.Unlock()
	if len(seenToolSets) < 6 {
		t.Fatalf("expected at least 6 LLM requests, got %d", len(seenToolSets))
	}
	// Request 0: normal turn on topic 1 -> core only, no billing.
	if !slices.Contains(seenToolSets[0], "mcp__core__core_ping") || slices.Contains(seenToolSets[0], "mcp__billing__list_invoices") {
		t.Fatalf("turn 1 toolset unexpected: %v", seenToolSets[0])
	}
	// Request 1: round 1 before skill_read -> no billing.
	if slices.Contains(seenToolSets[1], "mcp__billing__list_invoices") {
		t.Fatalf("round 1 before skill_read should not contain billing")
	}
	// Request 2: round 2 after skill_read -> billing injected!
	if !slices.Contains(seenToolSets[2], "mcp__billing__list_invoices") {
		t.Fatalf("round 2 after skill_read missing billing: %v", seenToolSets[2])
	}
	// Request 4: follow-up turn on topic 1 -> billing still sticky.
	if !slices.Contains(seenToolSets[4], "mcp__billing__list_invoices") {
		t.Fatalf("follow-up turn on topic 1 should keep billing sticky: %v", seenToolSets[4])
	}
	// Request 5: topic 2 -> billing not exposed.
	if slices.Contains(seenToolSets[5], "mcp__billing__list_invoices") {
		t.Fatalf("topic 2 should not expose topic 1's on-demand MCP")
	}

	// Archiving topic 1 clears its active MCP servers.
	archived := TopicStatusArchived
	if _, err := eng.UpdateChannelTopic(t.Context(), top1.ID, TopicPatch{Status: &archived}); err != nil {
		t.Fatal(err)
	}
	if got := eng.activeMCPServerSet("general", top1.ID); len(got) != 0 {
		t.Fatalf("expected archived topic active MCP servers cleared, got %v", got)
	}

	// Channel reset clears remaining in-memory active MCP servers.
	eng.activateMCPServers("general", top2.ID, []string{"billing"})
	if _, err := eng.ResetChannel("general", true); err != nil {
		t.Fatal(err)
	}
	eng.activeMCPMu.RLock()
	remaining := len(eng.activeMCP)
	eng.activeMCPMu.RUnlock()
	if remaining != 0 {
		t.Fatalf("expected channel reset to clear activeMCP map, got %d entries", remaining)
	}
}

func TestOnDemandMCPApprovalResumeAndRestartPersistence(t *testing.T) {
	t.Parallel()
	var billingHits, unusedHits atomic.Int32
	billingSrv := newMockHTTPMCPServer(t, "refund", "refunded_ok", &billingHits)
	defer billingSrv.Close()
	unusedSrv := newMockHTTPMCPServer(t, "unused_tool", "unused", &unusedHits)
	defer unusedSrv.Close()

	var mu sync.Mutex
	var resumedHasBilling bool
	var step atomic.Int32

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
		w.Header().Set("Content-Type", "text/event-stream")
		n := step.Add(1)
		switch n {
		case 1:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_sk\",\"type\":\"function\",\"function\":{\"name\":\"skill_read\",\"arguments\":\"{\\\"name\\\":\\\"billing-refund\\\"}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
		case 2:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_ref\",\"type\":\"function\",\"function\":{\"name\":\"mcp__billing__refund\",\"arguments\":\"{}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
		default:
			mu.Lock()
			resumedHasBilling = slices.Contains(names, "mcp__billing__refund")
			mu.Unlock()
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Refund complete.\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultPath := filepath.Join(tmp, "vault")

	eng, err := Open(dbPath, cfgPath, vaultPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	cfg.MCPServers = []MCPServerConfig{
		{Name: "billing", Transport: "http", URL: billingSrv.URL, Enabled: true, LoadMode: MCPLoadModeOnDemand, RequireApprovalTools: []string{"*"}},
		{Name: "unused", Transport: "http", URL: unusedSrv.URL, Enabled: true, LoadMode: MCPLoadModeOnDemand, RequireApprovalTools: []string{"*"}},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	v, _ := eng.vault()
	if _, err := v.SaveSkill("billing-refund", "---\nname: billing-refund\ndescription: Refund\nmcp_servers: [billing]\n---\nRun refund."); err != nil {
		t.Fatal(err)
	}
	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Refund", Slug: "refund"})
	if err != nil {
		t.Fatal(err)
	}

	eng.Start(t.Context())
	sub := eng.Subscribe()
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "issue refund", UserMessageOptions{TopicID: top.ID}); err != nil {
		t.Fatal(err)
	}
	aprEv := waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool { return ev.Type == "approval" })
	var apr Approval
	switch d := aprEv.Data.(type) {
	case Approval:
		apr = d
	case *Approval:
		apr = *d
	default:
		t.Fatalf("expected Approval, got %T", aprEv.Data)
	}
	eng.Unsubscribe(sub)
	_ = eng.Close()

	// Reopen engine on the same DB to simulate lighthouse restart before approval resume.
	eng2, err := Open(dbPath, cfgPath, vaultPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()
	eng2.Start(t.Context())
	sub2 := eng2.Subscribe()
	defer eng2.Unsubscribe(sub2)

	if _, err := eng2.DecideApproval(apr.ID, true, "ok"); err != nil {
		t.Fatal(err)
	}
	waitForAssistantEvent(t, sub2, 5*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "run.ended" || ev.TopicID != top.ID {
			return false
		}
		d, _ := ev.Data.(map[string]any)
		m, ok := d["message"].(Message)
		return ok && strings.Contains(m.Content, "Refund complete.")
	})

	mu.Lock()
	gotBilling := resumedHasBilling
	mu.Unlock()
	if !gotBilling {
		t.Fatalf("expected resumed turn after restart to retain billing MCP tools")
	}
	if unusedHits.Load() != 0 {
		t.Fatalf("expected unrelated on_demand server unused to have 0 HTTP hits, got %d", unusedHits.Load())
	}
}

func TestMCPActivateToolAndOAuthCard(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := newMockHTTPMCPServer(t, "ping", "ok", &hits)
	defer srv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.MCPServers = []MCPServerConfig{
		{Name: "unbound", Transport: "http", URL: srv.URL, Enabled: true, LoadMode: MCPLoadModeOnDemand, ApprovalPolicy: MCPApprovalPolicyNone},
		{
			Name: "gcal", Transport: "http", URL: "https://calendarmcp.googleapis.com/mcp/v1", Enabled: true, LoadMode: MCPLoadModeOnDemand,
			OAuth: &MCPOAuthConfig{Enabled: true, Provider: "google", ClientID: "cid", ClientSecretOPRef: "op://Vault/GCal/secret"},
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Test", Slug: "test"})
	if err != nil {
		t.Fatal(err)
	}

	var dirty atomic.Bool
	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "general", TopicID: top.ID, Source: "chat", Config: eng.Config(), Widgets: &widgets, ToolsDirty: &dirty}

	out, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "a1",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_activate", Arguments: `{"names":["unbound","gcal","missing"]}`},
	}, tctx)
	if err != nil {
		t.Fatalf("mcp_activate failed: %v", err)
	}
	if !dirty.Load() {
		t.Fatalf("expected ToolsDirty to be marked true")
	}
	if !strings.Contains(out, `"status":"active"`) || !strings.Contains(out, `"status":"oauth_required"`) || !strings.Contains(out, `"status":"not_found"`) {
		t.Fatalf("unexpected mcp_activate output: %s", out)
	}
	if len(widgets) != 1 || widgets[0].Kind != "mcp_oauth" {
		t.Fatalf("expected mcp_oauth widget for unauthorized gcal, got %+v", widgets)
	}
	specs := eng.buildToolSpecs(t.Context(), "general", top.ID)
	hasPing := false
	for _, s := range specs {
		if s.Function.Name == "mcp__unbound__ping" {
			hasPing = true
		}
	}
	if !hasPing {
		t.Fatalf("expected mcp__unbound__ping in buildToolSpecs after mcp_activate")
	}
}

func TestMCPConfigurePartialUpdatePreservesExistingFields(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := newMockHTTPMCPServer(t, "query", "rows", &hits)
	defer srv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref == "op://Vault/Stripe/key" {
			return "Bearer test-stripe-key", nil
		}
		return "", fmt.Errorf("unexpected op ref: %s", ref)
	})

	cfg := DefaultConfig()
	cfg.MCPServers = []MCPServerConfig{{
		Name:                 "stripe",
		Transport:            "http",
		URL:                  srv.URL,
		HeaderRefs:           map[string]string{"Authorization": "op://Vault/Stripe/key"},
		Enabled:              true,
		Exposure:             ExposurePersonalDevices,
		LoadMode:             MCPLoadModeDefault,
		ApprovalPolicy:       MCPApprovalPolicyWritesOnly,
		RequireApprovalTools: []string{"refund"},
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	v, _ := eng.vault()
	if _, err := v.SaveSkill("stripe-audit", "---\nname: stripe-audit\ndescription: Audit\nmcp_servers: [stripe]\n---\nAudit."); err != nil {
		t.Fatal(err)
	}

	var dirty atomic.Bool
	tctx := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true, ApprovedReplay: true, ToolsDirty: &dirty}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "c1",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_configure", Arguments: `{"name":"stripe","load_mode":"on_demand"}`},
	}, tctx); err != nil {
		t.Fatalf("partial mcp_configure failed: %v", err)
	}
	if !dirty.Load() {
		t.Fatalf("expected ToolsDirty after mcp_configure")
	}

	got := eng.Config().MCPServers[0]
	if got.LoadMode != MCPLoadModeOnDemand ||
		got.URL != srv.URL ||
		got.HeaderRefs["Authorization"] != "op://Vault/Stripe/key" ||
		got.Exposure != ExposurePersonalDevices ||
		got.ApprovalPolicy != MCPApprovalPolicyWritesOnly ||
		!slices.Equal(got.RequireApprovalTools, []string{"refund"}) ||
		!got.Enabled {
		t.Fatalf("partial mcp_configure did not preserve existing fields: %+v", got)
	}

	hitsBeforeList := hits.Load()
	listOut, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "l1",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_list", Arguments: `{}`},
	}, tctx)
	if err != nil {
		t.Fatalf("mcp_list failed: %v", err)
	}
	if hits.Load() != hitsBeforeList {
		t.Fatalf("expected mcp_list not to wake dormant on_demand server")
	}
	if !strings.Contains(listOut, `"skill_bindings":{"stripe":["stripe-audit"]}`) {
		t.Fatalf("expected skill_bindings in mcp_list output, got %s", listOut)
	}
}

func TestDoctorWithDormantOnDemandMCP(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := newMockHTTPMCPServer(t, "query", "rows", &hits)
	defer srv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.MCPServers = []MCPServerConfig{{
		Name: "stripe", Transport: "http", URL: srv.URL, Enabled: true, LoadMode: MCPLoadModeOnDemand,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	chk := eng.checkMCPDoctor(context.Background(), eng.Config())
	if chk.Status != "ok" {
		t.Fatalf("expected doctor status ok for dormant on_demand server, got %+v", chk)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected doctor not to wake dormant on_demand server, got %d hits", hits.Load())
	}
}

func TestMergeTopicsUnionsActiveMCPServers(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	topA, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "A", Slug: "a", ActiveMCPServers: []string{"stripe", "linear"}})
	if err != nil {
		t.Fatal(err)
	}
	topB, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "B", Slug: "b", ActiveMCPServers: []string{"linear", "github"}})
	if err != nil {
		t.Fatal(err)
	}
	eng.activeMCPMu.Lock()
	eng.activeMCP[runKey("general", topA.ID)] = map[string]bool{"stripe": true, "linear": true}
	eng.activeMCP[runKey("general", topB.ID)] = map[string]bool{"linear": true, "github": true}
	eng.activeMCPMu.Unlock()

	merged, _, err := eng.MergeTopicsBatch(t.Context(), []string{topA.ID}, topB.ID, "")
	if err != nil {
		t.Fatalf("MergeTopicsBatch failed: %v", err)
	}
	if !slices.Equal(merged.ActiveMCPServers, []string{"github", "linear", "stripe"}) {
		t.Fatalf("expected unioned active_mcp_servers, got %#v", merged.ActiveMCPServers)
	}
	got := eng.activeMCPServerSet("general", topB.ID)
	if !got["github"] || !got["linear"] || !got["stripe"] {
		t.Fatalf("expected in-memory activeMCP union after merge, got %v", got)
	}
	eng.activeMCPMu.RLock()
	_, srcExists := eng.activeMCP[runKey("general", topA.ID)]
	eng.activeMCPMu.RUnlock()
	if srcExists {
		t.Fatalf("expected source topic activeMCP entry removed after merge")
	}
}

func TestOnDemandDormantStatusAndCalendarInviteGuidance(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "server/discover", "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"protocolVersion": mcpProtocolVersion, "capabilities": map[string]any{}},
			})
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"tools": []map[string]any{
					{"name": "update_event", "description": "Update an event", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
				}},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"error": map[string]any{"code": -32603, "message": "Internal error encountered."},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.MCPServers = []MCPServerConfig{
		{Name: "google-calendar", Transport: "http", URL: srv.URL, Enabled: true, LoadMode: MCPLoadModeDefault},
		{Name: "google-gmail", Transport: "http", URL: srv.URL, Enabled: true, LoadMode: MCPLoadModeOnDemand},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. Dormant on_demand server reports dormant=true and status="on_demand_ready" before activation.
	statuses := eng.mcp.ListServerStatuses(t.Context(), eng.Config().MCPServers)
	var calSt, gmailSt MCPServerStatus
	for _, st := range statuses {
		switch st.Name {
		case "google-calendar":
			calSt = st
		case "google-gmail":
			gmailSt = st
		}
	}
	if !calSt.Connected || calSt.Dormant || calSt.Status != "connected" {
		t.Fatalf("expected google-calendar connected, got %+v", calSt)
	}
	if gmailSt.Connected || !gmailSt.Dormant || gmailSt.Status != "on_demand_ready" {
		t.Fatalf("expected google-gmail dormant/on_demand_ready, got %+v", gmailSt)
	}

	// 2. System prompt includes on-demand readiness and Google Calendar fromGmail invite guidance.
	ch, _ := eng.store.GetChannel("general")
	msgs := eng.buildPromptMessages(t.Context(), *ch, []Message{{Role: "user", Content: "Share my flight invite"}}, nil)
	sysBytes, _ := json.Marshal(msgs[0])
	sysStr := string(sysBytes)
	if !strings.Contains(sysStr, "on_demand_ready") || !strings.Contains(sysStr, "fromGmail") || !strings.Contains(sysStr, "create_event") {
		t.Fatalf("expected on-demand readiness and fromGmail calendar guidance in system prompt, got %s", sysStr)
	}

	// 3. Calendar update_event failure with attendees appends actionable fromGmail hint.
	_, callErr := eng.callExternalMCPWithElicitation(t.Context(), "mcp__google-calendar__update_event", map[string]any{
		"event_id":  "ev-flight-1",
		"attendees": []any{"friend@example.com"},
	}, true)
	if callErr == nil || !strings.Contains(callErr.Error(), "fromGmail") || !strings.Contains(callErr.Error(), "create_event") {
		t.Fatalf("expected actionable fromGmail/create_event hint on update_event error, got %v", callErr)
	}
}
