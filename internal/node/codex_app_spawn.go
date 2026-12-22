package node

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

type codexThreadInfo struct {
	id             string
	cwd            string
	title          string
	transcriptPath string
	source         string
	originator     string
	state          string
	ephemeral      bool
	subagent       bool
	createdAt      int64
}

func isSubagentCodexThread(th map[string]any) bool {
	if th == nil {
		return false
	}
	if mapArgString(th, "parentThreadId", "agentNickname", "agentRole") != "" {
		return true
	}
	switch src := th["source"].(type) {
	case string:
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(src)), "subagent")
	case map[string]any:
		return src["subAgent"] != nil || src["subagent"] != nil
	}
	return false
}

func codexSourceString(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if custom := mapArgString(v, "custom"); custom != "" {
			return custom
		}
	}
	return ""
}

func firstLineTruncated(s string, maxRunes int) string {
	first, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return agents.TruncateRunes(strings.TrimSpace(first), maxRunes)
}

func parseInt64Any(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}

func parseCodexThreadInfo(th map[string]any) codexThreadInfo {
	if th == nil {
		return codexThreadInfo{}
	}
	state := "idle"
	if statusObj, ok := th["status"].(map[string]any); ok && mapArgString(statusObj, "type") == "active" {
		state = "working"
	}
	title := strings.TrimSpace(mapArgString(th, "name"))
	if title == "" {
		title = firstLineTruncated(mapArgString(th, "preview"), 120)
	}
	return codexThreadInfo{
		id:             strings.TrimSpace(mapArgString(th, "id")),
		cwd:            strings.TrimSpace(mapArgString(th, "cwd")),
		title:          title,
		transcriptPath: strings.TrimSpace(mapArgString(th, "path")),
		source:         codexSourceString(th["source"]),
		originator:     strings.TrimSpace(mapArgString(th, "originator")),
		state:          state,
		ephemeral:      isEphemeralCodexThread(th),
		subagent:       isSubagentCodexThread(th),
		createdAt:      parseInt64Any(th["createdAt"]),
	}
}

func shouldTrackCodexAppThread(info codexThreadInfo) bool {
	if info.id == "" || info.ephemeral || info.subagent {
		return false
	}
	if strings.EqualFold(info.source, "exec") {
		return false
	}
	return info.cwd != "" || info.source != ""
}

func codexThreadCreatedRecently(info codexThreadInfo, window time.Duration) bool {
	if info.createdAt <= 0 {
		return false
	}
	age := time.Since(time.Unix(info.createdAt, 0))
	return age >= -1*time.Minute && age <= window
}

func isChatGPTAppCodexThread(info codexThreadInfo) bool {
	if session.ValidateUUID(info.id) != nil || info.ephemeral || info.subagent {
		return false
	}
	src := strings.ToLower(strings.TrimSpace(info.source))
	orig := strings.ToLower(strings.TrimSpace(info.originator))
	if src == "cli" || src == "exec" {
		return false
	}
	switch orig {
	case "codex-tui", "codex_cli_rs", "codex_exec", "fleet-node":
		return false
	}
	return src == "vscode" || src == "appserver" || orig != ""
}

func hasLocalRexBinary() bool {
	home, _ := os.UserHomeDir()
	for dir := range strings.SplitSeq(session.AugmentedPath(os.Getenv("PATH"), home), string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		if fi, err := os.Stat(filepath.Join(dir, "rex")); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return true
		}
	}
	_, err := exec.LookPath("rex")
	return err == nil
}

func (c *codexAppServerClient) ensureAppThreadSession(ctx context.Context, th map[string]any, allowRexSpawn bool) {
	if c.daemon == nil || th == nil {
		return
	}
	info := parseCodexThreadInfo(th)
	if !shouldTrackCodexAppThread(info) {
		return
	}

	binding, hasBinding := session.ResolveCodexThreadBindingCtx(ctx, info.id, info.cwd, info.transcriptPath, allowRexSpawn)
	d := c.daemon
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	persistSeq, persistData, hasTerminal, needGit := d.upsertCodexAppThreadLocked(info, binding, hasBinding)
	d.mu.Unlock()
	d.writePersistedSessions(persistSeq, persistData)

	if needGit && ctx != nil {
		go d.enrichAppThreadGitInfo(context.WithoutCancel(ctx), info.id, info.cwd)
	}
	if !hasTerminal && allowRexSpawn && ctx != nil && c.canAttachRexToCodexAppThread(info) && c.claimAutoRexSpawn(info.id) {
		go c.attachRexToCodexAppThread(context.WithoutCancel(ctx), info)
	}
}

