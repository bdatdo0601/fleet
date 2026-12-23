package assistant

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

const metaKeyWaitingAgentAlerted = "waiting_agent_alerted_v1"

func (e *Engine) handleFilterStreamIngress(ctx context.Context, ec *EventContext) error {
	ev := ec.Event
	now := ec.Now
	cfg := ec.Config

	e.appendSystemChannelNotice("events", "event:"+ev.Type, formatEventLogLine(ev))

	// Live session UI updates & stale approval cleanup happen outside Briefing.
	if ev.Type == "agent.transition" {
		sid := strings.TrimSpace(cmp.Or(strVal(ev.Payload["session_id"]), ev.Subject))
		newState := strings.ToLower(strings.TrimSpace(cmp.Or(strVal(ev.Payload["new_state"]), strVal(ev.Payload["state"]))))
		e.publishEvent(StreamEvent{
			Type: "attention_updated",
			Data: map[string]any{"kind": "agent", "session_id": sid, "state": newState},
		})
		e.handleAgentTransitionResolution(ctx, ev)
	}
	if e.reconcileOpsTopicOnResolutionEvent(ctx, ev) {
		ec.Sink = "resolved"
		ec.Reason = "infra_device_recovered"
		return nil
	}
	e.reconcileConversationTopicOnEvent(ctx, ev)
	if e.reconcileConversationBriefingOnEvent(ctx, ev) {
		ec.Sink = "reconciled"
		ec.Reason = "conversation_self_reply"
		return nil
	}

	if strings.EqualFold(strings.TrimSpace(ev.Type), "agent.handoff") && strings.EqualFold(strings.TrimSpace(strVal(ev.Payload["status"])), "progress") {
		e.handleAgentProgressHandoff(ev, ec)
		return nil
	}

	if e.handleScheduledBusEvent(ctx, cfg, ev, now) {
		ec.SkipTrace = true
		return nil
	}
	if cfg.Events.Enabled != nil && !*cfg.Events.Enabled {
		ec.Sink = "noise"
		ec.Reason = "events_disabled"
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(ev.Kind), events.EventKindAudit) {
		if cfg.Events.Triage.IngestAuditEvents == nil || !*cfg.Events.Triage.IngestAuditEvents {
			ec.Sink = "noise"
			ec.Reason = "audit_disabled_by_policy"
			return nil
		}
	}
	return e.routeEventIntoDigestPacket(ctx, cfg.Events, ec)
}

func marshalEventPayloadAndEntityExcerpt(ev events.Event) string {
	if ev.Entity == nil {
		return marshalPayloadExcerpt(ev.Payload)
	}
	merged := make(map[string]any, len(ev.Payload)+6)
	maps.Copy(merged, ev.Payload)
	setIfEmpty := func(k, v string) {
		if strings.TrimSpace(v) != "" && strings.TrimSpace(strVal(merged[k])) == "" {
			merged[k] = v
		}
	}
	setIfEmpty("repo", ev.Entity.Repo)
	setIfEmpty("branch", ev.Entity.Branch)
	setIfEmpty("pr_number", ev.Entity.PRNumber)
	setIfEmpty("session_id", ev.Entity.SessionID)
	setIfEmpty("device", ev.Entity.Device)
	setIfEmpty("harness", ev.Entity.Harness)
	return marshalPayloadExcerpt(merged)
}

func buildIngressDigestRawEvent(ec *EventContext, sev string, now time.Time) DigestRawEvent {
	ev := ec.Event
	return DigestRawEvent{
		RawEventID:     ev.ID,
		EventType:      ev.Type,
		Source:         ev.Source,
		Actor:          ev.Actor,
		Title:          ev.Title,
		Summary:        ev.Summary,
		URL:            cmp.Or(strings.TrimSpace(ev.URL), extractRawEventURL(ev)),
		Severity:       sev,
		Trusted:        ec.Trusted,
		TrustSource:    ec.TrustSource,
		Evidence:       evidenceForEvent(ev),
		Items:          ev.Items,
		TriageHints:    ev.TriageHints,
		PayloadExcerpt: marshalEventPayloadAndEntityExcerpt(ev),
		CreatedAt:      cmp.Or(ev.CreatedAt, formatTimerUTC(now.UTC())),
	}
}

