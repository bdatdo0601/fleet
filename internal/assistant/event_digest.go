package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	DigestStatusUnread    = "unread"
	DigestStatusRead      = "read"
	DigestStatusDismissed = "dismissed"
	DigestStatusEscalated = "escalated"
	DigestStatusHandled   = "handled"
	DigestStatusNoise     = "noise"

	digestRetentionDays      = 90
	digestNoiseRetentionDays = 14
)

// DigestItem represents a coalesced background digest ledger entry surfaced in the Inbox modal for user review or escalation.
type DigestItem struct {
	ID                    string              `json:"id"`
	Category              string              `json:"category"`
	SuggestedChannel      string              `json:"suggested_channel"`
	Subject               string              `json:"subject,omitempty"`
	Title                 string              `json:"title"`
	Summary               string              `json:"summary,omitempty"`
	Bullets               []string            `json:"bullets,omitempty"`
	EventIDs              []int64             `json:"event_ids,omitempty"`
	EventCount            int                 `json:"event_count"`
	SessionID             string              `json:"session_id,omitempty"`
	Repo                  string              `json:"repo,omitempty"`
	Severity              string              `json:"severity"`
	Status                string              `json:"status"`
	ReadAt                string              `json:"read_at,omitempty"`
	ReadSource            string              `json:"read_source,omitempty"`
	EscalatedChannel      string              `json:"escalated_channel,omitempty"`
	EscalatedTopicID      string              `json:"escalated_topic_id,omitempty"`
	EscalatedInboxID      int64               `json:"escalated_inbox_id,omitempty"`
	DispositionReason     string              `json:"disposition_reason,omitempty"`
	Trusted               *bool               `json:"trusted,omitempty"`
	ReviewedEventCount    int                 `json:"reviewed_event_count,omitempty"`
	LastReviewedAt        string              `json:"last_reviewed_at,omitempty"`
	HoldUntil             string              `json:"hold_until,omitempty"`
	TriageNote            string              `json:"triage_note,omitempty"`
	BriefingMessageID     int64               `json:"briefing_message_id,omitempty"`
	Bindings              []TopicBinding      `json:"bindings,omitempty"`
	UntrustedEvents       []UntrustedEventRef `json:"untrusted_events,omitempty"`
	TriageTier            string              `json:"triage_tier,omitempty"`
	FirstUnreviewedAt     string              `json:"first_unreviewed_at,omitempty"`
	SettleUntil           string              `json:"settle_until,omitempty"`
	SettleDebounceSeconds int                 `json:"-"`
	SettleMaxWaitSeconds  int                 `json:"-"`
	CreatedAt             string              `json:"created_at"`
	UpdatedAt             string              `json:"updated_at"`
}

// IsTrusted reports whether all events coalesced into this digest item came from trusted sources.
func (d DigestItem) IsTrusted() bool {
	return d.Trusted == nil || *d.Trusted
}

// DigestListOptions configures cursor-paginated queries over the digest ledger.
type DigestListOptions struct {
	Status   string
	Category string
	Channel  string
	Before   string
	Limit    int
}

// DigestPage represents a paginated slice of the digest ledger along with status totals.
type DigestPage struct {
	Items          []DigestItem `json:"items"`
	NextCursor     string       `json:"next_cursor,omitempty"`
	HasMore        bool         `json:"has_more"`
	UnreadCount    int          `json:"unread_count"`
	ReadCount      int          `json:"read_count"`
	EscalatedCount int          `json:"escalated_count"`
	HandledCount   int          `json:"handled_count"`
	NoiseCount     int          `json:"noise_count"`
}

const digestSelectCols = `id, category, suggested_channel, subject, title, summary, bullets_json, event_ids_json,
	event_count, session_id, repo, severity, status, read_at, read_source, escalated_channel, escalated_topic_id, escalated_inbox_id, disposition_reason,
	trusted, reviewed_event_count, last_reviewed_at, hold_until, triage_note, briefing_message_id, bindings_json, untrusted_events_json,
	triage_tier, first_unreviewed_at, settle_until, created_at, updated_at`

func scanDigestItem(scanner interface{ Scan(...any) error }) (DigestItem, error) {
	var d DigestItem
	var bulletsJSON, eventIDsJSON, bindingsJSON, untrustedEvJSON string
	var trustedInt int
	if err := scanner.Scan(
		&d.ID, &d.Category, &d.SuggestedChannel, &d.Subject, &d.Title, &d.Summary,
		&bulletsJSON, &eventIDsJSON, &d.EventCount, &d.SessionID, &d.Repo, &d.Severity,
		&d.Status, &d.ReadAt, &d.ReadSource, &d.EscalatedChannel, &d.EscalatedTopicID,
		&d.EscalatedInboxID, &d.DispositionReason,
		&trustedInt, &d.ReviewedEventCount, &d.LastReviewedAt, &d.HoldUntil, &d.TriageNote, &d.BriefingMessageID, &bindingsJSON, &untrustedEvJSON,
		&d.TriageTier, &d.FirstUnreviewedAt, &d.SettleUntil, &d.CreatedAt, &d.UpdatedAt,
	); err != nil {
		return DigestItem{}, err
	}
	trusted := trustedInt != 0
	d.Trusted = &trusted
	if strings.TrimSpace(bulletsJSON) != "" {
		_ = json.Unmarshal([]byte(bulletsJSON), &d.Bullets)
	}
	if strings.TrimSpace(eventIDsJSON) != "" {
		_ = json.Unmarshal([]byte(eventIDsJSON), &d.EventIDs)
	}
	if strings.TrimSpace(bindingsJSON) != "" {
		_ = json.Unmarshal([]byte(bindingsJSON), &d.Bindings)
	}
	d.UntrustedEvents = unmarshalUntrustedEventsJSON(untrustedEvJSON)
	return d, nil
}

