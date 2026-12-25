// Package agents implements the SQLite v2 session registry, capability model, ACP-shaped event store, and node broker.
package agents

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	schemaVersionV2 = 2
	schemaVersionV3 = 3
)

const dropLegacyTablesSQL = `
DROP TABLE IF EXISTS agent_messages;
DROP TABLE IF EXISTS agent_reads;
DROP TABLE IF EXISTS agent_jobs;
DROP TABLE IF EXISTS agent_workers;
DROP TABLE IF EXISTS agent_sessions;
DROP TABLE IF EXISTS agent_watches;
`

const schemaV2 = `
CREATE TABLE IF NOT EXISTS nodes (
  device          TEXT PRIMARY KEY,
  version         TEXT NOT NULL DEFAULT '',
  commit_sha      TEXT NOT NULL DEFAULT '',
  online          INTEGER NOT NULL DEFAULT 0,
  workspace_dir   TEXT NOT NULL DEFAULT '',
  default_backend TEXT NOT NULL DEFAULT '',
  providers_json  TEXT NOT NULL DEFAULT '[]',
  connected_at    TEXT NOT NULL DEFAULT '',
  last_seen_at    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sessions (
  session_id          TEXT PRIMARY KEY,
  device              TEXT NOT NULL,
  harness             TEXT NOT NULL,
  backend             TEXT NOT NULL DEFAULT '',
  raw_id              TEXT NOT NULL,
  full_raw_id         TEXT NOT NULL DEFAULT '',
  pid                 INTEGER,
  cwd                 TEXT NOT NULL DEFAULT '',
  repo                TEXT NOT NULL DEFAULT '',
  branch              TEXT NOT NULL DEFAULT '',
  state               TEXT NOT NULL DEFAULT 'working',
  stop_reason         TEXT NOT NULL DEFAULT '',
  close_reason        TEXT NOT NULL DEFAULT '',
  state_changed_at    TEXT NOT NULL DEFAULT '',
  pending_action_json TEXT NOT NULL DEFAULT '',
  capabilities_json   TEXT NOT NULL DEFAULT '{}',
  title               TEXT NOT NULL DEFAULT '',
  name                TEXT NOT NULL DEFAULT '',
  custom_name         INTEGER NOT NULL DEFAULT 0,
  summary             TEXT NOT NULL DEFAULT '',
  git_status          TEXT NOT NULL DEFAULT '',
  git_diff_stat       TEXT NOT NULL DEFAULT '',
  transcript_path     TEXT NOT NULL DEFAULT '',
  live_progress_json  TEXT NOT NULL DEFAULT '',
  last_digest_json    TEXT NOT NULL DEFAULT '',
  turn_count          INTEGER NOT NULL DEFAULT 0,
  remote_url           TEXT NOT NULL DEFAULT '',
  git_remote_url       TEXT NOT NULL DEFAULT '',
  external_links_json  TEXT NOT NULL DEFAULT '[]',
  fallback_links_json  TEXT NOT NULL DEFAULT '[]',
  rex_session          TEXT NOT NULL DEFAULT '',
  rex_block           TEXT NOT NULL DEFAULT '',
  started_at          TEXT NOT NULL,
  updated_at          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_lookup
  ON sessions(device, harness, state, updated_at);

CREATE TABLE IF NOT EXISTS session_events (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id   TEXT NOT NULL,
  kind         TEXT NOT NULL,
  summary      TEXT NOT NULL DEFAULT '',
  payload_json TEXT NOT NULL DEFAULT '{}',
  created_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_session_events_sid
  ON session_events(session_id, id DESC);

CREATE TABLE IF NOT EXISTS session_artifacts (
  session_id TEXT NOT NULL,
  path       TEXT NOT NULL,
  kind       TEXT NOT NULL DEFAULT 'artifact',
  title      TEXT NOT NULL DEFAULT '',
  size_bytes INTEGER NOT NULL DEFAULT 0,
  sha256     TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (session_id, path)
);

CREATE TABLE IF NOT EXISTS session_notes (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL,
  author     TEXT NOT NULL DEFAULT '',
  body       TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_session_notes_sid
  ON session_notes(session_id, id DESC);

CREATE TABLE IF NOT EXISTS session_watches (
  id                TEXT PRIMARY KEY,
  watcher_session   TEXT NOT NULL,
  watcher_device    TEXT NOT NULL,
  topic_id          TEXT NOT NULL DEFAULT '',
  target_session    TEXT NOT NULL DEFAULT '',
  target_device     TEXT NOT NULL DEFAULT '',
  target_name       TEXT NOT NULL DEFAULT '',
  events_json       TEXT NOT NULL,
  explicit_events   INTEGER NOT NULL DEFAULT 0,
  once              INTEGER NOT NULL DEFAULT 0,
  last_notified_key TEXT NOT NULL DEFAULT '',
  created_at        TEXT NOT NULL,
  updated_at        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_session_watches_target
  ON session_watches(target_session, target_name);

CREATE TABLE IF NOT EXISTS harness_usage (
  harness      TEXT PRIMARY KEY,
  device       TEXT NOT NULL DEFAULT '',
  source       TEXT NOT NULL DEFAULT '',
  plan         TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'ok',
  detail       TEXT NOT NULL DEFAULT '',
  windows_json TEXT NOT NULL DEFAULT '[]',
  metrics_json TEXT NOT NULL DEFAULT '{}',
  updated_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_paths (
  device     TEXT NOT NULL,
  path       TEXT NOT NULL,
  repo       TEXT NOT NULL DEFAULT '',
  source     TEXT NOT NULL DEFAULT '',
  use_count  INTEGER NOT NULL DEFAULT 1,
  first_seen TEXT NOT NULL,
  last_seen  TEXT NOT NULL,
  PRIMARY KEY (device, path)
);
CREATE INDEX IF NOT EXISTS idx_agent_paths_last_seen
  ON agent_paths(last_seen DESC);

CREATE TABLE IF NOT EXISTS agent_dispatch_state (
  scope       TEXT PRIMARY KEY,
  last_device TEXT NOT NULL DEFAULT '',
  updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS spawn_dedup (
  key                  TEXT PRIMARY KEY,
  kind                 TEXT NOT NULL,
  session_id           TEXT NOT NULL DEFAULT '',
  target_device        TEXT NOT NULL,
  harness              TEXT NOT NULL,
  backend              TEXT NOT NULL DEFAULT '',
  session_name         TEXT NOT NULL,
  repo_path            TEXT NOT NULL DEFAULT '',
  raw_id               TEXT NOT NULL DEFAULT '',
  allowed_devices_json TEXT NOT NULL DEFAULT '',
  created_at           TEXT NOT NULL,
  updated_at           TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_spawn_dedup_updated
  ON spawn_dedup(updated_at);

CREATE TABLE IF NOT EXISTS device_health (
  device      TEXT PRIMARY KEY,
  status      TEXT NOT NULL DEFAULT 'ok',
  issues_json TEXT NOT NULL DEFAULT '[]',
  checked_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS peer_inbox (
  seq            INTEGER PRIMARY KEY AUTOINCREMENT,
  id             TEXT NOT NULL UNIQUE,
  target_device  TEXT NOT NULL,
  target_session TEXT NOT NULL,
  from_session   TEXT NOT NULL DEFAULT '',
  kind           TEXT NOT NULL DEFAULT 'watch',
  title          TEXT NOT NULL DEFAULT '',
  body           TEXT NOT NULL,
  created_at     TEXT NOT NULL,
  acked_at       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_peer_inbox_unread
  ON peer_inbox(target_device, acked_at, seq);

CREATE TABLE IF NOT EXISTS rpc_idempotency (
  key            TEXT PRIMARY KEY,
  method         TEXT NOT NULL,
  target_session TEXT NOT NULL,
  response_json  TEXT NOT NULL,
  created_at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_rpc_idempotency_created
  ON rpc_idempotency(created_at);
`

