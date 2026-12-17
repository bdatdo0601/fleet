package assistant

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	DefaultTriageMaxPendingDigests = 10

	IngressSinkNoise    = "noise"
	IngressSinkDigest   = "digest"
	IngressSinkEscalate = "escalate"

	TriageTierImmediate = "immediate"
	TriageTierFast      = "fast"
	TriageTierBursty    = "bursty"
	TriageTierLow       = "low"

	DefaultTriageFastDebounceSec        = 10
	DefaultTriageFastMaxWaitSec         = 30
	DefaultTriageBurstyDebounceSec      = 20
	DefaultTriageBurstyMaxWaitSec       = 60
	DefaultTriageLowDebounceSec         = 60
	DefaultTriageLowMaxWaitSec          = 180
	DefaultTriageBriefingMergeMins      = 15
	DefaultTriageModel                  = "deepseek/deepseek-v4.1-flash-1214"
	DefaultTriageBriefingModel          = "deepseek/deepseek-v4.1-flash-1214"
	DefaultTriageBriefingSynthesisModel = "anthropic/claude-sonnet-5.5"
)

// EventIngressRule defines an ordered deterministic rule evaluated against inbound events before default routing.
type EventIngressRule struct {
	ConfirmedStream string `json:"confirmed_stream,omitempty"`
	MutePattern     string `json:"mute_pattern,omitempty"`
	MuteSenderKey   string `json:"mute_sender_key,omitempty"`
	ID              string `json:"id"`
	Name            string `json:"name,omitempty"`
	Enabled         *bool  `json:"enabled,omitempty"`
	MatchQuery      string `json:"match_query"`
	Sink            string `json:"sink"` // noise | digest | escalate
	ChannelID       string `json:"channel_id,omitempty"`
	Priority        string `json:"priority,omitempty"`   // normal | urgent | immediate | fast | bursty | low
	ExpiresAt       string `json:"expires_at,omitempty"` // Optional RFC3339 expiry (used by temporary mute/snooze rules)
	Reason          string `json:"reason,omitempty"`
}

// EventTriageConfig configures the EDF Digest-first Triage sweep.
type EventTriageConfig struct {
	Enabled                *bool  `json:"enabled,omitempty"`
	MaxPendingDigests      int    `json:"max_pending_digests,omitempty"`
	FastDebounceSeconds    int    `json:"fast_debounce_seconds,omitempty"`
	FastMaxWaitSeconds     int    `json:"fast_max_wait_seconds,omitempty"`
	BurstyDebounceSeconds  int    `json:"bursty_debounce_seconds,omitempty"`
	BurstyMaxWaitSeconds   int    `json:"bursty_max_wait_seconds,omitempty"`
	LowDebounceSeconds     int    `json:"low_debounce_seconds,omitempty"`
	LowMaxWaitSeconds      int    `json:"low_max_wait_seconds,omitempty"`
	BriefingMergeMinutes   *int   `json:"briefing_merge_minutes,omitempty"`
	RespectQuietHours      *bool  `json:"respect_quiet_hours,omitempty"`
	Model                  string `json:"model,omitempty"`
	DigestModel            string `json:"digest_model,omitempty"`
	BriefingModel          string `json:"briefing_model,omitempty"`
	BriefingSynthesisModel string `json:"briefing_synthesis_model,omitempty"`
	JevScoringEnabled      *bool  `json:"jev_scoring_enabled,omitempty"`
}

