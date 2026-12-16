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

	// Canonical Tool Effect Classes.
	HITLClassReadOnly       = "read_only"
	HITLClassInternalWrite  = "internal_write"
	HITLClassExternalEffect = "external_effect"
	HITLClassHostPrivileged = "host_privileged"
)

// HITLDecision describes the unified HITL gate decision for a tool invocation or pending challenge.
type HITLDecision struct {
	Action      string         `json:"action"`
	Reason      string         `json:"reason"`
	Domain      string         `json:"domain,omitempty"`
	Rule        string         `json:"rule,omitempty"`
	EffectClass string         `json:"effect_class,omitempty"`
	Grant       *AuthGrant     `json:"grant,omitempty"`
	Scorecard   *HITLScorecard `json:"scorecard,omitempty"`
}

type approvalRequiredError struct {
	ToolName    string
	ServerName  string
	Summary     string
	RiskLevel   string
	ArgsJSON    string
	rawArgsJSON string
	CallID      string
	HITLReason  string
	HITLRule    string
	EffectClass string
	Scorecard   *HITLScorecard
}

func (e *approvalRequiredError) Error() string { return "approval required: " + e.Summary }

// DecideApprovalOpts configures how a pending HITL approval is resolved.
type DecideApprovalOpts struct {
	Approve         bool
	Scope           string
	Note            string
	ApprovalTicket  string
	TrustEvent      bool
	TrustEventScope string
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
		Description: "Host shell execution, editing/writing host paths, POSIX ACL path requests, and spawning lighthouse workers",
		RiskLevels:  []string{"host_exec", "host_write", "host_acl_grant", "lighthouse_spawn"},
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
	case "host_exec", "host_write", "host_acl_grant", "lighthouse_spawn":
		return "host"
	default:
		return ""
	}
}

func isOnceOnlyRiskLevel(riskLevel string) bool {
	switch strings.ToLower(strings.TrimSpace(riskLevel)) {
	case "host_exec", "host_write", "host_acl_grant", "lighthouse_spawn", "hitl_policy":
		return true
	default:
		return false
	}
}

