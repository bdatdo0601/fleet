package events

import (
	"cmp"
	"strings"
)

// Archetype constants define canonical stream behavior classes for event triage and UI grouping.
const (
	ArchetypeWorkItem       = "work_item"
	ArchetypeRollingDigest  = "rolling_digest"
	ArchetypeEphemeralAlert = "ephemeral_alert"
)

// EventItem represents a structured sub-item (article, commit, message, or alert entry) inside a fleet.event.v1 envelope.
type EventItem struct {
	Title   string   `json:"title,omitempty"`
	Summary string   `json:"summary,omitempty"`
	URL     string   `json:"url,omitempty"`
	Source  string   `json:"source,omitempty"`
	Author  string   `json:"author,omitempty"`
	Tags    []string `json:"tags,omitempty"`
}

// EventTriageHints allows event producers to declare canonical triage grouping and rolling behavior on fleet.event.v1.
type EventTriageHints struct {
	Category        string `json:"category,omitempty"`
	Archetype       string `json:"archetype,omitempty"` // work_item | rolling_digest | ephemeral_alert
	CardKind        string `json:"card_kind,omitempty"`
	BucketKey       string `json:"bucket_key,omitempty"`       // canonical section bucket key
	BucketLabel     string `json:"bucket_label,omitempty"`     // readable section bucket label
	WorkstreamKey   string `json:"workstream_key,omitempty"`   // optional durable workstream key hint
	WorkstreamLabel string `json:"workstream_label,omitempty"` // readable workstream label hint
	GoalTitle       string `json:"goal_title,omitempty"`       // immutable goal title hint on first encounter
	DueAt           string `json:"due_at,omitempty"`           // optional ISO-8601 due/start timestamp
	RollingKey      string `json:"rolling_key,omitempty"`      // deterministic window key for rolling_digest
	TrackKind       string `json:"track_kind,omitempty"`       // canonical track kind
	TrackLabel      string `json:"track_label,omitempty"`      // readable track label
	ContentTrust    string `json:"content_trust,omitempty"`    // untrusted | inherit
}

// StreamProfile defines a unified triage, grouping, and UI display policy for one event category.
type StreamProfile struct {
	ID                 string   `json:"id"`
	Category           string   `json:"category"`
	Label              string   `json:"label,omitempty"`
	Archetype          string   `json:"archetype"` // work_item | rolling_digest | ephemeral_alert
	CardKind           string   `json:"card_kind,omitempty"`
	GroupKey           string   `json:"group_key,omitempty"`
	GroupLabel         string   `json:"group_label,omitempty"`
	WorkstreamKey      string   `json:"workstream_key,omitempty"`
	WorkstreamLabel    string   `json:"workstream_label,omitempty"`
	TrackKind          string   `json:"track_kind,omitempty"`
	TrackBadge         string   `json:"track_badge,omitempty"`
	RollingKeyTemplate string   `json:"rolling_key_template,omitempty"`
	FYITTLHours        int      `json:"fyi_ttl_hours,omitempty"`
	MatchTypePrefixes  []string `json:"match_type_prefixes,omitempty"`
	MatchSubjPrefixes  []string `json:"match_subj_prefixes,omitempty"`
	SkipJevCorrelation bool     `json:"skip_jev_correlation,omitempty"`
	Source             string   `json:"source,omitempty"` // builtin | plugin:<name> | user
}

func (h *EventTriageHints) isEmpty() bool {
	if h == nil {
		return true
	}
	return h.Category == "" && h.Archetype == "" && h.CardKind == "" &&
		h.BucketKey == "" && h.BucketLabel == "" &&
		h.WorkstreamKey == "" && h.WorkstreamLabel == "" &&
		h.GoalTitle == "" && h.DueAt == "" &&
		h.RollingKey == "" && h.TrackKind == "" &&
		h.TrackLabel == "" && h.ContentTrust == ""
}

// NormalizeArchetype canonicalizes a stream archetype string to work_item, rolling_digest, ephemeral_alert, or empty.
func NormalizeArchetype(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ArchetypeWorkItem:
		return ArchetypeWorkItem
	case ArchetypeRollingDigest:
		return ArchetypeRollingDigest
	case ArchetypeEphemeralAlert:
		return ArchetypeEphemeralAlert
	default:
		return ""
	}
}

// NormalizeEventTriageHints sanitizes optional producer triage hints on fleet.event.v1.
func NormalizeEventTriageHints(raw *EventTriageHints) *EventTriageHints {
	if raw == nil {
		return nil
	}
	h := EventTriageHints{
		Category:        truncateEventRunes(strings.ToLower(strings.TrimSpace(raw.Category)), 64),
		Archetype:       NormalizeArchetype(raw.Archetype),
		CardKind:        truncateEventRunes(strings.ToLower(strings.TrimSpace(raw.CardKind)), 48),
		BucketKey:       truncateEventRunes(strings.ToLower(strings.TrimSpace(raw.BucketKey)), 120),
		BucketLabel:     truncateEventRunes(raw.BucketLabel, 80),
		WorkstreamKey:   truncateEventRunes(strings.ToLower(strings.TrimSpace(raw.WorkstreamKey)), 80),
		WorkstreamLabel: truncateEventRunes(raw.WorkstreamLabel, 80),
		GoalTitle:       truncateEventRunes(raw.GoalTitle, 120),
		DueAt:           truncateEventRunes(strings.TrimSpace(raw.DueAt), 64),
		RollingKey:      truncateEventRunes(strings.ToLower(strings.TrimSpace(raw.RollingKey)), 160),
		TrackKind:       truncateEventRunes(strings.ToLower(strings.TrimSpace(raw.TrackKind)), 48),
		TrackLabel:      truncateEventRunes(raw.TrackLabel, 80),
	}
	switch strings.ToLower(strings.TrimSpace(raw.ContentTrust)) {
	case "untrusted":
		h.ContentTrust = "untrusted"
	case "inherit":
		h.ContentTrust = "inherit"
	}
	if h.isEmpty() {
		return nil
	}
	return &h
}

