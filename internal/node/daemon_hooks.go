package node

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

// HookResponse is returned by `fleet node` on POST /hook to enrich harness hooks with peer context and inbox items.
type HookResponse struct {
	OK         bool                   `json:"ok"`
	SessionID  string                 `json:"session_id,omitempty"`
	PeerRoster []agents.PeerSummary   `json:"peer_roster,omitempty"`
	Inbox      []agents.PeerInboxItem `json:"inbox,omitempty"`
}

func (d *Daemon) buildHookResponse(env HookEnvelope) HookResponse {
	resp := HookResponse{OK: true}
	normHarness, ok := agents.NormalizeProvider(env.Harness)
	if !ok {
		return resp
	}
	rawID, selfRepo, localPeers := d.resolveHookSelfAndLocalPeers(normHarness, env)
	if rawID != "" && rawID != "agy" && !strings.HasPrefix(rawID, "pid-") {
		if sid, _, err := agents.MakeSessionID(d.device, normHarness, rawID); err == nil {
			resp.SessionID = sid
		}
	}
	if env.Event == "SessionStart" {
		resp.PeerRoster = d.buildSessionStartPeers(resp.SessionID, selfRepo, localPeers)
	}
	if env.Event == "SessionStart" || env.Event == "PreInvocation" || env.Event == "UserPromptSubmit" {
		resp.Inbox = d.drainPeerInbox(resp.SessionID, rawID)
	}
	return resp
}

func (d *Daemon) resolveHookSelfAndLocalPeers(normHarness string, env HookEnvelope) (rawID, selfRepo string, localPeers []agents.PeerSummary) {
	rawID = strings.TrimSpace(env.RawID)
	var selfCWD string
	d.mu.Lock()
	if ts := d.sessions[rawID]; ts != nil {
		selfRepo = ts.repo
		selfCWD = ts.cwd
	} else {
		for _, ts := range d.sessions {
			pidMatch := env.PID != nil && *env.PID > 0 && ts.pid != nil && *ts.pid == *env.PID
			cwdMatch := env.CWD != "" && ts.cwd == env.CWD
			if ts.harness == normHarness && (pidMatch || cwdMatch) {
				rawID = ts.rawID
				selfRepo = ts.repo
				selfCWD = ts.cwd
				break
			}
		}
	}
	localPeers = make([]agents.PeerSummary, 0, len(d.sessions))
	for _, ts := range d.sessions {
		if strings.EqualFold(ts.state, "closed") {
			continue
		}
		sid, _, err := agents.MakeSessionID(d.device, ts.harness, ts.rawID)
		if err != nil {
			continue
		}
		caps := d.computeCapabilities(ts)
		var summary string
		if ts.lastDigest != nil {
			summary = agents.TruncateRunes(ts.lastDigest.FinalAssistant, 200)
		}
		localPeers = append(localPeers, agents.PeerSummary{
			SessionID:   sid,
			Device:      d.device,
			Harness:     ts.harness,
			Backend:     ts.backend,
			Name:        ts.name,
			Title:       ts.title,
			Repo:        ts.repo,
			Branch:      ts.branch,
			CWD:         ts.cwd,
			State:       ts.state,
			Summary:     summary,
			CanFollowUp: caps.FollowUpIdle.OK || caps.QueueWhileBusy.OK,
		})
	}
	d.mu.Unlock()

	if selfRepo == "" {
		selfRepo = filepath.Base(cmp.Or(selfCWD, env.CWD))
		if selfRepo == "." || selfRepo == "/" {
			selfRepo = ""
		}
	}
	return rawID, selfRepo, localPeers
}

