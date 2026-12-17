package assistant

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const (
	handoffIdleSuppressWindow  = 30 * time.Second
	metaKeyWaitingAgentAlerted = "waiting_agent_alerted_v1"
)

func (e *Engine) handleFilterStreamIngress(ctx context.Context, ec *EventContext) error {
	ev := ec.Event
	now := ec.Now
	cfg := ec.Config

	e.appendSystemChannelNotice("events", "event:"+ev.Type, formatEventLogLine(ev))
	sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	newState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
	if ev.Type == "agent.transition" {
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "agent", "session_id": sid, "state": newState},
		})
	}

	if e.handleScheduledBusEvent(ctx, cfg, ev, now) {
		ec.SkipTrace = true
		return nil
	}
	if cfg.Events.Enabled != nil && !*cfg.Events.Enabled {
		ec.Sink = IngressSinkNoise
		ec.Reason = "events_disabled"
		return nil
	}
	if e.handleIncomingConversationEvent(ctx, ev, now) || e.handleIncomingOpsResolutionEvent(ctx, ev, now) {
		ec.Sink = IngressSinkNoise
		ec.Reason = "ops_reconciled"
		return nil
	}

	e.migrateLegacyEventMutesOnce(now)
	ec.Sink, ec.ChannelID, ec.Priority, ec.RuleID, ec.RuleName, ec.Reason = e.decideIngressOutcome(cfg.Events, ev, now)

	switch ec.Sink {
	case IngressSinkNoise:
		return nil
	case IngressSinkEscalate:
		inboxID, topicID, err := e.executeIngressEscalate(ctx, cfg, ec)
		if err != nil {
			return err
		}
		ec.InboxID = inboxID
		ec.TopicID = topicID
		return nil
	default:
		ec.Sink = IngressSinkDigest
		subj := cmp.Or(strings.TrimSpace(ev.Subject), ev.Type)
		saved, err := e.recordOpenDigestWithPriorityAt(ctx, ec.ChannelID, subj, ev.Title, ev.Summary, ec.Reason, ec.Priority, []events.Event{ev}, ev.Severity, now)
		if err != nil {
			return err
		}
		ec.DigestID = saved.ID
		if saved.EventCount > 1 {
			ec.DigestOutcome = "coalesced"
		} else {
			ec.DigestOutcome = "created"
		}
		return nil
	}
}

// HandleBusEvent logs an authoritative bus event to #events (zero-token) and runs the Event Filter Stream.
func (e *Engine) HandleBusEvent(ctx context.Context, ev events.Event) {
	e.handleBusEventAt(ctx, ev, time.Now())
}

func (e *Engine) handleBusEventAt(ctx context.Context, ev events.Event, now time.Time) {
	_ = e.processBusEvent(ctx, ev, now)
}

func formatEventLogLine(ev events.Event) string {
	sev := strings.ToUpper(cmp.Or(ev.Severity, "info"))
	src := ""
	if s := strings.TrimSpace(ev.Source); s != "" {
		src = " [" + s + "]"
	}
	line := fmt.Sprintf("[%s] `%s`%s — %s", sev, ev.Type, src, cmp.Or(ev.Title, ev.Type))
	if sum := strings.TrimSpace(ev.Summary); sum != "" && sum != ev.Title {
		line += "\n" + truncateText(sum, 400)
	}
	if last := strings.TrimSpace(strVal(ev.Payload["last_assistant"])); last != "" {
		single := strings.Join(strings.Fields(last), " ")
		excerpt := truncateText(single, 280)
		if excerpt != "" && !strings.Contains(ev.Summary, excerpt) {
			line += "\n> " + excerpt
		}
	}
	return line
}

func (e *Engine) appendSystemChannelNotice(channelID, source, content string) {
	if e == nil || e.store == nil {
		return
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil || ch == nil {
		return
	}
	msg, err := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Role:         "assistant",
		Content:      content,
		Source:       source,
		Observed:     true,
	})
	if err == nil {
		e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, Data: msg})
	}
}

