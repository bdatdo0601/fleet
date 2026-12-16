package node

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

const bgProcScanTimeout = 2 * time.Second

func findBackgroundChildProcesses(ctx context.Context, parentPID int) []string {
	if parentPID <= 1 {
		return nil
	}
	cCtx, cancel := context.WithTimeout(ctx, bgProcScanTimeout)
	defer cancel()
	out, err := exec.CommandContext(cCtx, "ps", "-eo", "pid=,ppid=,pgid=,stat=,args=").Output()
	if err != nil {
		return nil
	}
	return parseBackgroundChildren(string(out), parentPID)
}

type psProc struct {
	pid  int
	ppid int
	pgid int
	stat string
	args string
}

func parsePSLine(line string) (psProc, bool) {
	fields := strings.Fields(line)
	if len(fields) < 5 {
		return psProc{}, false
	}
	pid, err1 := strconv.Atoi(fields[0])
	ppid, err2 := strconv.Atoi(fields[1])
	pgid, err3 := strconv.Atoi(fields[2])
	if err1 != nil || err2 != nil || err3 != nil || pid <= 0 {
		return psProc{}, false
	}
	// Find start of args (the 5th whitespace-separated token) in the original line
	// so spacing inside commands is preserved for eval extraction.
	idx := 0
	for range 4 {
		for idx < len(line) && (line[idx] == ' ' || line[idx] == '\t') {
			idx++
		}
		for idx < len(line) && line[idx] != ' ' && line[idx] != '\t' {
			idx++
		}
	}
	for idx < len(line) && (line[idx] == ' ' || line[idx] == '\t') {
		idx++
	}
	args := strings.TrimSpace(line[idx:])
	if args == "" {
		return psProc{}, false
	}
	return psProc{pid: pid, ppid: ppid, pgid: pgid, stat: fields[3], args: args}, true
}

func isMCPToken(tok string) bool {
	base := strings.ToLower(filepath.Base(tok))
	// Strip npm scope/version suffixes like @playwright/mcp@0.0.86 or chrome-devtools-mcp@latest.
	if at := strings.LastIndex(base, "@"); at > 0 {
		base = base[:at]
	}
	return strings.HasSuffix(base, "-mcp") ||
		strings.HasSuffix(base, "_mcp") ||
		strings.HasSuffix(base, "mcp-server") ||
		strings.HasSuffix(base, "mcp_server") ||
		base == "mcp"
}

func isIgnoredBackgroundChild(args string) bool {
	lower := strings.ToLower(args)
	if strings.Contains(lower, "agent-hook") ||
		strings.Contains(lower, "fleet session") ||
		strings.Contains(lower, "statusline") ||
		strings.Contains(lower, "mcp bridge") ||
		strings.Contains(lower, "mcp serve") ||
		(strings.Contains(lower, "exec 3<&0;") && strings.Contains(lower, "watcher=$!")) {
		return true
	}
	tokens := strings.Fields(args)
	if len(tokens) == 0 {
		return true
	}
	switch strings.ToLower(filepath.Base(tokens[0])) {
	case "caffeinate", "node_repl", "codex-code-mode-host":
		return true
	}
	for _, tok := range tokens {
		if strings.HasPrefix(tok, "-") {
			continue
		}
		if isMCPToken(tok) {
			return true
		}
	}
	return false
}

func summarizeBackgroundChild(args string) string {
	s := strings.TrimSpace(args)
	// Claude wraps background bash commands in `/bin/zsh -c ... && eval '...' < /dev/null && pwd -P >| ...`.
	if _, after, ok := strings.Cut(s, "&& eval '"); ok {
		if inner, _, ok2 := strings.Cut(after, "' < /dev/null"); ok2 {
			s = inner
		} else {
			s = after
		}
	}
	collapsed := strings.Join(strings.Fields(s), " ")
	return agents.TruncateRunes(collapsed, 120)
}

func parseBackgroundChildren(psOutput string, parentPID int) []string {
	if parentPID <= 1 {
		return nil
	}
	var procs []psProc
	parentPGID := -1
	for line := range strings.SplitSeq(psOutput, "\n") {
		p, ok := parsePSLine(line)
		if !ok {
			continue
		}
		if p.pid == parentPID {
			parentPGID = p.pgid
		}
		procs = append(procs, p)
	}
	if parentPGID < 0 {
		return nil
	}
	var out []string
	for _, p := range procs {
		if p.ppid != parentPID || strings.Contains(p.stat, "Z") || p.pgid == parentPGID {
			continue
		}
		if isIgnoredBackgroundChild(p.args) {
			continue
		}
		if summary := summarizeBackgroundChild(p.args); summary != "" {
			out = append(out, summary)
		}
	}
	return out
}

func (d *Daemon) checkBackgroundProcesses(ctx context.Context, harness string, pid *int) []string {
	if (harness != "claude" && harness != "codex") || pid == nil || *pid <= 1 {
		return nil
	}
	if d.opts.CheckBgProcsFn != nil {
		return d.opts.CheckBgProcsFn(harness, *pid)
	}
	return findBackgroundChildProcesses(ctx, *pid)
}

func buildWaitingProcessAction(subagents map[string]string, bgProcs []string, event string) map[string]string {
	var parts []string
	if n := len(subagents); n > 0 {
		types := make([]string, 0, n)
		for _, typ := range subagents {
			if t := strings.TrimSpace(typ); t != "" {
				types = append(types, t)
			}
		}
		slices.Sort(types)
		label := "background subagent"
		if n > 1 {
			label = "background subagents"
		}
		desc := fmt.Sprintf("%d %s", n, label)
		if len(types) > 0 {
			desc += " (" + agents.TruncateRunes(strings.Join(types, ", "), 120) + ")"
		}
		parts = append(parts, desc)
	}
	if n := len(bgProcs); n > 0 {
		label := "background process"
		if n > 1 {
			label = "background processes"
		}
		parts = append(parts, fmt.Sprintf("%d %s: %s", n, label, agents.TruncateRunes(bgProcs[0], 120)))
	}
	detail := strings.Join(parts, "; ")
	if detail == "" {
		detail = "Waiting on background process"
	}
	return map[string]string{
		"kind":   "process",
		"detail": agents.TruncateRunes(detail, 400),
		"event":  event,
	}
}
