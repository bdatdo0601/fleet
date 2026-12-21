package node

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
)

// RunCaptureCmdFn executes an external command and returns (stdout, stderr, exitCode).
type RunCaptureCmdFn func(ctx context.Context, cmd []string) (stdout, stderr string, exitCode int)

type ptyTarget struct {
	backend string // "rex" | "tmux"
	session string
	block   string
	pane    string
}

func (t ptyTarget) valid() bool {
	if t.backend == agents.BackendRex {
		return t.session != "" || t.block != ""
	}
	if t.backend == agents.BackendTmux {
		return t.pane != ""
	}
	return false
}

func (t ptyTarget) via() string {
	if t.backend == agents.BackendTmux {
		return "tmux_pty"
	}
	return "rex_pty"
}

func readRexBlockFromState(harness, name string) string {
	if name == "" {
		return ""
	}
	spec, err := session.GetSpec(harness)
	if err != nil {
		return ""
	}
	pidPath := filepath.Join(paths.SessionStateDir(spec.Name), "rex", name+".pid")
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(raw))
	if len(fields) >= 2 {
		return fields[1]
	}
	return ""
}

func resolvePTYTarget(ts *trackedSession) (ptyTarget, bool) {
	if ts == nil {
		return ptyTarget{}, false
	}
	if ts.backend == agents.BackendStandalone || ts.backend == agents.BackendApp {
		return ptyTarget{}, false
	}
	if ts.backend == agents.BackendTmux || ts.tmuxPane != "" {
		pane := strings.TrimSpace(ts.tmuxPane)
		if pane == "" && ts.name != "" {
			if spec, err := session.GetSpec(ts.harness); err == nil {
				pane = "=" + spec.Prefix + ts.name
			}
		}
		tgt := ptyTarget{backend: agents.BackendTmux, pane: pane}
		return tgt, tgt.valid()
	}
	if ts.rexSession != "" || ts.rexBlock != "" {
		tgt := ptyTarget{backend: agents.BackendRex, session: ts.rexSession, block: ts.rexBlock}
		return tgt, tgt.valid()
	}
	if ts.backend == agents.BackendRex && ts.name != "" {
		if spec, err := session.GetSpec(ts.harness); err == nil {
			blk := readRexBlockFromState(ts.harness, ts.name)
			if blk != "" {
				return ptyTarget{backend: agents.BackendRex, session: spec.Prefix + ts.name, block: blk}, true
			}
		}
	}
	return ptyTarget{}, false
}

func (d *Daemon) runCaptureCmd(ctx context.Context, cmd []string) (stdout, stderr string, rc int) {
	if d.opts.RunCaptureCmdFn != nil {
		return d.opts.RunCaptureCmdFn(ctx, cmd)
	}
	runCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	c := exec.CommandContext(runCtx, resolveCommandBinary(cmd[0]), cmd[1:]...)
	var outBuf, errBuf bytes.Buffer
	c.Stdout = &outBuf
	c.Stderr = &errBuf
	if err := c.Run(); err != nil {
		exitCode := 1
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			exitCode = exitErr.ExitCode()
		}
		return strings.TrimSpace(outBuf.String()), cmp.Or(strings.TrimSpace(errBuf.String()), err.Error()), exitCode
	}
	return strings.TrimSpace(outBuf.String()), strings.TrimSpace(errBuf.String()), 0
}

func rexScopeFlags(tgt ptyTarget) []string {
	var flags []string
	if tgt.session != "" {
		flags = append(flags, "-s", tgt.session)
	}
	if tgt.block != "" {
		flags = append(flags, "-b", tgt.block)
	}
	return flags
}

