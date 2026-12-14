package assistant

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	DefaultTriageMaxEscalationsPerHr = 12
	DefaultTriageMaxHolds            = 3
	DefaultTriageMaxHoldHours        = 24

	IngressSinkNoise    = "noise"
	IngressSinkDigest   = "digest"
	IngressSinkEscalate = "escalate"

	TriageTierImmediate = "immediate"
	TriageTierFast      = "fast"
	TriageTierBursty    = "bursty"
	TriageTierLow       = "low"

	DefaultTriageFastDebounceSec   = 15
	DefaultTriageFastMaxWaitSec    = 45
	DefaultTriageBurstyDebounceSec = 30
	DefaultTriageBurstyMaxWaitSec  = 120
	DefaultTriageBriefingMergeMins = 15
)

// EventIngressRule defines an ordered deterministic rule evaluated against inbound events before default routing.
type EventIngressRule struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	Enabled    *bool  `json:"enabled,omitempty"`
	MatchQuery string `json:"match_query"`
	Sink       string `json:"sink"` // noise | digest | escalate
	ChannelID  string `json:"channel_id,omitempty"`
	Priority   string `json:"priority,omitempty"`   // normal | urgent | immediate | fast | bursty | low
	ExpiresAt  string `json:"expires_at,omitempty"` // Optional RFC3339 expiry (used by temporary mute/snooze rules)
	Reason     string `json:"reason,omitempty"`
}

// EventTriageConfig configures the EDF Digest-first Triage sweep.
type EventTriageConfig struct {
	Enabled               *bool  `json:"enabled,omitempty"`
	MaxEscalationsPerHour int    `json:"max_escalations_per_hour,omitempty"`
	FastDebounceSeconds   int    `json:"fast_debounce_seconds,omitempty"`
	FastMaxWaitSeconds    int    `json:"fast_max_wait_seconds,omitempty"`
	BurstyDebounceSeconds int    `json:"bursty_debounce_seconds,omitempty"`
	BurstyMaxWaitSeconds  int    `json:"bursty_max_wait_seconds,omitempty"`
	BriefingMergeMinutes  *int   `json:"briefing_merge_minutes,omitempty"`
	MaxHolds              int    `json:"max_holds,omitempty"`
	MaxHoldHours          int    `json:"max_hold_hours,omitempty"`
	RespectQuietHours     *bool  `json:"respect_quiet_hours,omitempty"`
	Model                 string `json:"model,omitempty"`
}

// DefaultEventTriageConfig returns default settings for the EDF Digest-first Triage sweep.
func DefaultEventTriageConfig() EventTriageConfig {
	on := true
	respectQuiet := true
	mergeMins := DefaultTriageBriefingMergeMins
	return EventTriageConfig{
		Enabled:               &on,
		MaxEscalationsPerHour: DefaultTriageMaxEscalationsPerHr,
		FastDebounceSeconds:   DefaultTriageFastDebounceSec,
		FastMaxWaitSeconds:    DefaultTriageFastMaxWaitSec,
		BurstyDebounceSeconds: DefaultTriageBurstyDebounceSec,
		BurstyMaxWaitSeconds:  DefaultTriageBurstyMaxWaitSec,
		BriefingMergeMinutes:  &mergeMins,
		MaxHolds:              DefaultTriageMaxHolds,
		MaxHoldHours:          DefaultTriageMaxHoldHours,
		RespectQuietHours:     &respectQuiet,
	}
}

func normalizeEventTriageConfig(t EventTriageConfig) EventTriageConfig {
	def := DefaultEventTriageConfig()
	t.Enabled = cloneBoolPtr(t.Enabled, def.Enabled)
	t.RespectQuietHours = cloneBoolPtr(t.RespectQuietHours, def.RespectQuietHours)
	if t.MaxEscalationsPerHour <= 0 {
		t.MaxEscalationsPerHour = def.MaxEscalationsPerHour
	}
	if t.FastDebounceSeconds <= 0 {
		t.FastDebounceSeconds = def.FastDebounceSeconds
	}
	if t.FastMaxWaitSeconds <= 0 {
		t.FastMaxWaitSeconds = max(def.FastMaxWaitSeconds, t.FastDebounceSeconds)
	}
	if t.BurstyDebounceSeconds <= 0 {
		t.BurstyDebounceSeconds = def.BurstyDebounceSeconds
	}
	if t.BurstyMaxWaitSeconds <= 0 {
		t.BurstyMaxWaitSeconds = max(def.BurstyMaxWaitSeconds, t.BurstyDebounceSeconds)
	}
	t.BriefingMergeMinutes = cloneIntPtr(t.BriefingMergeMinutes, def.BriefingMergeMinutes)
	if t.MaxHolds <= 0 {
		t.MaxHolds = def.MaxHolds
	}
	if t.MaxHoldHours <= 0 {
		t.MaxHoldHours = def.MaxHoldHours
	}
	t.Model = strings.TrimSpace(t.Model)
	return t
}

