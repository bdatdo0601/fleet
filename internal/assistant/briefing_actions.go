package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// DigestActionOptions configures a per-card Briefing action (done, snooze, open_thread, investigate, add_rule).
type DigestActionOptions struct {
	Action        string
	ChannelID     string
	Note          string
	Prompt        string
	MessageID     int64
	Hours         int
	UntilPreset   string // tomorrow_morning | next_briefing
	Scope         string // item | source
	WaitFor       string
	OnTimeout     string // re_evaluate | surface | noise
	ForceNewTopic bool
	MatchExpr     string
	RuleName      string
	RuleAction    string
	NoiseCategory string
	PolicyRule    string
	MuteSource    bool
	ItemText      string
	ItemURL       string
	ItemTitle     string
}

func buildBriefingSeedMessage(item *BriefingItem) string {
	var b strings.Builder
	live := isLiveBriefingState(item.State)
	fmt.Fprintf(&b, "### Briefing Item: %s\n", cmp.Or(item.Headline, item.Subject, item.ID))
	fmt.Fprintf(&b, "- **Category:** %s | **Severity:** %s | **State:** %s\n", item.Category, item.Severity, item.State)
	if item.Subject != "" {
		fmt.Fprintf(&b, "- **Subject:** `%s`\n", item.Subject)
	}
	if !live && (item.ResolutionReason != "" || item.ResolvedBy != "") {
		fmt.Fprintf(&b, "- **Resolution:** %s (%s)\n", cmp.Or(item.ResolutionReason, item.State), cmp.Or(item.ResolvedBy, "system"))
	}
	if item.Summary != "" {
		fmt.Fprintf(&b, "\n%s\n", item.Summary)
	}
	if len(item.Tracks) > 0 {
		b.WriteString("\n**Tracks:**\n")
		for _, tr := range item.Tracks {
			line := fmt.Sprintf("- [%s] %s — %s", tr.Kind, cmp.Or(tr.Label, tr.TraceKey), tr.Status)
			if tr.StatusLine != "" {
				line += " (" + tr.StatusLine + ")"
			}
			b.WriteString(line + "\n")
		}
	}
	if live && len(item.Facts) > 0 {
		b.WriteString("\n**Verified facts:**\n")
		for _, f := range item.Facts {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	if live && len(item.OpenLoops) > 0 {
		b.WriteString("\n**Open loops:**\n")
		for _, ol := range item.OpenLoops {
			fmt.Fprintf(&b, "- [%s] %s\n", ol.Owner, ol.Ask)
		}
	}
	if live && item.SuggestedAction != "" {
		fmt.Fprintf(&b, "\n**Suggested action:** %s\n", item.SuggestedAction)
	}
	if !item.Trusted {
		return wrapUntrustedEventData(b.String())
	}
	return b.String()
}

func (e *Engine) seedBriefingContextOnTopic(ch Channel, topicID string, item *BriefingItem) error {
	if e == nil || e.store == nil || item == nil || topicID == "" {
		return nil
	}
	for _, b := range item.Bindings {
		b.TopicID = topicID
		switch strings.ToLower(strings.TrimSpace(b.Provider)) {
		case "github", "agent", "infra", "ops":
			e.bindTopicOpsContexts(topicID, []TopicBinding{b})
		default:
			e.bindTopicConversationContexts(topicID, []TopicBinding{b})
		}
	}
	_, err := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      topicID,
		Role:         "assistant",
		Content:      buildBriefingSeedMessage(item),
		Source:       "briefing_seed",
		ExternalID:   fmt.Sprintf("briefing:%s:%s", item.ID, topicID),
	})
	return err
}

// ExecuteDigestAction dispatches a Briefing user action via Triage/Rule mutations.
func (e *Engine) ExecuteDigestAction(
	ctx context.Context,
	id, action, targetChannel, note string,
	messageID int64,
	hours int,
) (map[string]any, error) {
	return e.ExecuteDigestActionWithOptions(ctx, id, DigestActionOptions{
		Action:    action,
		ChannelID: targetChannel,
		Note:      note,
		MessageID: messageID,
		Hours:     hours,
	})
}

