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
	DigestID           string                `json:"digest_id"`
	Category           string                `json:"category"`
	Severity           string                `json:"severity"`
	Subject            string                `json:"subject,omitempty"`
	TraceKey           string                `json:"trace_key,omitempty"`
	Status             string                `json:"status,omitempty"`
	TopicID            string                `json:"topic_id,omitempty"`
	TopicSlug          string                `json:"topic_slug,omitempty"`
	LinkedTopics       []BriefingLinkedTopic `json:"linked_topics,omitempty"`
	Title              string                `json:"title"`
	BriefLine          string                `json:"brief_line,omitempty"`
	Summary            string                `json:"summary,omitempty"`
	SuggestedAction    string                `json:"suggested_action,omitempty"`
	Brief              *DigestBrief          `json:"brief,omitempty"`
	BriefingState      string                `json:"briefing_state,omitempty"`
	PriorityScore      int                   `json:"priority_score,omitempty"`
	PriorityReason     string                `json:"priority_reason,omitempty"`
	LiveStatus         string                `json:"live_status,omitempty"`
	WatchCondition     string                `json:"watch_condition,omitempty"`
	WatchMaxChecks     int                   `json:"watch_max_checks,omitempty"`
	ChannelID          string                `json:"channel_id"`
	GroupKey           string                `json:"group_key"`
	GroupLabel         string                `json:"group_label"`
	Urgency            string                `json:"urgency"`
	IgnoreStreamTarget string                `json:"ignore_stream_target,omitempty"`
	IgnoreItemTarget   string                `json:"ignore_item_target,omitempty"`
	IgnoreSourceTarget string                `json:"ignore_source_target,omitempty"`
	TriageNote         string                `json:"triage_note,omitempty"`
	EventCount         int                   `json:"event_count"`
	CheckCount         int                   `json:"check_count,omitempty"`
	NextCheckAt        string                `json:"next_check_at,omitempty"`
	ExpiresAt          string                `json:"expires_at,omitempty"`
	ExpiryCondition    string                `json:"expiry_condition,omitempty"`
	CreatedAt          string                `json:"created_at"`
	UpdatedAt          string                `json:"updated_at"`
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
	Morning         []string                  `json:"morning,omitempty"`
	Items           []LiveBriefingItem        `json:"items"`
	RecentlyCleared []LiveBriefingClearedItem `json:"recently_cleared,omitempty"`
	Counts          LiveBriefingCounts        `json:"counts"`
	MaxItems        int                       `json:"max_items"`
	FYITTLHours     int                       `json:"fyi_ttl_hours,omitempty"`
	RecheckPolicy   string                    `json:"recheck_policy"`
	LastSweepAt     string                    `json:"last_sweep_at,omitempty"`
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
		 WHERE status = 'notified' AND escalated_topic_id = ''
		   AND NOT EXISTS (SELECT 1 FROM assistant_briefing_topics bt WHERE bt.digest_id = assistant_digest_items.id)
		   AND category = ? AND subject = ? AND id != ?
		     AND briefing_state != 'needs_input' AND briefing_urgency != 'action'
		     AND disposition_reason NOT IN ('topic_followup','triage_review')`,
		ts, ts, cat, subj, strings.TrimSpace(keepID),
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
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
		   AND NOT EXISTS (SELECT 1 FROM assistant_briefing_topics bt WHERE bt.digest_id = assistant_digest_items.id)
		   AND (briefing_urgency = 'action' OR lower(severity) IN ('critical', 'error', 'warn') OR briefing_expires_at = '' OR briefing_expires_at > ?)
		   AND (briefing_line = '' OR briefing_next_check_at = '' OR briefing_next_check_at <= ?)
		   AND briefing_check_count < CASE WHEN watch_max_checks > 0 THEN watch_max_checks ELSE 6 END
		 ORDER BY
		   CASE WHEN briefing_line = '' THEN 0 ELSE 1 END ASC,
		   CASE WHEN briefing_urgency = 'action' OR lower(severity) IN ('critical', 'error', 'warn') THEN 0 ELSE 1 END ASC,
		   priority_score DESC,
		   updated_at DESC
		 LIMIT ?`,
		cleanNow, cleanNow, limit,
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
	ids, err := s.AutoResolveActiveBriefingItemsReturningIDs(match, reason, note, nowISO)
	return len(ids), err
}

// AutoResolveActiveBriefingItemsReturningIDs closes matched active briefing cards and returns their digest IDs.
func (s *Store) AutoResolveActiveBriefingItemsReturningIDs(match func(DigestItem) bool, reason, note, nowISO string) ([]string, error) {
	if s == nil || s.db == nil || match == nil {
		return nil, nil
	}
	active, err := s.ListLiveBriefingItems(50)
	if err != nil {
		return nil, err
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), formatTimerUTC(time.Now().UTC()))
	var resolved []string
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
			resolved = append(resolved, it.ID)
		}
	}
	return resolved, nil
}

