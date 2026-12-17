package node

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
)

func (d *Daemon) cancelPermDebounceLocked(ts *trackedSession) {
	if ts == nil {
		return
	}
	ts.permDebounceSeq++
	if ts.permDebounceTimer != nil {
		ts.permDebounceTimer.Stop()
		ts.permDebounceTimer = nil
	}
	ts.permDebouncePending = nil
}

func (d *Daemon) stopAllPermDebounceTimers() {
	d.mu.Lock()
	d.stopped = true
	for _, ts := range d.sessions {
		d.cancelPermDebounceLocked(ts)
	}
	d.mu.Unlock()
}

func (d *Daemon) persistIfHookMetaChangedLocked(changed bool) (uint64, []byte) {
	if !changed {
		return 0, nil
	}
	return d.snapshotPersistLocked()
}

func (d *Daemon) scheduleCodexPermissionDebounce(ctx context.Context, normHarness, rawID string, env HookEnvelope) {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	ts, _ := d.ensureHookTrackedSessionLocked(normHarness, rawID, env)
	metaChanged := applyHookMetadataLocked(ts, env)
	if !strings.HasPrefix(rawID, "pid-") && d.coalescePIDPlaceholdersLocked(ts, env.PID, env.Transcript) {
		metaChanged = true
	}
	if ts.state == "" {
		ts.state = "working"
		metaChanged = true
	}
	// A hook for the same approval can arrive after the app-server request.
	// Keep the authoritative request even when the hook uses a different tool name.
	if ts.permDebouncePending["source"] == "app_server" || ts.pendingAction["source"] == "app_server" {
		seq, data := d.persistIfHookMetaChangedLocked(metaChanged)
		d.mu.Unlock()
		d.writePersistedSessions(seq, data)
		return
	}
	if ts.state == "waiting_permission" && isSameWaitingPrompt(ts.pendingAction, env.PendingAction) {
		pendingChanged := mergePendingActionMissing(ts.pendingAction, env.PendingAction)
		seq, persistData := d.persistIfHookMetaChangedLocked(metaChanged || pendingChanged)
		d.mu.Unlock()
		d.writePersistedSessions(seq, persistData)
		return
	}
	if ts.permDebounceTimer != nil && isSameWaitingPrompt(ts.permDebouncePending, env.PendingAction) {
		mergePendingActionMissing(ts.permDebouncePending, env.PendingAction)
		seq, persistData := d.persistIfHookMetaChangedLocked(metaChanged)
		d.mu.Unlock()
		d.writePersistedSessions(seq, persistData)
		return
	}
	d.cancelPermDebounceLocked(ts)
	seq := ts.permDebounceSeq
	ts.permDebouncePending = maps.Clone(env.PendingAction)
	envCopy := env
	envCopy.RawID = rawID
	envCopy.PendingAction = maps.Clone(env.PendingAction)
	baseCtx := context.WithoutCancel(ctx)
	ts.permDebounceTimer = time.AfterFunc(d.opts.CodexPermissionGrace, func() {
		d.fireCodexPermissionDebounce(baseCtx, rawID, seq, envCopy)
	})
	persistSeq, persistData := d.persistIfHookMetaChangedLocked(metaChanged)
	d.mu.Unlock()
	d.writePersistedSessions(persistSeq, persistData)
}

func (d *Daemon) fireCodexPermissionDebounce(parentCtx context.Context, rawID string, seq uint64, env HookEnvelope) {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	ts, ok := d.sessions[rawID]
	if !ok || ts.permDebounceSeq != seq || ts.state == "closed" || ts.state == "idle" || ts.state == "waiting_question" {
		d.mu.Unlock()
		return
	}
	ts.permDebounceTimer = nil
	ts.permDebouncePending = nil
	snapTS := cloneTrackedSession(ts)
	d.mu.Unlock()

	ctx, cancel := context.WithTimeout(parentCtx, 6*time.Second)
	defer cancel()
	if d.codexAS != nil && d.codexAS.isThreadLoaded(rawID) && d.codexAS.confirmNoApproval(ctx, rawID) {
		return
	}
	if tgt, ok := resolvePTYTarget(snapTS); ok {
		if screen, err := d.capturePTYTail(ctx, tgt); err == nil && !looksLikeWaitingPrompt(screen) {
			return
		}
	}
	d.processHookResolved(ctx, "codex", rawID, env, "waiting_permission", seq)
}

