package assistant

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	DefaultTriageMaxPendingPackets   = 10
	DefaultTriageCompactMinEvents    = 3
	DefaultTriageCompactMaxChars     = 1500
	DefaultTriagePriorContextDays    = 7
	DefaultTriageMaxDefers           = 4
	DefaultTriageBoardMaxItems       = 15
	DefaultTriageWatchMaxChecks      = 6
	DefaultTriageWorkerMaxToolRounds = 16
	DefaultTriageWorkerBatchSize     = 6
	DefaultTriageDigestRetentionDays = 30
	DefaultTriageBriefingRetainDays  = 30

	DefaultTriageModel           = "deepseek/deepseek-v4.1-flash-1214"
	DefaultTriageCompactionModel = "google/gemini-2.5-flash"
	DefaultTriageResearchModel   = "anthropic/claude-sonnet-5.5"

	CompactionModeAuto   = "auto"
	CompactionModeAlways = "always"
	CompactionModeOff    = "off"

	BoardOverflowCollapseFYI = "collapse_fyi"
	BoardOverflowDropOldest  = "drop_oldest_fyi"
)

// SettleTierConfig defines one visible event-packet settle window rule before Triage seals a Digest.
type SettleTierConfig struct {
	ID                 string `json:"id"`
	Label              string `json:"label"`
	MatchExpr          string `json:"match_expr"`
	DebounceSeconds    int    `json:"debounce_seconds"`
	MaxWaitSeconds     int    `json:"max_wait_seconds"`
	MaxEventsPerPacket int    `json:"max_events_per_packet"`
}

// EventTriageConfig holds the visible Policy & Prompt configuration for single-path Digest -> Triage -> Briefing.
type EventTriageConfig struct {
	Enabled                     *bool                   `json:"enabled,omitempty"`
	IngestAuditEvents           *bool                   `json:"ingest_audit_events,omitempty"`
	SettleTiers                 []SettleTierConfig      `json:"settle_tiers,omitempty"`
	MaxPendingPackets           int                     `json:"max_pending_packets,omitempty"`
	CompactionMode              string                  `json:"compaction_mode,omitempty"` // auto | always | off
	CompactMinEvents            int                     `json:"compact_min_events,omitempty"`
	CompactMaxChars             int                     `json:"compact_max_chars,omitempty"`
	CompactionModel             string                  `json:"compaction_model,omitempty"`
	Model                       string                  `json:"model,omitempty"`
	ResearchModel               string                  `json:"research_model,omitempty"`
	PriorContextDays            int                     `json:"prior_context_days,omitempty"`
	MaxDefers                   int                     `json:"max_defers,omitempty"`
	RespectQuietHours           *bool                   `json:"respect_quiet_hours,omitempty"`
	TriageInstructions          string                  `json:"triage_instructions,omitempty"`
	SuggestRules                *bool                   `json:"suggest_rules,omitempty"`
	StructuredOutput            *bool                   `json:"structured_output,omitempty"`
	DistillPolicyEnabled        *bool                   `json:"distill_policy_enabled,omitempty"`
	StreamProfiles              []events.StreamProfile  `json:"stream_profiles,omitempty"`
	FYIttlHoursByCategory       map[string]int          `json:"fyi_ttl_hours_by_category,omitempty"`
	BoardMaxItems               int                     `json:"board_max_items,omitempty"`
	OverflowMode                string                  `json:"overflow_mode,omitempty"` // collapse_fyi | drop_oldest_fyi
	ScheduledFlushEnabled       *bool                   `json:"scheduled_flush_enabled,omitempty"`
	ScheduledFlushTimes         []string                `json:"scheduled_flush_times,omitempty"`
	WatchBackoffMinutes         []int                   `json:"watch_backoff_minutes,omitempty"`
	WatchMaxChecks              int                     `json:"watch_max_checks,omitempty"`
	WorkerMaxToolRounds         int                     `json:"worker_max_tool_rounds,omitempty"`
	WorkerBatchSize             int                     `json:"worker_batch_size,omitempty"`
	ProactiveAutoActionsEnabled *bool                   `json:"proactive_auto_actions_enabled,omitempty"`
	DigestRetentionDays         int                     `json:"digest_retention_days,omitempty"`
	BriefingRetentionDays       int                     `json:"briefing_retention_days,omitempty"`
	Grouping                    *BriefingGroupingConfig `json:"grouping,omitempty"`
}

