package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	briefingFYITTL        = 4 * time.Hour
	briefingActionTTL     = 24 * time.Hour
	briefingBoardMaxItems = 12
)

// LiveBriefingItem represents one active, auto-expiring card on the real-time Briefing drawer board.
type LiveBriefingItem struct {
	DigestID           string `json:"digest_id"`
	Category           string `json:"category"`
	Severity           string `json:"severity"`
	Subject            string `json:"subject,omitempty"`
	Title              string `json:"title"`
	Summary            string `json:"summary,omitempty"`
	ChannelID          string `json:"channel_id"`
	GroupKey           string `json:"group_key"`
	GroupLabel         string `json:"group_label"`
	Urgency            string `json:"urgency"`
	IgnoreItemTarget   string `json:"ignore_item_target,omitempty"`
	IgnoreSourceTarget string `json:"ignore_source_target,omitempty"`
	TriageNote         string `json:"triage_note,omitempty"`
	EventCount         int    `json:"event_count"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
	ExpiresAt          string `json:"expires_at,omitempty"`
}

// LiveBriefingCounts summarizes the active Live Briefing drawer and deferred backlog.
type LiveBriefingCounts struct {
	Total    int `json:"total"`
	Action   int `json:"action"`
	FYI      int `json:"fyi"`
	Deferred int `json:"deferred"`
}

// LiveBriefingBoard is the snapshot returned by GET /v1/assistant/briefing.
type LiveBriefingBoard struct {
	Items          []LiveBriefingItem `json:"items"`
	Counts         LiveBriefingCounts `json:"counts"`
	MaxItems       int                `json:"max_items"`
	FYITTLHours    int                `json:"fyi_ttl_hours"`
	ActionTTLHours int                `json:"action_ttl_hours"`
	LastSweepAt    string             `json:"last_sweep_at,omitempty"`
}

func isDigestItemBriefingAction(it DigestItem) bool {
	if strings.EqualFold(strings.TrimSpace(it.BriefingUrgency), "action") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(it.Severity)) {
	case "critical", "error", "warn":
		return true
	default:
		return false
	}
}

func resolveDigestItemBriefingExpiry(it DigestItem, now time.Time) string {
	if exp := strings.TrimSpace(it.BriefingExpiresAt); exp != "" {
		return exp
	}
	base := parseStoreTimestampUTC(cmp.Or(it.LastReviewedAt, it.UpdatedAt, it.CreatedAt), now.UTC())
	ttl := briefingFYITTL
	if isDigestItemBriefingAction(it) {
		ttl = briefingActionTTL
	}
	return formatTimerUTC(base.Add(ttl))
}

// SupersedeBriefingBySubject marks older active notified briefing cards sharing (category, subject) as handled.
func (s *Store) SupersedeBriefingBySubject(category, subject, keepID, nowISO string) (int, error) {
	cat := strings.TrimSpace(category)
	subj := strings.TrimSpace(subject)
	if s == nil || cat == "" || subj == "" {
		return 0, nil
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), formatTimerUTC(time.Now().UTC()))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	res, err := s.db.Exec(
		`UPDATE assistant_digest_items
		 SET status = 'handled',
		     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
		     read_source = 'briefing_superseded',
		     disposition_reason = 'briefing_superseded',
		     updated_at = ?
		 WHERE status = 'notified' AND escalated_topic_id = '' AND category = ? AND subject = ? AND id != ?`,
		ts, ts, cat, subj, strings.TrimSpace(keepID),
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// PruneLiveBriefingBoard expires old notified items (4h FYI / 24h action) and enforces the 12-item cap.
func (s *Store) PruneLiveBriefingBoard(now time.Time) (int, error) {
	if s == nil {
		return 0, nil
	}
	nowUTC := now.UTC()
	nowISO := formatTimerUTC(nowUTC)
	legacyFYICutoff := formatTimerUTC(nowUTC.Add(-briefingFYITTL))
	legacyActionCutoff := formatTimerUTC(nowUTC.Add(-briefingActionTTL))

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

	res, err := tx.Exec(
		`UPDATE assistant_digest_items
		 SET status = 'handled',
		     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
		     read_source = 'briefing_expired',
		     disposition_reason = 'briefing_expired',
		     updated_at = ?
		 WHERE status = 'notified' AND escalated_topic_id = ''
		   AND (
		     (briefing_expires_at != '' AND briefing_expires_at <= ?)
		     OR (briefing_expires_at = '' AND (
		       ((briefing_urgency = 'action' OR lower(severity) IN ('critical', 'error', 'warn')) AND updated_at <= ?)
		       OR (briefing_urgency != 'action' AND lower(severity) NOT IN ('critical', 'error', 'warn') AND updated_at <= ?)
		     ))
		   )`,
		nowISO, nowISO, nowISO, legacyActionCutoff, legacyFYICutoff,
	)
	if err != nil {
		return 0, err
	}
	prunedCount := 0
	if n, _ := res.RowsAffected(); n > 0 {
		prunedCount += int(n)
	}

	rows, qErr := tx.Query(
		`SELECT id FROM assistant_digest_items
		 WHERE status = 'notified' AND escalated_topic_id = ''
		 ORDER BY
		   CASE WHEN briefing_urgency = 'action' OR lower(severity) IN ('critical', 'error', 'warn') THEN 0 ELSE 1 END ASC,
		   updated_at DESC,
		   id DESC`,
	)
	if qErr != nil {
		return 0, qErr
	}
	defer func() { _ = rows.Close() }()
	var overflowIDs []string
	idx := 0
	for rows.Next() {
		var id string
		if sErr := rows.Scan(&id); sErr != nil {
			return 0, sErr
		}
		if idx >= briefingBoardMaxItems {
			overflowIDs = append(overflowIDs, id)
		}
		idx++
	}
	if rErr := rows.Err(); rErr != nil {
		return 0, rErr
	}
	_ = rows.Close()

	for _, id := range overflowIDs {
		capRes, uErr := tx.Exec(
			`UPDATE assistant_digest_items
			 SET status = 'handled',
			     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
			     read_source = 'briefing_cap',
			     disposition_reason = 'briefing_cap_pruned',
			     updated_at = ?
			 WHERE id = ? AND status = 'notified'`,
			nowISO, nowISO, id,
		)
		if uErr != nil {
			return 0, uErr
		}
		if n, _ := capRes.RowsAffected(); n > 0 {
			prunedCount += int(n)
		}
	}
	if cErr := tx.Commit(); cErr != nil {
		return 0, cErr
	}
	return prunedCount, nil
}

// ListLiveBriefingItems returns active notified digest items ordered action-first, then newest updated.
func (s *Store) ListLiveBriefingItems(limit int) ([]DigestItem, error) {
	if limit <= 0 || limit > 50 {
		limit = briefingBoardMaxItems
	}
	return queryStoreRows(s, scanDigestItem,
		`SELECT `+digestSelectCols+` FROM assistant_digest_items
		 WHERE status = 'notified' AND escalated_topic_id = ''
		 ORDER BY
		   CASE WHEN briefing_urgency = 'action' OR lower(severity) IN ('critical', 'error', 'warn') THEN 0 ELSE 1 END ASC,
		   updated_at DESC,
		   id DESC
		 LIMIT ?`,
		limit,
	)
}

// ClearLiveBriefingItems clears active briefing items for scope ("fyi", "group", or "all").
func (s *Store) ClearLiveBriefingItems(scope, groupKey, nowISO string) (int, error) {
	if s == nil {
		return 0, nil
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), formatTimerUTC(time.Now().UTC()))
	cleanScope := strings.ToLower(strings.TrimSpace(scope))
	cleanGroup := strings.TrimSpace(groupKey)

	query := `UPDATE assistant_digest_items
		SET status = 'handled',
		    read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
		    read_source = 'briefing_clear',
		    disposition_reason = 'user_briefing_clear',
		    updated_at = ?
		WHERE status = 'notified' AND escalated_topic_id = ''`
	args := []any{ts, ts}
	switch cleanScope {
	case "fyi":
		query += ` AND briefing_urgency != 'action' AND lower(severity) NOT IN ('critical', 'error', 'warn')`
	case "group":
		if cleanGroup == "" {
			return 0, nil
		}
		query += ` AND (lower(briefing_group_key) = lower(?) OR (briefing_group_key = '' AND lower(category) = lower(?)))`
		args = append(args, cleanGroup, cleanGroup)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *Store) countActiveDeferredDigestItems(nowISO string) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0
	}
	var count int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM assistant_digest_items WHERE status = 'open' AND read_at = '' AND hold_until > ?`,
		nowISO,
	).Scan(&count)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0
	}
	return count
}