func mergeDigestBindings(existing, added []TopicBinding) []TopicBinding {
	if len(existing) == 0 && len(added) == 0 {
		return nil
	}
	byKey := make(map[string]TopicBinding, len(existing)+len(added))
	var order []string
	for _, list := range [][]TopicBinding{existing, added} {
		for _, b := range list {
			prov := strings.ToLower(strings.TrimSpace(b.Provider))
			acct := strings.ToLower(strings.TrimSpace(b.Account))
			ch := strings.TrimSpace(b.ChannelID)
			th := strings.TrimSpace(b.ThreadTS)
			if prov == "" && ch == "" {
				continue
			}
			k := prov + "|" + acct + "|" + strings.ToLower(ch) + "|" + th
			if cur, ok := byKey[k]; ok {
				cur.ChannelType = cmp.Or(b.ChannelType, cur.ChannelType)
				cur.RootTS = cmp.Or(b.RootTS, cur.RootTS)
				cur.LastTS = cmp.Or(b.LastTS, cur.LastTS)
				cur.Subject = cmp.Or(b.Subject, cur.Subject)
				cur.ReadTool = cmp.Or(b.ReadTool, cur.ReadTool)
				byKey[k] = cur
				continue
			}
			byKey[k] = b
			order = append(order, k)
		}
	}
	out := make([]TopicBinding, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	return out
}

func boolToSQLInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func mergeDigestEventIDs(a, b []int64) []int64 {
	seen := make(map[int64]bool, len(a)+len(b))
	out := make([]int64, 0, len(a)+len(b))
	for _, list := range [][]int64{a, b} {
		for _, id := range list {
			if id > 0 && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	if len(out) > 40 {
		out = out[len(out)-40:]
	}
	return out
}

func mergeDigestBullets(existing, added []string) []string {
	seen := make(map[string]bool, len(existing)+len(added))
	out := make([]string, 0, 5)
	for _, list := range [][]string{added, existing} {
		for _, raw := range list {
			clean := truncateText(strings.TrimSpace(raw), 220)
			if clean == "" || seen[clean] {
				continue
			}
			seen[clean] = true
			out = append(out, clean)
			if len(out) >= 5 {
				return out
			}
		}
	}
	return out
}

func higherSeverity(a, b string) string {
	if severityRank(b) > severityRank(a) {
		return strings.ToLower(strings.TrimSpace(b))
	}
	return cmp.Or(strings.ToLower(strings.TrimSpace(a)), "info")
}

func normalizeDigestChannel(ch string) string {
	clean := normalizeChannelIDValue(ch)
	if clean == "work" {
		return "work"
	}
	return "general"
}

// UpsertDigestItem inserts a new digest card or coalesces it into an existing unread or noise bucket card for (category, subject).
func (s *Store) UpsertDigestItem(item DigestItem) (DigestItem, error) {
	nowISO := cmp.Or(strings.TrimSpace(item.UpdatedAt), registry.NowISO())
	item.Category = cmp.Or(strings.ToLower(strings.TrimSpace(item.Category)), "other")
	item.SuggestedChannel = normalizeDigestChannel(item.SuggestedChannel)
	item.Subject = truncateText(strings.TrimSpace(item.Subject), 240)
	item.Title = truncateText(cmp.Or(strings.TrimSpace(item.Title), "Event Digest Update"), 160)
	item.Summary = truncateText(strings.TrimSpace(item.Summary), 600)
	item.Severity = cmp.Or(strings.ToLower(strings.TrimSpace(item.Severity)), "info")
	item.SessionID = strings.TrimSpace(item.SessionID)
	item.Repo = strings.TrimSpace(item.Repo)
	item.Status = cmp.Or(strings.ToLower(strings.TrimSpace(item.Status)), DigestStatusUnread)
	item.DispositionReason = truncateText(strings.TrimSpace(item.DispositionReason), 120)
	item.TriageTier = cmp.Or(normalizeTriageTier(item.TriageTier), TriageTierFast)
	if item.Status != DigestStatusUnread && item.ReadAt == "" {
		item.ReadAt = nowISO
	}
	if item.EventCount <= 0 {
		item.EventCount = max(len(item.EventIDs), 1)
	}
	itemTrusted := item.IsTrusted()
	item.Trusted = &itemTrusted

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, merged, mErr := s.tryCoalesceDigestItem(item, itemTrusted, nowISO); mErr != nil {
		return DigestItem{}, mErr
	} else if merged {
		return existing, nil
	}

	if item.ID == "" {
		item.ID = randomHexID("dg")
	}
	item.CreatedAt = cmp.Or(item.CreatedAt, nowISO)
	item.UpdatedAt = nowISO
	if item.Status == DigestStatusUnread {
		item.FirstUnreviewedAt = cmp.Or(strings.TrimSpace(item.FirstUnreviewedAt), nowISO)
		if item.SettleUntil == "" && (item.SettleDebounceSeconds > 0 || item.SettleMaxWaitSeconds > 0) {
			item.SettleUntil = computeSettleUntilISO(item.FirstUnreviewedAt, nowISO, item.SettleDebounceSeconds, item.SettleMaxWaitSeconds)
		}
	}
	bulletsB, _ := json.Marshal(item.Bullets)
	if len(item.Bullets) == 0 {
		bulletsB = []byte("[]")
	}
	idsB, _ := json.Marshal(item.EventIDs)
	if len(item.EventIDs) == 0 {
		idsB = []byte("[]")
	}
	bindingsB, _ := json.Marshal(item.Bindings)
	if len(item.Bindings) == 0 {
		bindingsB = []byte("[]")
	}
	item.UntrustedEvents = NormalizeUntrustedEventRefs(item.UntrustedEvents)
	if _, err := s.db.Exec(
		`INSERT INTO assistant_digest_items(id, category, suggested_channel, subject, title, summary, bullets_json, event_ids_json, event_count, session_id, repo, severity, status, read_at, read_source, escalated_channel, escalated_topic_id, escalated_inbox_id, disposition_reason, trusted, reviewed_event_count, last_reviewed_at, hold_until, triage_note, briefing_message_id, bindings_json, untrusted_events_json, triage_tier, first_unreviewed_at, settle_until, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.Category, item.SuggestedChannel, item.Subject, item.Title, item.Summary,
		string(bulletsB), string(idsB), item.EventCount, item.SessionID, item.Repo, item.Severity,
		item.Status, item.ReadAt, item.ReadSource, item.EscalatedChannel, item.EscalatedTopicID,
		item.EscalatedInboxID, item.DispositionReason, boolToSQLInt(itemTrusted), item.ReviewedEventCount,
		item.LastReviewedAt, item.HoldUntil, item.TriageNote, item.BriefingMessageID, string(bindingsB),
		marshalUntrustedEventsJSON(item.UntrustedEvents), item.TriageTier, item.FirstUnreviewedAt, item.SettleUntil, item.CreatedAt, item.UpdatedAt,
	); err != nil {
		return DigestItem{}, err
	}
	return item, nil
}

// GetDigestItem loads a single digest item by ID.
func (s *Store) GetDigestItem(id string) (*DigestItem, error) {
	return getStoreRowByID(s, id, "digest item", `SELECT `+digestSelectCols+` FROM assistant_digest_items WHERE id = ?`, scanDigestItem)
}

func buildDigestListWhere(opts DigestListOptions) (where []string, args []any) {
	st := strings.ToLower(strings.TrimSpace(opts.Status))
	if st == "" {
		st = DigestStatusUnread
	}
	switch st {
	case DigestStatusUnread:
		where = append(where, "read_at = '' AND status = 'unread'")
	case DigestStatusRead, DigestStatusDismissed:
		where = append(where, "read_at != '' AND status != 'noise'")
	case DigestStatusEscalated:
		where = append(where, "status = 'escalated'")
	case DigestStatusHandled:
		where = append(where, "status = 'handled'")
	case DigestStatusNoise:
		where = append(where, "status = 'noise'")
	case "all":
	default:
		where = append(where, "status = ?")
		args = append(args, st)
	}
	if cat := strings.ToLower(strings.TrimSpace(opts.Category)); cat != "" {
		where = append(where, "category = ?")
		args = append(args, cat)
	}
	if ch := normalizeChannelIDValue(opts.Channel); ch != "" {
		where = append(where, "suggested_channel = ?")
		args = append(args, ch)
	}
	if before := strings.TrimSpace(opts.Before); before != "" {
		if ts, id, ok := strings.Cut(before, "|"); ok && ts != "" && id != "" {
			where = append(where, "(updated_at < ? OR (updated_at = ? AND id < ?))")
			args = append(args, ts, ts, id)
		} else {
			where = append(where, "updated_at < ?")
			args = append(args, before)
		}
	}
	return where, args
}

// ListDigestItemsPage returns cursor-paginated digest ledger items along with unread/read counts.
func (s *Store) ListDigestItemsPage(opts DigestListOptions) (DigestPage, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 25
	}
	if limit > 200 {
		limit = 200
	}
	where, args := buildDigestListWhere(opts)
	q := `SELECT ` + digestSelectCols + ` FROM assistant_digest_items`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY updated_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := queryStoreRows(s, scanDigestItem, q, args...)
	if err != nil {
		return DigestPage{}, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	if rows == nil {
		rows = []DigestItem{}
	}
	var nextCursor string
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		nextCursor = last.UpdatedAt + "|" + last.ID
	}
	return DigestPage{
		Items:          rows,
		NextCursor:     nextCursor,
		HasMore:        hasMore,
		UnreadCount:    s.CountUnreadDigestItems(),
		ReadCount:      s.CountReadDigestItems(),
		EscalatedCount: s.CountDigestItemsByStatus(DigestStatusEscalated),
		HandledCount:   s.CountDigestItemsByStatus(DigestStatusHandled),
		NoiseCount:     s.CountDigestItemsByStatus(DigestStatusNoise),
	}, nil
}

// ListDigestItems returns digest items filtered by status (default unread; "all" includes all), category, and channel.
func (s *Store) ListDigestItems(status, category, channel string, limit int) ([]DigestItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	page, err := s.ListDigestItemsPage(DigestListOptions{
		Status:   status,
		Category: category,
		Channel:  channel,
		Limit:    limit,
	})
	if err != nil {
		return nil, err
	}
	return page.Items, nil
}

// UpdateDigestItemStatus updates a digest item's status and escalation metadata.
func (s *Store) UpdateDigestItemStatus(id, status, escalatedCh, escalatedTopicID, nowISO string) (DigestItem, error) {
	cur, err := s.GetDigestItem(id)
	if err != nil {
		return DigestItem{}, err
	}
	cur.Status = strings.ToLower(cmp.Or(strings.TrimSpace(status), DigestStatusRead))
	if escalatedCh != "" {
		cur.EscalatedChannel = normalizeDigestChannel(escalatedCh)
	}
	if escalatedTopicID != "" {
		cur.EscalatedTopicID = strings.TrimSpace(escalatedTopicID)
	}
	ts := cmp.Or(nowISO, registry.NowISO())
	isReadTransition := cur.Status == DigestStatusEscalated || cur.Status == DigestStatusRead || cur.Status == DigestStatusDismissed
	if isReadTransition {
		if cur.ReadAt == "" {
			cur.ReadAt = ts
		}
		if cur.Status == DigestStatusEscalated && (cur.ReadSource == "" || cur.ReadSource == "noise") {
			cur.ReadSource = "escalate"
		} else if cur.ReadSource == "" {
			cur.ReadSource = cur.Status
		}
	} else {
		cur.UpdatedAt = ts
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if isReadTransition {
		if _, err := s.db.Exec(
			`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('digest', ?, '', 0, ?, ?)`,
			cur.ID, cur.ReadSource, cur.ReadAt,
		); err != nil {
			return DigestItem{}, err
		}
	}
	if _, err := s.db.Exec(
		`UPDATE assistant_digest_items SET status = ?, read_at = ?, read_source = ?, escalated_channel = ?, escalated_topic_id = ?, updated_at = ? WHERE id = ?`,
		cur.Status, cur.ReadAt, cur.ReadSource, cur.EscalatedChannel, cur.EscalatedTopicID, cur.UpdatedAt, cur.ID,
	); err != nil {
		return DigestItem{}, err
	}
	return *cur, nil
}

// MarkDigestItemRead records a read receipt and marks a digest item read without changing updated_at.
func (s *Store) MarkDigestItemRead(id, source, nowISO string) (DigestItem, error) {
	cur, err := s.GetDigestItem(id)
	if err != nil {
		return DigestItem{}, err
	}
	cleanSource := normalizeReceiptSource(source)
	ts := cmp.Or(nowISO, registry.NowISO())
	if cur.ReadAt == "" {
		cur.ReadAt = ts
	}
	if cur.ReadSource == "" {
		cur.ReadSource = cleanSource
	}
	if cur.Status == DigestStatusUnread {
		cur.Status = DigestStatusRead
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return DigestItem{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(
		`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
		 VALUES ('digest', ?, '', 0, ?, ?)`,
		cur.ID, cleanSource, cur.ReadAt,
	); err != nil {
		return DigestItem{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_digest_items SET status = ?, read_at = ?, read_source = ? WHERE id = ?`,
		cur.Status, cur.ReadAt, cur.ReadSource, cur.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return DigestItem{}, err
	}
	return *cur, nil
}

func collectUnreadDigestIDs(tx *sql.Tx) ([]string, error) {
	rows, err := tx.Query(`SELECT id FROM assistant_digest_items WHERE read_at = '' AND status = 'unread'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if sErr := rows.Scan(&id); sErr != nil {
			return nil, sErr
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, rErr
	}
	return ids, nil
}

// MarkAllDigestItemsRead records read receipts for all unread digest items in one transaction.
func (s *Store) MarkAllDigestItemsRead(source, nowISO string) (int, []string, error) {
	cleanSource := normalizeReceiptSource(source)
	ts := cmp.Or(nowISO, registry.NowISO())

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	ids, err := collectUnreadDigestIDs(tx)
	if err != nil {
		return 0, nil, err
	}
	if len(ids) == 0 {
		return 0, nil, nil
	}

	if _, err := tx.Exec(
		`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
		 SELECT 'digest', id, '', 0, ?, ? FROM assistant_digest_items WHERE read_at = '' AND status = 'unread'`,
		cleanSource, ts,
	); err != nil {
		return 0, nil, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_digest_items
		 SET status = CASE WHEN status = ? THEN ? ELSE status END,
		     read_at = ?,
		     read_source = CASE WHEN read_source = '' THEN ? ELSE read_source END
		 WHERE read_at = '' AND status = 'unread'`,
		DigestStatusUnread, DigestStatusRead, ts, cleanSource,
	); err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return len(ids), ids, nil
}

// MarkDigestItemUnread clears a digest item's read receipt so it surfaces again as unread.
func (s *Store) MarkDigestItemUnread(id string) (DigestItem, error) {
	cur, err := s.GetDigestItem(id)
	if err != nil {
		return DigestItem{}, err
	}
	if cur.Status != DigestStatusRead && cur.Status != DigestStatusDismissed && cur.Status != DigestStatusUnread {
		return DigestItem{}, newErr("only read digest items can be marked unread", http.StatusBadRequest)
	}
	cur.ReadAt = ""
	cur.ReadSource = ""
	cur.Status = DigestStatusUnread
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return DigestItem{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(
		`DELETE FROM assistant_read_receipts WHERE kind = 'digest' AND item_id = ?`,
		cur.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_digest_items SET status = ?, read_at = '', read_source = '' WHERE id = ?`,
		cur.Status, cur.ID,
	); err != nil {
		return DigestItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return DigestItem{}, err
	}
	return *cur, nil
}

// CountUnreadDigestItems returns the count of unread digest items (items not sent to #general/#work or filtered).
func (s *Store) CountUnreadDigestItems() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digest_items WHERE read_at = '' AND status = 'unread'`).Scan(&n)
	return n
}

// CountReadDigestItems returns the count of non-noise digest items that have been read or disposed.
func (s *Store) CountReadDigestItems() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digest_items WHERE read_at != '' AND status != 'noise'`).Scan(&n)
	return n
}

// CountDigestItemsByStatus returns the count of digest items matching status.
func (s *Store) CountDigestItemsByStatus(status string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digest_items WHERE status = ?`, strings.ToLower(strings.TrimSpace(status))).Scan(&n)
	return n
}

// SetDigestEscalatedInbox records the inbox ID associated with an escalated digest item.
func (s *Store) SetDigestEscalatedInbox(id string, inboxID int64) error {
	if inboxID <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE assistant_digest_items SET escalated_inbox_id = ? WHERE id = ?`, inboxID, id)
	return err
}

// BackfillDigestEscalatedTopic sets escalated_topic_id on digest items linked to inboxID when empty.
func (s *Store) BackfillDigestEscalatedTopic(inboxID int64, topicID string) error {
	cleanTopic := strings.TrimSpace(topicID)
	if inboxID <= 0 || cleanTopic == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_digest_items SET escalated_topic_id = ? WHERE escalated_inbox_id = ? AND escalated_topic_id = ''`,
		cleanTopic, inboxID,
	)
	return err
}

// ListDigestItemsPage returns cursor-paginated stored digest items matching the given options.
func (e *Engine) ListDigestItemsPage(opts DigestListOptions) (DigestPage, error) {
	if e == nil || e.store == nil {
		return DigestPage{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	return e.store.ListDigestItemsPage(opts)
}

// ListDigestItems returns stored digest items matching the given filters.
func (e *Engine) ListDigestItems(status, category, channel string, limit int) ([]DigestItem, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	items, err := e.store.ListDigestItems(status, category, channel, limit)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []DigestItem{}
	}
	return items, nil
}

func inferDigestCategoryAndMeta(evs []events.Event) (category, repo, sessionID, sev string) {
	category = "other"
	sev = "info"
	for _, ev := range evs {
		evType := strings.ToLower(strings.TrimSpace(ev.Type))
		sev = higherSeverity(sev, ev.Severity)
		if repo == "" {
			if r := strings.TrimSpace(strVal(ev.Payload["repo"])); r != "" {
				repo = r
			} else if cands := extractEventRepoCandidates(ev); len(cands) > 0 {
				repo = cands[0]
			}
		}
		if sessionID == "" {
			if sid := strings.TrimSpace(strVal(ev.Payload["session_id"])); sid != "" {
				sessionID = sid
			} else if strings.HasPrefix(evType, "agent.") {
				sessionID = strings.TrimSpace(ev.Subject)
			}
		}
		switch {
		case strings.HasPrefix(evType, "agent."):
			category = "agent"
		case strings.HasPrefix(normalizeGitHubEventType(evType), "github.") && category == "other":
			category = "github"
		case strings.HasPrefix(evType, "infra.") && category == "other":
			category = "infra"
		case category == "other":
			if conv, ok := extractConversationPayload(ev); ok && conv.Provider != "" {
				category = conv.Provider
			}
		}
	}
	return category, repo, sessionID, sev
}

func conversationDigestSubject(conv conversationPayload, ev events.Event) string {
	threadOrContact := cmp.Or(conv.RootID, conv.ThreadID, conv.ChannelID, ev.Subject, ev.Actor)
	prov := strings.ToLower(strings.TrimSpace(conv.Provider))
	if prov == "signal" || prov == "imessage" ||
		(conv.ThreadID == "" && (conv.IsDM || conv.ChannelType == "im" || conv.ChannelType == "mpim")) {
		threadOrContact = cmp.Or(conv.ChannelID, ev.Subject, ev.Actor)
	}
	raw := fmt.Sprintf("conv:%s:%s:%s:%s",
		cmp.Or(prov, "external"),
		cmp.Or(strings.ToLower(strings.TrimSpace(conv.Account)), "default"),
		strings.ToLower(strings.TrimSpace(conv.ChannelID)),
		strings.ToLower(strings.TrimSpace(threadOrContact)),
	)
	return truncateText(raw, 240)
}

func buildDeterministicDigestSummary(evs []events.Event, fallbackTitle, fallbackSummary string) (title, summary string, bullets []string) {
	title = strings.TrimSpace(fallbackTitle)
	summary = strings.TrimSpace(fallbackSummary)
	for _, ev := range evs[:min(len(evs), 5)] {
		bullets = append(bullets, strings.TrimPrefix(formatSingleEventContextLine(ev), "- "))
	}
	if title == "" && len(evs) > 0 {
		title = cmp.Or(evs[len(evs)-1].Title, evs[len(evs)-1].Type)
	}
	if summary == "" && len(evs) > 0 {
		last := evs[len(evs)-1]
		summary = cmp.Or(strVal(last.Payload["last_assistant"]), last.Summary, last.Title)
	}
	return title, summary, bullets
}

func noiseBucketEventType(evType string) string {
	clean := normalizeGitHubEventType(evType)
	switch {
	case clean == "github.workflow_job",
		strings.HasPrefix(clean, "github.workflow_job."),
		strings.HasPrefix(clean, "github.workflow_run."),
		strings.HasPrefix(clean, "github.check_run."),
		strings.HasPrefix(clean, "github.check_suite."):
		return "github.ci_noise"
	case clean == "":
		return "event"
	default:
		return clean
	}
}

func noiseBucketKey(evs []events.Event, reason string, now time.Time) string {
	day := now.UTC().Format("2006-01-02")
	if len(evs) == 0 {
		return fmt.Sprintf("noise:%s:%s", cmp.Or(strings.TrimSpace(reason), "event"), day)
	}
	last := evs[len(evs)-1]
	_, repo, _, _ := inferDigestCategoryAndMeta(evs)
	scope := repo
	if scope == "" {
		scope = truncateText(strings.TrimSpace(last.Subject), 80)
	}
	if scope == "" {
		scope = cmp.Or(strings.TrimSpace(reason), "noise")
	}
	return truncateText(fmt.Sprintf("noise:%s:%s:%s", noiseBucketEventType(last.Type), scope, day), 240)
}

func (e *Engine) buildDigestItemBase(
	suggestedChannel, subject, title, summary, reason string,
	evs []events.Event,
	severity string,
) DigestItem {
	category, repo, sid, infSev := inferDigestCategoryAndMeta(evs)
	if severity == "" {
		severity = infSev
	}
	trusted := true
	var untrustedEvents []UntrustedEventRef
	if e != nil && len(evs) > 0 {
		trusted = e.isBatchTrusted(evs)
		if !trusted {
			untrustedEvents = e.collectUntrustedEventRefs(evs)
		}
	}
	bindings := mergeDigestBindings(extractConversationBindingsFromEvents(evs), extractOpsBindingsFromEvents(evs))
	cleanSubj := strings.TrimSpace(subject)
	if len(evs) > 0 {
		last := evs[len(evs)-1]
		if conv, ok := extractConversationPayload(last); ok && (cleanSubj == "" || cleanSubj == strings.TrimSpace(last.Subject) || cleanSubj == strings.TrimSpace(last.Type)) {
			cleanSubj = conversationDigestSubject(conv, last)
		}
	}
	return DigestItem{
		Category:          category,
		SuggestedChannel:  normalizeDigestChannel(suggestedChannel),
		Subject:           cleanSubj,
		Title:             title,
		Summary:           summary,
		EventIDs:          batchEventIDs(evs),
		EventCount:        max(len(evs), 1),
		SessionID:         sid,
		Repo:              repo,
		Severity:          severity,
		DispositionReason: reason,
		Trusted:           &trusted,
		Bindings:          bindings,
		UntrustedEvents:   untrustedEvents,
	}
}

func (e *Engine) recordUnreadDigest(
	ctx context.Context,
	suggestedChannel, subject, title, summary, reason string,
	evs []events.Event,
	severity string,
) error {
	return e.recordUnreadDigestWithPriorityAt(ctx, suggestedChannel, subject, title, summary, reason, "", evs, severity, time.Time{})
}

func (e *Engine) recordUnreadDigestWithPriorityAt(
	_ context.Context,
	suggestedChannel, subject, title, summary, reason, rulePriority string,
	evs []events.Event,
	severity string,
	now time.Time,
) error {
	if e == nil || e.store == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item := e.buildDigestItemBase(suggestedChannel, subject, title, summary, reason, evs, severity)
	item.Title, item.Summary, item.Bullets = buildDeterministicDigestSummary(evs, title, summary)
	item.Status = DigestStatusUnread
	tier := classifyDigestTriageTier(evs, item.Category, item.Severity, rulePriority)
	debSec, maxSec := triageTierTimings(normalizeEventTriageConfig(e.Config().Events.Triage), tier)
	item.TriageTier = tier
	item.SettleDebounceSeconds = debSec
	item.SettleMaxWaitSeconds = maxSec
	ts := now
	if ts.IsZero() {
		ts = time.Now()
	} else {
		item.UpdatedAt = formatTimerUTC(ts.UTC())
	}
	if debSec <= 0 {
		item.SettleUntil = formatTimerUTC(ts.UTC())
	}
	saved, err := e.store.UpsertDigestItem(item)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(strings.TrimSpace(reason), "ingress_rule:") {
		e.recordUnreadSalience(evs)
	}
	e.appendSystemChannelNotice("events", "event:digest",
		fmt.Sprintf("[DIGEST] `%s` (%d event(s)) -> #%s: %s", saved.Category, saved.EventCount, saved.SuggestedChannel, saved.Title))
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "upserted", "item": saved}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": saved.ID}})
	return nil
}

func (e *Engine) recordEscalatedDigest(channelID, topicID string, inboxID int64, reason string, evs []events.Event) error {
	if e == nil || e.store == nil || len(evs) == 0 {
		return nil
	}
	subj := cmp.Or(strings.TrimSpace(evs[len(evs)-1].Subject), evs[len(evs)-1].Type)
	item := e.buildDigestItemBase(channelID, subj, "", "", reason, evs, "")
	item.Title, item.Summary, item.Bullets = buildDeterministicDigestSummary(evs, "", "")
	item.Status = DigestStatusEscalated
	item.ReadAt = registry.NowISO()
	item.ReadSource = "auto_escalate"
	item.EscalatedChannel = normalizeDigestChannel(channelID)
	item.EscalatedTopicID = strings.TrimSpace(topicID)
	item.EscalatedInboxID = inboxID
	saved, err := e.store.UpsertDigestItem(item)
	if err != nil {
		return err
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "upserted", "item": saved}})
	return nil
}

