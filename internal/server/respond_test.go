package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestSessionRespondEndpointAndCrossDeviceForbidden(t *testing.T) {
	f, srv, tmp := setupTestServer(t)
	t.Setenv("FLEET_AGY_APP_DATA_DIR", filepath.Join(tmp, "agy-data"))

	var sentCmds [][]string
	sockPath := filepath.Join(tmp, "node-resp.sock")
	if len(sockPath) > 95 {
		dir, err := os.MkdirTemp("", "fnr-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		sockPath = filepath.Join(dir, "n.sock")
	}

	d, err := node.New(node.Opts{
		Device:              "lighthouse",
		APIURL:              srv.URL,
		SocketPath:          sockPath,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		RunCmdFn: func(_ context.Context, cmd []string) (int, string) {
			sentCmds = append(sentCmds, cmd)
			return 0, ""
		},
		RunCaptureCmdFn: func(_ context.Context, _ []string) (string, string, int) {
			return "Allow Bash(go test ./...)?\n❯ 1. Yes\n  2. No\n", "", 0
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = d.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for !f.Broker.IsOnline("lighthouse") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !f.Broker.IsOnline("lighthouse") {
		t.Fatal("lighthouse node did not come online")
	}

	d.ProcessHook(ctx, node.HookEnvelope{
		Harness:       "claude",
		Backend:       agents.BackendRex,
		Event:         "PermissionRequest",
		RawID:         "cl-resp-1",
		CWD:           t.TempDir(),
		State:         "waiting_permission",
		Name:          "resp-worker",
		RexSession:    "claude-resp-worker",
		RexBlock:      "blk-9",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash", "detail": "go test ./..."},
	})

	var sess agents.Session
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if s, sErr := f.Agents.GetSession("lighthouse/resp-worker"); sErr == nil && s.State == "waiting_permission" {
			sess = s
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sess.SessionID == "" {
		t.Fatal("session did not reach waiting_permission on hub")
	}

	// Non-admin caller on another device is rejected with 403.
	otherDev := &registry.Device{Name: "office", Grp: "managed"}
	if _, fErr := f.RespondPendingSession(ctx, otherDev, "office", sess.SessionID, core.RespondPendingRequest{
		ActionID: sess.PendingAction["action_id"],
		Decision: "approve",
	}); fErr == nil || !strings.Contains(fErr.Error(), "cannot respond to session") {
		t.Fatalf("expected forbidden for cross-device non-admin respond, got %v", fErr)
	}

	// Admin POST /v1/sessions/{id}/respond succeeds via rex_pty.
	var respOut core.RespondPendingResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/resp-worker/respond", core.RespondPendingRequest{
		ActionID: sess.PendingAction["action_id"],
		Decision: "approve",
	}, 5*time.Second, nil, &respOut); err != nil {
		t.Fatalf("POST /v1/sessions/resp-worker/respond failed: %v", err)
	}
	if !respOut.Accepted || respOut.Via != "rex_pty" || respOut.Decision != "approve" {
		t.Fatalf("unexpected respond result: %+v", respOut)
	}
	if len(sentCmds) < 2 {
		t.Fatalf("expected rex send + send-key commands, got %+v", sentCmds)
	}

	// Wait for optimistic working state on hub, then verify duplicate respond returns 409 action_already_resolved.
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if s, sErr := f.Agents.GetSession(sess.SessionID); sErr == nil && s.State == "working" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	dupErr := client.Call(srv.URL, http.MethodPost, "/v1/sessions/resp-worker/respond", core.RespondPendingRequest{
		ActionID: sess.PendingAction["action_id"],
		Decision: "approve",
	}, 5*time.Second, nil, &respOut)
	if dupErr == nil || !strings.Contains(dupErr.Error(), "action_already_resolved") {
		t.Fatalf("expected action_already_resolved on duplicate respond, got %v", dupErr)
	}
}
