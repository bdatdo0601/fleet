package agents

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

var defaultWatchEvents = []string{"idle", "waiting_permission", "waiting_question"}

// StateTransition describes a lifecycle state change observed for a session.
type StateTransition struct {
	SessionID     string             `json:"session_id"`
	Device        string             `json:"device"`
	Harness       string             `json:"harness"`
	Backend       string             `json:"backend,omitempty"`
	Name          string             `json:"name"`
	Title         string             `json:"title"`
	Repo          string             `json:"repo,omitempty"`
	Branch        string             `json:"branch,omitempty"`
	CWD           string             `json:"cwd,omitempty"`
	OldState      string             `json:"old_state"`
	NewState      string             `json:"new_state"`
	CloseReason   string             `json:"close_reason,omitempty"`
	StateChanged  bool               `json:"state_changed"`
	PendingAction map[string]string  `json:"pending_action,omitempty"`
	Summary       string             `json:"summary,omitempty"`
	GitStatus     string             `json:"git_status,omitempty"`
	GitDiffStat   string             `json:"git_diff_stat,omitempty"`
	LastAssistant string             `json:"last_assistant,omitempty"`
	LiveProgress  *LiveProgress      `json:"live_progress,omitempty"`
	GitRemoteURL  string             `json:"git_remote_url,omitempty"`
	ExternalLinks []events.EventLink `json:"external_links,omitempty"`
	ChangedAt     string             `json:"changed_at"`
	StaleSweep    bool               `json:"-"`
	// EventID is the session_events row written in the same transaction; it identifies
	// this transition uniquely, unlike ChangedAt, which has 1-second resolution.
	EventID int64 `json:"-"`
}

// Watch represents a persistent subscription pushing state transitions to a watcher or assistant channel.
type Watch struct {
	ID             string   `json:"id"`
	WatcherSession string   `json:"watcher_session"`
	WatcherDevice  string   `json:"watcher_device"`
	TopicID        string   `json:"topic_id,omitempty"`
	TargetSession  string   `json:"target_session"`
	TargetDevice   string   `json:"target_device"`
	TargetName     string   `json:"target_name"`
	Events         []string `json:"events"`
	ExplicitEvents bool     `json:"explicit_events,omitempty"`
	Once           bool     `json:"once"`
	CreatedAt      string   `json:"created_at"`
	UpdatedAt      string   `json:"updated_at"`
}

// CreateWatchParams configures CreateWatch.
type CreateWatchParams struct {
	WatcherDevice  string
	WatcherSession string
	TopicID        string
	Target         string
	TargetDevice   string
	TargetName     string
	Events         []string
	ExplicitEvents *bool
	Once           bool
	AllowPending   bool
	PendingOnly    bool
	// RestrictDevice, when set, confines the watch target to that device. A resolved session on
	// another device is reported as not found; a pending target is pinned to this device.
	RestrictDevice string
}

// WatchWaitParams configures WaitForSessionEvent.
type WatchWaitParams struct {
	Target         string
	TargetDevice   string
	TargetName     string
	Events         []string
	Timeout        float64
	IncludeCurrent bool
	AllowPending   bool
	// RestrictDevice, when set, confines the wait target to that device (see CreateWatchParams).
	RestrictDevice string
}

// WatchWaitResult is returned by WaitForSessionEvent.
type WatchWaitResult struct {
	Matched  bool             `json:"matched"`
	TimedOut bool             `json:"timed_out"`
	Event    *StateTransition `json:"event,omitempty"`
}

type watchTrigger struct {
	Watch Watch
	Event StateTransition
}

// SetOnTransition registers an optional callback invoked outside Hub's lock on state transitions.
func (h *Hub) SetOnTransition(fn func(StateTransition)) {
	h.mu.Lock()
	h.onTransition = fn
	h.mu.Unlock()
}

// SetOnProgress registers an optional callback invoked outside Hub's lock when live mid-turn progress updates.
func (h *Hub) SetOnProgress(fn func(Session)) {
	h.mu.Lock()
	h.onProgress = fn
	h.mu.Unlock()
}

// SetOnWatchTriggered registers an optional callback invoked outside Hub's lock when a watch fires.
func (h *Hub) SetOnWatchTriggered(fn func(Watch, StateTransition)) {
	h.mu.Lock()
	h.onWatchTriggered = fn
	h.mu.Unlock()
}

