package hooks

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
	_ "modernc.org/sqlite"
)

func TestRunHookForwardsToLocalNodeUDSAndOutputsValidJSON(t *testing.T) {
	sockPath := filepath.Join(os.TempDir(), "fh-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv("FLEET_NODE_SOCK", sockPath)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "/tmp/claude-msg.sock")
	t.Setenv("CLAUDE_CODE_MESSAGING_TOKEN", "secret-tok")

	gotCh := make(chan node.HookEnvelope, 1)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		var env node.HookEnvelope
		if json.NewDecoder(r.Body).Decode(&env) == nil {
			gotCh <- env
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	var stdout bytes.Buffer
	rc, err := RunHook("claude", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"sess-9999","cwd":"/tmp"}`), &stdout, "")
	if err != nil || rc != 0 {
		t.Fatalf("RunHook: rc=%d err=%v", rc, err)
	}
	var out map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("invalid hook JSON output: %v (%s)", err, stdout.String())
	}

	env := recvHookEnvelope(t, gotCh)
	if env.RawID != "sess-9999" || env.State != "working" || env.ClaudeSocket != "/tmp/claude-msg.sock" || env.ClaudeToken != "secret-tok" {
		t.Fatalf("unexpected forwarded HookEnvelope: %+v", env)
	}
	hookOut, _ := out["hookSpecificOutput"].(map[string]any)
	addCtx, _ := hookOut["additionalContext"].(string)
	if !strings.Contains(addCtx, "fleet agents handoff --session") || !strings.Contains(addCtx, `fleet_message(action="handoff")`) {
		t.Fatalf("expected SessionStart output to mention handoff CLI and MCP tool, got %s", stdout.String())
	}
}

func TestRunHookSuppressesClaudeAndAgySubagents(t *testing.T) {
	sockPath := filepath.Join(os.TempDir(), "fh-sub-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv("FLEET_NODE_SOCK", sockPath)

	agyDir := t.TempDir()
	t.Setenv("FLEET_AGY_APP_DATA_DIR", agyDir)
	db, err := sql.Open("sqlite", filepath.Join(agyDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL DEFAULT '',
			workspace_uris TEXT NOT NULL DEFAULT '[]',
			last_modified_time TEXT NOT NULL DEFAULT '',
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			nesting_depth INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE conversation_parents (
			conversation_id TEXT PRIMARY KEY,
			parent_id TEXT NOT NULL
		);
		INSERT INTO conversation_parents(conversation_id, parent_id) VALUES ('agy-sub-db', 'agy-parent');
	`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	forwarded := 0
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, _ *http.Request) {
		forwarded++
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	// 1. Claude subagent via agent_id.
	var claudeOut bytes.Buffer
	rc, err := RunHook("claude", strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"cl-sub","agent_id":"sub-1","cwd":"/tmp"}`), &claudeOut, "")
	if err != nil || rc != 0 || strings.TrimSpace(claudeOut.String()) != "{}" {
		t.Fatalf("claude subagent RunHook unexpected: rc=%d err=%v out=%q", rc, err, claudeOut.String())
	}

	// 2. Antigravity subagent via conversation_parents table still outputs allow without forwarding.
	var agyOut bytes.Buffer
	rc, err = RunHook("antigravity", strings.NewReader(`{"hookEventName":"PreToolUse","conversationId":"agy-sub-db","workspacePaths":["/tmp"]}`), &agyOut, "")
	if err != nil || rc != 0 || !strings.Contains(agyOut.String(), `"decision":"allow"`) {
		t.Fatalf("agy subagent RunHook unexpected: rc=%d err=%v out=%q", rc, err, agyOut.String())
	}

	// 3. Antigravity subagent via parentConversationId payload field.
	var agyPayloadOut bytes.Buffer
	rc, err = RunHook("antigravity", strings.NewReader(`{"hookEventName":"Stop","conversationId":"agy-sub-hook","parentConversationId":"agy-parent"}`), &agyPayloadOut, "")
	if err != nil || rc != 0 || !strings.Contains(agyPayloadOut.String(), `"decision":"allow"`) {
		t.Fatalf("agy payload subagent RunHook unexpected: rc=%d err=%v out=%q", rc, err, agyPayloadOut.String())
	}

	if forwarded != 0 {
		t.Fatalf("expected 0 forwarded hooks for subagents, got %d", forwarded)
	}
}

func TestRunHookSuppressesNestedChildInLiveRexSession(t *testing.T) {
	sockPath := filepath.Join(os.TempDir(), "fh-nested-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv("FLEET_NODE_SOCK", sockPath)

	stateFile := filepath.Join(t.TempDir(), "rex.state.json")
	t.Setenv("FLEET_SESSION_TARGET", "rex")
	t.Setenv("FLEET_SESSION_NAME", "root-task")
	t.Setenv("FLEET_SESSION_STATE_FILE", stateFile)

	// Start an actual short-lived sleep process as the live root PID.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	rootPID := cmd.Process.Pid

	forwarded := 0
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, _ *http.Request) {
		forwarded++
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	// 1. Root session records state file with rootPID.
	t.Setenv("CLAUDE_PID", fmt.Sprintf("%d", rootPID))
	var rootOut bytes.Buffer
	rc, err := RunHook("claude", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"root-uuid","cwd":"/tmp/repo"}`), &rootOut, "")
	if err != nil || rc != 0 {
		t.Fatalf("root RunHook failed: rc=%d err=%v", rc, err)
	}
	if forwarded != 1 {
		t.Fatalf("expected root hook forwarded once, got %d", forwarded)
	}

	// 2. Child CLI spawned inside the root session inherits FLEET_SESSION_* with a different PID & session_id -> suppressed!
	t.Setenv("CLAUDE_PID", fmt.Sprintf("%d", rootPID+9999))
	var childOut bytes.Buffer
	rc, err = RunHook("claude", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"child-uuid","cwd":"/tmp/repo"}`), &childOut, "")
	if err != nil || rc != 0 || strings.TrimSpace(childOut.String()) != "{}" {
		t.Fatalf("expected nested child hook suppressed with {}, got rc=%d err=%v out=%q", rc, err, childOut.String())
	}
	if forwarded != 1 {
		t.Fatalf("expected nested child hook NOT forwarded, got forwarded=%d", forwarded)
	}
	rawState, err := os.ReadFile(stateFile)
	if err != nil || !strings.Contains(string(rawState), "root-uuid") {
		t.Fatalf("expected state file to preserve root-uuid, got %q err=%v", string(rawState), err)
	}

	// 3. Once rootPID exits, a restarted/resumed session can register cleanly.
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	var nextOut bytes.Buffer
	rc, err = RunHook("claude", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"next-uuid","cwd":"/tmp/repo"}`), &nextOut, "")
	if err != nil || rc != 0 {
		t.Fatalf("post-exit RunHook failed: rc=%d err=%v", rc, err)
	}
	if forwarded != 2 {
		t.Fatalf("expected post-exit session forwarded, got forwarded=%d", forwarded)
	}
}

