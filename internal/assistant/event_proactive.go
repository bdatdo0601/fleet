package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	metaKeyProactiveCursor = "events_proactive_cursor"
	metaKeyDigestCursor    = "events_digest_cursor"
	metaKeyDigestLastSlot  = "events_digest_last_slot"
	metaKeyProactiveMutes  = "events_proactive_mutes"
	metaKeyHandledEventIDs = "events_handled_ids"
	maxHandledEventIDs     = 500

	eventTopicMatchMinProb = 0.70
	eventTopicNoneMaxProb  = 0.25
)

// EventMuteRule suppresses or snoozes proactive batching for matching event types, subjects, or actors.
type EventMuteRule struct {
	ID        string `json:"id"`
	Pattern   string `json:"pattern,omitempty"` // event type prefix, e.g. "github.push"
	Subject   string `json:"subject,omitempty"` // exact subject or prefix*, e.g. "slack:work:C123*"
	Actor     string `json:"actor,omitempty"`   // exact actor match (case-insensitive)
	Until     string `json:"until,omitempty"`   // RFC3339 expiry; empty means permanent mute
	Reason    string `json:"reason,omitempty"`
	CreatedAt string `json:"created_at"`
}

var defaultSalienceWeights = map[string]float64{
	"github.ci.failed":                5.5,
	"github.pr.review_requested":      5.0,
	"github.pr.changes_requested":     5.0,
	"github.pr.comment":               1.5,
	"github.issue.comment":            1.5,
	"github.pr.review_submitted":      1.5,
	"github.pr.opened":                1.0,
	"external.event":                  1.0,
	"github.push":                     0.0,
	"github.star":                     0.0,
	"github.watch":                    0.0,
	"github.ci.succeeded":             0.0,
	"github.pr.merged":                1.0,
	"github.release":                  0.0,
	"github.release.published":        0.0,
	"github.ping":                     0.0,
	"github.workflow_job":             0.0,
	"github.workflow_run.requested":   0.0,
	"github.workflow_run.in_progress": 0.0,
	"github.workflow_run.queued":      0.0,
	"github.workflow_run.completed":   0.0,
	"github.check_run.created":        0.0,
	"github.check_run.queued":         0.0,
	"github.check_run.in_progress":    0.0,
	"github.check_run.completed":      0.0,
	"github.check_suite.requested":    0.0,
	"github.check_suite.rerequested":  0.0,
	"github.check_suite.completed":    0.0,
	"agent.transition":                0.0,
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

func proactiveEnabled(cfg EventsConfig) bool {
	if cfg.Proactive.Enabled == nil {
		return true
	}
	return *cfg.Proactive.Enabled
}

func isActionableAgentCompletion(cfg EventProactiveConfig, ev events.Event) bool {
	if !strings.EqualFold(strings.TrimSpace(ev.Type), "agent.transition") || ev.Source == "assistant_sweep" {
		return false
	}
	newState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
	oldState := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["old_state"])))
	closeReason := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["close_reason"])))
	if !agentNotifyStateEnabled(cfg, newState) {
		return false
	}
	switch newState {
	case "idle", "working", "waiting_process":
		if oldState == newState {
			return false
		}
	case "closed":
		if closeReason == "stale_timeout" {
			return false
		}
	case "waiting_permission", "waiting_question":
		// Waiting states wake immediately via agent.watch or after dwell via assistant_sweep,
		// rather than entering the Lane-2 completion batch.
		return false
	default:
		return false
	}
	return strings.TrimSpace(strVal(ev.Payload["last_assistant"])) != "" ||
		strings.TrimSpace(strVal(ev.Payload["summary"])) != "" ||
		strings.TrimSpace(strVal(ev.Payload["git_diff_stat"])) != "" ||
		strings.TrimSpace(strVal(ev.Payload["title"])) != ""
}