func (e *Engine) resolveIngressWorkstreamAndRollup(
	ev events.Event,
	profile events.StreamProfile,
	candidatePkt DigestPacket,
	now time.Time,
) (archetype, cardKind, rollingKey, wsKey, wsLabel string) {
	if ev.TriageHints != nil && ev.TriageHints.WorkstreamKey != "" {
		candidatePkt.WorkstreamKey = ev.TriageHints.WorkstreamKey
		candidatePkt.WorkstreamLabel = ev.TriageHints.WorkstreamLabel
	}
	wsKey, wsLabel = e.ResolveOrSeedWorkstream(candidatePkt)
	archetype, cardKind = candidatePkt.Archetype, candidatePkt.CardKind
	rollingKey = ResolveRollingKey(profile, ev.TriageHints, candidatePkt, now)
	if candidatePkt.Category == "github" && candidatePkt.Repo != "" && isPRBatchEligibleEvent(ev, strings.ToLower(candidatePkt.Repo)) {
		archetype = events.ArchetypeRollingDigest
		cardKind = "pr_rollup"
		rollingKey = "pr_batch:" + strings.ToLower(candidatePkt.Repo)
	}
	if cardKind == "" {
		cardKind = DeriveCardKind(candidatePkt.Category, archetype, rollingKey)
	}
	return archetype, cardKind, rollingKey, wsKey, wsLabel
}

func (e *Engine) routeEventIntoDigestPacket(ctx context.Context, cfg EventsConfig, ec *EventContext) error {
	ev := ec.Event
	now := ec.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cat, repo, sessionID, sev := inferDigestCategoryAndMeta([]events.Event{ev})
	profiles := e.ResolveStreamProfiles()
	profile := MatchStreamProfileForEvent(ev, profiles)
	if profile.Category != "" && (cat == "other" || profile.Source != "builtin") {
		cat = profile.Category
	}
	cleanSubj := truncateText(strings.TrimSpace(cmp.Or(ev.Subject, ev.Type)), 240)
	subj, traceKey := resolveDigestBatchSubjectAndTrace(cleanSubj, []events.Event{ev})
	targetCh := e.resolveWritableChannelID(resolveEventTargetChannel(cfg, ev))
	title, summary := buildDeterministicDigestSummary([]events.Event{ev}, ev.Title, ev.Summary)
	bindings := mergeDigestBindings(
		extractConversationBindingsFromEvents([]events.Event{ev}),
		extractOpsBindingsFromEvents([]events.Event{ev}),
	)
	links := extractDigestLinksFromEvents([]events.Event{ev}, ec.Trusted)
	rawEv := buildIngressDigestRawEvent(ec, sev, now)

	var activeBriefing *BriefingItem
	if e.store != nil {
		activeBriefing, _ = e.store.FindMatchingActiveBriefing(traceKey, cat, subj)
	}
	archetype := profile.Archetype
	if ev.TriageHints != nil && ev.TriageHints.Archetype != "" {
		archetype = ev.TriageHints.Archetype
	}
	cardKind, goalTitle, dueAt := deriveIngressV9Hints(ev, profile, cat)
	candidatePkt := DigestPacket{
		TraceKey:         traceKey,
		Category:         cat,
		Archetype:        archetype,
		CardKind:         cardKind,
		GoalTitle:        goalTitle,
		DueAt:            dueAt,
		Subject:          subj,
		SuggestedChannel: targetCh,
		Title:            title,
		Summary:          summary,
		Severity:         sev,
		SessionID:        sessionID,
		Repo:             repo,
		Trusted:          ec.Trusted,
	}
	archetype, cardKind, rollingKey, wsKey, wsLabel := e.resolveIngressWorkstreamAndRollup(ev, profile, candidatePkt, now)
	tier := resolveSettleTierForEvent(cfg.Triage, ev, candidatePkt, activeBriefing)
	targetDigestID := e.resolveJevTargetDigestID(ctx, tier, archetype, traceKey, cat, subj, candidatePkt, rawEv)

	pkt, created, err := e.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TargetDigestID:               targetDigestID,
		TraceKey:                     traceKey,
		Category:                     cat,
		Archetype:                    archetype,
		CardKind:                     cardKind,
		WorkstreamKey:                wsKey,
		WorkstreamLabel:              wsLabel,
		GoalTitle:                    goalTitle,
		DueAt:                        dueAt,
		RollingKey:                   rollingKey,
		Subject:                      subj,
		SuggestedChannel:             targetCh,
		Title:                        title,
		Summary:                      summary,
		Severity:                     sev,
		SessionID:                    sessionID,
		Repo:                         repo,
		Trusted:                      ec.Trusted,
		PreserveVerifiedSlackAppURLs: isBuiltInSlackerStreamEvent(ev),
		PreserveVerifiedGmailAppURLs: isVerifiedGSuiteEmailEvent(ev),
		UntrustedEvents:              ec.UntrustedRefs,
		Bindings:                     bindings,
		ExternalLinks:                links,
		SettleTier:                   tier,
		RawEvent:                     rawEv,
		Now:                          now,
	})
	if err != nil {
		return err
	}

	ec.Sink = "digest"
	ec.DigestID = pkt.ID
	ec.ChannelID = pkt.SuggestedChannel
	ec.Priority = tier.ID
	ec.Reason = "settle:" + tier.ID
	if created {
		ec.DigestOutcome = "created"
	} else {
		ec.DigestOutcome = "coalesced"
	}

	e.publishEvent(StreamEvent{
		Type: "digest_updated",
		Data: map[string]any{
			"action":        ec.DigestOutcome,
			"id":            pkt.ID,
			"packet_state":  pkt.PacketState,
			"settle_tier":   tier.ID,
			"pending_count": e.store.CountPendingDigests(),
		},
	})
	if tier.ID == "immediate" && e.testOnEventProcess == nil {
		if !e.tryImmediateStage0Triage(ctx, pkt, now) && e.isRunning() {
			pktID := pkt.ID
			e.spawnBG(ctx, triageDecisionTimeout+10*time.Second, func(bgCtx context.Context) {
				e.RunTriageSweep(bgCtx, now, TriageSweepOptions{Mode: "sweep", Force: true, DigestID: pktID})
			})
		}
	}
	return nil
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

