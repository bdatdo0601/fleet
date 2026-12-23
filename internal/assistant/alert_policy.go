package assistant

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"
)

// TurnAlertOverride lets the assistant explicitly tune notification delivery for the current turn.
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
	ReadInUI         bool
	WebViewingTarget bool
	WebActiveOther   bool
	QuietHours       bool
	ChannelPolicy    ChannelAlertPolicy
	Now              time.Time
	ExpiresAt        time.Time
	BaseReason       string
}

// NotificationDecision is the single authoritative output for turn, outbox, and approval notification delivery.
type NotificationDecision struct {
	Action            NotificationAction
	Silent            bool
	Urgent            bool
	DeferToOutbox     bool
	SuppressedByWebUI bool
	Expired           bool
	Reason            string
}

type turnNotifyDecision struct {
	Notify               bool
	Urgent               bool
	DeferredByQuietHours bool
	Reason               string
}

func boolPtrVal(p *bool, fallback bool) bool {
	if p == nil {
		return fallback
	}
	return *p
}

func effectiveChannelAlertPolicy(cfg AlertingConfig, channelID string) ChannelAlertPolicy {
	def := DefaultAlertingConfig().DefaultPolicy
	out := ChannelAlertPolicy{
		NotifyMode:            cmp.Or(strings.ToLower(strings.TrimSpace(cfg.DefaultPolicy.NotifyMode)), def.NotifyMode),
		ChannelNotify:         cmp.Or(strings.ToLower(strings.TrimSpace(cfg.DefaultPolicy.ChannelNotify)), def.ChannelNotify),
		AllowQuietHoursBypass: cloneBoolPtr(cfg.DefaultPolicy.AllowQuietHoursBypass, def.AllowQuietHoursBypass),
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
	if ov.NotifyMode != "" {
		out.NotifyMode = ov.NotifyMode
	}
	if ov.ChannelNotify != "" {
		out.ChannelNotify = ov.ChannelNotify
	}
	if ov.AllowQuietHoursBypass != nil {
		out.AllowQuietHoursBypass = cloneBoolPtr(ov.AllowQuietHoursBypass, nil)
	}
	if ov.Notes != "" {
		out.Notes = ov.Notes
	}
	return out
}

func isProactiveSmartGateSource(source string) bool {
	switch source {
	case "agent_watch", "agent_handoff", "conversation_delegation", "event", "event_batch", "event_digest", "timer":
		return true
	default:
		return false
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

func evaluateNotifyModePolicy(in NotificationEvalInput, urgent bool, baseReason string) (loud bool, reason string) {
	switch in.ChannelPolicy.NotifyMode {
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
	loud, reason = evaluateNotifyModePolicy(in, urgent, baseReason)
	return loud, urgent, reason
}

func evaluateQuietHoursDecision(in NotificationEvalInput, loudAwake, urgent bool) NotificationDecision {
	if in.Kind == NotifyKindApproval {
		return NotificationDecision{
			Action: NotifyActionSilent,
			Silent: true,
			Urgent: true,
			Reason: "quiet_hours_silent",
		}
	}
	if !loudAwake {
		return NotificationDecision{
			Action: NotifyActionSilent,
			Silent: true,
			Urgent: urgent,
			Reason: "quiet_hours_silent",
		}
	}
	return NotificationDecision{
		Action:        NotifyActionDefer,
		Silent:        true,
		Urgent:        urgent,
		DeferToOutbox: true,
		Reason:        "quiet_hours_deferred",
	}
}

func evaluateWebActivitySuppression(in NotificationEvalInput, urgent bool) (NotificationDecision, bool) {
	bypassWebGate := in.ExplicitOptIn ||
		in.ChannelPolicy.NotifyMode == "always" ||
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
		Silent:            true,
		Urgent:            urgent,
		SuppressedByWebUI: true,
		Reason:            reason,
	}, true
}

func evaluateNotificationFlowchart(in NotificationEvalInput) NotificationDecision {
	now := cmp.Or(in.Now, time.Now())
	if !in.ExpiresAt.IsZero() && !now.Before(in.ExpiresAt) {
		return NotificationDecision{Action: NotifyActionDrop, Expired: true, Reason: "expired"}
	}
	if in.ChannelPolicy.ChannelNotify == "off" {
		return NotificationDecision{Action: NotifyActionDrop, Reason: "channel_off"}
	}
	if in.ReadInUI {
		return NotificationDecision{Action: NotifyActionDrop, Reason: "read_in_ui"}
	}

	loudAwake, urgent, policyReason := evaluateAwakePolicy(in)
	allowQuietBypass := (urgent && boolPtrVal(in.ChannelPolicy.AllowQuietHoursBypass, false)) || in.BypassQuietHours
	if in.QuietHours && !allowQuietBypass {
		return evaluateQuietHoursDecision(in, loudAwake, urgent)
	}
	if webDec, suppressed := evaluateWebActivitySuppression(in, urgent); suppressed {
		return webDec
	}
	if !loudAwake {
		return NotificationDecision{
			Action: NotifyActionSilent,
			Silent: true,
			Urgent: urgent,
			Reason: policyReason,
		}
	}
	if urgent {
		return NotificationDecision{
			Action: NotifyActionUrgent,
			Urgent: true,
			Reason: policyReason,
		}
	}
	return NotificationDecision{
		Action: NotifyActionNotify,
		Reason: policyReason,
	}
}

func shouldNotifyByTriggerSourceCore(cfg NotificationsConfig, eventsCfg EventsConfig, opts turnOptions, content string, widgets []WidgetPayload, webViewing bool, now time.Time, ignoreQuiet bool) bool {
	quietNow := !ignoreQuiet && inQuietHours(eventsCfg, now)
	switch opts.TriggerSource {
	case "web", "chat", "":
		if opts.TurnStartedAt.IsZero() || webViewing {
			return false
		}
		minDur := time.Duration(max(cfg.AsyncNotifyMinSeconds, 1)) * time.Second
		return now.Sub(opts.TurnStartedAt) >= minDur
	case "agent_watch", "agent_handoff", "conversation_delegation", "timer":
		return true
	case "event":
		return opts.EventType == "agent.transition" && !quietNow
	case "event_batch":
		if opts.ProactiveDecision == "escalate" {
			return true
		}
		return opts.ProactiveDecision == "suggest" && !quietNow
	case "event_digest":
		return isBriefingTurnActionable(content, widgets) && !quietNow
	default:
		return false
	}
}

func shouldNotifyForTurnCore(cfg NotificationsConfig, eventsCfg EventsConfig, opts turnOptions, content string, widgets []WidgetPayload, webViewing bool, now time.Time, ignoreQuiet bool) bool {
	if opts.TopicResolvedInTurn || opts.TriggerSource == "discord" || opts.ProactiveDecision == "quiet_prep" {
		return false
	}
	if opts.NotifyOnDone || opts.CriticalSystemAlert {
		return true
	}
	return shouldNotifyByTriggerSourceCore(cfg, eventsCfg, opts, content, widgets, webViewing, now, ignoreQuiet)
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
		return opts.EventType == "agent.transition" || opts.EventType == "agent.waiting_dwell"
	case "event_digest":
		return isBriefingTurnActionable(content, widgets)
	default:
		return false
	}
}

func (e *Engine) resolveTurnNotifyGate(
	_ context.Context,
	opts turnOptions,
) (*TurnAlertOverride, string, string) {
	if opts.TurnAlert != nil {
		return opts.TurnAlert, ActorTypeLLM, "set_turn_alert"
	}
	return opts.TurnAlert, ActorTypePolicy, "flowchart"
}

func (e *Engine) resolveTurnNotification(
	ctx context.Context,
	cfg Config,
	ch Channel,
	opts turnOptions,
	content string,
	widgets []WidgetPayload,
	webViewing bool,
	now time.Time,
) turnNotifyDecision {
	pol := effectiveChannelAlertPolicy(cfg.Events.Alerting, ch.ID)
	quietNow := inQuietHours(cfg.Events, now)

	explicitOptIn := opts.NotifyOnDone || opts.CriticalSystemAlert ||
		(opts.TurnAlert != nil && opts.TurnAlert.Level != "silent")
	urgent := opts.ProactiveDecision == "escalate" || opts.CriticalSystemAlert ||
		(opts.TurnAlert != nil && opts.TurnAlert.Level == "urgent")
	staticAllow := shouldNotifyForTurnCore(cfg.Notifications, cfg.Events, opts, content, widgets, webViewing, now, true)
	turnAlert, gateActorType, gateActorID := e.resolveTurnNotifyGate(ctx, opts)
	viewingTarget, activeOther := e.resolveTurnPresenceState(now, ch.ID, opts.TopicID, webViewing)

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
		WebViewingTarget: viewingTarget,
		WebActiveOther:   activeOther,
		QuietHours:       quietNow,
		ChannelPolicy:    pol,
		Now:              now,
		BaseReason:       turnBaseAlertReason(opts),
	})

	if opts.TriggerDigestID != "" || len(opts.TriggerEventIDs) > 0 || (opts.TopicID != "" && isProactiveSmartGateSource(opts.TriggerSource)) {
		var digestIDs []string
		if opts.TriggerDigestID != "" {
			digestIDs = []string{opts.TriggerDigestID}
		}
		e.recordNotifyDecisionTrace(opts.TriggerEventIDs, digestIDs, opts.TopicID, ch.ID, string(dec.Action), gateActorType, gateActorID, dec.Reason)
	}
	if dec.Action == NotifyActionNotify || dec.Action == NotifyActionUrgent {
		e.recordLoudPing(now)
	}

	return turnNotifyDecision{
		Notify:               !dec.Silent && (dec.Action == NotifyActionNotify || dec.Action == NotifyActionUrgent),
		Urgent:               dec.Urgent,
		DeferredByQuietHours: dec.DeferToOutbox,
		Reason:               dec.Reason,
	}
}

