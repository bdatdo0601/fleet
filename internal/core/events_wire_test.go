package core

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

type captureNodeConn struct {
	broker    *agents.NodeBroker
	mu        sync.Mutex
	frames    []agents.NodeFrame
	followUps []agents.NodeFollowUpParams
}

func (c *captureNodeConn) WriteText(data []byte) error {
	var f agents.NodeFrame
	if err := json.Unmarshal(data, &f); err == nil {
		c.mu.Lock()
		c.frames = append(c.frames, f)
		c.mu.Unlock()
		if f.Type == "rpc_req" && f.RPCReq != nil {
			go func(req agents.RPCRequest) {
				if req.Method == agents.RPCNodeFollowUp {
					var p agents.NodeFollowUpParams
					_ = json.Unmarshal(req.Params, &p)
					c.mu.Lock()
					c.followUps = append(c.followUps, p)
					c.mu.Unlock()
				}
				c.broker.HandleRPCResponse(agents.RPCResponse{
					ID:     req.ID,
					Result: json.RawMessage(`{"accepted":true,"via":"rex","mode":"wake_idle"}`),
				})
			}(*f.RPCReq)
		}
	}
	return nil
}

func (c *captureNodeConn) Close() error { return nil }

func (c *captureNodeConn) waitCondition(t *testing.T, label string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		ok := fn()
		c.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t.Fatalf("timed out waiting for %s: frames=%d followUps=%d (%+v)", label, len(c.frames), len(c.followUps), c.frames)
}

func TestSetTagsAndPeerWatchDeliveryAndPeersDelta(t *testing.T) {
	f, _, _ := newTestFleet(t)

	// 1. SetTags validates and persists on lighthouse/device row.
	if _, err := f.SetTags("lighthouse", []string{"Home", "Build", "home"}); err != nil {
		t.Fatalf("SetTags failed: %v", err)
	}
	if _, err := f.SetTags("lighthouse", []string{"bad/tag"}); err == nil {
		t.Fatal("expected SetTags to reject invalid tag")
	}
	devs, err := f.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) == 0 || len(devs[0].Tags) != 2 || devs[0].Tags[0] != "build" || devs[0].Tags[1] != "home" {
		t.Fatalf("expected persisted sorted tags [build home], got %+v", devs)
	}

	// Register two nodes: watcher-capable rex node ("studio") and fallback app node ("laptop").
	studioConn := &captureNodeConn{broker: f.Broker}
	f.Broker.Register("studio", studioConn, agents.NodeHello{
		Device:    "studio",
		Providers: agents.DefaultProviderProfiles(),
	})
	// laptop supports only Antigravity app (no remote follow-up) -> triggers peer_inbox fallback.
	laptopProfiles := []agents.ProviderProfile{{
		Provider:       "claude",
		Backend:        agents.BackendApp,
		Available:      true,
		FollowUpIdle:   agents.CapabilityRule{Supported: false},
		QueueWhileBusy: agents.CapabilityRule{Supported: false},
	}}
	laptopConn := &captureNodeConn{broker: f.Broker}
	f.Broker.Register("laptop", laptopConn, agents.NodeHello{
		Device:    "laptop",
		Providers: laptopProfiles,
	})

	// Register watcher sessions + target session.
	rexProf := agents.ProfileFor("codex", agents.BackendRex)
	rexProf.Available = true
	watcherRex, err := f.Agents.ApplyNodeEvent("studio", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "codex", Backend: agents.BackendRex, RawID: "watcher-rex-1",
			Name: "watcher-rex", ExplicitName: true, State: "idle",
			Capabilities: agents.ComputeEffectiveCapabilities(rexProf, true, ""),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	watcherApp, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude", Backend: agents.BackendApp, RawID: "watcher-app-1",
			Name: "watcher-app", ExplicitName: true, State: "working",
			Capabilities: agents.EffectiveCapabilities{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	targetSess, err := f.Agents.ApplyNodeEvent("studio", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude", Backend: agents.BackendRex, RawID: "target-1",
			Name: "build-worker", ExplicitName: true, State: "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  "studio",
		WatcherSession: watcherRex.SessionID,
		Target:         targetSess.SessionID,
		Events:         []string{"idle"},
		Once:           true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  "laptop",
		WatcherSession: watcherApp.SessionID,
		Target:         targetSess.SessionID,
		Events:         []string{"idle"},
		Once:           true,
	}); err != nil {
		t.Fatal(err)
	}

	// Transition target-1 -> idle: must broadcast peers_delta, deliver follow_up to studio rex watcher,
	// and fall back to peer_inbox for laptop app watcher.
	if _, err := f.Agents.ApplyNodeEvent("studio", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude", Backend: agents.BackendRex, RawID: "target-1",
			Name: "build-worker", ExplicitName: true, State: "idle",
			LastDigest: &agents.TurnDigest{FinalAssistant: "Tests all pass"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	studioConn.waitCondition(t, "studio peers_delta + follow_up", func() bool {
		hasPeers := false
		for _, fr := range studioConn.frames {
			if fr.Type == "peers_delta" && fr.PeersDelta != nil {
				hasPeers = true
			}
		}
		return hasPeers && len(studioConn.followUps) == 1
	})
	if studioConn.followUps[0].FullRawID != "watcher-rex-1" || !strings.Contains(studioConn.followUps[0].Message, "Watched claude session") {
		t.Fatalf("unexpected direct peer watch follow-up: %+v", studioConn.followUps[0])
	}

	laptopConn.waitCondition(t, "laptop peer_inbox", func() bool {
		for _, fr := range laptopConn.frames {
			if fr.Type == "peer_inbox" && fr.PeerInbox != nil && fr.PeerInbox.TargetSession == watcherApp.SessionID {
				return true
			}
		}
		return false
	})
}
