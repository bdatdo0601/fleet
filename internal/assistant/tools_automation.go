package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func (e *Engine) resolveTimerScheduleTarget(args map[string]any, tctx *toolExecContext) (channelID, topicID string, err error) {
	scope := strings.ToLower(strings.TrimSpace(strArg(args, "scope")))
	explicitCh := strings.TrimSpace(strArg(args, "channel_id"))
	explicitTopic := strings.TrimSpace(strArg(args, "topic_id"))
	var activeCh, activeTopic string
	if tctx != nil {
		activeCh = strings.TrimSpace(tctx.ChannelID)
		activeTopic = strings.TrimSpace(tctx.TopicID)
	}
	useTopic := false
	switch scope {
	case "channel":
		if explicitTopic != "" {
			return "", "", newErr("topic_id cannot be set when scope=channel", http.StatusBadRequest)
		}
	case "topic":
		useTopic = true
	case "":
		useTopic = explicitTopic != "" || (activeTopic != "" && (explicitCh == "" || explicitCh == activeCh))
	default:
		return "", "", newErr(fmt.Sprintf("unsupported timer scope %q (expected topic or channel)", scope), http.StatusBadRequest)
	}
	if !useTopic {
		if explicitCh != "" {
			return explicitCh, "", nil
		}
		return "general", "", nil
	}
	targetTopic := cmp.Or(explicitTopic, activeTopic)
	if targetTopic == "" {
		return "", "", newErr("topic_id is required when scope=topic outside an active topic", http.StatusBadRequest)
	}
	top, gErr := e.store.GetTopic(targetTopic)
	if gErr != nil {
		return "", "", gErr
	}
	if explicitCh != "" && explicitCh != top.ChannelID {
		return "", "", newErr(fmt.Sprintf("topic %q belongs to #%s", top.ID, top.ChannelID), http.StatusBadRequest)
	}
	return top.ChannelID, top.ID, nil
}

func inferScheduleKindFromArgs(rawKind, cronExpr, fireAt string, delaySec, intervalSec int) string {
	if kind := strings.ToLower(strings.TrimSpace(rawKind)); kind != "" {
		return kind
	}
	switch {
	case cronExpr != "":
		return "cron"
	case (delaySec > 0 || fireAt != "") && intervalSec <= 0:
		return "once"
	default:
		return "interval"
	}
}

func applyScheduleKindDefaults(t *Timer, delaySec int, now time.Time) error {
	if t.FireAt == "" && delaySec > 0 {
		t.FireAt = formatTimerUTC(now.UTC().Add(time.Duration(delaySec) * time.Second))
	}
	switch t.ScheduleKind {
	case "once":
		if t.FireAt == "" {
			return newErr("fire_at or delay_seconds is required for schedule_kind=once", http.StatusBadRequest)
		}
	case "interval":
		if t.IntervalSeconds <= 0 {
			return newErr("interval_seconds must be > 0 for schedule_kind=interval", http.StatusBadRequest)
		}
		if t.IntervalSeconds < 30 {
			t.IntervalSeconds = 30
		}
	case "cron":
		if t.CronExpr == "" {
			return newErr("cron_expr is required for schedule_kind=cron", http.StatusBadRequest)
		}
	default:
		return newErr(fmt.Sprintf("unsupported schedule_kind %q (expected once, interval, or cron)", t.ScheduleKind), http.StatusBadRequest)
	}
	return nil
}

func parseTimerScheduleSpec(args map[string]any, now time.Time) (Timer, error) {
	name := strings.TrimSpace(strArg(args, "name"))
	prompt := strings.TrimSpace(strArg(args, "prompt"))
	if name == "" || prompt == "" {
		return Timer{}, newErr("name and prompt are required", http.StatusBadRequest)
	}
	delaySec := intArg(args, "delay_seconds", 0)
	intervalSec := intArg(args, "interval_seconds", 0)
	maxRuns := intArg(args, "max_runs", 0)
	ttlSec := intArg(args, "ttl_seconds", 0)
	if delaySec < 0 || intervalSec < 0 || maxRuns < 0 || ttlSec < 0 {
		return Timer{}, newErr("delay_seconds, interval_seconds, max_runs, and ttl_seconds must be >= 0", http.StatusBadRequest)
	}
	cronExpr := strings.TrimSpace(strArg(args, "cron_expr"))
	fireAt := strings.TrimSpace(strArg(args, "fire_at"))
	expiresAt := strings.TrimSpace(strArg(args, "expires_at"))
	if expiresAt == "" && ttlSec > 0 {
		expiresAt = formatTimerUTC(now.UTC().Add(time.Duration(ttlSec) * time.Second))
	}
	tmr := Timer{
		Name:            name,
		Prompt:          prompt,
		Model:           strArg(args, "model"),
		ScheduleKind:    inferScheduleKindFromArgs(strArg(args, "schedule_kind"), cronExpr, fireAt, delaySec, intervalSec),
		FireAt:          fireAt,
		IntervalSeconds: intervalSec,
		CronExpr:        cronExpr,
		MaxRuns:         maxRuns,
		ExpiresAt:       expiresAt,
		Enabled:         true,
	}
	if err := applyScheduleKindDefaults(&tmr, delaySec, now); err != nil {
		return Timer{}, err
	}
	return tmr, nil
}

