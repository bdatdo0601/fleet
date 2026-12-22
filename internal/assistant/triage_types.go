package assistant

import (
	"github.com/bdatdo0601/fleet/internal/events"
)

type rowScanner interface {
	Scan(dest ...any) error
}

// Packet states for assistant_digests.
const (
	PacketStateCollecting = "collecting"
	PacketStateTriaging   = "triaging"
	PacketStateDeferred   = "deferred"
	PacketStateTriaged    = "triaged"
)

// Triage outcome values stamped on sealed assistant_digests.
const (
	TriageOutcomeDigestOnly       = "digest_only"
	TriageOutcomeNoise            = "noise" // legacy historical read compatibility; never emitted
	TriageOutcomeSurfaced         = "surfaced"
	TriageOutcomeUpdatedBriefing  = "updated_briefing"
	TriageOutcomeResolvedBriefing = "resolved_briefing"
	TriageOutcomeEscalated        = "escalated"
	TriageOutcomeDeferred         = "deferred"
)

// Briefing item states in assistant_briefing_items.
const (
	BriefingStateActive        = "active"
	BriefingStateNeedsInput    = "needs_input"
	BriefingStateWatching      = "watching"
	BriefingStateInvestigating = "investigating"
	BriefingStateSnoozed       = "snoozed"
	BriefingStateResolved      = "resolved"
	BriefingStateDismissed     = "dismissed"
	BriefingStateExpired       = "expired"
)

// Briefing-digest link roles in assistant_briefing_digests.
const (
	BriefingDigestRoleCreated  = "created"
	BriefingDigestRoleUpdated  = "updated"
	BriefingDigestRoleResearch = "research"
	BriefingDigestRoleResolved = "resolved"
)

// Triage rule origins and supported actions.
const (
	TriageRuleOriginUser  = "user"
	TriageRuleOriginAgent = "agent"

	TriageRuleActionResolveBriefing = "resolve_briefing"
	TriageRuleActionSurfaceBriefing = "surface_briefing"
	TriageRuleActionEscalateTopic   = "escalate_topic"
	TriageRuleActionDeferToSchedule = "defer_to_schedule"
	TriageRuleActionPassToLLM       = "pass_to_llm"
)

// BriefingCardDraft holds the standardized structured card JSON emitted by Stage 2 Triage.
type BriefingCardDraft struct {
	Headline       string           `json:"headline,omitempty"`
	Summary        string           `json:"summary,omitempty"`
	StatusPill     string           `json:"status_pill,omitempty"`
	NextStep       string           `json:"next_step,omitempty"`
	KeyPoints      []string         `json:"key_points,omitempty"`
	OpenLoops      []PacketOpenLoop `json:"open_loops,omitempty"`
	WatchCondition string           `json:"watch_condition,omitempty"`
}

// PacketOpenLoop represents one unresolved ask or commitment extracted during compaction or triage.
type PacketOpenLoop struct {
	Ask   string `json:"ask"`
	Owner string `json:"owner"` // user | other | unclear
	By    string `json:"by,omitempty"`
}

// PacketSummary holds the Stage 1 On-Demand Packet Compaction JSON stored on a sealed Digest.
type PacketSummary struct {
	Headline    string           `json:"headline"`
	Facts       []string         `json:"facts,omitempty"`
	OpenLoops   []PacketOpenLoop `json:"open_loops,omitempty"`
	Actors      []string         `json:"actors,omitempty"`
	SignalHint  string           `json:"signal_hint,omitempty"` // request | blocker | progress | resolution | chatter
	Model       string           `json:"model,omitempty"`
	CompactedAt string           `json:"compacted_at,omitempty"`
}

