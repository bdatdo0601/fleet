package node

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

type mockCodexTransport struct {
	inCh   chan []byte
	outCh  chan []byte
	closed chan struct{}
	once   sync.Once
}

func newMockCodexTransport() *mockCodexTransport {
	return &mockCodexTransport{
		inCh:   make(chan []byte, 32),
		outCh:  make(chan []byte, 32),
		closed: make(chan struct{}),
	}
}

func (m *mockCodexTransport) ReadText(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.closed:
		return nil, io.EOF
	case b := <-m.inCh:
		return b, nil
	}
}

func (m *mockCodexTransport) WriteText(data []byte) error {
	select {
	case <-m.closed:
		return io.ErrClosedPipe
	case m.outCh <- append([]byte(nil), data...):
		return nil
	}
}

func (m *mockCodexTransport) Close() error {
	m.once.Do(func() { close(m.closed) })
	return nil
}

func TestCodexAppServerStreamApproveSteerAndResolveElsewhere(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		CodexBin:            "/bin/echo",
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		DisableStreamTailer: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	threadID := "th-codex-1"
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "codex",
		Backend: "rex",
		Event:   "SessionStart",
		RawID:   threadID,
		CWD:     t.TempDir(),
		State:   "working",
	})

	mt := newMockCodexTransport()
	d.codexAS.dialFn = func(_ context.Context) (codexTransport, error) { return mt, nil }

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = d.codexAS.runOnce(ctx) }()

	// Server side handles initialize & thread/loaded/list.
	for range 3 {
		raw := <-mt.outCh
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		switch req["method"] {
		case "initialize":
			b, _ := json.Marshal(map[string]any{"id": req["id"], "result": map[string]any{"userAgent": "codex-test"}})
			mt.inCh <- b
		case "thread/loaded/list":
			b, _ := json.Marshal(map[string]any{"id": req["id"], "result": map[string]any{"data": []string{threadID}}})
			mt.inCh <- b
		}
	}

	// Push turn/started, turn/plan/updated, and item/agentMessage/delta.
	mt.inCh <- []byte(`{"method":"turn/started","params":{"threadId":"th-codex-1","turnId":"turn-9"}}`)
	mt.inCh <- []byte(`{"method":"turn/plan/updated","params":{"threadId":"th-codex-1","turnId":"turn-9","explanation":"Running test suite","plan":[{"step":"Patch file","status":"completed"},{"step":"Run go test","status":"inProgress"}]}}`)
	mt.inCh <- []byte(`{"method":"item/agentMessage/delta","params":{"threadId":"th-codex-1","delta":"Checking driver tests..."}}`)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		lp := d.sessions[threadID].snapshotLiveProgressLocked()
		d.mu.Unlock()
		if lp != nil && lp.Phase == "Running test suite" && strings.Contains(lp.RecentText, "Checking driver tests") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	d.mu.Lock()
	tsSnap := d.toSnapshot(d.sessions[threadID])
	d.mu.Unlock()
	if tsSnap.LiveProgress == nil || len(tsSnap.LiveProgress.Steps) != 2 {
		t.Fatalf("expected live progress with 2 steps, got %+v", tsSnap.LiveProgress)
	}
	if !tsSnap.Capabilities.SteerMidTurn.OK || tsSnap.Capabilities.RemoteApprove.Via != "codex_app_server" {
		t.Fatalf("expected codex_app_server steer & remote_approve capabilities, got %+v", tsSnap.Capabilities)
	}

	// Steer mid-turn via app-server.
	fuDone := make(chan struct {
		res agents.NodeFollowUpResult
		err *agents.CapabilityError
	}, 1)
	go func() {
		res, capErr := d.deliverFollowUp(ctx, agents.NodeFollowUpParams{
			SessionID: "laptop:codex:" + threadID,
			Harness:   "codex",
			Backend:   "rex",
			FullRawID: threadID,
			Message:   "focus on driver_test",
			Mode:      agents.FollowUpSteer,
		})
		fuDone <- struct {
			res agents.NodeFollowUpResult
			err *agents.CapabilityError
		}{res, capErr}
	}()
	steerRaw := <-mt.outCh
	var steerReq map[string]any
	_ = json.Unmarshal(steerRaw, &steerReq)
	if steerReq["method"] != "turn/steer" {
		t.Fatalf("expected turn/steer RPC, got %s", string(steerRaw))
	}
	bAck, _ := json.Marshal(map[string]any{"id": steerReq["id"], "result": map[string]any{"turnId": "turn-9"}})
	mt.inCh <- bAck
	fuRes := <-fuDone
	if fuRes.err != nil || !fuRes.res.Accepted || fuRes.res.Via != "codex_app_server" {
		t.Fatalf("expected accepted codex_app_server steer, got res=%+v err=%+v", fuRes.res, fuRes.err)
	}

	// Server sends command execution approval request -> transitions to waiting_permission.
	mt.inCh <- []byte(`{"id":42,"method":"item/commandExecution/requestApproval","params":{"threadId":"th-codex-1","command":"go test ./internal/node/..."}}`)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		st := d.sessions[threadID].state
		pa := d.sessions[threadID].pendingAction
		d.mu.Unlock()
		if st == "waiting_permission" && pa["action_id"] == "codex-as:42" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	respRes, respErr := d.deliverRespondPending(ctx, agents.NodeRespondPendingParams{
		SessionID: "laptop:codex:" + threadID,
		Harness:   "codex",
		Backend:   "rex",
		FullRawID: threadID,
		ActionID:  "codex-as:42",
		Decision:  agents.DecisionApprove,
	})
	if respErr != nil || !respRes.Accepted || respRes.Via != "codex_app_server" {
		t.Fatalf("expected codex_app_server approval success, got res=%+v err=%+v", respRes, respErr)
	}
	replyRaw := <-mt.outCh
	if !strings.Contains(string(replyRaw), `"decision":"accept"`) || !strings.Contains(string(replyRaw), `"id":42`) {
		t.Fatalf("unexpected codex approval RPC payload: %s", string(replyRaw))
	}

	// Simulate second request resolved locally in Codex UI via serverRequest/resolved -> clears waiting state.
	mt.inCh <- []byte(`{"id":43,"method":"item/fileChange/requestApproval","params":{"threadId":"th-codex-1","reason":"Write foo.go"}}`)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		st := d.sessions[threadID].state
		d.mu.Unlock()
		if st == "waiting_permission" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mt.inCh <- []byte(`{"method":"serverRequest/resolved","params":{"threadId":"th-codex-1","requestId":43}}`)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		st := d.sessions[threadID].state
		d.mu.Unlock()
		if st == "working" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	_, staleErr := d.deliverRespondPending(ctx, agents.NodeRespondPendingParams{
		SessionID: "laptop:codex:" + threadID,
		Harness:   "codex",
		Backend:   "rex",
		FullRawID: threadID,
		ActionID:  "codex-as:43",
		Decision:  agents.DecisionApprove,
	})
	if staleErr == nil || staleErr.Code != agents.ErrCodeActionResolved {
		t.Fatalf("expected action_already_resolved after local resolution, got %+v", staleErr)
	}
}

