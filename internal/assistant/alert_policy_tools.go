package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func (e *Engine) applyStreamPrefsAlertArgs(args map[string]any) (bool, string, error) {
	if raw, has := args["stream_prefs"].(string); has {
		saved, err := e.SaveStreamPreferences(raw)
		return true, saved, err
	}
	if app := strings.TrimSpace(strArg(args, "stream_prefs_append")); app != "" {
		cur, _ := e.GetStreamPreferences()
		cur = strings.TrimSpace(cur)
		if cur == "" {
			cur = "# Stream Preferences\n"
		}
		line := app
		if !strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "*") {
			line = "- " + line
		}
		saved, err := e.SaveStreamPreferences(cur + "\n" + line + "\n")
		return true, saved, err
	}
	return false, "", nil
}

func buildIncrementalIngressRule(args map[string]any, now time.Time) (EventIngressRule, error) {
	id := strings.TrimSpace(cmp.Or(strArg(args, "rule_id"), strArg(args, "id")))
	if id == "" {
		id = fmt.Sprintf("rule-%d", now.UTC().UnixNano())
	}
	matchQuery := strings.TrimSpace(strArg(args, "match_query"))
	if matchQuery == "" {
		return EventIngressRule{}, newErr("match_query is required for add_ingress_rule", http.StatusBadRequest)
	}
	sink := normalizeIngressSink(cmp.Or(strArg(args, "sink"), IngressSinkDigest))
	en := true
	if _, has := args["rule_enabled"]; has {
		en = boolArg(args, "rule_enabled")
	} else if _, has := args["enabled"]; has {
		en = boolArg(args, "enabled")
	}
	expiresAt := strings.TrimSpace(strArg(args, "expires_at"))
	if hours := intArg(args, "hours", 0); hours > 0 && expiresAt == "" {
		expiresAt = now.UTC().Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
	}
	return EventIngressRule{
		ID:         id,
		Name:       strings.TrimSpace(cmp.Or(strArg(args, "rule_name"), strArg(args, "name"))),
		Enabled:    &en,
		MatchQuery: matchQuery,
		Sink:       sink,
		ChannelID:  normalizeChannelIDValue(strArg(args, "channel_id")),
		Priority:   strings.TrimSpace(strArg(args, "priority")),
		ExpiresAt:  expiresAt,
		Reason:     strings.TrimSpace(strArg(args, "reason")),
	}, nil
}

func patchIngressRuleFields(r *EventIngressRule, args map[string]any, now time.Time) {
	if mq := strings.TrimSpace(strArg(args, "match_query")); mq != "" {
		r.MatchQuery = mq
	}
	if s := strings.TrimSpace(strArg(args, "sink")); s != "" {
		r.Sink = normalizeIngressSink(s)
	}
	if name, has := args["rule_name"].(string); has {
		r.Name = strings.TrimSpace(name)
	} else if name, has := args["name"].(string); has {
		r.Name = strings.TrimSpace(name)
	}
	if _, has := args["channel_id"]; has {
		r.ChannelID = normalizeChannelIDValue(strArg(args, "channel_id"))
	}
	if p := strings.TrimSpace(strArg(args, "priority")); p != "" {
		r.Priority = p
	}
	applyRuleEnabledAndExpiryPatch(r, args, now)
	if reason, has := args["reason"].(string); has {
		r.Reason = strings.TrimSpace(reason)
	}
}

func applyRuleEnabledAndExpiryPatch(r *EventIngressRule, args map[string]any, now time.Time) {
	if _, has := args["rule_enabled"]; has {
		v := boolArg(args, "rule_enabled")
		r.Enabled = &v
	} else if _, has := args["enabled"]; has {
		v := boolArg(args, "enabled")
		r.Enabled = &v
	}
	if _, has := args["expires_at"]; has {
		r.ExpiresAt = strings.TrimSpace(strArg(args, "expires_at"))
	} else if hours := intArg(args, "hours", 0); hours > 0 {
		r.ExpiresAt = now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
	}
}

