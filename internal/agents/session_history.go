package agents

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

func matchesSessionFilters(s Session, device, repo, harness, state string, includeClosed bool) bool {
	if !includeClosed && state != "closed" && !s.Live {
		return false
	}
	if device != "" && s.Device != device {
		return false
	}
	if repo != "" && s.Repo != repo {
		return false
	}
	if harness != "" && s.Harness != harness {
		return false
	}
	if state == "waiting" {
		return IsWaitingState(s.State)
	}
	return state == "" || s.State == state
}

// ListSessions returns sessions matching optional filters, sorted by waiting/working/idle/closed then updated_at desc.
func (h *Hub) ListSessions(device, repo, harness, state string, includeClosed bool) ([]Session, error) {
	if harness != "" {
		if norm, ok := NormalizeProvider(harness); ok {
			harness = norm
		}
	}
	if state == "exited" {
		state = "closed"
	}
	if state != "" && !IsValidStateFilter(state) {
		return nil, newAgentErr(fmt.Sprintf("unknown state filter %q", state), 400)
	}

	online := h.onlineDevicesMap()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	rows, err := h.db.Query("SELECT " + sessionCols + " FROM sessions ORDER BY updated_at DESC")
	if err != nil {
		return nil, err
	}
	allRows, err := scanAllSessionRows(rows)
	if err != nil {
		return nil, err
	}
	nowUTC := time.Now().UTC().Truncate(time.Second)
	out := []Session{}
	for i := range allRows {
		s := rowToSessionForDevice(&allRows[i], nowUTC, online[allRows[i].device])
		if matchesSessionFilters(s, device, repo, harness, state, includeClosed) {
			out = append(out, s)
		}
	}
	return out, nil
}

// GetSession resolves target and returns its Session summary.
func (h *Hub) GetSession(target string) (Session, error) {
	online := h.onlineDevicesMap()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return Session{}, err
	}
	row, err := h.resolveSessionRowLocked(target)
	if err != nil {
		return Session{}, err
	}
	return rowToSessionForDevice(row, time.Now().UTC().Truncate(time.Second), online[row.device]), nil
}

// GetSessionDetail resolves target and returns SessionDetail including artifacts, shared notes, and recent events.
func (h *Hub) GetSessionDetail(target string, eventLimit int) (SessionDetail, error) {
	if eventLimit <= 0 {
		eventLimit = 30
	}
	online := h.onlineDevicesMap()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return SessionDetail{}, err
	}
	row, err := h.resolveSessionRowLocked(target)
	if err != nil {
		return SessionDetail{}, err
	}
	sess := rowToSessionForDevice(row, time.Now().UTC().Truncate(time.Second), online[row.device])
	artifacts, err := h.listArtifactsLocked(row.sessionID)
	if err != nil {
		return SessionDetail{}, err
	}
	notes, err := h.listNotesLocked(row.sessionID, 50)
	if err != nil {
		return SessionDetail{}, err
	}
	evts, err := h.listEventsLocked(row.sessionID, nil, eventLimit)
	if err != nil {
		return SessionDetail{}, err
	}
	annotateRecoveredToolErrors(sess, evts)
	return SessionDetail{
		Session:   sess,
		Artifacts: artifacts,
		Notes:     notes,
		Events:    evts,
	}, nil
}

