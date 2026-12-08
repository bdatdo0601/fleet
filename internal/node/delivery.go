// Package node implements the unified per-Mac `fleet node` daemon:
// persistent WS control plane client, provider drivers, authoritative reconcilers,
// and ACP v2-shaped local telemetry collector & edge filter.
package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

// RunCmdFn executes an external delivery command and returns (exitCode, detail).
type RunCmdFn func(ctx context.Context, cmd []string) (int, string)

// SendClaudeUDSFn delivers a text message to Claude Code's local messaging Unix socket.
type SendClaudeUDSFn func(socketPath, token, text string) error

func findExecutable(name string, candidates []string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, cand := range candidates {
		p := cand
		if !filepath.IsAbs(p) {
			if home == "" {
				continue
			}
			p = filepath.Join(home, p)
		}
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// FindAgentAPIBinary locates Antigravity's `agentapi` binary.
func FindAgentAPIBinary() string {
	if envBin := strings.TrimSpace(os.Getenv("ANTIGRAVITY_AGENTAPI_EXE")); envBin != "" {
		if fi, err := os.Stat(envBin); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return envBin
		}
	}
	return findExecutable("agentapi", []string{".gemini/antigravity/bin/agentapi", ".gemini/antigravity-cli/bin/agentapi"})
}

func agentAPICommandArgs(bin string, subargs ...string) []string {
	base := filepath.Base(bin)
	envExe := strings.TrimSpace(os.Getenv("ANTIGRAVITY_AGENTAPI_EXE"))
	isMulticall := base == "agy" ||
		base == "language_server" ||
		strings.HasPrefix(base, "language_server_") ||
		(envExe != "" && bin == envExe && base != "agentapi")
	args := make([]string, 0, len(subargs)+2)
	args = append(args, bin)
	if isMulticall {
		args = append(args, "agentapi")
	}
	return append(args, subargs...)
}

// FindCodexBinary locates the `codex` executable on PATH or standard install dirs.
func FindCodexBinary() string {
	return findExecutable("codex", []string{".local/bin/codex", "/opt/homebrew/bin/codex", "/usr/local/bin/codex"})
}

func resolveCommandBinary(name string) string {
	if name == "" || strings.ContainsRune(name, filepath.Separator) {
		return name
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	pathEnv := session.AugmentedPath(os.Getenv("PATH"), home)
	for dir := range strings.SplitSeq(pathEnv, string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return cand
		}
	}
	return name
}

func mergeEnv(base, overrides []string) []string {
	if len(overrides) == 0 {
		return base
	}
	overrideKeys := make(map[string]struct{}, len(overrides))
	for _, entry := range overrides {
		if key, _, ok := strings.Cut(entry, "="); ok {
			overrideKeys[key] = struct{}{}
		}
	}
	merged := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		if key, _, ok := strings.Cut(entry, "="); ok {
			if _, drop := overrideKeys[key]; drop {
				continue
			}
		}
		merged = append(merged, entry)
	}
	return append(merged, overrides...)
}

func runCommandCapture(ctx context.Context, cmd []string, timeout time.Duration) (int, string) {
	return runCommandCaptureWithEnv(ctx, cmd, nil, timeout)
}

func runCommandCaptureWithEnv(ctx context.Context, cmd, extraEnv []string, timeout time.Duration) (int, string) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := exec.CommandContext(runCtx, resolveCommandBinary(cmd[0]), cmd[1:]...)
	if len(extraEnv) > 0 {
		c.Env = mergeEnv(os.Environ(), extraEnv)
	}
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	if err := c.Run(); err != nil {
		detail := cmp.Or(strings.TrimSpace(stderr.String()), strings.TrimSpace(stdout.String()), err.Error())
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), detail
		}
		return 1, detail
	}
	return 0, strings.TrimSpace(stderr.String())
}