// DefaultBriefingGroupingConfig returns default Multi-Track Briefing correlation settings.
func DefaultBriefingGroupingConfig() BriefingGroupingConfig {
	on := true
	return BriefingGroupingConfig{
		Enabled:                &on,
		JevEnabled:             &on,
		JevAutoAttachThreshold: 0.85,
		JevAutoAttachMargin:    0.25,
		JevSuggestThreshold:    0.55,
		UntrustedSemanticMode:  UntrustedSemanticSuggestOnly,
		MaxTracksPerBriefing:   6,
		GroupingInstructions:   "",
	}
}

func normalizeBriefingGroupingConfig(raw *BriefingGroupingConfig) *BriefingGroupingConfig {
	def := DefaultBriefingGroupingConfig()
	var g BriefingGroupingConfig
	if raw != nil {
		g = *raw
	}
	g.Enabled = cloneBoolPtr(g.Enabled, def.Enabled)
	g.JevEnabled = cloneBoolPtr(g.JevEnabled, def.JevEnabled)
	if g.JevAutoAttachThreshold <= 0 {
		g.JevAutoAttachThreshold = def.JevAutoAttachThreshold
	}
	if g.JevAutoAttachMargin <= 0 && raw == nil {
		g.JevAutoAttachMargin = def.JevAutoAttachMargin
	} else if raw != nil && raw.JevAutoAttachMargin == 0 {
		g.JevAutoAttachMargin = def.JevAutoAttachMargin
	}
	if g.JevSuggestThreshold <= 0 {
		g.JevSuggestThreshold = def.JevSuggestThreshold
	}
	switch strings.ToLower(strings.TrimSpace(g.UntrustedSemanticMode)) {
	case UntrustedSemanticHighJev:
		g.UntrustedSemanticMode = UntrustedSemanticHighJev
	default:
		g.UntrustedSemanticMode = UntrustedSemanticSuggestOnly
	}
	if g.MaxTracksPerBriefing <= 0 {
		g.MaxTracksPerBriefing = def.MaxTracksPerBriefing
	}
	g.GroupingInstructions = truncateText(strings.TrimSpace(g.GroupingInstructions), 2000)
	return &g
}

// DefaultSettleTiers returns the built-in visible Settle Tier table evaluated in order.
func DefaultSettleTiers() []SettleTierConfig {
	return []SettleTierConfig{
		{
			ID:                 "immediate",
			Label:              "Immediate",
			MatchExpr:          `severity in ["error", "critical"] || type in ["agent.handoff", "agent.watch", "agent.waiting_dwell"]`,
			DebounceSeconds:    0,
			MaxWaitSeconds:     0,
			MaxEventsPerPacket: 20,
		},
		{
			ID:                 "fast",
			Label:              "Fast",
			MatchExpr:          `category in ["github", "agent", "mail"] || severity == "warn" || conv_signal in ["dm", "mention", "delegation", "reaction_unmapped"]`,
			DebounceSeconds:    10,
			MaxWaitSeconds:     30,
			MaxEventsPerPacket: 25,
		},
		{
			ID:                 "bursty",
			Label:              "Bursty Chat",
			MatchExpr:          `category == "slack" || conv_provider in ["slack", "signal", "imessage"]`,
			DebounceSeconds:    20,
			MaxWaitSeconds:     60,
			MaxEventsPerPacket: 50,
		},
		{
			ID:                 "default",
			Label:              "Default",
			MatchExpr:          `true`,
			DebounceSeconds:    60,
			MaxWaitSeconds:     180,
			MaxEventsPerPacket: 50,
		},
	}
}

