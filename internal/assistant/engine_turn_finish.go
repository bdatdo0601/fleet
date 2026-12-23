package assistant

import (
	"cmp"
	"context"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

func (e *Engine) finishSilentTurn(cfg Config, chID string, totalUsage StreamUsage, route turnRoute, opts turnOptions) {
	e.recordTurnGrantUsage(cfg, chID, opts.TopicID, totalUsage.CostUSD, route.UsedGrant != nil || opts.TrackGrant)
	runID := runIDOfEvent(opts.EventID)
	if opts.EventID > 0 {
		if cleared, removed := e.clearActiveRunByEvent(opts.EventID); removed && cleared.RunID != "" {
			runID = cleared.RunID
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.ended",
		RunID:     cmp.Or(runID, runKey(chID, opts.TopicID)),
		ChannelID: chID,
		TopicID:   opts.TopicID,
		Data:      map[string]any{"status": "silent"},
	})
	if opts.TopicID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: chID, TopicID: opts.TopicID})
	}
}

func (e *Engine) finishTurnResponse(ctx context.Context, ts *turnExecState, turnContent string) error {
	finalContent := resolveFinalTurnContent(turnContent, ts.lastUIToolRoundText)
	if isSilentTurnContent(ts.source, finalContent) {
		if ts.run != nil && e.store != nil {
			e.warnErr("finish silent run completed failed", e.store.FinishRun(ts.run.ID, RunStatusCompleted), "run_id", ts.run.ID)
		}
		e.finishSilentTurn(ts.cfg, ts.ch.ID, ts.totalUsage, ts.route, ts.opts)
		return nil
	}
	if ts.route.BorderlineProb > 0 {
		ts.widgets = append(ts.widgets, buildFrontierRetryWidget(ts.route.CleanText, ts.cfg.Models.Frontier, ts.route.BorderlineProb))
	}
	if err := e.finalizeAgentTurnWithRun(ctx, ts.cfg, ts.ch, ts.model, finalContent, ts.totalUsage, ts.widgets, ts.steps, ts.reasoning.String(), ts.notes, ts.route, ts.opts, ts.topicResolved, ts.turnAlert, ts.run, RunStatusCompleted, ts.resultJSON, ts.needsInputBlocked); err != nil {
		return err
	}
	return nil
}

func appendBoundedReasoning(b *strings.Builder, raw string) {
	rText := strings.TrimSpace(raw)
	if rText == "" || b.Len() >= maxReasoningStoredBytes {
		return
	}
	if b.Len() > 0 {
		b.WriteString("\n\n")
	}
	if b.Len() >= maxReasoningStoredBytes {
		return
	}
	b.WriteString(truncateText(rText, maxReasoningStoredBytes-b.Len()))
}

func (e *Engine) recordTurnRoundBoundary(channelID, topicID, activeKey string, eventID int64, roundNum int, rawContent string, turnNotes []string, silentVisibility bool) []string {
	note := strings.TrimSpace(rawContent)
	runID := e.activeRunID(activeKey, eventID)
	if note == "" {
		e.updateActiveRun(activeKey, func(r *ActiveRun) {
			r.Text = ""
		})
		if rawContent != "" && !silentVisibility {
			e.publishEvent(StreamEvent{
				Type:      "run.round",
				RunID:     runID,
				ChannelID: channelID,
				TopicID:   topicID,
				Data: map[string]any{
					"round": roundNum,
				},
			})
		}
		return turnNotes
	}
	boundedNote := truncateText(note, maxTurnNoteBytes)
	addedNote := false
	if len(turnNotes) < maxTurnNotesTracked {
		turnNotes = append(turnNotes, boundedNote)
		addedNote = true
	}
	e.updateActiveRun(activeKey, func(r *ActiveRun) {
		r.Text = ""
		if addedNote {
			r.Notes = append(r.Notes, boundedNote)
		}
	})
	if !silentVisibility {
		e.publishEvent(StreamEvent{
			Type:      "run.round",
			RunID:     runID,
			ChannelID: channelID,
			TopicID:   topicID,
			Data: map[string]any{
				"round": roundNum,
				"note":  boundedNote,
			},
		})
	}
	return turnNotes
}

func appendTurnWorkWidgets(widgets []WidgetPayload, steps []ToolStep, reasoning string, notes []string) []WidgetPayload {
	if len(steps) > 0 {
		return append(widgets, buildToolStepsWidget(steps, reasoning, notes))
	}
	if r := strings.TrimSpace(reasoning); r != "" {
		return append(widgets, WidgetPayload{
			Kind:  "reasoning",
			Title: "Reasoning",
			Data: map[string]any{
				"text": r,
			},
		})
	}
	return widgets
}