// SendClaudeSocketMessage writes an optional auth frame and a user-message frame to Claude Code's UDS socket.
func SendClaudeSocketMessage(socketPath, token, text string) error {
	conn, err := net.DialTimeout("unix", socketPath, 3*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))

	var buf bytes.Buffer
	if token != "" {
		authLine, err := json.Marshal(struct {
			Type  string `json:"type"`
			Token string `json:"token"`
		}{Type: "auth", Token: token})
		if err != nil {
			return err
		}
		buf.Write(authLine)
		buf.WriteByte('\n')
	}
	type userMsgPayload struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	msgLine, err := json.Marshal(struct {
		Type    string         `json:"type"`
		Message userMsgPayload `json:"message"`
	}{
		Type:    "user",
		Message: userMsgPayload{Role: "user", Content: text},
	})
	if err != nil {
		return err
	}
	buf.Write(msgLine)
	buf.WriteByte('\n')
	if _, err := conn.Write(buf.Bytes()); err != nil {
		return err
	}
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	return nil
}

// ProbeSocketLive reports whether a Unix domain socket path currently exists on disk.
func ProbeSocketLive(socketPath string) bool {
	p := strings.TrimSpace(socketPath)
	if p == "" {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

func findBinaryInPath(name, pathEnv string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	for dir := range strings.SplitSeq(pathEnv, string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}

func cliBackendAvailability(backend, cliName string, hasCLI, hasRex, hasTmux bool) (bool, string) {
	switch {
	case !hasCLI:
		return false, cliName + " CLI not installed"
	case backend == agents.BackendRex && !hasRex:
		return false, "rex not installed"
	case backend == agents.BackendTmux && !hasTmux:
		return false, "tmux not installed"
	case backend == agents.BackendRex || backend == agents.BackendTmux:
		return true, ""
	default:
		return false, ""
	}
}

// ProbeLocalProviders inspects local binaries and apps to produce this node's advertised provider profiles.
func ProbeLocalProviders() []agents.ProviderProfile {
	home, _ := os.UserHomeDir()
	pathEnv := session.AugmentedPath(os.Getenv("PATH"), home)
	hasRex := findBinaryInPath("rex", pathEnv)
	hasTmux := findBinaryInPath("tmux", pathEnv)
	hasClaude := findBinaryInPath("claude", pathEnv)
	hasCodex := findBinaryInPath("codex", pathEnv)
	hasAgy := findBinaryInPath("agy", pathEnv)
	agyAppOK, agyAppWhy := session.AgyAppAvailable()
	hasAgentAPI := FindAgentAPIBinary() != ""

	profiles := agents.DefaultProviderProfiles()
	for i := range profiles {
		p := &profiles[i]
		switch p.Provider {
		case "antigravity":
			if p.Backend == agents.BackendApp {
				p.Available = agyAppOK
				p.UnavailableWhy = agyAppWhy
			} else {
				p.Available, p.UnavailableWhy = cliBackendAvailability(p.Backend, "agy", hasAgy, hasRex, hasTmux)
			}
			if !hasAgentAPI {
				p.FollowUpIdle.RequiresRuntimeCheck = true
				p.QueueWhileBusy.RequiresRuntimeCheck = true
			}
		case "codex":
			p.Available, p.UnavailableWhy = cliBackendAvailability(p.Backend, "codex", hasCodex, hasRex, hasTmux)
		case "claude":
			p.Available, p.UnavailableWhy = cliBackendAvailability(p.Backend, "claude", hasClaude, hasRex, hasTmux)
		}
	}
	return profiles
}

func formatFollowUpMessage(from, body string) string {
	cleanFrom := strings.TrimSpace(from)
	if cleanFrom == "" {
		return body
	}
	return fmt.Sprintf("[Fleet follow-up from %s]\n%s", cleanFrom, body)
}

func (d *Daemon) deliverFollowUp(ctx context.Context, p agents.NodeFollowUpParams) (agents.NodeFollowUpResult, *agents.CapabilityError) {
	normProv, ok := agents.NormalizeProvider(p.Harness)
	if !ok {
		return agents.NodeFollowUpResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnsupported,
			Provider:   p.Harness,
			Backend:    p.Backend,
			Device:     d.device,
			SessionID:  p.SessionID,
			Capability: "follow_up",
			Reason:     fmt.Sprintf("unknown provider %q", p.Harness),
		}
	}
	ts := d.snapshotTrackedForAction(normProv, p.Backend, p.FullRawID, p.PID)
	text := formatFollowUpMessage(p.From, p.Message)
	return d.driverFor(normProv).FollowUp(ctx, ts, p, text)
}

func (d *Daemon) deliverRespondPending(ctx context.Context, p agents.NodeRespondPendingParams) (agents.NodeRespondPendingResult, *agents.CapabilityError) {
	normProv, ok := agents.NormalizeProvider(p.Harness)
	if !ok {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnsupported,
			Provider:   p.Harness,
			Backend:    p.Backend,
			Device:     d.device,
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     fmt.Sprintf("unknown provider %q", p.Harness),
		}
	}
	normDec, err := agents.NormalizeRespondDecision(p.Decision)
	if err != nil {
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeCapabilityUnsupported,
			Provider:   normProv,
			Backend:    p.Backend,
			Device:     d.device,
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     err.Error(),
		}
	}
	p.Decision = normDec

	ts := d.snapshotTrackedForAction(normProv, p.Backend, p.FullRawID, p.PID)
	if ts.rawID == "" {
		if rawID := strings.TrimSpace(p.FullRawID); rawID != "" {
			d.mu.Lock()
			d.enqueueEventLocked(agents.NodeEventPush{
				Session: agents.SessionSnapshot{
					Harness:     normProv,
					Backend:     p.Backend,
					RawID:       rawID,
					State:       "closed",
					CloseReason: "reconciled_missing",
				},
				EventKind: agents.EventStateUpdate,
				Summary:   "state -> closed (reconciled_missing)",
				Payload:   map[string]any{"new_state": "closed", "close_reason": "reconciled_missing"},
			})
			d.mu.Unlock()
		}
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeActionResolved,
			Provider:   normProv,
			Backend:    p.Backend,
			Device:     d.device,
			SessionID:  p.SessionID,
			Capability: "remote_approve",
			Reason:     "session is no longer tracked or active on this node",
		}
	}
	if !agents.IsWaitingState(ts.state) {
		d.mu.Lock()
		snap := d.toSnapshot(ts)
		if cur, ok := d.sessions[ts.rawID]; ok {
			snap = d.toSnapshot(cur)
		}
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Summary:   "state -> " + snap.State,
		})
		d.mu.Unlock()
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:         agents.ErrCodeActionResolved,
			Provider:     normProv,
			Backend:      ts.backend,
			Device:       d.device,
			SessionID:    p.SessionID,
			Capability:   "remote_approve",
			SessionState: ts.state,
			Reason:       fmt.Sprintf("session is %s and no longer waiting for approval or input", ts.state),
		}
	}
	curActionID := strings.TrimSpace(ts.pendingAction["action_id"])
	if cleanReq := strings.TrimSpace(p.ActionID); cleanReq != "" && curActionID != "" && cleanReq != curActionID {
		d.mu.Lock()
		snap := d.toSnapshot(ts)
		if cur, ok := d.sessions[ts.rawID]; ok {
			snap = d.toSnapshot(cur)
		}
		d.enqueueEventLocked(agents.NodeEventPush{
			Session:   snap,
			EventKind: agents.EventStateUpdate,
			Summary:   "pending action updated",
		})
		d.mu.Unlock()
		return agents.NodeRespondPendingResult{}, &agents.CapabilityError{
			Code:          agents.ErrCodeActionResolved,
			Provider:      normProv,
			Backend:       ts.backend,
			Device:        d.device,
			SessionID:     p.SessionID,
			Capability:    "remote_approve",
			SessionState:  ts.state,
			Reason:        fmt.Sprintf("pending action %q was already resolved or superseded", cleanReq),
			PendingAction: ts.pendingAction,
		}
	}
	if p.ActionID == "" {
		p.ActionID = curActionID
	}
	return d.driverFor(normProv).RespondPending(ctx, ts, p)
}

