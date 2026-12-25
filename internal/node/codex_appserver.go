package node

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/version"
	"github.com/bdatdo0601/fleet/internal/ws"
)

type codexTransport interface {
	ReadText(ctx context.Context) ([]byte, error)
	WriteText(data []byte) error
	Close() error
}

type codexPendingReq struct {
	ApprovalDue time.Time
	ActionID    string
	RawID       json.RawMessage
	Method      string
	ThreadID    string
	Params      map[string]any
}

type codexRPCMsg struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type codexAppServerClient struct {
	daemon   *Daemon
	sockPath string
	dialFn   func(ctx context.Context) (codexTransport, error)

	mu                sync.Mutex
	runCtx            context.Context
	conn              codexTransport
	connected         bool
	loadedThreads     map[string]bool
	subscribedThreads map[string]bool
	subscribing       map[string]bool
	ephemeralThreads  map[string]bool
	activeTurns       map[string]string
	agentTextBuf      map[string]string
	autoRexSpawned    map[string]bool
	pending           map[string]codexPendingReq
	waiters           map[string]chan codexRPCMsg
	nextID            atomic.Int64
}

func defaultCodexAppServerSock() string {
	return session.CodexAppServerControlSock()
}

func newCodexAppServerClient(d *Daemon, sockPath string) *codexAppServerClient {
	sp := cmp.Or(strings.TrimSpace(sockPath), defaultCodexAppServerSock())
	c := &codexAppServerClient{
		daemon:            d,
		sockPath:          sp,
		loadedThreads:     map[string]bool{},
		subscribedThreads: map[string]bool{},
		subscribing:       map[string]bool{},
		ephemeralThreads:  map[string]bool{},
		activeTurns:       map[string]string{},
		agentTextBuf:      map[string]string{},
		autoRexSpawned:    map[string]bool{},
		pending:           map[string]codexPendingReq{},
		waiters:           map[string]chan codexRPCMsg{},
	}
	c.dialFn = func(ctx context.Context) (codexTransport, error) {
		if c.sockPath == "" {
			return nil, errors.New("codex app-server socket path unavailable")
		}
		if _, err := os.Stat(c.sockPath); err != nil {
			return nil, err
		}
		return ws.DialUnixWS(ctx, c.sockPath)
	}
	return c
}

func (c *codexAppServerClient) run(ctx context.Context) {
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if err := c.runOnce(ctx); err != nil && ctx.Err() == nil {
			backoff = min(backoff*2, 20*time.Second)
		} else {
			backoff = 2 * time.Second
		}
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (c *codexAppServerClient) runOnce(ctx context.Context) error {
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, err := c.dialFn(dialCtx)
	cancel()
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.runCtx = ctx
	c.conn = conn
	c.connected = false
	c.mu.Unlock()

	defer func() {
		var disconnected map[string]codexPendingReq
		c.mu.Lock()
		if c.conn == conn {
			c.runCtx = nil
			c.conn = nil
			c.connected = false
			clear(c.loadedThreads)
			clear(c.subscribedThreads)
			clear(c.subscribing)
			clear(c.ephemeralThreads)
			clear(c.activeTurns)
			clear(c.agentTextBuf)
			disconnected = c.pending
			c.pending = make(map[string]codexPendingReq)
		}
		for id, ch := range c.waiters {
			close(ch)
			delete(c.waiters, id)
		}
		c.mu.Unlock()
		_ = conn.Close()
		if c.daemon != nil {
			for id, req := range disconnected {
				c.daemon.clearPendingActionIfMatch(req.ThreadID, id)
			}
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		errCh <- c.readLoop(ctx, conn)
	}()

	if err := c.handshake(ctx); err != nil {
		_ = conn.Close()
		if readErr := <-errCh; readErr != nil {
			return err
		}
		return err
	}

	return <-errCh
}

func (c *codexAppServerClient) readLoop(ctx context.Context, conn codexTransport) error {
	for {
		raw, err := conn.ReadText(ctx)
		if err != nil {
			return err
		}
		var msg codexRPCMsg
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		if len(msg.ID) > 0 && msg.Method == "" {
			idKey := strings.TrimSpace(string(msg.ID))
			c.mu.Lock()
			ch := c.waiters[idKey]
			delete(c.waiters, idKey)
			c.mu.Unlock()
			if ch != nil {
				ch <- msg
			}
			continue
		}
		if len(msg.ID) > 0 && msg.Method != "" {
			c.handleServerRequest(msg)
			continue
		}
		if msg.Method != "" {
			c.handleNotification(ctx, msg)
		}
	}
}

func (c *codexAppServerClient) initialize(ctx context.Context) error {
	if _, err := c.call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "fleet-node",
			"version": cmp.Or(version.Version, "dev"),
		},
	}); err != nil {
		return err
	}
	return c.notify("initialized", map[string]any{})
}

