package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

// handleRPC runs one hub RPC. The response joins the ordered outbox of the connection that
// sent the request, so frames the RPC enqueued (for example a spawn's state_update) reach
// the hub first.
func (d *Daemon) handleRPC(ctx context.Context, gen uint64, req agents.RPCRequest) {
	resp := d.dispatchRPC(ctx, req)
	d.enqueueForGen(gen, agents.NodeFrame{Type: "rpc_resp", RPCResp: &resp})
}

func (d *Daemon) dispatchRPC(ctx context.Context, req agents.RPCRequest) agents.RPCResponse {
	resp := agents.RPCResponse{ID: req.ID}
	switch req.Method {
	case agents.RPCNodePing:
		resp.Result = json.RawMessage(`{"ok":true}`)
	case agents.RPCNodeProfile:
		d.execRPCProfile(ctx, &resp)
	case agents.RPCNodeSpawn:
		d.execRPCSpawn(ctx, req.Params, &resp)
	case agents.RPCNodeFollowUp:
		var p agents.NodeFollowUpParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = "invalid follow_up params: " + err.Error()
		} else {
			setCapRPCResponse(&resp, func() (any, *agents.CapabilityError) {
				return d.deliverFollowUp(ctx, p)
			})
		}
	case agents.RPCNodeRespondPending:
		var p agents.NodeRespondPendingParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = "invalid respond_pending params: " + err.Error()
		} else {
			setCapRPCResponse(&resp, func() (any, *agents.CapabilityError) {
				return d.deliverRespondPending(ctx, p)
			})
		}
	case agents.RPCNodeClose:
		var p agents.NodeCloseParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = "invalid close params: " + err.Error()
		} else if err := d.execClose(ctx, p); err != nil {
			resp.Error = err.Error()
		} else {
			resp.Result = json.RawMessage(`{"ok":true}`)
		}
	case agents.RPCNodeCloseAll:
		var p agents.NodeCloseAllParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = "invalid close_all params: " + err.Error()
		} else if err := d.execCloseAll(ctx, p); err != nil {
			resp.Error = err.Error()
		} else {
			resp.Result = json.RawMessage(`{"ok":true}`)
		}
	case agents.RPCNodeReadArtifact:
		d.execRPCReadArtifact(req.Params, &resp)
	default:
		resp.Error = "unknown RPC method: " + req.Method
	}
	return resp
}

func setCapRPCResponse(resp *agents.RPCResponse, fn func() (any, *agents.CapabilityError)) {
	res, capErr := fn()
	if capErr != nil {
		resp.CapError = capErr
		return
	}
	resp.Result, _ = json.Marshal(res)
}

func (d *Daemon) execRPCSpawn(ctx context.Context, rawParams json.RawMessage, resp *agents.RPCResponse) {
	var p agents.NodeSpawnParams
	if err := json.Unmarshal(rawParams, &p); err != nil {
		resp.Error = "invalid spawn params: " + err.Error()
		return
	}
	res, capErr, err := d.execSpawn(ctx, p)
	switch {
	case capErr != nil:
		resp.CapError = capErr
	case err != nil:
		resp.Error = err.Error()
		switch {
		case errors.Is(err, session.ErrSessionExists):
			resp.ErrorStatus = http.StatusConflict
		case errors.Is(err, session.ErrDirectoryNotFound):
			resp.ErrorStatus = http.StatusNotFound
		}
	default:
		resp.Result, _ = json.Marshal(res)
	}
}

func (d *Daemon) execRPCReadArtifact(rawParams json.RawMessage, resp *agents.RPCResponse) {
	var p agents.NodeReadArtifactParams
	if err := json.Unmarshal(rawParams, &p); err != nil {
		resp.Error = "invalid read_artifact params: " + err.Error()
		return
	}
	readFn := d.opts.ReadArtifactFn
	if readFn == nil {
		readFn = ReadArtifact
	}
	res, err := readFn(p)
	if err != nil {
		resp.Error = err.Error()
		return
	}
	resp.Result, _ = json.Marshal(res)
}

func expandHome(p string) string {
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			return h
		}
	}
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func prepareSpawnDir(p agents.NodeSpawnParams) (string, error) {
	dir := expandHome(p.RepoPath)
	if p.CreateRepoDir && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("create spawn workspace directory %s: %w", dir, err)
		}
	}
	return dir, nil
}

func (d *Daemon) hasSession(rawID string) bool {
	if d == nil || rawID == "" {
		return false
	}
	d.mu.Lock()
	_, ok := d.sessions[rawID]
	d.mu.Unlock()
	return ok
}

