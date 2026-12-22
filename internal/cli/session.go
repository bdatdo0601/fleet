package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/session"
)

func sessionUsageText() string {
	return `usage: fleet session <setup|claude|agy|codex> [command] [options]

Setup:
  fleet session setup [--check] [--install] [--tmux-only] [--yes]
  fleet session <claude|agy|codex> setup [--check] [--install] [--tmux-only] [--yes]

Session commands (for <claude|agy|codex>, alias antigravity -> agy):
  start [--rex|--tmux] [--worktree|--no-worktree] [--model MODEL] [--policy auto|bypass|safe] NAME DIRECTORY
  start-attach [--rex|--tmux] [--worktree|--no-worktree] [--model MODEL] [--policy auto|bypass|safe] NAME DIRECTORY
  start-task [--rex|--tmux] [--worktree|--no-worktree] [--model MODEL] [--policy safe|auto|bypass] NAME DIRECTORY   (reads multiline prompt from stdin)
  resume [--rex|--tmux] [--model MODEL] [--policy auto|bypass|safe] NAME DIRECTORY SESSION_ID
  attach NAME
  list
  kill NAME
  kill-all
  upgrade

Defaults: agy submits to the Antigravity desktop app (use --rex, --tmux, or --worktree for CLI sessions);
claude and codex default to Rex (with --tmux optional). --model applies to agy app sessions.
Set FLEET_SESSION_WORKTREE=1 to isolate CLI sessions started from a primary checkout into ~/worktrees/<repo>/<NAME>.
`
}

func runSessionSetup(harness string, args []string, cio *IO) error {
	fs := flag.NewFlagSet("session setup", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "check prerequisites without installing")
	install := fs.Bool("install", false, "install missing prerequisites without prompting")
	yes := fs.Bool("yes", false, "accept confirmation prompts")
	tmuxOnly := fs.Bool("tmux-only", false, "skip optional Rex checks")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	return session.Setup(session.SetupOpts{
		Harness:   harness,
		CheckOnly: *checkOnly,
		Install:   *install,
		Yes:       *yes,
		TmuxOnly:  *tmuxOnly,
		Stdin:     cio.Stdin,
		Stdout:    cio.Stdout,
		Stderr:    cio.Stderr,
	})
}

type parsedSessionArgs struct {
	useRex     bool
	useTmux    bool
	worktree   bool
	noWorktree bool
	model      string
	policyRaw  string
	promptFile string
	positional []string
}

func parseValueFlag(args []string, idx int, flagName, errMsg string) (string, int, bool, error) {
	a := args[idx]
	if a == flagName {
		if idx+1 >= len(args) {
			return "", idx, true, errors.New(errMsg)
		}
		return args[idx+1], idx + 1, true, nil
	}
	if val, ok := strings.CutPrefix(a, flagName+"="); ok {
		return val, idx, true, nil
	}
	return "", idx, false, nil
}

func parseSessionActionArgs(args []string) (parsedSessionArgs, error) {
	var out parsedSessionArgs
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--":
			out.positional = append(out.positional, args[i+1:]...)
			return out, nil
		case "--rex":
			out.useRex = true
		case "--tmux":
			out.useTmux = true
		case "--worktree":
			out.worktree = true
		case "--no-worktree":
			out.noWorktree = true
		case "-h", "--help", "help":
			return out, flag.ErrHelp
		default:
			if val, next, ok, err := parseValueFlag(args, i, "--model", "--model requires an argument"); ok {
				if err != nil {
					return out, err
				}
				out.model, i = val, next
			} else if val, next, ok, err := parseValueFlag(args, i, "--policy", "--policy requires an argument (auto|bypass|safe)"); ok {
				if err != nil {
					return out, err
				}
				out.policyRaw, i = val, next
			} else if val, next, ok, err := parseValueFlag(args, i, "--prompt-file", "--prompt-file requires a path"); ok {
				if err != nil {
					return out, err
				}
				out.promptFile, i = val, next
			} else {
				out.positional = append(out.positional, a)
			}
		}
	}
	if out.useRex && out.useTmux {
		return out, fmt.Errorf("--rex and --tmux cannot be combined")
	}
	if out.worktree && out.noWorktree {
		return out, fmt.Errorf("--worktree and --no-worktree cannot be combined")
	}
	return out, nil
}

