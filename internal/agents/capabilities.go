package agents

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Supported session execution backends.
const (
	BackendAuto = "auto"
	BackendApp  = "app"
	BackendRex  = "rex"
	BackendTmux = "tmux"
)

// Supported follow-up delivery modes.
const (
	FollowUpWakeIdle  = "wake_idle"
	FollowUpQueueNext = "queue_next"
	FollowUpSteer     = "steer"
)

// Structured typed error codes returned for capability/runtime failures.
const (
	ErrCodeCapabilityUnsupported = "capability_unsupported"
	ErrCodeCapabilityUnavailable = "capability_unavailable"
	ErrCodeSessionBlocked        = "session_blocked"
	ErrCodeDeviceOffline         = "device_offline"
	ErrCodeSessionClosed         = "session_closed"
)

// CapabilityRule declares a provider's static capability behavior.
type CapabilityRule struct {
	Supported            bool   `json:"supported"`
	Mechanism            string `json:"mechanism,omitempty"`
	RequiresRuntimeCheck bool   `json:"requires_runtime_check,omitempty"`
}

// ProviderProfile describes the capabilities of a (provider, backend) pair on a node.
type ProviderProfile struct {
	Provider         string         `json:"provider"`
	Backend          string         `json:"backend"`
	Available        bool           `json:"available"`
	UnavailableWhy   string         `json:"unavailable_reason,omitempty"`
	RemoteUI         string         `json:"remote_ui"`
	FollowUpIdle     CapabilityRule `json:"follow_up_idle"`
	QueueWhileBusy   CapabilityRule `json:"queue_while_busy"`
	SteerMidTurn     CapabilityRule `json:"steer_mid_turn"`
	TurnReplyCapture CapabilityRule `json:"turn_reply_capture"`
	ArchiveReconcile CapabilityRule `json:"archive_reconcile"`
	Artifacts        []string       `json:"artifacts"`
	Notes            string         `json:"notes,omitempty"`
}

// CapabilityStatus represents whether a specific capability is currently usable on a live session.
type CapabilityStatus struct {
	OK      bool     `json:"ok"`
	Code    string   `json:"code,omitempty"`
	Via     string   `json:"via,omitempty"`
	Reason  string   `json:"reason,omitempty"`
	Sources []string `json:"sources,omitempty"`
}

// EffectiveCapabilities describes what actions work right now on a specific live session.
type EffectiveCapabilities struct {
	RemoteUI       string           `json:"remote_ui,omitempty"`
	FollowUpIdle   CapabilityStatus `json:"follow_up_idle"`
	QueueWhileBusy CapabilityStatus `json:"queue_while_busy"`
	SteerMidTurn   CapabilityStatus `json:"steer_mid_turn"`
	TurnReply      CapabilityStatus `json:"turn_reply"`
	ReadArtifacts  CapabilityStatus `json:"read_artifacts"`
}

// CapabilityError is a structured, fail-fast error surfaced through HTTP and MCP.
type CapabilityError struct {
	Code                  string            `json:"error"`
	Status                int               `json:"-"`
	Provider              string            `json:"provider,omitempty"`
	Backend               string            `json:"backend,omitempty"`
	Device                string            `json:"device,omitempty"`
	SessionID             string            `json:"session_id,omitempty"`
	Capability            string            `json:"capability,omitempty"`
	SessionState          string            `json:"session_state,omitempty"`
	Reason                string            `json:"reason"`
	SupportedAlternatives []string          `json:"supported_alternatives,omitempty"`
	PendingAction         map[string]string `json:"pending_action,omitempty"`
}

func (e *CapabilityError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Reason)
	}
	return e.Code
}

