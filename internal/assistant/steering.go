package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

const (
	// DeliveryModeQueue waits in assistant_inbox until the active topic run finishes.
	DeliveryModeQueue = "queue"
	// DeliveryModeSteer injects queued chat messages into an active topic run at the next round boundary.
	DeliveryModeSteer = "steer"
)

func normalizeDeliveryMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", DeliveryModeQueue:
		return "", nil
	case DeliveryModeSteer:
		return DeliveryModeSteer, nil
	default:
		return "", newErr(fmt.Sprintf("invalid delivery_mode %q (expected queue or steer)", raw), http.StatusBadRequest)
	}
}

func (e *Engine) loadRunStepsForTurn(run *AssistantRun, crashRequeued bool, opts turnOptions) ([]RunStep, map[int64]bool) {
	if run == nil || e.store == nil || (!crashRequeued && opts.ResumeRunID == "") {
		return nil, nil
	}
	steps, _ := e.store.ListRunSteps(run.ID)
	return steps, collectSteeredMessageIDs(steps)
}

type preparedSteerItem struct {
	ev          InboxEvent
	msgID       int64
	source      string
	externalID  string
	preview     string
	renderedTxt string
	imgParts    []ContentPart
	commit      TopicSteerCommit
}

func isInboxEventEligibleForSteer(ev InboxEvent, payload map[string]any, ts *turnExecState) bool {
	if ts == nil || ev.Source != "chat" {
		return false
	}
	if ts.opts.UntrustedEvent || ts.ch.ID == "events" || strings.TrimSpace(ts.opts.TopicID) == "" {
		return false
	}
	if strArg(payload, "delivery_mode") != DeliveryModeSteer {
		return false
	}
	if ov := strings.TrimSpace(ev.ModelOverride); ov != "" && ov != strings.TrimSpace(ts.model) {
		return false
	}
	if sb, err := normalizeSandboxMode(strArg(payload, "sandbox_mode")); err != nil || (sb != "" && sb != ts.opts.SandboxMode) {
		return false
	}
	if autoApr, _ := payload["auto_approve"].(bool); autoApr && !ts.route.BypassHITL {
		return false
	}
	content := cmp.Or(strArg(payload, "content"), strArg(payload, "prompt"))
	slashModel, slashAutoApr, _ := parseTurnDirectives(content, ts.cfg.Models.Aliases)
	if slashModel != "" || (slashAutoApr && !ts.route.BypassHITL) {
		return false
	}
	if isNew, _ := parseNewTopicCommand(content); isNew {
		return false
	}
	return true
}

func (e *Engine) prepareSteerItem(
	ctx context.Context,
	ts *turnExecState,
	ev InboxEvent,
	payload map[string]any,
	seq int,
	assistantText string,
) preparedSteerItem {
	content := cmp.Or(strArg(payload, "content"), strArg(payload, "prompt"))
	content = e.autoTranscribeAttachments(ctx, ts.cfg, ts.ch, payload, content)
	_, _, cleanText := parseTurnDirectives(content, ts.cfg.Models.Aliases)
	cleanText = strings.TrimSpace(cleanText)
	preview := truncateText(strings.Join(strings.Fields(cleanText), " "), 160)

	refIDs := extractFileIDsFromPayloadKey(payload, "referenced_topic_ids")
	rendered := cleanText
	if refContext := e.buildReferencedTopicsContext(ts.ch, refIDs); strings.TrimSpace(refContext) != "" {
		rendered = "[Cross-topic context referenced via $slug]\n" + refContext + "\n\n[Current message]\n" + rendered
	}

	msgID := int64Arg(payload, "message_id")
	rendered, imgParts := e.enrichSteerMessageMedia(msgID, rendered)

	trigSource := cmp.Or(strArg(payload, "source"), ev.Source)
	stepPayload := userSteerStepPayload{
		InboxEventID:  ev.ID,
		MessageID:     msgID,
		Content:       rendered,
		Source:        trigSource,
		AssistantText: strings.TrimSpace(assistantText),
	}
	rawStep, _ := json.Marshal(stepPayload)
	return preparedSteerItem{
		ev:          ev,
		msgID:       msgID,
		source:      trigSource,
		externalID:  strArg(payload, "external_id"),
		preview:     preview,
		renderedTxt: rendered,
		imgParts:    imgParts,
		commit: TopicSteerCommit{
			InboxEventID: ev.ID,
			Seq:          seq,
			CallID:       fmt.Sprintf("steer:%d", ev.ID),
			PayloadJSON:  string(rawStep),
		},
	}
}

func (e *Engine) enrichSteerMessageMedia(msgID int64, rendered string) (string, []ContentPart) {
	if msgID <= 0 || e.store == nil {
		return rendered, nil
	}
	savedMsg, err := e.store.GetMessageByID(msgID)
	if err != nil || savedMsg == nil {
		return rendered, nil
	}
	if hint := formatAttachedFilesHint(savedMsg.Widgets); hint != "" {
		if rendered != "" {
			rendered += "\n" + hint
		} else {
			rendered = hint
		}
	}
	return rendered, e.loadUserImageParts(savedMsg.Widgets, maxVisionImagesPerMessage)
}

