package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func TestNodeWSProtocolV3FenceAndPeerInbox(t *testing.T) {
	t.Parallel()
	hub, err := agents.Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	f := &core.Fleet{
		Agents: hub,
		Broker: agents.NewNodeBroker(),
	}
	caller := &registry.Device{Name: "mac-v3", Profile: "work"}
	route := func(_ bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r, caller); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
			}
		}
	}

	mux := http.NewServeMux()
	var wsWG sync.WaitGroup
	registerNodeWSRouteWithConfig(mux, f, nil, route, nodeWSConfig{
		maxPreHello:     8,
		preHelloTimeout: 2 * time.Second,
		pingInterval:    10 * time.Second,
		pongTimeout:     10 * time.Second,
		wsWG:            &wsWG,
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		srv.Close()
		wsWG.Wait()
	})
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"

	// 1. Pre-v3 hello is rejected immediately and never registers the node.
	oldConn, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial pre-v3: %v", err)
	}
	oldHello, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{ProtocolVersion: 2, Device: "mac-v3"},
	})
	_ = oldConn.WriteText(oldHello)
	readCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	_, rErr := oldConn.ReadText(readCtx)
	cancel()
	_ = oldConn.Close()
	if rErr == nil {
		t.Fatal("expected pre-v3 hello to close connection")
	}
	if f.Broker.IsOnline("mac-v3") {
		t.Fatal("expected pre-v3 device not registered in Broker")
	}

	// 2. Seed durable peer_inbox item while mac-v3 is offline; v3 welcome must drain it.
	if _, err := hub.EnqueuePeerInbox("mac-v3", agents.PeerInboxItem{
		ID:            "pi-v3-1",
		TargetSession: "mac-v3:claude:s1",
		Kind:          "watch",
		Title:         "peer idle",
		Body:          "studio/worker is idle",
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	c1, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial v3 c1: %v", err)
	}
	defer func() { _ = c1.Close() }()
	helloV3, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{ProtocolVersion: agents.ProtocolVersionV3, Device: "mac-v3", Providers: agents.DefaultProviderProfiles()},
	})
	if err := c1.WriteText(helloV3); err != nil {
		t.Fatal(err)
	}
	w1 := readWSFrameMatching(t, c1, func(fr agents.NodeFrame) bool { return fr.Type == "welcome" })
	if w1.Welcome == nil || w1.Welcome.ConnEpoch == 0 || len(w1.Welcome.PeerInbox) != 1 || w1.Welcome.PeerInbox[0].ID != "pi-v3-1" {
		t.Fatalf("expected welcome with conn_epoch>0 and peer_inbox=[pi-v3-1], got %+v", w1.Welcome)
	}

	// 3. Stale/mismatched conn_epoch event frame is fenced and ignored.
	badEv, _ := json.Marshal(agents.NodeFrame{
		Type:      "event",
		ConnEpoch: w1.Welcome.ConnEpoch + 99,
		Event: &agents.NodeEventPush{
			EventKind: agents.EventStateUpdate,
			Session: agents.SessionSnapshot{
				Harness: "claude",
				Backend: agents.BackendRex,
				RawID:   "stale-epoch-sess",
				State:   "working",
			},
		},
	})
	if err := c1.WriteText(badEv); err != nil {
		t.Fatal(err)
	}

	// 4. Matching conn_epoch event + peer_inbox_ack are accepted and applied.
	goodEv, _ := json.Marshal(agents.NodeFrame{
		Type:      "event",
		ConnEpoch: w1.Welcome.ConnEpoch,
		Event: &agents.NodeEventPush{
			EventKind: agents.EventStateUpdate,
			Session: agents.SessionSnapshot{
				Harness: "claude",
				Backend: agents.BackendRex,
				RawID:   "good-epoch-sess",
				State:   "working",
			},
		},
	})
	if err := c1.WriteText(goodEv); err != nil {
		t.Fatal(err)
	}
	ackRaw, _ := json.Marshal(agents.NodeFrame{
		Type:         "peer_inbox_ack",
		ConnEpoch:    w1.Welcome.ConnEpoch,
		PeerInboxAck: &agents.NodePeerInboxAck{IDs: []string{"pi-v3-1"}},
	})
	if err := c1.WriteText(ackRaw); err != nil {
		t.Fatal(err)
	}

	// Wait for good event & ack to be processed.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		unread, _ := hub.ListUnreadPeerInbox("mac-v3")
		sessList, _ := hub.ListSessions("mac-v3", "", "", "", true)
		if len(unread) == 0 && len(sessList) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	sessList, err := hub.ListSessions("mac-v3", "", "", "", true)
	if err != nil || len(sessList) != 1 || sessList[0].FullRawID != "good-epoch-sess" {
		t.Fatalf("expected only good-epoch-sess (stale-epoch fenced), got %+v err=%v", sessList, err)
	}
	unread, err := hub.ListUnreadPeerInbox("mac-v3")
	if err != nil || len(unread) != 0 {
		t.Fatalf("expected 0 unread peer_inbox items after peer_inbox_ack, got %+v err=%v", unread, err)
	}
}
