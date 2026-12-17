package assistant

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func isAutoApproveDirective(key string) bool {
	return key == "auto-approve" || key == "autoapprove" || key == "yolo"
}

func isPingDirective(key string) bool {
	return key == "ping" || key == "notify"
}

type turnDirectives struct {
	Model        string
	AutoApprove  bool
	NotifyOnDone bool
	Cleaned      string
}

func parseTurnDirectivesFull(text string, aliases map[string]string) turnDirectives {
	cur := strings.TrimSpace(text)
	matched := false
	var res turnDirectives
	for range 3 {
		if !strings.HasPrefix(cur, "/") {
			break
		}
		first, rest, hasRest := strings.Cut(cur, " ")
		rest = strings.TrimSpace(rest)
		if !hasRest || rest == "" {
			break
		}
		key := strings.ToLower(strings.TrimPrefix(first, "/"))
		if isAutoApproveDirective(key) && !res.AutoApprove {
			res.AutoApprove = true
			cur = rest
			matched = true
			continue
		}
		if isPingDirective(key) && !res.NotifyOnDone {
			res.NotifyOnDone = true
			cur = rest
			matched = true
			continue
		}
		if resolved, ok := aliases[key]; ok && res.Model == "" {
			res.Model = resolved
			cur = rest
			matched = true
			continue
		}
		break
	}
	if !matched {
		res.Cleaned = text
		return res
	}
	res.Cleaned = cur
	return res
}

func containsAutoApproveSlashDirective(text string) bool {
	for tok := range strings.FieldsSeq(strings.TrimSpace(text)) {
		if !strings.HasPrefix(tok, "/") {
			break
		}
		if isAutoApproveDirective(strings.ToLower(strings.TrimPrefix(tok, "/"))) {
			return true
		}
	}
	return false
}

func parseTurnDirectives(text string, aliases map[string]string) (model string, autoApprove bool, cleaned string) {
	d := parseTurnDirectivesFull(text, aliases)
	return d.Model, d.AutoApprove, d.Cleaned
}

func sanitizeChatModelOverride(raw string, aliases map[string]string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	if strings.EqualFold(clean, "auto") {
		return "auto"
	}
	key := strings.ToLower(clean)
	if mapped, ok := aliases[key]; ok && strings.TrimSpace(mapped) != "" {
		return strings.TrimSpace(mapped)
	}
	if mapped, ok := DefaultAliases()[key]; ok && strings.TrimSpace(mapped) != "" {
		return strings.TrimSpace(mapped)
	}
	if prov, modelPart, ok := strings.Cut(clean, "/"); ok && strings.TrimSpace(prov) != "" && strings.TrimSpace(modelPart) != "" && !strings.ContainsAny(clean, " \t\r\n") {
		return clean
	}
	return ""
}

func (e *Engine) resolveTopicModelOverride(cfg Config, source, topicID string) string {
	if (source != "chat" && source != "approval") || topicID == "" || e.store == nil {
		return ""
	}
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil {
		return ""
	}
	return sanitizeChatModelOverride(top.Model, cfg.Models.Aliases)
}

func isAutomatedLowCostTurnSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "event", "event_batch", "agent_watch", "timer":
		return true
	default:
		return false
	}
}

func resolveDefaultTurnModel(cfg Config, source string, opts turnOptions) string {
	switch {
	case source == "event_digest":
		return cmp.Or(strings.TrimSpace(cfg.Models.Fast), concreteDefaultChat(cfg))
	case isAutomatedLowCostTurnSource(source):
		if opts.ProactiveDecision == "escalate" || opts.CriticalSystemAlert {
			return concreteDefaultChat(cfg)
		}
		return cmp.Or(strings.TrimSpace(cfg.Models.Fast), concreteDefaultChat(cfg))
	case source == "chat" && cfg.Routing.Mode != RoutingModeOff:
		return "auto"
	default:
		return concreteDefaultChat(cfg)
	}
}

func (e *Engine) resolveAutoTurnRoute(ctx context.Context, cfg Config, ch Channel, source, cleanText, userText string, tail []Message, bypassHITL, notifyOnDone bool, opts turnOptions) turnRoute {
	if isBackgroundTurnSource(source) {
		bgModel := concreteDefaultChat(cfg)
		if (isAutomatedLowCostTurnSource(source) && opts.ProactiveDecision != "escalate" && !opts.CriticalSystemAlert) ||
			source == "event_digest" {
			bgModel = cmp.Or(strings.TrimSpace(cfg.Models.Fast), bgModel)
		}
		return turnRoute{Model: bgModel, CleanText: cleanText, BypassHITL: bypassHITL, NotifyOnDone: notifyOnDone}
	}
	if source != "chat" {
		return turnRoute{Model: e.decideLegacyTier(ctx, cfg, cleanText), CleanText: cleanText, BypassHITL: bypassHITL, NotifyOnDone: notifyOnDone}
	}
	route := e.routeInteractiveChat(ctx, cfg, ch, cleanText, userText, tail, bypassHITL, opts)
	route.NotifyOnDone = notifyOnDone
	return route
}