func eventSalienceWeight(cfg EventProactiveConfig, ev events.Event) float64 {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if w, ok := cfg.SalienceWeights[evType]; ok {
		return w
	}
	for k, w := range cfg.SalienceWeights {
		if strings.HasSuffix(k, "*") && strings.HasPrefix(evType, strings.TrimSuffix(k, "*")) {
			return w
		}
	}
	if isNoisyGitHubEvent(ev) {
		return 0.0
	}
	if evType == "agent.transition" {
		if isActionableAgentCompletion(cfg, ev) {
			return 5.0
		}
		return 0.0
	}
	if conv, ok := extractConversationPayload(ev); ok {
		if conv.IsBroadcast && !conv.IsMention {
			return 1.0
		}
		if conv.IsBot {
			return 1.5
		}
		switch conv.Signal {
		case "mention", "delegation", "dm", "reaction_unmapped":
			return 5.0
		case "self", "reply", "reaction", "message_deleted":
			return 0.0
		case "message", "webhook":
			return 1.0
		}
	}
	if w, ok := defaultSalienceWeights[normalizeGitHubEventType(evType)]; ok {
		return w
	}
	if strings.HasPrefix(evType, "github.notification.") {
		if ev.Severity == "warn" || ev.Severity == "error" {
			return 2.5
		}
		return 1.5
	}
	switch ev.Severity {
	case "error":
		return 3.0
	case "warn":
		return 2.0
	default:
		return 1.0
	}
}

func (e *Engine) loadEventMutes(now time.Time) []EventMuteRule {
	if e == nil || e.store == nil {
		return nil
	}
	raw, ok, err := e.store.GetMeta(metaKeyProactiveMutes)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	var rules []EventMuteRule
	if json.Unmarshal([]byte(raw), &rules) != nil {
		return nil
	}
	active := make([]EventMuteRule, 0, len(rules))
	changed := false
	for _, r := range rules {
		if r.Until != "" {
			if exp, pErr := time.Parse(time.RFC3339, r.Until); pErr == nil && !exp.After(now) {
				changed = true
				continue
			}
		}
		active = append(active, r)
	}
	if changed {
		_ = e.saveEventMutes(active)
	}
	return active
}

func (e *Engine) saveEventMutes(rules []EventMuteRule) error {
	if e == nil || e.store == nil {
		return nil
	}
	b, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	return e.store.SetMeta(metaKeyProactiveMutes, string(b))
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
		p := strings.ToLower(strings.TrimSpace(r.Pattern))
		s := strings.ToLower(strings.TrimSpace(r.Subject))
		a := strings.ToLower(strings.TrimSpace(r.Actor))
		if p == "" && s == "" && a == "" {
			continue
		}
		if p != "" && !strings.HasPrefix(evType, p) {
			continue
		}
		if s != "" && !muteSubjectMatches(subj, s) {
			continue
		}
		if a != "" && actor != a {
			continue
		}
		return true
	}
	return false
}

type idleNotifyRecord struct {
	digestKey  string
	notifiedAt time.Time
	turnActive bool
}

const idleNotifyRetention = 24 * time.Hour

func idleEventDigestKey(ev events.Event) string {
	return strings.Join([]string{
		strings.TrimSpace(strVal(ev.Payload["last_assistant"])),
		strings.TrimSpace(strVal(ev.Payload["summary"])),
		strings.TrimSpace(strVal(ev.Payload["git_diff_stat"])),
		strings.TrimSpace(strVal(ev.Payload["title"])),
	}, "\x00")
}

func idleNotifyKey(evType, sid string) string {
	return strings.ToLower(strings.TrimSpace(evType)) + ":" + strings.ToLower(strings.TrimSpace(sid))
}

