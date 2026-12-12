package plugins

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	schemasSubdir        = "schemas"
	pluginDataSubdir     = "plugin-data"
	storeDBFileName      = "store.db"
	maxPluginSchemaFiles = 128
	maxPluginSchemaBytes = 4 << 20
	defaultListLimit     = 100
	maxListLimit         = 500
	defaultSearchLimit   = 50
	maxSearchLimit       = 200
)

var (
	// ErrRecordNotFound is returned when a requested plugin record does not exist.
	ErrRecordNotFound = errors.New("plugin record not found")
	// ErrCollectionNotFound is returned when a requested plugin collection is not declared.
	ErrCollectionNotFound = errors.New("plugin collection not found")
	// ErrSchemaValidation is returned when record payloads fail JSON Schema validation.
	ErrSchemaValidation = errors.New("schema validation failed")

	collectionNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	recordIDPattern       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	fieldPathPattern      = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
)

const storeDBSchema = `
CREATE TABLE IF NOT EXISTS records (
  collection TEXT NOT NULL,
  id         TEXT NOT NULL,
  data_json  TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (collection, id)
);
CREATE INDEX IF NOT EXISTS idx_records_collection_updated ON records(collection, updated_at DESC, id ASC);

CREATE VIRTUAL TABLE IF NOT EXISTS records_fts USING fts5(
  collection UNINDEXED,
  record_id  UNINDEXED,
  body,
  tokenize='unicode61'
);
`

// CollectionSpec declares one schema-validated JSON document collection stored by Fleet for a plugin.
type CollectionSpec struct {
	Schema       string   `json:"schema"`
	SearchFields []string `json:"search_fields,omitempty"`
	FilterFields []string `json:"filter_fields,omitempty"`
	EmitEvents   *bool    `json:"emit_events,omitempty"`
}

// ShouldEmitEvents reports whether mutations on this collection emit *.store.upserted / *.store.deleted events.
// Defaults to false (opt-in) so raw storage CRUD does not flood the Fleet event bus.
func (c CollectionSpec) ShouldEmitEvents() bool {
	return c.EmitEvents != nil && *c.EmitEvents
}

// StorageConfig declares plugin-owned document collections persisted by Fleet in SQLite.
type StorageConfig struct {
	Collections map[string]CollectionSpec `json:"collections,omitempty"`
}

// StoreRecord represents one schema-validated document stored for a plugin collection.
type StoreRecord struct {
	Collection string         `json:"collection"`
	ID         string         `json:"id"`
	Data       map[string]any `json:"data"`
	CreatedAt  string         `json:"created_at"`
	UpdatedAt  string         `json:"updated_at"`
}

// CollectionInfo describes a declared collection and its current stored record count.
type CollectionInfo struct {
	Name         string   `json:"name"`
	Schema       string   `json:"schema"`
	SearchFields []string `json:"search_fields,omitempty"`
	FilterFields []string `json:"filter_fields,omitempty"`
	Count        int      `json:"count"`
}

// ListOptions configures filtered listing over a plugin collection.
type ListOptions struct {
	Filters map[string]string
	Limit   int
	Offset  int
}

// SearchOptions configures FTS5 search across one or all plugin collections.
type SearchOptions struct {
	Collection string
	Query      string
	Limit      int
}

type compiledCollection struct {
	name   string
	spec   CollectionSpec
	schema *jsonschema.Schema
}

// PluginStore manages schema-validated records and FTS5 indexing for one installed plugin.
type PluginStore struct {
	pluginName  string
	dbPath      string
	mu          sync.Mutex
	db          *sql.DB
	collections map[string]*compiledCollection
}

// PluginStoreDBPath returns the persistent SQLite database path for a plugin outside its install directory.
func PluginStoreDBPath(stateDir, pluginName string) string {
	base := cmp.Or(strings.TrimSpace(stateDir), paths.NodeLocalStateDir())
	cleanName := strings.ToLower(strings.TrimSpace(pluginName))
	return filepath.Join(base, pluginDataSubdir, cleanName, storeDBFileName)
}

