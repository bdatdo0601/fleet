package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func (d *Daemon) collectMachineSample(ctx context.Context) (*telemetry.MachineSample, error) {
	if d.opts.CollectMachineFn != nil {
		s, err := d.opts.CollectMachineFn(ctx)
		if err != nil {
			return nil, err
		}
		if s.Device == "" {
			s.Device = d.device
		}
		return &s, nil
	}
	s, err := telemetry.CollectMachineSample(ctx, telemetry.MachineCollectOpts{
		Device:     d.device,
		Collector:  "node",
		DaemonName: "fleet node",
		StartedAt:  d.startedAt,
	})
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// sendHeartbeat refreshes the hub's liveness timestamps for every tracked session. It joins the
// ordered outbox so it never overtakes a close for a session it no longer lists.
func (d *Daemon) sendHeartbeat(ctx context.Context) {
	d.mu.Lock()
	shouldSample := d.opts.CollectMachineFn != nil ||
		d.lastMachineSampleAt.IsZero() ||
		time.Since(d.lastMachineSampleAt) >= 30*time.Second
	if shouldSample {
		d.lastMachineSampleAt = time.Now()
	}
	d.mu.Unlock()

	var sample *telemetry.MachineSample
	if shouldSample {
		if s, err := d.collectMachineSample(ctx); err == nil {
			sample = s
		}
	}

	d.mu.Lock()
	ids := make([]string, 0, len(d.sessions))
	for id := range d.sessions {
		ids = append(ids, id)
	}
	d.enqueueLocked(agents.NodeFrame{
		Type:      "heartbeat",
		Heartbeat: &agents.NodeHeartbeat{RawIDs: ids, Machine: sample},
	})
	d.mu.Unlock()
}

func (d *Daemon) execRPCProfile(ctx context.Context, resp *agents.RPCResponse) {
	if s, err := d.collectMachineSample(ctx); err != nil {
		resp.Error = err.Error()
	} else {
		resp.Result, _ = json.Marshal(s)
	}
}
