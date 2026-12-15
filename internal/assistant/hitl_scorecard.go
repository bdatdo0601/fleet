package assistant

import (
	"cmp"
	"encoding/json"
	"strings"
)

const (
	// DefaultHITLScoreAutoMin is the minimum trust score required to auto-approve actions.
	DefaultHITLScoreAutoMin = 80
	// DefaultHITLScoreAskBelow is the score threshold below which all actions pause for approval.
	DefaultHITLScoreAskBelow = 20

	// HITLBandAuto indicates actions can execute without prompting (subject to explicit rules).
	HITLBandAuto = "auto"
	// HITLBandReadOnly indicates safe read-only inspection tools can run without prompting.
	HITLBandReadOnly = "read_only"
	// HITLBandAsk indicates the turn requires user approval.
	HITLBandAsk = "ask"
	// HITLBandDeny indicates policy denies the action outright.
	HITLBandDeny = "deny"
)

// HITLScorecardConfig tunes trust scorecard thresholds and optional scored host automation.
type HITLScorecardConfig struct {
	AutoMin             int  `json:"auto_min,omitempty"`
	AskBelow            *int `json:"ask_below,omitempty"`
	AllowScoredHostAuto bool `json:"allow_scored_host_auto,omitempty"`
}

// HITLScoreFactor captures one weighted signal contributing to an HITL trust scorecard.
type HITLScoreFactor struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Delta  int    `json:"delta"`
	Reason string `json:"reason"`
}

// HITLScorecard summarizes the computed trust score, routing band, and factor breakdown for an HITL check.
type HITLScorecard struct {
	Score    int               `json:"score"`
	Band     string            `json:"band"`
	AutoMin  int               `json:"auto_min"`
	AskBelow int               `json:"ask_below"`
	Factors  []HITLScoreFactor `json:"factors,omitempty"`
}

// DefaultHITLScorecardConfig returns the default 80/20 HITL trust scorecard settings.
func DefaultHITLScorecardConfig() HITLScorecardConfig {
	askBelow := DefaultHITLScoreAskBelow
	return HITLScorecardConfig{
		AutoMin:  DefaultHITLScoreAutoMin,
		AskBelow: &askBelow,
	}
}

func effectiveScorecardAskBelow(sc HITLScorecardConfig) int {
	if sc.AskBelow != nil {
		return *sc.AskBelow
	}
	return DefaultHITLScoreAskBelow
}

func isZeroHITLScorecardConfig(sc HITLScorecardConfig) bool {
	return sc.AutoMin == 0 && sc.AskBelow == nil && !sc.AllowScoredHostAuto
}

// NormalizeHITLScorecardConfig fills defaults while leaving invalid explicit bounds intact for validation.
func NormalizeHITLScorecardConfig(sc HITLScorecardConfig) HITLScorecardConfig {
	out := CopyHITLScorecardConfig(sc)
	if out.AutoMin == 0 {
		out.AutoMin = DefaultHITLScoreAutoMin
	}
	if out.AskBelow == nil {
		askBelow := DefaultHITLScoreAskBelow
		out.AskBelow = &askBelow
	}
	return out
}

// CopyHITLScorecardConfig deep-copies HITLScorecardConfig.
func CopyHITLScorecardConfig(sc HITLScorecardConfig) HITLScorecardConfig {
	out := sc
	if sc.AskBelow != nil {
		v := *sc.AskBelow
		out.AskBelow = &v
	}
	return out
}

// ValidateHITLScorecardConfig validates HITL trust scorecard thresholds.
func ValidateHITLScorecardConfig(sc HITLScorecardConfig) error {
	norm := NormalizeHITLScorecardConfig(sc)
	if norm.AutoMin < 1 || norm.AutoMin > 100 {
		return newErr("hitl.scorecard.auto_min must be between 1 and 100", 400)
	}
	askBelow := effectiveScorecardAskBelow(norm)
	if askBelow < 0 || askBelow > 99 {
		return newErr("hitl.scorecard.ask_below must be between 0 and 99", 400)
	}
	if askBelow > norm.AutoMin {
		return newErr("hitl.scorecard.ask_below cannot exceed hitl.scorecard.auto_min", 400)
	}
	return nil
}

func marshalScorecardJSON(sc *HITLScorecard) string {
	if sc == nil {
		return ""
	}
	b, err := json.Marshal(sc)
	if err != nil {
		return ""
	}
	return string(b)
}

func unmarshalScorecardJSON(raw string) *HITLScorecard {
	clean := strings.TrimSpace(raw)
	if clean == "" || clean == "null" {
		return nil
	}
	var sc HITLScorecard
	if err := json.Unmarshal([]byte(clean), &sc); err != nil {
		return nil
	}
	return &sc
}

