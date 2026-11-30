package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
)

func runAgentCLI(args ...string) (int, string, string) {
	var out, errBuf bytes.Buffer
	rc := Run(args, &IO{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errBuf,
	})
	return rc, out.String(), errBuf.String()
}

func TestCLIAgentsProvidersInspectNotesEventsRenameAndClose(t *testing.T) {
	f, _, tmp := setupCLIServer(t)
	if _, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude",
			Backend: agents.BackendRex,
			RawID:   "coord-1",
			CWD:     tmp,
			Title:   "Coordinator",
			State:   "idle",
			LastDigest: &agents.TurnDigest{
				TurnNumber:     1,
				StopReason:     "end_turn",
				FinalAssistant: "second",
			},
			Artifacts: []agents.ArtifactInfo{
				{Path: "/tmp/plan.md", Kind: "plan", SizeBytes: 42, UpdatedAt: "2026-11-28T00:00:00Z"},
			},
		},
		EventKind: agents.EventTurnDigest,
		Summary:   "second",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "codex",
			Backend: agents.BackendRex,
			RawID:   "worker-1",
			CWD:     tmp,
			Title:   "Worker",
			State:   "working",
		},
		EventKind: agents.EventStateUpdate,
		Summary:   "started working",
	}); err != nil {
		t.Fatal(err)
	}

	// providers --json
	rc, out, errStr := runAgentCLI("agents", "providers", "--json")
	if rc != 0 || !strings.Contains(out, `"profiles"`) {
		t.Fatalf("agents providers failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	// ls --harness --json
	rc, out, errStr = runAgentCLI("agents", "ls", "--harness", "codex", "--json")
	if rc != 0 || !strings.Contains(out, "lighthouse:codex:worker-1") || strings.Contains(out, "coord-1") {
		t.Fatalf("agents ls --json failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	// inspect --json
	rc, out, errStr = runAgentCLI("agents", "inspect", "coordinator", "--json")
	if rc != 0 {
		t.Fatalf("agents inspect failed: rc=%d err=%q", rc, errStr)
	}
	var insp struct {
		Session agents.SessionDetail `json:"session"`
	}
	if err := json.Unmarshal([]byte(out), &insp); err != nil || insp.Session.LastDigest == nil || insp.Session.LastDigest.FinalAssistant != "second" {
		t.Fatalf("unexpected inspect output: %s err=%v", out, err)
	}

	// note + events + artifacts list
	rc, out, errStr = runAgentCLI("agents", "note", "coordinator", "handoff ready", "--json")
	if rc != 0 || !strings.Contains(out, "handoff ready") {
		t.Fatalf("agents note add failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	rc, out, errStr = runAgentCLI("agents", "events", "coordinator", "--json")
	if rc != 0 || !strings.Contains(out, "handoff ready") {
		t.Fatalf("agents events failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	rc, out, errStr = runAgentCLI("agents", "artifacts", "coordinator", "--json")
	if rc != 0 || !strings.Contains(out, "/tmp/plan.md") {
		t.Fatalf("agents artifacts list failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	// rename & follow-up offline error
	rc, out, errStr = runAgentCLI("agents", "rename", "lighthouse:claude:coord-1", "lead-agent", "--json")
	if rc != 0 || !strings.Contains(out, `"name": "lead-agent"`) {
		t.Fatalf("agents rename failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	rc, out, errStr = runAgentCLI("agents", "follow-up", "lead-agent", "status?", "--json")
	if rc == 0 || !strings.Contains(out, `"capability_unavailable"`) {
		t.Fatalf("expected structured capability_unavailable JSON on offline follow-up, got rc=%d out=%q err=%q", rc, out, errStr)
	}

	// close & close-all
	rc, out, errStr = runAgentCLI("agents", "close", "lighthouse:codex:worker-1", "--json")
	if rc != 0 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("agents close failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	if rc, _, errStr = runAgentCLI("agents", "close-all"); rc == 0 || !strings.Contains(errStr, "--yes") {
		t.Fatalf("expected close-all without --yes to fail, got rc=%d err=%q", rc, errStr)
	}
	rc, out, errStr = runAgentCLI("agents", "close-all", "--yes", "--device", "lighthouse", "--json")
	if rc != 0 || !strings.Contains(out, `"closed": 1`) {
		t.Fatalf("agents close-all failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
}

func TestCLINodeHelpAndValidation(t *testing.T) {
	var out, errBuf bytes.Buffer
	rc := Run([]string{"node", "help"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "--backend auto|rex|tmux") {
		t.Fatalf("node help failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"node", "install", "--backend", "invalid"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc == 0 || !strings.Contains(errBuf.String(), "invalid --backend") {
		t.Fatalf("expected invalid --backend error, got rc=%d err=%q", rc, errBuf.String())
	}
}

func TestCLIAgentsPaths(t *testing.T) {
	f, _, _ := setupCLIServer(t)
	if _, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude",
			Backend: agents.BackendRex,
			RawID:   "p1",
			CWD:     "/Users/alice/workspace/fleet",
			Repo:    "fleet",
			State:   "working",
		},
	}); err != nil {
		t.Fatal(err)
	}

	rc, out, errStr := runAgentCLI("agents", "paths", "--json")
	if rc != 0 || !strings.Contains(out, "/Users/alice/workspace/fleet") || !strings.Contains(out, `"fleet"`) {
		t.Fatalf("agents paths --json failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	rc, out, errStr = runAgentCLI("agents", "paths", "add", "~/workspace/other", "--device", "lighthouse", "--repo", "other", "--json")
	if rc != 0 || !strings.Contains(out, "~/workspace/other") {
		t.Fatalf("agents paths add failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	rc, out, errStr = runAgentCLI("agents", "paths", "add", "~", "--device", "lighthouse")
	if rc != 0 || !strings.Contains(out, "(repo=-)") || strings.Contains(out, "<nil>") {
		t.Fatalf("agents paths add without repo failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	rc, out, errStr = runAgentCLI("agents", "paths", "rm", "~/workspace/other", "--device", "lighthouse", "--json")
	if rc != 0 || !strings.Contains(out, `"deleted": true`) {
		t.Fatalf("agents paths rm failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
}

func TestCLIAgentsWatchAndWait(t *testing.T) {
	f, _, tmp := setupCLIServer(t)

	_, _ = f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude", Backend: agents.BackendRex, RawID: "coord-1", CWD: tmp,
			Name: "coord", ExplicitName: true, State: "working",
		},
	})
	_, _ = f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "codex", Backend: agents.BackendRex, RawID: "wrk-1", CWD: tmp,
			Name: "wrk", ExplicitName: true, State: "working",
		},
	})

	// 1. Push watch create, ls, rm
	rc, out, errStr := runAgentCLI("agents", "watch", "wrk", "--session", "lighthouse:claude:coord-1", "--on", "idle,waiting", "--once", "--json")
	if rc != 0 || !strings.Contains(out, `"target_session": "lighthouse:codex:wrk-1"`) {
		t.Fatalf("agents watch create failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	rc, out, errStr = runAgentCLI("agents", "watch", "ls", "--session", "lighthouse:claude:coord-1", "--json")
	if rc != 0 || !strings.Contains(out, "lighthouse:codex:wrk-1") {
		t.Fatalf("agents watch ls failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	rc, out, errStr = runAgentCLI("agents", "watch", "rm", "wrk", "--session", "lighthouse:claude:coord-1", "--json")
	if rc != 0 || !strings.Contains(out, `"deleted": 1`) {
		t.Fatalf("agents watch rm failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	// 2. Blocking watch --wait
	go func() {
		time.Sleep(40 * time.Millisecond)
		_, _ = f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
			Session: agents.SessionSnapshot{
				Harness: "codex", Backend: agents.BackendRex, RawID: "wrk-1", CWD: tmp, State: "idle",
				LastDigest: &agents.TurnDigest{TurnNumber: 1, FinalAssistant: "Build succeeded"},
			},
			EventKind: agents.EventTurnDigest,
		})
	}()
	rc, out, errStr = runAgentCLI("agents", "watch", "wrk", "--wait", "--timeout", "3", "--json")
	if rc != 0 || !strings.Contains(out, `"matched": true`) || !strings.Contains(out, "Build succeeded") {
		t.Fatalf("agents watch --wait failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
	var res core.ProvidersResult
	_ = res
}

func TestCLIAgentsHandoffAndFollowUpAssistant(t *testing.T) {
	f, _, tmp := setupCLIServer(t)

	sess, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude", Backend: agents.BackendRex, RawID: "cli-ho-1", CWD: tmp,
			Name: "ho-worker", ExplicitName: true, State: "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  agents.AssistantDevice,
		WatcherSession: agents.AssistantSessionID("general"),
		TopicID:        "topic-cli-1",
		Target:         sess.SessionID,
	}); err != nil {
		t.Fatal(err)
	}

	rc, out, errStr := runAgentCLI("agents", "handoff", "--session", sess.SessionID, "--next-step", "Merge PR", "--status", "ready", "--json", "PR #12 ready")
	if rc != 0 || !strings.Contains(out, `"channel_id": "general"`) || !strings.Contains(out, `"topic_id": "topic-cli-1"`) {
		t.Fatalf("agents handoff failed: rc=%d out=%q err=%q", rc, out, errStr)
	}

	t.Setenv("FLEET_SESSION_ID", sess.SessionID)
	rc, out, errStr = runAgentCLI("agents", "follow-up", "assistant", "Ready for next step", "--json")
	if rc != 0 || !strings.Contains(out, `"session_id": "assistant:general"`) || !strings.Contains(out, `"mode": "handoff"`) {
		t.Fatalf("agents follow-up assistant failed: rc=%d out=%q err=%q", rc, out, errStr)
	}
}