func (d *Daemon) buildSessionStartPeers(selfSessionID, selfRepo string, localPeers []agents.PeerSummary) []agents.PeerSummary {
	d.gatewayMu.RLock()
	remotePeers := slices.Clone(d.peers)
	d.gatewayMu.RUnlock()

	byID := make(map[string]agents.PeerSummary, len(remotePeers)+len(localPeers))
	for _, p := range remotePeers {
		if strings.EqualFold(p.State, "closed") || p.SessionID == "" {
			continue
		}
		byID[p.SessionID] = p
	}
	for _, p := range localPeers {
		if _, exists := byID[p.SessionID]; !exists {
			byID[p.SessionID] = p
		}
	}
	delete(byID, selfSessionID)
	peers := make([]agents.PeerSummary, 0, len(byID))
	for _, p := range byID {
		peers = append(peers, p)
	}
	rank := func(p agents.PeerSummary) int {
		if selfRepo != "" && strings.EqualFold(p.Repo, selfRepo) {
			return 0
		}
		if p.Device == d.device {
			return 1
		}
		return 2
	}
	slices.SortFunc(peers, func(a, b agents.PeerSummary) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		return strings.Compare(cmp.Or(a.Name, a.SessionID), cmp.Or(b.Name, b.SessionID))
	})
	if len(peers) > 8 {
		peers = peers[:8]
	}
	return peers
}

func (d *Daemon) drainPeerInbox(sessionID, rawID string) []agents.PeerInboxItem {
	d.gatewayMu.Lock()
	if len(d.peerInbox) == 0 {
		d.gatewayMu.Unlock()
		return nil
	}
	var keys []string
	if sessionID != "" {
		keys = append(keys, sessionID)
	}
	if rawID != "" && rawID != sessionID {
		keys = append(keys, rawID)
	}
	var drained []agents.PeerInboxItem
	for _, k := range keys {
		q := d.peerInbox[k]
		if len(q) == 0 {
			continue
		}
		take := min(len(q), 5-len(drained))
		drained = append(drained, q[:take]...)
		if take >= len(q) {
			delete(d.peerInbox, k)
		} else {
			d.peerInbox[k] = q[take:]
		}
		if len(drained) >= 5 {
			break
		}
	}
	d.gatewayMu.Unlock()

	var ackIDs []string
	for _, item := range drained {
		if id := strings.TrimSpace(item.ID); id != "" {
			ackIDs = append(ackIDs, id)
		}
	}
	if len(ackIDs) > 0 {
		d.mu.Lock()
		d.enqueueLocked(agents.NodeFrame{
			Type:         "peer_inbox_ack",
			PeerInboxAck: &agents.NodePeerInboxAck{IDs: ackIDs},
		})
		d.mu.Unlock()
	}
	return drained
}

func (d *Daemon) handleLocalHook(w http.ResponseWriter, r *http.Request) {
	var env HookEnvelope
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&env); err != nil {
		http.Error(w, "invalid hook payload", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 6*time.Second)
	defer cancel()
	d.ProcessHook(ctx, env)
	resp := d.buildHookResponse(env)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

type hookPhaseResult struct {
	exists              bool
	prevState           string
	effState            string
	suppressWaiting     bool
	redundantIdleNotify bool
	needIdleResolve     bool
	resolvePID          *int
	activeSubagents     map[string]string
	mySeq               uint64
	turnNum             int
	cwd                 string
	tp                  string
	fastDone            bool
}

func (d *Daemon) isUntrackedAgySubagent(normHarness, rawID string) bool {
	if normHarness != "antigravity" {
		return false
	}
	d.mu.Lock()
	_, alreadyTracked := d.sessions[rawID]
	d.mu.Unlock()
	if alreadyTracked {
		return false
	}
	st, err := d.checkAgyStatus(rawID)
	return err == nil && st.IsSubagent
}

func isIntermediateWorkingHook(env HookEnvelope, exists bool, prevState, effState string) bool {
	return exists && prevState == effState && effState == "working" &&
		env.ToolError == "" && (env.Event == "PostToolUse" || env.Event == "PreToolUse")
}

func isRedundantIdleDigest(cur *trackedSession, env HookEnvelope, digest *agents.TurnDigest) bool {
	if digest == nil {
		return true
	}
	if cur.lastDigest == nil {
		return false
	}
	return strings.TrimSpace(env.LastAssistantMessage) == "" ||
		strings.TrimSpace(digest.FinalAssistant) == strings.TrimSpace(cur.lastDigest.FinalAssistant)
}

func cloneOptionalIntPtr(p *int) *int {
	if p == nil || *p <= 0 {
		return nil
	}
	v := *p
	return &v
}

func (d *Daemon) commitHookUpdate(rawID string, env HookEnvelope, phase hookPhaseResult, repo, branch, gitStatus, diffStat, gitRemoteURL, probedRemoteURL string, digest *agents.TurnDigest, freshArts []agents.ArtifactInfo, resolvedPending map[string]string) {
	d.mu.Lock()
	cur, ok := d.sessions[rawID]
	if !ok || cur.hookSeq != phase.mySeq {
		d.mu.Unlock()
		return
	}
	if phase.needIdleResolve {
		if phase.effState == "idle" && len(cur.activeSubagents) > 0 {
			phase.effState = "waiting_process"
			resolvedPending = buildWaitingProcessAction(cur.activeSubagents, nil, env.Event)
		}
		cur.state = phase.effState
		if phase.effState == "waiting_process" {
			cur.pendingAction = maps.Clone(resolvedPending)
		} else {
			cur.pendingAction = nil
		}
	}
	if repo != "" {
		cur.repo = repo
	}
	if branch != "" {
		cur.branch = branch
	}
	if gitRemoteURL != "" {
		cur.gitRemoteURL = gitRemoteURL
	}
	remoteURLChanged := false
	if probedRemoteURL != "" && probedRemoteURL != cur.remoteURL {
		cur.remoteURL = probedRemoteURL
		remoteURLChanged = true
	}
	cur.gitStatus = gitStatus
	cur.gitDiffStat = diffStat
	_, cur.artifacts = diffArtifacts(cur.artifacts, freshArts)
	if !remoteURLChanged && phase.redundantIdleNotify && phase.effState == "idle" && isRedundantIdleDigest(cur, env, digest) {
		seq, persistData := d.snapshotPersistLocked()
		d.mu.Unlock()
		d.writePersistedSessions(seq, persistData)
		return
	}
	if digest != nil {
		cur.lastDigest = digest
		cur.turnCount = digest.TurnNumber
		cur.resetProgressLocked()
	} else if phase.effState == "idle" {
		cur.resetProgressLocked()
	}
	d.enqueueHookEventLocked(cur, env, phase.effState, phase.prevState, phase.exists, phase.suppressWaiting, phase.turnNum, digest)
	seq, persistData := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, persistData)
}

