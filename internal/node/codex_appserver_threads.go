package node

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func parseActiveTurnIDFromResume(raw json.RawMessage) string {
	var resp struct {
		Thread struct {
			Turns []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return ""
	}
	for _, t := range slices.Backward(resp.Thread.Turns) {
		if t.Status == "inProgress" && t.ID != "" {
			return t.ID
		}
	}
	return ""
}

func (c *codexAppServerClient) subscribeThread(ctx context.Context, threadID string) {
	if threadID == "" || ctx == nil || ctx.Err() != nil {
		return
	}
	c.mu.Lock()
	if !c.connected || c.conn == nil || c.subscribedThreads[threadID] || c.subscribing[threadID] || c.ephemeralThreads[threadID] {
		c.mu.Unlock()
		return
	}
	c.subscribing[threadID] = true
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.subscribing, threadID)
		c.mu.Unlock()
	}()

	subCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := c.call(subCtx, "thread/resume", map[string]any{"threadId": threadID})
	if err != nil {
		return
	}
	th, activeTurnID, skip := c.parseSubscribedCodexThread(threadID, raw)
	if skip {
		return
	}

	c.mu.Lock()
	if !c.connected || c.conn == nil || c.ephemeralThreads[threadID] {
		c.mu.Unlock()
		return
	}
	c.loadedThreads[threadID] = true
	c.subscribedThreads[threadID] = true
	if activeTurnID != "" && c.activeTurns[threadID] == "" {
		c.activeTurns[threadID] = activeTurnID
	}
	c.mu.Unlock()

	if th != nil && c.daemon != nil {
		info := parseCodexThreadInfo(th)
		allowRex := codexThreadCreatedRecently(info, 2*time.Minute)
		c.ensureAppThreadSession(ctx, th, allowRex)
	}
	c.pushCapabilitiesSnapshot(threadID)
}

func (c *codexAppServerClient) parseSubscribedCodexThread(threadID string, raw json.RawMessage) (map[string]any, string, bool) {
	var resp struct {
		Thread map[string]any `json:"thread"`
	}
	var th map[string]any
	if json.Unmarshal(raw, &resp) == nil {
		th = resp.Thread
	}
	if th != nil && (isEphemeralCodexThread(th) || isSubagentCodexThread(th)) && (c.daemon == nil || !c.daemon.hasSession(threadID)) {
		c.mu.Lock()
		c.ephemeralThreads[threadID] = true
		delete(c.loadedThreads, threadID)
		c.mu.Unlock()
		return nil, "", true
	}
	return th, parseActiveTurnIDFromResume(raw), false
}

func (c *codexAppServerClient) pushCapabilitiesSnapshot(threadID string) {
	if c.daemon == nil || threadID == "" {
		return
	}
	c.daemon.mu.Lock()
	ts, ok := c.daemon.sessions[threadID]
	if !ok {
		c.daemon.mu.Unlock()
		return
	}
	snap := c.daemon.toSnapshot(ts)
	c.daemon.enqueueEventLocked(agents.NodeEventPush{
		Session:   snap,
		EventKind: agents.EventStateUpdate,
		Summary:   "codex app-server capabilities updated",
	})
	c.daemon.mu.Unlock()
}

func isEphemeralCodexThread(th map[string]any) bool {
	if th == nil {
		return false
	}
	eph, ok := th["ephemeral"].(bool)
	return ok && eph
}

func (c *codexAppServerClient) handleThreadStatusChanged(threadID string, params map[string]any) {
	if threadID == "" {
		return
	}
	statusObj, _ := params["status"].(map[string]any)
	status := cmp.Or(mapArgString(statusObj, "type"), mapArgString(params, "status"))
	switch status {
	case "active":
		c.mu.Lock()
		ephemeral := c.ephemeralThreads[threadID]
		if !ephemeral {
			c.loadedThreads[threadID] = true
		}
		alreadySub := c.subscribedThreads[threadID]
		runCtx := c.runCtx
		c.mu.Unlock()
		if !ephemeral && !alreadySub && runCtx != nil {
			go c.subscribeThread(runCtx, threadID)
		}
	case "idle":
		c.finishThreadRequests(threadID)
		c.mu.Lock()
		ephemeral := c.ephemeralThreads[threadID]
		if !ephemeral {
			c.loadedThreads[threadID] = true
		}
		_, hadTurn := c.activeTurns[threadID]
		delete(c.activeTurns, threadID)
		c.mu.Unlock()
		if !ephemeral && hadTurn {
			c.pushCapabilitiesSnapshot(threadID)
		}
	case "notLoaded":
		c.finishThreadRequests(threadID)
		c.mu.Lock()
		wasLoaded := c.loadedThreads[threadID]
		delete(c.loadedThreads, threadID)
		delete(c.subscribedThreads, threadID)
		delete(c.activeTurns, threadID)
		delete(c.agentTextBuf, threadID)
		c.mu.Unlock()
		if wasLoaded {
			c.pushCapabilitiesSnapshot(threadID)
		}
	default:
		kind := strings.ToLower(status)
		if kind == "failed" || strings.Contains(kind, "error") {
			c.finishTurn(threadID)
			c.pushCodexError(threadID, "thread", status, codexErrorReason(statusObj, params))
		}
	}
}

