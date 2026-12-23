// Package registry manages the lighthouse SQLite device and settings database (fleet.db).
package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver

	"github.com/bdatdo0601/fleet/internal/paths"
)

const schema = `
CREATE TABLE IF NOT EXISTS settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS devices (
  name           TEXT PRIMARY KEY,
  ip             TEXT NOT NULL UNIQUE,
  kind           TEXT NOT NULL CHECK (kind IN ('lighthouse', 'mac', 'mobile')),
  grp            TEXT NOT NULL,
  pubkey         TEXT NOT NULL,
  cert           TEXT NOT NULL,
  fingerprint    TEXT NOT NULL,
  not_after      TEXT NOT NULL,
  created_at     TEXT NOT NULL,
  revoked_at     TEXT,
  last_seen      TEXT,
  client_version TEXT,
  nebula_version TEXT,
  profile        TEXT NOT NULL DEFAULT 'personal',
  tags_json      TEXT NOT NULL DEFAULT '[]'
);
-- Every certificate ever replaced or revoked. Rendered into pki.blocklist everywhere.
CREATE TABLE IF NOT EXISTS revoked_certs (
  fingerprint TEXT PRIMARY KEY,
  name        TEXT NOT NULL,
  revoked_at  TEXT NOT NULL,
  reason      TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS rex_leases (
  id               TEXT PRIMARY KEY,
  service          TEXT NOT NULL DEFAULT 'rex',
  caller_device    TEXT NOT NULL,
  caller_ip        TEXT NOT NULL,
  caller_sub       TEXT NOT NULL,
  target_device    TEXT NOT NULL,
  auth_mode        TEXT NOT NULL,
  token_hash       TEXT NOT NULL DEFAULT '',
  trust_score      INTEGER NOT NULL,
  trust_tier       TEXT NOT NULL,
  trust_factors    TEXT NOT NULL DEFAULT '[]',
  created_at       TEXT NOT NULL,
  expires_at       TEXT NOT NULL,
  idle_timeout_sec INTEGER NOT NULL,
  last_activity_at TEXT NOT NULL,
  revoked_at       TEXT,
  revoked_reason   TEXT
);
`

// NowISO returns the current UTC timestamp formatted identically to Python's datetime.isoformat()
// with +00:00 suffix so lexicographic SQLite comparisons remain consistent across runtimes.
func NowISO() string {
	return time.Now().UTC().Truncate(time.Second).Format("2006-01-02T15:04:05+00:00")
}

// Device represents a registered mesh node in fleet.db.
type Device struct {
	Name          string
	IP            string
	Kind          string
	Grp           string
	Profile       string
	Tags          []string
	Pubkey        string
	Cert          string
	Fingerprint   string
	NotAfter      string
	CreatedAt     string
	RevokedAt     *string
	LastSeen      *string
	ClientVersion *string
	NebulaVersion *string
}

// Active reports whether the device has not been revoked.
func (d *Device) Active() bool {
	return d != nil && d.RevokedAt == nil
}

// AddParams holds parameters for inserting a new device.
type AddParams struct {
	Name        string
	IP          string
	Kind        string
	Grp         string
	Profile     string
	Tags        []string
	Pubkey      string
	Cert        string
	Fingerprint string
	NotAfter    string
}

// ReplaceCertParams holds parameters for replacing a device's certificate.
type ReplaceCertParams struct {
	Name        string
	Grp         string
	Pubkey      string
	Cert        string
	Fingerprint string
	NotAfter    string
	Reason      string
}

// Registry wraps access to fleet.db.
type Registry struct {
	Path string
	mu   sync.Mutex
	db   *sql.DB
}

// ColumnMigration describes an additive column to ensure on an existing table.
type ColumnMigration struct {
	Col string
	Def string
}

var forceWALInTests atomic.Bool