func (e *Engine) recordSilentActionDigest(channelID, topicID, reason string, evs []events.Event) error {
	if e == nil || e.store == nil || len(evs) == 0 {
		return nil
	}
	subj := cmp.Or(strings.TrimSpace(evs[len(evs)-1].Subject), evs[len(evs)-1].Type)
	targetCh := cmp.Or(strings.TrimSpace(channelID), "general")
	item := e.buildDigestItemBase(targetCh, subj, "", "", reason, evs, "")
	item.Title, item.Summary, item.Bullets = buildDeterministicDigestSummary(evs, "", "")
	item.Status = DigestStatusHandled
	item.ReadAt = registry.NowISO()
	item.ReadSource = "silent_action"
	if strings.TrimSpace(channelID) != "" {
		item.EscalatedChannel = normalizeDigestChannel(channelID)
	}
	item.EscalatedTopicID = strings.TrimSpace(topicID)
	saved, err := e.store.UpsertDigestItem(item)
	if err != nil {
		return err
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "upserted", "item": saved}})
	return nil
}

func (e *Engine) recordNoiseDigest(suggestedChannel, reason string, evs []events.Event, now time.Time) error {
	if e == nil || e.store == nil || len(evs) == 0 {
		return nil
	}
	bucket := noiseBucketKey(evs, reason, now)
	item := e.buildDigestItemBase(suggestedChannel, bucket, "", "", reason, evs, "")
	item.Title, item.Summary, item.Bullets = buildDeterministicDigestSummary(evs, "", "")
	item.Status = DigestStatusNoise
	item.ReadAt = formatTimerUTC(now.UTC())
	if item.ReadAt == "" {
		item.ReadAt = registry.NowISO()
	}
	item.ReadSource = "noise"
	if _, err := e.store.UpsertDigestItem(item); err != nil {
		return err
	}
	return nil
}

