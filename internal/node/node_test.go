package node

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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
				broker.Register("lighthouse", conn, *f.Hello)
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
		Device:              "lighthouse",
		APIURL:              srv.URL,
		SocketPath:          sockPath,
		ReconcileInterval:   50 * time.Millisecond,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		AgentAPIBin:         "/bin/echo",
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		ListAgyAppFn: func() []session.AgyAppSessionInfo {
			mu.Lock()
			defer mu.Unlock()
			if archived {
				return nil
			}
			return []session.AgyAppSessionInfo{{Name: "agy-one", ConversationID: convID, Directory: t.TempDir()}}
		},
		CheckAgyStatusFn: func(_ string) (session.AgyConversationStatus, error) {
			mu.Lock()
			defer mu.Unlock()
			return session.AgyConversationStatus{Archived: archived, Title: "Redesign Chat"}, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := t.Context()
	go func() { _ = d.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for !broker.IsOnline("lighthouse") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !broker.IsOnline("lighthouse") {
		t.Fatal("node did not connect to broker")
	}

	// Read artifact over WS RPC.
	var artRes agents.NodeReadArtifactResult
	if err := broker.Call(ctx, "lighthouse", agents.RPCNodeReadArtifact, agents.NodeReadArtifactParams{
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
	if err := broker.Call(ctx, "lighthouse", agents.RPCNodeReadArtifact, agents.NodeReadArtifactParams{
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
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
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
	d.ProcessHook(t.Context(), HookEnvelope{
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
	spRes, spCapErr, spErr := d.execSpawn(t.Context(), agents.NodeSpawnParams{
		Harness:  "claude",
		Backend:  agents.BackendTmux,
		Name:     "worker-1",
		RepoPath: t.TempDir(),
	})
	if spErr != nil || spCapErr != nil || spRes.Backend != agents.BackendTmux {
		t.Fatalf("expected tmux spawn, got res=%+v capErr=%v err=%v", spRes, spCapErr, spErr)
	}
	_, spCapErr, _ = d.execSpawn(t.Context(), agents.NodeSpawnParams{
		Harness:  "claude",
		Backend:  agents.BackendApp,
		Name:     "worker-2",
		RepoPath: t.TempDir(),
	})
	if spCapErr == nil || spCapErr.Code != agents.ErrCodeCapabilityUnsupported {
		t.Fatalf("expected capability_unsupported for claude:app, got %+v", spCapErr)
	}
}

func testNodeSocketPath(t *testing.T) string {
	t.Helper()
	// Keep path short enough for macOS 104-byte sun_path limits.
	dir, err := os.MkdirTemp("", "fn-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "node.sock")
}

func TestDaemonFiltersAndPurgesAgySubagentSessions(t *testing.T) {
	// Keep the daemon away from this machine's real Antigravity data; a live session there would be
	// discovered and break the exact session-count assertions below.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	hub, err := agents.Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	var isSub bool
	var mu sync.Mutex
	pushed := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/node/ws" {
			http.NotFound(w, r)
			return
		}
		conn, upErr := ws.Upgrade(w, r)
		if upErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			raw, rErr := conn.ReadText(r.Context())
			if rErr != nil {
				return
			}
			var f agents.NodeFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			if f.Type == "event" && f.Event != nil {
				mu.Lock()
				pushed++
				mu.Unlock()
				_, _ = hub.ApplyNodeEvent("laptop", *f.Event)
			}
		}
	}))
	defer srv.Close()

	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              srv.URL,
		SocketPath:          testNodeSocketPath(t),
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		ListAgyAppFn:        func() []session.AgyAppSessionInfo { return nil },
		ReconcileInterval:   time.Hour,
		CheckAgyStatusFn: func(_ string) (session.AgyConversationStatus, error) {
			mu.Lock()
			defer mu.Unlock()
			return session.AgyConversationStatus{IsSubagent: isSub, ParentID: "parent-1"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	go func() { _ = d.Run(ctx) }()
	time.Sleep(50 * time.Millisecond)

	// 1. Subagent flag already true on first hook -> ProcessHook drops it before tracking/sending.
	mu.Lock()
	isSub = true
	mu.Unlock()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "antigravity",
		Event:   "PreToolUse",
		RawID:   "sub-direct",
		CWD:     t.TempDir(),
		State:   "working",
	})
	d.mu.Lock()
	_, trackedDirect := d.sessions["sub-direct"]
	d.mu.Unlock()
	if trackedDirect {
		t.Fatalf("expected sub-direct not to be tracked in node daemon")
	}

	// 2. Race: hook arrives before SQLite DB records subagent row; Reconcile catches it later and purges hub.
	mu.Lock()
	isSub = false
	mu.Unlock()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "antigravity",
		Event:   "PreToolUse",
		RawID:   "sub-late",
		CWD:     t.TempDir(),
		State:   "working",
	})
	time.Sleep(50 * time.Millisecond)
	allBefore, _ := hub.ListSessions("", "", "", "", true)
	if len(allBefore) != 1 || allBefore[0].FullRawID != "sub-late" {
		t.Fatalf("expected sub-late seeded before flag flips, got %+v", allBefore)
	}

	mu.Lock()
	isSub = true
	mu.Unlock()
	d.Reconcile(t.Context())
	time.Sleep(50 * time.Millisecond)

	allAfter, _ := hub.ListSessions("", "", "", "", true)
	if len(allAfter) != 0 {
		t.Fatalf("expected sub-late purged completely from Hub on Reconcile, got %+v", allAfter)
	}
	d.mu.Lock()
	_, stillTracked := d.sessions["sub-late"]
	d.mu.Unlock()
	if stillTracked {
		t.Fatalf("expected sub-late removed from daemon tracked map")
	}
}

func TestPrepareSpawnDirCreatesOnlyWhenFlagged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	flaggedDir, err := prepareSpawnDir(agents.NodeSpawnParams{
		RepoPath:      "~/workspace/new-agent-dir",
		CreateRepoDir: true,
	})
	if err != nil {
		t.Fatalf("prepareSpawnDir(flagged) failed: %v", err)
	}
	wantFlagged := filepath.Join(home, "workspace", "new-agent-dir")
	if flaggedDir != wantFlagged {
		t.Fatalf("expected %q, got %q", wantFlagged, flaggedDir)
	}
	if fi, sErr := os.Stat(wantFlagged); sErr != nil || !fi.IsDir() {
		t.Fatalf("expected flagged directory %q created, err=%v", wantFlagged, sErr)
	}

	explicitDir, err := prepareSpawnDir(agents.NodeSpawnParams{
		RepoPath:      "~/workspace/typo-dir",
		CreateRepoDir: false,
	})
	if err != nil {
		t.Fatalf("prepareSpawnDir(unflagged) failed: %v", err)
	}
	wantExplicit := filepath.Join(home, "workspace", "typo-dir")
	if explicitDir != wantExplicit {
		t.Fatalf("expected %q, got %q", wantExplicit, explicitDir)
	}
	if _, sErr := os.Stat(wantExplicit); !os.IsNotExist(sErr) {
		t.Fatalf("expected unflagged directory %q NOT created, stat err=%v", wantExplicit, sErr)
	}
}

