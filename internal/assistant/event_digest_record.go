package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// ListDigestItemsPage returns cursor-paginated stored digest items matching the given options.
func (e *Engine) ListDigestItemsPage(opts DigestListOptions) (DigestPage, error) {
	if e == nil || e.store == nil {
		return DigestPage{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	page, err := e.store.ListDigestItemsPage(opts)
	if err == nil {
		e.hydrateDigestRawEvents(page.Items)
	}
	return page, err
}

// ListDigestItems returns stored digest items matching the given filters.
func (e *Engine) ListDigestItems(status, category, channel string, limit int) ([]DigestItem, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	items, err := e.store.ListDigestItems(status, category, channel, limit)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []DigestItem{}
	}
	e.hydrateDigestRawEvents(items)
	return items, nil
}

func inferDigestCategoryAndMeta(evs []events.Event) (category, repo, sessionID, sev string) {
	category = "other"
	sev = "info"
	for _, ev := range evs {
		evType := strings.ToLower(strings.TrimSpace(ev.Type))
		sev = higherSeverity(sev, ev.Severity)
		if repo == "" {
			if r := strings.TrimSpace(strVal(ev.Payload["repo"])); r != "" {
				repo = r
			} else if cands := extractEventRepoCandidates(ev); len(cands) > 0 {
				repo = cands[0]
			}
		}
		if sessionID == "" {
			if sid := strings.TrimSpace(strVal(ev.Payload["session_id"])); sid != "" {
				sessionID = sid
			} else if strings.HasPrefix(evType, "agent.") {
				sessionID = strings.TrimSpace(ev.Subject)
			}
		}
		category = inferDigestCategoryFromEvent(evType, category, ev)
	}
	return category, repo, sessionID, sev
}

func conversationDigestSubject(conv conversationPayload, ev events.Event) string {
	threadOrContact := cmp.Or(conv.RootID, conv.ThreadID, conv.ChannelID, ev.Subject, ev.Actor)
	prov := strings.ToLower(strings.TrimSpace(conv.Provider))
	if prov == "signal" || prov == "imessage" ||
		(conv.ThreadID == "" && (conv.IsDM || conv.ChannelType == "im" || conv.ChannelType == "mpim")) {
		threadOrContact = cmp.Or(conv.ChannelID, ev.Subject, ev.Actor)
	}
	raw := fmt.Sprintf("conv:%s:%s:%s:%s",
		cmp.Or(prov, "external"),
		cmp.Or(strings.ToLower(strings.TrimSpace(conv.Account)), "default"),
		strings.ToLower(strings.TrimSpace(conv.ChannelID)),
		strings.ToLower(strings.TrimSpace(threadOrContact)),
	)
	return truncateText(raw, 240)
}

func buildDeterministicDigestSummary(evs []events.Event, fallbackTitle, fallbackSummary string) (title, summary string) {
	title = strings.TrimSpace(fallbackTitle)
	summary = strings.TrimSpace(fallbackSummary)
	if title == "" && len(evs) > 0 {
		title = cmp.Or(evs[len(evs)-1].Title, evs[len(evs)-1].Type)
	}
	if summary == "" && len(evs) > 0 {
		last := evs[len(evs)-1]
		summary = cmp.Or(extractRawEventSummary(last), last.Title)
	}
	return title, summary
}

func (e *Engine) buildDigestItemBase(
	suggestedChannel, subject, title, summary, reason string,
	evs []events.Event,
	severity string,
) DigestItem {
	category, repo, sid, infSev := inferDigestCategoryAndMeta(evs)
	if severity == "" {
		severity = infSev
	}
	trusted := true
	var untrustedEvents []UntrustedEventRef
	if e != nil && len(evs) > 0 {
		trusted = e.isBatchTrusted(evs)
		if !trusted {
			untrustedEvents = e.collectUntrustedEventRefs(evs)
		}
	}
	bindings := mergeDigestBindings(extractConversationBindingsFromEvents(evs), extractOpsBindingsFromEvents(evs))
	cleanSubj, traceKey := resolveDigestBatchSubjectAndTrace(strings.TrimSpace(subject), evs)
	return DigestItem{
		Category:          category,
		SuggestedChannel:  normalizeDigestChannel(suggestedChannel),
		Subject:           cleanSubj,
		TraceKey:          traceKey,
		Title:             title,
		Summary:           summary,
		EventIDs:          batchEventIDs(evs),
		EventCount:        max(len(evs), 1),
		SessionID:         sid,
		Repo:              repo,
		Severity:          severity,
		DispositionReason: reason,
		Trusted:           &trusted,
		Bindings:          bindings,
		UntrustedEvents:   untrustedEvents,
		ExternalLinks:     extractDigestLinksFromEvents(evs, trusted),
	}
}

func (e *Engine) recordOpenDigestWithPriorityAt(
	ctx context.Context,
	suggestedChannel, subject, title, summary, reason, rulePriority string,
	evs []events.Event,
	severity string,
	now time.Time,
) (DigestItem, error) {
	if e == nil || e.store == nil {
		return DigestItem{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item := e.buildDigestItemBase(suggestedChannel, subject, title, summary, reason, evs, severity)
	item.Title, item.Summary = buildDeterministicDigestSummary(evs, title, summary)
	item.Status = DigestStatusOpen
	tier := classifyDigestTriageTier(evs, item.Category, item.Severity, rulePriority)
	debSec, maxSec := triageTierTimings(normalizeEventTriageConfig(e.Config().Events.Triage), tier)
	item.TriageTier = tier
	item.SettleDebounceSeconds = debSec
	item.SettleMaxWaitSeconds = maxSec
	ts := now
	if ts.IsZero() {
		ts = time.Now()
	} else {
		item.UpdatedAt = formatTimerUTC(ts.UTC())
	}
	if debSec <= 0 {
		item.SettleUntil = formatTimerUTC(ts.UTC())
	}
	rawEvents := e.buildDigestRawEvents(evs)
	saved, err := e.store.UpsertDigestItemWithEvents(item, rawEvents)
	if err != nil {
		return DigestItem{}, err
	}
	e.onDigestUpserted(ctx, saved, ts)
	e.appendSystemChannelNotice("events", "event:digest",
		fmt.Sprintf("[DIGEST] `%s` (%d event(s)) -> #%s: %s", saved.Category, saved.EventCount, saved.SuggestedChannel, saved.Title))
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "upserted", "item": saved}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": saved.ID}})
	return saved, nil
}

func (e *Engine) recordEscalatedDigest(channelID, topicID string, inboxID int64, reason string, evs []events.Event) error {
	if e == nil || e.store == nil || len(evs) == 0 {
		return nil
	}
	subj := cmp.Or(strings.TrimSpace(evs[len(evs)-1].Subject), evs[len(evs)-1].Type)
	item := e.buildDigestItemBase(channelID, subj, "", "", reason, evs, "")
	item.Title, item.Summary = buildDeterministicDigestSummary(evs, "", "")
	item.Status = DigestStatusInvestigating
	item.ReadAt = registry.NowISO()
	item.ReadSource = "auto_escalate"
	item.EscalatedChannel = normalizeDigestChannel(channelID)
	item.EscalatedTopicID = strings.TrimSpace(topicID)
	item.EscalatedInboxID = inboxID
	saved, err := e.store.UpsertDigestItemWithEvents(item, e.buildDigestRawEvents(evs))
	if err != nil {
		return err
	}
	if strings.TrimSpace(topicID) != "" {
		_ = e.store.LinkBriefingTopic(saved.ID, topicID)
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "upserted", "item": saved}})
	return nil
}

