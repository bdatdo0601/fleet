package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	metaKeyDigestLastSlot = "events_digest_last_slot"
	metaKeyProactiveMutes = "events_proactive_mutes"
)

// EventMuteRule suppresses or snoozes proactive batching for matching event types, subjects, or actors.
type EventMuteRule struct {
	ConfirmedStream string `json:"confirmed_stream,omitempty"`
	MutePattern     string `json:"mute_pattern,omitempty"`
	MuteSenderKey   string `json:"mute_sender_key,omitempty"`
	ID              string `json:"id"`
	Pattern         string `json:"pattern,omitempty"` // event type prefix, e.g. "bigboi.github.push"
	Subject         string `json:"subject,omitempty"` // exact subject or prefix*, e.g. "slack:work:C123*"
	Actor           string `json:"actor,omitempty"`   // exact actor match (case-insensitive)
	Until           string `json:"until,omitempty"`   // RFC3339 expiry; empty means permanent mute
	Reason          string `json:"reason,omitempty"`
	CreatedAt       string `json:"created_at"`
}

func normalizeGitHubEventType(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(clean, "bigboi.github.") {
		return strings.TrimPrefix(clean, "bigboi.")
	}
	return clean
}

func isNoisyGitHubEvent(ev events.Event) bool {
	evType := normalizeGitHubEventType(ev.Type)
	switch {
	case evType == "github.ping",
		evType == "github.workflow_job",
		strings.HasPrefix(evType, "github.workflow_job."),
		strings.HasPrefix(evType, "github.workflow_run."),
		strings.HasPrefix(evType, "github.check_run."),
		strings.HasPrefix(evType, "github.check_suite."):
		return true
	case evType == "github.security_advisory":
		return strings.TrimSpace(strVal(ev.Payload["repo"])) == ""
	case evType == "github.release" || strings.HasPrefix(evType, "github.release."):
		action := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["action"])))
		return action != "published" && evType != "github.release.published"
	default:
		return false
	}
}

func isIngressRuleExpired(r EventIngressRule, now time.Time) bool {
	if strings.TrimSpace(r.ExpiresAt) == "" {
		return false
	}
	exp, err := time.Parse(time.RFC3339, strings.TrimSpace(r.ExpiresAt))
	return err == nil && !exp.After(now)
}

func buildMuteMatchQuery(pattern, subject, actor string) string {
	var parts []string
	if p := strings.ToLower(strings.TrimSpace(pattern)); p != "" {
		if !strings.HasSuffix(p, "*") {
			p += "*"
		}
		parts = append(parts, "type:"+p)
	}
	if s := strings.TrimSpace(subject); s != "" {
		parts = append(parts, "subject:"+strconv.Quote(s))
	}
	if a := strings.TrimSpace(actor); a != "" {
		parts = append(parts, "actor:"+strconv.Quote(a))
	}
	return strings.Join(parts, " ")
}

func muteIngressRuleFromMute(r EventMuteRule) EventIngressRule {
	on := true
	name := truncateText(cmp.Or(strings.TrimSpace(r.Reason), strings.TrimSpace(r.Pattern), strings.TrimSpace(r.Subject), "Mute rule"), 60)
	return EventIngressRule{
		ID:            r.ID,
		Name:          name,
		Enabled:       &on,
		MatchQuery:    buildMuteMatchQuery(r.Pattern, r.Subject, r.Actor),
		MuteSenderKey: r.MuteSenderKey,
		MutePattern:   r.MutePattern,
		Sink:          IngressSinkNoise,
		ExpiresAt:     strings.TrimSpace(r.Until),
		Reason:        strings.TrimSpace(r.Reason),
	}
}

func muteFromNoiseIngressRule(r EventIngressRule) EventMuteRule {
	out := EventMuteRule{
		MuteSenderKey: r.MuteSenderKey,
		MutePattern:   r.MutePattern,
		ID:            r.ID,
		Until:         r.ExpiresAt,
		Reason:        cmp.Or(r.Reason, r.Name),
	}
	if confirmedStream(r) {
		out.ConfirmedStream = r.ConfirmedStream
	}
	tokens, err := tokenizeStreamQuery(r.MatchQuery)
	if err == nil && len(tokens) > 0 {
		for _, tok := range tokens {
			k, v, ok := strings.Cut(tok, ":")
			if !ok {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "type":
				out.Pattern = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(v)), "*")
			case "subject":
				out.Subject = strings.TrimSpace(v)
			case "actor":
				out.Actor = strings.TrimSpace(v)
			}
		}
	}
	if out.Pattern == "" && out.Subject == "" && out.Actor == "" {
		out.Pattern = r.MatchQuery
	}
	return out
}

