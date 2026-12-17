package node

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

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
