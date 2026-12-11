package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

func waitForAssistantStreamEvent(t *testing.T, sub chan StreamEvent, timeout time.Duration, pred func(StreamEvent) bool) StreamEvent {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case ev := <-sub:
			if pred(ev) {
				return ev
			}
		case <-deadline.C:
			t.Fatalf("timed out after %s waiting for SSE event", timeout)
		}
	}
}

func waitForExternalRefsCount(t *testing.T, eng *Engine, msgID int64, want int) []ExternalMessageRef {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		refs, err := eng.store.ListExternalMessageRefsByMessageIDs("discord", []int64{msgID})
		if err == nil && len(refs) >= want {
			return refs
		}
		time.Sleep(10 * time.Millisecond)
	}
	refs, _ := eng.store.ListExternalMessageRefsByMessageIDs("discord", []int64{msgID})
	t.Fatalf("timed out waiting for %d external refs on msg %d, got %d", want, msgID, len(refs))
	return nil
}

func waitForDiscordPatch(t *testing.T, ch <-chan recordedDiscordPatch, timeout time.Duration, pred func(recordedDiscordPatch) bool) recordedDiscordPatch {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case p := <-ch:
			if pred(p) {
				return p
			}
		case <-deadline.C:
			t.Fatalf("timed out after %s waiting for Discord PATCH", timeout)
		}
	}
}

func TestWidgetActionClassificationAndTTL(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	if widgetIsActionable(WidgetPayload{Kind: "markdown", Data: map[string]any{"markdown": "hello"}}) {
		t.Fatal("markdown should not be actionable")
	}
	if widgetIsActionable(WidgetPayload{Kind: "key_value", Data: map[string]any{"k": "v"}}) {
		t.Fatal("key_value should not be actionable")
	}
	if widgetIsActionable(WidgetPayload{Kind: "html", HTML: "<div>Static SVG chart</div>"}) {
		t.Fatal("static html widget should not be actionable")
	}
	if !widgetIsActionable(WidgetPayload{Kind: "html", HTML: `<button onclick="window.fleet.sendPrompt('hi')">Go</button>`}) {
		t.Fatal("html widget using window.fleet.sendPrompt should be actionable")
	}
	if !widgetIsActionable(WidgetPayload{Kind: "choices", Data: map[string]any{"choices": []any{map[string]any{"label": "Yes", "value": "yes"}}}}) {
		t.Fatal("choices widget should be actionable")
	}

	disc := newMockDiscordServer(t)
	defer disc.Close()
	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)
	eng.nowFn = func() time.Time { return now }

	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Deploy"})
	if err != nil {
		t.Fatal(err)
	}

	noExpiry := WidgetPayload{
		Kind: "choices",
		Data: map[string]any{"choices": []any{map[string]any{"label": "Forever", "value": "forever"}}},
	}
	applyWidgetActionTTLArg(&noExpiry, map[string]any{"ttl_minutes": 0}, now)

	customExpiry := WidgetPayload{
		Kind: "choices",
		Data: map[string]any{"choices": []any{map[string]any{"label": "Soon", "value": "soon"}}},
	}
	applyWidgetActionTTLArg(&customExpiry, map[string]any{"ttl_minutes": 15}, now)

	widgets := []WidgetPayload{
		{Kind: "markdown", Data: map[string]any{"markdown": "Read-only summary"}},
		{Kind: "choices", Data: map[string]any{"choices": []any{map[string]any{"label": "Default", "value": "def"}}}},
		noExpiry,
		customExpiry,
	}
	if err := eng.finishTurnSuccess(t.Context(), cfg, *ch, "test-model", "Choose an option.", StreamUsage{}, widgets, turnOptions{TopicID: top.ID}); err != nil {
		t.Fatal(err)
	}

	msgs, err := eng.store.ListMessagesByTopic("general", top.ID, 10)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("expected 1 stored message, got %d (err=%v)", len(msgs), err)
	}
	got := msgs[0].Widgets
	if got[0].ActionState != nil {
		t.Fatalf("expected read-only widget ActionState to remain nil, got %+v", got[0].ActionState)
	}
	if got[1].ActionState == nil || got[1].ActionState.Status != uidsl.WidgetActionStatusOpen || got[1].ActionState.ExpiresAt != now.Add(24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("unexpected default TTL action state: %+v", got[1].ActionState)
	}
	if got[2].ActionState == nil || got[2].ActionState.Status != uidsl.WidgetActionStatusOpen || got[2].ActionState.ExpiresAt != "" {
		t.Fatalf("expected ttl_minutes=0 to disable expiry, got %+v", got[2].ActionState)
	}
	if got[3].ActionState == nil || got[3].ActionState.ExpiresAt != now.Add(15*time.Minute).Format(time.RFC3339) {
		t.Fatalf("expected custom 15m TTL, got %+v", got[3].ActionState)
	}
}

