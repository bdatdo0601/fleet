package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/google/uuid"
)

const triageRuleSelectCols = `
	id, position, name, enabled, origin, match_expr, action, action_params_json,
	reason, expires_at, hit_count, last_hit_at, created_at, updated_at`

func validTriageRuleAction(action string) bool {
	switch action {
	case TriageRuleActionNoise,
		TriageRuleActionResolveBriefing,
		TriageRuleActionSurfaceBriefing,
		TriageRuleActionEscalateTopic,
		TriageRuleActionDeferToSchedule,
		TriageRuleActionPassToLLM:
		return true
	default:
		return false
	}
}

func scanTriageRule(scanner rowScanner) (TriageRule, error) {
	var r TriageRule
	var enabledInt int
	var paramsJSON string
	if err := scanner.Scan(
		&r.ID, &r.Position, &r.Name, &enabledInt, &r.Origin, &r.MatchExpr,
		&r.Action, &paramsJSON, &r.Reason, &r.ExpiresAt, &r.HitCount, &r.LastHitAt,
		&r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return TriageRule{}, err
	}
	r.Enabled = enabledInt != 0
	r.Origin = cmp.Or(strings.TrimSpace(r.Origin), TriageRuleOriginUser)
	if strings.TrimSpace(paramsJSON) != "" && strings.TrimSpace(paramsJSON) != "{}" {
		_ = json.Unmarshal([]byte(paramsJSON), &r.ActionParams)
	}
	return r, nil
}

