package assistant

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

func (s *Store) queryMessagesRawLocked(query string, args []any) ([]rawScannedMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var rev []rawScannedMessage
	for rows.Next() {
		raw, err := scanMessageRaw(rows)
		if err != nil {
			return nil, err
		}
		rev = append(rev, raw)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return rev, nil
}

func decodeReversedMessages(rev []rawScannedMessage) []Message {
	if len(rev) == 0 {
		return nil
	}
	out := make([]Message, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i].decode()
	}
	return out
}

// ListMessagesByTopic returns chronological messages for a channel, optionally filtered to topicID.
func (s *Store) ListMessagesByTopic(channelID, topicID string, limit int) ([]Message, error) {
	return s.ListMessagesByTopicWithOptions(channelID, topicID, limit, false)
}

// ListMessagesByTopicWithOptions returns chronological messages for a channel, optionally filtering out done/archived topics when browsing All messages.
func (s *Store) ListMessagesByTopicWithOptions(channelID, topicID string, limit int, excludeClosedTopics bool) ([]Message, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT ` + messageSelectCols + ` FROM assistant_messages WHERE channel_id = ?`
	args := []any{channelID}
	if cleanTopic := strings.TrimSpace(topicID); cleanTopic != "" {
		query += ` AND topic_id = ?`
		args = append(args, cleanTopic)
	} else {
		query += ` AND source != 'split'`
		if excludeClosedTopics {
			query += ` AND (topic_id = '' OR NOT EXISTS (SELECT 1 FROM assistant_topics t WHERE t.id = assistant_messages.topic_id AND t.status IN ('done', 'archived')))`
		}
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rev, err := s.queryMessagesRawLocked(query, args)
	if err != nil {
		return nil, err
	}
	return decodeReversedMessages(rev), nil
}

// ListTopicContextMessages returns unobserved messages for (channel_id, context_epoch), optionally scoped to topicID.
func (s *Store) ListTopicContextMessages(channelID string, epoch int, topicID string, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 40
	}
	query := `SELECT ` + messageSelectCols + ` FROM assistant_messages WHERE channel_id = ? AND context_epoch = ? AND observed = 0`
	args := []any{channelID, max(epoch, 1)}
	if cleanTopic := strings.TrimSpace(topicID); cleanTopic != "" {
		query += ` AND topic_id = ?`
		args = append(args, cleanTopic)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rev, err := s.queryMessagesRawLocked(query, args)
	if err != nil {
		return nil, err
	}
	return decodeReversedMessages(rev), nil
}

// GetMessageByID loads a single message by ID.
func (s *Store) GetMessageByID(id int64) (*Message, error) {
	if id <= 0 {
		return nil, newErr("message id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := scanMessage(s.db.QueryRow(`SELECT `+messageSelectCols+` FROM assistant_messages WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("message %d not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// FindMessageByExternalID finds an ingested or mirrored message by (source, external_id).
func (s *Store) FindMessageByExternalID(source, externalID string) (*Message, error) {
	cleanSource := strings.TrimSpace(source)
	cleanExt := strings.TrimSpace(externalID)
	if cleanSource == "" || cleanExt == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := scanMessage(s.db.QueryRow(
		`SELECT `+messageSelectCols+` FROM assistant_messages WHERE source = ? AND external_id = ? AND external_id != '' LIMIT 1`,
		cleanSource, cleanExt,
	))
	if err == nil {
		return &m, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var msgID int64
	refErr := s.db.QueryRow(
		`SELECT message_id FROM assistant_external_message_refs WHERE source = ? AND external_id = ? LIMIT 1`,
		cleanSource, cleanExt,
	).Scan(&msgID)
	if errors.Is(refErr, sql.ErrNoRows) {
		return nil, nil
	}
	if refErr != nil {
		return nil, refErr
	}
	linked, lErr := scanMessage(s.db.QueryRow(`SELECT `+messageSelectCols+` FROM assistant_messages WHERE id = ?`, msgID))
	if errors.Is(lErr, sql.ErrNoRows) {
		return nil, nil
	}
	if lErr != nil {
		return nil, lErr
	}
	return &linked, nil
}

// SetMessageTopic sets topic_id on a single message row.
func (s *Store) SetMessageTopic(msgID int64, topicID string) error {
	if msgID <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanTopic := strings.TrimSpace(topicID)
	if _, err := s.db.Exec(`UPDATE assistant_messages SET topic_id = ? WHERE id = ?`, cleanTopic, msgID); err != nil {
		return err
	}
	_, err := s.db.Exec(
		`UPDATE assistant_sandbox_files SET topic_id = ?
		 WHERE file_id != '' AND file_id IN (SELECT id FROM assistant_files WHERE message_id = ?)`,
		cleanTopic, msgID,
	)
	return err
}

// FindFastPathChildMessage returns the linked topicless fast-path assistant message for parentMsgID, if any.
func (s *Store) FindFastPathChildMessage(parentMsgID int64) (*Message, error) {
	if parentMsgID <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := scanMessage(s.db.QueryRow(
		`SELECT `+messageSelectCols+` FROM assistant_messages WHERE reply_to_id = ? AND source = 'fastpath' AND topic_id = '' ORDER BY id ASC LIMIT 1`,
		parentMsgID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// MoveMessageToTopic updates topic_id (and channel_id/context_epoch if cross-channel) on msgID and any directly linked assistant replies/approvals.
func (s *Store) MoveMessageToTopic(msgID int64, newTopicID string) error {
	if msgID <= 0 {
		return newErr("invalid message id", http.StatusBadRequest)
	}
	cleanTopic := strings.TrimSpace(newTopicID)
	if cleanTopic == "" {
		return newErr("target topic id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	dst, err := scanTopic(tx.QueryRow(`SELECT `+topicSelectCols+` FROM assistant_topics WHERE id = ?`, cleanTopic))
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(fmt.Sprintf("target topic %q not found", cleanTopic), http.StatusNotFound)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_messages SET topic_id = ?, channel_id = ?, context_epoch = ? WHERE id = ? OR reply_to_id = ?`,
		dst.ID, dst.ChannelID, dst.ContextEpoch, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_approvals SET topic_id = ?, channel_id = ?
		 WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_widget_actions SET topic_id = ?, channel_id = ?
		 WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_external_message_refs SET topic_id = ?, channel_id = ?
		 WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE OR IGNORE assistant_sandbox_files SET topic_id = ?, channel_id = ?
		 WHERE file_id != '' AND file_id IN (
		   SELECT id FROM assistant_files
		   WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)
		 )`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_sandbox_files SET topic_id = ?
		 WHERE file_id != '' AND channel_id = ? AND file_id IN (
		   SELECT id FROM assistant_files
		   WHERE message_id = ? OR message_id IN (SELECT id FROM assistant_messages WHERE reply_to_id = ?)
		 )`,
		dst.ID, dst.ChannelID, msgID, msgID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// ListUnobservedTopicMessages returns unobserved user/assistant messages for a specific topic.
func (s *Store) ListUnobservedTopicMessages(channelID, topicID string, limit int) ([]Message, error) {
	return s.listUnobservedWhere(strings.TrimSpace(channelID), strings.TrimSpace(topicID), limit)
}

func (s *Store) listUnobservedWhere(channelID, topicID string, limit int) ([]Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 200
	}
	query := `SELECT ` + messageSelectCols + `
	 FROM assistant_messages
	 WHERE observed = 0 AND role IN ('user', 'assistant')`
	var args []any
	if channelID != "" {
		query += " AND channel_id = ?"
		args = append(args, channelID)
	}
	if topicID != "" {
		query += " AND topic_id = ?"
		args = append(args, topicID)
	}
	query += " ORDER BY id ASC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MarkMessageIDsObserved marks an explicit set of message IDs as observed.
func (s *Store) MarkMessageIDsObserved(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, err := tx.Exec(`UPDATE assistant_messages SET observed = 1 WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TopicMessageStats returns message counts and latest content preview per topic_id in (channelID, epoch).
func (s *Store) TopicMessageStats(channelID string, epoch int) (counts map[string]int, previews map[string]string) {
	counts = make(map[string]int)
	previews = make(map[string]string)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return counts, previews
	}
	maxIDs := s.queryTopicMaxIDsLocked(channelID, epoch, counts)
	for tid, mid := range maxIDs {
		var content string
		if err := s.db.QueryRow(`SELECT content FROM assistant_messages WHERE id = ?`, mid).Scan(&content); err == nil {
			previews[tid] = truncateText(strings.Join(strings.Fields(stripUntrustedEventFence(content)), " "), 120)
		}
	}
	return counts, previews
}

func (s *Store) queryTopicMaxIDsLocked(channelID string, epoch int, counts map[string]int) map[string]int64 {
	maxIDs := make(map[string]int64)
	rows, err := s.db.Query(
		`SELECT topic_id, COUNT(*), MAX(id) FROM assistant_messages
		 WHERE channel_id = ? AND context_epoch = ? AND topic_id != ''
		 GROUP BY topic_id`,
		strings.TrimSpace(channelID), max(epoch, 1),
	)
	if err != nil {
		return maxIDs
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tid string
		var cnt int
		var maxID int64
		if err := rows.Scan(&tid, &cnt, &maxID); err == nil {
			counts[tid] = cnt
			maxIDs[tid] = maxID
		}
	}
	_ = rows.Err()
	return maxIDs
}

// FindTopicByMessageSubstring returns the most recent topic_id in (channelID, epoch) containing needle.
func (s *Store) FindTopicByMessageSubstring(channelID string, epoch int, needle string) string {
	cleanNeedle := strings.TrimSpace(needle)
	if cleanNeedle == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var tid string
	_ = s.db.QueryRow(
		`SELECT topic_id FROM assistant_messages
		 WHERE channel_id = ? AND context_epoch = ? AND topic_id != '' AND instr(content, ?) > 0
		 ORDER BY id DESC LIMIT 1`,
		strings.TrimSpace(channelID), epoch, cleanNeedle,
	).Scan(&tid)
	return strings.TrimSpace(tid)
}

// RecordExternalMessageRef maps an external mirrored message (e.g. a Discord bot chunk ID) back to an assistant message & topic.
func (s *Store) RecordExternalMessageRef(source, externalID string, messageID int64, channelID, topicID string) error {
	return s.RecordExternalMessageRefWithMeta(ExternalMessageRef{
		Source:     source,
		ExternalID: externalID,
		MessageID:  messageID,
		ChannelID:  channelID,
		TopicID:    topicID,
	})
}

// UpdateMessageWidgets overwrites widgets_json for a stored message.
func (s *Store) UpdateMessageWidgets(msgID int64, widgets []WidgetPayload) error {
	if msgID <= 0 {
		return nil
	}
	var wJSON string
	if len(widgets) > 0 {
		raw, err := json.Marshal(widgets)
		if err != nil {
			return err
		}
		wJSON = string(raw)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`UPDATE assistant_messages SET widgets_json = ? WHERE id = ?`, wJSON, msgID)
	return err
}
