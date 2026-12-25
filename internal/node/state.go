package node

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
)

const persistedStateVersion = 1

type persistedNodeState struct {
	Version              int                `json:"version"`
	Sessions             []persistedSession `json:"sessions"`
	PendingCodexArchives []string           `json:"pending_codex_archives,omitempty"`
}

type persistedSession struct {
	Harness         string             `json:"harness"`
	Backend         string             `json:"backend"`
	RawID           string             `json:"raw_id"`
	PID             *int               `json:"pid,omitempty"`
	CWD             string             `json:"cwd,omitempty"`
	Repo            string             `json:"repo,omitempty"`
	Branch          string             `json:"branch,omitempty"`
	Name            string             `json:"name,omitempty"`
	ExplicitName    bool               `json:"explicit_name,omitempty"`
	Title           string             `json:"title,omitempty"`
	State           string             `json:"state,omitempty"`
	StopReason      string             `json:"stop_reason,omitempty"`
	PendingAction   map[string]string  `json:"pending_action,omitempty"`
	ActiveSubagents map[string]string  `json:"active_subagents,omitempty"`
	GitStatus       string             `json:"git_status,omitempty"`
	GitDiffStat     string             `json:"git_diff_stat,omitempty"`
	TranscriptPath  string             `json:"transcript_path,omitempty"`
	ClaudeSocket    string             `json:"claude_socket,omitempty"`
	ClaudeToken     string             `json:"claude_token,omitempty"`
	AgyLSAddress    string             `json:"agy_ls_address,omitempty"`
	AgyCSRFToken    string             `json:"agy_csrf_token,omitempty"`
	RexSession      string             `json:"rex_session,omitempty"`
	RexBlock        string             `json:"rex_block,omitempty"`
	RemoteURL       string             `json:"remote_url,omitempty"`
	GitRemoteURL    string             `json:"git_remote_url,omitempty"`
	ActionSeq       uint64             `json:"action_seq,omitempty"`
	LastDigest      *agents.TurnDigest `json:"last_digest,omitempty"`
	TurnCount       int                `json:"turn_count,omitempty"`
}

func (d *Daemon) sessionsStatePath() string {
	dir := strings.TrimSpace(d.opts.StateDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "sessions.json")
}

func clonePIDPtr(pid *int) *int {
	if pid == nil {
		return nil
	}
	v := *pid
	return &v
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	cp := make(map[string]string, len(m))
	maps.Copy(cp, m)
	return cp
}

func cloneTurnDigest(td *agents.TurnDigest) *agents.TurnDigest {
	if td == nil {
		return nil
	}
	cp := *td
	cp.FilesModified = slices.Clone(td.FilesModified)
	cp.CommandsRun = slices.Clone(td.CommandsRun)
	return &cp
}

func (d *Daemon) loadPersistedSessions() {
	path := d.sessionsStatePath()
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node: read persisted sessions %s: %v\n", path, err)
		}
		return
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return
	}
	var st persistedNodeState
	if err := json.Unmarshal(raw, &st); err != nil {
		_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node: parse persisted sessions %s: %v\n", path, err)
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range st.Sessions {
		normHarness, ok := agents.NormalizeProvider(s.Harness)
		rawID := strings.TrimSpace(s.RawID)
		if !ok || rawID == "" {
			continue
		}
		backend := strings.TrimSpace(s.Backend)
		if backend == "" {
			backend = agents.BackendRex
			if normHarness == "antigravity" {
				backend = agents.BackendApp
			}
		}
		d.sessions[rawID] = &trackedSession{
			harness:         normHarness,
			backend:         backend,
			rawID:           rawID,
			pid:             clonePIDPtr(s.PID),
			cwd:             s.CWD,
			repo:            s.Repo,
			branch:          s.Branch,
			name:            s.Name,
			explicitName:    s.ExplicitName,
			title:           s.Title,
			state:           s.State,
			stopReason:      s.StopReason,
			pendingAction:   cloneStringMap(s.PendingAction),
			activeSubagents: cloneStringMap(s.ActiveSubagents),
			gitStatus:       s.GitStatus,
			gitDiffStat:     s.GitDiffStat,
			transcriptPath:  s.TranscriptPath,
			claudeSocket:    s.ClaudeSocket,
			claudeToken:     s.ClaudeToken,
			agyLSAddress:    s.AgyLSAddress,
			agyCSRFToken:    s.AgyCSRFToken,
			rexSession:      s.RexSession,
			rexBlock:        s.RexBlock,
			remoteURL:       s.RemoteURL,
			gitRemoteURL:    s.GitRemoteURL,
			actionSeq:       s.ActionSeq,
			lastDigest:      cloneTurnDigest(s.LastDigest),
			turnCount:       s.TurnCount,
			artifacts:       map[string]agents.ArtifactInfo{},
		}
	}
	if len(st.PendingCodexArchives) > 0 {
		if d.pendingCodexArchives == nil {
			d.pendingCodexArchives = map[string]bool{}
		}
		for _, id := range st.PendingCodexArchives {
			if clean := strings.TrimSpace(id); clean != "" {
				d.pendingCodexArchives[clean] = true
			}
		}
	}
}

