package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	briefingFYIDefaultTTL      = 24 * time.Hour
	briefingFYIOpsTTL          = 6 * time.Hour
	briefingFYIMinTTLHours     = 1
	briefingFYIMaxTTLHours     = 168
	briefingFYIDefaultTTLHours = 24
)

func defaultBriefingFYITTL(category string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "agent", "ci", "infra", "cron", "job":
		return briefingFYIOpsTTL
	default:
		return briefingFYIDefaultTTL
	}
}

func resolveNewBriefingFYIExpiry(category string, now time.Time, explicitExpiresAt string, ttlHours int) string {
	nowUTC := now.UTC()
	if nowUTC.IsZero() {
		nowUTC = time.Now().UTC()
	}
	maxAt := nowUTC.Add(time.Duration(briefingFYIMaxTTLHours) * time.Hour)
	if cleanExp := strings.TrimSpace(explicitExpiresAt); cleanExp != "" {
		var parsed time.Time
		var ok bool
		if ts, err := time.Parse(time.RFC3339Nano, cleanExp); err == nil {
			parsed, ok = ts.UTC(), true
		} else if ts, err := time.Parse(time.RFC3339, cleanExp); err == nil {
			parsed, ok = ts.UTC(), true
		}
		if ok {
			if parsed.After(maxAt) {
				parsed = maxAt
			}
			return formatTimerUTC(parsed)
		}
	}
	if ttlHours > 0 {
		clamped := min(max(ttlHours, briefingFYIMinTTLHours), briefingFYIMaxTTLHours)
		return formatTimerUTC(nowUTC.Add(time.Duration(clamped) * time.Hour))
	}
	return formatTimerUTC(nowUTC.Add(defaultBriefingFYITTL(category)))
}

func resolveDigestItemBriefingExpiry(it DigestItem, now time.Time) string {
	if isDigestItemBriefingAction(it) {
		return ""
	}
	if exp := strings.TrimSpace(it.BriefingExpiresAt); exp != "" {
		return exp
	}
	base := parseStoreTimestampUTC(cmp.Or(it.LastReviewedAt, it.UpdatedAt, it.CreatedAt), now.UTC())
	return formatTimerUTC(base.Add(defaultBriefingFYITTL(normalizeBriefingCategory(it))))
}

func applyDefaultBriefingExpiryOnUpsert(item *DigestItem, nowISO string) {
	if item.Status != DigestStatusNotified || strings.TrimSpace(item.EscalatedTopicID) != "" {
		return
	}
	if isDigestItemBriefingAction(*item) {
		item.BriefingExpiresAt = ""
		item.BriefingExpiryCondition = ""
		return
	}
	if strings.TrimSpace(item.BriefingExpiresAt) == "" {
		item.BriefingExpiresAt = resolveNewBriefingFYIExpiry(normalizeBriefingCategory(*item), parseStoreTimestampUTC(nowISO, time.Now().UTC()), "", 0)
	}
}

func applyCoalescedBriefingExpiry(existing *DigestItem, nowISO string) {
	if existing.Status != DigestStatusNotified {
		return
	}
	existing.BriefingNextCheckAt = nowISO
	if strings.TrimSpace(existing.EscalatedTopicID) != "" {
		return
	}
	if isDigestItemBriefingAction(*existing) {
		existing.BriefingExpiresAt = ""
		existing.BriefingExpiryCondition = ""
		return
	}
	refreshedExp := resolveNewBriefingFYIExpiry(normalizeBriefingCategory(*existing), parseStoreTimestampUTC(nowISO, time.Now().UTC()), "", 0)
	if existing.BriefingExpiresAt == "" || refreshedExp > existing.BriefingExpiresAt {
		existing.BriefingExpiresAt = refreshedExp
	}
}

func applyDigestBriefingExpiry(cur *DigestItem, upd TriageDigestUpdate) {
	if upd.ClearBriefingExpiry {
		cur.BriefingExpiresAt = ""
		cur.BriefingExpiryCondition = ""
	} else {
		if bx := strings.TrimSpace(upd.BriefingExpiresAt); bx != "" {
			cur.BriefingExpiresAt = bx
		}
		if bec := strings.TrimSpace(upd.BriefingExpiryCondition); bec != "" {
			cur.BriefingExpiryCondition = truncateText(bec, 120)
		}
	}
	if cur.Status == DigestStatusNotified && strings.TrimSpace(cur.EscalatedTopicID) == "" && isDigestItemBriefingAction(*cur) {
		cur.BriefingExpiresAt = ""
		cur.BriefingExpiryCondition = ""
	}
}

func listBriefingLinkedDigestSetTx(tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.Query(`SELECT DISTINCT digest_id FROM assistant_briefing_topics`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]bool)
	for rows.Next() {
		var did string
		if sErr := rows.Scan(&did); sErr != nil {
			return nil, sErr
		}
		if did != "" {
			out[did] = true
		}
	}
	return out, rows.Err()
}

