package agents

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func (h *Hub) closeRowLocked(r *sessionRow, reason, nowISO string) (*StateTransition, []watchTrigger, error) {
	tx, err := h.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(
		"UPDATE sessions SET state = 'closed', close_reason = ?, pending_action_json = '', state_changed_at = ?, updated_at = ? WHERE session_id = ?",
		reason, nowISO, nowISO, r.sessionID,
	); err != nil {
		return nil, nil, err
	}
	eventID, err := h.appendEventLocked(tx, r.sessionID, EventStateUpdate, "state -> closed ("+reason+")", map[string]any{
		"old_state":    r.state,
		"new_state":    "closed",
		"close_reason": reason,
	}, nowISO)
	if err != nil {
		return nil, nil, err
	}
	tr := buildCloseTransition(r, reason, nowISO)
	tr.EventID = eventID
	trigs, err := h.dispatchWatchesLocked(tx, tr, nowISO)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &tr, trigs, nil
}

// TouchDeviceSessions refreshes liveness timestamps for a connected node and its reported live sessions.
func (h *Hub) TouchDeviceSessions(device string, rawIDs []string) error {
	cleanDevice := strings.TrimSpace(device)
	if cleanDevice == "" {
		return nil
	}
	nowISO := registry.NowISO()
	seen := make(map[string]bool, len(rawIDs))
	cleaned := make([]string, 0, len(rawIDs))
	for _, raw := range rawIDs {
		id := strings.TrimSpace(raw)
		if id != "" && !seen[id] {
			seen[id] = true
			cleaned = append(cleaned, id)
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return err
	}
	if _, err := h.db.Exec("UPDATE nodes SET online = 1, last_seen_at = ? WHERE device = ?", nowISO, cleanDevice); err != nil {
		return err
	}
	if len(cleaned) == 0 {
		return nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(cleaned)), ",")
	args := make([]any, 0, 2+len(cleaned)*2)
	args = append(args, nowISO, cleanDevice)
	for _, id := range cleaned {
		args = append(args, id)
	}
	for _, id := range cleaned {
		args = append(args, id)
	}
	_, err := h.db.Exec(
		"UPDATE sessions SET updated_at = ? WHERE device = ? AND state != 'closed' AND (full_raw_id IN ("+placeholders+") OR raw_id IN ("+placeholders+"))",
		args...,
	)
	return err
}

// MarkSessionClosed marks a session closed with reason and fires transition/watch callbacks.
func (h *Hub) MarkSessionClosed(sessionID, reason string) error {
	h.mu.Lock()
	if err := h.checkOpenLocked(); err != nil {
		h.mu.Unlock()
		return err
	}
	row, err := scanSessionRow(h.db.QueryRow("SELECT "+sessionCols+" FROM sessions WHERE session_id = ?", sessionID))
	if err != nil || row == nil || row.state == "closed" {
		h.mu.Unlock()
		return err
	}
	tr, trigs, err := h.closeRowLocked(row, cmp.Or(reason, "closed"), registry.NowISO())
	if err == nil {
		h.turnSubs.notify(sessionID)
		if tr != nil {
			h.broadcastTransitionLocked(*tr)
		}
	}
	onTr := h.onTransition
	onWatch := h.onWatchTriggered
	h.mu.Unlock()

	if err != nil {
		return err
	}
	if tr != nil && onTr != nil {
		onTr(*tr)
	}
	if onWatch != nil {
		for _, trig := range trigs {
			onWatch(trig.Watch, trig.Event)
		}
	}
	return nil
}

// RenameSession sets a custom friendly handle on target session.
func (h *Hub) RenameSession(callerDevice string, isAdmin bool, target, newName string) (string, string, error) {
	slug, err := validateSessionName(newName)
	if err != nil {
		return "", "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return "", "", err
	}
	row, err := h.resolveSessionRowLocked(target)
	if err != nil {
		return "", "", err
	}
	if !isAdmin && row.device != callerDevice {
		return "", "", newAgentErr("session belongs to another device", 403)
	}
	if _, err := h.db.Exec(
		"UPDATE sessions SET name = ?, custom_name = 1, updated_at = ? WHERE session_id = ?",
		slug, registry.NowISO(), row.sessionID,
	); err != nil {
		return "", "", err
	}
	return row.sessionID, slug, nil
}

