package agents

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

// Supported session execution backends (Session v3: Rex + desktop apps only).
const (
	BackendAuto = "auto"
	BackendApp  = "app"
	BackendRex  = "rex"
)

// Supported follow-up delivery modes.
const (
	FollowUpWakeIdle  = "wake_idle"
	FollowUpQueueNext = "queue_next"
	FollowUpSteer     = "steer"
)

// Supported remote pending-action response decisions.
const (
	DecisionApprove        = "approve"
	DecisionApproveSession = "approve_session"
	DecisionDeny           = "deny"
	DecisionCancel         = "cancel"
	DecisionAnswer         = "answer"
)

// Structured typed error codes returned for capability/runtime failures.
const (
	ErrCodeCapabilityUnsupported = "capability_unsupported"
	ErrCodeCapabilityUnavailable = "capability_unavailable"
	ErrCodeSessionBlocked        = "session_blocked"
	ErrCodeDeviceOffline         = "device_offline"
	ErrCodeSessionClosed         = "session_closed"
	ErrCodeActionResolved        = "action_already_resolved"
)

// CapabilityRule declares a provider's static capability behavior.
type CapabilityRule struct {
	Supported            bool   `json:"supported"`
	Mechanism            string `json:"mechanism,omitempty"`
	RequiresRuntimeCheck bool   `json:"requires_runtime_check,omitempty"`
	ParallelSafe         bool   `json:"parallel_safe,omitempty"`
}

// ProviderProfile describes the capabilities of a (provider, backend) pair advertised by a node.
type ProviderProfile struct {
	Provider         string         `json:"provider"`
	DisplayName      string         `json:"display_name,omitempty"`
	DefaultBackend   string         `json:"default_backend,omitempty"`
	Backend          string         `json:"backend"`
	Available        bool           `json:"available"`
	UnavailableWhy   string         `json:"unavailable_reason,omitempty"`
	RemoteUI         string         `json:"remote_ui"`
	FollowUpIdle     CapabilityRule `json:"follow_up_idle"`
	QueueWhileBusy   CapabilityRule `json:"queue_while_busy"`
	SteerMidTurn     CapabilityRule `json:"steer_mid_turn"`
	LiveStream       CapabilityRule `json:"live_stream"`
	RemoteApprove    CapabilityRule `json:"remote_approve"`
	TurnReplyCapture CapabilityRule `json:"turn_reply_capture"`
	ArchiveReconcile CapabilityRule `json:"archive_reconcile"`
	Artifacts        []string       `json:"artifacts"`
	Notes            string         `json:"notes,omitempty"`
}

