package node

import (
	"cmp"
	"context"

	"github.com/bdatdo0601/fleet/internal/agents"
)

type agyDriver struct {
	daemon *Daemon
}

func (a *agyDriver) Name() string { return "antigravity" }

func (a *agyDriver) Capabilities(ts *trackedSession) agents.EffectiveCapabilities {
	prof := agents.ProfileFor("antigravity", ts.backend)
	hasAgentAPI := cmp.Or(a.daemon.opts.AgentAPIBin, FindAgentAPIBinary()) != ""
	caps := agents.ComputeEffectiveCapabilities(prof, hasAgentAPI, "agentapi binary not found on node")
	caps.LiveStream = agents.CapabilityStatus{OK: true, Via: "jsonl_tail", ParallelSafe: true}

	if ts.backend == agents.BackendRex || ts.backend == agents.BackendTmux {
		if tgt, ok := resolvePTYTarget(ts); ok {
			caps.RemoteApprove = agents.CapabilityStatus{OK: true, Via: tgt.via(), ParallelSafe: true}
		} else {
			caps.RemoteApprove = agents.CapabilityStatus{
				OK:     false,
				Code:   agents.ErrCodeCapabilityUnavailable,
				Reason: "no Rex/tmux terminal handle available for agy CLI remote approval",
			}
		}
	} else {
		caps.RemoteApprove = agents.CapabilityStatus{
			OK:     false,
			Code:   agents.ErrCodeCapabilityUnsupported,
			Via:    "antigravity_app_web",
			Reason: "Antigravity app does not expose a parallel approval RPC; approve in Antigravity App or Web",
		}
	}
	return caps
}

func (a *agyDriver) FollowUp(ctx context.Context, ts *trackedSession, p agents.NodeFollowUpParams, text string) (agents.NodeFollowUpResult, *agents.CapabilityError) {
	if p.Mode == agents.FollowUpSteer {
		return agents.NodeFollowUpResult{}, &agents.CapabilityError{
			Code:                  agents.ErrCodeCapabilityUnsupported,
			Provider:              "antigravity",
			Backend:               cmp.Or(ts.backend, p.Backend),
			Device:                a.daemon.device,
			SessionID:             p.SessionID,
			Capability:            "steer_mid_turn",
			Reason:                "antigravity does not support mid-turn steering",
			SupportedAlternatives: []string{"mode:wake_idle", "mode:queue_next"},
		}
	}
	return a.daemon.deliverAntigravityFollowUp(ctx, p, text)
}

func (a *agyDriver) RespondPending(ctx context.Context, ts *trackedSession, p agents.NodeRespondPendingParams) (agents.NodeRespondPendingResult, *agents.CapabilityError) {
	if ts.backend != agents.BackendRex && ts.backend != agents.BackendTmux {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:                  agents.ErrCodeCapabilityUnsupported,
			Provider:              "antigravity",
			Backend:               ts.backend,
			Device:                a.daemon.device,
			SessionID:             p.SessionID,
			Capability:            "remote_approve",
			SessionState:          ts.state,
			Reason:                "Antigravity app does not expose a parallel approval RPC; approve in Antigravity App or Web",
			SupportedAlternatives: []string{"respond_in_antigravity_app_web"},
		}
	}
	tgt, ok := resolvePTYTarget(ts)
	if !ok {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnavailable,
			Provider:   "antigravity",
			Backend:    ts.backend,
			Device:     a.daemon.device,
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     "no Rex/tmux terminal handle available for agy remote approval",
		}
	}
	return a.daemon.sendPTYDecision(ctx, ts, tgt, p)
}