// DigestPacket represents one bounded, sealable event packet in assistant_digests.
type DigestPacket struct {
	ID               string              `json:"id"`
	TraceKey         string              `json:"trace_key,omitempty"`
	Category         string              `json:"category"`
	Archetype        string              `json:"archetype,omitempty"`
	RollingKey       string              `json:"rolling_key,omitempty"`
	Subject          string              `json:"subject,omitempty"`
	SuggestedChannel string              `json:"suggested_channel"`
	Title            string              `json:"title"`
	Summary          string              `json:"summary,omitempty"`
	Severity         string              `json:"severity"`
	SessionID        string              `json:"session_id,omitempty"`
	Repo             string              `json:"repo,omitempty"`
	EventCount       int                 `json:"event_count"`
	LatestEventID    int64               `json:"latest_event_id"`
	Trusted          bool                `json:"trusted"`
	UntrustedEvents  []UntrustedEventRef `json:"untrusted_events,omitempty"`
	Bindings         []TopicBinding      `json:"bindings,omitempty"`
	ExternalLinks    []events.EventLink  `json:"external_links,omitempty"`
	SettleTier       string              `json:"settle_tier"`
	FirstEventAt     string              `json:"first_event_at"`
	SettleUntil      string              `json:"settle_until"`
	PacketState      string              `json:"packet_state"`
	SealedAt         string              `json:"sealed_at,omitempty"`
	PacketSummary    *PacketSummary      `json:"packet_summary,omitempty"`
	TriageOutcome    string              `json:"triage_outcome,omitempty"`
	TriageRuleID     string              `json:"triage_rule_id,omitempty"`
	TriageActor      string              `json:"triage_actor,omitempty"`
	TriageReason     string              `json:"triage_reason,omitempty"`
	DeferUntil       string              `json:"defer_until,omitempty"`
	DeferCount       int                 `json:"defer_count,omitempty"`
	DeferWaitFor     string              `json:"defer_wait_for,omitempty"`
	DeferOnTimeout   string              `json:"defer_on_timeout,omitempty"`
	TriagedAt        string              `json:"triaged_at,omitempty"`
	CreatedAt        string              `json:"created_at"`
	UpdatedAt        string              `json:"updated_at"`

	RawEvents    []DigestRawEvent   `json:"raw_events,omitempty"`
	BriefingID   string             `json:"briefing_id,omitempty"`
	SourceSignal *SourceSignalStats `json:"source_signal,omitempty"`
}

// IsTrusted reports whether all events in this packet came from trusted sources.
func (d DigestPacket) IsTrusted() bool {
	return d.Trusted
}

// EffectiveUntrustedEvents returns stored untrusted event refs or synthesizes one when trusted=false.
func (d DigestPacket) EffectiveUntrustedEvents() []UntrustedEventRef {
	if len(d.UntrustedEvents) > 0 {
		return d.UntrustedEvents
	}
	if !d.Trusted {
		return NormalizeUntrustedEventRefs([]UntrustedEventRef{{
			Source:      d.Category,
			Type:        d.Subject,
			TrustSource: "digest:" + d.ID,
		}})
	}
	return nil
}

// DigestPage represents a cursor-paginated slice of assistant_digests with packet-state totals.
type DigestPage struct {
	Items           []DigestPacket `json:"items"`
	NextCursor      string         `json:"next_cursor,omitempty"`
	HasMore         bool           `json:"has_more"`
	CollectingCount int            `json:"collecting_count"`
	TriagingCount   int            `json:"triaging_count"`
	DeferredCount   int            `json:"deferred_count"`
	TriagedCount    int            `json:"triaged_count"`
	DigestOnlyCount int            `json:"digest_only_count"`
	NoiseCount      int            `json:"noise_count"`
}

// DigestListOptions configures cursor-paginated queries over assistant_digests.
type DigestListOptions struct {
	PacketState string
	Outcome     string
	Category    string
	Channel     string
	Before      string
	Limit       int
}

