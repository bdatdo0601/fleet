package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// TurnAlertOverride lets the assistant explicitly tune Discord/channel alert delivery for the current turn.
type TurnAlertOverride struct {
	Level  string `json:"level"` // silent | channel | ping | urgent
	Reason string `json:"reason,omitempty"`
}

type discordDeliveryDecision struct {
	Mirror               bool
	SilentMirror         bool
	SendPing             bool
	Urgent               bool
	MentionUser          bool
	DeferredByQuietHours bool
	Reason               string
}

func boolPtrVal(p *bool, fallback bool) bool {
	if p == nil {
		return fallback
	}
	return *p
}

func smartPingGateEnabled(cfg AlertingConfig) bool {
	return boolPtrVal(cfg.SmartPingGate, true)
}

func effectiveChannelAlertPolicy(cfg AlertingConfig, channelID string) ChannelAlertPolicy {
	def := DefaultAlertingConfig().DefaultPolicy
	out := ChannelAlertPolicy{
		DiscordPing:           cmp.Or(strings.ToLower(strings.TrimSpace(cfg.DefaultPolicy.DiscordPing)), def.DiscordPing),
		ChannelNotify:         cmp.Or(strings.ToLower(strings.TrimSpace(cfg.DefaultPolicy.ChannelNotify)), def.ChannelNotify),
		AllowQuietHoursBypass: cloneBoolPtr(cfg.DefaultPolicy.AllowQuietHoursBypass, def.AllowQuietHoursBypass),
		MentionOnUrgent:       cloneBoolPtr(cfg.DefaultPolicy.MentionOnUrgent, def.MentionOnUrgent),
		Notes:                 strings.TrimSpace(cfg.DefaultPolicy.Notes),
	}
	chKey := strings.ToLower(strings.TrimSpace(channelID))
	if chKey == "" || len(cfg.ChannelPolicies) == 0 {
		return out
	}
	ov, ok := cfg.ChannelPolicies[chKey]
	if !ok {
		return out
	}
	if ov.DiscordPing != "" {
		out.DiscordPing = ov.DiscordPing
	}
	if ov.ChannelNotify != "" {
		out.ChannelNotify = ov.ChannelNotify
	}
	if ov.AllowQuietHoursBypass != nil {
		out.AllowQuietHoursBypass = cloneBoolPtr(ov.AllowQuietHoursBypass, nil)
	}
	if ov.MentionOnUrgent != nil {
		out.MentionOnUrgent = cloneBoolPtr(ov.MentionOnUrgent, nil)
	}
	if ov.Notes != "" {
		out.Notes = ov.Notes
	}
	return out
}

func isProactiveSmartGateSource(source string) bool {
	switch source {
	case "agent_watch", "agent_handoff", "slack_delegation", "event", "event_batch", "event_digest", "heartbeat", "timer":
		return true
	default:
		return false
	}
}

