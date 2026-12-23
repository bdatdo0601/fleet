package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func setTestNotifierCapture(t *testing.T, eng *Engine) (*sync.Mutex, *[]Notification) {
	t.Helper()
	var mu sync.Mutex
	var got []Notification
	eng.notifyMu.Lock()
	eng.notifier = testNotifier(func(_ context.Context, n Notification) error {
		mu.Lock()
		got = append(got, n)
		mu.Unlock()
		return nil
	})
	eng.notifyMu.Unlock()
	return &mu, &got
}

func TestOutboxBatchingWindowAndDeduplication(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	mu, delivered := setTestNotifierCapture(t, eng)

	cfg := eng.Config()
	cfg.Notifications.Enabled = true
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Non-urgent outbox_notify holds inside default 5m batch window.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "call_batch_1",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "outbox_notify",
			Arguments: `{"priority":"normal","title":"PR #12 CI failed","body":"lint failed"}`,
		},
	}, &toolExecContext{ChannelID: "work", Source: "chat", Config: cfg}); err != nil {
		t.Fatalf("outbox_notify 1 failed: %v", err)
	}
	if _, err := eng.store.AddOutbox("work", "normal", "  pr #12   CI failed ", "duplicate lint alert"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.AddOutbox("work", "normal", "Staging deploy ready", "approve roll"); err != nil {
		t.Fatal(err)
	}

	items, err := eng.store.ListOutbox(10, true)
	if err != nil || len(items) != 3 {
		t.Fatalf("expected 3 pending outbox items, got %d (err=%v)", len(items), err)
	}
	createdAt, ok := parseMessageTime(items[len(items)-1].CreatedAt)
	if !ok {
		t.Fatalf("failed to parse created_at %q", items[len(items)-1].CreatedAt)
	}

	// Immediate flush at +1m holds inside the 5m batch window.
	if flushed := eng.FlushDeferredOutboxNotifications(t.Context(), createdAt.Add(time.Minute)); flushed != 0 {
		t.Fatalf("expected batch held at +1m, flushed=%d", flushed)
	}
	mu.Lock()
	if len(*delivered) != 0 {
		t.Fatalf("expected 0 pushes inside batch window, got %+v", *delivered)
	}
	mu.Unlock()

	// At +5m, all 3 items coalesce into 1 deduplicated push tagged outbox-batch:work.
	if flushed := eng.FlushDeferredOutboxNotifications(t.Context(), createdAt.Add(5*time.Minute)); flushed != 3 {
		t.Fatalf("expected 3 items flushed at +5m, got %d", flushed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*delivered) != 1 {
		t.Fatalf("expected 1 coalesced push, got %d: %+v", len(*delivered), *delivered)
	}
	n := (*delivered)[0]
	if n.Tag != "outbox-batch:work" {
		t.Fatalf("expected tag outbox-batch:work, got %q", n.Tag)
	}
	if n.Title != "#work: 2 updates" {
		t.Fatalf("expected deduplicated title '#work: 2 updates', got %q", n.Title)
	}
	if !strings.Contains(n.Summary, "(×2)") || !strings.Contains(n.Summary, "Staging deploy ready") {
		t.Fatalf("expected dedupe count and second item in summary, got %q", n.Summary)
	}
	if pending, _ := eng.store.ListOutbox(10, true); len(pending) != 0 {
		t.Fatalf("expected all batched items marked delivered, got %+v", pending)
	}
}

func TestOutboxCrossChannelAndTriageRollupFlattening(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	mu, delivered := setTestNotifierCapture(t, eng)

	cfg := eng.Config()
	cfg.Notifications.Enabled = true
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	eng.emitRolledUpTriageNotifications(t.Context(), cfg, map[string]*triageChannelNotifySummary{
		"work": {
			Titles:   []string{"Slack DM from Alice", "slack dm from alice", "Review PR #44"},
			Decision: NotificationDecision{Action: NotifyActionNotify, Reason: "triage_notify"},
		},
		"ops": {
			Titles:   []string{"Cert renews in 3d"},
			Decision: NotificationDecision{Action: NotifyActionNotify, Reason: "triage_notify"},
		},
	}, time.Now().UTC())

	items, err := eng.store.ListOutbox(10, true)
	if err != nil || len(items) != 2 {
		t.Fatalf("expected 2 queued triage outbox items, got %d (err=%v)", len(items), err)
	}
	for _, it := range items {
		if strings.HasPrefix(it.Title, "Triage Briefing in #") {
			t.Fatalf("expected legacy 'Triage Briefing in #' prefix removed, got %q", it.Title)
		}
		if it.ChannelID == "ops" && it.Title != "Cert renews in 3d" {
			t.Fatalf("expected single triage title preserved directly, got %q", it.Title)
		}
	}

	createdAt, _ := parseMessageTime(items[len(items)-1].CreatedAt)
	if flushed := eng.FlushDeferredOutboxNotifications(t.Context(), createdAt.Add(5*time.Minute)); flushed != 2 {
		t.Fatalf("expected 2 items flushed together, got %d", flushed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*delivered) != 1 {
		t.Fatalf("expected 1 cross-channel push, got %d: %+v", len(*delivered), *delivered)
	}
	n := (*delivered)[0]
	if n.Tag != "outbox-batch:all" || n.Title != "3 assistant updates" {
		t.Fatalf("unexpected cross-channel notification: %+v", n)
	}
	if !strings.Contains(n.Summary, "#ops: Cert renews in 3d") ||
		!strings.Contains(n.Summary, "#work: Slack DM from Alice") ||
		!strings.Contains(n.Summary, "#work: Review PR #44") {
		t.Fatalf("expected flattened triage bullets across channels, got %q", n.Summary)
	}
}

func TestOutboxQuietHoursDeferredBatchFlushesAsOneDigest(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	mu, delivered := setTestNotifierCapture(t, eng)

	cfg := eng.Config()
	cfg.Notifications.Enabled = true
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "23:00"
	cfg.Events.QuietHoursEnd = "07:00"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	night := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	morning := time.Date(2026, 12, 9, 7, 1, 0, 0, time.UTC)

	for _, title := range []string{"Build #1 failed", "Build #2 failed", "Build #3 failed"} {
		it, err := eng.store.AddOutbox("work", "normal", title, "overnight failure")
		if err != nil {
			t.Fatal(err)
		}
		eng.dispatchOutboxNotificationAt(t.Context(), it, night)
	}

	// Morning flush fires immediately without holding an extra 5m batch window.
	if flushed := eng.FlushDeferredOutboxNotifications(t.Context(), morning); flushed != 3 {
		t.Fatalf("expected 3 quiet-hours deferred items flushed immediately at morning, got %d", flushed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*delivered) != 1 {
		t.Fatalf("expected 1 morning digest push, got %d: %+v", len(*delivered), *delivered)
	}
	if (*delivered)[0].Title != "#work: 3 updates" {
		t.Fatalf("unexpected morning digest title: %q", (*delivered)[0].Title)
	}
}

func TestOutboxUrgentAndImmediateWindowBehavior(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	mu, delivered := setTestNotifierCapture(t, eng)

	cfg := eng.Config()
	cfg.Notifications.Enabled = true
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Urgent item bypasses batch window immediately and uses unique outbox:<id> tag.
	res, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "call_urgent_1",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "outbox_notify",
			Arguments: `{"priority":"urgent","title":"API down","body":"503 spike"}`,
		},
	}, &toolExecContext{ChannelID: "ops", Source: "chat", Config: cfg})
	if err != nil {
		t.Fatalf("urgent outbox_notify failed: %v", err)
	}
	var urgentItem OutboxItem
	if err := json.Unmarshal([]byte(res), &urgentItem); err != nil {
		t.Fatalf("unmarshal urgent outbox_notify response: %v (raw=%s)", err, res)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(*delivered)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if len(*delivered) != 1 || (*delivered)[0].Tag != "" {
		if len(*delivered) != 1 {
			mu.Unlock()
			t.Fatalf("expected urgent push delivered immediately, got %+v", *delivered)
		}
		if webPushTag((*delivered)[0]) == "outbox-batch:ops" {
			mu.Unlock()
			t.Fatalf("expected urgent push NOT to use collapsing batch tag, got %+v", (*delivered)[0])
		}
	}
	mu.Unlock()
	if urgentItem.ID > 0 {
		for time.Now().Before(deadline) && !eng.store.IsOutboxDelivered(urgentItem.ID) {
			time.Sleep(10 * time.Millisecond)
		}
		if !eng.store.IsOutboxDelivered(urgentItem.ID) {
			t.Fatal("expected urgent item marked delivered")
		}
	}

	// With outbox_batch_minutes = 0, a multi-channel triage sweep still coalesces into 1 immediate push.
	zero := 0
	cfg.Notifications.OutboxBatchMinutes = &zero
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.emitRolledUpTriageNotifications(t.Context(), eng.Config(), map[string]*triageChannelNotifySummary{
		"a": {Titles: []string{"Alpha"}, Decision: NotificationDecision{Action: NotifyActionNotify}},
		"b": {Titles: []string{"Beta"}, Decision: NotificationDecision{Action: NotifyActionNotify}},
	}, time.Now().UTC())

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(*delivered)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*delivered) != 2 {
		t.Fatalf("expected 1 extra coalesced push for batch_minutes=0 triage sweep, got total %d: %+v", len(*delivered), *delivered)
	}
	if (*delivered)[1].Title != "2 assistant updates" || (*delivered)[1].Tag != "outbox-batch:all" {
		t.Fatalf("unexpected immediate sweep push: %+v", (*delivered)[1])
	}
}