func isWebOnlyApprovalRiskLevel(riskLevel string) bool {
	switch strings.ToLower(strings.TrimSpace(riskLevel)) {
	case "host_exec", "host_acl_grant":
		return true
	default:
		return false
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

// externalHITLPolicyAsks reports whether the configured HITL rule for external MCP tools is "ask".
// Tools their server does not flag skip approval, so an explicit "ask" rule must still gate them.
func externalHITLPolicyAsks(tctx *toolExecContext) bool {
	if tctx == nil {
		return false
	}
	return effectiveHITLRule(tctx.Config.HITL, tctx.ChannelID, "external") == hitlActionAsk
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

func isApprovedReplay(tctx *toolExecContext) bool {
	return tctx != nil && tctx.ApprovedReplay
}

func resolveApprovalResumeSource(originSource string) string {
	clean := strings.TrimSpace(originSource)
	if isBackgroundTurnSource(clean) {
		return clean
	}
	return "chat"
}

// EvaluateHITL resolves the approval action for a tool invocation or pending approval challenge.
func (e *Engine) EvaluateHITL(cfg Config, tctx *toolExecContext, riskLevel, toolName string) HITLDecision {
	cleanRisk := strings.ToLower(strings.TrimSpace(riskLevel))
	dom := hitlDomainForRisk(cleanRisk)
	eff := hitlEffectClassForRisk(cleanRisk, toolName)
	sc := e.ComputeHITLScorecard(cfg, tctx, cleanRisk, toolName, eff)
	if isApprovedReplay(tctx) {
		return attachScorecardDecision(HITLDecision{Action: hitlActionAllow, Reason: "approval_replay", Domain: dom, EffectClass: eff}, sc)
	}
	if cleanRisk == "hitl_policy" {
		if tctx == nil || !isDirectChatSource(tctx.Source) || isUntrustedEventTurn(tctx) || toolCtxDisablesHostTools(tctx) {
			return attachScorecardDecision(HITLDecision{Action: hitlActionDeny, Reason: "direct_chat_only", Domain: dom, Rule: "policy:hitl_policy=direct_chat_only", EffectClass: eff}, sc)
		}
		return attachScorecardDecision(HITLDecision{Action: hitlActionAsk, Reason: "mandatory_policy_confirm", Domain: dom, Rule: "policy:hitl_policy=once_only", EffectClass: eff}, sc)
	}
	chID, topicID := "", ""
	if tctx != nil {
		chID = tctx.ChannelID
		topicID = tctx.TopicID
	}
	rule := effectiveHITLRule(cfg.HITL, chID, cleanRisk)
	ruleLabel := formatHITLRuleLabel(dom, cleanRisk, rule, eff)
	if rule == hitlActionDeny {
		return attachScorecardDecision(HITLDecision{Action: hitlActionDeny, Reason: "denied_by_policy", Domain: dom, Rule: ruleLabel, EffectClass: eff}, sc)
	}
	if tctx != nil && tctx.ApprovalPolicy == ApprovalPolicyRequireApproval && !isOnceOnlyRiskLevel(cleanRisk) {
		return attachScorecardDecision(HITLDecision{Action: hitlActionAsk, Reason: "thread_or_worker_require_approval", Domain: dom, Rule: "policy:" + ApprovalPolicyRequireApproval, EffectClass: eff}, sc)
	}
	if dec, handled := evaluateSpecialTurnHITL(cfg, tctx, sc, cleanRisk, toolName, dom, ruleLabel, rule, eff); handled {
		return dec
	}
	if cleanRisk == "custom_tool_exec" {
		if e.customToolRequiresManifestHITL(toolName, tctx) {
			return attachScorecardDecision(HITLDecision{Action: hitlActionAsk, Reason: "manifest_policy", Domain: dom, Rule: ruleLabel, EffectClass: eff}, sc)
		}
		if rule != hitlActionAsk {
			return attachScorecardDecision(HITLDecision{Action: hitlActionAllow, Reason: "user_space", Domain: dom, Rule: ruleLabel, EffectClass: eff}, sc)
		}
	}
	return attachScorecardDecision(e.evaluateTrustedTurnHITL(cfg, tctx, chID, topicID, cleanRisk, dom, rule, ruleLabel, eff), sc)
}

func evaluateSpecialTurnHITL(cfg Config, tctx *toolExecContext, sc HITLScorecard, cleanRisk, toolName, dom, ruleLabel, rule, eff string) (HITLDecision, bool) {
	if cleanRisk == "sandbox_exec" && strings.EqualFold(strings.TrimSpace(toolName), "sandbox_exec") {
		if rule == hitlActionAsk {
			return attachScorecardDecision(HITLDecision{Action: hitlActionAsk, Reason: "policy_ask", Domain: dom, Rule: ruleLabel, EffectClass: eff}, sc), true
		}
		reason := "user_space"
		if isUntrustedEventTurn(tctx) {
			reason = "read_only_sandbox"
		}
		return attachScorecardDecision(HITLDecision{Action: hitlActionAllow, Reason: reason, Domain: dom, Rule: ruleLabel, EffectClass: eff}, sc), true
	}
	if tctx != nil && isReadOnlyWorkerTurn(tctx.ApprovalPolicy, tctx.Visibility, isUntrustedEventTurn(tctx)) && isReadOnlyWorkerTool(toolName, tctx.RequiredTool) {
		return attachScorecardDecision(HITLDecision{Action: hitlActionAllow, Reason: "read_only_worker", Domain: dom, Rule: ruleLabel, EffectClass: HITLClassReadOnly}, sc), true
	}
	if dec, handled := evaluateScorecardSpecialTurn(cfg, tctx, sc, cleanRisk, toolName, dom, ruleLabel, rule, eff); handled {
		return dec, true
	}
	if cleanRisk == "sandbox_exec" {
		if rule == hitlActionAsk {
			return attachScorecardDecision(HITLDecision{Action: hitlActionAsk, Reason: "policy_ask", Domain: dom, Rule: ruleLabel, EffectClass: eff}, sc), true
		}
		return attachScorecardDecision(HITLDecision{Action: hitlActionAllow, Reason: "user_space", Domain: dom, Rule: ruleLabel, EffectClass: eff}, sc), true
	}
	return HITLDecision{}, false
}

func (e *Engine) customToolRequiresManifestHITL(toolName string, tctx *toolExecContext) bool {
	if e == nil {
		return false
	}
	cleanName := strings.TrimPrefix(strings.TrimSpace(toolName), "custom__")
	if cleanName == "" || cleanName == strings.TrimSpace(toolName) {
		return false
	}
	isDirectChat := tctx != nil && isDirectChatSource(tctx.Source)
	if v, err := e.vault(); err == nil {
		if b, bErr := v.LoadCustomToolBundle(cleanName); bErr == nil {
			return b.Manifest.RequireApproval || b.Manifest.Internet || (!isDirectChat && !b.Manifest.AllowBackground)
		}
	}
	if e.store != nil {
		if trust, ok, err := e.store.GetCustomToolTrust(cleanName); err == nil && ok {
			return trust.RequireApproval || trust.Internet || (!isDirectChat && !trust.AllowBackground)
		}
	}
	return true
}

func (e *Engine) evaluateTrustedTurnHITL(cfg Config, tctx *toolExecContext, chID, topicID, cleanRisk, dom, rule, ruleLabel, eff string) HITLDecision {
	if tctx != nil && isDirectChatSource(tctx.Source) && !toolCtxDisablesHostTools(tctx) && dom != "" && dom != "host" && cleanRisk != "model" {
		if grant := e.ActiveAuthGrantForDomain(chID, topicID, dom); grant != nil {
			return HITLDecision{Action: hitlActionAllow, Reason: "grant", Domain: dom, Rule: ruleLabel, EffectClass: eff, Grant: grant}
		}
	}
	if rule == "auto" {
		return HITLDecision{Action: hitlActionAllow, Reason: "policy_auto", Domain: dom, Rule: ruleLabel, EffectClass: eff}
	}
	if rule == hitlActionAsk {
		return HITLDecision{Action: hitlActionAsk, Reason: "policy_ask", Domain: dom, Rule: ruleLabel, EffectClass: eff}
	}
	if tctx != nil && tctx.ApprovalPolicy == ApprovalPolicyRequireApproval {
		return HITLDecision{Action: hitlActionAsk, Reason: "thread_or_worker_require_approval", Domain: dom, Rule: "policy:" + ApprovalPolicyRequireApproval, EffectClass: eff}
	}
	if e.effectiveCtxAutoApprove(cfg, tctx) {
		return HITLDecision{Action: hitlActionAllow, Reason: "auto_approve", Domain: dom, Rule: ruleLabel, EffectClass: eff}
	}
	return HITLDecision{Action: hitlActionAsk, Reason: "default_ask", Domain: dom, Rule: ruleLabel, EffectClass: eff}
}

func (e *Engine) checkToolHITL(tctx *toolExecContext, riskLevel, toolName, summary, argsJSON string) error {
	cfg := e.Config()
	if tctx != nil && tctx.Config.BaseURL != "" {
		cfg = tctx.Config
	}
	dec := e.EvaluateHITL(cfg, tctx, riskLevel, toolName)
	switch dec.Action {
	case hitlActionDeny:
		e.recordHITLDecision(tctx, "", "hitl_deny", dec, toolName, riskLevel)
		return newErr(fmt.Sprintf("action %s (%s) is denied by HITL policy (%s)", toolName, riskLevel, dec.Reason), http.StatusForbidden)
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
			ToolName:    toolName,
			Summary:     summary,
			RiskLevel:   riskLevel,
			ArgsJSON:    argsJSON,
			HITLReason:  dec.Reason,
			HITLRule:    dec.Rule,
			EffectClass: dec.EffectClass,
			Scorecard:   dec.Scorecard,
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

// GrantAuth activates a domain-scoped authorization grant for (channelID, topicID, domain).
func (e *Engine) GrantAuth(channelID, topicID, domain, mode, purpose, approvalID, grantedBy string) (AuthGrant, error) {
	if e == nil || e.store == nil {
		return AuthGrant{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	cleanDom := strings.ToLower(strings.TrimSpace(domain))
	if cleanDom == "" || !isValidHITLDomain(cleanDom) || cleanDom == "host" {
		return AuthGrant{}, newErr(fmt.Sprintf("invalid grant domain %q (host domain cannot be granted)", domain), http.StatusBadRequest)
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
		Domain:       cleanDom,
		ContextEpoch: ch.ContextEpoch,
		Mode:         cleanMode,
		Scope:        AuthGrantScopeDomain,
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
		"Domain authorization grant started",
		fmt.Sprintf("Started %s grant (%s) — Purpose: %s", g.Domain, scopeDesc, cmp.Or(g.Purpose, "(none)")),
		map[string]any{
			"channel_id":  g.ChannelID,
			"topic_id":    g.TopicID,
			"domain":      g.Domain,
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

// ActiveAuthGrantForDomain returns the currently valid authorization grant for (channelID, topicID, domain), if any.
func (e *Engine) ActiveAuthGrantForDomain(channelID, topicID, domain string) *AuthGrant {
	if e == nil || e.store == nil {
		return nil
	}
	ch, err := e.store.GetChannel(cmp.Or(strings.TrimSpace(channelID), "general"))
	if err != nil || ch == nil {
		return nil
	}
	active, expired, gErr := e.store.GetActiveAuthGrant(ch.ID, topicID, domain, ch.ContextEpoch, e.nowUTC())
	if gErr != nil {
		return nil
	}
	for _, ex := range expired {
		e.logAuthEvent(
			"hitl.grant_ended",
			ex.ChannelID,
			ex.TopicID,
			cmp.Or(ex.ApprovalID, ex.ChannelID),
			"Domain authorization grant expired",
			fmt.Sprintf("%s %s grant ended (expired/epoch changed) — Purpose: %s", ex.Domain, ex.Mode, cmp.Or(ex.Purpose, "(none)")),
			map[string]any{
				"channel_id":  ex.ChannelID,
				"topic_id":    ex.TopicID,
				"domain":      ex.Domain,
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

// ListActiveAuthGrants returns all active domain grants for channelID.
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
			"Domain authorization grant expired",
			fmt.Sprintf("%s %s grant ended (expired) — Purpose: %s", ex.Domain, ex.Mode, cmp.Or(ex.Purpose, "(none)")),
			map[string]any{"channel_id": ex.ChannelID, "topic_id": ex.TopicID, "domain": ex.Domain, "mode": ex.Mode, "reason": "expired"},
		)
	}
	return active
}

// RevokeAuthGrant revokes active domain grant(s) for (channelID, topicID, domain). If domain is empty, all domains for that scope are revoked.
func (e *Engine) RevokeAuthGrant(channelID, topicID, domain, reason string) error {
	if e == nil || e.store == nil {
		return nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	cleanDom := strings.ToLower(strings.TrimSpace(domain))
	cleanReason := cmp.Or(strings.TrimSpace(reason), "revoked")

	removed, err := e.store.DeleteAuthGrant(cleanCh, cleanTop, cleanDom)
	if err != nil {
		return err
	}
	if len(removed) == 0 && cleanTop != "" && cleanReason != "topic_closed" {
		removed, err = e.store.DeleteAuthGrant(cleanCh, "", cleanDom)
		if err != nil {
			return err
		}
	}
	for _, rm := range removed {
		e.logAuthEvent(
			"hitl.grant_ended",
			rm.ChannelID,
			rm.TopicID,
			cmp.Or(rm.ApprovalID, rm.ChannelID),
			"Domain authorization grant ended",
			fmt.Sprintf("%s %s grant ended (%s) — Purpose: %s", rm.Domain, rm.Mode, cleanReason, cmp.Or(rm.Purpose, "(none)")),
			map[string]any{
				"channel_id":  rm.ChannelID,
				"topic_id":    rm.TopicID,
				"domain":      rm.Domain,
				"mode":        rm.Mode,
				"scope":       rm.Scope,
				"purpose":     rm.Purpose,
				"approval_id": rm.ApprovalID,
				"reason":      cleanReason,
			},
		)
	}
	e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: cleanCh, TopicID: cleanTop})
	return nil
}

func (e *Engine) activateApprovedScopeGrant(apr Approval, cleanScope, storedNote string) {
	if apr.UntrustedTurn || apr.RiskLevel == "model" || isOnceOnlyRiskLevel(apr.RiskLevel) || cleanScope == HostExecScopeOnce {
		return
	}
	dom := cmp.Or(strings.TrimSpace(apr.Domain), hitlDomainForRisk(apr.RiskLevel))
	if dom == "" || dom == "host" {
		return
	}
	grantedBy := "web"
	if strings.Contains(strings.ToLower(storedNote), "discord") {
		grantedBy = "discord"
	}
	grantPurpose := truncateText(apr.Summary, 160)
	_, _ = e.GrantAuth(apr.ChannelID, apr.TopicID, dom, cleanScope, grantPurpose, apr.ID, grantedBy)
}

// DecideApprovalWithScope resolves a pending HITL approval with an optional scope ("once", "topic", "ttl_15m", "ttl_30m", "ttl_2h", or "session") or elicitation choice.
func (e *Engine) DecideApprovalWithScope(id string, approve bool, scope, note string) (Approval, error) {
	return e.DecideApprovalWithTicket(id, approve, scope, note, "")
}

// DecideApprovalWithTicket resolves a pending HITL approval and attaches an optional owner-signed approvalTicket.
func (e *Engine) DecideApprovalWithTicket(id string, approve bool, scope, note, approvalTicket string) (Approval, error) {
	return e.DecideApprovalWithOptions(id, DecideApprovalOpts{
		Approve:        approve,
		Scope:          scope,
		Note:           note,
		ApprovalTicket: approvalTicket,
	})
}

func normalizeApprovalDecisionScope(rawScope string) (rawChoice, cleanScope string) {
	rawChoice = strings.TrimSpace(rawScope)
	cleanScope = strings.ToLower(rawChoice)
	switch cleanScope {
	case "topic", AuthGrantModeTTL15m, AuthGrantModeTTL30m, AuthGrantModeTTL2h, AuthGrantModeSession:
	default:
		cleanScope = HostExecScopeOnce
	}
	return rawChoice, cleanScope
}

func resolveApprovalDecisionNote(opts DecideApprovalOpts, rawChoice, cleanScope, trustScope string) string {
	if storedNote := strings.TrimSpace(opts.Note); storedNote != "" {
		return storedNote
	}
	switch {
	case opts.Approve && opts.TrustEvent:
		return "trusted_event:" + trustScope
	case opts.Approve && cleanScope != HostExecScopeOnce:
		return "scope:" + cleanScope
	case rawChoice != "" && cleanScope == HostExecScopeOnce && !strings.EqualFold(rawChoice, HostExecScopeOnce):
		return "choice:" + rawChoice
	default:
		return ""
	}
}

func (e *Engine) logApprovalEventTrusted(apr Approval, trustScope string) {
	e.logAuthEvent(
		"hitl.event_trusted",
		apr.ChannelID,
		apr.TopicID,
		apr.ID,
		"Untrusted event trusted via HITL approval",
		fmt.Sprintf("Approved %s (%s) and trusted %s (%s)", apr.ToolName, apr.ID, cmp.Or(FormatUntrustedEventRefs(apr.UntrustedEvents), "untrusted event"), trustScope),
		map[string]any{
			"channel_id":        apr.ChannelID,
			"topic_id":          apr.TopicID,
			"approval_id":       apr.ID,
			"tool_name":         apr.ToolName,
			"trust_event_scope": trustScope,
			"untrusted_events":  apr.UntrustedEvents,
		},
	)
}

// DecideApprovalWithOptions resolves a pending HITL approval with optional ticket and trust-event handling.
func (e *Engine) DecideApprovalWithOptions(id string, opts DecideApprovalOpts) (Approval, error) {
	if opts.TrustEvent && !opts.Approve {
		return Approval{}, newErr("trust_event requires approve decision", http.StatusBadRequest)
	}
	trustScope := ""
	if opts.TrustEvent {
		var sErr error
		trustScope, sErr = NormalizeTrustEventScope(opts.TrustEventScope)
		if sErr != nil {
			return Approval{}, sErr
		}
	}
	rawChoice, cleanScope := normalizeApprovalDecisionScope(opts.Scope)
	storedNote := resolveApprovalDecisionNote(opts, rawChoice, cleanScope, trustScope)
	apr, err := e.store.DecideApproval(id, opts.Approve, storedNote)
	if err != nil {
		return Approval{}, err
	}
	userOutcome := "denied"
	if opts.Approve {
		userOutcome = "approved"
	}
	trustVerdict := TrustVerdictTrusted
	if apr.UntrustedTurn {
		trustVerdict = TrustVerdictUntrusted
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		Stage:        DecisionStageUser,
		Outcome:      userOutcome,
		ActorType:    ActorTypeUser,
		ActorID:      "user",
		Reason:       storedNote,
		ApprovalID:   apr.ID,
		DigestID:     apr.TriggerDigestID,
		RawEventID:   firstPositiveInt64(apr.TriggerEventIDs),
		TopicID:      apr.TopicID,
		ChannelID:    apr.ChannelID,
		TrustVerdict: trustVerdict,
		Metadata: map[string]any{
			"tool_name":    apr.ToolName,
			"risk_level":   apr.RiskLevel,
			"effect_class": apr.HITLEffectClass,
			"scope":        cleanScope,
			"trust_event":  opts.TrustEvent,
		},
	})
	if opts.Approve {
		e.activateApprovedScopeGrant(apr, cleanScope, storedNote)
		if opts.TrustEvent {
			e.logApprovalEventTrusted(apr, trustScope)
		}
	}
	receiptSource := "web"
	if strings.Contains(strings.ToLower(storedNote), "discord") {
		receiptSource = "discord"
	}
	_, _ = e.RecordReadReceipt(ReadReceiptInput{
		Source:      receiptSource,
		ChannelID:   apr.ChannelID,
		TopicID:     apr.TopicID,
		ApprovalIDs: []string{apr.ID},
	})
	e.publishEvent(StreamEvent{Type: "approval_decided", ChannelID: apr.ChannelID, TopicID: apr.TopicID, Data: apr})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: apr.ChannelID, TopicID: apr.TopicID})
	e.PublishAttentionUpdated("approval", "", "")
	if e.deliverCodeApprovalDecision(apr.ID, codeApprovalDecision{
		Approved:        opts.Approve,
		Scope:           cleanScope,
		Choice:          rawChoice,
		Note:            storedNote,
		ApprovalTicket:  strings.TrimSpace(opts.ApprovalTicket),
		TrustEvent:      opts.Approve && opts.TrustEvent,
		TrustEventScope: trustScope,
	}) {
		return apr, nil
	}
	payload := map[string]any{
		"approval_id": apr.ID,
		"approved":    opts.Approve,
		"scope":       cleanScope,
		"choice":      rawChoice,
	}
	if cleanTicket := strings.TrimSpace(opts.ApprovalTicket); cleanTicket != "" {
		payload["approval_ticket"] = cleanTicket
	}
	if opts.Approve && opts.TrustEvent {
		payload["trust_event"] = true
		payload["trust_event_scope"] = trustScope
	}
	_, _, err = e.store.EnqueueInboxTopic(apr.ChannelID, apr.TopicID, "approval", "apr:"+apr.ID, payload, "")
	if err != nil {
		return Approval{}, err
	}
	e.notify()
	return apr, nil
}
