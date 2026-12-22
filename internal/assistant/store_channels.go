package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// Channel represents one persistent assistant conversation stream.
type Channel struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	Model          string `json:"model"`
	ContextEpoch   int    `json:"context_epoch"`
	AttentionCount int    `json:"attention_count,omitempty"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

const (
	metaKeyDeletedChannels        = "deleted_channels"
	metaKeyConsolidateWorkChannel = "consolidate_work_channel_v1"
	defaultGeneralChannelDesc     = "Default assistant channel for conversations, work, ops, and alerts"
)

func deletedChannelsQuery(qr interface {
	QueryRow(string, ...any) *sql.Row
},
) map[string]bool {
	out := make(map[string]bool)
	var raw string
	err := qr.QueryRow(`SELECT value FROM assistant_meta WHERE key = ?`, metaKeyDeletedChannels).Scan(&raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return out
	}
	var ids []string
	if json.Unmarshal([]byte(raw), &ids) != nil {
		return out
	}
	for _, id := range ids {
		if clean := normalizeChannelIDValue(id); clean != "" && clean != "general" && clean != "events" {
			out[clean] = true
		}
	}
	return out
}

func (s *Store) deletedChannelsLocked() map[string]bool {
	return deletedChannelsQuery(s.db)
}

func saveDeletedChannelsExec(exec interface {
	Exec(string, ...any) (sql.Result, error)
}, deleted map[string]bool,
) error {
	keys := make([]string, 0, len(deleted))
	for k, ok := range deleted {
		if ok && k != "" && k != "general" && k != "events" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	b, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	_, err = exec.Exec(
		`INSERT INTO assistant_meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaKeyDeletedChannels, string(b),
	)
	return err
}

// IsChannelDeleted reports whether id was explicitly deleted by the user.
func (s *Store) IsChannelDeleted(id string) bool {
	clean := normalizeChannelIDValue(id)
	if clean == "" || clean == "general" || clean == "events" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deletedChannelsLocked()[clean]
}

func (s *Store) seedDefaultChannels() error {
	now := registry.NowISO()
	s.mu.Lock()
	deleted := s.deletedChannelsLocked()
	s.mu.Unlock()
	defaults := []Channel{
		{ID: "general", Title: "#general", Description: defaultGeneralChannelDesc},
		{ID: "events", Title: "#events", Description: "Live zero-token Fleet & assistant event feed"},
	}
	for _, ch := range defaults {
		if deleted[ch.ID] {
			continue
		}
		if _, err := s.db.Exec(
			`INSERT OR IGNORE INTO assistant_channels(id, title, description, model, context_epoch, created_at, updated_at)
			 VALUES (?, ?, ?, ?, 1, ?, ?)`,
			ch.ID, ch.Title, ch.Description, ch.Model, now, now,
		); err != nil {
			return err
		}
	}
	return nil
}