// DefaultEventTriageConfig returns default settings for the EDF Digest-first Triage sweep.
func DefaultEventTriageConfig() EventTriageConfig {
	on := true
	jevOn := true
	respectQuiet := true
	mergeMins := DefaultTriageBriefingMergeMins
	return EventTriageConfig{
		Enabled:               &on,
		MaxPendingDigests:     DefaultTriageMaxPendingDigests,
		FastDebounceSeconds:   DefaultTriageFastDebounceSec,
		FastMaxWaitSeconds:    DefaultTriageFastMaxWaitSec,
		BurstyDebounceSeconds: DefaultTriageBurstyDebounceSec,
		BurstyMaxWaitSeconds:  DefaultTriageBurstyMaxWaitSec,
		LowDebounceSeconds:    DefaultTriageLowDebounceSec,
		LowMaxWaitSeconds:     DefaultTriageLowMaxWaitSec,
		BriefingMergeMinutes:  &mergeMins,
		RespectQuietHours:     &respectQuiet,
		BriefingModel:         DefaultTriageBriefingModel,
		JevScoringEnabled:     &jevOn,
	}
}

func normalizeEventTriageConfig(t EventTriageConfig) EventTriageConfig {
	def := DefaultEventTriageConfig()
	t.Enabled = cloneBoolPtr(t.Enabled, def.Enabled)
	t.RespectQuietHours = cloneBoolPtr(t.RespectQuietHours, def.RespectQuietHours)
	if t.MaxPendingDigests <= 0 {
		t.MaxPendingDigests = def.MaxPendingDigests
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
	if t.LowDebounceSeconds <= 0 {
		t.LowDebounceSeconds = def.LowDebounceSeconds
	}
	if t.LowMaxWaitSeconds <= 0 {
		t.LowMaxWaitSeconds = max(def.LowMaxWaitSeconds, t.LowDebounceSeconds)
	}
	if t.BriefingMergeMinutes != nil && (*t.BriefingMergeMinutes < 0 || *t.BriefingMergeMinutes > 120) {
		clamped := min(max(*t.BriefingMergeMinutes, 0), 120)
		t.BriefingMergeMinutes = &clamped
	}
	t.Model = strings.TrimSpace(t.Model)
	t.DigestModel = strings.TrimSpace(t.DigestModel)
	t.BriefingModel = cmp.Or(strings.TrimSpace(t.BriefingModel), DefaultTriageBriefingModel)
	t.BriefingSynthesisModel = strings.TrimSpace(t.BriefingSynthesisModel)
	t.JevScoringEnabled = cloneBoolPtr(t.JevScoringEnabled, def.JevScoringEnabled)
	return t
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
	case TriageTierBursty:
		return norm.BurstyDebounceSeconds, norm.BurstyMaxWaitSeconds
	case TriageTierLow:
		return norm.LowDebounceSeconds, norm.LowMaxWaitSeconds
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
		if r.Sink == IngressSinkNoise && sharedMuteQuery(r.MatchQuery) {
			off := false
			r.Enabled = &off
		}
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
		field    string
		val      int
		minVal   int
		maxVal   int
		minLabel string
	}{
		{"events.triage.max_pending_digests", t.MaxPendingDigests, 1, 100, ""},
		{"events.triage.fast_debounce_seconds", t.FastDebounceSeconds, 1, 600, ""},
		{"events.triage.fast_max_wait_seconds", t.FastMaxWaitSeconds, t.FastDebounceSeconds, 1800, "fast_debounce_seconds"},
		{"events.triage.bursty_debounce_seconds", t.BurstyDebounceSeconds, 1, 600, ""},
		{"events.triage.bursty_max_wait_seconds", t.BurstyMaxWaitSeconds, t.BurstyDebounceSeconds, 3600, "bursty_debounce_seconds"},
		{"events.triage.low_debounce_seconds", t.LowDebounceSeconds, 1, 1800, ""},
		{"events.triage.low_max_wait_seconds", t.LowMaxWaitSeconds, t.LowDebounceSeconds, 3600, "low_debounce_seconds"},
	} {
		if err := validateTriageIntRange(chk.field, chk.val, chk.minVal, chk.maxVal, chk.minLabel); err != nil {
			return err
		}
	}
	if t.BriefingMergeMinutes != nil && (*t.BriefingMergeMinutes < 0 || *t.BriefingMergeMinutes > 120) {
		return newErr("events.triage.briefing_merge_minutes must be between 0 and 120", http.StatusBadRequest)
	}
	return nil
}
