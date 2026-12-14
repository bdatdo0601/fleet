package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// EventTrustCategoryView describes one observed or configured (source, type) category for the Permissions UI.
type EventTrustCategoryView struct {
	Source      string `json:"source"`
	Type        string `json:"type"`
	Count       int    `json:"count,omitempty"`
	LastSeen    string `json:"last_seen,omitempty"`
	SampleTitle string `json:"sample_title,omitempty"`
	SampleActor string `json:"sample_actor,omitempty"`
	Trust       string `json:"trust"`
	Trusted     bool   `json:"trusted"`
	RuleSource  string `json:"rule_source"`
}

// EventTrustSuggestion represents an on-demand jev-1.14 trust recommendation for human review.
type EventTrustSuggestion struct {
	Source         string  `json:"source"`
	Type           string  `json:"type"`
	SuggestedTrust string  `json:"suggested_trust"`
	Confidence     float64 `json:"confidence,omitempty"`
	Reason         string  `json:"reason"`
	Count          int     `json:"count,omitempty"`
	SampleTitle    string  `json:"sample_title,omitempty"`
}

func (e *Engine) effectiveOwnerPolicy() (OwnerPolicy, bool) {
	if e == nil || e.deps == nil {
		return DefaultOwnerPolicy(), false
	}
	pol, err := e.deps.OwnerPolicy()
	if err != nil {
		return DefaultOwnerPolicy(), false
	}
	return pol, true
}

func (e *Engine) effectiveEventTrustRules() []EventTrustRule {
	if pol, ok := e.effectiveOwnerPolicy(); ok {
		if e.isUserSpaceMode() || len(pol.EventTrust) > 0 {
			return pol.EventTrust
		}
	}
	if e != nil {
		return e.Config().Events.TrustRules
	}
	return nil
}

func (e *Engine) effectiveUntrustedAllowNetwork(cfg Config) bool {
	if e != nil && e.isUserSpaceMode() {
		if pol, ok := e.effectiveOwnerPolicy(); ok {
			return pol.UntrustedAllowNetwork
		}
		return false
	}
	return cfg.Sandbox.UntrustedAllowNetwork
}

func (e *Engine) evaluateEventTrustWithSource(ev events.Event) (bool, string) {
	rules := e.effectiveEventTrustRules()
	return EvaluateEventTrust(rules, ev, func(device string) bool {
		_, tr := e.isTrustedDevice(device)
		return tr
	})
}

func (e *Engine) isBatchTrusted(batch []events.Event) bool {
	rules := e.effectiveEventTrustRules()
	return EvaluateBatchTrust(rules, batch, func(device string) bool {
		_, tr := e.isTrustedDevice(device)
		return tr
	})
}

func untrustedEventRefsForEvent(ev events.Event, trustSource string) []UntrustedEventRef {
	return NormalizeUntrustedEventRefs([]UntrustedEventRef{{
		EventID:     ev.ID,
		Source:      ev.Source,
		Type:        ev.Type,
		Actor:       ev.Actor,
		TrustSource: trustSource,
	}})
}

func (e *Engine) collectUntrustedEventRefs(evs []events.Event) []UntrustedEventRef {
	if len(evs) == 0 {
		return nil
	}
	refs := make([]UntrustedEventRef, 0, len(evs))
	for _, ev := range evs {
		if trusted, trustSrc := e.evaluateEventTrustWithSource(ev); !trusted {
			refs = append(refs, UntrustedEventRef{
				EventID:     ev.ID,
				Source:      ev.Source,
				Type:        ev.Type,
				Actor:       ev.Actor,
				TrustSource: trustSrc,
			})
		}
	}
	return NormalizeUntrustedEventRefs(refs)
}

