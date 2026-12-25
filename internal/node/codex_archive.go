package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
)

// ArchiveLocalCodexThreads handles direct fleet session kill commands outside the node.
func ArchiveLocalCodexThreads(ids []string, stderr io.Writer) {
	if len(ids) > 0 {
		newCodexAppServerClient(nil, "").archiveThreads(context.Background(), ids, stderr)
	}
}

// NotifyLocalRexSessionExited notifies the local `fleet node` daemon over its Unix socket that a
// Rex-managed session exited. For Codex sessions, if the daemon is unreachable, it archives directly.
func NotifyLocalRexSessionExited(harness, name, rawID string, pid int, rexSession, rexBlock string, stderr io.Writer) {
	notifyLocalRexSessionExited(paths.NodeSocketPath(), harness, name, rawID, pid, rexSession, rexBlock, stderr, ArchiveLocalCodexThreads)
}

func notifyLocalRexSessionExited(
	sockPath, harness, name, rawID string,
	pid int,
	rexSession, rexBlock string,
	stderr io.Writer,
	archiveFallback func([]string, io.Writer),
) {
	var pidPtr *int
	if pid > 0 {
		p := pid
		pidPtr = &p
	}
	env := HookEnvelope{
		Harness:    harness,
		Backend:    agents.BackendRex,
		Event:      "SessionEnd",
		RawID:      rawID,
		Name:       name,
		PID:        pidPtr,
		State:      "closed",
		StopReason: "rex_session_exited",
		RexSession: rexSession,
		RexBlock:   rexBlock,
	}
	delivered := postLocalNodeHook(sockPath, env)
	if !delivered && harness == session.HarnessCodex && session.ValidateUUID(rawID) == nil && archiveFallback != nil {
		archiveFallback([]string{rawID}, cmp.Or(stderr, io.Discard))
	}
}

func postLocalNodeHook(sockPath string, env HookEnvelope) bool {
	sp := cmp.Or(strings.TrimSpace(sockPath), paths.NodeSocketPath())
	if sp == "" {
		return false
	}
	body, err := json.Marshal(env)
	if err != nil {
		return false
	}
	hc := &http.Client{
		Timeout: 1500 * time.Millisecond,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sp)
			},
		},
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://node/hook", bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func (d *Daemon) recordPendingCodexArchives(ids []string) {
	if d == nil || len(ids) == 0 {
		return
	}
	d.mu.Lock()
	if d.pendingCodexArchives == nil {
		d.pendingCodexArchives = map[string]bool{}
	}
	changed := false
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if session.ValidateUUID(id) == nil && !d.pendingCodexArchives[id] {
			d.pendingCodexArchives[id] = true
			changed = true
		}
	}
	var seq uint64
	var data []byte
	if changed {
		seq, data = d.snapshotPersistLocked()
	}
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}

func (d *Daemon) clearPendingCodexArchives(ids []string) {
	if d == nil || len(ids) == 0 {
		return
	}
	d.mu.Lock()
	changed := false
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if d.pendingCodexArchives[id] {
			delete(d.pendingCodexArchives, id)
			changed = true
		}
	}
	var seq uint64
	var data []byte
	if changed {
		seq, data = d.snapshotPersistLocked()
	}
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)
}

func (d *Daemon) archiveCodexThreadsSync(ctx context.Context, ids []string) {
	if d == nil || d.codexAS == nil || len(ids) == 0 {
		return
	}
	valid := make([]string, 0, len(ids))
	for _, id := range ids {
		if session.ValidateUUID(strings.TrimSpace(id)) == nil {
			valid = append(valid, strings.TrimSpace(id))
		}
	}
	if len(valid) == 0 {
		return
	}
	d.recordPendingCodexArchives(valid)
	succeeded := d.codexAS.archiveThreads(ctx, valid, d.opts.Stderr)
	d.clearPendingCodexArchives(succeeded)
}

func (d *Daemon) replayPendingCodexArchives(ctx context.Context) {
	if d == nil || d.codexAS == nil {
		return
	}
	d.mu.Lock()
	ids := make([]string, 0, len(d.pendingCodexArchives))
	for id := range d.pendingCodexArchives {
		ids = append(ids, id)
	}
	d.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	succeeded := d.codexAS.archiveThreads(ctx, ids, d.opts.Stderr)
	d.clearPendingCodexArchives(succeeded)
}

