package assistant

import (
	"cmp"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// GetActiveTopicFrontierGrant returns an active grant for (channelID, topicID), checking channel-wide fallback when needed.
func (s *Store) GetActiveTopicFrontierGrant(channelID, topicID string, epoch int, now time.Time) (*FrontierGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	effEpoch := max(epoch, 1)

	lookup := func(tid string) (*FrontierGrant, error) {
		var g FrontierGrant
		err := s.db.QueryRow(
			`SELECT channel_id, topic_id, context_epoch, topic_summary, turns_used, max_turns,
			        cost_usd, max_cost_usd, expires_at, created_at, updated_at
			 FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`,
			cleanCh, tid,
		).Scan(
			&g.ChannelID, &g.TopicID, &g.ContextEpoch, &g.TopicSummary, &g.TurnsUsed, &g.MaxTurns,
			&g.CostUSD, &g.MaxCostUSD, &g.ExpiresAt, &g.CreatedAt, &g.UpdatedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if g.ContextEpoch != effEpoch || g.TurnsUsed >= g.MaxTurns || g.CostUSD >= g.MaxCostUSD {
			return nil, nil
		}
		exp, pErr := time.Parse(time.RFC3339, g.ExpiresAt)
		if pErr == nil && now.UTC().Before(exp.UTC()) {
			return &g, nil
		}
		return nil, nil
	}

	if cleanTop != "" {
		if g, err := lookup(cleanTop); err != nil || g != nil {
			return g, err
		}
		return lookup("")
	}
	if g, err := lookup(""); err != nil || g != nil {
		return g, err
	}
	var latestTopicID string
	if err := s.db.QueryRow(
		`SELECT topic_id FROM assistant_messages WHERE channel_id = ? AND context_epoch = ? AND topic_id != '' ORDER BY id DESC LIMIT 1`,
		cleanCh, effEpoch,
	).Scan(&latestTopicID); err == nil && latestTopicID != "" {
		return lookup(latestTopicID)
	}
	return nil, nil
}

// RecordTopicFrontierGrantUsage increments turns_used and cost_usd for (channelID, topicID) or channel-wide fallback.
func (s *Store) RecordTopicFrontierGrantUsage(channelID, topicID string, addCostUSD float64, newExpiresAt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	now := registry.NowISO()
	exp := normalizeUTCISO(newExpiresAt)
	res, err := s.db.Exec(
		`UPDATE assistant_frontier_grants
		 SET turns_used = turns_used + 1,
		     cost_usd = cost_usd + ?,
		     expires_at = CASE WHEN ? != '' THEN ? ELSE expires_at END,
		     updated_at = ?
		 WHERE channel_id = ? AND topic_id = ?`,
		max(addCostUSD, 0.0), exp, exp, now, cleanCh, cleanTop,
	)
	if err != nil || cleanTop == "" {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = s.db.Exec(
			`UPDATE assistant_frontier_grants
			 SET turns_used = turns_used + 1,
			     cost_usd = cost_usd + ?,
			     expires_at = CASE WHEN ? != '' THEN ? ELSE expires_at END,
			     updated_at = ?
			 WHERE channel_id = ? AND topic_id = ''`,
			max(addCostUSD, 0.0), exp, exp, now, cleanCh,
		)
	}
	return err
}

// DeleteTopicFrontierGrant removes a specific topic's grant (or all grants for channelID when topicID is empty).
func (s *Store) DeleteTopicFrontierGrant(channelID, topicID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	if cleanTop != "" {
		_, err := s.db.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ? AND topic_id = ?`, cleanCh, cleanTop)
		return err
	}
	_, err := s.db.Exec(`DELETE FROM assistant_frontier_grants WHERE channel_id = ?`, cleanCh)
	return err
}

func isAuthGrantExpired(g AuthGrant, epoch int, now time.Time) bool {
	if g.ContextEpoch != epoch || g.Scope != AuthGrantScopeDomain || strings.TrimSpace(g.Domain) == "" || g.Domain == "host" {
		return true
	}
	switch g.Mode {
	case AuthGrantModeTTL15m, AuthGrantModeTTL30m, AuthGrantModeTTL2h:
		exp, err := time.Parse(time.RFC3339, g.ExpiresAt)
		return err != nil || !now.Before(exp)
	case AuthGrantModeTopic:
		return strings.TrimSpace(g.TopicID) == ""
	case AuthGrantModeSession:
		return strings.TrimSpace(g.TopicID) != ""
	default:
		return true
	}
}

func scanAuthGrant(row interface{ Scan(...any) error }) (AuthGrant, error) {
	var g AuthGrant
	err := row.Scan(
		&g.ChannelID, &g.TopicID, &g.Domain, &g.ContextEpoch, &g.Mode, &g.Scope,
		&g.Purpose, &g.ApprovalID, &g.GrantedBy, &g.ExpiresAt, &g.CreatedAt, &g.UpdatedAt,
	)
	return g, err
}

// UpsertAuthGrant stores or refreshes a domain-scoped authorization grant.
func (s *Store) UpsertAuthGrant(g AuthGrant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store is closed")
	}
	dom := strings.ToLower(strings.TrimSpace(g.Domain))
	if dom == "" || dom == "host" {
		return newErr("grant domain must be a non-host HITL domain", http.StatusBadRequest)
	}
	now := registry.NowISO()
	chID := cmp.Or(strings.TrimSpace(g.ChannelID), "general")
	topID := strings.TrimSpace(g.TopicID)
	scope := cmp.Or(strings.TrimSpace(g.Scope), AuthGrantScopeDomain)
	_, err := s.db.Exec(
		`INSERT INTO assistant_auth_grants(
			channel_id, topic_id, domain, context_epoch, mode, scope, purpose, approval_id, granted_by, expires_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, topic_id, domain) DO UPDATE SET
			context_epoch = excluded.context_epoch,
			mode = excluded.mode,
			scope = excluded.scope,
			purpose = excluded.purpose,
			approval_id = excluded.approval_id,
			granted_by = excluded.granted_by,
			expires_at = excluded.expires_at,
			updated_at = excluded.updated_at`,
		chID, topID, dom, g.ContextEpoch, strings.TrimSpace(g.Mode), scope, strings.TrimSpace(g.Purpose),
		strings.TrimSpace(g.ApprovalID), strings.TrimSpace(g.GrantedBy), normalizeUTCISO(g.ExpiresAt), now, now,
	)
	return err
}

// GetActiveAuthGrant checks topic-scoped then channel-wide domain grants for (channelID, topicID, domain, epoch) at now,
// pruning and returning any expired grants in expiredOut so callers can emit termination events.
func (s *Store) GetActiveAuthGrant(channelID, topicID, domain string, epoch int, now time.Time) (active *AuthGrant, expiredOut []AuthGrant, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, nil, errors.New("assistant store is closed")
	}
	cleanDom := strings.ToLower(strings.TrimSpace(domain))
	if cleanDom == "" || cleanDom == "host" {
		return nil, nil, nil
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	keys := []string{""}
	if cleanTop != "" {
		keys = []string{cleanTop, ""}
	}
	for _, k := range keys {
		row := s.db.QueryRow(
			`SELECT channel_id, topic_id, domain, context_epoch, mode, scope, purpose, approval_id, granted_by, expires_at, created_at, updated_at
			 FROM assistant_auth_grants
			 WHERE channel_id = ? AND topic_id = ? AND domain = ?`,
			cleanCh, k, cleanDom,
		)
		g, qErr := scanAuthGrant(row)
		if errors.Is(qErr, sql.ErrNoRows) {
			continue
		}
		if qErr != nil {
			return nil, expiredOut, qErr
		}
		if isAuthGrantExpired(g, epoch, now) {
			_, _ = s.db.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ? AND domain = ?`, cleanCh, k, cleanDom)
			expiredOut = append(expiredOut, g)
			continue
		}
		return &g, expiredOut, nil
	}
	return nil, expiredOut, nil
}