func TestOutboxFiltersLowPriorityAndReadItems(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	mu, delivered := setTestNotifierCapture(t, eng)

	zero := 0
	cfg := eng.Config()
	cfg.Notifications.Enabled = true
	cfg.Notifications.MinPriority = "normal"
	cfg.Notifications.OutboxBatchMinutes = &zero
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	lowItem, err := eng.store.AddOutbox("general", "low", "FYI note", "low priority")
	if err != nil {
		t.Fatal(err)
	}
	readItem, err := eng.store.AddOutbox("general", "normal", "Already seen", "read in web")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RecordReadReceipt(ReadReceiptInput{
		Source:    "web",
		ChannelID: "general",
		OutboxIDs: []int64{readItem.ID},
	}); err != nil {
		t.Fatal(err)
	}

	if flushed := eng.FlushDeferredOutboxNotifications(t.Context(), time.Now().UTC()); flushed != 0 {
		t.Fatalf("expected 0 pushes for low and already-read items, got %d", flushed)
	}
	mu.Lock()
	if len(*delivered) != 0 {
		t.Fatalf("expected no notifications dispatched, got %+v", *delivered)
	}
	mu.Unlock()
	if !eng.store.IsOutboxDelivered(lowItem.ID) || !eng.store.IsOutboxDelivered(readItem.ID) {
		t.Fatal("expected filtered low-priority and read items marked delivered")
	}
}

