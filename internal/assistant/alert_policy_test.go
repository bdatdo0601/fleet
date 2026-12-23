package assistant

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
		"policy_notify_mode":       "urgent_only",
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
	if eff.NotifyMode != "urgent_only" || eff.ChannelNotify != "silent" || !boolPtrVal(eff.AllowQuietHoursBypass, false) || !strings.Contains(eff.Notes, "prod") {
		t.Fatalf("unexpected effective policy: %+v", eff)
	}

	// 2. Legacy discord_ping key unmarshals cleanly into NotifyMode.
	var legacy ChannelAlertPolicy
	if err := json.Unmarshal([]byte(`{"discord_ping":"action_only","channel_notify":"smart"}`), &legacy); err != nil {
		t.Fatalf("legacy ChannelAlertPolicy unmarshal failed: %v", err)
	}
	if legacy.NotifyMode != "action_only" || legacy.ChannelNotify != "smart" {
		t.Fatalf("expected legacy discord_ping mapped to notify_mode=action_only, got %+v", legacy)
	}

	// 3. get returns effective_policy and quiet hours.
	gotRaw, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":     "get",
		"channel_id": "fleet-ops",
	}, "", chatCtx)
	if err != nil {
		t.Fatalf("get alerts config failed: %v", err)
	}
	gotMap := gotRaw.(map[string]any)
	if gotMap["quiet_hours_start"] == "" {
		t.Fatalf("expected quiet_hours_start in get output, got %+v", gotMap)
	}
	if _, hasNotif := gotMap["notifications"]; !hasNotif {
		t.Fatalf("expected notifications summary in get output, got %+v", gotMap)
	}

	// 4. set_quiet_hours and set_global persist cleanly.
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":                   "set_quiet_hours",
		"quiet_hours_start":        "22:30",
		"quiet_hours_end":          "06:30",
		"timezone":                 "UTC",
		"waiting_dwell_minutes":    3,
		"smart_ping_gate":          false,
		"async_notify_min_seconds": 45,
	}, "", chatCtx); err != nil {
		t.Fatalf("set_quiet_hours failed: %v", err)
	}
	cfg := eng.Config()
	if cfg.Events.QuietHoursStart != "22:30" || cfg.Events.WaitingDwellMinutes != 3 || boolPtrVal(cfg.Events.Alerting.SmartPingGate, true) || cfg.Notifications.AsyncNotifyMinSeconds != 45 {
		t.Fatalf("unexpected global alerting config after set_quiet_hours: events=%+v notifications=%+v", cfg.Events, cfg.Notifications)
	}

	// 5. remove_channel falls back to default_policy.
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":     "remove_channel",
		"channel_id": "fleet-ops",
	}, "", chatCtx); err != nil {
		t.Fatalf("remove_channel failed: %v", err)
	}
	effAfterRemove := effectiveChannelAlertPolicy(eng.Config().Events.Alerting, "fleet-ops")
	if effAfterRemove.NotifyMode != "opt_in" || effAfterRemove.ChannelNotify != "smart" {
		t.Fatalf("expected fallback to default opt_in policy after remove_channel, got %+v", effAfterRemove)
	}

	// 6. Invalid enum returns 400.
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":             "set_channel",
		"channel_id":         "general",
		"policy_notify_mode": "bogus",
	}, "", chatCtx); err == nil {
		t.Fatal("expected 400 validation error for invalid notify_mode")
	}

	// 7. Event/timer turns cannot mutate alerting config (403).
	for _, src := range []string{"event", "agent_watch", "timer"} {
		if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
			"action":             "set_channel",
			"channel_id":         "general",
			"policy_notify_mode": "always",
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
	cfg.Events.Alerting.DefaultPolicy.NotifyMode = "smart"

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

	// 2. set_turn_alert silent suppresses notification on agent_watch; channel notifies.
	dSilent := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "agent_watch",
		TurnAlert:     &TurnAlertOverride{Level: "silent"},
	}, "Routine update", nil, false, daytime)
	if dSilent.Notify {
		t.Fatalf("expected silent turn alert to suppress notification, got %+v", dSilent)
	}

	dChannel := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "agent_watch",
		TurnAlert:     &TurnAlertOverride{Level: "channel"},
	}, "FYI in channel", nil, false, daytime)
	if !dChannel.Notify {
		t.Fatalf("expected channel turn alert to notify, got %+v", dChannel)
	}

	// 3. Smart policy notifies on actionable agent_watch.
	dSmartPing := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "agent_watch",
	}, "Agent waiting on permission", nil, false, daytime)
	if !dSmartPing.Notify {
		t.Fatalf("expected smart notification for actionable agent_watch, got %+v", dSmartPing)
	}

	// 4. Per-channel policy matrix: never, urgent_only, action_only, always; channel_notify=off/loud.
	cfg.Events.Alerting.ChannelPolicies = map[string]ChannelAlertPolicy{
		"fleet-ops": {NotifyMode: "never", ChannelNotify: "off"},
	}
	dNever := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "agent_watch",
	}, "Blocked", nil, false, daytime)
	if dNever.Notify {
		t.Fatalf("expected notify_mode=never & channel_notify=off to suppress, got %+v", dNever)
	}

	bypass := true
	cfg.Events.Alerting.ChannelPolicies["fleet-ops"] = ChannelAlertPolicy{
		NotifyMode:            "urgent_only",
		ChannelNotify:         "smart",
		AllowQuietHoursBypass: &bypass,
	}
	dNonUrgent := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource:     "event_batch",
		ProactiveDecision: "suggest",
	}, "Non-urgent suggest", nil, false, daytime)
	if dNonUrgent.Notify {
		t.Fatalf("expected urgent_only to silence non-urgent suggest notification, got %+v", dNonUrgent)
	}
	dUrgentNight := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource:     "event_batch",
		ProactiveDecision: "escalate",
	}, "Prod outage", nil, false, nighttime)
	if !dUrgentNight.Notify || !dUrgentNight.Urgent || dUrgentNight.DeferredByQuietHours {
		t.Fatalf("expected urgent + allow_quiet_hours_bypass to notify urgently at night, got %+v", dUrgentNight)
	}

	cfg.Events.Alerting.ChannelPolicies["fleet-ops"] = ChannelAlertPolicy{NotifyMode: "action_only"}
	dSuggestNight := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource:     "event_batch",
		ProactiveDecision: "suggest",
	}, "PR needs review", nil, false, nighttime)
	if dSuggestNight.Notify || !dSuggestNight.DeferredByQuietHours {
		t.Fatalf("expected quiet-hours suggest under action_only to mark DeferredByQuietHours, got %+v", dSuggestNight)
	}

	dAction := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "event_digest",
	}, "All green, nothing needed.", nil, false, daytime)
	if dAction.Notify {
		t.Fatalf("expected action_only not to notify on non-actionable event_digest, got %+v", dAction)
	}

	cfg.Events.Alerting.ChannelPolicies["fleet-ops"] = ChannelAlertPolicy{NotifyMode: "always"}
	dAlways := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "web",
		TurnStartedAt: daytime.Add(-2 * time.Second),
	}, "Done", nil, true, daytime)
	if !dAlways.Notify {
		t.Fatalf("expected notify_mode=always to notify, got %+v", dAlways)
	}

	// 5. Sacred opt_in policy: suppresses unrequested proactive sources; honors explicit opt-ins.
	cfg.Events.Alerting.ChannelPolicies = nil
	cfg.Events.Alerting.DefaultPolicy.NotifyMode = "opt_in"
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
		d := eng.resolveTurnNotification(t.Context(), cfg, ch, tc.opts, "Action needed: unrequested item", nil, false, daytime)
		if d.Notify {
			t.Fatalf("opt_in should suppress %s notification, got %+v", tc.name, d)
		}
	}
	dUrgentTurn := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "timer",
		TurnAlert:     &TurnAlertOverride{Level: "urgent", Reason: "deploy"},
	}, "Deploy failed", nil, false, daytime)
	if !dUrgentTurn.Notify || !dUrgentTurn.Urgent {
		t.Fatalf("opt_in should notify urgently for explicit urgent TurnAlert, got %+v", dUrgentTurn)
	}
	dExplicit := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "timer",
		TurnAlert:     &TurnAlertOverride{Level: "ping", Reason: "explicit"},
	}, "Reminder", nil, false, daytime)
	if !dExplicit.Notify {
		t.Fatalf("opt_in should honor explicit TurnAlert ping, got %+v", dExplicit)
	}
	dDone := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource: "web",
		NotifyOnDone:  true,
	}, "Finished", nil, true, daytime)
	if !dDone.Notify {
		t.Fatalf("opt_in should honor NotifyOnDone, got %+v", dDone)
	}
	dCritical := eng.resolveTurnNotification(t.Context(), cfg, ch, turnOptions{
		TriggerSource:       "event",
		CriticalSystemAlert: true,
	}, "TLS outage", nil, false, daytime)
	if !dCritical.Notify || !dCritical.Urgent {
		t.Fatalf("opt_in should allow CriticalSystemAlert, got %+v", dCritical)
	}
}