func (e *Engine) updateBriefingProgressStatus(briefID, msgText string, ec *EventContext) bool {
	if briefID == "" {
		return false
	}
	b, err := e.store.GetBriefingItem(briefID)
	if err != nil || b == nil || !isLiveBriefingState(b.State) {
		return false
	}
	updated, uErr := e.store.UpdateBriefingFromTriage(b.ID, BriefingUpdatePatch{
		ChannelID:  b.ChannelID,
		LiveStatus: truncateText(msgText, 160),
	}, "", "")
	if uErr == nil {
		e.publishEvent(StreamEvent{
			Type: "briefing_updated",
			Data: map[string]any{"action": "progress", "id": updated.ID, "item": updated},
		})
	}
	ec.Sink = "briefing"
	ec.ChannelID = b.ChannelID
	ec.Reason = "agent_progress"
	return true
}

func (e *Engine) handleAgentProgressHandoff(ev events.Event, ec *EventContext) {
	sid := extractEventSessionID(ev)
	explicitTID := strings.TrimSpace(strVal(ev.Payload["topic_id"]))
	explicitBID := strings.TrimSpace(strVal(ev.Payload["briefing_id"]))
	msgText := cmp.Or(strings.TrimSpace(strVal(ev.Payload["message"])), strings.TrimSpace(ev.Summary), strings.TrimSpace(ev.Title))
	if msgText == "" {
		msgText = "Progress update"
	}

	var targetTopic *Topic
	if explicitTID != "" {
		if top, err := e.store.GetTopic(explicitTID); err == nil && top != nil && top.Status == TopicStatusOngoing && e.topicInActiveEpoch(top) {
			targetTopic = top
		}
	}
	var owner *SessionOwner
	if targetTopic == nil && sid != "" {
		owner, _ = e.store.GetSessionOwner(sid)
		if owner != nil && owner.OwnerKind == SessionOwnerKindTopic {
			if top, err := e.store.GetTopic(owner.OwnerID); err == nil && top != nil && top.Status == TopicStatusOngoing && e.topicInActiveEpoch(top) {
				targetTopic = top
			}
		}
	}

	if targetTopic != nil {
		label := cmp.Or(strVal(ev.Payload["name"]), sid, "session")
		if msg, mErr := e.store.AppendMessage(Message{
			ChannelID:    targetTopic.ChannelID,
			ContextEpoch: targetTopic.ContextEpoch,
			TopicID:      targetTopic.ID,
			Role:         "assistant",
			Content:      fmt.Sprintf("[%s] %s", label, msgText),
			Source:       "agent_progress",
		}); mErr == nil {
			_ = e.store.TouchTopic(targetTopic.ID, "")
			e.publishEvent(StreamEvent{Type: "message.created", ChannelID: targetTopic.ChannelID, TopicID: targetTopic.ID, Data: msg})
			e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: targetTopic.ChannelID, TopicID: targetTopic.ID})
		}
		ec.Sink = "topic"
		ec.ChannelID = targetTopic.ChannelID
		ec.TopicID = targetTopic.ID
		ec.Reason = "agent_progress"
		return
	}

	if owner != nil && owner.OwnerKind == SessionOwnerKindBriefing {
		if e.updateBriefingProgressStatus(owner.OwnerID, msgText, ec) {
			return
		}
	}
	if explicitBID != "" && e.updateBriefingProgressStatus(explicitBID, msgText, ec) {
		return
	}

	ec.Sink = "noise"
	ec.Reason = "agent_progress_unowned"
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}