func (d *Daemon) snapshotPersistLocked() (uint64, []byte) {
	if d.sessionsStatePath() == "" {
		return 0, nil
	}
	d.persistSeq++
	seq := d.persistSeq
	list := make([]persistedSession, 0, len(d.sessions))
	for _, ts := range d.sessions {
		list = append(list, persistedSession{
			Harness:         ts.harness,
			Backend:         ts.backend,
			RawID:           ts.rawID,
			PID:             clonePIDPtr(ts.pid),
			CWD:             ts.cwd,
			Repo:            ts.repo,
			Branch:          ts.branch,
			Name:            ts.name,
			ExplicitName:    ts.explicitName,
			Title:           ts.title,
			State:           ts.state,
			StopReason:      ts.stopReason,
			PendingAction:   cloneStringMap(ts.pendingAction),
			ActiveSubagents: cloneStringMap(ts.activeSubagents),
			GitStatus:       ts.gitStatus,
			GitDiffStat:     ts.gitDiffStat,
			TranscriptPath:  ts.transcriptPath,
			ClaudeSocket:    ts.claudeSocket,
			ClaudeToken:     ts.claudeToken,
			AgyLSAddress:    ts.agyLSAddress,
			AgyCSRFToken:    ts.agyCSRFToken,
			RexSession:      ts.rexSession,
			RexBlock:        ts.rexBlock,
			RemoteURL:       ts.remoteURL,
			GitRemoteURL:    ts.gitRemoteURL,
			ActionSeq:       ts.actionSeq,
			LastDigest:      cloneTurnDigest(ts.lastDigest),
			TurnCount:       ts.turnCount,
		})
	}
	slices.SortFunc(list, func(a, b persistedSession) int {
		return cmp.Compare(a.RawID, b.RawID)
	})
	var pendingArchives []string
	for id := range d.pendingCodexArchives {
		pendingArchives = append(pendingArchives, id)
	}
	slices.Sort(pendingArchives)
	data, err := json.MarshalIndent(persistedNodeState{
		Version:              persistedStateVersion,
		Sessions:             list,
		PendingCodexArchives: pendingArchives,
	}, "", "  ")
	if err != nil {
		return 0, nil
	}
	return seq, append(data, '\n')
}

func (d *Daemon) writePersistedSessions(seq uint64, data []byte) {
	path := d.sessionsStatePath()
	if path == "" || len(data) == 0 {
		return
	}
	d.persistMu.Lock()
	defer d.persistMu.Unlock()
	if seq < d.lastPersistedSeq {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node: create state dir %s: %v\n", filepath.Dir(path), err)
		return
	}
	if _, err := paths.WriteFileAtomic(path, data, 0o600, nil, nil); err != nil {
		_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node: write persisted sessions %s: %v\n", path, err)
		return
	}
	d.lastPersistedSeq = seq
}

func (d *Daemon) persistSessions() {
	if d.sessionsStatePath() == "" {
		return
	}
	d.mu.Lock()
	seq, data := d.snapshotPersistLocked()
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}