func isOwnerTriggerActor(tctx *toolExecContext) bool {
	if tctx == nil {
		return false
	}
	actor := strings.ToLower(strings.TrimSpace(tctx.TriggerActor))
	if actor == "owner" || actor == "self" || actor == "user" {
		return true
	}
	if isSelf, _ := tctx.InboxPayload["is_self"].(bool); isSelf {
		return true
	}
	return false
}

func hasStructuredPluginSource(tctx *toolExecContext) bool {
	if tctx == nil {
		return false
	}
	for _, raw := range []string{tctx.TriggerSource, tctx.Source} {
		low := strings.ToLower(strings.TrimSpace(raw))
		if strings.HasPrefix(low, "plugin:") || strings.Contains(low, ":webhook") {
			return true
		}
	}
	for _, ref := range tctx.UntrustedEvents {
		low := strings.ToLower(strings.TrimSpace(ref.Source))
		if strings.HasPrefix(low, "plugin:") || strings.HasPrefix(low, "github:") {
			return true
		}
	}
	return false
}

func isVerifiedFleetTurnSource(src string) bool {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "chat", "approval", "timer", "schedule", "agent_reply", briefingRecheckSource, briefingSynthesizeSource, "briefing_synthesis":
		return true
	default:
		return false
	}
}

func (e *Engine) topicHasOwnerMessage(topicID string) bool {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return false
	}
	return e.store.TopicHasUserMessage(topicID)
}

func scorecardBandForScore(score, autoMin, askBelow int) string {
	if score >= autoMin {
		return HITLBandAuto
	}
	if score >= askBelow {
		return HITLBandReadOnly
	}
	return HITLBandAsk
}

