package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strings"
)

func hitlPolicyToolSpec() ToolSpec {
	return makeToolSpec(
		"assistant_hitl_policy",
		"Inspect or configure per-domain, per-channel, and scorecard HITL approval policies (`>=auto_min` auto, `ask_below..auto_min-1` read-only, `<ask_below` ask) and domain authorization grants, or preview trust scores (`score_preview`). Tightening rules and revoking grants take effect immediately in direct chat; relaxing rules or enabling scored host auto pauses for user confirmation.",
		schemaObj(map[string]any{
			"action":                 strProp("get | set_policy | remove_channel | request_grant | revoke_grant | score_preview (default get)"),
			"channel_id":             strProp("Target Fleet channel ID (e.g. general, work) or \"default\" for default_policy"),
			"domain":                 strProp("Target domain for request_grant / revoke_grant: vault | sandbox | agents | external_mcp | config_tools"),
			"domains":                map[string]any{"type": "object", "description": "Map of HITL domain (vault, sandbox, agents, external_mcp, config_tools, host) -> ask | auto | deny | null"},
			"risks":                  map[string]any{"type": "object", "description": "Optional fine-grained risk_level overrides -> ask | auto | deny | null"},
			"scorecard":              map[string]any{"type": "object", "description": "Scorecard thresholds: {auto_min?: 1..100, ask_below?: 0..99, allow_scored_host_auto?: boolean}"},
			"notes":                  strProp("Natural-language notes explaining approval preferences for this scope"),
			"default_grant_duration": strProp("Default grant duration button preference: ttl_15m | ttl_30m | ttl_2h | topic | session"),
			"mode":                   strProp("Grant duration for request_grant: ttl_15m | ttl_30m | ttl_2h | topic | session"),
			"purpose":                strProp("Short reason/purpose required for request_grant"),
			"topic_id":               strProp("Optional topic ID for topic-scoped grants, revocations, or score_preview"),
			"tool_name":              strProp("Optional tool name for score_preview (default vault_write)"),
			"risk_level":             strProp("Optional risk level for score_preview (defaults from tool_name or external)"),
			"source":                 strProp("Optional turn source for score_preview (e.g. chat, event, briefing_recheck)"),
			"trigger_source":         strProp("Optional trigger_source for score_preview (e.g. plugin:slacker, timer)"),
			"trigger_actor":          strProp("Optional trigger_actor for score_preview (e.g. owner or U_ALICE)"),
			"untrusted_event":        boolProp("Optional untrusted_event flag for score_preview"),
		}),
	)
}

func summarizeHITLPolicyReplayPolicy(rawArgs string) string {
	args, err := decodeToolArgs(rawArgs)
	if err != nil {
		return ReplayPolicyUnsafe
	}
	act := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
	if act == "" || act == "get" || act == "score_preview" {
		return ReplayPolicySafe
	}
	return ReplayPolicyUnsafe
}

func hitlModeRank(mode string) int {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "auto":
		return 1
	case "deny":
		return 3
	default:
		return 2
	}
}

func effectiveDomainModeForCompare(cfg Config, channelID, domain string) string {
	domains, _, _ := effectiveHITLChannelSnapshot(cfg, channelID)
	return cmp.Or(domains[domain], "ask")
}

func effectiveRiskModeForCompare(cfg Config, channelID, risk string) string {
	chKey := strings.ToLower(strings.TrimSpace(channelID))
	h := normalizeHITLPolicyConfig(cfg.HITL)
	if chKey != "" {
		if pol, ok := h.ChannelPolicies[chKey]; ok {
			if m := pol.Risks[risk]; isValidHITLMode(m) {
				return m
			}
		}
	}
	if m := h.DefaultPolicy.Risks[risk]; isValidHITLMode(m) {
		return m
	}
	return effectiveDomainModeForCompare(cfg, channelID, hitlDomainForRisk(risk))
}

