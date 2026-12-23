// Package memory implements lighthouse-hosted fluid agent memory: Mastra-style
// observational logs, Neptune-style typed graph nodes/edges, hybrid FTS5+vector
// search with 1-2 hop graph expansion, activation decay, and async reflection.
package memory

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	MaxBodyBytes             = 32 * 1024
	MaxSummaryRunes          = 240
	MaxContextBytes          = 3500
	MaxAssistantContextBytes = 6144
	MaxSyncBatch             = 50
	CurrentSchemaVersion     = "3"
)

var (
	// ValidKinds lists the supported v3 memory node categories.
	ValidKinds = []string{
		"preference",
		"constraint",
		"decision",
		"procedure",
		"project",
		"commitment",
		"person",
		"resource",
	}
	// ValidStatuses lists the lifecycle states of a memory node.
	ValidStatuses = []string{"active", "dormant", "archived", "superseded", "suppressed"}
	// ValidEdgeRels lists the supported directed graph edge relations.
	ValidEdgeRels = []string{
		"supersedes",
		"overrides",
		"derived_from",
		"requires",
		"supports",
		"contradicts",
		"references",
		"part_of",
	}
	// ValidObservationPriorities lists the priority levels for Mastra observations.
	ValidObservationPriorities = []string{"high", "med", "low"}

	slugPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)
	errStoreClosed = newMemoryErr("memory store closed", 503)
)