const (
	// AssistantDevice is the virtual peer device name for the always-on lighthouse assistant.
	AssistantDevice = "assistant"
	// AssistantSessionPrefix is the virtual peer session_id prefix ("assistant:<channel>").
	AssistantSessionPrefix = "assistant:"

	maxEventsPerSession = 200
)

// ErrHubClosed is returned when operations are invoked on a closed Hub.
var ErrHubClosed error = &AgentError{Msg: "agents hub is closed", Status: 503}

// AgentError is a caller-level error carrying an HTTP status code.
type AgentError struct {
	Msg    string
	Status int
}

func (e *AgentError) Error() string { return e.Msg }

// HTTPStatus returns the HTTP status code associated with this error.
func (e *AgentError) HTTPStatus() int { return e.Status }

func newAgentErr(msg string, status int) *AgentError {
	if status == 0 {
		status = 400
	}
	return &AgentError{Msg: msg, Status: status}
}

// TailItem is a normalized transcript entry used by transcript slicing and node collectors.
type TailItem struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Session represents a serialized v2 Fleet agent session.
type Session struct {
	SessionID       string                `json:"session_id"`
	Device          string                `json:"device"`
	Harness         string                `json:"harness"`
	Backend         string                `json:"backend"`
	FullRawID       string                `json:"full_raw_id"`
	PID             *int                  `json:"pid,omitempty"`
	CWD             string                `json:"cwd"`
	Repo            string                `json:"repo"`
	Branch          string                `json:"branch"`
	State           string                `json:"state"`
	StopReason      string                `json:"stop_reason,omitempty"`
	CloseReason     string                `json:"close_reason,omitempty"`
	StateChangedAt  string                `json:"state_changed_at"`
	StateAgeSeconds int                   `json:"state_age_seconds"`
	WaitingSeconds  *int                  `json:"waiting_seconds,omitempty"`
	PendingAction   map[string]string     `json:"pending_action,omitempty"`
	Capabilities    EffectiveCapabilities `json:"effective_capabilities"`
	Live            bool                  `json:"live"`
	AgeSeconds      int                   `json:"age_seconds"`
	Title           string                `json:"title"`
	Name            string                `json:"name"`
	Summary         string                `json:"summary"`
	GitStatus       string                `json:"git_status,omitempty"`
	GitDiffStat     string                `json:"git_diff_stat,omitempty"`
	TranscriptPath  string                `json:"transcript_path,omitempty"`
	LiveProgress    *LiveProgress         `json:"live_progress,omitempty"`
	LastDigest      *TurnDigest           `json:"last_digest,omitempty"`
	TurnCount       int                   `json:"turn_count"`
	RemoteURL       string                `json:"remote_url,omitempty"`
	GitRemoteURL    string                `json:"git_remote_url,omitempty"`
	ExternalLinks   []events.EventLink    `json:"external_links,omitempty"`
	FallbackLinks   []FallbackLink        `json:"fallback_links,omitempty"`
	RexSession      string                `json:"rex_session,omitempty"`
	RexBlock        string                `json:"rex_block,omitempty"`
	StartedAt       string                `json:"started_at"`
	UpdatedAt       string                `json:"updated_at"`
}