func (e *Engine) evaluateSmartPingWithSystem1(
	ctx context.Context,
	ch Channel,
	pol ChannelAlertPolicy,
	opts turnOptions,
	content string,
	widgets []WidgetPayload,
	webViewing bool,
	quietNow bool,
) (string, string) {
	if e == nil || e.llm == nil {
		return "", ""
	}
	rtCfg, err := e.resolveRuntimeConfig(ctx)
	if err != nil || (strings.TrimSpace(rtCfg.APIKey) == "" && !rtCfg.LocalLLM.Enabled) {
		return "", ""
	}
	state := map[string]any{
		"channel_id":     ch.ID,
		"channel_notes":  pol.Notes,
		"trigger_source": opts.TriggerSource,
		"event_type":     opts.EventType,
		"decision":       opts.ProactiveDecision,
		"headline":       extractNotificationHeadline(content),
		"preview":        truncateText(strings.TrimSpace(content), 240),
		"has_choices":    hasActionableChoiceWidgets(widgets),
		"in_quiet_hours": quietNow,
		"web_viewing":    webViewing,
	}
	questions := []DecisionQuestion{{
		ID:   "alert_level",
		Type: "choice",
		Instructions: "Choose how loudly to alert the user on Discord for this Fleet assistant turn. " +
			"Respect channel_notes if provided. Pick one: " +
			"silent (deliver quietly to channel mirror with no push notification), " +
			"channel_only (audible message in the channel mirror only, no #pings cross-post), " +
			"ping (post a concise alert to #pings), " +
			"or urgent (urgent human blocker/outage needing immediate attention).",
		Criteria: map[string]string{
			"silent":       "FYI, routine progress, background waiting, or user is already viewing Web Console and needs no push ping",
			"channel_only": "Moderate update relevant to this channel without interrupting #pings",
			"ping":         "Actionable user request, stuck agent needing approval/answer, or important completion",
			"urgent":       "Critical failure, security/infra outage, or immediate blocker requiring urgent attention",
		},
	}}
	dCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	dCtx = telemetry.WithInferenceMeta(dCtx, telemetry.InferenceMeta{
		Lane:      "background",
		Module:    "events",
		Stream:    "events.alert_policy",
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
	})
	ans, dErr := e.llm.DecideState(dCtx, rtCfg, state, questions)
	if dErr != nil {
		return "", ""
	}
	choice := strings.ToLower(strings.TrimSpace(ans["alert_level"].Value))
	switch choice {
	case "silent", "channel_only", "ping", "urgent":
		return choice, "system1:" + choice
	default:
		return "", ""
	}
}

type resolvedPingState struct {
	staticPing bool
	baseSilent bool
	actionable bool
	urgent     bool
	reason     string
}

func (e *Engine) applyAlertLevelChoice(hasPingCh bool, st *resolvedPingState, level, reason string) {
	st.reason = reason
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "silent":
		st.staticPing = false
		st.baseSilent = true
		st.urgent = false
	case "channel", "channel_only":
		st.staticPing = false
		st.baseSilent = false
		st.actionable = true
	case "ping":
		st.staticPing = hasPingCh
		st.actionable = true
	case "urgent":
		st.staticPing = hasPingCh
		st.actionable = true
		st.urgent = true
	}
}

func matchedNotifyJobTitles(jobs []MatchedNotifyJob) string {
	if len(jobs) == 0 {
		return ""
	}
	titles := make([]string, 0, len(jobs))
	for _, j := range jobs {
		if t := strings.TrimSpace(j.Title); t != "" {
			titles = append(titles, t)
		} else if j.ID != "" {
			titles = append(titles, j.ID)
		}
	}
	return strings.Join(titles, ", ")
}

func hasPingNotifyJob(jobs []MatchedNotifyJob) bool {
	for _, j := range jobs {
		act := strings.ToLower(strings.TrimSpace(j.RoutingAction))
		if act == "" || act == NotifyJobActionNotify {
			return true
		}
	}
	return false
}

func shouldPingOptIn(opts turnOptions) bool {
	if hasPingNotifyJob(opts.MatchedNotifyJobs) || opts.NotifyOnDone || opts.CriticalSystemAlert {
		return true
	}
	return opts.TurnAlert != nil && (opts.TurnAlert.Level == "ping" || opts.TurnAlert.Level == "urgent")
}

func resolveDiscordPingByPolicy(cfg Config, pol ChannelAlertPolicy, opts turnOptions, st resolvedPingState, quietNow bool) bool {
	hasPingCh := strings.TrimSpace(cfg.Discord.PingChannelID) != ""
	var sendPing bool
	switch pol.DiscordPing {
	case "never":
		sendPing = false
	case "opt_in":
		sendPing = hasPingCh && shouldPingOptIn(opts)
	case "urgent_only":
		sendPing = hasPingCh && st.urgent
	case "action_only":
		sendPing = hasPingCh && (st.actionable || st.urgent)
	case "always":
		sendPing = hasPingCh && opts.TriggerSource != "discord" &&
			opts.ProactiveDecision != "quiet_prep" && opts.ProactiveDecision != "fyi" && !opts.TopicResolvedInTurn
	default:
		sendPing = st.staticPing
	}
	bypassQuiet := (st.urgent && boolPtrVal(pol.AllowQuietHoursBypass, false)) || opts.NotifyOnDone
	if quietNow && !bypassQuiet {
		return false
	}
	return sendPing
}

