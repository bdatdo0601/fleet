package assistant

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadReceiptStoreAndFiltering(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(filepath.Join(t.TempDir(), "assistant.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// Channel watermark advances monotonically and never regresses.
	n, keys, err := st.RecordReadReceipts(ReadReceiptInput{
		Source:        "web",
		ChannelID:     "general",
		UpToMessageID: 12,
		MessageIDs:    []int64{10, 12, 15, 15, -1, 0},
		ApprovalIDs:   []string{"apr-1", "apr-1", " "},
		OutboxIDs:     []int64{7, 7, 0},
	})
	if err != nil {
		t.Fatalf("RecordReadReceipts failed: %v", err)
	}
	if n != 6 || len(keys) != 6 {
		t.Fatalf("expected 6 recorded receipts, got n=%d keys=%v", n, keys)
	}
	if !st.IsMessageRead("general", 1) || !st.IsMessageRead("general", 12) || !st.IsMessageRead("general", 15) {
		t.Fatal("expected messages 1, 12, 15 to be marked read")
	}
	if st.IsMessageRead("general", 13) || st.IsMessageRead("general", 16) || st.IsMessageRead("fleet-ops", 12) {
		t.Fatal("unexpected message marked read outside watermark/channel")
	}
	if !st.IsApprovalRead("apr-1") || st.IsApprovalRead("apr-2") {
		t.Fatal("unexpected approval read state")
	}
	if !st.IsOutboxRead(7) || st.IsOutboxRead(8) {
		t.Fatal("unexpected outbox read state")
	}

	// Lower watermark must not regress existing channel watermark.
	if _, _, err := st.RecordReadReceipts(ReadReceiptInput{
		ChannelID:     "general",
		UpToMessageID: 5,
	}); err != nil {
		t.Fatal(err)
	}
	if !st.IsMessageRead("general", 12) {
		t.Fatal("expected channel watermark not to regress from 12 to 5")
	}

	// Higher watermark advances cleanly.
	if _, _, err := st.RecordReadReceipts(ReadReceiptInput{
		ChannelID:     "general",
		UpToMessageID: 20,
	}); err != nil {
		t.Fatal(err)
	}
	if !st.IsMessageRead("general", 20) {
		t.Fatal("expected channel watermark to advance to 20")
	}

	all, err := st.ListReadReceipts("", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 6 {
		t.Fatalf("expected 6 listed receipts, got %d", len(all))
	}
	if _, _, err := st.RecordReadReceipts(ReadReceiptInput{
		ChannelID:   "fleet-ops",
		ApprovalIDs: []string{"apr-ops"},
	}); err != nil {
		t.Fatal(err)
	}
	opsOnly, err := st.ListReadReceipts("fleet-ops", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(opsOnly) != 1 || opsOnly[0].ItemID != "apr-ops" {
		t.Fatalf("expected only apr-ops for fleet-ops filter, got %+v", opsOnly)
	}
}

func TestReadReceiptSuppressesHostApprovalOnDiscordAndNotifier(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)
	eng.readReceiptGraceOverride = 250 * time.Millisecond

	var webhookCalls atomic.Int32
	eng.notifyMu.Lock()
	eng.notifier = testNotifier(func(_ context.Context, _ Notification) error {
		webhookCalls.Add(1)
		return nil
	})
	eng.notifyMu.Unlock()

	cfg.Notifications.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)
	eng.RecordWebPresenceDetail(true, true, "chat", "general", "")

	// Simulate user actively viewing Fleet Console and acknowledging the approval within the grace window.
	go func() {
		deadline := time.After(3 * time.Second)
		for {
			select {
			case ev := <-sub:
				if ev.Type == "approval" {
					apr, ok := ev.Data.(Approval)
					if ok && apr.ID != "" {
						_, _ = eng.RecordReadReceipt(ReadReceiptInput{
							Source:      "web",
							ChannelID:   apr.ChannelID,
							ApprovalIDs: []string{apr.ID},
						})
						return
					}
				}
			case <-deadline:
				return
			}
		}
	}()

	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	err = eng.pauseForApproval(t.Context(), *ch, DefaultChatModel, StreamUsage{}, nil, &approvalRequiredError{
		ToolName:  "host_write_file",
		Summary:   "Write host file notes:status.md",
		RiskLevel: "host_write",
		ArgsJSON:  `{"mount":"notes","path":"status.md","content":"ok"}`,
	}, turnOptions{TriggerSource: "web"})
	if err != nil {
		t.Fatal(err)
	}

	// Wait past grace window and confirm neither Discord #pings nor fallback Notifier fired.
	select {
	case p := <-disc.postCh:
		t.Fatalf("expected no Discord post when user saw approval in Web Console, got %+v", p)
	case <-time.After(350 * time.Millisecond):
	}
	if webhookCalls.Load() != 0 {
		t.Fatalf("expected 0 fallback Notifier calls, got %d", webhookCalls.Load())
	}

	// Also confirm direct dispatchNotification gate blocks already-read approval.
	aprs, err := eng.store.ListApprovals("pending", 5)
	if err != nil || len(aprs) == 0 {
		t.Fatalf("expected pending approval stored, got %+v (%v)", aprs, err)
	}
	if err := eng.dispatchNotification(t.Context(), Notification{
		Category:   "approval",
		ChannelID:  "general",
		ApprovalID: aprs[0].ID,
		MessageID:  aprs[0].MessageID,
		Priority:   "urgent",
		Title:      "Approval needed: host_write_file",
		Summary:    aprs[0].Summary,
	}); err != nil {
		t.Fatal(err)
	}
	if webhookCalls.Load() != 0 {
		t.Fatalf("expected dispatchNotification to skip already-read approval, got %d calls", webhookCalls.Load())
	}
}

func TestReadReceiptApprovalImmediateWhenAwayAndSendsAfterGraceTimeout(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)
	cfg.Notifications.Enabled = true
	// Long grace window proves away/different-channel cases do NOT wait.
	eng.readReceiptGraceOverride = 5 * time.Second
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	notifiedCh := make(chan Notification, 4)
	eng.notifyMu.Lock()
	eng.notifier = testNotifier(func(_ context.Context, n Notification) error {
		notifiedCh <- n
		return nil
	})
	eng.notifyMu.Unlock()

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)
	// User is actively viewing a DIFFERENT channel (#fleet-ops).
	eng.RecordWebPresenceDetail(true, true, "chat", "fleet-ops", "")

	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := eng.pauseForApproval(t.Context(), *ch, DefaultChatModel, StreamUsage{}, nil, &approvalRequiredError{
		ToolName:  "host_write_file",
		Summary:   "Write host file while user is on another channel",
		RiskLevel: "host_write",
		ArgsJSON:  `{"mount":"notes","path":"a.md","content":"ok"}`,
	}, turnOptions{TriggerSource: "web"}); err != nil {
		t.Fatal(err)
	}
	var got Notification
	select {
	case got = <-notifiedCh:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("timed out waiting for immediate approval notification when away")
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("expected immediate dispatch when user views another channel, took %s", elapsed)
	}
	if !strings.Contains(got.Title, "host_write_file") {
		t.Fatalf("expected host_write_file approval notification, got %+v", got)
	}

	// Now test active viewer on #general who never acks: dispatches once grace expires.
	eng.readReceiptGraceOverride = 80 * time.Millisecond
	eng.RecordWebPresenceDetail(true, true, "chat", "general", "")
	if err := eng.pauseForApproval(t.Context(), *ch, DefaultChatModel, StreamUsage{}, nil, &approvalRequiredError{
		ToolName:  "host_write_file",
		Summary:   "Write host file while user stepped away",
		RiskLevel: "host_write",
		ArgsJSON:  `{"mount":"notes","path":"b.md","content":"ok"}`,
	}, turnOptions{TriggerSource: "web"}); err != nil {
		t.Fatal(err)
	}
	select {
	case got = <-notifiedCh:
		if !strings.Contains(got.Summary, "stepped away") {
			t.Fatalf("expected stepped away summary, got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for grace-expired approval notification")
	}
}

func TestReadReceiptSuppressesOutboxAndDispatchNotificationGate(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)
	eng.readReceiptGraceOverride = 250 * time.Millisecond

	var mu sync.Mutex
	var delivered []Notification
	eng.notifyMu.Lock()
	eng.notifier = testNotifier(func(_ context.Context, n Notification) error {
		mu.Lock()
		delivered = append(delivered, n)
		mu.Unlock()
		return nil
	})
	eng.notifyMu.Unlock()

	cfg.Notifications.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)
	eng.RecordWebPresenceDetail(true, true, "overview", "", "")

	item, err := eng.store.AddOutbox("general", "urgent", "Deploy finished", "v1.2.3 is live")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(25 * time.Millisecond)
		_, _ = eng.RecordReadReceipt(ReadReceiptInput{
			Source:    "web",
			ChannelID: "general",
			OutboxIDs: []int64{item.ID},
		})
	}()

	eng.dispatchOutboxNotification(t.Context(), item)

	select {
	case p := <-disc.postCh:
		t.Fatalf("expected no Discord post for read outbox item, got %+v", p)
	case <-time.After(100 * time.Millisecond):
	}
	mu.Lock()
	if len(delivered) != 0 {
		t.Fatalf("expected 0 webhook deliveries for read outbox, got %+v", delivered)
	}
	mu.Unlock()

	pending, err := eng.store.ListOutbox(50, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if p.ID == item.ID {
			t.Fatal("expected read outbox item to be marked delivered")
		}
	}

	// Verify channel-agnostic dispatchNotification gate directly for message, outbox, and ApprovalID precedence.
	if _, err := eng.RecordReadReceipt(ReadReceiptInput{
		Source:        "web",
		ChannelID:     "general",
		UpToMessageID: 50,
	}); err != nil {
		t.Fatal(err)
	}
	// MessageID <= 50 is suppressed.
	if err := eng.dispatchNotification(t.Context(), Notification{
		ChannelID: "general",
		MessageID: 50,
		Title:     "Already seen message",
		Summary:   "skip me",
	}); err != nil {
		t.Fatal(err)
	}
	// ApprovalID takes precedence over MessageID <= 50 when approval is unread!
	apr, err := eng.store.CreateApproval(Approval{
		ChannelID: "general",
		MessageID: 10,
		ToolName:  FrontierEscalationTool,
		Summary:   "Escalate model",
		RiskLevel: "model",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.dispatchNotification(t.Context(), Notification{
		Category:   "approval",
		ChannelID:  "general",
		ApprovalID: apr.ID,
		MessageID:  10,
		Title:      "Unread approval",
		Summary:    "must deliver",
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(delivered) != 1 || delivered[0].ApprovalID != apr.ID {
		t.Fatalf("expected 1 delivered notification for unread approval, got %+v", delivered)
	}
	mu.Unlock()
}
