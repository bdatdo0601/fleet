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

// NotificationKind identifies the source surface evaluated by the unified notification flowchart.
type NotificationKind string

const (
	NotifyKindTurn     NotificationKind = "turn"
	NotifyKindOutbox   NotificationKind = "outbox"
	NotifyKindApproval NotificationKind = "approval"
)

// NotificationAction describes the resolved delivery action from the unified notification flowchart.
type NotificationAction string

const (
	NotifyActionDrop   NotificationAction = "drop"
	NotifyActionSilent NotificationAction = "silent"
	NotifyActionDefer  NotificationAction = "defer"
	NotifyActionNotify NotificationAction = "notify"
	NotifyActionUrgent NotificationAction = "urgent"
)

// NotificationEvalInput holds all signals consumed by evaluateNotificationFlowchart.
type NotificationEvalInput struct {
	Kind             NotificationKind
	ChannelID        string
	TriggerSource    string
	Priority         string
	Actionable       bool
	TimeSensitive    bool
	Urgent           bool
	FYI              bool
	ExplicitOptIn    bool
	BypassQuietHours bool
	TurnStaticAllow  bool
	TurnAlert        *TurnAlertOverride
	HasDiscordCh     bool
	MirrorAllowed    bool
	ReadInUI         bool
	WebViewingTarget bool
	WebActiveOther   bool
	QuietHours       bool
	ChannelPolicy    ChannelAlertPolicy
	Now              time.Time
	ExpiresAt        time.Time
	BaseReason       string
}

// NotificationDecision is the single authoritative output for Discord, outbox, and webhook delivery.
type NotificationDecision struct {
	Action            NotificationAction
	PostToDiscord     bool
	Silent            bool
	Urgent            bool
	MentionUser       bool
	DeferToOutbox     bool
	SuppressedByWebUI bool
	Expired           bool
	Reason            string
}

type discordDeliveryDecision struct {
	Mirror               bool
	SilentMirror         bool
	Notify               bool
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
	case "agent_watch", "agent_handoff", "conversation_delegation", "event", "event_batch", "event_digest", "heartbeat", "timer":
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
		Instructions: "Choose how loudly to alert the user on Discord in this channel for this Fleet assistant turn. " +
			"Respect channel_notes if provided. Pick one: " +
			"silent (deliver quietly to channel with flags: 4096 and no push notification), " +
			"channel (audible notification in this channel), " +
			"or urgent (urgent human blocker/outage needing immediate attention + @mention).",
		Criteria: map[string]string{
			"silent":  "FYI, routine progress, background waiting, or user is already viewing Fleet UI and needs no push ping",
			"channel": "Actionable user request, stuck agent needing approval/answer, or important completion",
			"urgent":  "Critical failure, security/infra outage, or immediate blocker requiring urgent attention",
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
	case "silent", "channel", "channel_only", "ping", "urgent":
		return choice, "system1:" + choice
	default:
		return "", ""
	}
}

func resolveAwakeUrgency(in NotificationEvalInput) bool {
	if in.TurnAlert == nil {
		return in.Urgent
	}
	switch strings.ToLower(strings.TrimSpace(in.TurnAlert.Level)) {
	case "urgent":
		return true
	case "silent":
		return false
	default:
		return in.Urgent
	}
}

func evaluateTurnAlertOverride(ta *TurnAlertOverride, urgent bool) (loud, nextUrgent bool, reason string, handled bool) {
	if ta == nil {
		return false, urgent, "", false
	}
	lvl := strings.ToLower(strings.TrimSpace(ta.Level))
	r := cmp.Or(strings.TrimSpace(ta.Reason), "turn_alert:"+lvl)
	switch lvl {
	case "silent":
		return false, false, r, true
	case "channel", "channel_only", "ping":
		return true, urgent, r, true
	case "urgent":
		return true, true, r, true
	default:
		return false, urgent, "", false
	}
}

func outboxLoudByDefault(in NotificationEvalInput, urgent bool) bool {
	return in.Kind == NotifyKindOutbox && !in.FYI && (urgent || in.Actionable || in.TimeSensitive)
}

