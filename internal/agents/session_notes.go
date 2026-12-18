package agents

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

func (h *Hub) listNotesLocked(sessionID string, limit int) ([]SessionNote, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := h.db.Query(
		"SELECT id, session_id, author, body, created_at FROM session_notes WHERE session_id = ? ORDER BY id DESC LIMIT ?",
		sessionID, min(limit, 200),
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []SessionNote{}
	for rows.Next() {
		var n SessionNote
		if err := rows.Scan(&n.ID, &n.SessionID, &n.Author, &n.Body, &n.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

// ListSessionNotes returns shared notes attached to target session.
func (h *Hub) ListSessionNotes(target string, limit int) (Session, []SessionNote, error) {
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
	notes, err := h.listNotesLocked(row.sessionID, limit)
	if err != nil {
		return Session{}, nil, err
	}
	return rowToSessionForDevice(row, time.Now().UTC().Truncate(time.Second), online[row.device]), notes, nil
}

// AddSessionNote appends a shared note to target session without waking it.
func (h *Hub) AddSessionNote(target, author, body string) (SessionNote, error) {
	text := strings.TrimSpace(body)
	if text == "" {
		return SessionNote{}, newAgentErr("note body is required", 400)
	}
	if len(text) > 32*1024 {
		return SessionNote{}, newAgentErr("note too large (max 32 KB)", 413)
	}
	note, triggers, onWatch, err := h.addSessionNoteTx(target, author, text)
	if err != nil {
		return SessionNote{}, err
	}
	if onWatch != nil {
		for _, trig := range triggers {
			onWatch(trig.Watch, trig.Event)
		}
	}
	return note, nil
}

func (h *Hub) addSessionNoteTx(target, author, text string) (SessionNote, []watchTrigger, func(Watch, StateTransition), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return SessionNote{}, nil, nil, err
	}
	row, err := h.resolveSessionRowLocked(target)
	if err != nil {
		return SessionNote{}, nil, nil, err
	}
	nowISO := registry.NowISO()
	cleanAuthor := cmp.Or(strings.TrimSpace(author), "fleet")
	tx, err := h.db.Begin()
	if err != nil {
		return SessionNote{}, nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(
		"INSERT INTO session_notes(session_id, author, body, created_at) VALUES (?, ?, ?, ?)",
		row.sessionID, cleanAuthor, text, nowISO,
	)
	if err != nil {
		return SessionNote{}, nil, nil, err
	}
	id, _ := res.LastInsertId()
	noteEventID, err := h.appendEventLocked(tx, row.sessionID, EventNoteUpdate, cleanAuthor+": "+TruncateRunes(text, 200), map[string]any{
		"note_id": id,
		"author":  cleanAuthor,
	}, nowISO)
	if err != nil {
		return SessionNote{}, nil, nil, err
	}
	var triggers []watchTrigger
	var noteTr *StateTransition
	if !strings.HasPrefix(strings.ToLower(cleanAuthor), "assistant:") {
		tr := StateTransition{
			SessionID:     row.sessionID,
			Device:        row.device,
			Harness:       row.harness,
			Backend:       row.backend,
			Name:          row.name,
			Title:         row.title,
			Repo:          row.repo,
			Branch:        row.branch,
			CWD:           row.cwd,
			OldState:      row.state,
			NewState:      "note",
			StateChanged:  false,
			Summary:       cleanAuthor + ": " + TruncateRunes(text, 200),
			LastAssistant: text,
			GitRemoteURL:  row.gitRemoteURL,
			ExternalLinks: unmarshalSessionExternalLinksJSON(row.externalLinksJSON),
			ChangedAt:     nowISO,
			EventID:       noteEventID,
		}
		triggers, err = h.dispatchWatchesLocked(tx, tr, nowISO)
		if err != nil {
			return SessionNote{}, nil, nil, err
		}
		noteTr = &tr
	}
	if err := tx.Commit(); err != nil {
		return SessionNote{}, nil, nil, err
	}
	if noteTr != nil {
		h.broadcastTransitionLocked(*noteTr)
	}
	return SessionNote{
		ID:        id,
		SessionID: row.sessionID,
		Author:    cleanAuthor,
		Body:      text,
		CreatedAt: nowISO,
	}, triggers, h.onWatchTriggered, nil
}

// RecordSessionHandoff persists a handoff note and ACP event on target session and resolves/binds any matching assistant watch.
func (h *Hub) RecordSessionHandoff(target, status, message, nextStep string) (Session, SessionNote, *Watch, error) {
	text := strings.TrimSpace(message)
	if text == "" {
		return Session{}, SessionNote{}, nil, newAgentErr("handoff message is required", 400)
	}
	if len(text) > 16*1024 {
		return Session{}, SessionNote{}, nil, newAgentErr("handoff message too large (max 16 KB)", 413)
	}
	cleanNext := strings.TrimSpace(nextStep)
	cleanStatus := cmp.Or(strings.TrimSpace(status), "ready")
	online := h.onlineDevicesMap()

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return Session{}, SessionNote{}, nil, err
	}
	row, err := h.resolveSessionRowLocked(target)
	if err != nil {
		return Session{}, SessionNote{}, nil, err
	}
	nowISO := registry.NowISO()
	tx, err := h.db.Begin()
	if err != nil {
		return Session{}, SessionNote{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	matchedWatch, err := h.findAssistantWatchLocked(tx, row, nowISO)
	if err != nil {
		return Session{}, SessionNote{}, nil, err
	}
	noteBody := fmt.Sprintf("[handoff:%s] %s", cleanStatus, text)
	if cleanNext != "" {
		noteBody += "\nNext step: " + cleanNext
	}
	cleanAuthor := "handoff:" + cmp.Or(row.harness, "session")
	res, err := tx.Exec(
		"INSERT INTO session_notes(session_id, author, body, created_at) VALUES (?, ?, ?, ?)",
		row.sessionID, cleanAuthor, noteBody, nowISO,
	)
	if err != nil {
		return Session{}, SessionNote{}, nil, err
	}
	noteID, _ := res.LastInsertId()
	watchID := ""
	if matchedWatch != nil {
		watchID = matchedWatch.ID
	}
	evPayload := map[string]any{
		"note_id":   noteID,
		"status":    cleanStatus,
		"next_step": cleanNext,
		"watch_id":  watchID,
	}
	summary := fmt.Sprintf("[%s] %s", cleanStatus, TruncateRunes(text, 200))
	if _, err := h.appendEventLocked(tx, row.sessionID, EventHandoff, summary, evPayload, nowISO); err != nil {
		return Session{}, SessionNote{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return Session{}, SessionNote{}, nil, err
	}
	sess := rowToSessionForDevice(row, time.Now().UTC().Truncate(time.Second), online[row.device])
	note := SessionNote{
		ID:        noteID,
		SessionID: row.sessionID,
		Author:    cleanAuthor,
		Body:      noteBody,
		CreatedAt: nowISO,
	}
	return sess, note, matchedWatch, nil
}

// RecordSessionFollowUp persists an audit event when a follow-up message is delivered to a session.
func (h *Hub) RecordSessionFollowUp(sessionID, from, message, mode, via string) (SessionEvent, error) {
	cleanMsg := strings.TrimSpace(message)
	cleanFrom := strings.TrimSpace(from)
	cleanMode := strings.TrimSpace(mode)
	cleanVia := strings.TrimSpace(via)

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return SessionEvent{}, err
	}
	row, err := h.resolveSessionRowLocked(sessionID)
	if err != nil {
		return SessionEvent{}, err
	}
	nowISO := registry.NowISO()
	tx, err := h.db.Begin()
	if err != nil {
		return SessionEvent{}, err
	}
	defer func() { _ = tx.Rollback() }()

	channel := cmp.Or(cleanVia, cleanMode, EventFollowUp)
	var summary string
	if cleanFrom != "" {
		summary = fmt.Sprintf("from %s (%s): %s", cleanFrom, channel, TruncateRunes(cleanMsg, 200))
	} else {
		summary = fmt.Sprintf("(%s): %s", channel, TruncateRunes(cleanMsg, 200))
	}
	summary = TruncateRunes(strings.TrimSpace(summary), 500)
	payload := map[string]any{
		"from":    cleanFrom,
		"mode":    cleanMode,
		"via":     cleanVia,
		"preview": TruncateRunes(cleanMsg, 400),
	}
	id, err := h.appendEventLocked(tx, row.sessionID, EventFollowUp, summary, payload, nowISO)
	if err != nil {
		return SessionEvent{}, err
	}
	if err := tx.Commit(); err != nil {
		return SessionEvent{}, err
	}
	return SessionEvent{
		ID:        id,
		SessionID: row.sessionID,
		Kind:      EventFollowUp,
		Summary:   summary,
		Payload:   payload,
		CreatedAt: nowISO,
	}, nil
}
