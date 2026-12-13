package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func parseStoreTimestampUTC(raw string, fallback time.Time) time.Time {
	clean := strings.TrimSpace(raw)
	if clean != "" {
		if ts, err := time.Parse(time.RFC3339Nano, clean); err == nil {
			return ts.UTC()
		}
		if ts, err := time.Parse(time.RFC3339, clean); err == nil {
			return ts.UTC()
		}
	}
	return fallback.UTC()
}

func computeSettleUntilISO(firstUnreviewedISO, nowISO string, debounceSec, maxWaitSec int) string {
	now := parseStoreTimestampUTC(nowISO, time.Now().UTC())
	if debounceSec <= 0 {
		return formatTimerUTC(now)
	}
	firstAt := parseStoreTimestampUTC(firstUnreviewedISO, now)
	deadline := now.Add(time.Duration(debounceSec) * time.Second)
	if maxWaitSec > 0 {
		capAt := firstAt.Add(time.Duration(maxWaitSec) * time.Second)
		if capAt.Before(deadline) {
			deadline = capAt
		}
	}
	return formatTimerUTC(deadline)
}

func (s *Store) tryCoalesceDigestItem(item DigestItem, itemTrusted bool, nowISO string) (DigestItem, bool, error) {
	coalesceQuery := ""
	switch {
	case item.Subject != "" && item.Status == DigestStatusUnread && item.ReadAt == "":
		coalesceQuery = `SELECT ` + digestSelectCols + ` FROM assistant_digest_items WHERE read_at = '' AND status = 'unread' AND category = ? AND subject = ? ORDER BY updated_at DESC LIMIT 1`
	case item.Subject != "" && item.Status == DigestStatusNoise:
		coalesceQuery = `SELECT ` + digestSelectCols + ` FROM assistant_digest_items WHERE status = 'noise' AND category = ? AND subject = ? ORDER BY updated_at DESC LIMIT 1`
	default:
		return DigestItem{}, false, nil
	}
	existing, err := scanDigestItem(s.db.QueryRow(coalesceQuery, item.Category, item.Subject))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DigestItem{}, false, nil
		}
		return DigestItem{}, false, err
	}
	existing.Title = cmp.Or(item.Title, existing.Title)
	existing.Summary = cmp.Or(item.Summary, existing.Summary)
	existing.SuggestedChannel = cmp.Or(item.SuggestedChannel, existing.SuggestedChannel)
	existing.Bullets = mergeDigestBullets(existing.Bullets, item.Bullets)
	existing.EventIDs = mergeDigestEventIDs(existing.EventIDs, item.EventIDs)
	existing.EventCount += item.EventCount
	existing.SessionID = cmp.Or(item.SessionID, existing.SessionID)
	existing.Repo = cmp.Or(item.Repo, existing.Repo)
	existing.Severity = higherSeverity(existing.Severity, item.Severity)
	existing.TriageTier = higherTriageTier(existing.TriageTier, item.TriageTier)
	isSelfFollowUp := item.DispositionReason == "self_followup"
	if !isSelfFollowUp {
		existing.DispositionReason = cmp.Or(item.DispositionReason, existing.DispositionReason)
	} else if existing.ReviewedEventCount > 0 {
		existing.ReviewedEventCount += item.EventCount
	}
	mergedTrusted := existing.IsTrusted() && itemTrusted
	existing.Trusted = &mergedTrusted
	existing.Bindings = mergeDigestBindings(existing.Bindings, item.Bindings)
	existing.UntrustedEvents = NormalizeUntrustedEventRefs(append(existing.UntrustedEvents, item.UntrustedEvents...))
	if existing.Status == DigestStatusUnread && !isSelfFollowUp {
		existing.HoldUntil = ""
		if existing.FirstUnreviewedAt == "" {
			existing.FirstUnreviewedAt = nowISO
		}
		if item.SettleDebounceSeconds > 0 || item.SettleMaxWaitSeconds > 0 || existing.TriageTier == TriageTierImmediate {
			debSec := item.SettleDebounceSeconds
			maxSec := item.SettleMaxWaitSeconds
			if existing.TriageTier == TriageTierImmediate {
				debSec = 0
				maxSec = 0
			}
			existing.SettleUntil = computeSettleUntilISO(existing.FirstUnreviewedAt, nowISO, debSec, maxSec)
		} else if item.SettleUntil != "" {
			existing.SettleUntil = item.SettleUntil
		}
	}
	existing.UpdatedAt = nowISO
	bulletsB, _ := json.Marshal(existing.Bullets)
	idsB, _ := json.Marshal(existing.EventIDs)
	bindingsB, _ := json.Marshal(existing.Bindings)
	if len(existing.Bindings) == 0 {
		bindingsB = []byte("[]")
	}
	untrustedEvJSON := marshalUntrustedEventsJSON(existing.UntrustedEvents)
	if _, uErr := s.db.Exec(
		`UPDATE assistant_digest_items SET suggested_channel = ?, title = ?, summary = ?, bullets_json = ?, event_ids_json = ?, event_count = ?, reviewed_event_count = ?, session_id = ?, repo = ?, severity = ?, disposition_reason = ?, trusted = ?, hold_until = ?, bindings_json = ?, untrusted_events_json = ?, triage_tier = ?, first_unreviewed_at = ?, settle_until = ?, updated_at = ? WHERE id = ?`,
		existing.SuggestedChannel, existing.Title, existing.Summary, string(bulletsB), string(idsB), existing.EventCount, existing.ReviewedEventCount, existing.SessionID, existing.Repo, existing.Severity, existing.DispositionReason, boolToSQLInt(mergedTrusted), existing.HoldUntil, string(bindingsB), untrustedEvJSON, existing.TriageTier, existing.FirstUnreviewedAt, existing.SettleUntil, existing.UpdatedAt, existing.ID,
	); uErr != nil {
		return DigestItem{}, false, uErr
	}
	return existing, true, nil
}

