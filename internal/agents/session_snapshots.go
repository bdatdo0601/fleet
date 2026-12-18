package agents

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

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
	row.gitRemoteURL = cmp.Or(row.gitRemoteURL, existing.gitRemoteURL)
	row.externalLinksJSON = marshalSessionExternalLinksJSON(events.MergeLinks(
		maxSessionExternalLinks,
		unmarshalSessionExternalLinksJSON(row.externalLinksJSON),
		unmarshalSessionExternalLinksJSON(existing.externalLinksJSON),
	))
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
		sessionID:         sid,
		device:            device,
		harness:           normHarness,
		backend:           strings.TrimSpace(snap.Backend),
		rawID:             shortID,
		fullRawID:         fullRaw,
		pid:               snap.PID,
		cwd:               strings.TrimSpace(snap.CWD),
		repo:              strings.TrimSpace(snap.Repo),
		branch:            strings.TrimSpace(snap.Branch),
		state:             state,
		stopReason:        strings.TrimSpace(snap.StopReason),
		closeReason:       strings.TrimSpace(snap.CloseReason),
		gitStatus:         strings.TrimSpace(snap.GitStatus),
		gitDiffStat:       strings.TrimSpace(snap.GitDiffStat),
		transcriptPath:    strings.TrimSpace(snap.TranscriptPath),
		remoteURL:         sanitizeRemoteURL(snap.RemoteURL),
		gitRemoteURL:      NormalizeGitRemoteWebURL(snap.GitRemoteURL),
		externalLinksJSON: marshalSessionExternalLinksJSON(snap.ExternalLinks),
		rexSession:        strings.TrimSpace(snap.RexSession),
		rexBlock:          strings.TrimSpace(snap.RexBlock),
		tmuxPane:          strings.TrimSpace(snap.TmuxPane),
		startedAt:         nowISO,
		updatedAt:         nowISO,
		stateChangedAt:    nowISO,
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
		   turn_count, remote_url, git_remote_url, external_links_json, rex_session, rex_block, tmux_pane, started_at, updated_at
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
		   git_remote_url = excluded.git_remote_url, external_links_json = excluded.external_links_json,
		   rex_session = excluded.rex_session, rex_block = excluded.rex_block, tmux_pane = excluded.tmux_pane,
		   updated_at = excluded.updated_at`,
		row.sessionID, row.device, row.harness, row.backend, row.rawID, row.fullRawID, row.pid,
		row.cwd, row.repo, row.branch, row.state, row.stopReason, row.closeReason, row.stateChangedAt,
		row.pendingActionJSON, row.capabilitiesJSON, row.title, row.name, row.customName, row.summary,
		row.gitStatus, row.gitDiffStat, row.transcriptPath, row.liveProgressJSON, row.lastDigestJSON, row.turnCount,
		row.remoteURL, row.gitRemoteURL, row.externalLinksJSON, row.rexSession, row.rexBlock, row.tmuxPane, row.startedAt, row.updatedAt,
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
		LastAssistant: lastAsst, LiveProgress: sess.LiveProgress,
		GitRemoteURL: row.gitRemoteURL, ExternalLinks: sess.ExternalLinks,
		ChangedAt: row.stateChangedAt, EventID: eventID,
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