func clampScorecardScore(score int) int {
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

func scoreActorFactor(tctx *toolExecContext, src string, untrusted bool) HITLScoreFactor {
	switch {
	case !untrusted && (isDirectChatSource(src) || isOwnerTriggerActor(tctx)):
		return HITLScoreFactor{Key: "actor", Label: "Owner identity", Delta: 40, Reason: "owner_identity"}
	case !untrusted && tctx != nil && (tctx.TriggerActor != "" || isUntrustedEventSource(src)):
		return HITLScoreFactor{Key: "actor", Label: "Trusted actor", Delta: 20, Reason: "trusted_actor"}
	case untrusted:
		return HITLScoreFactor{Key: "actor", Label: "Untrusted actor", Delta: -30, Reason: "untrusted_actor"}
	default:
		return HITLScoreFactor{Key: "actor", Label: "System trigger", Delta: 10, Reason: "system_trigger"}
	}
}

func (e *Engine) scoreLineageFactor(tctx *toolExecContext, src string, untrusted bool) HITLScoreFactor {
	topicID, chID, trigDigest := "", "", ""
	hasEventIDs := false
	if tctx != nil {
		topicID = strings.TrimSpace(tctx.TopicID)
		chID = strings.TrimSpace(tctx.ChannelID)
		trigDigest = strings.TrimSpace(tctx.TriggerDigestID)
		hasEventIDs = len(tctx.TriggerEventIDs) > 0
	}
	switch {
	case !untrusted && isDirectChatSource(src) && topicID != "":
		return HITLScoreFactor{Key: "lineage", Label: "Owner topic", Delta: 25, Reason: "owner_topic_lineage"}
	case topicID != "" && e.topicHasOwnerMessage(topicID):
		return HITLScoreFactor{Key: "lineage", Label: "Owner topic", Delta: 25, Reason: "owner_topic_lineage"}
	case topicID != "" || trigDigest != "" || (hasEventIDs && chID != ""):
		return HITLScoreFactor{Key: "lineage", Label: "Mapped channel/topic", Delta: 15, Reason: "mapped_channel_lineage"}
	case untrusted:
		return HITLScoreFactor{Key: "lineage", Label: "Detached external event", Delta: -15, Reason: "detached_external"}
	default:
		return HITLScoreFactor{Key: "lineage", Label: "Channel session", Delta: 10, Reason: "channel_session"}
	}
}

func scoreSourceFactor(tctx *toolExecContext, src, trigSrc string, untrusted bool) HITLScoreFactor {
	switch {
	case !untrusted && isVerifiedFleetTurnSource(cmp.Or(trigSrc, src)):
		return HITLScoreFactor{Key: "source", Label: "Verified Fleet source", Delta: 30, Reason: "verified_fleet_source"}
	case hasStructuredPluginSource(tctx):
		return HITLScoreFactor{Key: "source", Label: "Structured plugin event", Delta: 0, Reason: "structured_plugin_source"}
	default:
		return HITLScoreFactor{Key: "source", Label: "Unverified external source", Delta: -20, Reason: "untrusted_external_source"}
	}
}

func scoreBlastRadiusFactor(toolName, reqTool, eff string) HITLScoreFactor {
	switch {
	case eff == HITLClassReadOnly || isReadOnlyWorkerTool(toolName, reqTool):
		return HITLScoreFactor{Key: "blast_radius", Label: "Read-only action", Delta: 30, Reason: "read_only_action"}
	case eff == HITLClassInternalWrite:
		return HITLScoreFactor{Key: "blast_radius", Label: "Internal write", Delta: 0, Reason: "internal_write_action"}
	case eff == HITLClassHostPrivileged:
		return HITLScoreFactor{Key: "blast_radius", Label: "Host privileged", Delta: -30, Reason: "host_privileged_action"}
	default:
		return HITLScoreFactor{Key: "blast_radius", Label: "External effect", Delta: -25, Reason: "external_effect_action"}
	}
}

// ComputeHITLScorecard evaluates multi-factor trust signals into an auditable 0-100 scorecard.
func (e *Engine) ComputeHITLScorecard(cfg Config, tctx *toolExecContext, _, toolName, eff string) HITLScorecard {
	scCfg := NormalizeHITLScorecardConfig(cfg.HITL.Scorecard)
	autoMin := scCfg.AutoMin
	askBelow := effectiveScorecardAskBelow(scCfg)

	untrusted := isUntrustedEventTurn(tctx)
	src, trigSrc, reqTool := "", "", ""
	if tctx != nil {
		src = strings.TrimSpace(tctx.Source)
		trigSrc = strings.TrimSpace(tctx.TriggerSource)
		reqTool = strings.TrimSpace(tctx.RequiredTool)
	}

	factors := []HITLScoreFactor{
		scoreActorFactor(tctx, src, untrusted),
		e.scoreLineageFactor(tctx, src, untrusted),
		scoreSourceFactor(tctx, src, trigSrc, untrusted),
		scoreBlastRadiusFactor(toolName, reqTool, eff),
	}

	rawScore := 50
	for _, f := range factors {
		rawScore += f.Delta
	}
	score := clampScorecardScore(rawScore)
	return HITLScorecard{
		Score:    score,
		Band:     scorecardBandForScore(score, autoMin, askBelow),
		AutoMin:  autoMin,
		AskBelow: askBelow,
		Factors:  factors,
	}
}

func attachScorecardDecision(dec HITLDecision, sc HITLScorecard) HITLDecision {
	scCopy := sc
	if dec.Action == hitlActionDeny {
		scCopy.Band = HITLBandDeny
	}
	dec.Scorecard = &scCopy
	return dec
}

func evaluateScorecardSpecialTurn(
	cfg Config,
	tctx *toolExecContext,
	sc HITLScorecard,
	cleanRisk, toolName, dom, ruleLabel, rule, eff string,
) (HITLDecision, bool) {
	scCopy := sc
	if isOnceOnlyRiskLevel(cleanRisk) {
		if tctx == nil || !isDirectChatSource(tctx.Source) || isUntrustedEventTurn(tctx) || toolCtxDisablesHostTools(tctx) {
			scCopy.Band = HITLBandDeny
			return HITLDecision{Action: hitlActionDeny, Reason: "direct_chat_only", Domain: dom, Rule: ruleLabel, EffectClass: eff, Scorecard: &scCopy}, true
		}
		if cfg.HITL.Scorecard.AllowScoredHostAuto && cleanRisk != "host_acl_grant" && cleanRisk != "hitl_policy" && rule != hitlActionAsk && scCopy.Score >= scCopy.AutoMin {
			return HITLDecision{Action: hitlActionAllow, Reason: "scorecard_host_auto", Domain: dom, Rule: ruleLabel, EffectClass: eff, Scorecard: &scCopy}, true
		}
		return HITLDecision{Action: hitlActionAsk, Reason: "once_only_host", Domain: dom, Rule: ruleLabel, EffectClass: eff, Scorecard: &scCopy}, true
	}
	if isUntrustedEventTurn(tctx) {
		if scCopy.Band == HITLBandAuto && rule != hitlActionAsk {
			return HITLDecision{Action: hitlActionAllow, Reason: "scorecard_auto", Domain: dom, Rule: ruleLabel, EffectClass: eff, Scorecard: &scCopy}, true
		}
		reqTool := ""
		if tctx != nil {
			reqTool = tctx.RequiredTool
		}
		if scCopy.Band == HITLBandReadOnly && rule != hitlActionAsk && isReadOnlyWorkerTool(toolName, reqTool) {
			return HITLDecision{Action: hitlActionAllow, Reason: "scorecard_read_only", Domain: dom, Rule: ruleLabel, EffectClass: HITLClassReadOnly, Scorecard: &scCopy}, true
		}
		reason := "untrusted_external_effect"
		if eff == HITLClassInternalWrite {
			reason = "untrusted_internal_write"
		}
		return HITLDecision{Action: hitlActionAsk, Reason: reason, Domain: dom, Rule: ruleLabel, EffectClass: eff, Scorecard: &scCopy}, true
	}
	return HITLDecision{}, false
}
