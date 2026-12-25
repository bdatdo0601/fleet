package agents

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"
)

// NodeConn is the minimal write/close/ping interface implemented by *ws.WSConn.
type NodeConn interface {
	WriteText(data []byte) error
	Close() error
}

const nodeAsyncQueueCap = 64

type connectedNode struct {
	device    string
	conn      NodeConn
	epoch     uint64
	hello     NodeHello
	connected time.Time
	writeMu   sync.Mutex
	asyncCh   chan NodeFrame
	stopCh    chan struct{}
	stopOnce  sync.Once
}

func newConnectedNode(device string, conn NodeConn, epoch uint64, hello NodeHello) *connectedNode {
	n := &connectedNode{
		device:    device,
		conn:      conn,
		epoch:     epoch,
		hello:     hello,
		connected: time.Now().UTC(),
		asyncCh:   make(chan NodeFrame, nodeAsyncQueueCap),
		stopCh:    make(chan struct{}),
	}
	go n.drainAsync()
	return n
}

func (n *connectedNode) stopAsync() {
	n.stopOnce.Do(func() { close(n.stopCh) })
}

func (n *connectedNode) drainAsync() {
	for {
		select {
		case <-n.stopCh:
			return
		case frame := <-n.asyncCh:
			if err := n.writeFrame(frame); err != nil {
				// Stop draining on write error; the reader/ping loop handles disconnect cleanup.
				continue
			}
		}
	}
}

func (n *connectedNode) enqueueAsync(frame NodeFrame) {
	select {
	case <-n.stopCh:
		return
	case n.asyncCh <- frame:
		return
	default:
	}
	// Queue full: drop one oldest queued frame (e.g., stale peers_delta) and retry; if still full, disconnect slow consumer.
	select {
	case <-n.asyncCh:
	default:
	}
	select {
	case <-n.stopCh:
		return
	case n.asyncCh <- frame:
		return
	default:
		n.stopAsync()
		if n.conn != nil {
			_ = n.conn.Close()
		}
	}
}

func (n *connectedNode) writeFrame(frame NodeFrame) error {
	b, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	n.writeMu.Lock()
	defer n.writeMu.Unlock()
	return n.conn.WriteText(b)
}

type pendingRPC struct {
	device string
	method string
	conn   NodeConn
	ch     chan RPCResponse
}

// NodeBroker manages live `/v1/node/ws` connections and synchronous RPC calls to connected Macs.
type NodeBroker struct {
	mu        sync.Mutex
	nextEpoch uint64
	nodes     map[string]*connectedNode
	pending   map[string]pendingRPC
}

// NewNodeBroker constructs an empty NodeBroker.
func NewNodeBroker() *NodeBroker {
	return &NodeBroker{
		nodes:   map[string]*connectedNode{},
		pending: map[string]pendingRPC{},
	}
}

func randomRPCID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "rpc-" + hex.EncodeToString(b[:])
}

func (b *NodeBroker) failPendingForConnLocked(conn NodeConn) {
	if conn == nil {
		return
	}
	for id, p := range b.pending {
		if p.conn != conn {
			continue
		}
		delete(b.pending, id)
		select {
		case p.ch <- RPCResponse{
			ID: id,
			CapError: &CapabilityError{
				Code:                  ErrCodeDeviceOffline,
				Status:                http.StatusServiceUnavailable,
				Device:                p.device,
				Capability:            p.method,
				Reason:                fmt.Sprintf("node %q disconnected before completing %s RPC", p.device, p.method),
				SupportedAlternatives: []string{"fleet_providers"},
			},
		}:
		default:
		}
	}
}

// Register attaches a live node connection with a new monotonic conn_epoch, replacing and closing
// any previous connection for device.
func (b *NodeBroker) Register(device string, conn NodeConn, hello NodeHello) uint64 {
	b.mu.Lock()
	b.nextEpoch++
	epoch := b.nextEpoch
	old := b.nodes[device]
	b.nodes[device] = newConnectedNode(device, conn, epoch, hello)
	if old != nil && old.conn != conn {
		old.stopAsync()
		b.failPendingForConnLocked(old.conn)
	}
	b.mu.Unlock()
	if old != nil && old.conn != conn {
		_ = old.conn.Close()
	}
	return epoch
}

// IsActiveConn reports whether conn is still the current registered connection for device
// and (when frameEpoch > 0) matches its assigned conn_epoch.
func (b *NodeBroker) IsActiveConn(device string, conn NodeConn, frameEpoch uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.nodes[device]
	if cur == nil || cur.conn != conn {
		return false
	}
	return frameEpoch == 0 || cur.epoch == frameEpoch
}

// Unregister detaches conn if it is still the active connection for device.
// Returns true if device is now offline.
func (b *NodeBroker) Unregister(device string, conn NodeConn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.nodes[device]
	if cur == nil || cur.conn != conn {
		return false
	}
	delete(b.nodes, device)
	cur.stopAsync()
	b.failPendingForConnLocked(conn)
	return true
}

// Disconnect closes and detaches any active connection for device.
// Returns true if an active connection was closed.
func (b *NodeBroker) Disconnect(device string) bool {
	b.mu.Lock()
	cur := b.nodes[device]
	if cur != nil {
		delete(b.nodes, device)
		cur.stopAsync()
		b.failPendingForConnLocked(cur.conn)
	}
	b.mu.Unlock()
	if cur == nil {
		return false
	}
	if cur.conn != nil {
		_ = cur.conn.Close()
	}
	return true
}

