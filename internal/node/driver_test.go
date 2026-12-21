package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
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
		Device:               "laptop",
		CodexPermissionGrace: 20 * time.Millisecond,
		APIURL:               "http://127.0.0.1:7443",
		CodexBin:             "/bin/echo",
		ProbeProvidersFn:     agents.DefaultProviderProfiles,
		DisableStreamTailer:  true,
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

	// Server side handles initialize, thread/loaded/list, and handshake thread/resume.
	for range 4 {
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
		case "thread/resume":
			b, _ := json.Marshal(map[string]any{"id": req["id"], "result": map[string]any{"thread": map[string]any{"id": threadID, "turns": []any{}}}})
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
		Device:              "workstation",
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
		SessionID: "workstation:claude:cl-tail",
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
		SessionID: "workstation:claude:cl-tail",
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

func TestAntigravityFollowUpInjectsLSEnvAndMulticallArgs(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "127.0.0.1:9999")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "stale-env-csrf")

	tmpDir := t.TempDir()
	recordPath := filepath.Join(tmpDir, "agentapi-calls.jsonl")
	fakeAgentAPI := filepath.Join(tmpDir, "agentapi")
	script := `#!/bin/sh
if [ -z "$ANTIGRAVITY_LS_ADDRESS" ] || [ -z "$ANTIGRAVITY_CSRF_TOKEN" ]; then
  echo '{"error":"ANTIGRAVITY_LS_ADDRESS is not set"}' >&2
  exit 1
fi
flat=$(printf '%s' "$*" | tr '\n' ' ')
printf '%s|%s|%s\n' "$ANTIGRAVITY_LS_ADDRESS" "$ANTIGRAVITY_CSRF_TOKEN" "$flat" >> "` + recordPath + `"
`
	if err := os.WriteFile(fakeAgentAPI, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	stateDir := filepath.Join(tmpDir, "state")
	hubAddr := "127.0.0.1:51317"
	hubCSRF := "live-hub-csrf"
	var hubErr error

	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		StateDir:            stateDir,
		AgentAPIBin:         fakeAgentAPI,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		DiscoverAgyHubFn: func() (string, string, error) {
			return hubAddr, hubCSRF, hubErr
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. antigravity:app prefers live DiscoverAgyHubFn over stale process & hook env.
	appID := "11111111-1111-1111-1111-111111111111"
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:      "antigravity",
		Backend:      agents.BackendApp,
		Event:        "Stop",
		RawID:        appID,
		CWD:          tmpDir,
		State:        "idle",
		AgyLSAddress: "127.0.0.1:11111",
		AgyCSRFToken: "stale-hook-csrf",
	})
	res, capErr := d.deliverFollowUp(t.Context(), agents.NodeFollowUpParams{
		SessionID: "laptop:antigravity:" + appID,
		Harness:   "antigravity",
		Backend:   agents.BackendApp,
		FullRawID: appID,
		Message:   "check app",
		Mode:      agents.FollowUpWakeIdle,
	})
	if capErr != nil || !res.Accepted || res.Via != "agentapi" {
		t.Fatalf("expected app follow-up accepted via agentapi, got res=%+v err=%+v", res, capErr)
	}

	// 2. antigravity:rex prefers hook-captured LS env and persists across restart.
	rexID := "22222222-2222-2222-2222-222222222222"
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:      "antigravity",
		Backend:      agents.BackendRex,
		Event:        "Stop",
		RawID:        rexID,
		CWD:          tmpDir,
		State:        "idle",
		AgyLSAddress: "127.0.0.1:42424",
		AgyCSRFToken: "rex-hook-csrf",
	})
	d.persistSessions()

	dRestarted, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		StateDir:            stateDir,
		AgentAPIBin:         fakeAgentAPI,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		DiscoverAgyHubFn: func() (string, string, error) {
			return hubAddr, hubCSRF, hubErr
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	dRestarted.loadPersistedSessions()

	res, capErr = dRestarted.deliverFollowUp(t.Context(), agents.NodeFollowUpParams{
		SessionID: "laptop:antigravity:" + rexID,
		Harness:   "antigravity",
		Backend:   agents.BackendRex,
		FullRawID: rexID,
		Message:   "check rex",
		Mode:      agents.FollowUpWakeIdle,
	})
	if capErr != nil || !res.Accepted || res.Via != "agentapi" {
		t.Fatalf("expected rex follow-up accepted via agentapi after restart, got res=%+v err=%+v", res, capErr)
	}

	// 3. antigravity:rex without hook-captured LS env falls back to DiscoverAgyHubFn.
	rexFallbackID := "33333333-3333-3333-3333-333333333333"
	dRestarted.ProcessHook(t.Context(), HookEnvelope{
		Harness: "antigravity",
		Backend: agents.BackendRex,
		Event:   "Stop",
		RawID:   rexFallbackID,
		CWD:     tmpDir,
		State:   "idle",
	})
	res, capErr = dRestarted.deliverFollowUp(t.Context(), agents.NodeFollowUpParams{
		SessionID: "laptop:antigravity:" + rexFallbackID,
		Harness:   "antigravity",
		Backend:   agents.BackendRex,
		FullRawID: rexFallbackID,
		Message:   "check rex fallback",
		Mode:      agents.FollowUpWakeIdle,
	})
	if capErr != nil || !res.Accepted {
		t.Fatalf("expected rex fallback follow-up accepted, got res=%+v err=%+v", res, capErr)
	}

	rawRec, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawRec)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 agentapi invocations, got %d:\n%s", len(lines), string(rawRec))
	}
	if !strings.HasPrefix(lines[0], "127.0.0.1:51317|live-hub-csrf|send-message ") {
		t.Fatalf("expected app follow-up to use live hub env, got %q", lines[0])
	}
	if !strings.Contains(lines[0], "check app") || !strings.Contains(lines[0], "hidden system message") || !strings.Contains(lines[0], "Briefly acknowledge") {
		t.Fatalf("expected app follow-up text and visible ack hint, got %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "127.0.0.1:42424|rex-hook-csrf|send-message ") {
		t.Fatalf("expected rex follow-up to use persisted hook env, got %q", lines[1])
	}
	if !strings.HasPrefix(lines[2], "127.0.0.1:51317|live-hub-csrf|send-message ") {
		t.Fatalf("expected rex fallback to use hub env, got %q", lines[2])
	}

	// 4. When hub, hook, and env are all unavailable, return capability_unavailable cleanly.
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "")
	hubAddr, hubCSRF, hubErr = "", "", errors.New("antigravity app is not running")
	noHookID := "44444444-4444-4444-4444-444444444444"
	_, missingErr := dRestarted.deliverFollowUp(t.Context(), agents.NodeFollowUpParams{
		SessionID: "laptop:antigravity:" + noHookID,
		Harness:   "antigravity",
		Backend:   agents.BackendApp,
		FullRawID: noHookID,
		Message:   "should fail",
		Mode:      agents.FollowUpWakeIdle,
	})
	if missingErr == nil || missingErr.Code != agents.ErrCodeCapabilityUnavailable || !strings.Contains(missingErr.Reason, "antigravity app is not running") {
		t.Fatalf("expected capability_unavailable with hub error reason, got %+v", missingErr)
	}

	// 5. Verify multicall subcommand insertion for language_server / agy / ANTIGRAVITY_AGENTAPI_EXE.
	t.Setenv("ANTIGRAVITY_AGENTAPI_EXE", "/opt/agy/ls-bin")
	if got := agentAPICommandArgs("/Applications/Antigravity.app/Contents/Resources/bin/language_server", "send-message", "id", "hi"); !slices.Equal(got, []string{"/Applications/Antigravity.app/Contents/Resources/bin/language_server", "agentapi", "send-message", "id", "hi"}) {
		t.Fatalf("unexpected language_server args: %v", got)
	}
	if got := agentAPICommandArgs("/usr/local/bin/language_server_macos_arm", "send-message", "id", "hi"); !slices.Equal(got, []string{"/usr/local/bin/language_server_macos_arm", "agentapi", "send-message", "id", "hi"}) {
		t.Fatalf("unexpected language_server_macos_arm args: %v", got)
	}
	if got := agentAPICommandArgs("/Users/alice/.local/bin/agy", "send-message", "id", "hi"); !slices.Equal(got, []string{"/Users/alice/.local/bin/agy", "agentapi", "send-message", "id", "hi"}) {
		t.Fatalf("unexpected agy args: %v", got)
	}
	if got := agentAPICommandArgs("/opt/agy/ls-bin", "send-message", "id", "hi"); !slices.Equal(got, []string{"/opt/agy/ls-bin", "agentapi", "send-message", "id", "hi"}) {
		t.Fatalf("unexpected ANTIGRAVITY_AGENTAPI_EXE args: %v", got)
	}
	if got := agentAPICommandArgs("/Users/alice/.gemini/antigravity/bin/agentapi", "send-message", "id", "hi"); !slices.Equal(got, []string{"/Users/alice/.gemini/antigravity/bin/agentapi", "send-message", "id", "hi"}) {
		t.Fatalf("unexpected wrapper agentapi args: %v", got)
	}
	if got := agentAPICommandArgs("/bin/echo", "send-message", "id", "hi"); !slices.Equal(got, []string{"/bin/echo", "send-message", "id", "hi"}) {
		t.Fatalf("unexpected /bin/echo args: %v", got)
	}
}

