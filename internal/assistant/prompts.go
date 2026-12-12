package assistant

import (
	"cmp"
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/styleguide"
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

func (e *Engine) resolveTopicModelOverride(source, topicID string) string {
	if (source != "chat" && source != "approval") || topicID == "" || e.store == nil {
		return ""
	}
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil {
		return ""
	}
	return strings.TrimSpace(top.Model)
}

func isAutomatedLowCostTurnSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "event", "event_batch", "agent_watch", "notify_job", "timer":
		return true
	default:
		return false
	}
}

func resolveDefaultTurnModel(cfg Config, source string, opts turnOptions) string {
	switch {
	case source == "heartbeat" || source == "event_digest":
		return cmp.Or(strings.TrimSpace(cfg.Models.Heartbeat), strings.TrimSpace(cfg.Models.Fast), concreteDefaultChat(cfg))
	case isAutomatedLowCostTurnSource(source):
		if opts.ProactiveDecision == "escalate" || opts.CriticalSystemAlert {
			return concreteDefaultChat(cfg)
		}
		return cmp.Or(strings.TrimSpace(cfg.Models.Fast), strings.TrimSpace(cfg.Models.Heartbeat), concreteDefaultChat(cfg))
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
			source == "heartbeat" || source == "event_digest" {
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
	chosen := cmp.Or(slashModel, strings.TrimSpace(explicit), e.resolveTopicModelOverride(source, opts.TopicID))
	if chosen == "" {
		for _, sk := range skills {
			if sk.Model != "" && strings.Contains(strings.ToLower(cleanText), strings.ToLower(sk.Name)) {
				chosen = sk.Model
				break
			}
		}
	}
	if chosen == "" && (isDirectChatSource(source) || source == "agent_handoff" || source == "conversation_delegation") {
		chosen = strings.TrimSpace(ch.Model)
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

func readSoulAndStyle(v *Vault) string {
	if v == nil {
		return ""
	}
	soul, _ := v.ReadFile("_agent/SOUL.md")
	style, _ := v.ReadFile(styleguide.VaultRelPath)
	if trimmed := strings.TrimSpace(style); trimmed != "" {
		return soul + "\n\n" + trimmed + "\n"
	}
	return soul
}

func (e *Engine) formatChannelsPromptLine() string {
	if e != nil && e.store != nil {
		if channels, err := e.store.ListChannels(); err == nil && len(channels) > 0 {
			parts := make([]string, 0, len(channels))
			for _, item := range channels {
				parts = append(parts, "`#"+item.ID+"`")
			}
			return "- Channels: " + strings.Join(parts, ", ") + " (`#events` is raw feed, no reply; see `fleet-ops-routing` for roles).\n"
		}
	}
	return "- Channels: `#general`, `#work`, `#events` (`#events` is raw feed, no reply; see `fleet-ops-routing` for roles).\n"
}

func writeSkillsCatalogSection(b *strings.Builder, cfg Config, skills []Skill) {
	b.WriteString("\n## Skills Catalog\n")
	if len(skills) > 0 {
		for _, sk := range skills {
			var tags []string
			if len(sk.MCPServers) > 0 {
				tags = append(tags, "mcp: "+strings.Join(sk.MCPServers, ", "))
			}
			if len(sk.Files) > 0 {
				tags = append(tags, fmt.Sprintf("+%d files", len(sk.Files)))
			}
			extra := ""
			if len(tags) > 0 {
				extra = " (" + strings.Join(tags, "; ") + ")"
			}
			fmt.Fprintf(b, "- %s%s: %s\n", sk.Name, extra, cmp.Or(sk.Description, "(no description)"))
		}
	} else {
		b.WriteString("- (no installed skills yet)\n")
	}
	b.WriteString("Use `skill_read` (with optional `file`) to load `SKILL.md` and companion files (auto-activating any `on_demand` MCPs in `mcp_servers` frontmatter). Use `skill_search`/`skill_fetch`/`skill_install` for external bundles and `skill_write`/`skill_remove` to manage playbooks (skill scripts run only in `sandbox_exec`).\n")
	if onDemandSection := buildOnDemandMCPPromptSection(cfg, skills); onDemandSection != "" {
		b.WriteString(onDemandSection)
	}
}

func buildTurnVerbositySection(channelID, source, proactiveDecision string) string {
	var b strings.Builder
	b.WriteString("\n## Output Format & Notification Clarity\n")
	switch {
	case source == "agent_watch" || source == "agent_handoff" || source == "conversation_delegation" || source == "event" || source == "event_batch" || (source == "timer" && channelID != "briefing"):
		b.WriteString("- **Line 1:** One plain-text headline (<= 80 chars) stating the outcome and subject (no `#` headings or `[tags]`; this line appears verbatim on phone/watch notifications).\n")
		b.WriteString("- **Body:** At most 3 short bullets (<= 350 chars total). Summarize root cause and next action; never paste raw logs or long tool output.\n")
		if proactiveDecision == "quiet_prep" {
			b.WriteString("- This is a silent `quiet_prep` inspection: reply exact `NO_REPLY` if nothing actionable was found.\n")
		} else {
			b.WriteString("- Reply exact `NO_REPLY` if no user awareness or action is needed.\n")
		}
	case source == "heartbeat" || source == "event_digest" || channelID == "briefing":
		b.WriteString("- **Line 1:** One plain-text summary headline (<= 80 chars, e.g. `Morning briefing: 2 PRs need review`).\n")
		b.WriteString("- **Body:** At most 8 single-line bullets grouped by topic; omit empty sections. Reply exact `NO_REPLY` if everything is routine.\n")
		b.WriteString("- Use read-only snapshot/API tools (`custom.briefing_snapshot` if installed, `fleet_*`, `vault_*`); host tools (`host_*` / `host_exec`) are unavailable in background turns.\n")
	default:
		b.WriteString("- Lead with the direct answer on line 1 (<= 100 chars); keep routine replies under 5 lines.\n")
	}
	return b.String()
}

func (e *Engine) buildRuntimeHeader(nowUTC time.Time, channelID, source, proactiveDecision string) string {
	header := "Current UTC time: " + nowUTC.Format(time.RFC3339) + "\n"
	header += "Active channel: #" + channelID + "\n"
	if e != nil && e.store != nil {
		if unread := e.store.CountUnreadDigestItems(); unread > 0 {
			header += fmt.Sprintf("Unread event digest items (not yet read by user): %d (call `fleet_digest_list` if asked about digest/pending flags).\n", unread)
		}
	}
	header += buildTurnVerbositySection(channelID, source, proactiveDecision)
	return header
}

func (e *Engine) buildPromptMessagesForTurn(ctx context.Context, ch Channel, tail []Message, slashAliases map[string]string, refContext, clientCtxLine, source, proactiveDecision, sandboxMode string, skipTailMemory, disableHostTools bool) []ChatMessage {
	v, _ := e.vault()
	var reflections, observations, fleetCtx string
	var skills []Skill
	if v != nil {
		reflections, _ = v.ReadFile("_agent/memory/REFLECTIONS.md")
		observations, _ = v.ReadFile("_agent/memory/OBSERVATIONS.md")
		skills, _ = v.ListSkills()
	}
	if e.deps != nil {
		fleetCtx, _ = e.deps.MemoryContext("", "lighthouse")
	}
	cfg := e.Config()
	cfg.MCPServers = e.effectiveMCPServersForConfig(cfg)
	codeMode := effectiveCodeMode(cfg, sandboxMode)
	customTools, _ := e.listCustomToolSummaries()
	nowUTC := time.Now().UTC()
	var sysStatic strings.Builder
	sysStatic.WriteString(readSoulAndStyle(v))
	sysStatic.WriteString("\nCurrent UTC date: " + nowUTC.Format("2006-01-02") + "\n")
	sysStatic.WriteString(buildSelfModPromptSection(codeMode, customTools))
	if codeMode == CodeModeOnly && !strings.EqualFold(strings.TrimSpace(sandboxMode), "off") {
		if cmSection := buildCodeModePromptSectionForTurn(cfg, codeMode, disableHostTools); cmSection != "" {
			sysStatic.WriteString(cmSection)
		}
	}
	sysStatic.WriteString("\n## Channel & Alerting\n")
	sysStatic.WriteString(e.formatChannelsPromptLine())
	sysStatic.WriteString("- Alerts are `opt_in`: use `fleet_notify_job` for watches, `fleet_digest_list`/`fleet_digest_act` for digest; load `skill_read(\"fleet-ops-routing\")` for watch/handoff/topics/timers/alerts.\n")
	sysStatic.WriteString("- You ARE the coordinator: call `fleet_agent_transcript(final_only=true)` on `[agent_watch]` idle wakeups, `topic_resolve(status=\"done\", reason=\"...\")` when done, and `skill_read(\"fleet-session-supervisor\")` for active work summaries.\n" +
		buildBiasToActionPromptSection())
	writeSkillsCatalogSection(&sysStatic, cfg, skills)
	sysStatic.WriteString(e.buildInstalledPluginsPromptSection())
	if calSection := buildGoogleCalendarGuidanceSection(cfg); calSection != "" {
		sysStatic.WriteString(calSection)
	}
	if memSection := buildFleetMemoryPromptSection(fleetCtx, e.deps != nil); memSection != "" {
		sysStatic.WriteString(memSection)
	}
	var lh LighthouseWorkerStatus
	if e.deps != nil {
		lh = e.deps.LighthouseWorkerStatus()
	}
	sysStatic.WriteString(buildToolRoutingPromptSectionForTurn(cfg, lh, disableHostTools))
	sysStatic.WriteString(buildAssistantConfigPromptSection(cfg))
	if vaultsSection := e.buildVaultsPromptSection(); vaultsSection != "" {
		sysStatic.WriteString(vaultsSection)
	}
	if opSection := e.buildOPPromptSection(ctx); opSection != "" {
		sysStatic.WriteString(opSection)
	}
	if !strings.EqualFold(strings.TrimSpace(sandboxMode), "off") {
		if sbSection := buildSandboxPromptSection(cfg); sbSection != "" {
			sysStatic.WriteString(sbSection)
		}
		if codeMode != CodeModeOnly {
			if cmSection := buildCodeModePromptSectionForTurn(cfg, codeMode, disableHostTools); cmSection != "" {
				sysStatic.WriteString(cmSection)
			}
		}
	}
	if !disableHostTools {
		if hostSection := buildHostAccessPromptSection(cfg); hostSection != "" {
			sysStatic.WriteString(hostSection)
		}
	}
	if cfg.Transcribe.Enabled {
		sysStatic.WriteString("\n## Local Audio Transcription\n- Uploaded voice notes/audio files are transcribed locally on the lighthouse; use `transcribe_audio` to transcribe audio files in sandbox `/work` or mounted vaults.\n")
	}
	if lhSection := buildLighthouseWorkerPromptSection(lh); lhSection != "" {
		sysStatic.WriteString(lhSection)
	}
	sysStatic.WriteString(buildGenerativeUIPromptSection())
	sysStatic.WriteString(buildLocationPromptSection())

	var memPrefix strings.Builder
	if reflections != "" {
		memPrefix.WriteString("## Reflections\n" + reflections + "\n\n")
	}
	if observations != "" {
		memPrefix.WriteString("## Observations\n" + observations + "\n")
	}

	parts := []PromptPart{{Type: "text", Text: sysStatic.String()}}
	if memPrefix.Len() > 0 {
		parts = append(parts, PromptPart{
			Type:         "text",
			Text:         memPrefix.String(),
			CacheControl: map[string]any{"type": "ephemeral"},
		})
	} else {
		parts[0].CacheControl = map[string]any{"type": "ephemeral"}
	}
	parts = append(parts, PromptPart{
		Type: "text",
		Text: e.buildRuntimeHeader(nowUTC, ch.ID, source, proactiveDecision),
	})
	out := []ChatMessage{{Role: "system", Content: parts}}
	return append(out, e.buildChatTurnMessages(ctx, tail, slashAliases, refContext, clientCtxLine, !skipTailMemory)...)
}

func extractImageFileIDsFromWidgets(widgets []WidgetPayload) []string {
	var ids []string
	for _, w := range widgets {
		if w.Kind != "files" {
			continue
		}
		dataMap, ok := w.Data.(map[string]any)
		if !ok {
			continue
		}
		rawFiles, ok := dataMap["files"].([]any)
		if !ok {
			continue
		}
		for _, item := range rawFiles {
			fm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			isImg, _ := fm["is_image"].(bool)
			id, _ := fm["id"].(string)
			if isImg && strings.TrimSpace(id) != "" {
				ids = append(ids, strings.TrimSpace(id))
			}
		}
	}
	return ids
}

func (e *Engine) loadUserImageParts(widgets []WidgetPayload, remaining int) []ContentPart {
	if remaining <= 0 || e == nil || e.store == nil {
		return nil
	}
	ids := extractImageFileIDsFromWidgets(widgets)
	if len(ids) == 0 {
		return nil
	}
	maxBytes := e.maxSandboxFileBytes()
	var parts []ContentPart
	for _, id := range ids {
		if len(parts) >= remaining {
			break
		}
		f, err := e.store.GetFile(id)
		if err != nil || f == nil || !isSafeInlineImageMIME(f.MimeType) {
			continue
		}
		dataURI, _, _, encErr := encodeImageFileDataURI(f.StoragePath, f.MimeType, maxBytes)
		if encErr != nil {
			continue
		}
		parts = append(parts, ContentPart{
			Type:     "image_url",
			ImageURL: &ImageURLPart{URL: dataURI, Detail: "auto"},
		})
	}
	return parts
}

func (e *Engine) buildChatTurnMessages(ctx context.Context, tail []Message, slashAliases map[string]string, refContext, clientCtxLine string, injectTurnMemory bool) []ChatMessage {
	out := make([]ChatMessage, 0, len(tail))
	lastIdx := len(tail) - 1
	lastUserIdx := -1
	prevUserIdx := -1
	for i, m := range slices.Backward(tail) {
		if m.Role != "user" {
			continue
		}
		if lastUserIdx < 0 {
			lastUserIdx = i
		} else {
			prevUserIdx = i
			break
		}
	}
	remainingImgs := maxVisionImagesPerMessage
	for i, m := range tail {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		txt := formatMessageContentForLLM(m)
		var imgParts []ContentPart
		if m.Role == "user" {
			_, _, txt = parseTurnDirectives(txt, slashAliases)
			rawUserText := txt
			if i == lastIdx && strings.TrimSpace(refContext) != "" {
				txt = "[Cross-topic context referenced via $slug]\n" + refContext + "\n\n[Current message]\n" + txt
			}
			if hint := formatAttachedFilesHint(m.Widgets); hint != "" {
				txt += "\n" + hint
			}
			if i == lastIdx && strings.TrimSpace(clientCtxLine) != "" {
				txt += "\n" + clientCtxLine
			}
			if i == lastIdx && injectTurnMemory {
				if memBlock := e.buildTurnMemoryBlock(ctx, rawUserText); memBlock != "" {
					txt += "\n" + memBlock
				}
			}
			if (i == lastUserIdx || i == prevUserIdx) && remainingImgs > 0 {
				imgParts = e.loadUserImageParts(m.Widgets, remainingImgs)
				remainingImgs -= len(imgParts)
			}
		} else if hint := formatAssistantWidgetsHistoryHint(m.Widgets); hint != "" {
			if strings.TrimSpace(txt) != "" {
				txt += "\n" + hint
			} else {
				txt = hint
			}
		}
		if len(imgParts) > 0 {
			parts := make([]ContentPart, 0, 1+len(imgParts))
			parts = append(parts, ContentPart{Type: "text", Text: txt})
			parts = append(parts, imgParts...)
			out = append(out, ChatMessage{Role: m.Role, Content: parts})
			continue
		}
		out = append(out, ChatMessage{Role: m.Role, Content: txt})
	}
	return out
}

func formatAssistantWidgetsHistoryHint(widgets []WidgetPayload) string {
	var parts []string
	for _, w := range widgets {
		switch w.Kind {
		case "tool_steps", "reasoning", "topic_refs", "topic_split", "frontier_retry", "sandbox_run", "files":
			continue
		case "a2ui":
			dataMap, _ := w.Data.(map[string]any)
			sum := cmp.Or(strings.TrimSpace(w.Summary), uidsl.SummarizeA2UISurface(dataMap))
			title := cmp.Or(strings.TrimSpace(w.Title), "A2UI surface")
			if sum != "" {
				parts = append(parts, fmt.Sprintf("[Attached UI: a2ui %q — %s]", title, truncateText(sum, 140)))
			} else {
				parts = append(parts, fmt.Sprintf("[Attached UI: a2ui %q]", title))
			}
		case "choices":
			dataMap, _ := w.Data.(map[string]any)
			count := 0
			if raw, ok := dataMap["choices"].([]any); ok {
				count = len(raw)
			} else if raw, ok := dataMap["choices"].([]map[string]any); ok {
				count = len(raw)
			}
			title := cmp.Or(strings.TrimSpace(w.Title), "Choices")
			parts = append(parts, fmt.Sprintf("[Attached UI: choices %q (%d options)]", title, count))
		case "html":
			title := cmp.Or(strings.TrimSpace(w.Title), "Widget")
			if sum := strings.TrimSpace(w.Summary); sum != "" {
				parts = append(parts, fmt.Sprintf("[Attached UI: widget %q — %s]", title, truncateText(sum, 140)))
			} else {
				parts = append(parts, fmt.Sprintf("[Attached UI: widget %q]", title))
			}
		default:
			title := cmp.Or(strings.TrimSpace(w.Title), w.Kind)
			parts = append(parts, fmt.Sprintf("[Attached UI: %s %q]", w.Kind, title))
		}
	}
	return strings.Join(parts, "\n")
}

func formatAttachedFilesHint(widgets []WidgetPayload) string {
	var parts []string
	for _, w := range widgets {
		if w.Kind != "files" {
			continue
		}
		dataMap, ok := w.Data.(map[string]any)
		if !ok {
			continue
		}
		rawFiles, ok := dataMap["files"].([]any)
		if !ok {
			continue
		}
		for _, item := range rawFiles {
			fm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name, _ := fm["name"].(string)
			mimeType, _ := fm["mime_type"].(string)
			var sizeBytes int64
			switch v := fm["size_bytes"].(type) {
			case float64:
				sizeBytes = int64(v)
			case int64:
				sizeBytes = v
			}
			if name != "" {
				parts = append(parts, fmt.Sprintf("%s (%s, %s)", name, formatByteSize(sizeBytes), cmp.Or(mimeType, "application/octet-stream")))
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "[Attached files staged in sandbox /work/in/: " + strings.Join(parts, ", ") + "]"
}

func (e *Engine) buildVaultsPromptSection() string {
	cfg := e.Config()
	var b strings.Builder
	b.WriteString("\n## Assistant Obsidian Vault\n")
	fmt.Fprintf(&b, "- %s (primary): _agent/, _skills/, Observational Memory; auto-write: [%s]; approval required elsewhere\n", PrimaryVaultName, strings.Join(cfg.AutoWriteDirs, ", "))
	b.WriteString("Use `vault_search`, `vault_read`, `vault_write`, `vault_append`, and `vault_delete`. Personal Obsidian vaults are managed by plugins (e.g. `big-boi` via `mcp__big-boi__bigboi_vault_*`).\n")
	return b.String()
}

func buildSelfModPromptSection(codeMode string, customTools []CustomToolSummary) string {
	var b strings.Builder
	b.WriteString("\n## Self-Modification\n")
	if codeMode == CodeModeOnly {
		b.WriteString("- **You own Fleet:** this chat app, web UI (`web/`, built to `internal/server/web/dist/`), and backend ARE the `fleet` repo. NEVER say \"the app controls that\" or \"check app settings\" — use config/skills/`_tools/` or spawn `fleet.spawn_agent` on an awake Mac to patch `fleet` and open a PR.\n")
		b.WriteString("- Behavior: edit `_agent/SOUL.md`, `HEARTBEAT.md`, or `_skills/<name>/SKILL.md` (`vault.write`, `skill.write`).\n")
		b.WriteString("- Settings/MCP/Alerts: `config.get`/`config.update`, `config.alerts`, `mcp_admin.*`, `fleet.notify_job` (read `self-extension`/`credentials-and-mcp`).\n")
		b.WriteString("- Custom tools (`_tools/`): `custom_admin.write(...)` -> hot-reloaded `custom.<name>(...)` in `code_exec` (SHA-256 verified).\n")
	} else {
		b.WriteString("- **You own Fleet:** this chat app, web UI (`web/`, built to `internal/server/web/dist/`), and backend ARE the `fleet` repo. NEVER say \"the app controls that\" or \"check app settings\" — use config/skills/`_tools/` or spawn `fleet_spawn_agent` on an awake Mac to patch `fleet` and open a PR.\n")
		b.WriteString("- Behavior: edit `_agent/SOUL.md`, `HEARTBEAT.md`, or `_skills/<name>/SKILL.md` (`vault_write`, `skill_write`).\n")
		b.WriteString("- Settings/MCP/Alerts: `assistant_config_get`/`assistant_config_update`, `assistant_config_alerts`, `mcp_*`, `fleet_notify_job` (read `self-extension`/`credentials-and-mcp`).\n")
		b.WriteString("- Custom tools (`_tools/`): `custom_tool_write` -> hot-reloaded `custom.<name>` inside Seatbelt Code Mode (SHA-256 verified).\n")
	}
	var pending []string
	for _, ct := range customTools {
		if ct.Status == customToolStatusApproved {
			fmt.Fprintf(&b, "- Custom tool `%s` (%s): %s\n", ct.CallPath, ct.Lang, ct.Description)
			continue
		}
		pending = append(pending, fmt.Sprintf("%s (%s)", ct.Name, ct.Status))
	}
	if len(pending) > 0 {
		b.WriteString("- Pending/modified `_tools/` (blocked until approved): " + strings.Join(pending, ", ") + " — inspect with `custom_tool_read` and approve via `custom_tool_approve`.\n")
	}
	return b.String()
}

func buildToolRoutingPromptSectionForTurn(cfg Config, lh LighthouseWorkerStatus, disableHostTools bool) string {
	ha := normalizeHostAccessConfig(cfg.HostAccess)
	var rwMounts []string
	for _, m := range ha.Paths {
		if m.Mode == HostPathModeReadWrite {
			rwMounts = append(rwMounts, m.Name+" ("+m.Path+")")
		}
	}
	lhLabel := "the lighthouse"
	if lh.Device != "" {
		lhLabel = fmt.Sprintf("the lighthouse (`%s`)", lh.Device)
	}
	var b strings.Builder
	b.WriteString("\n## Execution & Tool Routing (Pick the Right Tool First)\n")
	b.WriteString("- **Config & MCPs:** Use `assistant_config_get` / `assistant_config_update` (`assistant.json`), `mcp_configure` / `mcp_activate` / `mcp_restart`, and `onepassword_*` / `http_request_with_credential` (never `host_*` or `fleet_spawn_agent` for config).\n")
	if !disableHostTools && ha.Enabled && (len(ha.Paths) > 0 || ha.AllowExec) {
		rwNote := "`/tmp` only (no `read_write` mounts configured)"
		if len(rwMounts) > 0 {
			rwNote = "`/tmp` + `read_write` mounts [" + strings.Join(rwMounts, ", ") + "]"
		}
		b.WriteString("- **Lighthouse Seatbelt (`host_*` / `host_exec`):** Runs on " + lhLabel + " only; `host_exec` kernel-denies writes outside " + rwNote + " — it CANNOT install/upgrade host packages, edit unmounted repos, or restart LaunchAgents.\n")
	}
	if !disableHostTools && lh.Device != "" {
		fmt.Fprintf(&b, "- **Lighthouse host ops (`fleet_spawn_agent` on `%s`):** Only for host installs/LaunchAgents/stdio-MCP binaries outside `host_access`; inspect first and load `skill_read(\"lighthouse-self-config\")`.\n", lh.Device)
	}
	b.WriteString("- **Remote Mac coding (`laptop`, `office`, etc.):** Check `fleet_providers`, `fleet_list_agents`, and `fleet_list_paths` first; ask before substituting a mismatched device name.\n")
	if cfg.Sandbox.Enabled {
		b.WriteString("- **Files & Seatbelt (`sandbox_*`):** `/work` (online chat, offline events), `host_request_path_access` (ACLs), and `render_widget`/`render_a2ui` for UI.\n")
	}
	return b.String()
}

func buildHostAccessPromptSection(cfg Config) string {
	ha := normalizeHostAccessConfig(cfg.HostAccess)
	if !ha.Enabled || (len(ha.Paths) == 0 && !ha.AllowExec) {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Scoped Host File & Seatbelt Shell Access\n")
	if len(ha.Paths) > 0 {
		b.WriteString("- Mounts (`host_list_dir`/`host_read_file`; `host_edit_file`/`host_write_file` in `read_write` mounts, HITL):\n")
		for _, m := range ha.Paths {
			inc := ""
			if len(m.Include) > 0 {
				inc = fmt.Sprintf(", include=[%s]", strings.Join(m.Include, ", "))
			}
			fmt.Fprintf(&b, "  - `%s` (%s, mode=%s%s)\n", m.Name, m.Path, m.Mode, inc)
		}
	}
	if ha.AllowExec {
		b.WriteString("- `host_exec` runs inside macOS Seatbelt (direct chat only; offline/read-only default; `argv` without shell auto-runs safe reads when enabled). Secrets (`~/.fleet/op-service-account.token`, `assistant.*`, `~/.ssh`, Keychains) are hard-denied.\n")
	}
	return b.String()
}

func buildFleetMemoryPromptSection(fleetCtx string, hasDeps bool) string {
	if fleetCtx == "" && !hasDeps {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Fleet Standing Memory\n")
	if fleetCtx != "" {
		b.WriteString(fleetCtx)
		b.WriteByte('\n')
	}
	b.WriteString("- **Pre-flight memory check:** Read `[Relevant Fleet Memory]` or `fleet_memory_search` before spawn/merge/kill/PR/order/booking.\n")
	return b.String()
}

func buildBiasToActionPromptSection() string {
	return "\n## Bias to Action\n" +
		"- Run read-only inspection first without asking; invoke HITL-gated tools directly instead of asking in prose; batch parallel calls (or `code_exec`) and attach `render_a2ui`/`render_card` (`choices`) when multiple next steps exist.\n"
}

func buildAssistantConfigPromptSection(cfg Config) string {
	var b strings.Builder
	b.WriteString("\n## Assistant Configuration & Models\n")
	fmt.Fprintf(&b, "- Models: `default_chat=%s`, `fast=%s`, `heartbeat=%s`, `frontier=%s`, `decision=%s`, `observer=%s`, `routing.mode=%s` (zdr=%v).\n",
		cfg.Models.DefaultChat, cfg.Models.Fast, cfg.Models.Heartbeat, cfg.Models.Frontier, cfg.Models.Decision, cfg.Models.Observer, cfg.Routing.Mode, cfg.ZDR)
	b.WriteString("- Config: `assistant_config_get`/`assistant_config_update` (`host_access`/`auto_approve` Settings/CLI-only), `assistant_config_alerts`, `assistant_hitl_policy` (`ask_form`).\n")
	return b.String()
}

func (e *Engine) buildOPPromptSection(ctx context.Context) string {
	hasTok := ResolveOPToken(e.opTokenPath) != ""
	if !hasTok && e.Probes.ListVaults == nil {
		return ""
	}
	vaults, err := e.listOPVaultsCached(ctx)
	if (err != nil || len(vaults) == 0) && !hasTok {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## 1Password Agent Vault (Zero-Exposure)\n")
	if len(vaults) > 0 {
		names := make([]string, 0, len(vaults))
		for _, v := range vaults {
			names = append(names, v.Name)
		}
		b.WriteString("Accessible vaults: " + strings.Join(names, ", ") + "\n")
	}
	b.WriteString("Use `onepassword_list_items`, `onepassword_get_item_meta`, `http_request_with_credential` (`save_to_sandbox`), and `mcp_configure`/`mcp_oauth_connect` without exposing secrets. Load `skill_read(\"credentials-and-mcp\")` for OAuth 2.1 HTTP MCP setup, domain-scope routing (ad-hoc MCP vs. plugin), and attachment details.\n")
	return b.String()
}

func buildOnDemandMCPPromptSection(cfg Config, skills []Skill) string {
	var onDemand []MCPServerConfig
	for _, raw := range cfg.MCPServers {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name != "" && srv.Enabled && srv.LoadMode == MCPLoadModeOnDemand {
			onDemand = append(onDemand, srv)
		}
	}
	if len(onDemand) == 0 {
		return ""
	}
	bindings := make(map[string][]string)
	for _, sk := range skills {
		for _, srvName := range sk.MCPServers {
			bindings[srvName] = appendUniqueString(bindings[srvName], sk.Name)
		}
	}
	var b strings.Builder
	b.WriteString("\n## On-Demand MCP Servers (Load via Skill or mcp_activate)\n")
	b.WriteString("- All servers listed below are **enabled and ready** (`status=\"on_demand_ready\"`, `dormant=true`, `connected=false` in `mcp_list` means sleeping, NOT off/disabled). Never tell the user an on-demand server is off — activate it immediately with `skill_read(...)` or `mcp_activate(...)` (`mcp_admin.activate(...)` in Code Mode).\n")
	for _, srv := range onDemand {
		bound := bindings[srv.Name]
		if len(bound) > 0 {
			reads := make([]string, 0, len(bound))
			for _, skName := range bound {
				reads = append(reads, fmt.Sprintf("`skill_read(%q)`", skName))
			}
			fmt.Fprintf(&b, "- `%s` (load via %s)\n", srv.Name, strings.Join(reads, " or "))
		} else {
			fmt.Fprintf(&b, "- `%s` (no skill bound — use `mcp_activate`)\n", srv.Name)
		}
	}
	return b.String()
}

func (e *Engine) buildInstalledPluginsPromptSection() string {
	var snap PluginSnapshot
	if e != nil {
		snap = e.currentPluginSnapshot()
	}
	var b strings.Builder
	b.WriteString("\n## Installed Plugins & Integration Scope\n")
	if len(snap.Plugins) == 0 {
		b.WriteString("- Installed: (none)\n")
	} else {
		skillsByPlugin := make(map[string][]string)
		for _, sk := range snap.Skills {
			pName := strings.ToLower(strings.TrimSpace(sk.PluginName))
			if pName != "" && sk.Slug != "" {
				skillsByPlugin[pName] = appendUniqueString(skillsByPlugin[pName], sk.Slug)
			}
		}
		sortedPlugins := slices.Clone(snap.Plugins)
		slices.SortFunc(sortedPlugins, func(x, y plugins.Manifest) int {
			return strings.Compare(x.Name, y.Name)
		})
		for _, mf := range sortedPlugins {
			var facets []string
			if mcps := mf.ActiveMCPServersForOS(runtime.GOOS); len(mcps) > 0 {
				parts := make([]string, 0, len(mcps))
				for _, m := range mcps {
					exp := cmp.Or(m.Exposure, ExposurePersonalDevices)
					if m.LoadMode != "" {
						parts = append(parts, fmt.Sprintf("%s (%s, %s)", m.Name, exp, m.LoadMode))
					} else {
						parts = append(parts, fmt.Sprintf("%s (%s)", m.Name, exp))
					}
				}
				facets = append(facets, "mcp: "+strings.Join(parts, ", "))
			}
			if mf.Events != nil && strings.TrimSpace(mf.Events.EmitsPrefix) != "" {
				facets = append(facets, "events: "+strings.TrimSpace(mf.Events.EmitsPrefix))
			}
			if sks := skillsByPlugin[strings.ToLower(strings.TrimSpace(mf.Name))]; len(sks) > 0 {
				slices.Sort(sks)
				facets = append(facets, "skills: "+strings.Join(sks, ", "))
			}
			desc := cmp.Or(strings.TrimSpace(mf.Description), "installed plugin")
			if len(facets) > 0 {
				fmt.Fprintf(&b, "- `%s`: %s [%s]\n", mf.Name, desc, strings.Join(facets, "; "))
			} else {
				fmt.Fprintf(&b, "- `%s`: %s\n", mf.Name, desc)
			}
		}
	}
	b.WriteString("- **Scope routing:** Self-configure stateless/ad-hoc connectors via `mcp_configure`; for account-bound, stateful, event-emitting, or UI-backed integrations (e.g., personal Google Workspace/DoorDash/GitHub/home -> `big-boi`, Slack -> `slacker`), recommend and offer to extend matching plugin or build a new plugin (`skill_read(\"credentials-and-mcp\")`).\n")
	return b.String()
}

func buildGoogleCalendarGuidanceSection(cfg Config) string {
	hasCalendar := false
	for _, raw := range cfg.MCPServers {
		srv := NormalizeMCPServerConfig(raw)
		if !srv.Enabled {
			continue
		}
		if strings.Contains(strings.ToLower(srv.Name), "calendar") || strings.Contains(strings.ToLower(srv.URL), "calendarmcp.googleapis.com") {
			hasCalendar = true
			break
		}
	}
	if !hasCalendar {
		return ""
	}
	return "\n## Google Calendar Invite Sharing (`fromGmail` Reservations)\n" +
		"- Auto-imported Gmail reservations (`eventType: \"fromGmail\"`) reject adding attendees via `update_event`; call `create_event` with the original event details and `attendees` instead (see `skill_read(\"credentials-and-mcp\")`).\n"
}

func buildLighthouseWorkerPromptSection(lh LighthouseWorkerStatus) string {
	if lh.Device == "" {
		return ""
	}
	var b strings.Builder
	if lh.WorkerOnline {
		fmt.Fprintf(&b, "\n## Lighthouse Host Worker (%s, online)\n", lh.Device)
		fmt.Fprintf(&b, "- Spawn `fleet_spawn_agent(device=%q, harness=\"agy\", repo_path=\"~\", policy=\"auto\")` only for lighthouse installs/services outside `host_access` (never for config, MCP config, or normal repo coding; load `skill_read(\"lighthouse-self-config\")` first).\n", lh.Device)
	} else {
		fmt.Fprintf(&b, "\n## Lighthouse Host Worker (%s, offline)\n", lh.Device)
		fmt.Fprintf(&b, "- `%s` daemon is offline; run `fleet node install` on `%s` if host package/service ops are needed.\n", lh.Device, lh.Device)
	}
	return b.String()
}

func buildGenerativeUIPromptSection() string {
	return strings.ReplaceAll(`
## Generative UI
- Use ~ask_form~ (forms), ~render_card~ (~choices~, ~key_value~, ~agents~, ~agenda~, ~markdown~), ~render_table~, ~render_dashboard~, or ~render_ui~ (~dsl~ or ~intent~+~data~), then ~render_a2ui~/~render_widget~ (CSP, ~--accent~/~--text~/~--surface~, ~window.fleet.submit~/~data-fleet-action~; no raw fences).
- UI renders below text; use ~mcp_oauth_connect~ for OAuth; load ~skill_read("generative-ui")~ for DSL/widget syntax.
`, "~", "`")
}

func buildLocationPromptSection() string {
	return strings.ReplaceAll(`
## User Location & Local Context
- Turns may end with ~[Client context: ...]~ (local time, device, ~1 km location, ~home_airports~); use ~live~/~cached~ location for nearby lookups or ~home_airports~ for flights. If ~unset~/~stale~/~home_default~ on a local ask, attach ~render_card(kind="location_opt_in")~.
`, "~", "`")
}
