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
	return findExecutable("agentapi", []string{".gemini/antigravity/bin/agentapi"})
}

// FindCodexBinary locates the `codex` executable on PATH or standard install dirs.
func FindCodexBinary() string {
	return findExecutable("codex", []string{".local/bin/codex", "/opt/homebrew/bin/codex", "/usr/local/bin/codex"})
}

func runCommandCapture(ctx context.Context, cmd []string, timeout time.Duration) (int, string) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := exec.CommandContext(runCtx, cmd[0], cmd[1:]...)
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

// ProbeLocalProviders inspects local binaries and apps to produce this node's advertised provider profiles.
func ProbeLocalProviders() []agents.ProviderProfile {
	home, _ := os.UserHomeDir()
	pathEnv := session.AugmentedPath(os.Getenv("PATH"), home)
	hasBin := func(name string) bool {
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

	hasRex := hasBin("rex")
	hasTmux := hasBin("tmux")
	hasClaude := hasBin("claude")
	hasCodex := hasBin("codex")
	hasAgy := hasBin("agy")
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
				p.Available = hasAgy && ((p.Backend == agents.BackendRex && hasRex) || (p.Backend == agents.BackendTmux && hasTmux))
				if !hasAgy {
					p.UnavailableWhy = "agy CLI not installed"
				} else if p.Backend == agents.BackendRex && !hasRex {
					p.UnavailableWhy = "rex not installed"
				} else if p.Backend == agents.BackendTmux && !hasTmux {
					p.UnavailableWhy = "tmux not installed"
				}
			}
			if !hasAgentAPI {
				p.FollowUpIdle.RequiresRuntimeCheck = true
				p.QueueWhileBusy.RequiresRuntimeCheck = true
			}
		case "codex":
			p.Available = hasCodex && ((p.Backend == agents.BackendRex && hasRex) || (p.Backend == agents.BackendTmux && hasTmux))
			if !hasCodex {
				p.UnavailableWhy = "codex CLI not installed"
			} else if p.Backend == agents.BackendRex && !hasRex {
				p.UnavailableWhy = "rex not installed"
			} else if p.Backend == agents.BackendTmux && !hasTmux {
				p.UnavailableWhy = "tmux not installed"
			}
		case "claude":
			p.Available = hasClaude && ((p.Backend == agents.BackendRex && hasRex) || (p.Backend == agents.BackendTmux && hasTmux))
			if !hasClaude {
				p.UnavailableWhy = "claude CLI not installed"
			} else if p.Backend == agents.BackendRex && !hasRex {
				p.UnavailableWhy = "rex not installed"
			} else if p.Backend == agents.BackendTmux && !hasTmux {
				p.UnavailableWhy = "tmux not installed"
			}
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
	if p.Mode == agents.FollowUpSteer {
		return agents.NodeFollowUpResult{}, &agents.CapabilityError{
			Code:                  agents.ErrCodeCapabilityUnsupported,
			Provider:              normProv,
			Backend:               p.Backend,
			Device:                d.device,
			SessionID:             p.SessionID,
			Capability:            "steer_mid_turn",
			Reason:                fmt.Sprintf("%s:%s does not support mid-turn steering", normProv, p.Backend),
			SupportedAlternatives: []string{"mode:wake_idle", "mode:queue_next"},
		}
	}

	text := formatFollowUpMessage(p.From, p.Message)
	switch normProv {
	case "antigravity":
		bin := cmp.Or(d.opts.AgentAPIBin, FindAgentAPIBinary())
		if bin == "" {
			return agents.NodeFollowUpResult{}, &agents.CapabilityError{
				Code:       agents.ErrCodeCapabilityUnavailable,
				Provider:   normProv,
				Backend:    p.Backend,
				Device:     d.device,
				SessionID:  p.SessionID,
				Capability: "follow_up_idle",
				Reason:     "agentapi binary not found on node",
			}
		}
		title := agents.TruncateRunes("Fleet follow-up", 80)
		if p.From != "" {
			title = agents.TruncateRunes("Fleet follow-up from "+p.From, 80)
		}
		cmd := []string{bin, "send-message", "--title=" + title, p.FullRawID, text}
		rc, detail := d.runDeliveryCmd(ctx, cmd)
		if rc != 0 {
			return agents.NodeFollowUpResult{}, &agents.CapabilityError{
				Code:       agents.ErrCodeCapabilityUnavailable,
				Provider:   normProv,
				Backend:    p.Backend,
				Device:     d.device,
				SessionID:  p.SessionID,
				Capability: "follow_up_idle",
				Reason:     cmp.Or(detail, fmt.Sprintf("agentapi exited %d", rc)),
			}
		}
		return agents.NodeFollowUpResult{Accepted: true, Via: "agentapi", Mode: p.Mode}, nil

	case "codex":
		bin := cmp.Or(d.opts.CodexBin, FindCodexBinary())
		if bin == "" {
			return agents.NodeFollowUpResult{}, &agents.CapabilityError{
				Code:       agents.ErrCodeCapabilityUnavailable,
				Provider:   normProv,
				Backend:    p.Backend,
				Device:     d.device,
				SessionID:  p.SessionID,
				Capability: "follow_up_idle",
				Reason:     "codex binary not found on node",
			}
		}
		cmd := []string{bin, "queue", "--thread", p.FullRawID, "--message", text, "--resume"}
		rc, detail := d.runDeliveryCmd(ctx, cmd)
		if rc != 0 {
			return agents.NodeFollowUpResult{}, &agents.CapabilityError{
				Code:       agents.ErrCodeCapabilityUnavailable,
				Provider:   normProv,
				Backend:    p.Backend,
				Device:     d.device,
				SessionID:  p.SessionID,
				Capability: "follow_up_idle",
				Reason:     cmp.Or(detail, fmt.Sprintf("codex queue exited %d", rc)),
			}
		}
		return agents.NodeFollowUpResult{Accepted: true, Via: "codex_queue_resume", Mode: p.Mode}, nil

	case "claude":
		sock, token, live := d.lookupClaudeSocket(p.FullRawID, p.PID)
		if !live {
			return agents.NodeFollowUpResult{}, &agents.CapabilityError{
				Code:                  agents.ErrCodeCapabilityUnavailable,
				Provider:              normProv,
				Backend:               p.Backend,
				Device:                d.device,
				SessionID:             p.SessionID,
				Capability:            "follow_up_idle",
				Reason:                "Claude UDS messaging socket is not active for this session; use Claude Remote Control or leave a session note.",
				SupportedAlternatives: []string{"fleet_session_note", "fleet_session_inspect"},
			}
		}
		sendFn := d.opts.SendClaudeFn
		if sendFn == nil {
			sendFn = SendClaudeSocketMessage
		}
		if err := sendFn(sock, token, text); err != nil {
			return agents.NodeFollowUpResult{}, &agents.CapabilityError{
				Code:                  agents.ErrCodeCapabilityUnavailable,
				Provider:              normProv,
				Backend:               p.Backend,
				Device:                d.device,
				SessionID:             p.SessionID,
				Capability:            "follow_up_idle",
				Reason:                fmt.Sprintf("Claude UDS delivery failed: %v", err),
				SupportedAlternatives: []string{"fleet_session_note", "fleet_session_inspect"},
			}
		}
		return agents.NodeFollowUpResult{Accepted: true, Via: "claude_uds", Mode: p.Mode}, nil
	}
	return agents.NodeFollowUpResult{}, &agents.CapabilityError{
		Code:       agents.ErrCodeCapabilityUnsupported,
		Provider:   normProv,
		Device:     d.device,
		SessionID:  p.SessionID,
		Capability: "follow_up",
		Reason:     "unsupported provider",
	}
}

func (d *Daemon) runDeliveryCmd(ctx context.Context, cmd []string) (int, string) {
	if d.opts.RunCmdFn != nil {
		return d.opts.RunCmdFn(ctx, cmd)
	}
	return runCommandCapture(ctx, cmd, 15*time.Second)
}
