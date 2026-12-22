package assistant

import (
	"database/sql"
	"fmt"
	"strings"
	"unicode"
)

// RecallHit represents one ranked passage returned by cross-topic transcript recall.
type RecallHit struct {
	TopicID     string  `json:"topic_id"`
	TopicSlug   string  `json:"topic_slug,omitempty"`
	TopicTitle  string  `json:"topic_title,omitempty"`
	TopicStatus string  `json:"topic_status,omitempty"`
	ChannelID   string  `json:"channel_id"`
	AnchorMsgID int64   `json:"anchor_msg_id"`
	Ref         string  `json:"ref"`
	Role        string  `json:"role"`
	Snippet     string  `json:"snippet"`
	CreatedAt   string  `json:"created_at"`
	Score       float64 `json:"score"`
}

// RecallSearchResult bundles hits with a monotonic through_msg_id watermark.
type RecallSearchResult struct {
	Query        string      `json:"query"`
	ThroughMsgID int64       `json:"through_msg_id"`
	Hits         []RecallHit `json:"hits"`
}

// RecallContextMessage represents one verbatim message in an expanded recall window.
type RecallContextMessage struct {
	ID        int64  `json:"id"`
	Ref       string `json:"ref"`
	Role      string `json:"role"`
	Content   string `json:"content"`
	Model     string `json:"model,omitempty"`
	CreatedAt string `json:"created_at"`
}

// RecallContextResult holds surrounding verbatim messages pinned to through_msg_id.
type RecallContextResult struct {
	TopicID       string                 `json:"topic_id"`
	AnchorMsgID   int64                  `json:"anchor_msg_id"`
	ThroughMsgID  int64                  `json:"through_msg_id"`
	HasMoreBefore bool                   `json:"has_more_before"`
	HasMoreAfter  bool                   `json:"has_more_after"`
	Messages      []RecallContextMessage `json:"messages"`
}

func sanitizeFTSQuery(raw string) string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, `"`+cur.String()+`"*`)
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(raw) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	if len(tokens) == 0 {
		return ""
	}
	return strings.Join(tokens, " ")
}

func (s *Store) currentMaxMessageIDLocked() int64 {
	var maxID sql.NullInt64
	_ = s.db.QueryRow(`SELECT MAX(id) FROM assistant_messages`).Scan(&maxID)
	if maxID.Valid {
		return maxID.Int64
	}
	return 0
}

// RecallSearch queries assistant_messages_fts with incognito non-interference and watermark pinning.
func (s *Store) RecallSearch(query, channelID, topicID, callerTopicID string, includeArchived bool, throughMsgID int64, limit int) (RecallSearchResult, error) {
	if s == nil {
		return RecallSearchResult{}, errStoreClosed()
	}
	expr := sanitizeFTSQuery(query)
	if expr == "" {
		return RecallSearchResult{Query: query, Hits: []RecallHit{}}, nil
	}
	if limit <= 0 || limit > 40 {
		limit = 12
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return RecallSearchResult{}, errStoreClosed()
	}
	watermark := throughMsgID
	if watermark <= 0 {
		watermark = s.currentMaxMessageIDLocked()
	}
	hits, err := s.runRecallFTSLocked(expr, channelID, topicID, callerTopicID, includeArchived, watermark, limit)
	if err != nil {
		return RecallSearchResult{}, err
	}
	if len(hits) == 0 && strings.Contains(expr, " ") {
		orExpr := strings.ReplaceAll(expr, " ", " OR ")
		hits, err = s.runRecallFTSLocked(orExpr, channelID, topicID, callerTopicID, includeArchived, watermark, limit)
		if err != nil {
			return RecallSearchResult{}, err
		}
	}
	return RecallSearchResult{
		Query:        query,
		ThroughMsgID: watermark,
		Hits:         hits,
	}, nil
}

