package hooks

import (
	"os"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/node"
)

// sessionEnvVars mark a process as running inside a live Fleet, Rex, tmux, or agent session.
// Tests that run from such a session (for example `go test` launched by an agent) inherit them,
// which makes RunHook read and overwrite the caller's real session state file and treat test
// payloads as nested child sessions. Each test that needs one of these sets it with t.Setenv.
var sessionEnvVars = []string{
	"FLEET_SESSION_TARGET",
	"FLEET_SESSION_NAME",
	"FLEET_SESSION_POLICY",
	"FLEET_SESSION_STATE_FILE",
	"AGY_SESSION_TARGET",
	"AGY_SESSION_NAME",
	"AGY_SESSION_STATE_FILE",
	"TMUX",
	"TMUX_PANE",
	"REX_SESSION",
	"REX_BLOCK",
	"CLAUDE_PID",
	"CLAUDE_CODE_MESSAGING_SOCKET",
	"CLAUDE_CODE_MESSAGING_TOKEN",
	"ANTIGRAVITY_LS_ADDRESS",
	"ANTIGRAVITY_CSRF_TOKEN",
}

func TestMain(m *testing.M) {
	for _, k := range sessionEnvVars {
		_ = os.Unsetenv(k)
	}
	os.Exit(m.Run())
}

// recvHookEnvelope waits for one forwarded HookEnvelope and fails the test instead of blocking forever.
func recvHookEnvelope(t *testing.T, ch <-chan node.HookEnvelope) node.HookEnvelope {
	t.Helper()
	select {
	case env := <-ch:
		return env
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for forwarded HookEnvelope")
		return node.HookEnvelope{}
	}
}