func (e *Engine) deferQuietHoursTurnPing(channelID string, assistantMsgID int64, content string, dec turnNotifyDecision) {
	if e == nil || e.store == nil || !dec.DeferredByQuietHours {
		return
	}
	if assistantMsgID > 0 && e.IsMessageRead(channelID, assistantMsgID) {
		return
	}
	priority := "normal"
	if dec.Urgent {
		priority = "urgent"
	}
	title := cmp.Or(extractNotificationHeadline(content), "#"+channelID+" update")
	body := truncateText(strings.TrimSpace(content), 300)
	if item, err := e.store.AddOutboxWithOptions(OutboxInput{
		ChannelID:     channelID,
		Priority:      priority,
		Title:         title,
		Body:          body,
		Actionable:    true,
		TimeSensitive: dec.Urgent,
	}); err == nil {
		e.publishEvent(StreamEvent{Type: "outbox", ChannelID: channelID, Data: item})
		e.logOutboxDeferredOnce(item)
	}
}

func (e *Engine) notifyTurnCompletion(ctx context.Context, cfg Config, ch Channel, opts turnOptions, assistantMsgID int64, content string, widgets []WidgetPayload) {
	if ch.ID == "events" || opts.TriggerSource == "discord" {
		return
	}
	now := time.Now()
	dec := e.resolveTurnNotification(ctx, cfg, ch, opts, content, widgets, e.IsWebUserViewing(now), now)
	e.deferQuietHoursTurnPing(ch.ID, assistantMsgID, content, dec)
	if !dec.Notify || !cfg.Notifications.Enabled {
		return
	}
	if assistantMsgID > 0 && e.waitForMessageReadReceipt(ctx, cfg, ch.ID, opts.TopicID, assistantMsgID) {
		return
	}
	priority := "normal"
	if dec.Urgent {
		priority = "urgent"
	}
	if !priorityMeetsMin(priority, cfg.Notifications.MinPriority) {
		return
	}
	title := cmp.Or(extractNotificationHeadline(content), "#"+ch.ID+" update")
	summary := truncateText(strings.TrimSpace(content), 350)
	_ = e.dispatchNotification(ctx, Notification{
		Category:  "turn",
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
		MessageID: assistantMsgID,
		Priority:  priority,
		Title:     title,
		Summary:   summary,
		DeepLink:  buildFleetRelativeDeepLink(ch.ID, opts.TopicID, assistantMsgID),
	})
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
	mode := strings.ToLower(strings.TrimSpace(cmp.Or(strArg(args, "policy_notify_mode"), strArg(args, "notify_mode"), strArg(args, "discord_ping"))))
	if mode != "" {
		pol["notify_mode"] = mode
	}
	if cn := strings.ToLower(strings.TrimSpace(strArg(args, "channel_notify"))); cn != "" {
		pol["channel_notify"] = cn
	}
	if _, has := args["allow_quiet_hours_bypass"]; has {
		pol["allow_quiet_hours_bypass"] = boolArg(args, "allow_quiet_hours_bypass")
	}
	if notes, has := args["notes"].(string); has {
		pol["notes"] = strings.TrimSpace(notes)
	}
	if len(pol) == 0 {
		return nil, newErr("at least one policy field (policy_notify_mode, notify_mode, channel_notify, allow_quiet_hours_bypass, or notes) is required", http.StatusBadRequest)
	}
	return pol, nil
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

func turnBaseAlertReason(opts turnOptions) string {
	if opts.CriticalSystemAlert {
		return "critical_system_alert"
	}
	return "default"
}

func buildProactiveAlertPatch(args map[string]any) map[string]any {
	pro := map[string]any{}
	if rawStates, has := args["agent_notify_states"]; has {
		pro["agent_notify_states"] = rawStates
	}
	return pro
}

func buildGroupingAlertPatch(args map[string]any) map[string]any {
	out := map[string]any{}
	if raw, ok := args["grouping"].(map[string]any); ok {
		maps.Copy(out, raw)
	}
	if _, has := args["grouping_enabled"]; has {
		out["enabled"] = boolArg(args, "grouping_enabled")
	}
	if _, has := args["jev_grouping_enabled"]; has {
		out["jev_enabled"] = boolArg(args, "jev_grouping_enabled")
	}
	for _, key := range []string{"jev_auto_attach_threshold", "jev_auto_attach_margin", "jev_suggest_threshold"} {
		switch v := args[key].(type) {
		case float64:
			out[key] = v
		case int:
			out[key] = float64(v)
		}
	}
	if mode := strings.TrimSpace(strArg(args, "untrusted_semantic_mode")); mode != "" {
		out["untrusted_semantic_mode"] = mode
	}
	if maxTr := intArg(args, "max_tracks_per_briefing", 0); maxTr > 0 {
		out["max_tracks_per_briefing"] = maxTr
	}
	if inst, has := args["grouping_instructions"].(string); has {
		out["grouping_instructions"] = strings.TrimSpace(inst)
	}
	return out
}

func buildAlertsGlobalPatch(args map[string]any) map[string]any {
	patch := map[string]any{}
	ev := map[string]any{}
	notif := map[string]any{}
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
	if rawChannelRoutes, has := args["channel_routes"]; has {
		ev["channel_routes"] = rawChannelRoutes
	}

	triagePatch := map[string]any{}
	if rawTriage, ok := args["triage"].(map[string]any); ok {
		maps.Copy(triagePatch, rawTriage)
	}
	if mp := intArg(args, "max_pending_packets", 0); mp > 0 {
		triagePatch["max_pending_packets"] = mp
	}
	if inst, has := args["triage_instructions"].(string); has {
		triagePatch["triage_instructions"] = strings.TrimSpace(inst)
	}
	if groupingPatch := buildGroupingAlertPatch(args); len(groupingPatch) > 0 {
		triagePatch["grouping"] = groupingPatch
	}
	if len(triagePatch) > 0 {
		ev["triage"] = triagePatch
	}
	if pro := buildProactiveAlertPatch(args); len(pro) > 0 {
		ev["proactive"] = pro
	}
	if len(ev) > 0 {
		patch["events"] = ev
	}
	if minSec := intArg(args, "async_notify_min_seconds", 0); minSec > 0 {
		notif["async_notify_min_seconds"] = minSec
	}
	if _, has := args["outbox_batch_minutes"]; has {
		notif["outbox_batch_minutes"] = max(0, min(intArg(args, "outbox_batch_minutes", DefaultOutboxBatchMinutes), MaxOutboxBatchMinutes))
	}
	if len(notif) > 0 {
		patch["notifications"] = notif
	}
	return patch
}