func evaluateDiscordPingPolicy(in NotificationEvalInput, urgent bool, baseReason string) (loud bool, reason string) {
	switch in.ChannelPolicy.DiscordPing {
	case "never":
		return false, "policy:never"
	case "opt_in":
		loud = in.ExplicitOptIn || in.Kind == NotifyKindApproval || outboxLoudByDefault(in, urgent)
		if loud && in.BaseReason != "" {
			return true, in.BaseReason
		}
		return loud, "policy:opt_in"
	case "urgent_only":
		return urgent, "policy:urgent_only"
	case "action_only":
		return urgent || in.Actionable || in.ExplicitOptIn || in.Kind == NotifyKindApproval, "policy:action_only"
	case "always":
		return !in.FYI, "policy:always"
	default:
		loud = urgent || in.ExplicitOptIn || in.TurnStaticAllow || in.Kind == NotifyKindApproval || outboxLoudByDefault(in, urgent)
		return loud, baseReason
	}
}

func evaluateAwakePolicy(in NotificationEvalInput) (loud, urgent bool, reason string) {
	urgent = resolveAwakeUrgency(in)
	baseReason := cmp.Or(strings.TrimSpace(in.BaseReason), "default")
	switch in.ChannelPolicy.ChannelNotify {
	case "silent":
		return false, urgent, "channel_notify:silent"
	case "loud":
		return true, urgent, "channel_notify:loud"
	}
	if l, u, r, ok := evaluateTurnAlertOverride(in.TurnAlert, urgent); ok {
		return l, u, r
	}
	if in.TriggerSource == "discord" {
		return true, urgent, "discord_reply"
	}
	loud, reason = evaluateDiscordPingPolicy(in, urgent, baseReason)
	return loud, urgent, reason
}

func evaluateQuietHoursDecision(in NotificationEvalInput, postAllowed, loudAwake, urgent bool) NotificationDecision {
	if in.Kind == NotifyKindApproval {
		return NotificationDecision{
			Action:        NotifyActionSilent,
			PostToDiscord: postAllowed,
			Silent:        true,
			Urgent:        true,
			Reason:        "quiet_hours_silent",
		}
	}
	if !loudAwake {
		return NotificationDecision{
			Action:        NotifyActionSilent,
			PostToDiscord: postAllowed,
			Silent:        true,
			Urgent:        urgent,
			Reason:        "quiet_hours_silent",
		}
	}
	post := postAllowed && in.Kind != NotifyKindOutbox
	return NotificationDecision{
		Action:        NotifyActionDefer,
		PostToDiscord: post,
		Silent:        true,
		Urgent:        urgent,
		DeferToOutbox: true,
		Reason:        "quiet_hours_deferred",
	}
}

func evaluateWebActivitySuppression(in NotificationEvalInput, postAllowed, urgent bool) (NotificationDecision, bool) {
	bypassWebGate := in.TriggerSource == "discord" ||
		in.ExplicitOptIn ||
		in.ChannelPolicy.DiscordPing == "always" ||
		in.ChannelPolicy.ChannelNotify == "loud"
	if bypassWebGate || (urgent && in.TimeSensitive) {
		return NotificationDecision{}, false
	}
	var reason string
	if in.WebViewingTarget {
		reason = "web_viewing_target"
	} else if in.WebActiveOther {
		reason = "web_active_ui"
	}
	if reason == "" {
		return NotificationDecision{}, false
	}
	return NotificationDecision{
		Action:            NotifyActionSilent,
		PostToDiscord:     postAllowed,
		Silent:            true,
		Urgent:            urgent,
		SuppressedByWebUI: true,
		Reason:            reason,
	}, true
}