// ProcessHook ingests a local lifecycle hook, applies edge filtering, updates local state, and emits normalized events.
func (d *Daemon) ProcessHook(ctx context.Context, env HookEnvelope) {
	normHarness, ok := agents.NormalizeProvider(env.Harness)
	if !ok {
		return
	}
	backend := strings.ToLower(strings.TrimSpace(env.Backend))
	if backend == "standalone" || backend == "tmux" {
		return
	}
	rawID := strings.TrimSpace(env.RawID)
	state := strings.ToLower(strings.TrimSpace(env.State))
	if state == "exited" || state == "closed" {
		d.handleSessionEndHook(ctx, normHarness, rawID, env)
		return
	}
	if rawID == "" || strings.HasPrefix(rawID, "pid-") {
		return
	}
	if env.Event == "SubagentStart" || env.Event == "SubagentStop" {
		d.processSubagentHook(ctx, normHarness, rawID, env)
		return
	}
	if d.isUntrackedAgySubagent(normHarness, rawID) {
		return
	}
	if normHarness == "codex" && env.Event == "PermissionRequest" && state == "waiting_permission" && d.opts.CodexPermissionGrace > 0 {
		d.scheduleCodexPermissionDebounce(ctx, normHarness, rawID, env)
		return
	}
	d.processHookResolved(ctx, normHarness, rawID, env, state, 0)
}

func (d *Daemon) matchSessionForEndHookLocked(normHarness, rawID string, env HookEnvelope) (string, *trackedSession) {
	resolvedID := rawID
	if resolvedID != "" {
		if ts, ok := d.sessions[resolvedID]; ok {
			return resolvedID, ts
		}
	}
	envBlock := strings.TrimSpace(env.RexBlock)
	envSess := strings.TrimSpace(env.RexSession)
	envName := strings.TrimSpace(env.Name)
	envBackend := strings.TrimSpace(env.Backend)
	for id, ts := range d.sessions {
		if ts.harness != normHarness {
			continue
		}
		if env.PID != nil && *env.PID > 0 && ts.pid != nil && *ts.pid == *env.PID {
			return id, ts
		}
		if envBlock != "" && ts.rexBlock == envBlock {
			return id, ts
		}
		if envSess != "" && ts.rexSession == envSess {
			return id, ts
		}
		if envName != "" && strings.EqualFold(ts.name, envName) &&
			(envBackend == agents.BackendRex || ts.backend == agents.BackendRex) {
			return id, ts
		}
	}
	return resolvedID, nil
}

