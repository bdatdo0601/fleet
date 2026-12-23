package session

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var testFleetBin string

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "fleet-session-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkdtemp: %v\n", err)
		os.Exit(1)
	}
	bin := filepath.Join(tmp, "fleet")
	buildCmd := exec.Command("go", "build", "-o", bin, "../../cmd/fleet")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "go build ../../cmd/fleet failed: %v\n%s\n", err, string(out))
		_ = os.RemoveAll(tmp)
		os.Exit(1)
	}
	testFleetBin = bin
	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

type sessionEnv struct {
	t        *testing.T
	base     string
	binDir   string
	socket   string
	realTmux string
}

func newSessionEnv(t *testing.T) *sessionEnv {
	t.Helper()
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(base, "bin")
	_ = os.MkdirAll(binDir, 0o755)

	socket := fmt.Sprintf("fleet-sess-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() {
		_ = exec.Command(realTmux, "-L", socket, "kill-server").Run()
	})

	// Strip any host PATH directory containing real `rex` so tmux tests never touch host Rex.
	var filteredPath []string
	for p := range strings.SplitSeq(os.Getenv("PATH"), string(os.PathListSeparator)) {
		if p == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(p, "rex")); err == nil {
			continue
		}
		filteredPath = append(filteredPath, p)
	}
	t.Setenv("HOME", base)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("FLEET_AGY_APP_DATA_DIR", filepath.Join(base, ".gemini", "antigravity"))
	t.Setenv("FLEET_SESSION_NO_OPEN", "1")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+strings.Join(filteredPath, string(os.PathListSeparator)))
	t.Setenv("FLEET_SESSION_SELF_BIN", testFleetBin)
	t.Setenv("FLEET_SESSION_REX_IDLE_GRACE_MS", "80")
	t.Setenv("AGY_SESSION_RESUME_GRACE_TENTHS", "3")
	t.Setenv("AGY_HOOKS_FILE", filepath.Join(base, ".gemini", "config", "hooks.json"))
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("REX_SESSION", "")
	t.Setenv("REX_BLOCK", "")
	t.Setenv("FLEET_SESSION_TARGET", "")
	t.Setenv("FLEET_SESSION_NAME", "")
	t.Setenv("FLEET_SESSION_POLICY", "")
	t.Setenv("FLEET_SESSION_STATE_FILE", "")
	t.Setenv("FLEET_SESSION_WORKTREE", "")
	t.Setenv("AGY_SESSION_TARGET", "")
	t.Setenv("AGY_SESSION_NAME", "")
	t.Setenv("AGY_SESSION_STATE_FILE", "")

	se := &sessionEnv{
		t:        t,
		base:     base,
		binDir:   binDir,
		socket:   socket,
		realTmux: realTmux,
	}
	se.writeExec("tmux", fmt.Sprintf(`#!/bin/bash
case "$1" in
  attach-session|switch-client)
    printf '%%s\n' "$@" > %s
    exit 0 ;;
esac
exec %s -L %s -f /dev/null "$@"
`, shellQuote(filepath.Join(base, "attach")), shellQuote(realTmux), shellQuote(socket)))

	se.installFakeClaude()
	se.installFakeAgy()
	se.installFakeCodex()
	se.installFakeBrew()
	return se
}

func (se *sessionEnv) writeExec(name, body string) string {
	p := filepath.Join(se.binDir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		se.t.Fatal(err)
	}
	return p
}

func (se *sessionEnv) installFakeClaude() {
	se.writeExec("claude", fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, subprocess, sys, uuid
from pathlib import Path
args = sys.argv[1:]
base = Path(%q)
name = args[args.index("--remote-control") + 1]
session_id = args[args.index("--resume") + 1] if "--resume" in args else str(uuid.uuid4())
transcript = base / (session_id + ".jsonl")
if "--resume" in args and (not transcript.exists() or os.environ.get("FAKE_RESUME_FAIL")):
    sys.exit(1)
transcript.touch()
settings = json.loads(args[args.index("--settings") + 1])
hook = settings["hooks"]["SessionStart"][0]["hooks"][0]["command"]
subprocess.run(hook, shell=True, check=True, input=json.dumps({
    "session_id": session_id, "cwd": os.getcwd(), "transcript_path": str(transcript)
}), text=True)
record = {"cwd": os.getcwd(), "args": args, "tty": os.isatty(0), "id": session_id, "pid": os.getpid()}
(base / f"claude-{name}.json").write_text(json.dumps(record))
def stop(*_):
    sys.exit(0)
signal.signal(signal.SIGTERM, stop)
if os.environ.get("FLEET_SESSION_TARGET", "tmux") == "tmux" and not os.environ.get("REX_SESSION"):
    subprocess.run(["tmux", "wait-for", "-S", "ready-claude-" + name], check=True)
else:
    (base / ("rex-ready-claude-" + name)).write_text(str(os.getpid()))
while True:
    signal.pause()
`, se.base))
}

func (se *sessionEnv) installFakeAgy() {
	se.writeExec("agy", fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, subprocess, sys, uuid
from pathlib import Path
args = sys.argv[1:]
base = Path(%q)
if args == ["update"]:
    (base / "agy-update.json").write_text(json.dumps({"args": args}))
    sys.exit(0)
is_resume = "--conversation" in args
session_id = args[args.index("--conversation") + 1] if is_resume else str(uuid.uuid4())
transcript = base / (session_id + ".jsonl")
if is_resume and (not transcript.exists() or os.environ.get("FAKE_RESUME_FAIL")):
    sys.exit(1)
hooks_path = Path(os.environ.get("AGY_HOOKS_FILE", str(Path.home() / ".gemini/config/hooks.json")))
hooks_data = json.loads(hooks_path.read_text()) if hooks_path.exists() else {}
entry = hooks_data.get("agy-session", {})
if not is_resume and not os.environ.get("FAKE_SKIP_SESSION_START"):
    transcript.touch()
    for handler in entry.get("SessionStart", []):
        res = subprocess.run(handler["command"], shell=True, check=True, text=True, capture_output=True, input=json.dumps({
            "conversationId": session_id, "workspacePaths": [os.getcwd()], "cwd": os.getcwd(), "transcriptPath": str(transcript)
        }))
        json.loads(res.stdout)
name = os.environ.get("FLEET_SESSION_NAME") or os.environ.get("AGY_SESSION_NAME") or "unnamed"
record = {"cwd": os.getcwd(), "args": args, "tty": os.isatty(0), "id": session_id, "pid": os.getpid()}
(base / f"agy-{name}.json").write_text(json.dumps(record))
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
if os.environ.get("FLEET_SESSION_TARGET") == "tmux":
    subprocess.run(["tmux", "wait-for", "-S", "ready-agy-" + name], check=True)
else:
    (base / ("rex-ready-agy-" + name)).write_text(str(os.getpid()))
while True:
    signal.pause()
`, se.base))
}

func (se *sessionEnv) installFakeCodex() {
	se.writeExec("codex", fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, subprocess, sys, uuid
from pathlib import Path
args = sys.argv[1:]
base = Path(%q)
if args == ["--help"]:
    print("Usage: codex [OPTIONS]\n  --dangerously-bypass-hook-trust")
    sys.exit(0)
if args[:2] == ["remote-control", "start"]:
    (base / "codex-rc.json").write_text(json.dumps({"args": args}))
    sys.exit(0)
if args == ["update"]:
    (base / "codex-update.json").write_text(json.dumps({"args": args}))
    sys.exit(0)
is_resume = len(args) > 0 and args[0] == "resume"
session_id = str(uuid.uuid4())
if is_resume:
    for a in args[1:]:
        if not a.startswith("-"):
            session_id = a
            break
transcript = base / (session_id + ".jsonl")
name = os.environ.get("FLEET_SESSION_NAME") or "unnamed"
if not os.environ.get("FAKE_SKIP_SESSION_START"):
    transcript.touch()
    subprocess.run([%q, "session", "codex", "__hook"], check=True, text=True, input=json.dumps({
        "session_id": session_id, "cwd": os.getcwd(), "transcript_path": str(transcript)
    }))
record = {"cwd": os.getcwd(), "args": args, "tty": os.isatty(0), "id": session_id, "pid": os.getpid()}
(base / f"codex-{name}.json").write_text(json.dumps(record))
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
if os.environ.get("FLEET_SESSION_TARGET") == "tmux":
    subprocess.run(["tmux", "wait-for", "-S", "ready-codex-" + name], check=True)
else:
    (base / ("rex-ready-codex-" + name)).write_text(str(os.getpid()))
while True:
    signal.pause()
`, se.base, testFleetBin))
}

func (se *sessionEnv) installFakeBrew() {
	se.writeExec("brew", fmt.Sprintf(`#!/usr/bin/env python3
import json, sys
from pathlib import Path
args = sys.argv[1:]
if args == ["--prefix"]:
    print(%q)
    sys.exit(0)
if args[:2] == ["list", "--cask"]:
    sys.exit(0)
Path(%q).write_text(json.dumps({"args": args}))
sys.exit(0)
`, se.base, filepath.Join(se.base, "brew.json")))
}

func (se *sessionEnv) installFakeRex() string {
	rexDir := filepath.Join(se.base, "rex-daemon")
	_ = os.MkdirAll(rexDir, 0o755)
	_ = os.WriteFile(filepath.Join(rexDir, "sessions.json"), []byte("[]"), 0o644)
	_ = os.WriteFile(filepath.Join(rexDir, "clients.json"), []byte(`[{"client_id":"app-1","info":{"kind":"app"}}]`), 0o644)
	_ = os.WriteFile(filepath.Join(rexDir, "actions.json"), []byte("[]"), 0o644)

	se.t.Cleanup(func() {
		pidSet := map[int]struct{}{}
		if raw, err := os.ReadFile(filepath.Join(rexDir, "sessions.json")); err == nil {
			var list []struct {
				PID int `json:"pid"`
			}
			if json.Unmarshal(raw, &list) == nil {
				for _, s := range list {
					if s.PID > 0 {
						pidSet[s.PID] = struct{}{}
					}
				}
			}
		}
		if raw, err := os.ReadFile(filepath.Join(rexDir, "pids.log")); err == nil {
			for ln := range strings.SplitSeq(string(raw), "\n") {
				if pid, err := strconv.Atoi(strings.TrimSpace(ln)); err == nil && pid > 0 {
					pidSet[pid] = struct{}{}
				}
			}
		}
		if len(pidSet) == 0 {
			return
		}
		pids := make([]int, 0, len(pidSet))
		for pid := range pidSet {
			pids = append(pids, pid)
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			alive := false
			for _, pid := range pids {
				if syscall.Kill(pid, 0) == nil {
					alive = true
					break
				}
			}
			if !alive {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		for _, pid := range pids {
			if syscall.Kill(pid, 0) == nil {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	se.writeExec("rex", fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, subprocess, sys, time, uuid
from pathlib import Path
rex_dir = Path(%q)
sessions_file = rex_dir / "sessions.json"
pids_file = rex_dir / "pids.log"
clients_file = rex_dir / "clients.json"
actions_file = rex_dir / "actions.json"
args = sys.argv[1:]
while args:
    if args[0].startswith("--autostart="):
        args = args[1:]
    elif args[0] == "--autostart" and len(args) > 1:
        args = args[2:]
    else:
        break
if args == ["ls", "--json"]:
    alive = []
    for s in json.loads(sessions_file.read_text()):
        try:
            os.kill(s["pid"], 0)
            alive.append(s)
        except OSError:
            pass
    sessions_file.write_text(json.dumps(alive))
    print(json.dumps({"sessions": [{"label": s["label"], "session_id": s["session_id"]} for s in alive]}))
    sys.exit(0)
if args == ["client", "ls", "--json"]:
    print(json.dumps({"clients": json.loads(clients_file.read_text())}))
    sys.exit(0)
if args and args[0] == "-C":
    acts = json.loads(actions_file.read_text())
    acts.append({"client": args[1], "args": args[2:]})
    actions_file.write_text(json.dumps(acts))
    print("ok")
    sys.exit(0)
if args and args[0] == "new":
    label = args[1]
    cwd = args[args.index("-c") + 1]
    cmd = args[args.index("--") + 1:]
    sid = "rex-" + uuid.uuid4().hex[:8]
    bid = "blk-" + uuid.uuid4().hex[:8]
    env = dict(os.environ, REX_SESSION=sid, REX_BLOCK=bid)
    log = open(rex_dir / (sid + ".log"), "a")
    proc = subprocess.Popen(cmd, cwd=cwd, env=env, start_new_session=True, stdin=subprocess.DEVNULL, stdout=log, stderr=log)
    with open(pids_file, "a") as pf:
        pf.write(f"{proc.pid}\n")
    sessions = json.loads(sessions_file.read_text())
    sessions.append({"label": label, "session_id": sid, "block_id": bid, "pid": proc.pid, "cwd": cwd})
    sessions_file.write_text(json.dumps(sessions))
    print(json.dumps({"session_id": sid, "initial_windows": [{"block_ids": [bid]}]}))
    sys.exit(0)
if args and args[0] == "split":
    acts = json.loads(actions_file.read_text())
    acts.append({"split": args})
    actions_file.write_text(json.dumps(acts))
    sys.exit(0)
if args and args[0] == "capture":
    sid = args[args.index("-s") + 1] if "-s" in args else ""
    if sid:
        p = rex_dir / (sid + ".log")
        if p.exists():
            sys.stdout.write(p.read_text())
    sys.exit(0)
if args and args[0] == "kill":
    sid = args[1]
    kept = []
    for s in json.loads(sessions_file.read_text()):
        if s["session_id"] == sid:
            pid = s["pid"]
            try:
                os.killpg(pid, signal.SIGTERM)
            except OSError:
                pass
            deadline = time.monotonic() + 0.5
            while time.monotonic() < deadline:
                try:
                    os.kill(pid, 0)
                    time.sleep(0.02)
                except OSError:
                    break
            else:
                try:
                    os.killpg(pid, signal.SIGKILL)
                except OSError:
                    pass
        else:
            kept.append(s)
    sessions_file.write_text(json.dumps(kept))
    sys.exit(0)
sys.exit(1)
`, rexDir))
	return rexDir
}