// SessionDetail extends Session with its artifact manifest, shared notes, and recent filtered events.
type SessionDetail struct {
	Session
	Artifacts []ArtifactInfo `json:"artifacts"`
	Notes     []SessionNote  `json:"notes"`
	Events    []SessionEvent `json:"events"`
}

type subMap map[string]map[chan struct{}]struct{}

func (m subMap) subscribe(key string) chan struct{} {
	ch := make(chan struct{}, 1)
	set := m[key]
	if set == nil {
		set = map[chan struct{}]struct{}{}
		m[key] = set
	}
	set[ch] = struct{}{}
	return ch
}

func (m subMap) unsubscribe(key string, ch chan struct{}) {
	if set := m[key]; set != nil {
		delete(set, ch)
		if len(set) == 0 {
			delete(m, key)
		}
	}
}

func (m subMap) notify(key string) {
	for ch := range m[key] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Hub is the SQLite v3 session registry, filtered event store, durable peer_inbox, and ordered dispatcher.
type Hub struct {
	Path             string
	mu               sync.Mutex
	db               *sql.DB
	lastPrune        time.Time
	turnSubs         subMap
	watchSubs        map[*watchSubscriber]struct{}
	dispatchMu       sync.Mutex
	dispatchQueue    []dispatchItem
	onTransition     func(StateTransition)
	onProgress       func(Session)
	onWatchTriggered func(Watch, StateTransition)
	onUsage          func(*HarnessUsage, HarnessUsage)
	onHealth         func(*DeviceHealthReport, DeviceHealthReport)
	onlineDevicesFn  func() map[string]bool
	closed           bool
	doneCh           chan struct{}
}

// SetOnlineDevicesFn registers an optional callback returning currently connected node device names.
func (h *Hub) SetOnlineDevicesFn(fn func() map[string]bool) {
	h.mu.Lock()
	h.onlineDevicesFn = fn
	h.mu.Unlock()
}

func ensureTableColumn(db *sql.DB, tableName, colName, colDef string) error {
	rows, err := db.Query("PRAGMA table_info(" + tableName + ")")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dflt sql.NullString
		var pk int
		if sErr := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); sErr != nil {
			return sErr
		}
		if name == colName {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = db.Exec("ALTER TABLE " + tableName + " ADD COLUMN " + colName + " " + colDef)
	return err
}

// Open initializes or resets agents.db to the clean v2 schema.
func Open(path string) (*Hub, error) {
	db, err := registry.OpenSQLite(path, "", "", nil)
	if err != nil {
		return nil, err
	}
	var curVer int
	if err := db.QueryRow("PRAGMA user_version").Scan(&curVer); err != nil {
		_ = db.Close()
		return nil, err
	}
	if curVer < schemaVersionV2 {
		if _, err := db.Exec(dropLegacyTablesSQL); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(schemaV2); err != nil {
		_ = db.Close()
		return nil, err
	}
	for _, col := range []struct{ name, def string }{
		{"live_progress_json", "TEXT NOT NULL DEFAULT ''"},
		{"remote_url", "TEXT NOT NULL DEFAULT ''"},
		{"git_remote_url", "TEXT NOT NULL DEFAULT ''"},
		{"external_links_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"fallback_links_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"rex_session", "TEXT NOT NULL DEFAULT ''"},
		{"rex_block", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureTableColumn(db, "sessions", col.name, col.def); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if err := ensureTableColumn(db, "spawn_dedup", "allowed_devices_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := ensureTableColumn(db, "session_watches", "explicit_events", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		_ = db.Close()
		return nil, err
	}
	if curVer < schemaVersionV3 {
		if _, err := db.Exec("PRAGMA user_version = 3"); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	// Drop obsolete machine telemetry tables and reset offline nodes on startup.
	_, _ = db.Exec("DROP TABLE IF EXISTS machine_latest; DROP TABLE IF EXISTS machine_samples; UPDATE nodes SET online = 0")
	_ = os.Chmod(path, 0o600)
	return &Hub{
		Path:      path,
		db:        db,
		turnSubs:  subMap{},
		watchSubs: map[*watchSubscriber]struct{}{},
		doneCh:    make(chan struct{}),
	}, nil
}

// Close shuts down subscribers and closes agents.db.
func (h *Hub) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	close(h.doneCh)
	subs := make([]*watchSubscriber, 0, len(h.watchSubs))
	for s := range h.watchSubs {
		subs = append(subs, s)
	}
	var err error
	if h.db != nil {
		err = h.db.Close()
		h.db = nil
	}
	h.mu.Unlock()

	for _, s := range subs {
		s.close()
	}
	return err
}

func (h *Hub) checkOpenLocked() error {
	if h.closed || h.db == nil {
		return ErrHubClosed
	}
	return nil
}

func (h *Hub) pruneLocked(force bool) error {
	now := time.Now()
	if !force && !h.lastPrune.IsZero() && now.Sub(h.lastPrune) < 60*time.Second {
		return nil
	}
	h.lastPrune = now
	cutoff := now.UTC().Truncate(time.Second).Add(-time.Duration(paths.AgentRetentionSeconds) * time.Second).Format("2006-01-02T15:04:05+00:00")
	idempCutoff := now.UTC().Truncate(time.Second).Add(-24 * time.Hour).Format("2006-01-02T15:04:05+00:00")
	inboxCutoff := now.UTC().Truncate(time.Second).Add(-7 * 24 * time.Hour).Format("2006-01-02T15:04:05+00:00")
	tx, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []struct {
		sql string
		arg string
	}{
		{"DELETE FROM sessions WHERE updated_at < ?", cutoff},
		{"DELETE FROM session_events WHERE session_id NOT IN (SELECT session_id FROM sessions)", ""},
		{"DELETE FROM session_artifacts WHERE session_id NOT IN (SELECT session_id FROM sessions)", ""},
		{"DELETE FROM session_notes WHERE session_id NOT IN (SELECT session_id FROM sessions)", ""},
		{"DELETE FROM session_watches WHERE updated_at < ?", cutoff},
		{"DELETE FROM spawn_dedup WHERE updated_at < ?", cutoff},
		{"DELETE FROM peer_inbox WHERE created_at < ?", inboxCutoff},
		{"DELETE FROM rpc_idempotency WHERE created_at < ?", idempCutoff},
	} {
		var execErr error
		if stmt.arg != "" {
			_, execErr = tx.Exec(stmt.sql, stmt.arg)
		} else {
			_, execErr = tx.Exec(stmt.sql)
		}
		if execErr != nil {
			return execErr
		}
	}
	return tx.Commit()
}

// UpsertNode records a connected `fleet node` hello metadata snapshot.
func (h *Hub) UpsertNode(hello NodeHello, online bool) error {
	dev := strings.TrimSpace(hello.Device)
	if dev == "" {
		return newAgentErr("node device name is required", 400)
	}
	provs := hello.Providers
	if provs == nil {
		provs = []ProviderProfile{}
	}
	provJSON, err := json.Marshal(provs)
	if err != nil {
		return err
	}
	nowISO := registry.NowISO()
	onlineInt := 0
	if online {
		onlineInt = 1
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	_, err = h.db.Exec(
		`INSERT INTO nodes(device, version, commit_sha, online, workspace_dir, default_backend, providers_json, connected_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(device) DO UPDATE SET
		   version = excluded.version,
		   commit_sha = excluded.commit_sha,
		   online = excluded.online,
		   workspace_dir = CASE WHEN excluded.workspace_dir != '' THEN excluded.workspace_dir ELSE nodes.workspace_dir END,
		   default_backend = excluded.default_backend,
		   providers_json = excluded.providers_json,
		   connected_at = CASE WHEN excluded.online = 1 THEN excluded.connected_at ELSE nodes.connected_at END,
		   last_seen_at = excluded.last_seen_at`,
		dev, strings.TrimSpace(hello.Version), strings.TrimSpace(hello.Commit), onlineInt,
		strings.TrimSpace(hello.WorkspaceDir), strings.TrimSpace(hello.DefaultBackend),
		string(provJSON), nowISO, nowISO,
	)
	return err
}

// MarkNodeOffline marks device offline in the nodes table.
func (h *Hub) MarkNodeOffline(device string) error {
	dev := strings.TrimSpace(device)
	if dev == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	_, err := h.db.Exec("UPDATE nodes SET online = 0, last_seen_at = ? WHERE device = ?", registry.NowISO(), dev)
	return err
}

// ListNodes returns all known `fleet node` daemons with their live status, capabilities, and active session counts.
func (h *Hub) ListNodes(onlineOverride map[string]bool) ([]NodeInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	counts := map[string]int{}
	cRows, err := h.db.Query("SELECT device, COUNT(*) FROM sessions WHERE state != 'closed' GROUP BY device")
	if err == nil {
		defer func() { _ = cRows.Close() }()
		for cRows.Next() {
			var dev string
			var cnt int
			if cRows.Scan(&dev, &cnt) == nil {
				counts[dev] = cnt
			}
		}
		if err := cRows.Err(); err != nil {
			return nil, err
		}
	}

	healthByDev := map[string]DeviceHealthReport{}
	hRows, hErr := h.db.Query("SELECT device, status, issues_json, checked_at FROM device_health")
	if hErr == nil {
		defer func() { _ = hRows.Close() }()
		for hRows.Next() {
			if rep, sErr := scanDeviceHealthRow(hRows); sErr == nil {
				healthByDev[rep.Device] = rep
			}
		}
		if err := hRows.Err(); err != nil {
			return nil, err
		}
	}

	rows, err := h.db.Query(
		"SELECT device, version, commit_sha, online, workspace_dir, default_backend, providers_json, connected_at, last_seen_at " +
			"FROM nodes ORDER BY online DESC, device ASC",
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []NodeInfo{}
	for rows.Next() {
		var n NodeInfo
		var onlineInt int
		var provRaw string
		if err := rows.Scan(
			&n.Device, &n.Version, &n.Commit, &onlineInt, &n.WorkspaceDir,
			&n.DefaultBack, &provRaw, &n.ConnectedAt, &n.LastSeenAt,
		); err != nil {
			return nil, err
		}
		n.Online = onlineInt != 0
		if onlineOverride != nil {
			n.Online = onlineOverride[n.Device]
		}
		if json.Unmarshal([]byte(provRaw), &n.Providers) != nil || n.Providers == nil {
			n.Providers = []ProviderProfile{}
		}
		n.LiveSessions = counts[n.Device]
		if rep, ok := healthByDev[n.Device]; ok {
			n.HealthStatus = rep.Status
			n.HealthIssues = rep.Issues
			n.HealthCheckedAt = rep.CheckedAt
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// OnlineNodes returns the set of device names marked online in the nodes table.
func (h *Hub) OnlineNodes() (map[string]bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	rows, err := h.db.Query("SELECT device FROM nodes WHERE online = 1")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var dev string
		if err := rows.Scan(&dev); err != nil {
			return nil, err
		}
		out[dev] = true
	}
	return out, rows.Err()
}

// GetLastDevice returns the last dispatched device for a routing scope.
func (h *Hub) GetLastDevice(scope string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return "", err
	}
	var dev string
	err := h.db.QueryRow("SELECT last_device FROM agent_dispatch_state WHERE scope = ?", scope).Scan(&dev)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return dev, err
}

// SetLastDevice records the last dispatched device for a routing scope.
func (h *Hub) SetLastDevice(scope, device string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	_, err := h.db.Exec(
		`INSERT INTO agent_dispatch_state(scope, last_device, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(scope) DO UPDATE SET last_device = excluded.last_device, updated_at = excluded.updated_at`,
		scope, device, registry.NowISO(),
	)
	return err
}