func (d *Daemon) handleSessionEndHook(ctx context.Context, normHarness, rawID string, env HookEnvelope) {
	reason := "session_end_hook"
	if strings.TrimSpace(env.StopReason) == "rex_session_exited" {
		reason = "rex_session_exited"
	}
	d.mu.Lock()
	resolvedID, ts := d.matchSessionForEndHookLocked(normHarness, rawID, env)
	envBackend := strings.TrimSpace(env.Backend)
	wasManaged := envBackend == agents.BackendRex || (ts != nil && ts.backend == agents.BackendRex)
	var tsTranscript string
	var seq uint64
	var data []byte
	if ts != nil {
		resolvedID = ts.rawID
		tsTranscript = ts.transcriptPath
		seq, data = d.closeTrackedSessionLocked(ts, reason)
	}
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
	if normHarness != "codex" || session.ValidateUUID(resolvedID) != nil {
		return
	}
	if reason == "rex_session_exited" {
		d.archiveCodexThreadAsync(ctx, resolvedID)
		return
	}
	transcriptPath := cmp.Or(strings.TrimSpace(env.Transcript), tsTranscript)
	if session.CodexThreadArchivedOnDisk(resolvedID, transcriptPath) {
		if d.codexAS != nil {
			d.codexAS.forgetThread(resolvedID, true)
		}
		if wasManaged || session.HasManagedCodexTerminalByRawIDCtx(ctx, resolvedID) {
			d.killArchivedTerminalAsync(session.HarnessCodex, resolvedID)
		}
		return
	}
	if wasManaged && !session.HasManagedCodexTerminalByRawIDCtx(ctx, resolvedID) {
		d.archiveCodexThreadAsync(ctx, resolvedID)
	}
}

func (d *Daemon) processHookResolved(ctx context.Context, normHarness, rawID string, env HookEnvelope, state string, expectedDebounceSeq uint64) {
	phase := d.beginHookUpdateWithDebounce(normHarness, rawID, env, state, expectedDebounceSeq)
	if phase.fastDone {
		return
	}
	var resolvedPending map[string]string
	if phase.needIdleResolve {
		phase.effState, resolvedPending = d.resolveIdleOrWaitingProcessSnapshot(ctx, normHarness, rawID, env, phase.resolvePID, phase.activeSubagents)
	}

	repo, branch, gitStatus, diffStat := CollectGitInfo(ctx, phase.cwd)
	gitRemoteURL := CollectGitRemoteURL(ctx, phase.cwd)
	var probedRemoteURL string
	if normHarness == "antigravity" {
		d.mu.Lock()
		var probeTarget *trackedSession
		if ts, ok := d.sessions[rawID]; ok && needsAntigravityRemoteURLProbe(ts.remoteURL, ts.rawID) {
			probeTarget = cloneTrackedSession(ts)
		}
		d.mu.Unlock()
		if probeTarget != nil {
			probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			probedRemoteURL = d.probeAntigravityRemoteURL(probeCtx, probeTarget)
			cancel()
		}
	}
	var digest *agents.TurnDigest
	if phase.effState == "idle" || phase.effState == "waiting_process" {
		digest = BuildTurnDigest(ctx, TurnDigestOpts{
			Harness:           normHarness,
			RawID:             rawID,
			TranscriptPath:    phase.tp,
			CWD:               phase.cwd,
			StopReason:        env.StopReason,
			HookLastAssistant: env.LastAssistantMessage,
			GitBranch:         branch,
			GitDiffStat:       diffStat,
			TurnNum:           phase.turnNum,
			FlushWait:         d.opts.DigestFlushWait,
		})
	}
	freshArts := d.collectArtifacts(normHarness, rawID, phase.cwd)
	d.commitHookUpdate(rawID, env, phase, repo, branch, gitStatus, diffStat, gitRemoteURL, probedRemoteURL, digest, freshArts, resolvedPending)
}