func (c *codexAppServerClient) handshake(ctx context.Context) error {
	hsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.initialize(hsCtx); err != nil {
		return err
	}
	c.mu.Lock()
	c.connected = true
	c.mu.Unlock()

	var loaded struct {
		Data []string `json:"data"`
	}
	var toSubscribe []string
	if raw, err := c.call(hsCtx, "thread/loaded/list", map[string]any{}); err == nil {
		if json.Unmarshal(raw, &loaded) == nil {
			c.mu.Lock()
			if c.loadedThreads == nil {
				c.loadedThreads = map[string]bool{}
			}
			for _, id := range loaded.Data {
				if id != "" {
					c.loadedThreads[id] = true
					toSubscribe = append(toSubscribe, id)
				}
			}
			c.mu.Unlock()
		}
	}
	for _, id := range toSubscribe {
		go c.subscribeThread(ctx, id)
	}
	if c.daemon != nil {
		go c.daemon.replayPendingCodexArchives(ctx)
	}
	return nil
}

func (c *codexAppServerClient) notify(method string, params any) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return errors.New("codex app-server not connected")
	}
	b, err := json.Marshal(map[string]any{
		"method": method,
		"params": params,
	})
	if err != nil {
		return err
	}
	return conn.WriteText(b)
}

func (c *codexAppServerClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	idKey := fmt.Sprintf("%d", id)
	ch := make(chan codexRPCMsg, 1)

	c.mu.Lock()
	conn := c.conn
	if conn == nil {
		c.mu.Unlock()
		return nil, errors.New("codex app-server not connected")
	}
	c.waiters[idKey] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.waiters, idKey)
		c.mu.Unlock()
	}()

	b, err := json.Marshal(map[string]any{
		"id":     id,
		"method": method,
		"params": params,
	})
	if err != nil {
		return nil, err
	}
	if err := conn.WriteText(b); err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("codex app-server disconnected")
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("codex app-server %s: %s", method, resp.Error.Message)
		}
		return resp.Result, nil
	}
}

func (c *codexAppServerClient) isConnected() bool {
	c.mu.Lock()
	ok := c.connected && c.conn != nil
	c.mu.Unlock()
	return ok
}

func (c *codexAppServerClient) isThreadLoaded(threadID string) bool {
	c.mu.Lock()
	ok := c.connected && c.conn != nil && c.loadedThreads[threadID]
	c.mu.Unlock()
	return ok
}

func (c *codexAppServerClient) activeTurnID(threadID string) string {
	c.mu.Lock()
	id := c.activeTurns[threadID]
	c.mu.Unlock()
	return id
}

func (c *codexAppServerClient) hasPendingAction(actionID string) bool {
	c.mu.Lock()
	_, ok := c.pending[actionID]
	c.mu.Unlock()
	return ok
}

func (c *codexAppServerClient) handleNotification(ctx context.Context, msg codexRPCMsg) {
	var params map[string]any
	_ = json.Unmarshal(msg.Params, &params)
	threadID := mapArgString(params, "threadId")

	switch msg.Method {
	case "thread/started", "thread/closed", "thread/archived", "thread/deleted", "thread/unarchived", "thread/name/updated", "thread/status/changed", "serverRequest/resolved":
		c.handleThreadLifecycleNotification(ctx, msg.Method, threadID, params)
	default:
		c.handleTurnAndDeltaNotification(msg.Method, threadID, params)
	}
}

func (c *codexAppServerClient) handleTurnAndDeltaNotification(method, threadID string, params map[string]any) {
	if threadID == "" {
		return
	}
	switch method {
	case "turn/started":
		turnID := mapArgString(params, "turnId")
		if turnID == "" {
			if turnObj, ok := params["turn"].(map[string]any); ok {
				turnID = mapArgString(turnObj, "id")
			}
		}
		c.mu.Lock()
		c.loadedThreads[threadID] = true
		c.subscribedThreads[threadID] = true
		c.activeTurns[threadID] = turnID
		c.agentTextBuf[threadID] = ""
		c.mu.Unlock()
		c.applyProgressDelta(threadID, progressDelta{ResetTurn: true, ImmediatePush: true})
	case "turn/completed":
		c.finishTurn(threadID)
		turn, _ := params["turn"].(map[string]any)
		status := mapArgString(turn, "status")
		if status == "completed" {
			c.pushCapabilitiesSnapshot(threadID)
			return
		}
		c.pushCodexError(threadID, "turn", cmp.Or(status, "missing"), codexErrorReason(turn, params))
	case "turn/plan/updated":
		dl := progressDelta{
			Phase:         mapArgString(params, "explanation"),
			Steps:         parseStepsSlice(params["plan"]),
			ImmediatePush: true,
		}
		c.applyProgressDelta(threadID, dl)
	case "item/agentMessage/delta":
		delta := mapArgString(params, "delta")
		if delta == "" {
			return
		}
		c.mu.Lock()
		combined := c.agentTextBuf[threadID] + delta
		if len(combined) > 4000 {
			combined = combined[len(combined)-4000:]
		}
		c.agentTextBuf[threadID] = combined
		c.mu.Unlock()
		c.applyProgressDelta(threadID, progressDelta{RecentText: combined, Links: extractLinks(combined)})
	case "item/reasoning/summaryTextDelta":
		if delta := mapArgString(params, "delta"); delta != "" {
			firstLine, _, _ := strings.Cut(delta, "\n")
			if s := strings.TrimSpace(firstLine); len(s) > 4 {
				c.applyProgressDelta(threadID, progressDelta{Phase: s})
			}
		}
	}
}