func (e *Engine) persistIngressRules(nextRules []EventIngressRule) error {
	if e == nil {
		return nil
	}
	e.cfgMu.Lock()
	err := e.saveIngressRulesLocked(nextRules)
	e.cfgMu.Unlock()
	if err == nil {
		e.notifyInboxReload()
		e.notify()
	}
	return err
}

func (e *Engine) saveIngressRulesLocked(nextRules []EventIngressRule) error {
	nextCfg := e.cfg
	nextCfg.Events.IngressRules = normalizeIngressRules(nextRules)
	if err := ValidateEventsConfig(nextCfg.Events); err != nil {
		return err
	}
	if e.configPath != "" {
		if err := SaveConfig(e.configPath, nextCfg); err != nil {
			return err
		}
	}
	e.cfg = nextCfg
	return nil
}

func (e *Engine) migrateLegacyEventMutesOnce(now time.Time) {
	if e == nil || e.store == nil {
		return
	}
	e.routerMu.Lock()
	if e.mutesMigrated {
		e.routerMu.Unlock()
		return
	}
	e.mutesMigrated = true
	e.routerMu.Unlock()

	raw, ok, err := e.store.GetMeta(metaKeyProactiveMutes)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return
	}
	var legacy []EventMuteRule
	if json.Unmarshal([]byte(raw), &legacy) != nil {
		return
	}
	curRules := cloneIngressRules(e.Config().Events.IngressRules)
	existingIDs := make(map[string]bool, len(curRules))
	for _, r := range curRules {
		existingIDs[r.ID] = true
	}
	added := false
	for _, m := range legacy {
		if m.Until != "" {
			if exp, pErr := time.Parse(time.RFC3339, m.Until); pErr == nil && !exp.After(now) {
				continue
			}
		}
		if m.Pattern == "" && m.Subject == "" && m.Actor == "" {
			continue
		}
		ir := muteIngressRuleFromMute(m)
		if ir.ID == "" {
			ir.ID = fmt.Sprintf("mute-%d", now.UnixNano())
		}
		if existingIDs[ir.ID] {
			continue
		}
		existingIDs[ir.ID] = true
		curRules = append(curRules, ir)
		added = true
	}
	if added {
		_ = e.persistIngressRules(curRules)
	}
	_ = e.store.SetMeta(metaKeyProactiveMutes, "")
}

func (e *Engine) loadEventMutes(now time.Time) []EventMuteRule {
	if e == nil {
		return nil
	}
	e.migrateLegacyEventMutesOnce(now)
	rules := e.Config().Events.IngressRules
	out := make([]EventMuteRule, 0)
	expired := false
	kept := make([]EventIngressRule, 0, len(rules))
	for _, r := range rules {
		if isIngressRuleExpired(r, now) {
			expired = true
			continue
		}
		kept = append(kept, r)
		if r.Enabled != nil && !*r.Enabled {
			continue
		}
		if normalizeIngressSink(r.Sink) != IngressSinkNoise {
			continue
		}
		m := muteFromNoiseIngressRule(r)
		if m.MutePattern != "" {
			m.Reason += " · Similar routine updates: " + m.MutePattern
		}
		out = append(out, m)
	}
	if expired {
		_ = e.persistIngressRules(kept)
	}
	return out
}

func muteSubjectMatches(subj, ruleSubj string) bool {
	if prefix, hasWildcard := strings.CutSuffix(ruleSubj, "*"); hasWildcard {
		return strings.HasPrefix(subj, prefix)
	}
	return subj == ruleSubj
}

