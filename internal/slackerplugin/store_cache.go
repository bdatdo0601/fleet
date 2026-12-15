package slackerplugin

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const slackUserUpsertSQL = `INSERT INTO slack_users(account, user_id, username, display_name, real_name, is_bot, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(account, user_id) DO UPDATE SET
	username = CASE WHEN excluded.username != '' THEN excluded.username ELSE slack_users.username END,
	display_name = CASE WHEN excluded.display_name != '' THEN excluded.display_name ELSE slack_users.display_name END,
	real_name = CASE WHEN excluded.real_name != '' THEN excluded.real_name ELSE slack_users.real_name END,
	is_bot = CASE WHEN excluded.is_bot != 0 THEN excluded.is_bot ELSE slack_users.is_bot END,
	updated_at = excluded.updated_at`

const slackChannelUpsertSQL = `INSERT INTO slack_channels(account, channel_id, name, channel_type, is_private, dm_user_id, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(account, channel_id) DO UPDATE SET
	name = CASE WHEN excluded.name != '' THEN excluded.name ELSE slack_channels.name END,
	channel_type = CASE WHEN excluded.channel_type != '' THEN excluded.channel_type ELSE slack_channels.channel_type END,
	is_private = CASE WHEN excluded.is_private != 0 THEN excluded.is_private ELSE slack_channels.is_private END,
	dm_user_id = CASE WHEN excluded.dm_user_id != '' THEN excluded.dm_user_id ELSE slack_channels.dm_user_id END,
	updated_at = excluded.updated_at`

func upsertSlackChannelLocked(db *sql.DB, ch CachedSlackChannel, now string) error {
	_, err := db.Exec(
		slackChannelUpsertSQL,
		ch.Account,
		strings.TrimSpace(ch.ChannelID),
		strings.TrimPrefix(strings.TrimSpace(ch.Name), "#"),
		strings.TrimSpace(ch.ChannelType),
		boolToInt(ch.IsPrivate),
		strings.TrimSpace(ch.DMUserID),
		cmp.Or(strings.TrimSpace(ch.UpdatedAt), now),
	)
	return err
}

func queryOneCachedRow[T any](
	s *Store,
	account, rawKey, query string,
	scan func(interface{ Scan(dest ...any) error }) (T, error),
) (T, bool, error) {
	var zero T
	acct, err := NormalizeAccountID(account)
	if err != nil {
		return zero, false, err
	}
	cleanKey := strings.TrimSpace(rawKey)
	if cleanKey == "" {
		return zero, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return zero, false, err
	}
	row, err := scan(db.QueryRow(query, acct, cleanKey))
	if errors.Is(err, sql.ErrNoRows) {
		return zero, false, nil
	}
	if err != nil {
		return zero, false, err
	}
	return row, true, nil
}

