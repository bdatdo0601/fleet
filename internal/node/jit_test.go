package node

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func TestProgressTrackerEdgeFilterDebounceAndReset(t *testing.T) {
	pt := newProgressTracker()
	t0 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	// 1. Plain text marks dirty and flushes immediately on first update.
	pt.applyDelta(progressDelta{RecentText: "Checking auth flow"}, t0)
	if !pt.shouldFlush(t0) {
		t.Fatal("expected initial progress update to flush immediately")
	}
	pt.markFlushed(t0)

	// 2. Subsequent text-only delta within 3s is debounced.
	t1 := t0.Add(1 * time.Second)
	pt.applyDelta(progressDelta{RecentText: "Running tests", FilesTouched: []string{"auth.go"}}, t1)
	if pt.shouldFlush(t1) {
		t.Fatal("expected text/file delta within 3s debounce window to wait")
	}
	// After 3s, it flushes.
	if !pt.shouldFlush(t0.Add(3500 * time.Millisecond)) {
		t.Fatal("expected debounced delta to flush after 3s")
	}
	pt.markFlushed(t0.Add(3500 * time.Millisecond))

	// 3. Phase/error/link triggers immediate flush even within 3s.
	t2 := t0.Add(4 * time.Second)
	pt.applyDelta(progressDelta{Phase: "Opening PR", Links: []string{"https://github.com/org/repo/pull/42"}}, t2)
	if !pt.shouldFlush(t2) {
		t.Fatal("expected phase/link delta to flush immediately")
	}
	pt.markFlushed(t2)

	// 4. Turn reset clears previous turn items.
	pt.applyDelta(progressDelta{ResetTurn: true, Phase: "New turn"}, t2.Add(time.Second))
	if len(pt.progress.FilesTouched) != 0 || len(pt.progress.Links) != 0 || pt.progress.Phase != "New turn" {
		t.Fatalf("expected turn reset to clear prior files/links, got %+v", pt.progress)
	}
}