func TestRunHookAntigravityFullyIdleAndSubagentLifecycle(t *testing.T) {
	sockPath := filepath.Join(os.TempDir(), "fh-wp-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv("FLEET_NODE_SOCK", sockPath)

	gotCh := make(chan node.HookEnvelope, 8)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		var env node.HookEnvelope
		if json.NewDecoder(r.Body).Decode(&env) == nil {
			gotCh <- env
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	// 1. Antigravity Stop with fullyIdle: false -> waiting_process.
	var out bytes.Buffer
	rc, err := RunHook("antigravity", strings.NewReader(`{"hookEventName":"Stop","conversationId":"agy-bg-1","terminationReason":"NO_TOOL_CALL","fullyIdle":false,"workspacePaths":["/tmp"]}`), &out, "")
	if err != nil || rc != 0 || !strings.Contains(out.String(), `"decision":"allow"`) {
		t.Fatalf("agy Stop fullyIdle=false failed: rc=%d err=%v out=%q", rc, err, out.String())
	}
	env := recvHookEnvelope(t, gotCh)
	if env.State != "waiting_process" || env.FullyIdle == nil || *env.FullyIdle || env.PendingAction["kind"] != "process" {
		t.Fatalf("expected waiting_process HookEnvelope, got %+v", env)
	}

	// 2. Antigravity Stop with fullyIdle: true -> idle.
	out.Reset()
	rc, err = RunHook("antigravity", strings.NewReader(`{"hookEventName":"Stop","conversationId":"agy-bg-1","terminationReason":"NO_TOOL_CALL","fullyIdle":true,"workspacePaths":["/tmp"]}`), &out, "")
	if err != nil || rc != 0 {
		t.Fatalf("agy Stop fullyIdle=true failed: rc=%d err=%v", rc, err)
	}
	env = recvHookEnvelope(t, gotCh)
	if env.State != "idle" || env.FullyIdle == nil || !*env.FullyIdle {
		t.Fatalf("expected idle HookEnvelope, got %+v", env)
	}

	// 3. Claude SubagentStart & SubagentStop are forwarded (NOT suppressed despite agent_id) when running in Rex.
	t.Setenv("REX_SESSION", "rex-subagent-test")
	for _, evName := range []string{"SubagentStart", "SubagentStop"} {
		out.Reset()
		payload := fmt.Sprintf(`{"hook_event_name":%q,"session_id":"cl-parent-1","agent_id":"ag-42","agent_type":"code-review","cwd":"/tmp"}`, evName)
		rc, err = RunHook("claude", strings.NewReader(payload), &out, "")
		if err != nil || rc != 0 || strings.TrimSpace(out.String()) != "{}" {
			t.Fatalf("claude %s failed: rc=%d err=%v out=%q", evName, rc, err, out.String())
		}
		env = recvHookEnvelope(t, gotCh)
		if env.Event != evName || env.RawID != "cl-parent-1" || env.SubagentID != "ag-42" || env.SubagentType != "code-review" {
			t.Fatalf("unexpected %s HookEnvelope: %+v", evName, env)
		}
	}

	// 4. Codex SubagentStart is forwarded too, while PreToolUse with agent_id stays suppressed.
	out.Reset()
	rc, err = RunHook("codex", strings.NewReader(`{"hook_event_name":"SubagentStart","session_id":"cx-parent-1","agent_id":"cx-sub-1","agent_type":"explore","cwd":"/tmp"}`), &out, "")
	if err != nil || rc != 0 {
		t.Fatalf("codex SubagentStart failed: rc=%d err=%v", rc, err)
	}
	env = recvHookEnvelope(t, gotCh)
	if env.Harness != "codex" || env.Event != "SubagentStart" || env.SubagentID != "cx-sub-1" {
		t.Fatalf("unexpected codex SubagentStart envelope: %+v", env)
	}

	out.Reset()
	rc, err = RunHook("claude", strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"cl-parent-1","agent_id":"ag-42","cwd":"/tmp"}`), &out, "")
	if err != nil || rc != 0 {
		t.Fatalf("claude subagent PreToolUse failed: rc=%d err=%v", rc, err)
	}
	select {
	case extra := <-gotCh:
		t.Fatalf("expected subagent PreToolUse suppressed, got %+v", extra)
	default:
	}
}

func TestRunHookClaudeLastAssistantStopFailureAndIdlePrompt(t *testing.T) {
	sockPath := filepath.Join(os.TempDir(), "fh-cl-stop-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv("FLEET_NODE_SOCK", sockPath)
	t.Setenv("REX_SESSION", "rex-cl-stop-test")

	gotCh := make(chan node.HookEnvelope, 8)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		var env node.HookEnvelope
		if json.NewDecoder(r.Body).Decode(&env) == nil {
			gotCh <- env
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	// 1. Stop with snake_case last_assistant_message.
	var out bytes.Buffer
	rc, err := RunHook("claude", strings.NewReader(`{"hook_event_name":"Stop","session_id":"cl-stop-1","cwd":"/tmp","last_assistant_message":"Final summary complete."}`), &out, "")
	if err != nil || rc != 0 {
		t.Fatalf("claude Stop failed: rc=%d err=%v", rc, err)
	}
	env := recvHookEnvelope(t, gotCh)
	if env.State != "idle" || env.StopReason != "end_turn" || env.LastAssistantMessage != "Final summary complete." {
		t.Fatalf("unexpected Stop envelope: %+v", env)
	}

	// 2. Stop with kebab-case last-assistant-message and explicit stop_reason.
	out.Reset()
	rc, err = RunHook("claude", strings.NewReader(`{"hook_event_name":"Stop","session_id":"cl-stop-2","cwd":"/tmp","stop_reason":"max_tokens","last-assistant-message":"Partial summary."}`), &out, "")
	if err != nil || rc != 0 {
		t.Fatalf("claude Stop kebab failed: rc=%d err=%v", rc, err)
	}
	env = recvHookEnvelope(t, gotCh)
	if env.State != "idle" || env.StopReason != "max_tokens" || env.LastAssistantMessage != "Partial summary." {
		t.Fatalf("unexpected kebab Stop envelope: %+v", env)
	}

	// 3. StopFailure transitions to idle with stop_reason="error" and error detail.
	out.Reset()
	rc, err = RunHook("claude", strings.NewReader(`{"hook_event_name":"StopFailure","session_id":"cl-fail-1","cwd":"/tmp","error":"rate_limit_exceeded"}`), &out, "")
	if err != nil || rc != 0 {
		t.Fatalf("claude StopFailure failed: rc=%d err=%v", rc, err)
	}
	env = recvHookEnvelope(t, gotCh)
	if env.State != "idle" || env.StopReason != "error" || !strings.Contains(env.LastAssistantMessage, "rate_limit_exceeded") {
		t.Fatalf("unexpected StopFailure envelope: %+v", env)
	}

	// 4. Notification:idle_prompt forwards state="idle".
	out.Reset()
	rc, err = RunHook("claude", strings.NewReader(`{"hook_event_name":"Notification","notification_type":"idle_prompt","session_id":"cl-idle-1","cwd":"/tmp"}`), &out, "")
	if err != nil || rc != 0 {
		t.Fatalf("claude idle_prompt failed: rc=%d err=%v", rc, err)
	}
	env = recvHookEnvelope(t, gotCh)
	if env.State != "idle" || env.Event != "Notification" {
		t.Fatalf("unexpected idle_prompt envelope: %+v", env)
	}
}

func TestRunHookAntigravityForwardsLSEnvOnlyForAntigravity(t *testing.T) {
	sockPath := filepath.Join(os.TempDir(), "fh-agy-env-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv("FLEET_NODE_SOCK", sockPath)
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "localhost:54321")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "agy-csrf-secret")
	t.Setenv("REX_SESSION", "rex-agy-env-test")

	gotCh := make(chan node.HookEnvelope, 4)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		var env node.HookEnvelope
		if json.NewDecoder(r.Body).Decode(&env) == nil {
			gotCh <- env
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	var out bytes.Buffer
	rc, err := RunHook("antigravity", strings.NewReader(`{"hookEventName":"PreInvocation","conversationId":"agy-env-1","workspacePaths":["/tmp"]}`), &out, "")
	if err != nil || rc != 0 {
		t.Fatalf("antigravity PreInvocation failed: rc=%d err=%v", rc, err)
	}
	env := recvHookEnvelope(t, gotCh)
	if env.AgyLSAddress != "localhost:54321" || env.AgyCSRFToken != "agy-csrf-secret" {
		t.Fatalf("expected antigravity LS env forwarded, got addr=%q csrf=%q", env.AgyLSAddress, env.AgyCSRFToken)
	}

	out.Reset()
	rc, err = RunHook("claude", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"cl-in-agy-term","cwd":"/tmp"}`), &out, "")
	if err != nil || rc != 0 {
		t.Fatalf("claude SessionStart failed: rc=%d err=%v", rc, err)
	}
	env = recvHookEnvelope(t, gotCh)
	if env.AgyLSAddress != "" || env.AgyCSRFToken != "" {
		t.Fatalf("expected non-antigravity hook to omit Agy LS env, got addr=%q csrf=%q", env.AgyLSAddress, env.AgyCSRFToken)
	}
}

