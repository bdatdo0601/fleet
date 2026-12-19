package node

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

// ArchiveLocalCodexThreads handles direct fleet session kill commands outside the node.
func ArchiveLocalCodexThreads(ids []string, stderr io.Writer) {
	if len(ids) > 0 {
		newCodexAppServerClient(nil, "").archiveThreads(context.Background(), ids, stderr)
	}
}

// Archive only known thread UUIDs. Never resume a thread or infer one from a directory.
// A failed archive must not prevent terminal cleanup or closing other sessions.
func (c *codexAppServerClient) archiveThreads(ctx context.Context, ids []string, stderr io.Writer) {
	ids = slices.DeleteFunc(ids, func(id string) bool { return session.ValidateUUID(id) != nil })
	if len(ids) == 0 {
		return
	}
	slices.Sort(ids)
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
			return
		}
		defer func() { _ = conn.Close() }()
		client.conn = conn
		go func() { _ = client.readLoop(ctx, conn); cancel() }()
		if err := client.initialize(ctx); err != nil {
			_, _ = fmt.Fprintf(stderr, "fleet: cannot initialize Codex archive connection: %v\n", err)
			return
		}
		c = client
	}
	for _, id := range slices.Compact(ids) {
		if _, err := c.call(ctx, "thread/archive", map[string]string{"threadId": id}); err != nil {
			_, _ = fmt.Fprintf(stderr, "fleet: cannot archive Codex thread %s: %v\n", id, err)
		}
	}
}

func (d *Daemon) closeCodexThreadWithReason(threadID, method string) {
	archived := method == "thread/archived" || method == "thread/deleted"
	reason := "codex_thread_closed"
	switch method {
	case "thread/archived":
		reason = "codex_thread_archived"
	case "thread/deleted":
		reason = "codex_thread_deleted"
	}
	d.closeAppArchivedSession(threadID, session.HarnessCodex, reason, archived)
}

func (d *Daemon) closeClaudeArchivedSession(rawID, reason string) {
	d.closeAppArchivedSession(rawID, session.HarnessClaude, reason, true)
}

// An ordinary thread/closed can mean the app server unloaded a running terminal.
// Only an archive/delete authorizes closing its managed Rex or tmux session.
func (d *Daemon) closeAppArchivedSession(rawID, harness, reason string, archived bool) {
	d.mu.Lock()
	ts := d.sessions[rawID]
	if ts == nil || ts.harness != harness {
		d.mu.Unlock()
		return
	}
	attached := ts.pid != nil || ts.rexSession != "" || ts.rexBlock != "" || ts.tmuxPane != ""
	if !archived && attached {
		d.mu.Unlock()
		return
	}
	managed := attached && (ts.backend == agents.BackendRex || ts.backend == agents.BackendTmux)
	ts.pendingAction = nil
	seq, data := d.closeTrackedSessionLocked(ts, reason)
	d.mu.Unlock()
	d.writePersistedSessions(seq, data)

	if archived && managed {
		// Keep the caller free. Match only persisted terminal metadata by full ID.
		// Names and PIDs may be reused after the close event.
		go func() {
			target := session.KillTarget{Harness: harness, FullRawID: rawID}
			if err := d.killAgent(target); err != nil {
				_, _ = fmt.Fprintf(d.opts.Stderr, "fleet: close archived %s terminal %s: %v\n", harness, rawID, err)
			}
		}()
	}
}