func tailLines(s string, maxLines int) string {
	if maxLines <= 0 || s == "" {
		return strings.TrimSpace(s)
	}
	lines := strings.Split(strings.TrimRight(s, "\r\n"), "\n")
	if len(lines) <= maxLines {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(strings.Join(lines[len(lines)-maxLines:], "\n"))
}

func (d *Daemon) capturePTYLines(ctx context.Context, tgt ptyTarget, maxLines int) (string, error) {
	var cmd []string
	switch tgt.backend {
	case agents.BackendRex:
		cmd = append([]string{"rex", "capture", "--trim"}, rexScopeFlags(tgt)...)
	case agents.BackendTmux:
		cmd = []string{"tmux", "capture-pane", "-t", tgt.pane, "-p", "-S", fmt.Sprintf("-%d", maxLines)}
	default:
		return "", fmt.Errorf("unsupported PTY backend %q", tgt.backend)
	}
	stdout, stderr, rc := d.runCaptureCmd(ctx, cmd)
	if rc != 0 {
		return "", fmt.Errorf("%s capture exited %d: %s", tgt.backend, rc, cmp.Or(stderr, "unknown error"))
	}
	return tailLines(stdout, maxLines), nil
}

func (d *Daemon) capturePTYTail(ctx context.Context, tgt ptyTarget) (string, error) {
	return d.capturePTYLines(ctx, tgt, 40)
}

func (d *Daemon) capturePTYRemoteScan(ctx context.Context, tgt ptyTarget) (string, error) {
	return d.capturePTYLines(ctx, tgt, 200)
}

var (
	ansiEscapeRE           = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)
	claudeRemoteURLRE      = regexp.MustCompile(`https://claude\.ai/code/session_[A-Za-z0-9_-]+`)
	antigravityRemoteURLRE = regexp.MustCompile(`https://antigravity\.google(?:\.com)?/(?:r|remote)/[A-Za-z0-9._~/%-]+(?:\?[A-Za-z0-9._~%&=+-]+)?`)
)

func extractClaudeRemoteURL(raw string) string {
	if raw == "" {
		return ""
	}
	clean := ansiEscapeRE.ReplaceAllString(raw, "")
	return claudeRemoteURLRE.FindString(clean)
}

func extractAntigravityRemoteURL(raw, conversationID string) string {
	if raw == "" {
		return ""
	}
	clean := ansiEscapeRE.ReplaceAllString(raw, "")
	match := antigravityRemoteURLRE.FindString(clean)
	if match == "" {
		return ""
	}
	match = strings.TrimRight(match, ".,);]")
	return session.NormalizeAntigravityRemoteURL(match, conversationID)
}

func needsAntigravityRemoteURLProbe(remoteURL, rawID string) bool {
	trimmed := strings.TrimSpace(remoteURL)
	if trimmed == "" {
		return true
	}
	if session.ValidateUUID(strings.TrimSpace(rawID)) != nil {
		// Still normalize antigravity.google -> antigravity.google.com if needed.
		norm := session.NormalizeAntigravityRemoteURL(trimmed, "")
		return norm != "" && norm != trimmed
	}
	norm := session.NormalizeAntigravityRemoteURL(trimmed, strings.TrimSpace(rawID))
	return norm != "" && norm != trimmed
}

func (d *Daemon) fetchAgyRemoteControlInfo(ctx context.Context, lsAddr, csrfToken string) (session.AgyRemoteControlInfo, error) {
	if d.opts.FetchAgyRemoteControlInfoFn != nil {
		return d.opts.FetchAgyRemoteControlInfoFn(ctx, lsAddr, csrfToken)
	}
	return session.FetchAgyRemoteControlInfo(ctx, lsAddr, csrfToken)
}

func (d *Daemon) probeAntigravityAppRemoteURL(ctx context.Context, ts *trackedSession) string {
	discoverFn := d.opts.DiscoverAgyHubFn
	if discoverFn == nil {
		discoverFn = session.DiscoverAgyHubEnv
	}
	lsAddr, csrf, err := discoverFn()
	if (err != nil || strings.TrimSpace(lsAddr) == "") && strings.TrimSpace(ts.agyLSAddress) != "" {
		lsAddr = strings.TrimSpace(ts.agyLSAddress)
		csrf = strings.TrimSpace(ts.agyCSRFToken)
	}
	if strings.TrimSpace(lsAddr) != "" {
		info, rpcErr := d.fetchAgyRemoteControlInfo(ctx, lsAddr, csrf)
		if rpcErr == nil {
			if info.Enabled && strings.TrimSpace(info.InstanceID) != "" {
				return session.BuildAntigravityRemoteURL(info.CompanionOrigin, info.InstanceID, ts.rawID, info.EnterpriseMode)
			}
			return ""
		}
	}
	if uuid := session.ReadAgyAppInstallationUUID(); uuid != "" {
		return session.BuildAntigravityRemoteURL("https://antigravity.google.com", uuid+"-v2", ts.rawID, false)
	}
	return ""
}

