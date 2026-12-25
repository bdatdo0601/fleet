package session

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestUpgradePropagatesRestoreErrorOnResumeFailure(t *testing.T) {
	se := newSessionEnv(t)
	_ = se.installFakeRex()
	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if _, err := Start(StartOpts{
		Harness: "claude", Name: "alpha-fail", Directory: repo, UseRex: true,
		Stdout: &out, Stderr: &errBuf,
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	_ = se.waitRexReady("claude", "alpha-fail", 0)

	// Simulate an upgrade command that succeeds, while resuming the stopped session fails.
	se.writeExec("claude", "#!/bin/sh\nexit 1\n")
	err := Upgrade("claude", testFleetBin, &out, &errBuf)
	if err == nil {
		t.Fatal("expected Upgrade to propagate restore error when resume fails")
	}
}

func TestHandleHookPassesCallerPIDAndGuardsNestedChild(t *testing.T) {
	stateDir := t.TempDir()
	stateFile := filepath.Join(stateDir, "sess.json")
	repo := t.TempDir()

	t.Setenv("FLEET_SESSION_TARGET", "rex")
	t.Setenv("FLEET_SESSION_STATE_FILE", stateFile)
	t.Setenv("FLEET_SESSION_NAME", "")
	t.Setenv("AGY_SESSION_TARGET", "")
	t.Setenv("AGY_SESSION_STATE_FILE", "")
	t.Setenv("TMUX_PANE", "")

	// 1. Fresh state records real caller PID (os.Getppid()), never 0.
	var out bytes.Buffer
	payload1 := `{"session_id":"root-conv-1","cwd":` + strconv.Quote(repo) + `,"transcript_path":"/tmp/t1.jsonl"}`
	if err := HandleHook("claude", strings.NewReader(payload1), &out); err != nil {
		t.Fatalf("HandleHook fresh: %v", err)
	}
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected {} hook output, got %q", out.String())
	}
	st1, ok := readTrackedStateFile(stateFile)
	if !ok || st1.ID != "root-conv-1" || st1.PID != strconv.Itoa(os.Getppid()) || st1.PID == "0" {
		t.Fatalf("expected tracked state with caller ppid=%d, got %+v ok=%v", os.Getppid(), st1, ok)
	}

	// 2. When state holds another live root PID (here os.Getpid() != os.Getppid()), nested child hook must NOT clobber root state.
	if err := writeTrackedStateFile(stateFile, trackedState{
		ID:        "root-conv-1",
		Directory: repo,
		PID:       strconv.Itoa(os.Getpid()),
		Policy:    string(PolicyAuto),
	}); err != nil {
		t.Fatal(err)
	}
	payload2 := `{"session_id":"nested-child-2","cwd":` + strconv.Quote(repo) + `}`
	if err := HandleHook("claude", strings.NewReader(payload2), &out); err != nil {
		t.Fatalf("HandleHook nested: %v", err)
	}
	st2, ok := readTrackedStateFile(stateFile)
	if !ok || st2.ID != "root-conv-1" {
		t.Fatalf("nested child hook overwrote root session state: %+v", st2)
	}
}

func TestStartOptsModelForwardingOnRex(t *testing.T) {
	se := newSessionEnv(t)
	_ = se.installFakeRex()
	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if _, err := Start(StartOpts{
		Harness: "claude", Name: "model-claude", Directory: repo, UseRex: true,
		Model: "claude-opus-4-6", Stdout: &out, Stderr: &errBuf,
	}); err != nil {
		t.Fatalf("claude Rex Start with model failed: %v", err)
	}
	_ = se.waitRexReady("claude", "model-claude", 0)
	clRec := se.readRecord("claude", "model-claude")
	idxCl := slices.Index(clRec.Args, "--model")
	if idxCl < 0 || idxCl+1 >= len(clRec.Args) || clRec.Args[idxCl+1] != "claude-opus-4-6" {
		t.Fatalf("expected --model claude-opus-4-6 in rex args, got %v", clRec.Args)
	}

	if _, err := Start(StartOpts{
		Harness: "codex", Name: "model-rex", Directory: repo, UseRex: true,
		Model: "gpt-5.4", Prompt: "hello", Stdout: &out, Stderr: &errBuf,
	}); err != nil {
		t.Fatalf("codex Rex Start with model failed: %v", err)
	}
	_ = se.waitRexReady("codex", "model-rex", 0)
	rxRec := se.readRecord("codex", "model-rex")
	idxRx := slices.Index(rxRec.Args, "--model")
	if idxRx < 0 || idxRx+1 >= len(rxRec.Args) || rxRec.Args[idxRx+1] != "gpt-5.4" {
		t.Fatalf("expected --model gpt-5.4 in rex args, got %v", rxRec.Args)
	}

	if _, err := Start(StartOpts{
		Harness: "claude", Name: "bad-model", Directory: repo, UseRex: true,
		Model: "--dangerously-inject", Stdout: &out, Stderr: &errBuf,
	}); err == nil {
		t.Fatal("expected flag-like Model starting with '-' to be rejected")
	}

	_ = KillAll("claude", &out, &errBuf)
	_ = KillAll("codex", &out, &errBuf)
}

func TestRunRexWrapperDeferChecksPIDAndOwnership(t *testing.T) {
	se := newSessionEnv(t)
	rDir := rexStateDir(HarnessClaude)
	if err := os.MkdirAll(rDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Superseded RunRexWrapper (pidFile overwritten by another owner) preserves new owner's files.
	se.writeExec("claude", `#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
rdir = Path(os.environ["FLEET_STATE_DIR"]) / "rex"
(rdir / "own-test.pid").write_text("999999 new-block\n")
(rdir / "own-test.json").write_text(json.dumps({"id": "new-live-session"}))
sys.exit(0)
`)
	t.Setenv("FLEET_STATE_DIR", filepath.Dir(rDir))
	t.Setenv("REX_BLOCK", "old-block")
	var out, errBuf bytes.Buffer
	_ = RunRexWrapper("claude", "own-test", "", PolicyAuto, "", testFleetBin, nil, &out, &errBuf)

	pidRaw, err := os.ReadFile(filepath.Join(rDir, "own-test.pid"))
	if err != nil || strings.TrimSpace(string(pidRaw)) != "999999 new-block" {
		t.Fatalf("superseded RunRexWrapper removed or clobbered new owner pidFile: %q err=%v", string(pidRaw), err)
	}
	var kept trackedState
	stateRaw, err := os.ReadFile(filepath.Join(rDir, "own-test.json"))
	if err != nil || json.Unmarshal(stateRaw, &kept) != nil || kept.ID != "new-live-session" {
		t.Fatalf("superseded RunRexWrapper removed new owner stateFile: %q err=%v", string(stateRaw), err)
	}

	// 2. When this RunRexWrapper still owns pidFile, defer removes its state files cleanly.
	se.writeExec("claude", "#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(filepath.Join(rDir, "clean-test.json"), []byte(`{"id":"mine"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = RunRexWrapper("claude", "clean-test", "", PolicyAuto, "", testFleetBin, nil, &out, &errBuf)
	if _, err := os.Stat(filepath.Join(rDir, "clean-test.pid")); !os.IsNotExist(err) {
		t.Fatalf("expected owning RunRexWrapper to remove its pidFile, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(rDir, "clean-test.json")); !os.IsNotExist(err) {
		t.Fatalf("expected owning RunRexWrapper to remove its stateFile, stat err=%v", err)
	}
}