func (e *Engine) collectEligibleSteerItems(
	ctx context.Context,
	ts *turnExecState,
	topicID string,
	priorAssistantText string,
) []preparedSteerItem {
	cands, err := e.store.ListQueuedTopicChatInbox(ts.ch.ID, topicID)
	if err != nil || len(cands) == 0 {
		return nil
	}
	var items []preparedSteerItem
	for _, ev := range cands {
		var payload map[string]any
		_ = json.Unmarshal([]byte(ev.PayloadJSON), &payload)
		if !isInboxEventEligibleForSteer(ev, payload, ts) {
			continue
		}
		assistantSnap := ""
		if len(items) == 0 {
			assistantSnap = priorAssistantText
		}
		items = append(items, e.prepareSteerItem(ctx, ts, ev, payload, len(items)+1, assistantSnap))
	}
	return items
}

func (e *Engine) applyCommittedSteerItems(
	ts *turnExecState,
	topicID string,
	items []preparedSteerItem,
	claimedSet map[int64]bool,
) (steeredCnt int, lastPreview string, msgIDs []int64) {
	for _, it := range items {
		if !claimedSet[it.ev.ID] {
			continue
		}
		steeredCnt++
		ts.msgs = append(ts.msgs, buildSteeredUserChatMessage(it.renderedTxt, it.imgParts))
		if it.preview != "" {
			lastPreview = it.preview
			e.appendSteerProgressNote(ts, it.preview)
		}
		if it.msgID > 0 {
			ts.opts.ReplyToID = it.msgID
			msgIDs = append(msgIDs, it.msgID)
		}
		if it.source == "discord" && it.externalID != "" {
			ts.opts.ReplyToExternalID = it.externalID
		}
		e.publishEvent(StreamEvent{
			Type:      "inbox_updated",
			ChannelID: ts.ch.ID,
			TopicID:   topicID,
			Data:      map[string]any{"id": it.ev.ID, "status": "done"},
		})
	}
	return steeredCnt, lastPreview, msgIDs
}

func buildSteeredUserChatMessage(renderedTxt string, imgParts []ContentPart) ChatMessage {
	promptText := formatSteeredUserPrompt(renderedTxt)
	if len(imgParts) == 0 {
		return ChatMessage{Role: "user", Content: promptText}
	}
	parts := make([]ContentPart, 0, 1+len(imgParts))
	parts = append(parts, ContentPart{Type: "text", Text: promptText})
	parts = append(parts, imgParts...)
	return ChatMessage{Role: "user", Content: parts}
}

func (e *Engine) appendSteerProgressNote(ts *turnExecState, preview string) {
	if len(ts.notes) >= maxTurnNotesTracked {
		return
	}
	steerNote := truncateText("Steered: "+preview, maxTurnNoteBytes)
	ts.notes = append(ts.notes, steerNote)
	e.updateActiveRun(ts.activeKey, func(r *ActiveRun) {
		r.Notes = append(r.Notes, steerNote)
	})
}

func (e *Engine) drainTopicSteerMessages(ctx context.Context, ts *turnExecState, roundNum int, priorAssistantText string) bool {
	if e == nil || e.store == nil || ts == nil || ctx.Err() != nil {
		return false
	}
	topicID := strings.TrimSpace(ts.opts.TopicID)
	if ts.ch.ID == "events" || topicID == "" || ts.opts.UntrustedEvent {
		return false
	}
	items := e.collectEligibleSteerItems(ctx, ts, topicID, priorAssistantText)
	if len(items) == 0 {
		return false
	}
	commits := make([]TopicSteerCommit, len(items))
	for i, it := range items {
		commits[i] = it.commit
	}
	runID := ""
	note := "steered into active run"
	if ts.run != nil {
		runID = ts.run.ID
		note = "steered into run " + runID
	}
	claimedIDs, err := e.store.CommitTopicSteerInbox(runID, roundNum, commits, note)
	if err != nil {
		e.warnErr("commit topic steer inbox failed", err, "channel_id", ts.ch.ID, "topic_id", topicID)
		return false
	}
	if len(claimedIDs) == 0 {
		return false
	}
	claimedSet := make(map[int64]bool, len(claimedIDs))
	for _, id := range claimedIDs {
		claimedSet[id] = true
	}
	if strings.TrimSpace(priorAssistantText) != "" {
		ts.notes = e.recordTurnRoundBoundary(ts.ch.ID, topicID, ts.activeKey, ts.opts.EventID, roundNum, priorAssistantText, ts.notes, ts.opts.Visibility == WorkerVisibilitySilent)
		ts.msgs = append(ts.msgs, ChatMessage{Role: "assistant", Content: priorAssistantText})
	}
	steeredCnt, lastPreview, msgIDs := e.applyCommittedSteerItems(ts, topicID, items, claimedSet)
	if steeredCnt == 0 {
		return false
	}
	if ts.run != nil {
		ts.run.Round = max(ts.run.Round, roundNum)
		if strings.TrimSpace(priorAssistantText) != "" {
			e.saveRunState(ts.run, RunStatusRunning, ts.model, topicID, ts.run.Round, ts.totalUsage, ts.notes, ts.reasoning.String(), ts.widgets, ts.lastUIToolRoundText, ts.topicResolved)
		}
	}
	e.publishEvent(StreamEvent{
		Type:      "run.steered",
		RunID:     e.activeRunID(ts.activeKey, ts.opts.EventID),
		ChannelID: ts.ch.ID,
		TopicID:   topicID,
		Data: map[string]any{
			"topic_id":    topicID,
			"round":       roundNum,
			"count":       steeredCnt,
			"preview":     lastPreview,
			"message_ids": msgIDs,
		},
	})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ts.ch.ID, TopicID: topicID})
	return true
}