// ListChannelAuthGrants returns currently valid grants for channelID at epoch, deleting any expired rows.
func (s *Store) ListChannelAuthGrants(channelID string, epoch int, now time.Time) (active, expiredOut []AuthGrant, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, nil, errors.New("assistant store is closed")
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	rows, qErr := s.db.Query(
		`SELECT channel_id, topic_id, domain, context_epoch, mode, scope, purpose, approval_id, granted_by, expires_at, created_at, updated_at
		 FROM assistant_auth_grants
		 WHERE channel_id = ?`,
		cleanCh,
	)
	if qErr != nil {
		return nil, nil, qErr
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		g, sErr := scanAuthGrant(rows)
		if sErr != nil {
			return nil, expiredOut, sErr
		}
		if isAuthGrantExpired(g, epoch, now) {
			expiredOut = append(expiredOut, g)
		} else {
			active = append(active, g)
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, expiredOut, rErr
	}
	for _, ex := range expiredOut {
		_, _ = s.db.Exec(`DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ? AND domain = ?`, ex.ChannelID, ex.TopicID, ex.Domain)
	}
	return active, expiredOut, nil
}

// DeleteAuthGrant removes domain grant(s) for (channelID, topicID, domain) and returns the removed rows.
// When domain is empty, all grants matching (channelID, topicID) are removed.
func (s *Store) DeleteAuthGrant(channelID, topicID, domain string) ([]AuthGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("assistant store is closed")
	}
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	cleanTop := strings.TrimSpace(topicID)
	cleanDom := strings.ToLower(strings.TrimSpace(domain))
	query := `SELECT channel_id, topic_id, domain, context_epoch, mode, scope, purpose, approval_id, granted_by, expires_at, created_at, updated_at
		 FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ?`
	args := []any{cleanCh, cleanTop}
	if cleanDom != "" {
		query += ` AND domain = ?`
		args = append(args, cleanDom)
	}
	removed, err := queryAuthGrants(s.db, query, args...)
	if err != nil || len(removed) == 0 {
		return nil, err
	}
	delQuery := `DELETE FROM assistant_auth_grants WHERE channel_id = ? AND topic_id = ?`
	if cleanDom != "" {
		delQuery += ` AND domain = ?`
	}
	if _, err := s.db.Exec(delQuery, args...); err != nil {
		return nil, err
	}
	return removed, nil
}

func queryAuthGrants(db *sql.DB, query string, args ...any) ([]AuthGrant, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AuthGrant
	for rows.Next() {
		g, sErr := scanAuthGrant(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// CancelPendingTopicApprovalsByTool cancels pending approvals for toolName in (channelID, topicID), or channel-wide when topicID is empty.
func (s *Store) CancelPendingTopicApprovalsByTool(channelID, topicID, toolName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanCh := strings.TrimSpace(channelID)
	cleanTop := strings.TrimSpace(topicID)
	cleanTool := strings.TrimSpace(toolName)
	now := registry.NowISO()
	if cleanTop != "" {
		_, err := s.db.Exec(
			`UPDATE assistant_approvals SET status = 'cancelled', decided_at = ?
			 WHERE channel_id = ? AND topic_id = ? AND tool_name = ? AND status = 'pending'`,
			now, cleanCh, cleanTop, cleanTool,
		)
		return err
	}
	_, err := s.db.Exec(
		`UPDATE assistant_approvals SET status = 'cancelled', decided_at = ?
		 WHERE channel_id = ? AND tool_name = ? AND status = 'pending'`,
		now, cleanCh, cleanTool,
	)
	return err
}
