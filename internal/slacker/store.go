package slacker

import (
	"database/sql"
	"errors"
	"sync"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const slackerSchema = `
CREATE TABLE IF NOT EXISTS slacker_runtime (
  role          TEXT PRIMARY KEY,
  pid           INTEGER NOT NULL DEFAULT 0,
  connected     INTEGER NOT NULL DEFAULT 0,
  last_poll_at  TEXT NOT NULL DEFAULT '',
  last_event_at TEXT NOT NULL DEFAULT '',
  last_error    TEXT NOT NULL DEFAULT '',
  updated_at    TEXT NOT NULL
);
`

// Store manages persisted Socket Mode listener runtime status in ~/.fleet/slacker.db.
type Store struct {
	Path string
	mu   sync.Mutex
	db   *sql.DB
}

// Open opens or initializes slacker.db at path.
func Open(path string) (*Store, error) {
	db, err := registry.OpenSQLite(path, slackerSchema, "", nil)
	if err != nil {
		return nil, err
	}
	return &Store{
		Path: path,
		db:   db,
	}, nil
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
		return nil, errors.New("slacker store closed")
	}
	return s.db, nil
}

// UpsertRuntime records listener runtime status in slacker_runtime.
func (s *Store) UpsertRuntime(role string, pid int, connected bool, lastEventAt, lastErr string) error {
	now := registry.NowISO()
	connInt := 0
	if connected {
		connInt = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return err
	}
	_, err = db.Exec(
		`INSERT INTO slacker_runtime(role, pid, connected, last_poll_at, last_event_at, last_error, updated_at)
		 VALUES(?, ?, ?, '', ?, ?, ?)
		 ON CONFLICT(role) DO UPDATE SET
		   pid = excluded.pid,
		   connected = excluded.connected,
		   last_event_at = CASE WHEN excluded.last_event_at != '' THEN excluded.last_event_at ELSE slacker_runtime.last_event_at END,
		   last_error = excluded.last_error,
		   updated_at = excluded.updated_at`,
		role, pid, connInt, lastEventAt, lastErr, now,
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
	rows, err := db.Query(
		`SELECT role, pid, connected, last_event_at, last_error, updated_at
		 FROM slacker_runtime
		 WHERE role = 'listener' OR role LIKE 'listener:%'
		 ORDER BY role ASC`,
	)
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
