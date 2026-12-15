package assistant

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAssistantConfigAlertsInstantAndValidated(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", BypassHITL: false}

	// 1. Direct chat set_channel applies immediately without HITL approval.
	res, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":                   "set_channel",
		"channel_id":               "fleet-ops",
		"discord_ping":             "urgent_only",
		"channel_notify":           "silent",
		"allow_quiet_hours_bypass": true,
		"notes":                    "Only wake me if prod or main CI is broken.",
	}, "", chatCtx)
	if err != nil {
		t.Fatalf("expected set_channel to succeed without approval, got %v", err)
	}
	resMap := res.(map[string]any)
	if resMap["status"] != "saved" {
		t.Fatalf("unexpected set_channel result: %+v", resMap)
	}
	eff := effectiveChannelAlertPolicy(eng.Config().Events.Alerting, "fleet-ops")
	if eff.DiscordPing != "urgent_only" || eff.ChannelNotify != "silent" || !boolPtrVal(eff.AllowQuietHoursBypass, false) || !strings.Contains(eff.Notes, "prod") {
		t.Fatalf("unexpected effective policy: %+v", eff)
	}

	// 2. get returns effective_policy and quiet hours.
	gotRaw, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":     "get",
		"channel_id": "fleet-ops",
	}, "", chatCtx)
	if err != nil {
		t.Fatalf("get alerts config failed: %v", err)
	}
	if gotMap := gotRaw.(map[string]any); gotMap["quiet_hours_start"] == "" {
		t.Fatalf("expected quiet_hours_start in get output, got %+v", gotMap)
	}

	// 3. set_quiet_hours and set_global persist cleanly.
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":                "set_quiet_hours",
		"quiet_hours_start":     "22:30",
		"quiet_hours_end":       "06:30",
		"timezone":              "UTC",
		"waiting_dwell_minutes": 3,
		"smart_ping_gate":       false,
	}, "", chatCtx); err != nil {
		t.Fatalf("set_quiet_hours failed: %v", err)
	}
	cfg := eng.Config()
	if cfg.Events.QuietHoursStart != "22:30" || cfg.Events.WaitingDwellMinutes != 3 || smartPingGateEnabled(cfg.Events.Alerting) {
		t.Fatalf("unexpected global alerting config after set_quiet_hours: %+v", cfg.Events)
	}

	// 4. remove_channel falls back to default_policy.
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":     "remove_channel",
		"channel_id": "fleet-ops",
	}, "", chatCtx); err != nil {
		t.Fatalf("remove_channel failed: %v", err)
	}
	effAfterRemove := effectiveChannelAlertPolicy(eng.Config().Events.Alerting, "fleet-ops")
	if effAfterRemove.DiscordPing != "opt_in" || effAfterRemove.ChannelNotify != "smart" {
		t.Fatalf("expected fallback to default opt_in policy after remove_channel, got %+v", effAfterRemove)
	}

	// 5. Invalid enum returns 400.
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":       "set_channel",
		"channel_id":   "general",
		"discord_ping": "bogus",
	}, "", chatCtx); err == nil {
		t.Fatal("expected 400 validation error for invalid discord_ping")
	}

	// 6. Event/timer turns cannot mutate alerting config (403).
	for _, src := range []string{"event", "agent_watch", "timer"} {
		if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
			"action":       "set_channel",
			"channel_id":   "general",
			"discord_ping": "always",
		}, "", &toolExecContext{ChannelID: "fleet-ops", Source: src}); err == nil {
			t.Fatalf("expected 403 for source=%s", src)
		}
	}
}