func TestRunHookRendersPeerRosterAndInbox(t *testing.T) {
	sockPath := filepath.Join(os.TempDir(), "fh-peer-inbox-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv("FLEET_NODE_SOCK", sockPath)
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	t.Setenv("REX_SESSION", "rex-peer-inbox-test")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		var env node.HookEnvelope
		_ = json.NewDecoder(r.Body).Decode(&env)
		resp := map[string]any{
			"ok":         true,
			"session_id": "laptop:" + env.Harness + ":" + env.RawID,
		}
		if env.Event == "SessionStart" {
			resp["peer_roster"] = []map[string]any{{
				"session_id":    "studio:codex:peer-1",
				"device":        "studio",
				"harness":       "codex",
				"name":          "api-worker",
				"state":         "idle",
				"repo":          "fleet",
				"branch":        "main",
				"can_follow_up": true,
			}}
		}
		if env.Event == "UserPromptSubmit" || env.Event == "PreInvocation" {
			resp["inbox"] = []map[string]any{{
				"id":        "msg-1",
				"from":      "studio/api-worker",
				"body":      "Schema migration merged cleanly.",
				"timestamp": "2026-12-08T12:00:00Z",
			}}
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	var ssOut bytes.Buffer
	rc, err := RunHook("claude", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"cl-self","cwd":"/tmp"}`), &ssOut, "")
	if err != nil || rc != 0 {
		t.Fatalf("claude SessionStart failed: rc=%d err=%v", rc, err)
	}
	if !strings.Contains(ssOut.String(), "[Active Fleet Peers]") || !strings.Contains(ssOut.String(), "studio:codex:peer-1") || !strings.Contains(ssOut.String(), "api-worker") {
		t.Fatalf("expected [Active Fleet Peers] with studio:codex:peer-1 / api-worker, got %s", ssOut.String())
	}

	var upOut bytes.Buffer
	rc, err = RunHook("claude", strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"cl-self","cwd":"/tmp"}`), &upOut, "")
	if err != nil || rc != 0 {
		t.Fatalf("claude UserPromptSubmit failed: rc=%d err=%v", rc, err)
	}
	if !strings.Contains(upOut.String(), "[Fleet Peer Updates]") || !strings.Contains(upOut.String(), "Schema migration merged cleanly.") {
		t.Fatalf("expected [Fleet Peer Updates] in UserPromptSubmit output, got %s", upOut.String())
	}

	var agyOut bytes.Buffer
	rc, err = RunHook("antigravity", strings.NewReader(`{"hookEventName":"PreInvocation","conversationId":"agy-self","workspacePaths":["/tmp"]}`), &agyOut, "")
	if err != nil || rc != 0 {
		t.Fatalf("antigravity PreInvocation failed: rc=%d err=%v", rc, err)
	}
	if !strings.Contains(agyOut.String(), "[Fleet Peer Updates]") || !strings.Contains(agyOut.String(), "studio/api-worker") {
		t.Fatalf("expected [Fleet Peer Updates] in antigravity PreInvocation output, got %s", agyOut.String())
	}
}