func TestExtractClaudeRemoteURLAndReconcileCapture(t *testing.T) {
	rawANSI := "\x1b[32mRemote Control active\x1b[0m\r\nConnect: \x1b]8;;https://claude.ai/code/session_01AbC_9z\x07https://claude.ai/code/session_01AbC_9z\x1b]8;;\x07\r\n"
	if got := extractClaudeRemoteURL(rawANSI); got != "https://claude.ai/code/session_01AbC_9z" {
		t.Fatalf("expected extracted session URL, got %q", got)
	}
	if got := extractClaudeRemoteURL("http://claude.ai/code/session_123 https://evil.example/session_123"); got != "" {
		t.Fatalf("expected non-claude-https URLs ignored, got %q", got)
	}

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	stateDir := t.TempDir()
	pid := os.Getpid()
	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		StateDir:            stateDir,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		PIDAliveFn: func(p int) bool {
			return p == pid
		},
		RunCaptureCmdFn: func(_ context.Context, cmd []string) (string, string, int) {
			if len(cmd) >= 2 && cmd[0] == "rex" && cmd[1] == "capture" {
				return "\x1b[1mSession:\x1b[0m https://claude.ai/code/session_live42\n", "", 0
			}
			return "", "", 1
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendRex,
		Event:      "UserPromptSubmit",
		RawID:      "cl-rc-1",
		PID:        &pid,
		CWD:        "/tmp/repo",
		State:      "working",
		RexSession: "claude-rc",
		RexBlock:   "blk-rc",
	})

	d.Reconcile(t.Context())

	d.mu.Lock()
	ts := d.sessions["cl-rc-1"]
	snap := d.toSnapshot(ts)
	d.mu.Unlock()
	if snap.RemoteURL != "https://claude.ai/code/session_live42" || snap.RexSession != "claude-rc" || snap.RexBlock != "blk-rc" {
		t.Fatalf("unexpected reconciled snapshot metadata: %+v", snap)
	}

	// Restart daemon from stateDir and verify remote_url + rex metadata round-trip.
	d2, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		StateDir:            stateDir,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	d2.mu.Lock()
	restored := d2.sessions["cl-rc-1"]
	d2.mu.Unlock()
	if restored == nil || restored.remoteURL != "https://claude.ai/code/session_live42" || restored.rexSession != "claude-rc" || restored.rexBlock != "blk-rc" {
		t.Fatalf("expected remote_url and rex metadata restored from state.json, got %+v", restored)
	}
}

