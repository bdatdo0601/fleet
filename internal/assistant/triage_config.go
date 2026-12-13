package assistant

import (
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	DefaultTriageIntervalMinutes     = 15
	DefaultTriageMaxEscalationsPerHr = 12
	DefaultTriageMinSalienceTrigger  = 8.0

	TriageModeDebounce = "debounce"
	TriageModeInterval = "interval"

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
	Sink       string `json:"sink"` // noise | digest | immediate
	ChannelID  string `json:"channel_id,omitempty"`
	Priority   string `json:"priority,omitempty"` // normal | urgent | immediate | fast | bursty | low
}

// EventTriageConfig configures the Digest-first Triage sweep.
type EventTriageConfig struct {
	Enabled                 *bool   `json:"enabled,omitempty"`
	Mode                    string  `json:"mode,omitempty"` // debounce | interval
	IntervalMinutes         int     `json:"interval_minutes,omitempty"`
	MaxEscalationsPerHour   int     `json:"max_escalations_per_hour,omitempty"`
	MinSalienceEarlyTrigger float64 `json:"min_salience_early_trigger,omitempty"`
	FastDebounceSeconds     int     `json:"fast_debounce_seconds,omitempty"`
	FastMaxWaitSeconds      int     `json:"fast_max_wait_seconds,omitempty"`
	BurstyDebounceSeconds   int     `json:"bursty_debounce_seconds,omitempty"`
	BurstyMaxWaitSeconds    int     `json:"bursty_max_wait_seconds,omitempty"`
	BriefingMergeMinutes    *int    `json:"briefing_merge_minutes,omitempty"`
	RespectQuietHours       *bool   `json:"respect_quiet_hours,omitempty"`
	Model                   string  `json:"model,omitempty"`
}

// DefaultEventTriageConfig returns default settings for the Digest-first Triage sweep.
func DefaultEventTriageConfig() EventTriageConfig {
	on := true
	respectQuiet := true
	mergeMins := DefaultTriageBriefingMergeMins
	return EventTriageConfig{
		Enabled:                 &on,
		Mode:                    TriageModeDebounce,
		IntervalMinutes:         DefaultTriageIntervalMinutes,
		MaxEscalationsPerHour:   DefaultTriageMaxEscalationsPerHr,
		MinSalienceEarlyTrigger: DefaultTriageMinSalienceTrigger,
		FastDebounceSeconds:     DefaultTriageFastDebounceSec,
		FastMaxWaitSeconds:      DefaultTriageFastMaxWaitSec,
		BurstyDebounceSeconds:   DefaultTriageBurstyDebounceSec,
		BurstyMaxWaitSeconds:    DefaultTriageBurstyMaxWaitSec,
		BriefingMergeMinutes:    &mergeMins,
		RespectQuietHours:       &respectQuiet,
	}
}

func normalizeEventTriageConfig(t EventTriageConfig) EventTriageConfig {
	def := DefaultEventTriageConfig()
	t.Enabled = cloneBoolPtr(t.Enabled, def.Enabled)
	t.RespectQuietHours = cloneBoolPtr(t.RespectQuietHours, def.RespectQuietHours)
	t.Mode = strings.ToLower(strings.TrimSpace(t.Mode))
	if t.Mode == "" {
		t.Mode = def.Mode
	}
	if t.IntervalMinutes <= 0 {
		t.IntervalMinutes = def.IntervalMinutes
	}
	t.IntervalMinutes = min(t.IntervalMinutes, 1440)
	if t.MaxEscalationsPerHour <= 0 {
		t.MaxEscalationsPerHour = def.MaxEscalationsPerHour
	}
	if t.MinSalienceEarlyTrigger <= 0 {
		t.MinSalienceEarlyTrigger = def.MinSalienceEarlyTrigger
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
		evType := strings.ToLower(strings.TrimSpace(ev.Type))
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
		r.Sink = strings.ToLower(strings.TrimSpace(r.Sink))
		r.ChannelID = normalizeChannelIDValue(r.ChannelID)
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

func cloneIngressRules(rules []EventIngressRule) []EventIngressRule {
	if len(rules) == 0 {
		return nil
	}
	return slices.Clone(rules)
}

func validateIngressRulesAndTriage(e EventsConfig) error {
	if err := validateEventRoutesAndChannelRoutes(e); err != nil {
		return err
	}
	if err := validateEventIngressRules(e.IngressRules); err != nil {
		return err
	}
	return validateEventTriageConfig(e.Triage)
}

func validateEventRoutesAndChannelRoutes(e EventsConfig) error {
	for evType, route := range e.Routes {
		switch route {
		case "events_only", "ops_notify", "batch", "triage", "wake_ops", "escalate_general":
		default:
			return newErr(fmt.Sprintf("events.routes[%q] invalid action %q (expected events_only, ops_notify, batch, triage, wake_ops, or escalate_general)", evType, route), http.StatusBadRequest)
		}
	}
	for i, r := range e.ChannelRoutes {
		if !isValidAssistantChannelID(r.ChannelID) || r.ChannelID == "events" {
			return newErr(fmt.Sprintf("events.channel_routes[%d].channel_id invalid %q", i, r.ChannelID), http.StatusBadRequest)
		}
		if r.EventPrefix == "" && r.Source == "" && r.Subject == "" && r.Repo == "" {
			return newErr(fmt.Sprintf("events.channel_routes[%d] must specify at least one matcher (event_prefix, source, subject, or repo)", i), http.StatusBadRequest)
		}
	}
	return nil
}

func validateEventIngressRules(rules []EventIngressRule) error {
	for i, r := range rules {
		if strings.TrimSpace(r.MatchQuery) == "" {
			return newErr(fmt.Sprintf("events.ingress_rules[%d].match_query is required", i), http.StatusBadRequest)
		}
		if _, err := parseStreamQuery(r.MatchQuery); err != nil {
			return newErr(fmt.Sprintf("events.ingress_rules[%d].match_query invalid: %v", i, err), http.StatusBadRequest)
		}
		switch r.Sink {
		case "noise", "digest", "immediate":
		default:
			return newErr(fmt.Sprintf("events.ingress_rules[%d].sink invalid %q (expected noise, digest, or immediate)", i, r.Sink), http.StatusBadRequest)
		}
		if r.ChannelID != "" && (!isValidAssistantChannelID(r.ChannelID) || r.ChannelID == "events") {
			return newErr(fmt.Sprintf("events.ingress_rules[%d].channel_id invalid %q", i, r.ChannelID), http.StatusBadRequest)
		}
	}
	return nil
}

func validateEventTriageConfig(t EventTriageConfig) error {
	switch t.Mode {
	case TriageModeDebounce, TriageModeInterval:
	default:
		return newErr(fmt.Sprintf("events.triage.mode invalid %q (expected debounce or interval)", t.Mode), http.StatusBadRequest)
	}
	if t.IntervalMinutes < 1 || t.IntervalMinutes > 1440 {
		return newErr("events.triage.interval_minutes must be between 1 and 1440", http.StatusBadRequest)
	}
	if t.MaxEscalationsPerHour < 1 || t.MaxEscalationsPerHour > 200 {
		return newErr("events.triage.max_escalations_per_hour must be between 1 and 200", http.StatusBadRequest)
	}
	if math.IsNaN(t.MinSalienceEarlyTrigger) || math.IsInf(t.MinSalienceEarlyTrigger, 0) || t.MinSalienceEarlyTrigger < 0.1 || t.MinSalienceEarlyTrigger > 100 {
		return newErr("events.triage.min_salience_early_trigger must be between 0.1 and 100", http.StatusBadRequest)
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
	return nil
}