func effectiveBriefingMergeMinutes(t EventTriageConfig) int {
	norm := normalizeEventTriageConfig(t)
	if norm.BriefingMergeMinutes == nil {
		return DefaultTriageBriefingMergeMins
	}
	return max(*norm.BriefingMergeMinutes, 0)
}

func normalizeTriageTier(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "urgent", TriageTierImmediate:
		return TriageTierImmediate
	case TriageTierFast:
		return TriageTierFast
	case TriageTierBursty:
		return TriageTierBursty
	case TriageTierLow:
		return TriageTierLow
	default:
		return ""
	}
}

func triageTierRank(tier string) int {
	switch normalizeTriageTier(tier) {
	case TriageTierImmediate:
		return 4
	case TriageTierFast:
		return 3
	case TriageTierBursty:
		return 2
	case TriageTierLow:
		return 1
	default:
		return 0
	}
}

func higherTriageTier(a, b string) string {
	na := normalizeTriageTier(a)
	nb := normalizeTriageTier(b)
	if triageTierRank(nb) > triageTierRank(na) {
		return nb
	}
	if na != "" {
		return na
	}
	return TriageTierFast
}

func triageTierTimings(cfg EventTriageConfig, tier string) (debounceSec, maxWaitSec int) {
	norm := normalizeEventTriageConfig(cfg)
	switch normalizeTriageTier(tier) {
	case TriageTierImmediate:
		return 0, 0
	case TriageTierBursty, TriageTierLow:
		return norm.BurstyDebounceSeconds, norm.BurstyMaxWaitSeconds
	default:
		return norm.FastDebounceSeconds, norm.FastMaxWaitSeconds
	}
}

func classifyConversationTriageTier(evs []events.Event) (string, bool) {
	for _, ev := range evs {
		conv, ok := extractConversationPayload(ev)
		if !ok {
			continue
		}
		prov := strings.ToLower(strings.TrimSpace(conv.Provider))
		if prov == "signal" || prov == "imessage" {
			return TriageTierBursty, true
		}
		sig := strings.ToLower(strings.TrimSpace(conv.Signal))
		if prov == "slack" && (conv.IsDM || conv.IsMention || conv.IsDelegation ||
			sig == "dm" || sig == "mention" || sig == "delegation" || sig == "reaction_unmapped") {
			return TriageTierFast, true
		}
		return TriageTierBursty, true
	}
	return "", false
}

func isFastTriageCategoryOrType(evs []events.Event, category, sev string) bool {
	if sev == "warn" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "github", "agent", "email", "gmail":
		return true
	}
	for _, ev := range evs {
		evType := normalizeGitHubEventType(ev.Type)
		if strings.HasPrefix(evType, "github.") ||
			strings.HasPrefix(evType, "agent.") ||
			strings.Contains(evType, "email") ||
			strings.Contains(evType, "gmail") {
			return true
		}
	}
	return false
}

func classifyDigestTriageTier(evs []events.Event, category, severity, rulePriority string) string {
	if override := normalizeTriageTier(rulePriority); override != "" {
		return override
	}
	sev := strings.ToLower(strings.TrimSpace(severity))
	if sev == "error" || sev == "critical" {
		return TriageTierImmediate
	}
	for _, ev := range evs {
		evType := strings.ToLower(strings.TrimSpace(ev.Type))
		if evType == "agent.watch" || evType == "agent.handoff" {
			return TriageTierImmediate
		}
	}
	if tier, ok := classifyConversationTriageTier(evs); ok {
		return tier
	}
	if isFastTriageCategoryOrType(evs, category, sev) {
		return TriageTierFast
	}
	return TriageTierLow
}

func normalizeIngressRules(rules []EventIngressRule) []EventIngressRule {
	if len(rules) == 0 {
		return nil
	}
	out := make([]EventIngressRule, 0, len(rules))
	for i, r := range rules {
		r.ID = strings.TrimSpace(r.ID)
		if r.ID == "" {
			r.ID = fmt.Sprintf("rule-%d", i+1)
		}
		r.Name = strings.TrimSpace(r.Name)
		r.Enabled = cloneBoolPtr(r.Enabled, nil)
		r.MatchQuery = strings.TrimSpace(r.MatchQuery)
		r.Sink = normalizeIngressSink(r.Sink)
		r.ChannelID = normalizeChannelIDValue(r.ChannelID)
		r.ExpiresAt = strings.TrimSpace(r.ExpiresAt)
		r.Reason = truncateText(strings.TrimSpace(r.Reason), 240)
		r.Priority = strings.ToLower(strings.TrimSpace(r.Priority))
		switch r.Priority {
		case "", "normal", "urgent", TriageTierImmediate, TriageTierFast, TriageTierBursty, TriageTierLow:
		default:
			r.Priority = "normal"
		}
		out = append(out, r)
	}
	return out
}