func extractEventRepoCandidates(ev events.Event) []string {
	var cands []string
	if r := strings.ToLower(strings.TrimSpace(strVal(ev.Payload["repo"]))); r != "" {
		cands = append(cands, r)
	}
	if cwd := strings.TrimSpace(strVal(ev.Payload["cwd"])); cwd != "" {
		if base := strings.ToLower(filepath.Base(filepath.Clean(cwd))); base != "" && base != "." && base != string(filepath.Separator) {
			cands = append(cands, base)
		}
	}
	if subj := strings.ToLower(strings.TrimSpace(ev.Subject)); strings.HasPrefix(subj, "github:") {
		rest := strings.TrimPrefix(subj, "github:")
		if idx := strings.IndexAny(rest, "#@"); idx >= 0 {
			rest = rest[:idx]
		}
		if rest != "" {
			cands = append(cands, rest)
		}
	}
	return cands
}

func channelRouteRepoMatches(cands []string, want string) bool {
	if want == "" {
		return true
	}
	for _, c := range cands {
		if c == want {
			return true
		}
		if !strings.Contains(want, "/") && strings.HasSuffix(c, "/"+want) {
			return true
		}
		if strings.Contains(want, "/") && !strings.Contains(c, "/") && strings.HasSuffix(want, "/"+c) {
			return true
		}
	}
	return false
}

func channelRouteMatches(r EventChannelRoute, ev events.Event) bool {
	if r.ChannelID == "" {
		return false
	}
	if r.EventPrefix != "" {
		prefix := strings.TrimSuffix(r.EventPrefix, "*")
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.Type)), prefix) {
			return false
		}
	}
	if r.Source != "" && !muteSubjectMatches(strings.ToLower(strings.TrimSpace(ev.Source)), r.Source) {
		return false
	}
	if r.Subject != "" && !muteSubjectMatches(strings.ToLower(strings.TrimSpace(ev.Subject)), r.Subject) {
		return false
	}
	if r.Repo != "" && !channelRouteRepoMatches(extractEventRepoCandidates(ev), r.Repo) {
		return false
	}
	return r.EventPrefix != "" || r.Source != "" || r.Subject != "" || r.Repo != ""
}

func explicitEventTargetChannel(cfg EventsConfig, ev events.Event) string {
	if ch := strings.TrimSpace(ev.ChannelHint); ch != "" && ch != "events" {
		return ch
	}
	for _, r := range cfg.ChannelRoutes {
		if channelRouteMatches(r, ev) {
			return r.ChannelID
		}
	}
	return ""
}

func resolveEventTargetChannel(cfg EventsConfig, ev events.Event) string {
	if ch := explicitEventTargetChannel(cfg, ev); ch != "" {
		return ch
	}
	return "general"
}

func isCriticalSystemEvent(ev events.Event) bool {
	if ev.Severity == "critical" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(ev.Type)) {
	case "auth.refresh_failed", "infra.nebula_down", "infra.nebula_restart", "infra.tls_error", "infra.dead_event":
		return true
	default:
		return false
	}
}

func isStaticAgentNoise(cfg EventsConfig, evType string, payload map[string]any) (string, bool) {
	newState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(payload["new_state"]), strVal(payload["state"]))))
	closeReason := strings.ToLower(strings.TrimSpace(strVal(payload["close_reason"])))
	switch evType {
	case "agent.watch":
		if newState == "note" || (newState == "closed" && closeReason == "stale_timeout") {
			return "watch_" + newState, true
		}
		if !boolVal(payload["explicit_watch"]) && !agentNotifyStateEnabled(cfg.Proactive, newState) {
			return "watch_disabled_state", true
		}
	case "agent.transition":
		if newState == "closed" && closeReason == "stale_timeout" {
			return "agent_stale_timeout", true
		}
		if newState != "" && !agentNotifyStateEnabled(cfg.Proactive, newState) {
			return "agent_disabled_state", true
		}
		if newState == "waiting_permission" || newState == "waiting_question" {
			return "agent_waiting_deferred_to_sweep", true
		}
	}
	return "", false
}