func (e *Engine) attachDigestBindings(topicID string, item *DigestItem) {
	if e == nil || e.store == nil || item == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	if item.SessionID != "" {
		e.bindTopicSession(topicID, item.SessionID)
	}
	if len(item.Bindings) > 0 {
		e.bindTopicOpsContexts(topicID, item.Bindings)
	}
}

func (e *Engine) findMatchingUnreadDigestForConversation(ev events.Event, conv conversationPayload) (*DigestItem, bool) {
	if e == nil || e.store == nil {
		return nil, false
	}
	cat := cmp.Or(strings.ToLower(strings.TrimSpace(conv.Provider)), "other")
	subj := conversationDigestSubject(conv, ev)
	items, err := e.store.ListDigestItems(DigestStatusUnread, cat, "", 50)
	if err != nil {
		return nil, false
	}
	incoming, bOK := extractConversationBindingFromEvent(ev)
	for i := range items {
		it := &items[i]
		if subj != "" && strings.EqualFold(it.Subject, subj) {
			return it, true
		}
		if bOK {
			for _, b := range it.Bindings {
				if conversationEventsMatch(b, incoming) {
					return it, true
				}
			}
		}
	}
	return nil, false
}

func (e *Engine) handlePendingDigestConversationUpdate(ev events.Event, conv conversationPayload, now time.Time) bool {
	if e == nil || e.store == nil {
		return false
	}
	isCancel := conv.Signal == "message_deleted" ||
		(conv.Signal == "reaction" && conv.IsSelf && conv.IsResolution)
	isAttach := conv.IsSelf || conv.Signal == "self" || conv.Signal == "reply" || conv.Signal == "reaction"
	if !isCancel && !isAttach {
		return false
	}
	matched, ok := e.findMatchingUnreadDigestForConversation(ev, conv)
	if !ok {
		return false
	}
	nowISO := formatTimerUTC(now.UTC())
	if isCancel {
		_, _ = e.store.UpdateDigestItemTriage(matched.ID, TriageDigestUpdate{
			Status:             DigestStatusHandled,
			TriageNote:         "Cancelled or resolved by self action",
			ReviewedEventCount: matched.EventCount,
			ReadSource:         "self_cancel",
			DispositionReason:  "conversation_cancelled",
			NowISO:             nowISO,
		})
		e.markEventsHandled(ev.ID)
		e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "id": matched.ID}})
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": matched.ID}})
		return true
	}
	prefix := "[Reply]"
	if conv.IsSelf || conv.Signal == "self" {
		prefix = "[You replied]"
	} else if conv.Signal == "reaction" {
		prefix = "[Reaction " + cmp.Or(conv.Reaction, "ack") + "]"
	}
	excerpt := strings.TrimSpace(cmp.Or(ev.Summary, ev.Title, strVal(ev.Payload["text"])))
	bullet := strings.TrimSpace(prefix + " " + truncateText(strings.Join(strings.Fields(excerpt), " "), 160))
	reason := ""
	if conv.IsSelf || conv.Signal == "self" || conv.Signal == "reaction" {
		reason = "self_followup"
	}
	upItem := DigestItem{
		Category:          matched.Category,
		SuggestedChannel:  matched.SuggestedChannel,
		Subject:           matched.Subject,
		Title:             matched.Title,
		Bullets:           []string{bullet},
		EventIDs:          batchEventIDs([]events.Event{ev}),
		EventCount:        1,
		Severity:          "info",
		Status:            DigestStatusUnread,
		DispositionReason: reason,
		Trusted:           matched.Trusted,
		Bindings:          extractConversationBindingsFromEvents([]events.Event{ev}),
	}
	if saved, err := e.store.UpsertDigestItem(upItem); err == nil {
		e.markEventsHandled(ev.ID)
		e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "upserted", "item": saved}})
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": saved.ID}})
		return true
	}
	return false
}

