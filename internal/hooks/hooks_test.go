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

	"github.com/bdatdo0601/fleet/internal/node"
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

	env := <-gotCh
	if env.RawID != "sess-9999" || env.State != "working" || env.ClaudeSocket != "/tmp/claude-msg.sock" || env.ClaudeToken != "secret-tok" {
		t.Fatalf("unexpected forwarded HookEnvelope: %+v", env)
	}
	if !strings.Contains(stdout.String(), "fleet agents handoff --session") || !strings.Contains(stdout.String(), "fleet_handoff") {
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