func (h *Hub) listArtifactsLocked(sessionID string) ([]ArtifactInfo, error) {
	rows, err := h.db.Query(
		"SELECT path, kind, title, size_bytes, sha256, updated_at FROM session_artifacts WHERE session_id = ? ORDER BY kind ASC, path ASC",
		sessionID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ArtifactInfo{}
	for rows.Next() {
		var a ArtifactInfo
		if err := rows.Scan(&a.Path, &a.Kind, &a.Title, &a.SizeBytes, &a.SHA256, &a.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListSessionArtifacts returns the indexed artifact manifest for target session.
func (h *Hub) ListSessionArtifacts(target string) (Session, []ArtifactInfo, error) {
	online := h.onlineDevicesMap()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return Session{}, nil, err
	}
	row, err := h.resolveSessionRowLocked(target)
	if err != nil {
		return Session{}, nil, err
	}
	arts, err := h.listArtifactsLocked(row.sessionID)
	if err != nil {
		return Session{}, nil, err
	}
	return rowToSessionForDevice(row, time.Now().UTC().Truncate(time.Second), online[row.device]), arts, nil
}

func (h *Hub) listEventsLocked(sessionID string, kinds []string, limit int) ([]SessionEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, maxEventsPerSession)
	cleanKinds := make([]string, 0, len(kinds))
	for _, k := range kinds {
		if c := strings.ToLower(strings.TrimSpace(k)); c != "" {
			cleanKinds = append(cleanKinds, c)
		}
	}
	var rows *sql.Rows
	var err error
	if len(cleanKinds) == 0 {
		rows, err = h.db.Query(
			"SELECT id, session_id, kind, summary, payload_json, created_at FROM session_events WHERE session_id = ? ORDER BY id DESC LIMIT ?",
			sessionID, limit,
		)
	} else {
		placeholders := strings.Repeat("?,", len(cleanKinds))
		placeholders = strings.TrimRight(placeholders, ",")
		args := make([]any, 0, len(cleanKinds)+2)
		args = append(args, sessionID)
		for _, k := range cleanKinds {
			args = append(args, k)
		}
		args = append(args, limit)
		rows, err = h.db.Query(
			"SELECT id, session_id, kind, summary, payload_json, created_at FROM session_events WHERE session_id = ? AND kind IN ("+placeholders+") ORDER BY id DESC LIMIT ?",
			args...,
		)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []SessionEvent{}
	for rows.Next() {
		var e SessionEvent
		var payloadRaw string
		if err := rows.Scan(&e.ID, &e.SessionID, &e.Kind, &e.Summary, &payloadRaw, &e.CreatedAt); err != nil {
			return nil, err
		}
		if payloadRaw != "" && payloadRaw != "{}" {
			_ = json.Unmarshal([]byte(payloadRaw), &e.Payload)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

func annotateRecoveredToolErrors(sess Session, evts []SessionEvent) {
	if sess.TurnCount <= 0 {
		return
	}
	for i := range evts {
		if evts[i].Kind != EventToolError {
			continue
		}
		recovered := false
		if evts[i].Payload != nil {
			switch tn := evts[i].Payload["turn_number"].(type) {
			case float64:
				recovered = int(tn) > 0 && int(tn) <= sess.TurnCount
			case int:
				recovered = tn > 0 && tn <= sess.TurnCount
			case int64:
				recovered = int(tn) > 0 && int(tn) <= sess.TurnCount
			}
		}
		if !recovered && (evts[i].Payload == nil || evts[i].Payload["turn_number"] == nil) {
			if sess.LastDigest != nil && sess.LastDigest.CompletedAt != "" && evts[i].CreatedAt != "" {
				recovered = evts[i].CreatedAt <= sess.LastDigest.CompletedAt
			}
		}
		if recovered {
			if evts[i].Payload == nil {
				evts[i].Payload = map[string]any{}
			}
			evts[i].Payload["recovered_in_completed_turn"] = true
		}
	}
}

// ListSessionEvents returns filtered ACP v2-shaped events for target session.
func (h *Hub) ListSessionEvents(target string, kinds []string, limit int) (Session, []SessionEvent, error) {
	online := h.onlineDevicesMap()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return Session{}, nil, err
	}
	row, err := h.resolveSessionRowLocked(target)
	if err != nil {
		return Session{}, nil, err
	}
	evts, err := h.listEventsLocked(row.sessionID, kinds, limit)
	if err != nil {
		return Session{}, nil, err
	}
	sess := rowToSessionForDevice(row, time.Now().UTC().Truncate(time.Second), online[row.device])
	annotateRecoveredToolErrors(sess, evts)
	return sess, evts, nil
}