func TestWidgetActionDiscordClickUpdatesSiblingAndPreventsReplay(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Acknowledged.\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}, disc)
	noSilent := false
	cfg.Discord.SilentWebMirrors = &noSilent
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

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	ch, _ := eng.store.GetChannel("general")
	top, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Prod Deploy"})
	widgets := []WidgetPayload{{
		Kind: "choices",
		Data: map[string]any{"choices": []any{
			map[string]any{"label": "Deploy", "value": "deploy now"},
			map[string]any{"label": "Hold", "value": "hold deploy"},
		}},
	}}
	if err := eng.finishTurnSuccess(t.Context(), eng.Config(), *ch, "model", "Ready to deploy?", StreamUsage{}, widgets, turnOptions{
		TopicID:       top.ID,
		TriggerSource: "agent_watch",
		TurnAlert:     &TurnAlertOverride{Level: "ping", Reason: "test"},
	}); err != nil {
		t.Fatal(err)
	}

	// Wait for loud in-channel post (#general).
	mirrorPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return p.ChannelID == "555555555555555555" && strings.Contains(c, "Ready to deploy?")
	})
	if flags, _ := mirrorPost.Payload["flags"].(float64); int(flags) != 0 {
		t.Fatalf("expected loud channel notification (no flags: 4096), got %v", mirrorPost.Payload["flags"])
	}
	msgs, _ := eng.store.ListMessagesByTopic("general", top.ID, 10)
	srcMsg := msgs[0]
	refs := waitForExternalRefsCount(t, eng, srcMsg.ID, 1)
	mirrorExtID := refs[0].ExternalID
	if mirrorExtID == "" {
		t.Fatalf("expected external channel ref populated, got %+v", refs)
	}
	siblingExtID := "sibling-ext-1"
	if err := eng.store.RecordExternalMessageRefWithMeta(ExternalMessageRef{
		Source:            "discord",
		ExternalID:        siblingExtID,
		ExternalChannelID: "555555555555555555",
		MessageID:         srcMsg.ID,
		ChannelID:         "general",
		TopicID:           top.ID,
		HasComponents:     true,
	}); err != nil {
		t.Fatal(err)
	}

	// Click "Deploy" from the Discord message.
	row1 := mirrorPost.Payload["components"].([]any)[0].(map[string]any)["components"].([]any)
	deployCustomID := row1[0].(map[string]any)["custom_id"].(string)
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "INTERACTION_CREATE", "s": 2,
		"d": map[string]any{
			"id": "inter-1", "type": 3, "token": "tok-1",
			"channel_id": "555555555555555555",
			"message":    map[string]any{"id": mirrorExtID, "content": "Ready to deploy?"},
			"user":       map[string]any{"id": "222222222222222222"},
			"data":       map[string]any{"custom_id": deployCustomID},
		},
	})

	cb1 := <-disc.interCh
	if int(cb1.Payload["type"].(float64)) != 7 {
		t.Fatalf("expected type 7 UPDATE_MESSAGE, got %+v", cb1.Payload)
	}

	// Sibling Discord ref receives PATCH disabling buttons; clicked copy was skipped.
	patch := waitForDiscordPatch(t, disc.patchCh, 5*time.Second, func(p recordedDiscordPatch) bool {
		return p.ChannelID == "555555555555555555" && p.MessageID == siblingExtID
	})
	patchRows := patch.Payload["components"].([]any)
	row1Btns := patchRows[0].(map[string]any)["components"].([]any)
	if row1Btns[0].(map[string]any)["disabled"] != true || row1Btns[0].(map[string]any)["label"] != "✓ Deploy" {
		t.Fatalf("expected patched sibling row1[0] disabled with ✓ Deploy, got %+v", row1Btns)
	}
	if row1Btns[1].(map[string]any)["disabled"] != true {
		t.Fatalf("expected patched sibling row1[1] disabled, got %+v", row1Btns)
	}

	// SSE message.updated carries updated widgets.
	sseEv := waitForAssistantStreamEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "message.updated" {
			return false
		}
		m, _ := ev.Data.(map[string]any)
		return m != nil && m["id"] == srcMsg.ID && m["widgets"] != nil
	})
	if sseEv.ChannelID != "general" {
		t.Fatalf("unexpected SSE channel: %+v", sseEv)
	}

	// Replay / double-click on the sibling message does NOT enqueue a second reply and self-heals with type 7.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "INTERACTION_CREATE", "s": 3,
		"d": map[string]any{
			"id": "inter-2", "type": 3, "token": "tok-2",
			"channel_id": "555555555555555555",
			"message":    map[string]any{"id": siblingExtID, "content": "Ready to deploy?"},
			"user":       map[string]any{"id": "222222222222222222"},
			"data":       map[string]any{"custom_id": deployCustomID},
		},
	})
	cb2 := <-disc.interCh
	if int(cb2.Payload["type"].(float64)) != 7 {
		t.Fatalf("expected replay click to respond with type 7 self-heal, got %+v", cb2.Payload)
	}
	topMsgs, _ := eng.store.ListMessagesByTopic("general", top.ID, 20)
	userCount := 0
	for _, m := range topMsgs {
		if m.Role == "user" {
			userCount++
		}
	}
	if userCount != 1 {
		t.Fatalf("expected exactly 1 enqueued user message, got %d", userCount)
	}
}

