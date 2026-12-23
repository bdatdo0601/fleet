package assistant

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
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

func TestReconcilePendingCleanupsSkipsActiveStepAndRun(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	store := eng.store

	run, _, err := store.CreateOrResumeRun(303, "general", "top-live", 1, "m1")
	if err != nil {
		t.Fatalf("CreateOrResumeRun: %v", err)
	}
	if err := store.RecordRunStep(RunStep{
		RunID:        run.ID,
		Round:        1,
		Seq:          1,
		Kind:         RunStepToolIntent,
		CallID:       "call-live",
		ToolName:     "code_exec",
		ReplayPolicy: ReplayPolicyUnsafe,
		PayloadJSON:  `{"code":"time.sleep(5)"}`,
	}); err != nil {
		t.Fatalf("RecordRunStep: %v", err)
	}

	liveDir := filepath.Join(eng.sandbox.rootDir, ".ephemeral", "run-live")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sleep", "10")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	pgid := cmd.Process.Pid
	waitDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		<-waitDone
	})

	if err := store.MarkStepInFlight(run.ID, 1, "call-live", CleanupRef{
		PGID:         pgid,
		EphemeralDir: liveDir,
	}); err != nil {
		t.Fatalf("MarkStepInFlight: %v", err)
	}

	// 1. Active in-flight step must not be SIGKILLed or cleaned up by the 30s reconciler.
	eng.markStepInFlight(run.ID, 1, "call-live")
	if got := eng.ReconcilePendingCleanups(t.Context(), time.Now().UTC()); got != 0 {
		t.Fatalf("expected 0 reconciled while step is in flight, got %d", got)
	}
	if err := syscall.Kill(-pgid, 0); err != nil {
		t.Fatalf("live subprocess was killed while step in flight: %v", err)
	}
	if _, err := os.Stat(liveDir); err != nil {
		t.Fatalf("live ephemeral dir was deleted while step in flight: %v", err)
	}
	eng.unmarkStepInFlight(run.ID, 1, "call-live")

	// 2. Active run (matched by InboxEventID) must also skip reconciliation.
	eng.runMu.Lock()
	eng.activeRuns["general:top-live"] = &activeRunEntry{
		RunID:     "evt-303",
		EventID:   303,
		ChannelID: "general",
		TopicID:   "top-live",
	}
	eng.runMu.Unlock()
	if got := eng.ReconcilePendingCleanups(t.Context(), time.Now().UTC()); got != 0 {
		t.Fatalf("expected 0 reconciled while parent run is active, got %d", got)
	}
	if err := syscall.Kill(-pgid, 0); err != nil {
		t.Fatalf("live subprocess was killed while parent run active: %v", err)
	}

	// 3. Once neither step nor run is active (e.g. after crash/restart), reconciler cleans up PGID and dir.
	eng.runMu.Lock()
	delete(eng.activeRuns, "general:top-live")
	eng.runMu.Unlock()
	if got := eng.ReconcilePendingCleanups(t.Context(), time.Now().UTC()); got != 1 {
		t.Fatalf("expected 1 reconciled after run inactive, got %d", got)
	}
	<-waitDone
	if _, err := os.Stat(liveDir); !os.IsNotExist(err) {
		t.Fatalf("expected orphaned ephemeral dir removed, got err=%v", err)
	}
}

func TestFleetAgentTargetAliasesAndKillCleanup(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	eng := openInboxTestEngine(t, deps)
	store := eng.store

	cfg := eng.Config()
	cfg.AutoApprove = true
	tctx := &toolExecContext{
		ChannelID:      "general",
		TopicID:        "top-kill",
		Source:         "chat",
		ApprovalPolicy: ApprovalPolicyAuto,
		Config:         cfg,
	}

	// Register a watch and session owner for the target session.
	watch, err := deps.WatchAgent(AgentWatchRequest{
		ChannelID: "general",
		TopicID:   "top-kill",
		Target:    "mini/frontdoor-snap",
		Events:    []string{"idle"},
	})
	if err != nil {
		t.Fatalf("WatchAgent: %v", err)
	}
	// Populate TargetSession on the fake watch as the real daemon does.
	deps.mu.Lock()
	for i := range deps.watches {
		if deps.watches[i].ID == watch.ID {
			deps.watches[i].TargetSession = "mini:antigravity:c089138f-bdd"
			deps.watches[i].TargetDevice = "mini"
			deps.watches[i].TargetName = "frontdoor-snap"
		}
	}
	deps.mu.Unlock()
	if _, err := store.SetSessionOwner("mini:antigravity:c089138f-bdd", SessionOwnerKindTopic, "top-kill", false, "spawn"); err != nil {
		t.Fatal(err)
	}

	// Enqueue one stale agent_watch wakeup for the killed session and one for another session.
	killedWatchEv, _, err := store.EnqueueInboxTopic(
		"general",
		"top-kill",
		"agent_watch",
		"watch-killed-1",
		map[string]any{
			"ops_bindings": []map[string]any{{
				"provider":   "agent",
				"account":    "mini",
				"channel_id": "mini:antigravity:c089138f-bdd",
				"subject":    "mini:antigravity:c089138f-bdd",
			}},
			"prompt": "Watched session transitioned to idle.",
		},
		"",
	)
	if err != nil {
		t.Fatal(err)
	}
	otherWatchEv, _, err := store.EnqueueInboxTopic(
		"general",
		"top-other",
		"agent_watch",
		"watch-other-1",
		map[string]any{
			"ops_bindings": []map[string]any{{
				"provider":   "agent",
				"account":    "laptop",
				"channel_id": "laptop:codex:99999999-aaa",
				"subject":    "laptop:codex:99999999-aaa",
			}},
			"prompt": "Other session transitioned to idle.",
		},
		"",
	)
	if err != nil {
		t.Fatal(err)
	}

	// fleet_follow_up accepts agent_id alias (instead of only `to`).
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "fu-alias",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "fleet_follow_up",
			Arguments: `{"agent_id":"mini:antigravity:c089138f-bdd","message":"ping"}`,
		},
	}, tctx); err != nil {
		t.Fatalf("fleet_follow_up with agent_id alias failed: %v", err)
	}

	// fleet_kill_agent accepts agent_id alias (instead of only `session_id`) and cleans up watches, owner, and queued agent_watch inbox.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "kill-alias",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "fleet_kill_agent",
			Arguments: `{"agent_id":"mini:antigravity:c089138f-bdd"}`,
		},
	}, tctx); err != nil {
		t.Fatalf("fleet_kill_agent with agent_id alias failed: %v", err)
	}

	watchesAfter, _ := deps.ListWatches("")
	if len(watchesAfter) != 0 {
		t.Fatalf("expected watch deleted on fleet_kill_agent, still have %+v", watchesAfter)
	}
	if owner, _ := store.GetSessionOwner("mini:antigravity:c089138f-bdd"); owner != nil {
		t.Fatalf("expected session owner removed on fleet_kill_agent, got %+v", owner)
	}
	killedRow, err := store.GetInboxEvent(killedWatchEv.ID)
	if err != nil || killedRow.Status != "cancelled" {
		t.Fatalf("expected killed session's queued agent_watch cancelled, got status=%q err=%v", killedRow.Status, err)
	}
	otherRow, err := store.GetInboxEvent(otherWatchEv.ID)
	if err != nil || otherRow.Status != "queued" {
		t.Fatalf("expected unrelated agent_watch left queued, got status=%q err=%v", otherRow.Status, err)
	}
}