func buildLiveBriefingItem(it DigestItem, now time.Time) LiveBriefingItem {
	gk, gl, urg := deriveBriefingGroupMeta(it, triageDecisionItem{Urgency: it.BriefingUrgency})
	if existingGK := strings.TrimSpace(it.BriefingGroupKey); existingGK != "" {
		gk = existingGK
	}
	if existingGL := strings.TrimSpace(it.BriefingGroupLabel); existingGL != "" {
		gl = existingGL
	}
	if isDigestItemBriefingAction(it) {
		urg = "action"
	} else if existingUrg := strings.ToLower(strings.TrimSpace(it.BriefingUrgency)); existingUrg != "" {
		urg = existingUrg
	}
	itemTarget, sourceTarget := deriveDigestIgnorePreviewTargets(it)
	chID := normalizeDigestChannel(cmp.Or(it.EscalatedChannel, it.SuggestedChannel))
	return LiveBriefingItem{
		DigestID:           it.ID,
		Category:           cmp.Or(it.Category, "other"),
		Severity:           cmp.Or(it.Severity, "info"),
		Subject:            it.Subject,
		Title:              cmp.Or(it.Title, it.ID),
		Summary:            it.Summary,
		ChannelID:          chID,
		GroupKey:           gk,
		GroupLabel:         gl,
		Urgency:            urg,
		IgnoreItemTarget:   itemTarget,
		IgnoreSourceTarget: sourceTarget,
		TriageNote:         it.TriageNote,
		EventCount:         max(it.EventCount, 1),
		CreatedAt:          it.CreatedAt,
		UpdatedAt:          it.UpdatedAt,
		ExpiresAt:          resolveDigestItemBriefingExpiry(it, now),
	}
}

