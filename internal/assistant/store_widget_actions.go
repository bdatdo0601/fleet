package assistant

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// ExternalMessageRef maps an external mirrored or pinged message (e.g. Discord) back to an assistant message & topic.
type ExternalMessageRef struct {
	Source            string `json:"source"`
	ExternalID        string `json:"external_id"`
	ExternalChannelID string `json:"external_channel_id,omitempty"`
	MessageID         int64  `json:"message_id"`
	ChannelID         string `json:"channel_id"`
	TopicID           string `json:"topic_id,omitempty"`
	HasComponents     bool   `json:"has_components,omitempty"`
	CreatedAt         string `json:"created_at,omitempty"`
}

// WidgetActionRow indexes an interactive widget's lifecycle state in SQLite for fast expiry & topic sweeps.
type WidgetActionRow struct {
	MessageID     int64  `json:"message_id"`
	WidgetIndex   int    `json:"widget_index"`
	ChannelID     string `json:"channel_id"`
	TopicID       string `json:"topic_id,omitempty"`
	Status        string `json:"status"`
	SelectedLabel string `json:"selected_label,omitempty"`
	Reason        string `json:"reason,omitempty"`
	ResolvedBy    string `json:"resolved_by,omitempty"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	ResolvedAt    string `json:"resolved_at,omitempty"`
}

// RecordExternalMessageRefWithMeta stores an external message reference with external channel and component metadata.
func (s *Store) RecordExternalMessageRefWithMeta(ref ExternalMessageRef) error {
	cleanSource := strings.TrimSpace(ref.Source)
	cleanExt := strings.TrimSpace(ref.ExternalID)
	if cleanSource == "" || cleanExt == "" || ref.MessageID <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	hasComp := 0
	if ref.HasComponents {
		hasComp = 1
	}
	createdAt := cmp.Or(strings.TrimSpace(ref.CreatedAt), registry.NowISO())
	_, err := s.db.Exec(
		`INSERT OR REPLACE INTO assistant_external_message_refs
		 (source, external_id, external_channel_id, message_id, channel_id, topic_id, has_components, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		cleanSource,
		cleanExt,
		strings.TrimSpace(ref.ExternalChannelID),
		ref.MessageID,
		cmp.Or(strings.TrimSpace(ref.ChannelID), "general"),
		strings.TrimSpace(ref.TopicID),
		hasComp,
		createdAt,
	)
	return err
}