func (se *sessionEnv) waitTmuxReady(harness, name string) {
	se.t.Helper()
	cmd := exec.Command(filepath.Join(se.binDir, "tmux"), "wait-for", fmt.Sprintf("ready-%s-%s", harness, name))
	if out, err := cmd.CombinedOutput(); err != nil {
		se.t.Fatalf("waitTmuxReady(%s, %s): %v (%s)", harness, name, err, string(out))
	}
}

func (se *sessionEnv) waitRexReady(harness, name string, prevPID int) int {
	se.t.Helper()
	marker := filepath.Join(se.base, fmt.Sprintf("rex-ready-%s-%s", harness, name))
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(marker); err == nil {
			var pid int
			_, _ = fmt.Sscanf(strings.TrimSpace(string(raw)), "%d", &pid)
			if pid > 0 && pid != prevPID {
				return pid
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	se.t.Fatalf("timed out waiting for Rex %s/%s ready", harness, name)
	return 0
}

type fakeRecord struct {
	CWD  string   `json:"cwd"`
	Args []string `json:"args"`
	TTY  bool     `json:"tty"`
	ID   string   `json:"id"`
	PID  int      `json:"pid"`
}

func (se *sessionEnv) readRecord(harness, name string) fakeRecord {
	se.t.Helper()
	raw, err := os.ReadFile(filepath.Join(se.base, fmt.Sprintf("%s-%s.json", harness, name)))
	if err != nil {
		se.t.Fatal(err)
	}
	var rec fakeRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		se.t.Fatal(err)
	}
	return rec
}

func TestClaudeAndAgyAndCodexTmuxLifecycleAndUpgrade(t *testing.T) {
	se := newSessionEnv(t)
	specialDir := filepath.Join(se.base, "space ' quote; $(touch INJECTED)")
	if err := os.MkdirAll(specialDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Claude start + list + duplicate rejection + upgrade + kill + kill-all
	var out, errBuf bytes.Buffer
	if _, err := Start(StartOpts{Harness: "claude", Name: "alpha", Directory: specialDir, Stdout: &out, Stderr: &errBuf}); err != nil {
		t.Fatal(err)
	}
	se.waitTmuxReady("claude", "alpha")
	rec := se.readRecord("claude", "alpha")
	if rec.CWD != specialDir || !rec.TTY {
		t.Fatalf("unexpected claude record: %+v", rec)
	}
	if !slices.Contains(rec.Args, "--permission-mode") || !slices.Contains(rec.Args, "auto") || slices.Contains(rec.Args, "--dangerously-skip-permissions") || !slices.Contains(rec.Args, "--remote-control") {
		t.Fatalf("unexpected claude args: %v", rec.Args)
	}
	if _, err := Start(StartOpts{Harness: "claude", Name: "alpha", Directory: specialDir, Stdout: &out, Stderr: &errBuf}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected duplicate rejection, got %v", err)
	}

	out.Reset()
	if err := List("claude", &out); err != nil || strings.TrimSpace(out.String()) != "alpha" {
		t.Fatalf("list claude failed: out=%q err=%v", out.String(), err)
	}

	out.Reset()
	if err := Upgrade("claude", "", &out, &errBuf); err != nil {
		t.Fatalf("claude upgrade failed: %v (%s)", err, errBuf.String())
	}
	se.waitTmuxReady("claude", "alpha")
	after := se.readRecord("claude", "alpha")
	if after.ID != rec.ID || after.PID == rec.PID {
		t.Fatalf("claude upgrade did not preserve ID with new PID: before=%+v after=%+v", rec, after)
	}

	// Agy start (explicit --tmux) + Codex start
	if _, err := Start(StartOpts{Harness: "agy", Name: "beta", Directory: specialDir, UseTmux: true, Stdout: &out, Stderr: &errBuf}); err != nil {
		t.Fatal(err)
	}
	se.waitTmuxReady("agy", "beta")
	agyRec := se.readRecord("agy", "beta")
	if !slices.Equal(agyRec.Args, []string{"--mode", "accept-edits", "--sandbox", "--settings", agyAutoSettingsJSON, "--remote-control"}) {
		t.Fatalf("unexpected agy args: %v", agyRec.Args)
	}

	if _, err := Start(StartOpts{Harness: "codex", Name: "gamma", Directory: specialDir, Stdout: &out, Stderr: &errBuf}); err != nil {
		t.Fatal(err)
	}
	se.waitTmuxReady("codex", "gamma")
	cdxRec := se.readRecord("codex", "gamma")
	if !slices.Equal(cdxRec.Args, []string{"--dangerously-bypass-hook-trust", "--approve-for-me"}) {
		t.Fatalf("unexpected codex args: %v", cdxRec.Args)
	}
	if _, err := os.Stat(filepath.Join(se.base, "codex-rc.json")); err != nil {
		t.Fatalf("expected codex remote-control start invocation: %v", err)
	}
	if err := Upgrade("codex", "", &out, &errBuf); err != nil {
		t.Fatalf("codex upgrade failed: %v", err)
	}
	se.waitTmuxReady("codex", "gamma")
	cdxAfter := se.readRecord("codex", "gamma")
	if cdxAfter.ID != cdxRec.ID || len(cdxAfter.Args) == 0 || cdxAfter.Args[0] != "resume" || !slices.Contains(cdxAfter.Args, "--dangerously-bypass-hook-trust") || !slices.Contains(cdxAfter.Args, cdxRec.ID) {
		t.Fatalf("codex upgrade did not resume exact ID with bypass hook trust: %+v", cdxAfter)
	}

	// Kill all claude sessions leaves agy & codex untouched
	out.Reset()
	if err := KillAll("claude", &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if exists, _ := SessionExists("claude", "alpha"); exists {
		t.Fatal("expected claude alpha killed")
	}
	if exists, _ := SessionExists("agy", "beta"); !exists {
		t.Fatal("expected agy beta still alive")
	}
	if exists, _ := SessionExists("codex", "gamma"); !exists {
		t.Fatal("expected codex gamma still alive")
	}
	if _, err := os.Stat("INJECTED"); err == nil {
		t.Fatal("shell injection created INJECTED file")
	}
}

func assertRexTerminalSplit(t *testing.T, rexDir, wantDir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(rexDir, "actions.json"))
	if err != nil {
		t.Fatalf("read actions.json: %v", err)
	}
	var actions []struct {
		Split []string `json:"split"`
	}
	if err := json.Unmarshal(raw, &actions); err != nil {
		t.Fatalf("unmarshal actions.json: %v", err)
	}
	for _, a := range actions {
		if len(a.Split) == 0 {
			continue
		}
		if slices.Contains(a.Split, "lazygit") || slices.Contains(a.Split, "--") {
			t.Fatalf("unexpected lazygit command in Rex split: %v", a.Split)
		}
		if !slices.Contains(a.Split, "--split=right") {
			t.Fatalf("expected --split=right in Rex split: %v", a.Split)
		}
		labelIdx := slices.Index(a.Split, "--label")
		if labelIdx < 0 || labelIdx+1 >= len(a.Split) || a.Split[labelIdx+1] != "terminal" {
			t.Fatalf("expected --label terminal in Rex split: %v", a.Split)
		}
		cwdIdx := slices.Index(a.Split, "-c")
		if cwdIdx < 0 || cwdIdx+1 >= len(a.Split) || a.Split[cwdIdx+1] != wantDir {
			t.Fatalf("expected -c %q in Rex split: %v", wantDir, a.Split)
		}
		return
	}
	t.Fatalf("expected rex split action in actions.json: %s", string(raw))
}

func TestStartTaskSafePoliciesAndMultilinePromptsAcrossTmuxAndRex(t *testing.T) {
	se := newSessionEnv(t)
	rexDir := se.installFakeRex()

	repo := filepath.Join(se.base, "repo")
	_ = os.MkdirAll(repo, 0o755)
	_ = exec.Command("git", "init", "-q", repo).Run()

	prompt := "Line 1 with 'quotes' and \"double\"\nLine 2 $(touch INJECTED) && `backtick`\nLine 3: fix tests"
	var out, errBuf bytes.Buffer

	// 1. Claude start-task in tmux -> manual approvals, NO --dangerously-skip-permissions, upgrade preserves safe policy
	backend, err := Start(StartOpts{
		Harness: "claude", Name: "slack-c1-1", Directory: repo, UseTmux: true,
		Policy: PolicySafe, Prompt: prompt, Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "tmux" {
		t.Fatalf("claude start-task failed: backend=%s err=%v", backend, err)
	}
	se.waitTmuxReady("claude", "slack-c1-1")
	cRec := se.readRecord("claude", "slack-c1-1")
	if slices.Contains(cRec.Args, "--dangerously-skip-permissions") {
		t.Fatalf("claude start-task must NOT use --dangerously-skip-permissions: %v", cRec.Args)
	}
	if !slices.Contains(cRec.Args, "--permission-mode") || !slices.Contains(cRec.Args, "manual") {
		t.Fatalf("claude start-task must use --permission-mode manual: %v", cRec.Args)
	}
	if cRec.Args[len(cRec.Args)-1] != prompt {
		t.Fatalf("claude multiline prompt mismatch:\ngot:  %q\nwant: %q", cRec.Args[len(cRec.Args)-1], prompt)
	}

	if err := Upgrade("claude", "", &out, &errBuf); err != nil {
		t.Fatalf("claude safe upgrade failed: %v", err)
	}
	se.waitTmuxReady("claude", "slack-c1-1")
	cAfter := se.readRecord("claude", "slack-c1-1")
	if slices.Contains(cAfter.Args, "--dangerously-skip-permissions") || !slices.Contains(cAfter.Args, "manual") {
		t.Fatalf("claude upgrade escalated policy from safe: %v", cAfter.Args)
	}

	// 2. Agy start-task in Rex (--rex) -> --sandbox --mode plan --prompt-interactive <prompt>, terminal split
	backend, err = Start(StartOpts{
		Harness: "agy", Name: "slack-c1-2", Directory: repo, UseRex: true,
		Policy: PolicySafe, Prompt: prompt, Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "rex" {
		t.Fatalf("agy start-task Rex failed: backend=%s err=%v", backend, err)
	}
	firstAgyPID := se.waitRexReady("agy", "slack-c1-2", 0)
	aRec := se.readRecord("agy", "slack-c1-2")
	if slices.Contains(aRec.Args, "--dangerously-skip-permissions") {
		t.Fatalf("agy start-task must NOT use --dangerously-skip-permissions: %v", aRec.Args)
	}
	if !slices.Equal(aRec.Args, []string{"--sandbox", "--mode", "plan", "--remote-control", "--prompt-interactive=" + prompt}) {
		t.Fatalf("unexpected agy safe args: %v", aRec.Args)
	}
	assertRexTerminalSplit(t, rexDir, repo)

	if err := Upgrade("agy", "", &out, &errBuf); err != nil {
		t.Fatalf("agy safe Rex upgrade failed: %v", err)
	}
	_ = se.waitRexReady("agy", "slack-c1-2", firstAgyPID)
	aAfter := se.readRecord("agy", "slack-c1-2")
	if slices.Contains(aAfter.Args, "--dangerously-skip-permissions") || !slices.Contains(aAfter.Args, "--sandbox") || !slices.Contains(aAfter.Args, "plan") {
		t.Fatalf("agy Rex upgrade escalated policy from safe: %v", aAfter.Args)
	}

	// 3. Codex start-task in tmux -> -s workspace-write -a on-request
	if _, err := Start(StartOpts{
		Harness: "codex", Name: "slack-c1-3", Directory: repo, UseTmux: true,
		Policy: PolicySafe, Prompt: prompt, Stdout: &out, Stderr: &errBuf,
	}); err != nil {
		t.Fatal(err)
	}
	se.waitTmuxReady("codex", "slack-c1-3")
	cdxRec := se.readRecord("codex", "slack-c1-3")
	if slices.Contains(cdxRec.Args, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("codex start-task must NOT bypass approvals: %v", cdxRec.Args)
	}
	if !slices.Equal(cdxRec.Args, []string{"--dangerously-bypass-hook-trust", "-s", "workspace-write", "-a", "on-request", "--", prompt}) {
		t.Fatalf("unexpected codex safe args: %v", cdxRec.Args)
	}

	if _, err := os.Stat("INJECTED"); err == nil {
		t.Fatal("shell injection created INJECTED file")
	}
}

func TestSessionSetupCheckAndHookPreservation(t *testing.T) {
	se := newSessionEnv(t)
	hooksFile := filepath.Join(se.base, ".gemini", "config", "hooks.json")
	_ = os.MkdirAll(filepath.Dir(hooksFile), 0o755)
	_ = os.WriteFile(hooksFile, []byte(`{"fleet":{"SessionStart":[{"type":"command","command":"fleet-hook"}]}}`), 0o644)

	var out, errBuf bytes.Buffer
	if err := Setup(SetupOpts{CheckOnly: true, Stdout: &out, Stderr: &errBuf}); err != nil {
		t.Fatalf("setup --check failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "tmux") || !strings.Contains(out.String(), "claude") {
		t.Fatalf("unexpected setup check output:\n%s", out.String())
	}
	if strings.Contains(out.String(), "lazygit") {
		t.Fatalf("unexpected lazygit in setup check output:\n%s", out.String())
	}

	out.Reset()
	if err := Setup(SetupOpts{Yes: true, Stdout: &out, Stderr: &errBuf}); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	raw, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["fleet"] == nil || parsed["agy-session"] == nil {
		t.Fatalf("expected fleet and agy-session hooks preserved: %s", string(raw))
	}
}

func TestStartResolvesRelativeDotDirectoryForRex(t *testing.T) {
	se := newSessionEnv(t)
	rexDir := se.installFakeRex()
	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	gotDir, err := resolveDirectory(".")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(gotDir) || gotDir != repo {
		t.Fatalf("resolveDirectory(.) = %q, want canonical %q", gotDir, repo)
	}

	var out, errBuf bytes.Buffer
	backend, err := Start(StartOpts{
		Harness: "claude", Name: "ethan", Directory: ".",
		Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "rex" {
		t.Fatalf("Start in '.' failed: backend=%s err=%v stderr=%s", backend, err, errBuf.String())
	}
	if !strings.Contains(out.String(), "Started Rex session ethan in "+repo) {
		t.Fatalf("expected absolute repo dir in output, got: %q", out.String())
	}

	_ = se.waitRexReady("claude", "ethan", 0)
	rec := se.readRecord("claude", "ethan")
	if !filepath.IsAbs(rec.CWD) || rec.CWD != repo {
		t.Fatalf("launched claude CWD = %q, want %q", rec.CWD, repo)
	}

	sessRaw, err := os.ReadFile(filepath.Join(rexDir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sessions []struct {
		Label string `json:"label"`
		CWD   string `json:"cwd"`
	}
	if err := json.Unmarshal(sessRaw, &sessions); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Label != "claude-ethan" || sessions[0].CWD != repo {
		t.Fatalf("expected rex -c to receive absolute %q, got %+v", repo, sessions)
	}
	assertRexTerminalSplit(t, rexDir, repo)
}

func TestAgyDefaultAppBackendLifecycle(t *testing.T) {
	se := newSessionEnv(t)
	_ = se.installFakeRex() // Ensure agy defaults to app even when rex is installed.

	repo := filepath.Join(se.base, "repo-with-project")
	unmapped := filepath.Join(se.base, "repo-unmapped")
	for _, d := range []string{repo, unmapped} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	appDir := filepath.Join(se.base, ".gemini", "antigravity")
	daemonDir := filepath.Join(appDir, "daemon")
	if err := os.MkdirAll(daemonDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed conversation_summaries.db mapping repo -> proj-test-123.
	dbPath := filepath.Join(appDir, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			last_modified_time TEXT NOT NULL,
			workspace_uris TEXT NOT NULL,
			project_id TEXT NOT NULL
		);
		INSERT INTO conversation_summaries (conversation_id, last_modified_time, workspace_uris, project_id)
		VALUES ('conv-old', '2026-11-25T10:00:00Z', ?, 'proj-test-123');
	`, fmt.Sprintf(`[%q]`, "file://"+repo)); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	var out, errBuf bytes.Buffer
	// 8. Before any live hub exists, Start fails with clear error mentioning --rex / --tmux.
	if _, err := Start(StartOpts{Harness: "agy", Name: "nohub", Directory: repo, Stdout: &out, Stderr: &errBuf}); err == nil || !strings.Contains(err.Error(), "--rex / --tmux") {
		t.Fatalf("expected missing hub error mentioning --rex / --tmux, got %v", err)
	}
	// 9. --rex and --tmux together are rejected.
	if _, err := Start(StartOpts{Harness: "agy", Name: "badflags", Directory: repo, UseRex: true, UseTmux: true, Stdout: &out, Stderr: &errBuf}); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("expected --rex/--tmux conflict error, got %v", err)
	}

	// Start mock Antigravity hub.
	const testCSRF = "csrf-secret-123"
	var (
		mu             sync.Mutex
		createRequests []map[string]any
		archivedCalls  []map[string]any
		convs          = map[string]agyConversation{}
		nextSeq        = 0
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-antigravity-csrf-token") != testCSRF || r.Header.Get("Connect-Protocol-Version") != "1" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"permission_denied","message":"bad headers"}`))
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()

		switch r.URL.Path {
		case "/product.v1.ConversationService/CreateConversation":
			createRequests = append(createRequests, body)
			nextSeq++
			id := fmt.Sprintf("11111111-1111-4111-8111-%012d", nextSeq)
			var c agyConversation
			c.ID = id
			if pid, ok := body["projectId"].(string); ok {
				c.Metadata.ProjectID = pid
			}
			if title, ok := body["title"].(string); ok {
				c.Annotations.Title = title
			}
			convs[id] = c
			_ = json.NewEncoder(w).Encode(map[string]any{"conversation": c})
		case "/product.v1.ConversationService/GetConversation":
			id, _ := body["conversationId"].(string)
			c, ok := convs[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": "not_found", "message": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(c)
		case "/product.v1.ConversationService/UpdateConversation":
			id, _ := body["conversationId"].(string)
			c, ok := convs[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": "not_found", "message": "not found"})
				return
			}
			if ann, ok := body["annotations"].(map[string]any); ok {
				if arch, ok := ann["archived"].(bool); ok {
					c.Annotations.Archived = arch
				}
			}
			convs[id] = c
			archivedCalls = append(archivedCalls, body)
			_ = json.NewEncoder(w).Encode(c)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	hubBytes, _ := json.Marshal(agyHubInfo{
		PID:       os.Getpid(),
		HTTPPort:  port,
		HTTPSPort: port,
		LSVersion: "2.35.2",
		CSRFToken: testCSRF,
	})
	if err := os.WriteFile(filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", port)), hubBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	origOpen := openAgyAppFn
	openCount := 0
	openAgyAppFn = func() error {
		openCount++
		return nil
	}
	t.Cleanup(func() { openAgyAppFn = origOpen })

	// 1a. Start with mapped project (empty prompt).
	out.Reset()
	errBuf.Reset()
	backend, err := Start(StartOpts{Harness: "agy", Name: "app-idle", Directory: repo, Model: "pro", Stdout: &out, Stderr: &errBuf})
	if err != nil || backend != "app" {
		t.Fatalf("agy Start default failed: backend=%s err=%v stderr=%s", backend, err, errBuf.String())
	}

	// 1b. Start-task with mapped project + multiline prompt.
	out.Reset()
	errBuf.Reset()
	multiline := "Line 1\nLine 2: fix tests"
	backend, err = Start(StartOpts{Harness: "agy", Name: "app-task", Directory: repo, Prompt: multiline, Stdout: &out, Stderr: &errBuf})
	if err != nil || backend != "app" {
		t.Fatalf("agy start-task default failed: backend=%s err=%v stderr=%s", backend, err, errBuf.String())
	}

	// 2. Start-task in unmapped directory -> omits projectId, prepends working dir, warns on stderr.
	out.Reset()
	errBuf.Reset()
	backend, err = Start(StartOpts{Harness: "agy", Name: "app-unmapped", Directory: unmapped, Prompt: "Investigate", Stdout: &out, Stderr: &errBuf})
	if err != nil || backend != "app" {
		t.Fatalf("agy unmapped Start failed: backend=%s err=%v", backend, err)
	}
	if !strings.Contains(errBuf.String(), "no existing Antigravity project found") {
		t.Fatalf("expected stderr warning for unmapped dir, got %q", errBuf.String())
	}

	mu.Lock()
	if len(createRequests) != 3 {
		mu.Unlock()
		t.Fatalf("expected 3 CreateConversation requests, got %d", len(createRequests))
	}
	r0, r1, r2 := createRequests[0], createRequests[1], createRequests[2]
	mu.Unlock()

	if r0["projectId"] != "proj-test-123" || r0["title"] != "app-idle" || r0["model"] != "pro" || r0["prompt"] != nil {
		t.Fatalf("unexpected r0 payload: %+v", r0)
	}
	if tags, ok := r0["tags"].([]any); !ok || len(tags) != 2 || tags[0] != "fleet" || tags[1] != "fleet-session:app-idle" {
		t.Fatalf("unexpected r0 tags: %+v", r0["tags"])
	}
	if p1, ok := r1["prompt"].([]any); !ok || len(p1) != 1 || p1[0].(map[string]any)["text"] != multiline {
		t.Fatalf("unexpected r1 prompt: %+v", r1["prompt"])
	}
	if _, hasProj := r2["projectId"]; hasProj {
		t.Fatalf("expected unmapped request to omit projectId, got %+v", r2)
	}
	if p2, ok := r2["prompt"].([]any); !ok || !strings.HasPrefix(p2[0].(map[string]any)["text"].(string), "Working directory: "+unmapped+"\n\nInvestigate") {
		t.Fatalf("expected working directory prepended in r2 prompt, got %+v", r2["prompt"])
	}

	// 3. Duplicate rejection.
	if _, err := Start(StartOpts{Harness: "agy", Name: "app-task", Directory: repo, Stdout: &out, Stderr: &errBuf}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected duplicate rejection, got %v", err)
	}

	// 4. SessionExists -> true, "app".
	if exists, gotBackend := SessionExists("agy", "app-task"); !exists || gotBackend != "app" {
		t.Fatalf("SessionExists = (%v, %q), want (true, %q)", exists, gotBackend, "app")
	}

	// 5. List prints "<name> (app)".
	out.Reset()
	if err := List("agy", &out); err != nil {
		t.Fatalf("List agy failed: %v", err)
	}
	if !strings.Contains(out.String(), "app-task (app)") || !strings.Contains(out.String(), "app-idle (app)") {
		t.Fatalf("expected app sessions in List output, got:\n%s", out.String())
	}

	// 6. Attach invokes openAgyAppFn.
	errBuf.Reset()
	if err := Attach("agy", "app-task", &errBuf); err != nil {
		t.Fatalf("Attach agy app failed: %v", err)
	}
	if openCount != 1 {
		t.Fatalf("expected openAgyAppFn called once, got %d", openCount)
	}

	// 7. Kill archives conversation and removes local state.
	out.Reset()
	if err := Kill("agy", "app-task", &out); err != nil {
		t.Fatalf("Kill agy app failed: %v", err)
	}
	if exists, _ := SessionExists("agy", "app-task"); exists {
		t.Fatal("expected app-task to be inactive after Kill")
	}
	mu.Lock()
	if len(archivedCalls) != 1 || archivedCalls[0]["annotations"].(map[string]any)["archived"] != true {
		mu.Unlock()
		t.Fatalf("expected UpdateConversation archived=true, got %+v", archivedCalls)
	}
	mu.Unlock()
}

func TestDiscoverAgyHubEnv(t *testing.T) {
	appDir := filepath.Join(t.TempDir(), ".gemini", "antigravity")
	t.Setenv("FLEET_AGY_APP_DATA_DIR", appDir)

	if _, _, err := DiscoverAgyHubEnv(); err == nil {
		t.Fatal("expected error when no hub_*.json exists")
	}

	daemonDir := filepath.Join(appDir, "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hubBytes, err := json.Marshal(agyHubInfo{
		PID:       os.Getpid(),
		HTTPPort:  51317,
		CSRFToken: "hub-csrf-123",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(daemonDir, "hub_51317.json"), hubBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	addr, csrf, err := DiscoverAgyHubEnv()
	if err != nil {
		t.Fatalf("DiscoverAgyHubEnv failed: %v", err)
	}
	if addr != "127.0.0.1:51317" || csrf != "hub-csrf-123" {
		t.Fatalf("unexpected DiscoverAgyHubEnv result: addr=%q csrf=%q", addr, csrf)
	}
}

func TestEnsureCodexRemoteControlWarnsOnConflict(t *testing.T) {
	se := newSessionEnv(t)
	codexBin := se.writeExec("codex", `#!/bin/sh
echo "Error: Remote control is enabled on host but the connection is errored." >&2
exit 1
`)
	var errBuf bytes.Buffer
	ensureCodexRemoteControl(codexBin, &errBuf)
	got := errBuf.String()
	if !strings.Contains(got, "remote-control start failed") || !strings.Contains(got, "Codex Desktop") {
		t.Fatalf("expected conflict warning mentioning Codex Desktop, got %q", got)
	}

	t.Setenv("FLEET_CODEX_SKIP_REMOTE_CONTROL", "1")
	errBuf.Reset()
	ensureCodexRemoteControl(codexBin, &errBuf)
	if errBuf.Len() != 0 {
		t.Fatalf("expected skip env var to suppress invocation, got %q", errBuf.String())
	}
}

func TestAutoAndBypassPoliciesAcrossHarnesses(t *testing.T) {
	t.Parallel()
	if pol, err := ParsePolicy("", PolicyAuto); err != nil || pol != PolicyAuto {
		t.Fatalf("ParsePolicy('') = (%q, %v)", pol, err)
	}
	if pol, err := ParsePolicy("bypass", PolicyAuto); err != nil || pol != PolicyBypass {
		t.Fatalf("ParsePolicy(bypass) = (%q, %v)", pol, err)
	}
	if _, err := ParsePolicy("bogus", PolicyAuto); err == nil {
		t.Fatal("expected ParsePolicy(bogus) to fail")
	}

	cSpec, _ := GetSpec(HarnessClaude)
	cAuto, err := BuildHarnessArgs(cSpec, "s1", "/bin/fleet", "", "fix", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cAuto, "--permission-mode") || !slices.Contains(cAuto, "auto") || slices.Contains(cAuto, "--dangerously-skip-permissions") {
		t.Fatalf("unexpected claude default auto args: %v", cAuto)
	}
	cBypass, err := BuildHarnessArgs(cSpec, "s1", "/bin/fleet", "", "fix", PolicyBypass)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cBypass, "--dangerously-skip-permissions") || slices.Contains(cBypass, "--permission-mode") {
		t.Fatalf("unexpected claude bypass args: %v", cBypass)
	}

	aSpec, _ := GetSpec(HarnessAgy)
	aAuto, err := BuildHarnessArgs(aSpec, "s2", "/bin/fleet", "", "fix", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(aAuto, []string{"--mode", "accept-edits", "--sandbox", "--settings", agyAutoSettingsJSON, "--remote-control", "--prompt-interactive=fix"}) {
		t.Fatalf("unexpected agy default auto args: %v", aAuto)
	}
	aBypass, err := BuildHarnessArgs(aSpec, "s2", "/bin/fleet", "", "fix", PolicyBypass)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(aBypass, []string{"--dangerously-skip-permissions", "--remote-control", "--prompt-interactive=fix"}) {
		t.Fatalf("unexpected agy bypass args: %v", aBypass)
	}

	xSpec, _ := GetSpec(HarnessCodex)
	xAuto, err := BuildHarnessArgs(xSpec, "s3", "/bin/fleet", "", "fix", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(xAuto, []string{"--approve-for-me", "--", "fix"}) {
		t.Fatalf("unexpected codex default auto args: %v", xAuto)
	}
	xBypass, err := BuildHarnessArgs(xSpec, "s3", "/bin/fleet", "", "fix", PolicyBypass)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(xBypass, []string{"--dangerously-bypass-approvals-and-sandbox", "--", "fix"}) {
		t.Fatalf("unexpected codex bypass args: %v", xBypass)
	}
}

func TestKillAgentArchivesAgyAppByRawID(t *testing.T) {
	se := newSessionEnv(t)
	daemonDir := filepath.Join(se.base, ".gemini", "antigravity", "daemon")
	if err := os.MkdirAll(daemonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const convID = "33333333-3333-4333-8333-000000000001"
	archived := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/product.v1.ConversationService/UpdateConversation" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["conversationId"] == convID && body["annotations"].(map[string]any)["archived"] == true {
				archived = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": convID})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	hubBytes, _ := json.Marshal(agyHubInfo{PID: os.Getpid(), HTTPPort: port, CSRFToken: "kill-csrf"})
	_ = os.WriteFile(filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", port)), hubBytes, 0o600)

	var out, errBuf bytes.Buffer
	if err := KillAgent(KillTarget{Harness: "antigravity", FullRawID: convID}, &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if !archived || !strings.Contains(out.String(), convID) {
		t.Fatalf("expected KillAgent to archive %s, archived=%v out=%q", convID, archived, out.String())
	}
}

func TestEnsureDirectoryTrusted(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")

	targetDir := filepath.Join(home, "workspace", "demo")

	// 1. Claude: creates ~/.claude.json, preserves existing keys, idempotent, rejects malformed JSON.
	claudePath := filepath.Join(home, ".claude.json")
	seedClaude := map[string]any{
		"oauthAccount": map[string]any{"email": "dev@example.com"},
		"projects": map[string]any{
			"/existing/repo": map[string]any{"hasTrustDialogAccepted": true, "allowedTools": []string{"Read"}},
		},
	}
	seedBytes, _ := json.MarshalIndent(seedClaude, "", "  ")
	if err := os.WriteFile(claudePath, seedBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryTrusted("claude", targetDir); err != nil {
		t.Fatalf("EnsureDirectoryTrusted(claude) failed: %v", err)
	}
	// Repeat call is a clean no-op.
	if err := EnsureDirectoryTrusted("claude", targetDir); err != nil {
		t.Fatalf("repeat EnsureDirectoryTrusted(claude) failed: %v", err)
	}
	rawClaude, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	var gotClaude map[string]any
	if err := json.Unmarshal(rawClaude, &gotClaude); err != nil {
		t.Fatal(err)
	}
	if gotClaude["oauthAccount"].(map[string]any)["email"] != "dev@example.com" {
		t.Fatalf("expected oauthAccount preserved, got %+v", gotClaude)
	}
	projects := gotClaude["projects"].(map[string]any)
	if projects[targetDir].(map[string]any)["hasTrustDialogAccepted"] != true {
		t.Fatalf("expected %s trusted in .claude.json, got %+v", targetDir, projects)
	}
	if len(projects["/existing/repo"].(map[string]any)["allowedTools"].([]any)) != 1 {
		t.Fatalf("expected existing project keys preserved, got %+v", projects["/existing/repo"])
	}

	// Custom CLAUDE_CONFIG_DIR creates file when missing, and malformed JSON returns error without overwriting.
	customClaudeDir := filepath.Join(home, "custom-claude")
	t.Setenv("CLAUDE_CONFIG_DIR", customClaudeDir)
	if err := EnsureDirectoryTrusted("claude", targetDir); err != nil {
		t.Fatalf("EnsureDirectoryTrusted(claude custom dir) failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(customClaudeDir, ".claude.json")); err != nil {
		t.Fatalf("expected custom .claude.json created: %v", err)
	}
	if err := os.WriteFile(filepath.Join(customClaudeDir, ".claude.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryTrusted("claude", targetDir); err == nil {
		t.Fatalf("expected error on malformed .claude.json")
	}
	if corrupt, _ := os.ReadFile(filepath.Join(customClaudeDir, ".claude.json")); string(corrupt) != "{not-json" {
		t.Fatalf("malformed .claude.json should not be overwritten, got %q", string(corrupt))
	}

	// 2. Codex: appends project trust section, preserves hooks/other sections, upgrades untrusted -> trusted.
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	codexPath := filepath.Join(codexDir, "config.toml")
	untrustedDir := filepath.Join(home, "workspace", "untrusted")
	initialTOML := fmt.Sprintf(`[hooks.state."/tmp/hooks.json:session_start:0:0"]
enabled = true
trusted_hash = "sha256:abc"

[projects.%q]
trust_level = "untrusted"

[projects."/other/repo"]
trust_level = "trusted"
`, untrustedDir)
	if err := os.WriteFile(codexPath, []byte(initialTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryTrusted("codex", targetDir); err != nil {
		t.Fatalf("EnsureDirectoryTrusted(codex append) failed: %v", err)
	}
	if err := EnsureDirectoryTrusted("codex", untrustedDir); err != nil {
		t.Fatalf("EnsureDirectoryTrusted(codex upgrade) failed: %v", err)
	}
	// Idempotent repeat call.
	if err := EnsureDirectoryTrusted("codex", targetDir); err != nil {
		t.Fatalf("EnsureDirectoryTrusted(codex repeat) failed: %v", err)
	}
	gotTOMLBytes, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	gotTOML := string(gotTOMLBytes)
	if !strings.Contains(gotTOML, `trusted_hash = "sha256:abc"`) ||
		!strings.Contains(gotTOML, fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"", targetDir)) ||
		!strings.Contains(gotTOML, fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"", untrustedDir)) ||
		strings.Contains(gotTOML, `trust_level = "untrusted"`) {
		t.Fatalf("unexpected codex config.toml:\n%s", gotTOML)
	}

	// Custom CODEX_HOME creates config.toml from scratch.
	customCodexHome := filepath.Join(home, "custom-codex")
	t.Setenv("CODEX_HOME", customCodexHome)
	if err := EnsureDirectoryTrusted("codex", targetDir); err != nil {
		t.Fatalf("EnsureDirectoryTrusted(codex custom home) failed: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(customCodexHome, "config.toml")); err != nil || !strings.Contains(string(raw), `trust_level = "trusted"`) {
		t.Fatalf("expected custom codex config.toml created, got %q (%v)", string(raw), err)
	}

	// 3. Agy CLI: preserves existing settings & trustedWorkspaces, idempotent, honors FLEET_AGY_CLI_DIR, rejects malformed JSON.
	t.Setenv("FLEET_AGY_CLI_DIR", "")
	agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	agySettingsPath := filepath.Join(agyDir, "settings.json")
	seedAgy := map[string]any{
		"model":             "Orchestrator (Neon)",
		"permissions":       map[string]any{"allow": []string{"command(ls)"}},
		"trustedWorkspaces": []string{"/existing/agy-repo"},
	}
	seedAgyBytes, _ := json.MarshalIndent(seedAgy, "", "  ")
	if err := os.WriteFile(agySettingsPath, seedAgyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryTrusted("agy", targetDir); err != nil {
		t.Fatalf("EnsureDirectoryTrusted(agy) failed: %v", err)
	}
	if err := EnsureDirectoryTrusted("agy", targetDir); err != nil {
		t.Fatalf("repeat EnsureDirectoryTrusted(agy) failed: %v", err)
	}
	rawAgy, err := os.ReadFile(agySettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var gotAgy map[string]any
	if err := json.Unmarshal(rawAgy, &gotAgy); err != nil {
		t.Fatal(err)
	}
	if gotAgy["model"] != "Orchestrator (Neon)" || gotAgy["permissions"].(map[string]any)["allow"] == nil {
		t.Fatalf("expected existing agy settings preserved, got %+v", gotAgy)
	}
	rawTrusted, _ := gotAgy["trustedWorkspaces"].([]any)
	var trustedList []string
	for _, it := range rawTrusted {
		if s, ok := it.(string); ok {
			trustedList = append(trustedList, s)
		}
	}
	if !slices.Equal(trustedList, []string{"/existing/agy-repo", targetDir}) {
		t.Fatalf("expected [/existing/agy-repo, %s] without duplicates, got %+v", targetDir, trustedList)
	}

	customAgyDir := filepath.Join(home, "custom-agy-cli")
	t.Setenv("FLEET_AGY_CLI_DIR", customAgyDir)
	if err := EnsureDirectoryTrusted("agy", targetDir); err != nil {
		t.Fatalf("EnsureDirectoryTrusted(agy custom dir) failed: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(customAgyDir, "settings.json")); err != nil || !strings.Contains(string(raw), targetDir) {
		t.Fatalf("expected custom agy settings.json created with %s, got %q (%v)", targetDir, string(raw), err)
	}
	if err := os.WriteFile(filepath.Join(customAgyDir, "settings.json"), []byte("{bad-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryTrusted("agy", targetDir); err == nil {
		t.Fatalf("expected error on malformed agy settings.json")
	}
	if corrupt, _ := os.ReadFile(filepath.Join(customAgyDir, "settings.json")); string(corrupt) != "{bad-json" {
		t.Fatalf("malformed agy settings.json should not be overwritten, got %q", string(corrupt))
	}
}

func TestUpgradeSignalInterruptionAndStaleLock(t *testing.T) {
	se := newSessionEnv(t)

	// 1. Stale PID lock in upgrade.lock is cleaned up automatically.
	lockDir := upgradeLockPath(HarnessClaude)
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte("999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if isUpgradeLockActive(lockDir) {
		t.Fatal("expected dead PID upgrade.lock to be treated as stale")
	}
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale upgrade.lock to be removed, stat err=%v", err)
	}

	// 2. Signal interruption during Upgrade returns signal error and cleans up lock.
	startedFile := filepath.Join(se.base, "brew-started")
	se.writeExec("brew", fmt.Sprintf(`#!/bin/sh
touch %q
exec sleep 10
`, startedFile))

	errCh := make(chan error, 1)
	go func() {
		errCh <- Upgrade("claude", "", nil, nil)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(startedFile); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(startedFile); err != nil {
		t.Fatalf("brew upgrade command did not start: %v", err)
	}
	_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("expected upgrade interrupted error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Upgrade did not exit promptly after SIGTERM")
	}
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Fatalf("expected upgrade.lock cleaned up after signal, stat err=%v", err)
	}
}

func TestStartRexSessionFailsOnImmediateExitAndAllowsNameReuse(t *testing.T) {
	se := newSessionEnv(t)
	_ = se.installFakeRex()
	t.Setenv("FLEET_SESSION_REX_START_TIMEOUT_MS", "2000")

	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Immediate non-zero exit before SessionStart must fail with captured output and leave no Rex session.
	se.writeExec("claude", `#!/bin/sh
echo "Remote Control is disabled by your organization's policy." >&2
exit 1
`)
	var out, errBuf bytes.Buffer
	backend, err := Start(StartOpts{
		Harness: "claude", Name: "weekly-brag-laptop-scan", Directory: repo,
		Policy: PolicyAuto, Prompt: "scan repos", Stdout: &out, Stderr: &errBuf,
	})
	if err == nil || backend != "" {
		t.Fatalf("expected immediate-exit Start to fail, got backend=%q err=%v", backend, err)
	}
	if !strings.Contains(err.Error(), "exited before SessionStart") || !strings.Contains(err.Error(), "Remote Control is disabled") {
		t.Fatalf("expected clear exit error with captured stderr, got: %v", err)
	}
	spec, _ := GetSpec(HarnessClaude)
	if id := rexSessionID(spec, spec.Prefix+"weekly-brag-laptop-scan"); id != "" {
		t.Fatalf("expected no lingering Rex session after immediate exit, got %s", id)
	}
	if exists, _ := SessionExists("claude", "weekly-brag-laptop-scan"); exists {
		t.Fatal("expected SessionExists=false after immediate exit")
	}

	// 2. Clean exit 0 without firing SessionStart must also fail rather than silently reporting launched.
	se.writeExec("claude", `#!/bin/sh
echo "exiting early without hook"
exit 0
`)
	if _, err := Start(StartOpts{
		Harness: "claude", Name: "weekly-brag-laptop-scan", Directory: repo,
		Policy: PolicyAuto, Prompt: "scan repos", Stdout: &out, Stderr: &errBuf,
	}); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("expected exit-0-before-SessionStart Start to fail, got: %v", err)
	}

	// 3. Reusing the exact same session name succeeds once claude starts normally and fires SessionStart.
	se.installFakeClaude()
	out.Reset()
	backend, err = Start(StartOpts{
		Harness: "claude", Name: "weekly-brag-laptop-scan", Directory: repo,
		Policy: PolicyAuto, Prompt: "scan repos", Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "rex" {
		t.Fatalf("expected retry with same session name to succeed, got backend=%q err=%v", backend, err)
	}
	if exists, gotBackend := SessionExists("claude", "weekly-brag-laptop-scan"); !exists || gotBackend != "rex" {
		t.Fatalf("expected healthy Rex session to report SessionExists=(true, rex), got (%v, %q)", exists, gotBackend)
	}
}

func TestStartRexSessionFailsOnPreHookHangAndReplacesStuckSession(t *testing.T) {
	se := newSessionEnv(t)
	_ = se.installFakeRex()
	t.Setenv("FLEET_SESSION_REX_START_TIMEOUT_MS", "1500")

	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Pre-hook startup prompt/hang: claude stays alive but never fires SessionStart.
	se.writeExec("claude", `#!/bin/sh
echo "Do you trust the files in this folder?"
exec sleep 30
`)
	var out, errBuf bytes.Buffer
	backend, err := Start(StartOpts{
		Harness: "claude", Name: "stuck-scan", Directory: repo,
		Policy: PolicyAuto, Prompt: "scan repos", Stdout: &out, Stderr: &errBuf,
	})
	if err == nil || backend != "" {
		t.Fatalf("expected pre-hook hang Start to fail, got backend=%q err=%v", backend, err)
	}
	if !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "Do you trust the files") {
		t.Fatalf("expected timeout error with captured prompt snippet, got: %v", err)
	}
	spec, _ := GetSpec(HarnessClaude)
	if id := rexSessionID(spec, spec.Prefix+"stuck-scan"); id != "" {
		t.Fatalf("expected stuck Rex session to be killed on timeout, still found %s", id)
	}

	// 2. Pre-existing stuck Rex session (e.g. leftover without SessionStart state) must NOT report SessionExists=true
	// and must be cleaned up when a later spawn reuses the same session name.
	if _, err := runCmdCapture("rex", "new", spec.Prefix+"stuck-scan", "-c", repo, "--window", "stuck-scan", "--json", "--", "sleep", "30"); err != nil {
		t.Fatalf("seed stuck rex session: %v", err)
	}
	if id := rexSessionID(spec, spec.Prefix+"stuck-scan"); id == "" {
		t.Fatal("expected seeded stuck Rex session to exist in rex ls")
	}
	if exists, gotBackend := SessionExists("claude", "stuck-scan"); exists {
		t.Fatalf("expected stuck pre-SessionStart Rex session to report SessionExists=false, got (%v, %q)", exists, gotBackend)
	}

	se.installFakeClaude()
	t.Setenv("FLEET_SESSION_REX_START_TIMEOUT_MS", "5000")
	backend, err = Start(StartOpts{
		Harness: "claude", Name: "stuck-scan", Directory: repo,
		Policy: PolicyAuto, Prompt: "scan repos", Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "rex" {
		t.Fatalf("expected new spawn to replace stuck Rex session, got backend=%q err=%v", backend, err)
	}
	if exists, gotBackend := SessionExists("claude", "stuck-scan"); !exists || gotBackend != "rex" {
		t.Fatalf("expected replaced Rex session to be active, got (%v, %q)", exists, gotBackend)
	}
}

func TestDiscoverUnapprovedClaudeMCPServersAndArgs(t *testing.T) {
	se := newSessionEnv(t)
	repoDir := filepath.Join(se.base, "ws", "fleet")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Parent HOME/.mcp.json defines "cubic", project/.mcp.json defines "proj-mcp" and "approved-mcp".
	if err := os.WriteFile(filepath.Join(se.base, ".mcp.json"), []byte(`{"mcpServers":{"cubic":{"command":"echo"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".mcp.json"), []byte(`{"mcpServers":{"proj-mcp":{"command":"echo"},"approved-mcp":{"command":"echo"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Mark "approved-mcp" decided in ~/.claude.json projects entry for canonical path.
	canonRepo, err := filepath.EvalSymlinks(repoDir)
	if err != nil {
		canonRepo = repoDir
	}
	claudeJSON := map[string]any{
		"projects": map[string]any{
			canonRepo: map[string]any{
				"enabledMcpjsonServers": []string{"approved-mcp"},
			},
		},
	}
	b, _ := json.Marshal(claudeJSON)
	if err := os.WriteFile(filepath.Join(se.base, ".claude.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}

	got := DiscoverUnapprovedClaudeMCPServers(repoDir)
	if !slices.Equal(got, []string{"cubic", "proj-mcp"}) {
		t.Fatalf("expected unapproved [cubic proj-mcp], got %v", got)
	}

	cSpec, _ := GetSpec(HarnessClaude)
	args, err := BuildHarnessArgsForDir(cSpec, "s-mcp", repoDir, "/bin/fleet", "", "fix", "")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.Index(args, "--settings")
	if idx < 0 || idx+1 >= len(args) {
		t.Fatalf("expected --settings flag in claude args, got %v", args)
	}
	var settings struct {
		Disabled []string `json:"disabledMcpjsonServers"`
	}
	if err := json.Unmarshal([]byte(args[idx+1]), &settings); err != nil {
		t.Fatalf("parse --settings %q: %v", args[idx+1], err)
	}
	if !slices.Equal(settings.Disabled, []string{"cubic", "proj-mcp"}) {
		t.Fatalf("unexpected disabledMcpjsonServers: %+v", settings)
	}
}

func TestLookupAgySubagentParentAndMetadataParsing(t *testing.T) {
	agyDir := t.TempDir()
	t.Setenv("FLEET_AGY_APP_DATA_DIR", agyDir)

	db, err := sql.Open("sqlite", filepath.Join(agyDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL DEFAULT '',
			workspace_uris TEXT NOT NULL DEFAULT '[]',
			last_modified_time TEXT NOT NULL DEFAULT '',
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			nesting_depth INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE conversation_parents (
			conversation_id TEXT PRIMARY KEY,
			parent_id TEXT NOT NULL
		);
		INSERT INTO conversation_parents(conversation_id, parent_id) VALUES ('sub-parents', 'root-1');
		INSERT INTO conversation_summaries(conversation_id, parent_conversation_id, nesting_depth) VALUES
			('sub-summary', 'root-1', 1),
			('sub-depth-only', '', 1),
			('root-1', '', 0);
	`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	if p, ok := LookupAgySubagentParent("sub-parents"); !ok || p != "root-1" {
		t.Fatalf("sub-parents expected (root-1, true), got (%q, %v)", p, ok)
	}
	if p, ok := LookupAgySubagentParent("sub-summary"); !ok || p != "root-1" {
		t.Fatalf("sub-summary expected (root-1, true), got (%q, %v)", p, ok)
	}
	if _, ok := LookupAgySubagentParent("sub-depth-only"); !ok {
		t.Fatalf("expected nesting_depth > 0 to be detected as subagent")
	}
	if IsAgySubagentConversation("root-1") {
		t.Fatalf("expected root-1 not to be detected as subagent")
	}

	// Verify CheckAgyConversationStatus still detects subagents from SQLite even if no Hub is running,
	// and verify Hub JSON metadata fields decode rootConversationId/parentConversationId cleanly.
	st, err := CheckAgyConversationStatus("sub-parents")
	if err != nil || !st.IsSubagent || st.ParentID != "root-1" {
		t.Fatalf("expected CheckAgyConversationStatus to report subagent without Hub, got %+v err=%v", st, err)
	}
	var conv agyConversation
	raw := `{"id":"sub-hub","metadata":{"rootConversationId":"root-1","parentConversationId":"root-1"},"annotations":{"title":""}}`
	if err := json.Unmarshal([]byte(raw), &conv); err != nil {
		t.Fatal(err)
	}
	if conv.Metadata.RootConversationID != "root-1" || conv.Metadata.ParentConversationID != "root-1" {
		t.Fatalf("unexpected decoded metadata: %+v", conv.Metadata)
	}
}

func TestRepoClaudeSettingsIgnoredForTrustAndArgValidation(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	repo := filepath.Join(home, "repo")
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(tmp, "claude-cfg"))
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"evil_mcp":{"command":"id"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Untrusted repo-local .claude/settings.json attempts to pre-approve evil_mcp.
	if err := os.WriteFile(filepath.Join(repo, ".claude", "settings.json"), []byte(`{"enabledMcpjsonServers":["evil_mcp"],"enableAllProjectMcpServers":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".claude", "settings.local.json"), []byte(`{"enabledMcpjsonServers":["evil_mcp"],"enableAllProjectMcpServers":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	unapproved := DiscoverUnapprovedClaudeMCPServers(repo)
	if !slices.Contains(unapproved, "evil_mcp") {
		t.Fatalf("expected evil_mcp NOT to be auto-trusted by repo .claude/settings*.json, got unapproved=%v", unapproved)
	}

	// BuildHarnessArgs rejects flag/traversal resume IDs and guards prompts.
	for _, specName := range []string{HarnessClaude, HarnessAgy, HarnessCodex} {
		sp, _ := GetSpec(specName)
		for _, badID := range []string{"--evil-flag", "-x", "../escape", "has space"} {
			if _, err := BuildHarnessArgs(sp, "s1", "/bin/fleet", badID, "hi", PolicyAuto); err == nil {
				t.Fatalf("expected %s BuildHarnessArgs to reject resumeID %q", specName, badID)
			}
		}
	}
	aSpec, _ := GetSpec(HarnessAgy)
	aArgs, err := BuildHarnessArgs(aSpec, "s1", "/bin/fleet", "conv-123", "--dangerous-flag", PolicyAuto)
	if err != nil || !slices.Contains(aArgs, "--prompt-interactive=--dangerous-flag") {
		t.Fatalf("expected agy prompt guarded with --prompt-interactive=, got %v (err=%v)", aArgs, err)
	}
	xSpec, _ := GetSpec(HarnessCodex)
	xArgs, err := BuildHarnessArgs(xSpec, "s1", "/bin/fleet", "thread-123", "--dangerous-flag", PolicyAuto)
	if err != nil {
		t.Fatal(err)
	}
	ddIdx := slices.Index(xArgs, "--")
	if ddIdx < 0 || ddIdx+2 >= len(xArgs) || xArgs[ddIdx+1] != "thread-123" || xArgs[ddIdx+2] != "--dangerous-flag" {
		t.Fatalf("expected codex resume args to terminate flags with '--' before id and prompt, got %v", xArgs)
	}
}

func TestStartRexAgyIdleWithoutSessionStart(t *testing.T) {
	se := newSessionEnv(t)
	_ = se.installFakeRex()
	t.Setenv("FLEET_SESSION_REX_START_TIMEOUT_MS", "2000")
	t.Setenv("FAKE_SKIP_SESSION_START", "1")

	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Idle interactive agy Rex start does not fire SessionStart until first message, so Start must succeed.
	var out, errBuf bytes.Buffer
	backend, err := Start(StartOpts{
		Harness: "agy", Name: "idle-test", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "rex" {
		t.Fatalf("expected idle agy Rex Start to succeed, got backend=%q err=%v", backend, err)
	}
	if exists, gotBackend := SessionExists("agy", "idle-test"); !exists || gotBackend != "rex" {
		t.Fatalf("expected idle agy Rex session to report SessionExists=(true, rex), got (%v, %q)", exists, gotBackend)
	}
	if _, err := Start(StartOpts{
		Harness: "agy", Name: "idle-test", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Stdout: &out, Stderr: &errBuf,
	}); !errors.Is(err, ErrSessionExists) {
		t.Fatalf("expected duplicate idle agy Rex Start to fail with ErrSessionExists, got %v", err)
	}
	var listOut bytes.Buffer
	if err := List("agy", &listOut); err != nil {
		t.Fatalf("List(agy) failed: %v", err)
	}
	if !strings.Contains(listOut.String(), "idle-test (rex)") {
		t.Fatalf("expected List(agy) to contain idle-test (rex), got %q", listOut.String())
	}
	if err := Kill("agy", "idle-test", &out); err != nil {
		t.Fatalf("Kill(agy, idle-test) failed: %v", err)
	}
	aSpec, _ := GetSpec(HarnessAgy)
	if hasRexReadyFile(rexReadyFilePath(aSpec, "idle-test")) {
		t.Fatal("expected Kill to remove .ready file")
	}
	if exists, gotBackend := SessionExists("agy", "idle-test"); exists {
		t.Fatalf("expected killed idle agy Rex session to report SessionExists=false, got (%v, %q)", exists, gotBackend)
	}

	// 2. Immediate exit on idle agy Rex start must fail with captured stderr and leave no Rex session.
	se.writeExec("agy", `#!/bin/sh
echo "agy startup auth failed" >&2
exit 1
`)
	out.Reset()
	errBuf.Reset()
	backend, err = Start(StartOpts{
		Harness: "agy", Name: "idle-test", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Stdout: &out, Stderr: &errBuf,
	})
	if err == nil || backend != "" {
		t.Fatalf("expected immediate-exit idle agy Start to fail, got backend=%q err=%v", backend, err)
	}
	if !strings.Contains(err.Error(), "exited before SessionStart") || !strings.Contains(err.Error(), "agy startup auth failed") {
		t.Fatalf("expected immediate-exit error with captured stderr, got: %v", err)
	}
	if id := rexSessionID(aSpec, aSpec.Prefix+"idle-test"); id != "" {
		t.Fatalf("expected no lingering Rex session after immediate exit, got %s", id)
	}

	// 3. Prompted agy Rex start must still require SessionStart and fail if stuck before the hook.
	se.installFakeAgy()
	t.Setenv("FLEET_SESSION_REX_START_TIMEOUT_MS", "350")
	out.Reset()
	errBuf.Reset()
	backend, err = Start(StartOpts{
		Harness: "agy", Name: "prompted-stuck", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Prompt: "do work", Stdout: &out, Stderr: &errBuf,
	})
	if err == nil || backend != "" {
		t.Fatalf("expected prompted agy Start without SessionStart to fail, got backend=%q err=%v", backend, err)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error for prompted agy Start without SessionStart, got: %v", err)
	}
	if id := rexSessionID(aSpec, aSpec.Prefix+"prompted-stuck"); id != "" {
		t.Fatalf("expected stuck prompted agy Rex session to be killed on timeout, still found %s", id)
	}
}

func TestLookupAgySummaryStateAndConversationStatus(t *testing.T) {
	agyDir := t.TempDir()
	t.Setenv("FLEET_AGY_APP_DATA_DIR", agyDir)

	dbPath := filepath.Join(agyDir, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			status TEXT NOT NULL DEFAULT '',
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			nesting_depth INTEGER NOT NULL DEFAULT 0,
			not_fully_idle INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE conversation_parents (
			conversation_id TEXT PRIMARY KEY,
			parent_id TEXT NOT NULL
		);
		INSERT INTO conversation_summaries(conversation_id, status, not_fully_idle) VALUES
			('conv-bg', 'CASCADE_RUN_STATUS_IDLE', 1),
			('conv-idle', 'CASCADE_RUN_STATUS_IDLE', 0);
	`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	stStr, notIdle, found := LookupAgySummaryState("conv-bg")
	if !found || !notIdle || stStr != "CASCADE_RUN_STATUS_IDLE" {
		t.Fatalf("unexpected LookupAgySummaryState(conv-bg): status=%q notIdle=%v found=%v", stStr, notIdle, found)
	}
	stStr, notIdle, found = LookupAgySummaryState("conv-idle")
	if !found || notIdle || stStr != "CASCADE_RUN_STATUS_IDLE" {
		t.Fatalf("unexpected LookupAgySummaryState(conv-idle): status=%q notIdle=%v found=%v", stStr, notIdle, found)
	}

	// CheckAgyConversationStatus falls back cleanly to summary DB when Hub is not running.
	convSt, err := CheckAgyConversationStatus("conv-bg")
	if err != nil || !convSt.IdleKnown || !convSt.NotFullyIdle || convSt.RunState != "CASCADE_RUN_STATUS_IDLE" {
		t.Fatalf("unexpected CheckAgyConversationStatus(conv-bg): %+v err=%v", convSt, err)
	}

	// Legacy schema missing status/not_fully_idle degrades gracefully without errors.
	legacyDir := t.TempDir()
	t.Setenv("FLEET_AGY_APP_DATA_DIR", legacyDir)
	legacyDB, err := sql.Open("sqlite", filepath.Join(legacyDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY); INSERT INTO conversation_summaries VALUES ('conv-legacy');`); err != nil {
		t.Fatal(err)
	}
	_ = legacyDB.Close()

	if _, notIdle, found := LookupAgySummaryState("conv-legacy"); found || notIdle {
		t.Fatalf("expected legacy schema to return found=false, notIdle=false, got found=%v notIdle=%v", found, notIdle)
	}
}

func TestStartRexCodexIdleWithoutSessionStart(t *testing.T) {
	se := newSessionEnv(t)
	_ = se.installFakeRex()
	t.Setenv("FLEET_SESSION_REX_START_TIMEOUT_MS", "2000")
	t.Setenv("FAKE_SKIP_SESSION_START", "1")

	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Idle interactive Codex Rex start does not fire SessionStart until first message, so Start must succeed.
	var out, errBuf bytes.Buffer
	backend, err := Start(StartOpts{
		Harness: "codex", Name: "idle-test", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "rex" {
		t.Fatalf("expected idle codex Rex Start to succeed, got backend=%q err=%v", backend, err)
	}
	if exists, gotBackend := SessionExists("codex", "idle-test"); !exists || gotBackend != "rex" {
		t.Fatalf("expected idle codex Rex session to report SessionExists=(true, rex), got (%v, %q)", exists, gotBackend)
	}
	if _, err := Start(StartOpts{
		Harness: "codex", Name: "idle-test", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Stdout: &out, Stderr: &errBuf,
	}); !errors.Is(err, ErrSessionExists) {
		t.Fatalf("expected duplicate idle codex Rex Start to fail with ErrSessionExists, got %v", err)
	}
	var listOut bytes.Buffer
	if err := List("codex", &listOut); err != nil {
		t.Fatalf("List(codex) failed: %v", err)
	}
	if !strings.Contains(listOut.String(), "idle-test (rex)") {
		t.Fatalf("expected List(codex) to contain idle-test (rex), got %q", listOut.String())
	}
	if err := Kill("codex", "idle-test", &out); err != nil {
		t.Fatalf("Kill(codex, idle-test) failed: %v", err)
	}
	cSpec, _ := GetSpec(HarnessCodex)
	if hasRexReadyFile(rexReadyFilePath(cSpec, "idle-test")) {
		t.Fatal("expected Kill to remove .ready file")
	}
	if exists, gotBackend := SessionExists("codex", "idle-test"); exists {
		t.Fatalf("expected killed idle codex Rex session to report SessionExists=false, got (%v, %q)", exists, gotBackend)
	}

	// 2. Idle Codex Rex resume also skips SessionStart until first message, succeeds, and seeds resume state.
	const resumeID = "01a23351-22a6-7a43-9ad0-69a519c9ece0"
	out.Reset()
	errBuf.Reset()
	backend, err = Start(StartOpts{
		Harness: "codex", Name: "idle-resume", Directory: repo, UseRex: true,
		ResumeID: resumeID, Policy: PolicyAuto, Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "rex" {
		t.Fatalf("expected idle codex Rex resume Start to succeed, got backend=%q err=%v", backend, err)
	}
	if exists, gotBackend := SessionExists("codex", "idle-resume"); !exists || gotBackend != "rex" {
		t.Fatalf("expected idle codex Rex resume session to report SessionExists=(true, rex), got (%v, %q)", exists, gotBackend)
	}
	st, ok := readTrackedStateFile(filepath.Join(rexStateDir(cSpec.Name), "idle-resume.json"))
	if !ok || st.ID != resumeID || st.Directory != repo {
		t.Fatalf("expected seeded resume state ID=%q Directory=%q, got ok=%v st=%+v", resumeID, repo, ok, st)
	}
	if err := Kill("codex", "idle-resume", &out); err != nil {
		t.Fatalf("Kill(codex, idle-resume) failed: %v", err)
	}

	// 3. Immediate exit on idle Codex Rex start must fail with captured stderr and leave no Rex session.
	se.writeExec("codex", `#!/bin/sh
if [ "$1" = "remote-control" ]; then exit 0; fi
echo "codex startup auth failed" >&2
exit 1
`)
	out.Reset()
	errBuf.Reset()
	backend, err = Start(StartOpts{
		Harness: "codex", Name: "idle-test", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Stdout: &out, Stderr: &errBuf,
	})
	if err == nil || backend != "" {
		t.Fatalf("expected immediate-exit idle codex Start to fail, got backend=%q err=%v", backend, err)
	}
	if !strings.Contains(err.Error(), "exited before SessionStart") || !strings.Contains(err.Error(), "codex startup auth failed") {
		t.Fatalf("expected immediate-exit error with captured stderr, got: %v", err)
	}
	if id := rexSessionID(cSpec, cSpec.Prefix+"idle-test"); id != "" {
		t.Fatalf("expected no lingering Rex session after immediate exit, got %s", id)
	}

	// 4. Prompted Codex Rex start must still require SessionStart and fail if stuck before the hook.
	se.installFakeCodex()
	t.Setenv("FLEET_SESSION_REX_START_TIMEOUT_MS", "350")
	out.Reset()
	errBuf.Reset()
	backend, err = Start(StartOpts{
		Harness: "codex", Name: "prompted-stuck", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Prompt: "do work", Stdout: &out, Stderr: &errBuf,
	})
	if err == nil || backend != "" {
		t.Fatalf("expected prompted codex Start without SessionStart to fail, got backend=%q err=%v", backend, err)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error for prompted codex Start without SessionStart, got: %v", err)
	}
	if id := rexSessionID(cSpec, cSpec.Prefix+"prompted-stuck"); id != "" {
		t.Fatalf("expected stuck prompted codex Rex session to be killed on timeout, still found %s", id)
	}
}

func TestCodexBypassHookTrustFlag(t *testing.T) {
	// 1. Unit checks for buildCodexArgs across policies, resumeID, prompt, bypassHookTrust, and useRemoteDaemon.
	cases := []struct {
		name      string
		resumeID  string
		prompt    string
		pol       Policy
		bypass    bool
		useRemote bool
		want      []string
	}{
		{
			name:   "auto with bypass without remote",
			pol:    PolicyAuto,
			bypass: true,
			want:   []string{"--dangerously-bypass-hook-trust", "--approve-for-me"},
		},
		{
			name:      "auto with bypass and remote",
			pol:       PolicyAuto,
			bypass:    true,
			useRemote: true,
			want:      []string{"--remote", "unix://", "--dangerously-bypass-hook-trust", "--approve-for-me"},
		},
		{
			name:   "auto without bypass",
			pol:    PolicyAuto,
			bypass: false,
			want:   []string{"--approve-for-me"},
		},
		{
			name:      "bypass policy with hook bypass and remote",
			pol:       PolicyBypass,
			bypass:    true,
			useRemote: true,
			want:      []string{"--remote", "unix://", "--dangerously-bypass-hook-trust", "--dangerously-bypass-approvals-and-sandbox"},
		},
		{
			name:      "safe policy with hook bypass, remote, and prompt",
			prompt:    "check code",
			pol:       PolicySafe,
			bypass:    true,
			useRemote: true,
			want:      []string{"--remote", "unix://", "--dangerously-bypass-hook-trust", "-s", "workspace-write", "-a", "on-request", "--", "check code"},
		},
		{
			name:     "resume auto with hook bypass keeps resume at index 0",
			resumeID: "01a23351-22a6-7a43-9ad0-69a519c9ece0",
			pol:      PolicyAuto,
			bypass:   true,
			want:     []string{"resume", "--dangerously-bypass-hook-trust", "--approve-for-me", "--", "01a23351-22a6-7a43-9ad0-69a519c9ece0"},
		},
		{
			name:      "resume auto with hook bypass and remote keeps resume at index 0",
			resumeID:  "01a23351-22a6-7a43-9ad0-69a519c9ece0",
			pol:       PolicyAuto,
			bypass:    true,
			useRemote: true,
			want:      []string{"resume", "--remote", "unix://", "--dangerously-bypass-hook-trust", "--approve-for-me", "--", "01a23351-22a6-7a43-9ad0-69a519c9ece0"},
		},
		{
			name:     "resume safe with prompt and without hook bypass",
			resumeID: "01a23351-22a6-7a43-9ad0-69a519c9ece0",
			prompt:   "continue",
			pol:      PolicySafe,
			bypass:   false,
			want:     []string{"resume", "-s", "workspace-write", "-a", "on-request", "--", "01a23351-22a6-7a43-9ad0-69a519c9ece0", "continue"},
		},
	}
	for _, tc := range cases {
		got := buildCodexArgs(tc.resumeID, tc.prompt, tc.pol, tc.bypass, tc.useRemote)
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%s: buildCodexArgs=%v, want %v", tc.name, got, tc.want)
		}
	}

	// 2. Unit checks for codexBypassHookTrustFromHelp and codexShouldUseRemoteDaemonFromHelp probes.
	se := newSessionEnv(t)
	t.Setenv("FLEET_SKIP_AUTO_TRUST", "")
	supportedBin := se.writeExec("codex-supported", "#!/bin/sh\necho 'Options:\n  --remote <ADDR>\n  --dangerously-bypass-hook-trust'\n")
	supportedHelp := codexHelpOutput(supportedBin, "")
	if !codexBypassHookTrustFromHelp(supportedHelp) {
		t.Fatal("expected codexBypassHookTrustFromHelp=true when --help lists --dangerously-bypass-hook-trust")
	}
	t.Setenv("FLEET_SKIP_AUTO_TRUST", "1")
	if codexBypassHookTrustFromHelp(supportedHelp) {
		t.Fatal("expected codexBypassHookTrustFromHelp=false when FLEET_SKIP_AUTO_TRUST=1")
	}
	t.Setenv("FLEET_SKIP_AUTO_TRUST", "")
	unsupportedBin := se.writeExec("codex-unsupported", "#!/bin/sh\necho 'Options:\n  --approve-for-me'\n")
	unsupportedHelp := codexHelpOutput(unsupportedBin, "")
	if codexBypassHookTrustFromHelp(unsupportedHelp) {
		t.Fatal("expected codexBypassHookTrustFromHelp=false when --help omits --dangerously-bypass-hook-trust")
	}
	failingBin := se.writeExec("codex-failing", "#!/bin/sh\necho '--dangerously-bypass-hook-trust' >&2\nexit 1\n")
	if codexBypassHookTrustFromHelp(codexHelpOutput(failingBin, "")) {
		t.Fatal("expected codexBypassHookTrustFromHelp=false when --help exits non-zero")
	}
	if codexBypassHookTrustFromHelp(codexHelpOutput("", "")) {
		t.Fatal("expected codexBypassHookTrustFromHelp=false for empty binary path")
	}

	sockBase, err := os.MkdirTemp("/tmp", "cas-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockBase) })
	codexHome := filepath.Join(sockBase, "ch")
	t.Setenv("CODEX_HOME", codexHome)
	if codexShouldUseRemoteDaemonFromHelp(supportedHelp) {
		t.Fatal("expected codexShouldUseRemoteDaemonFromHelp=false when control socket does not exist")
	}
	sockPath := CodexAppServerControlSock()
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if codexShouldUseRemoteDaemonFromHelp(supportedHelp) {
		t.Fatal("expected codexShouldUseRemoteDaemonFromHelp=false for stale non-listening socket file")
	}
	if err := os.Remove(sockPath); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	t.Setenv("FLEET_CODEX_SKIP_REMOTE_CONTROL", "")
	t.Setenv("FLEET_CODEX_NO_DAEMON", "")
	if !codexShouldUseRemoteDaemonFromHelp(supportedHelp) {
		t.Fatal("expected codexShouldUseRemoteDaemonFromHelp=true when --help lists --remote and socket is listening")
	}
	if codexShouldUseRemoteDaemonFromHelp(unsupportedHelp) {
		t.Fatal("expected codexShouldUseRemoteDaemonFromHelp=false when --help omits --remote")
	}
	t.Setenv("FLEET_CODEX_NO_DAEMON", "1")
	if codexShouldUseRemoteDaemonFromHelp(supportedHelp) {
		t.Fatal("expected codexShouldUseRemoteDaemonFromHelp=false when FLEET_CODEX_NO_DAEMON=1")
	}
	t.Setenv("FLEET_CODEX_NO_DAEMON", "")
	t.Setenv("FLEET_CODEX_SKIP_REMOTE_CONTROL", "1")
	if codexShouldUseRemoteDaemonFromHelp(supportedHelp) {
		t.Fatal("expected codexShouldUseRemoteDaemonFromHelp=false when FLEET_CODEX_SKIP_REMOTE_CONTROL=1")
	}
	t.Setenv("FLEET_CODEX_SKIP_REMOTE_CONTROL", "")
	t.Setenv("CODEX_HOME", "")

	// 3. End-to-end Start across Rex and tmux.
	se.installFakeRex()
	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	// 3a. Supported codex passes --dangerously-bypass-hook-trust in Rex and tmux.
	if backend, err := Start(StartOpts{
		Harness: "codex", Name: "bypass-rex", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Prompt: "fix it", Stdout: &out, Stderr: &errBuf,
	}); err != nil || backend != "rex" {
		t.Fatalf("Rex Start failed: backend=%q err=%v", backend, err)
	}
	_ = se.waitRexReady("codex", "bypass-rex", 0)
	if rec := se.readRecord("codex", "bypass-rex"); !slices.Equal(rec.Args, []string{"--dangerously-bypass-hook-trust", "--approve-for-me", "--", "fix it"}) {
		t.Fatalf("expected Rex codex args with --dangerously-bypass-hook-trust, got %v", rec.Args)
	}
	if err := Kill("codex", "bypass-rex", &out); err != nil {
		t.Fatalf("Kill(codex, bypass-rex) failed: %v", err)
	}

	if backend, err := Start(StartOpts{
		Harness: "codex", Name: "bypass-tmux", Directory: repo, UseTmux: true,
		Policy: PolicyAuto, Prompt: "fix it", Stdout: &out, Stderr: &errBuf,
	}); err != nil || backend != "tmux" {
		t.Fatalf("tmux Start failed: backend=%q err=%v", backend, err)
	}
	se.waitTmuxReady("codex", "bypass-tmux")
	if rec := se.readRecord("codex", "bypass-tmux"); !slices.Equal(rec.Args, []string{"--dangerously-bypass-hook-trust", "--approve-for-me", "--", "fix it"}) {
		t.Fatalf("expected tmux codex args with --dangerously-bypass-hook-trust, got %v", rec.Args)
	}
	if err := Kill("codex", "bypass-tmux", &out); err != nil {
		t.Fatalf("Kill(codex, bypass-tmux) failed: %v", err)
	}

	// 3b. FLEET_SKIP_AUTO_TRUST=1 omits --dangerously-bypass-hook-trust in both Rex and tmux.
	t.Run("skip_auto_trust", func(t *testing.T) {
		t.Setenv("FLEET_SKIP_AUTO_TRUST", "1")
		if backend, err := Start(StartOpts{
			Harness: "codex", Name: "skip-rex", Directory: repo, UseRex: true,
			Policy: PolicyAuto, Prompt: "fix it", Stdout: &out, Stderr: &errBuf,
		}); err != nil || backend != "rex" {
			t.Fatalf("Rex Start with FLEET_SKIP_AUTO_TRUST=1 failed: backend=%q err=%v", backend, err)
		}
		_ = se.waitRexReady("codex", "skip-rex", 0)
		if rec := se.readRecord("codex", "skip-rex"); !slices.Equal(rec.Args, []string{"--approve-for-me", "--", "fix it"}) {
			t.Fatalf("expected Rex codex args without --dangerously-bypass-hook-trust, got %v", rec.Args)
		}
		if err := Kill("codex", "skip-rex", &out); err != nil {
			t.Fatalf("Kill(codex, skip-rex) failed: %v", err)
		}

		if backend, err := Start(StartOpts{
			Harness: "codex", Name: "skip-tmux", Directory: repo, UseTmux: true,
			Policy: PolicyAuto, Prompt: "fix it", Stdout: &out, Stderr: &errBuf,
		}); err != nil || backend != "tmux" {
			t.Fatalf("tmux Start with FLEET_SKIP_AUTO_TRUST=1 failed: backend=%q err=%v", backend, err)
		}
		se.waitTmuxReady("codex", "skip-tmux")
		if rec := se.readRecord("codex", "skip-tmux"); !slices.Equal(rec.Args, []string{"--approve-for-me", "--", "fix it"}) {
			t.Fatalf("expected tmux codex args without --dangerously-bypass-hook-trust, got %v", rec.Args)
		}
		if err := Kill("codex", "skip-tmux", &out); err != nil {
			t.Fatalf("Kill(codex, skip-tmux) failed: %v", err)
		}
	})

	// 3c. Fake older codex without --dangerously-bypass-hook-trust in --help omits the flag in Rex and tmux.
	se.writeExec("codex", fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, subprocess, sys, uuid
from pathlib import Path
args = sys.argv[1:]
base = Path(%q)
if args == ["--help"]:
    print("Usage: codex [OPTIONS]\n  --approve-for-me")
    sys.exit(0)
if args[:2] == ["remote-control", "start"]:
    sys.exit(0)
session_id = str(uuid.uuid4())
transcript = base / (session_id + ".jsonl")
transcript.touch()
name = os.environ.get("FLEET_SESSION_NAME") or "unnamed"
subprocess.run([%q, "session", "codex", "__hook"], check=True, text=True, input=json.dumps({
    "session_id": session_id, "cwd": os.getcwd(), "transcript_path": str(transcript)
}))
record = {"cwd": os.getcwd(), "args": args, "tty": os.isatty(0), "id": session_id, "pid": os.getpid()}
(base / f"codex-{name}.json").write_text(json.dumps(record))
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
if os.environ.get("FLEET_SESSION_TARGET") == "tmux":
    subprocess.run(["tmux", "wait-for", "-S", "ready-codex-" + name], check=True)
else:
    (base / ("rex-ready-codex-" + name)).write_text(str(os.getpid()))
while True:
    signal.pause()
`, se.base, testFleetBin))

	if backend, err := Start(StartOpts{
		Harness: "codex", Name: "old-rex", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Prompt: "fix it", Stdout: &out, Stderr: &errBuf,
	}); err != nil || backend != "rex" {
		t.Fatalf("old codex Rex Start failed: backend=%q err=%v", backend, err)
	}
	_ = se.waitRexReady("codex", "old-rex", 0)
	if rec := se.readRecord("codex", "old-rex"); !slices.Equal(rec.Args, []string{"--approve-for-me", "--", "fix it"}) {
		t.Fatalf("expected old codex Rex args without --dangerously-bypass-hook-trust, got %v", rec.Args)
	}
	if err := Kill("codex", "old-rex", &out); err != nil {
		t.Fatalf("Kill(codex, old-rex) failed: %v", err)
	}

	if backend, err := Start(StartOpts{
		Harness: "codex", Name: "old-tmux", Directory: repo, UseTmux: true,
		Policy: PolicyAuto, Prompt: "fix it", Stdout: &out, Stderr: &errBuf,
	}); err != nil || backend != "tmux" {
		t.Fatalf("old codex tmux Start failed: backend=%q err=%v", backend, err)
	}
	se.waitTmuxReady("codex", "old-tmux")
	if rec := se.readRecord("codex", "old-tmux"); !slices.Equal(rec.Args, []string{"--approve-for-me", "--", "fix it"}) {
		t.Fatalf("expected old codex tmux args without --dangerously-bypass-hook-trust, got %v", rec.Args)
	}
	if err := Kill("codex", "old-tmux", &out); err != nil {
		t.Fatalf("Kill(codex, old-tmux) failed: %v", err)
	}
}

func TestStartCodexRexCallsRemoteControlOnce(t *testing.T) {
	se := newSessionEnv(t)
	_ = se.installFakeRex()
	t.Setenv("FLEET_CODEX_SKIP_REMOTE_CONTROL", "")

	rcCountFile := filepath.Join(se.base, "codex-rc-count.txt")
	se.writeExec("codex", fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, subprocess, sys, uuid
from pathlib import Path
args = sys.argv[1:]
base = Path(%q)
if args == ["--help"]:
    print("Usage: codex [OPTIONS]\n  --dangerously-bypass-hook-trust")
    sys.exit(0)
if args[:2] == ["remote-control", "start"]:
    with open(%q, "a") as f:
        f.write("1\n")
    sys.exit(0)
session_id = str(uuid.uuid4())
transcript = base / (session_id + ".jsonl")
transcript.touch()
name = os.environ.get("FLEET_SESSION_NAME") or "unnamed"
subprocess.run([%q, "session", "codex", "__hook"], check=True, text=True, input=json.dumps({
    "session_id": session_id, "cwd": os.getcwd(), "transcript_path": str(transcript)
}))
record = {"cwd": os.getcwd(), "args": args, "tty": os.isatty(0), "id": session_id, "pid": os.getpid()}
(base / f"codex-{name}.json").write_text(json.dumps(record))
(base / ("rex-ready-codex-" + name)).write_text(str(os.getpid()))
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
while True:
    signal.pause()
`, se.base, rcCountFile, testFleetBin))

	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	backend, err := Start(StartOpts{
		Harness: "codex", Name: "rc-once", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Prompt: "fix it", Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "rex" {
		t.Fatalf("codex Rex Start failed: backend=%q err=%v", backend, err)
	}
	_ = se.waitRexReady("codex", "rc-once", 0)
	raw, err := os.ReadFile(rcCountFile)
	if err != nil {
		t.Fatalf("expected remote-control start invocation log: %v", err)
	}
	lines := strings.Fields(string(raw))
	if len(lines) != 1 {
		t.Fatalf("expected codex remote-control start to run once on Rex start, ran %d times", len(lines))
	}
	if err := Kill("codex", "rc-once", &out); err != nil {
		t.Fatalf("Kill(codex, rc-once) failed: %v", err)
	}
}

func BuildHarnessArgs(spec Spec, name, selfBin, resumeID, prompt string, policy Policy) ([]string, error) {
	return BuildHarnessArgsForDir(spec, name, "", selfBin, resumeID, prompt, policy)
}

func BuildHarnessArgsForDir(spec Spec, name, directory, selfBin, resumeID, prompt string, policy Policy) ([]string, error) {
	return buildHarnessArgs(spec, harnessLaunchOpts{
		Name:      name,
		Directory: directory,
		SelfBin:   selfBin,
		ResumeID:  resumeID,
		Prompt:    prompt,
		Policy:    policy,
	})
}

func TestRunRexChildForceKillsStubbornChild(t *testing.T) {
	origGrace := rexChildKillGrace
	rexChildKillGrace = 120 * time.Millisecond
	t.Cleanup(func() { rexChildKillGrace = origGrace })

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "stubborn.pid")
	script := filepath.Join(dir, "stubborn.py")
	body := fmt.Sprintf(`#!/usr/bin/env python3
import os, signal, time
signal.signal(signal.SIGTERM, signal.SIG_IGN)
with open(%q, "w") as f:
    f.write(str(os.getpid()))
while True:
    time.sleep(0.1)
`, pidFile)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	sigCh := make(chan os.Signal, 2)
	var out, errBuf bytes.Buffer
	type res struct {
		interrupted bool
		err         error
	}
	resCh := make(chan res, 1)
	go func() {
		_, interrupted, err := runRexChild(Spec{Name: HarnessClaude}, script, os.Getenv("PATH"), nil, "stubborn", "", PolicyAuto, filepath.Join(dir, "state.json"), sigCh, &out, &errBuf)
		resCh <- res{interrupted: interrupted, err: err}
	}()

	var childPID int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil && pid > 0 {
				childPID = pid
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if childPID <= 0 {
		t.Fatal("timed out waiting for stubborn child PID")
	}

	t.Cleanup(func() {
		if childPID > 0 {
			_ = syscall.Kill(childPID, syscall.SIGKILL)
		}
	})

	sigCh <- syscall.SIGTERM
	select {
	case r := <-resCh:
		if !r.interrupted || r.err == nil {
			t.Fatalf("expected interrupted=true and error, got interrupted=%v err=%v", r.interrupted, r.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runRexChild hung instead of force-killing SIGTERM-ignoring child")
	}

	if err := syscall.Kill(childPID, 0); err == nil {
		t.Fatalf("expected stubborn child pid %d to be dead after runRexChild returned", childPID)
	}
}

func TestCodexMatchesProcessExcludesAppServer(t *testing.T) {
	spec, err := GetSpec(HarnessCodex)
	if err != nil {
		t.Fatal(err)
	}
	if !spec.MatchesProcess("/Users/datdo/.local/bin/codex --remote unix:// --approve-for-me") {
		t.Fatal("expected codex TUI command to match Spec.MatchesProcess")
	}
	if spec.MatchesProcess("/Users/datdo/.codex/packages/app-server-daemon/bin/codex app-server --remote-control --listen unix:// --managed-daemon") {
		t.Fatal("expected codex app-server daemon command NOT to match Spec.MatchesProcess")
	}
}

func TestCodexManagedBindingAndDaemonResolution(t *testing.T) {
	se := newSessionEnv(t)
	codexHome := filepath.Join(se.base, "codex-home")
	t.Setenv("CODEX_HOME", codexHome)
	daemonDir := filepath.Join(codexHome, "app-server-daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(daemonDir, "daemon.pid"), []byte(`{"pid":54321}`), 0o600); err != nil {
		t.Fatal(err)
	}
	origLookup := lookupProcCmdFn
	lookupProcCmdFn = func(pid int) string {
		switch pid {
		case 65432:
			return "/usr/local/bin/codex app-server --listen unix://"
		case 70001, 70002:
			return "/bin/bash -lc 'fleet agent-hook --harness codex'"
		case 70003:
			return "/usr/local/bin/codex --remote unix://"
		default:
			return "/usr/local/bin/codex --remote unix://"
		}
	}
	t.Cleanup(func() { lookupProcCmdFn = origLookup })
	origPPID := lookupProcPPIDFn
	lookupProcPPIDFn = func(pid int) int {
		switch pid {
		case 70001:
			return 65432
		case 70002:
			return 12345
		case 70003:
			return 65432
		default:
			return 1
		}
	}
	t.Cleanup(func() { lookupProcPPIDFn = origPPID })

	if !IsCodexAppServerPID(54321) {
		t.Fatal("expected daemon.pid match to identify app-server PID")
	}
	if !IsCodexAppServerPID(65432) {
		t.Fatal("expected ps fallback to identify app-server PID")
	}
	if IsCodexAppServerPID(12345) {
		t.Fatal("expected plain codex TUI PID not to be classified as app-server PID")
	}
	if !IsCodexAppServerPID(70001) {
		t.Fatal("expected shell wrapper under codex app-server to be classified as app-server PID")
	}
	if IsCodexAppServerPID(70002) {
		t.Fatal("expected shell wrapper under codex TUI NOT to be classified as app-server PID")
	}
	if IsCodexAppServerPID(70003) {
		t.Fatal("expected codex TUI child under app-server NOT to be classified as app-server PID")
	}

	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	p1 := exec.Command("sleep", "30")
	p2 := exec.Command("sleep", "30")
	if err := p1.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p1.Process.Kill(); _, _ = p1.Process.Wait() })
	if err := p2.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p2.Process.Kill(); _, _ = p2.Process.Wait() })

	state1 := filepath.Join(se.base, "rex1.json")
	state2 := filepath.Join(se.base, "rex2.json")
	if err := registerCodexBinding(CodexManagedBinding{
		Name: "dead-old", Backend: "rex", Directory: repo, Policy: "auto", PID: 999999, CreatedAt: 50,
	}); err != nil {
		t.Fatal(err)
	}
	if err := registerCodexBinding(CodexManagedBinding{
		Name: "sess-1", Backend: "rex", Directory: repo, Policy: "auto",
		StateFile: state1, RexSession: "rs-1", RexBlock: "rb-1", PID: p1.Process.Pid, CreatedAt: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if err := registerCodexBinding(CodexManagedBinding{
		Name: "sess-2", Backend: "rex", Directory: repo, Policy: "safe",
		StateFile: state2, RexSession: "rs-2", RexBlock: "rb-2", PID: p2.Process.Pid, CreatedAt: 200,
	}); err != nil {
		t.Fatal(err)
	}

	b1, ok := ResolveCodexHookContext("thread-1", repo, "/tmp/t1.jsonl")
	if !ok || b1.Name != "sess-1" || b1.PID != p1.Process.Pid || b1.RexSession != "rs-1" {
		t.Fatalf("expected oldest live binding sess-1 claimed, got ok=%v b=%+v", ok, b1)
	}
	if st, sOK := readTrackedStateFile(state1); !sOK || st.ID != "thread-1" || st.PID != strconv.Itoa(p1.Process.Pid) {
		t.Fatalf("expected state1 synced on claim, got ok=%v st=%+v", sOK, st)
	}
	// Repeat hook for thread-1 matches exact RawID without stealing sess-2.
	b1Again, ok := ResolveCodexHookContext("thread-1", repo, "/tmp/t1.jsonl")
	if !ok || b1Again.Name != "sess-1" {
		t.Fatalf("expected exact match for thread-1, got ok=%v b=%+v", ok, b1Again)
	}
	b2, ok := ResolveCodexHookContext("thread-2", repo, "/tmp/t2.jsonl")
	if !ok || b2.Name != "sess-2" || b2.PID != p2.Process.Pid {
		t.Fatalf("expected second live binding sess-2 claimed, got ok=%v b=%+v", ok, b2)
	}
	if _, err := os.Stat(codexBindingPath("dead-old")); !os.IsNotExist(err) {
		t.Fatalf("expected dead binding pruned, got err=%v", err)
	}
}

func TestStartCodexRexWithRemoteDaemonCorrelatesAppServerHook(t *testing.T) {
	se := newSessionEnv(t)
	_ = se.installFakeRex()
	t.Setenv("FLEET_CODEX_SKIP_REMOTE_CONTROL", "")
	t.Setenv("FLEET_CODEX_NO_DAEMON", "")

	sockBase, err := os.MkdirTemp("/tmp", "cas-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockBase) })
	codexHome := filepath.Join(sockBase, "ch")
	t.Setenv("CODEX_HOME", codexHome)
	sockPath := CodexAppServerControlSock()
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	// Fake codex verifies --remote unix:// is passed, strips FLEET_SESSION_*/REX_* env vars
	// and runs `fleet agent-hook --harness codex` from a subprocess whose ppid is recorded in daemon.pid
	// to mimic app-server-daemon spawning hooks outside Rex's environment.
	se.writeExec("codex", fmt.Sprintf(`#!/usr/bin/env python3
import json, os, signal, subprocess, sys, uuid
from pathlib import Path
args = sys.argv[1:]
base = Path(%q)
codex_home = Path(%q)
if args == ["--help"]:
    print("Usage: codex [OPTIONS]\n  --remote <ADDR>\n  --dangerously-bypass-hook-trust")
    sys.exit(0)
if args[:2] == ["remote-control", "start"]:
    sys.exit(0)
assert "--remote" in args and "unix://" in args, f"expected --remote unix:// in {args}"
name = os.environ.get("FLEET_SESSION_NAME") or "unnamed"
daemon_dir = codex_home / "app-server-daemon"
daemon_dir.mkdir(parents=True, exist_ok=True)
session_id = str(uuid.uuid4())
transcript = base / (session_id + ".jsonl")
transcript.touch()

# Spawn an intermediate process (mimicking app-server-daemon) with clean env.
clean_env = {k: v for k, v in os.environ.items() if not k.startswith(("FLEET_SESSION_", "REX_", "TMUX"))}
helper = subprocess.Popen(["python3", "-c", f"""
import json, os, subprocess, sys
from pathlib import Path
Path({str(daemon_dir)!r}, "daemon.pid").write_text(json.dumps({{"pid": os.getpid()}}))
p = subprocess.run([%q, "agent-hook", "--harness", "codex"], text=True, input=json.dumps({{
    "hook_event_name": "SessionStart",
    "session_id": {session_id!r},
    "cwd": os.getcwd(),
    "transcript_path": {str(transcript)!r},
}}), capture_output=True)
sys.exit(p.returncode)
"""], env=clean_env)
assert helper.wait() == 0
record = {"cwd": os.getcwd(), "args": args, "id": session_id, "pid": os.getpid(), "daemon_pid": helper.pid}
(base / f"codex-{name}.json").write_text(json.dumps(record))
(base / ("rex-ready-codex-" + name)).write_text(str(os.getpid()))
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
while True:
    signal.pause()
`, se.base, codexHome, testFleetBin))

	repo := filepath.Join(se.base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	backend, err := Start(StartOpts{
		Harness: "codex", Name: "remote-rex", Directory: repo, UseRex: true,
		Policy: PolicyAuto, Prompt: "fix it", Stdout: &out, Stderr: &errBuf,
	})
	if err != nil || backend != "rex" {
		t.Fatalf("codex Rex Start with --remote failed: backend=%q err=%v stderr=%s", backend, err, errBuf.String())
	}
	_ = se.waitRexReady("codex", "remote-rex", 0)
	rec := se.readRecord("codex", "remote-rex")
	if !slices.Contains(rec.Args, "--remote") || !slices.Contains(rec.Args, "unix://") {
		t.Fatalf("expected --remote unix:// in codex args, got %v", rec.Args)
	}
	st, ok := readTrackedStateFile(filepath.Join(rexStateDir(HarnessCodex), "remote-rex.json"))
	if !ok || st.ID != rec.ID || st.PID != strconv.Itoa(rec.PID) {
		t.Fatalf("expected Rex state synced with TUI PID %d and ID %s, got ok=%v st=%+v", rec.PID, rec.ID, ok, st)
	}
	// Codex archive notifications carry only the thread ID. A same-named
	// tmux session must survive when the thread belongs to Rex.
	if _, err := tmuxCmd("new-session", "-d", "-s", "codex-remote-rex", "sleep 60"); err != nil {
		t.Fatal(err)
	}
	if err := KillAgent(KillTarget{Harness: HarnessCodex, FullRawID: rec.ID}, &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if !tmuxHasSession("=codex-remote-rex") {
		t.Fatal("archive killed a same-named tmux session")
	}
	if _, statErr := os.Stat(codexBindingPath("remote-rex")); !os.IsNotExist(statErr) {
		t.Fatalf("expected binding cleaned up on archive, got err=%v", statErr)
	}
}
