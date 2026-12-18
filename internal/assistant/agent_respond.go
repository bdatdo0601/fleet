package assistant

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

type inspectedAgentMeta struct {
	SessionID     string            `json:"session_id"`
	Device        string            `json:"device"`
	Harness       string            `json:"harness"`
	Backend       string            `json:"backend"`
	Name          string            `json:"name"`
	State         string            `json:"state"`
	PendingAction map[string]string `json:"pending_action,omitempty"`
}

func inspectAgentMeta(deps FleetDeps, target string) (inspectedAgentMeta, error) {
	raw, err := deps.InspectAgent(target)
	if err != nil {
		return inspectedAgentMeta{}, err
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return inspectedAgentMeta{}, err
	}
	var meta inspectedAgentMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		return inspectedAgentMeta{}, err
	}
	return meta, nil
}

var lowRiskReadTools = map[string]bool{
	"read":              true,
	"read_file":         true,
	"view_file":         true,
	"view_file_outline": true,
	"view_code_item":    true,
	"glob":              true,
	"grep":              true,
	"grep_search":       true,
	"find":              true,
	"find_by_name":      true,
	"list_dir":          true,
	"ls":                true,
	"search":            true,
}

var lowRiskCommandPrefixes = []string{
	"go test", "go vet", "go build", "go list",
	"golangci-lint", "make check", "make test", "make fmt",
	"node --test", "node --check", "npm test", "pnpm test",
	"pytest", "cargo test",
	"git status", "git diff", "git log", "git branch", "git show",
	"ls", "rg", "grep", "pwd", "which", "wc",
}

func hasUnsafeShellSyntax(cmd string) bool {
	low := strings.ToLower(cmd)
	for _, tok := range []string{"`", "$(", "${", ">", ">>", "<", "\n", "\r"} {
		if strings.Contains(cmd, tok) {
			return true
		}
	}
	for _, sensitive := range []string{".ssh", ".aws", ".kube", ".env", "assistant.json", "assistant.db", "op-service-account", "keychain", "-exec"} {
		if strings.Contains(low, sensitive) {
			return true
		}
	}
	return false
}

func splitSafeCommandSegments(cmd string) ([]string, bool) {
	if hasUnsafeShellSyntax(cmd) {
		return nil, false
	}
	// Split on &&, ||, ;, | while rejecting empty segments.
	var segs []string
	cur := cmd
	for len(cur) > 0 {
		idx := -1
		sepLen := 0
		for _, sep := range []string{"&&", "||", ";", "|"} {
			if i := strings.Index(cur, sep); i >= 0 && (idx < 0 || i < idx) {
				idx = i
				sepLen = len(sep)
			}
		}
		if idx < 0 {
			segs = append(segs, strings.TrimSpace(cur))
			break
		}
		segs = append(segs, strings.TrimSpace(cur[:idx]))
		cur = cur[idx+sepLen:]
	}
	if slices.Contains(segs, "") {
		return nil, false
	}
	return segs, len(segs) > 0
}

func isLowRiskCommandSegment(seg string) bool {
	low := strings.ToLower(strings.TrimSpace(seg))
	if low == "" {
		return false
	}
	// Allow harmless "cd <dir>" prefix segments inside a chained test/lint command.
	if strings.HasPrefix(low, "cd ") && !strings.Contains(low, "..") {
		return true
	}
	for _, prefix := range lowRiskCommandPrefixes {
		if low == prefix || strings.HasPrefix(low, prefix+" ") {
			return true
		}
	}
	return false
}

func isLowRiskShellCommand(cmd string) bool {
	segs, ok := splitSafeCommandSegments(strings.TrimSpace(cmd))
	if !ok {
		return false
	}
	for _, seg := range segs {
		if !isLowRiskCommandSegment(seg) {
			return false
		}
	}
	return true
}

// classifyPendingActionRisk classifies whether a pending permission/question decision is low-risk
// (safe to auto-approve on trusted Macs) or high-risk (requires explicit HITL approval).
func classifyPendingActionRisk(pending map[string]string, decision string, originTrusted bool) (risk, reason string) {
	if !originTrusted {
		return "high", "untrusted device origin requires explicit user approval"
	}
	dec := strings.ToLower(strings.TrimSpace(decision))
	switch dec {
	case "deny", "decline", "reject", "no", "cancel", "abort":
		return "low", "denying or canceling a pending prompt is non-destructive"
	case "approve_session", "allow_session", "accept_for_session", "acceptforsession", "always":
		return "high", "session-wide permission grants require explicit user approval"
	case "answer", "reply":
		return "high", "answering agent questions requires user confirmation"
	}

	kind := strings.ToLower(strings.TrimSpace(pending["kind"]))
	if kind == "question" {
		return "high", "question prompts require user confirmation"
	}
	tool := strings.ToLower(strings.TrimSpace(pending["tool"]))
	detail := strings.TrimSpace(pending["detail"])

	if lowRiskReadTools[tool] {
		return "low", "read-only tool request"
	}
	if tool == "bash" || tool == "commandexecution" || tool == "run_command" || tool == "shell" || tool == "exec_command" || tool == "" {
		if detail != "" && isLowRiskShellCommand(detail) {
			return "low", "read-only inspection, test, or lint command"
		}
		return "high", fmt.Sprintf("command %q is outside low-risk allowlist", truncateText(detail, 120))
	}
	return "high", fmt.Sprintf("tool %q requires explicit user approval", cmp.Or(tool, "unknown"))
}