const liveBriefingWhereClause = `(
	(status = 'notified' AND disposition_reason = 'topic_followup') OR
	(status = 'notified' AND escalated_topic_id = ''
	 AND NOT EXISTS (SELECT 1 FROM assistant_briefing_topics bt WHERE bt.digest_id = assistant_digest_items.id))
	OR (status IN ('notified', 'investigating')
	 AND (briefing_line != ''
	      OR read_source IN ('open_thread', 'briefing_reply', 'reply_split', 'escalate')
	      OR disposition_reason IN ('user_open_thread', 'user_briefing_reply'))
	 AND (EXISTS (
	        SELECT 1 FROM assistant_briefing_topics bt
	        JOIN assistant_topics t ON t.id = bt.topic_id
	        WHERE bt.digest_id = assistant_digest_items.id AND t.status = 'ongoing'
	      )
	      OR (escalated_topic_id != '' AND EXISTS (
	        SELECT 1 FROM assistant_topics t
	        WHERE t.id = assistant_digest_items.escalated_topic_id AND t.status = 'ongoing'
	      ))))
)`

// ListLiveBriefingItems returns active notified digest items (and investigating items with ongoing linked topics) ordered action-first, then newest updated.
func (s *Store) ListLiveBriefingItems(limit int) ([]DigestItem, error) {
	if limit <= 0 || limit > 50 {
		limit = briefingBoardMaxItems
	}
	return queryStoreRows(s, scanDigestItem,
		`SELECT `+digestSelectCols+` FROM assistant_digest_items
		 WHERE `+liveBriefingWhereClause+`
		 ORDER BY
		   CASE WHEN lower(severity) IN ('critical', 'error') THEN 0 WHEN briefing_urgency = 'action' OR lower(severity) = 'warn' THEN 1 ELSE 2 END ASC,
		   priority_score DESC,
		   updated_at DESC,
		   id DESC
		 LIMIT ?`,
		limit,
	)
}

// ClearLiveBriefingItems clears active briefing items for scope ("fyi", "group", or "all").
func (s *Store) ClearLiveBriefingItems(scope, groupKey, nowISO string) (int, error) {
	ids, err := s.ClearLiveBriefingItemsReturningIDs(scope, groupKey, nowISO)
	return len(ids), err
}

