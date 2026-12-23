package toolplane

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // Register pure-Go SQLite driver for toolplane.db.
)

// Store persists Tool Plane packs, versions, providers, accounts, Cedar policies, grants, approvals, and audit logs.
type Store struct {
	mu   sync.Mutex
	db   *sql.DB
	path string
}

// OpenStore opens (and migrates) toolplane.db at path.
func OpenStore(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: dbPath}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func nowISO() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func (s *Store) migrate() error {
	if _, err := s.db.Exec(toolPlaneSchemaPart1); err != nil {
		return err
	}
	_, err := s.db.Exec(toolPlaneSchemaPart2)
	return err
}

const toolPlaneSchemaPart1 = `
CREATE TABLE IF NOT EXISTS tool_packs (
	slug TEXT PRIMARY KEY,
	runtime TEXT NOT NULL,
	plugin_name TEXT NOT NULL DEFAULT '',
	active_version TEXT NOT NULL DEFAULT '',
	sha256 TEXT NOT NULL DEFAULT '',
	trust_status TEXT NOT NULL DEFAULT 'trusted',
	enabled INTEGER NOT NULL DEFAULT 1,
	manifest_json TEXT NOT NULL DEFAULT '{}',
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tool_pack_versions (
	pack_slug TEXT NOT NULL,
	version TEXT NOT NULL,
	sha256 TEXT NOT NULL,
	manifest_raw TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (pack_slug, version)
);
CREATE TABLE IF NOT EXISTS tool_providers (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	auth_method TEXT NOT NULL,
	allowed_hosts_json TEXT NOT NULL DEFAULT '[]',
	placement TEXT NOT NULL DEFAULT 'bearer',
	health_url TEXT NOT NULL DEFAULT '',
	oauth_auth_url TEXT NOT NULL DEFAULT '',
	oauth_token_url TEXT NOT NULL DEFAULT '',
	oauth_scopes_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tool_accounts (
	id TEXT PRIMARY KEY,
	provider_id TEXT NOT NULL,
	label TEXT NOT NULL,
	op_ref TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'unverified',
	last_error TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tool_oauth_tokens (
	account_id TEXT PRIMARY KEY,
	access_token TEXT NOT NULL,
	refresh_token TEXT NOT NULL DEFAULT '',
	token_type TEXT NOT NULL DEFAULT 'Bearer',
	expires_at TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tool_policies (
	id TEXT PRIMARY KEY,
	description TEXT NOT NULL DEFAULT '',
	cedar TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'admin',
	enabled INTEGER NOT NULL DEFAULT 1,
	created_by TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tool_grants (
	id TEXT PRIMARY KEY,
	description TEXT NOT NULL DEFAULT '',
	spec_json TEXT NOT NULL,
	revoked INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
`

const toolPlaneSchemaPart2 = `
CREATE TABLE IF NOT EXISTS tool_approvals (
	id TEXT PRIMARY KEY,
	principal_kind TEXT NOT NULL,
	principal_id TEXT NOT NULL,
	device TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	channel_id TEXT NOT NULL DEFAULT '',
	topic_id TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	tool_id TEXT NOT NULL,
	pack TEXT NOT NULL DEFAULT '',
	args_json TEXT NOT NULL DEFAULT '{}',
	summary TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	matched_rules_json TEXT NOT NULL DEFAULT '[]',
	jev_label TEXT NOT NULL DEFAULT '',
	jev_prob REAL NOT NULL DEFAULT 0,
	web_only INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending',
	decision_note TEXT NOT NULL DEFAULT '',
	decided_by TEXT NOT NULL DEFAULT '',
	grant_scope TEXT NOT NULL DEFAULT '',
	result_json TEXT NOT NULL DEFAULT '',
	approval_url TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL,
	decided_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS tool_audit_log (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	principal_kind TEXT NOT NULL,
	principal_id TEXT NOT NULL,
	device TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	grant_id TEXT NOT NULL DEFAULT '',
	tool_id TEXT NOT NULL,
	pack TEXT NOT NULL DEFAULT '',
	decision TEXT NOT NULL,
	jev_label TEXT NOT NULL DEFAULT '',
	jev_prob REAL NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tool_jev_calibration (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	approval_id TEXT NOT NULL,
	tool_id TEXT NOT NULL,
	jev_label TEXT NOT NULL,
	jev_prob REAL NOT NULL,
	human_decision TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tool_config (
	key TEXT PRIMARY KEY,
	value_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tool_approvals_status ON tool_approvals(status, created_at);
CREATE INDEX IF NOT EXISTS idx_tool_audit_created ON tool_audit_log(created_at DESC);
`

