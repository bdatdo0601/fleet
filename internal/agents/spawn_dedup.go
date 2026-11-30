package agents

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// SpawnReceipt records a completed or active spawn keyed by dedupe_key or message_key.
type SpawnReceipt struct {
	SessionID    string `json:"session_id,omitempty"`
	TargetDevice string `json:"target_device"`
	Harness      string `json:"harness"`
	Backend      string `json:"backend,omitempty"`
	SessionName  string `json:"session_name"`
	RepoPath     string `json:"repo_path,omitempty"`
	RawID        string `json:"raw_id,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

const (
	spawnDedupPrefix  = "dedupe:"
	spawnMessagePfx   = "message:"
	spawnDedupSelects = "session_id, target_device, harness, backend, session_name, repo_path, raw_id, created_at, updated_at"
)

func (h *Hub) lookupSpawnReceiptLocked(dbKey string) (*SpawnReceipt, error) {
	var rec SpawnReceipt
	err := h.db.QueryRow(
		"SELECT "+spawnDedupSelects+" FROM spawn_dedup WHERE key = ?",
		dbKey,
	).Scan(
		&rec.SessionID,
		&rec.TargetDevice,
		&rec.Harness,
		&rec.Backend,
		&rec.SessionName,
		&rec.RepoPath,
		&rec.RawID,
		&rec.CreatedAt,
		&rec.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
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
		if rec != nil {
			return rec, nil
		}
	}

	if mk != "" {
		rec, err := h.lookupSpawnReceiptLocked(spawnMessagePfx + mk)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			if rec.SessionID != "" {
				var state string
				sErr := h.db.QueryRow("SELECT state FROM sessions WHERE session_id = ?", rec.SessionID).Scan(&state)
				if sErr == nil && state == "closed" {
					return nil, nil
				}
				if sErr != nil && !errors.Is(sErr, sql.ErrNoRows) {
					return nil, sErr
				}
			}
			return rec, nil
		}
	}

	return nil, nil
}

// RecordSpawnDedup persists spawn receipts for non-empty dedupeKey and/or messageKey.
func (h *Hub) RecordSpawnDedup(dedupeKey, messageKey string, rec SpawnReceipt) error {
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

	upsert := func(dbKey, kind string) error {
		_, err := tx.Exec(
			`INSERT INTO spawn_dedup(
			   key, kind, session_id, target_device, harness, backend, session_name, repo_path, raw_id, created_at, updated_at
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET
			   kind = excluded.kind,
			   session_id = CASE WHEN excluded.session_id != '' THEN excluded.session_id ELSE spawn_dedup.session_id END,
			   target_device = excluded.target_device,
			   harness = excluded.harness,
			   backend = excluded.backend,
			   session_name = excluded.session_name,
			   repo_path = excluded.repo_path,
			   raw_id = CASE WHEN excluded.raw_id != '' THEN excluded.raw_id ELSE spawn_dedup.raw_id END,
			   updated_at = excluded.updated_at`,
			dbKey, kind, rec.SessionID, rec.TargetDevice, rec.Harness, rec.Backend, rec.SessionName, rec.RepoPath, rec.RawID, nowISO, nowISO,
		)
		return err
	}

	if dk != "" {
		if err := upsert(spawnDedupPrefix+dk, "dedupe"); err != nil {
			return err
		}
	}
	if mk != "" {
		if err := upsert(spawnMessagePfx+mk, "message"); err != nil {
			return err
		}
	}

	return tx.Commit()
}
