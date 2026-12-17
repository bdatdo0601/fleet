package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// WidgetPayload represents either a typed native UI card or a sandboxed generative HTML widget.
type WidgetPayload = uidsl.WidgetPayload

// WidgetActionState tracks reactive completion or expiry for an interactive widget.
type WidgetActionState = uidsl.WidgetActionState

// Message represents one stored user, assistant, or tool message.
type Message struct {
	ID               int64           `json:"id"`
	ChannelID        string          `json:"channel_id"`
	ContextEpoch     int             `json:"context_epoch"`
	TopicID          string          `json:"topic_id,omitempty"`
	ReplyToID        int64           `json:"reply_to_id,omitempty"`
	Role             string          `json:"role"`
	Content          string          `json:"content"`
	SpokenText       string          `json:"spoken_text,omitempty"`
	Model            string          `json:"model,omitempty"`
	PromptTokens     int             `json:"prompt_tokens,omitempty"`
	CachedTokens     int             `json:"cached_tokens,omitempty"`
	CompletionTokens int             `json:"completion_tokens,omitempty"`
	CostUSD          float64         `json:"cost_usd,omitempty"`
	ToolCallsJSON    string          `json:"tool_calls_json,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
	Widgets          []WidgetPayload `json:"widgets,omitempty"`
	Source           string          `json:"source,omitempty"`
	ExternalID       string          `json:"external_id,omitempty"`
	Observed         bool            `json:"observed"`
	CreatedAt        string          `json:"created_at"`
}

func appendMessageExec(exec sqlExecer, m Message) (Message, error) {
	if m.CreatedAt == "" {
		m.CreatedAt = registry.NowISO()
	}
	widgetsRaw := ""
	if len(m.Widgets) > 0 {
		b, err := json.Marshal(m.Widgets)
		if err != nil {
			return Message{}, err
		}
		widgetsRaw = string(b)
	}
	obs := 0
	if m.Observed {
		obs = 1
	}
	res, err := exec.Exec(
		`INSERT INTO assistant_messages(
			channel_id, context_epoch, topic_id, reply_to_id, role, content, model,
			prompt_tokens, cached_tokens, completion_tokens, cost_usd,
			tool_calls_json, tool_call_id, widgets_json, source, external_id, observed, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ChannelID, max(m.ContextEpoch, 1), strings.TrimSpace(m.TopicID), m.ReplyToID, m.Role, m.Content, m.Model,
		m.PromptTokens, m.CachedTokens, m.CompletionTokens, m.CostUSD,
		m.ToolCallsJSON, m.ToolCallID, widgetsRaw, m.Source, m.ExternalID, obs, m.CreatedAt,
	)
	if err != nil {
		return Message{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Message{}, err
	}
	m.ID = id
	return m, nil
}

// AppendMessage persists a new message in a channel.
func (s *Store) AppendMessage(m Message) (Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return appendMessageExec(s.db, m)
}

// UpdateMessageContent updates the text content of an existing stored message.
func (s *Store) UpdateMessageContent(id int64, content string) error {
	if id <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE assistant_messages SET content = ? WHERE id = ?`, content, id)
	return err
}

const messageSelectCols = `id, channel_id, context_epoch, topic_id, reply_to_id, role, content, model,
	prompt_tokens, cached_tokens, completion_tokens, cost_usd,
	tool_calls_json, tool_call_id, widgets_json, source, external_id, observed, created_at`

type rawScannedMessage struct {
	msg        Message
	widgetsRaw string
}

func scanMessageRaw(scanner interface{ Scan(...any) error }) (rawScannedMessage, error) {
	var out rawScannedMessage
	var obs int
	if err := scanner.Scan(
		&out.msg.ID, &out.msg.ChannelID, &out.msg.ContextEpoch, &out.msg.TopicID, &out.msg.ReplyToID, &out.msg.Role, &out.msg.Content, &out.msg.Model,
		&out.msg.PromptTokens, &out.msg.CachedTokens, &out.msg.CompletionTokens, &out.msg.CostUSD,
		&out.msg.ToolCallsJSON, &out.msg.ToolCallID, &out.widgetsRaw, &out.msg.Source, &out.msg.ExternalID, &obs, &out.msg.CreatedAt,
	); err != nil {
		return rawScannedMessage{}, err
	}
	out.msg.Observed = obs != 0
	return out, nil
}

func (r rawScannedMessage) decode() Message {
	if r.widgetsRaw != "" {
		_ = json.Unmarshal([]byte(r.widgetsRaw), &r.msg.Widgets)
	}
	return r.msg
}

func scanMessage(scanner interface{ Scan(...any) error }) (Message, error) {
	raw, err := scanMessageRaw(scanner)
	if err != nil {
		return Message{}, err
	}
	return raw.decode(), nil
}

// ListMessages returns chronological messages for a channel (capped by limit).
func (s *Store) ListMessages(channelID string, limit int) ([]Message, error) {
	return s.ListMessagesByTopic(channelID, "", limit)
}

// GetMessageWidgets returns the persisted widgets array for a specific message in a channel.
func (s *Store) GetMessageWidgets(channelID string, msgID int64) ([]WidgetPayload, error) {
	if msgID <= 0 {
		return nil, newErr("message_id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	var raw string
	err := s.db.QueryRow(`SELECT widgets_json FROM assistant_messages WHERE id = ? AND channel_id = ?`, msgID, cleanCh).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr("message not found", http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var widgets []WidgetPayload
	if err := json.Unmarshal([]byte(raw), &widgets); err != nil {
		return nil, err
	}
	return widgets, nil
}

// ListContextMessages returns unobserved messages for the active (channel_id, context_epoch).
func (s *Store) ListContextMessages(channelID string, epoch, limit int) ([]Message, error) {
	return s.ListTopicContextMessages(channelID, epoch, "", limit)
}

// ListUnobservedMessages returns unobserved user/assistant messages across channels for Observational Memory.
func (s *Store) ListUnobservedMessages(channelID string, limit int) ([]Message, error) {
	return s.listUnobservedWhere(channelID, "", limit)
}

// MarkMessagesObserved marks message IDs <= maxID as observed.
func (s *Store) MarkMessagesObserved(channelID string, maxID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if channelID != "" {
		_, err := s.db.Exec(`UPDATE assistant_messages SET observed = 1 WHERE channel_id = ? AND id <= ? AND observed = 0`, channelID, maxID)
		return err
	}
	_, err := s.db.Exec(`UPDATE assistant_messages SET observed = 1 WHERE id <= ? AND observed = 0`, maxID)
	return err
}

// GetMessageModel returns the recorded model slug for a stored message ID.
func (s *Store) GetMessageModel(id int64) string {
	if id <= 0 {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var model string
	_ = s.db.QueryRow(`SELECT model FROM assistant_messages WHERE id = ?`, id).Scan(&model)
	return strings.TrimSpace(model)
}

// HasExternalMessage reports whether a message from source with externalID has already been ingested.
func (s *Store) HasExternalMessage(source, externalID string) bool {
	if strings.TrimSpace(source) == "" || strings.TrimSpace(externalID) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_messages WHERE source = ? AND external_id = ? AND external_id != ''`, source, externalID).Scan(&n)
	return n > 0
}