func TestClaudePTYFallbackApprovalAndStandaloneDisabled(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	var sentCmds [][]string
	captureScreen := "Allow Bash(go test ./...)?\n❯ 1. Yes\n  2. Yes, and don't ask again this session\n  3. No\n"

	d, err := New(Opts{
		Device:           "laptop",
		APIURL:           "http://127.0.0.1:7443",
		ProbeProvidersFn: agents.DefaultProviderProfiles,
		ProbeSocketFn:    func(string) bool { return false },
		RunCmdFn: func(_ context.Context, cmd []string) (int, string) {
			sentCmds = append(sentCmds, cmd)
			return 0, ""
		},
		RunCaptureCmdFn: func(_ context.Context, _ []string) (string, string, int) {
			return captureScreen, "", 0
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Standalone Claude session disables stream, follow-up, and remote approve.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendStandalone,
		Event:   "SessionStart",
		RawID:   "cl-standalone",
		CWD:     t.TempDir(),
		State:   "idle",
	})
	d.mu.Lock()
	stCaps := d.toSnapshot(d.sessions["cl-standalone"]).Capabilities
	d.mu.Unlock()
	if stCaps.LiveStream.OK || stCaps.FollowUpIdle.OK || stCaps.QueueWhileBusy.OK || stCaps.RemoteApprove.OK {
		t.Fatalf("expected standalone claude capabilities disabled, got %+v", stCaps)
	}
	if _, capErr := d.deliverFollowUp(t.Context(), agents.NodeFollowUpParams{
		SessionID: "laptop:claude:cl-standalone",
		Harness:   "claude",
		Backend:   agents.BackendStandalone,
		FullRawID: "cl-standalone",
		Message:   "hi",
		Mode:      agents.FollowUpWakeIdle,
	}); capErr == nil || capErr.Code != agents.ErrCodeCapabilityUnsupported {
		t.Fatalf("expected capability_unsupported for standalone claude, got %+v", capErr)
	}

	// 2. Rex Claude session without UDS falls back to Rex PTY when idle, and approves via verified Rex PTY.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendRex,
		Event:      "Stop",
		RawID:      "cl-rex",
		CWD:        t.TempDir(),
		State:      "idle",
		RexSession: "claude-work",
		RexBlock:   "blk-1",
	})
	fuRes, fuErr := d.deliverFollowUp(t.Context(), agents.NodeFollowUpParams{
		SessionID: "laptop:claude:cl-rex",
		Harness:   "claude",
		Backend:   agents.BackendRex,
		FullRawID: "cl-rex",
		Message:   "run tests",
		Mode:      agents.FollowUpWakeIdle,
	})
	if fuErr != nil || !fuRes.Accepted || fuRes.Via != "rex_pty" {
		t.Fatalf("expected rex_pty idle fallback, got res=%+v err=%+v", fuRes, fuErr)
	}

	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:       "claude",
		Backend:       agents.BackendRex,
		Event:         "PermissionRequest",
		RawID:         "cl-rex",
		State:         "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "Bash", "detail": "go test ./..."},
	})
	d.mu.Lock()
	actID := d.sessions["cl-rex"].pendingAction["action_id"]
	d.mu.Unlock()
	if actID == "" {
		t.Fatal("expected monotonic action_id on hook waiting_permission")
	}
	respRes, respErr := d.deliverRespondPending(t.Context(), agents.NodeRespondPendingParams{
		SessionID: "laptop:claude:cl-rex",
		Harness:   "claude",
		Backend:   agents.BackendRex,
		FullRawID: "cl-rex",
		ActionID:  actID,
		Decision:  agents.DecisionApprove,
	})
	if respErr != nil || !respRes.Accepted || respRes.Via != "rex_pty" {
		t.Fatalf("expected rex_pty approval, got res=%+v err=%+v", respRes, respErr)
	}
	if len(sentCmds) < 4 {
		t.Fatalf("expected rex send + send-key commands, got %+v", sentCmds)
	}

	// 3. Antigravity app does not support remote_approve.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:       "antigravity",
		Backend:       agents.BackendApp,
		Event:         "PreToolUse",
		RawID:         "agy-app-1",
		State:         "waiting_permission",
		PendingAction: map[string]string{"kind": "permission", "tool": "ask_permission", "detail": "rm -rf /tmp/x"},
	})
	_, agyErr := d.deliverRespondPending(t.Context(), agents.NodeRespondPendingParams{
		SessionID: "laptop:agy:agy-app-1",
		Harness:   "antigravity",
		Backend:   agents.BackendApp,
		FullRawID: "agy-app-1",
		Decision:  agents.DecisionApprove,
	})
	if agyErr == nil || agyErr.Code != agents.ErrCodeCapabilityUnsupported {
		t.Fatalf("expected capability_unsupported for agy:app remote_approve, got %+v", agyErr)
	}
}