func resolveMirrorVisibility(cfg Config, pol ChannelAlertPolicy, opts turnOptions, mirrorAllowed, sendPing, quietNow, bypassQuiet bool, st resolvedPingState) (mirror, silent bool) {
	silent = st.baseSilent
	switch pol.ChannelNotify {
	case "off":
		return false, true
	case "silent":
		return mirrorAllowed, true
	case "loud":
		return mirrorAllowed, quietNow && !bypassQuiet
	default:
		if quietNow && !bypassQuiet {
			return mirrorAllowed, true
		}
		if sendPing {
			// Avoid double-pinging both the channel mirror and #pings.
			return mirrorAllowed, true
		}
		if opts.TurnAlert != nil && (opts.TurnAlert.Level == "channel" || opts.TurnAlert.Level == "urgent") {
			return mirrorAllowed, false
		}
		if pol.DiscordPing == "opt_in" {
			optedIn := hasPingNotifyJob(opts.MatchedNotifyJobs) || opts.NotifyOnDone || opts.CriticalSystemAlert
			if optedIn && strings.TrimSpace(cfg.Discord.PingChannelID) == "" {
				return mirrorAllowed, false
			}
			return mirrorAllowed, silent
		}
		if st.actionable && strings.TrimSpace(cfg.Discord.PingChannelID) == "" {
			return mirrorAllowed, false
		}
		return mirrorAllowed, silent
	}
}

func hasUrgentMatchedJob(jobs []MatchedNotifyJob) bool {
	for _, mj := range jobs {
		if strings.EqualFold(strings.TrimSpace(mj.Priority), "urgent") {
			return true
		}
	}
	return false
}

func initialResolvedPingState(cfg Config, opts turnOptions, content string, widgets []WidgetPayload, webViewing bool, now time.Time) resolvedPingState {
	hasPingCh := strings.TrimSpace(cfg.Discord.PingChannelID) != ""
	hasMatchedJobs := hasPingNotifyJob(opts.MatchedNotifyJobs)
	st := resolvedPingState{
		staticPing: shouldSendDiscordPingForTurn(cfg.Discord, cfg.Events, opts, content, widgets, webViewing, now),
		baseSilent: shouldSilentMirror(cfg.Discord, cfg.Events.Proactive, opts),
		actionable: hasMatchedJobs ||
			opts.NotifyOnDone ||
			opts.CriticalSystemAlert ||
			opts.ProactiveDecision == "suggest" ||
			opts.ProactiveDecision == "escalate" ||
			hasActionableChoiceWidgets(widgets) ||
			((opts.TriggerSource == "heartbeat" || opts.TriggerSource == "event_digest") && isBriefingTurnActionable(content, widgets)),
		urgent: opts.ProactiveDecision == "escalate" || hasUrgentMatchedJob(opts.MatchedNotifyJobs) || opts.CriticalSystemAlert,
		reason: "default",
	}
	if hasMatchedJobs {
		st.staticPing = hasPingCh
		st.reason = "notify_job:" + matchedNotifyJobTitles(opts.MatchedNotifyJobs)
	} else if opts.CriticalSystemAlert {
		st.staticPing = hasPingCh
		st.reason = "critical_system_alert"
	}
	return st
}