// SetOnUsage registers an optional callback invoked outside Hub's lock when harness usage updates.
func (h *Hub) SetOnUsage(fn func(prev *HarnessUsage, cur HarnessUsage)) {
	h.mu.Lock()
	h.onUsage = fn
	h.mu.Unlock()
}

// SetOnHealth registers an optional callback invoked outside Hub's lock when device health updates.
func (h *Hub) SetOnHealth(fn func(prev *DeviceHealthReport, cur DeviceHealthReport)) {
	h.mu.Lock()
	h.onHealth = fn
	h.mu.Unlock()
}

// ParseWatchEvents validates and normalizes watch event names, expanding "waiting" and aliasing "exited" -> "closed".
func ParseWatchEvents(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return slices.Clone(defaultWatchEvents), nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(ev string) {
		if !seen[ev] {
			seen[ev] = true
			out = append(out, ev)
		}
	}
	for _, item := range raw {
		for tok := range strings.SplitSeq(item, ",") {
			ev := strings.ToLower(strings.TrimSpace(tok))
			if ev == "" {
				continue
			}
			switch ev {
			case "waiting":
				add("waiting_permission")
				add("waiting_question")
			case "exited", "closed":
				add("closed")
			case "working", "idle", "waiting_permission", "waiting_question", "waiting_process", "note":
				add(ev)
			default:
				return nil, newAgentErr(fmt.Sprintf("unknown watch event %q (expected working, idle, waiting, waiting_permission, waiting_question, waiting_process, note, or closed)", ev), 400)
			}
		}
	}
	if len(out) == 0 {
		return slices.Clone(defaultWatchEvents), nil
	}
	return out, nil
}

func randomWatchID() string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return "w-" + hex.EncodeToString(buf[:])
}

func buildCloseTransition(row *sessionRow, reason, nowISO string) StateTransition {
	lastAsst := ""
	if d := parseDigest(row.lastDigestJSON); d != nil {
		lastAsst = d.FinalAssistant
	}
	return StateTransition{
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
		NewState:      "closed",
		CloseReason:   reason,
		StateChanged:  true,
		Summary:       row.summary,
		GitStatus:     row.gitStatus,
		GitDiffStat:   row.gitDiffStat,
		LastAssistant: lastAsst,
		GitRemoteURL:  row.gitRemoteURL,
		ExternalLinks: unmarshalSessionExternalLinksJSON(row.externalLinksJSON),
		ChangedAt:     nowISO,
	}
}

func parseWatchEventsJSON(raw string) []string {
	var out []string
	if json.Unmarshal([]byte(raw), &out) != nil || len(out) == 0 {
		return slices.Clone(defaultWatchEvents)
	}
	return out
}

type watchRow struct {
	Watch
	lastNotifiedKey string
}

const watchSelectCols = "id, watcher_session, watcher_device, topic_id, target_session, target_device, target_name, events_json, explicit_events, once, last_notified_key, created_at, updated_at"

func scanWatchRow(scanner interface{ Scan(...any) error }) (watchRow, error) {
	var w watchRow
	var eventsJSON string
	var explicitInt, onceInt int
	err := scanner.Scan(
		&w.ID, &w.WatcherSession, &w.WatcherDevice, &w.TopicID, &w.TargetSession, &w.TargetDevice,
		&w.TargetName, &eventsJSON, &explicitInt, &onceInt, &w.lastNotifiedKey, &w.CreatedAt, &w.UpdatedAt,
	)
	if err != nil {
		return watchRow{}, err
	}
	w.Events = parseWatchEventsJSON(eventsJSON)
	w.ExplicitEvents = explicitInt != 0
	w.Once = onceInt != 0
	return w, nil
}