// SavePackRecord upserts persisted pack metadata.
func (s *Store) SavePackRecord(p Pack) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, _ := json.Marshal(p)
	en := 0
	if p.Enabled {
		en = 1
	}
	_, err := s.db.Exec(`INSERT INTO tool_packs(slug, runtime, plugin_name, active_version, sha256, trust_status, enabled, manifest_json, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(slug) DO UPDATE SET runtime=excluded.runtime, plugin_name=excluded.plugin_name, active_version=excluded.active_version,
sha256=excluded.sha256, trust_status=excluded.trust_status, enabled=excluded.enabled, manifest_json=excluded.manifest_json, updated_at=excluded.updated_at`,
		p.Slug, string(p.Runtime), p.PluginName, p.ActiveVersion, p.SHA256, p.TrustStatus, en, string(raw), nowISO())
	return err
}

// ListPackRecords loads all persisted pack records.
func (s *Store) ListPackRecords() ([]Pack, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT manifest_json, enabled, active_version, sha256, trust_status, updated_at FROM tool_packs ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Pack
	for rows.Next() {
		var raw, activeVer, sha, trust, updated string
		var en int
		if err := rows.Scan(&raw, &en, &activeVer, &sha, &trust, &updated); err != nil {
			return nil, err
		}
		var p Pack
		_ = json.Unmarshal([]byte(raw), &p)
		p.Enabled = en != 0
		p.ActiveVersion = activeVer
		p.SHA256 = sha
		p.TrustStatus = trust
		p.UpdatedAt = updated
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePackRecord removes a pack record and its versions.
func (s *Store) DeletePackRecord(slug string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(`DELETE FROM tool_pack_versions WHERE pack_slug=?`, slug)
	_, err := s.db.Exec(`DELETE FROM tool_packs WHERE slug=?`, slug)
	return err
}

// RecordPackVersion stores an immutable bundle version snapshot.
func (s *Store) RecordPackVersion(v PackVersion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT OR REPLACE INTO tool_pack_versions(pack_slug, version, sha256, manifest_raw, created_at) VALUES(?,?,?,?,?)`,
		v.PackSlug, v.Version, v.SHA256, v.ManifestRaw, nowISO())
	return err
}

// ListPackVersions returns retained versions for a pack newest first.
func (s *Store) ListPackVersions(slug string) ([]PackVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT pack_slug, version, sha256, manifest_raw, created_at FROM tool_pack_versions WHERE pack_slug=? ORDER BY created_at DESC`, slug)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PackVersion
	for rows.Next() {
		var v PackVersion
		if err := rows.Scan(&v.PackSlug, &v.Version, &v.SHA256, &v.ManifestRaw, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// UpsertPolicy inserts or updates a named Cedar policy rule.
func (s *Store) UpsertPolicy(r PolicyRule) (PolicyRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.UpdatedAt = nowISO()
	en := 0
	if r.Enabled {
		en = 1
	}
	_, err := s.db.Exec(`INSERT INTO tool_policies(id, description, cedar, source, enabled, created_by, updated_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET description=excluded.description, cedar=excluded.cedar, source=excluded.source,
enabled=excluded.enabled, created_by=excluded.created_by, updated_at=excluded.updated_at`,
		r.ID, r.Description, r.Cedar, r.Source, en, r.CreatedBy, r.UpdatedAt)
	return r, err
}

// ListPolicies returns all stored Cedar policy rules.
func (s *Store) ListPolicies() ([]PolicyRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id, description, cedar, source, enabled, created_by, updated_at FROM tool_policies ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PolicyRule
	for rows.Next() {
		var r PolicyRule
		var en int
		if err := rows.Scan(&r.ID, &r.Description, &r.Cedar, &r.Source, &en, &r.CreatedBy, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Enabled = en != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeletePolicy deletes a stored Cedar policy rule by ID.
func (s *Store) DeletePolicy(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM tool_policies WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(404, "not_found", fmt.Sprintf("policy %q not found", id))
	}
	return nil
}

// UpsertGrant saves a named Session Grant.
func (s *Store) UpsertGrant(g SessionGrant) (SessionGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := nowISO()
	if g.CreatedAt == "" {
		g.CreatedAt = now
	}
	g.UpdatedAt = now
	raw, _ := json.Marshal(g)
	rev := 0
	if g.Revoked {
		rev = 1
	}
	_, err := s.db.Exec(`INSERT INTO tool_grants(id, description, spec_json, revoked, created_at, updated_at)
VALUES(?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET description=excluded.description, spec_json=excluded.spec_json, revoked=excluded.revoked, updated_at=excluded.updated_at`,
		g.ID, g.Description, string(raw), rev, g.CreatedAt, g.UpdatedAt)
	return g, err
}

// GetGrant fetches one named Session Grant.
func (s *Store) GetGrant(id string) (SessionGrant, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var raw string
	var rev int
	err := s.db.QueryRow(`SELECT spec_json, revoked FROM tool_grants WHERE id=?`, id).Scan(&raw, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionGrant{}, false, nil
	}
	if err != nil {
		return SessionGrant{}, false, err
	}
	var g SessionGrant
	_ = json.Unmarshal([]byte(raw), &g)
	g.Revoked = rev != 0
	return g, true, nil
}

// ListGrants returns all named Session Grants.
func (s *Store) ListGrants() ([]SessionGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT spec_json, revoked FROM tool_grants ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SessionGrant
	for rows.Next() {
		var raw string
		var rev int
		if err := rows.Scan(&raw, &rev); err != nil {
			return nil, err
		}
		var g SessionGrant
		_ = json.Unmarshal([]byte(raw), &g)
		g.Revoked = rev != 0
		out = append(out, g)
	}
	return out, rows.Err()
}

// DeleteGrant removes a named Session Grant.
func (s *Store) DeleteGrant(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM tool_grants WHERE id=?`, id)
	return err
}

// SaveJevConfig persists Jev risk guard configuration.
func (s *Store) SaveJevConfig(cfg JevConfig) error {
	return s.setConfig("jev", cfg)
}

// LoadJevConfig loads Jev risk guard configuration or returns defaults.
func (s *Store) LoadJevConfig() JevConfig {
	var cfg JevConfig
	if s.getConfig("jev", &cfg) {
		if cfg.Model == "" {
			cfg.Model = DefaultJevConfig().Model
		}
		if cfg.TimeoutMs <= 0 {
			cfg.TimeoutMs = 1500
		}
		return cfg
	}
	return DefaultJevConfig()
}

func (s *Store) setConfig(key string, val any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, _ := json.Marshal(val)
	_, err := s.db.Exec(`INSERT INTO tool_config(key, value_json, updated_at) VALUES(?,?,?)
ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at`,
		key, string(raw), nowISO())
	return err
}

func (s *Store) getConfig(key string, dst any) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var raw string
	if err := s.db.QueryRow(`SELECT value_json FROM tool_config WHERE key=?`, key).Scan(&raw); err != nil {
		return false
	}
	return json.Unmarshal([]byte(raw), dst) == nil
}

// RecordAudit appends an entry to tool_audit_log.
func (s *Store) RecordAudit(e AuditEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO tool_audit_log(principal_kind, principal_id, device, session_id, grant_id, tool_id, pack, decision, jev_label, jev_prob, duration_ms, error, created_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		string(e.PrincipalKind), e.PrincipalID, e.Device, e.SessionID, e.Grant, e.ToolID, e.Pack, string(e.Decision), e.JevLabel, e.JevProb, e.DurationMs, e.Error, nowISO())
	return err
}

// ListAudit returns the most recent audit entries.
func (s *Store) ListAudit(limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id, principal_kind, principal_id, device, session_id, grant_id, tool_id, pack, decision, jev_label, jev_prob, duration_ms, error, created_at FROM tool_audit_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var pk, dec string
		if err := rows.Scan(&e.ID, &pk, &e.PrincipalID, &e.Device, &e.SessionID, &e.Grant, &e.ToolID, &e.Pack, &dec, &e.JevLabel, &e.JevProb, &e.DurationMs, &e.Error, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.PrincipalKind = PrincipalKind(pk)
		e.Decision = DecisionKind(dec)
		out = append(out, e)
	}
	return out, rows.Err()
}

// RecordJevCalibration logs a Jev prediction alongside its human approval decision.
func (s *Store) RecordJevCalibration(approvalID, toolID, label string, prob float64, decision string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO tool_jev_calibration(approval_id, tool_id, jev_label, jev_prob, human_decision, created_at) VALUES(?,?,?,?,?,?)`,
		approvalID, toolID, label, prob, decision, nowISO())
	return err
}
