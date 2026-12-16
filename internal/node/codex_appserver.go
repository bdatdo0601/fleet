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
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/version"
	"github.com/bdatdo0601/fleet/internal/ws"
)

type codexTransport interface {
	ReadText(ctx context.Context) ([]byte, error)
	WriteText(data []byte) error
	Close() error
}

type codexPendingReq struct {
	ActionID string
	RawID    json.RawMessage
	Method   string
	ThreadID string
	Params   map[string]any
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

	mu            sync.Mutex
	conn          codexTransport
	connected     bool
	loadedThreads map[string]bool
	activeTurns   map[string]string
	agentTextBuf  map[string]string
	pending       map[string]codexPendingReq
	waiters       map[string]chan codexRPCMsg
	nextID        atomic.Int64
}

func defaultCodexAppServerSock() string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".codex", "app-server-control", "app-server-control.sock")
}

func newCodexAppServerClient(d *Daemon, sockPath string) *codexAppServerClient {
	sp := cmp.Or(strings.TrimSpace(sockPath), defaultCodexAppServerSock())
	c := &codexAppServerClient{
		daemon:        d,
		sockPath:      sp,
		loadedThreads: map[string]bool{},
		activeTurns:   map[string]string{},
		agentTextBuf:  map[string]string{},
		pending:       map[string]codexPendingReq{},
		waiters:       map[string]chan codexRPCMsg{},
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
	c.conn = conn
	c.connected = false
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
			c.connected = false
			clear(c.loadedThreads)
			clear(c.activeTurns)
			clear(c.agentTextBuf)
			clear(c.pending)
		}
		for id, ch := range c.waiters {
			close(ch)
			delete(c.waiters, id)
		}
		c.mu.Unlock()
		_ = conn.Close()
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
			c.handleNotification(msg)
		}
	}
}

func (c *codexAppServerClient) handshake(ctx context.Context) error {
	hsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := c.call(hsCtx, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "fleet-node",
			"version": cmp.Or(version.Version, "dev"),
		},
	}); err != nil {
		return err
	}
	if err := c.notify("initialized", map[string]any{}); err != nil {
		return err
	}
	c.mu.Lock()
	c.connected = true
	c.mu.Unlock()

	var loaded struct {
		Data []string `json:"data"`
	}
	if raw, err := c.call(hsCtx, "thread/loaded/list", map[string]any{}); err == nil {
		if json.Unmarshal(raw, &loaded) == nil {
			c.mu.Lock()
			c.loadedThreads = map[string]bool{}
			for _, id := range loaded.Data {
				if id != "" {
					c.loadedThreads[id] = true
				}
			}
			c.mu.Unlock()
		}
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

func codexActionID(rawID json.RawMessage) string {
	clean := strings.Trim(strings.TrimSpace(string(rawID)), `"`)
	return "codex-as:" + clean
}

func (c *codexAppServerClient) handleServerRequest(msg codexRPCMsg) {
	var params map[string]any
	_ = json.Unmarshal(msg.Params, &params)
	threadID := mapArgString(params, "threadId")
	actionID := codexActionID(msg.ID)

	c.mu.Lock()
	if threadID != "" {
		c.loadedThreads[threadID] = true
	}
	c.pending[actionID] = codexPendingReq{
		ActionID: actionID,
		RawID:    msg.ID,
		Method:   msg.Method,
		ThreadID: threadID,
		Params:   params,
	}
	c.mu.Unlock()

	if c.daemon == nil || threadID == "" {
		return
	}
	state, pa := classifyCodexServerRequest(msg.Method, params, actionID)
	if state == "" {
		return
	}

	c.daemon.mu.Lock()
	var persistSeq uint64
	var persistData []byte
	if ts, ok := c.daemon.sessions[threadID]; ok {
		c.daemon.cancelPermDebounceLocked(ts)
		prevState := ts.state
		ts.state = state
		ts.pendingAction = pa
		snap := c.daemon.toSnapshot(ts)
		c.daemon.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Summary:   fmt.Sprintf("state -> %s", state),
			Payload: map[string]any{
				"old_state": prevState,
				"new_state": state,
			},
		})
		persistSeq, persistData = c.daemon.snapshotPersistLocked()
	}
	c.daemon.mu.Unlock()
	c.daemon.writePersistedSessions(persistSeq, persistData)
}