func TestExtractAndProbeAntigravityRemoteURL(t *testing.T) {
	convID := "74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc"
	otherConvID := "11111111-2222-3333-4444-555555555555"

	rawANSI := "\x1b[32mRemote control on for this session.\x1b[0m\r\nOpen https://antigravity.google/r/cli-inst-1. on another device\r\n"
	if got := extractAntigravityRemoteURL(rawANSI, convID); got != "https://antigravity.google.com/r/cli-inst-1?p=c%2F"+convID {
		t.Fatalf("unexpected extracted antigravity remote URL: %q", got)
	}
	if got := extractAntigravityRemoteURL("Open https://antigravity.google.com/r/cli-inst-1?p=c%2F"+otherConvID, convID); got != "https://antigravity.google.com/r/cli-inst-1?p=c%2F"+otherConvID {
		t.Fatalf("expected existing ?p= param preserved, got %q", got)
	}
	if got := extractAntigravityRemoteURL("https://evil.example/r/cli-inst-1 http://antigravity.google.com/r/cli-inst-1", convID); got != "" {
		t.Fatalf("expected invalid antigravity URLs ignored, got %q", got)
	}

	homeDir := t.TempDir()
	appDir := filepath.Join(homeDir, ".gemini", "antigravity")
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stateUUID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	if err := os.WriteFile(filepath.Join(appDir, "antigravity_state.pbtxt"), []byte(`installation_uuid: "`+stateUUID+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("FLEET_AGY_APP_DATA_DIR", appDir)

	stateDir := t.TempDir()
	rpcEnabled := true
	rpcErr := error(nil)
	hubCalls := 0
	var capturedLSAddr string
	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		StateDir:            stateDir,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		PIDAliveFn:          func(int) bool { return true },
		CheckAgyStatusFn:    func(string) (session.AgyConversationStatus, error) { return session.AgyConversationStatus{}, nil },
		DiscoverAgyHubFn: func() (string, string, error) {
			hubCalls++
			return "127.0.0.1:50120", "hub-csrf", nil
		},
		FetchAgyRemoteControlInfoFn: func(_ context.Context, lsAddr, _ string) (session.AgyRemoteControlInfo, error) {
			capturedLSAddr = lsAddr
			if rpcErr != nil {
				return session.AgyRemoteControlInfo{}, rpcErr
			}
			return session.AgyRemoteControlInfo{
				Enabled:         rpcEnabled,
				InstanceID:      "48240b1a-b4c3-41a0-b83f-3c251283c63d-v2",
				CompanionOrigin: "https://antigravity.google",
			}, nil
		},
		RunCaptureCmdFn: func(_ context.Context, cmd []string) (string, string, int) {
			if len(cmd) >= 2 && cmd[0] == "rex" && cmd[1] == "capture" {
				return "Open https://antigravity.google/r/rex-inst-99 on another device\n", "", 0
			}
			if len(cmd) >= 2 && cmd[0] == "tmux" && cmd[1] == "capture-pane" {
				return "Open https://antigravity.google.com/r/tmux-inst-77 on another device\n", "", 0
			}
			return "", "", 1
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. antigravity:app enabled RPC -> normalized antigravity.google.com URL with conversation UUID.
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness: "antigravity",
		Backend: agents.BackendApp,
		Event:   "SessionStart",
		RawID:   convID,
		CWD:     "/tmp/repo",
		State:   "working",
	})
	d.mu.Lock()
	appSnap := d.toSnapshot(d.sessions[convID])
	d.mu.Unlock()
	wantApp := "https://antigravity.google.com/r/48240b1a-b4c3-41a0-b83f-3c251283c63d-v2?p=c%2F" + convID
	if appSnap.RemoteURL != wantApp {
		t.Fatalf("expected antigravity:app remote_url %q, got %q", wantApp, appSnap.RemoteURL)
	}

	// 2. antigravity:app explicitly disabled RPC must NOT fall back to antigravity_state.pbtxt.
	rpcEnabled = false
	disabledID := "22222222-3333-4444-8555-666666666666"
	if got := d.probeAntigravityRemoteURL(t.Context(), &trackedSession{harness: "antigravity", backend: agents.BackendApp, rawID: disabledID}); got != "" {
		t.Fatalf("expected empty remote_url when RPC disabled, got %q", got)
	}

	// 3. antigravity:app RPC failure falls back to antigravity_state.pbtxt <uuid>-v2.
	rpcErr = errors.New("rpc unavailable")
	wantFallback := "https://antigravity.google.com/r/" + stateUUID + "-v2?p=c%2F" + disabledID
	if got := d.probeAntigravityRemoteURL(t.Context(), &trackedSession{harness: "antigravity", backend: agents.BackendApp, rawID: disabledID}); got != wantFallback {
		t.Fatalf("expected state fallback %q on RPC failure, got %q", wantFallback, got)
	}

	// 4. antigravity:rex uses hook-captured LS address without calling DiscoverAgyHubFn.
	rpcErr = nil
	rpcEnabled = true
	hubCalls = 0
	rexLSID := "33333333-4444-4555-8666-777777777777"
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:      "antigravity",
		Backend:      agents.BackendRex,
		Event:        "SessionStart",
		RawID:        rexLSID,
		CWD:          "/tmp/repo",
		State:        "working",
		AgyLSAddress: "127.0.0.1:61234",
		AgyCSRFToken: "cli-csrf",
		RexSession:   "agy-rc",
		RexBlock:     "blk-1",
	})
	if hubCalls != 0 || capturedLSAddr != "127.0.0.1:61234" {
		t.Fatalf("expected antigravity:rex to use hook LS address only (hubCalls=%d, lsAddr=%q)", hubCalls, capturedLSAddr)
	}

	// 5. antigravity:rex falls back to PTY capture and upgrades bare /r/<id> with ?p=c%2F<uuid>.
	rpcErr = errors.New("cli ls rpc down")
	rexPTYID := "44444444-5555-4666-8777-888888888888"
	if got := d.probeAntigravityRemoteURL(t.Context(), &trackedSession{
		harness:    "antigravity",
		backend:    agents.BackendRex,
		rawID:      rexPTYID,
		rexSession: "agy-pty",
		rexBlock:   "blk-2",
	}); got != "https://antigravity.google.com/r/rex-inst-99?p=c%2F"+rexPTYID {
		t.Fatalf("expected rex PTY capture URL, got %q", got)
	}

	// 6. antigravity:tmux PTY capture.
	tmuxID := "55555555-6666-4777-8888-999999999999"
	if got := d.probeAntigravityRemoteURL(t.Context(), &trackedSession{
		harness:  "antigravity",
		backend:  agents.BackendTmux,
		rawID:    tmuxID,
		tmuxPane: "%9",
	}); got != "https://antigravity.google.com/r/tmux-inst-77?p=c%2F"+tmuxID {
		t.Fatalf("expected tmux PTY capture URL, got %q", got)
	}

	// 7. Restart round-trip + bare URL upgrade on reconcile.
	d2, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		StateDir:            stateDir,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		CheckAgyStatusFn:    func(string) (session.AgyConversationStatus, error) { return session.AgyConversationStatus{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	d2.mu.Lock()
	restored := d2.sessions[convID]
	d2.mu.Unlock()
	if restored == nil || restored.remoteURL != wantApp {
		t.Fatalf("expected antigravity remote_url persisted across restart, got %+v", restored)
	}

	// 8. pid-* placeholder coalescing preserves remoteURL and upgrades with conversation UUID.
	pid := os.Getpid()
	dstID := "66666666-7777-4888-8999-000000000000"
	d2.mu.Lock()
	d2.sessions["pid-42"] = &trackedSession{
		harness:   "antigravity",
		backend:   agents.BackendRex,
		rawID:     "pid-42",
		pid:       &pid,
		remoteURL: "https://antigravity.google/r/rex-bare",
		artifacts: map[string]agents.ArtifactInfo{},
	}
	dst := &trackedSession{
		harness:   "antigravity",
		backend:   agents.BackendRex,
		rawID:     dstID,
		pid:       &pid,
		artifacts: map[string]agents.ArtifactInfo{},
	}
	d2.sessions[dstID] = dst
	d2.coalescePIDPlaceholdersLocked(dst, &pid, "")
	carried := dst.remoteURL
	d2.mu.Unlock()
	if carried != "https://antigravity.google/r/rex-bare" {
		t.Fatalf("expected coalescing to preserve placeholder remoteURL, got %q", carried)
	}
	d2.reconcileOne(t.Context(), dstID)
	d2.mu.Lock()
	upgraded := d2.sessions[dstID].remoteURL
	d2.mu.Unlock()
	if upgraded != "https://antigravity.google.com/r/rex-bare?p=c%2F"+dstID {
		t.Fatalf("expected reconcile to upgrade bare remoteURL with UUID, got %q", upgraded)
	}
}

func TestCodexDisconnectClearsStateAndTruncatesOptionsJSON(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	mt := newMockCodexTransport()
	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	client := newCodexAppServerClient(d, "")
	client.dialFn = func(context.Context) (codexTransport, error) { return mt, nil }

	go func() {
		raw := <-mt.outCh
		var req codexRPCMsg
		if json.Unmarshal(raw, &req) == nil && req.Method == "initialize" {
			idRaw, _ := json.Marshal(req.ID)
			mt.inCh <- []byte(`{"id":` + string(idRaw) + `,"result":{"userAgent":"codex-test"}}`)
		}
		client.mu.Lock()
		client.loadedThreads["th-1"] = true
		client.subscribedThreads["th-1"] = true
		client.ephemeralThreads["eph-1"] = true
		client.activeTurns["th-1"] = "turn-1"
		client.agentTextBuf["turn-1"] = "partial"
		client.pending["act-1"] = codexPendingReq{ActionID: "act-1"}
		client.mu.Unlock()
		_ = mt.Close()
	}()

	_ = client.runOnce(t.Context())
	client.mu.Lock()
	if len(client.loadedThreads) != 0 || len(client.subscribedThreads) != 0 || len(client.ephemeralThreads) != 0 || len(client.activeTurns) != 0 || len(client.agentTextBuf) != 0 || len(client.pending) != 0 {
		t.Fatalf("expected codex maps cleared on disconnect: threads=%d sub=%d eph=%d turns=%d buf=%d pending=%d",
			len(client.loadedThreads), len(client.subscribedThreads), len(client.ephemeralThreads), len(client.activeTurns), len(client.agentTextBuf), len(client.pending))
	}
	client.mu.Unlock()

	var manyOpts []any
	for i := range 50 {
		manyOpts = append(manyOpts, map[string]any{"label": strings.Repeat("opt", 10) + string(rune('A'+i%26))})
	}
	optsJSON := extractCodexQuestionOptions([]any{map[string]any{"options": manyOpts}})
	if len(optsJSON) == 0 || !json.Valid([]byte(optsJSON)) {
		t.Fatalf("expected valid truncated options JSON, got %q", optsJSON)
	}
	oversized := []any{map[string]any{"options": []any{map[string]any{"label": strings.Repeat("🚀", 900)}}}}
	singleJSON := extractCodexQuestionOptions(oversized)
	if len(singleJSON) == 0 || !json.Valid([]byte(singleJSON)) {
		t.Fatalf("expected valid single-item truncated options JSON, got %q", singleJSON)
	}
}

func TestPTYTmuxSendKeysDashSeparatorAndWaitingPrompt(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	var cmds [][]string
	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		RunCmdFn: func(_ context.Context, cmd []string) (int, string) {
			cmds = append(cmds, cmd)
			return 0, ""
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.sendPTYText(t.Context(), ptyTarget{backend: agents.BackendTmux, pane: "%5"}, "-rf"); err != nil {
		t.Fatalf("sendPTYText tmux failed: %v", err)
	}
	want := []string{"tmux", "send-keys", "-t", "%5", "-l", "--", "-rf"}
	if len(cmds) != 1 || !slices.Equal(cmds[0], want) {
		t.Fatalf("expected %v, got %v", want, cmds)
	}

	if looksLikeWaitingPrompt("Build 1.0 completed; yes/no? allow later or cancel.\n❯\n$ ") {
		t.Fatal("ordinary shell/build output must not match looksLikeWaitingPrompt")
	}
	if !looksLikeWaitingPrompt("Allow Bash(ls)?\n❯ 1. Yes\n  2. No\n") {
		t.Fatal("numbered permission menu should match looksLikeWaitingPrompt")
	}
	if !looksLikeWaitingPrompt("Continue? [y/n]") {
		t.Fatal("[y/n] prompt should match looksLikeWaitingPrompt")
	}
}

func TestCodexAppServerSubscribesOnStatusActiveAndSkipsEphemeral(t *testing.T) {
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

	const threadID = "th-sub-1"
	const helperID = "th-helper-1"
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

	// Initial handshake: initialize + initialized + thread/loaded/list (empty).
	for range 3 {
		raw := <-mt.outCh
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		switch req["method"] {
		case "initialize":
			b, _ := json.Marshal(map[string]any{"id": req["id"], "result": map[string]any{"userAgent": "codex-test"}})
			mt.inCh <- b
		case "thread/loaded/list":
			b, _ := json.Marshal(map[string]any{"id": req["id"], "result": map[string]any{"data": []any{}}})
			mt.inCh <- b
		}
	}

	// 1. Ephemeral helper thread must NOT trigger thread/resume.
	mt.inCh <- []byte(`{"method":"thread/started","params":{"thread":{"id":"` + helperID + `","ephemeral":true}}}`)
	mt.inCh <- []byte(`{"method":"thread/status/changed","params":{"threadId":"` + helperID + `","status":{"type":"active"}}}`)

	// 2. Real non-ephemeral thread transitions active -> observer subscribes via thread/resume and learns active turnId.
	mt.inCh <- []byte(`{"method":"thread/started","params":{"thread":{"id":"` + threadID + `","ephemeral":false}}}`)
	mt.inCh <- []byte(`{"method":"thread/status/changed","params":{"threadId":"` + threadID + `","status":{"type":"active"}}}`)

	var resumeReq map[string]any
	select {
	case raw := <-mt.outCh:
		_ = json.Unmarshal(raw, &resumeReq)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for thread/resume subscription request")
	}
	if resumeReq["method"] != "thread/resume" {
		t.Fatalf("expected thread/resume, got %v", resumeReq)
	}
	paramsMap, _ := resumeReq["params"].(map[string]any)
	if paramsMap["threadId"] != threadID {
		t.Fatalf("expected thread/resume for %s (not helper), got %v", threadID, paramsMap)
	}
	bResume, _ := json.Marshal(map[string]any{
		"id": resumeReq["id"],
		"result": map[string]any{
			"thread": map[string]any{
				"id": threadID,
				"turns": []any{
					map[string]any{"id": "turn-old", "status": "completed"},
					map[string]any{"id": "turn-live", "status": "inProgress"},
				},
			},
		},
	})
	mt.inCh <- bResume

	deadline := time.Now().Add(2 * time.Second)
	var snap agents.SessionSnapshot
	for time.Now().Before(deadline) {
		d.mu.Lock()
		snap = d.toSnapshot(d.sessions[threadID])
		d.mu.Unlock()
		if snap.Capabilities.SteerMidTurn.OK && d.codexAS.activeTurnID(threadID) == "turn-live" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !snap.Capabilities.SteerMidTurn.OK || d.codexAS.activeTurnID(threadID) != "turn-live" {
		t.Fatalf("expected SteerMidTurn.OK and active turn-live from thread/resume, got caps=%+v turn=%q",
			snap.Capabilities.SteerMidTurn, d.codexAS.activeTurnID(threadID))
	}

	// Verify turn/steer uses turn-live even without turn/started notification.
	steerErrCh := make(chan *agents.CapabilityError, 1)
	go func() {
		_, capErr := d.deliverFollowUp(ctx, agents.NodeFollowUpParams{
			SessionID: "laptop:codex:" + threadID,
			Harness:   "codex",
			Backend:   "rex",
			FullRawID: threadID,
			Message:   "steer now",
			Mode:      agents.FollowUpSteer,
		})
		steerErrCh <- capErr
	}()
	steerRaw := <-mt.outCh
	var steerReq map[string]any
	_ = json.Unmarshal(steerRaw, &steerReq)
	if steerReq["method"] != "turn/steer" {
		t.Fatalf("expected turn/steer, got %s", string(steerRaw))
	}
	steerParams, _ := steerReq["params"].(map[string]any)
	if steerParams["expectedTurnId"] != "turn-live" {
		t.Fatalf("expected expectedTurnId=turn-live, got %v", steerParams)
	}
	bSteer, _ := json.Marshal(map[string]any{"id": steerReq["id"], "result": map[string]any{"turnId": "turn-live"}})
	mt.inCh <- bSteer
	if capErr := <-steerErrCh; capErr != nil {
		t.Fatalf("unexpected steer error: %+v", capErr)
	}

	// 3. thread/status/changed -> notLoaded clears subscription & steer capability.
	mt.inCh <- []byte(`{"method":"thread/status/changed","params":{"threadId":"` + threadID + `","status":{"type":"notLoaded"}}}`)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !d.codexAS.isThreadLoaded(threadID) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	d.mu.Lock()
	afterSnap := d.toSnapshot(d.sessions[threadID])
	d.mu.Unlock()
	if afterSnap.Capabilities.SteerMidTurn.OK {
		t.Fatalf("expected SteerMidTurn.OK=false after notLoaded, got %+v", afterSnap.Capabilities.SteerMidTurn)
	}
}