func collectRiskKeysForCompare(cur, next Config, channelID string) []string {
	seen := make(map[string]struct{})
	addRisks := func(m map[string]string) {
		for k := range m {
			if k != "" {
				seen[k] = struct{}{}
			}
		}
	}
	addRisks(cur.HITL.DefaultPolicy.Risks)
	addRisks(next.HITL.DefaultPolicy.Risks)
	chKey := strings.ToLower(strings.TrimSpace(channelID))
	if chKey != "" {
		addRisks(cur.HITL.ChannelPolicies[chKey].Risks)
		addRisks(next.HITL.ChannelPolicies[chKey].Risks)
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func isChannelHITLRelaxed(cur, next Config, channelID string) (bool, []string) {
	var relaxed []string
	for _, d := range hitlDomainsCatalog {
		before := effectiveDomainModeForCompare(cur, channelID, d.Domain)
		after := effectiveDomainModeForCompare(next, channelID, d.Domain)
		if hitlModeRank(after) < hitlModeRank(before) {
			relaxed = append(relaxed, fmt.Sprintf("%s: %s -> %s", d.Domain, before, after))
		}
	}
	for _, r := range collectRiskKeysForCompare(cur, next, channelID) {
		before := effectiveRiskModeForCompare(cur, channelID, r)
		after := effectiveRiskModeForCompare(next, channelID, r)
		if hitlModeRank(after) < hitlModeRank(before) {
			relaxed = append(relaxed, fmt.Sprintf("%s: %s -> %s", r, before, after))
		}
	}
	return len(relaxed) > 0, relaxed
}

func scorecardRelaxationReasons(cur, next HITLScorecardConfig) []string {
	curSc := NormalizeHITLScorecardConfig(cur)
	nextSc := NormalizeHITLScorecardConfig(next)
	var reasons []string
	if nextSc.AutoMin < curSc.AutoMin {
		reasons = append(reasons, fmt.Sprintf("scorecard.auto_min: %d -> %d", curSc.AutoMin, nextSc.AutoMin))
	}
	if curAsk, nextAsk := effectiveScorecardAskBelow(curSc), effectiveScorecardAskBelow(nextSc); nextAsk < curAsk {
		reasons = append(reasons, fmt.Sprintf("scorecard.ask_below: %d -> %d", curAsk, nextAsk))
	}
	if !curSc.AllowScoredHostAuto && nextSc.AllowScoredHostAuto {
		reasons = append(reasons, "scorecard.allow_scored_host_auto: false -> true")
	}
	return reasons
}

func isHITLPolicyRelaxation(cur, next Config, targetChannel string) (bool, []string) {
	reasons := scorecardRelaxationReasons(cur.HITL.Scorecard, next.HITL.Scorecard)
	chKey := strings.ToLower(strings.TrimSpace(targetChannel))
	if chKey != "" && chKey != "default" {
		if ok, items := isChannelHITLRelaxed(cur, next, chKey); ok {
			reasons = append(reasons, items...)
		}
		sort.Strings(reasons)
		return len(reasons) > 0, reasons
	}
	scopes := map[string]struct{}{"": {}}
	for k := range cur.HITL.ChannelPolicies {
		scopes[k] = struct{}{}
	}
	for k := range next.HITL.ChannelPolicies {
		scopes[k] = struct{}{}
	}
	for sc := range scopes {
		if ok, items := isChannelHITLRelaxed(cur, next, sc); ok {
			prefix := cmp.Or(sc, "default")
			for _, item := range items {
				reasons = append(reasons, prefix+" "+item)
			}
		}
	}
	sort.Strings(reasons)
	return len(reasons) > 0, reasons
}

func parseHITLModeMapPatch(raw any) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, newErr("domains and risks must be objects", http.StatusBadRequest)
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		ck := strings.ToLower(strings.TrimSpace(k))
		if ck == "" {
			continue
		}
		if v == nil {
			out[ck] = nil
			continue
		}
		sv, ok := v.(string)
		if !ok {
			return nil, newErr(fmt.Sprintf("rule for %q must be a string or null", k), http.StatusBadRequest)
		}
		clean := strings.ToLower(strings.TrimSpace(sv))
		if clean == "" {
			out[ck] = nil
			continue
		}
		if !isValidHITLMode(clean) {
			return nil, newErr(fmt.Sprintf("invalid HITL mode %q for %q (expected ask, auto, or deny)", sv, k), http.StatusBadRequest)
		}
		out[ck] = clean
	}
	return out, nil
}

