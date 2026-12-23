package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// WorkstreamMatchRules holds deterministic zero-LLM matchers that assign events/packets to a workstream.
type WorkstreamMatchRules struct {
	Repos      []string `json:"repos,omitempty"`
	Categories []string `json:"categories,omitempty"`
	Senders    []string `json:"senders,omitempty"`
	Channels   []string `json:"channels,omitempty"`
	Keywords   []string `json:"keywords,omitempty"`
}

// BriefingWorkstream is a first-class user-controlled top-level stream grouping in the Briefing drawer.
type BriefingWorkstream struct {
	Key          string               `json:"key"`
	Label        string               `json:"label"`
	Description  string               `json:"description,omitempty"`
	MatchRules   WorkstreamMatchRules `json:"match_rules"`
	PriorityBias string               `json:"priority_bias"` // boost | normal | quiet
	Pinned       bool                 `json:"pinned,omitempty"`
	Position     int                  `json:"position"`
	Origin       string               `json:"origin"` // user | repo | auto
	Status       string               `json:"status"` // active | archived
	CreatedAt    string               `json:"created_at"`
	UpdatedAt    string               `json:"updated_at"`
}

var wsSlugBadRE = regexp.MustCompile(`[^a-z0-9]+`)

func normalizeWorkstreamKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "ws:")
	s = strings.TrimPrefix(s, "repo:")
	if _, after, ok := strings.Cut(s, "/"); ok && after != "" {
		s = after
	}
	s = wsSlugBadRE.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	return s
}

func normalizeWorkstreamBias(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "boost", "quiet":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "normal"
	}
}

func normalizeStringSliceLower(raw []string) []string {
	var out []string
	for _, s := range raw {
		if clean := strings.ToLower(strings.TrimSpace(s)); clean != "" && !slices.Contains(out, clean) {
			out = append(out, clean)
		}
	}
	return out
}

func normalizeWorkstreamRules(r WorkstreamMatchRules) WorkstreamMatchRules {
	return WorkstreamMatchRules{
		Repos:      normalizeStringSliceLower(r.Repos),
		Categories: normalizeStringSliceLower(r.Categories),
		Senders:    normalizeStringSliceLower(r.Senders),
		Channels:   normalizeStringSliceLower(r.Channels),
		Keywords:   normalizeStringSliceLower(r.Keywords),
	}
}

func mergeWorkstreamRules(a, b WorkstreamMatchRules) WorkstreamMatchRules {
	return normalizeWorkstreamRules(WorkstreamMatchRules{
		Repos:      append(slices.Clone(a.Repos), b.Repos...),
		Categories: append(slices.Clone(a.Categories), b.Categories...),
		Senders:    append(slices.Clone(a.Senders), b.Senders...),
		Channels:   append(slices.Clone(a.Channels), b.Channels...),
		Keywords:   append(slices.Clone(a.Keywords), b.Keywords...),
	})
}

func scanWorkstream(s rowScanner) (BriefingWorkstream, error) {
	var ws BriefingWorkstream
	var rulesJSON string
	var pinnedInt int
	if err := s.Scan(
		&ws.Key, &ws.Label, &ws.Description, &rulesJSON, &ws.PriorityBias,
		&pinnedInt, &ws.Position, &ws.Origin, &ws.Status, &ws.CreatedAt, &ws.UpdatedAt,
	); err != nil {
		return BriefingWorkstream{}, err
	}
	ws.Pinned = pinnedInt != 0
	if strings.TrimSpace(rulesJSON) != "" {
		_ = json.Unmarshal([]byte(rulesJSON), &ws.MatchRules)
	}
	return ws, nil
}

// ListWorkstreams returns durable workstreams ordered by pinned desc, position asc, label asc.
func (s *Store) ListWorkstreams(includeArchived bool) ([]BriefingWorkstream, error) {
	if s == nil || s.db == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q := `SELECT key, label, description, match_rules_json, priority_bias, pinned, position, origin, status, created_at, updated_at
	      FROM assistant_workstreams`
	if !includeArchived {
		q += ` WHERE status = 'active'`
	}
	q += ` ORDER BY pinned DESC, position ASC, LOWER(label) ASC`
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]BriefingWorkstream, 0)
	for rows.Next() {
		ws, sErr := scanWorkstream(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, ws)
	}
	return out, rows.Err()
}

