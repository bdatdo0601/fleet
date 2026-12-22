package assistant

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	maxSessionDataKeys   = 64
	maxSessionDataBytes  = 256 * 1024
	maxSessionDataKeyLen = 128
)

func migrateCodeSessionDataSchema(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS assistant_code_session_data (
		scope_key  TEXT NOT NULL,
		key        TEXT NOT NULL,
		value_json TEXT NOT NULL,
		size_bytes INTEGER NOT NULL DEFAULT 0,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (scope_key, key)
	)`)
	return err
}

func codeSessionScopeKey(eng *Engine, tctx *toolExecContext) string {
	if tctx == nil {
		return "channel:general:epoch:1"
	}
	if tid := strings.TrimSpace(tctx.TopicID); tid != "" {
		return "topic:" + tid
	}
	chID := strings.TrimSpace(tctx.ChannelID)
	if chID == "" {
		chID = "general"
	}
	epoch := 1
	if eng != nil && eng.store != nil {
		if ch, err := eng.store.GetChannel(chID); err == nil && ch != nil && ch.ContextEpoch > 0 {
			epoch = ch.ContextEpoch
		}
	}
	return fmt.Sprintf("channel:%s:epoch:%d", chID, epoch)
}

type codeSessionDraft struct {
	mu        sync.Mutex
	store     *Store
	scopeKey  string
	ephemeral bool
	loaded    bool
	base      map[string]string
	sets      map[string]string
	deletes   map[string]bool
}

func newCodeSessionDraft(eng *Engine, tctx *toolExecContext) *codeSessionDraft {
	var st *Store
	if eng != nil {
		st = eng.store
	}
	ephemeral := isUntrustedEventTurn(tctx) || st == nil
	return &codeSessionDraft{
		store:     st,
		scopeKey:  codeSessionScopeKey(eng, tctx),
		ephemeral: ephemeral,
		base:      make(map[string]string),
		sets:      make(map[string]string),
		deletes:   make(map[string]bool),
	}
}

func (d *codeSessionDraft) loadLocked() error {
	if d.loaded {
		return nil
	}
	d.loaded = true
	if d.ephemeral || d.store == nil {
		return nil
	}
	d.store.mu.Lock()
	defer d.store.mu.Unlock()
	if d.store.db == nil {
		return nil
	}
	rows, err := d.store.db.Query(
		`SELECT key, value_json FROM assistant_code_session_data WHERE scope_key = ? ORDER BY key ASC`,
		d.scopeKey,
	)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k, v string
		if sErr := rows.Scan(&k, &v); sErr != nil {
			return sErr
		}
		d.base[k] = v
	}
	return rows.Err()
}

func (d *codeSessionDraft) effectiveLocked() map[string]string {
	out := make(map[string]string, len(d.base)+len(d.sets))
	for k, v := range d.base {
		if !d.deletes[k] {
			out[k] = v
		}
	}
	maps.Copy(out, d.sets)
	return out
}

func (d *codeSessionDraft) Get(key string) (any, bool, error) {
	k := strings.TrimSpace(key)
	if k == "" || len(k) > maxSessionDataKeyLen {
		return nil, false, fmt.Errorf("session key must be 1..%d chars", maxSessionDataKeyLen)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return nil, false, err
	}
	if d.deletes[k] {
		return nil, false, nil
	}
	raw, ok := d.sets[k]
	if !ok {
		raw, ok = d.base[k]
	}
	if !ok {
		return nil, false, nil
	}
	var val any
	if err := json.Unmarshal([]byte(raw), &val); err != nil {
		return raw, true, nil
	}
	return val, true, nil
}

func (d *codeSessionDraft) Set(key string, val any) error {
	k := strings.TrimSpace(key)
	if k == "" || len(k) > maxSessionDataKeyLen {
		return fmt.Errorf("session key must be 1..%d chars", maxSessionDataKeyLen)
	}
	rawBytes, err := json.Marshal(val)
	if err != nil {
		return fmt.Errorf("session value must be JSON-serializable: %w", err)
	}
	raw := string(rawBytes)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return err
	}
	eff := d.effectiveLocked()
	eff[k] = raw
	if len(eff) > maxSessionDataKeys {
		return fmt.Errorf("session data key limit (%d) exceeded", maxSessionDataKeys)
	}
	total := 0
	for _, v := range eff {
		total += len(v)
	}
	if total > maxSessionDataBytes {
		return fmt.Errorf("session data size limit (%d bytes) exceeded", maxSessionDataBytes)
	}
	delete(d.deletes, k)
	d.sets[k] = raw
	return nil
}

func (d *codeSessionDraft) Delete(key string) error {
	k := strings.TrimSpace(key)
	if k == "" || len(k) > maxSessionDataKeyLen {
		return fmt.Errorf("session key must be 1..%d chars", maxSessionDataKeyLen)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return err
	}
	delete(d.sets, k)
	if _, existed := d.base[k]; existed {
		d.deletes[k] = true
	}
	return nil
}

func (d *codeSessionDraft) Keys() ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return nil, err
	}
	eff := d.effectiveLocked()
	keys := make([]string, 0, len(eff))
	for k := range eff {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// Commit atomically writes staged session mutations to SQLite.
// Ephemeral (untrusted) drafts are discarded without touching persistent storage.
func (d *codeSessionDraft) Commit() error {
	if d == nil || d.ephemeral || d.store == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.sets) == 0 && len(d.deletes) == 0 {
		return nil
	}
	d.store.mu.Lock()
	defer d.store.mu.Unlock()
	if d.store.db == nil {
		return errStoreClosed()
	}
	tx, err := d.store.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := registry.NowISO()
	for k := range d.deletes {
		if _, err := tx.Exec(
			`DELETE FROM assistant_code_session_data WHERE scope_key = ? AND key = ?`,
			d.scopeKey, k,
		); err != nil {
			return err
		}
	}
	for k, v := range d.sets {
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO assistant_code_session_data(scope_key, key, value_json, size_bytes, updated_at)
			 VALUES (?, ?, ?, ?, ?)`,
			d.scopeKey, k, v, len(v), now,
		); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for k := range d.deletes {
		delete(d.base, k)
	}
	maps.Copy(d.base, d.sets)
	clear(d.deletes)
	clear(d.sets)
	return nil
}