func TestAssistantConfigAlertsUpdatesTriageInstructionsAndAgentStates(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat"}

	res, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":              "set_global",
		"triage_instructions": "Always wake on staging deploy failures.",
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
	if live.Events.Triage.TriageInstructions != "Always wake on staging deploy failures." {
		t.Fatalf("unexpected triage config after set_global: %+v", live.Events.Triage)
	}
	if len(live.Events.Proactive.AgentNotifyStates) != 2 || live.Events.Proactive.AgentNotifyStates[0] != "idle" || live.Events.Proactive.AgentNotifyStates[1] != "closed" {
		t.Fatalf("unexpected agent_notify_states after set_global: %+v", live.Events.Proactive.AgentNotifyStates)
	}
}

func TestOutboxQuietHoursDeferAndFlush(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	var delivered []Notification
	eng.notifyMu.Lock()
	eng.notifier = testNotifier(func(_ context.Context, n Notification) error {
		delivered = append(delivered, n)
		return nil
	})
	eng.notifyMu.Unlock()

	bypass := true
	cfg := eng.Config()
	cfg.Notifications.Enabled = true
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "23:00"
	cfg.Events.QuietHoursEnd = "07:00"
	cfg.Events.Alerting.ChannelPolicies = map[string]ChannelAlertPolicy{
		"general": {NotifyMode: "smart", ChannelNotify: "smart", AllowQuietHoursBypass: &bypass},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	night := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	morning := time.Date(2026, 12, 9, 7, 5, 0, 0, time.UTC)

	// 1. Normal item during quiet hours is deferred.
	normalItem, err := eng.store.AddOutbox("general", "normal", "PR #99 CI failed", "test suite failed on PR #99")
	if err != nil {
		t.Fatal(err)
	}
	eng.dispatchOutboxNotificationAt(t.Context(), normalItem, night)
	if len(delivered) != 0 || eng.store.IsOutboxDelivered(normalItem.ID) {
		t.Fatalf("expected deferred normal outbox item during quiet hours, delivered=%+v", delivered)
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
	if len(delivered) != 1 || delivered[0].Title != "Prod outage" || !eng.store.IsOutboxDelivered(urgentItem.ID) {
		t.Fatalf("expected urgent item delivered during quiet hours, delivered=%+v", delivered)
	}

	// 4. After quiet hours end at 07:05, FlushDeferredOutboxNotifications flushes the deferred normal item.
	if flushed := eng.FlushDeferredOutboxNotifications(t.Context(), morning); flushed != 1 {
		t.Fatalf("expected 1 deferred outbox item flushed after quiet hours, got %d", flushed)
	}
	if len(delivered) != 2 || delivered[1].Title != "PR #99 CI failed" || !eng.store.IsOutboxDelivered(normalItem.ID) {
		t.Fatalf("expected normal item flushed at 07:05, delivered=%+v", delivered)
	}
	if flushedAgain := eng.FlushDeferredOutboxNotifications(t.Context(), morning.Add(time.Minute)); flushedAgain != 0 {
		t.Fatalf("expected 0 remaining outbox items on second flush, got %d", flushedAgain)
	}
}

func TestEvaluateNotificationFlowchartMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	on := true

	tests := []struct {
		name              string
		in                NotificationEvalInput
		wantAction        NotificationAction
		wantSilent        bool
		wantUrgent        bool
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
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "always"},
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
				QuietHours:    true,
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "action_only"},
				Now:           now,
			},
			wantAction: NotifyActionDefer,
			wantSilent: true,
			wantDefer:  true,
		},
		{
			name: "quiet_hours_urgent_bypass",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Actionable:    true,
				TimeSensitive: true,
				Urgent:        true,
				QuietHours:    true,
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "urgent_only", AllowQuietHoursBypass: &on},
				Now:           now,
			},
			wantAction: NotifyActionUrgent,
			wantSilent: false,
			wantUrgent: true,
		},
		{
			name: "web_viewing_target_silences_non_urgent",
			in: NotificationEvalInput{
				Kind:             NotifyKindTurn,
				TriggerSource:    "agent_watch",
				Actionable:       true,
				TimeSensitive:    true,
				TurnStaticAllow:  true,
				WebViewingTarget: true,
				ChannelPolicy:    ChannelAlertPolicy{NotifyMode: "smart"},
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
				WebActiveOther: true,
				ChannelPolicy:  ChannelAlertPolicy{NotifyMode: "action_only"},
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
				WebActiveOther: true,
				ChannelPolicy:  ChannelAlertPolicy{NotifyMode: "smart"},
				Now:            now,
			},
			wantAction: NotifyActionUrgent,
			wantSilent: false,
			wantUrgent: true,
		},
		{
			name: "low_non_actionable_outbox_silent_under_action_only",
			in: NotificationEvalInput{
				Kind:          NotifyKindOutbox,
				Priority:      "low",
				FYI:           true,
				Actionable:    false,
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "action_only"},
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
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "opt_in"},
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
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "urgent_only"},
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
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "never"},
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
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "always"},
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
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "always", ChannelNotify: "off"},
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
				ChannelPolicy: ChannelAlertPolicy{NotifyMode: "always", ChannelNotify: "silent"},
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
			got := evaluateNotificationFlowchart(tc.in)
			if got.Action != tc.wantAction ||
				got.Silent != tc.wantSilent ||
				got.Urgent != tc.wantUrgent ||
				got.DeferToOutbox != tc.wantDefer ||
				got.SuppressedByWebUI != tc.wantSuppressedWeb ||
				got.Expired != tc.wantExpired {
				t.Fatalf("unexpected decision: got=%+v want=(action=%s silent=%v urgent=%v defer=%v web=%v expired=%v)",
					got, tc.wantAction, tc.wantSilent, tc.wantUrgent, tc.wantDefer, tc.wantSuppressedWeb, tc.wantExpired)
			}
		})
	}
}

