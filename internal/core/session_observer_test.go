package core

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func TestObserveSessionBatchLetsStartedCallsFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sessions := []agents.Session{{State: "idle"}, {State: "closed"}, {State: "idle"}}
		cutoff := time.Now().Add(2 * time.Minute)
		calls := 0
		n, err := observeSessionBatch(t.Context(), sessions, 12, cutoff, func(ctx context.Context, _ agents.Session) (int, error) {
			calls++
			time.Sleep(70 * time.Second)
			return 1, ctx.Err()
		})
		if err != nil || calls != 2 || n != 2 {
			t.Fatalf("expected both started calls to finish and third to wait, calls=%d observed=%d err=%v", calls, n, err)
		}
	})
}

func TestObserveSessionBatchHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sessions := []agents.Session{{State: "idle"}, {State: "closed"}}
	n, err := observeSessionBatch(ctx, sessions, 12, time.Time{}, func(context.Context, agents.Session) (int, error) {
		cancel()
		return 1, nil
	})
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatalf("expected cancellation after one observation, observed=%d err=%v", n, err)
	}
}
