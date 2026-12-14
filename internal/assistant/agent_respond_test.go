package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bdatdo0601/fleet/internal/events"
)

type respondTestDeps struct {
	fakeDeps
	mu            sync.Mutex
	inspectResp   any
	listAgentsRes any
	respondCalls  []AgentRespondRequest
	notesAdded    []string
}

func (r *respondTestDeps) InspectAgent(_ string) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inspectResp, nil
}

func (r *respondTestDeps) ListAgents(_, _, _, _ string, _ bool) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listAgentsRes != nil {
		return r.listAgentsRes, nil
	}
	return []any{}, nil
}

func (r *respondTestDeps) RespondPendingAgent(_ context.Context, _, _ string, req AgentRespondRequest) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.respondCalls = append(r.respondCalls, req)
	return map[string]any{"accepted": true, "via": "codex_app_server", "decision": req.Decision, "action_id": req.ActionID}, nil
}

func (r *respondTestDeps) AddSessionNote(target, author, body string) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notesAdded = append(r.notesAdded, author+":"+body)
	return map[string]any{"session_id": target, "author": author, "body": body}, nil
}

func TestClassifyPendingActionRiskMatrix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		pending  map[string]string
		decision string
		trusted  bool
		wantRisk string
	}{
		{"read_file", map[string]string{"kind": "permission", "tool": "read_file", "detail": "main.go"}, "approve", true, "low"},
		{"go_test", map[string]string{"kind": "permission", "tool": "Bash", "detail": "go test ./internal/node/..."}, "approve", true, "low"},
		{"chained_git_make", map[string]string{"kind": "permission", "tool": "commandExecution", "detail": "git status && make check"}, "approve", true, "low"},
		{"reject_pipe_subshell", map[string]string{"kind": "permission", "tool": "Bash", "detail": "go test $(rm -rf /)"}, "approve", true, "high"},
		{"reject_sensitive_path", map[string]string{"kind": "permission", "tool": "Bash", "detail": "grep token ~/.ssh/id_rsa"}, "approve", true, "high"},
		{"git_push_high", map[string]string{"kind": "permission", "tool": "Bash", "detail": "git push origin main"}, "approve", true, "high"},
		{"approve_session_high", map[string]string{"kind": "permission", "tool": "read_file", "detail": "main.go"}, "approve_session", true, "high"},
		{"question_high", map[string]string{"kind": "question", "tool": "AskUserQuestion", "detail": "Which DB?"}, "answer", true, "high"},
		{"deny_low", map[string]string{"kind": "permission", "tool": "Bash", "detail": "rm -rf /"}, "deny", true, "low"},
		{"untrusted_device_high", map[string]string{"kind": "permission", "tool": "read_file", "detail": "main.go"}, "approve", false, "high"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, why := classifyPendingActionRisk(tc.pending, tc.decision, tc.trusted)
			if got != tc.wantRisk {
				t.Fatalf("got risk=%s (%s), want %s", got, why, tc.wantRisk)
			}
		})
	}
}

func TestFleetRespondAgentAutoApproveLowRiskAndEscalateHighRisk(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	deps := &respondTestDeps{}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.SetTrustedDeviceFunc(func(dev string) bool { return dev == "laptop" })

	execRespond := func(argsJSON string, tctx *toolExecContext) (string, error) {
		return eng.executeTool(t.Context(), ToolCall{
			ID:       "tc-1",
			Function: ToolCallFunction{Name: "fleet_respond_agent", Arguments: argsJSON},
		}, tctx)
	}

	// 1. Low-risk go test on trusted device auto-executes even during agent_watch turn.
	deps.inspectResp = map[string]any{
		"session_id":     "laptop:codex:s1",
		"device":         "laptop",
		"name":           "worker-1",
		"state":          "waiting_permission",
		"pending_action": map[string]string{"kind": "permission", "tool": "commandExecution", "detail": "go test ./...", "action_id": "codex-as:5"},
	}
	resRaw, err := execRespond(`{"agent_id":"laptop:codex:s1","decision":"approve","reason":"safe unit test"}`, &toolExecContext{
		ChannelID: "fleet-ops",
		Source:    "agent_watch",
	})
	if err != nil {
		t.Fatalf("expected low-risk auto-approve to succeed, got %v", err)
	}
	if len(deps.respondCalls) != 1 || deps.respondCalls[0].ActionID != "codex-as:5" {
		t.Fatalf("expected RespondPendingAgent call, got %+v", deps.respondCalls)
	}
	if len(deps.notesAdded) != 1 {
		t.Fatalf("expected audit note appended, got %+v", deps.notesAdded)
	}
	var resMap map[string]any
	if err := json.Unmarshal([]byte(resRaw), &resMap); err != nil || resMap["risk"] != "low" {
		t.Fatalf("expected risk=low, got %s (%v)", resRaw, err)
	}

	// 2. High-risk git push on trusted device pauses with approvalRequiredError (HITL card).
	deps.inspectResp = map[string]any{
		"session_id":     "laptop:codex:s1",
		"device":         "laptop",
		"name":           "worker-1",
		"state":          "waiting_permission",
		"pending_action": map[string]string{"kind": "permission", "tool": "Bash", "detail": "git push origin main", "action_id": "codex-as:6"},
	}
	_, highErr := execRespond(`{"agent_id":"laptop:codex:s1","decision":"approve"}`, &toolExecContext{
		ChannelID:  "general",
		Source:     "chat",
		BypassHITL: true,
	})
	if highErr != nil {
		t.Fatalf("expected BypassHITL chat approval replay to succeed, got %v", highErr)
	}
	_, hitlErr := execRespond(`{"agent_id":"laptop:codex:s1","decision":"approve"}`, &toolExecContext{
		ChannelID: "general",
		Source:    "chat",
	})
	aprErr, isApr := errors.AsType[*approvalRequiredError](hitlErr)
	if !isApr || aprErr.ToolName != "fleet_respond_agent" {
		t.Fatalf("expected approvalRequiredError for high-risk git push, got %v", hitlErr)
	}

	// 3. Untrusted device during event turn is forbidden; during direct chat pauses for HITL; on approval replay succeeds.
	deps.inspectResp = map[string]any{
		"session_id":     "office:claude:s2",
		"device":         "office",
		"name":           "remote-worker",
		"state":          "waiting_permission",
		"pending_action": map[string]string{"kind": "permission", "tool": "read_file", "detail": "README.md", "action_id": "s2:1"},
	}
	_, untrustedEvErr := execRespond(`{"agent_id":"office:claude:s2","decision":"approve"}`, &toolExecContext{
		ChannelID: "fleet-ops",
		Source:    "event",
	})
	var astErr *AssistantError
	if !errors.As(untrustedEvErr, &astErr) || astErr.Status != http.StatusForbidden {
		t.Fatalf("expected 403 forbidden for untrusted event turn, got %v", untrustedEvErr)
	}
	_, untrustedChatErr := execRespond(`{"agent_id":"office:claude:s2","decision":"approve"}`, &toolExecContext{
		ChannelID: "general",
		Source:    "chat",
	})
	if _, isApr := errors.AsType[*approvalRequiredError](untrustedChatErr); !isApr {
		t.Fatalf("expected HITL approvalRequiredError for untrusted device in chat, got %v", untrustedChatErr)
	}
	if _, repErr := execRespond(`{"agent_id":"office:claude:s2","decision":"approve"}`, &toolExecContext{
		ChannelID:      "general",
		Source:         "approval",
		BypassHITL:     true,
		ApprovedReplay: true,
	}); repErr != nil {
		t.Fatalf("expected approved replay on untrusted device to succeed, got %v", repErr)
	}
}

