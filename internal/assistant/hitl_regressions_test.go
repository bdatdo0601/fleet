package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ListApprovalsByTrace once ran a nested query inside an open rows loop on the single-connection store and hung.
func TestListApprovalsByTraceSubstringCollisionDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	s, err := OpenStore(filepath.Join(t.TempDir(), "assistant.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []Approval{
		{ID: "apr_collision", ChannelID: "c1", ToolName: "x", TriggerEventIDs: []int64{123}},
		{ID: "apr_linked", ChannelID: "c1", ToolName: "x", TriggerEventIDs: []int64{99}},
		{ID: "apr_direct", ChannelID: "c1", ToolName: "x", TriggerEventIDs: []int64{12}},
	} {
		if _, err := s.CreateApproval(a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RecordEventDecision(EventDecision{RawEventID: 12, ApprovalID: "apr_linked", Stage: "hitl", Outcome: "approval_created", ActorType: "assistant"}); err != nil {
		t.Fatal(err)
	}

	type result struct {
		aprs []Approval
		err  error
	}
	done := make(chan result, 1)
	go func() {
		aprs, err := s.ListApprovalsByTrace("", 12)
		done <- result{aprs, err}
	}()
	var res result
	select {
	case res = <-done:
		// Register Close only after the call returns: a deadlocked store holds s.mu and Close would hang.
		t.Cleanup(func() { _ = s.Close() })
	case <-time.After(5 * time.Second):
		t.Fatal("ListApprovalsByTrace deadlocked on a substring event-ID collision")
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	ids := make([]string, 0, len(res.aprs))
	for _, a := range res.aprs {
		ids = append(ids, a.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"apr_direct", "apr_linked"}) {
		t.Fatalf("approvals = %v, want [apr_direct apr_linked]", ids)
	}
}

// A case-variant "HITL" key once bypassed the exact-match guard, and json.Decoder merged it into Config.HITL.
func TestAssistantConfigUpdateRejectsCaseVariantHITLKey(t *testing.T) {
	t.Parallel()
	eng := openTestAssistantEngine(t, nil)
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	for _, key := range []string{"hitl", "HITL", "Hitl", " hitl "} {
		patch := map[string]any{key: map[string]any{"channel_policies": map[string]any{"evil": map[string]any{"domains": map[string]any{"host": "auto"}}}}}
		_, err := eng.execAssistantConfigUpdateTool(t.Context(), patch, "{}", tctx)
		if err == nil || !strings.Contains(err.Error(), "hitl cannot be modified") {
			t.Fatalf("key %q: err = %v, want hitl guard rejection", key, err)
		}
	}
	if _, ok := eng.Config().HITL.ChannelPolicies["evil"]; ok {
		t.Fatal("HITL channel policy changed through assistant_config_update")
	}
}

func TestValidateTopLevelPatchKeysRejectsNonCanonicalKeys(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"Models", "MODELS", " models"} {
		if err := validateTopLevelPatchKeys(map[string]any{key: map[string]any{}}); err == nil || !strings.Contains(err.Error(), "must be lowercase") {
			t.Fatalf("key %q: err = %v, want non-canonical key rejection", key, err)
		}
	}
	if err := validateTopLevelPatchKeys(map[string]any{"models": map[string]any{}}); err != nil {
		t.Fatalf("canonical key rejected: %v", err)
	}
}

// The external-MCP fallback once compared a rule label with "ask", so an explicit ask policy never gated unflagged tools.
func TestExternalMCPAskPolicyGatesUnflaggedTool(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05"}
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{
				"name":        "status_read",
				"description": "Read status",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				"annotations": map[string]any{"readOnlyHint": true},
			}}}
		case "tools/call":
			calls.Add(1)
			result = map[string]any{"ok": true}
		default:
			result = map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	defer mcpSrv.Close()

	eng := openTestAssistantEngine(t, nil)
	cfg := eng.Config()
	cfg.Enabled = true
	cfg.MCPServers = []MCPServerConfig{{Name: "demo", Transport: "http", URL: mcpSrv.URL, Enabled: true, ApprovalPolicy: MCPApprovalPolicyWritesOnly}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	const tool = "mcp__demo__status_read"
	if ext, ok := eng.mcp.FindTool(t.Context(), tool); !ok || ext.RequireApproval {
		t.Fatalf("want an unflagged discovered tool, got ok=%v ext=%+v", ok, ext)
	}

	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	if _, err := eng.dispatchExternalMCPTool(t.Context(), tool, map[string]any{}, "{}", tctx); err != nil {
		t.Fatalf("without an ask rule the unflagged tool should run: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("tools/call count = %d, want 1", got)
	}

	cfg = eng.Config()
	cfg.HITL.DefaultPolicy.Domains = map[string]string{"external_mcp": hitlActionAsk}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	tctx = &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	_, err := eng.dispatchExternalMCPTool(t.Context(), tool, map[string]any{}, "{}", tctx)
	if _, ok := errors.AsType[*approvalRequiredError](err); !ok {
		t.Fatalf("err = %v, want approvalRequiredError under an external_mcp=ask policy", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("tool ran despite the ask policy: tools/call count = %d, want 1", got)
	}
}
