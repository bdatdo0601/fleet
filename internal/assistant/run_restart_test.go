package assistant

import (
	"path/filepath"
	"testing"
)

func TestApplyRouteMetadataHandlesTargetWithoutActiveBrief(t *testing.T) {
	t.Parallel()
	active := &BriefingItem{ID: "br-active"}
	for _, tc := range []struct {
		name, routed, wantAction, wantTarget string
		active                               *BriefingItem
	}{
		{"routed target missing from board", "br-routed", "update_briefing", "br-routed", nil},
		{"routed target wins", "br-routed", "update_briefing", "br-routed", active},
		{"active only", "", "update_briefing", "br-active", active},
		{"neither", "", "create_briefing", "", nil},
	} {
		var dec triageDecisionItem
		applyRouteMetadataToDecision(&dec, triageRouteDecision{TargetBriefingID: tc.routed}, stage2LLMRequestPacket{ActiveBrief: tc.active})
		if dec.Action != tc.wantAction || dec.TargetBriefingID != tc.wantTarget {
			t.Errorf("%s: got %q/%q", tc.name, dec.Action, dec.TargetBriefingID)
		}
	}
}

func TestRunRestartsCountStallsSeparatelyFromProgress(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "a.db"), filepath.Join(tmp, "a.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	ev, _, err := eng.store.EnqueueInbox("general", "timer", "restart-progress", map[string]any{"content": "x"}, "")
	if err != nil {
		t.Fatal(err)
	}
	resume := func() AssistantRun {
		t.Helper()
		run, _, rErr := eng.store.CreateOrResumeRun(ev.ID, "general", "", 1, "m1")
		if rErr != nil {
			t.Fatal(rErr)
		}
		return run
	}
	run := resume()
	for i := 1; i <= defaultMaxRunRestarts+2; i++ {
		run.Round = i
		if err := eng.store.UpdateRunState(run); err != nil {
			t.Fatal(err)
		}
		run = resume()
		if run.StalledRestarts != 1 || run.RestartCount != i {
			t.Fatalf("restart %d with progress: stalled=%d total=%d", i, run.StalledRestarts, run.RestartCount)
		}
	}
	for i := 2; i <= defaultMaxRunRestarts; i++ {
		if run = resume(); run.StalledRestarts != i {
			t.Fatalf("restart without progress: stalled=%d, want %d", run.StalledRestarts, i)
		}
	}
}