func (d *Daemon) followUpUnavailable(provider string, p agents.NodeFollowUpParams, reason string, alts ...string) *agents.CapabilityError {
	return &agents.CapabilityError{
		Code:                  agents.ErrCodeCapabilityUnavailable,
		Provider:              provider,
		Backend:               p.Backend,
		Device:                d.device,
		SessionID:             p.SessionID,
		Capability:            "follow_up_idle",
		Reason:                reason,
		SupportedAlternatives: alts,
	}
}

func (d *Daemon) resolveAntigravityLSEnv(rawID, backend string) (lsAddr, csrfToken string, err error) {
	var hookAddr, hookCSRF, trackedBackend string
	d.mu.Lock()
	if ts := d.sessions[rawID]; ts != nil {
		hookAddr = strings.TrimSpace(ts.agyLSAddress)
		hookCSRF = strings.TrimSpace(ts.agyCSRFToken)
		trackedBackend = strings.TrimSpace(ts.backend)
	}
	d.mu.Unlock()

	effBackend := cmp.Or(strings.TrimSpace(backend), trackedBackend, agents.BackendApp)
	discoverFn := d.opts.DiscoverAgyHubFn
	if discoverFn == nil {
		discoverFn = session.DiscoverAgyHubEnv
	}
	envAddr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
	envCSRF := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))

	if effBackend == agents.BackendApp {
		hubAddr, hubCSRF, hubErr := discoverFn()
		if hubErr == nil && strings.TrimSpace(hubAddr) != "" {
			return strings.TrimSpace(hubAddr), strings.TrimSpace(hubCSRF), nil
		}
		if hookAddr != "" && hookCSRF != "" {
			return hookAddr, hookCSRF, nil
		}
		if envAddr != "" {
			return envAddr, envCSRF, nil
		}
		return "", "", hubErr
	}

	if hookAddr != "" && hookCSRF != "" {
		return hookAddr, hookCSRF, nil
	}
	hubAddr, hubCSRF, hubErr := discoverFn()
	if hubErr == nil && strings.TrimSpace(hubAddr) != "" {
		return strings.TrimSpace(hubAddr), strings.TrimSpace(hubCSRF), nil
	}
	if envAddr != "" {
		return envAddr, envCSRF, nil
	}
	return "", "", fmt.Errorf("antigravity LS address not available for %s session: %w", effBackend, hubErr)
}