func (e *Engine) resolveTurnDiscordDelivery(
	ctx context.Context,
	cfg Config,
	ch Channel,
	opts turnOptions,
	content string,
	widgets []WidgetPayload,
	webViewing bool,
	now time.Time,
) discordDeliveryDecision {
	pol := effectiveChannelAlertPolicy(cfg.Events.Alerting, ch.ID)
	quietNow := inQuietHours(cfg.Events, now)
	mirrorAllowed := cfg.Discord.Channels[ch.ID] != "" &&
		(opts.TriggerSource == "discord" || cfg.Discord.MirrorWebTurns == nil || *cfg.Discord.MirrorWebTurns)
	hasPingCh := strings.TrimSpace(cfg.Discord.PingChannelID) != ""
	st := initialResolvedPingState(cfg, opts, content, widgets, webViewing, now)

	if opts.TurnAlert != nil {
		e.applyAlertLevelChoice(hasPingCh, &st, opts.TurnAlert.Level, cmp.Or(opts.TurnAlert.Reason, "turn_alert:"+opts.TurnAlert.Level))
	} else if smartPingGateEnabled(cfg.Events.Alerting) &&
		pol.DiscordPing == "smart" &&
		isProactiveSmartGateSource(opts.TriggerSource) &&
		!opts.NotifyOnDone &&
		!hasPingNotifyJob(opts.MatchedNotifyJobs) &&
		!opts.CriticalSystemAlert &&
		opts.ProactiveDecision != "escalate" &&
		st.staticPing {
		if choice, gateReason := e.evaluateSmartPingWithSystem1(ctx, ch, pol, opts, content, widgets, webViewing, quietNow); choice != "" {
			e.applyAlertLevelChoice(hasPingCh, &st, choice, gateReason)
		}
	}

	sendPing := resolveDiscordPingByPolicy(cfg, pol, opts, st, quietNow)
	deferredByQuietHours := false
	if quietNow && !sendPing {
		awakeState := st
		awakeState.staticPing = shouldSendDiscordPingForTurnIgnoreQuiet(cfg.Discord, cfg.Events, opts, content, widgets, webViewing, now)
		if opts.TurnAlert != nil {
			e.applyAlertLevelChoice(hasPingCh, &awakeState, opts.TurnAlert.Level, st.reason)
		}
		deferredByQuietHours = resolveDiscordPingByPolicy(cfg, pol, opts, awakeState, false)
	}
	bypassQuiet := (st.urgent && boolPtrVal(pol.AllowQuietHoursBypass, false)) || opts.NotifyOnDone
	mirror, silentMirror := resolveMirrorVisibility(cfg, pol, opts, mirrorAllowed, sendPing, quietNow, bypassQuiet, st)
	mentionUser := st.urgent && boolPtrVal(pol.MentionOnUrgent, true) && strings.TrimSpace(cfg.Discord.AuthorizedUserID) != ""
	return discordDeliveryDecision{
		Mirror:               mirror,
		SilentMirror:         silentMirror,
		SendPing:             sendPing,
		Urgent:               st.urgent,
		MentionUser:          mentionUser,
		DeferredByQuietHours: deferredByQuietHours,
		Reason:               st.reason,
	}
}

func (e *Engine) execSetTurnAlertTool(args map[string]any, tctx *toolExecContext) (any, error) {
	level := strings.ToLower(strings.TrimSpace(strArg(args, "level")))
	switch level {
	case "silent", "channel", "ping", "urgent":
	default:
		return nil, newErr(fmt.Sprintf("invalid alert level %q (expected silent, channel, ping, or urgent)", level), http.StatusBadRequest)
	}
	reason := truncateText(strings.TrimSpace(strArg(args, "reason")), 200)
	if level == "urgent" && isUntrustedEventTurn(tctx) {
		level = "ping"
	}
	if tctx != nil && tctx.TurnAlert != nil {
		*tctx.TurnAlert = &TurnAlertOverride{Level: level, Reason: reason}
	}
	return map[string]any{"ok": true, "level": level, "reason": reason}, nil
}