func (c *codexAppServerClient) handleThreadLifecycleNotification(ctx context.Context, method, threadID string, params map[string]any) {
	switch method {
	case "thread/started":
		c.handleCodexThreadStarted(ctx, threadID, params)
	case "thread/unarchived":
		if threadID == "" {
			return
		}
		c.mu.Lock()
		connected := c.connected
		c.mu.Unlock()
		if connected && ctx != nil {
			go c.subscribeThread(ctx, threadID)
		}
	case "thread/name/updated":
		if threadID == "" || c.daemon == nil {
			return
		}
		if title := strings.TrimSpace(mapArgString(params, "threadName")); title != "" {
			c.daemon.updateCodexThreadTitle(threadID, title)
		}
	case "thread/status/changed":
		c.handleThreadStatusChanged(threadID, params)
	case "thread/closed", "thread/archived", "thread/deleted":
		c.handleCodexThreadClosedOrArchived(ctx, method, threadID)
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

func (c *codexAppServerClient) handleCodexThreadStarted(ctx context.Context, threadID string, params map[string]any) {
	id := threadID
	var th map[string]any
	if m, ok := params["thread"].(map[string]any); ok {
		th = m
		if tid := mapArgString(m, "id"); tid != "" {
			id = tid
		}
	}
	if id == "" {
		return
	}
	if (isEphemeralCodexThread(th) || isSubagentCodexThread(th)) && (c.daemon == nil || !c.daemon.hasSession(id)) {
		c.mu.Lock()
		c.ephemeralThreads[id] = true
		c.mu.Unlock()
		return
	}
	c.mu.Lock()
	c.loadedThreads[id] = true
	connected := c.connected
	alreadySub := c.subscribedThreads[id]
	c.mu.Unlock()
	if th != nil && c.daemon != nil {
		c.ensureAppThreadSession(ctx, th, true)
	}
	if !alreadySub && connected && ctx != nil {
		go c.subscribeThread(ctx, id)
	}
}

func (c *codexAppServerClient) forgetThread(threadID string, clearAutoRex bool) {
	if c == nil || threadID == "" {
		return
	}
	c.mu.Lock()
	delete(c.loadedThreads, threadID)
	delete(c.subscribedThreads, threadID)
	delete(c.ephemeralThreads, threadID)
	delete(c.activeTurns, threadID)
	delete(c.agentTextBuf, threadID)
	if clearAutoRex {
		delete(c.autoRexSpawned, threadID)
	}
	c.mu.Unlock()
	// Clear requests after closing to avoid a spurious working event.
	c.finishThreadRequests(threadID)
}

func (c *codexAppServerClient) handleCodexThreadClosedOrArchived(ctx context.Context, method, threadID string) {
	if threadID == "" {
		return
	}
	c.mu.Lock()
	delete(c.loadedThreads, threadID)
	delete(c.subscribedThreads, threadID)
	delete(c.ephemeralThreads, threadID)
	delete(c.activeTurns, threadID)
	delete(c.agentTextBuf, threadID)
	if method != "thread/closed" {
		delete(c.autoRexSpawned, threadID)
	}
	c.mu.Unlock()
	if c.daemon != nil {
		c.daemon.closeCodexThreadWithReason(ctx, threadID, method)
	}
	// Clear requests after closing to avoid a spurious working event.
	c.finishThreadRequests(threadID)
}

// A turn may end without a separate serverRequest/resolved notification.
func (c *codexAppServerClient) finishThreadRequests(threadID string) {
	var ids []string
	c.mu.Lock()
	for id, req := range c.pending {
		if req.ThreadID == threadID {
			ids = append(ids, id)
			delete(c.pending, id)
		}
	}
	c.mu.Unlock()
	if c.daemon != nil {
		for _, id := range ids {
			c.daemon.clearPendingActionIfMatch(threadID, id)
		}
	}
}