func (e *Engine) resolveOrCreateDigestTopic(ch Channel, item *DigestItem) (string, error) {
	if item.SessionID != "" {
		if matches, mErr := e.store.FindOngoingTopicsBySession(item.SessionID); mErr == nil {
			for _, m := range matches {
				if m.ChannelID == ch.ID && m.ContextEpoch == ch.ContextEpoch {
					return m.ID, nil
				}
			}
		}
	}
	created, err := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        truncateText(item.Title, 80),
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		return "", err
	}
	return created.ID, nil
}

func buildDigestEscalationMessage(item *DigestItem, cleanNote string) string {
	focusPrompt := cleanNote
	if focusPrompt == "" {
		focusPrompt = "Review this escalated digest item, check current status with read-only tools if helpful, and recommend next actions."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Escalated from Event Digest]\nDigest ID: %s | Category: %s | Severity: %s", item.ID, item.Category, item.Severity)
	for _, kv := range [][2]string{
		{"Subject", item.Subject},
		{"Repo", item.Repo},
		{"Session", item.SessionID},
	} {
		if kv[1] != "" {
			fmt.Fprintf(&b, " | %s: %s", kv[0], kv[1])
		}
	}
	fmt.Fprintf(&b, "\nTitle: %s\n", item.Title)
	if item.Summary != "" {
		fmt.Fprintf(&b, "Summary: %s\n", item.Summary)
	}
	if len(item.Bullets) > 0 {
		b.WriteString("Details:\n")
		for _, bullet := range item.Bullets {
			fmt.Fprintf(&b, "- %s\n", bullet)
		}
	}
	fmt.Fprintf(&b, "\nUser prompt / focus:\n%s", focusPrompt)
	return b.String()
}

