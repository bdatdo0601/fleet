package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/session"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		os.Exit(2)
	}
	switch args[0] {
	case "session":
		if len(args) >= 2 {
			os.Exit(runSession(args[1], args[2:]))
		}
	case "agent-hook":
		os.Exit(runAgentHook(args[1:]))
	case "__fake-claude":
		os.Exit(runFakeClaude(args[1:]))
	case "__fake-agy":
		os.Exit(runFakeAgy(args[1:]))
	case "__fake-codex":
		os.Exit(runFakeCodex(args[1:]))
	case "__fake-brew":
		os.Exit(runFakeBrew(args[1:]))
	case "__fake-rex":
		os.Exit(runFakeRex(args[1:]))
	case "__fake-prov-brew":
		os.Exit(runFakeProvBrew(args[1:]))
	case "__fake-prov-tmux":
		os.Exit(runFakeProvTmux(args[1:]))
	case "__fake-prov-rex":
		os.Exit(runFakeProvRex(args[1:]))
	case "__fake-prov-self":
		os.Exit(runFakeProvSelf(args[1:]))
	}
	os.Exit(2)
}

func runSession(harness string, rest []string) int {
	if len(rest) == 0 {
		return 2
	}
	switch rest[0] {
	case "__hook":
		if err := session.HandleHook(harness, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "__exec-prompt":
		sep := slices.Index(rest[1:], "--")
		if sep < 2 {
			return 2
		}
		if err := session.ExecWithPrompt(harness, rest[1], rest[2], rest[1+sep+1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "__rex-run":
		return runRexRun(harness, rest[1:])
	default:
		return 2
	}
}

func runRexRun(harness string, args []string) int {
	var policyRaw, promptFile string
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "--policy="):
			policyRaw = strings.TrimPrefix(a, "--policy=")
		case a == "--policy" && i+1 < len(args):
			i++
			policyRaw = args[i]
		case strings.HasPrefix(a, "--prompt-file="):
			promptFile = strings.TrimPrefix(a, "--prompt-file=")
		case a == "--prompt-file" && i+1 < len(args):
			i++
			promptFile = args[i]
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case !strings.HasPrefix(a, "-"):
			pos = append(pos, a)
		}
	}
	if len(pos) != 1 && len(pos) != 2 {
		return 2
	}
	pol, err := session.ParsePolicy(policyRaw, session.PolicyAuto)
	if err != nil {
		return 2
	}
	resumeID := ""
	if len(pos) == 2 {
		resumeID = pos[1]
	}
	if err := session.RunRexWrapper(harness, pos[0], resumeID, pol, promptFile, "", nil, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func runAgentHook(args []string) int {
	fs := flag.NewFlagSet("agent-hook", flag.ContinueOnError)
	harness := fs.String("harness", "", "")
	_ = fs.Parse(args)
	if *harness != session.HarnessCodex {
		return 2
	}
	raw, _ := io.ReadAll(os.Stdin)
	var in struct {
		Event      string `json:"hook_event_name"`
		SessionID  string `json:"session_id"`
		CWD        string `json:"cwd"`
		Transcript string `json:"transcript_path"`
	}
	_ = json.Unmarshal(raw, &in)
	if session.IsCodexAppServerPID(os.Getppid()) {
		_, _ = session.ResolveCodexHookContext(in.SessionID, in.CWD, in.Transcript)
	}
	_, _ = io.WriteString(os.Stdout, "{}\n")
	return 0
}