func TestJSONLTailerAllThreeProvidersAndNoiseFilter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	agyDir := filepath.Join(home, ".gemini", "antigravity")
	t.Setenv("FLEET_AGY_APP_DATA_DIR", agyDir)

	// 1. Antigravity transcript with update_focus, update_steps, noisy read_file, edit_file, run_command.
	agyID := "11111111-1111-1111-1111-111111111111"
	agyLogDir := filepath.Join(agyDir, "brain", agyID, ".system_generated", "logs")
	if err := os.MkdirAll(agyLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agyJSONL := filepath.Join(agyLogDir, "transcript.jsonl")
	if err := os.WriteFile(agyJSONL, []byte(
		`{"type":"USER_INPUT","content":"<USER_REQUEST>Fix auth</USER_REQUEST>"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"Inspecting auth package","tool_calls":[{"name":"read_file","args":{"Path":"auth.go"}},{"name":"update_focus","args":{"focus":"Editing auth middleware"}},{"name":"update_steps","args":{"steps":[{"title":"Edit auth.go","status":"in_progress"}]}},{"name":"edit_file","args":{"TargetFile":"internal/auth/auth.go"}},{"name":"run_command","args":{"CommandLine":"go test ./internal/auth/..."}}]}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Claude transcript with ai-title, pr-link, noisy Read, Edit, Bash, tool_result error.
	claudeID := "22222222-2222-2222-2222-222222222222"
	claudeDir := filepath.Join(home, ".claude", "projects", "-tmp-repo")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeJSONL := filepath.Join(claudeDir, claudeID+".jsonl")
	if err := os.WriteFile(claudeJSONL, []byte(
		`{"type":"ai-title","aiTitle":"Fix flaky login"}`+"\n"+
			`{"type":"assistant","message":{"content":[{"type":"text","text":"Patching login handler"},{"type":"tool_use","name":"Read","input":{"file_path":"login.go"}},{"type":"tool_use","name":"Edit","input":{"file_path":"login.go"}},{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}`+"\n"+
			`{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":"FAIL TestLogin"}]}}`+"\n"+
			`{"type":"pr-link","prUrl":"https://github.com/org/repo/pull/99"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Codex transcript with task_started, message, update_plan, custom_tool_call.
	codexID := "33333333-3333-3333-3333-333333333333"
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "02")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexJSONL := filepath.Join(codexDir, "rollout-"+codexID+".jsonl")
	if err := os.WriteFile(codexJSONL, []byte(
		`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Updating Codex driver"}]}}`+"\n"+
			`{"type":"response_item","payload":{"type":"function_call","name":"update_plan","arguments":{"plan":[{"step":"Wire WS RPC","status":"done"},{"step":"Add tests","status":"in_progress"}]}}}`+"\n"+
			`{"type":"response_item","payload":{"type":"custom_tool_call","name":"apply_patch","input":"*** Begin Patch"}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.ProcessHook(t.Context(), HookEnvelope{Harness: "antigravity", Backend: "app", Event: "PreInvocation", RawID: agyID, CWD: "/tmp/repo", Transcript: agyJSONL, State: "working"})
	d.ProcessHook(t.Context(), HookEnvelope{Harness: "claude", Backend: "rex", Event: "UserPromptSubmit", RawID: claudeID, CWD: "/tmp/repo", Transcript: claudeJSONL, State: "working"})
	d.ProcessHook(t.Context(), HookEnvelope{Harness: "codex", Backend: "rex", Event: "UserPromptSubmit", RawID: codexID, CWD: "/tmp/repo", Transcript: codexJSONL, State: "working"})

	d.PollTranscriptStreams(t.Context())

	d.mu.Lock()
	agyLP := d.sessions[agyID].snapshotLiveProgressLocked()
	clSess := d.sessions[claudeID]
	clLP := clSess.snapshotLiveProgressLocked()
	cdxLP := d.sessions[codexID].snapshotLiveProgressLocked()
	d.mu.Unlock()

	if agyLP == nil || agyLP.Phase != "Editing auth middleware" || len(agyLP.Steps) != 1 || !slices.Contains(agyLP.FilesTouched, "internal/auth/auth.go") {
		t.Fatalf("unexpected agy LiveProgress: %+v", agyLP)
	}
	if clSess.title != "Fix flaky login" || clLP == nil || clLP.LastError != "FAIL TestLogin" || !slices.Contains(clLP.Links, "https://github.com/org/repo/pull/99") || !slices.Contains(clLP.FilesTouched, "login.go") {
		t.Fatalf("unexpected claude title=%q LiveProgress=%+v", clSess.title, clLP)
	}
	if cdxLP == nil || cdxLP.RecentText != "Updating Codex driver" || len(cdxLP.Steps) != 2 || !slices.Contains(cdxLP.FilesTouched, "patch") {
		t.Fatalf("unexpected codex LiveProgress: %+v", cdxLP)
	}
}

func TestClaudeProgressSlidingWindowClearErrorAndMissedStopRecovery(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())

	// 1. Implicit Phase updates on newer RecentText while preserving debounce and explicit Phase precedence.
	pt := newProgressTracker()
	t0 := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	pt.applyDelta(progressDelta{RecentText: "Step one narration"}, t0)
	pt.markFlushed(t0)
	pt.applyDelta(progressDelta{RecentText: "Step two narration\nmore detail"}, t0.Add(time.Second))
	if pt.progress.Phase != "Step two narration" || pt.shouldFlush(t0.Add(time.Second)) {
		t.Fatalf("expected implicit phase update without breaking 3s debounce, got phase=%q shouldFlush=%v", pt.progress.Phase, pt.shouldFlush(t0.Add(time.Second)))
	}
	pt.applyDelta(progressDelta{Phase: "Explicit focus"}, t0.Add(2*time.Second))
	pt.applyDelta(progressDelta{RecentText: "Later narration"}, t0.Add(3*time.Second))
	if pt.progress.Phase != "Explicit focus" {
		t.Fatalf("expected explicit Phase not overwritten by RecentText, got %q", pt.progress.Phase)
	}

	// 2. Sliding window keeps the newest commands_run and files_touched.
	for i := range maxProgressCommands + 3 {
		pt.applyDelta(progressDelta{CommandsRun: []string{"cmd-" + string(rune('a'+i))}}, t0.Add(time.Duration(i)*time.Second))
	}
	if len(pt.progress.CommandsRun) != maxProgressCommands || pt.progress.CommandsRun[0] == "cmd-a" || pt.progress.CommandsRun[len(pt.progress.CommandsRun)-1] != "cmd-k" {
		t.Fatalf("expected sliding window to keep newest commands, got %+v", pt.progress.CommandsRun)
	}

	// 3. Synthetic user messages do not reset turn, LastError clears on OK tool_result, and missed Stop recovers via turn_duration.
	claudeID := "44444444-4444-4444-4444-444444444444"
	claudeDir := filepath.Join(home, ".claude", "projects", "-tmp-repo")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeJSONL := filepath.Join(claudeDir, claudeID+".jsonl")
	oldTS := time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(claudeJSONL, []byte(
		`{"type":"system","subtype":"turn_duration","timestamp":"`+oldTS+`","durationMs":100}`+"\n"+
			`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"a.go"}}]}}`+"\n"+
			`{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":"boom"}]}}`+"\n"+
			`{"type":"user","message":{"content":"<task-notification><status>completed</status></task-notification>"}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	pid := 5151
	bgProcs := []string{}
	d, err := New(Opts{
		Device:              "laptop",
		APIURL:              "http://127.0.0.1:7443",
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		TurnCompleteGrace:   30 * time.Millisecond,
		CheckBgProcsFn:      func(string, int) []string { return append([]string(nil), bgProcs...) },
	})
	if err != nil {
		t.Fatal(err)
	}
	d.ProcessHook(t.Context(), HookEnvelope{
		Harness:    "claude",
		Backend:    agents.BackendRex,
		Event:      "UserPromptSubmit",
		RawID:      claudeID,
		PID:        &pid,
		CWD:        "/tmp/repo",
		Transcript: claudeJSONL,
		State:      "working",
	})

	d.PollTranscriptStreams(t.Context())
	d.mu.Lock()
	ts := d.sessions[claudeID]
	lp1 := ts.snapshotLiveProgressLocked()
	state1 := ts.state
	pendingAt1 := ts.pendingTurnCompleteAt
	d.mu.Unlock()
	if state1 != "working" || !pendingAt1.IsZero() {
		t.Fatalf("expected historical turn_duration ignored and state still working, got state=%q pendingAt=%v", state1, pendingAt1)
	}
	if lp1 == nil || lp1.LastError != "boom" || !slices.Contains(lp1.FilesTouched, "a.go") {
		t.Fatalf("expected synthetic task-notification NOT to clear turn progress, got %+v", lp1)
	}

	// Append OK tool_result + final assistant text + current turn_duration.
	curTS := time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
	f, err := os.OpenFile(claudeJSONL, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(
		`{"type":"user","message":{"content":[{"type":"tool_result","is_error":false,"content":"ok"}]}}` + "\n" +
			`{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"Codebase review complete."}]}}` + "\n" +
			`{"type":"system","subtype":"turn_duration","timestamp":"` + curTS + `","durationMs":250}` + "\n",
	)
	_ = f.Close()

	// First poll clears LastError and arms pendingTurnCompleteAt.
	d.PollTranscriptStreams(t.Context())
	d.mu.Lock()
	lp2 := d.sessions[claudeID].snapshotLiveProgressLocked()
	state2 := d.sessions[claudeID].state
	d.mu.Unlock()
	if lp2 == nil || lp2.LastError != "" {
		t.Fatalf("expected LastError cleared after OK tool_result/text, got %+v", lp2)
	}
	if state2 != "working" {
		t.Fatalf("expected session still working during TurnCompleteGrace, got %q", state2)
	}

	// Second poll after grace period reconciles missed Stop -> idle with final digest and cleared LiveProgress.
	time.Sleep(45 * time.Millisecond)
	d.PollTranscriptStreams(t.Context())
	d.mu.Lock()
	tsAfter := d.sessions[claudeID]
	lpAfter := tsAfter.snapshotLiveProgressLocked()
	d.mu.Unlock()
	if tsAfter.state != "idle" || lpAfter != nil || tsAfter.lastDigest == nil || tsAfter.lastDigest.FinalAssistant != "Codebase review complete." {
		t.Fatalf("expected missed-Stop recovery to transition to idle with final digest and nil LiveProgress, got state=%q lp=%+v digest=%+v", tsAfter.state, lpAfter, tsAfter.lastDigest)
	}
}
