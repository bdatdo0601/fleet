package node

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/agents"
)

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