func migrateDigestSchema(db *sql.DB) error {
	for _, spec := range []struct {
		col, def string
	}{
		{"trusted", "INTEGER NOT NULL DEFAULT 1"},
		{"reviewed_event_count", "INTEGER NOT NULL DEFAULT 0"},
		{"last_reviewed_at", "TEXT NOT NULL DEFAULT ''"},
		{"hold_until", "TEXT NOT NULL DEFAULT ''"},
		{"triage_note", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_message_id", "INTEGER NOT NULL DEFAULT 0"},
		{"bindings_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"untrusted_events_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"triage_tier", "TEXT NOT NULL DEFAULT 'fast'"},
		{"first_unreviewed_at", "TEXT NOT NULL DEFAULT ''"},
		{"settle_until", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(db, "assistant_digest_items", spec.col, spec.def); err != nil {
			return err
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_assistant_digest_briefing ON assistant_digest_items(briefing_message_id)`); err != nil {
		return err
	}
	_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_assistant_digest_settle ON assistant_digest_items(status, read_at, triage_tier, settle_until)`)
	return err
}

// EffectiveUntrustedEvents returns stored untrusted event refs or synthesizes a category/subject ref when trusted=false.
func (d DigestItem) EffectiveUntrustedEvents() []UntrustedEventRef {
	if len(d.UntrustedEvents) > 0 {
		return d.UntrustedEvents
	}
	if !d.IsTrusted() {
		return NormalizeUntrustedEventRefs([]UntrustedEventRef{{
			Source: cmp.Or(d.Category, "triage"),
			Type:   cmp.Or(d.Subject, d.Category),
		}})
	}
	return nil
}

// ListDigestItemsDueForTriage returns unread digest items that have unseen settled events or expired holds.
func (s *Store) ListDigestItemsDueForTriage(nowISO string, includeAllUnread bool, limit int) ([]DigestItem, error) {
	return s.ListDigestItemsDueForTriageWithSettle(nowISO, includeAllUnread, true, limit)
}

// ListDigestItemsDueForTriageWithSettle returns unread digest items eligible for triage, optionally enforcing settle_until.
func (s *Store) ListDigestItemsDueForTriageWithSettle(nowISO string, includeAllUnread, respectSettle bool, limit int) ([]DigestItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 40
	}
	cleanNow := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())
	if includeAllUnread {
		if respectSettle {
			return queryStoreRows(s, scanDigestItem,
				`SELECT `+digestSelectCols+` FROM assistant_digest_items
				 WHERE status = 'unread' AND read_at = '' AND (hold_until = '' OR hold_until <= ?) AND (settle_until = '' OR settle_until <= ?)
				 ORDER BY updated_at ASC LIMIT ?`,
				cleanNow, cleanNow, limit,
			)
		}
		return queryStoreRows(s, scanDigestItem,
			`SELECT `+digestSelectCols+` FROM assistant_digest_items
			 WHERE status = 'unread' AND read_at = '' AND (hold_until = '' OR hold_until <= ?)
			 ORDER BY updated_at ASC LIMIT ?`,
			cleanNow, limit,
		)
	}
	if respectSettle {
		return queryStoreRows(s, scanDigestItem,
			`SELECT `+digestSelectCols+` FROM assistant_digest_items
			 WHERE status = 'unread' AND read_at = ''
			   AND ((event_count > reviewed_event_count AND (settle_until = '' OR settle_until <= ?))
			     OR (hold_until != '' AND hold_until <= ?))
			 ORDER BY updated_at ASC LIMIT ?`,
			cleanNow, cleanNow, limit,
		)
	}
	return queryStoreRows(s, scanDigestItem,
		`SELECT `+digestSelectCols+` FROM assistant_digest_items
		 WHERE status = 'unread' AND read_at = ''
		   AND (event_count > reviewed_event_count OR (hold_until != '' AND hold_until <= ?))
		 ORDER BY updated_at ASC LIMIT ?`,
		cleanNow, limit,
	)
}

// NextTriageTriggerState checks whether EDF debounce has a settled non-low trigger ready, the earliest next deadline, and settling card count.
func (s *Store) NextTriageTriggerState(nowISO string, urgentOnly bool) (dueNow bool, nextDueAt string, settlingCount int, err error) {
	cleanNow := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())
	urgentFilter := ""
	if urgentOnly {
		urgentFilter = " AND LOWER(severity) IN ('error', 'critical')"
	}
	var dueFlag int
	err = s.db.QueryRow(
		`SELECT EXISTS(
			SELECT 1 FROM assistant_digest_items
			WHERE status = 'unread' AND read_at = ''`+urgentFilter+`
			  AND (
				(event_count > reviewed_event_count AND triage_tier != 'low' AND (settle_until = '' OR settle_until <= ?))
				OR (hold_until != '' AND hold_until <= ?)
			  )
		)`,
		cleanNow, cleanNow,
	).Scan(&dueFlag)
	if err != nil {
		return false, "", 0, err
	}
	dueNow = dueFlag != 0

	err = s.db.QueryRow(
		`SELECT COUNT(*) FROM assistant_digest_items
		 WHERE status = 'unread' AND read_at = '' AND event_count > reviewed_event_count AND settle_until > ?`,
		cleanNow,
	).Scan(&settlingCount)
	if err != nil {
		return dueNow, "", 0, err
	}

	var nextNull sql.NullString
	err = s.db.QueryRow(
		`SELECT MIN(settle_until) FROM assistant_digest_items
		 WHERE status = 'unread' AND read_at = ''`+urgentFilter+`
		   AND event_count > reviewed_event_count AND triage_tier != 'low' AND settle_until > ?`,
		cleanNow,
	).Scan(&nextNull)
	if err != nil {
		return dueNow, "", settlingCount, err
	}
	if nextNull.Valid {
		nextDueAt = nextNull.String
	}
	return dueNow, nextDueAt, settlingCount, nil
}

