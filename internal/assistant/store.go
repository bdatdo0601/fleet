package assistant

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// SummaryCounts reports live assistant queue/approval counts for overview UI.
type SummaryCounts struct {
	Channels         int            `json:"channels"`
	PendingApprovals int            `json:"pending_approvals"`
	NeedsUserTopics  int            `json:"needs_user_topics"`
	UnreadDigest     int            `json:"unread_digest"`
	ChannelAttention map[string]int `json:"channel_attention,omitempty"`
	EnabledTimers    int            `json:"enabled_timers"`
	QueuedInbox      int            `json:"queued_inbox"`
	OutboxPending    int            `json:"outbox_pending"`
}

// Store wraps SQLite persistence in ~/.fleet/assistant.db.
type Store struct {
	Path            string
	mu              sync.Mutex
	db              *sql.DB
	telemetrySinkMu sync.RWMutex
	telemetrySink   func(telemetry.InferenceCall)
}

func randomHexID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

var (
	testDBTemplateOnce  sync.Once
	testDBTemplateBytes []byte
	testDBTemplateErr   error
)

func testAssistantDBTemplate() ([]byte, error) {
	testDBTemplateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "fleet-asst-tmpl-*")
		if err != nil {
			testDBTemplateErr = err
			return
		}
		defer func() { _ = os.RemoveAll(dir) }()
		dbPath := filepath.Join(dir, "assistant.db")
		st, err := openStoreUncached(dbPath)
		if err != nil {
			testDBTemplateErr = err
			return
		}
		if err := st.Close(); err != nil {
			testDBTemplateErr = err
			return
		}
		testDBTemplateBytes, testDBTemplateErr = os.ReadFile(dbPath)
	})
	return testDBTemplateBytes, testDBTemplateErr
}

// OpenStore initializes assistant.db at path, applies v2 clean reset when upgrading from v1, and seeds default channels.
func OpenStore(path string) (*Store, error) {
	if testing.Testing() && path != "" && path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			tmpl, err := testAssistantDBTemplate()
			if err != nil {
				return nil, err
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return nil, err
			}
			if err := os.WriteFile(path, tmpl, 0o600); err != nil {
				return nil, err
			}
			db, err := registry.OpenSQLite(path, "", "", nil)
			if err != nil {
				return nil, err
			}
			return &Store{Path: path, db: db}, nil
		}
	}
	return openStoreUncached(path)
}

func openStoreUncached(path string) (*Store, error) {
	db, err := registry.OpenSQLite(path, `CREATE TABLE IF NOT EXISTS assistant_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`, "", nil)
	if err != nil {
		return nil, err
	}
	if err := ensureV2Schema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if path != "" && path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if err := os.Chmod(path, 0o600); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_assistant_messages_external ON assistant_messages(source, external_id) WHERE external_id != ''`); err != nil {
		_ = db.Close()
		return nil, err
	}
	_, _ = db.Exec(`DROP TABLE IF EXISTS assistant_inference_calls`)
	s := &Store{Path: path, db: db}
	if err := s.seedDefaultChannels(); err != nil {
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
	return s.db.Close()
}

type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func queryStoreRows[T any](s *Store, scan func(interface{ Scan(...any) error }) (T, error), query string, args ...any) ([]T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// Summary returns aggregate counts for Fleet overview.
func (s *Store) Summary() SummaryCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sc SummaryCounts
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_channels`).Scan(&sc.Channels)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_approvals WHERE ` + activePendingApprovalWhere).Scan(&sc.PendingApprovals)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_timers WHERE enabled = 1`).Scan(&sc.EnabledTimers)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_inbox WHERE status = 'queued'`).Scan(&sc.QueuedInbox)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_outbox WHERE delivered = 0`).Scan(&sc.OutboxPending)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE packet_state IN ('collecting', 'deferred')`).Scan(&sc.UnreadDigest)
	needsCount, byChannel := s.channelAttentionCountsLocked()
	sc.NeedsUserTopics = needsCount
	if len(byChannel) > 0 {
		sc.ChannelAttention = byChannel
	}
	return sc
}

// GetMeta fetches a string value from assistant_meta by key.
func (s *Store) GetMeta(key string) (string, bool, error) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return "", false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var val string
	err := s.db.QueryRow(`SELECT value FROM assistant_meta WHERE key = ?`, clean).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// SetMeta inserts or updates a key-value entry in assistant_meta.
func (s *Store) SetMeta(key, value string) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return errors.New("meta key is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO assistant_meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		clean, value,
	)
	return err
}

// DeleteMeta removes a key from assistant_meta.
func (s *Store) DeleteMeta(key string) error {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM assistant_meta WHERE key = ?`, clean)
	return err
}
