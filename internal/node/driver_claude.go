package node

import (
	"cmp"
	"context"

	"github.com/bdatdo0601/fleet/internal/agents"
)

type claudeDriver struct {
	daemon *Daemon
}

func (c *claudeDriver) Name() string { return "claude" }

func (c *claudeDriver) standaloneDisabled(ts *trackedSession, sessionID, capability string) *agents.CapabilityError {
	return &agents.CapabilityError{
		Code:         agents.ErrCodeCapabilityUnsupported,
		Provider:     "claude",
		Backend:      ts.backend,
		Device:       c.daemon.device,
		SessionID:    sessionID,
		Capability:   capability,
		SessionState: ts.state,
		Reason:       "standalone Claude sessions without Rex or tmux are not supported",
	}
}

func (c *claudeDriver) Capabilities(ts *trackedSession) agents.EffectiveCapabilities {
	if ts.backend == agents.BackendStandalone {
		return agents.ComputeEffectiveCapabilities(
			agents.ProfileFor("claude", agents.BackendStandalone),
			false,
			"standalone Claude sessions without Rex or tmux are not supported",
		)
	}
	prof := agents.ProfileFor("claude", ts.backend)
	udsOK := ts.claudeSocket != "" && c.daemon.socketLive(ts.claudeSocket)
	tgt, ptyOK := resolvePTYTarget(ts)

	caps := agents.ComputeEffectiveCapabilities(prof, true, "")
	caps.LiveStream = agents.CapabilityStatus{OK: true, Via: "jsonl_tail", ParallelSafe: true}
	switch {
	case udsOK:
		caps.FollowUpIdle = agents.CapabilityStatus{OK: true, Via: "claude_uds", ParallelSafe: true}
		caps.QueueWhileBusy = agents.CapabilityStatus{OK: true, Via: "claude_uds", ParallelSafe: true}
	case ptyOK:
		caps.FollowUpIdle = agents.CapabilityStatus{OK: true, Via: tgt.via(), ParallelSafe: true}
		caps.QueueWhileBusy = agents.CapabilityStatus{
			OK:     false,
			Code:   agents.ErrCodeCapabilityUnavailable,
			Via:    "claude_uds",
			Reason: "Claude UDS messaging socket is not active; queue_while_busy disabled to avoid terminal injection mid-turn",
		}
	case ts.backend == agents.BackendApp:
		caps.FollowUpIdle = agents.CapabilityStatus{
			OK:     false,
			Code:   agents.ErrCodeCapabilityUnavailable,
			Via:    "claude_uds",
			Reason: "Claude app session has no active messaging socket; reply in Claude app",
		}
		caps.QueueWhileBusy = caps.FollowUpIdle
	default:
		caps.FollowUpIdle = agents.CapabilityStatus{
			OK:     false,
			Code:   agents.ErrCodeCapabilityUnavailable,
			Via:    "claude_uds",
			Reason: "Claude UDS messaging socket is not active and no Rex/tmux terminal handle was detected",
		}
		caps.QueueWhileBusy = caps.FollowUpIdle
	}
	switch {
	case ts.backend == agents.BackendApp:
		caps.RemoteApprove = agents.CapabilityStatus{
			OK:     false,
			Code:   agents.ErrCodeCapabilityUnsupported,
			Via:    "claude_app",
			Reason: "Claude app does not expose a terminal PTY; approve in Claude app",
		}
	case ptyOK:
		caps.RemoteApprove = agents.CapabilityStatus{OK: true, Via: tgt.via(), ParallelSafe: true}
	default:
		caps.RemoteApprove = agents.CapabilityStatus{
			OK:     false,
			Code:   agents.ErrCodeCapabilityUnavailable,
			Reason: "no Rex/tmux terminal handle available for Claude remote approval",
		}
	}
	return caps
}

func (c *claudeDriver) FollowUp(ctx context.Context, ts *trackedSession, p agents.NodeFollowUpParams, text string) (agents.NodeFollowUpResult, *agents.CapabilityError) {
	if ts.backend == agents.BackendStandalone || p.Backend == agents.BackendStandalone {
		return agents.NodeFollowUpResult{}, c.standaloneDisabled(ts, p.SessionID, "follow_up")
	}
	if p.Mode == agents.FollowUpSteer {
		return agents.NodeFollowUpResult{}, &agents.CapabilityError{
			Code:                  agents.ErrCodeCapabilityUnsupported,
			Provider:              "claude",
			Backend:               cmp.Or(ts.backend, p.Backend),
			Device:                c.daemon.device,
			SessionID:             p.SessionID,
			Capability:            "steer_mid_turn",
			Reason:                "claude does not support mid-turn steering",
			SupportedAlternatives: []string{"mode:wake_idle", "mode:queue_next"},
		}
	}

	res, capErr := c.daemon.deliverClaudeFollowUp(p, text)
	if capErr == nil {
		return res, nil
	}
	if p.Mode != agents.FollowUpQueueNext && (ts.state == "idle" || ts.state == "") {
		if tgt, ok := resolvePTYTarget(ts); ok && ts.rawID != "" && ts.state == "idle" {
			if err := c.daemon.sendPTYTextAndEnter(ctx, tgt, text); err != nil {
				return agents.NodeFollowUpResult{}, c.daemon.followUpUnavailable("claude", p, err.Error(), "fleet_session_note")
			}
			return agents.NodeFollowUpResult{Accepted: true, Via: tgt.via(), Mode: p.Mode}, nil
		}
	}
	return agents.NodeFollowUpResult{}, capErr
}

func (c *claudeDriver) RespondPending(ctx context.Context, ts *trackedSession, p agents.NodeRespondPendingParams) (agents.NodeRespondPendingResult, *agents.CapabilityError) {
	if ts.backend == agents.BackendStandalone || p.Backend == agents.BackendStandalone {
		return agents.NodeRespondPendingResult{}, c.standaloneDisabled(ts, p.SessionID, "remote_approve")
	}
	if ts.backend == agents.BackendApp {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:                  agents.ErrCodeCapabilityUnsupported,
			Provider:              "claude",
			Backend:               ts.backend,
			Device:                c.daemon.device,
			SessionID:             p.SessionID,
			Capability:            "remote_approve",
			SessionState:          ts.state,
			Reason:                "Claude app does not expose a terminal PTY; approve in Claude app",
			SupportedAlternatives: []string{"respond_in_claude_app"},
		}
	}
	tgt, ok := resolvePTYTarget(ts)
	if !ok {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnavailable,
			Provider:   "claude",
			Backend:    ts.backend,
			Device:     c.daemon.device,
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     "no Rex or tmux terminal handle available for Claude remote approval",
		}
	}
	return c.daemon.sendPTYDecision(ctx, ts, tgt, p)
}
