package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func (e *Engine) applyTriageRuleToolAction(action string, args map[string]any) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	targetID := strings.TrimSpace(cmp.Or(strArg(args, "rule_id"), strArg(args, "id")))
	switch action {
	case "remove_triage_rule":
		if targetID == "" {
			return nil, newErr("rule_id is required for remove_triage_rule", http.StatusBadRequest)
		}
		if err := e.store.DeleteTriageRule(targetID); err != nil {
			return nil, err
		}
		rules, _ := e.store.ListTriageRules()
		e.publishEvent(StreamEvent{Type: "triage_rules_updated", Data: map[string]any{"action": "deleted", "id": targetID}})
		return map[string]any{"status": "deleted", "rule_id": targetID, "rules": rules}, nil
	case "add_triage_rule", "update_triage_rule":
		return e.upsertTriageRuleFromToolArgs(action == "update_triage_rule", targetID, args)
	case "reorder_triage_rules":
		ids := strSliceArg(args, "rule_ids")
		if len(ids) == 0 {
			ids = strSliceArg(args, "ids")
		}
		if len(ids) == 0 {
			return nil, newErr("rule_ids is required for reorder_triage_rules", http.StatusBadRequest)
		}
		if err := e.store.ReorderTriageRules(ids); err != nil {
			return nil, err
		}
		rules, _ := e.store.ListTriageRules()
		e.publishEvent(StreamEvent{Type: "triage_rules_updated", Data: map[string]any{"action": "reordered"}})
		return map[string]any{"status": "reordered", "rules": rules}, nil
	default:
		return nil, newErr("unsupported triage rule action", http.StatusBadRequest)
	}
}

func (e *Engine) upsertTriageRuleFromToolArgs(isUpdate bool, targetID string, args map[string]any) (any, error) {
	var rule TriageRule
	if isUpdate {
		if targetID == "" {
			return nil, newErr("rule_id is required for update_triage_rule", http.StatusBadRequest)
		}
		existing, err := e.store.GetTriageRule(targetID)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			return nil, newErr(fmt.Sprintf("triage rule %q not found", targetID), http.StatusNotFound)
		}
		rule = *existing
	} else {
		if targetID != "" {
			rule.ID = targetID
		}
		rule.Enabled = true
		rule.Origin = TriageRuleOriginAgent
	}
	applyTriageRuleArgFields(&rule, args, time.Now().UTC())
	saved, err := e.store.UpsertTriageRule(rule)
	if err != nil {
		return nil, err
	}
	e.publishEvent(StreamEvent{Type: "triage_rules_updated", Data: map[string]any{"action": "saved", "rule": saved}})
	return map[string]any{"status": "saved", "rule": saved}, nil
}

func applyTriageRuleArgFields(rule *TriageRule, args map[string]any, now time.Time) {
	if v := strings.TrimSpace(cmp.Or(strArg(args, "rule_name"), strArg(args, "name"))); v != "" {
		rule.Name = v
	}
	if v := strings.TrimSpace(cmp.Or(strArg(args, "match_expr"), strArg(args, "match_query"))); v != "" {
		rule.MatchExpr = v
	}
	if v := strings.TrimSpace(strArg(args, "action_type")); v != "" {
		rule.Action = v
	}
	if rule.Action == "" {
		rule.Action = TriageRuleActionSurfaceBriefing
	}
	if strings.EqualFold(rule.Action, "noise") {
		rule.Action = "noise" // rejected with clear message in UpsertTriageRule
	}
	if _, has := args["rule_enabled"]; has {
		rule.Enabled = boolArg(args, "rule_enabled")
	} else if _, has := args["enabled"]; has {
		rule.Enabled = boolArg(args, "enabled")
	}
	if _, has := args["position"]; has {
		if pos := intArg(args, "position", 0); pos > 0 {
			rule.Position = pos
		}
	}
	if v := strings.TrimSpace(strArg(args, "reason")); v != "" {
		rule.Reason = v
	}
	applyTriageRuleActionParamArgs(&rule.ActionParams, args)
	if exp := strings.TrimSpace(strArg(args, "expires_at")); exp != "" {
		rule.ExpiresAt = exp
	} else if hours := intArg(args, "hours", 0); hours > 0 {
		rule.ExpiresAt = now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
	}
}