// ListDigestItemsByBriefingMessage returns all digest items surfaced in the given topicless briefing message.
func (s *Store) ListDigestItemsByBriefingMessage(msgID int64) ([]DigestItem, error) {
	if msgID <= 0 {
		return nil, nil
	}
	return queryStoreRows(s, scanDigestItem,
		`SELECT `+digestSelectCols+` FROM assistant_digest_items WHERE briefing_message_id = ? ORDER BY created_at ASC`,
		msgID,
	)
}

// ListRecentBriefingDigestItems returns digest items linked to recent topicless triage briefing messages in channelID.
func (s *Store) ListRecentBriefingDigestItems(channelID, sinceISO string, limit int) ([]DigestItem, error) {
	cleanCh := strings.TrimSpace(channelID)
	if cleanCh == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 12
	}
	cleanSince := cmp.Or(strings.TrimSpace(sinceISO), time.Now().UTC().Add(-6*time.Hour).Format(time.RFC3339))
	return queryStoreRows(s, scanDigestItem,
		`SELECT d.id, d.category, d.suggested_channel, d.subject, d.title, d.summary, d.bullets_json, d.event_ids_json,
		        d.event_count, d.session_id, d.repo, d.severity, d.status, d.read_at, d.read_source, d.escalated_channel, d.escalated_topic_id, d.escalated_inbox_id, d.disposition_reason,
		        d.trusted, d.reviewed_event_count, d.last_reviewed_at, d.hold_until, d.triage_note, d.briefing_message_id, d.bindings_json, d.untrusted_events_json,
		        d.triage_tier, d.first_unreviewed_at, d.settle_until, d.created_at, d.updated_at
		 FROM assistant_digest_items d
		 JOIN assistant_messages m ON m.id = d.briefing_message_id
		 WHERE m.channel_id = ? AND m.topic_id = '' AND m.source = 'triage' AND m.created_at >= ?
		 ORDER BY m.id DESC, d.created_at ASC
		 LIMIT ?`,
		cleanCh, cleanSince, limit,
	)
}