// DefaultFYIttlHoursByCategory returns visible category TTL defaults for FYI Briefings.
func DefaultFYIttlHoursByCategory() map[string]int {
	return map[string]int{
		"mail":     48,
		"github":   24,
		"slack":    12,
		"calendar": 24,
		"agent":    24,
		"rss":      24,
		"other":    24,
	}
}

// DefaultEventTriageConfig returns the default visible Policy configuration.
func DefaultEventTriageConfig() EventTriageConfig {
	on := true
	off := false
	defGrp := DefaultBriefingGroupingConfig()
	return EventTriageConfig{
		Enabled:                     &on,
		IngestAuditEvents:           &off,
		SettleTiers:                 DefaultSettleTiers(),
		MaxPendingPackets:           DefaultTriageMaxPendingPackets,
		CompactionMode:              CompactionModeAuto,
		CompactMinEvents:            DefaultTriageCompactMinEvents,
		CompactMaxChars:             DefaultTriageCompactMaxChars,
		CompactionModel:             DefaultTriageCompactionModel,
		Model:                       DefaultTriageModel,
		ResearchModel:               DefaultTriageResearchModel,
		PriorContextDays:            DefaultTriagePriorContextDays,
		MaxDefers:                   DefaultTriageMaxDefers,
		RespectQuietHours:           &on,
		SuggestRules:                &off,
		StructuredOutput:            &on,
		DistillPolicyEnabled:        &on,
		FYIttlHoursByCategory:       DefaultFYIttlHoursByCategory(),
		BoardMaxItems:               DefaultTriageBoardMaxItems,
		OverflowMode:                BoardOverflowCollapseFYI,
		ScheduledFlushEnabled:       &on,
		ScheduledFlushTimes:         []string{"08:30", "17:30"},
		WatchBackoffMinutes:         []int{5, 15, 60},
		WatchMaxChecks:              DefaultTriageWatchMaxChecks,
		WorkerMaxToolRounds:         DefaultTriageWorkerMaxToolRounds,
		WorkerBatchSize:             DefaultTriageWorkerBatchSize,
		ProactiveAutoActionsEnabled: &on,
		DigestRetentionDays:         DefaultTriageDigestRetentionDays,
		BriefingRetentionDays:       DefaultTriageBriefingRetainDays,
		Grouping:                    &defGrp,
	}
}

func normalizeSettleTiers(tiers []SettleTierConfig) []SettleTierConfig {
	if len(tiers) == 0 {
		return DefaultSettleTiers()
	}
	clean := make([]SettleTierConfig, 0, len(tiers))
	for i, tier := range tiers {
		tier.ID = strings.ToLower(strings.TrimSpace(tier.ID))
		if tier.ID == "" {
			tier.ID = fmt.Sprintf("tier-%d", i+1)
		}
		tier.Label = cmp.Or(strings.TrimSpace(tier.Label), tier.ID)
		tier.MatchExpr = strings.TrimSpace(tier.MatchExpr)
		if tier.DebounceSeconds < 0 {
			tier.DebounceSeconds = 0
		}
		if tier.MaxWaitSeconds < tier.DebounceSeconds {
			tier.MaxWaitSeconds = tier.DebounceSeconds
		}
		if tier.MaxEventsPerPacket <= 0 {
			tier.MaxEventsPerPacket = 25
		}
		clean = append(clean, tier)
	}
	return clean
}

func normalizeFYIttlMap(raw map[string]int) map[string]int {
	merged := DefaultFYIttlHoursByCategory()
	for k, v := range raw {
		ck := strings.ToLower(strings.TrimSpace(k))
		if ck != "" && v > 0 {
			merged[ck] = v
		}
	}
	return merged
}

