package agents

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// EnqueuePeerInbox persists an unread peer_inbox notification for targetDevice in agents.db
// so it survives Mac sleep, WS disconnects, and node restarts until acknowledged via peer_inbox_ack.
func (h *Hub) EnqueuePeerInbox(targetDevice string, item PeerInboxItem) (PeerInboxItem, error) {
	dev := strings.TrimSpace(targetDevice)
	targetSess := strings.TrimSpace(item.TargetSession)
	if dev == "" || targetSess == "" {
		return PeerInboxItem{}, newAgentErr("peer_inbox target device and session are required", 400)
	}
	nowISO := cmp.Or(strings.TrimSpace(item.CreatedAt), registry.NowISO())
	id := strings.TrimSpace(item.ID)
	if id == "" {
		id = fmt.Sprintf("inbox-%d", time.Now().UTC().UnixNano())
	}
	kind := cmp.Or(strings.TrimSpace(item.Kind), "watch")

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return PeerInboxItem{}, err
	}
	if _, err := h.db.Exec(
		`INSERT OR REPLACE INTO peer_inbox(id, target_device, target_session, from_session, kind, title, body, created_at, acked_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, '')`,
		id, dev, targetSess, strings.TrimSpace(item.From), kind,
		TruncateRunes(strings.TrimSpace(item.Title), 200),
		TruncateRunes(strings.TrimSpace(item.Body), 4000),
		nowISO,
	); err != nil {
		return PeerInboxItem{}, err
	}
	return PeerInboxItem{
		ID:            id,
		From:          strings.TrimSpace(item.From),
		TargetSession: targetSess,
		Kind:          kind,
		Title:         TruncateRunes(strings.TrimSpace(item.Title), 200),
		Body:          TruncateRunes(strings.TrimSpace(item.Body), 4000),
		CreatedAt:     nowISO,
	}, nil
}

// ListUnreadPeerInbox returns unacknowledged peer_inbox items for device in insertion order.
func (h *Hub) ListUnreadPeerInbox(device string) ([]PeerInboxItem, error) {
	dev := strings.TrimSpace(device)
	if dev == "" {
		return nil, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	rows, err := h.db.Query(
		`SELECT id, from_session, target_session, kind, title, body, created_at
		 FROM peer_inbox
		 WHERE target_device = ? AND acked_at = ''
		 ORDER BY seq ASC
		 LIMIT 128`,
		dev,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PeerInboxItem
	for rows.Next() {
		var it PeerInboxItem
		if err := rows.Scan(&it.ID, &it.From, &it.TargetSession, &it.Kind, &it.Title, &it.Body, &it.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// AckPeerInbox marks the listed peer_inbox item IDs as acknowledged for device.
func (h *Hub) AckPeerInbox(device string, ids []string) error {
	dev := strings.TrimSpace(device)
	if dev == "" || len(ids) == 0 {
		return nil
	}
	clean := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, raw := range ids {
		if id := strings.TrimSpace(raw); id != "" && !seen[id] {
			seen[id] = true
			clean = append(clean, id)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	nowISO := registry.NowISO()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(clean)), ",")
	args := make([]any, 0, 2+len(clean))
	args = append(args, nowISO, dev)
	for _, id := range clean {
		args = append(args, id)
	}
	_, err := h.db.Exec(
		"UPDATE peer_inbox SET acked_at = ? WHERE target_device = ? AND acked_at = '' AND id IN ("+placeholders+")",
		args...,
	)
	return err
}
