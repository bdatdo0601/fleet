package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
)

// TriageRuleEnv exposes normalized event, packet, and live Briefing fields to ordered Triage Rules.
type TriageRuleEnv struct {
	ID                  int64          `expr:"id"`
	Kind                string         `expr:"kind"`
	Type                string         `expr:"type"`
	Source              string         `expr:"source"`
	Severity            string         `expr:"severity"`
	Actor               string         `expr:"actor"`
	Subject             string         `expr:"subject"`
	Channel             string         `expr:"channel"`
	Repo                string         `expr:"repo"`
	RepoShort           string         `expr:"repo_short"`
	RepoPrivate         bool           `expr:"repo_private"`
	Branch              string         `expr:"branch"`
	Session             string         `expr:"session"`
	Device              string         `expr:"device"`
	Harness             string         `expr:"harness"`
	State               string         `expr:"state"`
	OldState            string         `expr:"old_state"`
	CloseReason         string         `expr:"close_reason"`
	Title               string         `expr:"title"`
	TitleLower          string         `expr:"title_lower"`
	Summary             string         `expr:"summary"`
	SummaryLower        string         `expr:"summary_lower"`
	URL                 string         `expr:"url"`
	Text                string         `expr:"text"`
	Visibility          string         `expr:"visibility"`
	Tags                []string       `expr:"tags"`
	Payload             map[string]any `expr:"payload"`
	PRNumber            string         `expr:"pr_number"`
	PRTitle             string         `expr:"pr_title"`
	CreatedAt           string         `expr:"created_at"`
	Category            string         `expr:"category"`
	TraceKey            string         `expr:"trace_key"`
	ConvSignal          string         `expr:"conv_signal"`
	ConvIsSelf          bool           `expr:"conv_is_self"`
	ConvProvider        string         `expr:"conv_provider"`
	EventCount          int            `expr:"event_count"`
	Trusted             bool           `expr:"trusted"`
	SettleTier          string         `expr:"settle_tier"`
	DigestID            string         `expr:"digest_id"`
	HasActiveBriefing   bool           `expr:"has_active_briefing"`
	ActiveBriefingID    string         `expr:"active_briefing_id"`
	ActiveBriefingState string         `expr:"active_briefing_state"`
	ActiveBriefingUrg   string         `expr:"active_briefing_urgency"`
	SessionOwnerKind    string         `expr:"session_owner_kind"`
	SessionOwnerID      string         `expr:"session_owner_id"`
	HasActiveTopic      bool           `expr:"has_active_topic"`
	ActiveTopicID       string         `expr:"active_topic_id"`
	EntityKeys          []string       `expr:"entity_keys"`
	RelatedSessionID    string         `expr:"related_session_id"`
	HasRelatedBriefing  bool           `expr:"has_related_briefing"`
	RelatedBriefingID   string         `expr:"related_briefing_id"`
}

// TriageRuleEvalContext supplies live session ownership, Topic routing, and Briefing correlation context during Stage 0 evaluation.
type TriageRuleEvalContext struct {
	Owner       *SessionOwner
	Route       TopicRouteResult
	Correlation CorrelationResult
}

type compiledTriageMatcher struct {
	prog   *vm.Program
	tokens []streamQueryTerm
}

// CompileTriageRuleExpr compiles an expr-lang boolean expression (or legacy field:value token query).
func CompileTriageRuleExpr(raw string) (compiledTriageMatcher, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return compiledTriageMatcher{}, fmt.Errorf("empty match expression")
	}
	prog, err := expr.Compile(trimmed, expr.Env(TriageRuleEnv{}), expr.AsBool())
	if err == nil {
		return compiledTriageMatcher{prog: prog}, nil
	}
	if tokens, tokErr := parseLegacyStreamTokens(trimmed); tokErr == nil && len(tokens) > 0 {
		return compiledTriageMatcher{tokens: tokens}, nil
	}
	return compiledTriageMatcher{}, err
}

func (m compiledTriageMatcher) Match(env TriageRuleEnv, rawEv *events.Event) bool {
	if m.prog != nil {
		out, err := expr.Run(m.prog, env)
		if err != nil {
			return false
		}
		ok, _ := out.(bool)
		return ok
	}
	if rawEv != nil && len(m.tokens) > 0 {
		return matchStreamQueryTerms(m.tokens, *rawEv)
	}
	return false
}

