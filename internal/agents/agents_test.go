package agents

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockNodeConn struct {
	mu      sync.Mutex
	sent    [][]byte
	handler func(req RPCRequest) RPCResponse
	broker  *NodeBroker
}

func (m *mockNodeConn) WriteText(data []byte) error {
	m.mu.Lock()
	m.sent = append(m.sent, append([]byte(nil), data...))
	h := m.handler
	b := m.broker
	m.mu.Unlock()

	var f NodeFrame
	if json.Unmarshal(data, &f) == nil && f.Type == "rpc_req" && f.RPCReq != nil && h != nil && b != nil {
		go func(req RPCRequest) {
			resp := h(req)
			resp.ID = req.ID
			b.HandleRPCResponse(resp)
		}(*f.RPCReq)
	}
	return nil
}

func (m *mockNodeConn) Close() error { return nil }

func openTestHub(t *testing.T) *Hub {
	t.Helper()
	hub, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	return hub
}

func TestOpenDropsLegacyV1TablesOnCutover(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "agents.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE agent_messages (id INTEGER PRIMARY KEY); CREATE TABLE agent_jobs (id TEXT PRIMARY KEY);`)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	hub, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open v2: %v", err)
	}
	defer func() { _ = hub.Close() }()

	var legacyCount int
	if err := hub.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('agent_messages', 'agent_jobs')`).Scan(&legacyCount); err != nil {
		t.Fatal(err)
	}
	if legacyCount != 0 {
		t.Fatalf("expected legacy v1 tables dropped, found %d", legacyCount)
	}
}

func TestCapabilitiesAndTypedErrors(t *testing.T) {
	profs := DefaultProviderProfiles()
	back, capErr := ResolveSpawnBackend("laptop", "claude", BackendAuto, profs)
	if capErr != nil || back != BackendRex {
		t.Fatalf("claude auto backend: got (%q, %v), want rex", back, capErr)
	}
	back, capErr = ResolveSpawnBackend("lighthouse", "agy", BackendAuto, profs)
	if capErr != nil || back != BackendApp {
		t.Fatalf("agy auto backend: got (%q, %v), want app", back, capErr)
	}
	_, capErr = ResolveSpawnBackend("laptop", "claude", BackendApp, profs)
	if capErr == nil || capErr.Code != ErrCodeCapabilityUnsupported {
		t.Fatalf("expected capability_unsupported for claude:app, got %+v", capErr)
	}

	// Claude dynamic UDS probe unavailable -> fail fast with capability_unavailable.
	claudeUnavail := Session{
		SessionID:    "laptop:claude:abc123",
		Device:       "laptop",
		Harness:      "claude",
		Backend:      BackendRex,
		State:        "idle",
		Capabilities: ComputeEffectiveCapabilities(ProfileFor("claude", BackendRex), false, "UDS socket missing"),
	}
	if err := EvaluateFollowUpCapability(claudeUnavail, FollowUpWakeIdle); err == nil || err.Code != ErrCodeCapabilityUnavailable {
		t.Fatalf("expected capability_unavailable for idle claude without UDS, got %+v", err)
	}

	// Claude with UDS live -> allowed for wake_idle, rejected for steer_mid_turn.
	claudeLive := claudeUnavail
	claudeLive.Capabilities = ComputeEffectiveCapabilities(ProfileFor("claude", BackendRex), true, "")
	if err := EvaluateFollowUpCapability(claudeLive, FollowUpWakeIdle); err != nil {
		t.Fatalf("expected wake_idle allowed with live UDS, got %v", err)
	}
	if err := EvaluateFollowUpCapability(claudeLive, FollowUpSteer); err == nil || err.Code != ErrCodeCapabilityUnsupported {
		t.Fatalf("expected steer unsupported, got %+v", err)
	}

	// Waiting permission -> session_blocked with pending_action.
	blocked := claudeLive
	blocked.State = "waiting_permission"
	blocked.PendingAction = map[string]string{"kind": "permission", "tool": "Bash"}
	if err := EvaluateFollowUpCapability(blocked, FollowUpWakeIdle); err == nil || err.Code != ErrCodeSessionBlocked || err.PendingAction["tool"] != "Bash" {
		t.Fatalf("expected session_blocked with pending_action, got %+v", err)
	}
}

func TestSessionLifecycleDigestArtifactsNotesAndAskWait(t *testing.T) {
	hub := openTestHub(t)

	if err := hub.UpsertNode(NodeHello{
		Device:    "lighthouse",
		Version:   "0.2.0",
		Commit:    "abc1234",
		Providers: DefaultProviderProfiles(),
	}, true); err != nil {
		t.Fatalf("UpsertNode: %v", err)
	}

	sess, err := hub.ApplyNodeEvent("lighthouse", NodeEventPush{
		Session: SessionSnapshot{
			Harness:      "agy",
			Backend:      BackendApp,
			RawID:        "conv-111122223333",
			CWD:          "/Users/alice/fleet",
			Repo:         "fleet",
			Branch:       "main",
			Name:         "fleet-work",
			ExplicitName: true,
			State:        "working",
			Capabilities: ComputeEffectiveCapabilities(ProfileFor("agy", BackendApp), true, ""),
			Artifacts: []ArtifactInfo{
				{Path: "implementation_plan.md", Kind: "plan", Title: "Plan", SizeBytes: 420},
			},
		},
		EventKind: EventPlanUpdate,
		Summary:   "Updated implementation_plan.md",
	})
	if err != nil {
		t.Fatalf("ApplyNodeEvent: %v", err)
	}
	if sess.SessionID != "lighthouse:antigravity:conv-1111222" {
		t.Fatalf("unexpected session_id: %s", sess.SessionID)
	}

	note, err := hub.AddSessionNote("lighthouse/fleet-work", "assistant:general", "Focus on clean cut-over")
	if err != nil || note.SessionID != sess.SessionID {
		t.Fatalf("AddSessionNote: %+v err=%v", note, err)
	}

	// WaitForNextTurnDigest resolves as soon as the next idle TurnDigest arrives.
	doneCh := make(chan Session, 1)
	go func() {
		got, timedOut, wErr := hub.WaitForNextTurnDigest(context.Background(), sess.SessionID, sess.TurnCount, 5*time.Second)
		if wErr != nil || timedOut {
			return
		}
		doneCh <- got
	}()
	time.Sleep(30 * time.Millisecond)

	_, err = hub.ApplyNodeEvent("lighthouse", NodeEventPush{
		Session: SessionSnapshot{
			Harness:    "agy",
			Backend:    BackendApp,
			RawID:      "conv-111122223333",
			State:      "idle",
			StopReason: "end_turn",
			LastDigest: &TurnDigest{
				TurnNumber:     1,
				StopReason:     "end_turn",
				FinalAssistant: "All tests pass.",
				FilesModified:  []string{"internal/agents/agents.go"},
				GitDiffStat:    "1 file changed, 42 insertions(+)",
			},
		},
		EventKind: EventTurnDigest,
		Summary:   "All tests pass.",
	})
	if err != nil {
		t.Fatalf("ApplyNodeEvent digest: %v", err)
	}

	select {
	case got := <-doneCh:
		if got.LastDigest == nil || got.LastDigest.FinalAssistant != "All tests pass." {
			t.Fatalf("unexpected digest reply: %+v", got.LastDigest)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for TurnDigest")
	}

	detail, err := hub.GetSessionDetail("fleet-work", 20)
	if err != nil {
		t.Fatalf("GetSessionDetail: %v", err)
	}
	if len(detail.Artifacts) != 1 || len(detail.Notes) != 1 || len(detail.Events) < 2 {
		t.Fatalf("unexpected detail: artifacts=%d notes=%d events=%d", len(detail.Artifacts), len(detail.Notes), len(detail.Events))
	}

	_, filtered, err := hub.ListSessionEvents("fleet-work", []string{EventPlanUpdate}, 10)
	if err != nil || len(filtered) != 1 || filtered[0].Kind != EventPlanUpdate {
		t.Fatalf("filtered events: %+v err=%v", filtered, err)
	}

	// Archiving in Agy UI closes session cleanly.
	closed, err := hub.ApplyNodeEvent("lighthouse", NodeEventPush{
		Session: SessionSnapshot{
			Harness:     "agy",
			Backend:     BackendApp,
			RawID:       "conv-111122223333",
			State:       "closed",
			CloseReason: "archived_in_ui",
		},
		EventKind: EventStateUpdate,
	})
	if err != nil || closed.State != "closed" || closed.CloseReason != "archived_in_ui" {
		t.Fatalf("expected archived_in_ui close, got %+v err=%v", closed, err)
	}
}

func TestNodeBrokerFailFastAndRPC(t *testing.T) {
	broker := NewNodeBroker()
	err := broker.Call(context.Background(), "laptop", RPCNodeSpawn, nil, nil)
	var capErr *CapabilityError
	ok := errors.As(err, &capErr)
	if !ok || capErr.Code != ErrCodeDeviceOffline {
		t.Fatalf("expected device_offline CapabilityError, got %T %v", err, err)
	}

	conn := &mockNodeConn{
		broker: broker,
		handler: func(_ RPCRequest) RPCResponse {
			res, _ := json.Marshal(NodeFollowUpResult{Accepted: true, Via: "agentapi", Mode: FollowUpWakeIdle})
			return RPCResponse{Result: res}
		},
	}
	broker.Register("lighthouse", conn, NodeHello{Device: "lighthouse", Providers: DefaultProviderProfiles()})

	var out NodeFollowUpResult
	if err := broker.Call(context.Background(), "lighthouse", RPCNodeFollowUp, NodeFollowUpParams{Message: "hi"}, &out); err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !out.Accepted || out.Via != "agentapi" {
		t.Fatalf("unexpected RPC result: %+v", out)
	}
}

func TestTouchDeviceSessionsOnlineSweepAndRecoveredErrors(t *testing.T) {
	hub := openTestHub(t)
	if err := hub.UpsertNode(NodeHello{Device: "laptop", Providers: DefaultProviderProfiles()}, true); err != nil {
		t.Fatal(err)
	}
	sess, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		Session: SessionSnapshot{
			Harness: "claude",
			Backend: BackendRex,
			RawID:   "raw-hb-1",
			Name:    "hb-task",
			State:   "working",
		},
		EventKind: EventStateUpdate,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Record a tool_error in turn 1, then complete turn 1 with a turn_digest.
	if _, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		Session: SessionSnapshot{
			Harness: "claude",
			Backend: BackendRex,
			RawID:   "raw-hb-1",
			State:   "working",
		},
		EventKind: EventToolError,
		Summary:   "jq: temporary error",
		Payload:   map[string]any{"turn_number": 1},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		Session: SessionSnapshot{
			Harness:    "claude",
			Backend:    BackendRex,
			RawID:      "raw-hb-1",
			State:      "idle",
			LastDigest: &TurnDigest{TurnNumber: 1, FinalAssistant: "All done."},
		},
		EventKind: EventTurnDigest,
	}); err != nil {
		t.Fatal(err)
	}

	_, evts, err := hub.ListSessionEvents(sess.SessionID, []string{EventToolError}, 10)
	if err != nil || len(evts) != 1 {
		t.Fatalf("expected 1 tool_error event, got %+v err=%v", evts, err)
	}
	if rec, _ := evts[0].Payload["recovered_in_completed_turn"].(bool); !rec {
		t.Fatalf("expected recovered_in_completed_turn=true, got %+v", evts[0].Payload)
	}
	detail, err := hub.GetSessionDetail(sess.SessionID, 20)
	if err != nil {
		t.Fatal(err)
	}
	var foundRecovered bool
	for _, ev := range detail.Events {
		if ev.Kind == EventToolError {
			foundRecovered, _ = ev.Payload["recovered_in_completed_turn"].(bool)
		}
	}
	if !foundRecovered {
		t.Fatalf("expected GetSessionDetail to annotate recovered tool_error")
	}

	// Age updated_at by 35 minutes (past AgentActiveSeconds=900, within AgentOnlineActiveSeconds=14400).
	oldTS := time.Now().UTC().Add(-35 * time.Minute).Format("2006-01-02T15:04:05+00:00")
	if _, err := hub.db.Exec("UPDATE sessions SET updated_at = ? WHERE session_id = ?", oldTS, sess.SessionID); err != nil {
		t.Fatal(err)
	}
	online := true
	hub.SetOnlineDevicesFn(func() map[string]bool {
		if online {
			return map[string]bool{"laptop": true}
		}
		return map[string]bool{}
	})
	hub.SweepStaleSessions(time.Now().UTC())
	stillAlive, err := hub.GetSession(sess.SessionID)
	if err != nil || stillAlive.State == "closed" {
		t.Fatalf("expected online device session to survive 35m sweep, got %+v err=%v", stillAlive, err)
	}

	// TouchDeviceSessions refreshes updated_at so even if device appears offline briefly, it stays live.
	if err := hub.TouchDeviceSessions("laptop", []string{"raw-hb-1"}); err != nil {
		t.Fatal(err)
	}
	online = false
	hub.SweepStaleSessions(time.Now().UTC())
	touched, err := hub.GetSession(sess.SessionID)
	if err != nil || touched.State == "closed" {
		t.Fatalf("expected touched session to stay live, got %+v err=%v", touched, err)
	}

	// Once offline and older than AgentIdleActiveSeconds (3600s), sweep closes it with stale_timeout;
	// a later snapshot revives it and clears close_reason.
	veryOldTS := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05+00:00")
	if _, err := hub.db.Exec("UPDATE sessions SET updated_at = ? WHERE session_id = ?", veryOldTS, sess.SessionID); err != nil {
		t.Fatal(err)
	}
	hub.SweepStaleSessions(time.Now().UTC())
	staleClosed, _ := hub.GetSession(sess.SessionID)
	if staleClosed.State != "closed" || staleClosed.CloseReason != "stale_timeout" {
		t.Fatalf("expected stale_timeout close, got %+v", staleClosed)
	}
	if err := hub.ApplyNodeSnapshot("laptop", NodeSnapshot{
		FullSync: true,
		Sessions: []SessionSnapshot{{
			Harness: "claude",
			Backend: BackendRex,
			RawID:   "raw-hb-1",
			State:   "working",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	revived, _ := hub.GetSession(sess.SessionID)
	if revived.State != "working" || revived.CloseReason != "" {
		t.Fatalf("expected stale_timeout session to revive with cleared close_reason, got %+v", revived)
	}
}

func TestWaitingProcessStateModelAndLiveness(t *testing.T) {
	if !IsValidState("waiting_process") {
		t.Fatal("expected IsValidState(\"waiting_process\") == true")
	}
	if IsWaitingState("waiting_process") {
		t.Fatal("expected IsWaitingState(\"waiting_process\") == false")
	}
	if !IsValidStateFilter("waiting_process") {
		t.Fatal("expected IsValidStateFilter(\"waiting_process\") == true")
	}

	hub := openTestHub(t)
	sess, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness:       "antigravity",
			Backend:       BackendApp,
			RawID:         "raw-wp-1",
			State:         "waiting_process",
			PendingAction: map[string]string{"kind": "process", "detail": "Waiting on background task"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sess.State != "waiting_process" || sess.PendingAction["kind"] != "process" || sess.WaitingSeconds == nil {
		t.Fatalf("unexpected waiting_process session: %+v", sess)
	}

	// waiting_process stays live for 3600s (same TTL as waiting/idle), even past 900s working TTL.
	oldTS := time.Now().UTC().Add(-20 * time.Minute).Format("2006-01-02T15:04:05+00:00")
	if _, err := hub.db.Exec("UPDATE sessions SET updated_at = ? WHERE session_id = ?", oldTS, sess.SessionID); err != nil {
		t.Fatal(err)
	}
	listed, err := hub.ListSessions("", "", "", "waiting_process", false)
	if err != nil || len(listed) != 1 || !listed[0].Live {
		t.Fatalf("expected waiting_process session live at 20m, got %+v err=%v", listed, err)
	}
	if waitingList, err := hub.ListSessions("", "", "", "waiting", false); err != nil || len(waitingList) != 0 {
		t.Fatalf("expected --state waiting not to match waiting_process, got %+v err=%v", waitingList, err)
	}
}

func TestRecordSessionFollowUp(t *testing.T) {
	hub := openTestHub(t)
	sess, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness: "antigravity",
			Backend: BackendApp,
			RawID:   "raw-fu-1",
			State:   "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev, err := hub.RecordSessionFollowUp(sess.SessionID, "assistant:general", "please include the ack", FollowUpWakeIdle, "agentapi")
	if err != nil {
		t.Fatalf("RecordSessionFollowUp failed: %v", err)
	}
	if ev.Kind != EventFollowUp || ev.SessionID != sess.SessionID {
		t.Fatalf("unexpected event: %+v", ev)
	}
	if !strings.Contains(ev.Summary, "from assistant:general (agentapi): please include the ack") {
		t.Fatalf("unexpected follow-up summary: %q", ev.Summary)
	}
	if ev.Payload["from"] != "assistant:general" || ev.Payload["mode"] != FollowUpWakeIdle || ev.Payload["via"] != "agentapi" || ev.Payload["preview"] != "please include the ack" {
		t.Fatalf("unexpected follow-up payload: %+v", ev.Payload)
	}

	_, evts, err := hub.ListSessionEvents(sess.SessionID, []string{EventFollowUp}, 10)
	if err != nil || len(evts) != 1 || evts[0].ID != ev.ID || evts[0].Kind != EventFollowUp {
		t.Fatalf("expected persisted EventFollowUp, got %+v err=%v", evts, err)
	}
}

func TestNodeBrokerFastFailsPendingRPCsOnDisconnect(t *testing.T) {
	broker := NewNodeBroker()

	// 1. Unregister detaching active conn fails pending RPCs immediately.
	conn1 := &mockNodeConn{broker: broker}
	broker.Register("laptop", conn1, NodeHello{Device: "laptop"})

	errCh1 := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		errCh1 <- broker.Call(ctx, "laptop", RPCNodeSpawn, NodeSpawnParams{Name: "s1"}, nil)
	}()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		broker.mu.Lock()
		nPending := len(broker.pending)
		broker.mu.Unlock()
		if nPending == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if !broker.Unregister("laptop", conn1) {
		t.Fatal("expected Unregister to return true")
	}
	select {
	case err := <-errCh1:
		var capErr *CapabilityError
		if !errors.As(err, &capErr) || capErr.Code != ErrCodeDeviceOffline {
			t.Fatalf("expected device_offline CapabilityError on Unregister, got %T %v", err, err)
		}
	case <-time.After(time.Second):
		t.Fatal("pending RPC blocked instead of fast-failing on Unregister")
	}

	// 2. Register replacing an older conn fails pending RPCs on the old conn without affecting new conn.
	conn2 := &mockNodeConn{broker: broker}
	broker.Register("laptop", conn2, NodeHello{Device: "laptop"})

	errCh2 := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		errCh2 <- broker.Call(ctx, "laptop", RPCNodeFollowUp, NodeFollowUpParams{Message: "hi"}, nil)
	}()

	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		broker.mu.Lock()
		nPending := len(broker.pending)
		broker.mu.Unlock()
		if nPending == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	conn3 := &mockNodeConn{
		broker: broker,
		handler: func(_ RPCRequest) RPCResponse {
			return RPCResponse{Result: json.RawMessage(`{"accepted":true,"via":"agentapi","mode":"wake_idle"}`)}
		},
	}
	broker.Register("laptop", conn3, NodeHello{Device: "laptop"})

	select {
	case err := <-errCh2:
		var capErr *CapabilityError
		if !errors.As(err, &capErr) || capErr.Code != ErrCodeDeviceOffline {
			t.Fatalf("expected device_offline CapabilityError on Register replacement, got %T %v", err, err)
		}
	case <-time.After(time.Second):
		t.Fatal("pending RPC blocked instead of fast-failing on Register replacement")
	}

	var out NodeFollowUpResult
	if err := broker.Call(context.Background(), "laptop", RPCNodeFollowUp, NodeFollowUpParams{Message: "ok"}, &out); err != nil {
		t.Fatalf("Call on replacement conn3 failed: %v", err)
	}
	if !out.Accepted {
		t.Fatalf("expected accepted response on conn3, got %+v", out)
	}
}