func TestSetTurnAlertAndChannelPolicyMatrix(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch := Channel{ID: "fleet-ops"}
	daytime := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	nighttime := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)

	cfg := eng.Config()
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "06:00"
	off := false
	cfg.Events.Alerting.SmartPingGate = &off
	cfg.Events.Alerting.DefaultPolicy.DiscordPing = "smart"
	cfg.Discord.Enabled = true
	cfg.Discord.AuthorizedUserID = "999"
	cfg.Discord.Channels = map[string]string{"fleet-ops": "666", "general": "777"}

	// 1. set_turn_alert downgrades "urgent" -> "channel" on untrusted event turns.
	var ta *TurnAlertOverride
	res, err := eng.dispatchTool(t.Context(), "set_turn_alert", map[string]any{
		"level":  "urgent",
		"reason": "claimed urgent",
	}, "", &toolExecContext{ChannelID: "fleet-ops", Source: "event", TurnAlert: &ta})
	if err != nil {
		t.Fatal(err)
	}
	if ta == nil || ta.Level != "channel" || res.(map[string]any)["level"] != "channel" {
		t.Fatalf("expected untrusted event turn urgent downgraded to channel, got %+v (%+v)", ta, res)
	}

	// 2. set_turn_alert silent suppresses notification on agent_watch; channel makes mirror loud.
	dSilent := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "agent_watch",
		TurnAlert:     &TurnAlertOverride{Level: "silent"},
	}, "Routine update", nil, false, daytime)
	if dSilent.Notify || !dSilent.SilentMirror || !dSilent.Mirror {
		t.Fatalf("expected silent turn alert to suppress notification and keep mirror silent, got %+v", dSilent)
	}

	dChannel := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "agent_watch",
		TurnAlert:     &TurnAlertOverride{Level: "channel"},
	}, "FYI in channel", nil, false, daytime)
	if !dChannel.Notify || dChannel.SilentMirror || !dChannel.Mirror {
		t.Fatalf("expected channel turn alert to be loud in channel, got %+v", dChannel)
	}

	// 3. Smart policy delivers actionable agent_watch loudly directly in channel (no #pings cross-post).
	dSmartPing := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "agent_watch",
	}, "Agent waiting on permission", nil, false, daytime)
	if !dSmartPing.Notify || dSmartPing.SilentMirror {
		t.Fatalf("expected loud in-channel notification without silent flag, got %+v", dSmartPing)
	}

	// 4. Per-channel policy matrix: never, urgent_only, action_only, always; channel_notify=off/loud.
	cfg.Events.Alerting.ChannelPolicies = map[string]ChannelAlertPolicy{
		"fleet-ops": {DiscordPing: "never", ChannelNotify: "off"},
	}
	dNever := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "agent_watch",
	}, "Blocked", nil, false, daytime)
	if dNever.Notify || dNever.Mirror {
		t.Fatalf("expected discord_ping=never & channel_notify=off to block both, got %+v", dNever)
	}

	bypass := true
	cfg.Events.Alerting.ChannelPolicies["fleet-ops"] = ChannelAlertPolicy{
		DiscordPing:           "urgent_only",
		ChannelNotify:         "smart",
		AllowQuietHoursBypass: &bypass,
	}
	dNonUrgent := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource:     "event_batch",
		ProactiveDecision: "suggest",
	}, "Non-urgent suggest", nil, false, daytime)
	if dNonUrgent.Notify || !dNonUrgent.SilentMirror {
		t.Fatalf("expected urgent_only to silence non-urgent suggest notification, got %+v", dNonUrgent)
	}
	dUrgentNight := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource:     "event_batch",
		ProactiveDecision: "escalate",
	}, "Prod outage", nil, false, nighttime)
	if !dUrgentNight.Notify || !dUrgentNight.Urgent || !dUrgentNight.MentionUser || dUrgentNight.SilentMirror || dUrgentNight.DeferredByQuietHours {
		t.Fatalf("expected urgent + allow_quiet_hours_bypass to notify loudly with mention at night, got %+v", dUrgentNight)
	}

	cfg.Events.Alerting.ChannelPolicies["fleet-ops"] = ChannelAlertPolicy{DiscordPing: "action_only"}
	dSuggestNight := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource:     "event_batch",
		ProactiveDecision: "suggest",
	}, "PR needs review", nil, false, nighttime)
	if dSuggestNight.Notify || !dSuggestNight.DeferredByQuietHours {
		t.Fatalf("expected quiet-hours suggest under action_only to mark DeferredByQuietHours, got %+v", dSuggestNight)
	}

	cfg.Events.Alerting.ChannelPolicies["fleet-ops"] = ChannelAlertPolicy{DiscordPing: "action_only"}
	dAction := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "event_digest",
	}, "All green, nothing needed.", nil, false, daytime)
	if dAction.Notify {
		t.Fatalf("expected action_only not to notify on non-actionable event_digest, got %+v", dAction)
	}

	cfg.Events.Alerting.ChannelPolicies["fleet-ops"] = ChannelAlertPolicy{DiscordPing: "always"}
	dAlways := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "web",
		TurnStartedAt: daytime.Add(-2 * time.Second),
	}, "Done", nil, true, daytime)
	if !dAlways.Notify {
		t.Fatalf("expected discord_ping=always to notify loudly in channel, got %+v", dAlways)
	}

	// 5. Sacred opt_in policy: suppresses agent_watch, agent_handoff, event_batch suggest/escalate, and event_digest;
	// allows NotifyOnDone, explicit set_turn_alert(ping), and CriticalSystemAlert.
	cfg.Events.Alerting.ChannelPolicies = nil
	cfg.Events.Alerting.DefaultPolicy.DiscordPing = "opt_in"
	for _, tc := range []struct {
		name string
		opts turnOptions
	}{
		{"agent_watch", turnOptions{TriggerSource: "agent_watch"}},
		{"agent_handoff", turnOptions{TriggerSource: "agent_handoff"}},
		{"event_batch_suggest", turnOptions{TriggerSource: "event_batch", ProactiveDecision: "suggest"}},
		{"event_batch_escalate", turnOptions{TriggerSource: "event_batch", ProactiveDecision: "escalate"}},
		{"event_digest", turnOptions{TriggerSource: "event_digest"}},
		{"agent_transition", turnOptions{TriggerSource: "event", EventType: "agent.transition"}},
	} {
		d := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, tc.opts, "Action needed: unrequested item", nil, false, daytime)
		if d.Notify || !d.SilentMirror {
			t.Fatalf("opt_in should silence %s notification with flags: 4096, got %+v", tc.name, d)
		}
	}
	dUrgentTurn := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "timer",
		TurnAlert:     &TurnAlertOverride{Level: "urgent", Reason: "deploy"},
	}, "Deploy failed", nil, false, daytime)
	if !dUrgentTurn.Notify || !dUrgentTurn.Urgent || !dUrgentTurn.MentionUser {
		t.Fatalf("opt_in should notify urgently for explicit urgent TurnAlert, got %+v", dUrgentTurn)
	}
	dExplicit := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "timer",
		TurnAlert:     &TurnAlertOverride{Level: "ping", Reason: "explicit"},
	}, "Reminder", nil, false, daytime)
	if !dExplicit.Notify {
		t.Fatalf("opt_in should honor explicit TurnAlert ping, got %+v", dExplicit)
	}
	dDone := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "web",
		NotifyOnDone:  true,
	}, "Finished", nil, true, daytime)
	if !dDone.Notify {
		t.Fatalf("opt_in should honor NotifyOnDone, got %+v", dDone)
	}
	dCritical := eng.resolveTurnDiscordDelivery(t.Context(), cfg, ch, turnOptions{
		TriggerSource:       "event",
		CriticalSystemAlert: true,
	}, "TLS outage", nil, false, daytime)
	if !dCritical.Notify || !dCritical.Urgent {
		t.Fatalf("opt_in should allow CriticalSystemAlert, got %+v", dCritical)
	}
}