// ExecuteDigestActionWithOptions dispatches one Briefing action (`done`, `snooze`/`defer`, `add_rule`/`ignore_events`, `open_thread`, `investigate`).
func normalizeDigestActionVerb(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "dismiss", "resolve":
		return "done"
	case "defer":
		return "snooze"
	case "ignore_events":
		return "add_rule"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func shouldDistillAfterAction(cleanAction string) bool {
	switch cleanAction {
	case "done", "ack", "caught_up", "reopen", "undo", "mute_thread":
		return false
	default:
		return true
	}
}

func (e *Engine) ExecuteDigestActionWithOptions(ctx context.Context, id string, opts DigestActionOptions) (map[string]any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, err := e.store.GetBriefingItem(id)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, newErr(fmt.Sprintf("briefing %q not found", id), http.StatusNotFound)
	}
	cleanAction := normalizeDigestActionVerb(opts.Action)

	now := e.nowUTC()
	nowISO := formatTimerUTC(now.UTC())
	cleanNote := strings.TrimSpace(opts.Note)
	chID := normalizeDigestChannel(cmp.Or(strings.TrimSpace(opts.ChannelID), item.ChannelID))

	var (
		res    map[string]any
		actErr error
	)
	switch cleanAction {
	case "ack", "caught_up":
		res, actErr = e.execBriefingAck(item, chID, cleanNote, nowISO)
	case "reopen", "undo":
		res, actErr = e.execBriefingReopen(item, chID, nowISO)
	case "watch":
		res, actErr = e.execBriefingWatch(item, opts, now, nowISO)
	case "mute_thread":
		res, actErr = e.execBriefingMuteThread(ctx, item, chID, cleanNote, nowISO)
	case "done":
		res, actErr = e.execBriefingDone(ctx, item, chID, cleanNote, nowISO)
	case "snooze":
		res, actErr = e.execBriefingSnooze(item, opts, now)
	case "add_rule":
		res, actErr = e.execBriefingAddRule(ctx, item, opts, cleanNote, now, nowISO)
	case "open_thread":
		res, actErr = e.execBriefingOpenThread(item, chID, cleanNote, opts.ForceNewTopic, nowISO)
	case "investigate":
		res, actErr = e.execBriefingInvestigate(ctx, item, chID, cleanNote, opts.Prompt, nowISO)
	case "mark_noise", "noise", "rank_lower":
		res, actErr = e.execBriefingRankFeedback(item, opts, chID, cleanNote, "lower", nowISO)
	case "rank_higher":
		res, actErr = e.execBriefingRankFeedback(item, opts, chID, cleanNote, "higher", nowISO)
	case "drop_item":
		res, actErr = e.execBriefingDropItem(item, opts, chID, cleanNote, nowISO)
	default:
		return nil, newErr(fmt.Sprintf("unsupported briefing action %q", opts.Action), http.StatusBadRequest)
	}
	if actErr != nil {
		return nil, actErr
	}
	if shouldDistillAfterAction(cleanAction) {
		e.maybeDistillTriagePolicyAsync(ctx)
	}
	return res, nil
}

func (e *Engine) execBriefingAck(item *BriefingItem, chID, cleanNote, nowISO string) (map[string]any, error) {
	reason := cmp.Or(cleanNote, "Caught up")
	updated, err := e.store.AcknowledgeBriefingItem(item.ID, reason, nowISO)
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		Stage:      DecisionStageUser,
		Outcome:    "acknowledged",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     reason,
		ChannelID:  chID,
		CreatedAt:  nowISO,
	})
	e.signalReceiptKeys(receiptKey("briefing", updated.ID))
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "acknowledged", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "id": updated.ID, "action": "ack"}})
	return map[string]any{"ok": true, "action": "ack", "briefing_id": updated.ID, "item": updated}, nil
}