func (e *Engine) recordSilentActionDigest(channelID, topicID, reason string, evs []events.Event) error {
	if e == nil || e.store == nil || len(evs) == 0 {
		return nil
	}
	subj := cmp.Or(strings.TrimSpace(evs[len(evs)-1].Subject), evs[len(evs)-1].Type)
	targetCh := cmp.Or(strings.TrimSpace(channelID), "general")
	item := e.buildDigestItemBase(targetCh, subj, "", "", reason, evs, "")
	item.Title, item.Summary = buildDeterministicDigestSummary(evs, "", "")
	item.Status = DigestStatusHandled
	item.ReadAt = registry.NowISO()
	item.ReadSource = "silent_action"
	if strings.TrimSpace(channelID) != "" {
		item.EscalatedChannel = normalizeDigestChannel(channelID)
	}
	item.EscalatedTopicID = strings.TrimSpace(topicID)
	saved, err := e.store.UpsertDigestItemWithEvents(item, e.buildDigestRawEvents(evs))
	if err != nil {
		return err
	}
	if strings.TrimSpace(topicID) != "" {
		_ = e.store.LinkBriefingTopic(saved.ID, topicID)
	}
	e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "upserted", "item": saved}})
	return nil
}

func (e *Engine) attachDigestBindings(topicID string, item *DigestItem) {
	if e == nil || e.store == nil || item == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	if item.SessionID != "" {
		e.bindTopicSession(topicID, item.SessionID)
	}
	if len(item.Bindings) > 0 {
		e.bindTopicOpsContexts(topicID, item.Bindings)
	}
}