// CapabilityStatus represents whether a specific capability is currently usable on a live session.
type CapabilityStatus struct {
	OK           bool     `json:"ok"`
	Code         string   `json:"code,omitempty"`
	Via          string   `json:"via,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	Sources      []string `json:"sources,omitempty"`
	ParallelSafe bool     `json:"parallel_safe,omitempty"`
}

// EffectiveCapabilities describes what actions work right now on a specific live session.
type EffectiveCapabilities struct {
	RemoteUI       string           `json:"remote_ui,omitempty"`
	FollowUpIdle   CapabilityStatus `json:"follow_up_idle"`
	QueueWhileBusy CapabilityStatus `json:"queue_while_busy"`
	SteerMidTurn   CapabilityStatus `json:"steer_mid_turn"`
	LiveStream     CapabilityStatus `json:"live_stream"`
	RemoteApprove  CapabilityStatus `json:"remote_approve"`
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
	FallbackLinks         []FallbackLink    `json:"fallback_links,omitempty"`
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
	case ErrCodeCapabilityUnavailable, ErrCodeSessionBlocked, ErrCodeSessionClosed, ErrCodeActionResolved:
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
	if len(e.FallbackLinks) > 0 {
		out["fallback_links"] = e.FallbackLinks
	}
	return out
}

// NormalizeProvider maps known aliases ("agy" -> "antigravity") and validates any lowercase harness slug.
func NormalizeProvider(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", false
	}
	if s == "agy" {
		return "antigravity", true
	}
	if paths.ValidHarness(s) {
		return s, true
	}
	return "", false
}

// NormalizeBackend validates and normalizes a session backend ("auto", "app", "rex").
func NormalizeBackend(raw string) (string, error) {
	b := strings.ToLower(strings.TrimSpace(raw))
	switch b {
	case "", BackendAuto:
		return BackendAuto, nil
	case BackendApp, BackendRex:
		return b, nil
	default:
		return "", newAgentErr(fmt.Sprintf("invalid backend %q (expected auto, app, or rex)", raw), 400)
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

// NormalizeRespondDecision validates and normalizes a pending-action response decision.
func NormalizeRespondDecision(raw string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(raw))
	switch d {
	case DecisionApprove, "allow", "accept", "yes":
		return DecisionApprove, nil
	case DecisionApproveSession, "allow_session", "accept_for_session", "acceptforsession", "always":
		return DecisionApproveSession, nil
	case DecisionDeny, "decline", "reject", "no":
		return DecisionDeny, nil
	case DecisionCancel, "abort":
		return DecisionCancel, nil
	case DecisionAnswer, "reply":
		return DecisionAnswer, nil
	default:
		return "", newAgentErr(fmt.Sprintf("invalid respond decision %q (expected approve, approve_session, deny, cancel, or answer)", raw), 400)
	}
}

func agyCLIProfile(backend, remoteUI, notes string) ProviderProfile {
	return ProviderProfile{
		Provider:         "antigravity",
		DisplayName:      "Antigravity",
		DefaultBackend:   BackendApp,
		Backend:          backend,
		Available:        true,
		RemoteUI:         remoteUI,
		FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "agentapi", ParallelSafe: true},
		QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "agentapi", ParallelSafe: true},
		SteerMidTurn:     CapabilityRule{Supported: false},
		LiveStream:       CapabilityRule{Supported: true, Mechanism: "jsonl_tail", ParallelSafe: true},
		RemoteApprove:    CapabilityRule{Supported: true, Mechanism: backend + "_pty", RequiresRuntimeCheck: true, ParallelSafe: true},
		TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
		ArchiveReconcile: CapabilityRule{Supported: false, Mechanism: "pid_exit"},
		Artifacts:        []string{"brain_artifacts", "transcript", "git_diff"},
		Notes:            notes,
	}
}

func codexProfile(backend, notes string) ProviderProfile {
	return ProviderProfile{
		Provider:         "codex",
		DisplayName:      "Codex",
		DefaultBackend:   BackendRex,
		Backend:          backend,
		Available:        true,
		RemoteUI:         "codex_remote_control",
		FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "codex_queue_resume", ParallelSafe: true},
		QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "codex_queue", ParallelSafe: true},
		SteerMidTurn:     CapabilityRule{Supported: true, Mechanism: "codex_app_server", RequiresRuntimeCheck: true, ParallelSafe: true},
		LiveStream:       CapabilityRule{Supported: true, Mechanism: "codex_app_server", ParallelSafe: true},
		RemoteApprove:    CapabilityRule{Supported: true, Mechanism: "codex_app_server", RequiresRuntimeCheck: true, ParallelSafe: true},
		TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
		ArchiveReconcile: CapabilityRule{Supported: true, Mechanism: "codex_app_server"},
		Artifacts:        []string{"transcript", "git_diff"},
		Notes:            notes,
	}
}

func claudeProfile(backend, notes string) ProviderProfile {
	return ProviderProfile{
		Provider:         "claude",
		DisplayName:      "Claude",
		DefaultBackend:   BackendRex,
		Backend:          backend,
		Available:        true,
		RemoteUI:         "claude_remote_control",
		FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "claude_uds", RequiresRuntimeCheck: true, ParallelSafe: true},
		QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "claude_uds", RequiresRuntimeCheck: true, ParallelSafe: true},
		SteerMidTurn:     CapabilityRule{Supported: false},
		LiveStream:       CapabilityRule{Supported: true, Mechanism: "jsonl_tail", ParallelSafe: true},
		RemoteApprove:    CapabilityRule{Supported: true, Mechanism: backend + "_pty", RequiresRuntimeCheck: true, ParallelSafe: true},
		TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
		ArchiveReconcile: CapabilityRule{Supported: false, Mechanism: "pid_exit"},
		Artifacts:        []string{"claude_plans", "transcript", "git_diff"},
		Notes:            notes,
	}
}

// DefaultProviderProfiles returns the built-in Rex + desktop app provider capability matrix.
func DefaultProviderProfiles() []ProviderProfile {
	return []ProviderProfile{
		{
			Provider:         "antigravity",
			DisplayName:      "Antigravity",
			DefaultBackend:   BackendApp,
			Backend:          BackendApp,
			Available:        true,
			RemoteUI:         "antigravity_app_web",
			FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "agentapi", ParallelSafe: true},
			QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "agentapi", ParallelSafe: true},
			SteerMidTurn:     CapabilityRule{Supported: false},
			LiveStream:       CapabilityRule{Supported: true, Mechanism: "jsonl_tail", ParallelSafe: true},
			RemoteApprove:    CapabilityRule{Supported: false, Mechanism: "antigravity_app_web"},
			TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
			ArchiveReconcile: CapabilityRule{Supported: true, Mechanism: "hub_conversation_service"},
			Artifacts:        []string{"brain_artifacts", "transcript", "git_diff"},
			Notes:            "Best for multi-turn idle follow-ups, UI archive sync, and rich markdown plans/walkthroughs; approvals happen in Antigravity App/Web.",
		},
		agyCLIProfile(BackendRex, "antigravity_remote_control", "Antigravity CLI inside Rex terminal with Remote Control."),
		codexProfile(BackendRex, "Rex + Codex Remote Control. Tracks Codex archives and Rex terminal closure. Uses codex app-server for streaming, steering, and approvals."),
		claudeProfile(BackendRex, "Rex + Claude Remote Control; supports dial-verified UDS or idle Rex PTY follow-ups and hardened Rex PTY approvals."),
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
	if normProv == "claude" && normBack == BackendApp {
		return ProviderProfile{
			Provider:         normProv,
			DisplayName:      "Claude",
			DefaultBackend:   BackendRex,
			Backend:          BackendApp,
			Available:        true,
			RemoteUI:         "claude_app",
			FollowUpIdle:     CapabilityRule{Supported: true, Mechanism: "claude_uds", RequiresRuntimeCheck: true, ParallelSafe: true},
			QueueWhileBusy:   CapabilityRule{Supported: true, Mechanism: "claude_uds", RequiresRuntimeCheck: true, ParallelSafe: true},
			SteerMidTurn:     CapabilityRule{Supported: false},
			LiveStream:       CapabilityRule{Supported: true, Mechanism: "jsonl_tail", ParallelSafe: true},
			RemoteApprove:    CapabilityRule{Supported: false, Mechanism: "claude_app"},
			TurnReplyCapture: CapabilityRule{Supported: true, Mechanism: "stop_hook_digest"},
			ArchiveReconcile: CapabilityRule{Supported: true, Mechanism: "claude_archived_json"},
			Artifacts:        []string{"claude_plans", "transcript", "git_diff"},
			Notes:            "Claude Desktop / Remote Control session with live transcript streaming and archive sync.",
		}
	}
	if normProv == "codex" && normBack == BackendApp {
		return codexProfile(BackendApp, "ChatGPT / Codex app-server session; supports streaming, follow-up, steer, and remote approvals.")
	}
	for _, p := range DefaultProviderProfiles() {
		if p.Provider == normProv && p.Backend == normBack {
			return p
		}
	}
	return ProviderProfile{
		Provider:         normProv,
		DisplayName:      normProv,
		DefaultBackend:   normBack,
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
				Reason: cmp.Or(prof.UnavailableWhy, fmt.Sprintf("%s:%s does not support %s", prof.Provider, prof.Backend, capName)),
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
		return CapabilityStatus{OK: true, Via: r.Mechanism, ParallelSafe: r.ParallelSafe}
	}
	return EffectiveCapabilities{
		RemoteUI:       prof.RemoteUI,
		FollowUpIdle:   evalRule(prof.FollowUpIdle, "follow_up_idle"),
		QueueWhileBusy: evalRule(prof.QueueWhileBusy, "queue_while_busy"),
		SteerMidTurn:   evalRule(prof.SteerMidTurn, "steer_mid_turn"),
		LiveStream:     evalRule(prof.LiveStream, "live_stream"),
		RemoteApprove:  evalRule(prof.RemoteApprove, "remote_approve"),
		TurnReply:      evalRule(prof.TurnReplyCapture, "turn_reply"),
		ReadArtifacts: CapabilityStatus{
			OK:      true,
			Via:     "node_ws_rpc",
			Sources: slices.Clone(prof.Artifacts),
		},
	}
}

func spawnBackendOrder(normProv, requestedBackend string, profiles []ProviderProfile) []string {
	if requestedBackend != "" && requestedBackend != BackendAuto {
		return []string{requestedBackend}
	}
	defaultBack := BackendRex
	if normProv == "antigravity" {
		defaultBack = BackendApp
	}
	for _, p := range profiles {
		if p.Provider == normProv && p.DefaultBackend != "" {
			defaultBack = p.DefaultBackend
			break
		}
	}
	if defaultBack == BackendApp {
		return []string{BackendApp, BackendRex}
	}
	return []string{defaultBack, BackendApp}
}

func buildSpawnUnavailableError(device, normProv, requestedBackend, explicitWhy string, hasAnyProfile, hasRequestedProfile bool, availBackends []string) *CapabilityError {
	alts := make([]string, 0, len(availBackends))
	for _, b := range availBackends {
		alts = append(alts, "backend:"+b)
	}
	code := ErrCodeCapabilityUnavailable
	reason := explicitWhy
	switch {
	case requestedBackend != "" && requestedBackend != BackendAuto && hasAnyProfile && !hasRequestedProfile:
		code = ErrCodeCapabilityUnsupported
		reason = fmt.Sprintf("provider %s does not support backend %q", normProv, requestedBackend)
	case requestedBackend != "" && requestedBackend != BackendAuto && reason == "":
		reason = fmt.Sprintf("provider %s with backend %q is not available on %s", normProv, requestedBackend, device)
	case reason == "":
		reason = fmt.Sprintf("provider %s is not installed or available on %s", normProv, device)
	}
	return &CapabilityError{
		Code:                  code,
		Device:                device,
		Provider:              normProv,
		Backend:               requestedBackend,
		Capability:            "spawn",
		Reason:                reason,
		SupportedAlternatives: alts,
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
			Reason:     fmt.Sprintf("invalid provider slug %q", provider),
		}
	}
	order := spawnBackendOrder(normProv, requestedBackend, profiles)
	if len(profiles) == 0 {
		return order[0], nil
	}
	availBackends := make([]string, 0, 2)
	var explicitWhy string
	hasAnyProfile := false
	hasRequestedProfile := false
	for _, p := range profiles {
		if p.Provider != normProv {
			continue
		}
		hasAnyProfile = true
		if p.Backend == requestedBackend {
			hasRequestedProfile = true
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
	return "", buildSpawnUnavailableError(device, normProv, requestedBackend, explicitWhy, hasAnyProfile, hasRequestedProfile, availBackends)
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

// EvaluateRespondPendingCapability checks whether a pending permission or question on sess can be answered remotely.
func EvaluateRespondPendingCapability(sess Session, actionID string) *CapabilityError {
	if sess.State == "closed" || sess.State == "exited" {
		return &CapabilityError{
			Code:         ErrCodeSessionClosed,
			Provider:     sess.Harness,
			Backend:      sess.Backend,
			Device:       sess.Device,
			SessionID:    sess.SessionID,
			Capability:   "remote_approve",
			SessionState: sess.State,
			Reason:       fmt.Sprintf("session %s is closed (%s)", cmp.Or(sess.Name, sess.SessionID), cmp.Or(sess.CloseReason, "ended")),
		}
	}
	if !IsWaitingState(sess.State) {
		return &CapabilityError{
			Code:                  ErrCodeActionResolved,
			Provider:              sess.Harness,
			Backend:               sess.Backend,
			Device:                sess.Device,
			SessionID:             sess.SessionID,
			Capability:            "remote_approve",
			SessionState:          sess.State,
			Reason:                fmt.Sprintf("session %s is %s and no longer waiting for approval or input", cmp.Or(sess.Name, sess.SessionID), sess.State),
			SupportedAlternatives: []string{"fleet_inspect_agent"},
		}
	}
	curActionID := strings.TrimSpace(sess.PendingAction["action_id"])
	if cleanReq := strings.TrimSpace(actionID); cleanReq != "" && curActionID != "" && cleanReq != curActionID {
		return &CapabilityError{
			Code:          ErrCodeActionResolved,
			Provider:      sess.Harness,
			Backend:       sess.Backend,
			Device:        sess.Device,
			SessionID:     sess.SessionID,
			Capability:    "remote_approve",
			SessionState:  sess.State,
			Reason:        fmt.Sprintf("pending action %q was already resolved or superseded by %q", cleanReq, curActionID),
			PendingAction: sess.PendingAction,
		}
	}
	if sess.Capabilities.RemoteApprove.OK {
		return nil
	}
	uiHint := cmp.Or(sess.Capabilities.RemoteUI, "provider app")
	return &CapabilityError{
		Code:                  cmp.Or(sess.Capabilities.RemoteApprove.Code, ErrCodeCapabilityUnsupported),
		Provider:              sess.Harness,
		Backend:               sess.Backend,
		Device:                sess.Device,
		SessionID:             sess.SessionID,
		Capability:            "remote_approve",
		SessionState:          sess.State,
		Reason:                cmp.Or(sess.Capabilities.RemoteApprove.Reason, fmt.Sprintf("%s:%s does not support remote_approve; respond in %s", sess.Harness, sess.Backend, uiHint)),
		SupportedAlternatives: []string{"respond_in_" + uiHint, "fleet_inspect_agent"},
		PendingAction:         sess.PendingAction,
		FallbackLinks:         slices.Clone(sess.FallbackLinks),
	}
}
