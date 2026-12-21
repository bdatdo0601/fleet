package node

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func matchesPIDPlaceholder(ts, other *trackedSession, envPID *int, envTranscript string) bool {
	if ts == nil || other == nil || other.harness != ts.harness {
		return false
	}
	tp := cmp.Or(ts.transcriptPath, strings.TrimSpace(envTranscript))
	if tp != "" && other.transcriptPath == tp {
		return true
	}
	pid := ts.pid
	if (pid == nil || *pid <= 0) && envPID != nil && *envPID > 0 {
		pid = envPID
	}
	return pid != nil && *pid > 0 && other.pid != nil && *other.pid == *pid
}

func adoptMissingSessionMetadataLocked(dst, src *trackedSession) {
	if dst.pid == nil && src.pid != nil && *src.pid > 0 {
		p := *src.pid
		dst.pid = &p
	}
	setIfChanged(&dst.cwd, src.cwd)
	setIfChanged(&dst.transcriptPath, src.transcriptPath)
	setIfChanged(&dst.title, src.title)
	if src.name != "" && (dst.name == "" || (!dst.explicitName && src.explicitName)) {
		dst.name = src.name
		dst.explicitName = src.explicitName
	}
	setIfChanged(&dst.rexSession, src.rexSession)
	setIfChanged(&dst.rexBlock, src.rexBlock)
	setIfChanged(&dst.tmuxPane, src.tmuxPane)
	setIfChanged(&dst.remoteURL, src.remoteURL)
	if dst.turnStartedAt.IsZero() && !src.turnStartedAt.IsZero() {
		dst.turnStartedAt = src.turnStartedAt
	}
}

func (d *Daemon) resolveHookRawIDLocked(normHarness, rawID string, env HookEnvelope) string {
	if !strings.HasPrefix(rawID, "pid-") {
		return rawID
	}
	envTP := strings.TrimSpace(env.Transcript)
	pidMatch := ""
	for id, ts := range d.sessions {
		if strings.HasPrefix(id, "pid-") || ts.harness != normHarness {
			continue
		}
		if envTP != "" && ts.transcriptPath == envTP {
			return id
		}
		if pidMatch == "" && env.PID != nil && *env.PID > 0 && ts.pid != nil && *ts.pid == *env.PID {
			pidMatch = id
		}
	}
	return cmp.Or(pidMatch, rawID)
}

func (d *Daemon) coalescePIDPlaceholdersLocked(ts *trackedSession, envPID *int, envTranscript string) bool {
	if ts == nil || strings.HasPrefix(ts.rawID, "pid-") {
		return false
	}
	coalesced := false
	for pidKey, other := range d.sessions {
		if !strings.HasPrefix(pidKey, "pid-") || pidKey == ts.rawID {
			continue
		}
		if !matchesPIDPlaceholder(ts, other, envPID, envTranscript) {
			continue
		}
		adoptMissingSessionMetadataLocked(ts, other)
		snap := d.toSnapshot(other)
		snap.State = "closed"
		snap.CloseReason = "coalesced_pid_session"
		d.cancelPermDebounceLocked(other)
		delete(d.sessions, pidKey)
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Summary:   "state -> closed (coalesced_pid_session)",
			Payload:   map[string]any{"new_state": "closed", "close_reason": "coalesced_pid_session"},
		})
		coalesced = true
	}
	return coalesced
}

func (d *Daemon) ensureHookTrackedSessionLocked(normHarness, rawID string, env HookEnvelope) (*trackedSession, bool) {
	ts, exists := d.sessions[rawID]
	if !exists {
		backend := strings.TrimSpace(env.Backend)
		if backend == "" {
			backend = agents.BackendRex
			if normHarness == "antigravity" {
				backend = agents.BackendApp
			}
		} else if normHarness == "codex" && backend == agents.BackendStandalone && env.PID == nil {
			backend = agents.BackendApp
		}
		ts = &trackedSession{
			harness:   normHarness,
			backend:   backend,
			rawID:     rawID,
			artifacts: map[string]agents.ArtifactInfo{},
		}
		d.sessions[rawID] = ts
	} else if b := strings.TrimSpace(env.Backend); b != "" {
		if b != agents.BackendStandalone || ts.backend == "" {
			ts.backend = b
		}
	}
	return ts, exists
}

func setIfChanged(dst *string, val string) bool {
	v := strings.TrimSpace(val)
	if v == "" || *dst == v {
		return false
	}
	*dst = v
	return true
}