func buildTriageRuleEnv(ev events.Event, pkt DigestPacket, activeBriefing *BriefingItem) TriageRuleEnv {
	se := events.BuildStreamEventEnv(ev)
	cat := cmp.Or(pkt.Category, inferSingleEventCategory(ev))
	traceKey := cmp.Or(pkt.TraceKey, deriveEventTraceKey(ev))
	convSignal, convProvider, convSelf := "", "", false
	if conv, ok := extractConversationPayload(ev); ok {
		convSignal = conv.Signal
		convProvider = conv.Provider
		convSelf = conv.IsSelf || conv.Signal == "self" || strings.HasSuffix(strings.ToLower(strings.TrimSpace(ev.Type)), ".self")
		if (conv.IsResolution || isResolutionEmojiName(conv.Reaction)) && conv.IsSelf {
			convSignal = "resolved"
		}
	} else if strings.HasSuffix(strings.ToLower(strings.TrimSpace(ev.Type)), ".self") {
		convSelf = true
	}
	out := TriageRuleEnv{
		ID:           se.ID,
		Kind:         cmp.Or(strings.TrimSpace(ev.Kind), events.EventKindCustom),
		Type:         strings.ToLower(se.Type),
		Source:       strings.ToLower(se.Source),
		Severity:     strings.ToLower(cmp.Or(se.Severity, pkt.Severity, "info")),
		Actor:        cmp.Or(se.Actor, pkt.Subject),
		Subject:      cmp.Or(se.Subject, pkt.Subject),
		Channel:      cmp.Or(se.Channel, pkt.SuggestedChannel),
		Repo:         cmp.Or(se.Repo, pkt.Repo),
		RepoShort:    se.RepoShort,
		RepoPrivate:  se.RepoPrivate,
		Branch:       se.Branch,
		Session:      cmp.Or(se.Session, pkt.SessionID),
		Device:       se.Device,
		Harness:      se.Harness,
		State:        strings.ToLower(se.State),
		OldState:     strings.ToLower(se.OldState),
		CloseReason:  strings.ToLower(se.CloseReason),
		Title:        cmp.Or(se.Title, pkt.Title),
		TitleLower:   strings.ToLower(cmp.Or(se.Title, pkt.Title)),
		Summary:      cmp.Or(se.Summary, pkt.Summary),
		SummaryLower: strings.ToLower(cmp.Or(se.Summary, pkt.Summary)),
		URL:          se.URL,
		Text:         se.Text,
		Visibility:   se.Visibility,
		Tags:         se.Tags,
		Payload:      se.Payload,
		PRNumber:     se.PRNumber,
		PRTitle:      se.PRTitle,
		CreatedAt:    cmp.Or(se.CreatedAt, pkt.FirstEventAt),
		Category:     strings.ToLower(cat),
		TraceKey:     traceKey,
		ConvSignal:   strings.ToLower(convSignal),
		ConvIsSelf:   convSelf,
		ConvProvider: strings.ToLower(convProvider),
		EventCount:   max(pkt.EventCount, 1),
		Trusted:      pkt.Trusted,
		SettleTier:   cmp.Or(pkt.SettleTier, "default"),
		DigestID:     pkt.ID,
	}
	if activeBriefing != nil {
		out.HasActiveBriefing = true
		out.ActiveBriefingID = activeBriefing.ID
		out.ActiveBriefingState = activeBriefing.State
		out.ActiveBriefingUrg = activeBriefing.Urgency
	}
	return out
}

func buildTriageRuleEnvWithContext(ev events.Event, pkt DigestPacket, activeBriefing *BriefingItem, evalCtx TriageRuleEvalContext) TriageRuleEnv {
	out := buildTriageRuleEnv(ev, pkt, activeBriefing)
	if evalCtx.Owner != nil {
		out.SessionOwnerKind = evalCtx.Owner.OwnerKind
		out.SessionOwnerID = evalCtx.Owner.OwnerID
	}
	if evalCtx.Route.Topic != nil && evalCtx.Route.Topic.Status == TopicStatusOngoing {
		out.HasActiveTopic = true
		out.ActiveTopicID = evalCtx.Route.Topic.ID
	}
	if len(evalCtx.Correlation.EntityKeys) > 0 {
		out.EntityKeys = keyStringSet(evalCtx.Correlation.EntityKeys)
	}
	out.RelatedSessionID = evalCtx.Correlation.RelatedSessionID
	if evalCtx.Correlation.TargetBriefing != nil {
		out.HasRelatedBriefing = true
		out.RelatedBriefingID = evalCtx.Correlation.TargetBriefing.ID
	}
	return out
}