func extractTriggerEventIDsFromPayload(payload map[string]any) []int64 {
	if len(payload) == 0 {
		return nil
	}
	var out []int64
	seen := make(map[int64]bool)
	add := func(id int64) {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if raw := payload["trigger_event_ids"]; raw != nil {
		switch v := raw.(type) {
		case []int64:
			for _, id := range v {
				add(id)
			}
		case []int:
			for _, id := range v {
				add(int64(id))
			}
		case []any:
			for _, item := range v {
				switch n := item.(type) {
				case float64:
					add(int64(n))
				case int64:
					add(n)
				case int:
					add(int64(n))
				}
			}
		}
	}
	if rawID, ok := payload["event_id"].(float64); ok && rawID > 0 {
		add(int64(rawID))
	} else if rawID, ok := payload["event_id"].(int64); ok && rawID > 0 {
		add(rawID)
	}
	return out
}

func extractUntrustedEventRefsFromPayload(payload map[string]any) []UntrustedEventRef {
	if len(payload) == 0 {
		return nil
	}
	raw, ok := payload["untrusted_events"]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []UntrustedEventRef:
		return NormalizeUntrustedEventRefs(v)
	case []any:
		out := make([]UntrustedEventRef, 0, len(v))
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			var eid int64
			if rawID, ok := m["event_id"].(float64); ok && rawID > 0 {
				eid = int64(rawID)
			}
			out = append(out, UntrustedEventRef{
				EventID:     eid,
				Source:      strArg(m, "source"),
				Type:        strArg(m, "type"),
				Actor:       strArg(m, "actor"),
				TrustSource: strArg(m, "trust_source"),
			})
		}
		return NormalizeUntrustedEventRefs(out)
	default:
		return nil
	}
}

func resolveEventUntrustedRefs(ev events.Event, trustSource string) []UntrustedEventRef {
	if refs := extractUntrustedEventRefsFromPayload(ev.Payload); len(refs) > 0 {
		return refs
	}
	return untrustedEventRefsForEvent(ev, trustSource)
}

func setPayloadEventTrust(payload map[string]any, trusted bool, refs []UntrustedEventRef) {
	if payload == nil {
		return
	}
	payload["untrusted_event"] = !trusted
	if !trusted {
		if norm := NormalizeUntrustedEventRefs(refs); len(norm) > 0 {
			payload["untrusted_events"] = norm
		}
	}
}

// BuildEventTrustView merges observed events.db categories with explicit trust rules and defaults.
func BuildEventTrustView(observed []events.ObservedEventCategory, rules []EventTrustRule, trustedDeviceFn func(string) bool) []EventTrustCategoryView {
	out := make([]EventTrustCategoryView, 0, len(observed)+len(rules))
	seen := make(map[string]bool, len(observed))
	for _, cat := range observed {
		src := strings.ToLower(strings.TrimSpace(cat.Source))
		typ := strings.ToLower(strings.TrimSpace(cat.Type))
		key := src + "\x00" + typ
		seen[key] = true
		ev := events.Event{
			Source: cat.Source,
			Type:   cat.Type,
			Actor:  cat.SampleActor,
			Title:  cat.SampleTitle,
		}
		trusted, ruleSrc := EvaluateEventTrust(rules, ev, trustedDeviceFn)
		verdict := "untrusted"
		if trusted {
			verdict = "trusted"
		}
		out = append(out, EventTrustCategoryView{
			Source:      cat.Source,
			Type:        cat.Type,
			Count:       cat.Count,
			LastSeen:    cat.LastSeen,
			SampleTitle: cat.SampleTitle,
			SampleActor: cat.SampleActor,
			Trust:       verdict,
			Trusted:     trusted,
			RuleSource:  ruleSrc,
		})
	}
	for _, r := range normalizeEventTrustRules(rules) {
		if r.Actor != "" || r.Type == "*" || strings.HasSuffix(r.Source, ":*") {
			continue
		}
		key := r.Source + "\x00" + r.Type
		if seen[key] {
			continue
		}
		out = append(out, EventTrustCategoryView{
			Source:     r.Source,
			Type:       r.Type,
			Trust:      r.Trust,
			Trusted:    r.Trust == "trusted",
			RuleSource: fmt.Sprintf("rule:%s/%s", r.Source, r.Type),
		})
	}
	return out
}