func parseHITLScorecardPatch(raw any) (map[string]any, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, newErr("scorecard must be an object", http.StatusBadRequest)
	}
	out := map[string]any{}
	if v, has := m["auto_min"]; has && v != nil {
		n, isNum := numberIntArg(v)
		if !isNum {
			return nil, newErr("scorecard.auto_min must be an integer", http.StatusBadRequest)
		}
		out["auto_min"] = n
	}
	if v, has := m["ask_below"]; has && v != nil {
		n, isNum := numberIntArg(v)
		if !isNum {
			return nil, newErr("scorecard.ask_below must be an integer", http.StatusBadRequest)
		}
		out["ask_below"] = n
	}
	if v, has := m["allow_scored_host_auto"]; has && v != nil {
		b, isBool := v.(bool)
		if !isBool {
			return nil, newErr("scorecard.allow_scored_host_auto must be a boolean", http.StatusBadRequest)
		}
		out["allow_scored_host_auto"] = b
	}
	return out, nil
}

func numberIntArg(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	default:
		return 0, false
	}
}

func buildHITLDomainPolicyPatch(args map[string]any) (map[string]any, error) {
	polPatch := map[string]any{}
	for _, field := range []string{"domains", "risks"} {
		if rawMap, has := args[field]; has {
			parsed, err := parseHITLModeMapPatch(rawMap)
			if err != nil {
				return nil, err
			}
			if parsed != nil {
				polPatch[field] = parsed
			}
		}
	}
	if rawNotes, has := args["notes"]; has {
		if s, ok := rawNotes.(string); ok {
			polPatch["notes"] = strings.TrimSpace(s)
		} else if rawNotes == nil {
			polPatch["notes"] = ""
		} else {
			return nil, newErr("notes must be a string", http.StatusBadRequest)
		}
	}
	return polPatch, nil
}

func buildHITLConfigPatch(action, chID string, args map[string]any) (map[string]any, error) {
	if action == "remove_channel" {
		if chID == "" || chID == "default" {
			return nil, newErr("a non-default channel_id is required for remove_channel", http.StatusBadRequest)
		}
		return map[string]any{"channel_policies": map[string]any{chID: nil}}, nil
	}
	polPatch, err := buildHITLDomainPolicyPatch(args)
	if err != nil {
		return nil, err
	}
	hitlPatch := map[string]any{}
	if rawDur, has := args["default_grant_duration"]; has && rawDur != nil {
		sv, ok := rawDur.(string)
		if !ok {
			return nil, newErr("default_grant_duration must be a string", http.StatusBadRequest)
		}
		cleanDur := strings.ToLower(strings.TrimSpace(sv))
		if !isValidHITLGrantDuration(cleanDur) {
			return nil, newErr(fmt.Sprintf("invalid default_grant_duration %q", sv), http.StatusBadRequest)
		}
		hitlPatch["default_grant_duration"] = cleanDur
	}
	if rawSc, has := args["scorecard"]; has && rawSc != nil {
		scPatch, err := parseHITLScorecardPatch(rawSc)
		if err != nil {
			return nil, err
		}
		if len(scPatch) > 0 {
			hitlPatch["scorecard"] = scPatch
		}
	}
	if len(polPatch) > 0 {
		target := cmp.Or(chID, "default")
		if target == "default" {
			hitlPatch["default_policy"] = polPatch
		} else {
			hitlPatch["channel_policies"] = map[string]any{target: polPatch}
		}
	}
	if len(hitlPatch) == 0 {
		return nil, newErr("at least one of domains, risks, scorecard, notes, or default_grant_duration is required for set_policy", http.StatusBadRequest)
	}
	return hitlPatch, nil
}

func (e *Engine) buildHITLGetResponse(channelID string) map[string]any {
	cfg := e.Config()
	effDom, effRisks, effNotes := effectiveHITLChannelSnapshot(cfg, channelID)
	out := map[string]any{
		"hitl":                 cfg.HITL,
		"scorecard":            NormalizeHITLScorecardConfig(cfg.HITL.Scorecard),
		"auto_approve":         cfg.AutoApprove,
		"discord_auto_approve": cfg.Discord.AutoApprove,
		"domains_catalog":      hitlDomainsCatalog,
		"effective_channel":    cmp.Or(channelID, "default"),
		"effective_domains":    effDom,
		"effective_risks":      effRisks,
		"effective_notes":      effNotes,
	}
	if channelID != "" && channelID != "default" {
		out["channel_grants"] = e.ListActiveAuthGrants(channelID)
	}
	return out
}

func (e *Engine) execAssistantHITLPolicyTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	action := strings.ToLower(strings.TrimSpace(cmp.Or(strArg(args, "action"), "get")))
	curCh := ""
	curTopic := ""
	if tctx != nil {
		curCh = tctx.ChannelID
		curTopic = tctx.TopicID
	}
	targetCh := strings.ToLower(strings.TrimSpace(cmp.Or(strArg(args, "channel_id"), curCh)))
	targetTopic := strings.TrimSpace(cmp.Or(strArg(args, "topic_id"), curTopic))
	if action == "get" {
		return e.buildHITLGetResponse(cmp.Or(targetCh, curCh)), nil
	}
	if action == "score_preview" {
		return e.execHITLScorePreview(args, tctx, cmp.Or(targetCh, curCh, "general"), targetTopic), nil
	}
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("assistant_hitl_policy writes are only allowed during direct user chat", http.StatusForbidden)
	}
	switch action {
	case "revoke_grant":
		chID := cmp.Or(targetCh, curCh, "general")
		domain := strings.ToLower(strings.TrimSpace(strArg(args, "domain")))
		if err := e.RevokeAuthGrant(chID, targetTopic, domain, "revoked"); err != nil {
			return nil, err
		}
		return map[string]any{
			"status":         "revoked",
			"channel_id":     chID,
			"domain":         domain,
			"channel_grants": e.ListActiveAuthGrants(chID),
		}, nil
	case "request_grant":
		return e.execHITLRequestGrant(args, tctx, cmp.Or(targetCh, curCh, "general"), targetTopic)
	case "set_policy", "remove_channel":
		return e.execHITLSetPolicy(ctx, action, args, rawArgs, tctx, targetCh, targetTopic)
	default:
		return nil, newErr(fmt.Sprintf("unsupported assistant_hitl_policy action %q", action), http.StatusBadRequest)
	}
}

func (e *Engine) execHITLRequestGrant(args map[string]any, tctx *toolExecContext, chID, topicID string) (any, error) {
	if chID == "default" {
		chID = cmp.Or(tctx.ChannelID, "general")
	}
	domain := strings.ToLower(strings.TrimSpace(strArg(args, "domain")))
	if domain == "" || !isValidHITLDomain(domain) || domain == "host" {
		return nil, newErr("domain is required for request_grant (vault, sandbox, agents, external_mcp, or config_tools)", http.StatusBadRequest)
	}
	purpose := strings.TrimSpace(strArg(args, "purpose"))
	if purpose == "" {
		return nil, newErr("purpose is required for request_grant", http.StatusBadRequest)
	}
	mode := strings.ToLower(strings.TrimSpace(cmp.Or(strArg(args, "mode"), e.Config().HITL.DefaultGrantDuration, AuthGrantModeTTL30m)))
	if !isValidHITLGrantDuration(mode) {
		return nil, newErr(fmt.Sprintf("invalid grant mode %q (expected ttl_15m, ttl_30m, ttl_2h, topic, or session)", mode), http.StatusBadRequest)
	}
	if !isApprovedReplay(tctx) {
		argsCopy := map[string]any{}
		maps.Copy(argsCopy, args)
		argsCopy["action"] = "request_grant"
		argsCopy["channel_id"] = chID
		argsCopy["topic_id"] = topicID
		argsCopy["domain"] = domain
		argsCopy["mode"] = mode
		argsCopy["purpose"] = purpose
		b, _ := json.Marshal(argsCopy)
		return nil, &approvalRequiredError{
			ToolName:    "assistant_hitl_policy",
			Summary:     fmt.Sprintf("Grant %s Authorization (%s) on #%s — Purpose: %s", domain, mode, chID, truncateText(purpose, 140)),
			RiskLevel:   "hitl_policy",
			ArgsJSON:    string(b),
			HITLReason:  "mandatory_policy_confirm",
			HITLRule:    "policy:hitl_policy=once_only",
			EffectClass: HITLClassHostPrivileged,
		}
	}
	grant, err := e.GrantAuth(chID, topicID, domain, mode, purpose, "", "assistant_confirmed")
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "granted", "grant": grant}, nil
}