// HTTPStatus returns the HTTP status code associated with this capability error.
func (e *CapabilityError) HTTPStatus() int {
	if e.Status != 0 {
		return e.Status
	}
	switch e.Code {
	case ErrCodeDeviceOffline:
		return http.StatusServiceUnavailable
	case ErrCodeCapabilityUnsupported:
		return http.StatusUnprocessableEntity
	case ErrCodeCapabilityUnavailable, ErrCodeSessionBlocked, ErrCodeSessionClosed:
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

// ErrorPayload returns the structured JSON object written to HTTP/MCP callers.
func (e *CapabilityError) ErrorPayload() map[string]any {
	out := map[string]any{
		"error":  e.Code,
		"reason": e.Reason,
	}
	if e.Provider != "" {
		out["provider"] = e.Provider
	}
	if e.Backend != "" {
		out["backend"] = e.Backend
	}
	if e.Device != "" {
		out["device"] = e.Device
	}
	if e.SessionID != "" {
		out["session_id"] = e.SessionID
	}
	if e.Capability != "" {
		out["capability"] = e.Capability
	}
	if e.SessionState != "" {
		out["session_state"] = e.SessionState
	}
	if len(e.SupportedAlternatives) > 0 {
		out["supported_alternatives"] = e.SupportedAlternatives
	}
	if len(e.PendingAction) > 0 {
		out["pending_action"] = e.PendingAction
	}
	return out
}

// NormalizeProvider maps harness aliases ("agy", "antigravity", "claude", "codex") to canonical provider names.
func NormalizeProvider(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "agy", "antigravity":
		return "antigravity", true
	case "claude":
		return "claude", true
	case "codex":
		return "codex", true
	default:
		return "", false
	}
}

// NormalizeBackend validates and normalizes a session backend ("auto", "app", "rex", "tmux").
func NormalizeBackend(raw string) (string, error) {
	b := strings.ToLower(strings.TrimSpace(raw))
	switch b {
	case "", BackendAuto:
		return BackendAuto, nil
	case BackendApp, BackendRex, BackendTmux:
		return b, nil
	default:
		return "", newAgentErr(fmt.Sprintf("invalid backend %q (expected auto, app, rex, or tmux)", raw), 400)
	}
}

// NormalizeFollowUpMode validates and normalizes a follow-up mode.
func NormalizeFollowUpMode(raw string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(raw))
	switch m {
	case "", "auto", FollowUpWakeIdle:
		return FollowUpWakeIdle, nil
	case FollowUpQueueNext, "queue":
		return FollowUpQueueNext, nil
	case FollowUpSteer:
		return FollowUpSteer, nil
	default:
		return "", newAgentErr(fmt.Sprintf("invalid follow-up mode %q (expected wake_idle, queue_next, or steer)", raw), 400)
	}
}

// DefaultProviderProfiles returns the built-in static provider capability matrix.
func DefaultProviderProfiles() []ProviderProfile {
	return []ProviderProfile{
		{
			Provider:         "antigravity",
			Backend:          BackendApp,
			Available:        true,
			RemoteUI:         "antigravity_app_web",
			FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "agentapi"},
			QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "agentapi"},
			SteerMidTurn:     CapabilityRule{Supported: false},
			TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
			ArchiveReconcile: CapabilityRule{Supported: true, Mechanism: "hub_conversation_service"},
			Artifacts:        []string{"brain_artifacts", "transcript", "git_diff"},
			Notes:            "Best for multi-turn idle follow-ups, UI archive sync, and rich markdown plans/walkthroughs.",
		},
		{
			Provider:         "antigravity",
			Backend:          BackendRex,
			Available:        true,
			RemoteUI:         "rex_terminal",
			FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "agentapi"},
			QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "agentapi"},
			SteerMidTurn:     CapabilityRule{Supported: false},
			TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
			ArchiveReconcile: CapabilityRule{Supported: false, Mechanism: "pid_exit"},
			Artifacts:        []string{"brain_artifacts", "transcript", "git_diff"},
			Notes:            "Antigravity CLI inside Rex terminal.",
		},
		{
			Provider:         "antigravity",
			Backend:          BackendTmux,
			Available:        true,
			RemoteUI:         "none",
			FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "agentapi"},
			QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "agentapi"},
			SteerMidTurn:     CapabilityRule{Supported: false},
			TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
			ArchiveReconcile: CapabilityRule{Supported: false, Mechanism: "pid_exit"},
			Artifacts:        []string{"brain_artifacts", "transcript", "git_diff"},
			Notes:            "Antigravity CLI inside tmux.",
		},
		{
			Provider:         "codex",
			Backend:          BackendRex,
			Available:        true,
			RemoteUI:         "codex_remote_control",
			FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "codex_queue_resume"},
			QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "codex_queue"},
			SteerMidTurn:     CapabilityRule{Supported: false},
			TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
			ArchiveReconcile: CapabilityRule{Supported: false, Mechanism: "pid_exit"},
			Artifacts:        []string{"transcript", "git_diff"},
			Notes:            "Rex + Codex Remote Control; supports idle follow-up via codex queue --resume.",
		},
		{
			Provider:         "codex",
			Backend:          BackendTmux,
			Available:        true,
			RemoteUI:         "codex_remote_control",
			FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "codex_queue_resume"},
			QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "codex_queue"},
			SteerMidTurn:     CapabilityRule{Supported: false},
			TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
			ArchiveReconcile: CapabilityRule{Supported: false, Mechanism: "pid_exit"},
			Artifacts:        []string{"transcript", "git_diff"},
			Notes:            "tmux + Codex Remote Control.",
		},
		{
			Provider:         "claude",
			Backend:          BackendRex,
			Available:        true,
			RemoteUI:         "claude_remote_control",
			FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "claude_uds", RequiresRuntimeCheck: true},
			QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "claude_uds", RequiresRuntimeCheck: true},
			SteerMidTurn:     CapabilityRule{Supported: false},
			TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
			ArchiveReconcile: CapabilityRule{Supported: false, Mechanism: "pid_exit"},
			Artifacts:        []string{"claude_plans", "transcript", "git_diff"},
			Notes:            "Rex + Claude Remote Control; follow-up capability is probed live via Claude's local UDS socket.",
		},
		{
			Provider:         "claude",
			Backend:          BackendTmux,
			Available:        true,
			RemoteUI:         "claude_remote_control",
			FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "claude_uds", RequiresRuntimeCheck: true},
			QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "claude_uds", RequiresRuntimeCheck: true},
			SteerMidTurn:     CapabilityRule{Supported: false},
			TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
			ArchiveReconcile: CapabilityRule{Supported: false, Mechanism: "pid_exit"},
			Artifacts:        []string{"claude_plans", "transcript", "git_diff"},
			Notes:            "tmux + Claude Remote Control; follow-up capability probed live via Claude UDS socket.",
		},
	}
}

