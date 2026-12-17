package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// OutboxItem records a proactive assistant notification.
type OutboxItem struct {
	ID            int64  `json:"id"`
	ChannelID     string `json:"channel_id"`
	Priority      string `json:"priority"`
	Title         string `json:"title,omitempty"`
	Body          string `json:"body"`
	Actionable    bool   `json:"actionable,omitempty"`
	TimeSensitive bool   `json:"time_sensitive,omitempty"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	NotifyAction  string `json:"notify_action,omitempty"`
	NotifyActor   string `json:"notify_actor,omitempty"`
	NotifyReason  string `json:"notify_reason,omitempty"`
	Delivered     bool   `json:"delivered"`
	CreatedAt     string `json:"created_at"`
	DeliveredAt   string `json:"delivered_at,omitempty"`
}

// OutboxInput configures an outbound proactive notification stored in assistant_outbox.
type OutboxInput struct {
	ChannelID     string
	Priority      string
	Title         string
	Body          string
	Actionable    bool
	TimeSensitive bool
	ExpiresAt     string
	NotifyAction  string
	NotifyActor   string
	NotifyReason  string
	Delivered     bool
}

// AddOutbox stores an outbound proactive notification with priority-inferred metadata.
func (s *Store) AddOutbox(channelID, priority, title, body string) (OutboxItem, error) {
	cleanPriority := strings.ToLower(cmp.Or(strings.TrimSpace(priority), "normal"))
	return s.AddOutboxWithOptions(OutboxInput{
		ChannelID:     channelID,
		Priority:      cleanPriority,
		Title:         title,
		Body:          body,
		Actionable:    cleanPriority != "low",
		TimeSensitive: cleanPriority == "urgent",
	})
}

// AddOutboxWithOptions stores an outbound proactive notification with explicit actionability and expiry metadata.
func (s *Store) AddOutboxWithOptions(in OutboxInput) (OutboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	ch := cmp.Or(strings.TrimSpace(in.ChannelID), "briefing")
	prio := strings.ToLower(cmp.Or(strings.TrimSpace(in.Priority), "normal"))
	if prio != "low" && prio != "urgent" {
		prio = "normal"
	}
	actInt := 0
	if in.Actionable {
		actInt = 1
	}
	tsInt := 0
	if in.TimeSensitive {
		tsInt = 1
	}
	exp := normalizeUTCISO(in.ExpiresAt)
	delInt := 0
	delAt := ""
	if in.Delivered {
		delInt = 1
		delAt = now
	}
	notifyAct := strings.TrimSpace(in.NotifyAction)
	notifyActor := strings.TrimSpace(in.NotifyActor)
	notifyReason := strings.TrimSpace(in.NotifyReason)
	res, err := s.db.Exec(
		`INSERT INTO assistant_outbox(channel_id, priority, title, body, actionable, time_sensitive, expires_at, notify_action, notify_actor, notify_reason, delivered, created_at, delivered_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ch, prio, in.Title, in.Body, actInt, tsInt, exp, notifyAct, notifyActor, notifyReason, delInt, now, delAt,
	)
	if err != nil {
		return OutboxItem{}, err
	}
	id, _ := res.LastInsertId()
	return OutboxItem{
		ID:            id,
		ChannelID:     ch,
		Priority:      prio,
		Title:         in.Title,
		Body:          in.Body,
		Actionable:    in.Actionable,
		TimeSensitive: in.TimeSensitive,
		ExpiresAt:     exp,
		NotifyAction:  notifyAct,
		NotifyActor:   notifyActor,
		NotifyReason:  notifyReason,
		Delivered:     in.Delivered,
		CreatedAt:     now,
		DeliveredAt:   delAt,
	}, nil
}

// ListOutbox returns recent proactive notifications.
func (s *Store) ListOutbox(limit int, undeliveredOnly bool) ([]OutboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := `SELECT id, channel_id, priority, title, body, actionable, time_sensitive, expires_at, notify_action, notify_actor, notify_reason, delivered, created_at, delivered_at FROM assistant_outbox`
	if undeliveredOnly {
		query += ` WHERE delivered = 0`
	}
	query += ` ORDER BY id DESC LIMIT ?`
	rows, err := s.db.Query(query, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OutboxItem
	for rows.Next() {
		var it OutboxItem
		var act, ts, del int
		if err := rows.Scan(&it.ID, &it.ChannelID, &it.Priority, &it.Title, &it.Body, &act, &ts, &it.ExpiresAt, &it.NotifyAction, &it.NotifyActor, &it.NotifyReason, &del, &it.CreatedAt, &it.DeliveredAt); err != nil {
			return nil, err
		}
		it.Actionable = act != 0
		it.TimeSensitive = ts != 0
		it.Delivered = del != 0
		out = append(out, it)
	}
	return out, rows.Err()
}

// MarkOutboxDelivered marks an outbox notification as delivered.
func (s *Store) MarkOutboxDelivered(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE assistant_outbox SET delivered = 1, delivered_at = ? WHERE id = ?`, registry.NowISO(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(fmt.Sprintf("outbox item %d not found", id), http.StatusNotFound)
	}
	return nil
}

// IsOutboxDelivered reports whether an outbox item has already been marked delivered.
func (s *Store) IsOutboxDelivered(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var del int
	if err := s.db.QueryRow(`SELECT delivered FROM assistant_outbox WHERE id = ?`, id).Scan(&del); err != nil {
		return false
	}
	return del != 0
}

// GetDiscordCursor returns the last processed Discord message snowflake for channelID.
func (s *Store) GetDiscordCursor(channelID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lastID string
	err := s.db.QueryRow(`SELECT last_message_id FROM assistant_discord_state WHERE channel_id = ?`, channelID).Scan(&lastID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return lastID, err
}

// SetDiscordCursor saves the latest processed Discord message snowflake for channelID.
func (s *Store) SetDiscordCursor(channelID, discordChannelID, lastMessageID string) error {
	if strings.TrimSpace(channelID) == "" || strings.TrimSpace(lastMessageID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_discord_state(channel_id, discord_channel_id, last_message_id, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(channel_id) DO UPDATE SET
		   discord_channel_id = excluded.discord_channel_id,
		   last_message_id = excluded.last_message_id,
		   updated_at = excluded.updated_at`,
		channelID, discordChannelID, lastMessageID, registry.NowISO(),
	)
	return err
}