func (e *Engine) execHITLSetPolicy(ctx context.Context, action string, args map[string]any, rawArgs string, tctx *toolExecContext, chID, topicID string) (any, error) {
	hitlPatch, err := buildHITLConfigPatch(action, chID, args)
	if err != nil {
		return nil, err
	}
	cur := e.Config()
	rootPatch := map[string]any{"hitl": hitlPatch}
	previewCfg, err := applyConfigJSONPatch(cur, rootPatch)
	if err != nil {
		return nil, err
	}
	if err := ValidateHITLPolicyConfig(previewCfg.HITL); err != nil {
		return nil, err
	}
	relaxed, relaxedReasons := isHITLPolicyRelaxation(cur, previewCfg, chID)
	if relaxed && !isApprovedReplay(tctx) {
		return nil, &approvalRequiredError{
			ToolName:    "assistant_hitl_policy",
			Summary:     fmt.Sprintf("Relax HITL approval policy (%s)", truncateText(strings.Join(relaxedReasons, "; "), 160)),
			RiskLevel:   "hitl_policy",
			ArgsJSON:    cmp.Or(rawArgs, "{}"),
			HITLReason:  "mandatory_policy_confirm",
			HITLRule:    "policy:hitl_policy=once_only",
			EffectClass: HITLClassHostPrivileged,
		}
	}
	view, changes, err := e.PatchConfig(ctx, rootPatch, false)
	if err != nil {
		return nil, err
	}
	tctx.Config = e.Config()
	e.logAuthEvent(
		"hitl.policy_updated",
		cmp.Or(chID, tctx.ChannelID),
		topicID,
		cmp.Or(chID, "default"),
		"HITL approval policy updated",
		fmt.Sprintf("Updated HITL policy (%s)", strings.Join(changes, ", ")),
		map[string]any{"changes": changes, "relaxed": relaxed, "channel_id": chID, "hitl": view.HITL},
	)
	out := e.buildHITLGetResponse(cmp.Or(chID, "default"))
	out["status"] = "saved"
	out["changes"] = changes
	return out, nil
}

func (e *Engine) execHITLScorePreview(args map[string]any, tctx *toolExecContext, chID, topicID string) map[string]any {
	cfg := e.Config()
	if tctx != nil && tctx.Config.BaseURL != "" {
		cfg = tctx.Config
	}
	toolName := cmp.Or(strings.TrimSpace(strArg(args, "tool_name")), "vault_write")
	riskLevel := cmp.Or(strings.TrimSpace(strArg(args, "risk_level")), defaultRiskForToolPreview(toolName))
	curSrc := "chat"
	curTrigSrc := ""
	curTrigActor := ""
	curUntrusted := false
	curUntrustedSet := false
	if tctx != nil {
		curSrc = cmp.Or(tctx.Source, "chat")
		curTrigSrc = tctx.TriggerSource
		curTrigActor = tctx.TriggerActor
		curUntrusted = tctx.UntrustedEvent
		curUntrustedSet = tctx.UntrustedEventSet
	}
	src := cmp.Or(strings.TrimSpace(strArg(args, "source")), curSrc)
	trigSrc := cmp.Or(strings.TrimSpace(strArg(args, "trigger_source")), curTrigSrc, src)
	trigActor := cmp.Or(strings.TrimSpace(strArg(args, "trigger_actor")), curTrigActor)
	if rawUntrusted, has := args["untrusted_event"]; has {
		if b, ok := rawUntrusted.(bool); ok {
			curUntrusted = b
			curUntrustedSet = true
		}
	}
	previewCtx := toolExecContext{
		ChannelID:         chID,
		TopicID:           topicID,
		Source:            src,
		TriggerSource:     trigSrc,
		TriggerActor:      trigActor,
		UntrustedEvent:    curUntrusted,
		UntrustedEventSet: curUntrustedSet,
		Config:            cfg,
	}
	dec := e.EvaluateHITL(cfg, &previewCtx, riskLevel, toolName)
	return map[string]any{
		"scorecard": dec.Scorecard,
		"decision":  dec,
		"config":    NormalizeHITLScorecardConfig(cfg.HITL.Scorecard),
	}
}

func defaultRiskForToolPreview(toolName string) string {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "vault_write", "vault_edit":
		return "vault_write"
	case "vault_delete":
		return "vault_delete"
	case "host_exec":
		return "host_exec"
	case "host_write_file", "host_edit_file":
		return "host_write"
	case "code_exec":
		return "sandbox_exec"
	case "fleet_spawn_agent":
		return "agent_spawn"
	default:
		return "external"
	}
}