const antigravitySystemFollowUpHint = "[Delivery note: this Fleet follow-up arrived as a hidden system message that is not visible in the user's chat UI. Briefly acknowledge receiving it in a visible chat reply on your next response (even alongside tool calls).]"

func formatAntigravityFollowUpText(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return antigravitySystemFollowUpHint
	}
	return trimmed + "\n\n" + antigravitySystemFollowUpHint
}

func (d *Daemon) deliverAntigravityFollowUp(ctx context.Context, p agents.NodeFollowUpParams, text string) (agents.NodeFollowUpResult, *agents.CapabilityError) {
	if err := session.ValidateRawSessionID(p.FullRawID); err != nil {
		return agents.NodeFollowUpResult{}, d.followUpUnavailable("antigravity", p, err.Error())
	}
	bin := cmp.Or(d.opts.AgentAPIBin, FindAgentAPIBinary())
	if bin == "" {
		return agents.NodeFollowUpResult{}, d.followUpUnavailable("antigravity", p, "agentapi binary not found on node")
	}
	title := agents.TruncateRunes("Fleet follow-up", 80)
	if p.From != "" {
		title = agents.TruncateRunes("Fleet follow-up from "+p.From, 80)
	}
	cmd := agentAPICommandArgs(bin, "send-message", "--title="+title, "--", p.FullRawID, formatAntigravityFollowUpText(text))
	var rc int
	var detail string
	if d.opts.RunCmdFn != nil {
		rc, detail = d.opts.RunCmdFn(ctx, cmd)
	} else {
		lsAddr, csrfToken, lsErr := d.resolveAntigravityLSEnv(p.FullRawID, p.Backend)
		if lsErr != nil || lsAddr == "" {
			msg := "Antigravity LS address not available"
			if lsErr != nil {
				msg = lsErr.Error()
			}
			return agents.NodeFollowUpResult{}, d.followUpUnavailable("antigravity", p, msg)
		}
		extraEnv := []string{"ANTIGRAVITY_LS_ADDRESS=" + lsAddr}
		if csrfToken != "" {
			extraEnv = append(extraEnv, "ANTIGRAVITY_CSRF_TOKEN="+csrfToken)
		}
		rc, detail = runCommandCaptureWithEnv(ctx, cmd, extraEnv, 15*time.Second)
	}
	if rc != 0 {
		return agents.NodeFollowUpResult{}, d.followUpUnavailable("antigravity", p, cmp.Or(detail, fmt.Sprintf("agentapi exited %d", rc)))
	}
	return agents.NodeFollowUpResult{Accepted: true, Via: "agentapi", Mode: p.Mode}, nil
}