func TestDaemonSendsHeartbeatAndTurnNumberOnToolError(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	hbCh := make(chan agents.NodeHeartbeat, 4)
	errCh := make(chan agents.NodeEventPush, 4)
	readyCh := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/node/ws" {
			http.NotFound(w, r)
			return
		}
		conn, upErr := ws.Upgrade(w, r)
		if upErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			raw, rErr := conn.ReadText(r.Context())
			if rErr != nil {
				return
			}
			var f agents.NodeFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			switch f.Type {
			case "snapshot":
				select {
				case readyCh <- struct{}{}:
				default:
				}
			case "heartbeat":
				// Drop heartbeats when the buffer is full: a blocked send here would stop this read loop
				// and starve the tool_error frame the test waits for first.
				if f.Heartbeat != nil {
					select {
					case hbCh <- *f.Heartbeat:
					default:
					}
				}
			case "event":
				if f.Event != nil && f.Event.EventKind == agents.EventToolError {
					errCh <- *f.Event
				}
			}
		}
	}))
	defer srv.Close()

	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              srv.URL,
		SocketPath:          testNodeSocketPath(t),
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		ListAgyAppFn:        func() []session.AgyAppSessionInfo { return nil },
		ReconcileInterval:   time.Hour,
		HeartbeatInterval:   40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = d.Run(t.Context()) }()
	select {
	case <-readyCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial node snapshot")
	}

	cwd := t.TempDir()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:   "claude",
		Event:     "PostToolUseFailure",
		RawID:     "cl-err-1",
		CWD:       cwd,
		State:     "working",
		ToolError: "jq failed",
	})

	select {
	case ev := <-errCh:
		if ev.Payload["turn_number"] != float64(1) {
			t.Fatalf("expected tool_error turn_number=1, got %+v", ev.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for tool_error frame")
	}

	var gotIDs bool
	deadline := time.After(2 * time.Second)
	for !gotIDs {
		select {
		case hb := <-hbCh:
			for _, id := range hb.RawIDs {
				if id == "cl-err-1" {
					gotIDs = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for heartbeat frame containing cl-err-1")
		}
	}
}

func TestDaemonHandleRPCSpawnAlreadyExistsReturns409Status(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	d, err := New(Opts{
		Device:           "laptop",
		APIURL:           "http://127.0.0.1:0",
		ProbeProvidersFn: agents.DefaultProviderProfiles,
		StartSessionFn: func(_ session.StartOpts) (string, error) {
			return "", &wrappedSessionExistsErr{inner: session.ErrSessionExists}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	gen := d.openOutbox()
	params, _ := json.Marshal(agents.NodeSpawnParams{
		Harness:  "codex",
		Backend:  agents.BackendRex,
		Name:     "dup-sess",
		RepoPath: t.TempDir(),
	})
	d.handleRPC(t.Context(), gen, agents.RPCRequest{
		ID:     "rpc-dup-1",
		Method: agents.RPCNodeSpawn,
		Params: params,
	})

	d.mu.Lock()
	defer d.mu.Unlock()
	var resp *agents.RPCResponse
	for _, f := range d.out {
		if f.Type == "rpc_resp" && f.RPCResp != nil {
			resp = f.RPCResp
		}
	}
	if resp == nil {
		t.Fatalf("expected rpc_resp frame in outbox, got %+v", d.out)
	}
	if resp.ErrorStatus != http.StatusConflict || resp.Error == "" {
		t.Fatalf("expected ErrorStatus=409 and non-empty Error, got %+v", resp)
	}
}

type wrappedSessionExistsErr struct {
	inner error
}

func (e *wrappedSessionExistsErr) Error() string {
	return "session 'dup-sess' already exists. Attach with: fleet session codex attach dup-sess"
}

func (e *wrappedSessionExistsErr) Unwrap() error { return e.inner }

func TestArtifactTraversalAndDeliveryIDValidation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("FLEET_AGY_APP_DATA_DIR", tmp)
	convID := "conv-safe-1"
	brainDir := filepath.Join(tmp, "brain", convID)
	if err := os.MkdirAll(brainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(tmp, "outside.md")
	if err := os.WriteFile(outside, []byte("# Secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(brainDir, "leak.md")); err != nil {
		t.Fatal(err)
	}

	if _, err := resolveArtifactFilePath("antigravity", "../../etc", "passwd"); err == nil {
		t.Fatalf("expected resolveArtifactFilePath to reject '..' in rawID")
	}
	if _, err := resolveArtifactFilePath("antigravity", convID, "../outside.md"); err == nil {
		t.Fatalf("expected resolveArtifactFilePath to reject '..' in relPath")
	}
	if _, err := resolveArtifactFilePath("antigravity", convID, "leak.md"); err == nil {
		t.Fatalf("expected resolveArtifactFilePath to reject symlink escaping baseDir")
	}
	if items := CollectSessionArtifacts("antigravity", convID, ""); len(items) != 0 {
		t.Fatalf("expected CollectSessionArtifacts to skip symlinked markdown files, got %+v", items)
	}

	d, err := New(Opts{
		Device:      "laptop",
		APIURL:      "http://127.0.0.1:0",
		AgentAPIBin: "/bin/echo",
		CodexBin:    "/bin/echo",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, capErr := d.deliverAntigravityFollowUp(t.Context(), agents.NodeFollowUpParams{FullRawID: "--bad-flag"}, "hi"); capErr == nil {
		t.Fatalf("expected deliverAntigravityFollowUp to reject leading '-' FullRawID")
	}
	if _, capErr := d.deliverCodexFollowUp(t.Context(), agents.NodeFollowUpParams{FullRawID: "--bad-flag"}, "hi"); capErr == nil {
		t.Fatalf("expected deliverCodexFollowUp to reject leading '-' FullRawID")
	}
}

func TestDaemonDoesNotClobberActiveSocket(t *testing.T) {
	sockPath := testNodeSocketPath(t)
	d1, err := New(Opts{
		Device:            "laptop",
		APIURL:            "http://127.0.0.1:0",
		SocketPath:        sockPath,
		ReconcileInterval: time.Hour,
		ProbeProvidersFn:  agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx1, cancel1 := context.WithCancel(t.Context())
	done1 := make(chan error, 1)
	go func() { done1 <- d1.Run(ctx1) }()

	udsClient := &http.Client{
		Timeout: time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if resp, rErr := udsClient.Get("http://node/status"); rErr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Second daemon on the same live socket must fail without unlinking daemon 1's socket.
	d2, err := New(Opts{
		Device:            "laptop",
		APIURL:            "http://127.0.0.1:0",
		SocketPath:        sockPath,
		ReconcileInterval: time.Hour,
		ProbeProvidersFn:  agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	runErr := d2.Run(t.Context())
	if runErr == nil || !strings.Contains(runErr.Error(), "already active") {
		t.Fatalf("expected already active error, got %v", runErr)
	}
	resp, err := udsClient.Get("http://node/status")
	if err != nil {
		t.Fatalf("daemon 1 /status failed after second daemon attempt: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("daemon 1 /status status = %d, want 200", resp.StatusCode)
	}

	// If sockPath is replaced by another inode before d1 exits, d1's defer must not delete it.
	if err := os.Remove(sockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sockPath, []byte("newer"), 0o600); err != nil {
		t.Fatal(err)
	}
	cancel1()
	<-done1
	raw, err := os.ReadFile(sockPath)
	if err != nil || string(raw) != "newer" {
		t.Fatalf("expected replacement inode to survive d1 shutdown, got raw=%q err=%v", string(raw), err)
	}
}

func TestWaitingProcessTransitionsAcrossHarnesses(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	var mu sync.Mutex
	agyStatus := session.AgyConversationStatus{IdleKnown: true, NotFullyIdle: true, RunState: "CASCADE_RUN_STATUS_IDLE"}
	bgProcs := []string{}
	pid := 4242

	d, err := New(Opts{
		Device:            "laptop",
		APIURL:            "http://127.0.0.1:0",
		ReconcileInterval: time.Hour,
		ListAgyAppFn:      func() []session.AgyAppSessionInfo { return nil },
		PIDAliveFn:        func(int) bool { return true },
		CheckAgyStatusFn: func(string) (session.AgyConversationStatus, error) {
			mu.Lock()
			defer mu.Unlock()
			return agyStatus, nil
		},
		CheckBgProcsFn: func(string, int) []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), bgProcs...)
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Antigravity: Stop without fullyIdle promotes via CheckAgyStatusFn -> waiting_process,
	//    then Reconcile transitions waiting_process -> idle once NotFullyIdle becomes false.
	d.ProcessHook(t.Context(), HookEnvelope{Harness: "antigravity", Event: "Stop", RawID: "agy-1", State: "idle"})
	d.mu.Lock()
	if got := d.sessions["agy-1"].state; got != "waiting_process" {
		d.mu.Unlock()
		t.Fatalf("expected agy-1 waiting_process, got %q", got)
	}
	d.mu.Unlock()

	mu.Lock()
	agyStatus.NotFullyIdle = false
	mu.Unlock()
	d.Reconcile(t.Context())
	d.mu.Lock()
	if got := d.sessions["agy-1"].state; got != "idle" {
		d.mu.Unlock()
		t.Fatalf("expected agy-1 idle after reconcile, got %q", got)
	}
	d.mu.Unlock()

	// 2. Antigravity: explicit fullyIdle: false directly sets waiting_process.
	fFalse := false
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:       "antigravity",
		Event:         "Stop",
		RawID:         "agy-2",
		State:         "waiting_process",
		FullyIdle:     &fFalse,
		PendingAction: map[string]string{"kind": "process", "detail": "Waiting on background task"},
	})
	d.mu.Lock()
	if got := d.sessions["agy-2"].state; got != "waiting_process" {
		d.mu.Unlock()
		t.Fatalf("expected agy-2 waiting_process, got %q", got)
	}
	d.mu.Unlock()

	// 3. Claude: SubagentStart -> Stop -> waiting_process -> SubagentStop -> idle.
	d.ProcessHook(t.Context(), HookEnvelope{Harness: "claude", Event: "SessionStart", RawID: "cl-1", PID: &pid, State: "working"})
	d.ProcessHook(t.Context(), HookEnvelope{Harness: "claude", Event: "SubagentStart", RawID: "cl-1", PID: &pid, SubagentID: "sub-1", SubagentType: "code-review"})
	d.ProcessHook(t.Context(), HookEnvelope{Harness: "claude", Event: "Stop", RawID: "cl-1", PID: &pid, State: "idle"})
	d.mu.Lock()
	clTS := d.sessions["cl-1"]
	if clTS.state != "waiting_process" || !strings.Contains(clTS.pendingAction["detail"], "code-review") {
		d.mu.Unlock()
		t.Fatalf("expected cl-1 waiting_process with code-review detail, got state=%q pending=%+v", clTS.state, clTS.pendingAction)
	}
	d.mu.Unlock()

	d.ProcessHook(t.Context(), HookEnvelope{Harness: "claude", Event: "SubagentStop", RawID: "cl-1", PID: &pid, SubagentID: "sub-1"})
	d.mu.Lock()
	if got := d.sessions["cl-1"].state; got != "idle" {
		d.mu.Unlock()
		t.Fatalf("expected cl-1 idle after SubagentStop, got %q", got)
	}
	d.mu.Unlock()

	// 4. Codex: Stop with active background child process -> waiting_process -> Reconcile after exit -> idle.
	mu.Lock()
	bgProcs = []string{"pytest -q"}
	mu.Unlock()
	d.ProcessHook(t.Context(), HookEnvelope{Harness: "codex", Event: "Stop", RawID: "cx-1", PID: &pid, State: "idle"})
	d.mu.Lock()
	if got := d.sessions["cx-1"].state; got != "waiting_process" {
		d.mu.Unlock()
		t.Fatalf("expected cx-1 waiting_process with bg proc, got %q", got)
	}
	d.mu.Unlock()

	mu.Lock()
	bgProcs = nil
	mu.Unlock()
	d.Reconcile(t.Context())
	d.mu.Lock()
	if got := d.sessions["cx-1"].state; got != "idle" {
		d.mu.Unlock()
		t.Fatalf("expected cx-1 idle after bg proc exit, got %q", got)
	}
	d.mu.Unlock()
}

func TestParseBackgroundChildren(t *testing.T) {
	psOutput := strings.Join([]string{
		"51776 51756 51756 S+   /Users/alice/.local/bin/claude --permission-mode auto",
		"52247 51776 51756 SN+  npm exec chrome-devtools-mcp@latest --browserUrl http://127.0.0.1:9222",
		"52249 51776 51756 S+   /Users/alice/.local/bin/uv tool uvx blender-mcp",
		"40827 51776 51756 S+   caffeinate -i -t 300",
		"53000 51776 53000 S    /opt/homebrew/bin/fleet agent-hook --harness claude",
		"53001 51776 53001 Z    /bin/zsh -c sleep 10",
		"53002 51776 53002 S    /bin/sh -c exec 3<&0; \"$@\" & watcher=$!; (read -r _ <&3; kill 0) & stopper=$!; wait $watcher; kill $stopper sh /opt/homebrew/bin/rust-analyzer",
		"53003 51776 53003 S    /Applications/ChatGPT.app/Contents/Resources/cua_node/bin/node_repl --require-browser-access",
		"53004 51776 53004 S    /Applications/ChatGPT.app/Contents/Resources/cua_node/bin/node_repl",
		"53005 51776 53005 S    /Users/alice/.codex/packages/standalone/releases/0.178.0-aarch64-apple-darwin/bin/codex-code-mode-host --listen grpc+stdio://",
		" 7497 51776  7497 Ss   /bin/zsh -c source ~/.claude/shell-snapshots/snap.sh && eval 'while pgrep -f run_packet.py; do sleep 15; done' < /dev/null && pwd -P >| /tmp/cwd",
		" 9028 99999  9025 SN   moon run extractor-engine:run-packet",
	}, "\n")

	got := parseBackgroundChildren(psOutput, 51776)
	if len(got) != 1 || got[0] != "while pgrep -f run_packet.py; do sleep 15; done" {
		t.Fatalf("unexpected parsed background children: %+v", got)
	}
}

func TestDaemonPersistsLiveSessionsAcrossRestart(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	stateDir := t.TempDir()
	livePID := 42424
	deadPID := 99999

	d1, err := New(Opts{
		Device:              "workstation",
		APIURL:              "http://127.0.0.1:7443",
		StateDir:            stateDir,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatalf("New d1: %v", err)
	}

	d1.ProcessHook(t.Context(), HookEnvelope{
		Harness:      "claude",
		Backend:      agents.BackendRex,
		Event:        "PreToolUse",
		RawID:        "cl-live",
		PID:          &livePID,
		CWD:          t.TempDir(),
		Name:         "joe",
		RexSession:   "claude-joe",
		RexBlock:     "blk-live",
		ClaudeSocket: "/tmp/claude-joe.sock",
		ClaudeToken:  "tok-secret",
		State:        "waiting_question",
		PendingAction: map[string]string{
			"kind":    "question",
			"tool":    "AskUserQuestion",
			"detail":  "How should we proceed?",
			"options": `["Option A","Option B"]`,
		},
	})
	d1.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendRex,
		Event:   "SessionStart",
		RawID:   "cl-dead",
		PID:     &deadPID,
		CWD:     t.TempDir(),
		State:   "working",
	})

	statePath := filepath.Join(stateDir, "sessions.json")
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("expected persisted sessions file at %s: %v", statePath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions on %s, got %o", statePath, perm)
	}

	var mu sync.Mutex
	var snapshots []agents.NodeSnapshot
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, upErr := ws.Upgrade(w, r)
		if upErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			raw, readErr := conn.ReadText(r.Context())
			if readErr != nil {
				return
			}
			var f agents.NodeFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			if f.Type == "snapshot" && f.Snapshot != nil {
				mu.Lock()
				snapshots = append(snapshots, *f.Snapshot)
				mu.Unlock()
			}
		}
	}))
	defer srv.Close()

	sockPath := filepath.Join(os.TempDir(), "fn-restart-"+t.Name()[:10]+".sock")
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	agyDir := t.TempDir()
	d2, err := New(Opts{
		Device:              "workstation",
		APIURL:              srv.URL,
		SocketPath:          sockPath,
		StateDir:            stateDir,
		ReconcileInterval:   time.Hour,
		AgentAPIBin:         "/bin/echo",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		ProbeSocketFn:       func(p string) bool { return p == "/tmp/claude-joe.sock" },
		PIDAliveFn:          func(pid int) bool { return pid == livePID },
		ListAgyAppFn: func() []session.AgyAppSessionInfo {
			return []session.AgyAppSessionInfo{{Name: "agy-seed", ConversationID: "agy-conv-1", Directory: agyDir}}
		},
		CheckAgyStatusFn: func(_ string) (session.AgyConversationStatus, error) {
			return session.AgyConversationStatus{Title: "Seeded Agy"}, nil
		},
	})
	if err != nil {
		t.Fatalf("New d2: %v", err)
	}

	ctx := t.Context()
	go func() { _ = d2.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	var firstSnap agents.NodeSnapshot
	gotSnap := false
	for time.Now().Before(deadline) {
		mu.Lock()
		if len(snapshots) > 0 {
			firstSnap = snapshots[0]
			gotSnap = true
		}
		mu.Unlock()
		if gotSnap {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gotSnap {
		t.Fatal("timed out waiting for initial FullSync snapshot after restart")
	}
	if !firstSnap.FullSync {
		t.Fatalf("expected initial snapshot FullSync=true, got %+v", firstSnap)
	}

	byID := map[string]agents.SessionSnapshot{}
	for _, s := range firstSnap.Sessions {
		byID[s.RawID] = s
	}
	if _, ok := byID["cl-dead"]; ok {
		t.Fatalf("expected dead PID session cl-dead to be pruned before FullSync, got %+v", byID)
	}
	liveSnap, ok := byID["cl-live"]
	if !ok {
		t.Fatalf("expected restored live session cl-live in initial FullSync, got %+v", byID)
	}
	if liveSnap.Name != "joe" || liveSnap.State != "waiting_question" || liveSnap.PendingAction["tool"] != "AskUserQuestion" || liveSnap.PendingAction["action_id"] != "cl-live:1" {
		t.Fatalf("unexpected restored cl-live snapshot: %+v", liveSnap)
	}
	if _, ok := byID["agy-conv-1"]; !ok {
		t.Fatalf("expected seeded antigravity:app session in initial FullSync, got %+v", byID)
	}

	d2.mu.Lock()
	restored := d2.sessions["cl-live"]
	_, stillHasDead := d2.sessions["cl-dead"]
	d2.mu.Unlock()
	if stillHasDead {
		t.Fatal("expected cl-dead removed from d2.sessions")
	}
	if restored == nil || restored.rexSession != "claude-joe" || restored.rexBlock != "blk-live" || restored.claudeToken != "tok-secret" || restored.actionSeq != 1 {
		t.Fatalf("expected restored internal metadata, got %+v", restored)
	}
}

func TestDaemonNotificationDoesNotClobberWaitingPrompt(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	d, err := New(Opts{
		Device:              "workstation",
		APIURL:              "http://127.0.0.1:7443",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d.openOutbox()
	d.mu.Lock()
	d.out = nil
	d.mu.Unlock()

	// 1. AskUserQuestion (PreToolUse -> duplicate PermissionRequest -> Notification:permission_prompt).
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendRex,
		Event:   "PreToolUse",
		RawID:   "cl-q",
		CWD:     t.TempDir(),
		State:   "waiting_question",
		PendingAction: map[string]string{
			"kind":    "question",
			"tool":    "AskUserQuestion",
			"detail":  "How to review?",
			"options": `["Option A","Option B"]`,
		},
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendRex,
		Event:   "PermissionRequest",
		RawID:   "cl-q",
		State:   "waiting_question",
		PendingAction: map[string]string{
			"kind":   "question",
			"tool":   "AskUserQuestion",
			"detail": "How to review?",
		},
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendRex,
		Event:   "Notification",
		RawID:   "cl-q",
		State:   "waiting_permission",
		PendingAction: map[string]string{
			"kind":   "permission",
			"detail": "Claude needs your permission",
			"event":  "Notification:permission_prompt",
		},
	})

	d.mu.Lock()
	qTS := d.sessions["cl-q"]
	qFrames := len(d.out)
	d.out = nil
	d.mu.Unlock()
	if qTS.state != "waiting_question" {
		t.Fatalf("expected cl-q to remain waiting_question, got %q", qTS.state)
	}
	if qTS.pendingAction["tool"] != "AskUserQuestion" || qTS.pendingAction["detail"] != "How to review?" || qTS.pendingAction["action_id"] != "cl-q:1" {
		t.Fatalf("expected cl-q pendingAction preserved, got %+v", qTS.pendingAction)
	}
	if qFrames != 1 {
		t.Fatalf("expected exactly 1 enqueued event for cl-q, got %d", qFrames)
	}

	// Notification:idle_prompt must still clear waiting_question to idle.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendRex,
		Event:      "Notification",
		RawID:      "cl-q",
		State:      "idle",
		StopReason: "end_turn",
	})
	d.mu.Lock()
	qStateAfterIdle := d.sessions["cl-q"].state
	qPendingAfterIdle := d.sessions["cl-q"].pendingAction
	d.out = nil
	d.mu.Unlock()
	if qStateAfterIdle != "idle" || qPendingAfterIdle != nil {
		t.Fatalf("expected Notification:idle_prompt to clear waiting_question, got state=%q pending=%+v", qStateAfterIdle, qPendingAfterIdle)
	}

	// 2. PermissionRequest(Bash) followed by generic Notification:permission_prompt preserves Bash tool/detail.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendRex,
		Event:   "PermissionRequest",
		RawID:   "cl-p",
		CWD:     t.TempDir(),
		State:   "waiting_permission",
		PendingAction: map[string]string{
			"kind":   "permission",
			"tool":   "Bash",
			"detail": "git push",
		},
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendRex,
		Event:   "Notification",
		RawID:   "cl-p",
		State:   "waiting_permission",
		PendingAction: map[string]string{
			"kind":   "permission",
			"detail": "Claude needs your permission",
			"event":  "Notification:permission_prompt",
		},
	})
	d.mu.Lock()
	pTS := d.sessions["cl-p"]
	pFrames := len(d.out)
	d.out = nil
	d.mu.Unlock()
	if pTS.pendingAction["tool"] != "Bash" || pTS.pendingAction["detail"] != "git push" || pTS.pendingAction["action_id"] != "cl-p:1" {
		t.Fatalf("expected Bash pendingAction preserved, got %+v", pTS.pendingAction)
	}
	if pFrames != 1 {
		t.Fatalf("expected 1 enqueued event for cl-p, got %d", pFrames)
	}

	// 3. Notification:permission_prompt from working still acts as fallback transition.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendRex,
		Event:   "SessionStart",
		RawID:   "cl-fallback",
		CWD:     t.TempDir(),
		State:   "working",
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendRex,
		Event:   "Notification",
		RawID:   "cl-fallback",
		State:   "waiting_permission",
		PendingAction: map[string]string{
			"kind":   "permission",
			"detail": "Claude needs your permission",
		},
	})
	d.mu.Lock()
	fbState := d.sessions["cl-fallback"].state
	d.mu.Unlock()
	if fbState != "waiting_permission" {
		t.Fatalf("expected working -> waiting_permission fallback, got %q", fbState)
	}
}

func TestClaudeStopLastAssistantFlushRetryIdlePromptStopFailureAndHookSeq(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	pid := 4242

	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		DigestFlushWait:     40 * time.Millisecond,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		PIDAliveFn:          func(int) bool { return true },
		CheckBgProcsFn:      func(string, int) []string { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	d.openOutbox()
	d.mu.Lock()
	d.out = nil
	d.mu.Unlock()

	// 1. Stop with HookEnvelope.LastAssistantMessage beats stale JSONL containing mid-turn text.
	claudeDir := filepath.Join(home, ".claude", "projects", "-tmp-repo")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tp1 := filepath.Join(claudeDir, "cl-msg-1.jsonl")
	if err := os.WriteFile(tp1, []byte(
		`{"type":"user","message":{"content":"Rate codebase"}}`+"\n"+
			`{"type":"assistant","message":{"content":[{"type":"text","text":"Still collecting evidence..."},{"type":"tool_use","name":"Bash","input":{"command":"ls"}}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendRex,
		Event:      "UserPromptSubmit",
		RawID:      "cl-msg-1",
		PID:        &pid,
		CWD:        "/tmp/repo",
		Transcript: tp1,
		State:      "working",
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:              "claude",
		Backend:              agents.BackendRex,
		Event:                "Stop",
		RawID:                "cl-msg-1",
		PID:                  &pid,
		CWD:                  "/tmp/repo",
		Transcript:           tp1,
		State:                "idle",
		StopReason:           "end_turn",
		LastAssistantMessage: "Final rating: 8.5/10.",
	})
	d.mu.Lock()
	ts1 := d.sessions["cl-msg-1"]
	outCount1 := len(d.out)
	d.out = nil
	d.mu.Unlock()
	if ts1.state != "idle" || ts1.lastDigest == nil || ts1.lastDigest.FinalAssistant != "Final rating: 8.5/10." {
		t.Fatalf("expected HookLastAssistant to beat stale JSONL, got state=%q digest=%+v", ts1.state, ts1.lastDigest)
	}

	// 2. Redundant Notification:idle_prompt when already idle does NOT emit duplicate EventTurnDigest or bump turnCount.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendRex,
		Event:      "Notification",
		RawID:      "cl-msg-1",
		PID:        &pid,
		CWD:        "/tmp/repo",
		Transcript: tp1,
		State:      "idle",
		StopReason: "end_turn",
	})
	d.mu.Lock()
	ts1After := d.sessions["cl-msg-1"]
	dupOut := len(d.out)
	d.out = nil
	d.mu.Unlock()
	if outCount1 == 0 || dupOut != 0 || ts1After.turnCount != 1 {
		t.Fatalf("expected no duplicate digest on redundant idle_prompt (outCount1=%d dupOut=%d turnCount=%d)", outCount1, dupOut, ts1After.turnCount)
	}

	// 3. Stop without LastAssistantMessage retries when transcript ends on tool_use and picks up late flush.
	tp2 := filepath.Join(claudeDir, "cl-flush-2.jsonl")
	if err := os.WriteFile(tp2, []byte(
		`{"type":"user","message":{"content":"Run tests"}}`+"\n"+
			`{"type":"assistant","message":{"content":[{"type":"text","text":"Running tests..."},{"type":"tool_use","name":"Bash","input":{"command":"go test"}}]}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendRex,
		Event:      "UserPromptSubmit",
		RawID:      "cl-flush-2",
		PID:        &pid,
		CWD:        "/tmp/repo",
		Transcript: tp2,
		State:      "working",
	})
	synctest.Test(t, func(t *testing.T) {
		go func() {
			time.Sleep(15 * time.Millisecond)
			f, oErr := os.OpenFile(tp2, os.O_APPEND|os.O_WRONLY, 0o644)
			if oErr != nil {
				t.Error(oErr)
				return
			}
			if _, err := f.WriteString(`{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"All 42 tests passed."}]}}` + "\n"); err != nil {
				t.Error(err)
			}
			if err := f.Close(); err != nil {
				t.Error(err)
			}
		}()
		d.ProcessHook(t.Context(), HookEnvelope{
			Harness:    "claude",
			Backend:    agents.BackendRex,
			Event:      "Stop",
			RawID:      "cl-flush-2",
			PID:        &pid,
			CWD:        "/tmp/repo",
			Transcript: tp2,
			State:      "idle",
			StopReason: "end_turn",
		})
	})
	d.mu.Lock()
	ts2 := d.sessions["cl-flush-2"]
	d.out = nil
	d.mu.Unlock()
	if ts2.lastDigest == nil || ts2.lastDigest.FinalAssistant != "All 42 tests passed." {
		t.Fatalf("expected Stop flush retry to capture flushed final assistant, got %+v", ts2.lastDigest)
	}

	// 4. Notification:idle_prompt recovers stuck working -> idle, and StopFailure transitions working -> idle.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-stuck", PID: &pid, CWD: "/tmp/repo", State: "working",
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "Notification", RawID: "cl-stuck", PID: &pid, CWD: "/tmp/repo", State: "idle", StopReason: "end_turn",
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-fail", PID: &pid, CWD: "/tmp/repo", State: "working",
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "StopFailure", RawID: "cl-fail", PID: &pid, CWD: "/tmp/repo", State: "idle", StopReason: "error", LastAssistantMessage: "Turn stopped with error: api_error",
	})
	d.mu.Lock()
	stuckState := d.sessions["cl-stuck"].state
	failSess := d.sessions["cl-fail"]
	d.mu.Unlock()
	if stuckState != "idle" {
		t.Fatalf("expected Notification:idle_prompt to recover working -> idle, got %q", stuckState)
	}
	if failSess.state != "idle" || failSess.stopReason != "error" || failSess.lastDigest == nil || !strings.Contains(failSess.lastDigest.FinalAssistant, "api_error") {
		t.Fatalf("unexpected StopFailure session state: state=%q stopReason=%q digest=%+v", failSess.state, failSess.stopReason, failSess.lastDigest)
	}

	// 5. hookSeq prevents a slower earlier Stop hook from clobbering a newer UserPromptSubmit working state.
	slowDone := make(chan struct{})
	d.opts.DigestFlushWait = 120 * time.Millisecond
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-race", PID: &pid, CWD: "/tmp/repo", Transcript: tp1, State: "working",
	})
	go func() {
		defer close(slowDone)
		d.ProcessHook(t.Context(), HookEnvelope{
			Harness: "claude", Backend: agents.BackendRex, Event: "Stop", RawID: "cl-race", PID: &pid, CWD: "/tmp/repo", Transcript: tp1, State: "idle", StopReason: "end_turn",
		})
	}()
	time.Sleep(25 * time.Millisecond)
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-race", PID: &pid, CWD: "/tmp/repo", Transcript: tp1, State: "working",
	})
	<-slowDone
	d.mu.Lock()
	raceSess := d.sessions["cl-race"]
	d.mu.Unlock()
	if raceSess.state != "working" || raceSess.lastDigest != nil {
		t.Fatalf("expected newer UserPromptSubmit not to be clobbered by stale Stop digest, got state=%q digest=%+v", raceSess.state, raceSess.lastDigest)
	}
}

func TestDaemonCoalescesPIDFallbackAndUUIDHooks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	pid := 42471
	tp := filepath.Join(t.TempDir(), "rollout-codex.jsonl")
	if err := os.WriteFile(tp, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	uuid := "01a25176-c156-7b70-8f20-4841856c7d64"

	newDaemon := func(stateSub string) *Daemon {
		t.Helper()
		d, err := New(Opts{
			Device:              "workstation",
			APIURL:              "http://127.0.0.1:7443",
			StateDir:            filepath.Join(home, stateSub),
			DisableCodexAppSrv:  true,
			DisableStreamTailer: true,
			ProbeProvidersFn:    agents.DefaultProviderProfiles,
			ListAgyAppFn:        func() []session.AgyAppSessionInfo { return nil },
			PIDAliveFn:          func(int) bool { return true },
			CheckBgProcsFn:      func(string, int) []string { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		d.openOutbox()
		d.mu.Lock()
		d.out = nil
		d.mu.Unlock()
		return d
	}

	// 1. pid-<pid> arriving AFTER real UUID coalesces into UUID without creating a duplicate session.
	d := newDaemon("s1")
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "SessionStart",
		RawID: uuid, PID: &pid, CWD: "/tmp/repo", Transcript: tp, Name: "slack-codex-1", State: "working",
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "PreToolUse",
		RawID: "pid-42471", PID: &pid, CWD: "/tmp/repo", Transcript: tp, State: "working",
	})

	d.mu.Lock()
	count := len(d.sessions)
	_, hasUUID := d.sessions[uuid]
	_, hasPID := d.sessions["pid-42471"]
	d.mu.Unlock()
	if count != 1 || !hasUUID || hasPID {
		t.Fatalf("expected pid-42471 to coalesce into UUID session, count=%d hasUUID=%v hasPID=%v", count, hasUUID, hasPID)
	}

	// 2. Real UUID arriving AFTER pid-<pid> adopts metadata and closes the pid-<pid> row with coalesced_pid_session.
	d2 := newDaemon("s2")
	d2.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "UserPromptSubmit",
		RawID: "pid-42471", PID: &pid, CWD: "/tmp/repo", Transcript: tp, Name: "slack-codex-2", State: "working",
	})
	d2.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "SessionStart",
		RawID: uuid, PID: &pid, CWD: "/tmp/repo", Transcript: tp, State: "working",
	})

	d2.mu.Lock()
	count2 := len(d2.sessions)
	ts2 := d2.sessions[uuid]
	outbox := append([]agents.NodeFrame(nil), d2.out...)
	d2.mu.Unlock()
	if count2 != 1 || ts2 == nil || ts2.name != "slack-codex-2" {
		t.Fatalf("expected UUID to adopt pid-42471 name, count=%d ts=%+v", count2, ts2)
	}
	sawCoalescedClose := false
	for _, fr := range outbox {
		if fr.Event != nil && fr.Event.Session.RawID == "pid-42471" && fr.Event.Session.State == "closed" && fr.Event.Session.CloseReason == "coalesced_pid_session" {
			sawCoalescedClose = true
		}
	}
	if !sawCoalescedClose {
		t.Fatal("expected coalesced_pid_session close event for pid-42471")
	}

	// 3. Reconcile cleans up pre-existing persisted pid-* duplicate alongside UUID.
	d3 := newDaemon("s3")
	d3.mu.Lock()
	d3.sessions[uuid] = &trackedSession{
		harness: "codex", backend: agents.BackendRex, rawID: uuid, pid: &pid,
		cwd: "/tmp/repo", transcriptPath: tp, state: "working", artifacts: map[string]agents.ArtifactInfo{},
	}
	d3.sessions["pid-42471"] = &trackedSession{
		harness: "codex", backend: agents.BackendRex, rawID: "pid-42471", pid: &pid,
		cwd: "/tmp/repo", transcriptPath: tp, name: "adopted-name", explicitName: true, state: "working", artifacts: map[string]agents.ArtifactInfo{},
	}
	d3.mu.Unlock()
	d3.Reconcile(t.Context())

	d3.mu.Lock()
	count3 := len(d3.sessions)
	ts3 := d3.sessions[uuid]
	d3.mu.Unlock()
	if count3 != 1 || ts3 == nil || ts3.name != "adopted-name" {
		t.Fatalf("expected Reconcile to coalesce pid-42471 into UUID, count=%d ts=%+v", count3, ts3)
	}
}