func TestSmartPingGateSystem1AndDiscordMentionDelivery(t *testing.T) {
	t.Parallel()
	var nextLevel string
	var statusCode int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alpha/decisions") {
			if statusCode >= 400 {
				w.WriteHeader(statusCode)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"alert_level": map[string]any{"value": nextLevel, "prob": 0.9},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer llmSrv.Close()

	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Alerting.DefaultPolicy.DiscordPing = "smart"
	cfg.Discord.Enabled = true
	cfg.Discord.AuthorizedUserID = "222222222222222222"
	cfg.Discord.Channels["work"] = "666666666666666666"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())
	defer eng.Stop()
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	opsCh, err := eng.store.GetChannel("work")
	if err != nil || opsCh == nil {
		t.Fatalf("expected #work channel: %v", err)
	}
	daytime := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)

	// 1. Jev notification gate chooses silent -> silent channel mirror (flags: 4096).
	nextLevel = "silent"
	d1 := eng.resolveTurnDiscordDelivery(t.Context(), eng.Config(), *opsCh, turnOptions{
		TriggerSource: "agent_watch",
	}, "Session idle waiting on CI", nil, false, daytime)
	if d1.Notify || !d1.SilentMirror || !strings.HasPrefix(d1.Reason, "jev:silent ") {
		t.Fatalf("expected jev:silent delivery, got %+v", d1)
	}

	// 2. Jev notification gate chooses notify -> loud channel notification.
	nextLevel = "notify"
	d2 := eng.resolveTurnDiscordDelivery(t.Context(), eng.Config(), *opsCh, turnOptions{
		TriggerSource: "agent_watch",
	}, "Minor diff ready", nil, false, daytime)
	if !d2.Notify || d2.SilentMirror || !strings.HasPrefix(d2.Reason, "jev:notify ") {
		t.Fatalf("expected jev:notify delivery, got %+v", d2)
	}

	// 3. System-1 chooses urgent -> loud in #work with @mention.
	nextLevel = "urgent"
	top, _ := eng.store.CreateTopic(Topic{ChannelID: opsCh.ID, ContextEpoch: opsCh.ContextEpoch, Title: "Urgent watch"})
	msg, _ := eng.store.AppendMessage(Message{
		ChannelID: opsCh.ID, ContextEpoch: opsCh.ContextEpoch, TopicID: top.ID,
		Role: "assistant", Content: "Prod deploy blocked on migration lock.",
	})
	eng.mirrorTurnToDiscord(t.Context(), eng.Config(), *opsCh, turnOptions{
		TopicID:       top.ID,
		TriggerSource: "agent_watch",
		TurnStartedAt: daytime,
	}, msg.ID, "Prod deploy blocked on migration lock.", nil)

	pingPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		return p.ChannelID == cfg.Discord.Channels["work"]
	})
	if flags, _ := pingPost.Payload["flags"].(float64); int(flags) != 0 {
		t.Fatalf("expected urgent post without flags: 4096, got %v", pingPost.Payload["flags"])
	}
	contentStr, _ := pingPost.Payload["content"].(string)
	if !strings.HasPrefix(contentStr, "<@222222222222222222> ") {
		t.Fatalf("expected @mention prefix on urgent notification, got %q", contentStr)
	}

	// 4. LLM error falls back gracefully to staticAllow=true.
	statusCode = http.StatusInternalServerError
	dFallback := eng.resolveTurnDiscordDelivery(t.Context(), eng.Config(), *opsCh, turnOptions{
		TriggerSource: "agent_watch",
	}, "Agent blocked", nil, false, daytime)
	if !dFallback.Notify || dFallback.Reason != "default" {
		t.Fatalf("expected fallback to default loud notification on LLM error, got %+v", dFallback)
	}
}