func scanAllWatches(rows *sql.Rows) ([]watchRow, error) {
	defer func() { _ = rows.Close() }()
	var out []watchRow
	for rows.Next() {
		w, err := scanWatchRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func watchMatchesEvent(w watchRow, ev StateTransition) bool {
	if !slices.Contains(w.Events, ev.NewState) {
		return false
	}
	if w.TargetSession != "" {
		return w.TargetSession == ev.SessionID
	}
	if w.TargetDevice != "" && !strings.EqualFold(w.TargetDevice, ev.Device) {
		return false
	}
	if w.TargetName != "" {
		return strings.EqualFold(w.TargetName, ev.Name) || strings.EqualFold(w.TargetName, ev.Title)
	}
	return false
}

// transitionNotifyKey identifies one committed transition for watch de-duplication. It keys on
// the transition's session_events row, because two transitions can share a 1-second ChangedAt.
func transitionNotifyKey(ev StateTransition) string {
	return fmt.Sprintf("%s|%s|e%d", ev.SessionID, ev.NewState, ev.EventID)
}

func (h *Hub) dispatchWatchesLocked(tx *sql.Tx, ev StateTransition, nowISO string) ([]watchTrigger, error) {
	rows, err := tx.Query(
		"SELECT "+watchSelectCols+" FROM session_watches WHERE target_session = ? OR (target_session = '' AND (LOWER(target_name) = LOWER(?) OR LOWER(target_name) = LOWER(?)))",
		ev.SessionID, ev.Name, ev.Title,
	)
	if err != nil {
		return nil, err
	}
	cands, err := scanAllWatches(rows)
	if err != nil {
		return nil, err
	}
	notifyKey := transitionNotifyKey(ev)
	var fired []watchTrigger
	for _, w := range cands {
		if w.TargetSession == "" {
			if w.TargetDevice != "" && !strings.EqualFold(w.TargetDevice, ev.Device) {
				continue
			}
			if w.TargetName == "" || (!strings.EqualFold(w.TargetName, ev.Name) && !strings.EqualFold(w.TargetName, ev.Title)) {
				continue
			}
			w.TargetSession = ev.SessionID
			w.TargetDevice = ev.Device
			w.TargetName = cmp.Or(ev.Name, w.TargetName)
			if _, err := tx.Exec(
				"UPDATE session_watches SET target_session = ?, target_device = ?, target_name = ?, updated_at = ? WHERE id = ?",
				w.TargetSession, w.TargetDevice, w.TargetName, nowISO, w.ID,
			); err != nil {
				return nil, err
			}
		} else if w.TargetSession != ev.SessionID {
			continue
		}
		shouldDelete := ev.NewState == "closed" && ev.CloseReason != closeReasonStale
		matched := slices.Contains(w.Events, ev.NewState) && w.lastNotifiedKey != notifyKey
		if shouldDelete || (matched && w.Once) {
			if _, err := tx.Exec("DELETE FROM session_watches WHERE id = ?", w.ID); err != nil {
				return nil, err
			}
		} else if matched {
			if _, err := tx.Exec(
				"UPDATE session_watches SET last_notified_key = ?, updated_at = ? WHERE id = ?",
				notifyKey, nowISO, w.ID,
			); err != nil {
				return nil, err
			}
		}
		if matched {
			fired = append(fired, watchTrigger{Watch: w.Watch, Event: ev})
		}
	}
	return fired, nil
}

func (h *Hub) findAssistantWatchLocked(tx *sql.Tx, row *sessionRow, nowISO string) (*Watch, error) {
	if row == nil {
		return nil, nil
	}
	rows, err := tx.Query(
		"SELECT "+watchSelectCols+` FROM session_watches
		 WHERE watcher_device = ?
		   AND (
		     target_session = ?
		     OR (
		       target_session = ''
		       AND (target_device = '' OR LOWER(target_device) = LOWER(?))
		       AND (
		         ( ? != '' AND LOWER(target_name) = LOWER(?) )
		         OR ( ? != '' AND LOWER(target_name) = LOWER(?) )
		       )
		     )
		   )
		 ORDER BY CASE WHEN target_session = ? THEN 0 ELSE 1 END, updated_at DESC
		 LIMIT 1`,
		AssistantDevice,
		row.sessionID,
		row.device,
		row.name, row.name,
		row.title, row.title,
		row.sessionID,
	)
	if err != nil {
		return nil, err
	}
	cands, err := scanAllWatches(rows)
	if err != nil || len(cands) == 0 {
		return nil, err
	}
	w := cands[0].Watch
	if w.TargetSession == "" {
		w.TargetSession = row.sessionID
		w.TargetDevice = row.device
		w.TargetName = cmp.Or(row.name, w.TargetName)
		if _, err := tx.Exec(
			"UPDATE session_watches SET target_session = ?, target_device = ?, target_name = ?, updated_at = ? WHERE id = ?",
			w.TargetSession, w.TargetDevice, w.TargetName, nowISO, w.ID,
		); err != nil {
			return nil, err
		}
	}
	return &w, nil
}

func (h *Hub) broadcastTransitionLocked(ev StateTransition) {
	for ch := range h.watchSubs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func splitPendingTarget(target, targetDevice, targetName string) (dev, name string) {
	dev = strings.TrimSpace(targetDevice)
	name = strings.TrimSpace(targetName)
	if t := strings.TrimSpace(target); t != "" {
		if d, n, ok := strings.Cut(t, "/"); ok {
			dev = cmp.Or(dev, strings.TrimSpace(d))
			name = cmp.Or(name, strings.TrimSpace(n))
		} else {
			name = cmp.Or(name, t)
		}
	}
	return dev, name
}

// ErrSessionNotFound builds the 404 error returned for unknown sessions. Callers also use it to
// hide sessions on other devices without leaking their existence.
func ErrSessionNotFound(target string) error {
	return newAgentErr(fmt.Sprintf("session %q not found", strings.TrimSpace(target)), 404)
}

// confineWatchTarget enforces a RestrictDevice scope on a resolved target row and pending target.
func confineWatchTarget(restrict, target string, row *sessionRow, pendingDev string) (string, error) {
	if restrict == "" {
		return pendingDev, nil
	}
	if row != nil {
		if !strings.EqualFold(row.device, restrict) {
			return "", ErrSessionNotFound(target)
		}
		return pendingDev, nil
	}
	if pendingDev == "" {
		return restrict, nil
	}
	if !strings.EqualFold(pendingDev, restrict) {
		return "", ErrSessionNotFound(target)
	}
	return pendingDev, nil
}

func mergeWatchEvents(existing, added []string) []string {
	seen := make(map[string]bool, len(existing)+len(added))
	out := make([]string, 0, len(existing)+len(added))
	for _, ev := range existing {
		if !seen[ev] {
			seen[ev] = true
			out = append(out, ev)
		}
	}
	for _, ev := range added {
		if !seen[ev] {
			seen[ev] = true
			out = append(out, ev)
		}
	}
	return out
}

func (h *Hub) findExistingWatchLocked(watcherSession, targetSID, targetDev, targetName string) (*watchRow, error) {
	var rows *sql.Rows
	var err error
	if targetSID != "" {
		rows, err = h.db.Query(
			"SELECT "+watchSelectCols+" FROM session_watches WHERE watcher_session = ? AND target_session = ? ORDER BY created_at DESC LIMIT 1",
			watcherSession, targetSID,
		)
	} else {
		rows, err = h.db.Query(
			"SELECT "+watchSelectCols+" FROM session_watches WHERE watcher_session = ? AND target_session = '' AND LOWER(target_device) = LOWER(?) AND LOWER(target_name) = LOWER(?) ORDER BY created_at DESC LIMIT 1",
			watcherSession, targetDev, targetName,
		)
	}
	if err != nil {
		return nil, err
	}
	list, err := scanAllWatches(rows)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func resolveExplicitWatchEvents(p CreateWatchParams) bool {
	if p.ExplicitEvents != nil {
		return *p.ExplicitEvents
	}
	return len(p.Events) > 0
}

// CreateWatch creates a persistent watch subscription on a live or pending session, deduplicating matching watches.
func (h *Hub) CreateWatch(p CreateWatchParams) (Watch, error) {
	events, err := ParseWatchEvents(p.Events)
	if err != nil {
		return Watch{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return Watch{}, err
	}

	var targetSID, targetDev, targetName string
	var resolved *sessionRow
	if !p.PendingOnly && strings.TrimSpace(p.Target) != "" {
		if row, rErr := h.resolveSessionRowLocked(p.Target); rErr == nil && row != nil {
			resolved = row
			targetSID = row.sessionID
			targetDev = row.device
			targetName = row.name
		} else if !p.AllowPending {
			return Watch{}, rErr
		}
	}
	if targetSID == "" {
		targetDev, targetName = splitPendingTarget(p.Target, p.TargetDevice, p.TargetName)
		if targetName == "" {
			return Watch{}, newAgentErr("watch target is required", 400)
		}
	}
	pinnedDev, err := confineWatchTarget(p.RestrictDevice, p.Target, resolved, targetDev)
	if err != nil {
		return Watch{}, err
	}
	targetDev = pinnedDev

	watcherSession := strings.TrimSpace(p.WatcherSession)
	watcherDevice := strings.TrimSpace(p.WatcherDevice)
	topicID := strings.TrimSpace(p.TopicID)
	nowISO := registry.NowISO()
	explicitEvents := resolveExplicitWatchEvents(p)

	if existing, fErr := h.findExistingWatchLocked(watcherSession, targetSID, targetDev, targetName); fErr == nil && existing != nil {
		mergedEvents := mergeWatchEvents(existing.Events, events)
		mergedEventsJSON, mErr := json.Marshal(mergedEvents)
		if mErr != nil {
			return Watch{}, mErr
		}
		mergedExplicit := existing.ExplicitEvents || explicitEvents
		mergedOnce := existing.Once && p.Once
		mergedTopic := cmp.Or(topicID, existing.TopicID)
		if _, uErr := h.db.Exec(
			"UPDATE session_watches SET events_json = ?, explicit_events = ?, once = ?, topic_id = ?, updated_at = ? WHERE id = ?",
			string(mergedEventsJSON), boolToInt(mergedExplicit), boolToInt(mergedOnce), mergedTopic, nowISO, existing.ID,
		); uErr != nil {
			return Watch{}, uErr
		}
		updated := existing.Watch
		updated.Events = mergedEvents
		updated.ExplicitEvents = mergedExplicit
		updated.Once = mergedOnce
		updated.TopicID = mergedTopic
		updated.UpdatedAt = nowISO
		return updated, nil
	}

	eventsJSON, err := json.Marshal(events)
	if err != nil {
		return Watch{}, err
	}
	w := Watch{
		ID:             randomWatchID(),
		WatcherSession: watcherSession,
		WatcherDevice:  watcherDevice,
		TopicID:        topicID,
		TargetSession:  targetSID,
		TargetDevice:   targetDev,
		TargetName:     targetName,
		Events:         events,
		ExplicitEvents: explicitEvents,
		Once:           p.Once,
		CreatedAt:      nowISO,
		UpdatedAt:      nowISO,
	}
	if _, err := h.db.Exec(
		`INSERT INTO session_watches(id, watcher_session, watcher_device, topic_id, target_session, target_device, target_name, events_json, explicit_events, once, last_notified_key, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
		w.ID, w.WatcherSession, w.WatcherDevice, w.TopicID, w.TargetSession, w.TargetDevice,
		w.TargetName, string(eventsJSON), boolToInt(explicitEvents), boolToInt(p.Once), nowISO, nowISO,
	); err != nil {
		return Watch{}, err
	}
	return w, nil
}

// ListWatches lists active watch subscriptions matching optional filters.
func (h *Hub) ListWatches(watcherDevice, watcherSession, target string) ([]Watch, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return nil, err
	}
	var where []string
	var args []any
	if d := strings.TrimSpace(watcherDevice); d != "" {
		where = append(where, "watcher_device = ?")
		args = append(args, d)
	}
	if s := strings.TrimSpace(watcherSession); s != "" {
		where = append(where, "watcher_session = ?")
		args = append(args, s)
	}
	if t := strings.TrimSpace(target); t != "" {
		where = append(where, "(target_session = ? OR LOWER(target_name) = LOWER(?))")
		args = append(args, t, t)
	}
	q := "SELECT " + watchSelectCols + " FROM session_watches"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY created_at DESC"
	rows, err := h.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	all, err := scanAllWatches(rows)
	if err != nil {
		return nil, err
	}
	out := make([]Watch, 0, len(all))
	for _, r := range all {
		out = append(out, r.Watch)
	}
	return out, nil
}

// DeleteWatch removes watches by ID or target within caller's authorization scope.
func (h *Hub) DeleteWatch(callerDevice string, isAdmin bool, watchID, watcherSession, target string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return 0, err
	}
	var where []string
	var args []any
	if id := strings.TrimSpace(watchID); id != "" {
		where = append(where, "id = ?")
		args = append(args, id)
	}
	if ws := strings.TrimSpace(watcherSession); ws != "" {
		where = append(where, "watcher_session = ?")
		args = append(args, ws)
	}
	if t := strings.TrimSpace(target); t != "" {
		where = append(where, "(target_session = ? OR LOWER(target_name) = LOWER(?))")
		args = append(args, t, t)
	}
	if len(where) == 0 {
		return 0, newAgentErr("watch id or target is required", 400)
	}
	if !isAdmin {
		where = append(where, "watcher_device = ?")
		args = append(args, callerDevice)
	}
	res, err := h.db.Exec("DELETE FROM session_watches WHERE "+strings.Join(where, " AND "), args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// CancelDeviceWatches removes all watches owned by watcherDevice (used on device revocation).
func (h *Hub) CancelDeviceWatches(watcherDevice string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return 0, err
	}
	dev := strings.TrimSpace(watcherDevice)
	if dev == "" {
		return 0, nil
	}
	res, err := h.db.Exec("DELETE FROM session_watches WHERE watcher_device = ?", dev)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// WaitForSessionEvent blocks until a matching state transition occurs or timeout elapses.
func (h *Hub) WaitForSessionEvent(ctx context.Context, p WatchWaitParams) (WatchWaitResult, error) {
	events, err := ParseWatchEvents(p.Events)
	if err != nil {
		return WatchWaitResult{}, err
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 60
	}
	timeout = math.Max(0.1, math.Min(timeout, 300))

	h.mu.Lock()
	if err := h.checkOpenLocked(); err != nil {
		h.mu.Unlock()
		return WatchWaitResult{}, err
	}
	var targetSID, targetDev, targetName string
	if strings.TrimSpace(p.Target) != "" {
		if row, rErr := h.resolveSessionRowLocked(p.Target); rErr == nil && row != nil {
			if _, cErr := confineWatchTarget(p.RestrictDevice, p.Target, row, row.device); cErr != nil {
				h.mu.Unlock()
				return WatchWaitResult{}, cErr
			}
			targetSID = row.sessionID
			targetDev = row.device
			targetName = row.name
			if p.IncludeCurrent && slices.Contains(events, row.state) {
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
					NewState:      row.state,
					CloseReason:   row.closeReason,
					Summary:       row.summary,
					GitDiffStat:   row.gitDiffStat,
					GitRemoteURL:  row.gitRemoteURL,
					ExternalLinks: unmarshalSessionExternalLinksJSON(row.externalLinksJSON),
					ChangedAt:     row.stateChangedAt,
				}
				h.mu.Unlock()
				return WatchWaitResult{Matched: true, Event: &tr}, nil
			}
		} else if !p.AllowPending {
			h.mu.Unlock()
			return WatchWaitResult{}, rErr
		}
	}
	if targetSID == "" {
		targetDev, targetName = splitPendingTarget(p.Target, p.TargetDevice, p.TargetName)
		pinnedDev, cErr := confineWatchTarget(p.RestrictDevice, p.Target, nil, targetDev)
		if cErr != nil {
			h.mu.Unlock()
			return WatchWaitResult{}, cErr
		}
		targetDev = pinnedDev
	}
	ch := make(chan StateTransition, 16)
	h.watchSubs[ch] = struct{}{}
	done := h.doneCh
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.watchSubs, ch)
		h.mu.Unlock()
	}()

	w := watchRow{TargetSession: targetSID, TargetDevice: targetDev, TargetName: targetName, Events: events}
	timer := time.NewTimer(time.Duration(timeout * float64(time.Second)))
	defer timer.Stop()

	for {
		select {
		case ev := <-ch:
			if watchMatchesEvent(w, ev) {
				evCopy := ev
				return WatchWaitResult{Matched: true, Event: &evCopy}, nil
			}
		case <-timer.C:
			return WatchWaitResult{TimedOut: true}, nil
		case <-done:
			return WatchWaitResult{TimedOut: true}, ErrHubClosed
		case <-ctx.Done():
			return WatchWaitResult{}, ctx.Err()
		}
	}
}