func applyHookMetadataLocked(ts *trackedSession, env HookEnvelope) bool {
	changed := false
	if env.PID != nil && *env.PID > 0 && (ts.pid == nil || *ts.pid != *env.PID) {
		p := *env.PID
		ts.pid = &p
		changed = true
	}
	changed = setIfChanged(&ts.cwd, env.CWD) || changed
	changed = setIfChanged(&ts.transcriptPath, env.Transcript) || changed
	if v := strings.TrimSpace(env.Name); v != "" && (ts.name != v || !ts.explicitName) {
		ts.name = v
		ts.explicitName = true
		changed = true
	}
	changed = setIfChanged(&ts.title, env.Title) || changed
	if v := strings.TrimSpace(env.ClaudeSocket); v != "" && (ts.claudeSocket != v || ts.claudeToken != env.ClaudeToken) {
		ts.claudeSocket = v
		ts.claudeToken = env.ClaudeToken
		changed = true
	}
	if v := strings.TrimSpace(env.AgyLSAddress); v != "" && (ts.agyLSAddress != v || ts.agyCSRFToken != env.AgyCSRFToken) {
		ts.agyLSAddress = v
		ts.agyCSRFToken = env.AgyCSRFToken
		changed = true
	}
	changed = setIfChanged(&ts.rexSession, env.RexSession) || changed
	changed = setIfChanged(&ts.rexBlock, env.RexBlock) || changed
	changed = setIfChanged(&ts.tmuxPane, env.TmuxPane) || changed
	return changed
}

func isSameWaitingPrompt(existing, incoming map[string]string) bool {
	if len(existing) == 0 || len(incoming) == 0 {
		return false
	}
	exTool := strings.TrimSpace(existing["tool"])
	inTool := strings.TrimSpace(incoming["tool"])
	if exTool == "" || exTool != inTool {
		return false
	}
	exDetail := strings.TrimSpace(existing["detail"])
	inDetail := strings.TrimSpace(incoming["detail"])
	return inDetail == "" || exDetail == inDetail
}

func mergePendingActionMissing(dst, src map[string]string) bool {
	changed := false
	for k, v := range src {
		if k == "action_id" {
			continue
		}
		if strings.TrimSpace(v) != "" && strings.TrimSpace(dst[k]) == "" {
			dst[k] = v
			changed = true
		}
	}
	return changed
}

func applyHookEnvelopeLocked(ts *trackedSession, env HookEnvelope, state, prevState string) (effectiveState string, suppressEvent, pendingChanged bool) {
	// Generic Notification reminders (e.g., Claude Notification:permission_prompt) must not
	// overwrite an active waiting_question or specific waiting_permission prompt.
	if env.Event == "Notification" && agents.IsWaitingState(state) && agents.IsWaitingState(ts.state) {
		return ts.state, true, false
	}
	// Duplicate waiting hooks for the same prompt (e.g., PreToolUse followed by PermissionRequest)
	// preserve the existing action_id and merge any newly supplied fields without emitting twice.
	if agents.IsWaitingState(state) && ts.state == state && isSameWaitingPrompt(ts.pendingAction, env.PendingAction) {
		return ts.state, true, mergePendingActionMissing(ts.pendingAction, env.PendingAction)
	}
	ts.pendingTurnCompleteAt = time.Time{}
	ts.pendingFinalAssistant = ""
	if state != "" {
		ts.state = state
	}
	if env.Event == "UserPromptSubmit" || (ts.harness == "antigravity" && env.Event == "PreInvocation") || (prevState != "working" && ts.state == "working") {
		ts.turnStartedAt = time.Now()
	}
	if env.StopReason != "" {
		ts.stopReason = env.StopReason
	}
	if env.Event == "SessionStart" {
		ts.activeSubagents = nil
	}
	if agents.IsWaitingState(ts.state) || ts.state == "waiting_process" {
		pa := maps.Clone(env.PendingAction)
		if agents.IsWaitingState(ts.state) {
			if pa == nil {
				pa = map[string]string{}
			}
			if strings.TrimSpace(pa["action_id"]) == "" {
				ts.actionSeq++
				pa["action_id"] = fmt.Sprintf("%s:%d", ts.rawID, ts.actionSeq)
			}
		}
		ts.pendingAction = pa
	} else {
		ts.pendingAction = nil
	}
	return ts.state, false, true
}

func (d *Daemon) resolveIdleOrWaitingProcess(ctx context.Context, normHarness, rawID string, env HookEnvelope) (string, map[string]string) {
	var resolvePID *int
	var subCopy map[string]string
	d.mu.Lock()
	if ts, ok := d.sessions[rawID]; ok {
		resolvePID = cloneOptionalIntPtr(ts.pid)
		if len(ts.activeSubagents) > 0 {
			subCopy = make(map[string]string, len(ts.activeSubagents))
			maps.Copy(subCopy, ts.activeSubagents)
		}
	}
	d.mu.Unlock()
	if pid := cloneOptionalIntPtr(env.PID); pid != nil {
		resolvePID = pid
	}
	return d.resolveIdleOrWaitingProcessSnapshot(ctx, normHarness, rawID, env, resolvePID, subCopy)
}

