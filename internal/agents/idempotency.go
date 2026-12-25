package agents

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// CheckRPCIdempotency returns a cached JSON response if key was already recorded for (method, targetSession).
func (h *Hub) CheckRPCIdempotency(key, method, targetSession string) ([]byte, bool, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return nil, false, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, false, err
	}
	var raw string
	err := h.db.QueryRow(
		"SELECT response_json FROM rpc_idempotency WHERE key = ? AND method = ? AND target_session = ?",
		k, strings.TrimSpace(method), strings.TrimSpace(targetSession),
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return []byte(raw), true, nil
}

// RecordRPCIdempotency stores a completed RPC JSON response keyed by caller idempotency_key.
func (h *Hub) RecordRPCIdempotency(key, method, targetSession string, respJSON []byte) error {
	k := strings.TrimSpace(key)
	if k == "" || len(respJSON) == 0 {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	_, err := h.db.Exec(
		`INSERT OR IGNORE INTO rpc_idempotency(key, method, target_session, response_json, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		k, strings.TrimSpace(method), strings.TrimSpace(targetSession), string(respJSON), registry.NowISO(),
	)
	return err
}
