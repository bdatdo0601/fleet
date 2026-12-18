package assistant

import "github.com/bdatdo0601/fleet/internal/events"

// Track statuses for assistant_briefing_tracks.
const (
	TrackStatusActive  = "active"
	TrackStatusWaiting = "waiting"
	TrackStatusBlocked = "blocked"
	TrackStatusDone    = "done"
	TrackStatusFailed  = "failed"
)

// Provenance link sources recorded on Tracks and link events.
const (
	LinkSourceDeterministic = "deterministic"
	LinkSourceJev           = "jev"
	LinkSourceLLM           = "llm"
	LinkSourceUser          = "user"
)

// Correlation rule actions in assistant_correlation_rules.
const (
	CorrelationActionExtractKey = "extract_key"
	CorrelationActionGroupByKey = "group_by_key"
	CorrelationActionNeverGroup = "never_group"
)

// Untrusted semantic correlation gating modes.
const (
	UntrustedSemanticSuggestOnly = "suggest_only"
	UntrustedSemanticHighJev     = "high_jev"
)

// EntityKeyEntry represents one narrow correlation key extracted from an event, packet, or session.
type EntityKeyEntry struct {
	Key    string `json:"key"`
	Kind   string `json:"kind"`   // session | gh_pr | gh_branch | gh_commit | custom | conv | email | calendar
	Source string `json:"source"` // trusted_session | github_event | correlation_rule | triage_llm | manual
}

// BriefingTrack summarizes one independent upstream stream contributing to a BriefingItem.
type BriefingTrack struct {
	ID             string             `json:"id"`
	BriefingID     string             `json:"briefing_id"`
	TraceKey       string             `json:"trace_key"`
	Kind           string             `json:"kind"` // slack | mail | calendar | agent | pr | ci | release | incident | other
	KindLabel      string             `json:"kind_label,omitempty"`
	Label          string             `json:"label"`
	Status         string             `json:"status"` // active | waiting | blocked | done | failed
	StatusLine     string             `json:"status_line,omitempty"`
	SessionID      string             `json:"session_id,omitempty"`
	Repo           string             `json:"repo,omitempty"`
	Branch         string             `json:"branch,omitempty"`
	Trusted        bool               `json:"trusted"`
	LinkSource     string             `json:"link_source"`
	LinkConfidence float64            `json:"link_confidence,omitempty"`
	ExternalLinks  []events.EventLink `json:"external_links,omitempty"`
	DigestCount    int                `json:"digest_count,omitempty"`
	EntityKeys     []string           `json:"entity_keys,omitempty"`
	CreatedAt      string             `json:"created_at"`
	UpdatedAt      string             `json:"updated_at"`
}

// BriefingLinkSuggestion represents a medium-confidence link chip offered on a Briefing card.
type BriefingLinkSuggestion struct {
	ID               string  `json:"id"`
	SourceBriefingID string  `json:"source_briefing_id"`
	TargetBriefingID string  `json:"target_briefing_id"`
	SourceTrackID    string  `json:"source_track_id,omitempty"`
	Confidence       float64 `json:"confidence"`
	Reason           string  `json:"reason,omitempty"`
	Status           string  `json:"status"` // pending | accepted | dismissed | resolved
	TargetHeadline   string  `json:"target_headline,omitempty"`
	TargetGroupLabel string  `json:"target_group_label,omitempty"`
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
}

// BriefingLinkEvent records an auditable correlation decision or user split/merge feedback event.
type BriefingLinkEvent struct {
	ID               int64    `json:"id"`
	EventKind        string   `json:"event_kind"` // auto_attached | suggested | new_briefing | user_split | user_merged | user_accepted_link | user_rejected_link
	BriefingID       string   `json:"briefing_id"`
	TargetBriefingID string   `json:"target_briefing_id,omitempty"`
	TrackID          string   `json:"track_id,omitempty"`
	DigestID         string   `json:"digest_id,omitempty"`
	TrackKind        string   `json:"track_kind,omitempty"`
	PeerTrackKinds   []string `json:"peer_track_kinds,omitempty"`
	LinkSource       string   `json:"link_source,omitempty"`
	JevProb          float64  `json:"jev_prob,omitempty"`
	JevMargin        float64  `json:"jev_margin,omitempty"`
	MatchedKeys      []string `json:"matched_keys,omitempty"`
	Repo             string   `json:"repo,omitempty"`
	ChannelID        string   `json:"channel_id,omitempty"`
	Reason           string   `json:"reason,omitempty"`
	CreatedAt        string   `json:"created_at"`
}