func TestClaudePTYTailAndCustomAnswerOption(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	var sentCmds [][]string
	captureScreen := ""

	d, err := New(Opts{
		Device:              "mbpppf2",
		APIURL:              "http://127.0.0.1:7443",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		ProbeSocketFn:       func(string) bool { return false },
		RunCmdFn: func(_ context.Context, cmd []string) (int, string) {
			sentCmds = append(sentCmds, cmd)
			return 0, ""
		},
		RunCaptureCmdFn: func(_ context.Context, _ []string) (string, string, int) {
			return captureScreen, "", 0
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Stale prompt lines >40 lines up in scrollback must not trigger false-positive prompt detection.
	var staleLines []string
	staleLines = append(staleLines, "Allow git push? [y/n]")
	for range 50 {
		staleLines = append(staleLines, "building target...")
	}
	staleLines = append(staleLines, "done")
	captureScreen = strings.Join(staleLines, "\n")

	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendRex,
		Event:      "PermissionRequest",
		RawID:      "cl-tail",
		CWD:        t.TempDir(),
		RexSession: "claude-work",
		RexBlock:   "blk-1",
		State:      "waiting_permission",
		PendingAction: map[string]string{
			"kind":   "permission",
			"tool":   "Bash",
			"detail": "git push",
		},
	})
	_, tailErr := d.deliverRespondPending(t.Context(), agents.NodeRespondPendingParams{
		SessionID: "mbpppf2:claude:cl-tail",
		Harness:   "claude",
		Backend:   agents.BackendRex,
		FullRawID: "cl-tail",
		Decision:  agents.DecisionApprove,
	})
	if tailErr == nil || tailErr.Code != agents.ErrCodeActionResolved {
		t.Fatalf("expected action_already_resolved when prompt is >40 lines above tail, got %+v", tailErr)
	}

	// 2. Free-text answer on Claude AskUserQuestion menu selects "Type something." option first, then sends answer + enter.
	captureScreen = strings.Join([]string{
		"How should we review the last commit?",
		"❯ 1. Run local review",
		"  2. Push with SKIP_REVIEW_PR",
		"  3. Type something.",
	}, "\n")
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "claude",
		Backend: agents.BackendRex,
		Event:   "PreToolUse",
		RawID:   "cl-tail",
		State:   "waiting_question",
		PendingAction: map[string]string{
			"kind":    "question",
			"tool":    "AskUserQuestion",
			"detail":  "How should we review the last commit?",
			"options": `["Run local review","Push with SKIP_REVIEW_PR"]`,
		},
	})
	d.mu.Lock()
	qActionID := d.sessions["cl-tail"].pendingAction["action_id"]
	d.mu.Unlock()

	sentCmds = nil
	res, respErr := d.deliverRespondPending(t.Context(), agents.NodeRespondPendingParams{
		SessionID: "mbpppf2:claude:cl-tail",
		Harness:   "claude",
		Backend:   agents.BackendRex,
		FullRawID: "cl-tail",
		ActionID:  qActionID,
		Decision:  agents.DecisionAnswer,
		Answer:    "Use codex review",
	})
	if respErr != nil || !res.Accepted || res.Via != "rex_pty" {
		t.Fatalf("expected rex_pty answer delivery, got res=%+v err=%+v", res, respErr)
	}
	wantCmds := [][]string{
		{"rex", "send", "-s", "claude-work", "-b", "blk-1", "3"},
		{"rex", "send", "-s", "claude-work", "-b", "blk-1", "Use codex review"},
		{"rex", "send-key", "-s", "claude-work", "-b", "blk-1", "enter"},
	}
	if len(sentCmds) != len(wantCmds) {
		t.Fatalf("expected %d rex commands, got %+v", len(wantCmds), sentCmds)
	}
	for i := range wantCmds {
		if strings.Join(sentCmds[i], "\x00") != strings.Join(wantCmds[i], "\x00") {
			t.Fatalf("cmd[%d] = %+v, want %+v", i, sentCmds[i], wantCmds[i])
		}
	}
}