func (e *Engine) execBriefingReopen(item *BriefingItem, chID, nowISO string) (map[string]any, error) {
	updated, err := e.store.ReopenBriefingItem(item.ID, nowISO)
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		Stage:      DecisionStageUser,
		Outcome:    "reopened",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     "Reopened by user",
		ChannelID:  chID,
		CreatedAt:  nowISO,
	})
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "reopened", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "id": updated.ID, "action": "reopen"}})
	return map[string]any{"ok": true, "action": "reopen", "briefing_id": updated.ID, "item": updated}, nil
}

func (e *Engine) execBriefingWatch(item *BriefingItem, opts DigestActionOptions, now time.Time, nowISO string) (map[string]any, error) {
	cond := cmp.Or(strings.TrimSpace(opts.WaitFor), strings.TrimSpace(opts.Note), "Watching until next update")
	updated, err := e.store.UpdateBriefingFromTriage(item.ID, BriefingUpdatePatch{
		State:          BriefingStateWatching,
		AttentionKind:  AttentionWaitingOther,
		Urgency:        "fyi",
		LiveStatus:     "Watching for next update",
		WatchCondition: cond,
		NextCheckAt:    formatTimerUTC(now.UTC().Add(30 * time.Minute)),
	}, "", "")
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		Stage:      DecisionStageUser,
		Outcome:    "watching",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     cond,
		ChannelID:  updated.ChannelID,
		CreatedAt:  nowISO,
	})
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "watching", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "id": updated.ID, "action": "watch"}})
	return map[string]any{"ok": true, "action": "watch", "briefing_id": updated.ID, "item": updated}, nil
}

func (e *Engine) execBriefingMuteThread(ctx context.Context, item *BriefingItem, chID, cleanNote, nowISO string) (map[string]any, error) {
	reason := cmp.Or(cleanNote, "Muted this thread")
	var matchExpr string
	switch {
	case item.TraceKey != "":
		matchExpr = fmt.Sprintf(`trace_key == %q`, item.TraceKey)
	case item.Subject != "" && !sharedSubject(item.Subject):
		matchExpr = fmt.Sprintf(`subject == %q`, item.Subject)
	}
	var rule *TriageRule
	if matchExpr != "" {
		r, rErr := e.store.UpsertTriageRule(TriageRule{
			Name:      "Mute thread: " + truncateText(cmp.Or(item.GoalTitle, item.Headline, item.Subject, item.ID), 48),
			Enabled:   true,
			Origin:    TriageRuleOriginUser,
			MatchExpr: matchExpr,
			Action:    TriageRuleActionResolveBriefing,
			Reason:    reason,
		})
		if rErr == nil {
			rule = &r
		}
	}
	updated, err := e.store.ResolveBriefingItem(item.ID, BriefingStateDismissed, "user_mute_thread", reason, "")
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		Stage:      DecisionStageUser,
		Outcome:    "user_muted_thread",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     reason,
		ChannelID:  chID,
		CreatedAt:  nowISO,
	})
	e.refreshBriefingSeedMessages(updated.ID)
	e.closeLinkedTopicsForBriefing(ctx, updated.ID)
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "muted_thread", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "id": updated.ID, "action": "mute_thread"}})
	resp := map[string]any{"ok": true, "action": "mute_thread", "briefing_id": updated.ID, "item": updated}
	if rule != nil {
		resp["rule"] = *rule
	}
	return resp, nil
}

func (e *Engine) execBriefingDone(ctx context.Context, item *BriefingItem, chID, cleanNote, nowISO string) (map[string]any, error) {
	reason := cmp.Or(cleanNote, "Marked done by user")
	updated, err := e.store.ResolveBriefingItem(item.ID, BriefingStateResolved, "user", reason, "")
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		Stage:      DecisionStageUser,
		Outcome:    "resolved",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     reason,
		ChannelID:  chID,
		CreatedAt:  nowISO,
	})
	e.markBriefingTracksDone(updated.ID, "", reason, nowISO)
	if fresh, fErr := e.store.GetBriefingItem(updated.ID); fErr == nil && fresh != nil {
		updated = *fresh
	}
	e.refreshBriefingSeedMessages(updated.ID)
	e.closeLinkedTopicsForBriefing(ctx, updated.ID)
	e.publishEvent(StreamEvent{Type: "session_owners_updated", Data: map[string]any{"action": "briefing_closed", "briefing_id": updated.ID}})
	e.signalReceiptKeys(receiptKey("briefing", updated.ID))
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "resolved", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "id": updated.ID, "action": "done"}})
	return map[string]any{"ok": true, "action": "done", "briefing_id": updated.ID, "item": updated}, nil
}