func (e *Engine) markSessionTurnActive(sid string) {
	cleanSID := strings.TrimSpace(sid)
	if e == nil || cleanSID == "" {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	for _, evType := range []string{"agent.transition", "agent.watch"} {
		k := idleNotifyKey(evType, cleanSID)
		if st, ok := e.idleNotifyBySession[k]; ok {
			st.turnActive = true
			e.idleNotifyBySession[k] = st
		}
	}
}

func (e *Engine) clearIdleNotifyState(sid string) {
	cleanSID := strings.TrimSpace(sid)
	if e == nil || cleanSID == "" {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	for _, evType := range []string{"agent.transition", "agent.watch"} {
		delete(e.idleNotifyBySession, idleNotifyKey(evType, cleanSID))
	}
}

func agentEventSessionAndStates(ev events.Event) (evType, sid, oldState, newState string) {
	evType = strings.ToLower(strings.TrimSpace(ev.Type))
	sid = strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	oldState = strings.ToLower(strings.TrimSpace(strVal(ev.Payload["old_state"])))
	newState = strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
	return evType, sid, oldState, newState
}

func (e *Engine) recordIdleNotified(ev events.Event, now time.Time) {
	if e == nil {
		return
	}
	evType, sid, _, newState := agentEventSessionAndStates(ev)
	if (evType != "agent.transition" && evType != "agent.watch") || sid == "" || newState != "idle" {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	if e.idleNotifyBySession == nil {
		e.idleNotifyBySession = make(map[string]idleNotifyRecord)
	}
	if len(e.idleNotifyBySession) > 500 {
		cutoff := now.Add(-idleNotifyRetention)
		for k, st := range e.idleNotifyBySession {
			if st.notifiedAt.Before(cutoff) {
				delete(e.idleNotifyBySession, k)
			}
		}
	}
	e.idleNotifyBySession[idleNotifyKey(evType, sid)] = idleNotifyRecord{
		digestKey:  idleEventDigestKey(ev),
		notifiedAt: now,
		turnActive: false,
	}
}

func (e *Engine) shouldSuppressIdleFlap(ev events.Event) bool {
	if e == nil {
		return false
	}
	evType, sid, oldState, newState := agentEventSessionAndStates(ev)
	if (evType != "agent.transition" && evType != "agent.watch") || sid == "" || newState != "idle" || oldState != "waiting_process" {
		return false
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	st, ok := e.idleNotifyBySession[idleNotifyKey(evType, sid)]
	if !ok || st.turnActive {
		return false
	}
	return idleEventDigestKey(ev) == st.digestKey
}

func (e *Engine) shouldDebounceImmediate(cfg EventsConfig, action string, ev events.Event, now time.Time) bool {
	if conv, ok := extractConversationPayload(ev); ok && (conv.IsDelegation || conv.Signal == "reconcile_ambiguous") {
		return false
	}
	if ev.Subject == "" || ev.Type == "agent.watch" || ev.Type == "agent.handoff" || ev.Severity == "critical" {
		return false
	}
	if action != routeWakeOps && action != routeTriage {
		return false
	}
	win := time.Duration(max(cfg.Proactive.ImmediateDebounceSec, 0)) * time.Second
	if win <= 0 {
		return false
	}
	key := action + ":" + ev.Type + ":" + ev.Subject
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	last := e.lastImmediateBySub[key]
	if !last.IsZero() && now.Sub(last) < win {
		return true
	}
	e.lastImmediateBySub[key] = now
	return false
}

func proactiveEventGroupKey(cfg EventsConfig, ev events.Event) string {
	ch := resolveEventTargetChannel(cfg, ev)
	if b, ok := extractConversationBindingFromEvent(ev); ok {
		return ch + "|" + b.Provider + "|" + strings.ToLower(b.Account+":"+b.ChannelID+":"+b.ThreadTS)
	}
	if ob, ok := extractOpsBindingFromEvent(ev); ok {
		switch ob.Provider {
		case "github", "agent", "infra":
			return ch + "|" + ob.Provider + "|" + strings.ToLower(ob.Subject)
		}
	}
	return ch + "|other|" + strings.ToLower(cmp.Or(strings.TrimSpace(ev.Subject), strings.TrimSpace(ev.Type)))
}

func (e *Engine) allowHourlySlot(slots *[]time.Time, maxPerHour int, now time.Time) bool {
	if maxPerHour <= 0 {
		return true
	}
	cutoff := now.Add(-time.Hour)
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	kept := make([]time.Time, 0, len(*slots)+1)
	for _, ts := range *slots {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= maxPerHour {
		*slots = kept
		return false
	}
	kept = append(kept, now)
	*slots = kept
	return true
}

func (e *Engine) allowProactiveWake(maxPerHour int, now time.Time) bool {
	return e.allowHourlySlot(&e.proactiveWakes, maxPerHour, now)
}

func (e *Engine) allowGeneralPing(maxPerHour int, now time.Time) bool {
	return e.allowHourlySlot(&e.proactiveGeneralPings, maxPerHour, now)
}

func (e *Engine) advanceProactiveCursor(id int64) {
	if e == nil || e.store == nil || id <= 0 {
		return
	}
	_ = e.store.SetMeta(metaKeyProactiveCursor, fmt.Sprint(id))
}

func (e *Engine) hasOngoingCandidateTopics() bool {
	if e == nil || e.store == nil {
		return false
	}
	topics, err := e.store.ListOngoingTopicsAllChannels(1)
	return err == nil && len(topics) > 0
}

func (e *Engine) loadCandidateOpenTopics(limit int, channelFilter string) (map[string]Topic, []map[string]any, map[string]string) {
	if e == nil || e.store == nil {
		return nil, nil, nil
	}
	var topics []Topic
	var err error
	if cleanCh := strings.TrimSpace(channelFilter); cleanCh != "" {
		ch, cErr := e.store.GetChannel(cleanCh)
		if cErr != nil || ch == nil {
			return nil, nil, nil
		}
		topics, err = e.store.ListTopics(ch.ID, ch.ContextEpoch, false)
		if limit > 0 && len(topics) > limit {
			topics = topics[:limit]
		}
	} else {
		topics, err = e.store.ListOngoingTopicsAllChannels(limit)
	}
	if err != nil || len(topics) == 0 {
		return nil, nil, nil
	}
	candMap := make(map[string]Topic, len(topics))
	topicList := make([]map[string]any, 0, len(topics))
	criteria := make(map[string]string, len(topics)+1)
	criteria["none"] = "Event does not clearly belong to any of these open topics"
	for _, t := range topics {
		candMap[t.ID] = t
		msgs, _ := e.store.ListMessagesByTopic(t.ChannelID, t.ID, 4)
		var recent []map[string]string
		var excerptParts []string
		for _, m := range msgs {
			if m.Role != "user" && m.Role != "assistant" {
				continue
			}
			txt := truncateText(strings.Join(strings.Fields(formatMessageContentForLLM(m)), " "), 160)
			if txt == "" {
				continue
			}
			recent = append(recent, map[string]string{"role": m.Role, "text": txt})
			excerptParts = append(excerptParts, txt)
		}
		if len(recent) > 3 {
			recent = recent[len(recent)-3:]
		}
		cleanSummary := stripUntrustedEventFence(t.Summary)
		entry := map[string]any{
			"id":         t.ID,
			"channel_id": t.ChannelID,
			"slug":       t.Slug,
			"title":      t.Title,
			"summary":    truncateText(cmp.Or(cleanSummary, t.Title), 180),
			"needs_user": t.NeedsUser,
			"updated_at": t.UpdatedAt,
		}
		if len(t.ActiveSessions) > 0 {
			entry["active_sessions"] = t.ActiveSessions
		}
		if len(recent) > 0 {
			entry["recent_turns"] = recent
		}
		topicList = append(topicList, entry)
		snippet := cmp.Or(cleanSummary, strings.Join(excerptParts, " | "), t.Title)
		criteria[t.ID] = fmt.Sprintf("#%s $%s (%s): %s", t.ChannelID, t.Slug, t.Title, truncateText(snippet, 200))
	}
	return candMap, topicList, criteria
}

func buildMatchedTopicQuestion(criteria map[string]string) DecisionQuestion {
	return DecisionQuestion{
		ID:   "matched_topic",
		Type: "choice",
		Instructions: "Does this event belong to one of the open_topics (across any channel)? " +
			"Prefer matching an existing open topic when the event shares the same repo, service, PR, incident window, session, or Slack thread to avoid duplicate alert topics; otherwise pick none.",
		Criteria: criteria,
	}
}

func selectMatchedOpenTopic(ans DecisionAnswer, candMap map[string]Topic) (Topic, float64, bool) {
	chosen := strings.TrimSpace(ans.Value)
	if chosen == "" || strings.EqualFold(chosen, "none") {
		return Topic{}, 0, false
	}
	top, exists := candMap[chosen]
	if !exists {
		return Topic{}, 0, false
	}
	pChosen := ans.Prob(chosen)
	pNone := ans.Prob("none")
	if pChosen < eventTopicMatchMinProb || pNone >= eventTopicNoneMaxProb {
		return Topic{}, pChosen, false
	}
	return top, pChosen, true
}

func (e *Engine) findBoundTopicForEvent(ev events.Event) (*Topic, bool) {
	if tid := strings.TrimSpace(strVal(ev.Payload["topic_id"])); tid != "" {
		if top, err := e.store.GetTopic(tid); err == nil && top != nil && top.Status == TopicStatusOngoing {
			if ch, cErr := e.store.GetChannel(top.ChannelID); cErr == nil && ch != nil && ch.ContextEpoch == top.ContextEpoch {
				return top, true
			}
		}
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if strings.HasPrefix(evType, "agent.") {
		if top, ok := e.findBoundAgentTopic(ev); ok {
			return top, true
		}
	}
	if b, ok := extractConversationBindingFromEvent(ev); ok {
		if top, found := e.findBoundConversationTopic(ev, b); found {
			return top, true
		}
	}
	if ob, ok := extractOpsBindingFromEvent(ev); ok && ob.Provider != "agent" {
		if matches, err := e.store.FindOngoingTopicsByBinding(ob.Provider, ob.Subject); err == nil && len(matches) > 0 {
			top := matches[0]
			return &top, true
		}
	}
	return nil, false
}

func (e *Engine) findBoundAgentTopic(ev events.Event) (*Topic, bool) {
	sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	dev := strings.TrimSpace(strVal(ev.Payload["device"]))
	name := strings.TrimSpace(strVal(ev.Payload["name"]))
	refs := []string{sid}
	if dev != "" && name != "" {
		refs = append(refs, dev+"/"+name)
	}
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		if matches, err := e.store.FindOngoingTopicsBySession(ref); err == nil && len(matches) > 0 {
			top := matches[0]
			return &top, true
		}
	}
	return nil, false
}

func (e *Engine) findBoundConversationTopic(ev events.Event, b TopicBinding) (*Topic, bool) {
	matches, err := e.store.FindOngoingTopicsByConversation(b.Provider, b.Account, b.ChannelID, b.ThreadTS, b.LastTS)
	if err != nil || len(matches) == 0 {
		return nil, false
	}
	conv, _ := extractConversationPayload(ev)
	for _, m := range matches {
		isExact := (b.ThreadTS != "" && (m.ThreadTS == b.ThreadTS || m.RootTS == b.ThreadTS)) ||
			(b.LastTS != "" && (m.RootTS == b.LastTS || (m.ThreadTS != "" && m.ThreadTS == b.LastTS)))
		if isExact || conv.IsDM || b.ChannelType == "im" || b.ChannelType == "mpim" {
			if top, tErr := e.store.GetTopic(m.TopicID); tErr == nil && top != nil && top.Status == TopicStatusOngoing {
				return top, true
			}
		}
	}
	return nil, false
}

func (e *Engine) findBoundTopicForBatch(batch []events.Event) (*Topic, bool) {
	if e == nil || e.store == nil {
		return nil, false
	}
	for _, ev := range batch {
		if top, ok := e.findBoundTopicForEvent(ev); ok {
			return top, true
		}
	}
	return nil, false
}

func (e *Engine) bindBatchTopicsAndSessions(topicID string, batch []events.Event) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" || len(batch) == 0 {
		return
	}
	bindings := extractConversationBindingsFromEvents(batch)
	opsBindings := extractOpsBindingsFromEvents(batch)
	if len(bindings) > 0 {
		e.bindTopicConversationContexts(topicID, bindings)
	}
	if len(opsBindings) > 0 {
		e.bindTopicOpsContexts(topicID, opsBindings)
	}
}

func (e *Engine) applyEventTopicResolution(ctx context.Context, top Topic, note string) {
	if e == nil || e.store == nil {
		return
	}
	bindings, _ := e.store.ListTopicBindings(top.ID)
	hasWaiting := false
	for _, b := range bindings {
		if b.Provider == "agent" && b.ChannelType == "waiting" {
			hasWaiting = true
			break
		}
	}
	if isOpsChannel(top.ChannelID) || hasWaiting {
		_ = e.resolveOpsTopic(ctx, top, true, note)
		return
	}
	if top.NeedsUser {
		_ = e.resolveOpsTopic(ctx, top, false, note)
		return
	}
	e.appendSilentTopicNote(top, "event_resolution", note)
}

func formatSingleEventContextLine(ev events.Event) string {
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if strings.HasPrefix(evType, "agent.") {
		label := cmp.Or(strVal(ev.Payload["name"]), strVal(ev.Payload["session_id"]), ev.Subject, "session")
		if !eventOriginTrusted(ev) {
			label = cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject, "session")
		}
		state := cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]), "updated")
		loc := ""
		if repo := strings.TrimSpace(strVal(ev.Payload["repo"])); repo != "" {
			loc = " [" + repo
			if branch := strings.TrimSpace(strVal(ev.Payload["branch"])); branch != "" {
				loc += "@" + branch
			}
			loc += "]"
		}
		excerpt := cmp.Or(strVal(ev.Payload["last_assistant"]), strVal(ev.Payload["summary"]), ev.Summary)
		excerpt = truncateText(strings.Join(strings.Fields(excerpt), " "), 220)
		line := fmt.Sprintf("- `%s` -> `%s`%s", label, state, loc)
		if diff := strings.TrimSpace(strVal(ev.Payload["git_diff_stat"])); diff != "" {
			line += fmt.Sprintf(" (`%s`)", truncateText(diff, 80))
		}
		if excerpt != "" {
			line += ": " + excerpt
		}
		return line
	}
	headline := truncateText(cmp.Or(ev.Title, ev.Type), 120)
	summary := truncateText(strings.Join(strings.Fields(ev.Summary), " "), 180)
	if summary != "" && summary != headline {
		return fmt.Sprintf("- `%s` (%s): %s — %s", ev.Type, cmp.Or(ev.Subject, ev.Source), headline, summary)
	}
	return fmt.Sprintf("- `%s` (%s): %s", ev.Type, cmp.Or(ev.Subject, ev.Source), headline)
}

