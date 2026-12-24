package memory

import (
	"cmp"
	"database/sql"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const metaKeySchemaVersion = "schema_version"

func sqliteTableExists(db *sql.DB, name string) (bool, error) {
	var found string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name = ?`, name).Scan(&found)
	if isErrNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return found != "", nil
}

func sqliteColumnExists(db *sql.DB, table, col string) (bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			cid, notnull, pk int
			name, ctype      string
			dflt             sql.NullString
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, col) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func backupFileBeforeCutover(path string) error {
	if path == "" || path == ":memory:" || strings.HasPrefix(path, "file::memory:") {
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	dst := fmt.Sprintf("%s.pre-v3-%s.bak", path, time.Now().UTC().Format("20060102T150405Z"))
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil
		}
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func ensureV3SupportColumns(db *sql.DB) error {
	if hasPinned, err := sqliteColumnExists(db, "memory_revisions", "pinned"); err != nil {
		return err
	} else if !hasPinned {
		if _, err := db.Exec(`ALTER TABLE memory_revisions ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add memory_revisions.pinned: %w", err)
		}
	}
	if hasTier, err := sqliteColumnExists(db, "memory_revisions", "tier"); err != nil {
		return err
	} else if hasTier {
		// Preserve v2 human+always pin semantics on historical revisions before dropping tier.
		if _, err := db.Exec(`UPDATE memory_revisions SET pinned = 1 WHERE pinned = 0 AND source = 'human' AND tier = 'always'`); err != nil {
			return fmt.Errorf("backfill memory_revisions.pinned: %w", err)
		}
		if _, err := db.Exec(`ALTER TABLE memory_revisions DROP COLUMN tier`); err != nil {
			return fmt.Errorf("drop memory_revisions.tier: %w", err)
		}
	}
	if hasObsID, err := sqliteColumnExists(db, "memory_evidence", "observation_id"); err != nil {
		return err
	} else if !hasObsID {
		if _, err := db.Exec(`ALTER TABLE memory_evidence ADD COLUMN observation_id INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add memory_evidence.observation_id: %w", err)
		}
	}
	return nil
}

// migrateMemoryV3 performs an idempotent cutover from legacy v2 (memories/proposals/curation_jobs)
// into v3 (memory_nodes/memory_edges/observations/memory_usage/memory_jobs).
func migrateMemoryV3(db *sql.DB, path string) error {
	if _, err := db.Exec(`
		INSERT OR IGNORE INTO memory_meta(key, value) VALUES
			('memory_enabled', 'true'),
			('agent_read_enabled', 'true')`); err != nil {
		return err
	}
	if err := ensureV3SupportColumns(db); err != nil {
		return err
	}

	var curVer string
	_ = db.QueryRow(`SELECT value FROM memory_meta WHERE key = ?`, metaKeySchemaVersion).Scan(&curVer)
	hasLegacyMemories, err := sqliteTableExists(db, "memories")
	if err != nil {
		return err
	}
	if curVer == CurrentSchemaVersion && !hasLegacyMemories {
		return nil
	}

	if hasLegacyMemories {
		if err := backupFileBeforeCutover(path); err != nil {
			return fmt.Errorf("backup memory.db before v3 cutover: %w", err)
		}
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if hasLegacyMemories {
		if err := copyLegacyMemoriesTx(tx); err != nil {
			return err
		}
		for _, stmt := range []string{
			`DROP TRIGGER IF EXISTS memories_ai`,
			`DROP TRIGGER IF EXISTS memories_ad`,
			`DROP TRIGGER IF EXISTS memories_au`,
			`DROP TABLE IF EXISTS memories_fts`,
			`DROP TABLE IF EXISTS memories`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
	}

	for _, stmt := range []string{
		`DROP TABLE IF EXISTS memory_proposals`,
		`DROP TABLE IF EXISTS curation_jobs`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(
		`INSERT INTO memory_meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaKeySchemaVersion, CurrentSchemaVersion,
	); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	_, _ = db.Exec(`INSERT INTO memory_nodes_fts(memory_nodes_fts) VALUES('rebuild')`)
	return nil
}

