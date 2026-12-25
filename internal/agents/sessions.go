package agents

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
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
	gitRemoteURL      string
	externalLinksJSON string
	fallbackLinksJSON string
	rexSession        string
	rexBlock          string
	startedAt         string
	updatedAt         string
}

const sessionCols = "session_id, device, harness, backend, raw_id, full_raw_id, pid, cwd, repo, branch, " +
	"state, stop_reason, close_reason, state_changed_at, pending_action_json, capabilities_json, " +
	"title, name, custom_name, summary, git_status, git_diff_stat, transcript_path, live_progress_json, last_digest_json, " +
	"turn_count, remote_url, git_remote_url, external_links_json, fallback_links_json, rex_session, rex_block, started_at, updated_at"

func scanSessionRow(scanner interface{ Scan(...any) error }) (*sessionRow, error) {
	var r sessionRow
	err := scanner.Scan(
		&r.sessionID, &r.device, &r.harness, &r.backend, &r.rawID, &r.fullRawID,
		&r.pid, &r.cwd, &r.repo, &r.branch, &r.state, &r.stopReason, &r.closeReason,
		&r.stateChangedAt, &r.pendingActionJSON, &r.capabilitiesJSON,
		&r.title, &r.name, &r.customName, &r.summary, &r.gitStatus, &r.gitDiffStat,
		&r.transcriptPath, &r.liveProgressJSON, &r.lastDigestJSON, &r.turnCount,
		&r.remoteURL, &r.gitRemoteURL, &r.externalLinksJSON, &r.fallbackLinksJSON, &r.rexSession, &r.rexBlock, &r.startedAt, &r.updatedAt,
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

func marshalFallbackLinksJSON(links []FallbackLink) string {
	if len(links) == 0 {
		return "[]"
	}
	clean := make([]FallbackLink, 0, len(links))
	seen := make(map[string]bool, len(links))
	for _, l := range links {
		u := sanitizeRemoteURL(l.URL)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		clean = append(clean, FallbackLink{
			Kind:  cmp.Or(strings.TrimSpace(l.Kind), "remote_ui"),
			Label: TruncateRunes(cmp.Or(strings.TrimSpace(l.Label), "Open"), 64),
			URL:   u,
		})
	}
	if len(clean) == 0 {
		return "[]"
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalFallbackLinksJSON(raw string) []FallbackLink {
	if raw == "" || raw == "[]" {
		return nil
	}
	var out []FallbackLink
	if json.Unmarshal([]byte(raw), &out) != nil || len(out) == 0 {
		return nil
	}
	return out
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
	digest := parseDigest(r.lastDigestJSON)
	derivedLinks := BuildSessionDerivedLinks(r.gitRemoteURL, r.branch, digest)
	storedLinks := unmarshalSessionExternalLinksJSON(r.externalLinksJSON)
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
		LastDigest:      digest,
		TurnCount:       r.turnCount,
		RemoteURL:       r.remoteURL,
		GitRemoteURL:    r.gitRemoteURL,
		ExternalLinks:   events.MergeLinks(maxSessionExternalLinks, storedLinks, derivedLinks),
		FallbackLinks:   unmarshalFallbackLinksJSON(r.fallbackLinksJSON),
		RexSession:      r.rexSession,
		RexBlock:        r.rexBlock,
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
	if strings.EqualFold(u.Hostname(), "antigravity.google") && (strings.HasPrefix(u.Path, "/r/") || strings.HasPrefix(u.Path, "/remote/")) {
		u.Host = "antigravity.google.com"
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