func TestWidgetActionReplySupersedesAndTopicResolves(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)
	eng.Start(t.Context())
	defer eng.Stop()
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	ch, _ := eng.store.GetChannel("general")
	top1, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic 1"})
	top2, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic 2"})
	top3, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic 3"})
	top4, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic 4"})

	choiceWidgets := func() []WidgetPayload {
		return []WidgetPayload{{
			Kind: "choices",
			Data: map[string]any{"choices": []any{map[string]any{"label": "Ack", "value": "ack"}}},
		}}
	}

	// 1. Follow-up manual reply supersedes open action in Topic 1 + patches Discord.
	_ = eng.finishTurnSuccess(t.Context(), cfg, *ch, "m", "First action", StreamUsage{}, choiceWidgets(), turnOptions{TopicID: top1.ID, TriggerSource: "agent_watch"})
	_ = waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool { return p.ChannelID == "555555555555555555" })
	msgs1Before, _ := eng.store.ListMessagesByTopic("general", top1.ID, 10)
	_ = waitForExternalRefsCount(t, eng, msgs1Before[0].ID, 1)

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "Actually I handled this myself.", UserMessageOptions{TopicID: top1.ID, Source: "web"}); err != nil {
		t.Fatal(err)
	}
	msgs1, _ := eng.store.ListMessagesByTopic("general", top1.ID, 10)
	if msgs1[0].Widgets[0].ActionState.Status != uidsl.WidgetActionStatusSuperseded {
		t.Fatalf("expected reply to supersede widget, got %+v", msgs1[0].Widgets[0].ActionState)
	}
	_ = waitForDiscordPatch(t, disc.patchCh, 5*time.Second, func(p recordedDiscordPatch) bool {
		b, _ := json.Marshal(p.Payload)
		return strings.Contains(string(b), "Superseded")
	})

	// 2. UpdateChannelTopic(NeedsUser: false) resolves open action (pipeline resolution).
	needsUser := true
	_, _ = eng.store.UpdateTopic(top2.ID, TopicPatch{NeedsUser: &needsUser})
	_ = eng.finishTurnSuccess(t.Context(), cfg, *ch, "m", "Needs your input", StreamUsage{}, choiceWidgets(), turnOptions{TopicID: top2.ID, TriggerSource: "agent_watch"})
	cleared := false
	if _, err := eng.UpdateChannelTopic(t.Context(), top2.ID, TopicPatch{NeedsUser: &cleared}); err != nil {
		t.Fatal(err)
	}
	msgs2, _ := eng.store.ListMessagesByTopic("general", top2.ID, 10)
	if msgs2[0].Widgets[0].ActionState.Status != uidsl.WidgetActionStatusResolved {
		t.Fatalf("expected NeedsUser=false to resolve open action, got %+v", msgs2[0].Widgets[0].ActionState)
	}

	// 3. closeTopicOnAutoPass resolves open action.
	_ = eng.finishTurnSuccess(t.Context(), cfg, *ch, "m", "Auto-close item", StreamUsage{}, choiceWidgets(), turnOptions{TopicID: top3.ID})
	eng.closeTopicOnAutoPass(t.Context(), top3, TopicStatusDone, time.Now().UTC().Format(time.RFC3339))
	msgs3, _ := eng.store.ListMessagesByTopic("general", top3.ID, 10)
	if msgs3[0].Widgets[0].ActionState.Status != uidsl.WidgetActionStatusResolved {
		t.Fatalf("expected closeTopicOnAutoPass to resolve open action, got %+v", msgs3[0].Widgets[0].ActionState)
	}

	// 4. ResetChannel(clearHistory=false) expires open action in Topic 4.
	_ = eng.finishTurnSuccess(t.Context(), cfg, *ch, "m", "Before reset", StreamUsage{}, choiceWidgets(), turnOptions{TopicID: top4.ID})
	if _, err := eng.ResetChannel("general", false); err != nil {
		t.Fatal(err)
	}
	msgs4, _ := eng.store.ListMessagesByTopic("general", top4.ID, 10)
	if msgs4[0].Widgets[0].ActionState.Status != uidsl.WidgetActionStatusExpired {
		t.Fatalf("expected ResetChannel to expire open action, got %+v", msgs4[0].Widgets[0].ActionState)
	}
}