func (e *Engine) finalizeAgentTurnWithRun(
	ctx context.Context,
	cfg Config,
	ch Channel,
	model, content string,
	totalUsage StreamUsage,
	widgets []WidgetPayload,
	turnSteps []ToolStep,
	turnReasoning string,
	turnNotes []string,
	route turnRoute,
	opts turnOptions,
	topicResolved bool,
	turnAlert *TurnAlertOverride,
	run *AssistantRun,
	targetStatus string,
	extra ...any,
) error {
	var resultJSON string
	var needsInputBlocked bool
	for _, ex := range extra {
		switch v := ex.(type) {
		case string:
			resultJSON = v
		case bool:
			needsInputBlocked = v
		}
	}
	if opts.Visibility == WorkerVisibilitySilent {
		return e.finalizeSilentWorkerTurn(ctx, ch, model, content, totalUsage, turnReasoning, turnNotes, opts, topicResolved, run, targetStatus, resultJSON, needsInputBlocked)
	}
	widgets = appendTurnWorkWidgets(widgets, turnSteps, turnReasoning, turnNotes)
	e.recordTurnGrantUsage(cfg, ch.ID, opts.TopicID, totalUsage.CostUSD, route.UsedGrant != nil || opts.TrackGrant)
	opts.TopicResolvedInTurn = topicResolved
	opts.TurnAlert = turnAlert
	if run != nil && targetStatus != "" {
		run.Model = model
		run.TopicID = opts.TopicID
		run.Usage = totalUsage
		run.Notes = append([]string(nil), turnNotes...)
		run.Reasoning = turnReasoning
		run.Widgets = append([]WidgetPayload(nil), widgets...)
		run.TopicResolved = topicResolved
		opts.FinalizeRunState = run
		opts.FinalizeRunStatus = targetStatus
	}
	return e.finishTurnSuccess(ctx, cfg, ch, model, content, totalUsage, widgets, opts)
}

func isSilentTurnSource(source string) bool {
	return source == "agent_watch" || source == "agent_handoff" || source == "conversation_delegation" || source == "event" || source == "event_batch" || source == "event_digest" || source == "timer"
}

func isSilentTurnContent(source, content string) bool {
	if !isSilentTurnSource(source) {
		return false
	}
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || strings.EqualFold(trimmed, SilentTurnToken) {
		return true
	}
	cleaned := strings.Trim(trimmed, "`*_ \t\r\n.")
	return strings.EqualFold(cleaned, SilentTurnToken)
}

func couldMatchSilentPrefix(raw string) bool {
	cleaned := strings.Trim(strings.TrimSpace(raw), "`*_.")
	if cleaned == "" {
		return true
	}
	low := strings.ToLower(cleaned)
	tok := strings.ToLower(SilentTurnToken)
	return strings.HasPrefix(tok, low) || low == tok
}

func resolveFinalTurnContent(content, lastUIToolRoundText string) string {
	finalContent := strings.TrimSpace(content)
	if lastUIToolRoundText != "" && (finalContent == "" || isUIToolStubReply(finalContent)) {
		return lastUIToolRoundText
	}
	return finalContent
}

func nextUIToolRoundText(turn ChatTurnResult, prev string) string {
	if !allUIToolCalls(turn.ToolCalls) {
		return ""
	}
	if txt := strings.TrimSpace(turn.Content); txt != "" {
		return txt
	}
	return prev
}

func isUIToolName(name string) bool {
	return name == "render_card" || name == "render_a2ui" || name == "render_widget"
}

func allUIToolCalls(calls []ToolCall) bool {
	if len(calls) == 0 {
		return false
	}
	for _, tc := range calls {
		if !isUIToolName(tc.Function.Name) {
			return false
		}
	}
	return true
}