func (d *Daemon) probeAntigravityCLIRemoteURL(ctx context.Context, ts *trackedSession) string {
	if strings.TrimSpace(ts.agyLSAddress) != "" {
		info, rpcErr := d.fetchAgyRemoteControlInfo(ctx, ts.agyLSAddress, ts.agyCSRFToken)
		if rpcErr == nil && info.Enabled && strings.TrimSpace(info.InstanceID) != "" {
			return session.BuildAntigravityRemoteURL(info.CompanionOrigin, info.InstanceID, ts.rawID, info.EnterpriseMode)
		}
	}
	if tgt, ok := resolvePTYTarget(ts); ok {
		if out, err := d.capturePTYRemoteScan(ctx, tgt); err == nil {
			return extractAntigravityRemoteURL(out, ts.rawID)
		}
	}
	return ""
}

func (d *Daemon) probeAntigravityRemoteURL(ctx context.Context, ts *trackedSession) string {
	if ts == nil || ts.harness != "antigravity" {
		return ""
	}
	if ts.remoteURL != "" {
		if upgraded := session.NormalizeAntigravityRemoteURL(ts.remoteURL, ts.rawID); upgraded != "" && upgraded != ts.remoteURL {
			return upgraded
		}
		return ""
	}
	switch ts.backend {
	case agents.BackendApp:
		return d.probeAntigravityAppRemoteURL(ctx, ts)
	case agents.BackendRex, agents.BackendTmux:
		return d.probeAntigravityCLIRemoteURL(ctx, ts)
	default:
		return ""
	}
}

func (d *Daemon) probeClaudeRemoteURL(ctx context.Context, ts *trackedSession) string {
	if ts == nil || ts.harness != "claude" || ts.remoteURL != "" {
		return ""
	}
	tgt, ok := resolvePTYTarget(ts)
	if !ok {
		return ""
	}
	out, err := d.capturePTYRemoteScan(ctx, tgt)
	if err != nil {
		return ""
	}
	return extractClaudeRemoteURL(out)
}

func (d *Daemon) sendPTYText(ctx context.Context, tgt ptyTarget, text string) error {
	if text == "" {
		return nil
	}
	switch tgt.backend {
	case agents.BackendRex:
		sendCmd := append([]string{"rex", "send"}, rexScopeFlags(tgt)...)
		if strings.HasPrefix(text, "-") {
			sendCmd = append(sendCmd, "--")
		}
		sendCmd = append(sendCmd, text)
		if rc, detail := d.runDeliveryCmd(ctx, sendCmd); rc != 0 {
			return fmt.Errorf("rex send failed (%d): %s", rc, detail)
		}
		return nil
	case agents.BackendTmux:
		if rc, detail := d.runDeliveryCmd(ctx, []string{"tmux", "send-keys", "-t", tgt.pane, "-l", "--", text}); rc != 0 {
			return fmt.Errorf("tmux send-keys failed (%d): %s", rc, detail)
		}
		return nil
	default:
		return fmt.Errorf("unsupported PTY backend %q", tgt.backend)
	}
}

