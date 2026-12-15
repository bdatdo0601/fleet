package assistant

import (
	"cmp"
	"strings"
)

func newMCPElicitationApprovalError(ch MCPElicitationChallenge, rawCh []byte) *approvalRequiredError {
	return &approvalRequiredError{
		ToolName:    MCPElicitationApprovalTool,
		ServerName:  ch.ServerName,
		Summary:     cmp.Or(ch.Title, "Confirm "+ch.FullToolName),
		RiskLevel:   "mcp_elicitation",
		ArgsJSON:    string(rawCh),
		HITLReason:  "mcp_elicitation",
		HITLRule:    "policy:mcp_elicitation=ask",
		EffectClass: HITLClassExternalEffect,
	}
}

func hitlEffectClassForRisk(riskLevel, toolName string) string {
	switch strings.ToLower(strings.TrimSpace(riskLevel)) {
	case "sandbox_exec":
		if strings.EqualFold(strings.TrimSpace(toolName), "sandbox_exec") {
			return HITLClassReadOnly
		}
		return HITLClassExternalEffect
	case "vault_write", "vault_delete", "agent_spawn", "agent_kill", "agent_permission", "custom_tool_exec":
		return HITLClassInternalWrite
	case "host_exec", "host_write", "host_acl_grant", "lighthouse_spawn", "hitl_policy":
		return HITLClassHostPrivileged
	default:
		return HITLClassExternalEffect
	}
}

func formatHITLRuleLabel(dom, cleanRisk, rule, eff string) string {
	if rule != "" {
		return cmp.Or(dom, "default") + ":" + cmp.Or(cleanRisk, eff) + "=" + rule
	}
	if dom != "" {
		return dom + ":" + eff
	}
	return eff
}

func firstPositiveInt64(ids []int64) int64 {
	for _, id := range ids {
		if id > 0 {
			return id
		}
	}
	return 0
}

func (e *Engine) recordHITLDecision(tctx *toolExecContext, approvalID, outcome string, dec HITLDecision, toolName, riskLevel string) {
	if e == nil || e.store == nil {
		return
	}
	chID, topicID, digestID := "", "", ""
	var rawID int64
	trustVerdict := TrustVerdictTrusted
	if tctx != nil {
		chID = tctx.ChannelID
		topicID = tctx.TopicID
		digestID = tctx.TriggerDigestID
		rawID = firstPositiveInt64(tctx.TriggerEventIDs)
		if isUntrustedEventTurn(tctx) {
			trustVerdict = TrustVerdictUntrusted
		}
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		Stage:        DecisionStageHITL,
		Outcome:      outcome,
		ActorType:    ActorTypePolicy,
		ActorID:      dec.Rule,
		Reason:       dec.Reason,
		ApprovalID:   approvalID,
		DigestID:     digestID,
		RawEventID:   rawID,
		TopicID:      topicID,
		ChannelID:    chID,
		TrustVerdict: trustVerdict,
		Metadata: func() map[string]any {
			m := map[string]any{
				"tool_name":    toolName,
				"risk_level":   riskLevel,
				"effect_class": dec.EffectClass,
				"domain":       dec.Domain,
			}
			if dec.Scorecard != nil {
				m["scorecard"] = dec.Scorecard
			}
			return m
		}(),
	})
}

func approvalUntrustedEventsForTurn(opts turnOptions) []UntrustedEventRef {
	if !opts.UntrustedEvent {
		return nil
	}
	return NormalizeUntrustedEventRefs(opts.UntrustedEvents)
}

func approvalUntrustedEventsForCtx(tctx *toolExecContext) []UntrustedEventRef {
	if !isUntrustedEventTurn(tctx) || tctx == nil {
		return nil
	}
	return NormalizeUntrustedEventRefs(tctx.UntrustedEvents)
}

func approvalResumeUntrustedState(apr *Approval, payload map[string]any) (bool, []UntrustedEventRef) {
	if apr == nil {
		return false, nil
	}
	trustEvent, _ := payload["trust_event"].(bool)
	if !apr.UntrustedTurn || trustEvent {
		return false, nil
	}
	return true, apr.UntrustedEvents
}

func clearUntrustedEventContext(tctx *toolExecContext) {
	if tctx == nil {
		return
	}
	tctx.UntrustedEvent = false
	tctx.UntrustedEventSet = true
	tctx.UntrustedEvents = nil
}

// TrustedOverride reports whether an approval inside this bridge trusted the triggering event.
func (b *codeToolBridge) TrustedOverride() bool {
	return b != nil && b.trustedOverride.Load()
}

func (b *codeToolBridge) applyTrustedOverride(localCtx *toolExecContext) {
	if b != nil && b.trustedOverride.Load() {
		clearUntrustedEventContext(localCtx)
	}
}

func (b *codeToolBridge) recordTrustedApprovalDecision(dec codeApprovalDecision, localCtx *toolExecContext) {
	if dec.Approved && dec.TrustEvent {
		if b != nil {
			b.trustedOverride.Store(true)
		}
		clearUntrustedEventContext(localCtx)
	}
}

func appendUntrustedEventDiscordField(fields []map[string]any, apr Approval) []map[string]any {
	if !apr.UntrustedTurn {
		return fields
	}
	return append(fields, map[string]any{
		"name":   "Untrusted Event",
		"value":  cmp.Or(FormatUntrustedEventRefs(apr.UntrustedEvents), "untrusted turn (manage trust rules in Fleet Console)"),
		"inline": false,
	})
}