func applyCodexBindingLocked(ts *trackedSession, b session.CodexManagedBinding) bool {
	changed := false
	if v := strings.TrimSpace(b.Backend); v != "" && ts.backend != v {
		ts.backend = v
		changed = true
	}
	if v := strings.TrimSpace(b.Name); v != "" && (ts.name == "" || !ts.explicitName) {
		ts.name = v
		ts.explicitName = true
		changed = true
	}
	if b.PID > 0 && (ts.pid == nil || *ts.pid != b.PID) {
		pidCopy := b.PID
		ts.pid = &pidCopy
		changed = true
	}
	changed = setIfChanged(&ts.rexSession, b.RexSession) || changed
	changed = setIfChanged(&ts.rexBlock, b.RexBlock) || changed
	changed = setIfChanged(&ts.tmuxPane, b.TmuxPane) || changed
	return changed
}

func (d *Daemon) upsertCodexAppThreadLocked(info codexThreadInfo, binding session.CodexManagedBinding, hasBinding bool) (persistSeq uint64, persistData []byte, hasTerminal, needGit bool) {
	ts, exists := d.sessions[info.id]
	if !exists {
		backend := agents.BackendApp
		if strings.EqualFold(info.source, "cli") {
			backend = agents.BackendStandalone
		}
		ts = &trackedSession{
			harness:        session.HarnessCodex,
			backend:        backend,
			rawID:          info.id,
			cwd:            info.cwd,
			repo:           agents.RepoNameFromPath(info.cwd),
			title:          info.title,
			transcriptPath: info.transcriptPath,
			state:          info.state,
			artifacts:      map[string]agents.ArtifactInfo{},
		}
		if hasBinding {
			applyCodexBindingLocked(ts, binding)
		}
		d.sessions[info.id] = ts
		d.coalescePIDPlaceholdersLocked(ts, nil, info.transcriptPath)
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   d.toSnapshot(ts),
			EventKind: agents.EventStateUpdate,
			Summary:   "created from codex app-server",
		})
		persistSeq, persistData = d.snapshotPersistLocked()
		needGit = info.cwd != ""
	} else {
		changed := setIfChanged(&ts.cwd, info.cwd)
		if ts.repo == "" && ts.cwd != "" {
			ts.repo = agents.RepoNameFromPath(ts.cwd)
			changed = true
		}
		changed = setIfChanged(&ts.title, info.title) || changed
		changed = setIfChanged(&ts.transcriptPath, info.transcriptPath) || changed
		if hasBinding {
			changed = applyCodexBindingLocked(ts, binding) || changed
		}
		if changed {
			persistSeq, persistData = d.snapshotPersistLocked()
		}
	}
	hasTerminal = ts.rexSession != "" || ts.rexBlock != "" || ts.tmuxPane != "" ||
		ts.backend == agents.BackendRex || ts.backend == agents.BackendTmux
	return persistSeq, persistData, hasTerminal, needGit
}

func (c *codexAppServerClient) canAttachRexToCodexAppThread(info codexThreadInfo) bool {
	d := c.daemon
	if !isChatGPTAppCodexThread(info) {
		return false
	}
	if d.opts.StartSessionFn == nil && (!d.opts.AutoRexCodexApp || !hasLocalRexBinary()) {
		return false
	}
	if fi, err := os.Stat(info.cwd); err != nil || !fi.IsDir() {
		return false
	}
	return !session.HasCodexBindingForThreadOrUnclaimedDir(info.id, info.cwd)
}

func (c *codexAppServerClient) claimAutoRexSpawn(threadID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.autoRexSpawned[threadID] {
		return false
	}
	c.autoRexSpawned[threadID] = true
	return true
}

func (d *Daemon) enrichAppThreadGitInfo(ctx context.Context, rawID, cwd string) {
	if rawID == "" || cwd == "" {
		return
	}
	repo, branch, status, diffStat := CollectGitInfo(ctx, cwd)
	gitRemote := CollectGitRemoteURL(ctx, cwd)
	d.mu.Lock()
	ts, ok := d.sessions[rawID]
	if !ok || ts.cwd != cwd {
		d.mu.Unlock()
		return
	}
	if repo != "" {
		ts.repo = repo
	}
	if branch != "" {
		ts.branch = branch
	}
	if gitRemote != "" {
		ts.gitRemoteURL = gitRemote
	}
	ts.gitStatus = status
	ts.gitDiffStat = diffStat
	seq, data := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}