func removeMatchingIngressRules(cur []EventIngressRule, targetID, mq string) ([]EventIngressRule, error) {
	if targetID == "" && mq == "" {
		return nil, newErr("rule_id (or match_query) is required for remove_ingress_rule", http.StatusBadRequest)
	}
	kept := make([]EventIngressRule, 0, len(cur))
	removed := 0
	for _, r := range cur {
		if (targetID != "" && r.ID == targetID) || (targetID == "" && mq != "" && r.MatchQuery == mq) {
			removed++
			continue
		}
		kept = append(kept, r)
	}
	if removed == 0 {
		return nil, newErr("matching ingress rule not found", http.StatusNotFound)
	}
	return kept, nil
}

func updateMatchingIngressRule(cur []EventIngressRule, targetID string, args map[string]any, now time.Time) error {
	if targetID == "" {
		return newErr("rule_id (or id) is required for update_ingress_rule", http.StatusBadRequest)
	}
	found := false
	for i := range cur {
		if cur[i].ID == targetID {
			found = true
			patchIngressRuleFields(&cur[i], args, now)
		}
	}
	if !found {
		return newErr(fmt.Sprintf("ingress rule %q not found", targetID), http.StatusNotFound)
	}
	return nil
}

func (e *Engine) applyIncrementalIngressRuleAction(ctx context.Context, action string, args map[string]any, tctx *toolExecContext) (any, error) {
	now := time.Now().UTC()
	cur := cloneIngressRules(e.Config().Events.IngressRules)
	targetID := strings.TrimSpace(cmp.Or(strArg(args, "rule_id"), strArg(args, "id")))
	switch action {
	case "add_ingress_rule":
		rule, err := buildIncrementalIngressRule(args, now)
		if err != nil {
			return nil, err
		}
		cur = append(cur, rule)
	case "update_ingress_rule":
		if err := updateMatchingIngressRule(cur, targetID, args, now); err != nil {
			return nil, err
		}
	case "remove_ingress_rule":
		var err error
		cur, err = removeMatchingIngressRules(cur, targetID, strings.TrimSpace(strArg(args, "match_query")))
		if err != nil {
			return nil, err
		}
	}
	view, changes, err := e.PatchConfig(ctx, map[string]any{"events": map[string]any{"ingress_rules": cur}}, false)
	if err != nil {
		return nil, err
	}
	if tctx != nil {
		tctx.Config = e.Config()
	}
	return map[string]any{
		"status":        "saved",
		"changes":       changes,
		"ingress_rules": view.Events.IngressRules,
	}, nil
}

func (e *Engine) buildAlertsSnapshotResponse(chID string) map[string]any {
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
		"channel_routes":              cfg.Events.ChannelRoutes,
		"stream_prefs":                e.loadLearnedStreamPrefs(),
		"discord_alerting": map[string]any{
			"enabled":                cfg.Discord.Enabled,
			"silent_web_mirrors":     cfg.Discord.SilentWebMirrors,
			"async_ping_min_seconds": cfg.Discord.AsyncPingMinSeconds,
		},
		"mutes": e.ListEventMutes(time.Now().UTC()),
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
	case "add_ingress_rule", "update_ingress_rule", "remove_ingress_rule":
		return e.applyIncrementalIngressRuleAction(ctx, action, args, tctx)
	case "set_stream_prefs":
		changed, saved, err := e.applyStreamPrefsAlertArgs(args)
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, newErr("stream_prefs or stream_prefs_append is required", http.StatusBadRequest)
		}
		return map[string]any{"status": "saved", "stream_prefs": saved}, nil
	}

	prefsUpdated, prefsText, pErr := e.applyStreamPrefsAlertArgs(args)
	if pErr != nil {
		return nil, pErr
	}
	chID := strings.ToLower(strings.TrimSpace(strArg(args, "channel_id")))
	patch, err := buildAlertsConfigPatchForAction(action, chID, args)
	if err != nil {
		return nil, err
	}
	if len(patch) == 0 {
		if prefsUpdated {
			return map[string]any{"status": "saved", "stream_prefs": prefsText}, nil
		}
		return nil, newErr("at least one alerting or quiet-hours field is required", http.StatusBadRequest)
	}
	view, changes, err := e.PatchConfig(ctx, patch, false)
	if err != nil {
		return nil, err
	}
	tctx.Config = e.Config()
	res := map[string]any{"status": "saved", "changes": changes, "alerting": view.Events.Alerting}
	if prefsUpdated {
		res["stream_prefs"] = prefsText
	}
	if chID != "" && chID != "default" {
		res["effective_policy"] = effectiveChannelAlertPolicy(view.Events.Alerting, chID)
	}
	return res, nil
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
