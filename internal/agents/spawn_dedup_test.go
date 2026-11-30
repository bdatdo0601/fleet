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
			Name:         "slack-purplefish-c0br3eq5800-1796052657-748249",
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
		SessionName:  "slack-purplefish-c0br3eq5800-1796052657-748249",
		RepoPath:     "~/workspace/purplefish",
		RawID:        "codex-raw-1",
	}
	if err := hub.RecordSpawnDedup("purplefish:Ev1", "slack:purplefish:C0BR3EQ5800:1796052657.748249", rec); err != nil {
		t.Fatalf("RecordSpawnDedup: %v", err)
	}

	// Exact dedupe_key matches.
	got, err := hub.LookupSpawnDedup("purplefish:Ev1", "")
	if err != nil || got == nil || got.TargetDevice != "laptop" || got.SessionID != sess.SessionID {
		t.Fatalf("LookupSpawnDedup(dedupe_key) = %+v, err=%v", got, err)
	}

	// New dedupe_key with same active message_key matches.
	got, err = hub.LookupSpawnDedup("purplefish:Ev2", "slack:purplefish:C0BR3EQ5800:1796052657.748249")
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

	got, err = hub2.LookupSpawnDedup("purplefish:Ev1", "slack:purplefish:C0BR3EQ5800:1796052657.748249")
	if err != nil || got == nil || got.TargetDevice != "laptop" || got.SessionID != sess.SessionID {
		t.Fatalf("LookupSpawnDedup after reopen = %+v, err=%v", got, err)
	}

	// Closing the session lets a NEW dedupe_key on the same message_key spawn fresh,
	// while the original dedupe_key remains deduplicated.
	if err := hub2.MarkSessionClosed(sess.SessionID, "closed_by_fleet"); err != nil {
		t.Fatalf("MarkSessionClosed: %v", err)
	}
	gotNew, err := hub2.LookupSpawnDedup("purplefish:Ev3", "slack:purplefish:C0BR3EQ5800:1796052657.748249")
	if err != nil || gotNew != nil {
		t.Fatalf("expected nil after session closed for new dedupe_key, got %+v err=%v", gotNew, err)
	}
	gotOrig, err := hub2.LookupSpawnDedup("purplefish:Ev1", "slack:purplefish:C0BR3EQ5800:1796052657.748249")
	if err != nil || gotOrig == nil || gotOrig.SessionID != sess.SessionID {
		t.Fatalf("expected original dedupe_key to remain deduplicated after close, got %+v err=%v", gotOrig, err)
	}
}
