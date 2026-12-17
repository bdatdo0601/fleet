package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// EnqueueInboxTopic inserts an event into assistant_inbox with optional topicID scoping.
func (s *Store) EnqueueInboxTopic(channelID, topicID, source, dedupeKey string, payload any, modelOverride string) (InboxEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if dedupeKey == "" {
		dedupeKey = randomHexID("ev")
	}
	rawPayload := "{}"
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return InboxEvent{}, false, err
		}
		rawPayload = string(b)
	}
	now := registry.NowISO()
	ch := cmp.Or(strings.TrimSpace(channelID), "general")
	top := strings.TrimSpace(topicID)
	res, err := s.db.Exec(
		`INSERT OR IGNORE INTO assistant_inbox(channel_id, topic_id, source, dedupe_key, payload_json, model_override, status, error, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, 'queued', '', ?, ?)`,
		ch, top, source, dedupeKey, rawPayload, strings.TrimSpace(modelOverride), now, now,
	)
	if err != nil {
		return InboxEvent{}, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return InboxEvent{}, false, nil
	}
	id, _ := res.LastInsertId()
	return InboxEvent{
		ID:            id,
		ChannelID:     ch,
		TopicID:       top,
		Source:        source,
		DedupeKey:     dedupeKey,
		PayloadJSON:   rawPayload,
		ModelOverride: strings.TrimSpace(modelOverride),
		Status:        "queued",
		CreatedAt:     now,
		UpdatedAt:     now,
	}, true, nil
}

// RequeueInboxWithTopic assigns topicID and returns a running inbox event back to queued when its target topic is busy.
func (s *Store) RequeueInboxWithTopic(id int64, topicID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_inbox SET topic_id = ?, status = 'queued', updated_at = ? WHERE id = ?`,
		strings.TrimSpace(topicID), registry.NowISO(), id,
	)
	return err
}

// SetInboxTopic updates topic_id on an inbox event without changing status.
func (s *Store) SetInboxTopic(id int64, topicID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_inbox SET topic_id = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(topicID), registry.NowISO(), id,
	)
	return err
}

func (s *Store) topicCountsByQuery(query, channelID string) map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int)
	if s.db == nil {
		return out
	}
	rows, err := s.db.Query(query, strings.TrimSpace(channelID))
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var tid string
		var cnt int
		if err := rows.Scan(&tid, &cnt); err == nil {
			out[tid] = cnt
		}
	}
	_ = rows.Err()
	return out
}

// CountQueuedInboxByTopic returns queued inbox counts keyed by topic_id for channelID.
func (s *Store) CountQueuedInboxByTopic(channelID string) map[string]int {
	return s.topicCountsByQuery(`SELECT topic_id, COUNT(*) FROM assistant_inbox WHERE channel_id = ? AND status = 'queued' GROUP BY topic_id`, channelID)
}

// ListQueuedTopicChatInbox returns queued interactive chat inbox events for (channelID, topicID) in FIFO order.
func (s *Store) ListQueuedTopicChatInbox(channelID, topicID string) ([]InboxEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	if cleanTop == "" {
		return nil, nil
	}
	rows, err := s.db.Query(
		`SELECT `+inboxSelectCols+`
		 FROM assistant_inbox
		 WHERE channel_id = ? AND topic_id = ? AND source = 'chat' AND status = 'queued'
		 ORDER BY id ASC`,
		cleanCh, cleanTop,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []InboxEvent
	for rows.Next() {
		ev, scanErr := scanInboxEvent(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// CancelTopicQueuedInbox cancels queued inbox items for channelID (or only topicID when non-empty).
func (s *Store) CancelTopicQueuedInbox(channelID, topicID, reason string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, errors.New("assistant store is closed")
	}
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	var res sql.Result
	var err error
	if cleanTop != "" {
		res, err = s.db.Exec(
			`UPDATE assistant_inbox SET status = 'cancelled', error = ?, updated_at = ? WHERE channel_id = ? AND topic_id = ? AND status = 'queued'`,
			reason, registry.NowISO(), cleanCh, cleanTop,
		)
	} else {
		res, err = s.db.Exec(
			`UPDATE assistant_inbox SET status = 'cancelled', error = ?, updated_at = ? WHERE channel_id = ? AND status = 'queued'`,
			reason, registry.NowISO(), cleanCh,
		)
	}
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// PendingApprovalsByTopic returns pending approval counts keyed by topic_id for channelID.
func (s *Store) PendingApprovalsByTopic(channelID string) map[string]int {
	return s.topicCountsByQuery(`SELECT topic_id, COUNT(*) FROM assistant_approvals WHERE channel_id = ? AND status = 'pending' GROUP BY topic_id`, channelID)
}
