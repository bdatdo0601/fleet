package slackerplugin

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	defaultMaxOutboxRows = 5000
	metaEmojisSeededKey  = "emojis_seeded"
)

const slackerPluginSchema = `
CREATE TABLE IF NOT EXISTS slacker_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS accounts (
  id                  TEXT PRIMARY KEY,
  enabled             INTEGER NOT NULL DEFAULT 1,
  authorized_user_id  TEXT NOT NULL DEFAULT '',
  authorized_user     TEXT NOT NULL DEFAULT '',
  bot_user_id         TEXT NOT NULL DEFAULT '',
  bot_user            TEXT NOT NULL DEFAULT '',
  team_id             TEXT NOT NULL DEFAULT '',
  team_name           TEXT NOT NULL DEFAULT '',
  allow_unmapped_send INTEGER NOT NULL DEFAULT 0,
  allow_self_events   INTEGER NOT NULL DEFAULT 0,
  updated_at          TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS channel_mappings (
  channel_key         TEXT PRIMARY KEY,
  account             TEXT NOT NULL,
  channel_id          TEXT NOT NULL,
  channel_name        TEXT NOT NULL DEFAULT '',
  enabled             INTEGER NOT NULL DEFAULT 1,
  devices_json        TEXT NOT NULL DEFAULT '[]',
  harness             TEXT NOT NULL DEFAULT '',
  backend             TEXT NOT NULL DEFAULT '',
  strategy            TEXT NOT NULL DEFAULT '',
  policy              TEXT NOT NULL DEFAULT 'auto',
  repo_path           TEXT NOT NULL DEFAULT '',
  use_tmux            INTEGER NOT NULL DEFAULT 0,
  allow_agent_read    INTEGER NOT NULL DEFAULT 1,
  allow_agent_send    INTEGER NOT NULL DEFAULT 1,
  allowed_devices_json TEXT NOT NULL DEFAULT '[]',
  reaction_emojis_json TEXT NOT NULL DEFAULT '[]',
  prompt_template     TEXT NOT NULL DEFAULT '',
  updated_at          TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS emoji_mappings (
  emoji         TEXT PRIMARY KEY,
  harness       TEXT NOT NULL,
  backend       TEXT NOT NULL DEFAULT '',
  prompt_prefix TEXT NOT NULL DEFAULT '',
  policy        TEXT NOT NULL DEFAULT '',
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runtime_status (
  role          TEXT PRIMARY KEY,
  pid           INTEGER NOT NULL DEFAULT 0,
  connected     INTEGER NOT NULL DEFAULT 0,
  last_event_at TEXT NOT NULL DEFAULT '',
  last_error    TEXT NOT NULL DEFAULT '',
  updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tracked_contexts (
  context_key  TEXT PRIMARY KEY,
  account      TEXT NOT NULL,
  channel_id   TEXT NOT NULL,
  channel_type TEXT NOT NULL DEFAULT '',
  thread_ts    TEXT NOT NULL DEFAULT '',
  root_ts      TEXT NOT NULL DEFAULT '',
  topic_id     TEXT NOT NULL DEFAULT '',
  updated_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS event_outbox (
  seq        INTEGER PRIMARY KEY AUTOINCREMENT,
  event_json TEXT NOT NULL,
  created_at TEXT NOT NULL
);
`

// OutboxEvent is a persisted event frame served by GET /events/stream.
type OutboxEvent struct {
	Seq       int64        `json:"seq"`
	Event     events.Event `json:"event"`
	CreatedAt string       `json:"created_at"`
}

// Store owns ${DATA_DIR}/slacker.db for plugin state, mappings, tracked contexts, and event outbox.
type Store struct {
	Path          string
	mu            sync.Mutex
	db            *sql.DB
	maxOutboxRows int

	subMu sync.Mutex
	subs  map[uint64]chan struct{}
	subID uint64
}