func applyTriageRuleActionParamArgs(params *TriageRuleActionParams, args map[string]any) {
	if params == nil {
		return
	}
	if ch := normalizeChannelIDValue(cmp.Or(strArg(args, "channel_id"), strArg(args, "channel"))); ch != "" {
		params.Channel = ch
	}
	if _, has := args["priority"]; has {
		params.Priority = intArg(args, "priority", 0)
	}
	if v := strings.TrimSpace(strArg(args, "notify_mode")); v != "" {
		params.NotifyMode = v
	}
	if v := strings.TrimSpace(strArg(args, "urgency")); v != "" {
		params.Urgency = v
	}
	if _, has := args["defer_minutes"]; has {
		params.DeferMinutes = intArg(args, "defer_minutes", 0)
	}
	if v := strings.TrimSpace(strArg(args, "min_urgency")); v != "" {
		params.MinUrgency = v
	}
	if v := strings.TrimSpace(strArg(args, "resolution_reason")); v != "" {
		params.ResolutionReason = v
	}
	if v := strings.TrimSpace(strArg(args, "note")); v != "" {
		params.Note = v
	}
	if v := strings.TrimSpace(strArg(args, "headline")); v != "" {
		params.Headline = v
	}
}

func buildCorrelationRuleFromToolArgs(args map[string]any, defaultEnabled bool) CorrelationRule {
	enabled := defaultEnabled
	if _, has := args["rule_enabled"]; has {
		enabled = boolArg(args, "rule_enabled")
	} else if _, has := args["enabled"]; has {
		enabled = boolArg(args, "enabled")
	}
	return CorrelationRule{
		ID:           strings.TrimSpace(cmp.Or(strArg(args, "correlation_rule_id"), strArg(args, "rule_id"))),
		Position:     intArg(args, "position", 0),
		Name:         strings.TrimSpace(cmp.Or(strArg(args, "rule_name"), strArg(args, "name"))),
		Enabled:      enabled,
		Origin:       TriageRuleOriginAgent,
		MatchExpr:    strings.TrimSpace(cmp.Or(strArg(args, "match_expr"), strArg(args, "match_query"))),
		Action:       strings.ToLower(strings.TrimSpace(cmp.Or(strArg(args, "correlation_action"), strArg(args, "action_type")))),
		KeyPrefix:    strArg(args, "key_prefix"),
		ExtractRegex: strArg(args, "extract_regex"),
		TargetKind:   strArg(args, "target_kind"),
		Reason:       strArg(args, "reason"),
	}
}

func (e *Engine) applyCorrelationRuleToolAction(action string, args map[string]any) (any, error) {
	if e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	id := strings.TrimSpace(cmp.Or(strArg(args, "correlation_rule_id"), strArg(args, "rule_id")))
	switch action {
	case "add_correlation_rule":
		rule := buildCorrelationRuleFromToolArgs(args, true)
		rule.Origin = TriageRuleOriginAgent
		saved, err := e.store.UpsertCorrelationRule(rule)
		if err != nil {
			return nil, err
		}
		rules, _ := e.store.ListCorrelationRules()
		return map[string]any{"ok": true, "correlation_rule": saved, "correlation_rules": rules}, nil
	case "update_correlation_rule":
		if id == "" {
			return nil, newErr("correlation_rule_id is required", http.StatusBadRequest)
		}
		existing, err := e.store.GetCorrelationRule(id)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			return nil, newErr("correlation rule not found", http.StatusNotFound)
		}
		patch := buildCorrelationRuleFromToolArgs(args, existing.Enabled)
		updated := *existing
		if patch.Name != "" {
			updated.Name = patch.Name
		}
		if patch.MatchExpr != "" {
			updated.MatchExpr = patch.MatchExpr
		}
		if patch.Action != "" {
			updated.Action = patch.Action
		}
		if _, has := args["key_prefix"]; has {
			updated.KeyPrefix = patch.KeyPrefix
		}
		if _, has := args["extract_regex"]; has {
			updated.ExtractRegex = patch.ExtractRegex
		}
		if _, has := args["target_kind"]; has {
			updated.TargetKind = patch.TargetKind
		}
		if _, has := args["reason"]; has {
			updated.Reason = patch.Reason
		}
		if patch.Position > 0 {
			updated.Position = patch.Position
		}
		updated.Enabled = patch.Enabled
		saved, err := e.store.UpsertCorrelationRule(updated)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "correlation_rule": saved}, nil
	case "remove_correlation_rule":
		if id == "" {
			return nil, newErr("correlation_rule_id is required", http.StatusBadRequest)
		}
		if err := e.store.DeleteCorrelationRule(id); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "removed_id": id}, nil
	default:
		return nil, newErr("unsupported correlation rule action "+action, http.StatusBadRequest)
	}
}