// EscalateDigestItem creates or resumes a topic in targetChannel (#general or #work) with full digest context and user focus prompt.
func (e *Engine) EscalateDigestItem(ctx context.Context, id, targetChannel, userNote string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, err := e.store.GetDigestItem(id)
	if err != nil {
		return nil, err
	}
	chID := normalizeDigestChannel(cmp.Or(strings.TrimSpace(targetChannel), item.SuggestedChannel))
	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		chID = "general"
		ch, err = e.store.GetChannel(chID)
		if err != nil || ch == nil {
			return nil, newErr("target channel unavailable", http.StatusServiceUnavailable)
		}
	}
	topicID, err := e.resolveOrCreateDigestTopic(*ch, item)
	if err != nil {
		return nil, err
	}
	if item.SessionID != "" {
		e.bindTopicSession(topicID, item.SessionID)
	}
	e.attachDigestBindings(topicID, item)

	cleanNote := strings.TrimSpace(userNote)
	msg, inboxEv, _, qErr := e.enqueueMessageWithContext(ctx, ch.ID, buildDigestEscalationMessage(item, cleanNote), UserMessageOptions{
		TopicID:        topicID,
		Source:         "web",
		UntrustedEvent: !item.IsTrusted(),
	})
	if qErr != nil {
		return nil, qErr
	}

	nowISO := registry.NowISO()
	updated, uErr := e.store.UpdateDigestItemStatus(item.ID, DigestStatusEscalated, ch.ID, topicID, nowISO)
	if uErr != nil {
		return nil, uErr
	}
	if inboxEv.ID > 0 {
		_ = e.store.SetDigestEscalatedInbox(item.ID, inboxEv.ID)
		updated.EscalatedInboxID = inboxEv.ID
	}
	patKey := streamPatternKey(item.Category, "", item.Repo, "", item.Subject)
	_ = e.store.RecordStreamFeedback(patKey, item.Category, "", "escalate", ch.ID, cleanNote, nowISO)
	e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: ch.ID, TopicID: topicID, Data: map[string]any{"action": "escalated", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", ChannelID: ch.ID, TopicID: topicID, Data: map[string]any{"kind": "digest", "id": updated.ID}})

	return map[string]any{
		"ok":         true,
		"digest_id":  updated.ID,
		"channel_id": ch.ID,
		"topic_id":   topicID,
		"message_id": msg.ID,
		"item":       updated,
	}, nil
}

