package node

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

type trackedSession struct {
	harness               string
	backend               string
	rawID                 string
	pid                   *int
	cwd                   string
	repo                  string
	branch                string
	name                  string
	explicitName          bool
	title                 string
	state                 string
	stopReason            string
	pendingAction         map[string]string
	activeSubagents       map[string]string
	gitStatus             string
	gitDiffStat           string
	transcriptPath        string
	claudeSocket          string
	claudeToken           string
	agyLSAddress          string
	agyCSRFToken          string
	rexSession            string
	rexBlock              string
	tmuxPane              string
	remoteURL             string
	gitRemoteURL          string
	actionSeq             uint64
	hookSeq               uint64
	permDebounceSeq       uint64
	permDebounceTimer     *time.Timer
	permDebouncePending   map[string]string
	turnStartedAt         time.Time
	pendingTurnCompleteAt time.Time
	pendingFinalAssistant string
	progress              *progressTracker
	lastDigest            *agents.TurnDigest
	turnCount             int
	artifacts             map[string]agents.ArtifactInfo
}

func cloneTrackedSession(ts *trackedSession) *trackedSession {
	if ts == nil {
		return nil
	}
	cp := *ts
	cp.permDebounceTimer = nil
	cp.permDebouncePending = nil
	if ts.pid != nil {
		pid := *ts.pid
		cp.pid = &pid
	}
	if len(ts.pendingAction) > 0 {
		cp.pendingAction = cloneStringMap(ts.pendingAction)
	}
	if len(ts.activeSubagents) > 0 {
		cp.activeSubagents = cloneStringMap(ts.activeSubagents)
	}
	cp.lastDigest = cloneTurnDigest(ts.lastDigest)
	return &cp
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func (d *Daemon) computeCapabilities(ts *trackedSession) agents.EffectiveCapabilities {
	return d.driverFor(ts.harness).Capabilities(ts)
}

func (d *Daemon) toSnapshot(ts *trackedSession) agents.SessionSnapshot {
	arts := slices.Collect(maps.Values(ts.artifacts))
	if arts == nil {
		arts = []agents.ArtifactInfo{}
	}
	return agents.SessionSnapshot{
		Harness:        ts.harness,
		Backend:        ts.backend,
		RawID:          ts.rawID,
		PID:            clonePIDPtr(ts.pid),
		CWD:            ts.cwd,
		Repo:           ts.repo,
		Branch:         ts.branch,
		Name:           ts.name,
		ExplicitName:   ts.explicitName,
		Title:          ts.title,
		State:          ts.state,
		StopReason:     ts.stopReason,
		PendingAction:  cloneStringMap(ts.pendingAction),
		Capabilities:   d.computeCapabilities(ts),
		GitStatus:      ts.gitStatus,
		GitDiffStat:    ts.gitDiffStat,
		TranscriptPath: ts.transcriptPath,
		LiveProgress:   ts.snapshotLiveProgressLocked(),
		LastDigest:     cloneTurnDigest(ts.lastDigest),
		Artifacts:      arts,
		RemoteURL:      ts.remoteURL,
		GitRemoteURL:   ts.gitRemoteURL,
		RexSession:     ts.rexSession,
		RexBlock:       ts.rexBlock,
		TmuxPane:       ts.tmuxPane,
	}
}

func (d *Daemon) lookupClaudeSocket(rawID string, pid *int) (socket, token string, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ts, exists := d.sessions[rawID]; exists && ts.claudeSocket != "" {
		if d.socketLive(ts.claudeSocket) {
			return ts.claudeSocket, ts.claudeToken, true
		}
	}
	if pid != nil && *pid > 0 {
		for _, ts := range d.sessions {
			if ts.harness == "claude" && ts.pid != nil && *ts.pid == *pid && ts.claudeSocket != "" && d.socketLive(ts.claudeSocket) {
				return ts.claudeSocket, ts.claudeToken, true
			}
		}
	}
	return "", "", false
}

func (d *Daemon) socketLive(path string) bool {
	if d.opts.ProbeSocketFn != nil {
		return d.opts.ProbeSocketFn(path)
	}
	return ProbeSocketLive(path)
}

func (d *Daemon) isPIDAlive(pid int) bool {
	if d.opts.PIDAliveFn != nil {
		return d.opts.PIDAliveFn(pid)
	}
	return pidAlive(pid)
}

func (d *Daemon) checkAgyStatus(convID string) (session.AgyConversationStatus, error) {
	if d.opts.CheckAgyStatusFn != nil {
		return d.opts.CheckAgyStatusFn(convID)
	}
	return session.CheckAgyConversationStatus(convID)
}

func (d *Daemon) listAgyAppSessions() []session.AgyAppSessionInfo {
	if d.opts.ListAgyAppFn != nil {
		return d.opts.ListAgyAppFn()
	}
	return session.ListAgyAppSessions()
}

func (d *Daemon) collectArtifacts(harness, rawID, cwd string) []agents.ArtifactInfo {
	if d.opts.CollectArtifactsFn != nil {
		return d.opts.CollectArtifactsFn(harness, rawID, cwd)
	}
	return CollectSessionArtifacts(harness, rawID, cwd)
}

func diffArtifacts(prev map[string]agents.ArtifactInfo, fresh []agents.ArtifactInfo) (updated []agents.ArtifactInfo, next map[string]agents.ArtifactInfo) {
	next = make(map[string]agents.ArtifactInfo, len(fresh))
	for _, a := range fresh {
		next[a.Path] = a
		old, existed := prev[a.Path]
		if !existed || old.SHA256 != a.SHA256 {
			updated = append(updated, a)
		}
	}
	return updated, next
}

type agyGitCandidate struct {
	key string
	cwd string
}

type agyGitResult struct {
	key          string
	cwd          string
	repo         string
	branch       string
	status       string
	diffStat     string
	remoteURL    string
	gitRemoteURL string
}

func (d *Daemon) seedAgyAppSessions(ctx context.Context) {
	appSessions := d.listAgyAppSessions()
	if len(appSessions) == 0 {
		return
	}
	seeded := false
	var candidates []agyGitCandidate

	d.mu.Lock()
	for _, info := range appSessions {
		if _, ok := d.sessions[info.ConversationID]; !ok {
			d.sessions[info.ConversationID] = &trackedSession{
				harness:      "antigravity",
				backend:      agents.BackendApp,
				rawID:        info.ConversationID,
				cwd:          info.Directory,
				name:         info.Name,
				explicitName: info.Name != "",
				state:        "idle",
				artifacts:    map[string]agents.ArtifactInfo{},
			}
			candidates = append(candidates, agyGitCandidate{key: info.ConversationID, cwd: info.Directory})
			seeded = true
		}
	}
	d.mu.Unlock()

	if len(candidates) > 0 {
		results := make([]agyGitResult, 0, len(candidates))
		for _, cand := range candidates {
			repo, branch, status, diffStat := CollectGitInfo(ctx, cand.cwd)
			gitRemote := CollectGitRemoteURL(ctx, cand.cwd)
			remoteURL := d.probeAntigravityRemoteURL(ctx, &trackedSession{
				harness: "antigravity",
				backend: agents.BackendApp,
				rawID:   cand.key,
			})
			results = append(results, agyGitResult{
				key:          cand.key,
				cwd:          cand.cwd,
				repo:         repo,
				branch:       branch,
				status:       status,
				diffStat:     diffStat,
				remoteURL:    remoteURL,
				gitRemoteURL: gitRemote,
			})
		}
		d.mu.Lock()
		for _, res := range results {
			if cur, ok := d.sessions[res.key]; ok && cur.cwd == res.cwd {
				if res.repo != "" {
					cur.repo = res.repo
				}
				if res.branch != "" {
					cur.branch = res.branch
				}
				if res.remoteURL != "" && cur.remoteURL == "" {
					cur.remoteURL = res.remoteURL
				}
				if res.gitRemoteURL != "" {
					cur.gitRemoteURL = res.gitRemoteURL
				}
				cur.gitStatus = res.status
				cur.gitDiffStat = res.diffStat
			}
		}
		d.mu.Unlock()
	}

	if seeded {
		d.persistSessions()
	}
}

// Reconcile runs one authoritative reconciliation pass across Agy conversations, OS PIDs, Claude UDS sockets, and artifacts.
func (d *Daemon) Reconcile(ctx context.Context) {
	// 1. Seed any locally tracked Agy app sessions not yet in memory.
	d.seedAgyAppSessions(ctx)

	d.mu.Lock()
	coalesced := false
	for id, ts := range d.sessions {
		if !strings.HasPrefix(id, "pid-") {
			if d.coalescePIDPlaceholdersLocked(ts, nil, "") {
				coalesced = true
			}
		}
	}
	var cSeq uint64
	var cData []byte
	if coalesced {
		cSeq, cData = d.snapshotPersistLocked()
	}
	ids := make([]string, 0, len(d.sessions))
	for id := range d.sessions {
		ids = append(ids, id)
	}
	d.mu.Unlock()
	d.writePersistedSessions(cSeq, cData)

	for _, id := range ids {
		d.reconcileOne(ctx, id)
	}
	d.reconcileCodexRex(ctx)
	d.reconcileArchivedCodexTerminals(ctx)
}

func (d *Daemon) isUpgradeActive(harness string) bool {
	if d.opts.IsUpgradeActiveFn != nil {
		return d.opts.IsUpgradeActiveFn(harness)
	}
	return session.IsUpgradeActive(harness)
}

func (d *Daemon) adoptRefreshedCodexBinding(rawID, name string) bool {
	b, ok := session.LookupCodexBindingByName(name)
	if !ok || b.PID <= 0 || (b.RawID != "" && b.RawID != rawID) || !d.isPIDAlive(b.PID) {
		return false
	}
	var seq uint64
	var data []byte
	d.mu.Lock()
	if cur, exists := d.sessions[rawID]; exists {
		pidCopy := b.PID
		cur.pid = &pidCopy
		setIfChanged(&cur.rexSession, b.RexSession)
		setIfChanged(&cur.rexBlock, b.RexBlock)
		seq, data = d.snapshotPersistLocked()
	}
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
	return true
}

func (d *Daemon) reconcileAgyAppLiveness(rawID string) (bool, *session.AgyConversationStatus) {
	st, err := d.checkAgyStatus(rawID)
	if err != nil {
		return false, nil
	}
	if st.IsSubagent {
		session.ForgetAgyAppSessionByID(rawID)
		d.closeTrackedSession(rawID, "subagent")
		return true, nil
	}
	if st.Archived || st.NotFound {
		reason := "archived_in_ui"
		if st.NotFound {
			reason = "deleted_in_ui"
		}
		session.ForgetAgyAppSessionByID(rawID)
		d.closeTrackedSession(rawID, reason)
		return true, nil
	}
	if st.Title != "" {
		var persistSeq uint64
		var persistData []byte
		d.mu.Lock()
		if cur, ok := d.sessions[rawID]; ok && cur.title == "" {
			cur.title = st.Title
			persistSeq, persistData = d.snapshotPersistLocked()
		}
		d.mu.Unlock()
		d.writePersistedSessions(persistSeq, persistData)
	}
	return false, &st
}

func (d *Daemon) reconcileDeadPIDLiveness(ctx context.Context, rawID, harness, backend, name string) bool {
	if harness == session.HarnessCodex {
		if d.isUpgradeActive(harness) || (name != "" && session.HasRexRestartMarker(harness, name)) {
			return false
		}
		if name != "" && d.adoptRefreshedCodexBinding(rawID, name) {
			return false
		}
	}
	d.closeTrackedSession(rawID, "process_exited")
	if harness == session.HarnessCodex && (backend == agents.BackendRex || backend == agents.BackendTmux) {
		d.archiveCodexThreadAsync(ctx, rawID)
	}
	return true
}

func (d *Daemon) reconcileSessionLiveness(ctx context.Context, rawID, harness, backend, name string, pid *int) (bool, *session.AgyConversationStatus) {
	if harness == "antigravity" && backend == agents.BackendApp {
		return d.reconcileAgyAppLiveness(rawID)
	}
	if pid != nil && *pid > 1 && !d.isPIDAlive(*pid) {
		return d.reconcileDeadPIDLiveness(ctx, rawID, harness, backend, name), nil
	}
	return false, nil
}

func (d *Daemon) reconcileBackgroundState(ctx context.Context, rawID, harness, state string, pid *int, agyStatus *session.AgyConversationStatus) {
	switch harness {
	case "antigravity":
		if state != "waiting_process" && state != "idle" {
			return
		}
		st := agyStatus
		if st == nil {
			fetched, err := d.checkAgyStatus(rawID)
			if err != nil {
				return
			}
			st = &fetched
		}
		if !st.IdleKnown {
			return
		}
		running := st.RunState == "RUN_STATE_RUNNING" || st.RunState == "CASCADE_RUN_STATUS_RUNNING"
		if running {
			return
		}
		d.mu.Lock()
		cur, ok := d.sessions[rawID]
		if !ok {
			d.mu.Unlock()
			return
		}
		changed := false
		switch {
		case cur.state == "waiting_process" && !st.NotFullyIdle:
			cur.state = "idle"
			cur.pendingAction = nil
			changed = true
			d.enqueueEventLocked(agents.NodeEventPush{
				Session:   d.toSnapshot(cur),
				EventKind: agents.EventStateUpdate,
				Payload: map[string]any{
					"old_state":   "waiting_process",
					"new_state":   "idle",
					"stop_reason": cur.stopReason,
				},
			})
		case cur.state == "idle" && st.NotFullyIdle:
			cur.state = "waiting_process"
			cur.pendingAction = map[string]string{
				"kind":   "process",
				"detail": "Waiting on background task",
				"event":  "reconcile",
			}
			changed = true
			d.enqueueEventLocked(agents.NodeEventPush{
				Session:   d.toSnapshot(cur),
				EventKind: agents.EventStateUpdate,
				Payload: map[string]any{
					"old_state": "idle",
					"new_state": "waiting_process",
				},
			})
		}
		var persistSeq uint64
		var persistData []byte
		if changed {
			persistSeq, persistData = d.snapshotPersistLocked()
		}
		d.mu.Unlock()
		d.writePersistedSessions(persistSeq, persistData)

	case "claude", "codex":
		if state != "waiting_process" {
			return
		}
		bgProcs := d.checkBackgroundProcesses(ctx, harness, pid)
		d.mu.Lock()
		cur, ok := d.sessions[rawID]
		if !ok || cur.state != "waiting_process" {
			d.mu.Unlock()
			return
		}
		if len(cur.activeSubagents) == 0 && len(bgProcs) == 0 {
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
			cur.pendingAction = buildWaitingProcessAction(cur.activeSubagents, bgProcs, "reconcile")
		}
		persistSeq, persistData := d.snapshotPersistLocked()
		d.mu.Unlock()
		d.writePersistedSessions(persistSeq, persistData)
	}
}

func shouldProbeRemoteURL(ts *trackedSession) bool {
	if ts == nil {
		return false
	}
	switch ts.harness {
	case "claude":
		return ts.remoteURL == ""
	case "antigravity":
		return needsAntigravityRemoteURLProbe(ts.remoteURL, ts.rawID)
	default:
		return false
	}
}

func (d *Daemon) probeSessionRemoteURL(ctx context.Context, ts *trackedSession) string {
	if ts == nil {
		return ""
	}
	switch ts.harness {
	case "claude":
		return d.probeClaudeRemoteURL(ctx, ts)
	case "antigravity":
		return d.probeAntigravityRemoteURL(ctx, ts)
	default:
		return ""
	}
}

func (d *Daemon) reconcileOne(ctx context.Context, rawID string) {
	d.mu.Lock()
	ts, ok := d.sessions[rawID]
	if !ok {
		d.mu.Unlock()
		return
	}
	harness, backend, cwd, pid, state := ts.harness, ts.backend, ts.cwd, ts.pid, ts.state
	name := ts.name
	transcriptPath := ts.transcriptPath
	var remoteProbeTarget *trackedSession
	if shouldProbeRemoteURL(ts) {
		remoteProbeTarget = cloneTrackedSession(ts)
	}
	d.mu.Unlock()

	// A separate Codex app server or a disconnected node can miss the notification.
	if harness == session.HarnessCodex && session.CodexThreadArchivedOnDisk(rawID, transcriptPath) {
		d.codexAS.handleCodexThreadClosedOrArchived(ctx, "thread/archived", rawID)
		return
	}
	if harness == session.HarnessClaude && session.ClaudeTranscriptArchived(rawID, transcriptPath) {
		d.closeClaudeArchivedSession(ctx, rawID, "claude_archived_in_app")
		return
	}
	closed, agyStatus := d.reconcileSessionLiveness(ctx, rawID, harness, backend, name, pid)
	if closed {
		return
	}
	d.reconcileBackgroundState(ctx, rawID, harness, state, pid, agyStatus)

	// Refresh artifacts & git diff stat and emit filtered updates on changes.
	freshArts := d.collectArtifacts(harness, rawID, cwd)
	_, branch, status, diffStat := CollectGitInfo(ctx, cwd)
	gitRemote := CollectGitRemoteURL(ctx, cwd)
	probedRemoteURL := d.probeSessionRemoteURL(ctx, remoteProbeTarget)

	d.mu.Lock()
	cur, ok := d.sessions[rawID]
	if !ok {
		d.mu.Unlock()
		return
	}
	prevDiff := cur.gitDiffStat
	remoteURLChanged := false
	if probedRemoteURL != "" && probedRemoteURL != cur.remoteURL {
		cur.remoteURL = probedRemoteURL
		remoteURLChanged = true
	}
	if gitRemote != "" {
		cur.gitRemoteURL = gitRemote
	}
	if branch != "" {
		cur.branch = branch
	}
	cur.gitStatus = status
	cur.gitDiffStat = diffStat
	changedArts, nextMap := diffArtifacts(cur.artifacts, freshArts)
	cur.artifacts = nextMap

	snap := d.toSnapshot(cur)
	if remoteURLChanged {
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Summary:   "remote_url -> " + probedRemoteURL,
			Payload:   map[string]any{"remote_url": probedRemoteURL},
		})
	}
	for _, a := range changedArts {
		kind := agents.EventArtifactUpdate
		if a.Kind == "plan" {
			kind = agents.EventPlanUpdate
		}
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: kind,
			Summary:   "Updated " + a.Path + " (" + a.Title + ")",
			Payload:   map[string]any{"path": a.Path, "kind": a.Kind, "title": a.Title, "size_bytes": a.SizeBytes},
		})
	}
	if diffStat != "" && diffStat != prevDiff {
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventDiffSummary,
			Summary:   agents.TruncateRunes(diffStat, 200),
			Payload:   map[string]any{"branch": branch, "diff_stat": diffStat},
		})
	}
	var persistSeq uint64
	var persistData []byte
	if remoteURLChanged {
		persistSeq, persistData = d.snapshotPersistLocked()
	}
	d.mu.Unlock()
	if remoteURLChanged {
		d.writePersistedSessions(persistSeq, persistData)
	}
}

