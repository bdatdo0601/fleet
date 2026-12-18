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
		rule.Origin = TriageRuleOriginUser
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
		rule.Action = TriageRuleActionNoise
	}
	if _, has := args["rule_enabled"]; has {
		rule.Enabled = boolArg(args, "rule_enabled")
	} else if _, has := args["enabled"]; has {
		rule.Enabled = boolArg(args, "enabled")
	}
	if v := strings.TrimSpace(strArg(args, "reason")); v != "" {
		rule.Reason = v
	}
	if ch := normalizeChannelIDValue(strArg(args, "channel_id")); ch != "" {
		rule.ActionParams.Channel = ch
	}
	if exp := strings.TrimSpace(strArg(args, "expires_at")); exp != "" {
		rule.ExpiresAt = exp
	} else if hours := intArg(args, "hours", 0); hours > 0 {
		rule.ExpiresAt = now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
	}
}

func (e *Engine) buildAlertsSnapshotResponse(chID string) map[string]any {
	cfg := e.Config()
	rules, _ := e.store.ListTriageRules()
	out := map[string]any{
		"alerting":                    cfg.Events.Alerting,
		"quiet_hours_start":           cfg.Events.QuietHoursStart,
		"quiet_hours_end":             cfg.Events.QuietHoursEnd,
		"timezone":                    cfg.Events.Timezone,
		"waiting_dwell_minutes":       cfg.Events.WaitingDwellMinutes,
		"escalation_cooldown_minutes": cfg.Events.EscalationCooldownMinutes,
		"triage":                      cfg.Events.Triage,
		"triage_rules":                rules,
		"channel_routes":              cfg.Events.ChannelRoutes,
		"discord_alerting": map[string]any{
			"enabled":                cfg.Discord.Enabled,
			"silent_web_mirrors":     cfg.Discord.SilentWebMirrors,
			"async_ping_min_seconds": cfg.Discord.AsyncPingMinSeconds,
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
	if tctx == nil || !isDirectChatSource(tctx.Source) || isUntrustedEventTurn(tctx) {
		return nil, newErr("assistant_config_alerts writes are only allowed during trusted direct user chat", http.StatusForbidden)
	}
	switch action {
	case "add_triage_rule", "update_triage_rule", "remove_triage_rule":
		return e.applyTriageRuleToolAction(action, args)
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
