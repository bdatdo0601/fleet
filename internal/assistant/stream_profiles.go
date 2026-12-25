package assistant

import (
	"cmp"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

// BuiltinStreamProfiles returns the built-in canonical stream profiles across Fleet sources.
func BuiltinStreamProfiles() []events.StreamProfile {
	return []events.StreamProfile{
		{
			ID: "github", Category: "github", Label: "GitHub",
			Archetype: events.ArchetypeWorkItem, GroupKey: "github", GroupLabel: "GitHub",
			TrackKind: "pr", TrackBadge: "PR", FYITTLHours: 24,
			MatchTypePrefixes: []string{"github.", "gh."}, MatchSubjPrefixes: []string{"github:", "gh:"},
			Source: "builtin",
		},
		{
			ID: "slack", Category: "slack", Label: "Slack",
			Archetype: events.ArchetypeWorkItem, GroupKey: "slack", GroupLabel: "Slack",
			TrackKind: "slack", TrackBadge: "Slack", FYITTLHours: 12,
			MatchTypePrefixes: []string{"slack.", "slacker.", "conversation."}, MatchSubjPrefixes: []string{"slack:", "conv:slack:"},
			Source: "builtin",
		},
		{
			ID: "agent", Category: "agent", Label: "Agent Sessions",
			Archetype: events.ArchetypeWorkItem, GroupKey: "agent", GroupLabel: "Agent Sessions",
			TrackKind: "agent", TrackBadge: "Session", FYITTLHours: 24,
			MatchTypePrefixes: []string{"agent."}, MatchSubjPrefixes: []string{"agent:"},
			Source: "builtin",
		},
		{
			ID: "mail", Category: "mail", Label: "Mail",
			Archetype: events.ArchetypeWorkItem, GroupKey: "mail", GroupLabel: "Mail",
			TrackKind: "mail", TrackBadge: "Mail", FYITTLHours: 48,
			MatchTypePrefixes: []string{"gmail.", "email.", "gsuite.email."}, MatchSubjPrefixes: []string{"email:", "gmail:"},
			Source: "builtin",
		},
		{
			ID: "calendar", Category: "calendar", Label: "Calendar",
			Archetype: events.ArchetypeEphemeralAlert, GroupKey: "calendar", GroupLabel: "Calendar",
			TrackKind: "calendar", TrackBadge: "Cal", FYITTLHours: 24,
			MatchTypePrefixes: []string{"calendar.", "gcal."}, MatchSubjPrefixes: []string{"calendar:"},
			Source: "builtin",
		},
		{
			ID: "rss", Category: "rss", Label: "Reading & RSS",
			Archetype: events.ArchetypeRollingDigest, GroupKey: "rss", GroupLabel: "Reading & RSS",
			TrackKind: "rss", TrackBadge: "RSS", RollingKeyTemplate: "rss:{date}", FYITTLHours: 24,
			MatchTypePrefixes: []string{"rss.", "interest."}, MatchSubjPrefixes: []string{"interest:", "rss:"},
			SkipJevCorrelation: true, Source: "builtin",
		},
		{
			ID: "vault", Category: "vault", Label: "Vault",
			Archetype: events.ArchetypeRollingDigest, GroupKey: "vault", GroupLabel: "Vault",
			TrackKind: "vault", TrackBadge: "Vault", RollingKeyTemplate: "vault:{date}", FYITTLHours: 24,
			MatchTypePrefixes: []string{"vault."}, MatchSubjPrefixes: []string{"vault:"},
			SkipJevCorrelation: true, Source: "builtin",
		},
		{
			ID: "infra", Category: "infra", Label: "Infra",
			Archetype: events.ArchetypeWorkItem, GroupKey: "infra", GroupLabel: "Infra",
			TrackKind: "incident", TrackBadge: "Incident", FYITTLHours: 24,
			MatchTypePrefixes: []string{"infra."}, MatchSubjPrefixes: []string{"infra:"},
			Source: "builtin",
		},
		{
			ID: "other", Category: "other", Label: "Updates",
			Archetype: events.ArchetypeEphemeralAlert, GroupKey: "other", GroupLabel: "Updates",
			TrackKind: "other", TrackBadge: "Track", FYITTLHours: 24,
			Source: "builtin",
		},
	}
}

func mergeStreamProfileLayers(builtin, pluginProfiles, userProfiles []events.StreamProfile) []events.StreamProfile {
	byCat := make(map[string]events.StreamProfile, len(builtin)+len(pluginProfiles)+len(userProfiles))
	order := make([]string, 0, len(builtin)+len(pluginProfiles)+len(userProfiles))
	addLayer := func(list []events.StreamProfile, defaultSource string) {
		for _, p := range list {
			if strings.TrimSpace(p.Source) == "" {
				p.Source = defaultSource
			}
			norm := events.NormalizeStreamProfile(p)
			if _, exists := byCat[norm.Category]; !exists {
				order = append(order, norm.Category)
			}
			byCat[norm.Category] = norm
		}
	}
	addLayer(builtin, "builtin")
	addLayer(pluginProfiles, "plugin")
	addLayer(userProfiles, "user")

	out := make([]events.StreamProfile, 0, len(order))
	for _, cat := range order {
		out = append(out, byCat[cat])
	}
	return out
}

// ResolveStreamProfiles returns the effective StreamProfile catalog ordered by built-in -> plugin manifests -> user overrides.
func (e *Engine) ResolveStreamProfiles() []events.StreamProfile {
	builtin := BuiltinStreamProfiles()
	if e == nil {
		return builtin
	}
	var pluginProfiles []events.StreamProfile
	e.pluginMu.Lock()
	plugins := e.pluginSnap.Plugins
	e.pluginMu.Unlock()
	for _, mf := range plugins {
		if mf.Events == nil || len(mf.Events.StreamProfiles) == 0 {
			continue
		}
		for _, p := range mf.Events.StreamProfiles {
			if strings.TrimSpace(p.Source) == "" {
				p.Source = "plugin:" + cmp.Or(strings.TrimSpace(mf.Name), "plugin")
			}
			pluginProfiles = append(pluginProfiles, p)
		}
	}
	tCfg := normalizeEventTriageConfig(e.Config().Events.Triage)
	userProfiles := make([]events.StreamProfile, 0, len(tCfg.StreamProfiles))
	for _, p := range tCfg.StreamProfiles {
		p.Source = cmp.Or(strings.TrimSpace(p.Source), "user")
		userProfiles = append(userProfiles, p)
	}
	return mergeStreamProfileLayers(builtin, pluginProfiles, userProfiles)
}

// MatchStreamProfileByCategory finds the StreamProfile matching category or returns a normalized default.
func MatchStreamProfileByCategory(cat string, profiles []events.StreamProfile) events.StreamProfile {
	clean := strings.ToLower(strings.TrimSpace(cat))
	for _, p := range profiles {
		if p.Category == clean || p.ID == clean {
			return p
		}
	}
	for _, p := range BuiltinStreamProfiles() {
		if p.Category == clean || p.ID == clean {
			return p
		}
	}
	if clean == "" {
		clean = "other"
	}
	return events.NormalizeStreamProfile(events.StreamProfile{ID: clean, Category: clean, Label: cmp.Or(strings.TrimSpace(cat), "Updates"), Source: "builtin"})
}

// MatchStreamProfileForEvent selects the best matching StreamProfile for an incoming event.
func MatchStreamProfileForEvent(ev events.Event, profiles []events.StreamProfile) events.StreamProfile {
	if ev.TriageHints != nil && strings.TrimSpace(ev.TriageHints.Category) != "" {
		return MatchStreamProfileByCategory(ev.TriageHints.Category, profiles)
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	canonType := events.CanonicalEventType(evType)
	subj := strings.ToLower(strings.TrimSpace(ev.Subject))
	for _, p := range profiles {
		for _, pref := range p.MatchTypePrefixes {
			if strings.HasPrefix(evType, pref) || strings.HasPrefix(canonType, pref) {
				return p
			}
		}
		for _, spref := range p.MatchSubjPrefixes {
			if strings.HasPrefix(subj, spref) {
				return p
			}
		}
	}
	inferred := inferDigestCategoryFromEvent(ev.Type, "", ev)
	return MatchStreamProfileByCategory(inferred, profiles)
}

// TrackKindBadgeLabel returns the backend-canonical badge label for a BriefingTrack kind.
func TrackKindBadgeLabel(kind string, profiles []events.StreamProfile) string {
	clean := strings.ToLower(strings.TrimSpace(kind))
	switch clean {
	case "agent":
		return "Session"
	case "pr":
		return "PR"
	case "ci":
		return "CI"
	case "release":
		return "Release"
	case "incident":
		return "Incident"
	}
	for _, p := range profiles {
		if (p.TrackKind == clean || p.Category == clean) && strings.TrimSpace(p.TrackBadge) != "" {
			return p.TrackBadge
		}
	}
	for _, p := range BuiltinStreamProfiles() {
		if (p.TrackKind == clean || p.Category == clean) && strings.TrimSpace(p.TrackBadge) != "" {
			return p.TrackBadge
		}
	}
	if clean == "" {
		return "Track"
	}
	return strings.ToUpper(clean)
}

// ResolveRollingKey computes a deterministic rolling-window key for rolling_digest packets.
func ResolveRollingKey(profile events.StreamProfile, hints *events.EventTriageHints, pkt DigestPacket, now time.Time) string {
	if hints != nil && strings.TrimSpace(hints.RollingKey) != "" {
		return strings.ToLower(strings.TrimSpace(hints.RollingKey))
	}
	arch := profile.Archetype
	if hints != nil && hints.Archetype != "" {
		arch = hints.Archetype
	}
	if arch != events.ArchetypeRollingDigest {
		return ""
	}
	dateStr := now.UTC().Format("2006-01-02")
	src := strings.ToLower(strings.TrimSpace(pkt.Category))
	if src == "" {
		src = profile.Category
	}
	tmpl := strings.TrimSpace(profile.RollingKeyTemplate)
	if tmpl == "" {
		return src + ":" + dateStr
	}
	rep := strings.NewReplacer("{category}", profile.Category, "{date}", dateStr, "{source}", src)
	return strings.ToLower(strings.TrimSpace(rep.Replace(tmpl)))
}

// FindRollingDigestBriefing finds an active Briefing matching rollingKey or same-category rolling digest.
func FindRollingDigestBriefing(board []BriefingItem, rollingKey, category string) *BriefingItem {
	cleanRK := strings.ToLower(strings.TrimSpace(rollingKey))
	cleanCat := strings.ToLower(strings.TrimSpace(category))
	if cleanRK != "" {
		for i := range board {
			b := &board[i]
			if !isLiveBriefingState(b.State) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(b.RollingKey), cleanRK) {
				return b
			}
		}
	}
	if cleanCat == "" {
		return nil
	}
	for i := range board {
		b := &board[i]
		if !isLiveBriefingState(b.State) {
			continue
		}
		if b.Archetype == events.ArchetypeRollingDigest && strings.EqualFold(b.Category, cleanCat) {
			return b
		}
	}
	return nil
}

func hydrateBriefingCanonicalFields(items []BriefingItem, profiles []events.StreamProfile) {
	if len(profiles) == 0 {
		profiles = BuiltinStreamProfiles()
	}
	for i := range items {
		it := &items[i]
		prof := MatchStreamProfileByCategory(it.Category, profiles)
		if it.Archetype == "" {
			it.Archetype = prof.Archetype
		}
		normalizeBriefingGroupKeyAndLabelWithProfiles(it, profiles)
		for j := range it.Tracks {
			if strings.TrimSpace(it.Tracks[j].KindLabel) == "" {
				it.Tracks[j].KindLabel = TrackKindBadgeLabel(it.Tracks[j].Kind, profiles)
			}
		}
	}
}

func tryRollingDigestBriefingMatch(pkt DigestPacket, profiles []events.StreamProfile, liveBoard []BriefingItem, res *CorrelationResult) (matched bool, skipJev bool) {
	prof := MatchStreamProfileByCategory(pkt.Category, profiles)
	isRolling := pkt.Archetype == events.ArchetypeRollingDigest || prof.Archetype == events.ArchetypeRollingDigest
	skipJev = prof.SkipJevCorrelation || isRolling
	if !isRolling || res == nil {
		return false, skipJev
	}
	hit := FindRollingDigestBriefing(liveBoard, pkt.RollingKey, pkt.Category)
	if hit == nil || (!pkt.Trusted && hit.Trusted) {
		return false, skipJev
	}
	res.Verdict = "deterministic"
	res.TargetBriefing = hit
	res.LinkSource = LinkSourceDeterministic
	res.Confidence = 1.0
	if pkt.RollingKey != "" {
		res.MatchedKeys = appendUniqueString(res.MatchedKeys, "rolling:"+pkt.RollingKey)
	}
	return true, true
}
