package node

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func TestDaemonAgyArchiveReconcilerAndArtifacts(t *testing.T) {
	agyData := t.TempDir()
	t.Setenv("FLEET_AGY_APP_DATA_DIR", agyData)
	convID := "conv-archive-test"
	brainDir := filepath.Join(agyData, "brain", convID)
	if err := os.MkdirAll(brainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brainDir, "implementation_plan.md"), []byte("# Redesign Plan\nDetails here.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	archived := false
	var events []agents.NodeEventPush

	broker := agents.NewNodeBroker()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := ws.Upgrade(w, r)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			raw, err := conn.ReadText(r.Context())
			if err != nil {
				return
			}
			var f agents.NodeFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			switch f.Type {
			case "hello":
				broker.Register("mini", conn, *f.Hello)
			case "event":
				if f.Event != nil {
					mu.Lock()
					events = append(events, *f.Event)
					mu.Unlock()
				}
			case "rpc_resp":
				if f.RPCResp != nil {
					broker.HandleRPCResponse(*f.RPCResp)
				}
			}
		}
	}))
	defer srv.Close()

	sockPath := filepath.Join(os.TempDir(), "fn-test-"+t.Name()[:12]+".sock")
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	d, err := New(Opts{
		Device:            "mini",
		APIURL:            srv.URL,
		SocketPath:        sockPath,
		ReconcileInterval: 50 * time.Millisecond,
		AgentAPIBin:       "/bin/echo",
		ProbeProvidersFn:  agents.DefaultProviderProfiles,
		ListAgyAppFn: func() []session.AgyAppSessionInfo {
			mu.Lock()
			defer mu.Unlock()
			if archived {
				return nil
			}
			return []session.AgyAppSessionInfo{{Name: "agy-one", ConversationID: convID, Directory: t.TempDir()}}
		},
		CheckAgyStatusFn: func(id string) (bool, bool, string, error) {
			mu.Lock()
			defer mu.Unlock()
			return archived, false, "Redesign Chat", nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := t.Context()
	go func() { _ = d.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for !broker.IsOnline("mini") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !broker.IsOnline("mini") {
		t.Fatal("node did not connect to broker")
	}

	// Read artifact over WS RPC.
	var artRes agents.NodeReadArtifactResult
	if err := broker.Call(ctx, "mini", agents.RPCNodeReadArtifact, agents.NodeReadArtifactParams{
		Harness:   "antigravity",
		FullRawID: convID,
		Kind:      "artifact",
		Path:      "implementation_plan.md",
	}, &artRes); err != nil {
		t.Fatalf("read_artifact RPC failed: %v", err)
	}
	if artRes.Title != "Redesign Plan" || !strings.Contains(artRes.Content, "Details here.") {
		t.Fatalf("unexpected artifact content: %+v", artRes)
	}

	// Path traversal rejected.
	if err := broker.Call(ctx, "mini", agents.RPCNodeReadArtifact, agents.NodeReadArtifactParams{
		Harness:   "antigravity",
		FullRawID: convID,
		Kind:      "artifact",
		Path:      "../../etc/passwd",
	}, &artRes); err == nil {
		t.Fatal("expected traversal path to fail")
	}

	// Simulate archiving the chat in Antigravity UI -> reconciler emits closed(archived_in_ui).
	mu.Lock()
	archived = true
	mu.Unlock()

	deadline = time.Now().Add(3 * time.Second)
	foundClosed := false
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, ev := range events {
			if ev.Session.State == "closed" && ev.Session.CloseReason == "archived_in_ui" {
				foundClosed = true
			}
		}
		mu.Unlock()
		if foundClosed {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !foundClosed {
		t.Fatalf("expected archived_in_ui close event, got events=%+v", events)
	}
}

func TestDaemonClaudeDynamicProbeAndSpawnBackendValidation(t *testing.T) {
	sockLive := false
	deliveredText := ""

	d, err := New(Opts{
		Device:           "laptop",
		APIURL:           "http://127.0.0.1:7443",
		ProbeProvidersFn: agents.DefaultProviderProfiles,
		ProbeSocketFn:    func(string) bool { return sockLive },
		SendClaudeFn: func(_, _, text string) error {
			deliveredText = text
			return nil
		},
		StartSessionFn: func(o session.StartOpts) (string, error) {
			if o.UseTmux {
				return agents.BackendTmux, nil
			}
			return agents.BackendRex, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Hook registers Claude session with UDS socket path.
	d.ProcessHook(HookEnvelope{
		Harness:      "claude",
		Event:        "SessionStart",
		RawID:        "claude-1234",
		CWD:          t.TempDir(),
		State:        "idle",
		ClaudeSocket: "/tmp/fake-claude.sock",
		ClaudeToken:  "tok",
	})

	// Socket not live -> fail fast with capability_unavailable.
	_, capErr := d.deliverFollowUp(context.Background(), agents.NodeFollowUpParams{
		SessionID: "laptop:claude:claude-1234",
		Harness:   "claude",
		Backend:   agents.BackendRex,
		FullRawID: "claude-1234",
		Message:   "please run tests",
		Mode:      agents.FollowUpWakeIdle,
	})
	if capErr == nil || capErr.Code != agents.ErrCodeCapabilityUnavailable {
		t.Fatalf("expected capability_unavailable when UDS dead, got %+v", capErr)
	}

	// Socket becomes live -> follow-up succeeds!
	sockLive = true
	res, capErr := d.deliverFollowUp(context.Background(), agents.NodeFollowUpParams{
		SessionID: "laptop:claude:claude-1234",
		Harness:   "claude",
		Backend:   agents.BackendRex,
		FullRawID: "claude-1234",
		Message:   "please run tests",
		Mode:      agents.FollowUpWakeIdle,
		From:      "assistant:general",
	})
	if capErr != nil || !res.Accepted || res.Via != "claude_uds" {
		t.Fatalf("expected claude_uds delivery, got res=%+v err=%+v", res, capErr)
	}
	if !strings.Contains(deliveredText, "please run tests") {
		t.Fatalf("unexpected delivered text: %q", deliveredText)
	}

	// Spawn with explicit tmux backend succeeds; claude:app fails fast with capability_unsupported.
	spRes, spCapErr, spErr := d.execSpawn(agents.NodeSpawnParams{
		Harness:  "claude",
		Backend:  agents.BackendTmux,
		Name:     "worker-1",
		RepoPath: t.TempDir(),
	})
	if spErr != nil || spCapErr != nil || spRes.Backend != agents.BackendTmux {
		t.Fatalf("expected tmux spawn, got res=%+v capErr=%v err=%v", spRes, spCapErr, spErr)
	}
	_, spCapErr, _ = d.execSpawn(agents.NodeSpawnParams{
		Harness:  "claude",
		Backend:  agents.BackendApp,
		Name:     "worker-2",
		RepoPath: t.TempDir(),
	})
	if spCapErr == nil || spCapErr.Code != agents.ErrCodeCapabilityUnsupported {
		t.Fatalf("expected capability_unsupported for claude:app, got %+v", spCapErr)
	}
}