func isValidFieldPath(field string) bool {
	if field == "" || strings.HasPrefix(field, ".") || strings.HasSuffix(field, ".") || strings.Contains(field, "..") {
		return false
	}
	return fieldPathPattern.MatchString(field)
}

func validateSchemaRelPath(raw, field string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%s is required", field)
	}
	if filepath.IsAbs(trimmed) {
		return fmt.Errorf("%s %q must be a relative path", field, raw)
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s %q escapes plugin directory", field, raw)
	}
	if !strings.EqualFold(filepath.Ext(cleaned), ".json") {
		return fmt.Errorf("%s %q must point to a .json schema file", field, raw)
	}
	return nil
}

func validateStorageConfig(cfg *StorageConfig) error {
	if cfg == nil {
		return nil
	}
	for name, spec := range cfg.Collections {
		if !collectionNamePattern.MatchString(name) {
			return fmt.Errorf("invalid storage collection name %q", name)
		}
		if err := validateSchemaRelPath(spec.Schema, fmt.Sprintf("storage.collections.%s.schema", name)); err != nil {
			return err
		}
		for _, f := range spec.SearchFields {
			if !isValidFieldPath(f) {
				return fmt.Errorf("invalid search field path %q in collection %q", f, name)
			}
		}
		for _, f := range spec.FilterFields {
			if !isValidFieldPath(f) {
				return fmt.Errorf("invalid filter field path %q in collection %q", f, name)
			}
		}
	}
	return nil
}

func normalizeFieldList(fields []string) []string {
	if len(fields) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(fields))
	out := make([]string, 0, len(fields))
	for _, raw := range fields {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeStorageConfig(cfg *StorageConfig) *StorageConfig {
	if cfg == nil {
		return nil
	}
	norm := &StorageConfig{}
	if len(cfg.Collections) > 0 {
		cols := make(map[string]CollectionSpec, len(cfg.Collections))
		for rawName, spec := range cfg.Collections {
			name := strings.ToLower(strings.TrimSpace(rawName))
			s := spec
			if trimmed := strings.TrimSpace(s.Schema); trimmed != "" {
				s.Schema = filepath.ToSlash(filepath.Clean(trimmed))
			}
			s.SearchFields = normalizeFieldList(s.SearchFields)
			s.FilterFields = normalizeFieldList(s.FilterFields)
			if spec.EmitEvents != nil {
				v := *spec.EmitEvents
				s.EmitEvents = &v
			}
			cols[name] = s
		}
		norm.Collections = cols
	}
	return norm
}

type confinedFileLoader struct {
	allowedRoot string
	inner       jsonschema.FileLoader
}

func (l confinedFileLoader) Load(rawURL string) (any, error) {
	filePath, err := l.inner.ToFile(rawURL)
	if err != nil {
		return nil, fmt.Errorf("schema ref %q blocked: %w", rawURL, err)
	}
	cleanTarget := filepath.Clean(filePath)
	cleanRoot := filepath.Clean(l.allowedRoot)
	rootWithSep := cleanRoot + string(filepath.Separator)
	if cleanTarget != cleanRoot && !strings.HasPrefix(cleanTarget, rootWithSep) {
		return nil, fmt.Errorf("schema ref %q escapes plugin directory", rawURL)
	}
	return l.inner.Load(rawURL)
}

func compileSchemaFile(pluginDir, relPath string) (*jsonschema.Schema, error) {
	cleanRoot := filepath.Clean(pluginDir)
	target := filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(relPath)))
	rootWithSep := cleanRoot + string(filepath.Separator)
	if target != cleanRoot && !strings.HasPrefix(target, rootWithSep) {
		return nil, fmt.Errorf("schema path %q escapes plugin directory", relPath)
	}
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(confinedFileLoader{allowedRoot: cleanRoot})
	schemaURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(target)}).String()
	compiled, err := compiler.Compile(schemaURL)
	if err != nil {
		return nil, fmt.Errorf("compile schema %q: %w", relPath, err)
	}
	return compiled, nil
}