func sqliteDSN(path string) (string, error) {
	pragmas := url.Values{}
	if testing.Testing() && !forceWALInTests.Load() && path != ":memory:" {
		pragmas.Add("_pragma", "journal_mode(MEMORY)")
		pragmas.Add("_pragma", "synchronous(OFF)")
		pragmas.Add("_pragma", "temp_store(MEMORY)")
	} else {
		pragmas.Add("_pragma", "journal_mode(WAL)")
	}
	pragmas.Add("_pragma", "busy_timeout(5000)")
	pragmas.Add("_pragma", "foreign_keys(ON)")
	q := pragmas.Encode()

	if path == ":memory:" {
		return ":memory:?" + q, nil
	}
	if strings.HasPrefix(path, "file:") {
		u, err := url.Parse(path)
		if err != nil {
			return "", err
		}
		if u.RawQuery == "" {
			u.RawQuery = q
		} else {
			u.RawQuery += "&" + q
		}
		return u.String(), nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	u := &url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(abs),
		RawQuery: q,
	}
	return u.String(), nil
}

// OpenSQLite opens a single-connection WAL SQLite database, initializes schema, and applies additive migrations.
func OpenSQLite(path, dbSchema, table string, migrations []ColumnMigration) (*sql.DB, error) {
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}
	dsn, err := sqliteDSN(path)
	if err != nil {
		return nil, fmt.Errorf("sqlite dsn %s: %w", path, err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(dbSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init schema %s: %w", path, err)
	}
	if table != "" && len(migrations) > 0 {
		if err := migrateTable(db, table, migrations); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

func tableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt *string
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func migrateTable(db *sql.DB, table string, migrations []ColumnMigration) error {
	cols, err := tableColumns(db, table)
	if err != nil {
		return err
	}
	for _, m := range migrations {
		if !cols[m.Col] {
			if _, err := db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, m.Col, m.Def)); err != nil {
				return fmt.Errorf("migrate %s.%s: %w", table, m.Col, err)
			}
		}
	}
	return nil
}

// errRegistryClosed is returned when a Registry method is called after Close.
var errRegistryClosed = errors.New("registry is closed")

// Open opens or initializes fleet.db at path, applying additive schema migrations.
func Open(path string) (*Registry, error) {
	db, err := OpenSQLite(path, schema, "devices", []ColumnMigration{
		{Col: "client_version", Def: "TEXT"},
		{Col: "nebula_version", Def: "TEXT"},
		{Col: "profile", Def: "TEXT NOT NULL DEFAULT 'personal'"},
		{Col: "tags_json", Def: "TEXT NOT NULL DEFAULT '[]'"},
	})
	if err != nil {
		return nil, err
	}
	if err := migrateTable(db, "rex_leases", []ColumnMigration{
		{Col: "service", Def: "TEXT NOT NULL DEFAULT 'rex'"},
	}); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Registry{Path: path, db: db}, nil
}

// Close closes the underlying SQLite connection.
func (r *Registry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil
	}
	err := r.db.Close()
	r.db = nil
	return err
}

// Setting retrieves a setting value by key.
func (r *Registry) Setting(key string) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return "", false, errRegistryClosed
	}
	var val string
	err := r.db.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// SetSetting upserts a key/value setting.
func (r *Registry) SetSetting(key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	_, err := r.db.Exec(
		"INSERT INTO settings(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		key, value,
	)
	return err
}

