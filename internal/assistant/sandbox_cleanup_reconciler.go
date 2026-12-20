package assistant

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// ReconcilePendingCleanups verifies orphaned process groups and ephemeral directories for
// tool steps whose cleanup_status is still unconfirmed.
func (e *Engine) ReconcilePendingCleanups(ctx context.Context, now time.Time) int {
	if e == nil || e.store == nil {
		return 0
	}
	nowISO := now.UTC().Format(time.RFC3339)
	steps, err := e.store.ListPendingCleanupSteps(nowISO, 50)
	if err != nil || len(steps) == 0 {
		return 0
	}
	confirmed := 0
	for _, st := range steps {
		if ctx.Err() != nil {
			break
		}
		if st.Ref.PGID > 0 {
			if err := syscall.Kill(-st.Ref.PGID, 0); !errors.Is(err, syscall.ESRCH) {
				_ = syscall.Kill(-st.Ref.PGID, syscall.SIGKILL)
				if recheck := syscall.Kill(-st.Ref.PGID, 0); !errors.Is(recheck, syscall.ESRCH) {
					nextCheck := now.Add(2 * time.Minute).UTC().Format(time.RFC3339)
					_ = e.store.MarkStepCleanup(st.RunID, st.Round, st.CallID, CleanupFailed, nextCheck)
					continue
				}
			}
		}
		if st.Ref.EphemeralDir != "" {
			if rmErr := os.RemoveAll(st.Ref.EphemeralDir); rmErr != nil && !os.IsNotExist(rmErr) {
				nextCheck := now.Add(2 * time.Minute).UTC().Format(time.RFC3339)
				_ = e.store.MarkStepCleanup(st.RunID, st.Round, st.CallID, CleanupFailed, nextCheck)
				continue
			}
		}
		if err := e.store.MarkStepCleanup(st.RunID, st.Round, st.CallID, CleanupConfirmed, ""); err == nil {
			confirmed++
		}
	}
	return confirmed
}
