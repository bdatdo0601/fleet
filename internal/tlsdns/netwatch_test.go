package tlsdns

import (
	"context"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatchAddrRejectsWildcardAndRebinds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	for _, bad := range []string{"0.0.0.0:443", "[::]:443"} {
		if err := WatchAddr(ctx, bad, 10*time.Millisecond, nil, func() bool { return true }, func() {}); err == nil {
			t.Fatalf("expected wildcard address %q to be rejected", bad)
		}
	}

	var present atomic.Bool
	var binds, losses atomic.Int32
	boundCh := make(chan struct{}, 4)
	lostCh := make(chan struct{}, 4)

	done := make(chan error, 1)
	go func() {
		done <- WatchAddr(
			ctx,
			"10.213.0.1:443",
			10*time.Millisecond,
			func(netip.Addr) bool { return present.Load() },
			func() bool {
				binds.Add(1)
				boundCh <- struct{}{}
				return true
			},
			func() {
				losses.Add(1)
				lostCh <- struct{}{}
			},
		)
	}()

	// Appear -> bind.
	present.Store(true)
	select {
	case <-boundCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first bind")
	}

	// Disappear -> lost.
	present.Store(false)
	select {
	case <-lostCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for lost callback")
	}

	// Return -> rebind.
	present.Store(true)
	select {
	case <-boundCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for rebind")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("WatchAddr returned error: %v", err)
	}
	if binds.Load() != 2 {
		t.Fatalf("expected 2 binds, got %d", binds.Load())
	}
	if losses.Load() != 2 {
		t.Fatalf("expected 2 losses (drop + shutdown), got %d", losses.Load())
	}
}