func TestOutboxBatchMinutesConfigAndAlertsTool(t *testing.T) {
	t.Parallel()
	if got := normalizeNotificationsConfig(NotificationsConfig{}); got.OutboxBatchMinutes == nil || *got.OutboxBatchMinutes != DefaultOutboxBatchMinutes {
		t.Fatalf("expected nil normalized to %d, got %v", DefaultOutboxBatchMinutes, got.OutboxBatchMinutes)
	}
	zero := 0
	if got := normalizeNotificationsConfig(NotificationsConfig{OutboxBatchMinutes: &zero}); got.OutboxBatchMinutes == nil || *got.OutboxBatchMinutes != 0 {
		t.Fatalf("expected 0 preserved, got %v", got.OutboxBatchMinutes)
	}
	high := 999
	if got := normalizeNotificationsConfig(NotificationsConfig{OutboxBatchMinutes: &high}); got.OutboxBatchMinutes == nil || *got.OutboxBatchMinutes != MaxOutboxBatchMinutes {
		t.Fatalf("expected 999 clamped to %d, got %v", MaxOutboxBatchMinutes, got.OutboxBatchMinutes)
	}

	eng := openInboxTestEngine(t, &fakeDeps{})
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat"}

	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":               "set_global",
		"outbox_batch_minutes": 12,
	}, "", chatCtx); err != nil {
		t.Fatalf("set_global outbox_batch_minutes=12 failed: %v", err)
	}
	got, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{"action": "get"}, "", chatCtx)
	if err != nil {
		t.Fatalf("get alerts config failed: %v", err)
	}
	notifs := got.(map[string]any)["notifications"].(map[string]any)
	if notifs["outbox_batch_minutes"] != 12 {
		t.Fatalf("expected outbox_batch_minutes=12 from get, got %+v", notifs)
	}

	// Explicit 0 must be accepted and persisted.
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":               "set_global",
		"outbox_batch_minutes": 0,
	}, "", chatCtx); err != nil {
		t.Fatalf("set_global outbox_batch_minutes=0 failed: %v", err)
	}
	if eff := effectiveOutboxBatchWindow(eng.Config().Notifications); eff != 0 {
		t.Fatalf("expected effective batch window 0 after explicit 0 patch, got %v", eff)
	}
}