// ListChannels returns all channels sorted with general and events first.
func (s *Store) ListChannels() ([]Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id, title, description, model, context_epoch, created_at, updated_at
		FROM assistant_channels
		ORDER BY CASE id WHEN 'general' THEN 0 WHEN 'events' THEN 1 ELSE 2 END, id ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Channel
	for rows.Next() {
		var ch Channel
		if err := rows.Scan(&ch.ID, &ch.Title, &ch.Description, &ch.Model, &ch.ContextEpoch, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

// GetChannel returns one channel by ID.
func (s *Store) GetChannel(id string) (*Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, newErr("channel id is required", http.StatusBadRequest)
	}
	var ch Channel
	err := s.db.QueryRow(
		`SELECT id, title, description, model, context_epoch, created_at, updated_at FROM assistant_channels WHERE id = ?`, id,
	).Scan(&ch.ID, &ch.Title, &ch.Description, &ch.Model, &ch.ContextEpoch, &ch.CreatedAt, &ch.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(fmt.Sprintf("channel %q not found", id), http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &ch, nil
}

// UpsertChannel creates or updates a channel.
func (s *Store) UpsertChannel(id, title, description, model string) (Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(id, "#")))
	if id == "" {
		return Channel{}, newErr("channel id is required", http.StatusBadRequest)
	}
	for _, r := range id {
		valid := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if !valid {
			return Channel{}, newErr("channel id must contain only lowercase letters, digits, '-' or '_'", http.StatusBadRequest)
		}
	}
	now := registry.NowISO()
	title = cmp.Or(strings.TrimSpace(title), "#"+id)
	if _, err := s.db.Exec(
		`INSERT INTO assistant_channels(id, title, description, model, context_epoch, created_at, updated_at)
		 VALUES (?, ?, ?, ?, 1, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   title = excluded.title,
		   description = excluded.description,
		   model = excluded.model,
		   updated_at = excluded.updated_at`,
		id, title, strings.TrimSpace(description), strings.TrimSpace(model), now, now,
	); err != nil {
		return Channel{}, err
	}
	var ch Channel
	if err := s.db.QueryRow(
		`SELECT id, title, description, model, context_epoch, created_at, updated_at FROM assistant_channels WHERE id = ?`, id,
	).Scan(&ch.ID, &ch.Title, &ch.Description, &ch.Model, &ch.ContextEpoch, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
		return Channel{}, err
	}
	deleted := s.deletedChannelsLocked()
	if deleted[id] {
		delete(deleted, id)
		if err := saveDeletedChannelsExec(s.db, deleted); err != nil {
			return Channel{}, err
		}
	}
	return ch, nil
}

// DeleteChannel removes a custom or non-core channel, cleans active queue/grant state, and records it as deleted so seedDefaultChannels does not recreate it.
func (s *Store) DeleteChannel(id string) error {
	cleanID := normalizeChannelIDValue(id)
	if cleanID == "" {
		return newErr("channel id is required", http.StatusBadRequest)
	}
	if cleanID == "general" || cleanID == "events" {
		return newErr(fmt.Sprintf("system channel %q cannot be deleted", cleanID), http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`DELETE FROM assistant_channels WHERE id = ?`, cleanID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(fmt.Sprintf("channel %q not found", cleanID), http.StatusNotFound)
	}
	for _, stmt := range []string{
		`DELETE FROM assistant_inbox WHERE channel_id = ? AND status = 'queued'`,
		`DELETE FROM assistant_frontier_grants WHERE channel_id = ?`,
		`DELETE FROM assistant_auth_grants WHERE channel_id = ?`,
		`DELETE FROM assistant_timers WHERE channel_id = ?`,
	} {
		if _, err := tx.Exec(stmt, cleanID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`UPDATE assistant_approvals SET status = 'cancelled', decided_at = ? WHERE channel_id = ? AND status = 'pending'`,
		now, cleanID,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET status = 'cancelled', updated_at = ? WHERE channel_id = ? AND status IN ('running', 'waiting_approval', 'paused_limit')`,
		now, cleanID,
	); err != nil {
		return err
	}
	deleted := deletedChannelsQuery(tx)
	deleted[cleanID] = true
	if err := saveDeletedChannelsExec(tx, deleted); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetChannelContext increments context_epoch so active LLM context starts fresh,
// and optionally clears channel scrollback & pending approvals without touching long-term memory.
func (s *Store) ResetChannelContext(id string, clearHistory bool) (Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanID := strings.TrimSpace(id)
	now := registry.NowISO()
	tx, err := s.db.Begin()
	if err != nil {
		return Channel{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(
		`UPDATE assistant_channels SET context_epoch = context_epoch + 1, updated_at = ? WHERE id = ?`,
		now, cleanID,
	)
	if err != nil {
		return Channel{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Channel{}, newErr(fmt.Sprintf("channel %q not found", id), http.StatusNotFound)
	}
	if _, err := tx.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ?`, cleanID); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ?`, cleanID); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_timers WHERE channel_id = ? AND topic_id != ''`, cleanID); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_topics SET status = 'done', closed_at = ?, updated_at = ?
		 WHERE channel_id = ? AND status != 'done'`,
		now, now, cleanID,
	); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_approvals SET status = 'cancelled', decided_at = ? WHERE channel_id = ? AND status = 'pending'`,
		now, cleanID,
	); err != nil {
		return Channel{}, err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_runs SET status = 'cancelled', updated_at = ?
		 WHERE channel_id = ? AND status IN ('running', 'waiting_approval', 'paused_limit')`,
		now, cleanID,
	); err != nil {
		return Channel{}, err
	}
	if clearHistory {
		if _, err := tx.Exec(
			`DELETE FROM assistant_run_steps WHERE run_id IN (SELECT id FROM assistant_runs WHERE channel_id = ?)`,
			cleanID,
		); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_runs WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(
			`DELETE FROM assistant_code_session_data WHERE scope_key = ? OR scope_key IN (SELECT 'topic:' || id FROM assistant_topics WHERE channel_id = ?)`,
			"channel:"+cleanID, cleanID,
		); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_topic_compactions WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_memory_extractions WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_topics WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_messages WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_widget_actions WHERE channel_id = ?`, cleanID); err != nil {
			return Channel{}, err
		}
	}
	var ch Channel
	if err := tx.QueryRow(
		`SELECT id, title, description, model, context_epoch, created_at, updated_at FROM assistant_channels WHERE id = ?`, cleanID,
	).Scan(&ch.ID, &ch.Title, &ch.Description, &ch.Model, &ch.ContextEpoch, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
		return Channel{}, err
	}
	if err := tx.Commit(); err != nil {
		return Channel{}, err
	}
	return ch, nil
}

type workTopicMigrationRow struct {
	id    string
	epoch int
	slug  string
}

func migrateConsolidateWorkChannel(db *sql.DB) error {
	return runOnceMetaMigration(db, metaKeyConsolidateWorkChannel, func() error {
		var workEpoch int
		err := db.QueryRow(`SELECT context_epoch FROM assistant_channels WHERE id = 'work'`).Scan(&workEpoch)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		workEpoch = max(workEpoch, 1)
		now := registry.NowISO()

		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO assistant_channels(id, title, description, model, context_epoch, created_at, updated_at)
			 VALUES ('general', '#general', ?, '', 1, ?, ?)`,
			defaultGeneralChannelDesc, now, now,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE assistant_channels SET description = ?, updated_at = ?
			 WHERE id = 'general' AND description = 'Personal assistant conversation, errands, and high-signal alerts'`,
			defaultGeneralChannelDesc, now,
		); err != nil {
			return err
		}
		var genEpoch int
		if err := tx.QueryRow(`SELECT context_epoch FROM assistant_channels WHERE id = 'general'`).Scan(&genEpoch); err != nil {
			return err
		}
		genEpoch = max(genEpoch, 1)

		if err := migrateWorkChannelTopicsTx(tx, workEpoch, genEpoch, now); err != nil {
			return err
		}
		if err := migrateWorkChannelRowsTx(tx, workEpoch, genEpoch); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM assistant_channels WHERE id = 'work'`); err != nil {
			return err
		}
		deleted := deletedChannelsQuery(tx)
		deleted["work"] = true
		if err := saveDeletedChannelsExec(tx, deleted); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func readWorkTopicMigrationRowsTx(tx *sql.Tx) ([]workTopicMigrationRow, error) {
	rows, err := tx.Query(`SELECT id, context_epoch, slug FROM assistant_topics WHERE channel_id = 'work'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var topics []workTopicMigrationRow
	for rows.Next() {
		var r workTopicMigrationRow
		if sErr := rows.Scan(&r.id, &r.epoch, &r.slug); sErr != nil {
			return nil, sErr
		}
		topics = append(topics, r)
	}
	return topics, rows.Err()
}

func migrateWorkChannelTopicsTx(tx *sql.Tx, workEpoch, genEpoch int, now string) error {
	topics, err := readWorkTopicMigrationRowsTx(tx)
	if err != nil {
		return err
	}

	for _, top := range topics {
		targetEpoch := 0
		if top.epoch == workEpoch {
			targetEpoch = genEpoch
		}
		nextSlug, err := deduplicateTopicSlugForChannelTx(tx, "general", targetEpoch, top.slug, top.id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE assistant_topics SET channel_id = 'general', context_epoch = ?, slug = ? WHERE id = ?`,
			targetEpoch, nextSlug, top.id,
		); err != nil {
			return err
		}
		for _, q := range []string{
			`UPDATE assistant_messages SET channel_id = 'general', context_epoch = ? WHERE topic_id = ?`,
			`UPDATE assistant_runs SET channel_id = 'general', context_epoch = ? WHERE topic_id = ?`,
			`UPDATE assistant_topic_compactions SET channel_id = 'general', context_epoch = ? WHERE topic_id = ?`,
		} {
			if _, err := tx.Exec(q, targetEpoch, top.id); err != nil {
				return err
			}
		}
		aliases, err := readTopicAliasesTx(tx, top.id)
		if err != nil {
			return err
		}
		if len(aliases) > 0 {
			if _, err := tx.Exec(`DELETE FROM assistant_topic_aliases WHERE topic_id = ?`, top.id); err != nil {
				return err
			}
			for _, alias := range aliases {
				if alias == nextSlug {
					continue
				}
				if _, err := tx.Exec(
					`INSERT OR IGNORE INTO assistant_topic_aliases(channel_id, context_epoch, alias_slug, topic_id, created_at)
					 VALUES ('general', ?, ?, ?, ?)`,
					targetEpoch, alias, top.id, now,
				); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func migrateWorkChannelRowsTx(tx *sql.Tx, workEpoch, genEpoch int) error {
	for _, q := range []string{
		`UPDATE assistant_messages SET channel_id = 'general', context_epoch = CASE WHEN context_epoch = ? THEN ? ELSE 0 END WHERE channel_id = 'work'`,
		`UPDATE assistant_runs SET channel_id = 'general', context_epoch = CASE WHEN context_epoch = ? THEN ? ELSE 0 END WHERE channel_id = 'work'`,
		`UPDATE assistant_topic_compactions SET channel_id = 'general', context_epoch = CASE WHEN context_epoch = ? THEN ? ELSE 0 END WHERE channel_id = 'work'`,
	} {
		if _, err := tx.Exec(q, workEpoch, genEpoch); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`UPDATE assistant_inbox SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_timers SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_approvals SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_outbox SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_files SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_read_receipts SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_external_message_refs SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_widget_actions SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_event_decisions SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_briefing_items SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_memory_extractions SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_goals SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_discovery_plans SET channel_id = 'general' WHERE channel_id = 'work'`,
		`UPDATE assistant_digests SET suggested_channel = 'general' WHERE suggested_channel = 'work'`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`DELETE FROM assistant_frontier_grants WHERE channel_id = 'work'
		 AND topic_id IN (SELECT topic_id FROM assistant_frontier_grants WHERE channel_id = 'general')`,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_frontier_grants SET channel_id = 'general', context_epoch = ? WHERE channel_id = 'work'`,
		genEpoch,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`DELETE FROM assistant_auth_grants WHERE channel_id = 'work'
		 AND EXISTS (SELECT 1 FROM assistant_auth_grants g WHERE g.channel_id = 'general' AND g.topic_id = assistant_auth_grants.topic_id AND g.domain = assistant_auth_grants.domain)`,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE assistant_auth_grants SET channel_id = 'general', context_epoch = ? WHERE channel_id = 'work'`,
		genEpoch,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE OR IGNORE assistant_sandbox_files SET channel_id = 'general' WHERE channel_id = 'work'`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_sandbox_files WHERE channel_id = 'work'`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_discord_state WHERE channel_id = 'work'`); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE OR IGNORE assistant_code_session_data SET scope_key = ? WHERE scope_key = ?`,
		fmt.Sprintf("channel:general:epoch:%d", genEpoch),
		fmt.Sprintf("channel:work:epoch:%d", workEpoch),
	); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM assistant_code_session_data WHERE scope_key LIKE 'channel:work%'`); err != nil {
		return err
	}
	return nil
}