func resolveSnoozeUntil(now time.Time, opts DigestActionOptions) (string, string) {
	switch strings.ToLower(strings.TrimSpace(opts.UntilPreset)) {
	case "tomorrow_morning":
		next := now.AddDate(0, 0, 1)
		tmrw := time.Date(next.Year(), next.Month(), next.Day(), 9, 0, 0, 0, now.Location())
		return formatTimerUTC(tmrw.UTC()), "Snoozed until tomorrow 9:00"
	case "next_briefing":
		return formatTimerUTC(now.UTC().Add(4 * time.Hour)), "Deferred to next briefing"
	}
	hours := opts.Hours
	if hours <= 0 {
		hours = 4
	}
	hours = min(hours, 168)
	return formatTimerUTC(now.UTC().Add(time.Duration(hours) * time.Hour)), fmt.Sprintf("Snoozed %dh", hours)
}

func (e *Engine) execBriefingSnooze(item *BriefingItem, opts DigestActionOptions, now time.Time) (map[string]any, error) {
	snoozedUntil, defaultReason := resolveSnoozeUntil(now, opts)
	updated, err := e.store.SnoozeBriefingItem(item.ID, snoozedUntil)
	if err != nil {
		return nil, err
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		Stage:      DecisionStageUser,
		Outcome:    "snoozed",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     cmp.Or(opts.Note, defaultReason),
		ChannelID:  updated.ChannelID,
		CreatedAt:  formatTimerUTC(now.UTC()),
	})
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "snoozed", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "id": updated.ID, "action": "snooze"}})
	return map[string]any{"ok": true, "action": "snooze", "briefing_id": updated.ID, "item": updated}, nil
}

func (e *Engine) execBriefingAddRule(ctx context.Context, item *BriefingItem, opts DigestActionOptions, cleanNote string, now time.Time, nowISO string) (map[string]any, error) {
	matchExpr := strings.TrimSpace(opts.MatchExpr)
	if matchExpr == "" {
		switch {
		case item.TraceKey != "" && !strings.EqualFold(opts.Scope, "source"):
			matchExpr = fmt.Sprintf(`trace_key == %q`, item.TraceKey)
		case item.Subject != "" && !sharedSubject(item.Subject) && !strings.EqualFold(opts.Scope, "source"):
			matchExpr = fmt.Sprintf(`subject == %q`, item.Subject)
		default:
			matchExpr = fmt.Sprintf(`category == %q`, cmp.Or(item.Category, "other"))
		}
	}
	ruleAction := cmp.Or(strings.TrimSpace(opts.RuleAction), TriageRuleActionSurfaceBriefing)
	if strings.EqualFold(ruleAction, "noise") {
		return nil, newErr(`triage rule action "noise" has been removed; use rank_lower feedback or grouping instead`, http.StatusBadRequest)
	}
	var expAt string
	if opts.Hours > 0 {
		expAt = formatTimerUTC(now.UTC().Add(time.Duration(opts.Hours) * time.Hour))
	}
	rule, err := e.store.UpsertTriageRule(TriageRule{
		Name:      cmp.Or(strings.TrimSpace(opts.RuleName), "Route "+truncateText(cmp.Or(item.Headline, item.Subject, item.Category), 48)),
		Enabled:   true,
		Origin:    TriageRuleOriginUser,
		MatchExpr: matchExpr,
		Action:    ruleAction,
		Reason:    cmp.Or(cleanNote, "Created from Briefing control"),
		ExpiresAt: expAt,
	})
	if err != nil {
		return nil, err
	}
	updated, rErr := e.store.ResolveBriefingItem(item.ID, BriefingStateDismissed, "rule:"+rule.ID, "Dismissed by rule "+rule.Name, "")
	if rErr != nil {
		return nil, rErr
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		RuleID:     rule.ID,
		Stage:      DecisionStageUser,
		Outcome:    "rule_created",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     cmp.Or(cleanNote, rule.Name),
		ChannelID:  updated.ChannelID,
		CreatedAt:  nowISO,
	})
	e.refreshBriefingSeedMessages(updated.ID)
	e.closeLinkedTopicsForBriefing(ctx, updated.ID)
	e.publishEvent(StreamEvent{Type: "session_owners_updated", Data: map[string]any{"action": "briefing_closed", "briefing_id": updated.ID}})
	e.publishEvent(StreamEvent{Type: "triage_rules_updated", Data: map[string]any{"action": "created", "rule": rule}})
	e.publishEvent(StreamEvent{Type: "briefing_updated", Data: map[string]any{"action": "dismissed", "item": updated}})
	e.publishEvent(StreamEvent{Type: "attention_updated", Data: map[string]any{"kind": "briefing", "id": updated.ID, "action": "add_rule"}})
	return map[string]any{"ok": true, "action": "add_rule", "briefing_id": updated.ID, "item": updated, "rule": rule}, nil
}