// GetWorkstream returns one workstream by key or nil if absent.
func (s *Store) GetWorkstream(key string) (*BriefingWorkstream, error) {
	clean := normalizeWorkstreamKey(key)
	if s == nil || s.db == nil || clean == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ws, err := scanWorkstream(s.db.QueryRow(
		`SELECT key, label, description, match_rules_json, priority_bias, pinned, position, origin, status, created_at, updated_at
		 FROM assistant_workstreams WHERE key = ?`, clean,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ws, nil
}

// UpsertWorkstream creates or updates a durable workstream record.
func (s *Store) UpsertWorkstream(ws BriefingWorkstream) (BriefingWorkstream, error) {
	if s == nil || s.db == nil {
		return BriefingWorkstream{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	ws.Key = normalizeWorkstreamKey(cmp.Or(ws.Key, ws.Label))
	if ws.Key == "" {
		return BriefingWorkstream{}, newErr("workstream key or label is required", http.StatusBadRequest)
	}
	ws.Label = truncateText(cmp.Or(strings.TrimSpace(ws.Label), ws.Key), 80)
	ws.Description = truncateText(strings.TrimSpace(ws.Description), 240)
	ws.MatchRules = normalizeWorkstreamRules(ws.MatchRules)
	ws.PriorityBias = normalizeWorkstreamBias(ws.PriorityBias)
	ws.Origin = cmp.Or(strings.ToLower(strings.TrimSpace(ws.Origin)), "user")
	if ws.Status != "archived" {
		ws.Status = "active"
	}
	nowISO := registry.NowISO()
	rulesBytes, _ := json.Marshal(ws.MatchRules)

	s.mu.Lock()
	defer s.mu.Unlock()
	var existingCreated string
	_ = s.db.QueryRow(`SELECT created_at FROM assistant_workstreams WHERE key = ?`, ws.Key).Scan(&existingCreated)
	ws.CreatedAt = cmp.Or(existingCreated, nowISO)
	ws.UpdatedAt = nowISO
	if existingCreated == "" && ws.Position == 0 {
		var maxPos int
		_ = s.db.QueryRow(`SELECT COALESCE(MAX(position), 0) FROM assistant_workstreams`).Scan(&maxPos)
		ws.Position = maxPos + 10
	}
	_, err := s.db.Exec(
		`INSERT INTO assistant_workstreams(
			key, label, description, match_rules_json, priority_bias, pinned, position, origin, status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			label = excluded.label,
			description = excluded.description,
			match_rules_json = excluded.match_rules_json,
			priority_bias = excluded.priority_bias,
			pinned = excluded.pinned,
			position = excluded.position,
			origin = CASE WHEN assistant_workstreams.origin = 'user' THEN 'user' ELSE excluded.origin END,
			status = excluded.status,
			updated_at = excluded.updated_at`,
		ws.Key, ws.Label, ws.Description, string(rulesBytes), ws.PriorityBias,
		boolToSQLInt(ws.Pinned), ws.Position, ws.Origin, ws.Status, ws.CreatedAt, ws.UpdatedAt,
	)
	if err != nil {
		return BriefingWorkstream{}, err
	}
	return ws, nil
}

// ArchiveOrDeleteWorkstream archives (or permanently deletes) a workstream by key.
func (s *Store) ArchiveOrDeleteWorkstream(key string, archive bool) error {
	clean := normalizeWorkstreamKey(key)
	if s == nil || s.db == nil || clean == "" {
		return newErr("workstream key is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if archive {
		_, err := s.db.Exec(`UPDATE assistant_workstreams SET status = 'archived', updated_at = ? WHERE key = ?`, registry.NowISO(), clean)
		return err
	}
	_, err := s.db.Exec(`DELETE FROM assistant_workstreams WHERE key = ?`, clean)
	return err
}

// MergeWorkstreams moves briefings from sourceKey to targetKey, merges match rules, and archives sourceKey.
func (s *Store) MergeWorkstreams(sourceKey, targetKey string) (BriefingWorkstream, int, error) {
	srcKey := normalizeWorkstreamKey(sourceKey)
	dstKey := normalizeWorkstreamKey(targetKey)
	if srcKey == "" || dstKey == "" || srcKey == dstKey {
		return BriefingWorkstream{}, 0, newErr("distinct source_key and target_key are required", http.StatusBadRequest)
	}
	src, err := s.GetWorkstream(srcKey)
	if err != nil {
		return BriefingWorkstream{}, 0, err
	}
	dst, err := s.GetWorkstream(dstKey)
	if err != nil {
		return BriefingWorkstream{}, 0, err
	}
	if dst == nil {
		return BriefingWorkstream{}, 0, newErr(fmt.Sprintf("target workstream %q not found", dstKey), http.StatusNotFound)
	}
	if src != nil {
		dst.MatchRules = mergeWorkstreamRules(dst.MatchRules, src.MatchRules)
		if _, err := s.UpsertWorkstream(*dst); err != nil {
			return BriefingWorkstream{}, 0, err
		}
	}
	nowISO := registry.NowISO()
	s.mu.Lock()
	res, mErr := s.db.Exec(
		`UPDATE assistant_briefing_items
		 SET workstream_key = ?, workstream_label = ?, updated_at = ?
		 WHERE LOWER(workstream_key) = LOWER(?)`,
		dst.Key, dst.Label, nowISO, srcKey,
	)
	if mErr != nil {
		s.mu.Unlock()
		return BriefingWorkstream{}, 0, mErr
	}
	moved, _ := res.RowsAffected()
	_, _ = s.db.Exec(`UPDATE assistant_workstreams SET status = 'archived', updated_at = ? WHERE key = ?`, nowISO, srcKey)
	s.mu.Unlock()
	return *dst, int(moved), nil
}

func workstreamMatchesRules(r WorkstreamMatchRules, repoL, catL, textL, senderL, chanL string) bool {
	for _, mr := range r.Repos {
		if repoL != "" && (repoL == mr || strings.HasSuffix(repoL, "/"+mr) || strings.Contains(repoL, mr)) {
			return true
		}
	}
	for _, ch := range r.Channels {
		clean := strings.TrimPrefix(ch, "#")
		if clean != "" && strings.Contains(chanL, clean) {
			return true
		}
	}
	for _, sd := range r.Senders {
		if sd != "" && (strings.Contains(senderL, sd) || strings.Contains(textL, sd)) {
			return true
		}
	}
	for _, kw := range r.Keywords {
		if kw != "" && strings.Contains(textL, kw) {
			return true
		}
	}
	return catL != "" && slices.Contains(r.Categories, catL)
}

// MatchWorkstreamForPacket runs deterministic Stage-0 matchers against active workstreams.
func MatchWorkstreamForPacket(pkt DigestPacket, workstreams []BriefingWorkstream) (key, label string, matched bool) {
	repoL := strings.ToLower(strings.TrimSpace(pkt.Repo))
	catL := strings.ToLower(strings.TrimSpace(pkt.Category))
	textL := strings.ToLower(pkt.Title + "\n" + pkt.Summary + "\n" + pkt.Subject)
	var senderL, chanL string
	for _, b := range pkt.Bindings {
		if b.ChannelName != "" {
			chanL += " " + strings.ToLower(b.ChannelName)
		}
		if b.ChannelID != "" {
			chanL += " " + strings.ToLower(b.ChannelID)
		}
	}
	for _, re := range pkt.RawEvents {
		if re.Actor != "" {
			senderL += " " + strings.ToLower(re.Actor)
		}
	}

	for _, ws := range workstreams {
		if ws.Status == "active" && workstreamMatchesRules(ws.MatchRules, repoL, catL, textL, senderL, chanL) {
			return ws.Key, ws.Label, true
		}
	}
	return "", "", false
}

// ResolveOrSeedWorkstream returns a deterministic workstream for a packet, auto-seeding repo workstreams when needed.
func (e *Engine) ResolveOrSeedWorkstream(pkt DigestPacket) (key, label string) {
	if e == nil || e.store == nil {
		return fallbackWorkstreamForCategory(pkt.Category, pkt.Repo)
	}
	if pkt.WorkstreamKey != "" {
		return normalizeWorkstreamKey(pkt.WorkstreamKey), cmp.Or(pkt.WorkstreamLabel, pkt.WorkstreamKey)
	}
	list, _ := e.store.ListWorkstreams(false)
	if k, l, ok := MatchWorkstreamForPacket(pkt, list); ok {
		return k, l
	}
	if repo := strings.TrimSpace(pkt.Repo); repo != "" && strings.Contains(repo, "/") {
		k := normalizeWorkstreamKey(repo)
		_, short := "", repo
		if _, after, ok := strings.Cut(repo, "/"); ok && after != "" {
			short = after
		}
		ws, err := e.store.UpsertWorkstream(BriefingWorkstream{
			Key:         k,
			Label:       short,
			Description: "Repository workstream for " + repo,
			MatchRules:  WorkstreamMatchRules{Repos: []string{strings.ToLower(repo)}},
			Origin:      "repo",
			Status:      "active",
		})
		if err == nil {
			return ws.Key, ws.Label
		}
	}
	return fallbackWorkstreamForCategory(pkt.Category, pkt.Repo)
}

func fallbackWorkstreamForCategory(category, repo string) (key, label string) {
	if r := strings.TrimSpace(repo); r != "" {
		label = r
		if _, after, ok := strings.Cut(r, "/"); ok && after != "" {
			label = after
		}
		return normalizeWorkstreamKey(r), label
	}
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "calendar":
		return "schedule", "Schedule"
	case "signal", "imessage", "discord":
		return "personal", "Personal & Social"
	case "mail":
		return "inbox", "Inbox"
	case "rss":
		return "reading", "Reading"
	case "infra":
		return "infra", "Infra"
	case "github", "agent":
		return "engineering", "Engineering"
	default:
		return "general", "General"
	}
}

// AssignBriefingWorkstream moves a briefing card to a workstream, pins it, and optionally records a deterministic rule.
func (e *Engine) AssignBriefingWorkstream(briefingID, wsKey, wsLabel string, pin, rememberRule bool) (BriefingItem, BriefingWorkstream, error) {
	if e == nil || e.store == nil {
		return BriefingItem{}, BriefingWorkstream{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	brief, err := e.store.GetBriefingItem(briefingID)
	if err != nil {
		return BriefingItem{}, BriefingWorkstream{}, err
	}
	if brief == nil {
		return BriefingItem{}, BriefingWorkstream{}, newErr("briefing not found", http.StatusNotFound)
	}
	key := normalizeWorkstreamKey(cmp.Or(wsKey, wsLabel))
	if key == "" {
		return BriefingItem{}, BriefingWorkstream{}, newErr("workstream_key is required", http.StatusBadRequest)
	}
	ws, _ := e.store.GetWorkstream(key)
	if ws == nil {
		created, cErr := e.store.UpsertWorkstream(BriefingWorkstream{
			Key:    key,
			Label:  cmp.Or(strings.TrimSpace(wsLabel), key),
			Origin: "user",
			Status: "active",
		})
		if cErr != nil {
			return BriefingItem{}, BriefingWorkstream{}, cErr
		}
		ws = &created
	}
	if rememberRule {
		ws.MatchRules = appendBriefingMatchRule(ws.MatchRules, *brief)
		if saved, sErr := e.store.UpsertWorkstream(*ws); sErr == nil {
			ws = &saved
		}
	}
	var pins []string
	if pin {
		pins = []string{"workstream"}
	}
	updated, uErr := e.store.UpdateBriefingFromTriage(brief.ID, BriefingUpdatePatch{
		WorkstreamKey:       ws.Key,
		WorkstreamLabel:     ws.Label,
		PinFields:           pins,
		ForcePinnedOverride: true,
	}, "", "")
	if uErr != nil {
		return BriefingItem{}, BriefingWorkstream{}, uErr
	}
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "workstream_moved", "id": updated.ID, "item": updated}})
	return updated, *ws, nil
}

func appendBriefingMatchRule(rules WorkstreamMatchRules, brief BriefingItem) WorkstreamMatchRules {
	for _, tr := range brief.Tracks {
		if strings.Contains(tr.Repo, "/") {
			rules.Repos = append(rules.Repos, strings.ToLower(strings.TrimSpace(tr.Repo)))
			return normalizeWorkstreamRules(rules)
		}
	}
	for _, b := range brief.Bindings {
		if b.ChannelName != "" {
			rules.Channels = append(rules.Channels, strings.ToLower(strings.TrimSpace(b.ChannelName)))
			return normalizeWorkstreamRules(rules)
		}
		if b.ChannelID != "" {
			rules.Channels = append(rules.Channels, strings.ToLower(strings.TrimSpace(b.ChannelID)))
			return normalizeWorkstreamRules(rules)
		}
	}
	if brief.Subject != "" && !sharedSubject(brief.Subject) {
		rules.Keywords = append(rules.Keywords, strings.ToLower(strings.TrimSpace(brief.Subject)))
	}
	return normalizeWorkstreamRules(rules)
}

func buildWorkstreamPromptViews(list []BriefingWorkstream) []map[string]any {
	if len(list) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, min(len(list), 24))
	for _, ws := range list {
		if ws.Status != "active" {
			continue
		}
		m := map[string]any{
			"key":   ws.Key,
			"label": ws.Label,
		}
		if ws.Description != "" {
			m["description"] = ws.Description
		}
		if ws.PriorityBias != "" && ws.PriorityBias != "normal" {
			m["priority_bias"] = ws.PriorityBias
		}
		out = append(out, m)
		if len(out) >= 24 {
			break
		}
	}
	return out
}