func TestAssistantConfigAlertsUpdatesTriageNotesAndAgentStates(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat"}

	res, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":              "set_global",
		"triage_notes":        "Always wake on staging deploy failures.",
		"digest_times":        []string{"09:15"},
		"agent_notify_states": []string{"idle", "closed"},
	}, "", chatCtx)
	if err != nil {
		t.Fatalf("assistant_config_alerts set_global failed: %v", err)
	}
	m, _ := res.(map[string]any)
	if m["status"] != "saved" {
		t.Fatalf("expected status=saved, got %+v", res)
	}
	live := eng.Config()
	if live.Events.Proactive.TriageNotes != "Always wake on staging deploy failures." || len(live.Events.Proactive.DigestTimes) != 1 || live.Events.Proactive.DigestTimes[0] != "09:15" {
		t.Fatalf("unexpected proactive config after set_global: %+v", live.Events.Proactive)
	}
	if len(live.Events.Proactive.AgentNotifyStates) != 2 || live.Events.Proactive.AgentNotifyStates[0] != "idle" || live.Events.Proactive.AgentNotifyStates[1] != "closed" {
		t.Fatalf("unexpected agent_notify_states after set_global: %+v", live.Events.Proactive.AgentNotifyStates)
	}
}

func TestOutboxQuietHoursDeferAndFlush(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}, disc)
	bypass := true
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "23:00"
	cfg.Events.QuietHoursEnd = "07:00"
	cfg.Events.Alerting.ChannelPolicies = map[string]ChannelAlertPolicy{
		"general": {DiscordPing: "smart", ChannelNotify: "smart", AllowQuietHoursBypass: &bypass},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	night := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	morning := time.Date(2026, 12, 9, 7, 5, 0, 0, time.UTC)

	// 1. Normal item during quiet hours is deferred (0 Discord posts, delivered=false, [OUTBOX] deferred in #events).
	normalItem, err := eng.store.AddOutbox("general", "normal", "PR #99 CI failed", "test suite failed on PR #99")
	if err != nil {
		t.Fatal(err)
	}
	eng.dispatchOutboxNotificationAt(t.Context(), normalItem, night)

	select {
	case p := <-disc.postCh:
		t.Fatalf("expected no Discord post during quiet hours, got %+v", p)
	case <-time.After(80 * time.Millisecond):
	}
	if eng.store.IsOutboxDelivered(normalItem.ID) {
		t.Fatal("expected deferred outbox item to remain undelivered during quiet hours")
	}
	evMsgs, _ := eng.store.ListMessages("events", 20)
	loggedDeferred := false
	for _, m := range evMsgs {
		if strings.Contains(m.Content, "[OUTBOX] deferred #general") {
			loggedDeferred = true
			break
		}
	}
	if !loggedDeferred {
		t.Fatalf("expected [OUTBOX] deferred log in #events, got %+v", evMsgs)
	}

	// 2. Flushing while still in quiet hours does nothing.
	if flushed := eng.FlushDeferredOutboxNotifications(t.Context(), night.Add(5*time.Minute)); flushed != 0 {
		t.Fatalf("expected 0 outbox flushes during quiet hours, got %d", flushed)
	}

	// 3. Urgent item with AllowQuietHoursBypass delivers immediately even during quiet hours.
	urgentItem, err := eng.store.AddOutbox("general", "urgent", "Prod outage", "API returning 503")
	if err != nil {
		t.Fatal(err)
	}
	eng.dispatchOutboxNotificationAt(t.Context(), urgentItem, night)
	urgentPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		return p.ChannelID == cfg.Discord.Channels["general"]
	})
	if flags, _ := urgentPost.Payload["flags"].(float64); int(flags) != 0 {
		t.Fatalf("expected urgent post without flags: 4096, got %v", urgentPost.Payload["flags"])
	}
	if urgentPost.ChannelID != cfg.Discord.Channels["general"] || !eng.store.IsOutboxDelivered(urgentItem.ID) {
		t.Fatalf("expected urgent item with bypass delivered during quiet hours (delivered=%v)", eng.store.IsOutboxDelivered(urgentItem.ID))
	}

	// 4. After quiet hours end at 07:05, FlushDeferredOutboxNotifications flushes the deferred normal item.
	if flushed := eng.FlushDeferredOutboxNotifications(t.Context(), morning); flushed != 1 {
		t.Fatalf("expected 1 deferred outbox item flushed after quiet hours, got %d", flushed)
	}
	morningPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		return p.ChannelID == cfg.Discord.Channels["general"]
	})
	if flags, _ := morningPost.Payload["flags"].(float64); int(flags) != 0 {
		t.Fatalf("expected morning flushed post without flags: 4096, got %v", morningPost.Payload["flags"])
	}
	if morningPost.ChannelID != cfg.Discord.Channels["general"] || !eng.store.IsOutboxDelivered(normalItem.ID) {
		t.Fatalf("expected normal item marked delivered after 07:05 flush")
	}
	if flushedAgain := eng.FlushDeferredOutboxNotifications(t.Context(), morning.Add(time.Minute)); flushedAgain != 0 {
		t.Fatalf("expected 0 remaining outbox items on second flush, got %d", flushedAgain)
	}
}

func TestEvaluateNotificationFlowchartMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	on := true
	off := false
	const uid = "222222222222222222"

	tests := []struct {
		name              string
		in                NotificationEvalInput
		wantAction        NotificationAction
		wantSilent        bool
		wantUrgent        bool
		wantMention       bool
		wantDefer         bool
		wantSuppressedWeb bool
		wantExpired       bool
	}{
		{
			name: "expired_dropped",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Actionable:    true,
				TimeSensitive: true,
				Urgent:        true,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "always"},
				Now:           now,
				ExpiresAt:     now.Add(-time.Minute),
			},
			wantAction:  NotifyActionDrop,
			wantExpired: true,
		},
		{
			name: "quiet_hours_defers_normal_outbox",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Actionable:    true,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				QuietHours:    true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "action_only"},
				Now:           now,
			},
			wantAction: NotifyActionDefer,
			wantSilent: true,
			wantDefer:  true,
		},
		{
			name: "quiet_hours_urgent_bypass_mentions_user",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Actionable:    true,
				TimeSensitive: true,
				Urgent:        true,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				QuietHours:    true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "urgent_only", AllowQuietHoursBypass: &on, MentionOnUrgent: &on},
				Now:           now,
			},
			wantAction:  NotifyActionUrgent,
			wantSilent:  false,
			wantUrgent:  true,
			wantMention: true,
		},
		{
			name: "web_viewing_target_silences_non_urgent",
			in: NotificationEvalInput{
				Kind:             NotifyKindTurn,
				TriggerSource:    "agent_watch",
				Actionable:       true,
				TimeSensitive:    true,
				TurnStaticAllow:  true,
				HasDiscordCh:     true,
				MirrorAllowed:    true,
				WebViewingTarget: true,
				ChannelPolicy:    ChannelAlertPolicy{DiscordPing: "smart"},
				Now:              now,
			},
			wantAction:        NotifyActionSilent,
			wantSilent:        true,
			wantSuppressedWeb: true,
		},
		{
			name: "web_active_other_silences_non_urgent_outbox",
			in: NotificationEvalInput{
				Kind:           NotifyKindOutbox,
				Actionable:     true,
				HasDiscordCh:   true,
				MirrorAllowed:  true,
				WebActiveOther: true,
				ChannelPolicy:  ChannelAlertPolicy{DiscordPing: "action_only"},
				Now:            now,
			},
			wantAction:        NotifyActionSilent,
			wantSilent:        true,
			wantSuppressedWeb: true,
		},
		{
			name: "web_active_other_allows_urgent_time_sensitive",
			in: NotificationEvalInput{
				Kind:           NotifyKindOutbox,
				Actionable:     true,
				TimeSensitive:  true,
				Urgent:         true,
				HasDiscordCh:   true,
				MirrorAllowed:  true,
				WebActiveOther: true,
				ChannelPolicy:  ChannelAlertPolicy{DiscordPing: "smart", MentionOnUrgent: &on},
				Now:            now,
			},
			wantAction:  NotifyActionUrgent,
			wantSilent:  false,
			wantUrgent:  true,
			wantMention: true,
		},
		{
			name: "low_non_actionable_outbox_silent_under_action_only_and_opt_in",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Priority:      "low",
				FYI:           true,
				Actionable:    false,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "action_only"},
				Now:           now,
			},
			wantAction: NotifyActionSilent,
			wantSilent: true,
		},
		{
			name: "actionable_outbox_loud_under_opt_in",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Priority:      "normal",
				Actionable:    true,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "opt_in"},
				Now:           now,
			},
			wantAction: NotifyActionNotify,
			wantSilent: false,
		},
		{
			name: "urgent_only_silences_non_urgent_actionable",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Actionable:    true,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "urgent_only"},
				Now:           now,
			},
			wantAction: NotifyActionSilent,
			wantSilent: true,
		},
		{
			name: "never_policy_silences_urgent",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Actionable:    true,
				TimeSensitive: true,
				Urgent:        true,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "never"},
				Now:           now,
			},
			wantAction: NotifyActionSilent,
			wantSilent: true,
			wantUrgent: true,
		},
		{
			name: "always_policy_notifies_non_fyi",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Priority:      "normal",
				Actionable:    false,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "always"},
				Now:           now,
			},
			wantAction: NotifyActionNotify,
		},
		{
			name: "channel_notify_off_drops",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Actionable:    true,
				Urgent:        true,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "always", ChannelNotify: "off", MentionOnUrgent: &off},
				Now:           now,
			},
			wantAction: NotifyActionDrop,
		},
		{
			name: "channel_notify_silent_suppresses_loud",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Actionable:    true,
				Urgent:        true,
				HasDiscordCh:  true,
				MirrorAllowed: true,
				ChannelPolicy: ChannelAlertPolicy{DiscordPing: "always", ChannelNotify: "silent"},
				Now:           now,
			},
			wantAction: NotifyActionSilent,
			wantSilent: true,
			wantUrgent: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := evaluateNotificationFlowchart(tc.in, uid)
			if got.Action != tc.wantAction ||
				got.Silent != tc.wantSilent ||
				got.Urgent != tc.wantUrgent ||
				got.MentionUser != tc.wantMention ||
				got.DeferToOutbox != tc.wantDefer ||
				got.SuppressedByWebUI != tc.wantSuppressedWeb ||
				got.Expired != tc.wantExpired {
				t.Fatalf("unexpected decision: got=%+v want=(action=%s silent=%v urgent=%v mention=%v defer=%v web=%v expired=%v)",
					got, tc.wantAction, tc.wantSilent, tc.wantUrgent, tc.wantMention, tc.wantDefer, tc.wantSuppressedWeb, tc.wantExpired)
			}
		})
	}
}