func (s *Store) runRecallFTSLocked(matchExpr, channelID, topicID, callerTopicID string, includeArchived bool, watermark int64, limit int) ([]RecallHit, error) {
	var clauses []string
	var args []any
	clauses = append(clauses, "assistant_messages_fts MATCH ?")
	args = append(args, matchExpr)
	if watermark > 0 {
		clauses = append(clauses, "m.id <= ?")
		args = append(args, watermark)
	}
	if ch := strings.TrimSpace(channelID); ch != "" {
		clauses = append(clauses, "m.channel_id = ?")
		args = append(args, ch)
	}
	if top := strings.TrimSpace(topicID); top != "" {
		clauses = append(clauses, "m.topic_id = ?")
		args = append(args, top)
	}
	// Incognito non-interference: hide incognito topic messages from cross-topic recall.
	if caller := strings.TrimSpace(callerTopicID); caller != "" {
		clauses = append(clauses, "(COALESCE(t.incognito, 0) = 0 OR m.topic_id = ?)")
		args = append(args, caller)
	} else {
		clauses = append(clauses, "COALESCE(t.incognito, 0) = 0")
	}
	if !includeArchived {
		clauses = append(clauses, "(t.status IS NULL OR t.status != 'archived')")
	}
	clauses = append(clauses, "m.role IN ('user', 'assistant')")
	args = append(args, limit)
	q := `SELECT m.topic_id, COALESCE(t.slug, ''), COALESCE(t.title, ''), COALESCE(t.status, ''),
	             m.channel_id, m.id, m.role, snippet(assistant_messages_fts, 0, '[', ']', '…', 24),
	             m.created_at, -bm25(assistant_messages_fts) AS score
	      FROM assistant_messages_fts
	      JOIN assistant_messages m ON m.id = assistant_messages_fts.rowid
	      LEFT JOIN assistant_topics t ON t.id = m.topic_id
	      WHERE ` + strings.Join(clauses, " AND ") + `
	      ORDER BY bm25(assistant_messages_fts) ASC, m.id DESC
	      LIMIT ?`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	hits := []RecallHit{}
	for rows.Next() {
		var h RecallHit
		if err := rows.Scan(
			&h.TopicID, &h.TopicSlug, &h.TopicTitle, &h.TopicStatus,
			&h.ChannelID, &h.AnchorMsgID, &h.Role, &h.Snippet, &h.CreatedAt, &h.Score,
		); err != nil {
			return nil, err
		}
		h.Ref = fmt.Sprintf("fleet://topic/%s/msg/%d", h.TopicID, h.AnchorMsgID)
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// RecallContext returns surrounding verbatim messages around anchorMsgID pinned to <= throughMsgID.
func (s *Store) RecallContext(topicID, callerTopicID string, anchorMsgID, throughMsgID int64, before, after int) (RecallContextResult, error) {
	topID := strings.TrimSpace(topicID)
	if topID == "" || anchorMsgID <= 0 {
		return RecallContextResult{}, newErr("topic_id and anchor_msg_id are required", 400)
	}
	if before < 0 {
		before = 0
	}
	if before == 0 {
		before = 4
	}
	if before > 20 {
		before = 20
	}
	if after < 0 {
		after = 0
	}
	if after == 0 {
		after = 4
	}
	if after > 20 {
		after = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return RecallContextResult{}, errStoreClosed()
	}
	var incog int
	if err := s.db.QueryRow(`SELECT incognito FROM assistant_topics WHERE id = ?`, topID).Scan(&incog); err == nil {
		if incog != 0 && strings.TrimSpace(callerTopicID) != topID {
			return RecallContextResult{}, newErr("cannot recall messages from an incognito topic", 403)
		}
	}
	watermark := throughMsgID
	if watermark <= 0 {
		watermark = s.currentMaxMessageIDLocked()
	}
	beforeRows, err := s.queryRecallSliceLocked(topID, anchorMsgID, watermark, before+1, true)
	if err != nil {
		return RecallContextResult{}, err
	}
	hasMoreBefore := len(beforeRows) > before
	if hasMoreBefore {
		beforeRows = beforeRows[len(beforeRows)-before:]
	}
	afterRows, err := s.queryRecallSliceLocked(topID, anchorMsgID, watermark, after+1, false)
	if err != nil {
		return RecallContextResult{}, err
	}
	hasMoreAfter := len(afterRows) > after
	if hasMoreAfter {
		afterRows = afterRows[:after]
	}
	var anchorMsg RecallContextMessage
	hasAnchor := false
	err = s.db.QueryRow(
		`SELECT id, role, content, model, created_at FROM assistant_messages WHERE topic_id = ? AND id = ? AND id <= ?`,
		topID, anchorMsgID, watermark,
	).Scan(&anchorMsg.ID, &anchorMsg.Role, &anchorMsg.Content, &anchorMsg.Model, &anchorMsg.CreatedAt)
	if err == nil {
		anchorMsg.Ref = fmt.Sprintf("fleet://topic/%s/msg/%d", topID, anchorMsg.ID)
		hasAnchor = true
	}
	msgs := make([]RecallContextMessage, 0, len(beforeRows)+len(afterRows)+1)
	msgs = append(msgs, beforeRows...)
	if hasAnchor {
		msgs = append(msgs, anchorMsg)
	}
	msgs = append(msgs, afterRows...)
	return RecallContextResult{
		TopicID:       topID,
		AnchorMsgID:   anchorMsgID,
		ThroughMsgID:  watermark,
		HasMoreBefore: hasMoreBefore,
		HasMoreAfter:  hasMoreAfter,
		Messages:      msgs,
	}, nil
}

func (s *Store) queryRecallSliceLocked(topicID string, anchorMsgID, watermark int64, limit int, isBefore bool) ([]RecallContextMessage, error) {
	var q string
	if isBefore {
		q = `SELECT id, role, content, model, created_at FROM assistant_messages
		     WHERE topic_id = ? AND id < ? AND id <= ? AND role IN ('user', 'assistant')
		     ORDER BY id DESC LIMIT ?`
	} else {
		q = `SELECT id, role, content, model, created_at FROM assistant_messages
		     WHERE topic_id = ? AND id > ? AND id <= ? AND role IN ('user', 'assistant')
		     ORDER BY id ASC LIMIT ?`
	}
	rows, err := s.db.Query(q, topicID, anchorMsgID, watermark, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RecallContextMessage
	for rows.Next() {
		var m RecallContextMessage
		if err := rows.Scan(&m.ID, &m.Role, &m.Content, &m.Model, &m.CreatedAt); err != nil {
			return nil, err
		}
		m.Ref = fmt.Sprintf("fleet://topic/%s/msg/%d", topicID, m.ID)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if isBefore && len(out) > 1 {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out, nil
}
