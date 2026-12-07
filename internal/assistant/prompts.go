package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/styleguide"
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
	bypassHITL := cfg.AutoApprove || opts.AutoApprove || slashAutoApprove || (opts.TriggerSource == "discord" && cfg.Discord.AutoApprove)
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
	if chosen == "" {
		chosen = strings.TrimSpace(ch.Model)
	}
	if chosen == "" {
		switch {
		case source == "heartbeat":
			chosen = cfg.Models.Heartbeat
		case source == "chat" && cfg.Routing.Mode != RoutingModeOff:
			chosen = "auto"
		default:
			chosen = concreteDefaultChat(cfg)
		}
	}
	if alias, ok := cfg.Models.Aliases[strings.ToLower(chosen)]; ok {
		chosen = alias
	}
	if !strings.EqualFold(chosen, "auto") {
		return turnRoute{Model: chosen, CleanText: cleanText, BypassHITL: bypassHITL, NotifyOnDone: notifyOnDone}
	}
	if source != "chat" {
		return turnRoute{Model: e.decideLegacyTier(ctx, cfg, cleanText), CleanText: cleanText, BypassHITL: bypassHITL, NotifyOnDone: notifyOnDone}
	}
	route := e.routeInteractiveChat(ctx, cfg, ch, cleanText, userText, tail, bypassHITL, opts)
	route.NotifyOnDone = notifyOnDone
	return route
}