func normalizeIngressSink(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case IngressSinkNoise:
		return IngressSinkNoise
	case IngressSinkDigest:
		return IngressSinkDigest
	case IngressSinkEscalate, "immediate":
		return IngressSinkEscalate
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func cloneIngressRules(rules []EventIngressRule) []EventIngressRule {
	if len(rules) == 0 {
		return nil
	}
	return slices.Clone(rules)
}

func validateIngressRulesAndTriage(e EventsConfig) error {
	for i, r := range e.ChannelRoutes {
		if !isValidAssistantChannelID(r.ChannelID) || r.ChannelID == "events" {
			return newErr(fmt.Sprintf("events.channel_routes[%d].channel_id invalid %q", i, r.ChannelID), http.StatusBadRequest)
		}
		if r.EventPrefix == "" && r.Source == "" && r.Subject == "" && r.Repo == "" {
			return newErr(fmt.Sprintf("events.channel_routes[%d] must specify at least one matcher (event_prefix, source, subject, or repo)", i), http.StatusBadRequest)
		}
	}
	if err := validateEventIngressRules(e.IngressRules); err != nil {
		return err
	}
	return validateEventTriageConfig(e.Triage)
}

func validateEventIngressRules(rules []EventIngressRule) error {
	for i, r := range rules {
		if strings.TrimSpace(r.MatchQuery) == "" {
			return newErr(fmt.Sprintf("events.ingress_rules[%d].match_query is required", i), http.StatusBadRequest)
		}
		if _, err := parseStreamQuery(r.MatchQuery); err != nil {
			return newErr(fmt.Sprintf("events.ingress_rules[%d].match_query invalid: %v", i, err), http.StatusBadRequest)
		}
		switch normalizeIngressSink(r.Sink) {
		case IngressSinkNoise, IngressSinkDigest, IngressSinkEscalate:
		default:
			return newErr(fmt.Sprintf("events.ingress_rules[%d].sink invalid %q (expected noise, digest, or escalate)", i, r.Sink), http.StatusBadRequest)
		}
		if r.ChannelID != "" && (!isValidAssistantChannelID(r.ChannelID) || r.ChannelID == "events") {
			return newErr(fmt.Sprintf("events.ingress_rules[%d].channel_id invalid %q", i, r.ChannelID), http.StatusBadRequest)
		}
		if strings.TrimSpace(r.ExpiresAt) != "" {
			if _, err := time.Parse(time.RFC3339, strings.TrimSpace(r.ExpiresAt)); err != nil {
				return newErr(fmt.Sprintf("events.ingress_rules[%d].expires_at must be RFC3339: %v", i, err), http.StatusBadRequest)
			}
		}
	}
	return nil
}

func validateEventTriageConfig(t EventTriageConfig) error {
	if t.MaxEscalationsPerHour < 1 || t.MaxEscalationsPerHour > 200 {
		return newErr("events.triage.max_escalations_per_hour must be between 1 and 200", http.StatusBadRequest)
	}
	if t.FastDebounceSeconds < 1 || t.FastDebounceSeconds > 600 {
		return newErr("events.triage.fast_debounce_seconds must be between 1 and 600", http.StatusBadRequest)
	}
	if t.FastMaxWaitSeconds < t.FastDebounceSeconds || t.FastMaxWaitSeconds > 1800 {
		return newErr("events.triage.fast_max_wait_seconds must be between fast_debounce_seconds and 1800", http.StatusBadRequest)
	}
	if t.BurstyDebounceSeconds < 1 || t.BurstyDebounceSeconds > 600 {
		return newErr("events.triage.bursty_debounce_seconds must be between 1 and 600", http.StatusBadRequest)
	}
	if t.BurstyMaxWaitSeconds < t.BurstyDebounceSeconds || t.BurstyMaxWaitSeconds > 3600 {
		return newErr("events.triage.bursty_max_wait_seconds must be between bursty_debounce_seconds and 3600", http.StatusBadRequest)
	}
	if t.BriefingMergeMinutes != nil && (*t.BriefingMergeMinutes < 0 || *t.BriefingMergeMinutes > 120) {
		return newErr("events.triage.briefing_merge_minutes must be between 0 and 120", http.StatusBadRequest)
	}
	if t.MaxHolds < 1 || t.MaxHolds > 20 {
		return newErr("events.triage.max_holds must be between 1 and 20", http.StatusBadRequest)
	}
	if t.MaxHoldHours < 1 || t.MaxHoldHours > 168 {
		return newErr("events.triage.max_hold_hours must be between 1 and 168", http.StatusBadRequest)
	}
	return nil
}