func shouldIncludeInScheduledDigest(ev events.Event, handled map[int64]bool, mutes []EventMuteRule) bool {
	if handled[ev.ID] || eventMatchesMutes(ev, mutes) || isNoisyGitHubEvent(ev) {
		return false
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if conv, ok := extractConversationPayload(ev); ok {
		return !isConversationFollowUpSignal(conv.Signal)
	}
	if strings.HasPrefix(evType, "schedule.") || strings.HasPrefix(evType, "topic.binding.") {
		return false
	}
	if ev.Severity == "info" && !strings.HasPrefix(normalizeGitHubEventType(evType), "github.") && !strings.HasPrefix(evType, "agent.") {
		return false
	}
	return true
}

func (e *Engine) flushScheduledDigestToStore(ctx context.Context, cfg Config, now time.Time) {
	if e == nil || e.deps == nil || e.store == nil {
		return
	}
	var sinceID int64
	if raw, ok, _ := e.store.GetMeta(metaKeyDigestCursor); ok {
		_, _ = fmt.Sscan(raw, &sinceID)
	}
	evList, err := e.deps.ListEvents(events.Filter{SinceID: sinceID, Limit: 100})
	if err != nil {
		evList = nil
	}
	maxDigestID := maxEventID(evList)
	handled := e.loadHandledEventIDs()
	mutes := e.loadEventMutes(now)
	grouped := make(map[string][]events.Event)
	var keys []string
	for _, ev := range evList {
		if !shouldIncludeInScheduledDigest(ev, handled, mutes) {
			continue
		}
		k := proactiveEventGroupKey(cfg.Events, ev)
		if _, ok := grouped[k]; !ok {
			keys = append(keys, k)
		}
		grouped[k] = append(grouped[k], ev)
	}
	slices.Sort(keys)
	for _, k := range keys {
		evs := grouped[k]
		if len(evs) == 0 {
			continue
		}
		ch := resolveEventTargetChannel(cfg.Events, evs[len(evs)-1])
		subj := cmp.Or(strings.TrimSpace(evs[len(evs)-1].Subject), evs[len(evs)-1].Type)
		_ = e.recordUnreadDigest(ctx, ch, subj, "", "", "scheduled_catchup", evs, "")
	}
	if maxDigestID > 0 {
		_ = e.store.SetMeta(metaKeyDigestCursor, fmt.Sprint(maxDigestID))
	}
	if slotKey, due := dueDigestSlot(cfg.Events, now, ""); due {
		_ = e.store.SetMeta(metaKeyDigestLastSlot, slotKey)
	}
	cutoff := formatTimerUTC(now.UTC().Add(-digestRetentionDays * 24 * time.Hour))
	_ = e.store.PruneOldDigestItems(cutoff)
	noiseCutoff := formatTimerUTC(now.UTC().Add(-digestNoiseRetentionDays * 24 * time.Hour))
	_ = e.store.PruneOldNoiseDigestItems(noiseCutoff)
}