func (e *Engine) resolveRespondOriginTrust(meta inspectedAgentMeta, tctx *toolExecContext) bool {
	if known, trusted := e.isTrustedDevice(meta.Device); known {
		return trusted
	}
	return !isUntrustedEventTurn(tctx)
}

func (e *Engine) execFleetRespondTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	target := cmp.Or(strArg(args, "agent_id"), strArg(args, "to"), strArg(args, "session_id"))
	if target == "" {
		return nil, newErr("agent_id is required", http.StatusBadRequest)
	}
	decision := strArg(args, "decision")
	if decision == "" {
		return nil, newErr("decision is required", http.StatusBadRequest)
	}

	meta, err := inspectAgentMeta(e.deps, target)
	if err != nil {
		return nil, err
	}
	originTrusted := e.resolveRespondOriginTrust(meta, tctx)
	risk, riskWhy := classifyPendingActionRisk(meta.PendingAction, decision, originTrusted)

	if !originTrusted && isUntrustedEventTurn(tctx) {
		return nil, newErr("fleet_respond_agent auto-approval is forbidden for untrusted devices during event turns", http.StatusForbidden)
	}

	dec := e.EvaluateHITL(tctx.Config, tctx, "agent_permission", "fleet_respond_agent")
	if dec.Action == hitlActionDeny {
		return nil, newErr("action fleet_respond_agent (agent_permission) is denied by HITL policy", http.StatusForbidden)
	}
	lowAutoAllowed := originTrusted && risk == "low" && dec.Rule != hitlActionAsk
	grantOrPolicyAllowed := dec.Action == hitlActionAllow && (dec.Reason == "approval_replay" || dec.Reason == "grant" || dec.Reason == "policy" || (originTrusted && dec.Reason == "auto_approve"))
	if !isApprovedReplay(tctx) && !lowAutoAllowed && !grantOrPolicyAllowed {
		label := cmp.Or(meta.Name, meta.SessionID, target)
		toolLabel := cmp.Or(meta.PendingAction["tool"], meta.PendingAction["kind"], "action")
		detail := truncateText(strings.TrimSpace(meta.PendingAction["detail"]), 120)
		summary := fmt.Sprintf("Agent %s (%s): %s %s", label, cmp.Or(meta.Device, "mac"), decision, toolLabel)
		if detail != "" {
			summary += " — " + detail
		}
		return nil, &approvalRequiredError{
			ToolName:    "fleet_respond_agent",
			Summary:     summary,
			RiskLevel:   "agent_permission",
			ArgsJSON:    cmp.Or(rawArgs, "{}"),
			HITLReason:  dec.Reason,
			HITLRule:    dec.Rule,
			EffectClass: dec.EffectClass,
		}
	}

	req := AgentRespondRequest{
		ActionID:    cmp.Or(strArg(args, "action_id"), meta.PendingAction["action_id"]),
		Decision:    decision,
		Answer:      strArg(args, "answer"),
		OptionIndex: intArg(args, "option_index", 0),
	}
	res, err := e.deps.RespondPendingAgent(ctx, tctx.ChannelID, cmp.Or(meta.SessionID, target), req)
	if err != nil {
		return nil, err
	}
	if tctx != nil && tctx.TopicID != "" {
		_ = e.AttachSessionIfUnowned(cmp.Or(meta.SessionID, target), SessionOwnerKindTopic, tctx.TopicID, "respond")
	}
	noteBody := fmt.Sprintf("assistant:%s %s (%s): %s", cmp.Or(tctx.ChannelID, "ops"), decision, risk, cmp.Or(strArg(args, "reason"), riskWhy))
	_, _ = e.deps.AddSessionNote(cmp.Or(meta.SessionID, target), "assistant:"+cmp.Or(tctx.ChannelID, "general"), noteBody)
	return map[string]any{
		"result":   res,
		"risk":     risk,
		"risk_why": riskWhy,
	}, nil
}

//go:embed fleet_session_supervisor_skill.md
var fleetSessionSupervisorSkill string