func formatEventContextNote(batch []events.Event, ruleTitle string) string {
	if len(batch) == 0 {
		return ""
	}
	header := "**Matched Event Update**\n"
	if ruleTitle != "" {
		header = fmt.Sprintf("**Event Context** _(rule: %s)_\n", ruleTitle)
	}
	var lines strings.Builder
	for _, ev := range batch[:min(len(batch), 4)] {
		lines.WriteString(formatSingleEventContextLine(ev))
		lines.WriteByte('\n')
	}
	return header + strings.TrimSpace(lines.String())
}

func formatEventResolveNote(batch []events.Event, ruleTitle string) string {
	if len(batch) == 0 {
		return "Auto-resolved from matched event."
	}
	last := batch[len(batch)-1]
	label := cmp.Or(strVal(last.Payload["name"]), last.Subject, last.Title, last.Type)
	if strings.HasPrefix(strings.ToLower(last.Type), "agent.") && !eventOriginTrusted(last) {
		label = cmp.Or(strVal(last.Payload["session_id"]), last.Subject, last.Type)
	}
	body := fmt.Sprintf("`%s` (`%s`): %s", last.Type, label, truncateText(cmp.Or(last.Summary, last.Title, "completed"), 160))
	header := "Auto-resolved from matched event"
	if ruleTitle != "" {
		header += fmt.Sprintf(" _(rule: %s)_", ruleTitle)
	}
	return header + ": " + body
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

func (e *Engine) loadHandledEventIDs() map[int64]bool {
	out := make(map[int64]bool)
	if e == nil || e.store == nil {
		return out
	}
	raw, ok, err := e.store.GetMeta(metaKeyHandledEventIDs)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return out
	}
	var ids []int64
	if json.Unmarshal([]byte(raw), &ids) != nil {
		return out
	}
	for _, id := range ids {
		if id > 0 {
			out[id] = true
		}
	}
	return out
}

