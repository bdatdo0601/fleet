package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	webPresenceTTLSeconds = 90
	defaultReceiptLimit   = 100
	maxReceiptLimit       = 500
)

// ReadReceipt records that a user viewed or acted on a Fleet assistant item.
type ReadReceipt struct {
	Kind      string `json:"kind"`
	ItemID    string `json:"item_id"`
	ChannelID string `json:"channel_id,omitempty"`
	MessageID int64  `json:"message_id,omitempty"`
	Source    string `json:"source"`
	ReadAt    string `json:"read_at"`
}

// ReadReceiptInput batches read acknowledgements from Fleet Console or external channels.
type ReadReceiptInput struct {
	Source        string   `json:"source,omitempty"`
	ChannelID     string   `json:"channel_id,omitempty"`
	TopicID       string   `json:"topic_id,omitempty"`
	UpToMessageID int64    `json:"up_to_message_id,omitempty"`
	MessageIDs    []int64  `json:"message_ids,omitempty"`
	ApprovalIDs   []string `json:"approval_ids,omitempty"`
	OutboxIDs     []int64  `json:"outbox_ids,omitempty"`
	DigestIDs     []string `json:"digest_ids,omitempty"`
}

func receiptKey(kind, itemID string) string {
	return kind + ":" + itemID
}

func normalizeReceiptSource(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "web"
	}
	return s
}