func TestOutboxExpiryAndWebhookSilentFlag(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}, disc)
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "23:00"
	cfg.Events.QuietHoursEnd = "07:00"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	// 1. Expired outbox item on dispatch is marked delivered without posting to Discord.
	expiredDispatch, err := eng.store.AddOutboxWithOptions(OutboxInput{
		ChannelID:     "general",
		Priority:      "normal",
		Title:         "Stale PR check",
		Body:          "Expired before dispatch",
		Actionable:    true,
		TimeSensitive: true,
		ExpiresAt:     now.Add(-5 * time.Minute).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.dispatchOutboxNotificationAt(t.Context(), expiredDispatch, now)
	select {
	case p := <-disc.postCh:
		t.Fatalf("expected no Discord post for expired outbox item, got %+v", p)
	case <-time.After(80 * time.Millisecond):
	}
	if !eng.store.IsOutboxDelivered(expiredDispatch.ID) {
		t.Fatal("expected expired outbox item marked delivered on dispatch")
	}

	// 2. Deferred item that expires before morning flush is cleaned up without posting.
	deferredExpired, err := eng.store.AddOutboxWithOptions(OutboxInput{
		ChannelID:     "general",
		Priority:      "normal",
		Title:         "Overnight session ping",
		Body:          "Expired before morning",
		Actionable:    true,
		TimeSensitive: true,
		ExpiresAt:     now.Add(-time.Minute).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if flushed := eng.FlushDeferredOutboxNotifications(t.Context(), now); flushed != 0 {
		t.Fatalf("expected 0 flushed items when deferred item already expired, got %d", flushed)
	}
	if !eng.store.IsOutboxDelivered(deferredExpired.ID) {
		t.Fatal("expected expired deferred outbox item marked delivered during flush")
	}
	evMsgs, _ := eng.store.ListMessages("events", 20)
	var sawExpiredNotice bool
	for _, m := range evMsgs {
		if strings.Contains(m.Content, "[OUTBOX] expired #general") {
			sawExpiredNotice = true
			break
		}
	}
	if !sawExpiredNotice {
		t.Fatalf("expected [OUTBOX] expired notice in #events, got %+v", evMsgs)
	}

	// 3. DiscordWebhookNotifier sets flags: 4096 when Silent=true and omits flags when Silent=false.
	var payloads []map[string]any
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		payloads = append(payloads, m)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer whSrv.Close()

	notifier := NewDiscordWebhookNotifier(NotificationsConfig{
		Enabled:             true,
		DiscordWebhookOPRef: "op://Fleet/Discord/webhook",
	}, func(_ context.Context, _ string) (string, error) {
		return whSrv.URL + "/api/webhooks/1/tok", nil
	}, whSrv.Client())
	notifier.allowInsecureTestURL = true

	if err := notifier.Send(t.Context(), Notification{
		ChannelID: "general",
		Title:     "Silent webhook",
		Summary:   "Should carry 4096",
		Silent:    true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := notifier.Send(t.Context(), Notification{
		ChannelID: "general",
		Title:     "Loud webhook",
		Summary:   "Should omit flags",
		Silent:    false,
	}); err != nil {
		t.Fatal(err)
	}
	if len(payloads) != 2 {
		t.Fatalf("expected 2 webhook calls, got %d", len(payloads))
	}
	if flags, _ := payloads[0]["flags"].(float64); int(flags) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent webhook flags=%d, got %v", discordFlagSuppressNotifications, payloads[0]["flags"])
	}
	if _, hasFlags := payloads[1]["flags"]; hasFlags {
		t.Fatalf("expected loud webhook to omit flags, got %v", payloads[1]["flags"])
	}
}