// WaitForNextTurnDigest blocks until sessionID advances past afterTurnCount with a new TurnDigest,
// enters a waiting/closed state, or timeout elapses.
func (h *Hub) WaitForNextTurnDigest(ctx context.Context, sessionID string, afterTurnCount int, timeout time.Duration) (Session, bool, error) {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	deadline := time.Now().Add(timeout)

	online := h.onlineDevicesMap()
	h.mu.Lock()
	ch := h.turnSubs.subscribe(sessionID)
	defer func() {
		h.turnSubs.unsubscribe(sessionID, ch)
		h.mu.Unlock()
	}()

	for {
		if h.closed || h.db == nil {
			return Session{}, true, ErrHubClosed
		}
		row, err := scanSessionRow(h.db.QueryRow("SELECT "+sessionCols+" FROM sessions WHERE session_id = ?", sessionID))
		if err != nil {
			return Session{}, false, err
		}
		if row == nil {
			return Session{}, false, newAgentErr("session not found: "+sessionID, 404)
		}
		sess := rowToSessionForDevice(row, time.Now().UTC().Truncate(time.Second), online[row.device])
		if sess.TurnCount > afterTurnCount && sess.State == "idle" && sess.LastDigest != nil {
			return sess, false, nil
		}
		if sess.State == "closed" || IsWaitingState(sess.State) {
			return sess, false, nil
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return sess, true, nil
		}
		done := h.doneCh
		onlineFn := h.onlineDevicesFn
		h.mu.Unlock()
		timer := time.NewTimer(rem)
		var ctxErr error
		select {
		case <-ch:
		case <-timer.C:
		case <-done:
		case <-ctx.Done():
			ctxErr = ctx.Err()
		}
		timer.Stop()
		if onlineFn != nil {
			online = onlineFn()
		}
		h.mu.Lock()
		if ctxErr != nil {
			return Session{}, false, ctxErr
		}
	}
}

// SweepStaleSessions transitions sessions whose TTL elapsed without node updates to closed and fires watchers.
func (h *Hub) SweepStaleSessions(now time.Time) {
	nowUTC := now.UTC().Truncate(time.Second)
	nowISO := nowUTC.Format("2006-01-02T15:04:05+00:00")

	h.mu.Lock()
	onlineFn := h.onlineDevicesFn
	h.mu.Unlock()

	var online map[string]bool
	if onlineFn != nil {
		online = onlineFn()
	}

	h.mu.Lock()
	if err := h.checkOpenLocked(); err != nil {
		h.mu.Unlock()
		return
	}
	rows, err := h.db.Query("SELECT " + sessionCols + " FROM sessions WHERE state != 'closed'")
	if err != nil {
		h.mu.Unlock()
		return
	}
	allRows, err := scanAllSessionRows(rows)
	if err != nil {
		h.mu.Unlock()
		return
	}
	var transitions []StateTransition
	var allTriggers []watchTrigger
	for i := range allRows {
		r := &allRows[i]
		age := max(int(nowUTC.Sub(parseTS(r.updatedAt)).Seconds()), 0)
		if isLiveRowForDevice(r.state, age, online[r.device]) {
			continue
		}
		tr, trigs, cErr := h.closeRowLocked(r, closeReasonStale, nowISO)
		if cErr == nil && tr != nil {
			tr.StaleSweep = true
			transitions = append(transitions, *tr)
			allTriggers = append(allTriggers, trigs...)
			h.turnSubs.notify(r.sessionID)
		}
	}
	onTr := h.onTransition
	onWatch := h.onWatchTriggered
	for _, tr := range transitions {
		h.broadcastTransitionLocked(tr)
	}
	h.mu.Unlock()

	if onTr != nil {
		for _, tr := range transitions {
			onTr(tr)
		}
	}
	if onWatch != nil {
		for _, trig := range allTriggers {
			onWatch(trig.Watch, trig.Event)
		}
	}
}

// PeerSummaries returns a compact projection of all non-closed sessions for node hook awareness.
func (h *Hub) PeerSummaries() []PeerSummary {
	if h == nil {
		return nil
	}
	sessions, err := h.ListSessions("", "", "", "", false)
	if err != nil {
		return nil
	}
	out := make([]PeerSummary, 0, len(sessions))
	for _, s := range sessions {
		if strings.EqualFold(s.State, "closed") {
			continue
		}
		out = append(out, PeerSummary{
			SessionID:   s.SessionID,
			Device:      s.Device,
			Harness:     s.Harness,
			Backend:     s.Backend,
			Name:        s.Name,
			Title:       s.Title,
			Repo:        s.Repo,
			Branch:      s.Branch,
			CWD:         s.CWD,
			State:       s.State,
			Summary:     s.Summary,
			CanFollowUp: s.Capabilities.FollowUpIdle.OK || s.Capabilities.QueueWhileBusy.OK,
		})
	}
	return out
}