func (e *Engine) markEventsHandled(ids ...int64) {
	if e == nil || e.store == nil || len(ids) == 0 {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	seen := e.loadHandledEventIDs()
	changed := false
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			changed = true
		}
	}
	if !changed {
		return
	}
	all := make([]int64, 0, len(seen))
	for id := range seen {
		all = append(all, id)
	}
	slices.Sort(all)
	if len(all) > maxHandledEventIDs {
		all = all[len(all)-maxHandledEventIDs:]
	}
	if b, err := json.Marshal(all); err == nil {
		_ = e.store.SetMeta(metaKeyHandledEventIDs, string(b))
	}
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

func (e *Engine) buildHeartbeatChecklistPrompt() (string, bool) {
	v, err := e.vault()
	if err != nil {
		return "", false
	}
	raw, err := v.ReadFile("_agent/HEARTBEAT.md")
	if err != nil || !NonEmptyBody(raw) {
		return "", false
	}
	return strings.TrimSpace(raw), true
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

// AddEventMute validates and stores a new proactive event mute or snooze rule.
func (e *Engine) AddEventMute(rule EventMuteRule) (EventMuteRule, error) {
	if e == nil || e.store == nil {
		return EventMuteRule{}, newErr("assistant store unavailable", 503)
	}
	now := time.Now().UTC()
	rule.Pattern = strings.ToLower(strings.TrimSpace(rule.Pattern))
	rule.Subject = strings.TrimSpace(rule.Subject)
	rule.Actor = strings.TrimSpace(rule.Actor)
	rule.Reason = strings.TrimSpace(rule.Reason)
	if rule.Pattern == "" && rule.Subject == "" && rule.Actor == "" {
		return EventMuteRule{}, newErr("pattern, subject, or actor is required to mute or snooze", 400)
	}
	if rule.ID == "" {
		rule.ID = fmt.Sprintf("m-%d", now.UnixNano())
	}
	if rule.CreatedAt == "" {
		rule.CreatedAt = now.Format(time.RFC3339)
	}
	rules := e.loadEventMutes(now)
	rules = append(rules, rule)
	if err := e.saveEventMutes(rules); err != nil {
		return EventMuteRule{}, err
	}
	patKey := streamPatternKey("", rule.Pattern, "", "", cmp.Or(rule.Subject, rule.Actor))
	_ = e.store.RecordStreamFeedback(patKey, "", rule.Pattern, "mute", "", rule.Reason, now.Format(time.RFC3339))
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "mute", "rule": rule}})
	return rule, nil
}