const memoryV3Schema = `
CREATE TABLE IF NOT EXISTS memory_nodes (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  scope            TEXT NOT NULL,
  key              TEXT NOT NULL,
  kind             TEXT NOT NULL DEFAULT 'project',
  status           TEXT NOT NULL DEFAULT 'active',
  summary          TEXT NOT NULL DEFAULT '',
  body             TEXT NOT NULL,
  content_hash     TEXT NOT NULL DEFAULT '',
  pinned           INTEGER NOT NULL DEFAULT 0,
  strength         REAL NOT NULL DEFAULT 1.0,
  stability_days   REAL NOT NULL DEFAULT 60.0,
  access_count     INTEGER NOT NULL DEFAULT 0,
  last_accessed_at TEXT NOT NULL,
  valid_until      TEXT NOT NULL DEFAULT '',
  source           TEXT NOT NULL DEFAULT 'fleet',
  device           TEXT NOT NULL DEFAULT '',
  harness          TEXT NOT NULL DEFAULT '',
  session_id       TEXT NOT NULL DEFAULT '',
  origin_path      TEXT NOT NULL DEFAULT '',
  revision         INTEGER NOT NULL DEFAULT 1,
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL,
  source_mtime     TEXT NOT NULL DEFAULT '',
  embedding        BLOB,
  embedding_model  TEXT NOT NULL DEFAULT '',
  UNIQUE(scope, key)
);
CREATE INDEX IF NOT EXISTS idx_memory_nodes_scope_status_pin
  ON memory_nodes(scope, status, pinned DESC, strength DESC, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_nodes_kind_status
  ON memory_nodes(kind, status);
CREATE INDEX IF NOT EXISTS idx_memory_nodes_origin_path
  ON memory_nodes(origin_path) WHERE origin_path != '';

CREATE VIRTUAL TABLE IF NOT EXISTS memory_nodes_fts USING fts5(
  scope,
  key,
  kind,
  summary,
  body,
  content='memory_nodes',
  content_rowid='id',
  tokenize='porter unicode61'
);

CREATE TRIGGER IF NOT EXISTS memory_nodes_ai AFTER INSERT ON memory_nodes BEGIN
  INSERT INTO memory_nodes_fts(rowid, scope, key, kind, summary, body)
  VALUES (new.id, new.scope, new.key, new.kind, new.summary, new.body);
END;

CREATE TRIGGER IF NOT EXISTS memory_nodes_ad AFTER DELETE ON memory_nodes BEGIN
  INSERT INTO memory_nodes_fts(memory_nodes_fts, rowid, scope, key, kind, summary, body)
  VALUES ('delete', old.id, old.scope, old.key, old.kind, old.summary, old.body);
END;

CREATE TRIGGER IF NOT EXISTS memory_nodes_au AFTER UPDATE ON memory_nodes BEGIN
  INSERT INTO memory_nodes_fts(memory_nodes_fts, rowid, scope, key, kind, summary, body)
  VALUES ('delete', old.id, old.scope, old.key, old.kind, old.summary, old.body);
  INSERT INTO memory_nodes_fts(rowid, scope, key, kind, summary, body)
  VALUES (new.id, new.scope, new.key, new.kind, new.summary, new.body);
END;

CREATE TABLE IF NOT EXISTS memory_edges (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  src_id     INTEGER NOT NULL REFERENCES memory_nodes(id) ON DELETE CASCADE,
  rel        TEXT NOT NULL,
  dst_id     INTEGER NOT NULL REFERENCES memory_nodes(id) ON DELETE CASCADE,
  weight     REAL NOT NULL DEFAULT 1.0,
  reason     TEXT NOT NULL DEFAULT '',
  source     TEXT NOT NULL DEFAULT 'fleet',
  session_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  UNIQUE(src_id, rel, dst_id)
);
CREATE INDEX IF NOT EXISTS idx_memory_edges_src ON memory_edges(src_id, rel);
CREATE INDEX IF NOT EXISTS idx_memory_edges_dst ON memory_edges(dst_id, rel);

CREATE TABLE IF NOT EXISTS observations (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  scope         TEXT NOT NULL,
  source_kind   TEXT NOT NULL,
  source_id     TEXT NOT NULL,
  priority      TEXT NOT NULL DEFAULT 'med',
  observed_at   TEXT NOT NULL,
  referenced_at TEXT NOT NULL DEFAULT '',
  body          TEXT NOT NULL,
  token_est     INTEGER NOT NULL DEFAULT 0,
  after_seq     INTEGER NOT NULL DEFAULT 0,
  through_seq   INTEGER NOT NULL DEFAULT 0,
  reflected_at  TEXT NOT NULL DEFAULT '',
  created_at    TEXT NOT NULL,
  UNIQUE(source_kind, source_id, after_seq, through_seq)
);
CREATE INDEX IF NOT EXISTS idx_observations_unreflected
  ON observations(scope, reflected_at, observed_at ASC);
CREATE INDEX IF NOT EXISTS idx_observations_source
  ON observations(source_kind, source_id, through_seq DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS observations_fts USING fts5(
  scope,
  body,
  content='observations',
  content_rowid='id',
  tokenize='porter unicode61'
);

CREATE TRIGGER IF NOT EXISTS observations_ai AFTER INSERT ON observations BEGIN
  INSERT INTO observations_fts(rowid, scope, body) VALUES (new.id, new.scope, new.body);
END;

CREATE TRIGGER IF NOT EXISTS observations_ad AFTER DELETE ON observations BEGIN
  INSERT INTO observations_fts(observations_fts, rowid, scope, body) VALUES ('delete', old.id, old.scope, old.body);
END;

CREATE TRIGGER IF NOT EXISTS observations_au AFTER UPDATE ON observations BEGIN
  INSERT INTO observations_fts(observations_fts, rowid, scope, body) VALUES ('delete', old.id, old.scope, old.body);
  INSERT INTO observations_fts(rowid, scope, body) VALUES (new.id, new.scope, new.body);
END;

CREATE TABLE IF NOT EXISTS memory_usage (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  memory_id  INTEGER NOT NULL REFERENCES memory_nodes(id) ON DELETE CASCADE,
  session_id TEXT NOT NULL DEFAULT '',
  topic_id   TEXT NOT NULL DEFAULT '',
  mode       TEXT NOT NULL,
  outcome    TEXT NOT NULL DEFAULT 'neutral',
  note       TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memory_usage_memory ON memory_usage(memory_id, created_at DESC);

CREATE TABLE IF NOT EXISTS memory_revisions (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  memory_id  INTEGER NOT NULL,
  scope      TEXT NOT NULL,
  key        TEXT NOT NULL,
  revision   INTEGER NOT NULL,
  kind       TEXT NOT NULL,
  status     TEXT NOT NULL,
  pinned     INTEGER NOT NULL DEFAULT 0,
  summary    TEXT NOT NULL,
  body       TEXT NOT NULL,
  source     TEXT NOT NULL,
  device     TEXT NOT NULL,
  harness    TEXT NOT NULL,
  session_id TEXT NOT NULL,
  reason     TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memory_revisions_lookup
  ON memory_revisions(scope, key, revision DESC);

CREATE TABLE IF NOT EXISTS memory_evidence (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  memory_id      INTEGER NOT NULL,
  revision       INTEGER NOT NULL,
  observation_id INTEGER NOT NULL DEFAULT 0,
  source_kind    TEXT NOT NULL,
  channel_id     TEXT NOT NULL DEFAULT '',
  topic_id       TEXT NOT NULL DEFAULT '',
  session_id     TEXT NOT NULL DEFAULT '',
  after_seq      INTEGER NOT NULL DEFAULT 0,
  through_seq    INTEGER NOT NULL DEFAULT 0,
  excerpt        TEXT NOT NULL DEFAULT '',
  excerpt_sha256 TEXT NOT NULL DEFAULT '',
  created_at     TEXT NOT NULL,
  UNIQUE(memory_id, revision, source_kind, topic_id, session_id, after_seq, through_seq)
);
CREATE INDEX IF NOT EXISTS idx_memory_evidence_memory
  ON memory_evidence(memory_id, revision DESC);
CREATE INDEX IF NOT EXISTS idx_memory_evidence_topic
  ON memory_evidence(topic_id, through_seq DESC);

CREATE TABLE IF NOT EXISTS memory_jobs (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  kind       TEXT NOT NULL,
  scope      TEXT NOT NULL DEFAULT '',
  target_id  TEXT NOT NULL DEFAULT '',
  status     TEXT NOT NULL DEFAULT 'pending',
  attempts   INTEGER NOT NULL DEFAULT 0,
  claim_gen  INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(kind, scope, target_id)
);
CREATE INDEX IF NOT EXISTS idx_memory_jobs_status ON memory_jobs(status, updated_at ASC);

CREATE TABLE IF NOT EXISTS memory_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
`