func (c *codexAppServerClient) finishTurn(threadID string) {
	c.finishThreadRequests(threadID)
	c.mu.Lock()
	delete(c.activeTurns, threadID)
	delete(c.agentTextBuf, threadID)
	c.mu.Unlock()
}

func codexErrorReason(fields ...map[string]any) string {
	for _, obj := range fields {
		nested, _ := obj["error"].(map[string]any)
		if reason := cmp.Or(mapArgString(nested, "message", "reason", "additionalDetails"),
			mapArgString(obj, "error", "reason", "message")); reason != "" {
			return reason
		}
	}
	return ""
}

func (c *codexAppServerClient) pushCodexError(threadID, source, status, reason string) {
	d := c.daemon
	if d == nil {
		return
	}
	summary := fmt.Sprintf("Codex %s status: %s", source, status)
	if reason != "" {
		summary += ": " + reason
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ts := d.sessions[threadID]
	if ts == nil {
		return
	}
	now := time.Now()
	pt := ts.ensureProgressLocked()
	pt.applyDelta(progressDelta{LastError: summary}, now)
	pt.markFlushed(now)
	d.enqueueEventLocked(agents.NodeEventPush{
		Session:   d.toSnapshot(ts),
		EventKind: agents.EventToolError,
		Summary:   agents.TruncateRunes(summary, 500),
		Payload:   map[string]any{"source": source, "status": status, "message": reason},
	})
}

func (c *codexAppServerClient) applyProgressDelta(threadID string, dl progressDelta) {
	if c.daemon == nil || threadID == "" {
		return
	}
	now := time.Now()
	c.daemon.mu.Lock()
	defer c.daemon.mu.Unlock()
	ts, ok := c.daemon.sessions[threadID]
	if !ok {
		return
	}
	pt := ts.ensureProgressLocked()
	pt.applyDelta(dl, now)
	if pt.shouldFlush(now) {
		pt.markFlushed(now)
		snap := c.daemon.toSnapshot(ts)
		sum := "working"
		if snap.LiveProgress != nil {
			sum = agents.TruncateRunes(cmp.Or(snap.LiveProgress.Phase, snap.LiveProgress.RecentText, "working"), 180)
		}
		c.daemon.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventProgressUpdate,
			Summary:   sum,
		})
	}
}

func (c *codexAppServerClient) sendFollowUp(ctx context.Context, threadID, mode, text string) (agents.NodeFollowUpResult, *agents.CapabilityError) {
	c.mu.Lock()
	conn := c.conn
	loaded := c.connected && conn != nil && c.loadedThreads[threadID]
	turnID := c.activeTurns[threadID]
	c.mu.Unlock()
	if !loaded {
		return agents.NodeFollowUpResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnavailable,
			Provider:   "codex",
			SessionID:  threadID,
			Capability: mode,
			Reason:     "codex thread is not loaded in app-server",
		}
	}
	input := []map[string]any{{"type": "text", "text": text}}
	var method string
	var params map[string]any
	switch mode {
	case agents.FollowUpSteer:
		if turnID == "" {
			return agents.NodeFollowUpResult{}, &agents.CapabilityError{
				Code:       agents.ErrCodeCapabilityUnavailable,
				Provider:   "codex",
				SessionID:  threadID,
				Capability: "steer_mid_turn",
				Reason:     "codex thread has no active turn to steer",
			}
		}
		method = "turn/steer"
		params = map[string]any{"threadId": threadID, "expectedTurnId": turnID, "input": input}
	case agents.FollowUpQueueNext:
		var rb [8]byte
		_, _ = rand.Read(rb[:])
		method = "thread/queue/add"
		params = map[string]any{
			"threadId":            threadID,
			"clientUserMessageId": "fleet-" + hex.EncodeToString(rb[:]),
			"input":               input,
		}
	default:
		method = "turn/start"
		params = map[string]any{"threadId": threadID, "input": input}
	}
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if _, err := c.call(callCtx, method, params); err != nil {
		return agents.NodeFollowUpResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnavailable,
			Provider:   "codex",
			SessionID:  threadID,
			Capability: mode,
			Reason:     err.Error(),
		}
	}
	return agents.NodeFollowUpResult{Accepted: true, Via: "codex_app_server", Mode: mode}, nil
}