func ensureSchemaFileCopiedAndCompiled(srcRoot, tmpDir, relSchema, label string) error {
	relOS := filepath.FromSlash(relSchema)
	dstFile := filepath.Join(tmpDir, relOS)
	if _, err := os.Stat(dstFile); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		srcFile := filepath.Clean(filepath.Join(srcRoot, relOS))
		rootWithSep := filepath.Clean(srcRoot) + string(filepath.Separator)
		if !strings.HasPrefix(srcFile, rootWithSep) {
			return fmt.Errorf("%s schema %q escapes plugin directory", label, relSchema)
		}
		raw, rErr := os.ReadFile(srcFile)
		if rErr != nil {
			return fmt.Errorf("%s schema %q unreadable: %w", label, relSchema, rErr)
		}
		if int64(len(raw)) > maxPluginSchemaBytes {
			return fmt.Errorf("%s schema %q exceeds size limit", label, relSchema)
		}
		if mErr := os.MkdirAll(filepath.Dir(dstFile), 0o755); mErr != nil {
			return mErr
		}
		if wErr := os.WriteFile(dstFile, raw, 0o644); wErr != nil {
			return wErr
		}
	}
	if _, err := compileSchemaFile(tmpDir, relSchema); err != nil {
		return fmt.Errorf("%s invalid schema: %w", label, err)
	}
	return nil
}

func copyAndValidateSchemas(srcRoot, tmpDir string, cfg *StorageConfig, pluginCfg *ConfigSpec) error {
	srcSchemas := filepath.Join(srcRoot, schemasSubdir)
	if info, err := os.Stat(srcSchemas); err == nil && info.IsDir() {
		if err := copyTreeBounded(srcSchemas, filepath.Join(tmpDir, schemasSubdir), maxPluginSchemaFiles, maxPluginSchemaBytes, maxPluginSchemaBytes, true); err != nil {
			return err
		}
	}
	if cfg != nil {
		for colName, spec := range cfg.Collections {
			if err := ensureSchemaFileCopiedAndCompiled(srcRoot, tmpDir, spec.Schema, fmt.Sprintf("collection %q", colName)); err != nil {
				return err
			}
		}
	}
	if pluginCfg != nil {
		if err := ensureSchemaFileCopiedAndCompiled(srcRoot, tmpDir, pluginCfg.Schema, "config"); err != nil {
			return err
		}
	}
	return nil
}

// OpenPluginStore opens (or initializes) a plugin's persistent SQLite store and compiles its declared schemas.
func OpenPluginStore(stateDir string, p InstalledPlugin) (*PluginStore, error) {
	if !paths.NamePattern.MatchString(p.Manifest.Name) {
		return nil, fmt.Errorf("invalid plugin name %q", p.Manifest.Name)
	}
	compiled := make(map[string]*compiledCollection)
	if p.Manifest.Storage != nil {
		for colName, spec := range p.Manifest.Storage.Collections {
			sch, err := compileSchemaFile(p.Dir, spec.Schema)
			if err != nil {
				return nil, fmt.Errorf("collection %q: %w", colName, err)
			}
			compiled[colName] = &compiledCollection{
				name:   colName,
				spec:   spec,
				schema: sch,
			}
		}
	}
	dbPath := PluginStoreDBPath(stateDir, p.Manifest.Name)
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("create plugin-data dir: %w", err)
	}
	db, err := registry.OpenSQLite(dbPath, storeDBSchema, "", nil)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dbPath, 0o600); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &PluginStore{
		pluginName:  p.Manifest.Name,
		dbPath:      dbPath,
		db:          db,
		collections: compiled,
	}, nil
}

// Close closes the underlying SQLite connection.
func (s *PluginStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

func (s *PluginStore) lookupCollection(name string) (*compiledCollection, error) {
	clean := strings.ToLower(strings.TrimSpace(name))
	col, ok := s.collections[clean]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrCollectionNotFound, clean)
	}
	return col, nil
}