// MemoryError is a caller-level error carrying an HTTP status code.
type MemoryError struct {
	Msg    string
	Status int
}

func (e *MemoryError) Error() string { return e.Msg }

// HTTPStatus returns the HTTP status code associated with this error.
func (e *MemoryError) HTTPStatus() int { return e.Status }

func newMemoryErr(msg string, status int) *MemoryError {
	if status == 0 {
		status = 400
	}
	return &MemoryError{Msg: msg, Status: status}
}

// Item represents a stored memory graph node.
type Item struct {
	ID             int64   `json:"id"`
	Scope          string  `json:"scope"`
	Key            string  `json:"key"`
	Kind           string  `json:"kind"`
	Status         string  `json:"status"`
	Summary        string  `json:"summary"`
	Body           string  `json:"body"`
	ContentHash    string  `json:"content_hash"`
	Pinned         bool    `json:"pinned"`
	Strength       float64 `json:"strength"`
	StabilityDays  float64 `json:"stability_days"`
	Activation     float64 `json:"activation"`
	AccessCount    int     `json:"access_count"`
	LastAccessedAt string  `json:"last_accessed_at"`
	ValidUntil     string  `json:"valid_until,omitempty"`
	Source         string  `json:"source"`
	Device         string  `json:"device"`
	Harness        string  `json:"harness"`
	SessionID      string  `json:"session_id"`
	OriginPath     string  `json:"origin_path,omitempty"`
	Revision       int     `json:"revision"`
	EvidenceCount  int     `json:"evidence_count,omitempty"`
	EdgeCount      int     `json:"edge_count,omitempty"`
	CreatedAt      string  `json:"created_at"`
	UpdatedAt      string  `json:"updated_at"`
	SourceMtime    string  `json:"source_mtime,omitempty"`
	Score          float64 `json:"score,omitempty"`
	Hop            int     `json:"hop,omitempty"`
}