func (e *Engine) findMatchingUnreadDigestForConversation(ev events.Event, conv conversationPayload) (*DigestItem, bool) {
	if e == nil || e.store == nil {
		return nil, false
	}
	cat := cmp.Or(strings.ToLower(strings.TrimSpace(conv.Provider)), "other")
	subj := conversationDigestSubject(conv, ev)
	items, err := e.store.ListDigestItems(DigestStatusOpen, cat, "", 50)
	if err != nil {
		return nil, false
	}
	incoming, bOK := extractConversationBindingFromEvent(ev)
	for i := range items {
		it := &items[i]
		if subj != "" && strings.EqualFold(it.Subject, subj) {
			return it, true
		}
		if bOK {
			for _, b := range it.Bindings {
				if conversationEventsMatch(b, incoming) {
					return it, true
				}
			}
		}
	}
	return nil, false
}

func (e *Engine) handlePendingDigestConversationUpdate(ctx context.Context, ev events.Event, conv conversationPayload, now time.Time) bool {
	if e == nil || e.store == nil {
		return false
	}
	isCancel := conv.Signal == "message_deleted" || (conv.Signal == "reaction" && conv.IsSelf && conv.IsResolution)
	isOwnerReply := conv.IsSelf || conv.Signal == "self"
	nowISO := formatTimerUTC(now.UTC())
	if !isOwnerReply && !isConversationFollowUpSignal(conv.Signal) {
		return false
	}
	matched, ok := e.findMatchingUnreadDigestForConversation(ev, conv)
	if !ok || isCancel || isOwnerReply {
		e.handleActiveBriefingConversationEvent(ctx, ev, conv, isCancel, isOwnerReply, nowISO)
	}
	if !ok {
		return false
	}
	if isCancel {
		return e.cancelMatchedDigestForConversation(ev, matched, nowISO)
	}
	prefix := "[Reply]"
	if conv.IsSelf || conv.Signal == "self" {
		prefix = "[You replied]"
	} else if conv.Signal == "reaction" {
		prefix = "[Reaction " + cmp.Or(conv.Reaction, "ack") + "]"
	}
	excerpt := strings.TrimSpace(cmp.Or(ev.Summary, ev.Title, strVal(ev.Payload["text"])))
	bullet := strings.TrimSpace(prefix + " " + truncateText(strings.Join(strings.Fields(excerpt), " "), 160))
	reason := ""
	if conv.IsSelf || conv.Signal == "self" || conv.Signal == "reaction" {
		reason = "self_followup"
	}
	upItem := DigestItem{
		Category:          matched.Category,
		SuggestedChannel:  matched.SuggestedChannel,
		Subject:           matched.Subject,
		TraceKey:          matched.TraceKey,
		Title:             matched.Title,
		Bullets:           []string{bullet},
		EventIDs:          batchEventIDs([]events.Event{ev}),
		EventCount:        1,
		Severity:          "info",
		Status:            DigestStatusOpen,
		DispositionReason: reason,
		Trusted:           matched.Trusted,
		Bindings:          extractConversationBindingsFromEvents([]events.Event{ev}),
		ExternalLinks:     extractDigestLinksFromEvents([]events.Event{ev}, matched.IsTrusted()),
	}
	if saved, err := e.store.UpsertDigestItemWithEvents(upItem, e.buildDigestRawEvents([]events.Event{ev})); err == nil {
		_, _ = e.store.RecordEventDecision(EventDecision{
			RawEventID: ev.ID,
			DigestID:   saved.ID,
			Stage:      DecisionStageDigest,
			Outcome:    "coalesced_followup",
			ActorType:  ActorTypeSystem,
			ActorID:    "conversation_followup",
			Reason:     cmp.Or(reason, "conversation_reply"),
			ChannelID:  saved.SuggestedChannel,
			CreatedAt:  nowISO,
		})
		e.publishEvent(StreamEvent{Type: "digest_updated", Data: map[string]any{"action": "upserted", "item": saved}})
		e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "digest", "id": saved.ID}})
		return true
	}
	return false
}

func (e *Engine) resolveOrCreateDigestTopic(ch Channel, item *DigestItem) (string, error) {
	if item.SessionID != "" {
		if matches, mErr := e.store.FindOngoingTopicsBySession(item.SessionID); mErr == nil {
			for _, m := range matches {
				if m.ChannelID == ch.ID && m.ContextEpoch == ch.ContextEpoch {
					return m.ID, nil
				}
			}
		}
	}
	created, err := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        truncateText(item.Title, 80),
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		return "", err
	}
	return created.ID, nil
}