// BriefingItem represents a durable status record in assistant_briefing_items fed by 1..N Digests.
type BriefingItem struct {
	ID                string              `json:"id"`
	ChannelID         string              `json:"channel_id"`
	TraceKey          string              `json:"trace_key,omitempty"`
	Category          string              `json:"category"`
	Archetype         string              `json:"archetype,omitempty"`
	RollingKey        string              `json:"rolling_key,omitempty"`
	Subject           string              `json:"subject,omitempty"`
	Severity          string              `json:"severity"`
	Trusted           bool                `json:"trusted"`
	GroupKey          string              `json:"group_key"`
	GroupLabel        string              `json:"group_label"`
	State             string              `json:"state"`
	Urgency           string              `json:"urgency"`
	PriorityScore     int                 `json:"priority_score"`
	PriorityReason    string              `json:"priority_reason,omitempty"`
	Headline          string              `json:"headline"`
	Summary           string              `json:"summary,omitempty"`
	LiveStatus        string              `json:"live_status,omitempty"`
	SuggestedAction   string              `json:"suggested_action,omitempty"`
	Facts             []string            `json:"facts,omitempty"`
	OpenLoops         []PacketOpenLoop    `json:"open_loops,omitempty"`
	ExternalLinks     []events.EventLink  `json:"external_links,omitempty"`
	Bindings          []TopicBinding      `json:"bindings,omitempty"`
	UntrustedEvents   []UntrustedEventRef `json:"untrusted_events,omitempty"`
	WatchCondition    string              `json:"watch_condition,omitempty"`
	NextCheckAt       string              `json:"next_check_at,omitempty"`
	CheckCount        int                 `json:"check_count,omitempty"`
	WatchMaxChecks    int                 `json:"watch_max_checks,omitempty"`
	SnoozedUntil      string              `json:"snoozed_until,omitempty"`
	ExpiresAt         string              `json:"expires_at,omitempty"`
	ExpiryReason      string              `json:"expiry_reason,omitempty"`
	ResolvedBy        string              `json:"resolved_by,omitempty"`
	ResolutionReason  string              `json:"resolution_reason,omitempty"`
	ResolvedAt        string              `json:"resolved_at,omitempty"`
	BriefingMessageID int64               `json:"briefing_message_id,omitempty"`
	CreatedAt         string              `json:"created_at"`
	UpdatedAt         string              `json:"updated_at"`

	DigestCount      int                      `json:"digest_count,omitempty"`
	LinkedTopics     []BriefingLinkedTopic    `json:"linked_topics,omitempty"`
	AttachedSessions []AttachedSessionSummary `json:"attached_sessions,omitempty"`
	Tracks           []BriefingTrack          `json:"tracks,omitempty"`
	SuggestedLinks   []BriefingLinkSuggestion `json:"suggested_links,omitempty"`
	EntityKeys       []string                 `json:"entity_keys,omitempty"`
}

// EffectiveUntrustedEvents returns stored untrusted refs or synthesizes one when trusted=false.
func (b BriefingItem) EffectiveUntrustedEvents() []UntrustedEventRef {
	if len(b.UntrustedEvents) > 0 {
		return b.UntrustedEvents
	}
	if !b.Trusted {
		return NormalizeUntrustedEventRefs([]UntrustedEventRef{{
			Source:      b.Category,
			Type:        b.Subject,
			TrustSource: "briefing:" + b.ID,
		}})
	}
	return nil
}

// BriefingDigestLink summarizes one Digest linked to a BriefingItem in timeline order.
type BriefingDigestLink struct {
	BriefingID    string         `json:"briefing_id"`
	TrackID       string         `json:"track_id,omitempty"`
	DigestID      string         `json:"digest_id"`
	Role          string         `json:"role"`
	LinkedAt      string         `json:"linked_at"`
	Category      string         `json:"category,omitempty"`
	Trusted       bool           `json:"trusted"`
	Title         string         `json:"title,omitempty"`
	Summary       string         `json:"summary,omitempty"`
	EventCount    int            `json:"event_count,omitempty"`
	TriageOutcome string         `json:"triage_outcome,omitempty"`
	TriageActor   string         `json:"triage_actor,omitempty"`
	TriageReason  string         `json:"triage_reason,omitempty"`
	PacketSummary *PacketSummary `json:"packet_summary,omitempty"`
	CreatedAt     string         `json:"created_at,omitempty"`
}