// Collections returns metadata and record counts for all declared collections sorted by name.
func (s *PluginStore) Collections() ([]CollectionInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("plugin store is closed")
	}
	counts := make(map[string]int, len(s.collections))
	rows, err := s.db.Query(`SELECT collection, COUNT(*) FROM records GROUP BY collection`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		var cnt int
		if err := rows.Scan(&name, &cnt); err != nil {
			return nil, err
		}
		counts[name] = cnt
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	names := slices.Sorted(maps.Keys(s.collections))
	out := make([]CollectionInfo, 0, len(names))
	for _, name := range names {
		col := s.collections[name]
		out = append(out, CollectionInfo{
			Name:         name,
			Schema:       col.spec.Schema,
			SearchFields: slices.Clone(col.spec.SearchFields),
			FilterFields: slices.Clone(col.spec.FilterFields),
			Count:        counts[name],
		})
	}
	return out, nil
}

// Upsert validates data against the collection's JSON Schema, persists the record if changed,
// updates FTS5, and reports whether the stored document changed.
func (s *PluginStore) Upsert(collection, id string, data map[string]any) (StoreRecord, bool, error) {
	col, err := s.lookupCollection(collection)
	if err != nil {
		return StoreRecord{}, false, err
	}
	cleanID := strings.TrimSpace(id)
	if !recordIDPattern.MatchString(cleanID) {
		return StoreRecord{}, false, fmt.Errorf("invalid record id %q", id)
	}
	if data == nil {
		return StoreRecord{}, false, fmt.Errorf("%w: record data must be a JSON object", ErrSchemaValidation)
	}
	normalizedJSON, err := json.Marshal(data)
	if err != nil {
		return StoreRecord{}, false, fmt.Errorf("%w: %w", ErrSchemaValidation, err)
	}
	decoded, err := jsonschema.UnmarshalJSON(strings.NewReader(string(normalizedJSON)))
	if err != nil {
		return StoreRecord{}, false, fmt.Errorf("%w: %w", ErrSchemaValidation, err)
	}
	if err := col.schema.Validate(decoded); err != nil {
		return StoreRecord{}, false, fmt.Errorf("%w: %w", ErrSchemaValidation, err)
	}

	var storedMap map[string]any
	if err := json.Unmarshal(normalizedJSON, &storedMap); err != nil {
		return StoreRecord{}, false, err
	}
	searchBody := extractSearchText(storedMap, col.spec.SearchFields)
	now := time.Now().UTC().Format(time.RFC3339)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return StoreRecord{}, false, errors.New("plugin store is closed")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return StoreRecord{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	createdAt := now
	var existingDataJSON, existingCreated, existingUpdated string
	if qErr := tx.QueryRow(
		`SELECT data_json, created_at, updated_at FROM records WHERE collection = ? AND id = ?`,
		col.name, cleanID,
	).Scan(&existingDataJSON, &existingCreated, &existingUpdated); qErr == nil {
		if existingDataJSON == string(normalizedJSON) {
			return StoreRecord{
				Collection: col.name,
				ID:         cleanID,
				Data:       storedMap,
				CreatedAt:  existingCreated,
				UpdatedAt:  existingUpdated,
			}, false, nil
		}
		if existingCreated != "" {
			createdAt = existingCreated
		}
	} else if !errors.Is(qErr, sql.ErrNoRows) {
		return StoreRecord{}, false, qErr
	}

	if _, err := tx.Exec(
		`INSERT INTO records(collection, id, data_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(collection, id) DO UPDATE SET
		   data_json = excluded.data_json,
		   updated_at = excluded.updated_at`,
		col.name, cleanID, string(normalizedJSON), createdAt, now,
	); err != nil {
		return StoreRecord{}, false, err
	}
	if _, err := tx.Exec(`DELETE FROM records_fts WHERE collection = ? AND record_id = ?`, col.name, cleanID); err != nil {
		return StoreRecord{}, false, err
	}
	if _, err := tx.Exec(`INSERT INTO records_fts(collection, record_id, body) VALUES (?, ?, ?)`, col.name, cleanID, searchBody); err != nil {
		return StoreRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return StoreRecord{}, false, err
	}

	return StoreRecord{
		Collection: col.name,
		ID:         cleanID,
		Data:       storedMap,
		CreatedAt:  createdAt,
		UpdatedAt:  now,
	}, true, nil
}

// Get fetches one record by collection and ID.
func (s *PluginStore) Get(collection, id string) (StoreRecord, error) {
	col, err := s.lookupCollection(collection)
	if err != nil {
		return StoreRecord{}, err
	}
	cleanID := strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return StoreRecord{}, errors.New("plugin store is closed")
	}
	row := s.db.QueryRow(
		`SELECT collection, id, data_json, created_at, updated_at FROM records WHERE collection = ? AND id = ?`,
		col.name, cleanID,
	)
	rec, err := scanStoreRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return StoreRecord{}, ErrRecordNotFound
	}
	return rec, err
}