// ProfileFor looks up the static capability profile for (provider, backend).
func ProfileFor(provider, backend string) ProviderProfile {
	normProv, _ := NormalizeProvider(provider)
	if normProv == "" {
		normProv = strings.ToLower(strings.TrimSpace(provider))
	}
	normBack := strings.ToLower(strings.TrimSpace(backend))
	if normBack == "" || normBack == BackendAuto {
		if normProv == "antigravity" {
			normBack = BackendApp
		} else {
			normBack = BackendRex
		}
	}
	for _, p := range DefaultProviderProfiles() {
		if p.Provider == normProv && p.Backend == normBack {
			return p
		}
	}
	return ProviderProfile{
		Provider:         normProv,
		Backend:          normBack,
		RemoteUI:         "none",
		TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
		Artifacts:        []string{"transcript", "git_diff"},
	}
}

// ComputeEffectiveCapabilities computes live session capabilities from a provider profile and runtime probes.
func ComputeEffectiveCapabilities(prof ProviderProfile, runtimeReady bool, runtimeReason string) EffectiveCapabilities {
	evalRule := func(r CapabilityRule, capName string) CapabilityStatus {
		if !r.Supported {
			return CapabilityStatus{
				OK:     false,
				Code:   ErrCodeCapabilityUnsupported,
				Reason: fmt.Sprintf("%s:%s does not support %s", prof.Provider, prof.Backend, capName),
			}
		}
		if r.RequiresRuntimeCheck && !runtimeReady {
			return CapabilityStatus{
				OK:     false,
				Code:   ErrCodeCapabilityUnavailable,
				Via:    r.Mechanism,
				Reason: cmp.Or(runtimeReason, fmt.Sprintf("%s runtime mechanism %s is not active for this session", prof.Provider, r.Mechanism)),
			}
		}
		if !prof.Available {
			return CapabilityStatus{
				OK:     false,
				Code:   ErrCodeCapabilityUnavailable,
				Via:    r.Mechanism,
				Reason: cmp.Or(prof.UnavailableWhy, fmt.Sprintf("%s:%s is unavailable on this node", prof.Provider, prof.Backend)),
			}
		}
		return CapabilityStatus{OK: true, Via: r.Mechanism}
	}
	return EffectiveCapabilities{
		RemoteUI:       prof.RemoteUI,
		FollowUpIdle:   evalRule(prof.FollowUpIdle, "follow_up_idle"),
		QueueWhileBusy: evalRule(prof.QueueWhileBusy, "queue_while_busy"),
		SteerMidTurn:   evalRule(prof.SteerMidTurn, "steer_mid_turn"),
		TurnReply:      evalRule(prof.TurnReplyCapture, "turn_reply"),
		ReadArtifacts: CapabilityStatus{
			OK:      true,
			Via:     "node_ws_rpc",
			Sources: slices.Clone(prof.Artifacts),
		},
	}
}

