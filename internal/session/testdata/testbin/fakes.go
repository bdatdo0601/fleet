package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func fakeUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func writeJSONFile(path string, v any) {
	b, _ := json.Marshal(v)
	_ = os.WriteFile(path, b, 0o644)
}

func readJSONFile(path string, v any) {
	b, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(b, v)
	}
}

func isStdinTTY() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

func argAfter(args []string, flag string) string {
	idx := slices.Index(args, flag)
	if idx >= 0 && idx+1 < len(args) {
		return args[idx+1]
	}
	return ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func signalReadyAndWait(base, kind, name string) int {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	if os.Getenv("FLEET_SESSION_TARGET") == "tmux" && os.Getenv("REX_SESSION") == "" {
		_ = exec.Command("tmux", "wait-for", "-S", "ready-"+kind+"-"+name).Run()
	} else if kind == "claude" || os.Getenv("FLEET_SESSION_TARGET") != "tmux" {
		_ = os.WriteFile(filepath.Join(base, "rex-ready-"+kind+"-"+name), []byte(strconv.Itoa(os.Getpid())), 0o644)
	}
	<-ch
	return 0
}

func runHookShell(cmdStr string, payload map[string]any) (string, error) {
	b, _ := json.Marshal(payload)
	cmd := exec.Command("sh", "-c", cmdStr)
	cmd.Stdin = strings.NewReader(string(b))
	out, err := cmd.Output()
	return string(out), err
}

func runFakeClaude(args []string) int {
	if len(args) < 1 {
		return 2
	}
	base := args[0]
	cliArgs := args[1:]
	name := argAfter(cliArgs, "--remote-control")
	resumeID := argAfter(cliArgs, "--resume")
	sessionID := resumeID
	if sessionID == "" {
		sessionID = fakeUUID()
	}
	transcript := filepath.Join(base, sessionID+".jsonl")
	if resumeID != "" && (!fileExists(transcript) || os.Getenv("FAKE_RESUME_FAIL") != "") {
		return 1
	}
	_ = os.WriteFile(transcript, nil, 0o644)
	cwd, _ := os.Getwd()
	if settingsRaw := argAfter(cliArgs, "--settings"); settingsRaw != "" {
		var settings struct {
			Hooks map[string][]struct {
				Hooks []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"hooks"`
		}
		if json.Unmarshal([]byte(settingsRaw), &settings) == nil &&
			len(settings.Hooks["SessionStart"]) > 0 &&
			len(settings.Hooks["SessionStart"][0].Hooks) > 0 {
			hookCmd := settings.Hooks["SessionStart"][0].Hooks[0].Command
			if _, err := runHookShell(hookCmd, map[string]any{
				"session_id":      sessionID,
				"cwd":             cwd,
				"transcript_path": transcript,
			}); err != nil {
				return 1
			}
		}
	}
	writeJSONFile(filepath.Join(base, "claude-"+name+".json"), map[string]any{
		"cwd":  cwd,
		"args": cliArgs,
		"tty":  isStdinTTY(),
		"id":   sessionID,
		"pid":  os.Getpid(),
	})
	return signalReadyAndWait(base, "claude", name)
}

func runFakeAgy(args []string) int {
	if len(args) < 1 {
		return 2
	}
	base := args[0]
	cliArgs := args[1:]
	if len(cliArgs) == 1 && cliArgs[0] == "update" {
		writeJSONFile(filepath.Join(base, "agy-update.json"), map[string]any{"args": cliArgs})
		return 0
	}
	resumeID := argAfter(cliArgs, "--conversation")
	isResume := resumeID != ""
	sessionID := resumeID
	if !isResume {
		sessionID = fakeUUID()
	}
	transcript := filepath.Join(base, sessionID+".jsonl")
	if isResume && (!fileExists(transcript) || os.Getenv("FAKE_RESUME_FAIL") != "") {
		return 1
	}
	cwd, _ := os.Getwd()
	if !isResume && os.Getenv("FAKE_SKIP_SESSION_START") == "" {
		if !fireFakeAgyHooks(sessionID, cwd, transcript) {
			return 1
		}
	}
	name := firstNonEmpty(os.Getenv("FLEET_SESSION_NAME"), os.Getenv("AGY_SESSION_NAME"), "unnamed")
	writeJSONFile(filepath.Join(base, "agy-"+name+".json"), map[string]any{
		"cwd":  cwd,
		"args": cliArgs,
		"tty":  isStdinTTY(),
		"id":   sessionID,
		"pid":  os.Getpid(),
	})
	return signalReadyAndWait(base, "agy", name)
}

func fireFakeAgyHooks(sessionID, cwd, transcript string) bool {
	hooksPath := os.Getenv("AGY_HOOKS_FILE")
	if hooksPath == "" {
		home, _ := os.UserHomeDir()
		hooksPath = filepath.Join(home, ".gemini/config/hooks.json")
	}
	_ = os.WriteFile(transcript, nil, 0o644)
	var data map[string]struct {
		SessionStart []struct {
			Command string `json:"command"`
		} `json:"SessionStart"`
	}
	readJSONFile(hooksPath, &data)
	for _, h := range data["agy-session"].SessionStart {
		out, err := runHookShell(h.Command, map[string]any{
			"conversationId": sessionID,
			"workspacePaths": []string{cwd},
			"cwd":            cwd,
			"transcriptPath": transcript,
		})
		if err != nil || !json.Valid([]byte(out)) {
			return false
		}
	}
	return true
}

func runFakeCodex(args []string) int {
	if len(args) < 2 {
		return 2
	}
	base, fleetBin := args[0], args[1]
	cliArgs := args[2:]
	if len(cliArgs) == 1 && cliArgs[0] == "--help" {
		fmt.Println("Usage: codex [OPTIONS]\n  --dangerously-bypass-hook-trust")
		return 0
	}
	if len(cliArgs) >= 2 && cliArgs[0] == "remote-control" && cliArgs[1] == "start" {
		writeJSONFile(filepath.Join(base, "codex-rc.json"), map[string]any{"args": cliArgs})
		return 0
	}
	if len(cliArgs) == 1 && cliArgs[0] == "update" {
		writeJSONFile(filepath.Join(base, "codex-update.json"), map[string]any{"args": cliArgs})
		return 0
	}
	sessionID := fakeUUID()
	if len(cliArgs) > 0 && cliArgs[0] == "resume" {
		for _, a := range cliArgs[1:] {
			if !strings.HasPrefix(a, "-") {
				sessionID = a
				break
			}
		}
	}
	cwd, _ := os.Getwd()
	transcript := filepath.Join(base, sessionID+".jsonl")
	name := firstNonEmpty(os.Getenv("FLEET_SESSION_NAME"), "unnamed")
	if os.Getenv("FAKE_SKIP_SESSION_START") == "" {
		_ = os.WriteFile(transcript, nil, 0o644)
		payload, _ := json.Marshal(map[string]any{
			"session_id":      sessionID,
			"cwd":             cwd,
			"transcript_path": transcript,
		})
		cmd := exec.Command(fleetBin, "session", "codex", "__hook")
		cmd.Stdin = strings.NewReader(string(payload))
		if err := cmd.Run(); err != nil {
			return 1
		}
	}
	writeJSONFile(filepath.Join(base, "codex-"+name+".json"), map[string]any{
		"cwd":  cwd,
		"args": cliArgs,
		"tty":  isStdinTTY(),
		"id":   sessionID,
		"pid":  os.Getpid(),
	})
	return signalReadyAndWait(base, "codex", name)
}

func runFakeBrew(args []string) int {
	if len(args) < 1 {
		return 2
	}
	base := args[0]
	cliArgs := args[1:]
	if len(cliArgs) == 1 && cliArgs[0] == "--prefix" {
		fmt.Println(base)
		return 0
	}
	if len(cliArgs) >= 2 && cliArgs[0] == "list" && cliArgs[1] == "--cask" {
		return 0
	}
	writeJSONFile(filepath.Join(base, "brew.json"), map[string]any{"args": cliArgs})
	return 0
}

type fakeRexSess struct {
	Label     string `json:"label"`
	SessionID string `json:"session_id"`
	BlockID   string `json:"block_id"`
	PID       int    `json:"pid"`
	CWD       string `json:"cwd"`
}

func stripRexAutostart(args []string) []string {
	for len(args) > 0 {
		switch {
		case strings.HasPrefix(args[0], "--autostart="):
			args = args[1:]
		case args[0] == "--autostart" && len(args) > 1:
			args = args[2:]
		default:
			return args
		}
	}
	return args
}

func runFakeRex(args []string) int {
	if len(args) < 1 {
		return 2
	}
	rexDir := args[0]
	cliArgs := stripRexAutostart(args[1:])
	if len(cliArgs) == 0 {
		return 1
	}
	sessionsFile := filepath.Join(rexDir, "sessions.json")
	actionsFile := filepath.Join(rexDir, "actions.json")
	switch cliArgs[0] {
	case "ls":
		if len(cliArgs) == 2 && cliArgs[1] == "--json" {
			return fakeRexLS(sessionsFile)
		}
	case "client":
		if len(cliArgs) == 3 && cliArgs[1] == "ls" && cliArgs[2] == "--json" {
			var clients []any
			readJSONFile(filepath.Join(rexDir, "clients.json"), &clients)
			b, _ := json.Marshal(map[string]any{"clients": clients})
			fmt.Println(string(b))
			return 0
		}
	case "-C":
		var acts []any
		readJSONFile(actionsFile, &acts)
		acts = append(acts, map[string]any{"client": cliArgs[1], "args": cliArgs[2:]})
		writeJSONFile(actionsFile, acts)
		fmt.Println("ok")
		return 0
	case "new":
		return fakeRexNew(rexDir, sessionsFile, cliArgs)
	case "split":
		var acts []any
		readJSONFile(actionsFile, &acts)
		acts = append(acts, map[string]any{"split": cliArgs})
		writeJSONFile(actionsFile, acts)
		return 0
	case "capture":
		if sid := argAfter(cliArgs, "-s"); sid != "" {
			if data, err := os.ReadFile(filepath.Join(rexDir, sid+".log")); err == nil {
				_, _ = os.Stdout.Write(data)
			}
		}
		return 0
	case "kill":
		if len(cliArgs) >= 2 {
			return fakeRexKill(sessionsFile, cliArgs[1])
		}
	}
	return 1
}

func fakeRexLS(sessionsFile string) int {
	var all, alive []fakeRexSess
	readJSONFile(sessionsFile, &all)
	out := make([]map[string]string, 0, len(all))
	for _, s := range all {
		if syscall.Kill(s.PID, 0) == nil {
			alive = append(alive, s)
			out = append(out, map[string]string{"label": s.Label, "session_id": s.SessionID})
		}
	}
	writeJSONFile(sessionsFile, alive)
	b, _ := json.Marshal(map[string]any{"sessions": out})
	fmt.Println(string(b))
	return 0
}

func fakeRexNew(rexDir, sessionsFile string, cliArgs []string) int {
	label := cliArgs[1]
	cwd := argAfter(cliArgs, "-c")
	sep := slices.Index(cliArgs, "--")
	if sep < 0 || sep+1 >= len(cliArgs) {
		return 1
	}
	cmdArgs := cliArgs[sep+1:]
	var idBytes [4]byte
	_, _ = rand.Read(idBytes[:])
	sid := "rex-" + hex.EncodeToString(idBytes[:])
	_, _ = rand.Read(idBytes[:])
	bid := "blk-" + hex.EncodeToString(idBytes[:])
	logFile, err := os.OpenFile(filepath.Join(rexDir, sid+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 1
	}
	cmd := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "REX_SESSION="+sid, "REX_BLOCK="+bid)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return 1
	}
	pid := cmd.Process.Pid
	_ = logFile.Close()
	_ = cmd.Process.Release()
	if pf, err := os.OpenFile(filepath.Join(rexDir, "pids.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		_, _ = fmt.Fprintf(pf, "%d\n", pid)
		_ = pf.Close()
	}
	var sessions []fakeRexSess
	readJSONFile(sessionsFile, &sessions)
	sessions = append(sessions, fakeRexSess{Label: label, SessionID: sid, BlockID: bid, PID: pid, CWD: cwd})
	writeJSONFile(sessionsFile, sessions)
	b, _ := json.Marshal(map[string]any{
		"session_id":      sid,
		"initial_windows": []map[string]any{{"block_ids": []string{bid}}},
	})
	fmt.Println(string(b))
	return 0
}

func fakeRexKill(sessionsFile, sid string) int {
	var all, kept []fakeRexSess
	readJSONFile(sessionsFile, &all)
	for _, s := range all {
		if s.SessionID != sid {
			kept = append(kept, s)
			continue
		}
		_ = syscall.Kill(-s.PID, syscall.SIGTERM)
		deadline := time.Now().Add(50 * time.Millisecond)
		for time.Now().Before(deadline) {
			if syscall.Kill(s.PID, 0) != nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if syscall.Kill(s.PID, 0) == nil {
			_ = syscall.Kill(-s.PID, syscall.SIGKILL)
		}
	}
	writeJSONFile(sessionsFile, kept)
	return 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
