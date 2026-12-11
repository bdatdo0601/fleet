package agents

import (
	"path/filepath"
	"testing"
)

func TestSpawnDedupLifecycleAndPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "agents.db")
	hub, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	sess, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		Session: SessionSnapshot{
			Harness:      "codex",
			Backend:      BackendRex,
			RawID:        "codex-raw-1",
			Name:         "slack-acme-c0123456789-1700000001-748249",
			ExplicitName: true,
			State:        "working",
		},
	})
	if err != nil {
		t.Fatalf("ApplyNodeEvent: %v", err)
	}

	rec := SpawnReceipt{
		SessionID:    sess.SessionID,
		TargetDevice: "laptop",
		Harness:      "codex",
		Backend:      BackendRex,
		SessionName:  "slack-acme-c0123456789-1700000001-748249",
		RepoPath:     "~/workspace/acme",
		RawID:        "codex-raw-1",
	}
	if err := hub.RecordSpawnDedup("acme:Ev1", "slack:acme:C0123456789:1700000001.748249", rec); err != nil {
		t.Fatalf("RecordSpawnDedup: %v", err)
	}

	// Exact dedupe_key matches.
	got, err := hub.LookupSpawnDedup("acme:Ev1", "")
	if err != nil || got == nil || got.TargetDevice != "laptop" || got.SessionID != sess.SessionID {
		t.Fatalf("LookupSpawnDedup(dedupe_key) = %+v, err=%v", got, err)
	}

	// New dedupe_key with same active message_key matches.
	got, err = hub.LookupSpawnDedup("acme:Ev2", "slack:acme:C0123456789:1700000001.748249")
	if err != nil || got == nil || got.TargetDevice != "laptop" || got.SessionName != rec.SessionName {
		t.Fatalf("LookupSpawnDedup(message_key) = %+v, err=%v", got, err)
	}

	// Persists across hub reopen.
	if err := hub.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	hub2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen Open: %v", err)
	}
	t.Cleanup(func() { _ = hub2.Close() })

	got, err = hub2.LookupSpawnDedup("acme:Ev1", "slack:acme:C0123456789:1700000001.748249")
	if err != nil || got == nil || got.TargetDevice != "laptop" || got.SessionID != sess.SessionID {
		t.Fatalf("LookupSpawnDedup after reopen = %+v, err=%v", got, err)
	}

	// Closing the session lets a NEW dedupe_key on the same message_key spawn fresh,
	// while the original dedupe_key remains deduplicated.
	if err := hub2.MarkSessionClosed(sess.SessionID, "closed_by_fleet"); err != nil {
		t.Fatalf("MarkSessionClosed: %v", err)
	}
	gotNew, err := hub2.LookupSpawnDedup("acme:Ev3", "slack:acme:C0123456789:1700000001.748249")
	if err != nil || gotNew != nil {
		t.Fatalf("expected nil after session closed for new dedupe_key, got %+v err=%v", gotNew, err)
	}
	gotOrig, err := hub2.LookupSpawnDedup("acme:Ev1", "slack:acme:C0123456789:1700000001.748249")
	if err != nil || gotOrig == nil || gotOrig.SessionID != sess.SessionID {
		t.Fatalf("expected original dedupe_key to remain deduplicated after close, got %+v err=%v", gotOrig, err)
	}
}