// Revision captures one immutable historical version of a memory node.
type Revision struct {
	ID        int64  `json:"id"`
	MemoryID  int64  `json:"memory_id"`
	Scope     string `json:"scope"`
	Key       string `json:"key"`
	Revision  int    `json:"revision"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	Pinned    bool   `json:"pinned"`
	Summary   string `json:"summary"`
	Body      string `json:"body"`
	Source    string `json:"source"`
	Device    string `json:"device"`
	Harness   string `json:"harness"`
	SessionID string `json:"session_id"`
	Reason    string `json:"reason"`
	CreatedAt string `json:"created_at"`
}

// Edge represents a typed directed relation between two memory nodes.
type Edge struct {
	ID        int64   `json:"id"`
	SrcID     int64   `json:"src_id"`
	Rel       string  `json:"rel"`
	DstID     int64   `json:"dst_id"`
	Weight    float64 `json:"weight"`
	Reason    string  `json:"reason,omitempty"`
	Source    string  `json:"source"`
	SessionID string  `json:"session_id,omitempty"`
	CreatedAt string  `json:"created_at"`
}

// EdgeView pairs an edge with both endpoint summaries for inspection and UI navigation.
type EdgeView struct {
	Edge
	Direction       string `json:"direction,omitempty"` // out | in
	SrcScope        string `json:"src_scope"`
	SrcKey          string `json:"src_key"`
	SrcKind         string `json:"src_kind"`
	SrcSummary      string `json:"src_summary"`
	SrcOriginPath   string `json:"src_origin_path,omitempty"`
	DstScope        string `json:"dst_scope"`
	DstKey          string `json:"dst_key"`
	DstKind         string `json:"dst_kind"`
	DstSummary      string `json:"dst_summary"`
	DstOriginPath   string `json:"dst_origin_path,omitempty"`
	NeighborScope   string `json:"neighbor_scope,omitempty"`
	NeighborKey     string `json:"neighbor_key,omitempty"`
	NeighborKind    string `json:"neighbor_kind,omitempty"`
	NeighborSummary string `json:"neighbor_summary,omitempty"`
	NeighborOrigin  string `json:"neighbor_origin_path,omitempty"`
}

// EdgeInput specifies a typed link to attach from an upserted node to another node.
type EdgeInput struct {
	Rel         string  `json:"rel"`
	TargetScope string  `json:"target_scope,omitempty"`
	TargetKey   string  `json:"target_key"`
	Weight      float64 `json:"weight,omitempty"`
	Reason      string  `json:"reason,omitempty"`
}

// ItemDetail pairs a memory node with its graph edges, evidence, usage receipts, and optional history.
type ItemDetail struct {
	Item        Item          `json:"memory"`
	Edges       []EdgeView    `json:"edges,omitempty"`
	Evidence    []Evidence    `json:"evidence,omitempty"`
	RecentUsage []UsageRecord `json:"recent_usage,omitempty"`
	History     []Revision    `json:"history,omitempty"`
}

// UpsertParams holds fields for creating or updating a memory node (fluid, zero approval).
type UpsertParams struct {
	Scope            string      `json:"scope"`
	Key              string      `json:"key"`
	Kind             string      `json:"kind"`
	Status           string      `json:"status,omitempty"`
	Summary          string      `json:"summary"`
	Body             string      `json:"body"`
	Pinned           *bool       `json:"pinned,omitempty"`
	ValidUntil       string      `json:"valid_until,omitempty"`
	Source           string      `json:"source,omitempty"`
	Device           string      `json:"device,omitempty"`
	Harness          string      `json:"harness,omitempty"`
	SessionID        string      `json:"session_id,omitempty"`
	OriginPath       string      `json:"origin_path,omitempty"`
	SourceMtime      string      `json:"source_mtime,omitempty"`
	Reason           string      `json:"reason,omitempty"`
	Links            []EdgeInput `json:"links,omitempty"`
	ExpectedRevision *int        `json:"expected_revision,omitempty"`
}

// UpsertResult reports the stored memory node and action taken.
type UpsertResult struct {
	Item   Item   `json:"memory"`
	Action string `json:"action"` // created, updated, unchanged, stale
}

// SyncBatchResult summarizes a batch harvest/sync upload.
type SyncBatchResult struct {
	Created   int `json:"created"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Stale     int `json:"stale"`
}