func listActiveBriefingItemsTx(tx *sql.Tx) ([]DigestItem, error) {
	rows, err := tx.Query(
		`SELECT ` + digestSelectCols + ` FROM assistant_digest_items
		 WHERE ` + liveBriefingWhereClause + `
		 ORDER BY
		   CASE WHEN lower(severity) IN ('critical', 'error') THEN 0 WHEN briefing_urgency = 'action' OR lower(severity) = 'warn' THEN 1 ELSE 2 END ASC,
		   priority_score DESC,
		   updated_at DESC,
		   id DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var active []DigestItem
	for rows.Next() {
		it, sErr := scanDigestItem(rows)
		if sErr != nil {
			return nil, sErr
		}
		active = append(active, it)
	}
	return active, rows.Err()
}

func markPrunedBriefingItemsTx(tx *sql.Tx, items []DigestItem, reason, nowISO string) (int, error) {
	pruned := 0
	for _, it := range items {
		res, err := tx.Exec(
			`UPDATE assistant_digest_items
			 SET status = 'handled',
			     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
			     read_source = ?,
			     disposition_reason = ?,
			     updated_at = ?
			 WHERE id = ? AND status = 'notified'`,
			nowISO, reason, reason, nowISO, it.ID,
		)
		if err != nil {
			return pruned, err
		}
		n, _ := res.RowsAffected()
		if n <= 0 {
			continue
		}
		if _, rErr := tx.Exec(
			`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('digest', ?, ?, ?, ?, ?)`,
			it.ID, cmp.Or(it.EscalatedChannel, it.SuggestedChannel), it.BriefingMessageID, reason, nowISO,
		); rErr != nil {
			return pruned, rErr
		}
		pruned++
	}
	return pruned, nil
}

func isPrunableBriefingFYI(it DigestItem, linkedSet map[string]bool) bool {
	return !linkedSet[it.ID] && strings.TrimSpace(it.EscalatedTopicID) == "" &&
		it.Status == DigestStatusNotified && !isDigestItemBriefingAction(it)
}

func splitBriefingPruneTargets(active []DigestItem, linkedSet map[string]bool, nowUTC time.Time, nowISO string) (expired, overflow []DigestItem) {
	var kept []DigestItem
	protectedCount := 0
	for _, it := range active {
		prunable := isPrunableBriefingFYI(it, linkedSet)
		if prunable && resolveDigestItemBriefingExpiry(it, nowUTC) <= nowISO {
			expired = append(expired, it)
			continue
		}
		if !prunable {
			protectedCount++
		}
		kept = append(kept, it)
	}
	if len(kept) > briefingBoardMaxItems {
		fyiBudget := max(briefingBoardMaxItems-protectedCount, 0)
		fyiKept := 0
		for _, it := range kept {
			if !isPrunableBriefingFYI(it, linkedSet) {
				continue
			}
			if fyiKept < fyiBudget {
				fyiKept++
				continue
			}
			overflow = append(overflow, it)
		}
	}
	return expired, overflow
}

// PruneLiveBriefingBoard closes expired unlinked FYI cards and enforces the board item cap without dropping action cards.
func (s *Store) PruneLiveBriefingBoard(now time.Time) (int, error) {
	if s == nil {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowUTC := now.UTC()
	nowISO := formatTimerUTC(nowUTC)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	linkedSet, lErr := listBriefingLinkedDigestSetTx(tx)
	if lErr != nil {
		return 0, lErr
	}
	active, aErr := listActiveBriefingItemsTx(tx)
	if aErr != nil {
		return 0, aErr
	}

	expired, overflow := splitBriefingPruneTargets(active, linkedSet, nowUTC, nowISO)
	prunedExpired, pErr := markPrunedBriefingItemsTx(tx, expired, "briefing_expired", nowISO)
	if pErr != nil {
		return 0, pErr
	}
	prunedOverflow, oErr := markPrunedBriefingItemsTx(tx, overflow, "briefing_overflow", nowISO)
	if oErr != nil {
		return 0, oErr
	}
	if cErr := tx.Commit(); cErr != nil {
		return 0, cErr
	}
	return prunedExpired + prunedOverflow, nil
}

// PruneLiveBriefingBoard prunes expired and overflowing FYI briefing cards and emits SSE updates when changed.
func (e *Engine) PruneLiveBriefingBoard(now time.Time) int {
	if e == nil || e.store == nil {
		return 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	pruned, err := e.store.PruneLiveBriefingBoard(now)
	if err != nil || pruned <= 0 {
		return 0
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "briefing_pruned", "count": pruned}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing_pruned", "count": pruned}})
	return pruned
}