func (d *Daemon) deliverCodexFollowUp(ctx context.Context, p agents.NodeFollowUpParams, text string) (agents.NodeFollowUpResult, *agents.CapabilityError) {
	if err := session.ValidateRawSessionID(p.FullRawID); err != nil {
		return agents.NodeFollowUpResult{}, d.followUpUnavailable("codex", p, err.Error())
	}
	bin := cmp.Or(d.opts.CodexBin, FindCodexBinary())
	if bin == "" {
		return agents.NodeFollowUpResult{}, d.followUpUnavailable("codex", p, "codex binary not found on node")
	}
	cmd := []string{bin, "queue", "--thread=" + p.FullRawID, "--message=" + text, "--resume"}
	if rc, detail := d.runDeliveryCmd(ctx, cmd); rc != 0 {
		return agents.NodeFollowUpResult{}, d.followUpUnavailable("codex", p, cmp.Or(detail, fmt.Sprintf("codex queue exited %d", rc)))
	}
	return agents.NodeFollowUpResult{Accepted: true, Via: "codex_queue_resume", Mode: p.Mode}, nil
}

func (d *Daemon) deliverClaudeFollowUp(p agents.NodeFollowUpParams, text string) (agents.NodeFollowUpResult, *agents.CapabilityError) {
	sock, token, live := d.lookupClaudeSocket(p.FullRawID, p.PID)
	if !live {
		return agents.NodeFollowUpResult{}, d.followUpUnavailable(
			"claude", p,
			"Claude UDS messaging socket is not active for this session; use Claude Remote Control or leave a session note.",
			"fleet_session_note", "fleet_session_inspect",
		)
	}
	sendFn := d.opts.SendClaudeFn
	if sendFn == nil {
		sendFn = SendClaudeSocketMessage
	}
	if err := sendFn(sock, token, text); err != nil {
		return agents.NodeFollowUpResult{}, d.followUpUnavailable(
			"claude", p,
			fmt.Sprintf("Claude UDS delivery failed: %v", err),
			"fleet_session_note", "fleet_session_inspect",
		)
	}
	return agents.NodeFollowUpResult{Accepted: true, Via: "claude_uds", Mode: p.Mode}, nil
}

func (d *Daemon) runDeliveryCmd(ctx context.Context, cmd []string) (int, string) {
	if d.opts.RunCmdFn != nil {
		return d.opts.RunCmdFn(ctx, cmd)
	}
	return runCommandCapture(ctx, cmd, 15*time.Second)
}