func buildDigestEscalationMessage(item *DigestItem, cleanNote string) string {
	focusPrompt := cleanNote
	if focusPrompt == "" {
		focusPrompt = "Review this escalated digest item, check current status with read-only tools if helpful, and recommend next actions."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Escalated from Event Digest]\nDigest ID: %s | Category: %s | Severity: %s", item.ID, item.Category, item.Severity)
	for _, kv := range [][2]string{
		{"Subject", item.Subject},
		{"Repo", item.Repo},
		{"Session", item.SessionID},
	} {
		if kv[1] != "" {
			fmt.Fprintf(&b, " | %s: %s", kv[0], kv[1])
		}
	}
	fmt.Fprintf(&b, "\nTitle: %s\n", item.Title)
	if body := formatDigestBodyForAgent(item); body != "" {
		b.WriteString(body + "\n")
	}
	fmt.Fprintf(&b, "\nUser prompt / focus:\n%s", focusPrompt)
	return b.String()
}

// EscalateDigestItem creates or resumes a topic in targetChannel (#general or #work) with full digest context and user focus prompt.
func (e *Engine) EscalateDigestItem(ctx context.Context, id, targetChannel, userNote string) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, err := e.store.GetDigestItem(id)
	if err != nil {
		return nil, err
	}
	chID := normalizeDigestChannel(cmp.Or(strings.TrimSpace(targetChannel), item.SuggestedChannel))
	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		chID = "general"
		ch, err = e.store.GetChannel(chID)
		if err != nil || ch == nil {
			return nil, newErr("target channel unavailable", http.StatusServiceUnavailable)
		}
	}
	topicID, err := e.resolveOrCreateDigestTopic(*ch, item)
	if err != nil {
		return nil, err
	}
	if item.SessionID != "" {
		e.bindTopicSession(topicID, item.SessionID)
	}
	e.attachDigestBindings(topicID, item)

	cleanNote := strings.TrimSpace(userNote)
	var triggerEventIDs []int64
	if rawEvs, lErr := e.store.ListDigestRawEvents(item.ID); lErr == nil {
		item.RawEvents = rawEvs
		for _, re := range rawEvs {
			triggerEventIDs = append(triggerEventIDs, re.RawEventID)
		}
	}
	if len(triggerEventIDs) == 0 {
		triggerEventIDs = item.EventIDs
	}
	msg, inboxEv, _, qErr := e.enqueueMessageWithContext(ctx, ch.ID, buildDigestEscalationMessage(item, cleanNote), UserMessageOptions{
		TopicID:           topicID,
		Source:            "web",
		TriggerSource:     "user_escalate_digest",
		TriggerActor:      "user",
		TriggerDigestID:   item.ID,
		TriggerEventIDs:   triggerEventIDs,
		UntrustedEvent:    !item.IsTrusted(),
		UntrustedEventSet: true,
		UntrustedEvents:   item.EffectiveUntrustedEvents(),
	})
	if qErr != nil {
		return nil, qErr
	}

	nowISO := registry.NowISO()
	updated, uErr := e.store.UpdateDigestItemStatus(item.ID, DigestStatusInvestigating, ch.ID, topicID, nowISO)
	if uErr != nil {
		return nil, uErr
	}
	_ = e.store.LinkBriefingTopic(updated.ID, topicID)
	if inboxEv.ID > 0 {
		_ = e.store.SetDigestEscalatedInbox(item.ID, inboxEv.ID)
		updated.EscalatedInboxID = inboxEv.ID
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		DigestID:     updated.ID,
		InboxID:      inboxEv.ID,
		TopicID:      topicID,
		Stage:        DecisionStageUser,
		Outcome:      "escalate",
		ActorType:    ActorTypeUser,
		ActorID:      "user",
		Reason:       cmp.Or(cleanNote, "Escalated digest item to assistant"),
		TrustVerdict: map[bool]string{true: TrustVerdictTrusted, false: TrustVerdictUntrusted}[item.IsTrusted()],
		ChannelID:    ch.ID,
		CreatedAt:    nowISO,
	})
	patKey := streamPatternKey(item.Category, "", item.Repo, item.Subject)
	_ = e.store.RecordStreamFeedback(patKey, item.Category, "", "escalate", ch.ID, cleanNote, nowISO)
	e.publishEvent(StreamEvent{Type: "digest_updated", ChannelID: ch.ID, TopicID: topicID, Data: map[string]any{"action": "escalated", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", ChannelID: ch.ID, TopicID: topicID, Data: map[string]any{"kind": "digest", "id": updated.ID}})

	return map[string]any{
		"ok":         true,
		"digest_id":  updated.ID,
		"channel_id": ch.ID,
		"topic_id":   topicID,
		"message_id": msg.ID,
		"item":       updated,
	}, nil
}

func (e *Engine) pruneOldDigestsAndDecisions(now time.Time) {
	if e == nil || e.store == nil {
		return
	}
	cutoff := formatTimerUTC(now.UTC().Add(-digestRetentionDays * 24 * time.Hour))
	_ = e.store.PruneOldDigestItems(cutoff)
	_ = e.store.PruneOldEventDecisions(cutoff)
}