// Delete removes one record by collection and ID along with its FTS5 entry.
func (s *PluginStore) Delete(collection, id string) error {
	col, err := s.lookupCollection(collection)
	if err != nil {
		return err
	}
	cleanID := strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("plugin store is closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`DELETE FROM records WHERE collection = ? AND id = ?`, col.name, cleanID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRecordNotFound
	}
	if _, err := tx.Exec(`DELETE FROM records_fts WHERE collection = ? AND record_id = ?`, col.name, cleanID); err != nil {
		return err
	}
	return tx.Commit()
}

// List returns matching records in a collection sorted by updated_at DESC, id ASC.
func (s *PluginStore) List(collection string, opts ListOptions) ([]StoreRecord, error) {
	col, err := s.lookupCollection(collection)
	if err != nil {
		return nil, err
	}
	whereParts := []string{`collection = ?`}
	args := []any{col.name}

	filterKeys := slices.Sorted(maps.Keys(opts.Filters))
	for _, field := range filterKeys {
		if !isValidFieldPath(field) {
			return nil, fmt.Errorf("invalid filter field %q", field)
		}
		if len(col.spec.FilterFields) > 0 && !slices.Contains(col.spec.FilterFields, field) {
			return nil, fmt.Errorf("field %q is not in filter_fields for collection %q", field, col.name)
		}
		clause, clauseArgs := buildJSONFilterClause(field, opts.Filters[field])
		whereParts = append(whereParts, clause)
		args = append(args, clauseArgs...)
	}

	limit := clampLimit(opts.Limit, defaultListLimit, maxListLimit)
	offset := max(opts.Offset, 0)
	query := `SELECT collection, id, data_json, created_at, updated_at FROM records WHERE ` +
		strings.Join(whereParts, " AND ") + ` ORDER BY updated_at DESC, id ASC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("plugin store is closed")
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return collectStoreRecords(rows)
}

// Search performs FTS5 full-text search across one collection (when specified) or all declared collections.
func (s *PluginStore) Search(opts SearchOptions) ([]StoreRecord, error) {
	var colName string
	if strings.TrimSpace(opts.Collection) != "" {
		col, err := s.lookupCollection(opts.Collection)
		if err != nil {
			return nil, err
		}
		colName = col.name
	}
	matchQuery := buildFTSMatchQuery(opts.Query)
	if matchQuery == "" {
		return []StoreRecord{}, nil
	}
	limit := clampLimit(opts.Limit, defaultSearchLimit, maxSearchLimit)

	var query string
	var args []any
	if colName != "" {
		query = `SELECT r.collection, r.id, r.data_json, r.created_at, r.updated_at
			FROM records_fts f
			JOIN records r ON r.collection = f.collection AND r.id = f.record_id
			WHERE records_fts MATCH ? AND f.collection = ?
			ORDER BY bm25(records_fts), r.updated_at DESC, r.id ASC
			LIMIT ?`
		args = []any{matchQuery, colName, limit}
	} else {
		query = `SELECT r.collection, r.id, r.data_json, r.created_at, r.updated_at
			FROM records_fts f
			JOIN records r ON r.collection = f.collection AND r.id = f.record_id
			WHERE records_fts MATCH ?
			ORDER BY bm25(records_fts), r.updated_at DESC, r.id ASC
			LIMIT ?`
		args = []any{matchQuery, limit}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("plugin store is closed")
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return collectStoreRecords(rows)
}

func scanStoreRecord(scanner interface{ Scan(...any) error }) (StoreRecord, error) {
	var rec StoreRecord
	var dataJSON string
	if err := scanner.Scan(&rec.Collection, &rec.ID, &dataJSON, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
		return StoreRecord{}, err
	}
	if err := json.Unmarshal([]byte(dataJSON), &rec.Data); err != nil {
		return StoreRecord{}, err
	}
	return rec, nil
}

func collectStoreRecords(rows *sql.Rows) ([]StoreRecord, error) {
	out := make([]StoreRecord, 0)
	for rows.Next() {
		rec, err := scanStoreRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func clampLimit(v, def, maxVal int) int {
	if v <= 0 {
		return def
	}
	return min(v, maxVal)
}

func jsonPathExpr(field string) string {
	parts := strings.Split(field, ".")
	var b strings.Builder
	b.WriteByte('$')
	for _, p := range parts {
		b.WriteString(`."`)
		b.WriteString(strings.ReplaceAll(p, `"`, `""`))
		b.WriteByte('"')
	}
	return b.String()
}

