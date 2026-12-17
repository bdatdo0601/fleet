package slackerplugin

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// UpsertChannel inserts or updates a ChannelMapping row.
func (s *Store) UpsertChannel(ch ChannelMapping) (ChannelMapping, error) {
	norm, err := normalizeChannelMapping(ch)
	if err != nil {
		return ChannelMapping{}, err
	}
	norm.UpdatedAt = cmp.Or(strings.TrimSpace(norm.UpdatedAt), registry.NowISO())
	devsJSON, _ := json.Marshal(norm.Devices)
	allowedJSON, _ := json.Marshal(norm.AllowedDevices)
	emojisJSON, _ := json.Marshal(norm.ReactionEmojis)
	key := ChannelKey(norm.Account, norm.ChannelID)

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return ChannelMapping{}, err
	}
	_, err = db.Exec(
		`INSERT INTO channel_mappings(
			channel_key, account, channel_id, channel_name, enabled, devices_json,
			harness, backend, strategy, policy, repo_path, use_tmux,
			allow_agent_read, allow_agent_send, allowed_devices_json, reaction_emojis_json,
			prompt_template, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_key) DO UPDATE SET
			account = excluded.account,
			channel_id = excluded.channel_id,
			channel_name = CASE WHEN excluded.channel_name != '' THEN excluded.channel_name ELSE channel_mappings.channel_name END,
			enabled = excluded.enabled,
			devices_json = excluded.devices_json,
			harness = excluded.harness,
			backend = excluded.backend,
			strategy = excluded.strategy,
			policy = excluded.policy,
			repo_path = excluded.repo_path,
			use_tmux = excluded.use_tmux,
			allow_agent_read = excluded.allow_agent_read,
			allow_agent_send = excluded.allow_agent_send,
			allowed_devices_json = excluded.allowed_devices_json,
			reaction_emojis_json = excluded.reaction_emojis_json,
			prompt_template = excluded.prompt_template,
			updated_at = excluded.updated_at`,
		key,
		norm.Account,
		norm.ChannelID,
		norm.ChannelName,
		boolToInt(norm.Enabled),
		string(devsJSON),
		norm.Harness,
		norm.Backend,
		norm.Strategy,
		norm.Policy,
		norm.RepoPath,
		boolToInt(norm.UseTmux),
		boolToInt(norm.AllowAgentRead),
		boolToInt(norm.AllowAgentSend),
		string(allowedJSON),
		string(emojisJSON),
		norm.PromptTemplate,
		norm.UpdatedAt,
	)
	if err != nil {
		return ChannelMapping{}, err
	}
	if norm.ChannelName != "" {
		_ = upsertSlackChannelLocked(db, CachedSlackChannel{Account: norm.Account, ChannelID: norm.ChannelID, Name: norm.ChannelName}, norm.UpdatedAt)
	}
	return norm, nil
}

func scanChannelRow(scanner interface{ Scan(dest ...any) error }) (ChannelMapping, error) {
	var ch ChannelMapping
	var enabled, useTmux, allowRead, allowSend int
	var devsJSON, allowedJSON, emojisJSON string
	err := scanner.Scan(
		&ch.Account,
		&ch.ChannelID,
		&ch.ChannelName,
		&enabled,
		&devsJSON,
		&ch.Harness,
		&ch.Backend,
		&ch.Strategy,
		&ch.Policy,
		&ch.RepoPath,
		&useTmux,
		&allowRead,
		&allowSend,
		&allowedJSON,
		&emojisJSON,
		&ch.PromptTemplate,
		&ch.UpdatedAt,
	)
	if err != nil {
		return ch, err
	}
	ch.Enabled = enabled != 0
	ch.UseTmux = useTmux != 0
	ch.AllowAgentRead = allowRead != 0
	ch.AllowAgentSend = allowSend != 0
	_ = json.Unmarshal([]byte(devsJSON), &ch.Devices)
	if len(ch.Devices) == 1 {
		ch.Device = ch.Devices[0]
	}
	_ = json.Unmarshal([]byte(allowedJSON), &ch.AllowedDevices)
	_ = json.Unmarshal([]byte(emojisJSON), &ch.ReactionEmojis)
	return ch, nil
}

// FindChannel looks up one channel mapping by (account, channelID).
func (s *Store) FindChannel(account, channelID string) (ChannelMapping, bool, error) {
	acct, err := NormalizeAccountID(account)
	if err != nil {
		return ChannelMapping{}, false, err
	}
	cid := strings.TrimSpace(channelID)
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return ChannelMapping{}, false, err
	}
	row := db.QueryRow(
		`SELECT account, channel_id, channel_name, enabled, devices_json, harness, backend,
		        strategy, policy, repo_path, use_tmux, allow_agent_read, allow_agent_send,
		        allowed_devices_json, reaction_emojis_json, prompt_template, updated_at
		 FROM channel_mappings
		 WHERE channel_key = ? OR (account = ? AND channel_id = ?)
		 LIMIT 1`,
		ChannelKey(acct, cid), acct, cid,
	)
	ch, err := scanChannelRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelMapping{}, false, nil
	}
	if err != nil {
		return ChannelMapping{}, false, err
	}
	return ch, true, nil
}