func TestDaemonHookSeqNotBumpedOnIntermediateOrSuppressedHooksAndSlowStop(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	pid := 55112
	tp := filepath.Join(t.TempDir(), "cl-hookseq.jsonl")
	if err := os.WriteFile(tp, []byte(`{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"All done."}]}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	d, err := New(Opts{
		Device:              "workstation",
		APIURL:              "http://127.0.0.1:7443",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		DigestFlushWait:     80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d.openOutbox()

	// 1. Intermediate PreToolUse/PostToolUse working hooks must NOT bump hookSeq and abort concurrent commitHookUpdate.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-fast", PID: &pid, State: "working",
	})
	d.mu.Lock()
	tsFast := d.sessions["cl-fast"]
	seqBefore := tsFast.hookSeq
	d.mu.Unlock()

	phase := d.beginHookUpdateWithDebounce("claude", "cl-fast", HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "Stop", RawID: "cl-fast", PID: &pid, Transcript: tp, State: "idle",
	}, "idle", 0)
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "PostToolUse", RawID: "cl-fast", PID: &pid, State: "working",
	})
	d.mu.Lock()
	seqDuringFast := d.sessions["cl-fast"].hookSeq
	d.mu.Unlock()
	// Verify PreToolUse while working stays on fast path and does not bump hookSeq.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-fast-2", PID: &pid, State: "working",
	})
	d.mu.Lock()
	seq2Before := d.sessions["cl-fast-2"].hookSeq
	d.mu.Unlock()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "PreToolUse", RawID: "cl-fast-2", PID: &pid, State: "working",
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "PostToolUse", RawID: "cl-fast-2", PID: &pid, State: "working",
	})
	d.mu.Lock()
	seq2After := d.sessions["cl-fast-2"].hookSeq
	d.mu.Unlock()
	if seq2After != seq2Before {
		t.Fatalf("intermediate PreToolUse/PostToolUse bumped hookSeq from %d to %d", seq2Before, seq2After)
	}
	_ = seqBefore
	_ = seqDuringFast
	_ = phase

	// 2. Simulating in-flight PermissionRequest interrupted by suppressed Notification + duplicate PermissionRequest.
	d.mu.Lock()
	d.out = nil
	d.mu.Unlock()
	permEnv := HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "PreToolUse", RawID: "cl-perm", PID: &pid, State: "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash", "detail": "go test"},
	}
	permPhase := d.beginHookUpdateWithDebounce("claude", "cl-perm", permEnv, "waiting_permission", 0)
	// Concurrent suppressed Notification and duplicate PermissionRequest arrive before permPhase finishes commit.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "Notification", RawID: "cl-perm", PID: &pid, State: "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "detail": "Claude needs your permission"},
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "PermissionRequest", RawID: "cl-perm", PID: &pid, State: "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash", "detail": "go test", "extra": "merged"},
	})
	d.mu.Lock()
	permSeqAfterSuppressed := d.sessions["cl-perm"].hookSeq
	d.mu.Unlock()
	if permSeqAfterSuppressed != permPhase.mySeq {
		t.Fatalf("suppressed waiting hooks bumped hookSeq: got %d, want %d", permSeqAfterSuppressed, permPhase.mySeq)
	}
	d.commitHookUpdate("cl-perm", permEnv, permPhase, "repo", "main", "", "", "", "", nil, nil, nil)
	d.mu.Lock()
	permFrames := len(d.out)
	mergedExtra := d.sessions["cl-perm"].pendingAction["extra"]
	d.mu.Unlock()
	if permFrames != 1 {
		t.Fatalf("expected concurrent PermissionRequest commit to enqueue 1 frame, got %d", permFrames)
	}
	if mergedExtra != "merged" {
		t.Fatalf("expected merged duplicate field preserved, got %q", mergedExtra)
	}

	// 3. Slow Stop resolveIdleOrWaitingProcess must not clobber a newer UserPromptSubmit working state.
	bgStarted := make(chan struct{})
	bgRelease := make(chan struct{})
	dSlow, err := New(Opts{
		Device:              "workstation",
		APIURL:              "http://127.0.0.1:7443",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		CheckBgProcsFn: func(_ string, _ int) []string {
			select {
			case <-bgStarted:
			default:
				close(bgStarted)
			}
			<-bgRelease
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New dSlow: %v", err)
	}
	dSlow.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-bg-race", PID: &pid, State: "working",
	})
	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		dSlow.ProcessHook(t.Context(), HookEnvelope{
			Harness: "claude", Backend: agents.BackendRex, Event: "Stop", RawID: "cl-bg-race", PID: &pid, State: "idle",
		})
	}()
	<-bgStarted
	dSlow.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-bg-race", PID: &pid, State: "working",
	})
	close(bgRelease)
	<-stopDone

	dSlow.mu.Lock()
	finalState := dSlow.sessions["cl-bg-race"].state
	dSlow.mu.Unlock()
	if finalState != "working" {
		t.Fatalf("expected slow Stop not to clobber newer UserPromptSubmit, got state=%q", finalState)
	}
}

func TestDaemonWSClosesOnPongTimeout(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	mux.HandleFunc("/v1/node/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, uErr := ws.Upgrade(w, r)
		if uErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.ReadText(r.Context()) // consume hello without replying pong or sending welcome
		// Block without replying to client pings/frames until context ends.
		<-r.Context().Done()
	})

	d, err := New(Opts{
		Device:              "workstation",
		APIURL:              srv.URL,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		WSPingInterval:      30 * time.Millisecond,
		WSPongTimeout:       95 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	runErr := d.runWSConnection(ctx, wsURL)
	if runErr == nil {
		t.Fatal("expected runWSConnection to exit with error on pong timeout")
	}
}

func TestDaemonWSSendsLocalEdgeHeaders(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	t.Setenv("FLEET_EDGE_TOKEN", "ws-edge-tok")

	gotHeaders := make(chan http.Header, 1)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	mux.HandleFunc("/v1/node/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Fleet-Edge-Token") != "ws-edge-tok" || r.Header.Get("X-Fleet-Client-IP") != "127.0.0.1" {
			http.Error(w, "direct loopback access requires edge proxy token", http.StatusForbidden)
			return
		}
		gotHeaders <- r.Header.Clone()
		conn, uErr := ws.Upgrade(w, r)
		if uErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.ReadText(r.Context())
	})

	d, err := New(Opts{
		Device:              "mini",
		APIURL:              srv.URL,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_ = d.runWSConnection(ctx, wsURL)

	select {
	case h := <-gotHeaders:
		if h.Get("X-Fleet-Edge-Token") != "ws-edge-tok" || h.Get("X-Fleet-Client-IP") != "127.0.0.1" {
			t.Fatalf("unexpected WS upgrade headers: %+v", h)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for /v1/node/ws upgrade with edge headers")
	}
}

func TestCodexPermissionRequestDebounce(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	var screenMu sync.Mutex
	captureScreen := ""

	d, err := New(Opts{
		Device:               "workstation",
		APIURL:               "http://127.0.0.1:7443",
		DisableCodexAppSrv:   true,
		DisableStreamTailer:  true,
		CodexPermissionGrace: 40 * time.Millisecond,
		ProbeProvidersFn:     agents.DefaultProviderProfiles,
		RunCaptureCmdFn: func(_ context.Context, _ []string) (string, string, int) {
			screenMu.Lock()
			s := captureScreen
			screenMu.Unlock()
			return s, "", 0
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(d.stopAllPermDebounceTimers)
	d.openOutbox()

	drainEvents := func() []agents.NodeEventPush {
		d.mu.Lock()
		defer d.mu.Unlock()
		var out []agents.NodeEventPush
		for _, f := range d.out {
			if f.Type == "event" && f.Event != nil {
				out = append(out, *f.Event)
			}
		}
		d.out = nil
		return out
	}

	// 1. Codex PermissionRequest followed by PostToolUse before grace expires -> stays working, no waiting_permission event.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cx-fast", CWD: t.TempDir(), State: "working",
	})
	_ = drainEvents()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "PermissionRequest", RawID: "cx-fast", State: "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash", "detail": "git status"},
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "PostToolUse", RawID: "cx-fast", State: "working",
	})
	time.Sleep(140 * time.Millisecond)
	d.mu.Lock()
	fastState := d.sessions["cx-fast"].state
	d.mu.Unlock()
	if fastState != "working" {
		t.Fatalf("expected cx-fast to remain working after PostToolUse cancelled debounce, got %q", fastState)
	}
	for _, ev := range drainEvents() {
		if ev.Session.RawID == "cx-fast" && ev.Session.State == "waiting_permission" {
			t.Fatalf("unexpected waiting_permission event after PostToolUse cancelled debounce: %+v", ev)
		}
	}

	// 2. Codex PermissionRequest with no PTY target and no follow-up hook -> transitions to waiting_permission after grace.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cx-nopty", CWD: t.TempDir(), State: "working",
	})
	_ = drainEvents()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "PermissionRequest", RawID: "cx-nopty", State: "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash", "detail": "rm -rf /tmp/x"},
	})
	deadline := time.Now().Add(2 * time.Second)
	sawNoPtyEvent := false
	for time.Now().Before(deadline) {
		d.mu.Lock()
		st := d.sessions["cx-nopty"].state
		for _, f := range d.out {
			if f.Type == "event" && f.Event != nil && f.Event.Session.RawID == "cx-nopty" &&
				f.Event.EventKind == agents.EventStateUpdate && f.Event.Session.State == "waiting_permission" {
				sawNoPtyEvent = true
				break
			}
		}
		d.mu.Unlock()
		if st == "waiting_permission" && sawNoPtyEvent {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.mu.Lock()
	noPtyTS := cloneTrackedSession(d.sessions["cx-nopty"])
	d.mu.Unlock()
	if noPtyTS.state != "waiting_permission" || noPtyTS.pendingAction["action_id"] == "" {
		t.Fatalf("expected cx-nopty waiting_permission with monotonic action_id, got state=%q pending=%+v", noPtyTS.state, noPtyTS.pendingAction)
	}
	if !sawNoPtyEvent {
		t.Fatal("expected EventStateUpdate waiting_permission for cx-nopty after grace")
	}
	_ = drainEvents()

	// 3. Codex PermissionRequest with Rex PTY target whose captured screen has no approval prompt -> stays working.
	screenMu.Lock()
	captureScreen = "running tests...\n"
	screenMu.Unlock()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cx-pty-clear",
		CWD: t.TempDir(), RexSession: "codex-clear", RexBlock: "blk-clear", State: "working",
	})
	_ = drainEvents()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "PermissionRequest", RawID: "cx-pty-clear", State: "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash", "detail": "go test ./..."},
	})
	time.Sleep(140 * time.Millisecond)
	d.mu.Lock()
	ptyClearState := d.sessions["cx-pty-clear"].state
	d.mu.Unlock()
	if ptyClearState != "working" {
		t.Fatalf("expected cx-pty-clear to remain working when PTY shows no prompt, got %q", ptyClearState)
	}
	for _, ev := range drainEvents() {
		if ev.Session.RawID == "cx-pty-clear" && ev.Session.State == "waiting_permission" {
			t.Fatalf("unexpected waiting_permission event when PTY shows no prompt: %+v", ev)
		}
	}

	// 4. Codex PermissionRequest with Rex PTY target showing approval menu -> transitions to waiting_permission.
	screenMu.Lock()
	captureScreen = "Allow command?\n1. Yes, proceed\n2. Don't ask again"
	screenMu.Unlock()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cx-pty-prompt",
		CWD: t.TempDir(), RexSession: "codex-prompt", RexBlock: "blk-prompt", State: "working",
	})
	_ = drainEvents()
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex", Backend: agents.BackendRex, Event: "PermissionRequest", RawID: "cx-pty-prompt", State: "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash", "detail": "git push"},
	})
	deadline = time.Now().Add(2 * time.Second)
	sawPtyPromptEvent := false
	for time.Now().Before(deadline) {
		d.mu.Lock()
		st := d.sessions["cx-pty-prompt"].state
		for _, f := range d.out {
			if f.Type == "event" && f.Event != nil && f.Event.Session.RawID == "cx-pty-prompt" &&
				f.Event.EventKind == agents.EventStateUpdate && f.Event.Session.State == "waiting_permission" {
				sawPtyPromptEvent = true
				break
			}
		}
		d.mu.Unlock()
		if st == "waiting_permission" && sawPtyPromptEvent {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.mu.Lock()
	ptyPromptState := d.sessions["cx-pty-prompt"].state
	d.mu.Unlock()
	if ptyPromptState != "waiting_permission" || !sawPtyPromptEvent {
		t.Fatalf("expected cx-pty-prompt waiting_permission event when PTY shows approval menu, got state=%q event=%v", ptyPromptState, sawPtyPromptEvent)
	}

	// 5. Claude PermissionRequest is NOT debounced -> immediately transitions to waiting_permission.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-imm", CWD: t.TempDir(), State: "working",
	})
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "PermissionRequest", RawID: "cl-imm", State: "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash", "detail": "rm -rf /tmp/y"},
	})
	d.mu.Lock()
	clState := d.sessions["cl-imm"].state
	d.mu.Unlock()
	if clState != "waiting_permission" {
		t.Fatalf("expected Claude PermissionRequest to transition immediately, got %q", clState)
	}
}

func TestSpawnMissingDirectoryReturnsNotFound(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	d, err := New(Opts{Device: "laptop", APIURL: "http://127.0.0.1:0", ProbeProvidersFn: agents.DefaultProviderProfiles})
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(agents.NodeSpawnParams{
		Harness: "codex", Backend: agents.BackendRex, Name: "missing-repo", RepoPath: filepath.Join(t.TempDir(), "absent"),
	})
	if err != nil {
		t.Fatal(err)
	}
	resp := d.dispatchRPC(t.Context(), agents.RPCRequest{Method: agents.RPCNodeSpawn, Params: params})
	if resp.ErrorStatus != http.StatusNotFound || !strings.Contains(resp.Error, "directory does not exist") {
		t.Fatalf("expected pre-launch directory failure, got %+v", resp)
	}
}