func isStaticNoiseType(evType string, ev events.Event) bool {
	switch evType {
	case "cron.completed", "infra.device_recovered", "infra.tls_renewed", "memory.proposal",
		"mcp.oauth", "mcp.restarted", "topic.binding.upserted", "topic.binding.closed",
		"slack.self", "imessage.self", "signal.self":
		return true
	}
	return strings.HasPrefix(evType, "hitl.") || (evType == "agent.job" && ev.Severity != "error" && strVal(ev.Payload["status"]) != "failed")
}

func isStaticGitHubNoise(evType string, ev events.Event) bool {
	if !strings.HasPrefix(evType, "github.") {
		return false
	}
	return evType == "github.push" || evType == "github.star" || evType == "github.watch" || evType == "github.ci.succeeded" || isNoisyGitHubEvent(ev)
}

func isStaticNoiseEvent(cfg EventsConfig, ev events.Event) (string, bool) {
	evType := normalizeGitHubEventType(ev.Type)
	if isStaticNoiseType(evType, ev) {
		return "static_noise", true
	}
	if isStaticGitHubNoise(evType, ev) {
		return "noisy_github", true
	}
	if conv, ok := extractConversationPayload(ev); ok {
		switch conv.Signal {
		case "self", "reply", "reaction", "message_deleted":
			return "conversation_" + conv.Signal, true
		}
	}
	return isStaticAgentNoise(cfg, evType, ev.Payload)
}

func (e *Engine) decideIngressOutcome(cfg EventsConfig, ev events.Event, now time.Time) (sink, channelID, priority, ruleID, ruleName, reason string) {
	defaultCh := resolveEventTargetChannel(cfg, ev)
	isCrit := isCriticalSystemEvent(ev)
	if rule, matched := evaluateIngressRules(cfg, ev, now); matched {
		if !isCrit || rule.Sink != IngressSinkNoise {
			targetCh := cmp.Or(rule.ChannelID, defaultCh)
			if rule.Sink == IngressSinkEscalate && rule.Priority == "urgent" {
				targetCh = cmp.Or(rule.ChannelID, "general")
			}
			return rule.Sink, targetCh, rule.Priority, rule.ID, rule.Name, "ingress_rule:" + rule.ID
		}
	}
	if isCrit {
		return IngressSinkEscalate, "general", TriageTierImmediate, "", "", "critical_system_event"
	}
	if conv, ok := extractConversationPayload(ev); ok && (conv.IsDelegation || conv.Signal == "reconcile_ambiguous") {
		return IngressSinkEscalate, defaultCh, TriageTierImmediate, "", "", "conversation_" + conv.Signal
	}
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	if evType == "agent.handoff" || evType == "conversation.reconcile_ambiguous" {
		return IngressSinkEscalate, defaultCh, TriageTierImmediate, "", "", evType
	}
	if conv, ok := extractConversationPayload(ev); ok && conv.Signal == "reply" && e.store != nil && e.store.hasClosedConversation(deriveEventTraceKey(ev)) {
		return IngressSinkDigest, defaultCh, "", "", "", "conversation_continued"
	}
	if reason, noisy := isStaticNoiseEvent(cfg, ev); noisy {
		return IngressSinkNoise, "events", "", "", "", reason
	}
	if evType == "agent.watch" {
		sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
		newState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
		if newState == "idle" && e.isRecentSessionHandoff(sid, now) {
			return IngressSinkNoise, "events", "", "", "", "recent_handoff"
		}
		return IngressSinkEscalate, defaultCh, TriageTierImmediate, "", "", "agent_watch"
	}
	if evType == "agent.transition" {
		sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
		if e.isRecentSessionHandoff(sid, now) {
			return IngressSinkNoise, "events", "", "", "", "recent_handoff"
		}
	}
	return IngressSinkDigest, defaultCh, "", "", "", "default_digest"
}