// PermissionRequest can precede automatic review. A long-running command can
// still be executing when the grace period ends, before PostToolUse arrives.
func (c *codexAppServerClient) confirmNoApproval(ctx context.Context, threadID string) bool {
	raw, err := c.call(ctx, "thread/read", map[string]any{"threadId": threadID, "includeTurns": false})
	if err != nil {
		return false
	}
	var resp struct {
		Thread struct {
			Status struct {
				Type  string   `json:"type"`
				Flags []string `json:"activeFlags"`
			} `json:"status"`
		} `json:"thread"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return false
	}
	status := resp.Thread.Status
	return status.Type == "idle" || (status.Type == "active" && status.Flags != nil && !slices.Contains(status.Flags, "waitingOnApproval"))
}

func (d *Daemon) resolveHookTargetSessionLocked(normHarness, rawID string, env HookEnvelope, expectedDebounceSeq uint64) (*trackedSession, bool, bool) {
	if expectedDebounceSeq != 0 {
		ts, exists := d.sessions[rawID]
		if d.stopped || !exists || ts.permDebounceSeq != expectedDebounceSeq || ts.state == "closed" || ts.state == "idle" || ts.state == "waiting_question" {
			return nil, false, false
		}
		ts.permDebounceSeq++
		return ts, true, true
	}
	ts, exists := d.ensureHookTrackedSessionLocked(normHarness, rawID, env)
	// A parallel tool can finish while the app server is waiting on a different command.
	if normHarness == "codex" && (env.Event == "PostToolUse" || env.Event == "PreToolUse") && env.State == "working" {
		id := cmp.Or(ts.permDebouncePending["action_id"], ts.pendingAction["action_id"])
		if strings.HasPrefix(id, "codex-as:") && d.codexAS.hasPendingAction(id) {
			return ts, exists, false
		}
	}
	d.cancelPermDebounceLocked(ts)
	return ts, exists, true
}

func (d *Daemon) beginHookUpdateWithDebounce(normHarness, rawID string, env HookEnvelope, state string, expectedDebounceSeq uint64) hookPhaseResult {
	d.mu.Lock()
	ts, exists, ok := d.resolveHookTargetSessionLocked(normHarness, rawID, env, expectedDebounceSeq)
	if !ok {
		d.mu.Unlock()
		return hookPhaseResult{fastDone: true}
	}
	prevState := ts.state
	redundantIdle := exists && prevState == "idle" && state == "idle" && env.Event == "Notification"
	metaChanged := applyHookMetadataLocked(ts, env)
	if !strings.HasPrefix(rawID, "pid-") && d.coalescePIDPlaceholdersLocked(ts, env.PID, env.Transcript) {
		metaChanged = true
	}
	candidateState := cmp.Or(state, prevState)
	if isIntermediateWorkingHook(env, exists, prevState, candidateState) {
		ts.pendingTurnCompleteAt = time.Time{}
		ts.pendingFinalAssistant = ""
		seq, persistData := d.persistIfHookMetaChangedLocked(metaChanged)
		d.mu.Unlock()
		d.writePersistedSessions(seq, persistData)
		return hookPhaseResult{fastDone: true}
	}
	effState, suppressWaiting, pendingChanged := applyHookEnvelopeLocked(ts, env, state, prevState)
	if suppressWaiting && env.ToolError == "" {
		seq, persistData := d.persistIfHookMetaChangedLocked(metaChanged || pendingChanged)
		d.mu.Unlock()
		d.writePersistedSessions(seq, persistData)
		return hookPhaseResult{fastDone: true}
	}
	ts.hookSeq++
	mySeq := ts.hookSeq
	if env.Event == "UserPromptSubmit" || (normHarness == "antigravity" && env.Event == "PreInvocation") || effState == "idle" {
		ts.resetProgressLocked()
	}
	resolvePID := cloneOptionalIntPtr(env.PID)
	if resolvePID == nil {
		resolvePID = cloneOptionalIntPtr(ts.pid)
	}
	var subCopy map[string]string
	if len(ts.activeSubagents) > 0 {
		subCopy = make(map[string]string, len(ts.activeSubagents))
		maps.Copy(subCopy, ts.activeSubagents)
	}
	turnNum := ts.turnCount + 1
	if redundantIdle {
		turnNum = max(ts.turnCount, 1)
	}
	res := hookPhaseResult{
		exists:              exists,
		prevState:           prevState,
		effState:            effState,
		suppressWaiting:     suppressWaiting,
		redundantIdleNotify: redundantIdle,
		needIdleResolve:     state == "idle" && env.Event != "StopFailure",
		resolvePID:          resolvePID,
		activeSubagents:     subCopy,
		mySeq:               mySeq,
		turnNum:             turnNum,
		cwd:                 ts.cwd,
		tp:                  ts.transcriptPath,
	}
	d.mu.Unlock()
	return res
}