func TestPendingSpawnDedupAndFullExplicitNames(t *testing.T) {
	hub, err := Open(filepath.Join(t.TempDir(), "agents.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	// 1. Explicit names preserve full >32-char deterministic Slack names without colliding on a 32-char prefix.
	nameA := "slack-acme-c0123456789-1700000100-199929"
	nameB := "slack-acme-c0123456789-1700000200-888888"
	sessA, err := hub.ApplyNodeEvent("workstation", NodeEventPush{
		Session: SessionSnapshot{
			Harness: "codex", Backend: BackendRex, RawID: "raw-a",
			Name: nameA, ExplicitName: true, State: "working",
		},
	})
	if err != nil {
		t.Fatalf("ApplyNodeEvent A: %v", err)
	}
	sessB, err := hub.ApplyNodeEvent("laptop", NodeEventPush{
		Session: SessionSnapshot{
			Harness: "codex", Backend: BackendRex, RawID: "raw-b",
			Name: nameB, ExplicitName: true, State: "working",
		},
	})
	if err != nil {
		t.Fatalf("ApplyNodeEvent B: %v", err)
	}
	if sessA.Name != nameA || sessB.Name != nameB || sessA.Name == sessB.Name {
		t.Fatalf("expected full distinct explicit names, got %q and %q", sessA.Name, sessB.Name)
	}
	liveA, err := hub.FindLiveSessionsByName("codex", nameA)
	if err != nil || len(liveA) != 1 || liveA[0].SessionID != sessA.SessionID {
		t.Fatalf("FindLiveSessionsByName(nameA) = %+v err=%v", liveA, err)
	}

	// 2. Pending receipt lifecycle: record pending -> lookup -> promote -> pending cannot downgrade -> clear pending only.
	pendName := "slack-acme-c0123456789-1700000300-111111"
	pendRec := SpawnReceipt{
		TargetDevice: "workstation",
		Harness:      "codex",
		Backend:      BackendRex,
		SessionName:  pendName,
		RepoPath:     "~/workspace/acme-app",
	}
	if err := hub.RecordPendingSpawnDedup("acme:EvPend", "slack:acme:C0123456789:1700000300.111111", pendRec); err != nil {
		t.Fatalf("RecordPendingSpawnDedup: %v", err)
	}
	gotPend, err := hub.LookupSpawnDedup("acme:EvPend", "")
	if err != nil || gotPend == nil || !gotPend.Pending || gotPend.TargetDevice != "workstation" {
		t.Fatalf("expected pending receipt on workstation, got %+v err=%v", gotPend, err)
	}
	byName, err := hub.LookupSpawnDedupBySessionName("codex", pendName)
	if err != nil || byName == nil || !byName.Pending || byName.TargetDevice != "workstation" {
		t.Fatalf("LookupSpawnDedupBySessionName = %+v err=%v", byName, err)
	}

	// ClearPendingSpawnDedup removes pending rows.
	if err := hub.ClearPendingSpawnDedup("acme:EvPend", "slack:acme:C0123456789:1700000300.111111"); err != nil {
		t.Fatalf("ClearPendingSpawnDedup: %v", err)
	}
	if gotCleared, err := hub.LookupSpawnDedup("acme:EvPend", "slack:acme:C0123456789:1700000300.111111"); err != nil || gotCleared != nil {
		t.Fatalf("expected cleared pending receipt to be nil, got %+v err=%v", gotCleared, err)
	}

	// Confirm via ConfirmSpawnDedupBySessionName, verify RecordPendingSpawnDedup and ClearPendingSpawnDedup do NOT overwrite/delete confirmed rows.
	if err := hub.RecordPendingSpawnDedup("acme:EvConf", "slack:acme:C0123456789:1700000100.199929", SpawnReceipt{
		TargetDevice: "laptop", Harness: "codex", Backend: BackendRex, SessionName: nameA,
	}); err != nil {
		t.Fatalf("RecordPendingSpawnDedup 2: %v", err)
	}
	if err := hub.ConfirmSpawnDedupBySessionName("codex", nameA, sessA); err != nil {
		t.Fatalf("ConfirmSpawnDedupBySessionName: %v", err)
	}
	if err := hub.RecordPendingSpawnDedup("acme:EvConf", "slack:acme:C0123456789:1700000100.199929", SpawnReceipt{
		TargetDevice: "laptop", Harness: "codex", Backend: BackendRex, SessionName: nameA,
	}); err != nil {
		t.Fatalf("RecordPendingSpawnDedup downgrade attempt: %v", err)
	}
	if err := hub.ClearPendingSpawnDedup("acme:EvConf", "slack:acme:C0123456789:1700000100.199929"); err != nil {
		t.Fatalf("ClearPendingSpawnDedup on confirmed: %v", err)
	}
	gotConf, err := hub.LookupSpawnDedup("acme:EvConf", "")
	if err != nil || gotConf == nil || gotConf.Pending || gotConf.SessionID != sessA.SessionID || gotConf.TargetDevice != "workstation" {
		t.Fatalf("expected confirmed receipt preserved with sessA, got %+v err=%v", gotConf, err)
	}

	// Closing sessA allows re-spawning the same message_key with a new dedupe_key via RecordPendingSpawnDedup.
	if err := hub.MarkSessionClosed(sessA.SessionID, "session_end_hook"); err != nil {
		t.Fatalf("MarkSessionClosed: %v", err)
	}
	const mkClosed = "slack:acme:C0123456789:1700000100.199929"
	if err := hub.RecordPendingSpawnDedup("acme:EvReSpawn", mkClosed, SpawnReceipt{
		TargetDevice: "laptop", Harness: "codex", Backend: BackendRex, SessionName: "respawn-name",
	}); err != nil {
		t.Fatalf("RecordPendingSpawnDedup after closed message_key: %v", err)
	}
	gotRe, err := hub.LookupSpawnDedup("acme:EvReSpawn2", mkClosed)
	if err != nil || gotRe == nil || !gotRe.Pending || gotRe.SessionID != "" || gotRe.SessionName != "respawn-name" || gotRe.TargetDevice != "laptop" {
		t.Fatalf("expected fresh pending receipt after closing previous message_key session, got %+v err=%v", gotRe, err)
	}
}