func writeTestAgySummaryDB(t *testing.T, dbPath, convID, title string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries(conversation_id, title) VALUES (?, ?)`, convID, title); err != nil {
		t.Fatal(err)
	}
}

func TestReadAntigravityTitleBoundsAncestorWalk(t *testing.T) {
	root := t.TempDir()
	homeDir := filepath.Join(root, "home")
	repoDir := filepath.Join(homeDir, "work", "myrepo")
	transcriptFile := filepath.Join(repoDir, "sub", "deep", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcriptFile), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)

	// 1. DB above $HOME must never be read.
	writeTestAgySummaryDB(t, filepath.Join(root, "conversation_summaries.db"), "conv-1", "Leaked Above Home")
	if title, _ := ReadSessionTitle("antigravity", "conv-1", transcriptFile, "", filepath.Join(homeDir, ".gemini")); title != "" {
		t.Fatalf("expected walk to stop at $HOME, got title=%q", title)
	}

	// 2. .git repo root stops ancestor walk so DB above repo root (inside $HOME) is not read.
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestAgySummaryDB(t, filepath.Join(homeDir, "work", "conversation_summaries.db"), "conv-1", "Leaked Above Repo")
	if title, _ := ReadSessionTitle("antigravity", "conv-1", transcriptFile, "", filepath.Join(homeDir, ".gemini")); title != "" {
		t.Fatalf("expected walk to stop at repo root, got title=%q", title)
	}

	// 3. DB inside repo root (or under geminiHome) IS found.
	writeTestAgySummaryDB(t, filepath.Join(repoDir, "conversation_summaries.db"), "conv-1", "Valid Repo Title")
	if title, _ := ReadSessionTitle("antigravity", "conv-1", transcriptFile, "", filepath.Join(homeDir, ".gemini")); title != "Valid Repo Title" {
		t.Fatalf("expected Valid Repo Title, got %q", title)
	}

	// 4. Restricted walk root /tmp is never searched even without .git or $HOME.
	if isRestrictedWalkRoot("/") != true || isRestrictedWalkRoot("/tmp") != true {
		t.Fatal("expected / and /tmp to be restricted walk roots")
	}
}

func TestRunHookCodexAppServerDaemonCorrelationAndUnmanagedPIDScrub(t *testing.T) {
	sockPath := filepath.Join(os.TempDir(), "fh-cdx-daemon.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv("FLEET_NODE_SOCK", sockPath)

	stateRoot := t.TempDir()
	codexHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateRoot)
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "")
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("FLEET_SESSION_TARGET", "")
	t.Setenv("FLEET_SESSION_NAME", "")
	t.Setenv("FLEET_SESSION_STATE_FILE", "")
	t.Setenv("REX_SESSION", "")
	t.Setenv("REX_BLOCK", "")
	t.Setenv("TMUX_PANE", "")

	daemonDir := filepath.Join(codexHome, "app-server-daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(daemonDir, "daemon.pid"), fmt.Appendf(nil, `{"pid":%d}`, os.Getppid()), 0o600); err != nil {
		t.Fatal(err)
	}

	gotCh := make(chan node.HookEnvelope, 4)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		var env node.HookEnvelope
		if json.NewDecoder(r.Body).Decode(&env) == nil {
			gotCh <- env
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	// 1. Unmanaged app-server thread (no binding in cwd) scrubs app-server-daemon PID to nil and reports app backend.
	var unmanagedOut bytes.Buffer
	rc, err := RunHook("codex", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"unmanaged-1","cwd":"/tmp/unmanaged"}`), &unmanagedOut, "")
	if err != nil || rc != 0 {
		t.Fatalf("unmanaged codex RunHook failed: rc=%d err=%v", rc, err)
	}
	unmanagedEnv := recvHookEnvelope(t, gotCh)
	if unmanagedEnv.PID != nil || unmanagedEnv.Backend != agents.BackendApp {
		t.Fatalf("expected unmanaged app-server hook to scrub PID and report app backend, got %+v", unmanagedEnv)
	}

	// 2. Managed binding in cwd resolves Name, RexSession, RexBlock, Backend, and TUI PID.
	repo := t.TempDir()
	tuiCmd := exec.Command("sleep", "30")
	if err := tuiCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tuiCmd.Process.Kill(); _, _ = tuiCmd.Process.Wait() })

	bindingsDir := filepath.Join(paths.SessionStateDir("codex"), "bindings")
	if err := os.MkdirAll(bindingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bBytes, _ := json.Marshal(session.CodexManagedBinding{
		Name:       "codex-rex-1",
		Backend:    "rex",
		Directory:  repo,
		Policy:     "auto",
		RexSession: "rex-sess-9",
		RexBlock:   "rex-blk-9",
		PID:        tuiCmd.Process.Pid,
		CreatedAt:  100,
	})
	if err := os.WriteFile(filepath.Join(bindingsDir, "codex-rex-1.json"), bBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var managedOut bytes.Buffer
	payload := fmt.Sprintf(`{"hook_event_name":"SessionStart","session_id":"managed-th-1","cwd":%q}`, repo)
	rc, err = RunHook("codex", strings.NewReader(payload), &managedOut, "")
	if err != nil || rc != 0 {
		t.Fatalf("managed codex RunHook failed: rc=%d err=%v", rc, err)
	}
	managedEnv := recvHookEnvelope(t, gotCh)
	if managedEnv.Name != "codex-rex-1" || managedEnv.Backend != "rex" || managedEnv.RexSession != "rex-sess-9" || managedEnv.RexBlock != "rex-blk-9" {
		t.Fatalf("expected managed binding metadata on HookEnvelope, got %+v", managedEnv)
	}
	if managedEnv.PID == nil || *managedEnv.PID != tuiCmd.Process.Pid {
		t.Fatalf("expected TUI PID %d on HookEnvelope, got %+v", tuiCmd.Process.Pid, managedEnv.PID)
	}
}

func TestDetectClaudeAppBackend(t *testing.T) {
	t.Setenv("REX_SESSION", "")
	t.Setenv("REX_BLOCK", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("FLEET_SESSION_TARGET", "")
	t.Setenv("AGY_SESSION_TARGET", "")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "")
	t.Setenv("CLAUDE_CODE_REMOTE", "")
	t.Setenv("CLAUDE_CODE_REMOTE_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "")

	origLookup := lookupClaudeProcInfoFn
	t.Cleanup(func() { lookupClaudeProcInfoFn = origLookup })
	lookupClaudeProcInfoFn = func(int) (int, string) { return 1, "/bin/zsh" }

	if back, _, _ := detectHookBackend("claude"); back != "" {
		t.Fatalf("expected empty backend without rex or app env/ancestry, got %q", back)
	}

	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "claude-desktop")
	if back, _, _ := detectHookBackend("claude"); back != agents.BackendApp {
		t.Fatalf("expected BackendApp for CLAUDE_CODE_ENTRYPOINT=claude-desktop, got %q", back)
	}
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "")

	t.Setenv("CLAUDE_CODE_REMOTE", "1")
	if back, _, _ := detectHookBackend("claude"); back != agents.BackendApp {
		t.Fatalf("expected BackendApp for CLAUDE_CODE_REMOTE=1, got %q", back)
	}
	t.Setenv("CLAUDE_CODE_REMOTE", "")

	lookupClaudeProcInfoFn = func(pid int) (int, string) {
		switch pid {
		case 100:
			return 50, "/Applications/Claude.app/Contents/MacOS/Claude"
		default:
			return 100, "claude --output-format stream-json"
		}
	}
	t.Setenv("CLAUDE_PID", "200")
	if back, _, _ := detectHookBackend("claude"); back != agents.BackendApp {
		t.Fatalf("expected BackendApp for Claude.app ancestor, got %q", back)
	}

	lookupClaudeProcInfoFn = func(pid int) (int, string) {
		if pid == 200 {
			return 1, "claude remote-control --spawn=worktree"
		}
		return 0, ""
	}
	if back, _, _ := detectHookBackend("claude"); back != agents.BackendApp {
		t.Fatalf("expected BackendApp for claude remote-control ancestor, got %q", back)
	}
}