// GetLiveBriefingBoard prunes expired/capped briefing items and returns the active Live Briefing snapshot.
func (e *Engine) GetLiveBriefingBoard(now time.Time) (LiveBriefingBoard, error) {
	board := LiveBriefingBoard{
		Items:          []LiveBriefingItem{},
		MaxItems:       briefingBoardMaxItems,
		FYITTLHours:    int(briefingFYITTL / time.Hour),
		ActionTTLHours: int(briefingActionTTL / time.Hour),
	}
	if e == nil || e.store == nil {
		return board, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if pruned, _ := e.store.PruneLiveBriefingBoard(now); pruned > 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing_pruned", "count": pruned}})
	}
	raw, err := e.store.ListLiveBriefingItems(briefingBoardMaxItems)
	if err != nil {
		return board, err
	}
	items := make([]LiveBriefingItem, 0, len(raw))
	var counts LiveBriefingCounts
	for _, it := range raw {
		entry := buildLiveBriefingItem(it, now)
		items = append(items, entry)
		counts.Total++
		if entry.Urgency == "action" {
			counts.Action++
		} else {
			counts.FYI++
		}
	}
	counts.Deferred = e.store.countActiveDeferredDigestItems(formatTimerUTC(now.UTC()))
	board.Items = items
	board.Counts = counts
	board.LastSweepAt = e.GetTriageStatus().LastRunAt
	return board, nil
}

// GetLiveBriefingCounts returns lightweight counts for the topbar Briefing badge and overview payload.
func (e *Engine) GetLiveBriefingCounts(now time.Time) LiveBriefingCounts {
	board, err := e.GetLiveBriefingBoard(now)
	if err != nil {
		return LiveBriefingCounts{}
	}
	return board.Counts
}

// ClearLiveBriefingBoard clears active items matching scope ("fyi", "group", or "all") and emits live SSE updates.
func (e *Engine) ClearLiveBriefingBoard(scope, groupKey string) (int, LiveBriefingBoard, error) {
	if e == nil || e.store == nil {
		return 0, LiveBriefingBoard{}, errors.New("assistant store unavailable")
	}
	now := time.Now().UTC()
	cleared, err := e.store.ClearLiveBriefingItems(scope, groupKey, formatTimerUTC(now))
	if err != nil {
		return 0, LiveBriefingBoard{}, err
	}
	if cleared > 0 {
		e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "briefing_clear", "scope": scope, "count": cleared}})
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing_cleared", "scope": scope, "count": cleared}})
	}
	board, bErr := e.GetLiveBriefingBoard(now)
	return cleared, board, bErr
}