func (d *Daemon) execSpawn(ctx context.Context, p agents.NodeSpawnParams) (agents.NodeSpawnResult, *agents.CapabilityError, error) {
	reqBack := cmp.Or(p.Backend, d.opts.DefaultBackend, agents.BackendAuto)
	resolvedBack, capErr := agents.ResolveSpawnBackend(d.device, p.Harness, reqBack, d.probeProviders())
	if capErr != nil {
		return agents.NodeSpawnResult{}, capErr, nil
	}
	pol, err := session.ParsePolicy(p.Policy, cmp.Or(d.opts.DefaultPolicy, session.PolicyAuto))
	if err != nil {
		pol = session.PolicyAuto
	}
	startFn := d.opts.StartSessionFn
	if startFn == nil {
		startFn = session.Start
	}
	dir, err := prepareSpawnDir(p)
	if err != nil {
		return agents.NodeSpawnResult{}, nil, err
	}
	launchedBack, err := startFn(session.StartOpts{
		Harness:   p.Harness,
		Name:      p.Name,
		Directory: dir,
		UseRex:    resolvedBack == agents.BackendRex,
		UseTmux:   resolvedBack == agents.BackendTmux,
		Model:     p.Model,
		Policy:    pol,
		Prompt:    p.Prompt,
		Stdout:    d.opts.Stdout,
		Stderr:    d.opts.Stderr,
	})
	if err != nil {
		return agents.NodeSpawnResult{}, nil, err
	}
	normProv, _ := agents.NormalizeProvider(p.Harness)
	rawID := ""
	var codexBinding *session.CodexManagedBinding
	if normProv == "antigravity" && launchedBack == agents.BackendApp {
		rawID = session.AppSessionConversationID(session.HarnessAgy, p.Name)
	} else if normProv == "codex" {
		if b, ok := session.LookupCodexBindingByName(p.Name); ok && b.RawID != "" {
			rawID = b.RawID
			codexBinding = &b
		}
	}
	res := agents.NodeSpawnResult{
		Backend: cmp.Or(launchedBack, resolvedBack),
		RawID:   rawID,
		Name:    p.Name,
	}
	if rawID != "" {
		repo, branch, status, diffStat := CollectGitInfo(ctx, dir)
		gitRemoteURL := CollectGitRemoteURL(ctx, dir)
		remoteURL := d.resolveSpawnAntigravityRemoteURL(ctx, normProv, res.Backend, rawID)
		d.mu.Lock()
		ts, exists := d.sessions[rawID]
		if !exists {
			ts = &trackedSession{
				harness:      normProv,
				backend:      res.Backend,
				rawID:        rawID,
				cwd:          dir,
				repo:         repo,
				branch:       branch,
				remoteURL:    remoteURL,
				gitRemoteURL: gitRemoteURL,
				name:         p.Name,
				explicitName: true,
				state:        "working",
				gitStatus:    status,
				gitDiffStat:  diffStat,
				artifacts:    map[string]agents.ArtifactInfo{},
			}
			if codexBinding != nil {
				if codexBinding.PID > 0 {
					pidCopy := codexBinding.PID
					ts.pid = &pidCopy
				}
				ts.rexSession = codexBinding.RexSession
				ts.rexBlock = codexBinding.RexBlock
				ts.tmuxPane = codexBinding.TmuxPane
			}
			d.sessions[rawID] = ts
			snap := d.toSnapshot(ts)
			d.enqueueEventLocked(agents.NodeEventPush{Session: snap, EventKind: agents.EventStateUpdate, Summary: "spawned via fleet"})
			seq, data := d.snapshotPersistLocked()
			d.mu.Unlock()
			d.writePersistedSessions(seq, data)
			res.Session = &snap
		} else {
			applyExistingSpawnMetadataLocked(ts, p.Name, remoteURL, gitRemoteURL)
			snap := d.toSnapshot(ts)
			d.mu.Unlock()
			res.Session = &snap
		}
	}
	return res, nil, nil
}

func (d *Daemon) resolveSpawnAntigravityRemoteURL(ctx context.Context, normProv, backend, rawID string) string {
	if normProv != "antigravity" || backend != agents.BackendApp {
		return ""
	}
	return d.probeAntigravityRemoteURL(ctx, &trackedSession{
		harness: normProv,
		backend: backend,
		rawID:   rawID,
	})
}

func applyExistingSpawnMetadataLocked(ts *trackedSession, name, remoteURL, gitRemoteURL string) {
	if name != "" && (ts.name == "" || !ts.explicitName) {
		ts.name = name
		ts.explicitName = true
	}
	if remoteURL != "" && ts.remoteURL == "" {
		ts.remoteURL = remoteURL
	}
	if gitRemoteURL != "" {
		ts.gitRemoteURL = gitRemoteURL
	}
}

func (d *Daemon) killAgent(target session.KillTarget) error {
	killFn := d.opts.KillAgentFn
	if killFn == nil {
		killFn = session.KillAgent
	}
	return killFn(target, d.opts.Stdout, d.opts.Stderr)
}

func (d *Daemon) snapshotClaudeCloseTargets(ctx context.Context, p agents.NodeCloseParams) []claudeArchiveTarget {
	if p.DuplicateSpawn {
		return nil
	}
	var out []claudeArchiveTarget
	seen := map[string]bool{}
	add := func(id, tp string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || session.ValidateUUID(id) != nil {
			return
		}
		seen[id] = true
		out = append(out, claudeArchiveTarget{id: id, transcriptPath: tp})
	}
	d.mu.Lock()
	if ts := d.sessions[p.FullRawID]; ts != nil && ts.harness == session.HarnessClaude {
		add(p.FullRawID, ts.transcriptPath)
	}
	if p.Name != "" {
		for _, ts := range d.sessions {
			if ts.harness == session.HarnessClaude && strings.EqualFold(ts.name, p.Name) {
				add(ts.rawID, ts.transcriptPath)
			}
		}
	}
	d.mu.Unlock()
	add(p.FullRawID, "")
	if p.Name != "" {
		for _, id := range session.ManagedClaudeSessionIDsContext(ctx, p.Name) {
			add(id, "")
		}
	}
	return out
}

