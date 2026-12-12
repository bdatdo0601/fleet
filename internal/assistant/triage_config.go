package assistant

import (
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
)

const (
	DefaultTriageIntervalMinutes     = 15
	DefaultTriageMaxEscalationsPerHr = 12
	DefaultTriageMinSalienceTrigger  = 8.0
)

// EventIngressRule defines an ordered deterministic rule evaluated against inbound events before default routing.
type EventIngressRule struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	Enabled    *bool  `json:"enabled,omitempty"`
	MatchQuery string `json:"match_query"`
	Sink       string `json:"sink"` // noise | digest | immediate
	ChannelID  string `json:"channel_id,omitempty"`
	Priority   string `json:"priority,omitempty"` // normal | urgent
}

// EventTriageConfig configures the cadenced Digest-first Triage sweep.
type EventTriageConfig struct {
	Enabled                 *bool   `json:"enabled,omitempty"`
	IntervalMinutes         int     `json:"interval_minutes,omitempty"`
	MaxEscalationsPerHour   int     `json:"max_escalations_per_hour,omitempty"`
	MinSalienceEarlyTrigger float64 `json:"min_salience_early_trigger,omitempty"`
	RespectQuietHours       *bool   `json:"respect_quiet_hours,omitempty"`
	Model                   string  `json:"model,omitempty"`
}

// DefaultEventTriageConfig returns default settings for the cadenced Digest-first Triage sweep.
func DefaultEventTriageConfig() EventTriageConfig {
	on := true
	respectQuiet := true
	return EventTriageConfig{
		Enabled:                 &on,
		IntervalMinutes:         DefaultTriageIntervalMinutes,
		MaxEscalationsPerHour:   DefaultTriageMaxEscalationsPerHr,
		MinSalienceEarlyTrigger: DefaultTriageMinSalienceTrigger,
		RespectQuietHours:       &respectQuiet,
	}
}

func normalizeEventTriageConfig(t EventTriageConfig) EventTriageConfig {
	def := DefaultEventTriageConfig()
	t.Enabled = cloneBoolPtr(t.Enabled, def.Enabled)
	t.RespectQuietHours = cloneBoolPtr(t.RespectQuietHours, def.RespectQuietHours)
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
	t.Model = strings.TrimSpace(t.Model)
	return t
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
		if r.Priority != "urgent" && r.Priority != "" {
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
	if t.IntervalMinutes < 1 || t.IntervalMinutes > 1440 {
		return newErr("events.triage.interval_minutes must be between 1 and 1440", http.StatusBadRequest)
	}
	if t.MaxEscalationsPerHour < 1 || t.MaxEscalationsPerHour > 200 {
		return newErr("events.triage.max_escalations_per_hour must be between 1 and 200", http.StatusBadRequest)
	}
	if math.IsNaN(t.MinSalienceEarlyTrigger) || math.IsInf(t.MinSalienceEarlyTrigger, 0) || t.MinSalienceEarlyTrigger < 0.1 || t.MinSalienceEarlyTrigger > 100 {
		return newErr("events.triage.min_salience_early_trigger must be between 0.1 and 100", http.StatusBadRequest)
	}
	return nil
}