// TriageDigestUpdate describes the outcome fields persisted for a digest item after a triage pass or user action.
type TriageDigestUpdate struct {
	Status             string
	SuggestedChannel   string
	EscalatedChannel   string
	EscalatedTopicID   string
	EscalatedInboxID   int64
	Title              string
	Summary            string
	TriageNote         string
	HoldUntil          string
	ReviewedEventCount int
	BriefingMessageID  int64
	ReadSource         string
	DispositionReason  string
	NowISO             string
}

// UpdateDigestItemTriage persists triage disposition, summary refinements, review watermark, and briefing links.
func (s *Store) UpdateDigestItemTriage(id string, upd TriageDigestUpdate) (DigestItem, error) {
	cur, err := s.GetDigestItem(id)
	if err != nil {
		return DigestItem{}, err
	}
	ts := cmp.Or(strings.TrimSpace(upd.NowISO), registry.NowISO())
	if st := strings.ToLower(strings.TrimSpace(upd.Status)); st != "" {
		cur.Status = st
	}
	if ch := strings.TrimSpace(upd.SuggestedChannel); ch != "" {
		cur.SuggestedChannel = normalizeDigestChannel(ch)
	}
	if ech := strings.TrimSpace(upd.EscalatedChannel); ech != "" {
		cur.EscalatedChannel = normalizeDigestChannel(ech)
	}
	if tid := strings.TrimSpace(upd.EscalatedTopicID); tid != "" {
		cur.EscalatedTopicID = tid
	}
	if upd.EscalatedInboxID > 0 {
		cur.EscalatedInboxID = upd.EscalatedInboxID
	}
	if t := strings.TrimSpace(upd.Title); t != "" {
		cur.Title = truncateText(t, 160)
	}
	if sum := strings.TrimSpace(upd.Summary); sum != "" {
		cur.Summary = truncateText(sum, 600)
	}
	if note := strings.TrimSpace(upd.TriageNote); note != "" {
		cur.TriageNote = truncateText(note, 200)
	}
	cur.HoldUntil = strings.TrimSpace(upd.HoldUntil)
	if upd.ReviewedEventCount > cur.ReviewedEventCount {
		cur.ReviewedEventCount = upd.ReviewedEventCount
	}
	if cur.ReviewedEventCount >= cur.EventCount || cur.Status != DigestStatusUnread {
		cur.FirstUnreviewedAt = ""
		cur.SettleUntil = ""
	}
	cur.LastReviewedAt = ts
	if upd.BriefingMessageID > 0 {
		cur.BriefingMessageID = upd.BriefingMessageID
	}
	if r := strings.TrimSpace(upd.DispositionReason); r != "" {
		cur.DispositionReason = truncateText(r, 120)
	}

	isReadTransition := cur.Status != DigestStatusUnread
	if isReadTransition {
		if cur.ReadAt == "" {
			cur.ReadAt = ts
		}
		if cur.Status == DigestStatusNoise {
			cur.ReadSource = cmp.Or(strings.TrimSpace(upd.ReadSource), "noise")
		} else {
			cur.ReadSource = cmp.Or(strings.TrimSpace(upd.ReadSource), cur.ReadSource, "triage")
		}
	} else {
		cur.ReadAt = ""
		cur.ReadSource = ""
	}
	cur.UpdatedAt = ts

	s.mu.Lock()
	defer s.mu.Unlock()
	if isReadTransition && cur.Status != DigestStatusNoise {
		if _, rErr := s.db.Exec(
			`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('digest', ?, ?, ?, ?, ?)`,
			cur.ID, cur.EscalatedChannel, cur.BriefingMessageID, cur.ReadSource, cur.ReadAt,
		); rErr != nil {
			return DigestItem{}, rErr
		}
	}
	if _, uErr := s.db.Exec(
		`UPDATE assistant_digest_items
		 SET status = ?, suggested_channel = ?, escalated_channel = ?, escalated_topic_id = ?, escalated_inbox_id = ?,
		     title = ?, summary = ?, triage_note = ?, hold_until = ?, reviewed_event_count = ?, last_reviewed_at = ?,
		     briefing_message_id = ?, disposition_reason = ?, read_at = ?, read_source = ?, first_unreviewed_at = ?, settle_until = ?, updated_at = ?
		 WHERE id = ?`,
		cur.Status, cur.SuggestedChannel, cur.EscalatedChannel, cur.EscalatedTopicID, cur.EscalatedInboxID,
		cur.Title, cur.Summary, cur.TriageNote, cur.HoldUntil, cur.ReviewedEventCount, cur.LastReviewedAt,
		cur.BriefingMessageID, cur.DispositionReason, cur.ReadAt, cur.ReadSource, cur.FirstUnreviewedAt, cur.SettleUntil, cur.UpdatedAt, cur.ID,
	); uErr != nil {
		return DigestItem{}, uErr
	}
	return *cur, nil
}