type legacySupersededRef struct {
	oldID        int64
	scope        string
	supersededBy string
}

type legacyMemoryRow struct {
	id             int64
	scope, key     string
	kind, tier     string
	status         string
	summary, body  string
	contentHash    string
	source         string
	locked         int
	device         string
	harness        string
	sessionID      string
	originPath     string
	supersededBy   string
	revision       int
	createdAt      string
	updatedAt      string
	sourceMtime    string
	embedding      []byte
	embeddingModel string
}

func readLegacyMemoriesTx(tx *sql.Tx) ([]legacyMemoryRow, error) {
	rows, err := tx.Query(`
		SELECT id, scope, key, kind, tier, status, summary, body, content_hash, source,
		       locked, device, harness, session_id, origin_path, superseded_by, revision,
		       created_at, updated_at, source_mtime, embedding, embedding_model
		FROM memories ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("read legacy memories: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var all []legacyMemoryRow
	for rows.Next() {
		var r legacyMemoryRow
		if err := rows.Scan(
			&r.id, &r.scope, &r.key, &r.kind, &r.tier, &r.status, &r.summary, &r.body,
			&r.contentHash, &r.source, &r.locked, &r.device, &r.harness, &r.sessionID,
			&r.originPath, &r.supersededBy, &r.revision, &r.createdAt, &r.updatedAt,
			&r.sourceMtime, &r.embedding, &r.embeddingModel,
		); err != nil {
			return nil, err
		}
		all = append(all, r)
	}
	return all, rows.Err()
}

func copyLegacyMemoriesTx(tx *sql.Tx) error {
	all, err := readLegacyMemoriesTx(tx)
	if err != nil {
		return err
	}

	now := registry.NowISO()
	var superseded []legacySupersededRef
	for _, r := range all {
		kind, err := NormalizeKind(r.kind)
		if err != nil {
			kind = "project"
		}
		status, err := NormalizeStatus(r.status)
		if err != nil {
			status = "active"
		}
		pinned := r.locked != 0 || (r.source == "human" && r.tier == "always")
		stab := DefaultStabilityDays(kind)
		lastAccess := cmp.Or(r.updatedAt, r.createdAt, now)
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO memory_nodes
			 (id, scope, key, kind, status, summary, body, content_hash, pinned, strength, stability_days,
			  access_count, last_accessed_at, valid_until, source, device, harness, session_id, origin_path,
			  revision, created_at, updated_at, source_mtime, embedding, embedding_model)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1.0, ?, 0, ?, '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.id, r.scope, r.key, kind, status, r.summary, r.body, r.contentHash, boolToInt(pinned),
			stab, lastAccess, r.source, r.device, r.harness, r.sessionID, r.originPath,
			r.revision, r.createdAt, r.updatedAt, r.sourceMtime, r.embedding, r.embeddingModel,
		); err != nil {
			return fmt.Errorf("migrate legacy memory %d: %w", r.id, err)
		}
		if strings.TrimSpace(r.supersededBy) != "" {
			superseded = append(superseded, legacySupersededRef{
				oldID:        r.id,
				scope:        r.scope,
				supersededBy: strings.TrimSpace(r.supersededBy),
			})
		}
	}

	for _, ref := range superseded {
		targetScope := ref.scope
		targetKey := ref.supersededBy
		if sc, k, ok := strings.Cut(ref.supersededBy, "/"); ok {
			targetScope = sc
			targetKey = k
		}
		var newID int64
		err := tx.QueryRow(`SELECT id FROM memory_nodes WHERE scope = ? AND key = ?`, targetScope, targetKey).Scan(&newID)
		if err != nil || newID <= 0 || newID == ref.oldID {
			continue
		}
		_, _ = tx.Exec(
			`INSERT OR IGNORE INTO memory_edges(src_id, rel, dst_id, weight, reason, source, created_at)
			 VALUES (?, 'supersedes', ?, 1.0, 'migrated_superseded_by', 'migration', ?)`,
			newID, ref.oldID, now,
		)
	}
	return nil
}