func (d *Daemon) archiveCodexThreadAsync(ctx context.Context, threadID string) {
	if d == nil || session.ValidateUUID(threadID) != nil {
		return
	}
	if d.codexAS != nil {
		d.codexAS.forgetThread(threadID, true)
	}
	if d.opts.DisableCodexAppSrv && (d.codexAS == nil || !d.codexAS.isConnected()) {
		return
	}
	if d.codexAS == nil {
		return
	}
	d.recordPendingCodexArchives([]string{threadID})
	go func() {
		succeeded := d.codexAS.archiveThreads(context.WithoutCancel(ctx), []string{threadID}, d.opts.Stderr)
		d.clearPendingCodexArchives(succeeded)
	}()
}

func (d *Daemon) killArchivedTerminalAsync(harness, rawID string) {
	// Keep the caller free. Match only persisted terminal metadata by full ID.
	// Names and PIDs may be reused after the close event.
	go func() {
		target := session.KillTarget{Harness: harness, FullRawID: rawID}
		if err := d.killAgent(target); err != nil {
			_, _ = fmt.Fprintf(d.opts.Stderr, "fleet: close archived %s terminal %s: %v\n", harness, rawID, err)
		}
	}()
}

// Archive only known thread UUIDs. Never resume a thread or infer one from a directory.
// A failed archive must not prevent terminal cleanup or closing other sessions.
// Returns the subset of thread IDs confirmed archived (either via RPC or already on disk).
func (c *codexAppServerClient) archiveThreads(ctx context.Context, ids []string, stderr io.Writer) []string {
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return session.ValidateUUID(id) != nil })
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	c.mu.Lock()
	connected := c.connected
	c.mu.Unlock()
	if !connected {
		// CLI commands and closes during node reconnect need a short-lived connection.
		// Skip the node's loaded-thread enumeration and subscriptions.
		client := newCodexAppServerClient(nil, c.sockPath)
		conn, err := c.dialFn(ctx)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "fleet: cannot archive Codex threads: %v\n", err)
			return nil
		}
		defer func() { _ = conn.Close() }()
		client.conn = conn
		go func() { _ = client.readLoop(ctx, conn); cancel() }()
		if err := client.initialize(ctx); err != nil {
			_, _ = fmt.Fprintf(stderr, "fleet: cannot initialize Codex archive connection: %v\n", err)
			return nil
		}
		c = client
	}
	var succeeded []string
	for _, id := range ids {
		if session.CodexThreadArchivedOnDisk(id, "") {
			succeeded = append(succeeded, id)
			continue
		}
		if _, err := c.call(ctx, "thread/archive", map[string]string{"threadId": id}); err != nil {
			_, _ = fmt.Fprintf(stderr, "fleet: cannot archive Codex thread %s: %v\n", id, err)
			continue
		}
		succeeded = append(succeeded, id)
	}
	return succeeded
}

func (d *Daemon) closeCodexThreadWithReason(ctx context.Context, threadID, method string) {
	archived := method == "thread/archived" || method == "thread/deleted"
	reason := "codex_thread_closed"
	switch method {
	case "thread/archived":
		reason = "codex_thread_archived"
	case "thread/deleted":
		reason = "codex_thread_deleted"
	}
	d.closeAppArchivedSession(ctx, threadID, session.HarnessCodex, reason, archived)
}

func (d *Daemon) closeClaudeArchivedSession(ctx context.Context, rawID, reason string) {
	d.closeAppArchivedSession(ctx, rawID, session.HarnessClaude, reason, true)
}

// An ordinary thread/closed can mean the app server unloaded a running terminal.
// Only an archive/delete authorizes closing its managed Rex session.
func (d *Daemon) closeAppArchivedSession(ctx context.Context, rawID, harness, reason string, archived bool) {
	d.mu.Lock()
	ts := d.sessions[rawID]
	if ts == nil {
		d.mu.Unlock()
		if archived && harness == session.HarnessCodex && session.ValidateUUID(rawID) == nil && session.HasManagedCodexTerminalByRawIDCtx(ctx, rawID) {
			d.killArchivedTerminalAsync(harness, rawID)
		}
		return
	}
	if ts.harness != harness {
		d.mu.Unlock()
		return
	}
	attached := ts.pid != nil || ts.rexSession != "" || ts.rexBlock != ""
	if !archived && attached {
		d.mu.Unlock()
		return
	}
	managed := attached && ts.backend == agents.BackendRex
	ts.pendingAction = nil
	seq, data := d.closeTrackedSessionLocked(ts, reason)
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)

	if archived && managed {
		d.killArchivedTerminalAsync(harness, rawID)
	}
}
