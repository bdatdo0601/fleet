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
		d.out = d.out[:0]
		frame = d.fullSnapshotFrameLocked()
	}
	d.out = append(d.out, frame)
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

// beginOutbox starts a new connection generation without queueing the initial snapshot yet
// so concurrent hooks arriving during hello and initial Reconcile are buffered until
// prependFullSnapshot places the reconciled FullSync snapshot at the head of the stream.
func (d *Daemon) beginOutbox() (uint64, chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.outSeq++
	d.outGen = d.outSeq
	d.outWake = make(chan struct{}, 1)
	d.out = nil
	return d.outGen, d.outWake
}

// prependFullSnapshot places the current reconciled FullSync snapshot at the front of gen's
// outbox and wakes drainOutbox.
func (d *Daemon) prependFullSnapshot(gen uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.outGen != gen {
		return
	}
	snap := d.fullSnapshotFrameLocked()
	if len(d.out) > 0 && d.out[0].Type == "snapshot" {
		d.out[0] = snap
	} else {
		d.out = append([]agents.NodeFrame{snap}, d.out...)
	}
	select {
	case d.outWake <- struct{}{}:
	default:
	}
}

// openOutbox starts a new connection generation whose stream begins with a full snapshot.
// Frames queued for an earlier connection are discarded.
func (d *Daemon) openOutbox() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.outSeq++
	d.outGen = d.outSeq
	d.outWake = make(chan struct{}, 1)
	d.out = nil
	d.enqueueLocked(d.fullSnapshotFrameLocked())
	return d.outGen
}

func (d *Daemon) closeOutbox(gen uint64) {
	d.mu.Lock()
	if d.outGen == gen {
		d.outGen = 0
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
		d.mu.Unlock()
		for _, frame := range batch {
			if err := writeFrame(conn, frame); err != nil {
				return err
			}
		}
	}
}