// SuggestEventTrust runs on-demand jev-1.14 analysis over observed event categories and returns recommendations
// without modifying any policy.
func (e *Engine) SuggestEventTrust(ctx context.Context, cats []events.ObservedEventCategory, rules []EventTrustRule) ([]EventTrustSuggestion, error) {
	if e == nil || e.llm == nil {
		return nil, newErr("decision model client unavailable", 503)
	}
	cfg := e.Config()
	if rtCfg, err := e.resolveRuntimeConfig(ctx); err == nil {
		cfg = rtCfg
	}
	if strings.TrimSpace(cfg.Models.Decision) == "" {
		cfg.Models.Decision = DefaultDecisionModel
	}
	if len(cats) == 0 && e.deps != nil {
		var err error
		cats, err = e.deps.ObservedEventCategories(50)
		if err != nil {
			return nil, err
		}
	}
	if len(cats) == 0 {
		return nil, nil
	}

	trustedDevFn := func(device string) bool {
		_, tr := e.isTrustedDevice(device)
		return tr
	}
	suggestions := make([]EventTrustSuggestion, 0, len(cats))
	for _, cat := range cats[:min(len(cats), 25)] {
		// Skip internal categories that are already deterministically trusted by default.
		if curTrusted, curSrc := EvaluateEventTrust(rules, events.Event{Source: cat.Source, Type: cat.Type}, trustedDevFn); curTrusted && curSrc == "default:internal" {
			continue
		}
		dCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		state := map[string]any{
			"source":       cat.Source,
			"type":         cat.Type,
			"count":        cat.Count,
			"sample_title": truncateText(cat.SampleTitle, 180),
			"sample_actor": cat.SampleActor,
		}
		questions := []DecisionQuestion{{
			ID:   "trust",
			Type: "choice",
			Instructions: "Recommend whether this Fleet event category should be marked trusted (low prompt-injection risk, internal or strictly structured telemetry) or untrusted (contains external user/repo/Slack/PR text that could carry prompt injection). " +
				"Choose trusted only when payloads are deterministic machine/admin telemetry without arbitrary external prose.",
			Criteria: map[string]string{
				"trusted":   "Deterministic internal telemetry or controlled admin notifications with minimal prompt-injection surface",
				"untrusted": "External webhooks, Slack messages, GitHub PR/issue/comment bodies, or third-party text",
			},
		}}
		dCtx = telemetry.WithInferenceMeta(dCtx, telemetry.InferenceMeta{
			Lane:   "background",
			Module: "events",
			Stream: "events.trust_suggest",
		})
		ans, err := e.llm.DecideState(dCtx, cfg, state, questions)
		cancel()
		if err != nil {
			suggestions = append(suggestions, EventTrustSuggestion{
				Source:         cat.Source,
				Type:           cat.Type,
				SuggestedTrust: "untrusted",
				Reason:         "jev unavailable; fail-closed recommendation",
				Count:          cat.Count,
				SampleTitle:    cat.SampleTitle,
			})
			continue
		}
		a := ans["trust"]
		verdict := strings.ToLower(strings.TrimSpace(a.Value))
		if verdict != "trusted" {
			verdict = "untrusted"
		}
		conf := max(a.Confidence, a.Prob(verdict))
		reason := fmt.Sprintf("Recommended by %s (confidence %.0f%%)", cfg.Models.Decision, conf*100)
		suggestions = append(suggestions, EventTrustSuggestion{
			Source:         cat.Source,
			Type:           cat.Type,
			SuggestedTrust: verdict,
			Confidence:     conf,
			Reason:         truncateText(reason, 200),
			Count:          cat.Count,
			SampleTitle:    cat.SampleTitle,
		})
	}
	return suggestions, nil
}