func TestWidgetActionTTLSweepAndOverdueClick(t *testing.T) {
	t.Parallel()
	baseNow := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	var curNowNano atomic.Int64
	curNowNano.Store(baseNow.UnixNano())
	getNow := func() time.Time { return time.Unix(0, curNowNano.Load()).UTC() }

	disc := newMockDiscordServer(t)
	defer disc.Close()
	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)
	eng.SetNowFunc(getNow)
	eng.Start(t.Context())
	defer eng.Stop()
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	ch, _ := eng.store.GetChannel("general")
	topExp, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Sweep Target"})
	topClick, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Lazy Expire Target"})
	topKeep, _ := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "No Expiry Target"})

	shortWidget := WidgetPayload{
		Kind: "choices",
		Data: map[string]any{"choices": []any{map[string]any{"label": "Run", "value": "run"}}},
	}
	applyWidgetActionTTLArg(&shortWidget, map[string]any{"ttl_minutes": 10}, baseNow)

	noTTLWidget := WidgetPayload{
		Kind: "choices",
		Data: map[string]any{"choices": []any{map[string]any{"label": "Keep", "value": "keep"}}},
	}
	applyWidgetActionTTLArg(&noTTLWidget, map[string]any{"ttl_minutes": 0}, baseNow)

	_ = eng.finishTurnSuccess(t.Context(), cfg, *ch, "m", "Sweep me", StreamUsage{}, []WidgetPayload{shortWidget}, turnOptions{TopicID: topExp.ID, TriggerSource: "agent_watch"})
	_ = waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool { return p.ChannelID == "555555555555555555" })
	expMsgsBefore, _ := eng.store.ListMessagesByTopic("general", topExp.ID, 10)
	_ = waitForExternalRefsCount(t, eng, expMsgsBefore[0].ID, 1)
	_ = eng.finishTurnSuccess(t.Context(), cfg, *ch, "m", "Keep me", StreamUsage{}, []WidgetPayload{noTTLWidget}, turnOptions{TopicID: topKeep.ID})

	// Advance past 10m TTL and run sweep.
	nextNow := baseNow.Add(12 * time.Minute)
	curNowNano.Store(nextNow.UnixNano())
	swept := eng.SweepExpiredWidgetActions(t.Context(), nextNow)
	if swept != 1 {
		t.Fatalf("expected 1 swept message, got %d", swept)
	}

	expMsgs, _ := eng.store.ListMessagesByTopic("general", topExp.ID, 10)
	if expMsgs[0].Widgets[0].ActionState.Status != uidsl.WidgetActionStatusExpired {
		t.Fatalf("expected swept widget status=expired, got %+v", expMsgs[0].Widgets[0].ActionState)
	}
	keepMsgs, _ := eng.store.ListMessagesByTopic("general", topKeep.ID, 10)
	if keepMsgs[0].Widgets[0].ActionState.Status != uidsl.WidgetActionStatusOpen {
		t.Fatalf("expected ttl_minutes=0 widget to stay open, got %+v", keepMsgs[0].Widgets[0].ActionState)
	}
	_ = waitForDiscordPatch(t, disc.patchCh, 5*time.Second, func(p recordedDiscordPatch) bool {
		b, _ := json.Marshal(p.Payload)
		return strings.Contains(string(b), "Expired")
	})
	_ = waitForAssistantStreamEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "message.updated" {
			return false
		}
		m, _ := ev.Data.(map[string]any)
		return m != nil && m["id"] == expMsgs[0].ID
	})

	// Overdue click BEFORE sweep self-heals to expired + returns 409 without enqueueing.
	overdueWidget := WidgetPayload{
		Kind: "choices",
		Data: map[string]any{"choices": []any{map[string]any{"label": "Late", "value": "late"}}},
	}
	applyWidgetActionTTLArg(&overdueWidget, map[string]any{"ttl_minutes": 5}, getNow())
	_ = eng.finishTurnSuccess(t.Context(), cfg, *ch, "m", "Click late", StreamUsage{}, []WidgetPayload{overdueWidget}, turnOptions{TopicID: topClick.ID})
	lateMsgs, _ := eng.store.ListMessagesByTopic("general", topClick.ID, 10)
	lateMsgID := lateMsgs[0].ID

	curNowNano.Store(getNow().Add(6 * time.Minute).UnixNano())
	_, _, err := eng.EnqueueUserMessageWithTopic("general", "late", UserMessageOptions{
		Source: "web",
		WidgetAction: &WidgetActionSelection{
			MessageID:   lateMsgID,
			WidgetIndex: 0,
			Label:       "Late",
		},
	})
	var aErr *AssistantError
	if !errors.As(err, &aErr) || aErr.HTTPStatus() != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for overdue widget click, got %v", err)
	}
	reloaded, _ := eng.store.GetMessageByID(lateMsgID)
	if reloaded.Widgets[0].ActionState.Status != uidsl.WidgetActionStatusExpired {
		t.Fatalf("expected overdue click to persist expired state, got %+v", reloaded.Widgets[0].ActionState)
	}
}