func dedupePositiveInt64s(in []int64) []int64 {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[int64]struct{}, len(in))
	out := make([]int64, 0, len(in))
	for _, v := range in {
		if v <= 0 {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func dedupeNonEmptyStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// RecordReadReceipts persists channel watermarks and item-level read receipts in one transaction.
func (s *Store) RecordReadReceipts(in ReadReceiptInput) (int, []string, error) {
	if s == nil || s.db == nil {
		return 0, nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	source := normalizeReceiptSource(in.Source)
	channelID := strings.TrimSpace(in.ChannelID)
	msgIDs := dedupePositiveInt64s(in.MessageIDs)
	aprIDs := dedupeNonEmptyStrings(in.ApprovalIDs)
	outboxIDs := dedupePositiveInt64s(in.OutboxIDs)
	digestIDs := dedupeNonEmptyStrings(in.DigestIDs)
	hasChannelMark := channelID != "" && in.UpToMessageID > 0
	if !hasChannelMark && len(msgIDs) == 0 && len(aprIDs) == 0 && len(outboxIDs) == 0 && len(digestIDs) == 0 {
		return 0, nil, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := registry.NowISO()
	var keys []string
	recorded := 0

	if hasChannelMark {
		_, err = tx.Exec(
			`INSERT INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('channel', ?, ?, ?, ?, ?)
			 ON CONFLICT(kind, item_id) DO UPDATE SET
			   message_id = CASE WHEN excluded.message_id > assistant_read_receipts.message_id THEN excluded.message_id ELSE assistant_read_receipts.message_id END,
			   source     = CASE WHEN excluded.message_id > assistant_read_receipts.message_id THEN excluded.source ELSE assistant_read_receipts.source END,
			   read_at    = CASE WHEN excluded.message_id > assistant_read_receipts.message_id THEN excluded.read_at ELSE assistant_read_receipts.read_at END`,
			channelID, channelID, in.UpToMessageID, source, now,
		)
		if err != nil {
			return 0, nil, err
		}
		keys = append(keys, receiptKey("channel", channelID))
		recorded++
	}

	for _, id := range msgIDs {
		idStr := strconv.FormatInt(id, 10)
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('message', ?, ?, ?, ?, ?)`,
			idStr, channelID, id, source, now,
		); err != nil {
			return 0, nil, err
		}
		keys = append(keys, receiptKey("message", idStr))
		recorded++
	}

	for _, id := range aprIDs {
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('approval', ?, ?, 0, ?, ?)`,
			id, channelID, source, now,
		); err != nil {
			return 0, nil, err
		}
		keys = append(keys, receiptKey("approval", id))
		recorded++
	}

	for _, id := range outboxIDs {
		idStr := strconv.FormatInt(id, 10)
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('outbox', ?, ?, 0, ?, ?)`,
			idStr, channelID, source, now,
		); err != nil {
			return 0, nil, err
		}
		keys = append(keys, receiptKey("outbox", idStr))
		recorded++
	}

	for _, id := range digestIDs {
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('digest', ?, '', 0, ?, ?)`,
			id, source, now,
		); err != nil {
			return 0, nil, err
		}
		// Preserve updated_at so chronological ledger ordering and cursor pagination remain stable.
		if _, err := tx.Exec(
			`UPDATE assistant_digest_items
			 SET read_at = ?, read_source = ?, status = CASE WHEN status = 'open' THEN 'handled' ELSE status END
			 WHERE id = ? AND read_at = ''`,
			now, source, id,
		); err != nil {
			return 0, nil, err
		}
		keys = append(keys, receiptKey("digest", id))
		recorded++
	}

	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return recorded, keys, nil
}

// IsMessageRead reports whether msgID has an item receipt or falls under channelID's read watermark.
func (s *Store) IsMessageRead(channelID string, msgID int64) bool {
	if s == nil || s.db == nil || msgID <= 0 {
		return false
	}
	cleanCh := strings.TrimSpace(channelID)
	idStr := strconv.FormatInt(msgID, 10)

	s.mu.Lock()
	defer s.mu.Unlock()

	var found int
	var err error
	if cleanCh != "" {
		err = s.db.QueryRow(
			`SELECT 1 FROM assistant_read_receipts
			 WHERE (kind = 'message' AND item_id = ? AND (channel_id = '' OR channel_id = ?))
			    OR (kind = 'channel' AND item_id = ? AND message_id >= ?)
			 LIMIT 1`,
			idStr, cleanCh, cleanCh, msgID,
		).Scan(&found)
	} else {
		err = s.db.QueryRow(
			`SELECT 1 FROM assistant_read_receipts
			 WHERE kind = 'message' AND item_id = ?
			 LIMIT 1`,
			idStr,
		).Scan(&found)
	}
	return err == nil && found == 1
}

// IsApprovalRead reports whether aprID has an explicit approval read receipt.
func (s *Store) IsApprovalRead(aprID string) bool {
	cleanID := strings.TrimSpace(aprID)
	if s == nil || s.db == nil || cleanID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var found int
	err := s.db.QueryRow(
		`SELECT 1 FROM assistant_read_receipts WHERE kind = 'approval' AND item_id = ? LIMIT 1`,
		cleanID,
	).Scan(&found)
	return err == nil && found == 1
}

// IsOutboxRead reports whether outboxID has an explicit outbox read receipt.
func (s *Store) IsOutboxRead(outboxID int64) bool {
	if s == nil || s.db == nil || outboxID <= 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var found int
	err := s.db.QueryRow(
		`SELECT 1 FROM assistant_read_receipts WHERE kind = 'outbox' AND item_id = ? LIMIT 1`,
		strconv.FormatInt(outboxID, 10),
	).Scan(&found)
	return err == nil && found == 1
}

// IsDigestRead reports whether digestID has a read receipt or non-empty read_at timestamp.
func (s *Store) IsDigestRead(digestID string) bool {
	cleanID := strings.TrimSpace(digestID)
	if s == nil || s.db == nil || cleanID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var found int
	err := s.db.QueryRow(
		`SELECT 1 FROM assistant_read_receipts WHERE kind = 'digest' AND item_id = ?
		 UNION ALL
		 SELECT 1 FROM assistant_digest_items WHERE id = ? AND read_at != ''
		 LIMIT 1`,
		cleanID, cleanID,
	).Scan(&found)
	return err == nil && found == 1
}

// ListReadReceipts returns recent persisted read receipts, optionally filtered by channelID.
func (s *Store) ListReadReceipts(channelID string, limit int) ([]ReadReceipt, error) {
	if s == nil || s.db == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if limit <= 0 {
		limit = defaultReceiptLimit
	}
	limit = min(limit, maxReceiptLimit)
	cleanCh := strings.TrimSpace(channelID)

	s.mu.Lock()
	defer s.mu.Unlock()

	var (
		rows *sql.Rows
		err  error
	)
	if cleanCh != "" {
		rows, err = s.db.Query(
			`SELECT kind, item_id, channel_id, message_id, source, read_at
			 FROM assistant_read_receipts
			 WHERE channel_id = ?
			 ORDER BY read_at DESC LIMIT ?`,
			cleanCh, limit,
		)
	} else {
		rows, err = s.db.Query(
			`SELECT kind, item_id, channel_id, message_id, source, read_at
			 FROM assistant_read_receipts
			 ORDER BY read_at DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []ReadReceipt{}
	for rows.Next() {
		var r ReadReceipt
		if err := rows.Scan(&r.Kind, &r.ItemID, &r.ChannelID, &r.MessageID, &r.Source, &r.ReadAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecordReadReceipt persists read acknowledgements and wakes any waiting notification dispatchers.
func (e *Engine) RecordReadReceipt(in ReadReceiptInput) (int, error) {
	if e == nil || e.store == nil {
		return 0, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	recorded, keys, err := e.store.RecordReadReceipts(in)
	if err != nil {
		return 0, err
	}
	e.signalReceiptKeys(keys...)
	if digestIDs := dedupeNonEmptyStrings(in.DigestIDs); len(digestIDs) > 0 && recorded > 0 {
		openCount := e.store.CountOpenDigestItems()
		e.publishEvent(StreamEvent{
			Type: "digest_updated",
			Data: map[string]any{"action": "read", "ids": digestIDs, "open_count": openCount},
		})
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "digest", "action": "read", "open_count": openCount},
		})
	}
	return recorded, nil
}

// ListReadReceipts returns recent persisted read receipts from the engine store.
func (e *Engine) ListReadReceipts(channelID string, limit int) ([]ReadReceipt, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	return e.store.ListReadReceipts(channelID, limit)
}

// IsMessageRead reports whether msgID in channelID has already been marked read.
func (e *Engine) IsMessageRead(channelID string, msgID int64) bool {
	if e == nil || e.store == nil {
		return false
	}
	return e.store.IsMessageRead(channelID, msgID)
}

// IsApprovalReadOrDecided reports whether an approval has a read receipt or is no longer pending.
func (e *Engine) IsApprovalReadOrDecided(aprID string) bool {
	cleanID := strings.TrimSpace(aprID)
	if e == nil || e.store == nil || cleanID == "" {
		return false
	}
	if e.store.IsApprovalRead(cleanID) {
		return true
	}
	apr, err := e.store.GetApproval(cleanID)
	if err != nil {
		return false
	}
	return apr != nil && apr.Status != "pending"
}

// IsOutboxRead reports whether an outbox alert has already been marked read.
func (e *Engine) IsOutboxRead(outboxID int64) bool {
	if e == nil || e.store == nil {
		return false
	}
	return e.store.IsOutboxRead(outboxID)
}

// IsNotificationRead reports whether a Notification references an already-read or decided item.
func (e *Engine) IsNotificationRead(n Notification) bool {
	if e == nil || e.store == nil {
		return false
	}
	if strings.TrimSpace(n.ApprovalID) != "" {
		return e.IsApprovalReadOrDecided(n.ApprovalID)
	}
	if n.OutboxID > 0 && e.IsOutboxRead(n.OutboxID) {
		return true
	}
	if n.MessageID > 0 && e.IsMessageRead(n.ChannelID, n.MessageID) {
		return true
	}
	return false
}

func (e *Engine) readReceiptGraceDuration(cfg Config) time.Duration {
	if cfg.Events.Alerting.ReadReceiptGraceSeconds != nil && *cfg.Events.Alerting.ReadReceiptGraceSeconds == 0 {
		return 0
	}
	if e != nil && e.readReceiptGraceOverride > 0 {
		return e.readReceiptGraceOverride
	}
	sec := DefaultReadReceiptGraceSeconds
	if cfg.Events.Alerting.ReadReceiptGraceSeconds != nil {
		sec = *cfg.Events.Alerting.ReadReceiptGraceSeconds
	}
	if sec <= 0 {
		return 0
	}
	return time.Duration(min(sec, MaxReadReceiptGraceSeconds)) * time.Second
}

func matchesActiveChatTarget(route, visCh, visTop, channelID, topicID string) bool {
	if route != "" && route != "chat" {
		return false
	}
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	if visCh != "" && cleanCh != "" && visCh != cleanCh {
		return false
	}
	if visTop != "" && cleanTop != "" && visTop != cleanTop {
		return false
	}
	return true
}

func (e *Engine) webPresenceState(now time.Time, surface, channelID, topicID string) (viewingTarget, activeOther bool) {
	if e == nil || !e.hasSubscribers() {
		return false, false
	}
	e.presenceMu.Lock()
	seen := e.webPresenceSeen
	active := e.webPresenceActive
	last := e.webLastVisibleAt
	route := e.webVisibleRoute
	visCh := e.webVisibleChannel
	visTop := e.webVisibleTopic
	e.presenceMu.Unlock()

	if !seen || !active || last.IsZero() || now.Sub(last) > webPresenceTTLSeconds*time.Second {
		return false, false
	}

	switch surface {
	case "message":
		viewingTarget = matchesActiveChatTarget(route, visCh, visTop, channelID, topicID)
	case "approval", "outbox":
		viewingTarget = route == "inbox" || matchesActiveChatTarget(route, visCh, visTop, channelID, topicID)
	default:
		return false, false
	}
	return viewingTarget, !viewingTarget
}

func (e *Engine) hasActiveReceiptClient(now time.Time, surface, channelID, topicID string) bool {
	viewingTarget, activeOther := e.webPresenceState(now, surface, channelID, topicID)
	if surface == "outbox" {
		return viewingTarget || activeOther
	}
	return viewingTarget
}

func (e *Engine) registerReceiptWaiter(ch chan struct{}, keys ...string) {
	e.receiptMu.Lock()
	if e.receiptWaiters == nil {
		e.receiptWaiters = make(map[string][]chan struct{})
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		e.receiptWaiters[k] = append(e.receiptWaiters[k], ch)
	}
	e.receiptMu.Unlock()
}

func (e *Engine) unregisterReceiptWaiter(ch chan struct{}, keys ...string) {
	e.receiptMu.Lock()
	for _, k := range keys {
		list := e.receiptWaiters[k]
		if len(list) == 0 {
			continue
		}
		kept := list[:0]
		for _, w := range list {
			if w != ch {
				kept = append(kept, w)
			}
		}
		if len(kept) == 0 {
			delete(e.receiptWaiters, k)
		} else {
			e.receiptWaiters[k] = kept
		}
	}
	e.receiptMu.Unlock()
}

func (e *Engine) signalReceiptKeys(keys ...string) {
	if e == nil || len(keys) == 0 {
		return
	}
	e.receiptMu.Lock()
	var waiters []chan struct{}
	for _, k := range keys {
		waiters = append(waiters, e.receiptWaiters[k]...)
	}
	e.receiptMu.Unlock()
	for _, ch := range waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) waitForReceiptKeys(ctx context.Context, grace time.Duration, checkFn func() bool, keys ...string) bool {
	if checkFn() {
		return true
	}
	if e == nil || grace <= 0 {
		return false
	}
	sig := make(chan struct{}, 1)
	e.registerReceiptWaiter(sig, keys...)
	defer e.unregisterReceiptWaiter(sig, keys...)
	if checkFn() {
		return true
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return checkFn()
		case <-timer.C:
			return checkFn()
		case <-sig:
			if checkFn() {
				return true
			}
		}
	}
}

func (e *Engine) waitForMessageReadReceipt(ctx context.Context, cfg Config, channelID, topicID string, msgID int64) bool {
	if e == nil || msgID <= 0 {
		return false
	}
	if e.IsMessageRead(channelID, msgID) {
		return true
	}
	if !e.hasActiveReceiptClient(time.Now(), "message", channelID, topicID) {
		return false
	}
	grace := e.readReceiptGraceDuration(cfg)
	keys := []string{receiptKey("message", strconv.FormatInt(msgID, 10))}
	if cleanCh := strings.TrimSpace(channelID); cleanCh != "" {
		keys = append(keys, receiptKey("channel", cleanCh))
	}
	return e.waitForReceiptKeys(ctx, grace, func() bool {
		return e.IsMessageRead(channelID, msgID)
	}, keys...)
}

func (e *Engine) waitForApprovalReadReceipt(ctx context.Context, cfg Config, apr Approval) bool {
	if e == nil || strings.TrimSpace(apr.ID) == "" {
		return false
	}
	if e.IsApprovalReadOrDecided(apr.ID) {
		return true
	}
	if !e.hasActiveReceiptClient(time.Now(), "approval", apr.ChannelID, apr.TopicID) {
		return false
	}
	grace := e.readReceiptGraceDuration(cfg)
	key := receiptKey("approval", strings.TrimSpace(apr.ID))
	return e.waitForReceiptKeys(ctx, grace, func() bool {
		return e.IsApprovalReadOrDecided(apr.ID)
	}, key)
}

func (e *Engine) waitForOutboxReadReceipt(ctx context.Context, cfg Config, item OutboxItem) bool {
	if e == nil || item.ID <= 0 {
		return false
	}
	if e.IsOutboxRead(item.ID) {
		return true
	}
	if !e.hasActiveReceiptClient(time.Now(), "outbox", item.ChannelID, "") {
		return false
	}
	grace := e.readReceiptGraceDuration(cfg)
	key := receiptKey("outbox", strconv.FormatInt(item.ID, 10))
	return e.waitForReceiptKeys(ctx, grace, func() bool {
		return e.IsOutboxRead(item.ID)
	}, key)
}

func (e *Engine) suppressTurnPingIfRead(
	ctx context.Context,
	cfg Config,
	channelID string,
	opts turnOptions,
	assistantMsgID int64,
	mirrorAllowed bool,
	dec *discordDeliveryDecision,
) {
	if e == nil || dec == nil {
		return
	}
	wouldNotify := dec.Notify || (mirrorAllowed && !dec.SilentMirror)
	if !wouldNotify || opts.TriggerSource == "discord" || assistantMsgID <= 0 {
		return
	}
	if e.waitForMessageReadReceipt(ctx, cfg, channelID, opts.TopicID, assistantMsgID) {
		dec.Notify = false
		dec.MentionUser = false
		dec.SilentMirror = true
	}
}

func (e *Engine) recordImplicitEnqueueReadReceipt(channelID, topicID, source string, replyToID, msgID int64) {
	if e == nil || source == "escalation" || source == "timer" || source == "heartbeat" || source == "event_digest" {
		return
	}
	receiptIn := ReadReceiptInput{
		Source:    source,
		ChannelID: channelID,
		TopicID:   topicID,
	}
	if replyToID > 0 {
		receiptIn.MessageIDs = []int64{replyToID}
	} else if topicID == "" && msgID > 1 {
		receiptIn.UpToMessageID = msgID - 1
	}
	if receiptIn.UpToMessageID > 0 || len(receiptIn.MessageIDs) > 0 {
		_, _ = e.RecordReadReceipt(receiptIn)
	}
}

func (e *Engine) dispatchApprovalNotification(ctx context.Context, ch Channel, apr Approval, triggerSource string, allowWebhookFallback bool) {
	if e == nil || e.IsApprovalReadOrDecided(apr.ID) {
		return
	}
	cfg := e.Config()
	timeout := e.readReceiptGraceDuration(cfg) + 15*time.Second
	e.spawnBG(ctx, timeout, func(nCtx context.Context) {
		liveCfg := e.Config()
		if e.IsApprovalReadOrDecided(apr.ID) {
			return
		}
		if triggerSource != "discord" && e.waitForApprovalReadReceipt(nCtx, liveCfg, apr) {
			return
		}
		if e.IsApprovalReadOrDecided(apr.ID) {
			return
		}
		now := time.Now()
		pol := effectiveChannelAlertPolicy(liveCfg.Events.Alerting, ch.ID)
		viewingTarget, activeOther := e.webPresenceState(now, "approval", apr.ChannelID, apr.TopicID)
		dec := evaluateNotificationFlowchart(NotificationEvalInput{
			Kind:             NotifyKindApproval,
			ChannelID:        ch.ID,
			TriggerSource:    triggerSource,
			Priority:         "urgent",
			Actionable:       true,
			TimeSensitive:    true,
			Urgent:           true,
			ExplicitOptIn:    true,
			HasDiscordCh:     resolveDiscordTargetChannelID(liveCfg.Discord, ch.ID, true) != "",
			WebViewingTarget: viewingTarget,
			WebActiveOther:   activeOther,
			QuietHours:       inQuietHours(liveCfg.Events, now),
			ChannelPolicy:    pol,
			Now:              now,
			BaseReason:       "approval",
		}, liveCfg.Discord.AuthorizedUserID)
		if dec.Action == NotifyActionDrop {
			return
		}
		sentInteractive := dec.PostToDiscord && e.sendApprovalToDiscord(nCtx, liveCfg, ch, apr, dec.Silent, dec.MentionUser)
		if !sentInteractive && allowWebhookFallback && liveCfg.Notifications.Enabled && (liveCfg.Notifications.NotifyApprovals == nil || *liveCfg.Notifications.NotifyApprovals) {
			fields := []NotificationField{
				{Name: "Channel", Value: "#" + cmp.Or(ch.ID, "general"), Inline: true},
				{Name: "Risk", Value: apr.RiskLevel, Inline: true},
			}
			if apr.ToolName == "host_exec" {
				if meta, ok := extractHostExecApprovalMeta(apr.ArgsJSON); ok {
					perm := "read-only"
					if meta.Writable {
						perm = "writable"
					}
					fields = append(fields, NotificationField{
						Name:   "Host Exec",
						Value:  fmt.Sprintf("%s · %s · %s", cmp.Or(meta.Tier, "tier1"), perm, cmp.Or(meta.Mount, meta.WorkDir, "default")),
						Inline: true,
					})
					if meta.Purpose != "" {
						fields = append(fields, NotificationField{Name: "Purpose", Value: meta.Purpose, Inline: false})
					}
					if meta.CommandPreview != "" {
						fields = append(fields, NotificationField{Name: "Command", Value: meta.CommandPreview, Inline: false})
					}
				}
			}
			_ = e.dispatchNotification(nCtx, Notification{
				Category:   "approval",
				ChannelID:  ch.ID,
				TopicID:    apr.TopicID,
				MessageID:  apr.MessageID,
				ApprovalID: apr.ID,
				Priority:   "urgent",
				Title:      "Approval needed: " + apr.ToolName,
				Summary:    apr.Summary,
				Silent:     dec.Silent,
				Fields:     fields,
			})
		}
	})
}