// SearchFilter filters List and Search queries.
type SearchFilter struct {
	Query             string
	Scope             string
	Scopes            []string
	Kind              string
	Status            string
	PinnedOnly        bool
	IncludeDormant    bool
	IncludeArchived   bool
	IncludeSuppressed bool
	IncludeGraphHops  bool
	MaxHops           int
	Limit             int
}

// ContextResult contains rendered prompt prefix memory and counts.
type ContextResult struct {
	Scopes           []string `json:"scopes"`
	PinnedCount      int      `json:"pinned_count"`
	ActiveCount      int      `json:"active_count"`
	ObservationCount int      `json:"observation_count"`
	TotalCount       int      `json:"total_count"`
	Rendered         string   `json:"rendered"`
	ReadDisabled     bool     `json:"read_disabled,omitempty"`
}

// Stats summarizes v3 memory node counts, graph edges, observations, contradictions, and jobs.
type Stats struct {
	Active                  int      `json:"active"`
	Dormant                 int      `json:"dormant"`
	Archived                int      `json:"archived"`
	Superseded              int      `json:"superseded"`
	Suppressed              int      `json:"suppressed"`
	PinnedCount             int      `json:"pinned_count"`
	EdgeCount               int      `json:"edge_count"`
	ObservationCount        int      `json:"observation_count"`
	UnreflectedObservations int      `json:"unreflected_observations"`
	UnreflectedTokens       int      `json:"unreflected_tokens"`
	ContradictionCount      int      `json:"contradiction_count"`
	TotalRevisions          int      `json:"total_revisions"`
	EvidenceCount           int      `json:"evidence_count"`
	PendingJobs             int      `json:"pending_jobs"`
	FailedJobs              int      `json:"failed_jobs"`
	Enabled                 bool     `json:"enabled"`
	AgentReadEnabled        bool     `json:"agent_read_enabled"`
	Scopes                  []string `json:"scopes"`
}

// Store wraps access to memory.db.
type Store struct {
	Path          string
	mu            sync.Mutex
	db            *sql.DB
	embedMu       sync.RWMutex
	queryEmbedder func(string) ([]float32, string, error)
	vecCacheModel string
	vecCache      map[int64][]float32
	vecCacheValid bool
	nowFn         func() time.Time
}

func (s *Store) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// SetQueryEmbedder registers an optional query embedding callback for hybrid semantic search.
func (s *Store) SetQueryEmbedder(fn func(string) ([]float32, string, error)) {
	s.embedMu.Lock()
	s.queryEmbedder = fn
	s.embedMu.Unlock()
}

func (s *Store) getQueryEmbedder() func(string) ([]float32, string, error) {
	s.embedMu.RLock()
	fn := s.queryEmbedder
	s.embedMu.RUnlock()
	return fn
}

func (s *Store) invalidateVectorCache() {
	s.embedMu.Lock()
	s.vecCacheValid = false
	s.vecCache = nil
	s.vecCacheModel = ""
	s.embedMu.Unlock()
}