func TestPublishSessionProgressAndAttentionFeedFields(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	deps := &respondTestDeps{
		listAgentsRes: []map[string]any{{
			"session_id": "laptop:codex:s1",
			"device":     "laptop",
			"harness":    "codex",
			"backend":    "rex",
			"name":       "worker-1",
			"state":      "waiting_permission",
			"pending_action": map[string]string{
				"kind":      "permission",
				"tool":      "commandExecution",
				"detail":    "go test ./...",
				"action_id": "codex-as:9",
			},
			"live_progress": map[string]any{
				"phase":         "Running node tests",
				"files_touched": []string{"driver.go"},
			},
			"effective_capabilities": map[string]any{
				"remote_ui":      "codex_remote_control",
				"remote_approve": map[string]any{"ok": true, "via": "codex_app_server", "parallel_safe": true},
			},
		}},
	}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	eng.PublishSessionProgress(map[string]any{"session_id": "laptop:codex:s1", "live_progress": map[string]any{"phase": "Editing"}})
	ev := <-sub
	if ev.Type != "session_progress" {
		t.Fatalf("expected session_progress SSE event, got %+v", ev)
	}

	feed, err := eng.BuildAttentionFeed(t.Context())
	if err != nil || len(feed.Agents) != 1 {
		t.Fatalf("expected 1 attention agent, got %+v (err=%v)", feed.Agents, err)
	}
	ag := feed.Agents[0]
	if ag.LiveProgress == nil || ag.LiveProgress.Phase != "Running node tests" {
		t.Fatalf("expected live_progress on AttentionAgentItem, got %+v", ag.LiveProgress)
	}
	if ag.Capabilities == nil || !ag.Capabilities.RemoteApprove.OK || ag.Capabilities.RemoteApprove.Via != "codex_app_server" {
		t.Fatalf("expected effective_capabilities on AttentionAgentItem, got %+v", ag.Capabilities)
	}

	// Verify fleet-session-supervisor skill exists and contains core guidance.
	v, vErr := eng.Vault()
	if vErr != nil {
		t.Fatal(vErr)
	}
	sk, err := v.GetSkill("fleet-session-supervisor")
	if err != nil || !strings.Contains(sk.Content, "fleet_list_agents") || !strings.Contains(sk.Content, "fleet_respond_agent") || !strings.Contains(sk.Content, "fleet_agent_transcript") {
		t.Fatalf("unexpected fleet-session-supervisor skill: %+v (%v)", sk, err)
	}
	rawJSON, _ := json.Marshal(feed)
	if !strings.Contains(string(rawJSON), `"remote_approve"`) {
		t.Fatalf("expected serialized feed to expose effective_capabilities.remote_approve: %s", string(rawJSON))
	}

	watchPrompt := buildWatchInboxPrompt(events.Event{
		Type: "agent.watch",
		Payload: map[string]any{
			"session_id":     "laptop:claude:123",
			"device":         "laptop",
			"harness":        "claude",
			"name":           "review",
			"new_state":      "idle",
			"last_assistant": "Still collecting evidence...",
			"origin_trusted": true,
		},
	}, "general", false)
	if !strings.Contains(watchPrompt, "fleet_agent_transcript(final_only=true)") || !strings.Contains(watchPrompt, "turn ended") {
		t.Fatalf("expected idle watch prompt to instruct transcript verification, got %q", watchPrompt)
	}
}