// ListChannels returns channel mappings filtered by optional account ID.
func (s *Store) ListChannels(accountFilter string) ([]ChannelMapping, error) {
	cleanAcct := strings.ToLower(strings.TrimSpace(accountFilter))
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	var rows *sql.Rows
	if cleanAcct != "" {
		rows, err = db.Query(
			`SELECT account, channel_id, channel_name, enabled, devices_json, harness, backend,
			        strategy, policy, repo_path, use_tmux, allow_agent_read, allow_agent_send,
			        allowed_devices_json, reaction_emojis_json, prompt_template, updated_at
			 FROM channel_mappings WHERE account = ? ORDER BY channel_key ASC`,
			cleanAcct,
		)
	} else {
		rows, err = db.Query(
			`SELECT account, channel_id, channel_name, enabled, devices_json, harness, backend,
			        strategy, policy, repo_path, use_tmux, allow_agent_read, allow_agent_send,
			        allowed_devices_json, reaction_emojis_json, prompt_template, updated_at
			 FROM channel_mappings ORDER BY channel_key ASC`,
		)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ChannelMapping{}
	for rows.Next() {
		ch, err := scanChannelRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

// DeleteChannel deletes a channel mapping by (account, channelID).
func (s *Store) DeleteChannel(account, channelID string) (bool, error) {
	acct, err := NormalizeAccountID(account)
	if err != nil {
		return false, err
	}
	cid := strings.TrimSpace(channelID)
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return false, err
	}
	res, err := db.Exec(`DELETE FROM channel_mappings WHERE channel_key = ? OR (account = ? AND channel_id = ?)`, ChannelKey(acct, cid), acct, cid)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// UpsertEmoji inserts or updates an emoji-to-harness mapping.
func (s *Store) UpsertEmoji(em EmojiMapping) (EmojiMapping, error) {
	norm, err := normalizeEmojiMapping(em)
	if err != nil {
		return EmojiMapping{}, err
	}
	norm.UpdatedAt = cmp.Or(strings.TrimSpace(norm.UpdatedAt), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return EmojiMapping{}, err
	}
	_, err = db.Exec(
		`INSERT INTO emoji_mappings(emoji, harness, backend, prompt_prefix, policy, updated_at)
		 VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(emoji) DO UPDATE SET
			harness = excluded.harness,
			backend = excluded.backend,
			prompt_prefix = excluded.prompt_prefix,
			policy = excluded.policy,
			updated_at = excluded.updated_at`,
		norm.Emoji, norm.Harness, norm.Backend, norm.PromptPrefix, norm.Policy, norm.UpdatedAt,
	)
	if err != nil {
		return EmojiMapping{}, err
	}
	return norm, nil
}

// DeleteEmoji removes an emoji mapping.
func (s *Store) DeleteEmoji(emoji string) (bool, error) {
	name := NormalizeEmoji(emoji)
	if name == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return false, err
	}
	res, err := db.Exec(`DELETE FROM emoji_mappings WHERE emoji = ?`, name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ListEmojis returns all emoji mappings sorted by emoji name.
func (s *Store) ListEmojis() ([]EmojiMapping, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT emoji, harness, backend, prompt_prefix, policy, updated_at FROM emoji_mappings ORDER BY emoji ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []EmojiMapping{}
	for rows.Next() {
		var em EmojiMapping
		if err := rows.Scan(&em.Emoji, &em.Harness, &em.Backend, &em.PromptPrefix, &em.Policy, &em.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, em)
	}
	return out, rows.Err()
}

// FindEmoji looks up one emoji mapping by normalized name.
func (s *Store) FindEmoji(emoji string) (EmojiMapping, bool, error) {
	name := NormalizeEmoji(emoji)
	if name == "" {
		return EmojiMapping{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return EmojiMapping{}, false, err
	}
	var em EmojiMapping
	err = db.QueryRow(
		`SELECT emoji, harness, backend, prompt_prefix, policy, updated_at FROM emoji_mappings WHERE emoji = ?`,
		name,
	).Scan(&em.Emoji, &em.Harness, &em.Backend, &em.PromptPrefix, &em.Policy, &em.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return EmojiMapping{}, false, nil
	}
	if err != nil {
		return EmojiMapping{}, false, err
	}
	return em, true, nil
}