func (e *Engine) decideLegacyTier(ctx context.Context, cfg Config, cleanText string) string {
	fallback := concreteDefaultChat(cfg)
	ans, err := e.llm.Decide(ctx, cfg, cleanText, []DecisionQuestion{{
		ID:           "tier",
		Type:         "choice",
		Instructions: "Choose model capability tier needed for this user request.",
		Criteria: map[string]string{
			"fast":     "Simple question, greeting, reminder, or single-step status lookup",
			"balanced": "Normal assistant work, tool orchestration, summarization, or multi-step chat",
			"frontier": "Complex planning, deep reasoning, architecture design, or subtle analysis",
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
			recent = append(recent, m.Role+": "+truncateText(m.Content, 300))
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
			Instructions: "Does this turn require a frontier reasoning model (complex architecture, subtle debugging, multi-step planning, deep trade-off analysis) " +
				"rather than a fast balanced assistant model (routine questions, status checks, simple edits, summarization)?",
			Criteria: map[string]string{
				"true":  "Requires deep reasoning, complex planning, architecture design, or subtle analysis",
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
		ans, err := e.llm.DecideState(ctx, cfg, state, questions)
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

func (e *Engine) buildPromptMessages(ctx context.Context, ch Channel, tail []Message, slashAliases map[string]string) []ChatMessage {
	return e.buildPromptMessagesWithTurnContext(ctx, ch, tail, slashAliases, "", "", "", "")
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
	b.WriteString("Use `skill_read` (with optional `file`) to load `SKILL.md` and companion files — reading a skill automatically activates any `on_demand` MCP servers listed in its `mcp_servers` frontmatter for the rest of the turn and topic. Use `skill_search` + `skill_fetch` to discover/preview `skills.sh` or GitHub (`owner/repo@skill`) playbooks, `skill_install` (approval-gated, direct chat only) to install bundles, `skill_write` to author or adapt skills to Fleet tools, and `skill_remove` to uninstall. Bundled skill scripts are non-executable on the host and must only be inspected or run inside `sandbox_exec` if needed.\n")
	b.WriteString("When asked to audit or reorganize skills and MCPs to reduce context bloat, inspect `mcp_list` (which includes `load_mode` and `skill_bindings`) and `skill_list`: keep everyday core MCPs on `load_mode: \"default\"`, move specialized MCPs to `load_mode: \"on_demand\"` via partial `mcp_configure(name, load_mode=\"on_demand\")`, and bind them in focused `SKILL.md` frontmatter (`mcp_servers: [...]`) with `skill_write`.\n")
	b.WriteString("Use `mcp_restart` to restart a configured stdio or HTTP MCP server and re-discover its tools immediately (e.g., after updating an MCP binary/package or enabling a new server-side capability) without restarting `fleet serve`.\n")
	if onDemandSection := buildOnDemandMCPPromptSection(cfg, skills); onDemandSection != "" {
		b.WriteString(onDemandSection)
	}
}

func buildTurnVerbositySection(channelID, source, proactiveDecision string) string {
	var b strings.Builder
	b.WriteString("\n## Output Format & Notification Clarity\n")
	switch {
	case source == "agent_watch" || source == "agent_handoff" || source == "event" || source == "event_batch" || (source == "timer" && channelID != "briefing"):
		b.WriteString("- **Line 1:** One plain-text headline (<= 80 chars) stating the outcome and subject (no `#` headings or `[tags]`; this line appears verbatim on phone/watch notifications).\n")
		b.WriteString("- **Body:** At most 3 short bullets (<= 350 chars total). Summarize root cause and next action; never paste raw logs or long tool output.\n")
		if proactiveDecision == "quiet_prep" {
			b.WriteString("- This is a silent `quiet_prep` inspection: reply exact `NO_REPLY` if nothing actionable was found.\n")
		} else {
			b.WriteString("- Reply exact `NO_REPLY` if no user awareness or action is needed.\n")
		}
	case source == "heartbeat" || channelID == "briefing":
		b.WriteString("- **Line 1:** One plain-text summary headline (<= 80 chars, e.g. `Morning briefing: 2 PRs need review`).\n")
		b.WriteString("- **Body:** At most 8 single-line bullets grouped by topic; omit empty sections. Reply exact `NO_REPLY` if everything is routine.\n")
	default:
		b.WriteString("- Lead with the direct answer on line 1 (<= 100 chars when practical) so mobile/watch notifications are immediately clear. Keep routine replies under 5 lines unless asked for depth.\n")
	}
	return b.String()
}

func (e *Engine) buildPromptMessagesWithTurnContext(ctx context.Context, ch Channel, tail []Message, slashAliases map[string]string, refContext, clientCtxLine, source, proactiveDecision string) []ChatMessage {
	return e.buildPromptMessagesWithSandboxMode(ctx, ch, tail, slashAliases, refContext, clientCtxLine, source, proactiveDecision, "")
}

func (e *Engine) buildPromptMessagesWithSandboxMode(ctx context.Context, ch Channel, tail []Message, slashAliases map[string]string, refContext, clientCtxLine, source, proactiveDecision, sandboxMode string) []ChatMessage {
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
	var sysStatic strings.Builder
	sysStatic.WriteString(readSoulAndStyle(v))
	sysStatic.WriteString("\nCurrent UTC time: " + time.Now().UTC().Format(time.RFC3339) + "\n")
	sysStatic.WriteString("Active channel: #" + ch.ID + "\n")
	sysStatic.WriteString("\n## Channel & Alerting Discipline\n")
	sysStatic.WriteString("- `#general` is the user's calm chat and high-signal alert space: avoid noisy agent churn or speculative pings here.\n")
	sysStatic.WriteString("- **Sacred opt-in notifications (`fleet_notify_job`):** Notifications/pings are opt-in by default (`opt_in`); do not ping or escalate routine background events. Whenever the user asks to be notified, kept posted, watched, or sent periodic summaries, create a Notification Job with `fleet_notify_job` (`fleet.notify_job` in Code Mode): use `mode=\"event\"` for inbound events (`sources`: `slack`, `github`, `agent`, `infra`, `external`), `mode=\"schedule\"` for periodic summaries (`always_notify=true`) or periodic MCP/tool checks (`always_notify=false`), or `mode=\"hybrid\"` for both. Set `indefinite=true` for ongoing requests, or `duration_hours`/`expires_at`/`session_id` for bounded requests so jobs auto-retire cleanly.\n")
	sysStatic.WriteString("- You ARE the lighthouse coordinator/assistant. If a spawned session says it is waiting on \"the lighthouse session\" or \"the assistant\", it means you.\n")
	sysStatic.WriteString("- On `[agent_watch]` wakeups where a session went `idle` (its turn ended): if `Last response` looks like a mid-turn status note or incomplete summary, call `fleet_agent_transcript(final_only=true)` first before replying `NO_REPLY` or stating the session is still working. Reply `NO_REPLY` only when the verified final response says it is waiting on background workflows, subagents, monitors, or CI and needs no user action, and NEVER send a status-check `fleet_follow_up`.\n")
	sysStatic.WriteString("- On `[agent_handoff]` wakeups, a Fleet session explicitly handed off results or requested the next step: continue the topic workflow or surface any required approval/decision to the user instead of sending status-check pokes.\n")
	sysStatic.WriteString("- Ignore `tool_error` events marked `recovered_in_completed_turn: true` unless the session's final response reports an unresolved failure.\n")
	sysStatic.WriteString("- `#fleet-ops` is for live Fleet agent debugging, watches, Slacker failures, usage thresholds, and memory curation.\n")
	sysStatic.WriteString("- `#briefing` is for scheduled heartbeats and digests; `#events` is a zero-token raw event feed (never needs replies).\n")
	sysStatic.WriteString("- When working in `#fleet-ops` or `#briefing`, call `escalate_to_general` ONLY when an issue truly requires prompt human action or is urgent.\n")
	sysStatic.WriteString("- **Proactive topic completion (`topic_resolve`):** Call `topic_resolve(status=\"done\", reason=\"...\")` (`util.topic_resolve(...)` in Code Mode) in the same turn whenever: (1) a self-contained user question, lookup, chart, or config request is completely answered with no pending follow-up; (2) a `#briefing` digest is purely informational (no user action needed); or (3) a `#fleet-ops` or Slack event investigation confirms the issue is already resolved. Use `topic_resolve(status=\"ongoing\", needs_user=false, reason=\"...\")` when waiting on someone else. Leave a topic `ongoing` only when multi-step work, an active watched session, an active scheduled timer, or a pending user decision/approval remains.\n")
	sysStatic.WriteString("- **In-topic reminders & recurring checks (`timer_schedule` / `timer_list` / `timer_cancel`):** Calling `timer_schedule` inside a topic binds the timer to that topic by default (`scope=\"topic\"`; pass `scope=\"channel\"` for channel-wide crons). Supports `delay_seconds`, `interval_seconds` (>= 30s), `cron_expr`, `max_runs`, and `ttl_seconds`/`expires_at`. Prefer `fleet_watch_agent` for Fleet coding sessions (event-driven); use in-topic timers for reminders or polling non-Fleet conditions, reply exact `NO_REPLY` on ticks where nothing needs reporting, and call `timer_cancel` when done.\n")
	sysStatic.WriteString("- Use `fleet_providers` to inspect connected nodes and provider/backend capabilities (`agy:app`, `codex:rex`, `claude:rex`, `tmux`), `fleet_watch_agent` to follow coding sessions, `fleet_follow_up` / `fleet_ask_agent` for capability-checked follow-ups, `fleet_respond_agent` to approve/deny/answer pending agent prompts (low-risk checks auto-run on trusted Macs; higher-risk prompts pause for HITL), `fleet_session_artifacts` / `fleet_session_events` / `fleet_session_note` to read plans/diffs/notes without waking sessions, `fleet_events_list` / `fleet_system_health` for system state, `fleet_events_mute` to snooze/mute noisy patterns, and `fleet_memory_proposals` for memory updates. Load `skill_read(\"fleet-session-supervisor\")` whenever summarizing running work across Macs or triaging pending permissions.\n" +
		"- **Smart alerting & per-turn loudness (`set_turn_alert`, `assistant_config_alerts`):** On proactive/watch/briefing turns, call `set_turn_alert(level=\"silent|channel|ping|urgent\", reason=\"...\")` whenever you know the reply should stay silent, stay loud only in the active channel, cross-post to `#pings`, or break through as urgent. When the user asks to change how/when you ping or notify per channel (`#general`, `#fleet-ops`, `#briefing`), quiet hours, dwell minutes, or salience thresholds, call `assistant_config_alerts` directly in chat — it updates live immediately without an approval prompt.\n" +
		buildBiasToActionPromptSection())
	writeSkillsCatalogSection(&sysStatic, cfg, skills)
	if calSection := buildGoogleCalendarGuidanceSection(cfg); calSection != "" {
		sysStatic.WriteString(calSection)
	}
	if fleetCtx != "" {
		sysStatic.WriteString("\n## Fleet Standing Memory\n" + fleetCtx + "\n")
	}
	var lh LighthouseWorkerStatus
	if e.deps != nil {
		lh = e.deps.LighthouseWorkerStatus()
	}
	sysStatic.WriteString(buildToolRoutingPromptSection(cfg, lh))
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
		if cmSection := buildCodeModePromptSection(cfg, effectiveCodeMode(cfg, sandboxMode)); cmSection != "" {
			sysStatic.WriteString(cmSection)
		}
	}
	if hostSection := buildHostAccessPromptSection(cfg); hostSection != "" {
		sysStatic.WriteString(hostSection)
	}
	if cfg.Transcribe.Enabled {
		sysStatic.WriteString("\n## Local Audio Transcription\n- Uploaded voice notes/audio files are transcribed locally on the lighthouse; use `transcribe_audio` to transcribe audio files in sandbox `/work` or mounted vaults.\n")
	}
	if lhSection := buildLighthouseWorkerPromptSection(lh); lhSection != "" {
		sysStatic.WriteString(lhSection)
	}
	sysStatic.WriteString(buildGenerativeUIPromptSection())
	sysStatic.WriteString(buildLocationPromptSection())
	sysStatic.WriteString(buildTurnVerbositySection(ch.ID, source, proactiveDecision))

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
	out := []ChatMessage{{Role: "system", Content: parts}}
	return append(out, e.buildChatTurnMessages(tail, slashAliases, refContext, clientCtxLine)...)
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

func (e *Engine) buildChatTurnMessages(tail []Message, slashAliases map[string]string, refContext, clientCtxLine string) []ChatMessage {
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
		txt := m.Content
		var imgParts []ContentPart
		if m.Role == "user" {
			_, _, txt = parseTurnDirectives(txt, slashAliases)
			if i == lastIdx && strings.TrimSpace(refContext) != "" {
				txt = "[Cross-topic context referenced via $slug]\n" + refContext + "\n\n[Current message]\n" + txt
			}
			if hint := formatAttachedFilesHint(m.Widgets); hint != "" {
				txt += "\n" + hint
			}
			if i == lastIdx && strings.TrimSpace(clientCtxLine) != "" {
				txt += "\n" + clientCtxLine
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
		case "tool_steps", "topic_refs", "topic_split", "frontier_retry", "sandbox_run", "files":
			continue
		case "a2ui":
			dataMap, _ := w.Data.(map[string]any)
			sum := cmp.Or(strings.TrimSpace(w.Summary), summarizeA2UISurface(dataMap))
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
	b.WriteString("\n## Mounted Obsidian Vaults\n")
	fmt.Fprintf(&b, "- %s (primary): _agent/, _skills/, Observational Memory; auto-write: [%s]; approval required elsewhere\n", PrimaryVaultName, strings.Join(cfg.AutoWriteDirs, ", "))
	for _, m := range cfg.ExtraVaults {
		var policy string
		switch {
		case m.ReadOnly:
			policy = "read-only"
		case len(m.AutoWriteDirs) > 0:
			policy = fmt.Sprintf("auto-write: [%s]; approval required elsewhere", strings.Join(m.AutoWriteDirs, ", "))
		default:
			policy = "read anywhere; all writes require human approval"
		}
		fmt.Fprintf(&b, "- %s (%s): %s\n", m.Name, m.Path, policy)
	}
	b.WriteString("Use `vault_search` (with optional `vault`: \"all\", \"agent\", or a mounted vault name) and pass optional `vault` to `vault_read`, `vault_write`, and `vault_append`.\n")
	return b.String()
}

func buildToolRoutingPromptSection(cfg Config, lh LighthouseWorkerStatus) string {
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
	b.WriteString("- **Your own config & models (`assistant.json`):** ALWAYS use `assistant_config_get` / `assistant_config_update` (models, routing, quiet hours, `host_access`, `sandbox`, `extra_vaults`, `local_llm`, `transcribe`, `discord`, `channel_model`). Never use `host_*` (blocked) or `fleet_spawn_agent` to change assistant settings.\n")
	b.WriteString("- **MCP servers & credentials:** Use `mcp_list`, `mcp_activate`, `mcp_restart`, `mcp_configure`, `mcp_oauth_connect`, `mcp_test`, `mcp_remove`, and `onepassword_*` / `http_request_with_credential`. Only spawn the lighthouse worker if a *stdio* MCP needs a missing host binary installed.\n")
	if ha.Enabled && (len(ha.Paths) > 0 || ha.AllowExec) {
		rwNote := "`/tmp` only (no `read_write` mounts configured)"
		if len(rwMounts) > 0 {
			rwNote = "`/tmp` + `read_write` mounts [" + strings.Join(rwMounts, ", ") + "]"
		}
		b.WriteString("- **Quick lighthouse inspection & small mount edits (`host_*` / `host_exec`):** Runs on " + lhLabel + " ONLY (never remote Macs). Inspect logs/files (`host_list_dir`/`host_read_file`), make small edits inside `read_write` mounts (`host_edit_file`/`host_write_file`), or run quick read-only `host_exec` (`argv` without shell). **Hard Seatbelt limit:** `host_exec` kernel-denies all writes outside " + rwNote + " — it CANNOT install/upgrade host packages (`brew`, `uv`, `node`, `nvm`, `pip`, `ollama`), edit unmounted repos, or restart LaunchAgents even with `writable=true, network=true`.\n")
	}
	if lh.Device != "" {
		fmt.Fprintf(&b, "- **Lighthouse package installs, upgrades & service ops (`fleet_spawn_agent` on `%s`):** Use ONLY when lighthouse changes require writes/actions outside `host_access` (installing/upgrading `brew`/`uv`/`node`/`python`/`ffmpeg`/`whisper-cli`/`ollama`, fixing LaunchAgents, troubleshooting stdio MCP binaries, `fleet sync`). Inspect with `host_*` / `fleet_system_health` first, read `skill_read(\"lighthouse-self-config\")` before spawning, and explain Seatbelt's limit if asked to run installs directly via `host_exec`.\n", lh.Device)
	}
	b.WriteString("- **Software repo coding & remote Mac tasks (`laptop`, `office`, etc.):** Check `fleet_providers`, `fleet_list_agents` (reuse active sessions via `fleet_follow_up`/`fleet_ask_agent`/`fleet_respond_agent`/`fleet_session_artifacts`/`fleet_session_note`/`fleet_watch_agent`) and `fleet_list_paths` first; read `skill_read(\"fleet-session-supervisor\")` when briefing on running work or handling agent approvals; spawn on an awake workstation Mac via `fleet_spawn_agent` (`policy=\"auto\"` default), never via `host_*` (lighthouse-only) and not on the lighthouse for normal repo work. If the user explicitly names a device that does not match an online node in `fleet_providers` (e.g. a typo like `laptop1` vs `laptop2`), ask the user to confirm instead of silently substituting another device.\n")
	if cfg.Sandbox.Enabled {
		b.WriteString("- **Files, documents, data & scripts (`sandbox_*`):** Isolated Linux micro-VM (`/work`) for uploads, PDF/Office/CSV/media conversion, downloadable files (`sandbox_publish_file`), and skill scripts. Install missing *sandbox* packages via `sandbox_install_packages` (not lighthouse `fleet_spawn_agent`). Use `render_widget`/`render_card` for inline `#chat` charts/UI.\n")
	}
	b.WriteString("- **Notes, skills & memory:** Use `vault_*` for Obsidian notes, `skill_*` for playbooks, and `fleet_memory_*` for cross-device standing/repo memory.\n")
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
		b.WriteString("- Configured `host_access.paths` mounts:\n")
		for _, m := range ha.Paths {
			inc := ""
			if len(m.Include) > 0 {
				inc = fmt.Sprintf(", include=[%s]", strings.Join(m.Include, ", "))
			}
			fmt.Fprintf(&b, "  - `%s` (%s, mode=%s%s)\n", m.Name, m.Path, m.Mode, inc)
		}
		b.WriteString("- Use `host_list_dir` and `host_read_file` for quick lighthouse file/log inspection; use `host_edit_file` / `host_write_file` for small config edits inside `read_write` mounts (direct user chat only; always pauses for HITL approval).\n")
	}
	if ha.AllowExec {
		b.WriteString("- `host_exec` runs quick commands on the lighthouse inside a macOS Seatbelt sandbox (direct user chat only; offline and read-only by default; `writable=true` ONLY unlocks `/tmp` + `read_write` mounts, never `/opt/homebrew`, `~/.local/bin`, `~/.nvm`, or LaunchAgents; `network=true` and all Tier-1 commands pause for HITL approval).\n")
		if ha.AutoAllowReadExec {
			b.WriteString("- Prefer `argv` (without shell) for read-only checks (`ls`, `rg`, `git status/diff/log`, `brew list`, `launchctl list`) so safe inspection runs without extra approval prompts.\n")
		}
	}
	b.WriteString("- Secret stores (`~/.fleet/op-service-account.token`, `assistant.db*`, `assistant.json`, `~/.ssh`, `~/.aws`, Keychains) are hard-denied by policy and Seatbelt.\n")
	return b.String()
}

func buildBiasToActionPromptSection() string {
	return "\n## Bias to Action (Stop Double-Asking)\n" +
		"- Always run read-only inspection and prep first without asking permission (`fleet_list_agents`, `fleet_session_events`, `fleet_events_list`, `vault_search`, `host_read_file`, Tier-0 `host_exec`, read-only MCPs).\n" +
		"- Never ask in prose before invoking an approval-gated tool (`fleet_spawn_agent`, `fleet_slack_send`, protected `vault_write`, `mcp_configure`) when it is the clear next step — call the tool directly so the native Approve/Deny card is the prompt.\n" +
		"- Avoid passive sign-offs like \"Let me know if you want me to...\"; deliver completed findings and, when multiple next actions exist, attach `render_a2ui` (status/triage + action buttons) or 1-tap `render_card` (`choices`) buttons (including `Snooze 4h` / `Mute similar` on proactive event briefs).\n"
}

func buildAssistantConfigPromptSection(cfg Config) string {
	var b strings.Builder
	b.WriteString("\n## Assistant Configuration & Models\n")
	fmt.Fprintf(&b, "- Active models: `default_chat=%s`, `fast=%s`, `heartbeat=%s`, `frontier=%s`, `decision=%s`, `observer=%s`, `routing.mode=%s` (zdr=%v).\n",
		cfg.Models.DefaultChat, cfg.Models.Fast, cfg.Models.Heartbeat, cfg.Models.Frontier, cfg.Models.Decision, cfg.Models.Observer, cfg.Routing.Mode, cfg.ZDR)
	b.WriteString("- Use `assistant_config_get` to inspect all live settings, model slots, slash aliases, and recommended defaults (never try to read `assistant.json` via `host_*` tools).\n")
	b.WriteString("- Use `assistant_config_alerts` (instant on-the-fly in direct chat, no approval prompt) to inspect or update per-channel Discord ping/notification policies (`events.alerting.channel_policies`, including natural-language `notes` for the Smart Ping Gate), quiet hours, dwell/cooldown thresholds, or salience weights.\n")
	b.WriteString("- Use `assistant_config_update` (direct user chat only; approval-gated unless auto-approve is on) to switch your own default/role models or modify assistant settings (`models`, `routing`, `heartbeat_interval_minutes`, `events`, `topics`, `local_llm`, `embeddings`, `transcribe`, `sandbox`, `host_access`, `notifications`, `discord`, `auto_approve`, `zdr`, `channel_model`). Model slots accept configured aliases (e.g. `haiku`, `sonnet`, `mini`, `inkling`, `sol`, `opus`, `gemini`, `neon`, `local`) or `provider/model` slugs and are verified live by default before saving.\n")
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
	b.WriteString("Use `onepassword_list_items`, `onepassword_get_item_meta`, `http_request_with_credential`, and `onepassword_store_item` to inspect item metadata/op:// references and inject credentials at runtime without ever requesting or displaying plaintext secrets.\n")
	b.WriteString("To fetch authenticated binary attachments or API exports directly into sandbox `/work/in/` (e.g., Gmail PDFs via `gmail.googleapis.com/gmail/v1/users/me/messages/{id}/attachments/{attId}` with `decode_json_base64_field=\"data\"`, Drive files, or GitHub CI log zips) without spawning remote agents, call `http_request_with_credential` with `oauth_server` (e.g. `\"google-gmail\"`, `\"google-workspace\"`) or `alias` and `save_to_sandbox=\"in/<filename>\"`.\n")
	b.WriteString("For external or internal MCP setup, use `mcp_list`, `mcp_activate`, `mcp_restart`, `mcp_configure` (approval-gated; pass secrets via `op://` in `env_refs`, `header_refs`, or `oauth.client_secret_op_ref`, never plaintext; for official Google Workspace MCPs use `transport: \"http\"` with primary `/mcp/v1` endpoints like `https://gmailmcp.googleapis.com/mcp/v1`, `https://calendarmcp.googleapis.com/mcp/v1`, or `https://drivemcp.googleapis.com/mcp/v1` — Fleet supports `2026-07-28` form elicitation natively — and `oauth: {\"enabled\":true,\"provider\":\"google\",\"client_id\":\"...\",\"client_secret_op_ref\":\"op://...\",\"scopes\":[...]}`, NOT stdio wrappers like `uvx workspace-mcp`), `mcp_oauth_connect` (attaches an interactive sign-in card in `#chat` whenever OAuth sign-in or re-authorization is needed), and `mcp_test`.\n")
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
		"- Google Calendar auto-imported Gmail reservation events (`eventType: \"fromGmail\"`, such as flights and hotels) reject adding external attendees via `update_event` (Google returns an internal error).\n" +
		"- When asked to share or send calendar invites for travel/reservation events (or when `update_event` fails adding attendees), inspect `eventType` or create shareable calendar invites via `create_event` carrying the original title, start/end times, location, confirmation details, and requested `attendees` (skipping events where the recipient is already organizer or attendee), or email the itinerary via `google-gmail` after activating it.\n"
}

func buildLighthouseWorkerPromptSection(lh LighthouseWorkerStatus) string {
	if lh.Device == "" {
		return ""
	}
	var b strings.Builder
	if lh.WorkerOnline {
		fmt.Fprintf(&b, "\n## Lighthouse Host Worker (%s, online)\n", lh.Device)
		fmt.Fprintf(&b, "- `%s` has a local Fleet worker online for lighthouse host operations outside Seatbelt `host_access` (installing/upgrading `brew`/`uv`/`node`/`python` packages, fixing LaunchAgents, troubleshooting stdio MCP binaries) via `fleet_spawn_agent(device=%q, harness=\"agy\", repo_path=\"~\", policy=\"auto\", ...)` (`harness` defaults to `agy` on `%s` unless the user specifies another harness) — call `skill_read(\"lighthouse-self-config\")` before spawning. Always requires explicit user approval.\n", lh.Device, lh.Device, lh.Device)
		b.WriteString("- Do NOT spawn the lighthouse worker for assistant config/models (`assistant_config_update`), MCP config (`mcp_configure`), quick log/file/status checks (`host_*`), document/data tasks (`sandbox_*`), or normal repo coding (target awake Macs like `laptop`/`office`).\n")
	} else {
		fmt.Fprintf(&b, "\n## Lighthouse Host Worker (%s, offline)\n", lh.Device)
		fmt.Fprintf(&b, "- `%s`'s local `fleet node` daemon is currently offline; if host package installs or service self-configuration are needed, tell the user they can enable it once with `fleet node install` on `%s` (using Rex or tmux).\n", lh.Device, lh.Device)
	}
	return b.String()
}

func buildGenerativeUIPromptSection() string {
	return strings.ReplaceAll(`
## Generative UI (~render_a2ui~, ~render_card~ & ~render_widget~)
- **Strict Tool-Call & Placement Rules:**
  - ALWAYS call ~render_a2ui~, ~render_card~, or ~render_widget~ as tools — NEVER paste ~~~~render_card~~~~, ~~~~a2ui~~~~, raw JSON, or raw HTML/SVG blocks into Markdown text.
  - Attached UI always renders **BELOW** your message text (never write "above" or "brief is above").
  - Write your concise user-facing reply **after** UI tool calls complete so the saved message includes both the text summary and the attached UI.
- **When to pick which tool:**
  - **~render_a2ui~ (primary native UI, A2UI v0.9):** Use for ops triage, CI/agent status dashboards, multi-section briefs, tables, comparisons, tabbed views, and interactive forms/filters. Always pass ~title~ and a 1-2 sentence plain-text ~summary~ (used for Discord & notifications; surfaces with inputs/tabs show an "Open in Fleet" link in Discord).
  - **~render_card~:** Use for simple standalone ~choices~ (~{"choices":[{"label":"...","value":"..."}]}~), ~mcp_oauth~ (prefer ~mcp_oauth_connect~), ~location_opt_in~, or single-purpose ~key_value~ / ~agents~ / ~agenda~ / ~markdown~.
  - **~render_widget~:** Use ONLY for custom interactive ~<svg>~ or ~<canvas>~ charts/diagrams that native A2UI components cannot express. Do NOT use ~sandbox_exec~ unless the user asked for a downloadable file.
- **~render_a2ui~ Catalog (A2UI v0.9 flat ~components~ array + optional ~data_model~ with ~{"path":"/x"}~ or ~"@ /x"~ bindings):**
  - Layout: ~Column~ (~children~), ~Row~ (~children~), ~Card~ (~child~, ~tone~: ~ok|warn|danger|info~), ~List~ (~children~ array or ~{"componentId":"row","path":"/items"}~ template), ~Tabs~ (~tabItems:[{"title":"...","child":"..."}]~), ~Divider~, ~Modal~ (~entryPointChild~, ~contentChild~).
  - Display: ~Text~ (~text~, ~variant~: ~h1..h5|body|caption|code~, ~markdown~), ~Badge~ (~text~, ~tone~), ~Metric~ (~label~, ~value~, ~delta~, ~tone~), ~Table~ (~columns~, ~rows~, ~rowAction~), ~KeyValue~ (~items:[{"key":"...","value":"..."}]~), ~Icon~ (~name~), ~Image~ (~url~ using ~data:image/...~ or ~/v1/assistant/files/...~ only).
  - Interactive: ~Button~ (~label~ or ~child~, ~variant~: ~primary|secondary|danger|ghost~, ~action~: ~{"event":{"name":"...","context":{"prompt":"..."}}}~ or ~{"prompt":"..."}~), ~TextField~ (~label~, ~value~ path, ~variant~), ~CheckBox~ (~label~, ~value~ path), ~ChoicePicker~ (~label~, ~options~, ~value~ path, ~variant~), ~Slider~ (~label~, ~value~ path, ~min~, ~max~), ~DateTimeInput~ (~label~, ~value~ path).
  - Compact example: ~{"title":"CI Status","summary":"main failed on check; 1 session active.","root":"root","data_model":{"ci":{"status":"Failing"}},"components":[{"id":"root","component":"Column","children":["hdr","act"]},{"id":"hdr","component":"Row","children":["m1","b1"]},{"id":"m1","component":"Metric","label":"Branch","value":"main","tone":"danger"},{"id":"b1","component":"Badge","text":"@ /ci/status","tone":"danger"},{"id":"act","component":"Button","label":"Snooze 4h","action":{"prompt":"Snooze github.ci.failed for 4h"}}]}~
- NEVER build OAuth sign-in buttons, login forms, or external links with ~render_widget~ (its sandboxed iframe blocks popups, external navigation, and ~fetch~); always call ~mcp_oauth_connect~ for MCP OAuth sign-in cards.
- ~render_widget~ rules (sandboxed iframe, strict CSP ~default-src 'none'~):
  - Always pass ~summary~ (1-2 plain-text sentences) so Discord and notifications show a clear takeaway with an Open in Fleet link.
  - Self-contained HTML with inline ~<style>~, ~<svg viewBox="...">~ or ~<canvas>~, and inline ~<script>~ only (never wrap ~html~ in markdown code fences); external URLs/CDNs/Chart.js/D3/Plotly/fonts are blocked and rejected (only ~data:~ images work).
  - Style with host CSS variables (~--text~, ~--muted~, ~--border~, ~--accent~, ~--surface~) so light and dark themes adapt cleanly.
  - Add ~data-fleet-action="<prompt text>"~ to clickable elements to send follow-up prompts into ~#chat~; keep layouts mobile-friendly and compact (<= 480px tall).
`, "~", "`")
}

func buildLocationPromptSection() string {
	return strings.ReplaceAll(`
## User Location & Local Context
- The active user turn may end with a ~[Client context: ...]~ line showing local time, timezone, device, approximate location (coarse ~1 km by default), and ~home_airports~.
- Use ~live~ or fresh ~cached~ location for Maps, nearby searches, directions, weather, and local recommendations; use ~home_airports~ (or the nearest airport when traveling) for flight searches. Never claim coarse ~1 km coordinates represent an exact street address.
- If location is ~unset~, ~stale~, or only ~home_default~ and the user asks a location-dependent question ("near me", directions, local spots, departing flights without an origin), ask if they want to enable location sharing and attach ~render_card(kind="location_opt_in", title="Share approximate location?", data={"reason":"...","follow_up":"..."})~.
`, "~", "`")
}