func (e *Engine) buildTriageEvalContext(pkt DigestPacket) TriageRuleEvalContext {
	if e == nil || e.store == nil {
		return TriageRuleEvalContext{}
	}
	var evalCtx TriageRuleEvalContext
	if pkt.SessionID != "" {
		if owner, oErr := e.store.GetSessionOwner(pkt.SessionID); oErr == nil && owner != nil {
			switch owner.OwnerKind {
			case SessionOwnerKindTopic:
				if top, tErr := e.store.GetTopic(owner.OwnerID); tErr == nil && top != nil && top.Status == TopicStatusOngoing {
					evalCtx.Owner = owner
				}
			case SessionOwnerKindBriefing:
				if brief, bErr := e.store.GetBriefingItem(owner.OwnerID); bErr == nil && brief != nil && isLiveBriefingState(brief.State) {
					evalCtx.Owner = owner
				}
			}
		}
	}
	_, _, explicitTID := extractEscalationRawMeta(pkt)
	evalCtx.Route = e.RouteDigestPacketToOngoingTopic(pkt, explicitTID)
	evalCtx.Correlation = e.resolveEvalCorrelation(pkt)
	return evalCtx
}

func (e *Engine) resolveEvalCorrelation(pkt DigestPacket) CorrelationResult {
	rawEvs := pkt.RawEvents
	if len(rawEvs) == 0 && pkt.ID != "" {
		rawEvs, _ = e.store.ListDigestRawEvents(pkt.ID)
	}
	busMap := e.loadBusEventsForRaw(rawEvs)
	corrRules, _ := e.store.ListCorrelationRules()
	keys, neverKinds, _ := ExtractPacketNarrowKeys(pkt, rawEvs, busMap, corrRules)
	corr := CorrelationResult{
		Verdict:         "none",
		TrackKind:       inferTrackKind(pkt, rawEvs, keys),
		EntityKeys:      keys,
		NeverGroupKinds: neverKinds,
	}
	if pkt.TraceKey != "" {
		if brief, tr, err := e.store.FindLiveBriefingTrackByTraceKey(pkt.TraceKey); err == nil && brief != nil {
			corr.Verdict = "exact_track"
			corr.TargetBriefing = brief
			corr.MatchedTrack = tr
			corr.LinkSource = LinkSourceDeterministic
			corr.Confidence = 1.0
			return corr
		}
	}
	if len(keys) > 0 {
		if brief, tr, matchedKey, err := e.store.FindLiveBriefingByEntityKeys(keys, pkt.TraceKey, nil); err == nil && brief != nil {
			corr.Verdict = "deterministic"
			corr.TargetBriefing = brief
			corr.MatchedTrack = tr
			corr.LinkSource = LinkSourceDeterministic
			corr.Confidence = 1.0
			corr.MatchedKeys = []string{matchedKey}
			return corr
		}
	}
	corr.RelatedSessionID = e.findUniqueLiveSessionForGitHubPacket(keys, pkt.Repo)
	return corr
}

