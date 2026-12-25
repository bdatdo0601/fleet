package node

import (
	"context"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/ws"
)

// maxOutboxFrames bounds the queue; on overflow the queue collapses to one full snapshot.
const maxOutboxFrames = 1024

// enqueueLocked queues a frame for the hub. Callers hold d.mu and build the frame in the
// same critical section that reads the state it reports, so the hub receives frames in
// d.mu order and never applies an older snapshot after a newer one
// (specs/tla/SessionSync.tla, SendUnderLock). Frames are dropped while offline because
// every connection starts with a full snapshot.
func (d *Daemon) enqueueLocked(frame agents.NodeFrame) {
	if d.outGen == 0 {
		return
	}
	if len(d.out) >= maxOutboxFrames {
		collapsed := make([]agents.NodeFrame, 1, maxOutboxFrames)
		collapsed[0] = d.fullSnapshotFrameLocked()
		for _, f := range d.out {
			if f.Type == "rpc_resp" {
				collapsed = append(collapsed, f)
			}
		}
		if frame.Type == "rpc_resp" {
			collapsed = append(collapsed, frame)
		}
		d.out = collapsed
	} else {
		d.out = append(d.out, frame)
	}
	select {
	case d.outWake <- struct{}{}:
	default:
	}
}

func (d *Daemon) enqueueEventLocked(push agents.NodeEventPush) {
	d.enqueueLocked(agents.NodeFrame{Type: "event", Event: &push})
}

func (d *Daemon) fullSnapshotFrameLocked() agents.NodeFrame {
	list := make([]agents.SessionSnapshot, 0, len(d.sessions))
	for _, ts := range d.sessions {
		list = append(list, d.toSnapshot(ts))
	}
	snap := agents.NodeSnapshot{Sessions: list, FullSync: true}
	return agents.NodeFrame{Type: "snapshot", Snapshot: &snap}
}

// openOutboxWithSnapshot atomically starts a new connection generation and queues the
// initial FullSync snapshot at the head of the outbox so no concurrent hook or event can
// land ahead of it or be superseded out of order (specs/tla/SessionSync.tla, Reconnect).
func (d *Daemon) openOutboxWithSnapshot() (uint64, chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.outSeq++
	d.outGen = d.outSeq
	d.connEpoch = 0
	d.outWake = make(chan struct{}, 1)
	d.out = []agents.NodeFrame{d.fullSnapshotFrameLocked()}
	select {
	case d.outWake <- struct{}{}:
	default:
	}
	return d.outGen, d.outWake
}

func (d *Daemon) setConnEpoch(epoch uint64) {
	if epoch == 0 {
		return
	}
	d.mu.Lock()
	if d.outGen != 0 {
		d.connEpoch = epoch
	}
	d.mu.Unlock()
}

func (d *Daemon) closeOutbox(gen uint64) {
	d.mu.Lock()
	if d.outGen == gen {
		d.outGen = 0
		d.connEpoch = 0
		d.out = nil
	}
	d.mu.Unlock()
}

// enqueueForGen queues a frame only if connection generation gen is still current.
func (d *Daemon) enqueueForGen(gen uint64, frame agents.NodeFrame) {
	d.mu.Lock()
	if d.outGen == gen {
		d.enqueueLocked(frame)
	}
	d.mu.Unlock()
}

// drainOutbox writes generation gen's frames to conn in queue order until ctx ends,
// the generation changes, or a write fails.
func (d *Daemon) drainOutbox(ctx context.Context, conn *ws.WSConn, gen uint64, wake <-chan struct{}) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		}
		d.mu.Lock()
		if d.outGen != gen {
			d.mu.Unlock()
			return nil
		}
		batch := d.out
		d.out = nil
		epoch := d.connEpoch
		d.mu.Unlock()
		for _, frame := range batch {
			if frame.ConnEpoch == 0 && epoch > 0 {
				frame.ConnEpoch = epoch
			}
			if err := writeFrame(conn, frame); err != nil {
				return err
			}
		}
	}
}
