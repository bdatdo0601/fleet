package assistant

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	hitlActionAllow = "allow"
	hitlActionAsk   = "ask"
	hitlActionDeny  = "deny"
)

// HITLDecision describes the unified HITL gate decision for a tool invocation or pending challenge.
type HITLDecision struct {
	Action string     `json:"action"`
	Reason string     `json:"reason"`
	Domain string     `json:"domain,omitempty"`
	Rule   string     `json:"rule,omitempty"`
	Grant  *AuthGrant `json:"grant,omitempty"`
}

var hitlDomainsCatalog = []struct {
	Domain      string   `json:"domain"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	RiskLevels  []string `json:"risk_levels"`
}{
	{
		Domain:      "vault",
		Label:       "Vault Writes & Deletes",
		Description: "Writing or deleting vault notes outside auto-write directories",
		RiskLevels:  []string{"vault_write", "vault_delete"},
	},
	{
		Domain:      "sandbox",
		Label:       "Sandbox & Custom Tools",
		Description: "Code Mode execution outside direct chat, internet access, package installs, and custom tool execution",
		RiskLevels:  []string{"sandbox_exec", "sandbox_internet", "sandbox_packages", "custom_tool_exec"},
	},
	{
		Domain:      "agents",
		Label:       "Fleet Agents",
		Description: "Spawning, stopping, or responding to agent permission prompts",
		RiskLevels:  []string{"agent_spawn", "agent_kill", "agent_permission"},
	},
	{
		Domain:      "external_mcp",
		Label:       "External Tools, Credentials & MCP",
		Description: "Approval-gated MCP tools, MCP elicitations, personal MCP actions, external writes, and 1Password HTTP requests",
		RiskLevels:  []string{"external", "external_write", "mcp_elicitation", "personal_mcp", "credential_http"},
	},
	{
		Domain:      "config_tools",
		Label:       "Config, MCP, Credentials & Skills",
		Description: "Updating assistant settings, MCP servers, credentials, custom tool definitions, and skills",
		RiskLevels:  []string{"assistant_config", "mcp_config", "credential_write", "custom_tool", "skill_install", "skill_remove"},
	},
	{
		Domain:      "host",
		Label:       "Host Machine & Lighthouse",
		Description: "Host shell execution, editing/writing host paths, and spawning lighthouse workers",
		RiskLevels:  []string{"host_exec", "host_write", "lighthouse_spawn"},
	},
}

func hitlDomainForRisk(riskLevel string) string {
	switch strings.ToLower(strings.TrimSpace(riskLevel)) {
	case "vault_write", "vault_delete":
		return "vault"
	case "sandbox_exec", "sandbox_internet", "sandbox_packages", "custom_tool_exec":
		return "sandbox"
	case "agent_spawn", "agent_kill", "agent_permission":
		return "agents"
	case "external", "external_write", "mcp_elicitation", "personal_mcp", "credential_http":
		return "external_mcp"
	case "assistant_config", "mcp_config", "credential_write", "custom_tool", "skill_install", "skill_remove":
		return "config_tools"
	case "host_exec", "host_write", "lighthouse_spawn":
		return "host"
	default:
		return ""
	}
}

func effectiveHITLRule(h HITLPolicyConfig, channelID, riskLevel string) string {
	cleanRisk := strings.ToLower(strings.TrimSpace(riskLevel))
	dom := hitlDomainForRisk(cleanRisk)
	chKey := strings.ToLower(strings.TrimSpace(channelID))
	if chKey != "" && len(h.ChannelPolicies) > 0 {
		if chPol, ok := h.ChannelPolicies[chKey]; ok {
			if m := lookupHITLPolicyRule(chPol, cleanRisk, dom); m != "" {
				return m
			}
		}
	}
	return lookupHITLPolicyRule(h.DefaultPolicy, cleanRisk, dom)
}

func lookupHITLPolicyRule(pol HITLDomainPolicy, cleanRisk, dom string) string {
	if cleanRisk != "" && len(pol.Risks) > 0 {
		if m := strings.ToLower(strings.TrimSpace(pol.Risks[cleanRisk])); isValidHITLMode(m) {
			return m
		}
	}
	if dom != "" && len(pol.Domains) > 0 {
		if m := strings.ToLower(strings.TrimSpace(pol.Domains[dom])); isValidHITLMode(m) {
			return m
		}
	}
	return ""
}

func effectiveHITLChannelSnapshot(cfg Config, channelID string) (domains, risks map[string]string, notes string) {
	h := normalizeHITLPolicyConfig(cfg.HITL)
	domains = make(map[string]string, len(hitlDomainsCatalog))
	for _, item := range hitlDomainsCatalog {
		rule := lookupHITLPolicyRule(h.DefaultPolicy, "", item.Domain)
		if rule == "" {
			if cfg.AutoApprove && item.Domain != "host" {
				rule = "auto"
			} else {
				rule = "ask"
			}
		}
		domains[item.Domain] = rule
	}
	risks = maps.Clone(h.DefaultPolicy.Risks)
	if risks == nil {
		risks = map[string]string{}
	}
	notes = h.DefaultPolicy.Notes
	chKey := strings.ToLower(strings.TrimSpace(channelID))
	if chKey != "" {
		if chPol, ok := h.ChannelPolicies[chKey]; ok {
			for dom, mode := range chPol.Domains {
				if isValidHITLMode(mode) {
					domains[dom] = mode
				}
			}
			for r, mode := range chPol.Risks {
				if isValidHITLMode(mode) {
					risks[r] = mode
				}
			}
			if chPol.Notes != "" {
				notes = chPol.Notes
			}
		}
	}
	return domains, risks, notes
}

func authGrantDuration(mode string) (time.Duration, bool) {
	switch mode {
	case AuthGrantModeTTL15m:
		return 15 * time.Minute, true
	case AuthGrantModeTTL30m:
		return 30 * time.Minute, true
	case AuthGrantModeTTL2h:
		return 2 * time.Hour, true
	default:
		return 0, false
	}
}

// EvaluateHITL resolves the approval action for a tool invocation or pending approval challenge.
func (e *Engine) EvaluateHITL(cfg Config, tctx *toolExecContext, riskLevel, _ string) HITLDecision {
	cleanRisk := strings.ToLower(strings.TrimSpace(riskLevel))
	dom := hitlDomainForRisk(cleanRisk)
	if tctx != nil && tctx.Source == "approval" {
		return HITLDecision{Action: hitlActionAllow, Reason: "approval_replay", Domain: dom}
	}
	if cleanRisk == "hitl_policy" {
		return HITLDecision{Action: hitlActionAsk, Reason: "mandatory_policy_confirm", Domain: dom}
	}
	chID := ""
	topicID := ""
	if tctx != nil {
		chID = tctx.ChannelID
		topicID = tctx.TopicID
	}
	rule := effectiveHITLRule(cfg.HITL, chID, cleanRisk)
	if isUntrustedEventTurn(tctx) {
		if rule == hitlActionDeny {
			return HITLDecision{Action: hitlActionDeny, Reason: "denied_by_policy", Domain: dom, Rule: rule}
		}
		return HITLDecision{Action: hitlActionAsk, Reason: "untrusted_turn", Domain: dom, Rule: rule}
	}
	if rule == hitlActionDeny {
		return HITLDecision{Action: hitlActionDeny, Reason: "denied_by_policy", Domain: dom, Rule: rule}
	}
	if tctx != nil && isDirectChatSource(tctx.Source) && !toolCtxDisablesHostTools(tctx) && cleanRisk != "model" {
		if grant := e.ActiveAuthGrant(chID, topicID); grant != nil && grant.Scope == AuthGrantScopeFull {
			return HITLDecision{Action: hitlActionAllow, Reason: "grant", Domain: dom, Rule: rule, Grant: grant}
		}
	}
	if rule == "auto" {
		if dom == "host" && toolCtxDisablesHostTools(tctx) {
			return HITLDecision{Action: hitlActionAsk, Reason: "background_host_blocked", Domain: dom, Rule: rule}
		}
		return HITLDecision{Action: hitlActionAllow, Reason: "policy", Domain: dom, Rule: rule}
	}
	if rule == hitlActionAsk {
		return HITLDecision{Action: hitlActionAsk, Reason: "policy", Domain: dom, Rule: rule}
	}
	if isMandatoryHITLRiskLevel(cleanRisk) {
		return HITLDecision{Action: hitlActionAsk, Reason: "mandatory_hitl", Domain: dom, Rule: rule}
	}
	if e.effectiveCtxAutoApprove(cfg, tctx) {
		return HITLDecision{Action: hitlActionAllow, Reason: "auto_approve", Domain: dom}
	}
	return HITLDecision{Action: hitlActionAsk, Reason: "default", Domain: dom}
}

func (e *Engine) checkToolHITL(tctx *toolExecContext, riskLevel, toolName, summary, argsJSON string) error {
	cfg := e.Config()
	if tctx != nil && tctx.Config.BaseURL != "" {
		cfg = tctx.Config
	}
	dec := e.EvaluateHITL(cfg, tctx, riskLevel, toolName)
	switch dec.Action {
	case hitlActionDeny:
		return newErr(fmt.Sprintf("action %s (%s) is denied by HITL policy", toolName, riskLevel), http.StatusForbidden)
	case hitlActionAllow:
		if dec.Reason == "grant" && dec.Grant != nil && tctx != nil {
			e.logAuthEvent(
				"hitl.grant_used",
				tctx.ChannelID,
				tctx.TopicID,
				dec.Grant.ApprovalID,
				"Action covered by full authorization grant",
				fmt.Sprintf("Executed %s (%s) under %s grant — Purpose: %s", toolName, riskLevel, dec.Grant.Mode, cmp.Or(dec.Grant.Purpose, "(none)")),
				map[string]any{
					"channel_id":  tctx.ChannelID,
					"topic_id":    tctx.TopicID,
					"tool_name":   toolName,
					"risk_level":  riskLevel,
					"domain":      dec.Domain,
					"grant_mode":  dec.Grant.Mode,
					"approval_id": dec.Grant.ApprovalID,
					"purpose":     dec.Grant.Purpose,
				},
			)
		}
		return nil
	default:
		return &approvalRequiredError{
			ToolName:  toolName,
			Summary:   summary,
			RiskLevel: riskLevel,
			ArgsJSON:  argsJSON,
		}
	}
}

func (e *Engine) logAuthEvent(eventType, channelID, topicID, subject, title, summary string, payload map[string]any) {
	if e == nil {
		return
	}
	e.log().Info("hitl audit event", "event_type", eventType, "channel_id", channelID, "topic_id", topicID, "summary", summary)
	if e.deps != nil {
		_, _, _ = e.deps.PublishEvent(events.Event{
			Type:      eventType,
			Severity:  "info",
			Source:    "assistant",
			Subject:   cmp.Or(subject, channelID),
			DedupeKey: fmt.Sprintf("%s:%s:%d", eventType, cmp.Or(subject, channelID), e.nowUTC().UnixNano()),
			Title:     title,
			Summary:   summary,
			Payload:   payload,
		})
	}
}

// GrantAuth activates a unified Full authorization grant for (channelID, topicID).
func (e *Engine) GrantAuth(channelID, topicID, mode, purpose, approvalID, grantedBy string) (AuthGrant, error) {
	if e == nil || e.store == nil {
		return AuthGrant{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	cleanMode := strings.ToLower(strings.TrimSpace(mode))
	if cleanMode == "" {
		cleanMode = cmp.Or(e.Config().HITL.DefaultGrantDuration, AuthGrantModeTTL30m)
	}
	if !isValidHITLGrantDuration(cleanMode) {
		return AuthGrant{}, newErr(fmt.Sprintf("invalid grant mode %q (expected ttl_15m, ttl_30m, ttl_2h, topic, or session)", mode), http.StatusBadRequest)
	}
	if cleanMode == AuthGrantModeTopic && cleanTop == "" {
		cleanMode = AuthGrantModeSession
	}
	storedTopic := cleanTop
	if cleanMode == AuthGrantModeSession {
		storedTopic = ""
	}
	ch, err := e.store.GetChannel(cleanCh)
	if err != nil {
		return AuthGrant{}, err
	}
	if ch == nil {
		return AuthGrant{}, newErr("channel not found", http.StatusNotFound)
	}
	expiresAt := ""
	if dur, isTTL := authGrantDuration(cleanMode); isTTL {
		expiresAt = e.nowUTC().Add(dur).Format(time.RFC3339)
	}
	g := AuthGrant{
		ChannelID:    ch.ID,
		TopicID:      storedTopic,
		ContextEpoch: ch.ContextEpoch,
		Mode:         cleanMode,
		Scope:        AuthGrantScopeFull,
		Purpose:      truncateText(strings.TrimSpace(purpose), 240),
		ApprovalID:   strings.TrimSpace(approvalID),
		GrantedBy:    cmp.Or(strings.TrimSpace(grantedBy), "user"),
		ExpiresAt:    expiresAt,
	}
	if uErr := e.store.UpsertAuthGrant(g); uErr != nil {
		return AuthGrant{}, uErr
	}
	scopeDesc := cleanMode
	if expiresAt != "" {
		scopeDesc += " until " + expiresAt
	}
	e.logAuthEvent(
		"hitl.grant_started",
		g.ChannelID,
		g.TopicID,
		cmp.Or(g.ApprovalID, g.ChannelID),
		"Full authorization grant started",
		fmt.Sprintf("Started full authorization grant (%s) — Purpose: %s", scopeDesc, cmp.Or(g.Purpose, "(none)")),
		map[string]any{
			"channel_id":  g.ChannelID,
			"topic_id":    g.TopicID,
			"mode":        g.Mode,
			"scope":       g.Scope,
			"purpose":     g.Purpose,
			"approval_id": g.ApprovalID,
			"granted_by":  g.GrantedBy,
			"expires_at":  g.ExpiresAt,
		},
	)
	e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: g.ChannelID, TopicID: cleanTop})
	return g, nil
}

// ActiveAuthGrant returns the currently valid Full authorization grant for (channelID, topicID), if any.
func (e *Engine) ActiveAuthGrant(channelID, topicID string) *AuthGrant {
	if e == nil || e.store == nil {
		return nil
	}
	ch, err := e.store.GetChannel(cmp.Or(strings.TrimSpace(channelID), "general"))
	if err != nil || ch == nil {
		return nil
	}
	active, expired, gErr := e.store.GetActiveAuthGrant(ch.ID, topicID, ch.ContextEpoch, e.nowUTC())
	if gErr != nil {
		return nil
	}
	for _, ex := range expired {
		e.logAuthEvent(
			"hitl.grant_ended",
			ex.ChannelID,
			ex.TopicID,
			cmp.Or(ex.ApprovalID, ex.ChannelID),
			"Full authorization grant expired",
			fmt.Sprintf("Full authorization %s grant ended (expired/epoch changed) — Purpose: %s", ex.Mode, cmp.Or(ex.Purpose, "(none)")),
			map[string]any{
				"channel_id":  ex.ChannelID,
				"topic_id":    ex.TopicID,
				"mode":        ex.Mode,
				"scope":       ex.Scope,
				"purpose":     ex.Purpose,
				"approval_id": ex.ApprovalID,
				"reason":      "expired",
			},
		)
		e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: ex.ChannelID, TopicID: ex.TopicID})
	}
	return active
}

// ListActiveAuthGrants returns all active unified grants for channelID.
func (e *Engine) ListActiveAuthGrants(channelID string) []AuthGrant {
	if e == nil || e.store == nil {
		return nil
	}
	ch, err := e.store.GetChannel(cmp.Or(strings.TrimSpace(channelID), "general"))
	if err != nil || ch == nil {
		return nil
	}
	active, expired, err := e.store.ListChannelAuthGrants(ch.ID, ch.ContextEpoch, e.nowUTC())
	if err != nil {
		return nil
	}
	for _, ex := range expired {
		e.logAuthEvent(
			"hitl.grant_ended",
			ex.ChannelID,
			ex.TopicID,
			cmp.Or(ex.ApprovalID, ex.ChannelID),
			"Full authorization grant expired",
			fmt.Sprintf("Full authorization %s grant ended (expired) — Purpose: %s", ex.Mode, cmp.Or(ex.Purpose, "(none)")),
			map[string]any{"channel_id": ex.ChannelID, "topic_id": ex.TopicID, "mode": ex.Mode, "reason": "expired"},
		)
	}
	return active
}

// RevokeAuthGrant revokes an active unified grant for (channelID, topicID) and cleans up legacy host_exec grants.
func (e *Engine) RevokeAuthGrant(channelID, topicID, reason string) error {
	if e == nil || e.store == nil {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	cleanReason := cmp.Or(strings.TrimSpace(reason), "revoked")

	removed, err := e.store.DeleteAuthGrant(cleanCh, cleanTop)
	if err != nil {
		return err
	}
	if removed == nil && cleanTop != "" && cleanReason != "topic_closed" {
		removed, err = e.store.DeleteAuthGrant(cleanCh, "")
		if err != nil {
			return err
		}
	}
	if removed != nil {
		e.logAuthEvent(
			"hitl.grant_ended",
			removed.ChannelID,
			removed.TopicID,
			cmp.Or(removed.ApprovalID, removed.ChannelID),
			"Full authorization grant ended",
			fmt.Sprintf("Full authorization %s grant ended (%s) — Purpose: %s", removed.Mode, cleanReason, cmp.Or(removed.Purpose, "(none)")),
			map[string]any{
				"channel_id":  removed.ChannelID,
				"topic_id":    removed.TopicID,
				"mode":        removed.Mode,
				"scope":       removed.Scope,
				"purpose":     removed.Purpose,
				"approval_id": removed.ApprovalID,
				"reason":      cleanReason,
			},
		)
	}
	_ = e.RevokeTopicHostExecGrant(cleanCh, cleanTop)
	if cleanTop != "" && cleanReason != "topic_closed" {
		_ = e.RevokeTopicHostExecGrant(cleanCh, "")
	}
	e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: cleanCh, TopicID: cleanTop})
	return nil
}