func (d *Daemon) closeTrackedSession(rawID, reason string) {
	d.mu.Lock()
	ts, ok := d.sessions[rawID]
	if !ok {
		d.mu.Unlock()
		return
	}
	seq, data := d.closeTrackedSessionLocked(ts, reason)
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}

func (d *Daemon) closeTrackedSessionLocked(ts *trackedSession, reason string) (uint64, []byte) {
	snap := d.toSnapshot(ts)
	snap.State = "closed"
	snap.CloseReason = reason
	d.cancelPermDebounceLocked(ts)
	delete(d.sessions, ts.rawID)
	d.enqueueEventLocked(agents.NodeEventPush{
		Session:   snap,
		EventKind: agents.EventStateUpdate,
		Summary:   "state -> closed (" + reason + ")",
		Payload:   map[string]any{"new_state": "closed", "close_reason": reason},
	})
	return d.snapshotPersistLocked()
}

func (d *Daemon) removeTrackedByTarget(rawID, name string) {
	d.mu.Lock()
	removed := false
	if rawID != "" {
		if ts, ok := d.sessions[rawID]; ok {
			d.cancelPermDebounceLocked(ts)
			delete(d.sessions, rawID)
			removed = true
		}
	}
	if name != "" {
		for k, ts := range d.sessions {
			if strings.EqualFold(ts.name, name) {
				d.cancelPermDebounceLocked(ts)
				delete(d.sessions, k)
				removed = true
			}
		}
	}
	var seq uint64
	var data []byte
	if removed {
		seq, data = d.snapshotPersistLocked()
	}
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}
