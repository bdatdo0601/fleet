package node

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func TestCodexAppServerFailureEvents(t *testing.T) {
	for _, tc := range []struct {
		name, method, fields, status, reason string
	}{
		{"failed turn", "turn/completed", `"turn":{"status":"failed","error":{"message":"model unavailable"}}`, "failed", "model unavailable"},
		{"error turn", "turn/completed", `"turn":{"status":"error","error":"request rejected"}`, "error", "request rejected"},
		{"interrupted turn", "turn/completed", `"turn":{"status":"interrupted","error":null}`, "interrupted", ""},
		{"missing status", "turn/completed", `"turn":{"error":{"message":"transport closed"}}`, "missing", "transport closed"},
		{"success", "turn/completed", `"turn":{"status":"completed","error":null}`, "", ""},
		{"system error", "thread/status/changed", `"status":{"type":"systemError","error":{"message":"server crashed"}}`, "systemError", "server crashed"},
		{"system error without reason", "thread/status/changed", `"status":{"type":"systemError"}`, "systemError", ""},
		{"error string", "thread/status/changed", `"status":"error","error":{"message":"offline"}`, "error", "offline"},
		{"failed thread", "thread/status/changed", `"status":{"type":"failed","reason":"session lost"}`, "failed", "session lost"},
		{"other error", "thread/status/changed", `"status":{"type":"connectionError"},"message":"socket closed"`, "connectionError", "socket closed"},
		{"idle", "thread/status/changed", `"status":{"type":"idle"}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newOutboxTestDaemon(t)
			d.sessions["thread"] = &trackedSession{harness: "codex", rawID: "thread", state: "working"}
			d.openOutbox()
			c := d.codexAS
			c.activeTurns["thread"] = "turn"
			c.handleNotification(t.Context(), codexRPCMsg{
				Method: tc.method,
				Params: json.RawMessage(`{"threadId":"thread",` + tc.fields + `}`),
			})
			if c.activeTurnID("thread") != "" {
				t.Fatal("ended turn is still active")
			}
			var failures int
			for _, frame := range d.out {
				ev := frame.Event
				if ev == nil || ev.EventKind != agents.EventToolError {
					continue
				}
				failures++
				if ev.Session.RawID != "thread" || ev.Payload["status"] != tc.status || ev.Payload["message"] != tc.reason ||
					!strings.Contains(ev.Summary, tc.status) || !strings.Contains(ev.Summary, tc.reason) {
					t.Fatalf("unexpected error event: %+v", ev)
				}
				if lp := ev.Session.LiveProgress; lp == nil || lp.LastError != ev.Summary {
					t.Fatalf("missing live error: %+v", lp)
				}
			}
			want := 0
			if tc.status != "" {
				want = 1
			}
			if failures != want {
				t.Fatalf("got %d errors, want %d", failures, want)
			}
		})
	}
}