// Open opens or initializes memory.db at path and runs the idempotent v3 cutover if needed.
func Open(path string) (*Store, error) {
	db, err := registry.OpenSQLite(path, memoryV3Schema, "", nil)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := migrateMemoryV3(db, path); err != nil {
		_ = db.Close()
		return nil, err
	}
	_, _ = db.Exec("DROP TABLE IF EXISTS memory_inference_calls")
	_, _ = db.Exec("UPDATE memory_jobs SET status = 'pending', claim_gen = claim_gen + 1 WHERE status = 'running'")
	return &Store{Path: path, db: db}, nil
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
		return nil, errStoreClosed
	}
	return s.db, nil
}

// TruncateRunes truncates s to at most maxRunes runes, appending an ellipsis when truncated.
func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return "…"
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes-1 {
			break
		}
		b.WriteRune(r)
		count++
	}
	b.WriteRune('…')
	return b.String()
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := s[:maxBytes]
	for len(cut) > 0 {
		r, size := utf8.DecodeLastRuneInString(cut)
		if r != utf8.RuneError || size > 1 {
			break
		}
		cut = cut[:len(cut)-1]
	}
	return cut
}

// NormalizeSlug normalizes an arbitrary string into a slug safe for scopes and keys.
func NormalizeSlug(raw string, maxLen int) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_':
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '.' || r == '/' || unicode.IsSpace(r):
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-_")
	if maxLen > 0 && len(out) > maxLen {
		out = strings.TrimRight(out[:maxLen], "-_")
	}
	return out
}

// NormalizeScope validates and canonicalizes global, assistant, repo:<slug>, device:<slug>, channel:<slug>, project:<slug>, or wiki:<slug>.
func NormalizeScope(scope string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(scope))
	if s == "" {
		return "", newMemoryErr("scope is required", 400)
	}
	if s == "global" || s == "assistant" {
		return s, nil
	}
	for _, prefix := range []string{"repo:", "device:", "channel:", "project:", "wiki:"} {
		if after, ok := strings.CutPrefix(s, prefix); ok {
			slug := strings.TrimSpace(after)
			if !slugPattern.MatchString(slug) {
				return "", newMemoryErr(fmt.Sprintf("invalid %s scope slug %q", strings.TrimSuffix(prefix, ":"), slug), 400)
			}
			return prefix + slug, nil
		}
	}
	return "", newMemoryErr("scope must be global, assistant, repo:<name>, device:<name>, channel:<name>, project:<name>, or wiki:<name>", 400)
}

// NormalizeKey converts key into a normalized slug up to 80 chars.
func NormalizeKey(key string) (string, error) {
	norm := NormalizeSlug(key, 80)
	if norm == "" {
		return "", newMemoryErr("key is required", 400)
	}
	return norm, nil
}

// NormalizeKind validates and normalizes a v3 memory kind (mapping legacy v2 aliases cleanly).
func NormalizeKind(kind string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	switch k {
	case "", "reference":
		return "project", nil
	case "user":
		return "preference", nil
	case "feedback":
		return "constraint", nil
	}
	if !slices.Contains(ValidKinds, k) {
		return "", newMemoryErr("kind must be one of "+strings.Join(ValidKinds, ", "), 400)
	}
	return k, nil
}

// NormalizeStatus validates a memory status string.
func NormalizeStatus(status string) (string, error) {
	st := strings.ToLower(strings.TrimSpace(status))
	if st == "" {
		return "active", nil
	}
	if !slices.Contains(ValidStatuses, st) {
		return "", newMemoryErr("status must be one of "+strings.Join(ValidStatuses, ", "), 400)
	}
	return st, nil
}

// NormalizeEdgeRel validates a directed edge relation name.
func NormalizeEdgeRel(rel string) (string, error) {
	r := strings.ToLower(strings.TrimSpace(rel))
	if !slices.Contains(ValidEdgeRels, r) {
		return "", newMemoryErr("edge rel must be one of "+strings.Join(ValidEdgeRels, ", "), 400)
	}
	return r, nil
}

// NormalizeObservationPriority validates an observation priority.
func NormalizeObservationPriority(priority string) string {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "high", "red":
		return "high"
	case "low", "green":
		return "low"
	default:
		return "med"
	}
}