func (e *Engine) execTimerScheduleTool(args map[string]any, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("timer_schedule is forbidden during event-triggered turns", http.StatusForbidden)
	}
	channelID, topicID, err := e.resolveTimerScheduleTarget(args, tctx)
	if err != nil {
		return nil, err
	}
	tmr, err := parseTimerScheduleSpec(args, time.Now())
	if err != nil {
		return nil, err
	}
	tmr.ChannelID = channelID
	tmr.TopicID = topicID
	return e.UpsertTimer(tmr)
}

func (e *Engine) execTimerListTool(args map[string]any, tctx *toolExecContext) ([]Timer, error) {
	topicFilter := strings.TrimSpace(strArg(args, "topic_id"))
	hasTopicFilter := topicFilter != ""
	if strings.EqualFold(topicFilter, "current") {
		if tctx == nil || strings.TrimSpace(tctx.TopicID) == "" {
			return []Timer{}, nil
		}
		topicFilter = strings.TrimSpace(tctx.TopicID)
	}
	includeDisabled := boolArg(args, "include_disabled")
	all, err := e.store.ListTimers()
	if err != nil {
		return nil, err
	}
	out := make([]Timer, 0, len(all))
	for _, t := range all {
		if hasTopicFilter && t.TopicID != topicFilter {
			continue
		}
		if !includeDisabled && !t.Enabled {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func (e *Engine) dispatchAutomationTool(ctx context.Context, name string, args map[string]any, tctx *toolExecContext) (any, error) {
	switch name {
	case "timer_schedule":
		return e.execTimerScheduleTool(args, tctx)
	case "timer_list":
		return e.execTimerListTool(args, tctx)
	case "timer_cancel":
		if err := e.DeleteTimer(strArg(args, "id")); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	case "outbox_notify":
		prio := strings.ToLower(cmp.Or(strings.TrimSpace(strArg(args, "priority")), "normal"))
		if prio != "low" && prio != "urgent" {
			prio = "normal"
		}
		actionable := prio != "low"
		if _, has := args["actionable"]; has {
			actionable = boolArg(args, "actionable")
		}
		timeSensitive := prio == "urgent"
		if _, has := args["time_sensitive"]; has {
			timeSensitive = boolArg(args, "time_sensitive")
		}
		var expiresAt string
		if expMins := intArg(args, "expires_in_minutes", 0); expMins > 0 {
			expiresAt = formatTimerUTC(time.Now().Add(time.Duration(expMins) * time.Minute))
		}
		item, err := e.store.AddOutboxWithOptions(OutboxInput{
			ChannelID:     tctx.ChannelID,
			Priority:      prio,
			Title:         strArg(args, "title"),
			Body:          strArg(args, "body"),
			Actionable:    actionable,
			TimeSensitive: timeSensitive,
			ExpiresAt:     expiresAt,
		})
		if err != nil {
			return nil, err
		}
		e.publishEvent(StreamEvent{Type: "outbox", ChannelID: tctx.ChannelID, Data: item})
		if (tctx.Config.Discord.Enabled || tctx.Config.Notifications.Enabled) && priorityMeetsMin(item.Priority, tctx.Config.Notifications.MinPriority) {
			e.spawnBG(ctx, 10*time.Second, func(nCtx context.Context) {
				e.dispatchOutboxNotification(nCtx, item)
			})
		}
		return item, nil
	default:
		return nil, newErr("unknown automation tool "+name, http.StatusBadRequest)
	}
}