func (e *Engine) execBriefingOpenThread(item *BriefingItem, chID, cleanNote string, forceNew bool, nowISO string) (map[string]any, error) {
	ch, err := e.store.GetChannel(chID)
	if err != nil || ch == nil {
		chID = "general"
		ch, err = e.store.GetChannel(chID)
		if err != nil || ch == nil {
			return nil, newErr("channel not found", http.StatusNotFound)
		}
	}
	var topicID string
	if !forceNew && len(item.LinkedTopics) > 0 {
		for _, lt := range item.LinkedTopics {
			if lt.Status == TopicStatusOngoing {
				topicID = lt.TopicID
				break
			}
		}
	}
	if topicID == "" {
		created, cErr := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        truncateText(cmp.Or(item.Headline, item.Subject), 80),
			Summary:      truncateText(item.Summary, 200),
			Origin:       "briefing",
			Status:       TopicStatusOngoing,
		})
		if cErr != nil {
			return nil, cErr
		}
		topicID = created.ID
		_ = e.seedBriefingContextOnTopic(*ch, topicID, item)
	}
	extraKeys := append([]string{item.TraceKey, item.Subject}, item.EntityKeys...)
	for _, tr := range item.Tracks {
		if tr.TraceKey != "" {
			extraKeys = appendUniqueString(extraKeys, tr.TraceKey)
		}
		extraKeys = append(extraKeys, tr.EntityKeys...)
	}
	e.bindNarrowKeysToTopic(topicID, extraKeys, item.Bindings)
	_ = e.PromoteBriefingSessionsToTopic(item.ID, topicID, "open_thread")
	_ = e.store.LinkBriefingTopic(item.ID, topicID)
	updated, uErr := e.store.UpdateBriefingFromTriage(item.ID, BriefingUpdatePatch{
		ChannelID:  ch.ID,
		LiveStatus: cmp.Or(cleanNote, "Opened thread"),
	}, "", "")
	if uErr != nil {
		return nil, uErr
	}
	_, _ = e.store.RecordEventDecision(EventDecision{
		BriefingID: updated.ID,
		TopicID:    topicID,
		Stage:      DecisionStageUser,
		Outcome:    "open_thread",
		ActorType:  ActorTypeUser,
		ActorID:    "user",
		Reason:     cmp.Or(cleanNote, "Opened thread from Briefing"),
		ChannelID:  ch.ID,
		CreatedAt:  nowISO,
	})
	slug := e.lookupTopicSlug(topicID)
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: topicID})
	e.publishEvent(StreamEvent{Type: "briefing_updated", ChannelID: ch.ID, TopicID: topicID, Data: map[string]any{"action": "opened_thread", "item": updated}})
	return map[string]any{
		"ok":          true,
		"action":      "open_thread",
		"briefing_id": updated.ID,
		"channel_id":  ch.ID,
		"topic_id":    topicID,
		"topic_slug":  slug,
		"item":        updated,
	}, nil
}

