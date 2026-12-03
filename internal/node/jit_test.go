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