func (d *Daemon) resolveIdleOrWaitingProcessSnapshot(ctx context.Context, normHarness, rawID string, env HookEnvelope, effPID *int, subCopy map[string]string) (string, map[string]string) {
	if normHarness == "antigravity" {
		if env.FullyIdle == nil {
			if st, err := d.checkAgyStatus(rawID); err == nil && st.NotFullyIdle {
				return "waiting_process", map[string]string{
					"kind":   "process",
					"detail": "Waiting on background task",
					"event":  env.Event,
				}
			}
		}
		return "idle", nil
	}
	if normHarness != "claude" && normHarness != "codex" {
		return "idle", nil
	}
	bgProcs := d.checkBackgroundProcesses(ctx, normHarness, effPID)
	if len(subCopy) > 0 || len(bgProcs) > 0 {
		return "waiting_process", buildWaitingProcessAction(subCopy, bgProcs, env.Event)
	}
	return "idle", nil
}

func (d *Daemon) processSubagentHook(ctx context.Context, normHarness, rawID string, env HookEnvelope) {
	subID := cmp.Or(strings.TrimSpace(env.SubagentID), "subagent")
	subType := strings.TrimSpace(env.SubagentType)

	if env.Event == "SubagentStart" {
		d.mu.Lock()
		ts, exists := d.sessions[rawID]
		if !exists {
			backend := agents.BackendRex
			if normHarness == "antigravity" {
				backend = agents.BackendApp
			}
			ts = &trackedSession{
				harness:   normHarness,
				backend:   backend,
				rawID:     rawID,
				state:     "working",
				artifacts: map[string]agents.ArtifactInfo{},
			}
			d.sessions[rawID] = ts
		}
		if env.PID != nil && *env.PID > 0 && ts.pid == nil {
			ts.pid = env.PID
		}
		if v := strings.TrimSpace(env.CWD); v != "" && ts.cwd == "" {
			ts.cwd = v
		}
		if ts.activeSubagents == nil {
			ts.activeSubagents = map[string]string{}
		}
		ts.activeSubagents[subID] = subType
		switch ts.state {
		case "idle":
			ts.state = "waiting_process"
			ts.pendingAction = buildWaitingProcessAction(ts.activeSubagents, nil, env.Event)
			d.enqueueEventLocked(agents.NodeEventPush{
				Session:   d.toSnapshot(ts),
				EventKind: agents.EventStateUpdate,
				Payload: map[string]any{
					"old_state": "idle",
					"new_state": "waiting_process",
				},
			})
		case "waiting_process":
			ts.pendingAction = buildWaitingProcessAction(ts.activeSubagents, nil, env.Event)
		}
		seq, data := d.snapshotPersistLocked()
		d.mu.Unlock()
		d.writePersistedSessions(seq, data)
		return
	}

	d.mu.Lock()
	ts, ok := d.sessions[rawID]
	if !ok {
		d.mu.Unlock()
		return
	}
	delete(ts.activeSubagents, subID)
	if ts.state != "waiting_process" || len(ts.activeSubagents) > 0 {
		if ts.state == "waiting_process" && len(ts.activeSubagents) > 0 {
			ts.pendingAction = buildWaitingProcessAction(ts.activeSubagents, nil, env.Event)
		}
		seq, data := d.snapshotPersistLocked()
		d.mu.Unlock()
		d.writePersistedSessions(seq, data)
		return
	}
	harness, pid := ts.harness, ts.pid
	d.mu.Unlock()

	bgProcs := d.checkBackgroundProcesses(ctx, harness, pid)

	d.mu.Lock()
	cur, ok := d.sessions[rawID]
	if !ok || cur.state != "waiting_process" || len(cur.activeSubagents) > 0 {
		d.mu.Unlock()
		return
	}
	if len(bgProcs) == 0 {
		cur.state = "idle"
		cur.pendingAction = nil
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   d.toSnapshot(cur),
			EventKind: agents.EventStateUpdate,
			Payload: map[string]any{
				"old_state":   "waiting_process",
				"new_state":   "idle",
				"stop_reason": cur.stopReason,
			},
		})
	} else {
		cur.pendingAction = buildWaitingProcessAction(cur.activeSubagents, bgProcs, env.Event)
	}
	seq, data := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}

// enqueueHookEventLocked performs edge filtering and enqueues while d.mu is held so
// a slower handler can never deliver an older snapshot after a newer one.
func (d *Daemon) enqueueHookEventLocked(cur *trackedSession, env HookEnvelope, state, prevState string, exists, suppressWaiting bool, turnNum int, digest *agents.TurnDigest) {
	snap := d.toSnapshot(cur)
	switch {
	case env.ToolError != "":
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventToolError,
			Summary:   agents.TruncateRunes(env.ToolError, 300),
			Payload:   map[string]any{"turn_number": turnNum},
		})
	case state == "idle" && digest != nil:
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventTurnDigest,
			Summary:   agents.TruncateRunes(cmp.Or(digest.FinalAssistant, "turn completed"), 200),
			Payload: map[string]any{
				"turn_number":    digest.TurnNumber,
				"stop_reason":    digest.StopReason,
				"files_modified": digest.FilesModified,
				"git_diff_stat":  digest.GitDiffStat,
			},
		})
	case !exists || prevState != state || (agents.IsWaitingState(state) && !suppressWaiting):
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Payload: map[string]any{
				"old_state":   prevState,
				"new_state":   state,
				"stop_reason": env.StopReason,
			},
		})
	}
}