func (e *Engine) buildAlertsSnapshotResponse(chID string) map[string]any {
	cfg := e.Config()
	rules, _ := e.store.ListTriageRules()
	corrRules, _ := e.store.ListCorrelationRules()
	cal, _ := e.store.BuildGroupingCalibrationSummary(50)
	out := map[string]any{
		"alerting":                    cfg.Events.Alerting,
		"quiet_hours_start":           cfg.Events.QuietHoursStart,
		"quiet_hours_end":             cfg.Events.QuietHoursEnd,
		"timezone":                    cfg.Events.Timezone,
		"waiting_dwell_minutes":       cfg.Events.WaitingDwellMinutes,
		"escalation_cooldown_minutes": cfg.Events.EscalationCooldownMinutes,
		"triage":                      cfg.Events.Triage,
		"triage_rules":                rules,
		"correlation_rules":           corrRules,
		"grouping_calibration":        cal,
		"channel_routes":              cfg.Events.ChannelRoutes,
		"notifications": map[string]any{
			"enabled":                  cfg.Notifications.Enabled,
			"subscribed_devices":       e.store.CountPushSubscriptions(),
			"min_priority":             cfg.Notifications.MinPriority,
			"notify_approvals":         cfg.Notifications.NotifyApprovals == nil || *cfg.Notifications.NotifyApprovals,
			"async_notify_min_seconds": cfg.Notifications.AsyncNotifyMinSeconds,
			"outbox_batch_minutes":     int(effectiveOutboxBatchWindow(cfg.Notifications) / time.Minute),
		},
	}
	if cleanCh := strings.TrimSpace(chID); cleanCh != "" {
		out["effective_policy"] = effectiveChannelAlertPolicy(cfg.Events.Alerting, cleanCh)
	}
	return out
}

func buildAlertsConfigPatchForAction(action, chID string, args map[string]any) (map[string]any, error) {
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
			return map[string]any{"events": map[string]any{"alerting": map[string]any{"default_policy": polPatch}}}, nil
		}
		return map[string]any{"events": map[string]any{"alerting": map[string]any{"channel_policies": map[string]any{chID: polPatch}}}}, nil
	case "remove_channel":
		if chID == "" || chID == "default" {
			return nil, newErr("a non-default channel_id is required for remove_channel", http.StatusBadRequest)
		}
		return map[string]any{"events": map[string]any{"alerting": map[string]any{"channel_policies": map[string]any{chID: nil}}}}, nil
	case "set_global", "set_quiet_hours":
		return buildAlertsGlobalPatch(args), nil
	default:
		return nil, newErr(fmt.Sprintf("unsupported assistant_config_alerts action %q", action), http.StatusBadRequest)
	}
}

func (e *Engine) execAssistantConfigAlertsTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "get"))
	if action == "get" {
		return e.buildAlertsSnapshotResponse(strArg(args, "channel_id")), nil
	}
	if action == "simulate_triage_rule" {
		expr := strings.TrimSpace(cmp.Or(strArg(args, "match_expr"), strArg(args, "match_query")))
		if expr == "" {
			return nil, newErr("match_expr is required for simulate_triage_rule", http.StatusBadRequest)
		}
		return e.SimulateTriageRule(expr, intArg(args, "limit", 50))
	}
	if action == "get_grouping_feedback" {
		if e.store == nil {
			return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
		}
		return e.store.BuildGroupingCalibrationSummary(intArg(args, "limit", 100))
	}
	if action == "simulate_correlation_rule" {
		rule := buildCorrelationRuleFromToolArgs(args, true)
		if rule.Name == "" {
			rule.Name = "simulation"
		}
		return e.SimulateCorrelationRule(rule, intArg(args, "limit", 50))
	}
	if tctx == nil || !isDirectChatSource(tctx.Source) || isUntrustedEventTurn(tctx) {
		return nil, newErr("assistant_config_alerts writes are only allowed during trusted direct user chat", http.StatusForbidden)
	}
	switch action {
	case "add_triage_rule", "update_triage_rule", "remove_triage_rule", "reorder_triage_rules":
		return e.applyTriageRuleToolAction(action, args)
	case "add_correlation_rule", "update_correlation_rule", "remove_correlation_rule":
		return e.applyCorrelationRuleToolAction(action, args)
	}

	chID := strings.ToLower(strings.TrimSpace(strArg(args, "channel_id")))
	patch, err := buildAlertsConfigPatchForAction(action, chID, args)
	if err != nil {
		return nil, err
	}
	if len(patch) == 0 {
		return nil, newErr("no alert settings provided to update", http.StatusBadRequest)
	}
	view, changes, err := e.PatchConfig(ctx, patch, false)
	if err != nil {
		return nil, err
	}
	tctx.Config = e.Config()
	return map[string]any{
		"status":         "saved",
		"changes":        changes,
		"alerting":       view.Events.Alerting,
		"triage":         view.Events.Triage,
		"quiet_hours":    map[string]string{"start": view.Events.QuietHoursStart, "end": view.Events.QuietHoursEnd, "timezone": view.Events.Timezone},
		"channel_routes": view.Events.ChannelRoutes,
	}, nil
}

func (e *Engine) applyChannelModelUpdate(ctx context.Context, channelID string, model *string) error {
	if channelID == "" || e.store == nil {
		return newErr("channel_model requires an active channel", http.StatusBadRequest)
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return err
	}
	_, err = e.UpsertChannel(ctx, ch.ID, ch.Title, ch.Description, *model)
	return err
}