// CommitSessionDraft flushes staged SessionData mutations after a clean exit-0 script run.
func (b *codeToolBridge) CommitSessionDraft() error {
	if b == nil || b.sessionDraft == nil {
		return nil
	}
	return b.sessionDraft.Commit()
}

func (b *codeToolBridge) handleSession(w http.ResponseWriter, r *http.Request) {
	b.handleJSONAction(w, r, "session_error", func(_ context.Context, req map[string]any) (any, error) {
		if b.sessionDraft == nil {
			return nil, newErr("session data unavailable", http.StatusServiceUnavailable)
		}
		action := strings.ToLower(strings.TrimSpace(strArg(req, "action")))
		switch action {
		case "get":
			val, found, err := b.sessionDraft.Get(strArg(req, "key"))
			if err != nil {
				return nil, err
			}
			return map[string]any{"found": found, "value": val}, nil
		case "set":
			if err := b.sessionDraft.Set(strArg(req, "key"), req["value"]); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "ephemeral": b.sessionDraft.ephemeral}, nil
		case "delete":
			if err := b.sessionDraft.Delete(strArg(req, "key")); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true}, nil
		case "keys":
			keys, err := b.sessionDraft.Keys()
			if err != nil {
				return nil, err
			}
			return map[string]any{"keys": keys}, nil
		default:
			return nil, newErr("invalid session action (use get, set, delete, or keys)", http.StatusBadRequest)
		}
	})
}