func buildChannelPolicyPatch(args map[string]any) (map[string]any, error) {
	pol := make(map[string]any)
	if dp := strings.ToLower(strings.TrimSpace(strArg(args, "discord_ping"))); dp != "" {
		pol["discord_ping"] = dp
	}
	if cn := strings.ToLower(strings.TrimSpace(strArg(args, "channel_notify"))); cn != "" {
		pol["channel_notify"] = cn
	}
	if _, has := args["allow_quiet_hours_bypass"]; has {
		pol["allow_quiet_hours_bypass"] = boolArg(args, "allow_quiet_hours_bypass")
	}
	if _, has := args["mention_on_urgent"]; has {
		pol["mention_on_urgent"] = boolArg(args, "mention_on_urgent")
	}
	if notes, has := args["notes"].(string); has {
		pol["notes"] = strings.TrimSpace(notes)
	}
	if len(pol) == 0 {
		return nil, newErr("at least one policy field (discord_ping, channel_notify, allow_quiet_hours_bypass, mention_on_urgent, or notes) is required", http.StatusBadRequest)
	}
	return pol, nil
}

func buildProactiveAlertPatch(args map[string]any) map[string]any {
	pro := map[string]any{}
	if thresh, ok := args["salience_threshold"].(float64); ok && thresh > 0 {
		pro["salience_threshold"] = thresh
	}
	if maxPings := intArg(args, "max_general_pings_per_hour", 0); maxPings > 0 {
		pro["max_general_pings_per_hour"] = maxPings
	}
	if _, has := args["digest_ping"]; has {
		pro["digest_ping"] = boolArg(args, "digest_ping")
	}
	if notes, has := args["triage_notes"].(string); has {
		pro["triage_notes"] = strings.TrimSpace(notes)
	}
	if agentDeb := intArg(args, "agent_debounce_seconds", 0); agentDeb > 0 {
		pro["agent_debounce_seconds"] = agentDeb
	}
	if rawWeights, ok := args["salience_weights"].(map[string]any); ok {
		pro["salience_weights"] = rawWeights
	}
	if rawStates, has := args["agent_notify_states"]; has {
		pro["agent_notify_states"] = rawStates
	}
	if digestCh, has := args["digest_channel"].(string); has {
		pro["digest_channel"] = strings.TrimSpace(digestCh)
	}
	return pro
}

func buildAlertsGlobalPatch(args map[string]any) map[string]any {
	patch := map[string]any{}
	ev := map[string]any{}
	disc := map[string]any{}
	alerting := map[string]any{}

	if _, has := args["smart_ping_gate"]; has {
		alerting["smart_ping_gate"] = boolArg(args, "smart_ping_gate")
	}
	if _, has := args["read_receipt_grace_seconds"]; has {
		alerting["read_receipt_grace_seconds"] = intArg(args, "read_receipt_grace_seconds", DefaultReadReceiptGraceSeconds)
	}
	if len(alerting) > 0 {
		ev["alerting"] = alerting
	}
	if start := strings.TrimSpace(strArg(args, "quiet_hours_start")); start != "" {
		ev["quiet_hours_start"] = start
	}
	if end := strings.TrimSpace(strArg(args, "quiet_hours_end")); end != "" {
		ev["quiet_hours_end"] = end
	}
	if tz := strings.TrimSpace(strArg(args, "timezone")); tz != "" {
		ev["timezone"] = tz
	}
	if dwell := intArg(args, "waiting_dwell_minutes", 0); dwell > 0 {
		ev["waiting_dwell_minutes"] = dwell
	}
	if cd := intArg(args, "escalation_cooldown_minutes", 0); cd > 0 {
		ev["escalation_cooldown_minutes"] = cd
	}
	if rawRoutes, ok := args["routes"].(map[string]any); ok {
		ev["routes"] = rawRoutes
	}
	if rawChannelRoutes, has := args["channel_routes"]; has {
		ev["channel_routes"] = rawChannelRoutes
	}
	if pro := buildProactiveAlertPatch(args); len(pro) > 0 {
		ev["proactive"] = pro
	}
	if len(ev) > 0 {
		patch["events"] = ev
	}
	if minSec := intArg(args, "async_ping_min_seconds", 0); minSec > 0 {
		disc["async_ping_min_seconds"] = minSec
	}
	if _, has := args["silent_web_mirrors"]; has {
		disc["silent_web_mirrors"] = boolArg(args, "silent_web_mirrors")
	}
	if len(disc) > 0 {
		patch["discord"] = disc
	}
	return patch
}

func (e *Engine) execAssistantConfigAlertsTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "get"))
	if action == "get" {
		cfg := e.Config()
		out := map[string]any{
			"alerting":                    cfg.Events.Alerting,
			"quiet_hours_start":           cfg.Events.QuietHoursStart,
			"quiet_hours_end":             cfg.Events.QuietHoursEnd,
			"timezone":                    cfg.Events.Timezone,
			"waiting_dwell_minutes":       cfg.Events.WaitingDwellMinutes,
			"escalation_cooldown_minutes": cfg.Events.EscalationCooldownMinutes,
			"proactive":                   cfg.Events.Proactive,
			"routes":                      cfg.Events.Routes,
			"channel_routes":              cfg.Events.ChannelRoutes,
			"discord_alerting": map[string]any{
				"enabled":                cfg.Discord.Enabled,
				"ping_channel_id":        cfg.Discord.PingChannelID,
				"ping_channel_name":      cfg.Discord.PingChannelName,
				"silent_web_mirrors":     cfg.Discord.SilentWebMirrors,
				"async_ping_min_seconds": cfg.Discord.AsyncPingMinSeconds,
			},
			"mutes":       e.ListEventMutes(time.Now().UTC()),
			"notify_jobs": e.ListActiveNotifyJobs(),
		}
		if chID := strings.TrimSpace(strArg(args, "channel_id")); chID != "" {
			out["effective_policy"] = effectiveChannelAlertPolicy(cfg.Events.Alerting, chID)
		}
		return out, nil
	}
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("assistant_config_alerts writes are only allowed during direct user chat", http.StatusForbidden)
	}

	var patch map[string]any
	chID := strings.ToLower(strings.TrimSpace(strArg(args, "channel_id")))
	switch action {
	case "set_channel":
		if chID == "" {
			return nil, newErr("channel_id is required for set_channel", http.StatusBadRequest)
		}
		polPatch, err := buildChannelPolicyPatch(args)
		if err != nil {
			return nil, err
		}
		if chID == "default" {
			patch = map[string]any{"events": map[string]any{"alerting": map[string]any{"default_policy": polPatch}}}
		} else {
			patch = map[string]any{"events": map[string]any{"alerting": map[string]any{"channel_policies": map[string]any{chID: polPatch}}}}
		}
	case "remove_channel":
		if chID == "" || chID == "default" {
			return nil, newErr("a non-default channel_id is required for remove_channel", http.StatusBadRequest)
		}
		patch = map[string]any{"events": map[string]any{"alerting": map[string]any{"channel_policies": map[string]any{chID: nil}}}}
	case "set_global", "set_quiet_hours":
		patch = buildAlertsGlobalPatch(args)
		if len(patch) == 0 {
			return nil, newErr("at least one alerting or quiet-hours field is required", http.StatusBadRequest)
		}
	default:
		return nil, newErr(fmt.Sprintf("unsupported assistant_config_alerts action %q", action), http.StatusBadRequest)
	}

	view, changes, err := e.PatchConfig(ctx, patch, false)
	if err != nil {
		return nil, err
	}
	tctx.Config = e.Config()
	res := map[string]any{
		"status":   "saved",
		"changes":  changes,
		"alerting": view.Events.Alerting,
	}
	if chID != "" && chID != "default" {
		res["effective_policy"] = effectiveChannelAlertPolicy(view.Events.Alerting, chID)
	}
	return res, nil
}