func TestOutboxExpiryAndWebPushSilentSkip(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	var pushCalls atomic.Int32
	pushSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		pushCalls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer pushSrv.Close()

	uaPriv, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	if _, err := eng.store.UpsertPushSubscription(PushSubscription{
		Endpoint: pushSrv.URL + "/sub/1",
		P256DH:   base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(auth),
	}); err != nil {
		t.Fatal(err)
	}

	cfg := eng.Config()
	cfg.Notifications.Enabled = true
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "23:00"
	cfg.Events.QuietHoursEnd = "07:00"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	notifier := NewWebPushNotifier(eng.store, cfg.Notifications, pushSrv.Client())
	notifier.allowInsecureTestURL = true
	eng.notifyMu.Lock()
	eng.notifier = notifier
	eng.notifyMu.Unlock()

	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	// 1. Expired outbox item on dispatch is marked delivered without sending a push.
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
	if pushCalls.Load() != 0 || !eng.store.IsOutboxDelivered(expiredDispatch.ID) {
		t.Fatalf("expected expired outbox item marked delivered with 0 pushes, calls=%d", pushCalls.Load())
	}

	// 2. Deferred item that expires before morning flush is cleaned up without sending a push.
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

	// 3. WebPushNotifier skips Silent=true notifications (unless category=="test") to comply with iOS Safari rules.
	if err := notifier.Send(t.Context(), Notification{
		ChannelID: "general",
		Title:     "Silent alert",
		Summary:   "Should be skipped",
		Silent:    true,
	}); err != nil {
		t.Fatal(err)
	}
	if pushCalls.Load() != 0 {
		t.Fatalf("expected 0 pushes for Silent=true notification, got %d", pushCalls.Load())
	}
	if err := notifier.Send(t.Context(), Notification{
		ChannelID: "general",
		Title:     "Loud alert",
		Summary:   "Should be sent",
		Silent:    false,
	}); err != nil {
		t.Fatal(err)
	}
	if pushCalls.Load() != 1 {
		t.Fatalf("expected 1 push for Silent=false notification, got %d", pushCalls.Load())
	}
}