func normalizeStreamProfilesConfig(raw []events.StreamProfile) []events.StreamProfile {
	if len(raw) == 0 {
		return nil
	}
	out := make([]events.StreamProfile, 0, len(raw))
	for _, p := range raw {
		if strings.TrimSpace(p.Category) == "" && strings.TrimSpace(p.ID) == "" {
			continue
		}
		out = append(out, events.NormalizeStreamProfile(p))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeEventTriageConfig(t EventTriageConfig) EventTriageConfig {
	def := DefaultEventTriageConfig()
	t.Enabled = cloneBoolPtr(t.Enabled, def.Enabled)
	t.IngestAuditEvents = cloneBoolPtr(t.IngestAuditEvents, def.IngestAuditEvents)
	t.RespectQuietHours = cloneBoolPtr(t.RespectQuietHours, def.RespectQuietHours)
	t.SuggestRules = cloneBoolPtr(t.SuggestRules, def.SuggestRules)
	t.StructuredOutput = cloneBoolPtr(t.StructuredOutput, def.StructuredOutput)
	t.DistillPolicyEnabled = cloneBoolPtr(t.DistillPolicyEnabled, def.DistillPolicyEnabled)
	t.ScheduledFlushEnabled = cloneBoolPtr(t.ScheduledFlushEnabled, def.ScheduledFlushEnabled)
	t.ProactiveAutoActionsEnabled = cloneBoolPtr(t.ProactiveAutoActionsEnabled, def.ProactiveAutoActionsEnabled)
	t.StreamProfiles = normalizeStreamProfilesConfig(t.StreamProfiles)

	t.SettleTiers = normalizeSettleTiers(t.SettleTiers)
	if t.MaxPendingPackets <= 0 {
		t.MaxPendingPackets = def.MaxPendingPackets
	}
	switch strings.ToLower(strings.TrimSpace(t.CompactionMode)) {
	case CompactionModeAlways:
		t.CompactionMode = CompactionModeAlways
	case CompactionModeOff:
		t.CompactionMode = CompactionModeOff
	default:
		t.CompactionMode = CompactionModeAuto
	}
	if t.CompactMinEvents <= 0 {
		t.CompactMinEvents = def.CompactMinEvents
	}
	if t.CompactMaxChars <= 0 {
		t.CompactMaxChars = def.CompactMaxChars
	}
	t.CompactionModel = cmp.Or(strings.TrimSpace(t.CompactionModel), def.CompactionModel)
	t.Model = cmp.Or(strings.TrimSpace(t.Model), def.Model)
	t.ResearchModel = cmp.Or(strings.TrimSpace(t.ResearchModel), def.ResearchModel)
	if t.PriorContextDays <= 0 {
		t.PriorContextDays = def.PriorContextDays
	}
	if t.MaxDefers <= 0 {
		t.MaxDefers = def.MaxDefers
	}
	t.TriageInstructions = truncateText(strings.TrimSpace(t.TriageInstructions), 4000)

	t.FYIttlHoursByCategory = normalizeFYIttlMap(t.FYIttlHoursByCategory)
	if t.BoardMaxItems <= 0 {
		t.BoardMaxItems = def.BoardMaxItems
	}
	switch strings.ToLower(strings.TrimSpace(t.OverflowMode)) {
	case BoardOverflowDropOldest:
		t.OverflowMode = BoardOverflowDropOldest
	default:
		t.OverflowMode = BoardOverflowCollapseFYI
	}
	if t.ScheduledFlushTimes == nil {
		t.ScheduledFlushTimes = slices.Clone(def.ScheduledFlushTimes)
	} else {
		t.ScheduledFlushTimes = normalizeStringList(t.ScheduledFlushTimes)
	}
	if len(t.WatchBackoffMinutes) == 0 {
		t.WatchBackoffMinutes = slices.Clone(def.WatchBackoffMinutes)
	} else {
		t.WatchBackoffMinutes = slices.Clone(t.WatchBackoffMinutes)
	}
	if t.WatchMaxChecks <= 0 {
		t.WatchMaxChecks = def.WatchMaxChecks
	}
	if t.WorkerMaxToolRounds <= 0 {
		t.WorkerMaxToolRounds = def.WorkerMaxToolRounds
	}
	if t.WorkerBatchSize <= 0 {
		t.WorkerBatchSize = def.WorkerBatchSize
	}
	if t.DigestRetentionDays <= 0 {
		t.DigestRetentionDays = def.DigestRetentionDays
	}
	if t.BriefingRetentionDays <= 0 {
		t.BriefingRetentionDays = def.BriefingRetentionDays
	}
	t.Grouping = normalizeBriefingGroupingConfig(t.Grouping)
	return t
}

func cloneEventTriageConfig(t EventTriageConfig) EventTriageConfig {
	cp := normalizeEventTriageConfig(t)
	if cp.SettleTiers != nil {
		cp.SettleTiers = slices.Clone(cp.SettleTiers)
	}
	if len(cp.StreamProfiles) > 0 {
		cp.StreamProfiles = slices.Clone(cp.StreamProfiles)
	}
	if len(cp.FYIttlHoursByCategory) > 0 {
		cp.FYIttlHoursByCategory = maps.Clone(cp.FYIttlHoursByCategory)
	}
	if cp.ScheduledFlushTimes != nil {
		cp.ScheduledFlushTimes = slices.Clone(cp.ScheduledFlushTimes)
	}
	if cp.WatchBackoffMinutes != nil {
		cp.WatchBackoffMinutes = slices.Clone(cp.WatchBackoffMinutes)
	}
	if cp.Grouping != nil {
		cp.Grouping = normalizeBriefingGroupingConfig(cp.Grouping)
	}
	return cp
}

func validateTriageIntRange(field string, val, minVal, maxVal int, minLabel string) error {
	if val < minVal || val > maxVal {
		if minLabel != "" {
			return newErr(fmt.Sprintf("%s must be between %s and %d", field, minLabel, maxVal), http.StatusBadRequest)
		}
		return newErr(fmt.Sprintf("%s must be between %d and %d", field, minVal, maxVal), http.StatusBadRequest)
	}
	return nil
}

func validateEventTriageConfig(t EventTriageConfig) error {
	for _, chk := range []struct {
		field  string
		val    int
		minVal int
		maxVal int
	}{
		{"events.triage.max_pending_packets", t.MaxPendingPackets, 1, 200},
		{"events.triage.compact_min_events", t.CompactMinEvents, 1, 100},
		{"events.triage.compact_max_chars", t.CompactMaxChars, 100, 50000},
		{"events.triage.prior_context_days", t.PriorContextDays, 1, 90},
		{"events.triage.max_defers", t.MaxDefers, 1, 24},
		{"events.triage.board_max_items", t.BoardMaxItems, 1, 100},
		{"events.triage.watch_max_checks", t.WatchMaxChecks, 1, 50},
		{"events.triage.worker_max_tool_rounds", t.WorkerMaxToolRounds, 4, 30},
		{"events.triage.worker_batch_size", t.WorkerBatchSize, 1, 12},
		{"events.triage.digest_retention_days", t.DigestRetentionDays, 1, 365},
		{"events.triage.briefing_retention_days", t.BriefingRetentionDays, 1, 365},
	} {
		if err := validateTriageIntRange(chk.field, chk.val, chk.minVal, chk.maxVal, ""); err != nil {
			return err
		}
	}
	for i, tier := range t.SettleTiers {
		if strings.TrimSpace(tier.MatchExpr) == "" {
			return newErr(fmt.Sprintf("events.triage.settle_tiers[%d].match_expr is required", i), http.StatusBadRequest)
		}
		if _, err := CompileTriageRuleExpr(tier.MatchExpr); err != nil {
			return newErr(fmt.Sprintf("events.triage.settle_tiers[%d].match_expr invalid: %v", i, err), http.StatusBadRequest)
		}
		if err := validateTriageIntRange(fmt.Sprintf("events.triage.settle_tiers[%d].debounce_seconds", i), tier.DebounceSeconds, 0, 3600, ""); err != nil {
			return err
		}
		if err := validateTriageIntRange(fmt.Sprintf("events.triage.settle_tiers[%d].max_wait_seconds", i), tier.MaxWaitSeconds, tier.DebounceSeconds, 7200, "debounce_seconds"); err != nil {
			return err
		}
		if err := validateTriageIntRange(fmt.Sprintf("events.triage.settle_tiers[%d].max_events_per_packet", i), tier.MaxEventsPerPacket, 1, 500, ""); err != nil {
			return err
		}
	}
	for _, slot := range t.ScheduledFlushTimes {
		if _, ok := parseHHMM(slot); !ok {
			return newErr(fmt.Sprintf("events.triage.scheduled_flush_times entry %q must be HH:MM (00:00-23:59)", slot), http.StatusBadRequest)
		}
	}
	for i, mins := range t.WatchBackoffMinutes {
		if mins < 1 || mins > 1440 {
			return newErr(fmt.Sprintf("events.triage.watch_backoff_minutes[%d] must be between 1 and 1440", i), http.StatusBadRequest)
		}
	}
	for cat, hrs := range t.FYIttlHoursByCategory {
		if hrs < 1 || hrs > 720 {
			return newErr(fmt.Sprintf("events.triage.fyi_ttl_hours_by_category[%q] must be between 1 and 720", cat), http.StatusBadRequest)
		}
	}
	return validateBriefingGroupingConfig(t.Grouping)
}

func validateBriefingGroupingConfig(g *BriefingGroupingConfig) error {
	if g == nil {
		return nil
	}
	if g.JevSuggestThreshold != 0 && (g.JevSuggestThreshold < 0.1 || g.JevSuggestThreshold > 0.99) {
		return newErr("events.triage.grouping.jev_suggest_threshold must be between 0.1 and 0.99", http.StatusBadRequest)
	}
	if g.JevAutoAttachThreshold != 0 && (g.JevAutoAttachThreshold < 0.1 || g.JevAutoAttachThreshold > 0.99) {
		return newErr("events.triage.grouping.jev_auto_attach_threshold must be between 0.1 and 0.99", http.StatusBadRequest)
	}
	if g.JevSuggestThreshold != 0 && g.JevAutoAttachThreshold != 0 && g.JevSuggestThreshold > g.JevAutoAttachThreshold {
		return newErr("events.triage.grouping.jev_suggest_threshold cannot exceed jev_auto_attach_threshold", http.StatusBadRequest)
	}
	if g.JevAutoAttachMargin < 0 || g.JevAutoAttachMargin > 0.5 {
		return newErr("events.triage.grouping.jev_auto_attach_margin must be between 0 and 0.5", http.StatusBadRequest)
	}
	if g.MaxTracksPerBriefing != 0 {
		if err := validateTriageIntRange("events.triage.grouping.max_tracks_per_briefing", g.MaxTracksPerBriefing, 1, 20, ""); err != nil {
			return err
		}
	}
	return nil
}

func validateEventsRoutesAndTriage(e EventsConfig) error {
	for i, r := range e.ChannelRoutes {
		if !isValidAssistantChannelID(r.ChannelID) || r.ChannelID == "events" {
			return newErr(fmt.Sprintf("events.channel_routes[%d].channel_id invalid %q", i, r.ChannelID), http.StatusBadRequest)
		}
		if r.EventPrefix == "" && r.Source == "" && r.Subject == "" && r.Repo == "" {
			return newErr(fmt.Sprintf("events.channel_routes[%d] must specify at least one matcher (event_prefix, source, subject, or repo)", i), http.StatusBadRequest)
		}
	}
	return validateEventTriageConfig(e.Triage)
}

func resolveSettleTierForEvent(cfg EventTriageConfig, ev events.Event, pkt DigestPacket, active *BriefingItem) SettleTierConfig {
	norm := normalizeEventTriageConfig(cfg)
	env := buildTriageRuleEnv(ev, pkt, active)
	for _, tier := range norm.SettleTiers {
		matcher, err := CompileTriageRuleExpr(tier.MatchExpr)
		if err != nil {
			continue
		}
		if matcher.Match(env, &ev) {
			return tier
		}
	}
	if len(norm.SettleTiers) > 0 {
		return norm.SettleTiers[len(norm.SettleTiers)-1]
	}
	return DefaultSettleTiers()[len(DefaultSettleTiers())-1]
}
