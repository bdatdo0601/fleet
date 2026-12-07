package agents

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/paths"
)

var (
	rawIDBadRE = regexp.MustCompile(`[^a-zA-Z0-9_-]`)
	slugWordRE = regexp.MustCompile(`[a-z0-9]+`)
)

// IsWaitingState reports whether state is a user-blocked waiting state.
func IsWaitingState(state string) bool {
	return state == "waiting_permission" || state == "waiting_question"
}

// IsValidState reports whether state is a valid v2 session state.
func IsValidState(state string) bool {
	switch state {
	case "working", "waiting_permission", "waiting_question", "waiting_process", "idle", "closed":
		return true
	}
	return false
}

// IsValidStateFilter reports whether state is a valid list filter.
func IsValidStateFilter(state string) bool {
	return IsValidState(state) || state == "waiting"
}

// TruncateRunes truncates s to at most maxRunes Unicode code points.
func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

// NormalizeRawID sanitizes a provider raw session id and truncates to 12 chars.
func NormalizeRawID(rawID string) (string, error) {
	cleaned := rawIDBadRE.ReplaceAllString(rawID, "")
	if cleaned == "" {
		return "", newAgentErr("session raw_id must not be empty", 400)
	}
	if len(cleaned) > 12 {
		cleaned = cleaned[:12]
	}
	return cleaned, nil
}

// MakeSessionID constructs `<device>:<harness>:<short_id>`.
func MakeSessionID(device, harness, rawID string) (string, string, error) {
	if !paths.ValidHarness(harness) {
		return "", "", newAgentErr(fmt.Sprintf("unknown harness %q", harness), 400)
	}
	short, err := NormalizeRawID(rawID)
	if err != nil {
		return "", "", err
	}
	return fmt.Sprintf("%s:%s:%s", device, harness, short), short, nil
}

// SlugifyName converts arbitrary title/name text into a hyphenated lowercase handle.
func SlugifyName(text string, maxWords, maxLen int) string {
	if maxWords <= 0 {
		maxWords = 5
	}
	if maxLen <= 0 {
		maxLen = 32
	}
	tokens := slugWordRE.FindAllString(strings.ToLower(text), -1)
	if len(tokens) == 0 {
		return ""
	}
	if len(tokens) > maxWords {
		tokens = tokens[:maxWords]
	}
	slug := strings.Join(tokens, "-")
	if len(slug) > maxLen {
		slug = slug[:maxLen]
	}
	return strings.TrimRight(slug, "-")
}

// AssistantSessionID constructs the virtual peer session ID for an assistant channel.
func AssistantSessionID(channel string) string {
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "general"
	}
	return AssistantSessionPrefix + ch
}

// ParseAssistantTarget extracts the assistant channel name from `assistant:<channel>` or `assistant`.
func ParseAssistantTarget(target string) (string, bool) {
	clean := strings.TrimSpace(target)
	if strings.EqualFold(clean, AssistantDevice) {
		return "general", true
	}
	if rest, ok := strings.CutPrefix(clean, AssistantSessionPrefix); ok {
		ch := strings.TrimSpace(rest)
		if ch == "" {
			ch = "general"
		}
		return ch, true
	}
	return "", false
}

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
}