func (e *Engine) resolveTurnRoute(ctx context.Context, cfg Config, ch Channel, source, userText, explicit string, tail []Message, skills []Skill, opts turnOptions) turnRoute {
	var slashModel string
	var slashAutoApprove bool
	var notifyOnDone bool
	cleanText := userText
	if source == "chat" {
		dirs := parseTurnDirectivesFull(userText, cfg.Models.Aliases)
		slashModel, slashAutoApprove, cleanText = dirs.Model, dirs.AutoApprove, dirs.Cleaned
		notifyOnDone = dirs.NotifyOnDone
	}
	bypassHITL := !isUntrustedTurn(source, opts.UntrustedEvent, opts.UntrustedEventSet) && effectiveAutoApproveForTurn(cfg, opts.AutoApprove, slashAutoApprove, cmp.Or(opts.TriggerSource, source), opts.UntrustedEvent, opts.UntrustedEventSet)
	notifyOnDone = opts.NotifyOnDone || notifyOnDone
	chosen := cmp.Or(slashModel, sanitizeChatModelOverride(explicit, cfg.Models.Aliases), e.resolveTopicModelOverride(cfg, source, opts.TopicID))
	if chosen == "" {
		for _, sk := range skills {
			if sk.Model != "" && strings.Contains(strings.ToLower(cleanText), strings.ToLower(sk.Name)) {
				chosen = sk.Model
				break
			}
		}
	}
	if chosen == "" && (isDirectChatSource(source) || source == "agent_handoff" || source == "conversation_delegation") {
		chosen = sanitizeChatModelOverride(ch.Model, cfg.Models.Aliases)
	}
	if chosen == "" {
		chosen = resolveDefaultTurnModel(cfg, source, opts)
	}
	if alias, ok := cfg.Models.Aliases[strings.ToLower(chosen)]; ok {
		chosen = alias
	}
	if !strings.EqualFold(chosen, "auto") {
		return turnRoute{Model: chosen, CleanText: cleanText, BypassHITL: bypassHITL, NotifyOnDone: notifyOnDone}
	}
	return e.resolveAutoTurnRoute(ctx, cfg, ch, source, cleanText, userText, tail, bypassHITL, notifyOnDone, opts)
}

func (e *Engine) decideLegacyTier(ctx context.Context, cfg Config, cleanText string) string {
	fallback := concreteDefaultChat(cfg)
	dCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:   "foreground",
		Module: "routing",
		Stream: "routing.legacy_tier",
	})
	ans, err := e.llm.Decide(dCtx, cfg, cleanText, []DecisionQuestion{{
		ID:           "tier",
		Type:         "choice",
		Instructions: "Choose model capability tier needed for this user request.",
		Criteria: map[string]string{
			"fast":     "Simple question, greeting, reminder, or single-step status lookup",
			"balanced": "Normal assistant work, tool orchestration, summarization, or multi-step chat",
			"frontier": "Complex planning, deep reasoning, architecture design, self-configuration, custom tool/skill authoring, changing how the Fleet app/chat UI behaves, or subtle analysis",
		},
	}})
	if err != nil {
		return fallback
	}
	switch ans["tier"].Value {
	case "fast":
		return cfg.Models.Fast
	case "frontier":
		return cfg.Models.Frontier
	default:
		return fallback
	}
}

func buildRoutingState(chID, cleanText, rawUserText string, tail []Message, activeGrant *FrontierGrant) map[string]any {
	state := map[string]any{
		"input":        cleanText,
		"user_message": cleanText,
		"channel":      chID,
	}
	hist := tail
	if len(hist) > 0 && hist[len(hist)-1].Role == "user" {
		lastContent := strings.TrimSpace(hist[len(hist)-1].Content)
		if lastContent == strings.TrimSpace(rawUserText) || lastContent == strings.TrimSpace(cleanText) {
			hist = hist[:len(hist)-1]
		}
	}
	if len(hist) > 4 {
		hist = hist[len(hist)-4:]
	}
	if len(hist) > 0 {
		recent := make([]string, 0, len(hist))
		for _, m := range hist {
			if m.Role != "user" && m.Role != "assistant" {
				continue
			}
			recent = append(recent, m.Role+": "+truncateText(formatMessageContentForLLM(m), 300))
		}
		if len(recent) > 0 {
			state["recent_context"] = recent
		}
	}
	if activeGrant != nil && strings.TrimSpace(activeGrant.TopicSummary) != "" {
		state["active_frontier_topic"] = activeGrant.TopicSummary
	}
	return state
}

