package core

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestSpawnPerKeyLockDoesNotSerializeDistinctSpawns(t *testing.T) {
	f, _ := setupTwoNodeSpawnFleet(t)

	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	f.Broker.Register("laptop", &fakeCoreNodeConn{
		broker: f.Broker,
		handler: func(req agents.RPCRequest) agents.RPCResponse {
			var p agents.NodeSpawnParams
			_ = json.Unmarshal(req.Params, &p)
			if p.Name == "slow-task" {
				close(slowStarted)
				<-releaseSlow
			}
			res, _ := json.Marshal(agents.NodeSpawnResult{
				Backend: p.Backend,
				RawID:   "raw-" + p.Name,
				Name:    p.Name,
			})
			return agents.RPCResponse{Result: res}
		},
	}, agents.NodeHello{Device: "laptop", Providers: agents.DefaultProviderProfiles()})

	var wg sync.WaitGroup
	var slowErr error
	wg.Go(func() {
		_, slowErr = f.SpawnAgent(t.Context(), InternalAdminCaller(), SpawnAgentRequest{
			Harness:  "codex",
			Device:   "laptop",
			Name:     "slow-task",
			RepoPath: "~/workspace/a",
		})
	})
	<-slowStarted

	start := time.Now()
	fastRes, fastErr := f.SpawnAgent(t.Context(), InternalAdminCaller(), SpawnAgentRequest{
		Harness:  "codex",
		Device:   "laptop",
		Name:     "fast-task",
		RepoPath: "~/workspace/b",
	})
	elapsed := time.Since(start)
	close(releaseSlow)
	wg.Wait()

	if slowErr != nil || fastErr != nil {
		t.Fatalf("SpawnAgent failed: slow=%v fast=%v", slowErr, fastErr)
	}
	if fastRes.SessionName != "fast-task" || elapsed > time.Second {
		t.Fatalf("distinct spawn blocked on slow-task (elapsed=%v, res=%+v)", elapsed, fastRes)
	}

	f.spawnLocksMu.Lock()
	remaining := len(f.spawnLocks)
	f.spawnLocksMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected refcounted spawnLocks cleaned up, got %d entries", remaining)
	}
}

func TestManagedDeviceCannotHijackOrKillOtherDeviceSessions(t *testing.T) {
	f, tmp := setupTwoNodeSpawnFleet(t)
	_, evePub := makeKeypair(t, tmp, "eve")
	if _, err := f.Approve(ApproveOpts{
		Name: "eve", Pubkey: evePub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}
	eveCaller := &registry.Device{Name: "eve", Grp: "managed"}

	var mu sync.Mutex
	closedCalls := map[string][]agents.NodeCloseParams{}
	for _, dev := range []string{"workstation", "eve"} {
		d := dev
		f.Broker.Register(d, &fakeCoreNodeConn{
			broker: f.Broker,
			handler: func(req agents.RPCRequest) agents.RPCResponse {
				switch req.Method {
				case agents.RPCNodeClose:
					var p agents.NodeCloseParams
					_ = json.Unmarshal(req.Params, &p)
					mu.Lock()
					closedCalls[d] = append(closedCalls[d], p)
					mu.Unlock()
					return agents.RPCResponse{Result: json.RawMessage(`{"ok":true}`)}
				case agents.RPCNodeSpawn:
					var p agents.NodeSpawnParams
					_ = json.Unmarshal(req.Params, &p)
					res, _ := json.Marshal(agents.NodeSpawnResult{
						Backend: p.Backend,
						RawID:   "raw-" + d + "-" + p.Name,
						Name:    p.Name,
						Session: &agents.SessionSnapshot{
							Harness: p.Harness, Backend: p.Backend, RawID: "raw-" + d + "-" + p.Name,
							CWD: p.RepoPath, Name: p.Name, ExplicitName: true, State: "working",
						},
					})
					return agents.RPCResponse{Result: res}
				default:
					return agents.RPCResponse{}
				}
			},
		}, agents.NodeHello{Device: d, Providers: agents.DefaultProviderProfiles()})
	}

	// Existing session on workstation named "shared-task".
	wsSess, err := f.Agents.ApplyNodeEvent("workstation", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "codex", Backend: agents.BackendRex, RawID: "ws-shared-1",
			Name: "shared-task", ExplicitName: true, State: "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Managed device eve spawning "shared-task" on eve must not dedup onto, 403 on, or close workstation's session.
	eveRes, err := f.SpawnAgent(context.Background(), eveCaller, SpawnAgentRequest{
		DedupeKey: "eve:spawn-1",
		Harness:   "codex",
		Device:    "eve",
		Name:      "shared-task",
		RepoPath:  "~/workspace/eve",
	})
	if err != nil {
		t.Fatalf("eve SpawnAgent failed: %v", err)
	}
	if eveRes.TargetDevice != "eve" || eveRes.Deduplicated {
		t.Fatalf("expected fresh launch on eve, got %+v", eveRes)
	}
	time.Sleep(50 * time.Millisecond)

	// ReconcileDuplicateSpawn triggered for either device must not close workstation's session.
	f.ReconcileDuplicateSpawn(t.Context(), *eveRes.Session)
	f.ReconcileDuplicateSpawn(t.Context(), wsSess)
	time.Sleep(50 * time.Millisecond)

	wsAfter, _ := f.Agents.GetSession(wsSess.SessionID)
	if wsAfter.State == "closed" {
		t.Fatalf("workstation session was wrongly closed by eve spawn/reconcile: %+v", wsAfter)
	}

	// 2. Pending receipt pinned to workstation cannot be hijacked by eve before workstation lands.
	if err := f.Agents.RecordPendingSpawnDedup("admin:pend-ws", "", agents.SpawnReceipt{
		TargetDevice:   "workstation",
		Harness:        "codex",
		Backend:        agents.BackendRex,
		SessionName:    "ws-only-task",
		AllowedDevices: []string{"workstation"},
	}); err != nil {
		t.Fatal(err)
	}
	eveImpostor, err := f.Agents.ApplyNodeEvent("eve", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "codex", Backend: agents.BackendRex, RawID: "eve-imp-1",
			Name: "ws-only-task", ExplicitName: true, State: "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.ReconcileDuplicateSpawn(t.Context(), eveImpostor)

	rec, err := f.Agents.LookupSpawnDedup("admin:pend-ws", "")
	if err != nil || rec == nil {
		t.Fatalf("LookupSpawnDedup failed: rec=%+v err=%v", rec, err)
	}
	if rec.TargetDevice != "workstation" || !rec.Pending || rec.SessionID != "" {
		t.Fatalf("eve hijacked pending workstation receipt: %+v", rec)
	}

	mu.Lock()
	wsClosed := len(closedCalls["workstation"])
	mu.Unlock()
	if wsClosed != 0 {
		t.Fatalf("expected 0 RPCNodeClose calls on workstation, got %d", wsClosed)
	}
}