// ContentHash returns a stable SHA-256 hex digest of summary and body.
func ContentHash(summary, body string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(summary) + "\n" + strings.TrimSpace(body)))
	return hex.EncodeToString(h[:])
}

// DeriveSummary produces a concise single-line summary from explicit summary or body text.
func DeriveSummary(summary, body string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(summary)), " ")
	if s != "" {
		return TruncateRunes(s, MaxSummaryRunes)
	}
	for ln := range strings.SplitSeq(body, "\n") {
		t := strings.TrimSpace(ln)
		t = strings.TrimLeft(t, "#-*•> ")
		t = strings.TrimSpace(t)
		if t != "" {
			return TruncateRunes(strings.Join(strings.Fields(t), " "), MaxSummaryRunes)
		}
	}
	return ""
}

func (s *Store) listScopesLocked(db *sql.DB) ([]string, error) {
	rows, err := db.Query(
		`SELECT scope FROM (
		   SELECT DISTINCT scope FROM memory_nodes
		   UNION
		   SELECT DISTINCT scope FROM observations
		 )
		 ORDER BY CASE WHEN scope = 'global' THEN 0 WHEN scope = 'assistant' THEN 1 ELSE 2 END, scope ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	scopes := []string{}
	for rows.Next() {
		var sc string
		if err := rows.Scan(&sc); err != nil {
			return nil, err
		}
		scopes = append(scopes, sc)
	}
	return scopes, rows.Err()
}

// ListScopes returns all distinct memory and observation scopes with global first.
func (s *Store) ListScopes() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return nil, err
	}
	return s.listScopesLocked(db)
}

// Stats returns aggregate counts across memory_nodes, memory_edges, observations, and jobs.
func (s *Store) Stats() (Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.dbLocked()
	if err != nil {
		return Stats{}, err
	}

	var st Stats
	if err := db.QueryRow(`
		SELECT
			COALESCE(SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'dormant' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'archived' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'superseded' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'suppressed' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN pinned != 0 AND status IN ('active', 'dormant') THEN 1 ELSE 0 END), 0)
		FROM memory_nodes`,
	).Scan(&st.Active, &st.Dormant, &st.Archived, &st.Superseded, &st.Suppressed, &st.PinnedCount); err != nil {
		return Stats{}, err
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM memory_edges`).Scan(&st.EdgeCount); err != nil {
		return Stats{}, err
	}
	if err := db.QueryRow(`
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN reflected_at = '' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN reflected_at = '' THEN token_est ELSE 0 END), 0)
		FROM observations`,
	).Scan(&st.ObservationCount, &st.UnreflectedObservations, &st.UnreflectedTokens); err != nil {
		return Stats{}, err
	}
	if err := db.QueryRow(`
		SELECT COUNT(*) FROM memory_edges e
		JOIN memory_nodes d ON d.id = e.dst_id
		JOIN memory_nodes s ON s.id = e.src_id
		WHERE e.rel = 'contradicts'
		  AND d.pinned != 0
		  AND d.status IN ('active', 'dormant')
		  AND s.status IN ('active', 'dormant')`,
	).Scan(&st.ContradictionCount); err != nil {
		return Stats{}, err
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM memory_revisions").Scan(&st.TotalRevisions); err != nil {
		return Stats{}, err
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM memory_evidence").Scan(&st.EvidenceCount); err != nil {
		return Stats{}, err
	}
	if err := db.QueryRow(`
		SELECT
			COALESCE(SUM(CASE WHEN status IN ('pending', 'running') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0)
		FROM memory_jobs`,
	).Scan(&st.PendingJobs, &st.FailedJobs); err != nil {
		return Stats{}, err
	}
	pol := getPolicyLocked(db)
	st.Enabled = pol.Enabled
	st.AgentReadEnabled = pol.AgentReadEnabled
	scopes, err := s.listScopesLocked(db)
	if err != nil {
		return Stats{}, err
	}
	st.Scopes = scopes
	return st, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func isErrNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