func classifyCodexServerRequest(method string, params map[string]any, actionID string) (string, map[string]string) {
	pa := map[string]string{
		"action_id": actionID,
		"source":    "app_server",
		"event":     method,
	}
	switch method {
	case "item/commandExecution/requestApproval", "execCommandApproval":
		pa["kind"] = "permission"
		pa["tool"] = "commandExecution"
		pa["detail"] = agents.TruncateRunes(cmp.Or(mapArgString(params, "command", "reason"), "Command execution approval"), 400)
		return "waiting_permission", pa
	case "item/fileChange/requestApproval", "applyPatchApproval":
		pa["kind"] = "permission"
		pa["tool"] = "fileChange"
		pa["detail"] = agents.TruncateRunes(cmp.Or(mapArgString(params, "reason", "grantRoot"), "File change approval"), 400)
		return "waiting_permission", pa
	case "item/permissions/requestApproval":
		pa["kind"] = "permission"
		pa["tool"] = "permissions"
		pa["detail"] = agents.TruncateRunes(cmp.Or(mapArgString(params, "reason"), "Additional sandbox permissions"), 400)
		return "waiting_permission", pa
	case "item/tool/requestUserInput":
		pa["kind"] = "question"
		pa["tool"] = "request_user_input"
		pa["detail"] = summarizeCodexQuestions(params["questions"])
		if opts := extractCodexQuestionOptions(params["questions"]); opts != "" {
			pa["options"] = opts
		}
		return "waiting_question", pa
	case "mcpServer/elicitation/request":
		pa["kind"] = "question"
		pa["tool"] = cmp.Or(mapArgString(params, "serverName"), "mcp_elicitation")
		pa["detail"] = agents.TruncateRunes(cmp.Or(mapArgString(params, "message"), "MCP server input requested"), 400)
		return "waiting_question", pa
	default:
		return "", nil
	}
}

func summarizeCodexQuestions(raw any) string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return "Input requested"
	}
	var parts []string
	for _, it := range arr {
		if m, ok := it.(map[string]any); ok {
			if q := mapArgString(m, "question", "header"); q != "" {
				parts = append(parts, q)
			}
		}
	}
	return agents.TruncateRunes(cmp.Or(strings.Join(parts, " | "), "Input requested"), 400)
}

func extractCodexQuestionOptions(raw any) string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return ""
	}
	first, ok := arr[0].(map[string]any)
	if !ok {
		return ""
	}
	optsRaw, ok := first["options"].([]any)
	if !ok || len(optsRaw) == 0 {
		return ""
	}
	var labels []string
	for _, it := range optsRaw {
		if m, ok := it.(map[string]any); ok {
			if lbl := mapArgString(m, "label"); lbl != "" {
				labels = append(labels, lbl)
			}
		}
	}
	if len(labels) == 0 {
		return ""
	}
	const maxOptionJSONRunes = 800
	var kept []string
	var encoded string
	for _, lbl := range labels {
		kept = append(kept, lbl)
		b, err := json.Marshal(kept)
		if err != nil {
			kept = kept[:len(kept)-1]
			continue
		}
		if utf8.RuneCount(b) <= maxOptionJSONRunes {
			encoded = string(b)
			continue
		}
		kept = kept[:len(kept)-1]
		if len(kept) == 0 {
			for runes := maxOptionJSONRunes - 4; runes > 0; runes -= 16 {
				trimmed := agents.TruncateRunes(lbl, runes)
				if tb, tErr := json.Marshal([]string{trimmed}); tErr == nil && utf8.RuneCount(tb) <= maxOptionJSONRunes {
					return string(tb)
				}
			}
		}
		break
	}
	return encoded
}

func (c *codexAppServerClient) handleNotification(msg codexRPCMsg) {
	var params map[string]any
	_ = json.Unmarshal(msg.Params, &params)
	threadID := mapArgString(params, "threadId")

	switch msg.Method {
	case "thread/started", "thread/closed", "thread/archived", "serverRequest/resolved":
		c.handleThreadLifecycleNotification(msg.Method, threadID, params)
	default:
		c.handleTurnAndDeltaNotification(msg.Method, threadID, params)
	}
}