func eventMatchesMutes(ev events.Event, rules []EventMuteRule) bool {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	subj := strings.ToLower(strings.TrimSpace(ev.Subject))
	actor := strings.ToLower(strings.TrimSpace(ev.Actor))
	for _, r := range rules {
		if r.ConfirmedStream != "" {
			if strings.EqualFold(r.ConfirmedStream, evType) {
				return true
			}
			continue
		}
		p := strings.ToLower(strings.TrimSpace(r.Pattern))
		s := strings.ToLower(strings.TrimSpace(r.Subject))
		a := strings.ToLower(strings.TrimSpace(r.Actor))
		if p == "" && s == "" && a == "" {
			continue
		}
		if p != "" && !strings.HasPrefix(evType, p) {
			continue
		}
		if !allowMute(ev, []streamQueryTerm{{Field: "subject", Op: ":", Values: []string{s}}}) {
			continue
		}
		if s != "" && !muteSubjectMatches(subj, s) && !matchesScopedTrace(ev, s) {
			continue
		}
		if a != "" && actor != a {
			continue
		}
		return true
	}
	return false
}

func (e *Engine) buildCandidateTopicViews(topics []Topic) (map[string]Topic, []map[string]any, []string) {
	if len(topics) == 0 {
		return nil, nil, nil
	}
	candMap := make(map[string]Topic, len(topics))
	topicList := make([]map[string]any, 0, len(topics))
	var groupKeys []string
	seenKeys := make(map[string]bool)
	for _, t := range topics {
		candMap[t.ID] = t
		msgs, _ := e.store.ListMessagesByTopic(t.ChannelID, t.ID, 4)
		var recent []map[string]string
		for _, m := range msgs {
			if m.Role != "user" && m.Role != "assistant" {
				continue
			}
			txt := truncateText(strings.Join(strings.Fields(formatMessageContentForLLM(m)), " "), 160)
			if txt == "" {
				continue
			}
			recent = append(recent, map[string]string{"role": m.Role, "text": txt})
		}
		if len(recent) > 3 {
			recent = recent[len(recent)-3:]
		}
		cleanSummary := stripUntrustedEventFence(t.Summary)
		entry := map[string]any{
			"id":         t.ID,
			"channel_id": t.ChannelID,
			"slug":       t.Slug,
			"status":     t.Status,
			"title":      t.Title,
			"summary":    truncateText(cmp.Or(cleanSummary, t.Title), 180),
			"needs_user": t.NeedsUser,
			"updated_at": t.UpdatedAt,
		}
		if gk := strings.TrimSpace(t.GroupKey); gk != "" {
			entry["group_key"] = gk
			lowGK := strings.ToLower(gk)
			if !seenKeys[lowGK] {
				seenKeys[lowGK] = true
				groupKeys = append(groupKeys, gk)
			}
		}
		if len(t.ActiveSessions) > 0 {
			entry["active_sessions"] = t.ActiveSessions
		}
		if len(recent) > 0 {
			entry["recent_turns"] = recent
		}
		topicList = append(topicList, entry)
	}
	return candMap, topicList, groupKeys
}

func (e *Engine) loadCandidateTriageTopics(limit int, sinceISO string) (map[string]Topic, []map[string]any, []string) {
	if e == nil || e.store == nil {
		return nil, nil, nil
	}
	topics, err := e.store.ListRecentTriageCandidateTopics(sinceISO, limit)
	if err != nil || len(topics) == 0 {
		return nil, nil, nil
	}
	return e.buildCandidateTopicViews(topics)
}

func batchEventIDs(batch []events.Event) []int64 {
	ids := make([]int64, 0, len(batch))
	for _, ev := range batch {
		if ev.ID > 0 {
			ids = append(ids, ev.ID)
		}
	}
	return ids
}

func buildEventTopicTitle(batch []events.Event) string {
	if len(batch) == 0 {
		return "Event Update"
	}
	ev := batch[len(batch)-1]
	raw := cmp.Or(strings.TrimSpace(ev.Title), strings.TrimSpace(ev.Summary), strings.TrimSpace(ev.Type))
	clean := strings.Join(strings.Fields(stripUntrustedEventFence(raw)), " ")
	if clean == "" {
		return "Event Update"
	}
	if len([]rune(clean)) > 64 {
		clean = strings.TrimRight(trimRunesAtWord(clean, 64, 14), ".,:;!?- ") + "…"
	}
	return clean
}