// RemoveEventMute removes an active mute rule by ID or matching pattern/subject/actor.
func (e *Engine) RemoveEventMute(id, pattern, subject, actor string) (int, int, error) {
	if e == nil || e.store == nil {
		return 0, 0, newErr("assistant store unavailable", 503)
	}
	now := time.Now().UTC()
	rules := e.loadEventMutes(now)
	cleanID := strings.TrimSpace(id)
	cleanPattern := strings.ToLower(strings.TrimSpace(pattern))
	cleanSubject := strings.TrimSpace(subject)
	cleanActor := strings.TrimSpace(actor)

	kept := make([]EventMuteRule, 0, len(rules))
	removed := 0
	for _, r := range rules {
		matchID := cleanID != "" && r.ID == cleanID
		matchRule := cleanID == "" && ((cleanPattern != "" && r.Pattern == cleanPattern) ||
			(cleanSubject != "" && strings.EqualFold(r.Subject, cleanSubject)) ||
			(cleanActor != "" && strings.EqualFold(r.Actor, cleanActor)))
		if matchID || matchRule {
			removed++
			continue
		}
		kept = append(kept, r)
	}
	if err := e.saveEventMutes(kept); err != nil {
		return 0, 0, err
	}
	if removed > 0 {
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "mute"}})
	}
	return removed, len(kept), nil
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

func maxEventID(batch []events.Event) int64 {
	var maxID int64
	for _, ev := range batch {
		if ev.ID > maxID {
			maxID = ev.ID
		}
	}
	return maxID
}