func isUIToolStubReply(text string) bool {
	clean := strings.TrimSpace(text)
	if len(clean) > 220 {
		return false
	}
	low := strings.ToLower(clean)
	for _, marker := range []string{
		"brief is above",
		"brief sent",
		"card attached",
		"card is attached",
		"on the card above",
		"buttons are attached above",
		"choose an action on the card",
		"choose a card button",
		"pick a next action on the card",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func (e *Engine) finishTurnSuccess(ctx context.Context, cfg Config, ch Channel, model, content string, usage StreamUsage, widgets []WidgetPayload, opts turnOptions) error {
	cleaned, rescued := extractFencedUIWidgets(e, content)
	for _, w := range rescued {
		appendWidget(&widgets, w)
	}
	displayText, spokenText := ExtractSpokenText(cleaned)
	trimmed := strings.TrimSpace(displayText)
	actionableIdxs := e.prepareTurnWidgetActions(cfg, e.nowUTC(), widgets)
	msgInput := Message{
		ChannelID:        ch.ID,
		ContextEpoch:     ch.ContextEpoch,
		TopicID:          opts.TopicID,
		ReplyToID:        opts.ReplyToID,
		Role:             "assistant",
		Content:          trimmed,
		Model:            model,
		PromptTokens:     usage.PromptTokens,
		CachedTokens:     usage.CachedTokens,
		CompletionTokens: usage.CompletionTokens,
		CostUSD:          usage.CostUSD,
		Widgets:          widgets,
	}
	var msg Message
	var err error
	if opts.FinalizeRunStatus != "" {
		var duplicate bool
		msg, duplicate, err = e.store.CompleteRunWithMessage(opts.FinalizeRunState, opts.FinalizeRunStatus, msgInput)
		if err != nil {
			return err
		}
		if duplicate {
			return nil
		}
	} else {
		msg, err = e.store.AppendMessage(msgInput)
		if err != nil {
			return err
		}
	}
	msg.SpokenText = spokenText
	if len(actionableIdxs) > 0 {
		e.registerMessageWidgetActions(ctx, msg, actionableIdxs)
	}
	if opts.TopicID != "" {
		e.updateTopicAfterTurn(ctx, cfg, ch, opts, trimmed, widgets)
	}
	runID := runIDOfEvent(opts.EventID)
	if opts.EventID > 0 {
		if cleared, removed := e.clearActiveRunByEvent(opts.EventID); removed && cleared.RunID != "" {
			runID = cleared.RunID
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.ended",
		RunID:     cmp.Or(runID, runKey(ch.ID, opts.TopicID)),
		ChannelID: ch.ID,
		TopicID:   opts.TopicID,
		Data: map[string]any{
			"status":  "completed",
			"message": msg,
		},
	})
	if opts.TopicID != "" {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: opts.TopicID})
	}
	e.spawnBG(ctx, observerBGTimeout, func(bgCtx context.Context) {
		if opts.TriggerSource == "discord" || opts.ReplyToDiscord {
			e.replyTurnToDiscord(bgCtx, cfg, ch, opts, msg.ID, msg.Content, widgets)
		} else {
			e.notifyTurnCompletion(bgCtx, cfg, ch, opts, msg.ID, msg.Content, widgets)
		}
		if opts.TopicID != "" && e.store != nil {
			tailCnt := 0
			if tailMsgs, tErr := e.store.ListTopicContextMessages(ch.ID, ch.ContextEpoch, opts.TopicID, 200); tErr == nil {
				tailCnt = len(tailMsgs)
			}
			e.maybeScheduleProactiveCompaction(bgCtx, cfg, ch, opts.TopicID, usage.PromptTokens, tailCnt)
		}
	})
	return nil
}

func (e *Engine) updateTopicAfterTurn(ctx context.Context, cfg Config, ch Channel, opts turnOptions, trimmed string, widgets []WidgetPayload) {
	e.warnErr("touch topic failed after turn", e.store.TouchTopic(opts.TopicID, truncateText(trimmed, 160)), "topic_id", opts.TopicID)
	top, topErr := e.store.GetTopic(opts.TopicID)
	isClosed := topErr == nil && top != nil && top.Status != TopicStatusOngoing
	if !opts.TopicResolvedInTurn && !isClosed && turnRequiresUserAttention(ch, opts, widgets) {
		needsUser := true
		_, uErr := e.store.UpdateTopic(opts.TopicID, TopicPatch{NeedsUser: &needsUser})
		e.warnErr("mark topic needs_user failed", uErr, "topic_id", opts.TopicID)
	}
	forceSingleAutonomousTitle := isSilentTurnSource(opts.TriggerSource) && topErr == nil && top != nil && !top.TitleRefined && top.TitleMsgCount == 0
	e.maybeRefineTopicTitle(ctx, cfg, ch, opts.TopicID, forceSingleAutonomousTitle)
}

func (e *Engine) clearTopicNeedsUser(topicID string) {
	if e == nil || e.store == nil || strings.TrimSpace(topicID) == "" {
		return
	}
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil || !top.NeedsUser {
		return
	}
	cleared := false
	_, uErr := e.store.UpdateTopic(top.ID, TopicPatch{NeedsUser: &cleared})
	e.warnErr("clear topic needs_user failed", uErr, "topic_id", top.ID)
}

func hasActionableChoiceWidgets(widgets []WidgetPayload) bool {
	for _, w := range widgets {
		switch w.Kind {
		case "choices":
			if _, _, ok := lookupWidgetChoice(w, 0); ok {
				return true
			}
		case "a2ui":
			dataMap, _ := w.Data.(map[string]any)
			if btns, _ := uidsl.ExtractA2UIActionButtons(dataMap); len(btns) > 0 {
				return true
			}
		}
	}
	return false
}

func turnRequiresUserAttention(ch Channel, opts turnOptions, widgets []WidgetPayload) bool {
	if opts.TopicResolvedInTurn || ch.ID == "events" || strings.TrimSpace(opts.TopicID) == "" || opts.ProactiveDecision == "quiet_prep" {
		return false
	}
	if opts.TriggerSource == "event_batch" {
		return opts.ProactiveDecision == "suggest" || opts.ProactiveDecision == "escalate"
	}
	switch opts.TriggerSource {
	case "agent_watch", "agent_handoff", "conversation_delegation", "timer":
		return hasActionableChoiceWidgets(widgets)
	case "event", "event_digest":
		if opts.TriggerSource == "event" && opts.EventType == "agent.transition" {
			return true
		}
		return hasActionableChoiceWidgets(widgets)
	default:
		return false
	}
}