func runSessionRexRun(harness string, pos []string, policyRaw, promptFile string, cio *IO) error {
	if len(pos) != 1 && len(pos) != 2 {
		return fmt.Errorf("usage: fleet session %s __rex-run NAME [RESUME_ID]", harness)
	}
	pol, err := session.ParsePolicy(policyRaw, session.PolicyAuto)
	if err != nil {
		return err
	}
	resumeID := ""
	if len(pos) == 2 {
		resumeID = pos[1]
	}
	onExit := func(info session.RexExitInfo) {
		if info.FleetKill || (info.RawID == "" && info.PID <= 0 && info.Name == "") {
			return
		}
		node.NotifyLocalRexSessionExited(info.Harness, info.Name, info.RawID, info.PID, info.RexSession, info.RexBlock, cio.Stderr)
	}
	return session.RunRexWrapper(harness, pos[0], resumeID, pol, promptFile, "", onExit, cio.Stdout, cio.Stderr)
}

func runSessionExecPrompt(harness string, args []string) error {
	sep := slices.Index(args, "--")
	if sep < 2 {
		return fmt.Errorf("usage: fleet session %s __exec-prompt BIN PROMPT_FILE -- ARGS", harness)
	}
	return session.ExecWithPrompt(harness, args[0], args[1], args[sep+1:])
}

func runSessionStartAction(harness, action string, pos []string, parsed parsedSessionArgs, cio *IO) error {
	switch action {
	case "start", "start-attach":
		if len(pos) != 2 {
			return fmt.Errorf("usage: fleet session %s %s [--rex|--tmux] [--model MODEL] [--policy auto|bypass|safe] NAME DIRECTORY", harness, action)
		}
		pol, pErr := session.ParsePolicy(parsed.policyRaw, session.PolicyAuto)
		if pErr != nil {
			return pErr
		}
		_, err := session.Start(session.StartOpts{
			Harness:    harness,
			Name:       pos[0],
			Directory:  pos[1],
			UseRex:     parsed.useRex,
			UseTmux:    parsed.useTmux,
			Worktree:   parsed.worktree,
			NoWorktree: parsed.noWorktree,
			Attach:     action == "start-attach",
			Model:      parsed.model,
			Policy:     pol,
			Stdout:     cio.Stdout,
			Stderr:     cio.Stderr,
		})
		return err
	case "start-task":
		if len(pos) != 2 {
			return fmt.Errorf("usage: fleet session %s start-task [--rex|--tmux] [--worktree|--no-worktree] [--model MODEL] [--policy safe|auto|bypass] NAME DIRECTORY", harness)
		}
		pol, pErr := session.ParsePolicy(parsed.policyRaw, session.PolicySafe)
		if pErr != nil {
			return pErr
		}
		promptBytes, rErr := io.ReadAll(cio.Stdin)
		if rErr != nil {
			return rErr
		}
		prompt := strings.TrimSpace(string(promptBytes))
		if prompt == "" {
			return fmt.Errorf("start-task requires a non-empty prompt on stdin")
		}
		_, err := session.Start(session.StartOpts{
			Harness:    harness,
			Name:       pos[0],
			Directory:  pos[1],
			UseRex:     parsed.useRex,
			UseTmux:    parsed.useTmux,
			Worktree:   parsed.worktree,
			NoWorktree: parsed.noWorktree,
			Model:      parsed.model,
			Policy:     pol,
			Prompt:     prompt,
			Stdout:     cio.Stdout,
			Stderr:     cio.Stderr,
		})
		return err
	case "resume":
		if len(pos) != 3 {
			return fmt.Errorf("usage: fleet session %s resume [--rex|--tmux] [--model MODEL] [--policy auto|bypass|safe] NAME DIRECTORY SESSION_ID", harness)
		}
		pol, pErr := session.ParsePolicy(parsed.policyRaw, session.PolicyAuto)
		if pErr != nil {
			return pErr
		}
		_, err := session.Start(session.StartOpts{
			Harness:   harness,
			Name:      pos[0],
			Directory: pos[1],
			UseRex:    parsed.useRex,
			UseTmux:   parsed.useTmux,
			ResumeID:  pos[2],
			Model:     parsed.model,
			Policy:    pol,
			Stdout:    cio.Stdout,
			Stderr:    cio.Stderr,
		})
		return err
	default:
		return fmt.Errorf("unknown session action %q", action)
	}
}