// ListTriageRules returns all ordered triage rules from SQLite.
func (s *Store) ListTriageRules() ([]TriageRule, error) {
	if s == nil || s.db == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT ` + triageRuleSelectCols + ` FROM assistant_triage_rules ORDER BY position ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]TriageRule, 0)
	for rows.Next() {
		r, err := scanTriageRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetTriageRule returns one triage rule by ID.
func (s *Store) GetTriageRule(id string) (*TriageRule, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := scanTriageRule(s.db.QueryRow(`SELECT `+triageRuleSelectCols+` FROM assistant_triage_rules WHERE id = ?`, cleanID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// UpsertTriageRule validates and persists one ordered triage rule.
func (s *Store) UpsertTriageRule(rule TriageRule) (TriageRule, error) {
	if s == nil || s.db == nil {
		return TriageRule{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	rule.ID = strings.TrimSpace(rule.ID)
	rule.Name = strings.TrimSpace(rule.Name)
	rule.MatchExpr = strings.TrimSpace(rule.MatchExpr)
	rule.Action = strings.ToLower(strings.TrimSpace(rule.Action))
	rule.Reason = strings.TrimSpace(rule.Reason)
	rule.ExpiresAt = strings.TrimSpace(rule.ExpiresAt)
	if rule.Name == "" {
		return TriageRule{}, newErr("rule name is required", http.StatusBadRequest)
	}
	if rule.MatchExpr == "" {
		return TriageRule{}, newErr("match_expr is required", http.StatusBadRequest)
	}
	if _, err := CompileTriageRuleExpr(rule.MatchExpr); err != nil {
		return TriageRule{}, newErr(fmt.Sprintf("invalid match_expr: %v", err), http.StatusBadRequest)
	}
	if !validTriageRuleAction(rule.Action) {
		return TriageRule{}, newErr(fmt.Sprintf("unsupported triage action %q", rule.Action), http.StatusBadRequest)
	}
	if rule.Origin != TriageRuleOriginBuiltin {
		rule.Origin = TriageRuleOriginUser
	}
	if rule.ID == "" {
		rule.ID = "rule-" + uuid.NewString()[:8]
	}

	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, err := scanTriageRule(s.db.QueryRow(`SELECT `+triageRuleSelectCols+` FROM assistant_triage_rules WHERE id = ?`, rule.ID))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return TriageRule{}, err
	}
	if err == nil {
		rule.Origin = existing.Origin
		rule.CreatedAt = existing.CreatedAt
		rule.HitCount = existing.HitCount
		rule.LastHitAt = existing.LastHitAt
		if rule.Position <= 0 {
			rule.Position = existing.Position
		}
	} else {
		rule.CreatedAt = now
		if rule.Position <= 0 {
			var maxPos int
			_ = s.db.QueryRow(`SELECT COALESCE(MAX(position), 0) FROM assistant_triage_rules`).Scan(&maxPos)
			rule.Position = maxPos + 10
		}
	}
	rule.UpdatedAt = now
	paramsRaw, err := json.Marshal(rule.ActionParams)
	if err != nil {
		return TriageRule{}, err
	}
	if _, err := s.db.Exec(
		`INSERT INTO assistant_triage_rules(
			id, position, name, enabled, origin, match_expr, action, action_params_json,
			reason, expires_at, hit_count, last_hit_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			position = excluded.position,
			name = excluded.name,
			enabled = excluded.enabled,
			match_expr = excluded.match_expr,
			action = excluded.action,
			action_params_json = excluded.action_params_json,
			reason = excluded.reason,
			expires_at = excluded.expires_at,
			updated_at = excluded.updated_at`,
		rule.ID, rule.Position, rule.Name, boolToSQLInt(rule.Enabled), rule.Origin,
		rule.MatchExpr, rule.Action, string(paramsRaw), rule.Reason, rule.ExpiresAt,
		rule.HitCount, rule.LastHitAt, rule.CreatedAt, rule.UpdatedAt,
	); err != nil {
		return TriageRule{}, err
	}
	return rule, nil
}

// DeleteTriageRule removes one triage rule by ID.
func (s *Store) DeleteTriageRule(id string) error {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if cleanID == "" {
		return newErr("rule id is required", http.StatusBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM assistant_triage_rules WHERE id = ?`, cleanID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(fmt.Sprintf("rule %q not found", cleanID), http.StatusNotFound)
	}
	return nil
}

// ReorderTriageRules reassigns ascending positions (10, 20, ...) matching orderedIDs.
func (s *Store) ReorderTriageRules(orderedIDs []string) error {
	if s == nil || s.db == nil {
		return newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := registry.NowISO()
	pos := 10
	seen := make(map[string]bool, len(orderedIDs))
	for _, rawID := range orderedIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if _, err := tx.Exec(`UPDATE assistant_triage_rules SET position = ?, updated_at = ? WHERE id = ?`, pos, now, id); err != nil {
			return err
		}
		pos += 10
	}
	return tx.Commit()
}

// ResetBuiltinTriageRules restores all built-in rules to their defaults while keeping user rules.
func (s *Store) ResetBuiltinTriageRules() ([]TriageRule, error) {
	if s == nil || s.db == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	if _, err := s.db.Exec(`DELETE FROM assistant_triage_rules WHERE origin = ?`, TriageRuleOriginBuiltin); err != nil {
		return nil, err
	}
	for _, seed := range builtinTriageRuleSeeds {
		paramsRaw, err := json.Marshal(seed.ActionParams)
		if err != nil {
			return nil, err
		}
		if _, err := s.db.Exec(
			`INSERT OR REPLACE INTO assistant_triage_rules(
				id, position, name, enabled, origin, match_expr, action, action_params_json, reason, expires_at, hit_count, last_hit_at, created_at, updated_at
			) VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, '', 0, '', ?, ?)`,
			seed.ID, seed.Position, seed.Name, TriageRuleOriginBuiltin, seed.MatchExpr, seed.Action, string(paramsRaw), seed.Reason, now, now,
		); err != nil {
			return nil, err
		}
	}
	rows, err := s.db.Query(`SELECT ` + triageRuleSelectCols + ` FROM assistant_triage_rules ORDER BY position ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]TriageRule, 0)
	for rows.Next() {
		r, err := scanTriageRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecordTriageRuleHit increments hit_count and stamps last_hit_at for matched rules.
func (s *Store) RecordTriageRuleHit(ruleID, atISO string) error {
	cleanID := strings.TrimSpace(ruleID)
	if s == nil || s.db == nil || cleanID == "" {
		return nil
	}
	ts := cmp.Or(strings.TrimSpace(atISO), registry.NowISO())
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`UPDATE assistant_triage_rules SET hit_count = hit_count + 1, last_hit_at = ? WHERE id = ?`,
		ts, cleanID,
	)
	return err
}

// PruneExpiredTriageRules deletes temporary rules whose expires_at is in the past.
func (s *Store) PruneExpiredTriageRules(now time.Time) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	nowISO := formatTimerUTC(now.UTC())
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM assistant_triage_rules WHERE expires_at != '' AND expires_at <= ?`, nowISO)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ListTriageRuleSuggestions returns opt-in rule suggestions filtered by status.
func (s *Store) ListTriageRuleSuggestions(status string, limit int) ([]TriageRuleSuggestion, error) {
	if s == nil || s.db == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	if limit <= 0 {
		limit = 50
	}
	cleanStatus := strings.TrimSpace(status)
	s.mu.Lock()
	defer s.mu.Unlock()
	var (
		rows *sql.Rows
		err  error
	)
	if cleanStatus != "" {
		rows, err = s.db.Query(
			`SELECT id, digest_id, name, match_expr, action, action_params_json, reason, status, created_at, updated_at
			 FROM assistant_triage_suggestions WHERE status = ? ORDER BY created_at DESC LIMIT ?`,
			cleanStatus, limit,
		)
	} else {
		rows, err = s.db.Query(
			`SELECT id, digest_id, name, match_expr, action, action_params_json, reason, status, created_at, updated_at
			 FROM assistant_triage_suggestions ORDER BY created_at DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]TriageRuleSuggestion, 0)
	for rows.Next() {
		var item TriageRuleSuggestion
		var paramsJSON string
		if err := rows.Scan(&item.ID, &item.DigestID, &item.Name, &item.MatchExpr, &item.Action, &paramsJSON, &item.Reason, &item.Status, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		if strings.TrimSpace(paramsJSON) != "" && strings.TrimSpace(paramsJSON) != "{}" {
			_ = json.Unmarshal([]byte(paramsJSON), &item.ActionParams)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// CreateTriageRuleSuggestion inserts a pending suggestion if match_expr compiles cleanly.
func (s *Store) CreateTriageRuleSuggestion(item TriageRuleSuggestion) (TriageRuleSuggestion, error) {
	if s == nil || s.db == nil {
		return TriageRuleSuggestion{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item.Name = strings.TrimSpace(item.Name)
	item.MatchExpr = strings.TrimSpace(item.MatchExpr)
	item.Action = strings.ToLower(strings.TrimSpace(item.Action))
	if item.Name == "" || item.MatchExpr == "" || !validTriageRuleAction(item.Action) {
		return TriageRuleSuggestion{}, newErr("invalid rule suggestion", http.StatusBadRequest)
	}
	if _, err := CompileTriageRuleExpr(item.MatchExpr); err != nil {
		return TriageRuleSuggestion{}, newErr(fmt.Sprintf("invalid match_expr: %v", err), http.StatusBadRequest)
	}
	if item.ID == "" {
		item.ID = "sug-" + uuid.NewString()[:8]
	}
	now := registry.NowISO()
	item.Status = "pending"
	item.CreatedAt = now
	item.UpdatedAt = now
	paramsRaw, _ := json.Marshal(item.ActionParams)

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(
		`INSERT INTO assistant_triage_suggestions(
			id, digest_id, name, match_expr, action, action_params_json, reason, status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.DigestID, item.Name, item.MatchExpr, item.Action, string(paramsRaw), item.Reason, item.Status, item.CreatedAt, item.UpdatedAt,
	); err != nil {
		return TriageRuleSuggestion{}, err
	}
	return item, nil
}

// AcceptTriageRuleSuggestion promotes a pending suggestion to an enabled user rule.
func (s *Store) AcceptTriageRuleSuggestion(id string) (TriageRule, TriageRuleSuggestion, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return TriageRule{}, TriageRuleSuggestion{}, newErr("suggestion not found", http.StatusNotFound)
	}
	s.mu.Lock()
	var sug TriageRuleSuggestion
	var paramsJSON string
	err := s.db.QueryRow(
		`SELECT id, digest_id, name, match_expr, action, action_params_json, reason, status, created_at, updated_at
		 FROM assistant_triage_suggestions WHERE id = ?`,
		cleanID,
	).Scan(&sug.ID, &sug.DigestID, &sug.Name, &sug.MatchExpr, &sug.Action, &paramsJSON, &sug.Reason, &sug.Status, &sug.CreatedAt, &sug.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		s.mu.Unlock()
		return TriageRule{}, TriageRuleSuggestion{}, newErr("suggestion not found", http.StatusNotFound)
	}
	if err != nil {
		s.mu.Unlock()
		return TriageRule{}, TriageRuleSuggestion{}, err
	}
	if strings.TrimSpace(paramsJSON) != "" && strings.TrimSpace(paramsJSON) != "{}" {
		_ = json.Unmarshal([]byte(paramsJSON), &sug.ActionParams)
	}
	now := registry.NowISO()
	sug.Status = "accepted"
	sug.UpdatedAt = now
	_, err = s.db.Exec(`UPDATE assistant_triage_suggestions SET status = 'accepted', updated_at = ? WHERE id = ?`, now, cleanID)
	s.mu.Unlock()
	if err != nil {
		return TriageRule{}, TriageRuleSuggestion{}, err
	}
	rule, err := s.UpsertTriageRule(TriageRule{
		Name:         sug.Name,
		Enabled:      true,
		Origin:       TriageRuleOriginUser,
		MatchExpr:    sug.MatchExpr,
		Action:       sug.Action,
		ActionParams: sug.ActionParams,
		Reason:       sug.Reason,
	})
	return rule, sug, err
}

// DismissTriageRuleSuggestion marks a suggestion as dismissed.
func (s *Store) DismissTriageRuleSuggestion(id string) (TriageRuleSuggestion, error) {
	cleanID := strings.TrimSpace(id)
	if s == nil || s.db == nil || cleanID == "" {
		return TriageRuleSuggestion{}, newErr("suggestion not found", http.StatusNotFound)
	}
	now := registry.NowISO()
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE assistant_triage_suggestions SET status = 'dismissed', updated_at = ? WHERE id = ?`, now, cleanID)
	if err != nil {
		return TriageRuleSuggestion{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return TriageRuleSuggestion{}, newErr("suggestion not found", http.StatusNotFound)
	}
	var sug TriageRuleSuggestion
	var paramsJSON string
	err = s.db.QueryRow(
		`SELECT id, digest_id, name, match_expr, action, action_params_json, reason, status, created_at, updated_at
		 FROM assistant_triage_suggestions WHERE id = ?`,
		cleanID,
	).Scan(&sug.ID, &sug.DigestID, &sug.Name, &sug.MatchExpr, &sug.Action, &paramsJSON, &sug.Reason, &sug.Status, &sug.CreatedAt, &sug.UpdatedAt)
	if strings.TrimSpace(paramsJSON) != "" && strings.TrimSpace(paramsJSON) != "{}" {
		_ = json.Unmarshal([]byte(paramsJSON), &sug.ActionParams)
	}
	return sug, err
}