func (c *codexAppServerClient) handleThreadLifecycleNotification(method, threadID string, params map[string]any) {
	switch method {
	case "thread/started":
		id := threadID
		if th, ok := params["thread"].(map[string]any); ok {
			if tid := mapArgString(th, "id"); tid != "" {
				id = tid
			}
		}
		if id != "" {
			c.mu.Lock()
			c.loadedThreads[id] = true
			c.mu.Unlock()
		}
	case "thread/closed", "thread/archived":
		if threadID != "" {
			c.mu.Lock()
			delete(c.loadedThreads, threadID)
			delete(c.activeTurns, threadID)
			delete(c.agentTextBuf, threadID)
			c.mu.Unlock()
		}
	case "serverRequest/resolved":
		reqIDRaw, _ := json.Marshal(params["requestId"])
		actionID := codexActionID(reqIDRaw)
		c.mu.Lock()
		delete(c.pending, actionID)
		c.mu.Unlock()
		if c.daemon != nil && threadID != "" {
			c.daemon.clearPendingActionIfMatch(threadID, actionID)
		}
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
		c.activeTurns[threadID] = turnID
		c.agentTextBuf[threadID] = ""
		c.mu.Unlock()
		c.applyProgressDelta(threadID, progressDelta{ResetTurn: true})
	case "turn/completed":
		c.mu.Lock()
		delete(c.activeTurns, threadID)
		delete(c.agentTextBuf, threadID)
		c.mu.Unlock()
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

func (c *codexAppServerClient) respondPending(p agents.NodeRespondPendingParams) (agents.NodeRespondPendingResult, *agents.CapabilityError) {
	c.mu.Lock()
	conn := c.conn
	req, ok := c.pending[p.ActionID]
	if ok {
		delete(c.pending, p.ActionID)
	}
	c.mu.Unlock()

	if !ok {
		if c.daemon != nil && strings.TrimSpace(p.FullRawID) != "" {
			c.daemon.clearPendingActionIfMatch(strings.TrimSpace(p.FullRawID), p.ActionID)
		}
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeActionResolved,
			Provider:   "codex",
			Backend:    p.Backend,
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     fmt.Sprintf("pending action %q is already resolved or unknown to app-server", p.ActionID),
		}
	}
	if conn == nil {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnavailable,
			Provider:   "codex",
			Backend:    p.Backend,
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     "codex app-server disconnected before reply could be sent",
		}
	}

	resultPayload, capErr := buildCodexPendingResponse(req, p)
	if capErr != nil {
		c.mu.Lock()
		c.pending[p.ActionID] = req
		c.mu.Unlock()
		return agents.NodeRespondPendingResult{}, capErr
	}

	b, err := json.Marshal(map[string]any{
		"id":     req.RawID,
		"result": resultPayload,
	})
	if err != nil {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnavailable,
			Provider:   "codex",
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     err.Error(),
		}
	}
	if err := conn.WriteText(b); err != nil {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnavailable,
			Provider:   "codex",
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     err.Error(),
		}
	}
	if c.daemon != nil && req.ThreadID != "" {
		c.daemon.clearPendingActionOptimistic(req.ThreadID)
	}
	return agents.NodeRespondPendingResult{
		Accepted: true,
		Via:      "codex_app_server",
		ActionID: p.ActionID,
		Decision: p.Decision,
	}, nil
}

func buildCodexPendingResponse(req codexPendingReq, p agents.NodeRespondPendingParams) (any, *agents.CapabilityError) {
	switch req.Method {
	case "item/commandExecution/requestApproval", "execCommandApproval",
		"item/fileChange/requestApproval", "applyPatchApproval", "item/permissions/requestApproval":
		return buildCodexApprovalResponse(req, p)
	case "item/tool/requestUserInput":
		return buildCodexUserInputResponse(req, p)
	case "mcpServer/elicitation/request":
		return buildCodexElicitationResponse(p), nil
	default:
		return nil, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnsupported,
			Provider:   "codex",
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     fmt.Sprintf("unsupported codex server request %q", req.Method),
		}
	}
}