// SetSettings upserts multiple key/value settings inside a single transaction.
func (r *Registry) SetSettings(kv map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	if len(kv) == 0 {
		return nil
	}
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(
		"INSERT INTO settings(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
	)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for k, v := range kv {
		if _, err := stmt.Exec(k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const deviceSelectCols = "name, ip, kind, grp, profile, tags_json, pubkey, cert, fingerprint, not_after, created_at, revoked_at, last_seen, client_version, nebula_version"

var deviceTagRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// NormalizeDeviceTags lowercases, validates, deduplicates, and sorts device tag slugs (max 32).
func NormalizeDeviceTags(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		tag := strings.ToLower(strings.TrimSpace(item))
		if tag == "" {
			continue
		}
		if !deviceTagRE.MatchString(tag) {
			return nil, fmt.Errorf("invalid tag %q (must match ^[a-z0-9][a-z0-9._-]{0,31}$)", item)
		}
		if seen[tag] {
			continue
		}
		seen[tag] = true
		out = append(out, tag)
		if len(out) > 32 {
			return nil, fmt.Errorf("at most 32 device tags are allowed")
		}
	}
	slices.Sort(out)
	return out, nil
}

func decodeTagsJSON(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" {
		return nil
	}
	var tags []string
	if json.Unmarshal([]byte(trimmed), &tags) != nil {
		return nil
	}
	norm, err := NormalizeDeviceTags(tags)
	if err != nil {
		return nil
	}
	return norm
}

func encodeTagsJSON(tags []string) string {
	if len(tags) == 0 {
		return "[]"
	}
	b, err := json.Marshal(tags)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func normalizeProfile(kind, profile string) string {
	if kind == "lighthouse" || !paths.ValidProfile(profile) {
		return "personal"
	}
	return profile
}

func scanDevice(scanner interface{ Scan(...any) error }) (*Device, error) {
	var d Device
	var tagsJSON string
	err := scanner.Scan(
		&d.Name, &d.IP, &d.Kind, &d.Grp, &d.Profile, &tagsJSON, &d.Pubkey, &d.Cert,
		&d.Fingerprint, &d.NotAfter, &d.CreatedAt,
		&d.RevokedAt, &d.LastSeen, &d.ClientVersion, &d.NebulaVersion,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.Profile = normalizeProfile(d.Kind, d.Profile)
	d.Tags = decodeTagsJSON(tagsJSON)
	return &d, nil
}

func (r *Registry) getLocked(name string) (*Device, error) {
	return scanDevice(r.db.QueryRow("SELECT "+deviceSelectCols+" FROM devices WHERE name = ?", name))
}

// Get returns the device with the given name, or nil if not found.
func (r *Registry) Get(name string) (*Device, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	return r.getLocked(name)
}

// ByIP returns the device assigned the given mesh IP, or nil if not found.
func (r *Registry) ByIP(ip string) (*Device, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	return scanDevice(r.db.QueryRow("SELECT "+deviceSelectCols+" FROM devices WHERE ip = ?", ip))
}

// Lighthouse returns the lighthouse device row, or nil if missing.
func (r *Registry) Lighthouse() (*Device, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	return scanDevice(r.db.QueryRow("SELECT " + deviceSelectCols + " FROM devices WHERE kind = 'lighthouse'"))
}

// Devices returns all devices sorted numerically by mesh IP address.
func (r *Registry) Devices() ([]Device, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	rows, err := r.db.Query("SELECT " + deviceSelectCols + " FROM devices ORDER BY ip")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		if d != nil {
			out = append(out, *d)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		ai, err1 := netip.ParseAddr(out[i].IP)
		aj, err2 := netip.ParseAddr(out[j].IP)
		if err1 == nil && err2 == nil {
			return ai.Compare(aj) < 0
		}
		return out[i].IP < out[j].IP
	})
	return out, nil
}

func (r *Registry) usedIPsLocked() (map[string]bool, error) {
	rows, err := r.db.Query("SELECT ip FROM devices")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	used := map[string]bool{}
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			return nil, err
		}
		used[ip] = true
	}
	return used, rows.Err()
}

// NextIP returns the lowest unassigned host address in the mesh subnet.
// Addresses of revoked devices are never reused.
func (r *Registry) NextIP() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return "", errRegistryClosed
	}
	used, err := r.usedIPsLocked()
	if err != nil {
		return "", err
	}

	prefix, err := netip.ParsePrefix(paths.MeshCIDR)
	if err != nil {
		return "", err
	}
	base := prefix.Masked().Addr().As4()
	baseNum := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
	hostBits := 32 - prefix.Bits()
	maxHost := (uint32(1) << hostBits) - 2 // exclude network (.0) and broadcast (.255.255)
	for offset := uint32(1); offset <= maxHost; offset++ {
		n := baseNum + offset
		addr := netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)})
		ip := addr.String()
		if ip != paths.LighthouseIP && !used[ip] {
			return ip, nil
		}
	}
	return "", fmt.Errorf("mesh address space exhausted")
}