func (e *Engine) routeInteractiveChat(ctx context.Context, cfg Config, ch Channel, cleanText, rawUserText string, tail []Message, bypassHITL bool, opts turnOptions) turnRoute {
	fallback := concreteDefaultChat(cfg)
	routing := normalizeRoutingConfig(cfg.Routing)
	effMode := routing.Mode
	if effMode == RoutingModeOff {
		effMode = RoutingModeAuto
	}
	now := time.Now().UTC()
	activeGrant, _ := e.store.GetActiveTopicFrontierGrant(ch.ID, opts.TopicID, ch.ContextEpoch, now)
	var pFrontier float64
	if opts.PrecomputedFrontierProb != nil && (activeGrant == nil || activeGrant.TopicID != "") {
		pFrontier = *opts.PrecomputedFrontierProb
	} else {
		questions := []DecisionQuestion{{
			ID:   "needs_frontier",
			Type: "noul",
			Instructions: "Does this turn require a frontier reasoning model (complex architecture, subtle debugging, multi-step planning, self-configuration, MCP/OAuth setup, custom tool or skill authoring, requests to change how the Fleet app, chat UI, display, or assistant itself behaves, multi-tool orchestration, deep trade-off analysis) " +
				"rather than a fast balanced assistant model (routine questions, status checks, simple edits, summarization)?",
			Criteria: map[string]string{
				"true":  "Requires deep reasoning, complex planning, architecture design, self-configuration, custom tool/skill authoring, changing how the Fleet app/chat UI behaves, multi-tool orchestration, or subtle analysis",
				"false": "Routine chat, lookups, greetings, simple tool calls, or straightforward summarization",
			},
		}}
		if activeGrant != nil {
			questions = append(questions, DecisionQuestion{
				ID:           "same_topic",
				Type:         "noul",
				Instructions: "Is the latest user message continuing the same task/topic as active_frontier_topic and recent_context, rather than pivoting to a new unrelated topic?",
				Criteria: map[string]string{
					"true":  "Continuation or follow-up on the active frontier topic",
					"false": "New or unrelated topic pivot",
				},
			})
		}
		state := buildRoutingState(ch.ID, cleanText, rawUserText, tail, activeGrant)
		rCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
			Lane:      "foreground",
			Module:    "routing",
			Stream:    "routing.frontier_gate",
			ChannelID: ch.ID,
			TopicID:   opts.TopicID,
		})
		ans, err := e.llm.DecideState(rCtx, cfg, state, questions)
		if err != nil {
			return turnRoute{Model: fallback, CleanText: cleanText, BypassHITL: bypassHITL}
		}
		pFrontier = ans["needs_frontier"].Prob("true")
		if _, hasNF := ans["needs_frontier"]; !hasNF {
			if tAns, hasTier := ans["tier"]; hasTier {
				pFrontier = tAns.Prob("frontier")
			}
		}
		if activeGrant != nil && activeGrant.TopicID == "" {
			if ans["same_topic"].Prob("true") < DefaultSameTopicProb {
				_ = e.store.DeleteTopicFrontierGrant(ch.ID, "")
				e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: ch.ID})
				activeGrant = nil
			}
		}
	}
	if pFrontier >= routing.GateProb {
		if bypassHITL || effMode == RoutingModeAuto {
			return turnRoute{Model: cfg.Models.Frontier, CleanText: cleanText, BypassHITL: bypassHITL}
		}
		todayStart := now.Format("2006-01-02") + "T00:00:00+00:00"
		dailySpend := e.store.DailySpendUSD(todayStart)
		if activeGrant != nil && (routing.DailySoftCapUSD <= 0 || dailySpend < routing.DailySoftCapUSD) {
			return turnRoute{Model: cfg.Models.Frontier, CleanText: cleanText, BypassHITL: bypassHITL, UsedGrant: activeGrant}
		}
		return turnRoute{
			CleanText:  cleanText,
			BypassHITL: bypassHITL,
			Escalate: &frontierEscalationArgs{
				OriginalPrompt: cleanText,
				FrontierModel:  cfg.Models.Frontier,
				FallbackModel:  fallback,
				Probability:    pFrontier,
				TopicHint:      truncateText(cleanText, 160),
				DailySpendUSD:  dailySpend,
				GrantMaxTurns:  routing.GrantMaxTurns,
				GrantMaxCost:   routing.GrantMaxCostUSD,
			},
		}
	}
	if effMode == RoutingModeHybrid && pFrontier >= routing.BorderlineProb {
		return turnRoute{Model: fallback, CleanText: cleanText, BypassHITL: bypassHITL, BorderlineProb: pFrontier}
	}
	return turnRoute{Model: fallback, CleanText: cleanText, BypassHITL: bypassHITL}
}