func buildEventTopicSummary(batch []events.Event) string {
	if len(batch) == 0 {
		return ""
	}
	ev := batch[len(batch)-1]
	raw := cmp.Or(strings.TrimSpace(ev.Title), strings.TrimSpace(ev.Summary), strings.TrimSpace(ev.Type))
	clean := strings.Join(strings.Fields(stripUntrustedEventFence(raw)), " ")
	return truncateText(clean, 160)
}

func resolveEventsTimezone(tz string) *time.Location {
	clean := strings.TrimSpace(tz)
	switch {
	case clean == "" || strings.EqualFold(clean, "Local"):
		return time.Local
	case strings.EqualFold(clean, "UTC"):
		return time.UTC
	default:
		if loc, err := time.LoadLocation(clean); err == nil {
			return loc
		}
		return time.Local
	}
}

func dueDigestSlot(cfg EventsConfig, now time.Time, lastSlot string) (string, bool) {
	pCfg := normalizeEventProactiveConfig(cfg.Proactive)
	if len(pCfg.DigestTimes) == 0 {
		return "", false
	}
	localNow := now.In(resolveEventsTimezone(cfg.Timezone))
	curMin := localNow.Hour()*60 + localNow.Minute()
	dayPrefix := localNow.Format("2006-01-02") + "@"
	bestMin := -1
	bestSlot := ""
	for _, raw := range pCfg.DigestTimes {
		m, ok := parseHHMM(raw)
		if !ok || m > curMin {
			continue
		}
		if m >= bestMin {
			bestMin = m
			bestSlot = dayPrefix + fmt.Sprintf("%02d:%02d", m/60, m%60)
		}
	}
	if bestSlot == "" || bestSlot <= lastSlot {
		return "", false
	}
	return bestSlot, true
}

func containsAffirmativePhrase(low, phrase string) bool {
	offset := 0
	for {
		idx := strings.Index(low[offset:], phrase)
		if idx < 0 {
			return false
		}
		abs := offset + idx
		prefix := low[:abs]
		negated := false
		for _, neg := range []string{"no ", "no user ", "not ", "without "} {
			if strings.HasSuffix(prefix, neg) {
				negated = true
				break
			}
		}
		if !negated {
			return true
		}
		offset = abs + len(phrase)
	}
}

func isBriefingTurnActionable(content string, widgets []WidgetPayload) bool {
	if hasActionableChoiceWidgets(widgets) {
		return true
	}
	low := strings.ToLower(content)
	return containsAffirmativePhrase(low, "needs your attention") ||
		containsAffirmativePhrase(low, "needs your reply") ||
		containsAffirmativePhrase(low, "action needed")
}

// ListEventMutes returns currently active (non-expired) event mute rules.
func (e *Engine) ListEventMutes(now time.Time) []EventMuteRule {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return e.loadEventMutes(now.UTC())
}

// AddIngressRule validates and stores an EventIngressRule (pruning expired rules first).
func (e *Engine) AddIngressRule(rule EventIngressRule) (EventIngressRule, error) {
	if e == nil || e.store == nil {
		return EventIngressRule{}, newErr("assistant store unavailable", 503)
	}
	now := time.Now().UTC()
	if rule.ID == "" {
		rule.ID = fmt.Sprintf("r-%d", now.UnixNano())
	}
	if rule.Enabled == nil {
		on := true
		rule.Enabled = &on
	}
	curRules := e.Config().Events.IngressRules
	kept := make([]EventIngressRule, 0, len(curRules)+1)
	for _, r := range curRules {
		if !isIngressRuleExpired(r, now) {
			kept = append(kept, r)
		}
	}
	kept = append(kept, rule)
	if err := e.persistIngressRules(kept); err != nil {
		return EventIngressRule{}, err
	}
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "ingress_rule", "rule": rule}})
	return rule, nil
}

