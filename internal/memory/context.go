package memory

import (
	"cmp"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

func contextScopes(repo, device string) ([]string, string) {
	scopes := []string{"global"}
	var repoScope string
	if r := NormalizeSlug(repo, 80); r != "" {
		if ns, err := NormalizeScope("repo:" + r); err == nil {
			scopes = append(scopes, ns)
			repoScope = ns
		}
	}
	if d := NormalizeSlug(device, 80); d != "" {
		if ns, err := NormalizeScope("device:" + d); err == nil && !slices.Contains(scopes, ns) {
			scopes = append(scopes, ns)
		}
	}
	return scopes, repoScope
}

func (s *Store) queryPinnedAndHotLocked(db *sql.DB, scopes []string, now time.Time) (pinned []Item, hot []Item, err error) {
	ph := strings.Repeat(",?", len(scopes))[1:]
	args := make([]any, 0, len(scopes))
	for _, sc := range scopes {
		args = append(args, sc)
	}
	// Deterministic ordering keeps the LLM prompt prefix cache-stable across turns.
	qPinned := "SELECT " + itemSelectCols + ` FROM memory_nodes m
		WHERE m.status IN ('active', 'dormant') AND m.pinned != 0 AND m.scope IN (` + ph + `)
		ORDER BY m.scope ASC, m.kind ASC, m.key ASC`
	pinned, err = queryItems(db, qPinned, args, false, now)
	if err != nil {
		return nil, nil, err
	}

	qHot := "SELECT " + itemSelectCols + ` FROM memory_nodes m
		WHERE m.status = 'active' AND m.pinned = 0 AND m.kind != 'resource' AND m.scope IN (` + ph + `)
		ORDER BY CASE WHEN m.kind IN ('constraint', 'preference', 'decision') THEN 0 ELSE 1 END,
		         m.scope ASC, m.key ASC
		LIMIT 18`
	hot, err = queryItems(db, qHot, args, false, now)
	if err != nil {
		return nil, nil, err
	}
	return pinned, hot, nil
}

func (s *Store) queryRecentObservationsLocked(db *sql.DB, scopes []string, limit int) ([]Observation, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	ph := strings.Repeat(",?", len(scopes))[1:]
	args := make([]any, 0, len(scopes)+1)
	for _, sc := range scopes {
		args = append(args, sc)
	}
	args = append(args, limit)
	rows, err := db.Query(
		`SELECT `+obsSelectCols+` FROM observations
		 WHERE reflected_at = '' AND scope IN (`+ph+`)
		 ORDER BY observed_at ASC, id ASC LIMIT ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Observation{}
	for rows.Next() {
		o, sErr := scanObservation(rows, false)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func formatPinnedLine(it Item) string {
	text := cmp.Or(it.Summary, DeriveSummary("", it.Body))
	return fmt.Sprintf("- [%s/%s] (%s) %s", it.Scope, it.Key, it.Kind, TruncateRunes(text, MaxSummaryRunes))
}

func formatActiveLine(it Item) string {
	text := cmp.Or(it.Summary, DeriveSummary("", it.Body))
	return fmt.Sprintf("- %s/%s (%s): %s", it.Scope, it.Key, it.Kind, TruncateRunes(text, 150))
}

func formatObservationLine(o Observation) string {
	date := o.ObservedAt
	if len(date) >= 10 {
		date = date[:10]
	}
	ref := ""
	if o.ReferencedAt != "" && len(o.ReferencedAt) >= 10 {
		ref = " (ref " + o.ReferencedAt[:10] + ")"
	}
	return fmt.Sprintf("- [%s %s%s] %s", date, o.Priority, ref, TruncateRunes(strings.Join(strings.Fields(o.Body), " "), 180))
}

// RenderContext renders the cache-stable SessionStart fleet memory prompt block capped at MaxContextBytes.
func (s *Store) RenderContext(repo, device string) (ContextResult, error) {
	scopes, repoScope := contextScopes(repo, device)

	s.mu.Lock()
	db, err := s.dbLocked()
	if err != nil {
		s.mu.Unlock()
		return ContextResult{}, err
	}
	pol := getPolicyLocked(db)
	if !pol.Enabled || !pol.AgentReadEnabled {
		s.mu.Unlock()
		return ContextResult{Scopes: scopes, ReadDisabled: true}, nil
	}
	now := s.now()
	pinned, hot, err := s.queryPinnedAndHotLocked(db, scopes, now)
	if err != nil {
		s.mu.Unlock()
		return ContextResult{}, err
	}
	obsScopes := []string{}
	if repoScope != "" {
		obsScopes = append(obsScopes, repoScope)
	}
	obs, err := s.queryRecentObservationsLocked(db, obsScopes, 8)
	s.mu.Unlock()
	if err != nil {
		return ContextResult{}, err
	}

	saveScope := cmp.Or(repoScope, "global")
	header := fmt.Sprintf("[Fleet Memory] (scopes: %s)", strings.Join(scopes, ", "))
	footer := fmt.Sprintf(
		"Fleet memory (`fleet-memory` skill): `fleet memory search|get|set|link|feedback|rm` — fluid, zero-approval graph memory. "+
			"Save durable preferences, constraints, decisions, or procedures (default %q, `--pinned` for standing rules); link related keys with `--link`.",
		saveScope,
	)

	var body strings.Builder
	body.WriteString(header)
	reserved := len(footer) + 64
	budget := MaxContextBytes - reserved

	truncated := false
	appendLine := func(ln string) bool {
		if body.Len()+len(ln)+1 > budget {
			truncated = true
			return false
		}
		body.WriteByte('\n')
		body.WriteString(ln)
		return true
	}

	if len(pinned) > 0 && appendLine("Pinned rules & preferences:") {
		for _, it := range pinned {
			if !appendLine(formatPinnedLine(it)) {
				break
			}
		}
	}
	if len(hot) > 0 && appendLine("Active graph memories:") {
		for _, it := range hot {
			if !appendLine(formatActiveLine(it)) {
				break
			}
		}
	}
	if len(obs) > 0 && appendLine("Recent observations:") {
		for _, o := range obs {
			if !appendLine(formatObservationLine(o)) {
				break
			}
		}
	}
	if truncated {
		body.WriteString("\n... (truncated; use `fleet memory search`)")
	}
	body.WriteString("\n")
	body.WriteString(footer)

	rendered := body.String()
	if len(rendered) > MaxContextBytes {
		const ellipsis = "…"
		rendered = truncateUTF8Bytes(rendered, MaxContextBytes-len(ellipsis)) + ellipsis
	}
	return ContextResult{
		Scopes:           scopes,
		PinnedCount:      len(pinned),
		ActiveCount:      len(hot),
		ObservationCount: len(obs),
		TotalCount:       len(pinned) + len(hot) + len(obs),
		Rendered:         rendered,
	}, nil
}

func formatContextSections(header string, maxBytes int, pinned, hot []Item, obs []Observation) string {
	var b strings.Builder
	b.WriteString(header)
	truncated := false
	appendLine := func(ln string) bool {
		if b.Len()+len(ln)+1 > maxBytes-64 {
			truncated = true
			return false
		}
		b.WriteByte('\n')
		b.WriteString(ln)
		return true
	}
	if len(pinned) > 0 && appendLine("Pinned rules & preferences:") {
		for _, it := range pinned {
			if !appendLine(formatPinnedLine(it)) {
				break
			}
		}
	}
	if len(hot) > 0 && appendLine("Active commitments, decisions & projects:") {
		for _, it := range hot {
			if !appendLine(formatActiveLine(it)) {
				break
			}
		}
	}
	if len(obs) > 0 && appendLine("Recent observations (append-only log):") {
		for _, o := range obs {
			if !appendLine(formatObservationLine(o)) {
				break
			}
		}
	}
	if truncated {
		b.WriteString("\n... (truncated; use fleet_memory_search)")
	}
	rendered := b.String()
	if len(rendered) > maxBytes {
		const ellipsis = "…"
		rendered = truncateUTF8Bytes(rendered, maxBytes-len(ellipsis)) + ellipsis
	}
	return rendered
}

// RenderAssistantContext renders the deterministic prompt-cache-stable assistant memory prefix,
// combining pinned rules, high-activation assistant/channel nodes, and append-only observations.
func (s *Store) RenderAssistantContext(channelID string) (ContextResult, error) {
	scopes := []string{"global", "assistant"}
	chScope := ""
	if chSlug := NormalizeSlug(channelID, 80); chSlug != "" {
		if ns, err := NormalizeScope("channel:" + chSlug); err == nil {
			scopes = append(scopes, ns)
			chScope = ns
		}
	}

	s.mu.Lock()
	db, err := s.dbLocked()
	if err != nil {
		s.mu.Unlock()
		return ContextResult{}, err
	}
	pol := getPolicyLocked(db)
	if !pol.Enabled || !pol.AgentReadEnabled {
		s.mu.Unlock()
		return ContextResult{Scopes: scopes, ReadDisabled: true}, nil
	}
	now := s.now()
	pinned, hot, err := s.queryPinnedAndHotLocked(db, scopes, now)
	if err != nil {
		s.mu.Unlock()
		return ContextResult{}, err
	}
	obsScopes := []string{"assistant"}
	if chScope != "" {
		obsScopes = append(obsScopes, chScope)
	}
	obs, err := s.queryRecentObservationsLocked(db, obsScopes, 12)
	s.mu.Unlock()
	if err != nil {
		return ContextResult{}, err
	}
	if len(pinned) == 0 && len(hot) == 0 && len(obs) == 0 {
		return ContextResult{Scopes: scopes}, nil
	}

	header := "[Unified Fleet Memory] (scopes: " + strings.Join(scopes, ", ") + ")"
	rendered := formatContextSections(header, MaxAssistantContextBytes, pinned, hot, obs)
	return ContextResult{
		Scopes:           scopes,
		PinnedCount:      len(pinned),
		ActiveCount:      len(hot),
		ObservationCount: len(obs),
		TotalCount:       len(pinned) + len(hot) + len(obs),
		Rendered:         rendered,
	}, nil
}

// RenderTriageContext returns compact structured memory slices for assistant triage routines.
func (s *Store) RenderTriageContext() (map[string]any, error) {
	s.mu.Lock()
	db, err := s.dbLocked()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	pol := getPolicyLocked(db)
	if !pol.Enabled || !pol.AgentReadEnabled {
		s.mu.Unlock()
		return map[string]any{"enabled": pol.Enabled, "agent_read_enabled": pol.AgentReadEnabled}, nil
	}
	now := s.now()
	pinned, hot, err := s.queryPinnedAndHotLocked(db, []string{"global", "assistant"}, now)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	obs, err := s.queryRecentObservationsLocked(db, []string{"assistant"}, 10)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"enabled":      true,
		"pinned":       pinned,
		"active":       hot,
		"observations": obs,
	}, nil
}