// Add inserts a new device record.
func (r *Registry) Add(p AddParams) error {
	normTags, err := NormalizeDeviceTags(p.Tags)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	prof := normalizeProfile(p.Kind, p.Profile)
	_, err = r.db.Exec(
		"INSERT INTO devices(name, ip, kind, grp, profile, tags_json, pubkey, cert, fingerprint, not_after, created_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		p.Name, p.IP, p.Kind, p.Grp, prof, encodeTagsJSON(normTags), p.Pubkey, p.Cert, p.Fingerprint, p.NotAfter, NowISO(),
	)
	return err
}

// SetTags replaces the authoritative tag list on a device.
func (r *Registry) SetTags(name string, tags []string) (*Device, error) {
	normTags, err := NormalizeDeviceTags(tags)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	dev, err := r.getLocked(name)
	if err != nil {
		return nil, err
	}
	if dev == nil {
		return nil, fmt.Errorf("no device named %s", name)
	}
	if _, err := r.db.Exec("UPDATE devices SET tags_json = ? WHERE name = ?", encodeTagsJSON(normTags), name); err != nil {
		return nil, err
	}
	return r.getLocked(name)
}

// SetProfile updates the trust profile ("personal" or "work") for a non-lighthouse device.
func (r *Registry) SetProfile(name, profile string) (*Device, error) {
	if !paths.ValidProfile(profile) {
		return nil, fmt.Errorf("profile must be personal or work")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	dev, err := r.getLocked(name)
	if err != nil {
		return nil, err
	}
	if dev == nil {
		return nil, fmt.Errorf("no device named %s", name)
	}
	if dev.Kind == "lighthouse" && profile != "personal" {
		return nil, fmt.Errorf("lighthouse profile must remain personal")
	}
	if _, err := r.db.Exec("UPDATE devices SET profile = ? WHERE name = ?", profile, name); err != nil {
		return nil, err
	}
	return r.getLocked(name)
}

func (r *Registry) withImmediateTx(fn func(ctx context.Context, conn *sql.Conn) error) error {
	ctx := context.Background()
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()
	if err := fn(ctx, conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// ReplaceCert assigns a new certificate to an existing device, blocklisting the old one
// and clearing revoked_at inside a single IMMEDIATE transaction.
func (r *Registry) ReplaceCert(p ReplaceCertParams) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	return r.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		old, err := scanDevice(conn.QueryRowContext(ctx, "SELECT "+deviceSelectCols+" FROM devices WHERE name = ?", p.Name))
		if err != nil {
			return err
		}
		if old == nil {
			return fmt.Errorf("no device named %s", p.Name)
		}
		now := NowISO()
		if _, err := conn.ExecContext(
			ctx,
			"INSERT OR IGNORE INTO revoked_certs(fingerprint, name, revoked_at, reason) VALUES (?, ?, ?, ?)",
			old.Fingerprint, p.Name, now, p.Reason,
		); err != nil {
			return err
		}
		_, err = conn.ExecContext(
			ctx,
			"UPDATE devices SET grp = ?, pubkey = ?, cert = ?, fingerprint = ?, not_after = ?, revoked_at = NULL WHERE name = ?",
			p.Grp, p.Pubkey, p.Cert, p.Fingerprint, p.NotAfter, p.Name,
		)
		return err
	})
}

