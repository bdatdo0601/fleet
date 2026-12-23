package assistant

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
)

func stepInFlightKey(runID string, round int, callID string) string {
	return fmt.Sprintf("%s|%d|%s", strings.TrimSpace(runID), round, strings.TrimSpace(callID))
}

func (e *Engine) markStepInFlight(runID string, round int, callID string) {
	if e == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(callID) == "" {
		return
	}
	e.runMu.Lock()
	if e.inFlightSteps == nil {
		e.inFlightSteps = make(map[string]struct{})
	}
	e.inFlightSteps[stepInFlightKey(runID, round, callID)] = struct{}{}
	e.runMu.Unlock()
}

func (e *Engine) unmarkStepInFlight(runID string, round int, callID string) {
	if e == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(callID) == "" {
		return
	}
	e.runMu.Lock()
	delete(e.inFlightSteps, stepInFlightKey(runID, round, callID))
	e.runMu.Unlock()
}

func (e *Engine) isStepOrRunActive(runID string, round int, callID string, inboxEventID int64) bool {
	if e == nil {
		return false
	}
	cleanRunID := strings.TrimSpace(runID)
	e.runMu.Lock()
	defer e.runMu.Unlock()
	if _, ok := e.inFlightSteps[stepInFlightKey(cleanRunID, round, callID)]; ok {
		return true
	}
	for _, entry := range e.activeRuns {
		if entry == nil {
			continue
		}
		if inboxEventID > 0 && entry.EventID == inboxEventID {
			return true
		}
		if cleanRunID != "" && entry.RunID == cleanRunID {
			return true
		}
	}
	return false
}

// ReconcilePendingCleanups verifies orphaned process groups and ephemeral directories for
// tool steps whose cleanup_status is still unconfirmed. Steps belonging to currently running
// tool calls or active runs in this process are skipped so live sandbox processes are never killed.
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
		if e.isStepOrRunActive(st.RunID, st.Round, st.CallID, st.InboxEventID) {
			continue
		}
		if st.Ref.PGID > 0 {
			if err := syscall.Kill(-st.Ref.PGID, 0); !errors.Is(err, syscall.ESRCH) {
				_ = syscall.Kill(-st.Ref.PGID, syscall.SIGKILL)
				reaped := false
				for range 10 {
					if recheck := syscall.Kill(-st.Ref.PGID, 0); errors.Is(recheck, syscall.ESRCH) {
						reaped = true
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if !reaped {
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