// CorrelationRule configures deterministic cross-stream key extraction, grouping, or exclusion.
type CorrelationRule struct {
	ID           string `json:"id"`
	Position     int    `json:"position"`
	Name         string `json:"name"`
	Enabled      bool   `json:"enabled"`
	Origin       string `json:"origin"` // user | agent
	MatchExpr    string `json:"match_expr"`
	Action       string `json:"action"` // extract_key | group_by_key | never_group
	KeyPrefix    string `json:"key_prefix,omitempty"`
	ExtractRegex string `json:"extract_regex,omitempty"`
	TargetKind   string `json:"target_kind,omitempty"`
	Reason       string `json:"reason,omitempty"`
	HitCount     int    `json:"hit_count"`
	LastHitAt    string `json:"last_hit_at,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// CorrelationRuleSample summarizes one matched Digest in a correlation rule dry-run simulation.
type CorrelationRuleSample struct {
	DigestID      string   `json:"digest_id"`
	Category      string   `json:"category"`
	Title         string   `json:"title"`
	ExtractedKeys []string `json:"extracted_keys,omitempty"`
	TargetKind    string   `json:"target_kind,omitempty"`
	CreatedAt     string   `json:"created_at"`
}

// CorrelationRuleTestResponse reports dry-run simulation results for a CorrelationRule.
type CorrelationRuleTestResponse struct {
	OK           bool                    `json:"ok"`
	TotalChecked int                     `json:"total_checked"`
	MatchedCount int                     `json:"matched_count"`
	Samples      []CorrelationRuleSample `json:"samples"`
}

// GroupingBucketStats summarizes auto-attach and correction outcomes for one Jev probability bucket.
type GroupingBucketStats struct {
	Bucket   string `json:"bucket"`
	Total    int    `json:"total"`
	Splits   int    `json:"splits"`
	Accepted int    `json:"accepted"`
	Rejected int    `json:"rejected"`
}

// GroupingCalibrationSummary aggregates recent link decisions and user split/merge feedback.
type GroupingCalibrationSummary struct {
	TotalEvents      int                   `json:"total_events"`
	AutoAttached     int                   `json:"auto_attached"`
	Suggested        int                   `json:"suggested"`
	UserMerged       int                   `json:"user_merged"`
	UserSplit        int                   `json:"user_split"`
	UserAccepted     int                   `json:"user_accepted"`
	UserRejected     int                   `json:"user_rejected"`
	BySource         map[string]int        `json:"by_source"`
	JevBuckets       []GroupingBucketStats `json:"jev_buckets"`
	Recommendations  []string              `json:"recommendations"`
	RecentLessons    []string              `json:"recent_lessons"`
	RecentEvents     []BriefingLinkEvent   `json:"recent_events"`
	ActiveRulesCount int                   `json:"active_rules_count"`
	ExclusionsCount  int                   `json:"exclusions_count"`
}

// BriefingGroupingConfig configures multi-track Briefing correlation, Jev thresholds, and safety caps.
type BriefingGroupingConfig struct {
	Enabled                *bool   `json:"enabled,omitempty"`
	JevEnabled             *bool   `json:"jev_enabled,omitempty"`
	JevAutoAttachThreshold float64 `json:"jev_auto_attach_threshold,omitempty"`
	JevAutoAttachMargin    float64 `json:"jev_auto_attach_margin,omitempty"`
	JevSuggestThreshold    float64 `json:"jev_suggest_threshold,omitempty"`
	UntrustedSemanticMode  string  `json:"untrusted_semantic_mode,omitempty"` // suggest_only | high_jev
	MaxTracksPerBriefing   int     `json:"max_tracks_per_briefing,omitempty"`
	GroupingInstructions   string  `json:"grouping_instructions,omitempty"`
}