func (e *Engine) execBriefingInvestigate(ctx context.Context, item *BriefingItem, chID, cleanNote, directedPrompt, nowISO string) (map[string]any, error) {
	res, err := e.execBriefingOpenThread(item, chID, cmp.Or(cleanNote, "Investigating"), false, nowISO)
	if err != nil {
		return nil, err
	}
	topicID, _ := res["topic_id"].(string)
	targetChID := cmp.Or(strVal(res["channel_id"]), chID)
	ch, cErr := e.store.GetChannel(targetChID)
	if cErr != nil || ch == nil {
		return nil, newErr("channel not found", http.StatusNotFound)
	}
	userPrompt := cmp.Or(strings.TrimSpace(directedPrompt), strings.TrimSpace(cleanNote), "Investigate this briefing: "+cmp.Or(item.Headline, item.Subject, item.ID))
	if directedPrompt != "" && cleanNote != "" && !strings.Contains(directedPrompt, cleanNote) {
		userPrompt += "\n\nUser note: " + cleanNote
	}
	userMsg, mErr := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      topicID,
		Role:         "user",
		Content:      userPrompt,
		Source:       "briefing_investigate",
		ExternalID:   fmt.Sprintf("briefing:%s:inv:%d", item.ID, e.nowUTC().UnixNano()),
	})
	if mErr != nil {
		return nil, mErr
	}
	_ = e.store.TouchTopic(topicID, truncateText(userPrompt, 160))
	e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, TopicID: topicID, Data: userMsg})

	payload := map[string]any{
		"trigger_briefing_id": item.ID,
		"trigger_source":      "user_investigate_briefing",
		"trigger_actor":       ActorTypeUser,
		"message_id":          userMsg.ID,
		"content":             userPrompt,
	}
	if !item.Trusted {
		setPayloadEventTrust(payload, false, item.EffectiveUntrustedEvents())
	}
	attachSplitBindingsToPayload(payload, item.Bindings)
	_, _, _ = e.store.EnqueueInboxTopic(ch.ID, topicID, "chat", fmt.Sprintf("br-inv:%s:%d", item.ID, e.nowUTC().UnixNano()), payload, "")
	_ = ctx
	e.notify()
	res["action"] = "investigate"
	res["message_id"] = userMsg.ID
	return res, nil
}

func (e *Engine) lookupTopicSlug(topicID string) string {
	if topicID == "" || e == nil || e.store == nil {
		return ""
	}
	if top, err := e.store.GetTopic(topicID); err == nil && top != nil {
		return top.Slug
	}
	return ""
}

func (e *Engine) execFleetDigestListTool(args map[string]any) (any, error) {
	page, err := e.store.ListDigestPacketsPage(DigestListOptions{
		PacketState: strArg(args, "packet_state"),
		Outcome:     strArg(args, "outcome"),
		Category:    strArg(args, "category"),
		Channel:     strArg(args, "channel"),
		Before:      strArg(args, "before"),
		Limit:       intArg(args, "limit", 25),
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

func (e *Engine) execFleetDigestActTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if isUntrustedEventTurn(tctx) {
		return nil, newErr("fleet_digest_act is forbidden during untrusted event turns", http.StatusForbidden)
	}
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "done"))
	id := strings.TrimSpace(strArg(args, "id"))
	if id == "" {
		return nil, newErr("id is required", http.StatusBadRequest)
	}
	if action == "re_triage" || action == "force_triage" {
		pkt, err := e.ForceTriageDigestPacket(ctx, id)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "packet": pkt}, nil
	}
	chID := strings.TrimSpace(strArg(args, "channel_id"))
	if chID == "" && tctx != nil && tctx.ChannelID != "" && tctx.ChannelID != "events" && tctx.ChannelID != "briefing" {
		chID = tctx.ChannelID
	}
	return e.ExecuteDigestActionWithOptions(ctx, id, DigestActionOptions{
		Action:    action,
		ChannelID: chID,
		Note:      strArg(args, "note"),
		Hours:     intArg(args, "hours", 0),
	})
}