func busEventFromDigestRaw(pkt DigestPacket, raw DigestRawEvent) events.Event {
	var payload map[string]any
	if strings.TrimSpace(raw.PayloadExcerpt) != "" {
		_ = json.Unmarshal([]byte(raw.PayloadExcerpt), &payload)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	var ent *events.EventEntity
	r, br, pr := strVal(payload["repo"]), strVal(payload["branch"]), strVal(payload["pr_number"])
	sid, dev, har := strVal(payload["session_id"]), strVal(payload["device"]), strVal(payload["harness"])
	if r != "" || br != "" || pr != "" || sid != "" || dev != "" || har != "" {
		ent = &events.EventEntity{
			Repo:      r,
			Branch:    br,
			PRNumber:  pr,
			SessionID: sid,
			Device:    dev,
			Harness:   har,
		}
	}
	return events.Event{
		ID:          raw.RawEventID,
		Kind:        events.EventKindCustom,
		Type:        raw.EventType,
		Source:      raw.Source,
		Actor:       raw.Actor,
		Subject:     pkt.Subject,
		Severity:    cmp.Or(raw.Severity, pkt.Severity, "info"),
		ChannelHint: pkt.SuggestedChannel,
		Title:       cmp.Or(raw.Title, pkt.Title),
		Summary:     cmp.Or(raw.Summary, pkt.Summary),
		URL:         raw.URL,
		Entity:      ent,
		Payload:     payload,
		CreatedAt:   raw.CreatedAt,
	}
}

func inferSingleEventCategory(ev events.Event) string {
	cat, _, _, _ := inferDigestCategoryAndMeta([]events.Event{ev})
	return cat
}

func isTriageRuleActive(r TriageRule, now time.Time) bool {
	if !r.Enabled {
		return false
	}
	exp := strings.TrimSpace(r.ExpiresAt)
	if exp == "" {
		return true
	}
	if ts, err := time.Parse(time.RFC3339Nano, exp); err == nil {
		return now.UTC().Before(ts.UTC())
	}
	if ts, err := time.Parse(time.RFC3339, exp); err == nil {
		return now.UTC().Before(ts.UTC())
	}
	return true
}

func mergeTriageConstraint(c *TriageRuleConstraints, r TriageRule) {
	c.MatchedRuleIDs = appendUniqueString(c.MatchedRuleIDs, r.ID)
	if r.ActionParams.CannotMarkNoise {
		c.CannotMarkNoise = true
	}
	if strings.EqualFold(r.ActionParams.MinUrgency, "action") {
		c.MinUrgency = "action"
	} else if c.MinUrgency == "" && r.ActionParams.MinUrgency != "" {
		c.MinUrgency = strings.ToLower(strings.TrimSpace(r.ActionParams.MinUrgency))
	}
	if ch := strings.TrimSpace(r.ActionParams.Channel); ch != "" && c.ForceChannel == "" {
		c.ForceChannel = ch
	}
	if note := strings.TrimSpace(r.ActionParams.Note); note != "" {
		c.Notes = append(c.Notes, fmt.Sprintf("[%s] %s", r.Name, note))
	} else if r.Reason != "" {
		c.Notes = append(c.Notes, fmt.Sprintf("[%s] %s", r.Name, r.Reason))
	}
}

// EvaluateTriageRulesForPacketWithContext evaluates ordered enabled rules with live session owner and Topic routing context.
func EvaluateTriageRulesForPacketWithContext(
	rules []TriageRule,
	pkt DigestPacket,
	rawEvents []DigestRawEvent,
	busEvents map[int64]events.Event,
	activeBriefing *BriefingItem,
	evalCtx TriageRuleEvalContext,
	now time.Time,
) (terminalRule *TriageRule, constraints TriageRuleConstraints) {
	envs := make([]TriageRuleEnv, 0, max(len(rawEvents), 1))
	evs := make([]events.Event, 0, max(len(rawEvents), 1))
	if len(rawEvents) == 0 {
		fallbackEv := events.Event{
			ID:          pkt.LatestEventID,
			Kind:        events.EventKindCustom,
			Type:        pkt.Subject,
			Source:      pkt.Category,
			Subject:     pkt.Subject,
			ChannelHint: pkt.SuggestedChannel,
			Title:       pkt.Title,
			Summary:     pkt.Summary,
			Severity:    pkt.Severity,
			CreatedAt:   pkt.FirstEventAt,
		}
		evs = append(evs, fallbackEv)
		envs = append(envs, buildTriageRuleEnvWithContext(fallbackEv, pkt, activeBriefing, evalCtx))
	} else {
		for _, re := range rawEvents {
			ev, ok := busEvents[re.RawEventID]
			if !ok {
				ev = busEventFromDigestRaw(pkt, re)
			}
			evs = append(evs, ev)
			envs = append(envs, buildTriageRuleEnvWithContext(ev, pkt, activeBriefing, evalCtx))
		}
	}

	for i := range rules {
		r := rules[i]
		if !isTriageRuleActive(r, now) {
			continue
		}
		matcher, err := CompileTriageRuleExpr(r.MatchExpr)
		if err != nil {
			continue
		}
		matched := false
		if r.Action == TriageRuleActionNoise {
			allMatch := len(envs) > 0
			for j := range envs {
				if !matcher.Match(envs[j], &evs[j]) {
					allMatch = false
					break
				}
			}
			matched = allMatch
		} else {
			for j := range envs {
				if matcher.Match(envs[j], &evs[j]) {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		if r.Action == TriageRuleActionPassToLLM {
			mergeTriageConstraint(&constraints, r)
			continue
		}
		ruleCopy := r
		constraints.MatchedRuleIDs = appendUniqueString(constraints.MatchedRuleIDs, r.ID)
		return &ruleCopy, constraints
	}
	return nil, constraints
}

// SimulateTriageRule evaluates a candidate match_expr against recent Digest packets and bus events.
func (e *Engine) SimulateTriageRule(matchExpr string, limit int) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	matcher, err := CompileTriageRuleExpr(matchExpr)
	if err != nil {
		return nil, newErr(fmt.Sprintf("invalid match_expr: %v", err), http.StatusBadRequest)
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	page, err := e.store.ListDigestPacketsPage(DigestListOptions{Limit: limit})
	if err != nil {
		return nil, err
	}
	matchedDigests := 0
	samples := make([]map[string]any, 0, 12)
	for _, pkt := range page.Items {
		raws, _ := e.store.ListDigestRawEvents(pkt.ID)
		busMap := e.loadBusEventsForRaw(raws)
		var active *BriefingItem
		if pkt.TraceKey != "" {
			active, _ = e.store.FindMatchingActiveBriefing(pkt.TraceKey, "", "")
		}
		evalCtx := e.buildTriageEvalContext(pkt)
		matched := false
		if len(raws) == 0 {
			ev := busEventFromDigestRaw(pkt, DigestRawEvent{Title: pkt.Title, Summary: pkt.Summary, Severity: pkt.Severity})
			matched = matcher.Match(buildTriageRuleEnvWithContext(ev, pkt, active, evalCtx), &ev)
		} else {
			for _, re := range raws {
				ev, ok := busMap[re.RawEventID]
				if !ok {
					ev = busEventFromDigestRaw(pkt, re)
				}
				if matcher.Match(buildTriageRuleEnvWithContext(ev, pkt, active, evalCtx), &ev) {
					matched = true
					break
				}
			}
		}
		if matched {
			matchedDigests++
			if len(samples) < 10 {
				samples = append(samples, map[string]any{
					"kind":           "digest",
					"digest_id":      pkt.ID,
					"category":       pkt.Category,
					"subject":        pkt.Subject,
					"title":          pkt.Title,
					"severity":       pkt.Severity,
					"packet_state":   pkt.PacketState,
					"triage_outcome": pkt.TriageOutcome,
				})
			}
		}
	}

	matchedEvents := 0
	totalEvents := 0
	if e.deps != nil {
		evs, evErr := e.deps.ListEvents(events.Filter{Limit: limit})
		if evErr == nil {
			totalEvents = len(evs)
			for _, ev := range evs {
				traceKey := deriveEventTraceKey(ev)
				var active *BriefingItem
				if traceKey != "" {
					active, _ = e.store.FindMatchingActiveBriefing(traceKey, "", "")
				}
				pkt := DigestPacket{
					TraceKey:         traceKey,
					Category:         inferSingleEventCategory(ev),
					Subject:          ev.Subject,
					SuggestedChannel: ev.ChannelHint,
					Title:            ev.Title,
					Summary:          ev.Summary,
					Severity:         cmp.Or(ev.Severity, "info"),
					EventCount:       1,
					Trusted:          true,
				}
				if matcher.Match(buildTriageRuleEnv(ev, pkt, active), &ev) {
					matchedEvents++
					if len(samples) < 15 {
						samples = append(samples, map[string]any{
							"kind":     "event",
							"event_id": ev.ID,
							"type":     ev.Type,
							"source":   ev.Source,
							"subject":  ev.Subject,
							"title":    ev.Title,
							"severity": ev.Severity,
						})
					}
				}
			}
		}
	}

	return map[string]any{
		"match_expr":      strings.TrimSpace(matchExpr),
		"total_digests":   len(page.Items),
		"matched_digests": matchedDigests,
		"total_events":    totalEvents,
		"matched_events":  matchedEvents,
		"match_count":     matchedDigests + matchedEvents,
		"matched_count":   matchedDigests + matchedEvents,
		"total_checked":   len(page.Items) + totalEvents,
		"samples":         samples,
	}, nil
}

func (e *Engine) loadBusEventsForRaw(raws []DigestRawEvent) map[int64]events.Event {
	out := make(map[int64]events.Event, len(raws))
	if e == nil || e.deps == nil {
		return out
	}
	for _, re := range raws {
		if re.RawEventID <= 0 {
			continue
		}
		if _, exists := out[re.RawEventID]; exists {
			continue
		}
		if list, err := e.deps.ListEvents(events.Filter{ID: re.RawEventID, Limit: 1}); err == nil && len(list) > 0 {
			out[re.RawEventID] = list[0]
		}
	}
	return out
}