func (h *Hub) uniqueAutoNameLocked(q querier, base, device, excludeSID string) (string, error) {
	if base == "" {
		return "", nil
	}
	rows, err := q.Query(
		"SELECT LOWER(name) FROM sessions WHERE device = ? AND state != 'closed' AND session_id != ? AND name != ''",
		device, excludeSID,
	)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	taken := map[string]bool{}
	for rows.Next() {
		var lname string
		if err := rows.Scan(&lname); err != nil {
			return "", err
		}
		taken[lname] = true
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if !taken[strings.ToLower(base)] {
		return base, nil
	}
	for n := 2; ; n++ {
		suffix := fmt.Sprintf("-%d", n)
		prefixMax := max(32-len(suffix), 1)
		pref := base
		if len(pref) > prefixMax {
			pref = pref[:prefixMax]
		}
		pref = strings.TrimRight(pref, "-")
		candidate := pref + suffix
		if !taken[strings.ToLower(candidate)] {
			return candidate, nil
		}
	}
}

func (h *Hub) resolveTitleAndNameLocked(
	q querier,
	device, sessionID, repo string,
	title, name *string,
	explicitName bool,
	baseTitle, baseName string,
	baseCustom int,
) (string, string, int, error) {
	effTitle := baseTitle
	if title != nil && strings.TrimSpace(*title) != "" {
		effTitle = TruncateRunes(strings.TrimSpace(*title), 160)
	}
	if baseCustom != 0 {
		return effTitle, baseName, 1, nil
	}
	if name != nil && strings.TrimSpace(*name) != "" {
		if explicitName {
			if slug := SlugifyName(*name, 10, 64); slug != "" {
				return effTitle, slug, 0, nil
			}
		} else if slug := SlugifyName(*name, 5, 32); slug != "" {
			uniq, err := h.uniqueAutoNameLocked(q, slug, device, sessionID)
			return effTitle, uniq, 0, err
		}
	}
	if effTitle != "" && (effTitle != baseTitle || baseName == "") {
		slug := SlugifyName(effTitle, 5, 32)
		if slug != "" {
			uniq, err := h.uniqueAutoNameLocked(q, slug, device, sessionID)
			return effTitle, uniq, 0, err
		}
	}
	if baseName == "" && repo != "" {
		slug := SlugifyName(repo, 5, 32)
		if slug != "" {
			uniq, err := h.uniqueAutoNameLocked(q, slug, device, sessionID)
			return effTitle, uniq, 0, err
		}
	}
	return effTitle, baseName, 0, nil
}

func validateSessionName(newName string) (string, error) {
	raw := strings.ToLower(strings.TrimSpace(newName))
	if strings.HasPrefix(raw, "repo:") || strings.HasPrefix(raw, "device:") {
		return "", newAgentErr("invalid session name", 400)
	}
	slug := SlugifyName(newName, 6, 40)
	if slug == "" || slug == "all" {
		return "", newAgentErr("session name must contain letters or digits and cannot be reserved", 400)
	}
	return slug, nil
}

func narrowBestSession(matches []*sessionRow, target string) (*sessionRow, error) {
	if len(matches) == 1 {
		return matches[0], nil
	}
	nowUTC := time.Now().UTC().Truncate(time.Second)
	var live []*sessionRow
	for _, r := range matches {
		age := max(int(nowUTC.Sub(parseTS(r.updatedAt)).Seconds()), 0)
		if isLiveRow(r.state, age) {
			live = append(live, r)
		}
	}
	if len(live) == 1 {
		return live[0], nil
	}
	pool := matches
	if len(live) > 1 {
		pool = live
	}
	labels := make([]string, 0, len(pool))
	for _, r := range pool {
		if r.name != "" {
			labels = append(labels, fmt.Sprintf("%s/%s (%s)", r.device, r.name, r.sessionID))
		} else {
			labels = append(labels, r.sessionID)
		}
	}
	return nil, newAgentErr(fmt.Sprintf("ambiguous session %q matches: %s", target, strings.Join(labels, ", ")), 409)
}

func (h *Hub) resolveSessionRowLocked(target string) (*sessionRow, error) {
	clean := strings.TrimSpace(target)
	if clean == "" {
		return nil, newAgentErr("session target is required", 400)
	}
	if exact, err := scanSessionRow(h.db.QueryRow("SELECT "+sessionCols+" FROM sessions WHERE session_id = ?", clean)); err != nil {
		return nil, err
	} else if exact != nil {
		return exact, nil
	}

	rows, err := h.db.Query("SELECT " + sessionCols + " FROM sessions ORDER BY updated_at DESC")
	if err != nil {
		return nil, err
	}
	all, err := scanAllSessionRows(rows)
	if err != nil {
		return nil, err
	}

	lower := strings.ToLower(clean)
	devFilter, namePart, hasSlash := strings.Cut(clean, "/")
	var byName, byTitle, byRaw []*sessionRow
	for i := range all {
		r := &all[i]
		if hasSlash {
			if strings.EqualFold(r.device, devFilter) && strings.EqualFold(r.name, namePart) {
				byName = append(byName, r)
			}
			continue
		}
		if r.name != "" && strings.EqualFold(r.name, clean) {
			byName = append(byName, r)
		}
		if r.title != "" && strings.EqualFold(r.title, clean) {
			byTitle = append(byTitle, r)
		}
		if strings.EqualFold(r.rawID, clean) || strings.EqualFold(r.fullRawID, clean) || strings.HasPrefix(strings.ToLower(r.fullRawID), lower) {
			byRaw = append(byRaw, r)
		}
	}
	for _, group := range [][]*sessionRow{byName, byTitle, byRaw} {
		if len(group) > 0 {
			return narrowBestSession(group, clean)
		}
	}
	return nil, newAgentErr(fmt.Sprintf("session %q not found", clean), 404)
}

// ResolveCallerSession resolves a caller session by explicit ID or most recent live session on device/harness/cwd.
func (h *Hub) ResolveCallerSession(device, harness string, explicitID *string, cwd string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkOpenLocked(); err != nil {
		return "", err
	}
	if explicitID != nil && strings.TrimSpace(*explicitID) != "" {
		raw := strings.TrimSpace(*explicitID)
		if row, err := h.resolveSessionRowLocked(raw); err == nil && row != nil {
			if row.device != device {
				return "", newAgentErr("session belongs to another device", 403)
			}
			return row.sessionID, nil
		}
		if strings.HasPrefix(raw, device+":") {
			return raw, nil
		}
		if norm, ok := NormalizeProvider(harness); ok {
			sid, _, err := MakeSessionID(device, norm, raw)
			if err == nil {
				return sid, nil
			}
		}
	}
	normHarness, ok := NormalizeProvider(harness)
	if !ok {
		normHarness = "claude"
	}
	rows, err := h.db.Query(
		"SELECT "+sessionCols+" FROM sessions WHERE device = ? AND harness = ? AND state != 'closed' ORDER BY updated_at DESC",
		device, normHarness,
	)
	if err != nil {
		return "", err
	}
	cands, err := scanAllSessionRows(rows)
	if err != nil {
		return "", err
	}
	cleanCWD := strings.TrimRight(strings.TrimSpace(cwd), "/")
	for i := range cands {
		if cleanCWD != "" && strings.TrimRight(cands[i].cwd, "/") == cleanCWD {
			return cands[i].sessionID, nil
		}
	}
	if len(cands) > 0 {
		return cands[0].sessionID, nil
	}
	return fmt.Sprintf("%s:%s:cli", device, normHarness), nil
}