func buildJSONFilterClause(field, value string) (string, []any) {
	jpath := jsonPathExpr(field)
	scalarExpr := `(json_type(data_json, ?) IN ('text', 'integer', 'real') AND CAST(json_extract(data_json, ?) AS TEXT) = ?)`
	arrayExpr := `(json_type(data_json, ?) = 'array' AND EXISTS (SELECT 1 FROM json_each(data_json, ?) WHERE CAST(value AS TEXT) = ?))`
	switch value {
	case "true", "false":
		boolExpr := `(json_type(data_json, ?) = ?)`
		return `(` + boolExpr + ` OR ` + scalarExpr + ` OR ` + arrayExpr + `)`, []any{jpath, value, jpath, jpath, value, jpath, jpath, value}
	default:
		return `(` + scalarExpr + ` OR ` + arrayExpr + `)`, []any{jpath, jpath, value, jpath, jpath, value}
	}
}

func buildFTSMatchQuery(raw string) string {
	tokens := strings.FieldsFunc(strings.TrimSpace(raw), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_'
	})
	if len(tokens) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		parts = append(parts, `"`+tok+`"*`)
	}
	return strings.Join(parts, " ")
}

func extractSearchText(data map[string]any, fields []string) string {
	var parts []string
	if len(fields) == 0 {
		appendScalarStrings(&parts, data)
		return strings.Join(parts, " ")
	}
	for _, f := range fields {
		if val, ok := lookupFieldPath(data, f); ok {
			appendScalarStrings(&parts, val)
		}
	}
	return strings.Join(parts, " ")
}

func lookupFieldPath(root any, path string) (any, bool) {
	cur := root
	for seg := range strings.SplitSeq(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[seg]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func appendScalarStrings(out *[]string, v any) {
	switch tv := v.(type) {
	case string:
		if trimmed := strings.TrimSpace(tv); trimmed != "" {
			*out = append(*out, trimmed)
		}
	case bool:
		if tv {
			*out = append(*out, "true")
		} else {
			*out = append(*out, "false")
		}
	case float64, int, int64:
		*out = append(*out, fmt.Sprint(tv))
	case []any:
		for _, item := range tv {
			appendScalarStrings(out, item)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(tv)) {
			appendScalarStrings(out, tv[k])
		}
	}
}