// Open opens or initializes slacker.db at dbPath and seeds starter emoji mappings on first open.
func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, err
	}
	db, err := registry.OpenSQLite(dbPath, slackerPluginSchema, "", nil)
	if err != nil {
		return nil, err
	}
	s := &Store{
		Path:          dbPath,
		db:            db,
		maxOutboxRows: defaultMaxOutboxRows,
		subs:          make(map[uint64]chan struct{}),
	}
	if err := s.seedDefaultEmojisOnce(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

func (s *Store) dbLocked() (*sql.DB, error) {
	if s.db == nil {
		return nil, errors.New("slackerplugin store closed")
	}
	return s.db, nil
}

func (s *Store) seedDefaultEmojisOnce() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	var seeded string
	err = db.QueryRow(`SELECT value FROM slacker_meta WHERE key = ?`, metaEmojisSeededKey).Scan(&seeded)
	if err == nil && seeded == "1" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM emoji_mappings`).Scan(&count); err != nil {
		return err
	}
	now := registry.NowISO()
	if count == 0 {
		for _, em := range DefaultEmojis() {
			if _, err := db.Exec(
				`INSERT OR IGNORE INTO emoji_mappings(emoji, harness, backend, prompt_prefix, policy, updated_at) VALUES(?, ?, '', '', '', ?)`,
				em.Emoji, em.Harness, now,
			); err != nil {
				return err
			}
		}
	}
	_, err = db.Exec(
		`INSERT INTO slacker_meta(key, value) VALUES(?, '1') ON CONFLICT(key) DO UPDATE SET value = '1'`,
		metaEmojisSeededKey,
	)
	return err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// UpsertAccount inserts or updates non-secret account metadata.
func (s *Store) UpsertAccount(acct AccountMeta) error {
	id, err := NormalizeAccountID(acct.ID)
	if err != nil {
		return err
	}
	acct.ID = id
	acct.UpdatedAt = cmp.Or(strings.TrimSpace(acct.UpdatedAt), registry.NowISO())

	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.Exec(
		`INSERT INTO accounts(
			id, enabled, authorized_user_id, authorized_user, bot_user_id, bot_user,
			team_id, team_name, allow_unmapped_send, allow_self_events, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			authorized_user_id = excluded.authorized_user_id,
			authorized_user = excluded.authorized_user,
			bot_user_id = excluded.bot_user_id,
			bot_user = excluded.bot_user,
			team_id = excluded.team_id,
			team_name = excluded.team_name,
			allow_unmapped_send = excluded.allow_unmapped_send,
			allow_self_events = excluded.allow_self_events,
			updated_at = excluded.updated_at`,
		acct.ID,
		boolToInt(acct.Enabled),
		strings.TrimSpace(acct.AuthorizedUserID),
		strings.TrimSpace(acct.AuthorizedUser),
		strings.TrimSpace(acct.BotUserID),
		strings.TrimSpace(acct.BotUser),
		strings.TrimSpace(acct.TeamID),
		strings.TrimSpace(acct.TeamName),
		boolToInt(acct.AllowUnmappedSend),
		boolToInt(acct.AllowSelfEvents),
		acct.UpdatedAt,
	)
	return err
}

// EnsureAccount creates an enabled account row only if it does not already exist.
func (s *Store) EnsureAccount(id string) error {
	norm, err := NormalizeAccountID(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.Exec(
		`INSERT OR IGNORE INTO accounts(id, enabled, updated_at) VALUES(?, 1, ?)`,
		norm, registry.NowISO(),
	)
	return err
}

// DeleteAccount removes an account and its channel mappings.
func (s *Store) DeleteAccount(id string) (bool, error) {
	norm, err := NormalizeAccountID(id)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return false, err
	}
	res, err := db.Exec(`DELETE FROM accounts WHERE id = ?`, norm)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	_, _ = db.Exec(`DELETE FROM channel_mappings WHERE account = ?`, norm)
	return n > 0, nil
}

// GetAccount loads one account row by ID.
func (s *Store) GetAccount(id string) (AccountMeta, bool, error) {
	norm, err := NormalizeAccountID(id)
	if err != nil {
		return AccountMeta{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return AccountMeta{}, false, err
	}
	var a AccountMeta
	var enabled, unmapped, selfEv int
	err = db.QueryRow(
		`SELECT id, enabled, authorized_user_id, authorized_user, bot_user_id, bot_user,
		        team_id, team_name, allow_unmapped_send, allow_self_events, updated_at
		 FROM accounts WHERE id = ?`,
		norm,
	).Scan(&a.ID, &enabled, &a.AuthorizedUserID, &a.AuthorizedUser, &a.BotUserID, &a.BotUser,
		&a.TeamID, &a.TeamName, &unmapped, &selfEv, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountMeta{}, false, nil
	}
	if err != nil {
		return AccountMeta{}, false, err
	}
	a.Enabled = enabled != 0
	a.AllowUnmappedSend = unmapped != 0
	a.AllowSelfEvents = selfEv != 0
	return a, true, nil
}

// ListAccounts returns all account metadata rows sorted by ID.
func (s *Store) ListAccounts() ([]AccountMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(
		`SELECT id, enabled, authorized_user_id, authorized_user, bot_user_id, bot_user,
		        team_id, team_name, allow_unmapped_send, allow_self_events, updated_at
		 FROM accounts ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []AccountMeta{}
	for rows.Next() {
		var a AccountMeta
		var enabled, unmapped, selfEv int
		if err := rows.Scan(&a.ID, &enabled, &a.AuthorizedUserID, &a.AuthorizedUser, &a.BotUserID, &a.BotUser,
			&a.TeamID, &a.TeamName, &unmapped, &selfEv, &a.UpdatedAt); err != nil {
			return nil, err
		}
		a.Enabled = enabled != 0
		a.AllowUnmappedSend = unmapped != 0
		a.AllowSelfEvents = selfEv != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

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

// UpsertRuntime records listener runtime status in runtime_status.
func (s *Store) UpsertRuntime(role string, pid int, connected bool, lastEventAt, lastErr string) error {
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.Exec(
		`INSERT INTO runtime_status(role, pid, connected, last_event_at, last_error, updated_at)
		 VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(role) DO UPDATE SET
			pid = excluded.pid,
			connected = excluded.connected,
			last_event_at = CASE WHEN excluded.last_event_at != '' THEN excluded.last_event_at ELSE runtime_status.last_event_at END,
			last_error = excluded.last_error,
			updated_at = excluded.updated_at`,
		role, pid, boolToInt(connected), lastEventAt, lastErr, now,
	)
	return err
}

// ListRuntimes returns all recorded Socket Mode listener runtime rows.
func (s *Store) ListRuntimes() ([]RuntimeStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT role, pid, connected, last_event_at, last_error, updated_at FROM runtime_status ORDER BY role ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []RuntimeStatus{}
	for rows.Next() {
		var r RuntimeStatus
		var conn int
		if err := rows.Scan(&r.Role, &r.PID, &conn, &r.LastEventAt, &r.LastError, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Connected = conn != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func trackedContextKey(tc TrackedContext) string {
	acct := cmp.Or(strings.ToLower(strings.TrimSpace(tc.Account)), DefaultAccountID)
	if tc.TopicID != "" {
		return fmt.Sprintf("topic:%s:%s:%s:%s", tc.TopicID, acct, tc.ChannelID, cmp.Or(tc.ThreadTS, tc.RootTS))
	}
	return fmt.Sprintf("conv:%s:%s:%s:%s", acct, tc.ChannelID, tc.ThreadTS, tc.RootTS)
}

// UpsertTrackedContext inserts or updates a tracked conversation binding.
func (s *Store) UpsertTrackedContext(tc TrackedContext) error {
	if strings.TrimSpace(tc.ChannelID) == "" {
		return nil
	}
	tc.Account = cmp.Or(strings.ToLower(strings.TrimSpace(tc.Account)), DefaultAccountID)
	tc.UpdatedAt = cmp.Or(strings.TrimSpace(tc.UpdatedAt), registry.NowISO())
	key := trackedContextKey(tc)
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.Exec(
		`INSERT INTO tracked_contexts(context_key, account, channel_id, channel_type, thread_ts, root_ts, topic_id, updated_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(context_key) DO UPDATE SET
			channel_type = CASE WHEN excluded.channel_type != '' THEN excluded.channel_type ELSE tracked_contexts.channel_type END,
			thread_ts = excluded.thread_ts,
			root_ts = excluded.root_ts,
			updated_at = excluded.updated_at`,
		key, tc.Account, tc.ChannelID, tc.ChannelType, tc.ThreadTS, tc.RootTS, tc.TopicID, tc.UpdatedAt,
	)
	return err
}

// DeleteTrackedContextsByTopic deletes tracked conversation bindings associated with topicID.
func (s *Store) DeleteTrackedContextsByTopic(topicID string) error {
	clean := strings.TrimSpace(topicID)
	if clean == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.Exec(`DELETE FROM tracked_contexts WHERE topic_id = ?`, clean)
	return err
}

// ListTrackedContexts returns persisted tracked conversation bindings.
func (s *Store) ListTrackedContexts() ([]TrackedContext, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT account, channel_id, channel_type, thread_ts, root_ts, topic_id, updated_at FROM tracked_contexts ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []TrackedContext{}
	for rows.Next() {
		var tc TrackedContext
		if err := rows.Scan(&tc.Account, &tc.ChannelID, &tc.ChannelType, &tc.ThreadTS, &tc.RootTS, &tc.TopicID, &tc.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, tc)
	}
	return out, rows.Err()
}

// AppendEvent inserts an event into event_outbox, enforces ring retention, and wakes SSE subscribers.
func (s *Store) AppendEvent(ev events.Event) (OutboxEvent, error) {
	if ev.CreatedAt == "" {
		ev.CreatedAt = registry.NowISO()
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return OutboxEvent{}, err
	}
	createdAt := ev.CreatedAt

	s.mu.Lock()
	db, err := s.dbLocked()
	if err != nil {
		s.mu.Unlock()
		return OutboxEvent{}, err
	}
	res, err := db.Exec(`INSERT INTO event_outbox(event_json, created_at) VALUES(?, ?)`, string(raw), createdAt)
	if err != nil {
		s.mu.Unlock()
		return OutboxEvent{}, err
	}
	seq, _ := res.LastInsertId()
	if s.maxOutboxRows > 0 && seq > int64(s.maxOutboxRows) {
		cutoff := seq - int64(s.maxOutboxRows)
		_, _ = db.Exec(`DELETE FROM event_outbox WHERE seq <= ?`, cutoff)
	}
	s.mu.Unlock()

	s.notifySubscribers()
	return OutboxEvent{Seq: seq, Event: ev, CreatedAt: createdAt}, nil
}

// ListEventsAfter returns persisted outbox events with seq > cursor, ordered ascending.
func (s *Store) ListEventsAfter(cursor int64, limit int) ([]OutboxEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(
		`SELECT seq, event_json, created_at FROM event_outbox WHERE seq > ? ORDER BY seq ASC LIMIT ?`,
		cursor, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OutboxEvent
	for rows.Next() {
		var rec OutboxEvent
		var raw string
		if err := rows.Scan(&rec.Seq, &raw, &rec.CreatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &rec.Event); err != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// SubscribeEvents registers a non-blocking wakeup signal channel for new outbox appends.
func (s *Store) SubscribeEvents() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.subMu.Lock()
	if s.subs == nil {
		s.subs = make(map[uint64]chan struct{})
	}
	s.subID++
	id := s.subID
	s.subs[id] = ch
	s.subMu.Unlock()
	return ch, func() {
		s.subMu.Lock()
		delete(s.subs, id)
		s.subMu.Unlock()
	}
}

func (s *Store) notifySubscribers() {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for _, ch := range s.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
