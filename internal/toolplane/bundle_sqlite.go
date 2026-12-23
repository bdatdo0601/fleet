package toolplane

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	_ "modernc.org/sqlite" // Register pure-Go SQLite driver for per-pack databases.
)

// ApplyPackMigrations applies numbered migrations/*.sql inside one transaction.
// If any migration fails, the transaction rolls back cleanly and the DB remains unchanged.
func ApplyPackMigrations(dbPath, migrationsDir string) (applied int, err error) {
	entries, err := os.ReadDir(migrationsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	var files []string
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(strings.ToLower(ent.Name()), ".sql") {
			files = append(files, ent.Name())
		}
	}
	if len(files) == 0 {
		return 0, nil
	}
	sort.Strings(files)

	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()

	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS _fleet_migrations (
		filename TEXT PRIMARY KEY,
		sha256 TEXT NOT NULL,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return 0, err
	}

	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, name := range files {
		raw, rErr := os.ReadFile(filepath.Join(migrationsDir, name))
		if rErr != nil {
			err = rErr
			return 0, err
		}
		sum := sha256.Sum256(raw)
		hashHex := hex.EncodeToString(sum[:])

		var existing string
		qErr := tx.QueryRow(`SELECT sha256 FROM _fleet_migrations WHERE filename=?`, name).Scan(&existing)
		if qErr == nil {
			if existing != hashHex {
				err = newErr(409, "migration_mismatch", fmt.Sprintf("migration %q was modified after being applied", name))
				return 0, err
			}
			continue
		}
		if _, eErr := tx.Exec(string(raw)); eErr != nil {
			err = newErr(400, "migration_failed", fmt.Sprintf("migration %q failed: %v", name, eErr))
			return 0, err
		}
		if _, iErr := tx.Exec(`INSERT INTO _fleet_migrations(filename, sha256, applied_at) VALUES(?,?,?)`, name, hashHex, nowISO()); iErr != nil {
			err = iErr
			return 0, err
		}
		applied++
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return applied, nil
}

// QueryPackSQL executes a SQL statement against a pack's SQLite DB (read-only transaction for queries).
func QueryPackSQL(dbPath, query string, args []any, readOnly bool) (any, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, newErr(404, "pack_db_missing", "pack database has no migrations yet")
	}
	dsn := dbPath + "?_pragma=busy_timeout(5000)"
	if readOnly {
		dsn += "&_pragma=query_only(ON)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	if readOnly {
		tx, err := db.Begin()
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		if _, pErr := tx.Exec(`PRAGMA query_only = ON`); pErr != nil {
			return nil, pErr
		}
		return runSQLQuery(tx, query, args)
	}
	low := strings.ToLower(strings.TrimSpace(query))
	if strings.HasPrefix(low, "select") || strings.HasPrefix(low, "with") || strings.HasPrefix(low, "pragma") {
		return runSQLQuery(db, query, args)
	}
	res, err := db.Exec(query, args...)
	if err != nil {
		return nil, err
	}
	affected, _ := res.RowsAffected()
	lastID, _ := res.LastInsertId()
	return map[string]any{"rows_written": affected, "last_insert_id": lastID}, nil
}

type sqlQueryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

func runSQLQuery(q sqlQueryer, query string, args []any) ([]map[string]any, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0)
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				row[c] = string(b)
			} else {
				row[c] = vals[i]
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