// ListExternalMessageRefsByMessageIDs returns stored external message refs matching source and any ID in msgIDs.
func (s *Store) ListExternalMessageRefsByMessageIDs(source string, msgIDs []int64) ([]ExternalMessageRef, error) {
	cleanSource := strings.TrimSpace(source)
	if cleanSource == "" || len(msgIDs) == 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, nil
	}
	placeholders := make([]string, len(msgIDs))
	args := make([]any, 0, len(msgIDs)+1)
	args = append(args, cleanSource)
	for i, id := range msgIDs {
		placeholders[i] = "?"
		args = append(args, id)
	}
	query := fmt.Sprintf(
		`SELECT source, external_id, external_channel_id, message_id, channel_id, topic_id, has_components, created_at
		 FROM assistant_external_message_refs
		 WHERE source = ? AND message_id IN (%s)
		 ORDER BY message_id ASC, created_at ASC`,
		strings.Join(placeholders, ","),
	)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ExternalMessageRef
	for rows.Next() {
		var r ExternalMessageRef
		var hasComp int
		if err := rows.Scan(
			&r.Source, &r.ExternalID, &r.ExternalChannelID,
			&r.MessageID, &r.ChannelID, &r.TopicID, &hasComp, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		r.HasComponents = hasComp != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// InsertWidgetActions registers open widget action rows for an assistant message.
func (s *Store) InsertWidgetActions(rows []WidgetActionRow) error {
	if len(rows) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	nowISO := registry.NowISO()
	for _, r := range rows {
		if r.MessageID <= 0 || r.WidgetIndex < 0 {
			continue
		}
		status := cmp.Or(strings.TrimSpace(r.Status), uidsl.WidgetActionStatusOpen)
		createdAt := cmp.Or(strings.TrimSpace(r.CreatedAt), nowISO)
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_widget_actions
			 (message_id, widget_index, channel_id, topic_id, status, selected_label, reason, resolved_by, expires_at, created_at, resolved_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.MessageID,
			r.WidgetIndex,
			cmp.Or(strings.TrimSpace(r.ChannelID), "general"),
			strings.TrimSpace(r.TopicID),
			status,
			strings.TrimSpace(r.SelectedLabel),
			strings.TrimSpace(r.Reason),
			strings.TrimSpace(r.ResolvedBy),
			strings.TrimSpace(r.ExpiresAt),
			createdAt,
			strings.TrimSpace(r.ResolvedAt),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const widgetActionSelectCols = `message_id, widget_index, channel_id, topic_id, status, selected_label, reason, resolved_by, expires_at, created_at, resolved_at`

func (s *Store) queryWidgetActionRows(query string, args ...any) ([]WidgetActionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, nil
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WidgetActionRow
	for rows.Next() {
		var r WidgetActionRow
		if scanErr := rows.Scan(
			&r.MessageID, &r.WidgetIndex, &r.ChannelID, &r.TopicID,
			&r.Status, &r.SelectedLabel, &r.Reason, &r.ResolvedBy,
			&r.ExpiresAt, &r.CreatedAt, &r.ResolvedAt,
		); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListOpenWidgetActionsByMessage lists open widget actions on a single message.
func (s *Store) ListOpenWidgetActionsByMessage(msgID int64) ([]WidgetActionRow, error) {
	if msgID <= 0 {
		return nil, nil
	}
	return s.queryWidgetActionRows(
		`SELECT `+widgetActionSelectCols+` FROM assistant_widget_actions WHERE message_id = ? AND status = 'open' ORDER BY widget_index ASC`,
		msgID,
	)
}

// ListOpenWidgetActionsByTopic lists open widget actions in a topic, optionally excluding one message ID.
func (s *Store) ListOpenWidgetActionsByTopic(topicID string, excludeMsgID int64) ([]WidgetActionRow, error) {
	cleanTopic := strings.TrimSpace(topicID)
	if cleanTopic == "" {
		return nil, nil
	}
	return s.queryWidgetActionRows(
		`SELECT `+widgetActionSelectCols+` FROM assistant_widget_actions
		 WHERE topic_id = ? AND status = 'open' AND message_id != ?
		 ORDER BY message_id ASC, widget_index ASC`,
		cleanTopic, excludeMsgID,
	)
}

// ListOpenWidgetActionsByChannelUnscoped lists open widget actions in a channel with no topic assigned and message_id < beforeMsgID.
func (s *Store) ListOpenWidgetActionsByChannelUnscoped(channelID string, beforeMsgID int64) ([]WidgetActionRow, error) {
	cleanCh := strings.TrimSpace(channelID)
	if cleanCh == "" || beforeMsgID <= 0 {
		return nil, nil
	}
	return s.queryWidgetActionRows(
		`SELECT `+widgetActionSelectCols+` FROM assistant_widget_actions
		 WHERE channel_id = ? AND topic_id = '' AND status = 'open' AND message_id < ?
		 ORDER BY message_id ASC, widget_index ASC`,
		cleanCh, beforeMsgID,
	)
}

// ListOpenWidgetActionsByChannel lists all open widget actions in a channel.
func (s *Store) ListOpenWidgetActionsByChannel(channelID string) ([]WidgetActionRow, error) {
	cleanCh := strings.TrimSpace(channelID)
	if cleanCh == "" {
		return nil, nil
	}
	return s.queryWidgetActionRows(
		`SELECT `+widgetActionSelectCols+` FROM assistant_widget_actions
		 WHERE channel_id = ? AND status = 'open'
		 ORDER BY message_id ASC, widget_index ASC`,
		cleanCh,
	)
}

// ListExpiredOpenWidgetActions lists open widget actions whose expires_at timestamp is <= nowISO.
func (s *Store) ListExpiredOpenWidgetActions(nowISO string, limit int) ([]WidgetActionRow, error) {
	cleanNow := strings.TrimSpace(nowISO)
	if cleanNow == "" {
		cleanNow = registry.NowISO()
	}
	if limit <= 0 {
		limit = 50
	}
	return s.queryWidgetActionRows(
		`SELECT `+widgetActionSelectCols+` FROM assistant_widget_actions
		 WHERE status = 'open' AND expires_at != '' AND expires_at <= ?
		 ORDER BY expires_at ASC, message_id ASC, widget_index ASC
		 LIMIT ?`,
		cleanNow, limit,
	)
}

// MarkWidgetActionsResolved transitions open widget action rows identified by (message_id, widget_index) to a terminal status.
func (s *Store) MarkWidgetActionsResolved(keys [][2]int64, status, selectedLabel, reason, resolvedBy, resolvedAt string) (int64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	cleanStatus := strings.TrimSpace(status)
	if cleanStatus == "" || cleanStatus == uidsl.WidgetActionStatusOpen {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	nowISO := cmp.Or(strings.TrimSpace(resolvedAt), registry.NowISO())
	var total int64
	for _, k := range keys {
		res, execErr := tx.Exec(
			`UPDATE assistant_widget_actions
			 SET status = ?, selected_label = ?, reason = ?, resolved_by = ?, resolved_at = ?
			 WHERE message_id = ? AND widget_index = ? AND status = 'open'`,
			cleanStatus,
			strings.TrimSpace(selectedLabel),
			strings.TrimSpace(reason),
			strings.TrimSpace(resolvedBy),
			nowISO,
			k[0],
			k[1],
		)
		if execErr != nil {
			return 0, execErr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			total += n
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return total, nil
}
