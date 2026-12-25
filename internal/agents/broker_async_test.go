package agents

import (
	"sync"
	"testing"
	"time"
)

type blockingNodeConn struct {
	block  chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (c *blockingNodeConn) WriteText([]byte) error {
	select {
	case <-c.block:
	case <-c.closed:
	}
	return nil
}

func (c *blockingNodeConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

type recordingNodeConn struct {
	mu     sync.Mutex
	frames [][]byte
	gotCh  chan struct{}
}

func (c *recordingNodeConn) WriteText(data []byte) error {
	c.mu.Lock()
	c.frames = append(c.frames, append([]byte(nil), data...))
	c.mu.Unlock()
	select {
	case c.gotCh <- struct{}{}:
	default:
	}
	return nil
}

func (c *recordingNodeConn) Close() error { return nil }

func TestBrokerBroadcastDoesNotBlockOnStalledNode(t *testing.T) {
	b := NewNodeBroker()
	stalled := &blockingNodeConn{block: make(chan struct{}), closed: make(chan struct{})}
	healthy := &recordingNodeConn{gotCh: make(chan struct{}, 1)}

	b.Register("stalled-mac", stalled, NodeHello{Device: "stalled-mac"})
	b.Register("healthy-mac", healthy, NodeHello{Device: "healthy-mac"})
	defer func() {
		close(stalled.block)
		b.Unregister("stalled-mac", stalled)
		b.Unregister("healthy-mac", healthy)
	}()

	start := time.Now()
	b.BroadcastFrame(NodeFrame{Type: "peers_delta", PeersDelta: &NodePeersDelta{}})
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("BroadcastFrame blocked for %v on stalled node", elapsed)
	}
	select {
	case <-healthy.gotCh:
	case <-time.After(time.Second):
		t.Fatal("healthy node did not receive async broadcast")
	}
}