func evaluateNotificationFlowchart(in NotificationEvalInput, authorizedUserID string) NotificationDecision {
	now := cmp.Or(in.Now, time.Now())
	if !in.ExpiresAt.IsZero() && !now.Before(in.ExpiresAt) {
		return NotificationDecision{Action: NotifyActionDrop, Expired: true, Reason: "expired"}
	}
	if in.ChannelPolicy.ChannelNotify == "off" || (in.Kind == NotifyKindTurn && !in.MirrorAllowed) {
		return NotificationDecision{Action: NotifyActionDrop, Reason: "channel_off"}
	}
	if in.ReadInUI {
		if in.Kind == NotifyKindTurn {
			return NotificationDecision{
				Action:        NotifyActionSilent,
				PostToDiscord: in.MirrorAllowed && in.HasDiscordCh,
				Silent:        true,
				Reason:        "read_in_ui",
			}
		}
		return NotificationDecision{Action: NotifyActionDrop, Reason: "read_in_ui"}
	}

	loudAwake, urgent, policyReason := evaluateAwakePolicy(in)
	postAllowed := in.HasDiscordCh && (in.Kind != NotifyKindTurn || in.MirrorAllowed)
	allowQuietBypass := (urgent && boolPtrVal(in.ChannelPolicy.AllowQuietHoursBypass, false)) || in.BypassQuietHours
	if in.QuietHours && !allowQuietBypass && in.TriggerSource != "discord" {
		return evaluateQuietHoursDecision(in, postAllowed, loudAwake, urgent)
	}
	if webDec, suppressed := evaluateWebActivitySuppression(in, postAllowed, urgent); suppressed {
		return webDec
	}
	if !loudAwake {
		return NotificationDecision{
			Action:        NotifyActionSilent,
			PostToDiscord: postAllowed,
			Silent:        true,
			Urgent:        urgent,
			Reason:        policyReason,
		}
	}
	if urgent {
		mention := boolPtrVal(in.ChannelPolicy.MentionOnUrgent, true) && strings.TrimSpace(authorizedUserID) != ""
		return NotificationDecision{
			Action:        NotifyActionUrgent,
			PostToDiscord: postAllowed,
			Urgent:        true,
			MentionUser:   mention,
			Reason:        policyReason,
		}
	}
	return NotificationDecision{
		Action:        NotifyActionNotify,
		PostToDiscord: postAllowed,
		Reason:        policyReason,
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

func hasUrgentMatchedJob(jobs []MatchedNotifyJob) bool {
	for _, mj := range jobs {
		if strings.EqualFold(strings.TrimSpace(mj.Priority), "urgent") {
			return true
		}
	}
	return false
}

func mapSystem1ChoiceToTurnAlert(choice, gateReason string) *TurnAlertOverride {
	switch strings.ToLower(strings.TrimSpace(choice)) {
	case "silent":
		return &TurnAlertOverride{Level: "silent", Reason: gateReason}
	case "channel", "channel_only", "ping":
		return &TurnAlertOverride{Level: "channel", Reason: gateReason}
	case "urgent":
		return &TurnAlertOverride{Level: "urgent", Reason: gateReason}
	default:
		return nil
	}
}

func isActionableTurnInput(opts turnOptions, content string, widgets []WidgetPayload, explicitOptIn bool) bool {
	if explicitOptIn ||
		opts.ProactiveDecision == "suggest" ||
		opts.ProactiveDecision == "escalate" ||
		hasActionableChoiceWidgets(widgets) {
		return true
	}
	switch opts.TriggerSource {
	case "agent_watch", "agent_handoff", "conversation_delegation", "timer":
		return true
	case "event":
		return opts.EventType == "agent.transition"
	case "heartbeat", "event_digest":
		return isBriefingTurnActionable(content, widgets)
	default:
		return false
	}
}

func shouldRunSmartPingGate(cfg Config, pol ChannelAlertPolicy, opts turnOptions, hasMatchedJobs, staticAllow bool) bool {
	return opts.TurnAlert == nil &&
		smartPingGateEnabled(cfg.Events.Alerting) &&
		pol.DiscordPing == "smart" &&
		isProactiveSmartGateSource(opts.TriggerSource) &&
		!opts.NotifyOnDone &&
		!hasMatchedJobs &&
		!opts.CriticalSystemAlert &&
		opts.ProactiveDecision != "escalate" &&
		staticAllow
}

func (e *Engine) resolveTurnPresenceState(now time.Time, channelID, topicID string, webViewing bool) (viewingTarget, activeOther bool) {
	if e != nil && e.hasSubscribers() {
		viewingTarget, activeOther = e.webPresenceState(now, "message", channelID, topicID)
	}
	if webViewing && !viewingTarget && !activeOther {
		viewingTarget = true
	}
	return viewingTarget, activeOther
}

func applySilentWebMirrorOverride(cfg Config, pol ChannelAlertPolicy, opts turnOptions, turnAlert *TurnAlertOverride, explicitOptIn bool) (*TurnAlertOverride, bool) {
	isWebTurn := opts.TriggerSource == "web" || opts.TriggerSource == "chat" || opts.TriggerSource == ""
	if isWebTurn && cfg.Discord.SilentWebMirrors != nil && !*cfg.Discord.SilentWebMirrors &&
		turnAlert == nil && pol.ChannelNotify == "smart" && pol.DiscordPing != "never" {
		return &TurnAlertOverride{Level: "channel", Reason: "silent_web_mirrors_off"}, true
	}
	return turnAlert, explicitOptIn
}

func turnBaseAlertReason(opts turnOptions, hasMatchedJobs bool) string {
	if hasMatchedJobs {
		return "notify_job:" + matchedNotifyJobTitles(opts.MatchedNotifyJobs)
	}
	if opts.CriticalSystemAlert {
		return "critical_system_alert"
	}
	return "default"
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
	hasDiscordCh := resolveDiscordTargetChannelID(cfg.Discord, ch.ID, false) != ""
	mirrorAllowed := hasDiscordCh &&
		(opts.TriggerSource == "discord" || cfg.Discord.MirrorWebTurns == nil || *cfg.Discord.MirrorWebTurns)

	hasMatchedJobs := hasPingNotifyJob(opts.MatchedNotifyJobs)
	explicitOptIn := hasMatchedJobs || opts.NotifyOnDone || opts.CriticalSystemAlert ||
		(opts.TurnAlert != nil && opts.TurnAlert.Level != "silent")
	urgent := opts.ProactiveDecision == "escalate" || hasUrgentMatchedJob(opts.MatchedNotifyJobs) || opts.CriticalSystemAlert ||
		(opts.TurnAlert != nil && opts.TurnAlert.Level == "urgent")
	staticAllow := shouldSendDiscordPingForTurnCore(cfg.Discord, cfg.Events, opts, content, widgets, webViewing, now, true)

	turnAlert := opts.TurnAlert
	if shouldRunSmartPingGate(cfg, pol, opts, hasMatchedJobs, staticAllow) {
		if choice, gateReason := e.evaluateSmartPingWithSystem1(ctx, ch, pol, opts, content, widgets, webViewing, quietNow); choice != "" {
			turnAlert = mapSystem1ChoiceToTurnAlert(choice, gateReason)
		}
	}
	viewingTarget, activeOther := e.resolveTurnPresenceState(now, ch.ID, opts.TopicID, webViewing)
	turnAlert, explicitOptIn = applySilentWebMirrorOverride(cfg, pol, opts, turnAlert, explicitOptIn)

	dec := evaluateNotificationFlowchart(NotificationEvalInput{
		Kind:             NotifyKindTurn,
		ChannelID:        ch.ID,
		TriggerSource:    opts.TriggerSource,
		Actionable:       isActionableTurnInput(opts, content, widgets, explicitOptIn),
		TimeSensitive:    urgent || opts.TriggerSource == "agent_watch" || opts.TriggerSource == "timer",
		Urgent:           urgent,
		FYI:              opts.ProactiveDecision == "quiet_prep" || opts.ProactiveDecision == "fyi" || opts.TopicResolvedInTurn,
		ExplicitOptIn:    explicitOptIn,
		BypassQuietHours: opts.NotifyOnDone,
		TurnStaticAllow:  staticAllow,
		TurnAlert:        turnAlert,
		HasDiscordCh:     hasDiscordCh,
		MirrorAllowed:    mirrorAllowed,
		WebViewingTarget: viewingTarget,
		WebActiveOther:   activeOther,
		QuietHours:       quietNow,
		ChannelPolicy:    pol,
		Now:              now,
		BaseReason:       turnBaseAlertReason(opts, hasMatchedJobs),
	}, cfg.Discord.AuthorizedUserID)

	return discordDeliveryDecision{
		Mirror:               dec.PostToDiscord,
		SilentMirror:         dec.Silent,
		Notify:               dec.PostToDiscord && !dec.Silent,
		Urgent:               dec.Urgent,
		MentionUser:          dec.MentionUser,
		DeferredByQuietHours: dec.DeferToOutbox,
		Reason:               dec.Reason,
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
		level = "channel"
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
	if rawIngressRules, has := args["ingress_rules"]; has {
		ev["ingress_rules"] = rawIngressRules
	}
	if rawTriage, ok := args["triage"].(map[string]any); ok {
		ev["triage"] = rawTriage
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
			"triage":                      cfg.Events.Triage,
			"ingress_rules":               cfg.Events.IngressRules,
			"routes":                      cfg.Events.Routes,
			"channel_routes":              cfg.Events.ChannelRoutes,
			"discord_alerting": map[string]any{
				"enabled":                cfg.Discord.Enabled,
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