func dispatchSessionAction(harness, action string, pos []string, parsed parsedSessionArgs, cio *IO) error {
	switch action {
	case "start", "start-attach", "start-task", "resume":
		return runSessionStartAction(harness, action, pos, parsed, cio)
	case "attach":
		if len(pos) != 1 {
			return fmt.Errorf("usage: fleet session %s attach NAME", harness)
		}
		return session.Attach(harness, pos[0], cio.Stderr)
	case "list":
		if len(pos) != 0 {
			return fmt.Errorf("usage: fleet session %s list", harness)
		}
		return session.List(harness, cio.Stdout)
	case "kill":
		return runSessionKill(harness, pos, cio)
	case "kill-all":
		return runSessionKillAll(harness, pos, cio)
	case "upgrade":
		if len(pos) != 0 {
			return fmt.Errorf("usage: fleet session %s upgrade", harness)
		}
		return session.Upgrade(harness, "", cio.Stdout, cio.Stderr)
	case "__rex-run":
		return runSessionRexRun(harness, pos, parsed.policyRaw, parsed.promptFile, cio)
	case "__hook":
		if len(pos) != 0 {
			return fmt.Errorf("usage: fleet session %s __hook", harness)
		}
		return session.HandleHook(harness, cio.Stdin, cio.Stdout)
	default:
		return fmt.Errorf("unknown session action %q\n\n%s", action, sessionUsageText())
	}
}

func runSessionKill(harness string, pos []string, cio *IO) error {
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet session %s kill NAME", harness)
	}
	var ids []string
	if harness == session.HarnessCodex && session.ValidateName(pos[0]) == nil {
		if b, ok := session.LookupCodexBindingByName(pos[0]); ok {
			ids = []string{b.RawID}
		}
	}
	var claudeIDs []string
	if harness == session.HarnessClaude {
		claudeIDs = session.ManagedClaudeSessionIDs(pos[0])
	}
	if err := session.Kill(harness, pos[0], cio.Stdout); err != nil {
		return err
	}
	node.ArchiveLocalCodexThreads(ids, cio.Stderr)
	archiveCLIClaudeSessions(claudeIDs, cio.Stderr)
	return nil
}

func runSessionKillAll(harness string, pos []string, cio *IO) error {
	if len(pos) != 0 {
		return fmt.Errorf("usage: fleet session %s kill-all", harness)
	}
	var ids []string
	if harness == session.HarnessCodex {
		ids = session.ManagedCodexThreadIDs()
	}
	var claudeIDs []string
	if harness == session.HarnessClaude {
		claudeIDs = session.ManagedClaudeSessionIDs("")
	}
	if err := session.KillAll(harness, cio.Stdout, cio.Stderr); err != nil {
		return err
	}
	node.ArchiveLocalCodexThreads(ids, cio.Stderr)
	archiveCLIClaudeSessions(claudeIDs, cio.Stderr)
	return nil
}

func archiveCLIClaudeSessions(ids []string, stderr io.Writer) {
	for _, id := range ids {
		if err := session.ArchiveClaudeTranscript(id, ""); err != nil {
			_, _ = fmt.Fprintf(stderr, "fleet: cannot archive Claude session %s: %v\n", id, err)
		}
	}
}

func validateSessionActionFlags(action string, parsed parsedSessionArgs) error {
	switch action {
	case "start", "start-attach", "start-task":
		return nil
	case "resume":
		if parsed.worktree || parsed.noWorktree {
			return fmt.Errorf("--worktree and --no-worktree are only valid with start, start-attach, or start-task\n\n%s", sessionUsageText())
		}
		return nil
	default:
		if parsed.useRex || parsed.useTmux || parsed.model != "" {
			return fmt.Errorf("--rex, --tmux, and --model are only valid with start, start-attach, start-task, or resume\n\n%s", sessionUsageText())
		}
		if parsed.worktree || parsed.noWorktree {
			return fmt.Errorf("--worktree and --no-worktree are only valid with start, start-attach, or start-task\n\n%s", sessionUsageText())
		}
		return nil
	}
}

func cmdSession(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = io.WriteString(cio.Stdout, sessionUsageText())
		return nil
	}
	if args[0] == "setup" {
		return runSessionSetup("", args[1:], cio)
	}
	harness, ok := session.NormalizeHarness(args[0])
	if !ok {
		return fmt.Errorf("unknown session target %q\n\n%s", args[0], sessionUsageText())
	}

	rest := args[1:]
	if len(rest) > 0 && rest[0] == "setup" {
		return runSessionSetup(harness, rest[1:], cio)
	}
	if len(rest) > 0 && rest[0] == "__exec-prompt" {
		return runSessionExecPrompt(harness, rest[1:])
	}

	parsed, err := parseSessionActionArgs(rest)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(cio.Stdout, sessionUsageText())
			return nil
		}
		return err
	}
	action := "list"
	pos := parsed.positional
	if len(pos) > 0 {
		action = pos[0]
		pos = pos[1:]
	}

	if err := validateSessionActionFlags(action, parsed); err != nil {
		return err
	}
	return dispatchSessionAction(harness, action, pos, parsed, cio)
}
