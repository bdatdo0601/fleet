package agents

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// SpawnReceipt records a completed, active, or pending spawn keyed by dedupe_key or message_key.
type SpawnReceipt struct {
	SessionID      string   `json:"session_id,omitempty"`
	TargetDevice   string   `json:"target_device"`
	Harness        string   `json:"harness"`
	Backend        string   `json:"backend,omitempty"`
	SessionName    string   `json:"session_name"`
	RepoPath       string   `json:"repo_path,omitempty"`
	RawID          string   `json:"raw_id,omitempty"`
	AllowedDevices []string `json:"allowed_devices,omitempty"`
	Pending        bool     `json:"pending,omitempty"`
	CreatedAt      string   `json:"created_at,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

const (
	spawnDedupPrefix     = "dedupe:"
	spawnMessagePfx      = "message:"
	spawnDedupSelects    = "kind, session_id, target_device, harness, backend, session_name, repo_path, raw_id, allowed_devices_json, created_at, updated_at"
	pendingSpawnTTL      = 5 * time.Minute
	maxExplicitNameWords = 10
	maxExplicitNameLen   = 64
)

func isPendingDedupKind(kind string) bool {
	return kind == "dedupe_pending" || kind == "message_pending"
}

func isPendingExpired(rec *SpawnReceipt) bool {
	if rec == nil || !rec.Pending {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.UpdatedAt))
	if err != nil {
		return false
	}
	return time.Since(t) > pendingSpawnTTL
}

func scanSpawnReceipt(scanner interface{ Scan(...any) error }) (SpawnReceipt, error) {
	var rec SpawnReceipt
	var kind, allowedJSON string
	err := scanner.Scan(
		&kind,
		&rec.SessionID,
		&rec.TargetDevice,
		&rec.Harness,
		&rec.Backend,
		&rec.SessionName,
		&rec.RepoPath,
		&rec.RawID,
		&allowedJSON,
		&rec.CreatedAt,
		&rec.UpdatedAt,
	)
	if err != nil {
		return SpawnReceipt{}, err
	}
	if allowedJSON != "" {
		_ = json.Unmarshal([]byte(allowedJSON), &rec.AllowedDevices)
	}
	rec.Pending = isPendingDedupKind(kind)
	return rec, nil
}

type rowQuerier interface {
	QueryRow(string, ...any) *sql.Row
}

func lookupSpawnReceiptOn(q rowQuerier, dbKey string) (*SpawnReceipt, error) {
	rec, err := scanSpawnReceipt(q.QueryRow(
		"SELECT "+spawnDedupSelects+" FROM spawn_dedup WHERE key = ?",
		dbKey,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func (h *Hub) lookupSpawnReceiptLocked(dbKey string) (*SpawnReceipt, error) {
	return lookupSpawnReceiptOn(h.db, dbKey)
}

func isReceiptSessionClosedOn(q rowQuerier, sessionID string) (bool, error) {
	if strings.TrimSpace(sessionID) == "" {
		return false, nil
	}
	var state string
	err := q.QueryRow("SELECT state FROM sessions WHERE session_id = ?", sessionID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return state == "closed", nil
}

func (h *Hub) isReceiptSessionClosedLocked(sessionID string) (bool, error) {
	return isReceiptSessionClosedOn(h.db, sessionID)
}

// LookupSpawnDedup looks up a persisted spawn receipt by exact dedupeKey first, then active messageKey.
func (h *Hub) LookupSpawnDedup(dedupeKey, messageKey string) (*SpawnReceipt, error) {
	dk := strings.TrimSpace(dedupeKey)
	mk := strings.TrimSpace(messageKey)
	if dk == "" && mk == "" {
		return nil, nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}

	if dk != "" {
		rec, err := h.lookupSpawnReceiptLocked(spawnDedupPrefix + dk)
		if err != nil {
			return nil, err
		}
		if rec != nil && (!rec.Pending || !isPendingExpired(rec)) {
			return rec, nil
		}
	}

	if mk != "" {
		rec, err := h.lookupSpawnReceiptLocked(spawnMessagePfx + mk)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			if rec.Pending {
				if !isPendingExpired(rec) {
					return rec, nil
				}
			} else {
				closed, cErr := h.isReceiptSessionClosedLocked(rec.SessionID)
				if cErr != nil {
					return nil, cErr
				}
				if !closed {
					return rec, nil
				}
			}
		}
	}

	return nil, nil
}

func (h *Hub) recordSpawnDedupKinds(dedupeKey, messageKey, dedupeKind, msgKind string, pendingOnly bool, rec SpawnReceipt) error {
	dk := strings.TrimSpace(dedupeKey)
	mk := strings.TrimSpace(messageKey)
	if dk == "" && mk == "" {
		return nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	_ = h.pruneLocked(false)

	nowISO := registry.NowISO()
	tx, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var allowedJSON string
	if allowed := NormalizeDeviceList(rec.AllowedDevices); len(allowed) > 0 {
		if b, mErr := json.Marshal(allowed); mErr == nil {
			allowedJSON = string(b)
		}
	}

	query := `INSERT INTO spawn_dedup(
			   key, kind, session_id, target_device, harness, backend, session_name, repo_path, raw_id, allowed_devices_json, created_at, updated_at
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET
			   kind = excluded.kind,
			   session_id = CASE WHEN excluded.session_id != '' THEN excluded.session_id ELSE spawn_dedup.session_id END,
			   target_device = excluded.target_device,
			   harness = excluded.harness,
			   backend = excluded.backend,
			   session_name = excluded.session_name,
			   repo_path = excluded.repo_path,
			   raw_id = CASE WHEN excluded.raw_id != '' THEN excluded.raw_id ELSE spawn_dedup.raw_id END,
			   allowed_devices_json = CASE WHEN excluded.allowed_devices_json != '' THEN excluded.allowed_devices_json ELSE spawn_dedup.allowed_devices_json END,
			   updated_at = excluded.updated_at`
	if pendingOnly {
		query += ` WHERE spawn_dedup.kind IN ('dedupe_pending', 'message_pending')`
	}

	upsert := func(dbKey, kind string) error {
		_, err := tx.Exec(
			query,
			dbKey, kind, rec.SessionID, rec.TargetDevice, rec.Harness, rec.Backend, rec.SessionName, rec.RepoPath, rec.RawID, allowedJSON, nowISO, nowISO,
		)
		return err
	}

	if dk != "" {
		if err := upsert(spawnDedupPrefix+dk, dedupeKind); err != nil {
			return err
		}
	}
	if mk != "" {
		existingMsg, err := lookupSpawnReceiptOn(tx, spawnMessagePfx+mk)
		if err != nil {
			return err
		}
		if existingMsg != nil && !existingMsg.Pending {
			closed, cErr := isReceiptSessionClosedOn(tx, existingMsg.SessionID)
			if cErr != nil {
				return cErr
			}
			if closed {
				if _, err := tx.Exec("DELETE FROM spawn_dedup WHERE key = ?", spawnMessagePfx+mk); err != nil {
					return err
				}
			}
		}
		if err := upsert(spawnMessagePfx+mk, msgKind); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// RecordSpawnDedup persists confirmed spawn receipts for non-empty dedupeKey and/or messageKey.
func (h *Hub) RecordSpawnDedup(dedupeKey, messageKey string, rec SpawnReceipt) error {
	return h.recordSpawnDedupKinds(dedupeKey, messageKey, "dedupe", "message", false, rec)
}

// RecordPendingSpawnDedup records an in-flight/uncertain spawn receipt without overwriting confirmed receipts.
func (h *Hub) RecordPendingSpawnDedup(dedupeKey, messageKey string, rec SpawnReceipt) error {
	return h.recordSpawnDedupKinds(dedupeKey, messageKey, "dedupe_pending", "message_pending", true, rec)
}

// ClearPendingSpawnDedup deletes pending-only spawn receipts on deterministic pre-launch failures.
func (h *Hub) ClearPendingSpawnDedup(dedupeKey, messageKey string) error {
	dk := strings.TrimSpace(dedupeKey)
	mk := strings.TrimSpace(messageKey)
	if dk == "" && mk == "" {
		return nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}

	if dk != "" {
		if _, err := h.db.Exec(
			"DELETE FROM spawn_dedup WHERE key = ? AND kind IN ('dedupe_pending', 'message_pending')",
			spawnDedupPrefix+dk,
		); err != nil {
			return err
		}
	}
	if mk != "" {
		if _, err := h.db.Exec(
			"DELETE FROM spawn_dedup WHERE key = ? AND kind IN ('dedupe_pending', 'message_pending')",
			spawnMessagePfx+mk,
		); err != nil {
			return err
		}
	}
	return nil
}

func harnessAliasSet(harness string) []string {
	norm, ok := NormalizeProvider(harness)
	if !ok {
		clean := strings.ToLower(strings.TrimSpace(harness))
		if clean == "" {
			return nil
		}
		return []string{clean}
	}
	if norm == "antigravity" {
		return []string{"antigravity", "agy"}
	}
	return []string{norm}
}

func normalizedSessionNameCandidates(sessionName string) (rawLower, slug string) {
	rawLower = strings.ToLower(strings.TrimSpace(sessionName))
	slug = SlugifyName(sessionName, maxExplicitNameWords, maxExplicitNameLen)
	if rawLower == "" {
		rawLower = slug
	}
	if slug == "" {
		slug = rawLower
	}
	return rawLower, slug
}

func (h *Hub) collectDedupByNameLocked(rawLower, slug string, aliases []string) ([]SpawnReceipt, error) {
	rows, err := h.db.Query(
		"SELECT "+spawnDedupSelects+" FROM spawn_dedup WHERE LOWER(session_name) IN (?, ?) "+
			"ORDER BY CASE WHEN kind IN ('dedupe', 'message') THEN 0 ELSE 1 END, updated_at DESC",
		rawLower, slug,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var candidates []SpawnReceipt
	for rows.Next() {
		rec, sErr := scanSpawnReceipt(rows)
		if sErr != nil {
			return nil, sErr
		}
		recAliases := harnessAliasSet(rec.Harness)
		for _, a := range aliases {
			if slices.Contains(recAliases, a) {
				candidates = append(candidates, rec)
				break
			}
		}
	}
	return candidates, rows.Err()
}

// LookupSpawnDedupBySessionName returns an active confirmed or unexpired pending receipt matching harness and sessionName.
func (h *Hub) LookupSpawnDedupBySessionName(harness, sessionName string) (*SpawnReceipt, error) {
	rawLower, slug := normalizedSessionNameCandidates(sessionName)
	aliases := harnessAliasSet(harness)
	if rawLower == "" || len(aliases) == 0 {
		return nil, nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}

	candidates, err := h.collectDedupByNameLocked(rawLower, slug, aliases)
	if err != nil {
		return nil, err
	}

	for i := range candidates {
		rec := candidates[i]
		if rec.Pending {
			if isPendingExpired(&rec) {
				continue
			}
			return &rec, nil
		}
		closed, cErr := h.isReceiptSessionClosedLocked(rec.SessionID)
		if cErr != nil {
			return nil, cErr
		}
		if !closed {
			return &rec, nil
		}
	}
	return nil, nil
}

func (h *Hub) collectDedupKeysToPromoteLocked(rawLower, slug string, aliases []string) ([]string, error) {
	rows, err := h.db.Query(
		"SELECT key, harness FROM spawn_dedup WHERE LOWER(session_name) IN (?, ?) AND (kind IN ('dedupe_pending', 'message_pending') OR session_id = '')",
		rawLower, slug,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var key, recHarness string
		if sErr := rows.Scan(&key, &recHarness); sErr != nil {
			return nil, sErr
		}
		recAliases := harnessAliasSet(recHarness)
		for _, a := range aliases {
			if slices.Contains(recAliases, a) {
				keys = append(keys, key)
				break
			}
		}
	}
	return keys, rows.Err()
}

// ConfirmSpawnDedupBySessionName promotes pending or empty-session receipts matching (harness, sessionName) to confirmed.
func (h *Hub) ConfirmSpawnDedupBySessionName(harness, sessionName string, sess Session) error {
	rawLower, slug := normalizedSessionNameCandidates(sessionName)
	aliases := harnessAliasSet(harness)
	if rawLower == "" || len(aliases) == 0 || strings.TrimSpace(sess.SessionID) == "" {
		return nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}

	keysToPromote, err := h.collectDedupKeysToPromoteLocked(rawLower, slug, aliases)
	if err != nil {
		return err
	}
	if len(keysToPromote) == 0 {
		return nil
	}

	nowISO := registry.NowISO()
	tx, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, key := range keysToPromote {
		if _, err := tx.Exec(
			`UPDATE spawn_dedup SET
			   kind = REPLACE(kind, '_pending', ''),
			   session_id = ?,
			   target_device = ?,
			   backend = CASE WHEN ? != '' THEN ? ELSE backend END,
			   raw_id = CASE WHEN ? != '' THEN ? ELSE raw_id END,
			   updated_at = ?
			 WHERE key = ?`,
			sess.SessionID, sess.Device, sess.Backend, sess.Backend, sess.FullRawID, sess.FullRawID, nowISO, key,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FindLiveSessionsByName returns all non-closed sessions matching harness and sessionName ordered oldest-first.
func (h *Hub) FindLiveSessionsByName(harness, sessionName string) ([]Session, error) {
	rawLower, slug := normalizedSessionNameCandidates(sessionName)
	normHarness, ok := NormalizeProvider(harness)
	if !ok {
		normHarness = strings.ToLower(strings.TrimSpace(harness))
	}
	if rawLower == "" || normHarness == "" {
		return nil, nil
	}

	online := h.onlineDevicesMap()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}

	rows, err := h.db.Query(
		"SELECT "+sessionCols+" FROM sessions WHERE state != 'closed' AND harness = ? AND LOWER(name) IN (?, ?) ORDER BY started_at ASC, session_id ASC",
		normHarness, rawLower, slug,
	)
	if err != nil {
		return nil, err
	}
	rawRows, err := scanAllSessionRows(rows)
	if err != nil {
		return nil, err
	}
	nowUTC := time.Now().UTC().Truncate(time.Second)
	out := make([]Session, 0, len(rawRows))
	for i := range rawRows {
		out = append(out, rowToSessionForDevice(&rawRows[i], nowUTC, online[rawRows[i].device]))
	}
	return out, nil
}
