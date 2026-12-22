package node

import (
	"context"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

func fullRexID(id, kind string) bool {
	uuid, ok := strings.CutPrefix(id, kind+":")
	return ok && session.ValidateUUID(uuid) == nil
}

// Rex may supply only REX_BLOCK. A block can close while its parent session
// remains open, so prefer the block and never infer identity from a label.
func codexRexID(ts *trackedSession) string {
	if ts.harness != session.HarnessCodex || ts.backend != agents.BackendRex {
		return ""
	}
	if fullRexID(ts.rexBlock, "block") {
		return ts.rexBlock
	}
	if fullRexID(ts.rexSession, "session") {
		return ts.rexSession
	}
	return ""
}

// Closing a Rex terminal need not archive the Codex thread or end the
// shared app server. Check each needed Rex inventory once per pass.
func (d *Daemon) reconcileCodexRex(ctx context.Context) {
	d.mu.Lock()
	targets := make(map[*trackedSession]string)
	for _, ts := range d.sessions {
		if id := codexRexID(ts); id != "" {
			targets[ts] = id
		}
	}
	d.mu.Unlock()

	upgradeActive := d.isUpgradeActive(session.HarnessCodex)
	listings := make(map[string]map[string]bool)
	for ts, id := range targets {
		if upgradeActive || (ts.name != "" && session.HasRexRestartMarker(session.HarnessCodex, ts.name)) {
			continue
		}
		kind, _, _ := strings.Cut(id, ":")
		live, checked := listings[kind]
		if !checked {
			live = d.listRexIDs(ctx, kind)
			listings[kind] = live
		}
		if live == nil || live[id] {
			continue
		}

		d.mu.Lock()
		// A hook may have rebound the thread while the command was running.
		if d.sessions[ts.rawID] != ts || codexRexID(ts) != id {
			d.mu.Unlock()
			continue
		}
		if ts.name != "" && session.HasRexRestartMarker(session.HarnessCodex, ts.name) {
			d.mu.Unlock()
			continue
		}
		ts.pendingAction = nil
		seq, data := d.closeTrackedSessionLocked(ts, "rex_closed")
		d.mu.Unlock()
		d.writePersistedSessions(seq, data)
		d.archiveCodexThreadAsync(ctx, ts.rawID)
	}
}

// A SessionEnd hook or separate app-server can remove d.sessions[rawID] before
// thread/archived arrives. Sweep live on-disk terminals whose thread is archived.
func (d *Daemon) reconcileArchivedCodexTerminals(ctx context.Context) {
	for _, term := range session.ManagedCodexTerminalsCtx(ctx) {
		if session.CodexThreadArchivedOnDisk(term.RawID, term.Transcript) {
			d.codexAS.handleCodexThreadClosedOrArchived(ctx, "thread/archived", term.RawID)
		}
	}
}

// A successful empty listing is authoritative. Errors and unexpected output
// give no evidence of closure. Never start a new server to probe an old one.
func (d *Daemon) listRexIDs(ctx context.Context, kind string) map[string]bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := []string{"rex", kind, "ls"}
	if kind == "block" {
		cmd = append(cmd, "--all")
	}
	out, _, rc := d.runCaptureCmd(ctx, append(cmd, "--quiet", "--short=false", "--autostart=false"))
	if rc != 0 || ctx.Err() != nil {
		return nil
	}
	live := make(map[string]bool)
	for id := range strings.FieldsSeq(out) {
		if !fullRexID(id, kind) {
			return nil
		}
		live[id] = true
	}
	return live
}