func normalizeSingleEventItem(raw EventItem) (EventItem, bool) {
	tags := normalizeEventTags(raw.Tags, nil)
	if len(tags) > 8 {
		tags = tags[:8]
	}
	it := EventItem{
		Title:   truncateEventRunes(raw.Title, 240),
		Summary: truncateEventRunes(raw.Summary, 600),
		URL:     SanitizeExternalWebURL(raw.URL),
		Source:  truncateEventRunes(raw.Source, 120),
		Author:  truncateEventRunes(raw.Author, 120),
		Tags:    tags,
	}
	if it.Title == "" && it.Summary == "" && it.URL == "" {
		return EventItem{}, false
	}
	return it, true
}

func eventItemsFromPayload(payload map[string]any) []EventItem {
	if len(payload) == 0 {
		return nil
	}
	var out []EventItem
	appendMap := func(m map[string]any) {
		if len(m) == 0 {
			return
		}
		out = append(out, EventItem{
			Title:   payloadStr(m, "title"),
			Summary: payloadStr(m, "summary"),
			URL:     payloadStr(m, "url"),
			Source:  cmp.Or(payloadStr(m, "sourceName"), payloadStr(m, "source")),
			Author:  payloadStr(m, "author"),
			Tags:    payloadStringSlice(m, "tags"),
		})
	}
	switch raw := payload["items"].(type) {
	case []EventItem:
		return raw
	case []any:
		for _, el := range raw {
			if m, ok := el.(map[string]any); ok {
				appendMap(m)
			}
		}
	case []map[string]any:
		for _, m := range raw {
			appendMap(m)
		}
	}
	return out
}

// NormalizeEventItems cleans and bounds typed EventItem entries, lifting payload["items"] for legacy producers when items is empty.
func NormalizeEventItems(items []EventItem, payload map[string]any) []EventItem {
	src := items
	if len(src) == 0 {
		src = eventItemsFromPayload(payload)
	}
	if len(src) == 0 {
		return nil
	}
	out := make([]EventItem, 0, min(len(src), 32))
	for _, raw := range src {
		norm, ok := normalizeSingleEventItem(raw)
		if !ok {
			continue
		}
		out = append(out, norm)
		if len(out) >= 32 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizePrefixList(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		clean := strings.ToLower(strings.TrimSpace(v))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizeStreamProfile canonicalizes a StreamProfile definition from built-ins, plugins, or user config.
func NormalizeStreamProfile(p StreamProfile) StreamProfile {
	cat := strings.ToLower(strings.TrimSpace(p.Category))
	id := strings.ToLower(strings.TrimSpace(p.ID))
	cat = cmp.Or(cat, id, "other")
	id = cmp.Or(id, cat)
	arch := cmp.Or(NormalizeArchetype(p.Archetype), ArchetypeEphemeralAlert)
	gKey := cmp.Or(strings.ToLower(strings.TrimSpace(p.GroupKey)), cat)
	gLabel := cmp.Or(strings.TrimSpace(p.GroupLabel), strings.TrimSpace(p.Label), cat)
	trKind := cmp.Or(strings.ToLower(strings.TrimSpace(p.TrackKind)), cat)
	trBadge := cmp.Or(strings.TrimSpace(p.TrackBadge), strings.ToUpper(trKind))
	ttl := p.FYITTLHours
	if ttl <= 0 {
		ttl = 24
	}
	skipJev := p.SkipJevCorrelation || arch == ArchetypeRollingDigest
	return StreamProfile{
		ID:                 truncateEventRunes(id, 64),
		Category:           truncateEventRunes(cat, 64),
		Label:              truncateEventRunes(cmp.Or(strings.TrimSpace(p.Label), gLabel), 80),
		Archetype:          arch,
		CardKind:           truncateEventRunes(strings.ToLower(strings.TrimSpace(p.CardKind)), 48),
		GroupKey:           truncateEventRunes(gKey, 120),
		GroupLabel:         truncateEventRunes(gLabel, 80),
		WorkstreamKey:      truncateEventRunes(strings.ToLower(strings.TrimSpace(p.WorkstreamKey)), 80),
		WorkstreamLabel:    truncateEventRunes(p.WorkstreamLabel, 80),
		TrackKind:          truncateEventRunes(trKind, 48),
		TrackBadge:         truncateEventRunes(trBadge, 24),
		RollingKeyTemplate: truncateEventRunes(strings.ToLower(strings.TrimSpace(p.RollingKeyTemplate)), 160),
		FYITTLHours:        ttl,
		MatchTypePrefixes:  normalizePrefixList(p.MatchTypePrefixes),
		MatchSubjPrefixes:  normalizePrefixList(p.MatchSubjPrefixes),
		SkipJevCorrelation: skipJev,
		Source:             truncateEventRunes(cmp.Or(strings.TrimSpace(p.Source), "user"), 80),
	}
}
