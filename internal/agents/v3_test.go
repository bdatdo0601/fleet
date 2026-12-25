package agents

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

type stubNodeConn struct {
	closed bool
}

func (s *stubNodeConn) WriteText([]byte) error { return nil }
func (s *stubNodeConn) Close() error {
	s.closed = true
	return nil
}

func TestBrokerConnEpochFencing(t *testing.T) {
	b := NewNodeBroker()
	c1 := &stubNodeConn{}
	c2 := &stubNodeConn{}

	e1 := b.Register("laptop", c1, NodeHello{Device: "laptop", ProtocolVersion: ProtocolVersionV3})
	if e1 == 0 {
		t.Fatal("expected non-zero epoch for first connection")
	}
	if !b.IsActiveConn("laptop", c1, e1) {
		t.Fatal("expected c1/e1 active")
	}
	if b.IsActiveConn("laptop", c1, e1+1) {
		t.Fatal("expected mismatched epoch rejected")
	}

	e2 := b.Register("laptop", c2, NodeHello{Device: "laptop", ProtocolVersion: ProtocolVersionV3})
	if e2 <= e1 {
		t.Fatalf("expected strictly increasing epoch, got e1=%d e2=%d", e1, e2)
	}
	if !c1.closed {
		t.Fatal("expected replaced connection c1 closed")
	}
	if b.IsActiveConn("laptop", c1, e1) || b.IsActiveConn("laptop", c1, 0) {
		t.Fatal("expected stale connection c1 fenced after c2 registered")
	}
	if !b.IsActiveConn("laptop", c2, e2) || !b.IsActiveConn("laptop", c2, 0) {
		t.Fatal("expected new connection c2 active")
	}
}

func TestDurablePeerInboxAndIdempotency(t *testing.T) {
	h, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()

	it1, err := h.EnqueuePeerInbox("laptop", PeerInboxItem{
		ID:            "watch-1",
		From:          "studio:codex:abc",
		TargetSession: "laptop:claude:def",
		Kind:          "watch",
		Title:         "Peer idle",
		Body:          "Finished build",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.EnqueuePeerInbox("laptop", PeerInboxItem{
		ID:            "watch-2",
		From:          "studio:codex:abc",
		TargetSession: "laptop:claude:def",
		Kind:          "watch",
		Title:         "Peer waiting",
		Body:          "Needs input",
	}); err != nil {
		t.Fatal(err)
	}

	unread, err := h.ListUnreadPeerInbox("laptop")
	if err != nil || len(unread) != 2 || unread[0].ID != it1.ID {
		t.Fatalf("expected 2 unread items in order, got %+v err=%v", unread, err)
	}
	if err := h.AckPeerInbox("laptop", []string{"watch-1"}); err != nil {
		t.Fatal(err)
	}
	unread, err = h.ListUnreadPeerInbox("laptop")
	if err != nil || len(unread) != 1 || unread[0].ID != "watch-2" {
		t.Fatalf("expected only watch-2 remaining after ack, got %+v err=%v", unread, err)
	}

	// RPC idempotency round-trip.
	if _, ok, err := h.CheckRPCIdempotency("idem-1", "follow_up", "laptop:claude:def"); err != nil || ok {
		t.Fatalf("expected cache miss before record, ok=%v err=%v", ok, err)
	}
	want := []byte(`{"accepted":true,"via":"claude_uds"}`)
	if err := h.RecordRPCIdempotency("idem-1", "follow_up", "laptop:claude:def", want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := h.CheckRPCIdempotency("idem-1", "follow_up", "laptop:claude:def")
	if err != nil || !ok || string(got) != string(want) {
		t.Fatalf("expected cached response %s, got %s ok=%v err=%v", want, got, ok, err)
	}
}

func TestWaitForSessionEventNoBurstDrop(t *testing.T) {
	h, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resCh := make(chan WatchWaitResult, 1)
	go func() {
		res, wErr := h.WaitForSessionEvent(ctx, WatchWaitParams{
			Target:       "laptop/target-after-burst",
			Events:       []string{"idle"},
			Timeout:      5,
			AllowPending: true,
		})
		if wErr != nil {
			t.Errorf("WaitForSessionEvent error: %v", wErr)
		}
		resCh <- res
	}()

	// Allow waiter to subscribe.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		n := len(h.watchSubs)
		h.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Fire a 40-session burst (exceeding the old 16-slot drop buffer), then our target.
	snaps := make([]SessionSnapshot, 0, 41)
	for i := range 40 {
		snaps = append(snaps, SessionSnapshot{
			Harness: "codex",
			Backend: BackendRex,
			RawID:   fmt.Sprintf("noise-%02d", i),
			Name:    fmt.Sprintf("noise-%02d", i),
			State:   "working",
		})
	}
	snaps = append(snaps, SessionSnapshot{
		Harness: "claude",
		Backend: BackendRex,
		RawID:   "target-burst-1",
		Name:    "target-after-burst",
		State:   "idle",
	})
	if err := h.ApplyNodeSnapshot("laptop", NodeSnapshot{Sessions: snaps, FullSync: true}); err != nil {
		t.Fatal(err)
	}

	res := <-resCh
	if !res.Matched || res.Event == nil || res.Event.Name != "target-after-burst" {
		t.Fatalf("expected waiter to match target after 40-event burst, got %+v", res)
	}
}

func TestHarnessAgnosticProviderAndFallbackLinks(t *testing.T) {
	norm, ok := NormalizeProvider("pi")
	if !ok || norm != "pi" {
		t.Fatalf("expected custom harness slug pi accepted, got %q ok=%v", norm, ok)
	}
	back, capErr := ResolveSpawnBackend("laptop", "pi", BackendAuto, []ProviderProfile{
		{Provider: "pi", DisplayName: "Pi", DefaultBackend: BackendRex, Backend: BackendRex, Available: true},
	})
	if capErr != nil || back != BackendRex {
		t.Fatalf("expected pi resolved to rex from advertised profile, got %q err=%v", back, capErr)
	}

	h, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()

	sess, err := h.ApplyNodeEvent("laptop", NodeEventPush{
		EventKind: EventStateUpdate,
		Session: SessionSnapshot{
			Harness: "pi",
			Backend: BackendRex,
			RawID:   "pi-sess-1",
			State:   "waiting_permission",
			FallbackLinks: []FallbackLink{
				{Kind: "rex", Label: "Open in Rex", URL: "https://rex-laptop.mesh.example/"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sess.FallbackLinks) != 1 || sess.FallbackLinks[0].Label != "Open in Rex" {
		t.Fatalf("expected fallback link persisted, got %+v", sess.FallbackLinks)
	}
	evalErr := EvaluateRespondPendingCapability(sess, "")
	if evalErr == nil || len(evalErr.FallbackLinks) != 1 {
		t.Fatalf("expected CapabilityError to carry fallback_links, got %+v", evalErr)
	}
}