func (e *Engine) executeIngressEscalate(ctx context.Context, _ Config, ec *EventContext) (int64, string, error) {
	ev := ec.Event
	chID := cmp.Or(strings.TrimSpace(ec.ChannelID), "general")
	if chID == "events" {
		chID = "general"
	}
	if strings.EqualFold(strings.TrimSpace(ev.Type), "agent.handoff") {
		sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
		e.recordSessionHandoff(sid, ec.Now)
	}
	if ec.Reason == "critical_system_event" && chID != "events" {
		e.appendSystemChannelNotice(chID, "event:"+ev.Type, formatEventLogLine(ev))
	}
	actorType := ActorTypeSystem
	if strings.HasPrefix(ec.Reason, "ingress_rule:") {
		actorType = ActorTypeRule
	}
	inboxID, topicID, enqErr := e.enqueueEventTurnWithProvenance(ctx, ev, chID, "", ec.Trusted, ec.UntrustedRefs, ec.Reason, actorType)
	if enqErr != nil {
		return 0, "", enqErr
	}
	if inboxID > 0 {
		_ = e.recordEscalatedDigest(chID, topicID, inboxID, ec.Reason, []events.Event{ev})
	}
	return inboxID, topicID, nil
}

func (e *Engine) resumeTopicByID(ch Channel, tid string) string {
	clean := strings.TrimSpace(tid)
	if clean == "" {
		return ""
	}
	t, err := e.store.GetTopic(clean)
	if err != nil || t == nil || t.ChannelID != ch.ID || t.ContextEpoch != ch.ContextEpoch {
		return ""
	}
	if t.Status == TopicStatusArchived {
		return ""
	}
	if t.Status != TopicStatusOngoing {
		_ = e.store.TouchTopic(t.ID, "", true)
	}
	return t.ID
}