// UpsertSlackUser inserts or updates a cached Slack user identity in slacker.db.
func (s *Store) UpsertSlackUser(u CachedSlackUser) error {
	uid := strings.TrimSpace(u.UserID)
	if uid == "" {
		return nil
	}
	acct, err := NormalizeAccountID(u.Account)
	if err != nil {
		return err
	}
	now := cmp.Or(strings.TrimSpace(u.UpdatedAt), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.Exec(
		slackUserUpsertSQL,
		acct,
		uid,
		strings.TrimSpace(u.Username),
		strings.TrimSpace(u.DisplayName),
		strings.TrimSpace(u.RealName),
		boolToInt(u.IsBot),
		now,
	)
	return err
}

// UpsertSlackUsers bulk-upserts cached Slack users inside a single SQLite transaction.
func (s *Store) UpsertSlackUsers(users []CachedSlackUser) error {
	if len(users) == 0 {
		return nil
	}
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(slackUserUpsertSQL)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, u := range users {
		uid := strings.TrimSpace(u.UserID)
		if uid == "" {
			continue
		}
		acct, nErr := NormalizeAccountID(u.Account)
		if nErr != nil {
			continue
		}
		if _, eErr := stmt.Exec(
			acct,
			uid,
			strings.TrimSpace(u.Username),
			strings.TrimSpace(u.DisplayName),
			strings.TrimSpace(u.RealName),
			boolToInt(u.IsBot),
			cmp.Or(strings.TrimSpace(u.UpdatedAt), now),
		); eErr != nil {
			return eErr
		}
	}
	return tx.Commit()
}

func scanSlackUserRow(scanner interface{ Scan(dest ...any) error }) (CachedSlackUser, error) {
	var u CachedSlackUser
	var isBot int
	if err := scanner.Scan(&u.Account, &u.UserID, &u.Username, &u.DisplayName, &u.RealName, &isBot, &u.UpdatedAt); err != nil {
		return CachedSlackUser{}, err
	}
	u.IsBot = isBot != 0
	return u, nil
}

// GetSlackUser looks up a cached Slack user by (account, userID).
func (s *Store) GetSlackUser(account, userID string) (CachedSlackUser, bool, error) {
	return queryOneCachedRow(
		s,
		account,
		userID,
		`SELECT account, user_id, username, display_name, real_name, is_bot, updated_at
		 FROM slack_users WHERE account = ? AND user_id = ?`,
		scanSlackUserRow,
	)
}

// FindSlackUserByName looks up a cached Slack user by username, display name, or real name.
func (s *Store) FindSlackUserByName(account, name string) (CachedSlackUser, bool, error) {
	acct, err := NormalizeAccountID(account)
	if err != nil {
		return CachedSlackUser{}, false, err
	}
	clean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "@")
	if clean == "" {
		return CachedSlackUser{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return CachedSlackUser{}, false, err
	}
	u, err := scanSlackUserRow(db.QueryRow(
		`SELECT account, user_id, username, display_name, real_name, is_bot, updated_at
		 FROM slack_users
		 WHERE account = ?
		   AND (lower(username) = ? OR lower(display_name) = ? OR lower(real_name) = ?)
		 ORDER BY CASE
		   WHEN lower(username) = ? THEN 0
		   WHEN lower(display_name) = ? THEN 1
		   ELSE 2
		 END, updated_at DESC
		 LIMIT 1`,
		acct, clean, clean, clean, clean, clean,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return CachedSlackUser{}, false, nil
	}
	if err != nil {
		return CachedSlackUser{}, false, err
	}
	return u, true, nil
}

// UpsertSlackChannel inserts or updates a cached Slack channel or DM identity in slacker.db.
func (s *Store) UpsertSlackChannel(ch CachedSlackChannel) error {
	cid := strings.TrimSpace(ch.ChannelID)
	if cid == "" {
		return nil
	}
	acct, err := NormalizeAccountID(ch.Account)
	if err != nil {
		return err
	}
	ch.Account = acct
	now := cmp.Or(strings.TrimSpace(ch.UpdatedAt), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	return upsertSlackChannelLocked(db, ch, now)
}

// UpsertSlackChannels bulk-upserts cached Slack channels inside a single SQLite transaction.
func (s *Store) UpsertSlackChannels(chs []CachedSlackChannel) error {
	if len(chs) == 0 {
		return nil
	}
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(slackChannelUpsertSQL)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, ch := range chs {
		cid := strings.TrimSpace(ch.ChannelID)
		if cid == "" {
			continue
		}
		acct, nErr := NormalizeAccountID(ch.Account)
		if nErr != nil {
			continue
		}
		name := strings.TrimPrefix(strings.TrimSpace(ch.Name), "#")
		if _, eErr := stmt.Exec(
			acct,
			cid,
			name,
			strings.TrimSpace(ch.ChannelType),
			boolToInt(ch.IsPrivate),
			strings.TrimSpace(ch.DMUserID),
			cmp.Or(strings.TrimSpace(ch.UpdatedAt), now),
		); eErr != nil {
			return eErr
		}
	}
	return tx.Commit()
}

func scanSlackChannelCacheRow(scanner interface{ Scan(dest ...any) error }) (CachedSlackChannel, error) {
	var ch CachedSlackChannel
	var isPriv int
	if err := scanner.Scan(&ch.Account, &ch.ChannelID, &ch.Name, &ch.ChannelType, &isPriv, &ch.DMUserID, &ch.UpdatedAt); err != nil {
		return CachedSlackChannel{}, err
	}
	ch.IsPrivate = isPriv != 0
	return ch, nil
}

// GetSlackChannel looks up a cached Slack channel by (account, channelID).
func (s *Store) GetSlackChannel(account, channelID string) (CachedSlackChannel, bool, error) {
	return queryOneCachedRow(
		s,
		account,
		channelID,
		`SELECT account, channel_id, name, channel_type, is_private, dm_user_id, updated_at
		 FROM slack_channels WHERE account = ? AND channel_id = ?`,
		scanSlackChannelCacheRow,
	)
}

// FindSlackChannelByName looks up a cached Slack channel or DM by name within account.
func (s *Store) FindSlackChannelByName(account, name string) (CachedSlackChannel, bool, error) {
	clean := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "#"), "@")
	return queryOneCachedRow(
		s,
		account,
		clean,
		`SELECT account, channel_id, name, channel_type, is_private, dm_user_id, updated_at
		 FROM slack_channels
		 WHERE account = ? AND lower(name) = ?
		 ORDER BY updated_at DESC
		 LIMIT 1`,
		scanSlackChannelCacheRow,
	)
}

// FindDMChannelByUserID looks up a cached DM channel for (account, dmUserID).
func (s *Store) FindDMChannelByUserID(account, userID string) (CachedSlackChannel, bool, error) {
	return queryOneCachedRow(
		s,
		account,
		userID,
		`SELECT account, channel_id, name, channel_type, is_private, dm_user_id, updated_at
		 FROM slack_channels
		 WHERE account = ? AND dm_user_id = ? AND (channel_type = 'im' OR channel_type = '')
		 ORDER BY updated_at DESC
		 LIMIT 1`,
		scanSlackChannelCacheRow,
	)
}

func (s *Store) queryCachedChannels(query string, arg string) ([]CachedSlackChannel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(query, arg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CachedSlackChannel
	for rows.Next() {
		ch, sErr := scanSlackChannelCacheRow(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

// FindSlackChannelsByID returns all cached channel entries across accounts matching channelID.
func (s *Store) FindSlackChannelsByID(channelID string) ([]CachedSlackChannel, error) {
	cid := strings.TrimSpace(channelID)
	if cid == "" {
		return nil, nil
	}
	return s.queryCachedChannels(
		`SELECT account, channel_id, name, channel_type, is_private, dm_user_id, updated_at
		 FROM slack_channels WHERE channel_id = ? ORDER BY account ASC`,
		cid,
	)
}

// FindSlackChannelsByNameAnyAccount returns all cached channel entries across accounts matching name.
func (s *Store) FindSlackChannelsByNameAnyAccount(name string) ([]CachedSlackChannel, error) {
	clean := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "#"), "@")
	if clean == "" {
		return nil, nil
	}
	return s.queryCachedChannels(
		`SELECT account, channel_id, name, channel_type, is_private, dm_user_id, updated_at
		 FROM slack_channels WHERE lower(name) = ? ORDER BY account ASC`,
		clean,
	)
}
