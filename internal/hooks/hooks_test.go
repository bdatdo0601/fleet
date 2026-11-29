package hooks

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/node"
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
}
