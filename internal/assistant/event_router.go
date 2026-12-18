package assistant

import (
	"cmp"
	"context"
	"fmt"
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
	e.reconcileOpsTopicOnResolutionEvent(ctx, ev)
	e.reconcileConversationTopicOnEvent(ctx, ev)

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

func (e *Engine) routeEventIntoDigestPacket(ctx context.Context, cfg EventsConfig, ec *EventContext) error {
	ev := ec.Event
	now := ec.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cat, repo, sessionID, sev := inferDigestCategoryAndMeta([]events.Event{ev})
	cleanSubj := truncateText(strings.TrimSpace(cmp.Or(ev.Subject, ev.Type)), 240)
	subj, traceKey := resolveDigestBatchSubjectAndTrace(cleanSubj, []events.Event{ev})
	targetCh := normalizeDigestChannel(resolveEventTargetChannel(cfg, ev))
	title, summary := buildDeterministicDigestSummary([]events.Event{ev}, ev.Title, ev.Summary)
	bindings := mergeDigestBindings(
		extractConversationBindingsFromEvents([]events.Event{ev}),
		extractOpsBindingsFromEvents([]events.Event{ev}),
	)
	links := extractDigestLinksFromEvents([]events.Event{ev}, ec.Trusted)
	rawEv := DigestRawEvent{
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
		PayloadExcerpt: marshalPayloadExcerpt(ev.Payload),
		CreatedAt:      cmp.Or(ev.CreatedAt, formatTimerUTC(now.UTC())),
	}

	var activeBriefing *BriefingItem
	if e.store != nil {
		activeBriefing, _ = e.store.FindMatchingActiveBriefing(traceKey, cat, subj)
	}
	candidatePkt := DigestPacket{
		TraceKey:         traceKey,
		Category:         cat,
		Subject:          subj,
		SuggestedChannel: targetCh,
		Title:            title,
		Summary:          summary,
		Severity:         sev,
		SessionID:        sessionID,
		Repo:             repo,
		Trusted:          ec.Trusted,
	}
	tier := resolveSettleTierForEvent(cfg.Triage, ev, candidatePkt, activeBriefing)

	pkt, created, err := e.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey:         traceKey,
		Category:         cat,
		Subject:          subj,
		SuggestedChannel: targetCh,
		Title:            title,
		Summary:          summary,
		Severity:         sev,
		SessionID:        sessionID,
		Repo:             repo,
		Trusted:          ec.Trusted,
		UntrustedEvents:  ec.UntrustedRefs,
		Bindings:         bindings,
		ExternalLinks:    links,
		SettleTier:       tier,
		RawEvent:         rawEv,
		Now:              now,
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
		e.tryImmediateStage0Triage(ctx, pkt, now)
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

func strVal(v any) string {
	s, _ := v.(string)
	return s
}
