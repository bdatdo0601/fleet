package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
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

func insertDigestRawEventsTx(tx *sql.Tx, digestID string, rawEvents []DigestRawEvent) (int, error) {
	if len(rawEvents) == 0 {
		return 0, nil
	}
	inserted := 0
	for _, re := range rawEvents {
		if re.RawEventID <= 0 {
			continue
		}
		res, err := tx.Exec(
			`INSERT OR IGNORE INTO assistant_digest_events(
				digest_id, raw_event_id, event_type, source, actor, title, summary, url, severity, trusted, trust_source, created_at, evidence_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			digestID, re.RawEventID, re.EventType, re.Source, re.Actor,
			truncateText(re.Title, 200), truncateText(re.Summary, 400), events.SanitizeExternalWebURL(re.URL), cmp.Or(re.Severity, "info"),
			boolToSQLInt(re.Trusted), truncateText(re.TrustSource, 160), cmp.Or(re.CreatedAt, registry.NowISO()), encodeEvidence(re.Evidence),
		)
		if err != nil {
			return inserted, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	return inserted, nil
}

func findCoalesceTargetTx(tx *sql.Tx, item DigestItem, nowISO string) (DigestItem, bool, error) {
	if item.TraceKey != "" {
		existing, err := scanDigestItem(tx.QueryRow(
			`SELECT `+digestSelectCols+` FROM assistant_digest_items
			 WHERE read_at = '' AND status = 'open' AND trace_key = ?
			 ORDER BY updated_at DESC LIMIT 1`,
			item.TraceKey,
		))
		if err == nil {
			return existing, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return DigestItem{}, false, err
		}
	}
	if item.Subject != "" && !sharedSubject(item.Subject) && !hasHistoryKey(item.TraceKey) {
		existing, err := scanDigestItem(tx.QueryRow(
			`SELECT `+digestSelectCols+` FROM assistant_digest_items
			 WHERE read_at = '' AND status = 'open' AND category = ? AND subject = ?
			 ORDER BY updated_at DESC LIMIT 1`,
			item.Category, item.Subject,
		))
		if err == nil {
			return existing, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return DigestItem{}, false, err
		}
	}
	// A new session result updates that session's live card in place. Error and
	// critical events (including waiting-dwell alerts) stay separate for fresh triage.
	if item.TraceKey != "" &&
		!strings.EqualFold(strings.TrimSpace(item.Severity), "error") &&
		!strings.EqualFold(strings.TrimSpace(item.Severity), "critical") {
		sinceISO := livingDigestCoalesceSinceISO(nowISO)
		existing, err := scanDigestItem(tx.QueryRow(
			`SELECT `+digestSelectCols+` FROM assistant_digest_items
			 WHERE trace_key = ? AND updated_at >= ?
			   AND status = 'notified' AND escalated_topic_id = ''
			   AND NOT EXISTS (SELECT 1 FROM assistant_briefing_topics bt WHERE bt.digest_id = assistant_digest_items.id)
			 ORDER BY updated_at DESC LIMIT 1`,
			item.TraceKey, sinceISO,
		))
		if err == nil {
			return existing, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return DigestItem{}, false, err
		}
	}
	return DigestItem{}, false, nil
}

func (s *Store) tryCoalesceDigestItemTx(tx *sql.Tx, item DigestItem, rawEvents []DigestRawEvent, itemTrusted bool, nowISO string) (DigestItem, bool, error) {
	if (item.Subject == "" && item.TraceKey == "") || item.Status != DigestStatusOpen || item.ReadAt != "" {
		return DigestItem{}, false, nil
	}
	existing, found, err := findCoalesceTargetTx(tx, item, nowISO)
	if err != nil || !found {
		return DigestItem{}, false, err
	}

	return coalesceDigestTx(tx, existing, item, rawEvents, itemTrusted, nowISO)
}

func coalesceDigestTx(tx *sql.Tx, existing, item DigestItem, rawEvents []DigestRawEvent, itemTrusted bool, nowISO string) (DigestItem, bool, error) {
	newlyInserted, rErr := insertDigestRawEventsTx(tx, existing.ID, rawEvents)
	if rErr != nil {
		return DigestItem{}, false, rErr
	}
	if len(rawEvents) > 0 && newlyInserted == 0 {
		// Idempotent replay of an already-coalesced raw event.
		return existing, true, nil
	}

	existing.Revision++
	var joinCount int
	if qErr := tx.QueryRow(`SELECT COUNT(*) FROM assistant_digest_events WHERE digest_id = ?`, existing.ID).Scan(&joinCount); qErr == nil && joinCount > 0 {
		existing.EventCount = joinCount
	} else {
		existing.EventCount += max(item.EventCount, 1)
	}
	mergedTrusted := mergeCoalescedDigestFields(&existing, item, rawEvents, itemTrusted, nowISO)
	applyCoalescedBriefingExpiry(&existing, nowISO)
	bumpCoalescedWatchBudget(&existing)
	existing.UpdatedAt = nowISO
	bulletsB, _ := json.Marshal(existing.Bullets)
	idsB, _ := json.Marshal(existing.EventIDs)
	bindingsB, _ := json.Marshal(existing.Bindings)
	if len(existing.Bindings) == 0 {
		bindingsB = []byte("[]")
	}
	untrustedEvJSON := marshalUntrustedEventsJSON(existing.UntrustedEvents)
	extLinksJSON := marshalExternalLinksJSON(existing.ExternalLinks)
	if _, uErr := tx.Exec(
		`UPDATE assistant_digest_items
		 SET suggested_channel = ?, trace_key = ?, title = ?, summary = ?, bullets_json = ?, event_ids_json = ?,
		     event_count = ?, reviewed_event_count = ?, revision = ?, reviewed_revision = ?,
		     session_id = ?, repo = ?, severity = ?, disposition_reason = ?, trusted = ?,
		     hold_until = ?, bindings_json = ?, untrusted_events_json = ?, external_links_json = ?, triage_tier = ?,
		     first_unreviewed_at = ?, settle_until = ?, briefing_expires_at = ?, briefing_expiry_condition = ?,
		     briefing_next_check_at = ?, watch_max_checks = ?, updated_at = ?
		 WHERE id = ?`,
		existing.SuggestedChannel, existing.TraceKey, existing.Title, existing.Summary, string(bulletsB), string(idsB),
		existing.EventCount, existing.ReviewedEventCount, existing.Revision, existing.ReviewedRevision,
		existing.SessionID, existing.Repo, existing.Severity, existing.DispositionReason, boolToSQLInt(mergedTrusted),
		existing.HoldUntil, string(bindingsB), untrustedEvJSON, extLinksJSON, existing.TriageTier,
		existing.FirstUnreviewedAt, existing.SettleUntil, existing.BriefingExpiresAt, existing.BriefingExpiryCondition,
		existing.BriefingNextCheckAt, existing.WatchMaxChecks, existing.UpdatedAt, existing.ID,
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
		{"defer_wait_for", "TEXT NOT NULL DEFAULT ''"},
		{"defer_on_timeout", "TEXT NOT NULL DEFAULT ''"},
		{"triage_note", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_message_id", "INTEGER NOT NULL DEFAULT 0"},
		{"briefing_group_key", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_group_label", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_urgency", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_expires_at", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_expiry_condition", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_line", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_suggested_action", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_next_check_at", "TEXT NOT NULL DEFAULT ''"},
		{"briefing_check_count", "INTEGER NOT NULL DEFAULT 0"},
		{"briefing_state", "TEXT NOT NULL DEFAULT ''"},
		{"priority_score", "INTEGER NOT NULL DEFAULT 0"},
		{"priority_reason", "TEXT NOT NULL DEFAULT ''"},
		{"live_status", "TEXT NOT NULL DEFAULT ''"},
		{"watch_condition", "TEXT NOT NULL DEFAULT ''"},
		{"watch_max_checks", "INTEGER NOT NULL DEFAULT 6"},
		{"bindings_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"untrusted_events_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"external_links_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"triage_tier", "TEXT NOT NULL DEFAULT 'fast'"},
		{"first_unreviewed_at", "TEXT NOT NULL DEFAULT ''"},
		{"settle_until", "TEXT NOT NULL DEFAULT ''"},
		{"revision", "INTEGER NOT NULL DEFAULT 1"},
		{"reviewed_revision", "INTEGER NOT NULL DEFAULT 0"},
		{"hold_count", "INTEGER NOT NULL DEFAULT 0"},
		{"brief_json", "TEXT NOT NULL DEFAULT ''"},
		{"brief_revision", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := ensureColumn(db, "assistant_digest_items", spec.col, spec.def); err != nil {
			return err
		}
	}
	// Migrate legacy digest statuses into the canonical 5-status model once per database.
	if err := runOnceMetaMigration(db, metaKeyDigestLegacyStatusMigrated, func() error {
		for _, q := range []string{
			`UPDATE assistant_digest_items SET status = 'open' WHERE status = 'unread'`,
			`UPDATE assistant_digest_items SET status = 'handled' WHERE status IN ('read', 'dismissed')`,
			`UPDATE assistant_digest_items SET status = CASE WHEN escalated_inbox_id > 0 THEN 'investigating' ELSE 'notified' END WHERE status = 'escalated'`,
			`UPDATE assistant_digest_items SET revision = MAX(event_count, 1), reviewed_revision = CASE WHEN reviewed_event_count >= event_count THEN MAX(event_count, 1) ELSE reviewed_revision END WHERE revision <= 1 AND event_count > 1`,
		} {
			if _, err := db.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, q := range []string{
		`CREATE INDEX IF NOT EXISTS idx_assistant_digest_briefing ON assistant_digest_items(briefing_message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_digest_settle ON assistant_digest_items(status, read_at, triage_tier, settle_until)`,
		`CREATE INDEX IF NOT EXISTS idx_assistant_digest_briefing_live ON assistant_digest_items(status, escalated_topic_id, briefing_expires_at)`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// EffectiveUntrustedEvents returns stored untrusted event refs or synthesizes a category/subject ref when trusted=false.
func (d DigestItem) EffectiveUntrustedEvents() []UntrustedEventRef {
	if len(d.UntrustedEvents) > 0 {
		return d.UntrustedEvents
	}
	if !d.IsTrusted() {
		return NormalizeUntrustedEventRefs([]UntrustedEventRef{{
			Source:      cmp.Or(d.Category, "triage"),
			Type:        cmp.Or(d.Subject, d.Category),
			TrustSource: "digest:" + d.ID,
		}})
	}
	return nil
}

// ListDigestItemsDueForTriage returns open digest items with unsettled/ready unreviewed events.
func (s *Store) ListDigestItemsDueForTriage(nowISO string, includeAllOpen bool, limit int) ([]DigestItem, error) {
	return s.ListDigestItemsDueForTriageWithSettle(nowISO, includeAllOpen, true, limit)
}

// ListDigestItemsDueForTriageWithSettle returns open digest items eligible for triage, optionally enforcing settle_until.
func (s *Store) ListDigestItemsDueForTriageWithSettle(nowISO string, includeAllOpen, respectSettle bool, limit int) ([]DigestItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 40
	}
	cleanNow := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())
	unreviewedExpr := `(revision > reviewed_revision OR event_count > reviewed_event_count)`
	if includeAllOpen {
		if respectSettle {
			return queryStoreRows(s, scanDigestItem,
				`SELECT `+digestSelectCols+` FROM assistant_digest_items
				 WHERE status = 'open' AND read_at = ''
				   AND (hold_until = '' OR hold_until <= ? OR defer_on_timeout = 'briefing')
				   AND (settle_until = '' OR settle_until <= ?)
				 ORDER BY updated_at ASC LIMIT ?`,
				cleanNow, cleanNow, limit,
			)
		}
		return queryStoreRows(s, scanDigestItem,
			`SELECT `+digestSelectCols+` FROM assistant_digest_items
			 WHERE status = 'open' AND read_at = ''
			   AND (hold_until = '' OR hold_until <= ? OR defer_on_timeout = 'briefing')
			 ORDER BY updated_at ASC LIMIT ?`,
			cleanNow, limit,
		)
	}
	if respectSettle {
		return queryStoreRows(s, scanDigestItem,
			`SELECT `+digestSelectCols+` FROM assistant_digest_items
			 WHERE status = 'open' AND read_at = ''
			   AND ((`+unreviewedExpr+` AND (hold_until = '' OR hold_until <= ?) AND (settle_until = '' OR settle_until <= ?))
			     OR (hold_until != '' AND hold_until <= ? AND defer_on_timeout != 'briefing'))
			 ORDER BY updated_at ASC LIMIT ?`,
			cleanNow, cleanNow, cleanNow, limit,
		)
	}
	return queryStoreRows(s, scanDigestItem,
		`SELECT `+digestSelectCols+` FROM assistant_digest_items
		 WHERE status = 'open' AND read_at = ''
		   AND ((`+unreviewedExpr+` AND (hold_until = '' OR hold_until <= ?))
		     OR (hold_until != '' AND hold_until <= ? AND defer_on_timeout != 'briefing'))
		 ORDER BY updated_at ASC LIMIT ?`,
		cleanNow, cleanNow, limit,
	)
}

// TriageTriggerState describes whether triage should fire now and the pending digest queue metrics.
type TriageTriggerState struct {
	DueNow            bool
	MaxPendingReached bool
	NextDueAt         string
	SettlingCount     int
	PendingDigests    int
	DeferredCount     int
}

// GetTriageTriggerState checks EDF settle deadlines, deferred expiries, and distinct unreviewed open digest count against maxPendingDigests.
func (s *Store) GetTriageTriggerState(nowISO string, urgentOnly bool, maxPendingDigests int) (TriageTriggerState, error) {
	var st TriageTriggerState
	cleanNow := cmp.Or(strings.TrimSpace(nowISO), registry.NowISO())
	urgentFilter := ""
	if urgentOnly {
		urgentFilter = " AND LOWER(severity) IN ('error', 'critical')"
	}
	unreviewedExpr := `(revision > reviewed_revision OR event_count > reviewed_event_count)`
	var dueFlag int
	err := s.db.QueryRow(
		`SELECT EXISTS(
			SELECT 1 FROM assistant_digest_items
			WHERE status = 'open' AND read_at = ''`+urgentFilter+`
			  AND ((`+unreviewedExpr+` AND (hold_until = '' OR hold_until <= ?) AND (settle_until = '' OR settle_until <= ?))
			    OR (hold_until != '' AND hold_until <= ? AND defer_on_timeout != 'briefing'))
		)`,
		cleanNow, cleanNow, cleanNow,
	).Scan(&dueFlag)
	if err != nil {
		return st, err
	}
	st.DueNow = dueFlag != 0

	err = s.db.QueryRow(
		`SELECT COUNT(*) FROM assistant_digest_items
		 WHERE status = 'open' AND read_at = ''`+urgentFilter+`
		   AND `+unreviewedExpr+` AND (hold_until = '' OR hold_until <= ?) AND defer_on_timeout != 'briefing'`,
		cleanNow,
	).Scan(&st.PendingDigests)
	if err != nil {
		return st, err
	}
	if maxPendingDigests > 0 && st.PendingDigests >= maxPendingDigests {
		st.MaxPendingReached = true
		st.DueNow = true
	}

	err = s.db.QueryRow(
		`SELECT COUNT(*) FROM assistant_digest_items
		 WHERE status = 'open' AND read_at = '' AND (hold_until > ? OR defer_on_timeout = 'briefing')`,
		cleanNow,
	).Scan(&st.DeferredCount)
	if err != nil {
		return st, err
	}

	err = s.db.QueryRow(
		`SELECT COUNT(*) FROM assistant_digest_items
		 WHERE status = 'open' AND read_at = ''`+urgentFilter+`
		   AND `+unreviewedExpr+` AND (hold_until = '' OR hold_until <= ?) AND settle_until > ?`,
		cleanNow, cleanNow,
	).Scan(&st.SettlingCount)
	if err != nil {
		return st, err
	}

	var nextSettle, nextHold sql.NullString
	err = s.db.QueryRow(
		`SELECT MIN(settle_until) FROM assistant_digest_items
		 WHERE status = 'open' AND read_at = ''`+urgentFilter+`
		   AND `+unreviewedExpr+` AND (hold_until = '' OR hold_until <= ?) AND settle_until > ?`,
		cleanNow, cleanNow,
	).Scan(&nextSettle)
	if err != nil {
		return st, err
	}
	err = s.db.QueryRow(
		`SELECT MIN(hold_until) FROM assistant_digest_items
		 WHERE status = 'open' AND read_at = ''`+urgentFilter+`
		   AND hold_until > ? AND defer_on_timeout != 'briefing'`,
		cleanNow,
	).Scan(&nextHold)
	if err != nil {
		return st, err
	}
	switch {
	case nextSettle.Valid && nextHold.Valid:
		st.NextDueAt = min(nextSettle.String, nextHold.String)
	case nextSettle.Valid:
		st.NextDueAt = nextSettle.String
	case nextHold.Valid:
		st.NextDueAt = nextHold.String
	}
	return st, nil
}

// DeferDigestTransientRetry re-arms settle_until for a transient triage failure without advancing reviewed_revision.
func (s *Store) DeferDigestTransientRetry(id string, expectedRevision int, nextSettleISO, nowISO, triageNote string) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("assistant store is closed")
	}
	note := truncateText(cmp.Or(strings.TrimSpace(triageNote), "Transient LLM error; retrying automatically"), 200)
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`UPDATE assistant_digest_items
		 SET settle_until = ?, triage_note = ?, updated_at = ?
		 WHERE id = ? AND status = 'open' AND read_at = '' AND (? <= 0 OR revision = ?)`,
		strings.TrimSpace(nextSettleISO), note, cmp.Or(strings.TrimSpace(nowISO), registry.NowISO()),
		strings.TrimSpace(id), expectedRevision, expectedRevision,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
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
		`SELECT `+digestSelectCols+` FROM assistant_digest_items
		 WHERE briefing_message_id IN (
		     SELECT id FROM assistant_messages
		     WHERE channel_id = ? AND topic_id = '' AND source = 'triage' AND created_at >= ?
		 )
		 ORDER BY briefing_message_id DESC, created_at ASC
		 LIMIT ?`,
		cleanCh, cleanSince, limit,
	)
}

// TriageDigestUpdate describes the outcome fields persisted for a digest item after a triage pass or user action.
type TriageDigestUpdate struct {
	Finding                 string
	Status                  string
	SuggestedChannel        string
	EscalatedChannel        string
	EscalatedTopicID        string
	EscalatedInboxID        int64
	Title                   string
	Summary                 string
	TriageNote              string
	HoldUntil               *string
	DeferWaitFor            *string
	DeferOnTimeout          *string
	IncrementHoldCount      bool
	ClearDefer              bool
	ReviewedEventCount      int
	BriefingMessageID       int64
	BriefingGroupKey        string
	BriefingGroupLabel      string
	BriefingUrgency         string
	BriefingExpiresAt       string
	BriefingExpiryCondition string
	ClearBriefingExpiry     bool
	BriefingLine            string
	BriefingSuggestedAction string
	BriefingNextCheckAt     string
	IncrementCheckCount     bool
	BriefingState           string
	PriorityScore           *int
	PriorityReason          string
	LiveStatus              string
	WatchCondition          string
	WatchMaxChecks          int
	ReadSource              string
	DispositionReason       string
	NowISO                  string
}

// CommitDigestTriageDecision atomically commits a triage/user disposition guarded by expectedRevision CAS.
// When expectedRevision > 0 and cur.Revision != expectedRevision, returns (cur, false, nil) without overwriting open state.
func (s *Store) CommitDigestTriageDecision(id string, expectedRevision int, upd TriageDigestUpdate) (DigestItem, bool, error) {
	ts := cmp.Or(strings.TrimSpace(upd.NowISO), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return DigestItem{}, false, errors.New("assistant store is closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return DigestItem{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := scanDigestItem(tx.QueryRow(`SELECT `+digestSelectCols+` FROM assistant_digest_items WHERE id = ?`, strings.TrimSpace(id)))
	if err != nil {
		return DigestItem{}, false, err
	}
	if expectedRevision > 0 && cur.Revision != expectedRevision {
		// Stale CAS: new raw event(s) coalesced during Triage. Keep open and re-arm for unseen revision.
		cur.ReviewedRevision = max(cur.ReviewedRevision, expectedRevision)
		cur.LastReviewedAt = ts
		if _, uErr := tx.Exec(
			`UPDATE assistant_digest_items SET reviewed_revision = ?, last_reviewed_at = ? WHERE id = ?`,
			cur.ReviewedRevision, cur.LastReviewedAt, cur.ID,
		); uErr != nil {
			return DigestItem{}, false, uErr
		}
		if cErr := tx.Commit(); cErr != nil {
			return DigestItem{}, false, cErr
		}
		return cur, false, nil
	}

	applyDigestTriageFields(&cur, upd, ts)
	if err := saveWorkerFinding(tx, &cur, upd, ts); err != nil {
		return DigestItem{}, false, err
	}
	isReadTransition := applyDigestReadTransition(&cur, upd.ReadSource, ts)
	cur.UpdatedAt = ts

	if isReadTransition && cur.Status != DigestStatusNoise {
		if _, rErr := tx.Exec(
			`INSERT OR REPLACE INTO assistant_read_receipts(kind, item_id, channel_id, message_id, source, read_at)
			 VALUES ('digest', ?, ?, ?, ?, ?)`,
			cur.ID, cur.EscalatedChannel, cur.BriefingMessageID, cur.ReadSource, cur.ReadAt,
		); rErr != nil {
			return DigestItem{}, false, rErr
		}
	}
	if _, uErr := tx.Exec(
		`UPDATE assistant_digest_items
		 SET status = ?, suggested_channel = ?, escalated_channel = ?, escalated_topic_id = ?, escalated_inbox_id = ?,
		     title = ?, summary = ?, triage_note = ?,
		     hold_until = ?, hold_count = ?, defer_wait_for = ?, defer_on_timeout = ?,
		     reviewed_event_count = ?, reviewed_revision = ?, last_reviewed_at = ?,
		     briefing_message_id = ?, briefing_group_key = ?, briefing_group_label = ?, briefing_urgency = ?, briefing_expires_at = ?, briefing_expiry_condition = ?,
		     briefing_line = ?, briefing_suggested_action = ?, briefing_next_check_at = ?, briefing_check_count = ?, briefing_state = ?,
		     priority_score = ?, priority_reason = ?, live_status = ?, watch_condition = ?, watch_max_checks = ?,
		     disposition_reason = ?, read_at = ?, read_source = ?,
		     first_unreviewed_at = ?, settle_until = ?, updated_at = ?
		 WHERE id = ?`,
		cur.Status, cur.SuggestedChannel, cur.EscalatedChannel, cur.EscalatedTopicID, cur.EscalatedInboxID,
		cur.Title, cur.Summary, cur.TriageNote,
		cur.HoldUntil, cur.HoldCount, cur.DeferWaitFor, cur.DeferOnTimeout,
		cur.ReviewedEventCount, cur.ReviewedRevision, cur.LastReviewedAt,
		cur.BriefingMessageID, cur.BriefingGroupKey, cur.BriefingGroupLabel, cur.BriefingUrgency, cur.BriefingExpiresAt, cur.BriefingExpiryCondition,
		cur.BriefingLine, cur.BriefingSuggestedAction, cur.BriefingNextCheckAt, cur.BriefingCheckCount, cur.BriefingState,
		cur.PriorityScore, cur.PriorityReason, cur.LiveStatus, cur.WatchCondition, cur.WatchMaxChecks,
		cur.DispositionReason, cur.ReadAt, cur.ReadSource,
		cur.FirstUnreviewedAt, cur.SettleUntil, cur.UpdatedAt, cur.ID,
	); uErr != nil {
		return DigestItem{}, false, uErr
	}
	if err := tx.Commit(); err != nil {
		return DigestItem{}, false, err
	}
	return cur, true, nil
}

// UpdateDigestItemTriage persists triage disposition, summary refinements, review watermark, and briefing links.
func (s *Store) UpdateDigestItemTriage(id string, upd TriageDigestUpdate) (DigestItem, error) {
	updated, _, err := s.CommitDigestTriageDecision(id, 0, upd)
	return updated, err
}

// PruneOldDigestItems deletes digest ledger rows and digest read receipts older than cutoffISO.
func (s *Store) PruneOldDigestItems(cutoffISO string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM assistant_trace_state WHERE updated_at < ?`, cutoffISO); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM assistant_digest_events WHERE digest_id IN (SELECT id FROM assistant_digest_items WHERE updated_at < ?)`, cutoffISO); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM assistant_digest_items WHERE updated_at < ?`, cutoffISO); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM assistant_read_receipts WHERE kind = 'digest' AND read_at < ?`, cutoffISO)
	return err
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

func mergeCoalescedDigestFields(existing *DigestItem, item DigestItem, rawEvents []DigestRawEvent, itemTrusted bool, nowISO string) bool {
	existing.Title = cmp.Or(item.Title, existing.Title)
	existing.Summary = cmp.Or(item.Summary, existing.Summary)
	existing.TraceKey = cmp.Or(item.TraceKey, existing.TraceKey)
	existing.SuggestedChannel = cmp.Or(item.SuggestedChannel, existing.SuggestedChannel)
	existing.Bullets = mergeDigestBullets(existing.Bullets, item.Bullets)
	existing.EventIDs = mergeDigestEventIDs(existing.EventIDs, item.EventIDs)
	existing.SessionID = cmp.Or(item.SessionID, existing.SessionID)
	existing.Repo = cmp.Or(item.Repo, existing.Repo)
	existing.Severity = higherSeverity(existing.Severity, item.Severity)
	existing.TriageTier = higherTriageTier(existing.TriageTier, item.TriageTier)

	isSelfFollowUp := item.DispositionReason == "self_followup"
	if !isSelfFollowUp {
		existing.DispositionReason = cmp.Or(item.DispositionReason, existing.DispositionReason)
	} else if existing.ReviewedEventCount > 0 || existing.ReviewedRevision > 0 {
		existing.ReviewedRevision = existing.Revision
		existing.ReviewedEventCount = existing.EventCount
	}

	mergedTrusted := existing.IsTrusted() && itemTrusted
	for _, re := range rawEvents {
		if !re.Trusted {
			mergedTrusted = false
		}
	}
	existing.Trusted = &mergedTrusted
	existing.Bindings = mergeDigestBindings(existing.Bindings, item.Bindings)
	existing.UntrustedEvents = NormalizeUntrustedEventRefs(append(existing.UntrustedEvents, item.UntrustedEvents...))
	existing.ExternalLinks = mergeDigestExternalLinks(existing.ExternalLinks, item.ExternalLinks, mergedTrusted)

	if existing.Status == DigestStatusOpen && !isSelfFollowUp {
		applyCoalescedSettleWindow(existing, item, nowISO)
	}
	return mergedTrusted
}

func applyCoalescedSettleWindow(existing *DigestItem, item DigestItem, nowISO string) {
	if existing.HoldUntil != "" {
		sev := strings.ToLower(strings.TrimSpace(item.Severity))
		if sev == "error" || sev == "critical" {
			existing.HoldUntil = ""
		} else if existing.DeferOnTimeout != "briefing" && existing.DeferWaitFor != "" {
			// Conditional defer waiting for new context wakes after settle_until debounce.
			existing.HoldUntil = ""
		}
	}
	if existing.FirstUnreviewedAt == "" {
		existing.FirstUnreviewedAt = nowISO
	}
	if item.SettleDebounceSeconds > 0 || item.SettleMaxWaitSeconds > 0 || existing.TriageTier == TriageTierImmediate {
		debSec := item.SettleDebounceSeconds
		maxSec := item.SettleMaxWaitSeconds
		if existing.TriageTier == TriageTierImmediate {
			debSec, maxSec = 0, 0
		}
		existing.SettleUntil = computeSettleUntilISO(existing.FirstUnreviewedAt, nowISO, debSec, maxSec)
	} else if item.SettleUntil != "" {
		existing.SettleUntil = item.SettleUntil
	}
}

func applyDigestDeferFields(cur *DigestItem, upd TriageDigestUpdate) {
	if upd.ClearDefer || cur.Status != DigestStatusOpen {
		cur.HoldUntil = ""
		cur.DeferWaitFor = ""
		cur.DeferOnTimeout = ""
	} else {
		if upd.HoldUntil != nil {
			cur.HoldUntil = strings.TrimSpace(*upd.HoldUntil)
		}
		if upd.DeferWaitFor != nil {
			cur.DeferWaitFor = truncateText(strings.TrimSpace(*upd.DeferWaitFor), 160)
		}
		if upd.DeferOnTimeout != nil {
			cur.DeferOnTimeout = strings.ToLower(strings.TrimSpace(*upd.DeferOnTimeout))
		}
	}
	if upd.IncrementHoldCount {
		cur.HoldCount++
	}
}

func applyDigestBriefingMeta(cur *DigestItem, upd TriageDigestUpdate) {
	if upd.BriefingMessageID > 0 {
		cur.BriefingMessageID = upd.BriefingMessageID
	}
	if gk := strings.TrimSpace(upd.BriefingGroupKey); gk != "" {
		cur.BriefingGroupKey = truncateText(gk, 100)
	}
	if gl := strings.TrimSpace(upd.BriefingGroupLabel); gl != "" {
		cur.BriefingGroupLabel = truncateText(gl, 80)
	}
	if bu := strings.ToLower(strings.TrimSpace(upd.BriefingUrgency)); bu != "" {
		cur.BriefingUrgency = bu
	}
	applyDigestBriefingExpiry(cur, upd)
	if bl := strings.TrimSpace(upd.BriefingLine); bl != "" {
		cur.BriefingLine = truncateText(bl, 140)
	}
	if bsa := strings.TrimSpace(upd.BriefingSuggestedAction); bsa != "" {
		cur.BriefingSuggestedAction = truncateText(bsa, 240)
	}
	if bn := strings.TrimSpace(upd.BriefingNextCheckAt); bn != "" {
		cur.BriefingNextCheckAt = bn
	}
	if upd.IncrementCheckCount {
		cur.BriefingCheckCount++
	}
	if bs := strings.ToLower(strings.TrimSpace(upd.BriefingState)); bs != "" {
		cur.BriefingState = bs
	}
	applyDigestBriefingPriorityMeta(cur, upd)
	if r := strings.TrimSpace(upd.DispositionReason); r != "" {
		cur.DispositionReason = truncateText(r, 120)
	}
}

func applyDigestTriageFields(cur *DigestItem, upd TriageDigestUpdate, ts string) {
	if st := strings.TrimSpace(upd.Status); st != "" {
		cur.Status = normalizeDigestStatus(st)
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
	applyDigestDeferFields(cur, upd)
	if upd.ReviewedEventCount > cur.ReviewedEventCount {
		cur.ReviewedEventCount = upd.ReviewedEventCount
	}
	cur.ReviewedRevision = max(cur.ReviewedRevision, cur.Revision)
	if cur.ReviewedEventCount < cur.EventCount {
		cur.ReviewedEventCount = cur.EventCount
	}
	if cur.Status != DigestStatusOpen || cur.ReviewedRevision >= cur.Revision {
		cur.FirstUnreviewedAt = ""
		cur.SettleUntil = ""
	}
	cur.LastReviewedAt = ts
	applyDigestBriefingMeta(cur, upd)
}

func applyDigestReadTransition(cur *DigestItem, readSource, ts string) bool {
	isReadTransition := cur.Status != DigestStatusOpen
	if !isReadTransition {
		cur.ReadAt = ""
		cur.ReadSource = ""
		return false
	}
	cur.ReadAt = cmp.Or(cur.ReadAt, ts)
	if cur.Status == DigestStatusNoise {
		cur.ReadSource = cmp.Or(strings.TrimSpace(readSource), "noise")
	} else {
		cur.ReadSource = cmp.Or(strings.TrimSpace(readSource), cur.ReadSource, "triage")
	}
	return true
}