// PruneOldDigestItems deletes digest ledger rows and digest read receipts older than cutoffISO.
func (s *Store) PruneOldDigestItems(cutoffISO string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM assistant_digest_items WHERE updated_at < ?`, cutoffISO); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM assistant_read_receipts WHERE kind = 'digest' AND read_at < ?`, cutoffISO)
	return err
}

// PruneOldNoiseDigestItems deletes filtered noise digest ledger rows older than cutoffISO.
func (s *Store) PruneOldNoiseDigestItems(cutoffISO string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_digest_items WHERE status = 'noise' AND updated_at < ?`, cutoffISO)
	return err
}

func (e *Engine) resolveUnreadDigestBySession(sid, note string, now time.Time) {
	cleanSID := strings.TrimSpace(sid)
	if e == nil || e.store == nil || cleanSID == "" {
		return
	}
	items, err := e.store.ListDigestItems(DigestStatusUnread, "agent", "", 100)
	if err != nil {
		return
	}
	nowISO := formatTimerUTC(now.UTC())
	resolved := 0
	for _, it := range items {
		if !strings.EqualFold(strings.TrimSpace(it.SessionID), cleanSID) && !strings.EqualFold(strings.TrimSpace(it.Subject), cleanSID) {
			continue
		}
		if _, uErr := e.store.UpdateDigestItemTriage(it.ID, TriageDigestUpdate{
			Status:             DigestStatusHandled,
			TriageNote:         cmp.Or(strings.TrimSpace(note), "Agent session transitioned"),
			ReviewedEventCount: it.EventCount,
			ReadSource:         "agent_resolved",
			DispositionReason:  "agent_transition",
			NowISO:             nowISO,
		}); uErr == nil {
			resolved++
			e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "id": it.ID}})
		}
	}
	if resolved > 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "action": "handled"}})
	}
}

func (e *Engine) resolveUnreadDigestBySubject(subject, note string, now time.Time) int {
	cleanSubj := strings.TrimSpace(subject)
	if e == nil || e.store == nil || cleanSubj == "" {
		return 0
	}
	items, err := e.store.ListDigestItems(DigestStatusUnread, "", "", 100)
	if err != nil {
		return 0
	}
	nowISO := formatTimerUTC(now.UTC())
	resolved := 0
	for _, it := range items {
		if !strings.EqualFold(strings.TrimSpace(it.Subject), cleanSubj) {
			continue
		}
		if _, uErr := e.store.UpdateDigestItemTriage(it.ID, TriageDigestUpdate{
			Status:             DigestStatusHandled,
			TriageNote:         cmp.Or(strings.TrimSpace(note), "Resolved by incoming completion/merge"),
			ReviewedEventCount: it.EventCount,
			ReadSource:         "ops_resolved",
			DispositionReason:  "ops_resolution",
			NowISO:             nowISO,
		}); uErr == nil {
			resolved++
			e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "handled", "id": it.ID}})
		}
	}
	if resolved > 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "action": "handled"}})
	}
	return resolved
}

// GetLatestChannelMessage returns the newest message in (channelID, contextEpoch) across all topics, or nil if none.
func (s *Store) GetLatestChannelMessage(channelID string, contextEpoch int) (*Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRow(
		`SELECT `+messageSelectCols+` FROM assistant_messages
		 WHERE channel_id = ? AND context_epoch = ?
		 ORDER BY id DESC LIMIT 1`,
		strings.TrimSpace(channelID), contextEpoch,
	)
	msg, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &msg, nil
}