func buildCodexApprovalResponse(req codexPendingReq, p agents.NodeRespondPendingParams) (any, *agents.CapabilityError) {
	if req.Method == "item/permissions/requestApproval" {
		switch p.Decision {
		case agents.DecisionApprove, agents.DecisionApproveSession:
			scope := "turn"
			if p.Decision == agents.DecisionApproveSession {
				scope = "session"
			}
			perms := req.Params["permissions"]
			if perms == nil {
				perms = map[string]any{}
			}
			return map[string]any{"permissions": perms, "scope": scope}, nil
		case agents.DecisionDeny, agents.DecisionCancel:
			return map[string]any{"permissions": map[string]any{}, "scope": "turn"}, nil
		default:
			return nil, &agents.CapabilityError{
				Code:       agents.ErrCodeCapabilityUnsupported,
				Provider:   "codex",
				SessionID:  p.SessionID,
				Capability: "remote_approve",
				Reason:     fmt.Sprintf("decision %q is not valid for %s", p.Decision, req.Method),
			}
		}
	}

	var dec string
	switch p.Decision {
	case agents.DecisionApprove:
		dec = "accept"
	case agents.DecisionApproveSession:
		dec = "acceptForSession"
	case agents.DecisionDeny:
		dec = "decline"
	case agents.DecisionCancel:
		dec = "cancel"
	default:
		return nil, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnsupported,
			Provider:   "codex",
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     fmt.Sprintf("decision %q is not valid for %s", p.Decision, req.Method),
		}
	}
	return map[string]any{"decision": dec}, nil
}

func buildCodexUserInputResponse(req codexPendingReq, p agents.NodeRespondPendingParams) (any, *agents.CapabilityError) {
	ansText := strings.TrimSpace(p.Answer)
	var firstQ map[string]any
	if qs, ok := req.Params["questions"].([]any); ok && len(qs) > 0 {
		firstQ, _ = qs[0].(map[string]any)
	}
	if ansText == "" && p.OptionIndex > 0 && firstQ != nil {
		if opts, ok := firstQ["options"].([]any); ok && p.OptionIndex <= len(opts) {
			if opt, ok := opts[p.OptionIndex-1].(map[string]any); ok {
				ansText = mapArgString(opt, "label")
			}
		}
	}
	if ansText == "" {
		return nil, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnavailable,
			Provider:   "codex",
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     "answer or valid option_index is required for requestUserInput",
		}
	}
	qid := "default"
	if firstQ != nil {
		if id := mapArgString(firstQ, "id"); id != "" {
			qid = id
		}
	}
	return map[string]any{
		"answers": map[string]any{
			qid: map[string]any{"answers": []string{ansText}},
		},
	}, nil
}

func buildCodexElicitationResponse(p agents.NodeRespondPendingParams) any {
	action := "accept"
	switch p.Decision {
	case agents.DecisionDeny:
		action = "decline"
	case agents.DecisionCancel:
		action = "cancel"
	}
	resp := map[string]any{"action": action}
	if action == "accept" && strings.TrimSpace(p.Answer) != "" {
		resp["content"] = map[string]any{"value": strings.TrimSpace(p.Answer)}
	}
	return resp
}

func (d *Daemon) clearPendingActionOptimistic(rawID string) {
	d.mu.Lock()
	var persistSeq uint64
	var persistData []byte
	if ts, ok := d.sessions[rawID]; ok && agents.IsWaitingState(ts.state) {
		prev := ts.state
		ts.state = "working"
		ts.pendingAction = nil
		snap := d.toSnapshot(ts)
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Summary:   "state -> working",
			Payload:   map[string]any{"old_state": prev, "new_state": "working"},
		})
		persistSeq, persistData = d.snapshotPersistLocked()
	}
	d.mu.Unlock()
	d.writePersistedSessions(persistSeq, persistData)
}

func (d *Daemon) clearPendingActionIfMatch(rawID, actionID string) {
	d.mu.Lock()
	var persistSeq uint64
	var persistData []byte
	if ts, ok := d.sessions[rawID]; ok && agents.IsWaitingState(ts.state) {
		if ts.pendingAction["action_id"] == actionID {
			prev := ts.state
			ts.state = "working"
			ts.pendingAction = nil
			snap := d.toSnapshot(ts)
			d.enqueueEventLocked(agents.NodeEventPush{
				Session:   snap,
				EventKind: agents.EventStateUpdate,
				Summary:   "state -> working (resolved elsewhere)",
				Payload:   map[string]any{"old_state": prev, "new_state": "working"},
			})
			persistSeq, persistData = d.snapshotPersistLocked()
		}
	}
	d.mu.Unlock()
	d.writePersistedSessions(persistSeq, persistData)
}
