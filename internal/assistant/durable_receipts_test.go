package assistant

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDurableReceiptsMonotonicPruneAndReconcile(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	store := eng.store

	run, _, err := store.CreateOrResumeRun(101, "general", "top-rcpt", 1, "m1")
	if err != nil {
		t.Fatalf("CreateOrResumeRun: %v", err)
	}
	if err := store.RecordRunStep(RunStep{
		RunID:        run.ID,
		Round:        1,
		Seq:          1,
		Kind:         RunStepToolIntent,
		CallID:       "call-1",
		ToolName:     "code_exec",
		ReplayPolicy: ReplayPolicyUnsafe,
		PayloadJSON:  `{"code":"echo hi"}`,
	}); err != nil {
		t.Fatalf("RecordRunStep: %v", err)
	}

	ephemBase := filepath.Join(eng.sandbox.rootDir, ".ephemeral")
	if err := os.MkdirAll(ephemBase, 0o755); err != nil {
		t.Fatal(err)
	}
	pinnedDir := filepath.Join(ephemBase, "run-pinned")
	unpinnedDir := filepath.Join(ephemBase, "run-unpinned")
	for _, d := range []string{pinnedDir, unpinnedDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Mark in-flight with ephemeral dir: outcome=unknown, cleanup_status=unconfirmed, evidence_pinned=1.
	if err := store.MarkStepInFlight(run.ID, 1, "call-1", CleanupRef{EphemeralDir: pinnedDir}); err != nil {
		t.Fatalf("MarkStepInFlight: %v", err)
	}

	// Finish run with an old timestamp; PruneOldRuns must skip pinned/unknown/unconfirmed.
	run.Status = RunStatusCompleted
	if err := store.UpdateRunState(run); err != nil {
		t.Fatalf("UpdateRunState: %v", err)
	}
	oldISO := "2020-01-01T00:00:00+00:00"
	_, _ = store.db.Exec(`UPDATE assistant_runs SET updated_at = ? WHERE id = ?`, oldISO, run.ID)

	if _, err := store.PruneOldRuns("2025-01-01T00:00:00+00:00", "2025-01-01T00:00:00+00:00"); err != nil {
		t.Fatalf("PruneOldRuns: %v", err)
	}
	var stepCnt int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM assistant_run_steps WHERE run_id = ?`, run.ID).Scan(&stepCnt); err != nil || stepCnt != 1 {
		t.Fatalf("expected pinned step preserved, got count=%d err=%v", stepCnt, err)
	}

	// CleanupStaleEphemeralWorkDirsExcept must preserve pinnedDir and delete unpinnedDir.
	eng.sandbox.CleanupStaleEphemeralWorkDirsExcept(store.PinnedEphemeralDirs())
	if _, err := os.Stat(pinnedDir); err != nil {
		t.Fatalf("expected pinned dir preserved, got %v", err)
	}
	if _, err := os.Stat(unpinnedDir); !os.IsNotExist(err) {
		t.Fatalf("expected unpinned dir removed, got err=%v", err)
	}

	// ReconcilePendingCleanups removes pinnedDir and confirms cleanup while outcome remains unknown (still pinned!).
	confirmed := eng.ReconcilePendingCleanups(t.Context(), time.Now().UTC())
	if confirmed != 1 {
		t.Fatalf("expected 1 confirmed cleanup, got %d", confirmed)
	}
	if _, err := os.Stat(pinnedDir); !os.IsNotExist(err) {
		t.Fatalf("expected reconciled ephemeral dir removed, got err=%v", err)
	}
	var outcome, cleanupSt string
	var pinned int
	if err := store.db.QueryRow(
		`SELECT outcome, cleanup_status, evidence_pinned FROM assistant_run_steps WHERE run_id = ? AND call_id = 'call-1'`,
		run.ID,
	).Scan(&outcome, &cleanupSt, &pinned); err != nil {
		t.Fatal(err)
	}
	if outcome != OutcomeUnknown || cleanupSt != CleanupConfirmed || pinned != 1 {
		t.Fatalf("unexpected state after cleanup: outcome=%s cleanup=%s pinned=%d", outcome, cleanupSt, pinned)
	}

	// Failed cleanup reports warn in Doctor; ok when none failed.
	if err := store.MarkStepCleanup(run.ID, 1, "call-1", CleanupFailed, "2099-01-01T00:00:00Z"); err != nil {
		t.Fatalf("MarkStepCleanup failed: %v", err)
	}
	if got := eng.checkCleanupDoctor(); got.Status != "warn" {
		t.Fatalf("expected step_cleanup doctor warn, got %+v", got)
	}
	if err := store.MarkStepCleanup(run.ID, 1, "call-1", CleanupConfirmed, ""); err != nil {
		t.Fatalf("MarkStepCleanup confirmed: %v", err)
	}
	if got := eng.checkCleanupDoctor(); got.Status != "ok" {
		t.Fatalf("expected step_cleanup doctor ok, got %+v", got)
	}

	// ObserveStepOutcome monotonically advances unknown -> returned and releases evidence_pinned.
	if err := store.ObserveStepOutcome(run.ID, 1, "call-1", "test", "verified external state"); err != nil {
		t.Fatalf("ObserveStepOutcome: %v", err)
	}
	if err := store.db.QueryRow(
		`SELECT outcome, cleanup_status, evidence_pinned FROM assistant_run_steps WHERE run_id = ? AND kind = ? AND call_id = 'call-1'`,
		run.ID, RunStepToolIntent,
	).Scan(&outcome, &cleanupSt, &pinned); err != nil {
		t.Fatal(err)
	}
	if outcome != OutcomeReturned || cleanupSt != CleanupConfirmed || pinned != 0 {
		t.Fatalf("unexpected settled state: outcome=%s cleanup=%s pinned=%d", outcome, cleanupSt, pinned)
	}

	// Now PruneOldRuns deletes both steps and the run.
	if _, err := store.PruneOldRuns("2025-01-01T00:00:00+00:00", "2025-01-01T00:00:00+00:00"); err != nil {
		t.Fatalf("PruneOldRuns after settle: %v", err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM assistant_runs WHERE id = ?`, run.ID).Scan(&stepCnt); err != nil || stepCnt != 0 {
		t.Fatalf("expected settled run pruned, got count=%d err=%v", stepCnt, err)
	}
}

func TestObserveStepOutcomeBySession(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	store := eng.store

	top, err := store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Spawn test", Slug: "spawn-test"})
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := store.CreateOrResumeRun(202, "general", top.ID, 1, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRunStep(RunStep{
		RunID:        run.ID,
		Round:        1,
		Seq:          1,
		Kind:         RunStepToolIntent,
		CallID:       "spawn-1",
		ToolName:     "fleet_spawn_agent",
		ReplayPolicy: ReplayPolicyUnsafe,
		PayloadJSON:  `{}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStepInFlight(run.ID, 1, "spawn-1", CleanupRef{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetSessionOwner("sess-xyz", SessionOwnerKindTopic, top.ID, false, "test"); err != nil {
		t.Fatal(err)
	}

	resolved := store.ObserveStepOutcomeBySession("sess-xyz", "agent.transition", "agent working")
	if resolved != 1 {
		t.Fatalf("expected 1 resolved spawn step, got %d", resolved)
	}
	var outcome string
	if err := store.db.QueryRow(
		`SELECT outcome FROM assistant_run_steps WHERE run_id = ? AND kind = ? AND call_id = 'spawn-1'`,
		run.ID, RunStepToolIntent,
	).Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	if outcome != OutcomeReturned {
		t.Fatalf("expected outcome=returned, got %s", outcome)
	}
}