func TestRespondPendingStaleStateReconciliation(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	captureScreen := "all done\n$ "

	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		ProbeSocketFn:       func(string) bool { return false },
		RunCaptureCmdFn: func(_ context.Context, _ []string) (string, string, int) {
			return captureScreen, "", 0
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.openOutbox()

	drainOutboxEvents := func() []agents.NodeEventPush {
		d.mu.Lock()
		defer d.mu.Unlock()
		var evs []agents.NodeEventPush
		for _, f := range d.out {
			if f.Type == "event" && f.Event != nil {
				evs = append(evs, *f.Event)
			}
		}
		d.out = nil
		return evs
	}
	_ = drainOutboxEvents()

	// 1. Stale prompt missing from PTY screen clears waiting state and enqueues state_update.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendRex,
		Event:      "PermissionRequest",
		RawID:      "cl-stale",
		CWD:        t.TempDir(),
		RexSession: "claude-work",
		RexBlock:   "blk-1",
		State:      "waiting_permission",
		PendingAction: map[string]string{
			"kind":   "permission",
			"tool":   "Bash",
			"detail": "ls",
		},
	})
	_ = drainOutboxEvents()

	d.mu.Lock()
	actID := d.sessions["cl-stale"].pendingAction["action_id"]
	d.mu.Unlock()

	_, staleScreenErr := d.deliverRespondPending(t.Context(), agents.NodeRespondPendingParams{
		SessionID: "laptop:claude:cl-stale",
		Harness:   "claude",
		Backend:   agents.BackendRex,
		FullRawID: "cl-stale",
		ActionID:  actID,
		Decision:  agents.DecisionApprove,
	})
	if staleScreenErr == nil || staleScreenErr.Code != agents.ErrCodeActionResolved {
		t.Fatalf("expected action_already_resolved when screen has no prompt, got %+v", staleScreenErr)
	}
	d.mu.Lock()
	curState := d.sessions["cl-stale"].state
	curPA := d.sessions["cl-stale"].pendingAction
	d.mu.Unlock()
	if curState != "working" || len(curPA) != 0 {
		t.Fatalf("expected stale waiting prompt cleared to working, got state=%q pending=%+v", curState, curPA)
	}
	evs := drainOutboxEvents()
	if len(evs) == 0 || evs[len(evs)-1].EventKind != agents.EventStateUpdate || evs[len(evs)-1].Session.State != "working" {
		t.Fatalf("expected enqueued working state_update on stale prompt clear, got %+v", evs)
	}

	// 2. Non-waiting session enqueues state_update reconciliation event.
	d.mu.Lock()
	d.sessions["cl-stale"].state = "idle"
	d.mu.Unlock()
	_, nonWaitErr := d.deliverRespondPending(t.Context(), agents.NodeRespondPendingParams{
		SessionID: "laptop:claude:cl-stale",
		Harness:   "claude",
		Backend:   agents.BackendRex,
		FullRawID: "cl-stale",
		Decision:  agents.DecisionApprove,
	})
	if nonWaitErr == nil || nonWaitErr.Code != agents.ErrCodeActionResolved {
		t.Fatalf("expected action_already_resolved for idle session, got %+v", nonWaitErr)
	}
	evs = drainOutboxEvents()
	if len(evs) == 0 || evs[len(evs)-1].EventKind != agents.EventStateUpdate || evs[len(evs)-1].Session.State != "idle" {
		t.Fatalf("expected enqueued idle state_update, got %+v", evs)
	}

	// 3. Untracked session enqueues closed (reconciled_missing) event.
	_, missingErr := d.deliverRespondPending(t.Context(), agents.NodeRespondPendingParams{
		SessionID: "laptop:claude:cl-gone",
		Harness:   "claude",
		Backend:   agents.BackendRex,
		FullRawID: "cl-gone",
		Decision:  agents.DecisionApprove,
	})
	if missingErr == nil || missingErr.Code != agents.ErrCodeActionResolved {
		t.Fatalf("expected action_already_resolved for untracked session, got %+v", missingErr)
	}
	evs = drainOutboxEvents()
	if len(evs) == 0 || evs[len(evs)-1].Session.State != "closed" || evs[len(evs)-1].Session.CloseReason != "reconciled_missing" {
		t.Fatalf("expected closed/reconciled_missing state_update, got %+v", evs)
	}
}