// AddEventMute validates and stores a mute/snooze as an expiring sink=noise ingress rule.
func (e *Engine) AddEventMute(rule EventMuteRule) (EventMuteRule, error) {
	if e == nil || e.store == nil {
		return EventMuteRule{}, newErr("assistant store unavailable", 503)
	}
	now := time.Now().UTC()
	e.migrateLegacyEventMutesOnce(now)
	rule.Pattern = strings.ToLower(strings.TrimSpace(rule.Pattern))
	rule.Subject = strings.TrimSpace(rule.Subject)
	rule.Actor = strings.TrimSpace(rule.Actor)
	rule.Reason = strings.TrimSpace(rule.Reason)
	if sharedSubject(rule.Subject) {
		return EventMuteRule{}, newErr("Cannot mute a shared subject. Select a specific thread or event.", 400)
	}
	if rule.Pattern == "" && rule.Subject == "" && rule.Actor == "" {
		return EventMuteRule{}, newErr("pattern, subject, or actor is required to mute or snooze", 400)
	}
	if rule.ID == "" {
		rule.ID = fmt.Sprintf("m-%d", now.UnixNano())
	}
	if rule.CreatedAt == "" {
		rule.CreatedAt = now.Format(time.RFC3339)
	}
	curRules := e.Config().Events.IngressRules
	kept := make([]EventIngressRule, 0, len(curRules)+1)
	for _, r := range curRules {
		if !isIngressRuleExpired(r, now) {
			kept = append(kept, r)
		}
	}
	kept = append(kept, muteIngressRuleFromMute(rule))
	if err := e.persistIngressRules(kept); err != nil {
		return EventMuteRule{}, err
	}
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "mute", "rule": rule}})
	return rule, nil
}

// RemoveEventMute removes active sink=noise ingress rules by ID or matching pattern/subject/actor.
func (e *Engine) RemoveEventMute(id, pattern, subject, actor string) (int, int, error) {
	if e == nil || e.store == nil {
		return 0, 0, newErr("assistant store unavailable", 503)
	}
	now := time.Now().UTC()
	e.migrateLegacyEventMutesOnce(now)
	cleanID := strings.TrimSpace(id)
	cleanPattern := strings.ToLower(strings.TrimSpace(pattern))
	cleanSubject := strings.TrimSpace(subject)
	cleanActor := strings.TrimSpace(actor)

	rules := e.Config().Events.IngressRules
	kept := make([]EventIngressRule, 0, len(rules))
	removed := 0
	activeRemaining := 0
	for _, r := range rules {
		if isIngressRuleExpired(r, now) {
			continue
		}
		if normalizeIngressSink(r.Sink) == IngressSinkNoise {
			m := muteFromNoiseIngressRule(r)
			matchID := cleanID != "" && r.ID == cleanID
			matchRule := cleanID == "" && ((cleanPattern != "" && (m.Pattern == cleanPattern || strings.EqualFold(r.MatchQuery, cleanPattern))) ||
				(cleanSubject != "" && strings.EqualFold(m.Subject, cleanSubject)) ||
				(cleanActor != "" && strings.EqualFold(m.Actor, cleanActor)))
			if matchID || matchRule {
				removed++
				continue
			}
			activeRemaining++
		}
		kept = append(kept, r)
	}
	if err := e.persistIngressRules(kept); err != nil {
		return 0, 0, err
	}
	if removed > 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "mute"}})
	}
	return removed, activeRemaining, nil
}

func (e *Engine) execEventsMuteTool(args map[string]any) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "list"))
	now := time.Now().UTC()

	switch action {
	case "list":
		return map[string]any{"mutes": e.ListEventMutes(now)}, nil
	case "mute", "snooze":
		hours := intArg(args, "hours", 0)
		if action == "snooze" && hours <= 0 {
			hours = 4
		}
		var until string
		if hours > 0 {
			until = now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
		}
		rule, err := e.AddEventMute(EventMuteRule{
			Pattern: strArg(args, "pattern"),
			Subject: strArg(args, "subject"),
			Actor:   strArg(args, "actor"),
			Until:   until,
			Reason:  strArg(args, "reason"),
		})
		if err != nil {
			return nil, err
		}
		total := len(e.ListEventMutes(now))
		return map[string]any{"status": action + "d", "rule": rule, "total": total}, nil
	case "unmute":
		removed, total, err := e.RemoveEventMute(strArg(args, "id"), strArg(args, "pattern"), strArg(args, "subject"), strArg(args, "actor"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"removed": removed, "total": total}, nil
	default:
		return nil, newErr(fmt.Sprintf("unsupported fleet_events_mute action %q", action), 400)
	}
}
