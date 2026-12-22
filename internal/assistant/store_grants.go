package assistant

import (
	"cmp"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// FrontierGrant represents a context-scoped auto-approval grant for frontier model turns on a channel topic.
type FrontierGrant struct {
	ChannelID    string  `json:"channel_id"`
	TopicID      string  `json:"topic_id,omitempty"`
	ContextEpoch int     `json:"context_epoch"`
	TopicSummary string  `json:"topic_summary"`
	TurnsUsed    int     `json:"turns_used"`
	MaxTurns     int     `json:"max_turns"`
	CostUSD      float64 `json:"cost_usd"`
	MaxCostUSD   float64 `json:"max_cost_usd"`
	ExpiresAt    string  `json:"expires_at"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
}

const ApprovalScopeOnce = "once"

const (
	AuthGrantScopeDomain = "domain"
	AuthGrantModeTTL15m  = "ttl_15m"
	AuthGrantModeTTL30m  = "ttl_30m"
	AuthGrantModeTTL2h   = "ttl_2h"
	AuthGrantModeTopic   = "topic"
	AuthGrantModeSession = "session"
)

// AuthGrant represents a domain-scoped authorization grant for non-host HITL domains.
type AuthGrant struct {
	ChannelID    string `json:"channel_id"`
	TopicID      string `json:"topic_id,omitempty"`
	Domain       string `json:"domain"`
	ContextEpoch int    `json:"context_epoch"`
	Mode         string `json:"mode"`
	Scope        string `json:"scope"`
	Purpose      string `json:"purpose,omitempty"`
	ApprovalID   string `json:"approval_id,omitempty"`
	GrantedBy    string `json:"granted_by,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// DailySpendUSD returns total assistant message cost_usd recorded at or after sinceISO.
func (s *Store) DailySpendUSD(sinceISO string) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total float64
	_ = s.db.QueryRow(`SELECT COALESCE(SUM(cost_usd), 0) FROM assistant_messages WHERE created_at >= ?`, normalizeUTCISO(sinceISO)).Scan(&total)
	return total
}

// UpsertFrontierGrant saves or replaces a topic-scoped frontier auto-approval grant for a channel.
func (s *Store) UpsertFrontierGrant(g FrontierGrant) (FrontierGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := registry.NowISO()
	g.ChannelID = cmp.Or(strings.TrimSpace(g.ChannelID), "general")
	g.TopicID = strings.TrimSpace(g.TopicID)
	g.ContextEpoch = max(g.ContextEpoch, 1)
	g.MaxTurns = max(g.MaxTurns, 1)
	if g.MaxCostUSD <= 0 {
		g.MaxCostUSD = DefaultFrontierGrantMaxCostUSD
	}
	g.ExpiresAt = normalizeUTCISO(g.ExpiresAt)
	g.CreatedAt = cmp.Or(normalizeUTCISO(g.CreatedAt), now)
	g.UpdatedAt = now
	if _, err := s.db.Exec(
		`INSERT INTO assistant_frontier_grants(
			channel_id, topic_id, context_epoch, topic_summary, turns_used, max_turns,
			cost_usd, max_cost_usd, expires_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, topic_id) DO UPDATE SET
			context_epoch = excluded.context_epoch,
			topic_summary = excluded.topic_summary,
			turns_used = excluded.turns_used,
			max_turns = excluded.max_turns,
			cost_usd = excluded.cost_usd,
			max_cost_usd = excluded.max_cost_usd,
			expires_at = excluded.expires_at,
			created_at = excluded.created_at,
			updated_at = excluded.updated_at`,
		g.ChannelID, g.TopicID, g.ContextEpoch, g.TopicSummary, g.TurnsUsed, g.MaxTurns,
		g.CostUSD, g.MaxCostUSD, g.ExpiresAt, g.CreatedAt, g.UpdatedAt,
	); err != nil {
		return FrontierGrant{}, err
	}
	return g, nil
}

// GetActiveFrontierGrant returns the active frontier topic grant for channelID (legacy or most recent topic).
func (s *Store) GetActiveFrontierGrant(channelID string, epoch int, now time.Time) (*FrontierGrant, error) {
	return s.GetActiveTopicFrontierGrant(channelID, "", epoch, now)
}

// RecordFrontierGrantUsage increments turns_used and cost_usd for a channel grant.
func (s *Store) RecordFrontierGrantUsage(channelID string, addCostUSD float64, newExpiresAt string) error {
	return s.RecordTopicFrontierGrantUsage(channelID, "", addCostUSD, newExpiresAt)
}

// DeleteFrontierGrant removes all frontier topic grants for channelID.
func (s *Store) DeleteFrontierGrant(channelID string) error {
	return s.DeleteTopicFrontierGrant(channelID, "")
}