func (e *Engine) recordSessionHandoff(sid string, now time.Time) {
	clean := strings.TrimSpace(sid)
	if e == nil || clean == "" {
		return
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	if e.lastHandoffAt == nil {
		e.lastHandoffAt = make(map[string]time.Time)
	}
	cutoff := now.Add(-handoffIdleSuppressWindow)
	for k, ts := range e.lastHandoffAt {
		if ts.Before(cutoff) {
			delete(e.lastHandoffAt, k)
		}
	}
	e.lastHandoffAt[clean] = now
}

func (e *Engine) isRecentSessionHandoff(sid string, now time.Time) bool {
	clean := strings.TrimSpace(sid)
	if e == nil || clean == "" {
		return false
	}
	e.routerMu.Lock()
	defer e.routerMu.Unlock()
	ts := e.lastHandoffAt[clean]
	return !ts.IsZero() && now.Sub(ts) <= handoffIdleSuppressWindow
}

func (e *Engine) findTopicBySessionRef(ch Channel, refs ...string) string {
	var cleanRefs []string
	for _, r := range refs {
		if c := strings.TrimSpace(r); c != "" {
			cleanRefs = append(cleanRefs, strings.ToLower(c))
		}
	}
	if len(cleanRefs) == 0 || e.store == nil {
		return ""
	}
	topics, err := e.store.ListTopics(ch.ID, ch.ContextEpoch, true)
	if err != nil {
		return ""
	}
	var doneFallback string
	reopenSince := formatTimerUTC(time.Now().UTC().Add(-triageTopicReopenWindow))
	for _, t := range topics {
		if t.Status == TopicStatusArchived {
			continue
		}
		matched := false
		for _, bound := range t.ActiveSessions {
			if slices.Contains(cleanRefs, strings.ToLower(strings.TrimSpace(bound))) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if t.Status == TopicStatusOngoing {
			return t.ID
		}
		if doneFallback == "" && t.UpdatedAt >= reopenSince {
			doneFallback = t.ID
		}
	}
	if doneFallback != "" {
		return e.resumeTopicByID(ch, doneFallback)
	}
	return ""
}

func (e *Engine) resumeRecentOrOngoingTopicByID(ch Channel, topicID string, now time.Time) string {
	cleanID := strings.TrimSpace(topicID)
	if cleanID == "" || e.store == nil {
		return ""
	}
	t, err := e.store.GetTopic(cleanID)
	if err != nil || t == nil || t.ChannelID != ch.ID || t.ContextEpoch != ch.ContextEpoch || t.Status == TopicStatusArchived {
		return ""
	}
	if t.Status == TopicStatusOngoing {
		return t.ID
	}
	reopenSince := formatTimerUTC(now.UTC().Add(-triageTopicReopenWindow))
	if t.UpdatedAt >= reopenSince {
		return e.resumeTopicByID(ch, cleanID)
	}
	return ""
}

func isSpecificTopicSubject(subj string) bool {
	clean := strings.ToLower(strings.TrimSpace(subj))
	if len(clean) < 4 {
		return false
	}
	switch {
	case strings.HasPrefix(clean, "github:"):
		return strings.Contains(clean, "#")
	case strings.HasPrefix(clean, "slack:"):
		return strings.Count(clean, ":") >= 3
	default:
		return strings.ContainsAny(clean, ":#")
	}
}

func (e *Engine) resolveEventTopicID(ch Channel, ev events.Event) string {
	if ch.ID == "events" {
		return ""
	}
	if tid := e.resumeTopicByID(ch, strVal(ev.Payload["topic_id"])); tid != "" {
		return tid
	}
	if ev.Type == "agent.watch" || ev.Type == "agent.handoff" {
		sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
		dev := strings.TrimSpace(strVal(ev.Payload["device"]))
		name := strings.TrimSpace(strVal(ev.Payload["name"]))
		devName := ""
		if dev != "" && name != "" {
			devName = dev + "/" + name
		}
		if tid := e.findTopicBySessionRef(ch, sid, devName); tid != "" {
			return tid
		}
		if sid != "" {
			if tid := e.resumeRecentOrOngoingTopicByID(ch, e.store.FindTopicByMessageSubstring(ch.ID, ch.ContextEpoch, sid), time.Now()); tid != "" {
				return tid
			}
		}
	}
	if subj := strings.TrimSpace(ev.Subject); len(subj) >= 4 {
		if tid := e.resolveConversationEventTopicID(ch, ev); tid != "" {
			return tid
		}
		if shouldReuseOpsTopic(ev) {
			if tid := e.findOngoingTopicByOpsSubject(ch, ev); tid != "" {
				return tid
			}
		}
		if isSpecificTopicSubject(subj) {
			return e.resumeRecentOrOngoingTopicByID(ch, e.store.FindTopicByMessageSubstring(ch.ID, ch.ContextEpoch, subj), time.Now())
		}
		return ""
	}
	if tid := e.resolveConversationEventTopicID(ch, ev); tid != "" {
		return tid
	}
	return ""
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func (e *Engine) resolveTargetChannelAndTopic(targetChannel, preferredTopicID string, ev events.Event) (string, *Channel, string) {
	chID := cmp.Or(strings.TrimSpace(targetChannel), "general")
	var topicID string
	var ch *Channel
	if preferredTopicID != "" {
		if top, err := e.store.GetTopic(preferredTopicID); err == nil && top != nil && top.Status == TopicStatusOngoing {
			if targetCh, cErr := e.store.GetChannel(top.ChannelID); cErr == nil && targetCh != nil {
				chID = targetCh.ID
				ch = targetCh
				topicID = e.resumeTopicByID(*targetCh, top.ID)
			}
		}
	}
	if ch == nil {
		var err error
		ch, err = e.store.GetChannel(chID)
		if err != nil || ch == nil {
			chID = "general"
			ch, _ = e.store.GetChannel(chID)
		}
	}
	if ch != nil && topicID == "" {
		topicID = e.resolveEventTopicID(*ch, ev)
	}
	return chID, ch, topicID
}

func resolveEventInboxSource(ev events.Event) (inboxSource, triggerSource string) {
	inboxSource = "event"
	switch ev.Type {
	case "agent.watch":
		inboxSource = "agent_watch"
	case "agent.handoff":
		inboxSource = "agent_handoff"
	default:
		if conv, ok := extractConversationPayload(ev); ok && conv.IsDelegation {
			inboxSource = "conversation_delegation"
		}
	}
	if (ev.Type == "agent.watch" || ev.Type == "agent.handoff") && !eventOriginTrusted(ev) {
		// Device-authored content from a non-admin device runs as an untrusted "event" turn so
		// isUntrustedEventTurn blocks write tools. The original source stays as the trigger source.
		return "event", inboxSource
	}
	return inboxSource, ""
}

func (e *Engine) recordEnqueuedEventTurnState(ctx context.Context, ev events.Event, chID, topicID string) {
	sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
	watchState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
	if ev.Type == "agent.watch" && sid != "" && (watchState == "waiting_permission" || watchState == "waiting_question") {
		e.routerMu.Lock()
		if e.waitingWatchAlerted == nil {
			e.waitingWatchAlerted = make(map[string]time.Time)
		}
		e.waitingWatchAlerted[sid] = time.Now().UTC()
		e.routerMu.Unlock()
	}
	if conv, ok := extractConversationPayload(ev); ok && conv.Signal == "reconcile_ambiguous" && topicID != "" {
		e.routerMu.Lock()
		if e.lastConversationEscalate == nil {
			e.lastConversationEscalate = make(map[string]time.Time)
		}
		e.lastConversationEscalate[topicID] = time.Now().UTC()
		e.routerMu.Unlock()
	}
	if sid != "" && (ev.Type == "agent.handoff" || (ev.Type == "agent.watch" && (watchState == "idle" || watchState == "closed"))) {
		e.resolveOpenDigestBySession(ctx, sid, "Agent handed off or settled", time.Now())
		e.recordSessionHandoff(sid, time.Now())
	}
	e.publishEvent(StreamEvent{Type: "event_routed", ChannelID: chID, TopicID: topicID, Data: ev})
	e.notify()
}

func (e *Engine) enqueueEventTurnWithProvenance(
	ctx context.Context,
	ev events.Event,
	targetChannel, preferredTopicID string,
	trusted bool,
	untrustedRefs []UntrustedEventRef,
	reason, actorType string,
) (int64, string, error) {
	chID, ch, topicID := e.resolveTargetChannelAndTopic(targetChannel, preferredTopicID, ev)
	inboxSource, triggerSource := resolveEventInboxSource(ev)
	if !trusted && inboxSource != "event" {
		if triggerSource == "" {
			triggerSource = inboxSource
		}
		inboxSource = "event"
	}
	if ch != nil && topicID != "" && (ev.Type == "agent.watch" || ev.Type == "agent.handoff" || ev.Type == "agent.transition") {
		if sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject)); sid != "" {
			e.bindTopicSession(topicID, sid)
		}
	}
	prompt := buildEventInboxPromptWithTrust(ev, chID, topicID != "", trusted)
	dedupe := ""
	if ev.ID > 0 {
		dedupe = fmt.Sprintf("ingress:%d", ev.ID)
	} else {
		dedupe = fmt.Sprintf("ev:%s:%s:%d", ev.Type, cmp.Or(ev.DedupeKey, fmt.Sprint(time.Now().UTC().UnixNano())), time.Now().UTC().UnixNano())
	}
	if ev.Type == "conversation.reconcile_ambiguous" {
		if customPrompt := strings.TrimSpace(strVal(ev.Payload["prompt"])); customPrompt != "" {
			prompt = customPrompt
		}
		dedupe = fmt.Sprintf("slackambig:%s:%s", topicID, cmp.Or(strVal(ev.Payload["latest_ts"]), fmt.Sprint(ev.ID)))
	}
	payload := map[string]any{
		"event_id":       ev.ID,
		"event_type":     ev.Type,
		"subject":        ev.Subject,
		"prompt":         prompt,
		"topic_title":    buildEventTopicTitle([]events.Event{ev}),
		"topic_summary":  buildEventTopicSummary([]events.Event{ev}),
		"trigger_source": cmp.Or(triggerSource, reason, "event_escalate"),
		"trigger_actor":  cmp.Or(actorType, ActorTypeSystem),
	}
	if ev.ID > 0 {
		payload["trigger_event_ids"] = []int64{ev.ID}
	}
	if ev.Severity == "critical" {
		payload["critical_system_alert"] = true
	}
	setPayloadEventTrust(payload, trusted, untrustedRefs)
	if triggerSource != "" {
		payload["source"] = triggerSource
	}
	e.attachEventBindings(topicID, ev, payload)
	inboxEv, ins, err := e.store.EnqueueInboxTopic(chID, topicID, inboxSource, dedupe, payload, "")
	if err != nil {
		return 0, topicID, err
	}
	if ins {
		e.recordEnqueuedEventTurnState(ctx, ev, chID, topicID)
		return inboxEv.ID, topicID, nil
	}
	return 0, topicID, nil
}
