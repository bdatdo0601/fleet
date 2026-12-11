package agents

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

type sessionRow struct {
	sessionID         string
	device            string
	harness           string
	backend           string
	rawID             string
	fullRawID         string
	pid               *int
	cwd               string
	repo              string
	branch            string
	state             string
	stopReason        string
	closeReason       string
	stateChangedAt    string
	pendingActionJSON string
	capabilitiesJSON  string
	title             string
	name              string
	customName        int
	summary           string
	gitStatus         string
	gitDiffStat       string
	transcriptPath    string
	liveProgressJSON  string
	lastDigestJSON    string
	turnCount         int
	remoteURL         string
	rexSession        string
	rexBlock          string
	tmuxPane          string
	startedAt         string
	updatedAt         string
}

const sessionCols = "session_id, device, harness, backend, raw_id, full_raw_id, pid, cwd, repo, branch, " +
	"state, stop_reason, close_reason, state_changed_at, pending_action_json, capabilities_json, " +
	"title, name, custom_name, summary, git_status, git_diff_stat, transcript_path, live_progress_json, last_digest_json, " +
	"turn_count, remote_url, rex_session, rex_block, tmux_pane, started_at, updated_at"

func scanSessionRow(scanner interface{ Scan(...any) error }) (*sessionRow, error) {
	var r sessionRow
	err := scanner.Scan(
		&r.sessionID, &r.device, &r.harness, &r.backend, &r.rawID, &r.fullRawID,
		&r.pid, &r.cwd, &r.repo, &r.branch, &r.state, &r.stopReason, &r.closeReason,
		&r.stateChangedAt, &r.pendingActionJSON, &r.capabilitiesJSON,
		&r.title, &r.name, &r.customName, &r.summary, &r.gitStatus, &r.gitDiffStat,
		&r.transcriptPath, &r.liveProgressJSON, &r.lastDigestJSON, &r.turnCount,
		&r.remoteURL, &r.rexSession, &r.rexBlock, &r.tmuxPane, &r.startedAt, &r.updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func scanAllSessionRows(rows *sql.Rows) ([]sessionRow, error) {
	defer func() { _ = rows.Close() }()
	var out []sessionRow
	for rows.Next() {
		r, err := scanSessionRow(rows)
		if err != nil {
			return nil, err
		}
		if r != nil {
			out = append(out, *r)
		}
	}
	return out, rows.Err()
}

func parseTS(iso string) time.Time {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func normalizePendingAction(action map[string]string) map[string]string {
	if len(action) == 0 {
		return nil
	}
	limits := []struct {
		key    string
		maxLen int
	}{
		{"kind", 32},
		{"tool", 120},
		{"detail", 1000},
		{"event", 64},
		{"action_id", 128},
		{"options", 1000},
		{"source", 32},
		{"risk", 16},
	}
	cleaned := map[string]string{}
	for _, spec := range limits {
		if raw, ok := action[spec.key]; ok {
			if text := TruncateRunes(strings.TrimSpace(raw), spec.maxLen); text != "" {
				cleaned[spec.key] = text
			}
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	return cleaned
}

func parsePendingAction(raw string) map[string]string {
	if raw == "" {
		return nil
	}
	var obj map[string]string
	if json.Unmarshal([]byte(raw), &obj) != nil || len(obj) == 0 {
		return nil
	}
	return obj
}

func parseCapabilities(raw, harness, backend string) EffectiveCapabilities {
	var c EffectiveCapabilities
	if raw != "" && json.Unmarshal([]byte(raw), &c) == nil && (c.RemoteUI != "" || c.ReadArtifacts.OK || c.FollowUpIdle.Code != "" || c.FollowUpIdle.OK) {
		return c
	}
	return ComputeEffectiveCapabilities(ProfileFor(harness, backend), false, "")
}

func parseDigest(raw string) *TurnDigest {
	if raw == "" {
		return nil
	}
	var d TurnDigest
	if json.Unmarshal([]byte(raw), &d) != nil {
		return nil
	}
	return &d
}

func parseLiveProgress(raw string) *LiveProgress {
	if raw == "" {
		return nil
	}
	var lp LiveProgress
	if json.Unmarshal([]byte(raw), &lp) != nil {
		return nil
	}
	return &lp
}

// closeReasonStale marks rows the hub closed because their node stopped refreshing them.
const closeReasonStale = "stale_timeout"

func isLiveRow(state string, age int) bool {
	if state == "closed" || state == "exited" {
		return false
	}
	limit := paths.AgentActiveSeconds
	switch {
	case IsWaitingState(state) || state == "waiting_process":
		limit = paths.AgentWaitingActiveSeconds
	case state == "idle":
		limit = paths.AgentIdleActiveSeconds
	}
	return age <= limit
}

func isLiveRowForDevice(state string, age int, deviceOnline bool) bool {
	if state == "closed" || state == "exited" {
		return false
	}
	if deviceOnline {
		return age <= paths.AgentOnlineActiveSeconds
	}
	return isLiveRow(state, age)
}

func rowToSessionForDevice(r *sessionRow, now time.Time, deviceOnline bool) Session {
	updated := parseTS(r.updatedAt)
	age := max(int(now.Sub(updated).Seconds()), 0)
	live := isLiveRowForDevice(r.state, age, deviceOnline)
	stateChangedAt := cmp.Or(r.stateChangedAt, r.updatedAt)
	stateAge := max(int(now.Sub(parseTS(stateChangedAt)).Seconds()), 0)
	var pendingAction map[string]string
	var waitingSecs *int
	if IsWaitingState(r.state) || r.state == "waiting_process" {
		pendingAction = parsePendingAction(r.pendingActionJSON)
		ws := stateAge
		waitingSecs = &ws
	}
	return Session{
		SessionID:       r.sessionID,
		Device:          r.device,
		Harness:         r.harness,
		Backend:         r.backend,
		FullRawID:       r.fullRawID,
		PID:             r.pid,
		CWD:             r.cwd,
		Repo:            r.repo,
		Branch:          r.branch,
		State:           r.state,
		StopReason:      r.stopReason,
		CloseReason:     r.closeReason,
		StateChangedAt:  stateChangedAt,
		StateAgeSeconds: stateAge,
		WaitingSeconds:  waitingSecs,
		PendingAction:   pendingAction,
		Capabilities:    parseCapabilities(r.capabilitiesJSON, r.harness, r.backend),
		Live:            live,
		AgeSeconds:      age,
		Title:           r.title,
		Name:            r.name,
		Summary:         r.summary,
		GitStatus:       r.gitStatus,
		GitDiffStat:     r.gitDiffStat,
		TranscriptPath:  r.transcriptPath,
		LiveProgress:    parseLiveProgress(r.liveProgressJSON),
		LastDigest:      parseDigest(r.lastDigestJSON),
		TurnCount:       r.turnCount,
		RemoteURL:       r.remoteURL,
		RexSession:      r.rexSession,
		RexBlock:        r.rexBlock,
		TmuxPane:        r.tmuxPane,
		StartedAt:       r.startedAt,
		UpdatedAt:       r.updatedAt,
	}
}

func sanitizeRemoteURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 512 {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || strings.TrimSpace(u.Host) == "" {
		return ""
	}
	return u.String()
}

func normalizeState(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "exited" {
		return "closed"
	}
	if IsValidState(s) {
		return s
	}
	return "working"
}

func summarizeDigest(d *TurnDigest) string {
	if d == nil {
		return ""
	}
	if txt := strings.TrimSpace(d.FinalAssistant); txt != "" {
		firstLine, _, _ := strings.Cut(txt, "\n")
		return TruncateRunes(strings.TrimSpace(firstLine), 160)
	}
	if txt := strings.TrimSpace(d.UserPrompt); txt != "" {
		return TruncateRunes(txt, 160)
	}
	return ""
}

func (h *Hub) upsertArtifactsLocked(tx *sql.Tx, sessionID string, artifacts []ArtifactInfo) error {
	if artifacts == nil {
		return nil
	}
	if _, err := tx.Exec("DELETE FROM session_artifacts WHERE session_id = ?", sessionID); err != nil {
		return err
	}
	nowISO := registry.NowISO()
	for _, a := range artifacts {
		if strings.TrimSpace(a.Path) == "" {
			continue
		}
		if _, err := tx.Exec(
			`INSERT INTO session_artifacts(session_id, path, kind, title, size_bytes, sha256, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			sessionID, a.Path, cmp.Or(a.Kind, "artifact"), TruncateRunes(a.Title, 160),
			a.SizeBytes, a.SHA256, cmp.Or(a.UpdatedAt, nowISO),
		); err != nil {
			return err
		}
	}
	return nil
}

// appendEventLocked inserts a session event and returns its row id (0 when kind is empty).
func (h *Hub) appendEventLocked(tx *sql.Tx, sessionID, kind, summary string, payload map[string]any, nowISO string) (int64, error) {
	if kind == "" {
		return 0, nil
	}
	payloadJSON := "{}"
	if len(payload) > 0 {
		if b, err := json.Marshal(payload); err == nil {
			payloadJSON = string(b)
		}
	}
	res, err := tx.Exec(
		"INSERT INTO session_events(session_id, kind, summary, payload_json, created_at) VALUES (?, ?, ?, ?, ?)",
		sessionID, kind, TruncateRunes(strings.TrimSpace(summary), 500), payloadJSON, nowISO,
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(
		`DELETE FROM session_events WHERE session_id = ? AND id NOT IN (
		   SELECT id FROM session_events WHERE session_id = ? ORDER BY id DESC LIMIT ?
		 )`,
		sessionID, sessionID, maxEventsPerSession,
	)
	return id, err
}

func buildEventSummary(push NodeEventPush, sess Session) string {
	if s := strings.TrimSpace(push.Summary); s != "" {
		return s
	}
	switch push.EventKind {
	case EventStateUpdate:
		if sess.CloseReason != "" {
			return fmt.Sprintf("state -> %s (%s)", sess.State, sess.CloseReason)
		}
		return fmt.Sprintf("state -> %s", sess.State)
	case EventTurnDigest:
		return cmp.Or(summarizeDigest(sess.LastDigest), fmt.Sprintf("turn %d completed", sess.TurnCount))
	default:
		return push.EventKind
	}
}

func applyExistingSessionRow(row *sessionRow, existing *sessionRow, state string) (prevState, prevPending, prevChangedAt string) {
	if existing == nil {
		return "", "", row.stateChangedAt
	}
	row.cwd = cmp.Or(row.cwd, existing.cwd)
	row.repo = cmp.Or(row.repo, existing.repo)
	row.branch = cmp.Or(row.branch, existing.branch)
	row.backend = cmp.Or(row.backend, existing.backend)
	row.transcriptPath = cmp.Or(row.transcriptPath, existing.transcriptPath)
	row.gitStatus = cmp.Or(row.gitStatus, existing.gitStatus)
	row.gitDiffStat = cmp.Or(row.gitDiffStat, existing.gitDiffStat)
	row.stopReason = cmp.Or(row.stopReason, existing.stopReason)
	row.remoteURL = cmp.Or(row.remoteURL, existing.remoteURL)
	row.rexSession = cmp.Or(row.rexSession, existing.rexSession)
	row.rexBlock = cmp.Or(row.rexBlock, existing.rexBlock)
	row.tmuxPane = cmp.Or(row.tmuxPane, existing.tmuxPane)
	if state == "closed" {
		row.closeReason = cmp.Or(row.closeReason, existing.closeReason)
	} else {
		row.closeReason = ""
	}
	if row.pid == nil {
		row.pid = existing.pid
	}
	row.startedAt = existing.startedAt
	row.summary = existing.summary
	row.liveProgressJSON = existing.liveProgressJSON
	row.lastDigestJSON = existing.lastDigestJSON
	row.turnCount = existing.turnCount
	return existing.state, existing.pendingActionJSON, existing.stateChangedAt
}

func resolveSnapshotCapabilities(snap SessionSnapshot, existing *sessionRow, normHarness, backend string) string {
	caps := snap.Capabilities
	if caps.RemoteUI == "" && !caps.ReadArtifacts.OK && caps.FollowUpIdle.Code == "" && !caps.FollowUpIdle.OK {
		if existing != nil && existing.capabilitiesJSON != "" {
			caps = parseCapabilities(existing.capabilitiesJSON, normHarness, backend)
		} else {
			caps = ComputeEffectiveCapabilities(ProfileFor(normHarness, backend), false, "")
		}
	}
	capsBytes, _ := json.Marshal(caps)
	return string(capsBytes)
}

func mergeSnapshotDigest(row *sessionRow, digest *TurnDigest, nowISO string) bool {
	if digest == nil {
		return false
	}
	d := *digest
	if d.TurnNumber <= 0 {
		d.TurnNumber = row.turnCount + 1
	}
	if d.CompletedAt == "" {
		d.CompletedAt = nowISO
	}
	digestUpdated := false
	if b, mErr := json.Marshal(d); mErr == nil && string(b) != row.lastDigestJSON {
		digestUpdated = true
		row.lastDigestJSON = string(b)
		if d.TurnNumber > row.turnCount {
			row.turnCount = d.TurnNumber
		} else {
			row.turnCount++
		}
	}
	if sum := summarizeDigest(&d); sum != "" {
		row.summary = sum
	}
	return digestUpdated
}

func mergeSnapshotFields(device, sid, shortID, normHarness, fullRaw, state, nowISO string, snap SessionSnapshot, existing *sessionRow) (row sessionRow, digestUpdated bool) {
	row = sessionRow{
		sessionID:      sid,
		device:         device,
		harness:        normHarness,
		backend:        strings.TrimSpace(snap.Backend),
		rawID:          shortID,
		fullRawID:      fullRaw,
		pid:            snap.PID,
		cwd:            strings.TrimSpace(snap.CWD),
		repo:           strings.TrimSpace(snap.Repo),
		branch:         strings.TrimSpace(snap.Branch),
		state:          state,
		stopReason:     strings.TrimSpace(snap.StopReason),
		closeReason:    strings.TrimSpace(snap.CloseReason),
		gitStatus:      strings.TrimSpace(snap.GitStatus),
		gitDiffStat:    strings.TrimSpace(snap.GitDiffStat),
		transcriptPath: strings.TrimSpace(snap.TranscriptPath),
		remoteURL:      sanitizeRemoteURL(snap.RemoteURL),
		rexSession:     strings.TrimSpace(snap.RexSession),
		rexBlock:       strings.TrimSpace(snap.RexBlock),
		tmuxPane:       strings.TrimSpace(snap.TmuxPane),
		startedAt:      nowISO,
		updatedAt:      nowISO,
		stateChangedAt: nowISO,
	}
	prevState, prevPending, prevChangedAt := applyExistingSessionRow(&row, existing, state)
	if row.backend == "" {
		row.backend = BackendRex
		if normHarness == "antigravity" {
			row.backend = BackendApp
		}
	}
	if row.repo == "" && row.cwd != "" {
		row.repo = RepoNameFromPath(row.cwd)
	}
	if IsWaitingState(state) || state == "waiting_process" {
		if normPA := normalizePendingAction(snap.PendingAction); len(normPA) > 0 {
			if b, mErr := json.Marshal(normPA); mErr == nil {
				row.pendingActionJSON = string(b)
			}
		} else if existing != nil && existing.state == state {
			row.pendingActionJSON = existing.pendingActionJSON
		}
	}
	row.capabilitiesJSON = resolveSnapshotCapabilities(snap, existing, normHarness, row.backend)
	digestUpdated = mergeSnapshotDigest(&row, snap.LastDigest, nowISO)
	switch {
	case state == "closed" || state == "idle":
		row.liveProgressJSON = ""
	case snap.LiveProgress != nil:
		if b, mErr := json.Marshal(snap.LiveProgress); mErr == nil {
			row.liveProgressJSON = string(b)
		}
		if row.summary == "" {
			row.summary = cmp.Or(strings.TrimSpace(snap.LiveProgress.Phase), strings.TrimSpace(snap.LiveProgress.RecentText))
		}
	case digestUpdated:
		row.liveProgressJSON = ""
	}
	row.summary = TruncateRunes(row.summary, 160)
	row.gitStatus = TruncateRunes(row.gitStatus, 1500)
	row.gitDiffStat = TruncateRunes(row.gitDiffStat, 1500)

	stateChanged := existing == nil || prevState != state || (IsWaitingState(state) && row.pendingActionJSON != prevPending)
	if !stateChanged && prevChangedAt != "" {
		row.stateChangedAt = prevChangedAt
	}
	return row, digestUpdated
}

// snapshotBlockedByClose reports whether a snapshot (eventKind == "") must not reopen a closed
// row. Rows the hub or node closed on purpose stay closed. A stale-sweep close only means the hub
// stopped hearing from the node, so the node's next snapshot reopens it.
func snapshotBlockedByClose(existing *sessionRow, state, eventKind string) bool {
	return existing != nil && existing.state == "closed" && state != "closed" &&
		(eventKind == "" || eventKind == EventProgressUpdate) && existing.closeReason != closeReasonStale
}

func purgeSubagentSessionLocked(tx *sql.Tx, sid, device, normHarness, fullRaw, backend string) (Session, error) {
	_, _ = tx.Exec("DELETE FROM session_events WHERE session_id = ?", sid)
	_, _ = tx.Exec("DELETE FROM session_artifacts WHERE session_id = ?", sid)
	_, _ = tx.Exec("DELETE FROM session_notes WHERE session_id = ?", sid)
	_, _ = tx.Exec("DELETE FROM session_watches WHERE target_session = ? OR watcher_session = ?", sid, sid)
	_, _ = tx.Exec("DELETE FROM sessions WHERE session_id = ?", sid)
	if err := tx.Commit(); err != nil {
		return Session{}, err
	}
	return Session{
		SessionID:   sid,
		Device:      device,
		Harness:     normHarness,
		Backend:     cmp.Or(strings.TrimSpace(backend), BackendApp),
		FullRawID:   fullRaw,
		State:       "closed",
		CloseReason: "subagent",
	}, nil
}

func upsertSessionRowLocked(tx *sql.Tx, row sessionRow) error {
	_, err := tx.Exec(
		`INSERT INTO sessions(
		   session_id, device, harness, backend, raw_id, full_raw_id, pid, cwd, repo, branch,
		   state, stop_reason, close_reason, state_changed_at, pending_action_json, capabilities_json,
		   title, name, custom_name, summary, git_status, git_diff_stat, transcript_path, live_progress_json, last_digest_json,
		   turn_count, remote_url, rex_session, rex_block, tmux_pane, started_at, updated_at
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET
		   backend = excluded.backend, full_raw_id = excluded.full_raw_id, pid = excluded.pid,
		   cwd = excluded.cwd, repo = excluded.repo, branch = excluded.branch,
		   state = excluded.state, stop_reason = excluded.stop_reason, close_reason = excluded.close_reason,
		   state_changed_at = excluded.state_changed_at, pending_action_json = excluded.pending_action_json,
		   capabilities_json = excluded.capabilities_json, title = excluded.title, name = excluded.name,
		   custom_name = excluded.custom_name, summary = excluded.summary, git_status = excluded.git_status,
		   git_diff_stat = excluded.git_diff_stat, transcript_path = excluded.transcript_path,
		   live_progress_json = excluded.live_progress_json, last_digest_json = excluded.last_digest_json,
		   turn_count = excluded.turn_count, remote_url = excluded.remote_url,
		   rex_session = excluded.rex_session, rex_block = excluded.rex_block, tmux_pane = excluded.tmux_pane,
		   updated_at = excluded.updated_at`,
		row.sessionID, row.device, row.harness, row.backend, row.rawID, row.fullRawID, row.pid,
		row.cwd, row.repo, row.branch, row.state, row.stopReason, row.closeReason, row.stateChangedAt,
		row.pendingActionJSON, row.capabilitiesJSON, row.title, row.name, row.customName, row.summary,
		row.gitStatus, row.gitDiffStat, row.transcriptPath, row.liveProgressJSON, row.lastDigestJSON, row.turnCount,
		row.remoteURL, row.rexSession, row.rexBlock, row.tmuxPane, row.startedAt, row.updatedAt,
	)
	return err
}

func (h *Hub) recordSessionEventAndWatchesLocked(
	tx *sql.Tx,
	sess Session,
	row sessionRow,
	prevState string,
	stateChanged bool,
	eventKind, eventSummary string,
	eventPayload map[string]any,
	nowISO string,
) (*StateTransition, []watchTrigger, error) {
	var eventID int64
	var err error
	switch {
	case eventKind == EventProgressUpdate && !stateChanged:
		// Progress updates without a state transition stay on sessions.live_progress_json without bloating session_events.
	case eventKind != "" && eventKind != EventProgressUpdate:
		evSum := buildEventSummary(NodeEventPush{EventKind: eventKind, Summary: eventSummary}, sess)
		if eventID, err = h.appendEventLocked(tx, row.sessionID, eventKind, evSum, eventPayload, nowISO); err != nil {
			return nil, nil, err
		}
	case stateChanged:
		if eventID, err = h.appendEventLocked(tx, row.sessionID, EventStateUpdate, buildEventSummary(NodeEventPush{EventKind: EventStateUpdate}, sess), map[string]any{
			"old_state": prevState, "new_state": row.state, "stop_reason": row.stopReason, "close_reason": row.closeReason,
		}, nowISO); err != nil {
			return nil, nil, err
		}
	}
	if !stateChanged {
		return nil, nil, nil
	}
	lastAsst := ""
	if sess.LastDigest != nil {
		lastAsst = sess.LastDigest.FinalAssistant
	}
	tr := StateTransition{
		SessionID: row.sessionID, Device: row.device, Harness: row.harness, Backend: row.backend,
		Name: row.name, Title: row.title, Repo: row.repo, Branch: row.branch, CWD: row.cwd,
		OldState: prevState, NewState: row.state,
		CloseReason: row.closeReason, StateChanged: true, PendingAction: sess.PendingAction,
		Summary: sess.Summary, GitStatus: sess.GitStatus, GitDiffStat: sess.GitDiffStat,
		LastAssistant: lastAsst, LiveProgress: sess.LiveProgress, ChangedAt: row.stateChangedAt, EventID: eventID,
	}
	triggers, err := h.dispatchWatchesLocked(tx, tr, nowISO)
	if err != nil {
		return nil, nil, err
	}
	return &tr, triggers, nil
}

func nonEmptyStringPtr(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

func (h *Hub) onlineDevicesMap() map[string]bool {
	h.mu.Lock()
	fn := h.onlineDevicesFn
	h.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn()
}

func (h *Hub) upsertSnapshotLocked(device string, snap SessionSnapshot, eventKind, eventSummary string, eventPayload map[string]any, deviceOnline bool) (Session, *StateTransition, []watchTrigger, bool, error) {
	normHarness, ok := NormalizeProvider(snap.Harness)
	if !ok {
		return Session{}, nil, nil, false, newAgentErr(fmt.Sprintf("unknown provider %q", snap.Harness), 400)
	}
	fullRaw := strings.TrimSpace(snap.RawID)
	sid, shortID, err := MakeSessionID(device, normHarness, fullRaw)
	if err != nil {
		return Session{}, nil, nil, false, err
	}
	state := normalizeState(snap.State)
	nowUTC := time.Now().UTC().Truncate(time.Second)
	nowISO := nowUTC.Format("2006-01-02T15:04:05+00:00")

	tx, err := h.db.Begin()
	if err != nil {
		return Session{}, nil, nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := scanSessionRow(tx.QueryRow("SELECT "+sessionCols+" FROM sessions WHERE session_id = ?", sid))
	if err != nil {
		return Session{}, nil, nil, false, err
	}
	if state == "closed" && strings.TrimSpace(snap.CloseReason) == "subagent" {
		purged, pErr := purgeSubagentSessionLocked(tx, sid, device, normHarness, fullRaw, snap.Backend)
		return purged, nil, nil, false, pErr
	}
	if snapshotBlockedByClose(existing, state, eventKind) {
		return rowToSessionForDevice(existing, nowUTC, deviceOnline), nil, nil, false, nil
	}

	row, digestUpdated := mergeSnapshotFields(device, sid, shortID, normHarness, fullRaw, state, nowISO, snap, existing)
	var baseTitle, baseName, prevState, prevPending string
	var baseCustom int
	if existing != nil {
		baseTitle, baseName, baseCustom = existing.title, existing.name, existing.customName
		prevState, prevPending = existing.state, existing.pendingActionJSON
	}
	row.title, row.name, row.customName, err = h.resolveTitleAndNameLocked(
		tx, device, sid, row.repo, nonEmptyStringPtr(snap.Title), nonEmptyStringPtr(snap.Name),
		snap.ExplicitName, baseTitle, baseName, baseCustom,
	)
	if err != nil {
		return Session{}, nil, nil, false, err
	}
	stateChanged := existing == nil || prevState != state || (IsWaitingState(state) && row.pendingActionJSON != prevPending)

	if err := upsertSessionRowLocked(tx, row); err != nil {
		return Session{}, nil, nil, false, err
	}
	if err := h.upsertArtifactsLocked(tx, sid, snap.Artifacts); err != nil {
		return Session{}, nil, nil, false, err
	}
	if row.cwd != "" && row.cwd != "~" {
		_ = recordPathExecLocked(tx, device, row.cwd, row.repo, "session", nowISO, false)
	}

	sess := rowToSessionForDevice(&row, nowUTC, deviceOnline)
	tr, triggers, err := h.recordSessionEventAndWatchesLocked(tx, sess, row, prevState, stateChanged, eventKind, eventSummary, eventPayload, nowISO)
	if err != nil {
		return Session{}, nil, nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return Session{}, nil, nil, false, err
	}
	return sess, tr, triggers, digestUpdated || stateChanged, nil
}

// ApplyNodeEvent persists one node-pushed session update + ACP-shaped event and fires watchers.
func (h *Hub) ApplyNodeEvent(device string, push NodeEventPush) (Session, error) {
	return h.applyNodeEvent(device, push, false)
}

// ApplySpawnSnapshot records the session snapshot returned by a node spawn RPC. The node
// enqueues the same state ahead of its RPC response on the ordered node stream, so when the
// row already exists it is newer than this snapshot and is returned unchanged.
func (h *Hub) ApplySpawnSnapshot(device string, push NodeEventPush) (Session, error) {
	return h.applyNodeEvent(device, push, true)
}

func (h *Hub) applyNodeEvent(device string, push NodeEventPush, onlyIfMissing bool) (Session, error) {
	online := h.onlineDevicesMap()
	deviceOnline := online[device]
	h.mu.Lock()
	if err := h.checkOpenLocked(); err != nil {
		h.mu.Unlock()
		return Session{}, err
	}
	if onlyIfMissing {
		if existing, err := h.existingSnapshotRowLocked(device, push.Session); err != nil || existing != nil {
			h.mu.Unlock()
			if err != nil {
				return Session{}, err
			}
			return rowToSessionForDevice(existing, time.Now().UTC().Truncate(time.Second), deviceOnline), nil
		}
	}
	_ = h.pruneLocked(false)
	sess, tr, triggers, notifyTurn, err := h.upsertSnapshotLocked(device, push.Session, push.EventKind, push.Summary, push.Payload, deviceOnline)
	if err == nil && notifyTurn {
		h.turnSubs.notify(sess.SessionID)
	}
	onTr := h.onTransition
	onProgress := h.onProgress
	onWatch := h.onWatchTriggered
	if err == nil && tr != nil {
		h.broadcastTransitionLocked(*tr)
	}
	h.mu.Unlock()

	if err != nil {
		return Session{}, err
	}
	if (push.EventKind == EventProgressUpdate || push.Session.LiveProgress != nil || tr != nil || notifyTurn) && onProgress != nil {
		onProgress(sess)
	}
	if tr != nil && onTr != nil {
		onTr(*tr)
	}
	if onWatch != nil {
		for _, trig := range triggers {
			onWatch(trig.Watch, trig.Event)
		}
	}
	return sess, nil
}

func (h *Hub) existingSnapshotRowLocked(device string, snap SessionSnapshot) (*sessionRow, error) {
	normHarness, ok := NormalizeProvider(snap.Harness)
	if !ok {
		return nil, newAgentErr(fmt.Sprintf("unknown provider %q", snap.Harness), 400)
	}
	sid, _, err := MakeSessionID(device, normHarness, strings.TrimSpace(snap.RawID))
	if err != nil {
		return nil, err
	}
	return scanSessionRow(h.db.QueryRow("SELECT "+sessionCols+" FROM sessions WHERE session_id = ?", sid))
}

// ApplyNodeSnapshot reconciles a full node snapshot, closing any missing previously live sessions on device.
func (h *Hub) ApplyNodeSnapshot(device string, snap NodeSnapshot) error {
	online := h.onlineDevicesMap()
	deviceOnline := online[device]
	h.mu.Lock()
	if err := h.checkOpenLocked(); err != nil {
		h.mu.Unlock()
		return err
	}
	_ = h.pruneLocked(false)

	seen := map[string]bool{}
	var transitions []StateTransition
	var allTriggers []watchTrigger

	for _, s := range snap.Sessions {
		if normHarness, ok := NormalizeProvider(s.Harness); ok {
			if sid, _, idErr := MakeSessionID(device, normHarness, strings.TrimSpace(s.RawID)); idErr == nil {
				seen[sid] = true
			}
		}
		sess, tr, trigs, notifyTurn, err := h.upsertSnapshotLocked(device, s, "", "", nil, deviceOnline)
		if err != nil {
			continue
		}
		seen[sess.SessionID] = true
		if notifyTurn {
			h.turnSubs.notify(sess.SessionID)
		}
		if tr != nil {
			transitions = append(transitions, *tr)
			allTriggers = append(allTriggers, trigs...)
		}
	}

	if snap.FullSync {
		nowISO := registry.NowISO()
		rows, err := h.db.Query("SELECT "+sessionCols+" FROM sessions WHERE device = ? AND state != 'closed'", device)
		if err == nil {
			existing, scanErr := scanAllSessionRows(rows)
			if scanErr == nil {
				for i := range existing {
					r := &existing[i]
					if seen[r.sessionID] {
						continue
					}
					tr, trigs, cErr := h.closeRowLocked(r, "reconciled_missing", nowISO)
					if cErr == nil && tr != nil {
						transitions = append(transitions, *tr)
						allTriggers = append(allTriggers, trigs...)
						h.turnSubs.notify(r.sessionID)
					}
				}
			}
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
	return nil
}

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