// Revoke blocklists a device's current certificate and marks the device revoked.
func (r *Registry) Revoke(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	return r.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		dev, err := scanDevice(conn.QueryRowContext(ctx, "SELECT "+deviceSelectCols+" FROM devices WHERE name = ?", name))
		if err != nil {
			return err
		}
		if dev == nil {
			return fmt.Errorf("no device named %s", name)
		}
		now := NowISO()
		if _, err := conn.ExecContext(
			ctx,
			"INSERT OR IGNORE INTO revoked_certs(fingerprint, name, revoked_at, reason) VALUES (?, ?, ?, ?)",
			dev.Fingerprint, name, now, "revoked",
		); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, "UPDATE devices SET revoked_at = ? WHERE name = ?", now, name)
		return err
	})
}

// Blocklist returns all revoked certificate fingerprints sorted ascending.
func (r *Registry) Blocklist() ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	rows, err := r.db.Query("SELECT fingerprint FROM revoked_certs ORDER BY fingerprint")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	fps := []string{}
	for rows.Next() {
		var fp string
		if err := rows.Scan(&fp); err != nil {
			return nil, err
		}
		fps = append(fps, fp)
	}
	return fps, rows.Err()
}

// RevokedCert represents an entry in the PKI blocklist table.
type RevokedCert struct {
	Fingerprint string `json:"fingerprint"`
	Name        string `json:"name"`
	RevokedAt   string `json:"revoked_at"`
	Reason      string `json:"reason"`
}

// RevokedCerts returns all revoked or replaced certificates sorted newest first.
func (r *Registry) RevokedCerts() ([]RevokedCert, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return nil, errRegistryClosed
	}
	rows, err := r.db.Query(
		"SELECT fingerprint, name, revoked_at, reason FROM revoked_certs ORDER BY revoked_at DESC, fingerprint ASC",
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []RevokedCert{}
	for rows.Next() {
		var rc RevokedCert
		if err := rows.Scan(&rc.Fingerprint, &rc.Name, &rc.RevokedAt, &rc.Reason); err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	return out, rows.Err()
}

// RenewCert assigns a renewed certificate to an existing active device without adding the
// previous fingerprint to revoked_certs so sleeping Macs can wake, pull the new cert, and reload.
func (r *Registry) RenewCert(p ReplaceCertParams) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	return r.withImmediateTx(func(ctx context.Context, conn *sql.Conn) error {
		old, err := scanDevice(conn.QueryRowContext(ctx, "SELECT "+deviceSelectCols+" FROM devices WHERE name = ?", p.Name))
		if err != nil {
			return err
		}
		if old == nil {
			return fmt.Errorf("no device named %s", p.Name)
		}
		if !old.Active() {
			return fmt.Errorf("device %s is revoked", p.Name)
		}
		grp := p.Grp
		if grp == "" {
			grp = old.Grp
		}
		pubkey := p.Pubkey
		if pubkey == "" {
			pubkey = old.Pubkey
		}
		_, err = conn.ExecContext(
			ctx,
			"UPDATE devices SET grp = ?, pubkey = ?, cert = ?, fingerprint = ?, not_after = ? WHERE name = ?",
			grp, pubkey, p.Cert, p.Fingerprint, p.NotAfter, p.Name,
		)
		return err
	})
}

// SetNebulaVersion records the pinned nebula binary version reported by a device.
func (r *Registry) SetNebulaVersion(name, nebulaVersion string) error {
	if strings.TrimSpace(nebulaVersion) == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	_, err := r.db.Exec("UPDATE devices SET nebula_version = ? WHERE name = ?", strings.TrimSpace(nebulaVersion), name)
	return err
}

// Touch updates last_seen (and client_version when non-empty) on a device.
func (r *Registry) Touch(name, clientVersion string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.db == nil {
		return errRegistryClosed
	}
	now := NowISO()
	if clientVersion != "" {
		_, err := r.db.Exec(
			"UPDATE devices SET last_seen = ?, client_version = ? WHERE name = ?",
			now, clientVersion, name,
		)
		return err
	}
	_, err := r.db.Exec("UPDATE devices SET last_seen = ? WHERE name = ?", now, name)
	return err
}