func sanitizeSessionSlug(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 18 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func (d *Daemon) nextCodexAppRexNameCtx(ctx context.Context, threadID, cwd string) string {
	prefix := sanitizeSessionSlug(agents.RepoNameFromPath(cwd))
	if prefix == "" {
		prefix = "chatgpt"
	}
	shortHex := strings.ReplaceAll(threadID, "-", "")
	if len(shortHex) > 6 {
		shortHex = shortHex[:6]
	}
	base := prefix + "-" + strings.ToLower(shortHex)
	if session.ValidateName(base) != nil {
		base = "chatgpt-" + strings.ToLower(shortHex)
	}
	nameInUse := func(cand string) bool {
		if session.CodexSessionExistsContext(ctx, cand) {
			return true
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, ts := range d.sessions {
			if ts.harness == session.HarnessCodex && strings.EqualFold(ts.name, cand) {
				return true
			}
		}
		return false
	}
	if !nameInUse(base) {
		return base
	}
	for i := 2; i <= 99; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !nameInUse(cand) {
			return cand
		}
	}
	return base
}

func (c *codexAppServerClient) attachRexToCodexAppThread(ctx context.Context, info codexThreadInfo) {
	d := c.daemon
	if d == nil {
		return
	}
	name := d.nextCodexAppRexNameCtx(ctx, info.id, info.cwd)
	startFn := d.opts.StartSessionFn
	if startFn == nil {
		startFn = session.Start
	}
	pol := cmp.Or(d.opts.DefaultPolicy, session.PolicyAuto)
	launchedBack, err := startFn(session.StartOpts{
		Harness:    session.HarnessCodex,
		Name:       name,
		Directory:  info.cwd,
		UseRex:     true,
		NoWorktree: true,
		ResumeID:   info.id,
		Policy:     pol,
		Stdout:     d.opts.Stdout,
		Stderr:     d.opts.Stderr,
	})
	if err != nil {
		_, _ = fmt.Fprintf(d.opts.Stderr, "fleet: attach rex to Codex app thread %s: %v\n", info.id, err)
		return
	}
	if !d.hasSession(info.id) {
		_ = d.killAgent(session.KillTarget{
			Harness:   session.HarnessCodex,
			Name:      name,
			FullRawID: info.id,
		})
		return
	}

	binding, hasBinding := session.LookupCodexBindingByName(name)
	d.mu.Lock()
	ts, ok := d.sessions[info.id]
	if !ok {
		d.mu.Unlock()
		_ = d.killAgent(session.KillTarget{
			Harness:   session.HarnessCodex,
			Name:      name,
			FullRawID: info.id,
		})
		return
	}
	ts.backend = cmp.Or(launchedBack, agents.BackendRex)
	if ts.name == "" || !ts.explicitName {
		ts.name = name
		ts.explicitName = true
	}
	if hasBinding {
		setIfChanged(&ts.rexSession, binding.RexSession)
		setIfChanged(&ts.rexBlock, binding.RexBlock)
		if binding.PID > 0 {
			pidCopy := binding.PID
			ts.pid = &pidCopy
		}
	}
	snap := d.toSnapshot(ts)
	d.enqueueEventLocked(agents.NodeEventPush{
		Session:   snap,
		EventKind: agents.EventStateUpdate,
		Summary:   "attached rex terminal",
	})
	seq, data := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}

func (d *Daemon) updateCodexThreadTitle(threadID, title string) {
	if d == nil || threadID == "" || strings.TrimSpace(title) == "" {
		return
	}
	d.mu.Lock()
	ts, ok := d.sessions[threadID]
	if !ok || ts.harness != session.HarnessCodex || ts.title == title {
		d.mu.Unlock()
		return
	}
	ts.title = title
	d.enqueueEventLocked(agents.NodeEventPush{
		Session:   d.toSnapshot(ts),
		EventKind: agents.EventStateUpdate,
		Summary:   "title -> " + agents.TruncateRunes(title, 120),
	})
	seq, data := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}
