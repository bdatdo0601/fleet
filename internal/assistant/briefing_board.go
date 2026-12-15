package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	briefingInitialRecheckInterval = 2 * time.Hour
	briefingBoardMaxItems          = 24
)

var briefingRecheckBackoff = []time.Duration{
	2 * time.Hour,
	6 * time.Hour,
	12 * time.Hour,
	24 * time.Hour,
}

func computeBriefingNextCheckAt(now time.Time, checkCount int, briefingState string) string {
	idx := checkCount
	if strings.EqualFold(strings.TrimSpace(briefingState), "needs_input") && idx < 1 {
		idx = 1
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= len(briefingRecheckBackoff) {
		idx = len(briefingRecheckBackoff) - 1
	}
	return formatTimerUTC(now.UTC().Add(briefingRecheckBackoff[idx]))
}

// LiveBriefingItem represents one active card on the real-time Briefing drawer board.
type LiveBriefingItem struct {
	DigestID           string `json:"digest_id"`
	Category           string `json:"category"`
	Severity           string `json:"severity"`
	Subject            string `json:"subject,omitempty"`
	Title              string `json:"title"`
	BriefLine          string `json:"brief_line,omitempty"`
	Summary            string `json:"summary,omitempty"`
	SuggestedAction    string `json:"suggested_action,omitempty"`
	BriefingState      string `json:"briefing_state,omitempty"`
	ChannelID          string `json:"channel_id"`
	GroupKey           string `json:"group_key"`
	GroupLabel         string `json:"group_label"`
	Urgency            string `json:"urgency"`
	IgnoreItemTarget   string `json:"ignore_item_target,omitempty"`
	IgnoreSourceTarget string `json:"ignore_source_target,omitempty"`
	TriageNote         string `json:"triage_note,omitempty"`
	EventCount         int    `json:"event_count"`
	CheckCount         int    `json:"check_count,omitempty"`
	NextCheckAt        string `json:"next_check_at,omitempty"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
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
	Items         []LiveBriefingItem `json:"items"`
	Counts        LiveBriefingCounts `json:"counts"`
	MaxItems      int                `json:"max_items"`
	RecheckPolicy string             `json:"recheck_policy"`
	LastSweepAt   string             `json:"last_sweep_at,omitempty"`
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

func resolveDigestItemNextCheckAt(it DigestItem, now time.Time) string {
	if next := strings.TrimSpace(it.BriefingNextCheckAt); next != "" {
		return next
	}
	base := parseStoreTimestampUTC(cmp.Or(it.LastReviewedAt, it.UpdatedAt, it.CreatedAt), now.UTC())
	return computeBriefingNextCheckAt(base, it.BriefingCheckCount, it.BriefingState)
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

// PruneLiveBriefingBoard preserves unresolved active briefing items instead of auto-closing them on wall-clock TTL.
// Resolution is driven deterministically by event-stream signals, active background rechecks, or user clear actions.
func (s *Store) PruneLiveBriefingBoard(_ time.Time) (int, error) {
	return 0, nil
}

// SetBriefingNextCheckAt updates briefing_next_check_at for the specified digest IDs.
func (s *Store) SetBriefingNextCheckAt(ids []string, nextCheckAt string) error {
	if s == nil || s.db == nil || len(ids) == 0 {
		return nil
	}
	cleanTS := strings.TrimSpace(nextCheckAt)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	for _, id := range ids {
		cleanID := strings.TrimSpace(id)
		if cleanID == "" {
			continue
		}
		if _, err := s.db.Exec(
			`UPDATE assistant_digest_items SET briefing_next_check_at = ? WHERE id = ?`,
			cleanTS, cleanID,
		); err != nil {
			return err
		}
	}
	return nil
}

// ListDueBriefingRecheckItems returns active notified briefing items due for synthesis or resolution recheck.
func (s *Store) ListDueBriefingRecheckItems(nowISO string, limit int) ([]DigestItem, error) {
	if limit <= 0 || limit > 50 {
		limit = 8
	}
	cleanNow := cmp.Or(strings.TrimSpace(nowISO), formatTimerUTC(time.Now().UTC()))
	return queryStoreRows(s, scanDigestItem,
		`SELECT `+digestSelectCols+` FROM assistant_digest_items
		 WHERE status = 'notified' AND escalated_topic_id = ''
		   AND (briefing_line = '' OR briefing_next_check_at = '' OR briefing_next_check_at <= ?)
		 ORDER BY
		   CASE WHEN briefing_line = '' THEN 0 ELSE 1 END ASC,
		   CASE WHEN briefing_urgency = 'action' OR lower(severity) IN ('critical', 'error', 'warn') THEN 0 ELSE 1 END ASC,
		   updated_at DESC
		 LIMIT ?`,
		cleanNow, limit,
	)
}

func matchActiveBriefingConversation(it DigestItem, provider, channelID, threadTS string) bool {
	if strings.TrimSpace(channelID) == "" {
		return false
	}
	for _, b := range it.Bindings {
		if provider != "" && !strings.EqualFold(strings.TrimSpace(b.Provider), provider) {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(b.ChannelID), strings.TrimSpace(channelID)) {
			continue
		}
		if threadTS != "" && b.ThreadTS != "" && !strings.EqualFold(strings.TrimSpace(b.ThreadTS), strings.TrimSpace(threadTS)) {
			continue
		}
		return true
	}
	if strings.Contains(strings.ToLower(it.Subject), strings.ToLower(":"+strings.TrimSpace(channelID))) {
		if threadTS == "" || strings.Contains(strings.ToLower(it.Subject), strings.ToLower(threadTS)) {
			return true
		}
	}
	return false
}

// BumpActiveBriefingRecheckByMatch marks active notified items matching category/subject/conversation due immediately.
func (s *Store) BumpActiveBriefingRecheckByMatch(category, subject, provider, channelID, threadTS, nowISO string) int {
	if s == nil || s.db == nil {
		return 0
	}
	active, err := s.ListLiveBriefingItems(50)
	if err != nil || len(active) == 0 {
		return 0
	}
	cleanCat := strings.ToLower(strings.TrimSpace(category))
	cleanSubj := strings.TrimSpace(subject)
	ts := cmp.Or(strings.TrimSpace(nowISO), formatTimerUTC(time.Now().UTC()))
	var matchIDs []string
	for _, it := range active {
		subjMatch := cleanSubj != "" && strings.EqualFold(strings.TrimSpace(it.Subject), cleanSubj) &&
			(cleanCat == "" || strings.EqualFold(strings.TrimSpace(it.Category), cleanCat))
		convMatch := matchActiveBriefingConversation(it, provider, channelID, threadTS)
		if subjMatch || convMatch {
			matchIDs = append(matchIDs, it.DigestIDOrID())
		}
	}
	if len(matchIDs) == 0 {
		return 0
	}
	_ = s.SetBriefingNextCheckAt(matchIDs, ts)
	return len(matchIDs)
}

func (d DigestItem) DigestIDOrID() string {
	return d.ID
}

// AutoResolveActiveBriefingItems deterministically closes active notified briefing cards matched by an incoming resolution signal.
func (s *Store) AutoResolveActiveBriefingItems(match func(DigestItem) bool, reason, note, nowISO string) (int, error) {
	if s == nil || s.db == nil || match == nil {
		return 0, nil
	}
	active, err := s.ListLiveBriefingItems(50)
	if err != nil {
		return 0, err
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), formatTimerUTC(time.Now().UTC()))
	resolved := 0
	for _, it := range active {
		if !match(it) {
			continue
		}
		if _, committed, cErr := s.CommitDigestTriageDecision(it.ID, it.Revision, TriageDigestUpdate{
			Status:             DigestStatusHandled,
			TriageNote:         cmp.Or(strings.TrimSpace(note), "Auto-resolved from matching activity"),
			ReviewedEventCount: it.EventCount,
			ReadSource:         "briefing_auto_resolved",
			DispositionReason:  cmp.Or(strings.TrimSpace(reason), "briefing_auto_resolved"),
			NowISO:             ts,
		}); cErr == nil && committed {
			resolved++
		}
	}
	return resolved, nil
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
		   CASE WHEN lower(severity) IN ('critical', 'error') THEN 0 WHEN briefing_urgency = 'action' OR lower(severity) = 'warn' THEN 1 ELSE 2 END ASC,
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
	if cleanScope == "fyi" {
		query += ` AND briefing_urgency != 'action' AND lower(severity) NOT IN ('critical', 'error', 'warn')`
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	if cleanScope == "group" {
		return clearGroupLiveBriefingItemsLocked(s.db, cleanGroup, ts)
	}
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func clearGroupLiveBriefingItemsLocked(db *sql.DB, cleanGroup, ts string) (int, error) {
	if cleanGroup == "" {
		return 0, nil
	}
	rows, qErr := db.Query(`SELECT ` + digestSelectCols + ` FROM assistant_digest_items WHERE status = 'notified' AND escalated_topic_id = ''`)
	if qErr != nil {
		return 0, qErr
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		it, sErr := scanDigestItem(rows)
		if sErr != nil {
			return 0, sErr
		}
		rawGK := strings.TrimSpace(it.BriefingGroupKey)
		canonGK := normalizeBriefingBoardGroupKey(rawGK, it)
		if strings.EqualFold(canonGK, cleanGroup) ||
			strings.EqualFold(rawGK, cleanGroup) ||
			(rawGK == "" && strings.EqualFold(strings.TrimSpace(it.Category), cleanGroup)) {
			ids = append(ids, it.ID)
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return 0, rErr
	}
	cleared := 0
	for _, id := range ids {
		if _, execErr := db.Exec(
			`UPDATE assistant_digest_items
			 SET status = 'handled',
			     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
			     read_source = 'briefing_clear',
			     disposition_reason = 'user_briefing_clear',
			     updated_at = ?
			 WHERE id = ? AND status = 'notified'`,
			ts, ts, id,
		); execErr == nil {
			cleared++
		}
	}
	return cleared, nil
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

func normalizeBriefingCategory(it DigestItem) string {
	cat := strings.ToLower(strings.TrimSpace(it.Category))
	lowTitle := strings.ToLower(strings.TrimSpace(it.Title))
	lowSubj := strings.ToLower(strings.TrimSpace(it.Subject))
	if strings.Contains(lowTitle, "inbox item needs review") {
		return "inbox"
	}
	if cat == "" || cat == "other" {
		if strings.HasPrefix(lowSubj, "slack:") ||
			strings.HasPrefix(lowTitle, "slack ") ||
			strings.Contains(lowTitle, "slack message") ||
			strings.Contains(lowTitle, "slack mention") ||
			strings.Contains(lowTitle, "slack dm") ||
			strings.Contains(lowTitle, "slack reaction") {
			return "slack"
		}
		for _, b := range it.Bindings {
			if strings.EqualFold(strings.TrimSpace(b.Provider), "slack") {
				return "slack"
			}
		}
	}
	return cmp.Or(cat, "other")
}

func buildLiveBriefingItem(it DigestItem, now time.Time) LiveBriefingItem {
	normCat := normalizeBriefingCategory(it)
	normItem := it
	normItem.Category = normCat

	gk, _, urg := deriveBriefingGroupMeta(normItem, triageDecisionItem{
		Urgency:  normItem.BriefingUrgency,
		GroupKey: normItem.BriefingGroupKey,
	})
	if existingGK := strings.TrimSpace(it.BriefingGroupKey); existingGK != "" && normCat != "inbox" && normCat == strings.ToLower(strings.TrimSpace(it.Category)) {
		gk = existingGK
	}
	gk = normalizeBriefingBoardGroupKey(gk, normItem)
	gl := formatBriefingGroupLabel(gk, normItem)
	if existingGL := strings.TrimSpace(it.BriefingGroupLabel); existingGL != "" && !isGenericOrRawGroupLabel(existingGL) && gl == "Updates" {
		gl = existingGL
	}
	if isDigestItemBriefingAction(it) {
		urg = "action"
	} else if existingUrg := strings.ToLower(strings.TrimSpace(it.BriefingUrgency)); existingUrg != "" {
		urg = existingUrg
	}
	itemTarget, sourceTarget := deriveDigestIgnorePreviewTargets(it)
	chID := normalizeDigestChannel(cmp.Or(it.EscalatedChannel, it.SuggestedChannel))
	title := cmp.Or(it.Title, it.ID)
	briefLine := deriveBriefLineFallback(normItem, gl)
	return LiveBriefingItem{
		DigestID:           it.ID,
		Category:           normCat,
		Severity:           cmp.Or(it.Severity, "info"),
		Subject:            it.Subject,
		Title:              title,
		BriefLine:          briefLine,
		Summary:            it.Summary,
		SuggestedAction:    strings.TrimSpace(it.BriefingSuggestedAction),
		BriefingState:      cmp.Or(strings.TrimSpace(it.BriefingState), "active"),
		ChannelID:          chID,
		GroupKey:           gk,
		GroupLabel:         gl,
		Urgency:            urg,
		IgnoreItemTarget:   itemTarget,
		IgnoreSourceTarget: sourceTarget,
		TriageNote:         it.TriageNote,
		EventCount:         max(it.EventCount, 1),
		CheckCount:         it.BriefingCheckCount,
		NextCheckAt:        resolveDigestItemNextCheckAt(it, now),
		CreatedAt:          it.CreatedAt,
		UpdatedAt:          it.UpdatedAt,
	}
}

// GetLiveBriefingBoard resolves display names when available and returns the active Live Briefing snapshot.
func (e *Engine) GetLiveBriefingBoard(now time.Time) (LiveBriefingBoard, error) {
	board := LiveBriefingBoard{
		Items:         []LiveBriefingItem{},
		MaxItems:      briefingBoardMaxItems,
		RecheckPolicy: "active",
	}
	if e == nil || e.store == nil {
		return board, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	raw, err := e.store.ListLiveBriefingItems(briefingBoardMaxItems)
	if err != nil {
		return board, err
	}
	raw = e.enrichBriefingSlackDisplayNames(context.Background(), raw)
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