// LiveBriefingCounts summarizes the active Live Briefing drawer and deferred packet backlog.
type LiveBriefingCounts struct {
	Total    int `json:"total"`
	Action   int `json:"action"`
	FYI      int `json:"fyi"`
	Low      int `json:"low"`
	Deferred int `json:"deferred"`
}

// LiveBriefingClearedItem summarizes a recently resolved, dismissed, or expired briefing item.
type LiveBriefingClearedItem struct {
	ID               string `json:"id"`
	Category         string `json:"category"`
	ChannelID        string `json:"channel_id"`
	State            string `json:"state"`
	Headline         string `json:"headline"`
	ResolutionReason string `json:"resolution_reason,omitempty"`
	ResolvedBy       string `json:"resolved_by,omitempty"`
	ResolvedAt       string `json:"resolved_at"`
}

// LiveBriefingBoard is the snapshot returned by GET /v1/assistant/briefing.
type LiveBriefingBoard struct {
	Morning         []string                  `json:"morning,omitempty"`
	Items           []BriefingItem            `json:"items"`
	RecentlyCleared []LiveBriefingClearedItem `json:"recently_cleared,omitempty"`
	Counts          LiveBriefingCounts        `json:"counts"`
	MaxItems        int                       `json:"max_items"`
	LastSweepAt     string                    `json:"last_sweep_at,omitempty"`
}

// TriageRuleActionParams configures behavior for an ordered Triage Rule.
type TriageRuleActionParams struct {
	Channel          string `json:"channel,omitempty"`
	Priority         int    `json:"priority,omitempty"`
	Urgency          string `json:"urgency,omitempty"`     // action | fyi | low
	NotifyMode       string `json:"notify_mode,omitempty"` // silent | notify | urgent
	Headline         string `json:"headline,omitempty"`
	ResolutionReason string `json:"resolution_reason,omitempty"`
	DeferMinutes     int    `json:"defer_minutes,omitempty"`
	MinUrgency       string `json:"min_urgency,omitempty"` // action | fyi
	Note             string `json:"note,omitempty"`
}

// TriageRule defines one ordered deterministic rule in assistant_triage_rules.
type TriageRule struct {
	ID           string                 `json:"id"`
	Position     int                    `json:"position"`
	Name         string                 `json:"name"`
	Enabled      bool                   `json:"enabled"`
	Origin       string                 `json:"origin"` // user | agent
	MatchExpr    string                 `json:"match_expr"`
	Action       string                 `json:"action"` // resolve_briefing | surface_briefing | escalate_topic | defer_to_schedule | pass_to_llm
	ActionParams TriageRuleActionParams `json:"action_params"`
	Reason       string                 `json:"reason,omitempty"`
	ExpiresAt    string                 `json:"expires_at,omitempty"`
	HitCount     int                    `json:"hit_count"`
	LastHitAt    string                 `json:"last_hit_at,omitempty"`
	CreatedAt    string                 `json:"created_at"`
	UpdatedAt    string                 `json:"updated_at"`
}

// TriageRuleConstraints collects non-terminal constraints from pass_to_llm rules.
type TriageRuleConstraints struct {
	MatchedRuleIDs []string `json:"matched_rule_ids,omitempty"`
	MinUrgency     string   `json:"min_urgency,omitempty"`
	ForceChannel   string   `json:"force_channel,omitempty"`
	Notes          []string `json:"notes,omitempty"`
}

// TriageRuleSuggestion holds an opt-in rule suggestion proposed by the Triage LLM.
type TriageRuleSuggestion struct {
	ID           string                 `json:"id"`
	DigestID     string                 `json:"digest_id,omitempty"`
	Name         string                 `json:"name"`
	MatchExpr    string                 `json:"match_expr"`
	Action       string                 `json:"action"`
	ActionParams TriageRuleActionParams `json:"action_params,omitzero"`
	Reason       string                 `json:"reason,omitempty"`
	Status       string                 `json:"status"` // pending | accepted | dismissed
	CreatedAt    string                 `json:"created_at"`
	UpdatedAt    string                 `json:"updated_at"`
}