type claudeArchiveTarget struct {
	id             string
	transcriptPath string
}

func (d *Daemon) archiveClaudeTargets(targets []claudeArchiveTarget) {
	for _, tgt := range targets {
		if err := session.ArchiveClaudeTranscript(tgt.id, tgt.transcriptPath); err != nil {
			_, _ = fmt.Fprintf(d.opts.Stderr, "fleet: cannot archive Claude session %s: %v\n", tgt.id, err)
		}
	}
}

func (d *Daemon) execClose(ctx context.Context, p agents.NodeCloseParams) error {
	sessHarness, ok := session.NormalizeHarness(p.Harness)
	if !ok {
		sessHarness = p.Harness
	}
	var ids []string
	if sessHarness == session.HarnessCodex && !p.DuplicateSpawn {
		ids = []string{p.FullRawID}
		if (p.FullRawID == "" || strings.HasPrefix(p.FullRawID, "pid-")) && session.ValidateName(p.Name) == nil {
			if b, ok := session.LookupCodexBindingByName(p.Name); ok && p.PID != nil && *p.PID == b.PID {
				ids = []string{b.RawID}
			}
		}
	}
	var claudeTargets []claudeArchiveTarget
	if sessHarness == session.HarnessClaude {
		claudeTargets = d.snapshotClaudeCloseTargets(ctx, p)
	}
	err := d.killAgent(session.KillTarget{
		SessionID: p.SessionID,
		Harness:   sessHarness,
		Name:      p.Name,
		FullRawID: p.FullRawID,
		PID:       p.PID,
	})
	d.removeTrackedByTarget(p.FullRawID, p.Name)
	if err == nil {
		d.codexAS.archiveThreads(ctx, ids, d.opts.Stderr)
		d.archiveClaudeTargets(claudeTargets)
	}
	return err
}

func (d *Daemon) collectClaudeCloseAllTargets(ctx context.Context, targets []session.KillTarget) []claudeArchiveTarget {
	var claudeTargets []claudeArchiveTarget
	seen := map[string]bool{}
	add := func(id, tp string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || session.ValidateUUID(id) != nil {
			return
		}
		seen[id] = true
		claudeTargets = append(claudeTargets, claudeArchiveTarget{id: id, transcriptPath: tp})
	}
	d.mu.Lock()
	for id, ts := range d.sessions {
		if ts.harness == session.HarnessClaude {
			add(id, ts.transcriptPath)
		}
	}
	d.mu.Unlock()
	for _, id := range session.ManagedClaudeSessionIDsContext(ctx, "") {
		add(id, "")
	}
	for _, t := range targets {
		if t.Harness == session.HarnessClaude {
			add(t.FullRawID, "")
		}
	}
	return claudeTargets
}

func (d *Daemon) execCloseAll(ctx context.Context, p agents.NodeCloseAllParams) error {
	killAllFn := d.opts.KillAllAgentsFn
	if killAllFn == nil {
		killAllFn = session.KillAllAgents
	}
	targets := make([]session.KillTarget, 0, len(p.Targets))
	for _, t := range p.Targets {
		sh, ok := session.NormalizeHarness(t.Harness)
		if !ok {
			sh = t.Harness
		}
		targets = append(targets, session.KillTarget{
			SessionID: t.SessionID,
			Harness:   sh,
			Name:      t.Name,
			FullRawID: t.FullRawID,
			PID:       t.PID,
		})
	}
	var ids []string
	if p.Harness == "" || p.Harness == "all" || p.Harness == session.HarnessCodex {
		ids = session.ManagedCodexThreadIDs()
		for _, t := range targets {
			if t.Harness == session.HarnessCodex {
				ids = append(ids, t.FullRawID)
			}
		}
	}
	var claudeTargets []claudeArchiveTarget
	if p.Harness == "" || p.Harness == "all" || p.Harness == session.HarnessClaude {
		claudeTargets = d.collectClaudeCloseAllTargets(ctx, targets)
	}
	err := killAllFn(p.Harness, targets, d.opts.Stdout, d.opts.Stderr)
	normFilter, hasFilter := agents.NormalizeProvider(p.Harness)
	d.mu.Lock()
	for id, ts := range d.sessions {
		if !hasFilter || ts.harness == normFilter {
			d.cancelPermDebounceLocked(ts)
			delete(d.sessions, id)
		}
	}
	seq, data := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
	if err == nil {
		d.codexAS.archiveThreads(ctx, ids, d.opts.Stderr)
		d.archiveClaudeTargets(claudeTargets)
	}
	return err
}
