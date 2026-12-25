package node

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
)

type codexDriver struct {
	daemon *Daemon
}

func (c *codexDriver) Name() string { return "codex" }

func (c *codexDriver) Capabilities(ts *trackedSession) agents.EffectiveCapabilities {
	prof := agents.ProfileFor("codex", ts.backend)
	hasCodex := cmp.Or(c.daemon.opts.CodexBin, FindCodexBinary()) != ""
	loaded := c.daemon.codexAS != nil && c.daemon.codexAS.isThreadLoaded(ts.rawID)
	hasActiveTurn := loaded && c.daemon.codexAS.activeTurnID(ts.rawID) != ""
	tgt, ptyOK := resolvePTYTarget(ts)

	caps := agents.ComputeEffectiveCapabilities(prof, hasCodex, "codex binary not found on node")
	if loaded {
		caps.LiveStream = agents.CapabilityStatus{OK: true, Via: "codex_app_server", ParallelSafe: true}
		caps.FollowUpIdle = agents.CapabilityStatus{OK: true, Via: "codex_app_server", ParallelSafe: true}
		caps.QueueWhileBusy = agents.CapabilityStatus{OK: true, Via: "codex_app_server", ParallelSafe: true}
		if hasActiveTurn {
			caps.SteerMidTurn = agents.CapabilityStatus{OK: true, Via: "codex_app_server", ParallelSafe: true}
		} else {
			caps.SteerMidTurn = agents.CapabilityStatus{
				OK:     false,
				Code:   agents.ErrCodeCapabilityUnavailable,
				Via:    "codex_app_server",
				Reason: "codex thread has no active turn to steer",
			}
		}
		caps.RemoteApprove = agents.CapabilityStatus{OK: true, Via: "codex_app_server", ParallelSafe: true}
		return caps
	}

	// Hook/JSONL + PTY fallback when thread is not loaded inside app-server daemon.
	caps.LiveStream = agents.CapabilityStatus{OK: true, Via: "jsonl_tail", ParallelSafe: true}
	caps.SteerMidTurn = agents.CapabilityStatus{
		OK:     false,
		Code:   agents.ErrCodeCapabilityUnsupported,
		Reason: "codex mid-turn steer requires app-server loaded thread",
	}
	if ptyOK {
		caps.RemoteApprove = agents.CapabilityStatus{OK: true, Via: tgt.via(), ParallelSafe: true}
	} else {
		caps.RemoteApprove = agents.CapabilityStatus{
			OK:     false,
			Code:   agents.ErrCodeCapabilityUnavailable,
			Reason: "codex thread not loaded in app-server and no Rex terminal handle available",
		}
	}
	return caps
}

func (c *codexDriver) FollowUp(ctx context.Context, ts *trackedSession, p agents.NodeFollowUpParams, text string) (agents.NodeFollowUpResult, *agents.CapabilityError) {
	loaded := c.daemon.codexAS != nil && c.daemon.codexAS.isThreadLoaded(p.FullRawID)
	if loaded {
		res, capErr := c.daemon.codexAS.sendFollowUp(ctx, p.FullRawID, p.Mode, text)
		if capErr == nil {
			return res, nil
		}
		if p.Mode == agents.FollowUpSteer {
			return agents.NodeFollowUpResult{}, capErr
		}
	}
	if p.Mode == agents.FollowUpSteer {
		return agents.NodeFollowUpResult{}, &agents.CapabilityError{
			Code:                  agents.ErrCodeCapabilityUnsupported,
			Provider:              "codex",
			Backend:               cmp.Or(ts.backend, p.Backend),
			Device:                c.daemon.device,
			SessionID:             p.SessionID,
			Capability:            "steer_mid_turn",
			Reason:                "codex:steer requires a loaded app-server thread",
			SupportedAlternatives: []string{"mode:wake_idle", "mode:queue_next"},
		}
	}
	return c.daemon.deliverCodexFollowUp(ctx, p, text)
}

func (c *codexDriver) RespondPending(ctx context.Context, ts *trackedSession, p agents.NodeRespondPendingParams) (agents.NodeRespondPendingResult, *agents.CapabilityError) {
	actionID := cmp.Or(strings.TrimSpace(p.ActionID), ts.pendingAction["action_id"])
	if c.daemon.codexAS != nil && (strings.HasPrefix(actionID, "codex-as:") || c.daemon.codexAS.hasPendingAction(actionID)) {
		p.ActionID = actionID
		return c.daemon.codexAS.respondPending(p)
	}
	if tgt, ok := resolvePTYTarget(ts); ok {
		return c.daemon.sendPTYDecision(ctx, ts, tgt, p)
	}
	return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
		Code:          agents.ErrCodeCapabilityUnavailable,
		Provider:      "codex",
		Backend:       ts.backend,
		Device:        c.daemon.device,
		SessionID:     p.SessionID,
		Capability:    "remote_approve",
		Reason:        fmt.Sprintf("codex thread %s has no active app-server request or Rex terminal handle", p.FullRawID),
		FallbackLinks: c.daemon.buildFallbackLinks(ts),
	}
}