// UpdateHello updates the advertised NodeHello metadata for a connected device.
func (b *NodeBroker) UpdateHello(device string, hello NodeHello) {
	b.mu.Lock()
	if cur := b.nodes[device]; cur != nil {
		cur.hello = hello
	}
	b.mu.Unlock()
}

// IsOnline reports whether device currently has an active WS connection.
func (b *NodeBroker) IsOnline(device string) bool {
	b.mu.Lock()
	_, ok := b.nodes[device]
	b.mu.Unlock()
	return ok
}

// OnlineDevices returns a map of currently connected device names.
func (b *NodeBroker) OnlineDevices() map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]bool, len(b.nodes))
	for dev := range b.nodes {
		out[dev] = true
	}
	return out
}

// NodeProviders returns the advertised provider profiles for a connected device.
func (b *NodeBroker) NodeProviders(device string) ([]ProviderProfile, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.nodes[device]
	if cur == nil {
		return nil, false
	}
	return slices.Clone(cur.hello.Providers), true
}

// NodeHelloFor returns the latest NodeHello advertised by device if currently online.
func (b *NodeBroker) NodeHelloFor(device string) (NodeHello, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.nodes[device]
	if cur == nil {
		return NodeHello{}, false
	}
	return cur.hello, true
}

// SendFrame writes an asynchronous server push frame to device if currently connected.
func (b *NodeBroker) SendFrame(device string, frame NodeFrame) error {
	b.mu.Lock()
	node := b.nodes[device]
	b.mu.Unlock()
	if node == nil {
		return &CapabilityError{
			Code:   ErrCodeDeviceOffline,
			Status: http.StatusServiceUnavailable,
			Device: device,
			Reason: fmt.Sprintf("node %q is offline", device),
		}
	}
	return node.writeFrame(frame)
}

// BroadcastFrame writes an asynchronous server push frame to all currently connected nodes.
func (b *NodeBroker) BroadcastFrame(frame NodeFrame) {
	b.BroadcastFrameForDevice(func(string) NodeFrame { return frame })
}

// BroadcastFrameForDevice writes a per-device server push frame to each currently connected node.
func (b *NodeBroker) BroadcastFrameForDevice(build func(device string) NodeFrame) {
	if build == nil {
		return
	}
	b.mu.Lock()
	nodes := make([]*connectedNode, 0, len(b.nodes))
	for _, n := range b.nodes {
		nodes = append(nodes, n)
	}
	b.mu.Unlock()
	for _, n := range nodes {
		n.enqueueAsync(build(n.device))
	}
}

// HandleRPCResponse delivers an incoming node RPC reply to its waiting Call.
func (b *NodeBroker) HandleRPCResponse(resp RPCResponse) {
	if resp.ID == "" {
		return
	}
	b.mu.Lock()
	p := b.pending[resp.ID]
	delete(b.pending, resp.ID)
	b.mu.Unlock()
	if p.ch != nil {
		select {
		case p.ch <- resp:
		default:
		}
	}
}

// Call invokes an RPC method on device over its persistent WS stream, failing fast with device_offline if disconnected.
func (b *NodeBroker) Call(ctx context.Context, device, method string, params, out any) error {
	b.mu.Lock()
	node := b.nodes[device]
	if node == nil {
		b.mu.Unlock()
		return &CapabilityError{
			Code:                  ErrCodeDeviceOffline,
			Status:                http.StatusServiceUnavailable,
			Device:                device,
			Capability:            method,
			Reason:                fmt.Sprintf("node %q is offline or asleep (no active fleet node connection)", device),
			SupportedAlternatives: []string{"fleet_providers"},
		}
	}
	reqID := randomRPCID()
	respCh := make(chan RPCResponse, 1)
	conn := node.conn
	b.pending[reqID] = pendingRPC{
		device: device,
		method: method,
		conn:   conn,
		ch:     respCh,
	}
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		delete(b.pending, reqID)
		b.mu.Unlock()
	}()

	var rawParams json.RawMessage
	if params != nil {
		data, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = data
	}
	if err := node.writeFrame(NodeFrame{
		Type: "rpc_req",
		RPCReq: &RPCRequest{
			ID:     reqID,
			Method: method,
			Params: rawParams,
		},
	}); err != nil {
		return &CapabilityError{
			Code:       ErrCodeDeviceOffline,
			Status:     http.StatusServiceUnavailable,
			Device:     device,
			Capability: method,
			Reason:     fmt.Sprintf("failed writing RPC to node %q: %v", device, err),
		}
	}

	select {
	case resp := <-respCh:
		if resp.CapError != nil {
			return resp.CapError
		}
		if resp.Error != "" {
			status := resp.ErrorStatus
			if status == 0 {
				status = http.StatusBadGateway
			}
			return newAgentErr(resp.Error, status)
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode %s result from %s: %w", method, device, err)
			}
		}
		return nil
	case <-ctx.Done():
		return &CapabilityError{
			Code:       ErrCodeDeviceOffline,
			Status:     http.StatusGatewayTimeout,
			Device:     device,
			Capability: method,
			Reason:     fmt.Sprintf("timed out waiting for %s response from node %q", method, device),
		}
	}
}