func (d *Daemon) sendPTYKey(ctx context.Context, tgt ptyTarget, rexKey, tmuxKey string) error {
	switch tgt.backend {
	case agents.BackendRex:
		keyCmd := append(append([]string{"rex", "send-key"}, rexScopeFlags(tgt)...), rexKey)
		if rc, detail := d.runDeliveryCmd(ctx, keyCmd); rc != 0 {
			return fmt.Errorf("rex send-key %s failed (%d): %s", rexKey, rc, detail)
		}
		return nil
	case agents.BackendTmux:
		if rc, detail := d.runDeliveryCmd(ctx, []string{"tmux", "send-keys", "-t", tgt.pane, tmuxKey}); rc != 0 {
			return fmt.Errorf("tmux send-keys %s failed (%d): %s", tmuxKey, rc, detail)
		}
		return nil
	default:
		return fmt.Errorf("unsupported PTY backend %q", tgt.backend)
	}
}

func (d *Daemon) sendPTYTextAndEnter(ctx context.Context, tgt ptyTarget, text string) error {
	if err := d.sendPTYText(ctx, tgt, text); err != nil {
		return err
	}
	return d.sendPTYKey(ctx, tgt, "enter", "Enter")
}

func (d *Daemon) ptyMenuPause(ctx context.Context) {
	if d.opts.RunCmdFn != nil {
		return
	}
	t := time.NewTimer(120 * time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (d *Daemon) sendPTYEscape(ctx context.Context, tgt ptyTarget) error {
	return d.sendPTYKey(ctx, tgt, "escape", "Escape")
}

func looksLikeWaitingPrompt(screen string) bool {
	low := strings.ToLower(screen)
	for _, m := range []string{
		"[y/n]", "(y/n)", "(yes/no)", "esc to cancel", "enter to confirm",
		"allow once", "allow for this session", "don't ask again",
	} {
		if strings.Contains(low, m) {
			return true
		}
	}
	menuCount := 0
	hasFirst := false
	for line := range strings.SplitSeq(screen, "\n") {
		idx, _, ok := parseNumberedMenuLine(line)
		if !ok {
			continue
		}
		if idx == 1 {
			hasFirst = true
		}
		menuCount++
		if hasFirst && menuCount >= 2 {
			return true
		}
	}
	return false
}

func looksLikeYesNoPrompt(screen string) bool {
	low := strings.ToLower(screen)
	hasYN := strings.Contains(low, "[y/n]") || strings.Contains(low, "(y/n)")
	hasNumbered := strings.Contains(low, "1.") || strings.Contains(low, "1)")
	return hasYN && !hasNumbered
}

func looksLikeSessionApproveOption(screen string) bool {
	low := strings.ToLower(screen)
	return strings.Contains(low, "2.") || strings.Contains(low, "2)") ||
		strings.Contains(low, "session") || strings.Contains(low, "always") ||
		strings.Contains(low, "don't ask")
}

func parseNumberedMenuLine(line string) (int, string, bool) {
	s := strings.TrimLeft(line, " \t❯>*•")
	digits := 0
	for digits < len(s) && s[digits] >= '0' && s[digits] <= '9' {
		digits++
	}
	if digits == 0 || digits >= len(s) {
		return 0, "", false
	}
	if s[digits] != '.' && s[digits] != ')' {
		return 0, "", false
	}
	if digits+1 >= len(s) || (s[digits+1] != ' ' && s[digits+1] != '\t') {
		return 0, "", false
	}
	rest := strings.TrimSpace(s[digits+1:])
	if rest == "" {
		return 0, "", false
	}
	idx, err := strconv.Atoi(s[:digits])
	if err != nil || idx <= 0 {
		return 0, "", false
	}
	return idx, strings.ToLower(rest), true
}

func findCustomAnswerOptionIndex(screen string) int {
	fallback := 0
	for line := range strings.SplitSeq(screen, "\n") {
		idx, rest, ok := parseNumberedMenuLine(line)
		if !ok {
			continue
		}
		if strings.Contains(rest, "type something") {
			return idx
		}
		if fallback == 0 && (strings.Contains(rest, "other") || strings.Contains(rest, "custom")) {
			fallback = idx
		}
	}
	return fallback
}

func (d *Daemon) sendPTYDecision(ctx context.Context, ts *trackedSession, tgt ptyTarget, p agents.NodeRespondPendingParams) (agents.NodeRespondPendingResult, *agents.CapabilityError) {
	screen, err := d.capturePTYTail(ctx, tgt)
	if err != nil {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:         agents.ErrCodeCapabilityUnavailable,
			Provider:     ts.harness,
			Backend:      ts.backend,
			Device:       d.device,
			SessionID:    p.SessionID,
			Capability:   "remote_approve",
			SessionState: ts.state,
			Reason:       fmt.Sprintf("could not verify terminal prompt before replying: %v", err),
		}
	}
	if strings.TrimSpace(screen) == "" || !looksLikeWaitingPrompt(screen) {
		if p.ActionID != "" {
			d.clearPendingActionIfMatch(ts.rawID, p.ActionID)
		} else {
			d.clearPendingActionOptimistic(ts.rawID)
		}
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:         agents.ErrCodeActionResolved,
			Provider:     ts.harness,
			Backend:      ts.backend,
			Device:       d.device,
			SessionID:    p.SessionID,
			Capability:   "remote_approve",
			SessionState: ts.state,
			Reason:       "terminal screen does not show an active permission or question prompt (it may already have been answered locally)",
		}
	}

	var sendErr error
	switch p.Decision {
	case agents.DecisionApprove:
		if looksLikeYesNoPrompt(screen) {
			sendErr = d.sendPTYTextAndEnter(ctx, tgt, "y")
		} else {
			sendErr = d.sendPTYTextAndEnter(ctx, tgt, "1")
		}
	case agents.DecisionApproveSession:
		if !looksLikeSessionApproveOption(screen) {
			return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
				Code:         agents.ErrCodeCapabilityUnavailable,
				Provider:     ts.harness,
				Backend:      ts.backend,
				Device:       d.device,
				SessionID:    p.SessionID,
				Capability:   "remote_approve",
				SessionState: ts.state,
				Reason:       "session-wide approval option is not visible in the current terminal prompt",
			}
		}
		sendErr = d.sendPTYTextAndEnter(ctx, tgt, "2")
	case agents.DecisionDeny, agents.DecisionCancel:
		if looksLikeYesNoPrompt(screen) {
			sendErr = d.sendPTYTextAndEnter(ctx, tgt, "n")
		} else {
			sendErr = d.sendPTYEscape(ctx, tgt)
		}
	case agents.DecisionAnswer:
		switch {
		case p.OptionIndex > 0:
			sendErr = d.sendPTYTextAndEnter(ctx, tgt, strconv.Itoa(p.OptionIndex))
		case strings.TrimSpace(p.Answer) != "":
			ans := strings.TrimSpace(p.Answer)
			if customIdx := findCustomAnswerOptionIndex(screen); customIdx > 0 {
				if err := d.sendPTYText(ctx, tgt, strconv.Itoa(customIdx)); err != nil {
					sendErr = err
					break
				}
				d.ptyMenuPause(ctx)
			}
			sendErr = d.sendPTYTextAndEnter(ctx, tgt, ans)
		default:
			return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
				Code:       agents.ErrCodeCapabilityUnavailable,
				Provider:   ts.harness,
				Backend:    ts.backend,
				Device:     d.device,
				SessionID:  p.SessionID,
				Capability: "remote_approve",
				Reason:     "answer or option_index is required for answer decision",
			}
		}
	default:
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnsupported,
			Provider:   ts.harness,
			Backend:    ts.backend,
			Device:     d.device,
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     fmt.Sprintf("unsupported decision %q", p.Decision),
		}
	}

	if sendErr != nil {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:         agents.ErrCodeCapabilityUnavailable,
			Provider:     ts.harness,
			Backend:      ts.backend,
			Device:       d.device,
			SessionID:    p.SessionID,
			Capability:   "remote_approve",
			SessionState: ts.state,
			Reason:       sendErr.Error(),
		}
	}

	d.clearPendingActionOptimistic(ts.rawID)
	return agents.NodeRespondPendingResult{
		Accepted: true,
		Via:      tgt.via(),
		ActionID: p.ActionID,
		Decision: p.Decision,
	}, nil
}
