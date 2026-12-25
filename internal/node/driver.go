package node

import (
	"cmp"
	"context"
	"fmt"

	"github.com/bdatdo0601/fleet/internal/agents"
)

// ProviderDriver encapsulates per-provider runtime capabilities, follow-up delivery, and remote approvals.
type ProviderDriver interface {
	Name() string
	Capabilities(ts *trackedSession) agents.EffectiveCapabilities
	FollowUp(ctx context.Context, ts *trackedSession, p agents.NodeFollowUpParams, text string) (agents.NodeFollowUpResult, *agents.CapabilityError)
	RespondPending(ctx context.Context, ts *trackedSession, p agents.NodeRespondPendingParams) (agents.NodeRespondPendingResult, *agents.CapabilityError)
}

func (d *Daemon) initDrivers() {
	d.codexAS = newCodexAppServerClient(d, d.opts.CodexAppServerSock)
	regs := RegisteredHarnesses()
	d.drivers = make(map[string]ProviderDriver, len(regs))
	for _, reg := range regs {
		d.drivers[reg.Spec().ID] = reg.NewDriver(d)
	}
}

func (d *Daemon) driverFor(harness string) ProviderDriver {
	norm, _ := agents.NormalizeProvider(harness)
	if drv, ok := d.drivers[norm]; ok {
		return drv
	}
	return unsupportedDriver{daemon: d, harness: cmp.Or(norm, harness)}
}

func (d *Daemon) respondPendingRexOnly(
	ctx context.Context,
	ts *trackedSession,
	p agents.NodeRespondPendingParams,
	provider, appReason, appAlt, missingRexReason string,
) (agents.NodeRespondPendingResult, *agents.CapabilityError) {
	if ts.backend != agents.BackendRex {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:                  agents.ErrCodeCapabilityUnsupported,
			Provider:              provider,
			Backend:               ts.backend,
			Device:                d.device,
			SessionID:             p.SessionID,
			Capability:            "remote_approve",
			SessionState:          ts.state,
			Reason:                appReason,
			SupportedAlternatives: []string{appAlt},
			FallbackLinks:         d.buildFallbackLinks(ts),
		}
	}
	tgt, ok := resolvePTYTarget(ts)
	if !ok {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:          agents.ErrCodeCapabilityUnavailable,
			Provider:      provider,
			Backend:       ts.backend,
			Device:        d.device,
			SessionID:     p.SessionID,
			Capability:    "remote_approve",
			Reason:        missingRexReason,
			FallbackLinks: d.buildFallbackLinks(ts),
		}
	}
	return d.sendPTYDecision(ctx, ts, tgt, p)
}

func (d *Daemon) snapshotTrackedForAction(harness, backend, rawID string, pid *int) *trackedSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ts, ok := d.sessions[rawID]; ok {
		return cloneTrackedSession(ts)
	}
	if pid != nil && *pid > 0 {
		for _, ts := range d.sessions {
			if ts.harness == harness && ts.pid != nil && *ts.pid == *pid {
				return cloneTrackedSession(ts)
			}
		}
	}
	return &trackedSession{
		harness: harness,
		backend: backend,
		pid:     pid,
	}
}

type unsupportedDriver struct {
	daemon  *Daemon
	harness string
}

func (u unsupportedDriver) Name() string { return u.harness }

func (u unsupportedDriver) Capabilities(ts *trackedSession) agents.EffectiveCapabilities {
	return agents.ComputeEffectiveCapabilities(agents.ProfileFor(ts.harness, ts.backend), false, "unsupported provider")
}

func (u unsupportedDriver) FollowUp(_ context.Context, _ *trackedSession, p agents.NodeFollowUpParams, _ string) (agents.NodeFollowUpResult, *agents.CapabilityError) {
	return agents.NodeFollowUpResult{}, &agents.CapabilityError{
		Code:       agents.ErrCodeCapabilityUnsupported,
		Provider:   u.harness,
		Backend:    p.Backend,
		Device:     u.daemon.device,
		SessionID:  p.SessionID,
		Capability: "follow_up",
		Reason:     fmt.Sprintf("unsupported provider %q", u.harness),
	}
}

func (u unsupportedDriver) RespondPending(_ context.Context, _ *trackedSession, p agents.NodeRespondPendingParams) (agents.NodeRespondPendingResult, *agents.CapabilityError) {
	return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
		Code:       agents.ErrCodeCapabilityUnsupported,
		Provider:   u.harness,
		Backend:    p.Backend,
		Device:     u.daemon.device,
		SessionID:  p.SessionID,
		Capability: "remote_approve",
		Reason:     fmt.Sprintf("unsupported provider %q", u.harness),
	}
}