// ResolveSpawnBackend picks or validates the concrete backend for a spawn request against a node's advertised profiles.
func ResolveSpawnBackend(device, provider, requestedBackend string, profiles []ProviderProfile) (string, *CapabilityError) {
	normProv, ok := NormalizeProvider(provider)
	if !ok {
		return "", &CapabilityError{
			Code:       ErrCodeCapabilityUnsupported,
			Status:     http.StatusBadRequest,
			Device:     device,
			Provider:   provider,
			Capability: "spawn",
			Reason:     fmt.Sprintf("unknown provider %q (expected agy, claude, or codex)", provider),
		}
	}
	order := []string{BackendRex, BackendTmux}
	if normProv == "antigravity" {
		order = []string{BackendApp, BackendRex, BackendTmux}
	}
	if requestedBackend != "" && requestedBackend != BackendAuto {
		order = []string{requestedBackend}
	}
	if len(profiles) == 0 {
		// Node didn't restrict profiles; use first preferred backend.
		return order[0], nil
	}
	availBackends := make([]string, 0, 3)
	var explicitWhy string
	for _, p := range profiles {
		if p.Provider != normProv {
			continue
		}
		if p.Available {
			availBackends = append(availBackends, p.Backend)
		} else if p.Backend == requestedBackend && p.UnavailableWhy != "" {
			explicitWhy = p.UnavailableWhy
		}
	}
	for _, cand := range order {
		if slices.Contains(availBackends, cand) {
			return cand, nil
		}
	}
	alts := make([]string, 0, len(availBackends))
	for _, b := range availBackends {
		alts = append(alts, "backend:"+b)
	}
	code := ErrCodeCapabilityUnavailable
	reason := explicitWhy
	if requestedBackend != "" && requestedBackend != BackendAuto {
		if normProv != "antigravity" && requestedBackend == BackendApp {
			code = ErrCodeCapabilityUnsupported
			reason = fmt.Sprintf("provider %s does not support backend %q", normProv, requestedBackend)
		} else if reason == "" {
			reason = fmt.Sprintf("provider %s with backend %q is not available on %s", normProv, requestedBackend, device)
		}
	} else if reason == "" {
		reason = fmt.Sprintf("provider %s is not installed or available on %s", normProv, device)
	}
	return "", &CapabilityError{
		Code:                  code,
		Device:                device,
		Provider:              normProv,
		Backend:               requestedBackend,
		Capability:            "spawn",
		Reason:                reason,
		SupportedAlternatives: alts,
	}
}

// EvaluateFollowUpCapability checks whether follow-up with mode can execute on sess right now.
func EvaluateFollowUpCapability(sess Session, mode string) *CapabilityError {
	if sess.State == "closed" || sess.State == "exited" {
		return &CapabilityError{
			Code:                  ErrCodeSessionClosed,
			Provider:              sess.Harness,
			Backend:               sess.Backend,
			Device:                sess.Device,
			SessionID:             sess.SessionID,
			Capability:            "follow_up",
			SessionState:          sess.State,
			Reason:                fmt.Sprintf("session %s is closed (%s)", cmp.Or(sess.Name, sess.SessionID), cmp.Or(sess.CloseReason, "ended")),
			SupportedAlternatives: []string{"fleet_spawn_session", "fleet_session_inspect"},
		}
	}
	if IsWaitingState(sess.State) {
		uiHint := cmp.Or(sess.Capabilities.RemoteUI, "provider app")
		return &CapabilityError{
			Code:                  ErrCodeSessionBlocked,
			Provider:              sess.Harness,
			Backend:               sess.Backend,
			Device:                sess.Device,
			SessionID:             sess.SessionID,
			Capability:            "follow_up",
			SessionState:          sess.State,
			Reason:                fmt.Sprintf("session %s is %s; human approval/input required in %s", cmp.Or(sess.Name, sess.SessionID), sess.State, uiHint),
			SupportedAlternatives: []string{"wait_for_user_approval", "fleet_session_inspect", "fleet_session_note"},
			PendingAction:         sess.PendingAction,
		}
	}

	var capName string
	var status CapabilityStatus
	switch mode {
	case FollowUpSteer:
		capName = "steer_mid_turn"
		status = sess.Capabilities.SteerMidTurn
	case FollowUpQueueNext:
		capName = "queue_while_busy"
		status = sess.Capabilities.QueueWhileBusy
	default:
		if sess.State == "working" {
			capName = "queue_while_busy"
			status = sess.Capabilities.QueueWhileBusy
		} else {
			capName = "follow_up_idle"
			status = sess.Capabilities.FollowUpIdle
		}
	}
	if status.OK {
		return nil
	}
	var alts []string
	if sess.Capabilities.FollowUpIdle.OK && capName != "follow_up_idle" {
		alts = append(alts, "mode:wake_idle")
	}
	if sess.Capabilities.QueueWhileBusy.OK && capName != "queue_while_busy" {
		alts = append(alts, "mode:queue_next")
	}
	alts = append(alts, "fleet_session_note", "fleet_session_inspect")
	return &CapabilityError{
		Code:                  cmp.Or(status.Code, ErrCodeCapabilityUnavailable),
		Provider:              sess.Harness,
		Backend:               sess.Backend,
		Device:                sess.Device,
		SessionID:             sess.SessionID,
		Capability:            capName,
		SessionState:          sess.State,
		Reason:                cmp.Or(status.Reason, fmt.Sprintf("%s is not supported or available for %s", capName, sess.SessionID)),
		SupportedAlternatives: alts,
	}
}