func listClearableLiveBriefingItemsLocked(db *sql.DB) ([]DigestItem, error) {
	rows, qErr := db.Query(`SELECT ` + digestSelectCols + ` FROM assistant_digest_items WHERE ` + liveBriefingWhereClause)
	if qErr != nil {
		return nil, qErr
	}
	defer func() { _ = rows.Close() }()
	var items []DigestItem
	for rows.Next() {
		it, sErr := scanDigestItem(rows)
		if sErr != nil {
			return nil, sErr
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// ClearLiveBriefingItemsReturningIDs clears active briefing items matching scope and returns cleared digest IDs.
func (s *Store) ClearLiveBriefingItemsReturningIDs(scope, groupKey, nowISO string) ([]string, error) {
	if s == nil {
		return nil, nil
	}
	ts := cmp.Or(strings.TrimSpace(nowISO), formatTimerUTC(time.Now().UTC()))
	cleanScope := strings.ToLower(strings.TrimSpace(scope))
	cleanGroup := strings.TrimSpace(groupKey)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	liveItems, lErr := listClearableLiveBriefingItemsLocked(s.db)
	if lErr != nil {
		return nil, lErr
	}
	var ids []string
	for _, it := range liveItems {
		switch cleanScope {
		case "fyi":
			if isDigestItemBriefingAction(it) || strings.EqualFold(strings.TrimSpace(it.BriefingUrgency), "action") {
				continue
			}
		case "group":
			if cleanGroup == "" {
				continue
			}
			rawGK := strings.TrimSpace(it.BriefingGroupKey)
			canonGK := normalizeBriefingBoardGroupKey(rawGK, it)
			if !strings.EqualFold(canonGK, cleanGroup) &&
				!strings.EqualFold(rawGK, cleanGroup) &&
				(rawGK != "" || !strings.EqualFold(strings.TrimSpace(it.Category), cleanGroup)) {
				continue
			}
		}
		ids = append(ids, it.ID)
	}

	var cleared []string
	for _, id := range ids {
		res, execErr := s.db.Exec(
			`UPDATE assistant_digest_items
			 SET status = 'handled',
			     read_at = CASE WHEN read_at = '' THEN ? ELSE read_at END,
			     read_source = 'briefing_clear',
			     disposition_reason = 'user_briefing_clear',
			     updated_at = ?
			 WHERE id = ? AND status IN ('notified', 'investigating')`,
			ts, ts, id,
		)
		if execErr == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				cleared = append(cleared, id)
			}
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

func deriveBriefLiveStatusFallback(b *DigestBrief) string {
	if !b.hasContent() {
		return ""
	}
	if detail := strings.TrimSpace(b.StateDetail); detail != "" {
		return truncateText(detail, 60)
	}
	switch strings.ToLower(strings.TrimSpace(b.CurrentState)) {
	case "needs_reply":
		return "Needs reply"
	case "action_needed":
		return "Action needed"
	case "blocked":
		return "Blocked"
	case "waiting":
		return "Waiting"
	default:
		return ""
	}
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
	if it.BriefingGroupKey == reviewGroup {
		gk, gl = reviewGroup, "Needs review"
	}
	itemTarget, sourceTarget := deriveDigestIgnorePreviewTargets(it)
	chID := normalizeDigestChannel(cmp.Or(it.EscalatedChannel, it.SuggestedChannel))
	title := cmp.Or(it.Title, it.ID)
	briefLine := deriveBriefLineFallback(normItem, gl)
	var expiresAt, expiryCond string
	if urg != "action" && strings.TrimSpace(it.EscalatedTopicID) == "" {
		expiresAt = resolveDigestItemBriefingExpiry(it, now)
		expiryCond = strings.TrimSpace(it.BriefingExpiryCondition)
	}
	var brief *DigestBrief
	if it.Brief.hasContent() {
		brief = it.Brief
	}
	return LiveBriefingItem{
		DigestID:           it.ID,
		Category:           normCat,
		Severity:           cmp.Or(it.Severity, "info"),
		Subject:            it.Subject,
		TraceKey:           it.TraceKey,
		Status:             it.Status,
		TopicID:            it.EscalatedTopicID,
		Title:              title,
		BriefLine:          briefLine,
		Summary:            it.Summary,
		SuggestedAction:    strings.TrimSpace(it.BriefingSuggestedAction),
		Brief:              brief,
		BriefingState:      cmp.Or(strings.TrimSpace(it.BriefingState), "active"),
		PriorityScore:      it.PriorityScore,
		PriorityReason:     strings.TrimSpace(it.PriorityReason),
		LiveStatus:         cmp.Or(strings.TrimSpace(it.LiveStatus), deriveBriefLiveStatusFallback(it.Brief)),
		WatchCondition:     strings.TrimSpace(it.WatchCondition),
		WatchMaxChecks:     it.WatchMaxChecks,
		ChannelID:          chID,
		GroupKey:           gk,
		GroupLabel:         gl,
		Urgency:            urg,
		IgnoreItemTarget:   itemTarget,
		IgnoreSourceTarget: sourceTarget,
		IgnoreStreamTarget: it.IgnoreStreamTarget,
		TriageNote:         it.TriageNote,
		EventCount:         max(it.EventCount, 1),
		CheckCount:         it.BriefingCheckCount,
		NextCheckAt:        resolveDigestItemNextCheckAt(it, now),
		ExpiresAt:          expiresAt,
		ExpiryCondition:    expiryCond,
		CreatedAt:          it.CreatedAt,
		UpdatedAt:          it.UpdatedAt,
	}
}

// GetLiveBriefingBoard resolves display names when available and returns the active Live Briefing snapshot.
func (e *Engine) GetLiveBriefingBoard(now time.Time) (LiveBriefingBoard, error) {
	board := LiveBriefingBoard{
		Items:         []LiveBriefingItem{},
		MaxItems:      briefingBoardMaxItems,
		FYITTLHours:   briefingFYIDefaultTTLHours,
		RecheckPolicy: "active",
	}
	if e == nil || e.store == nil {
		return board, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	e.PruneLiveBriefingBoard(now)
	raw, err := e.store.ListLiveBriefingItems(briefingBoardMaxItems)
	if err != nil {
		return board, err
	}
	raw = e.enrichBriefingSlackDisplayNames(context.Background(), raw)
	rawIDs := make([]string, 0, len(raw))
	for _, it := range raw {
		rawIDs = append(rawIDs, it.ID)
	}
	linkedByDigest, _ := e.store.ListLinkedTopicsForBriefings(rawIDs)
	items := make([]LiveBriefingItem, 0, len(raw))
	var counts LiveBriefingCounts
	for _, it := range raw {
		entry := buildLiveBriefingItem(it, now)
		if it.DispositionReason == "topic_followup" {
			entry.TopicID = ""
		} else if linked := linkedByDigest[it.ID]; len(linked) > 0 {
			entry.LinkedTopics = linked
			entry.TopicID = linked[0].TopicID
			entry.TopicSlug = linked[0].Slug
			entry.ExpiresAt = ""
			entry.ExpiryCondition = ""
		}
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
	if clearedRecent, cErr := e.store.ListRecentlyAutoClearedBriefings(formatTimerUTC(now.UTC().Add(-24*time.Hour)), 8); cErr == nil && len(clearedRecent) > 0 {
		board.RecentlyCleared = clearedRecent
	}
	board.Morning = morningCatchUp(e.Config().Events, items, now)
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
	clearedIDs, err := e.store.ClearLiveBriefingItemsReturningIDs(scope, groupKey, formatTimerUTC(now))
	if err != nil {
		return 0, LiveBriefingBoard{}, err
	}
	for _, id := range clearedIDs {
		e.closeLinkedTopicsForDigest(context.Background(), id)
	}
	cleared := len(clearedIDs)
	if cleared > 0 {
		e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "briefing_clear", "scope": scope, "count": cleared}})
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing_cleared", "scope": scope, "count": cleared}})
	}
	board, bErr := e.GetLiveBriefingBoard(now)
	return cleared, board, bErr
}
