package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

func mergeTopicRefIDs(existing, autoRefs []string) []string {
	if len(autoRefs) == 0 {
		return existing
	}
	seen := make(map[string]struct{}, len(existing)+len(autoRefs))
	out := make([]string, 0, min(3, len(existing)+len(autoRefs)))
	for _, id := range existing {
		if id != "" {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				out = append(out, id)
			}
		}
	}
	for _, id := range autoRefs {
		if len(out) >= 3 {
			break
		}
		if id != "" {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				out = append(out, id)
			}
		}
	}
	return out
}

func (e *Engine) resolveChatOrNonChatTopic(
	ctx context.Context,
	cfg Config,
	ch Channel,
	ev InboxEvent,
	payload map[string]any,
	userText string,
	msgID int64,
) (resolvedID, resolvedTitle string, split bool) {
	if ev.Source != "chat" {
		if userText == "" {
			return "", "", false
		}
		rawTitle := strings.TrimSpace(strArg(payload, "topic_title"))
		if rawTitle == "" {
			rawTitle = fmt.Sprintf("[%s] %s", ev.Source, stripUntrustedEventFence(userText))
		}
		rawSummary := strings.TrimSpace(strArg(payload, "topic_summary"))
		if rawSummary == "" {
			rawSummary = stripUntrustedEventFence(userText)
		}
		title := makeInitialTopicTitle(rawTitle, cfg.Models.Aliases)
		if created, err := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        title,
			Summary:      truncateText(rawSummary, 160),
			Status:       TopicStatusOngoing,
		}); err == nil {
			return created.ID, created.Title, false
		}
		return "", "", false
	}

	ongoing, _ := e.store.ListTopics(ch.ID, ch.ContextEpoch, false)
	_, _, cleanText := parseTurnDirectives(userText, cfg.Models.Aliases)
	replyToID := int64Arg(payload, "reply_to_id")
	if splitReq, _ := payload["split_compound"].(bool); splitReq && msgID > 0 {
		briefingItems := e.loadBriefingDigestCandidates(ch, replyToID)
		if (replyToID == 0 || len(briefingItems) > 0) && e.dispatchCompoundSplit(ctx, cfg, ch, ev, payload, userText, msgID, ongoing, briefingItems) {
			return "", "", true
		}
	}
	if briefingID := strArg(payload, "briefing_digest_id"); briefingID != "" {
		briefingItems := e.loadBriefingDigestCandidates(ch, replyToID)
		if created, ok := e.createTopicForMatchedBriefing(ch, cfg, ev, userText, cleanText, briefingItems, briefingID, payload); ok {
			return created.ID, created.Title, false
		}
	}
	candidates := sortTopicsByUpdatedDesc(ongoing)
	if len(candidates) > 0 && !candidates[0].Incognito {
		if ts, ok := parseMessageTime(candidates[0].UpdatedAt); ok && time.Since(ts) <= 10*time.Minute {
			resolvedID = candidates[0].ID
			resolvedTitle = candidates[0].Title
			e.warnErr("touch resolved topic failed", e.store.TouchTopic(resolvedID, truncateText(cleanText, 160)), "topic_id", resolvedID)
			return resolvedID, resolvedTitle, false
		}
	}
	if created, err := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        makeInitialTopicTitle(userText, cfg.Models.Aliases),
		Summary:      truncateText(cleanText, 160),
		Model:        sanitizeChatModelOverride(ev.ModelOverride, cfg.Models.Aliases),
		Status:       TopicStatusOngoing,
	}); err == nil {
		return created.ID, created.Title, false
	}
	return "", "", false
}

func (e *Engine) resolveTurnTopicAndLock(ctx context.Context, cfg Config, ch Channel, ev InboxEvent, payload map[string]any, userText string, msgID int64) (string, error) {
	topicID := strings.TrimSpace(ev.TopicID)
	if ch.ID == "events" || topicID != "" {
		return topicID, nil
	}
	resolvedID, resolvedTitle, split := e.resolveChatOrNonChatTopic(ctx, cfg, ch, ev, payload, userText, msgID)
	if split {
		return "", errSplitDispatched
	}
	if resolvedID == "" {
		return "", nil
	}
	if ev.Source == "chat" {
		e.clearTopicNeedsUser(resolvedID)
	}
	if msgID > 0 {
		e.warnErr("set message topic failed", e.store.SetMessageTopic(msgID, resolvedID), "message_id", msgID, "topic_id", resolvedID)
	}
	newKey := runKey(ch.ID, resolvedID)
	var requeuedRun ActiveRun
	var updatedRun ActiveRun
	var hasUpdatedRun bool
	e.runMu.Lock()
	if existing, busy := e.activeRuns[newKey]; busy && existing.EventID != ev.ID {
		if cur, hasCh := e.activeRuns[ch.ID]; hasCh && cur.EventID == ev.ID {
			requeuedRun = cloneActiveRun(cur.ActiveRun)
			delete(e.activeRuns, ch.ID)
		}
		e.runMu.Unlock()
		e.warnErr("requeue inbox with topic failed", e.store.RequeueInboxWithTopic(ev.ID, resolvedID), "event_id", ev.ID, "topic_id", resolvedID)
		e.publishEvent(StreamEvent{
			Type:      "run.ended",
			RunID:     cmp.Or(requeuedRun.RunID, runIDOfEvent(ev.ID)),
			ChannelID: ch.ID,
			TopicID:   requeuedRun.TopicID,
			Data:      map[string]any{"status": "requeued", "event_id": ev.ID},
		})
		if msgID > 0 {
			e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: ch.ID, TopicID: resolvedID, Data: map[string]any{"id": msgID, "topic_id": resolvedID}})
		}
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: resolvedID})
		return "", errRequeuedForBusyTopic
	}
	if cur, hasCh := e.activeRuns[ch.ID]; hasCh && cur.EventID == ev.ID {
		delete(e.activeRuns, ch.ID)
		cur.TopicID = resolvedID
		cur.TopicTitle = resolvedTitle
		e.activeRuns[newKey] = cur
		updatedRun = cloneActiveRun(cur.ActiveRun)
		hasUpdatedRun = true
	}
	e.runMu.Unlock()
	e.warnErr("set inbox topic failed", e.store.SetInboxTopic(ev.ID, resolvedID), "event_id", ev.ID, "topic_id", resolvedID)
	if hasUpdatedRun {
		e.publishEvent(StreamEvent{
			Type:      "run.updated",
			RunID:     cmp.Or(updatedRun.RunID, runIDOfEvent(ev.ID)),
			ChannelID: ch.ID,
			TopicID:   resolvedID,
			Data:      updatedRun,
		})
	}
	if msgID > 0 {
		e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: ch.ID, TopicID: resolvedID, Data: map[string]any{"id": msgID, "topic_id": resolvedID}})
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: resolvedID})
	e.notify()
	return resolvedID, nil
}

func (e *Engine) appendNonChatInboxMessage(ch Channel, topicID, source, userText string, inboxID int64) int64 {
	if source == "chat" || userText == "" {
		return 0
	}
	extID := ""
	if inboxID > 0 {
		extID = fmt.Sprintf("inbox:%d", inboxID)
		if existing, err := e.store.FindMessageByExternalID(source, extID); err == nil && existing != nil && existing.ID > 0 {
			return existing.ID
		}
	}
	appended, _ := e.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      topicID,
		Role:         "user",
		Content:      fmt.Sprintf("[%s] %s", source, userText),
		Source:       source,
		ExternalID:   extID,
	})
	if appended.ID > 0 {
		e.publishEvent(StreamEvent{Type: "message.created", ChannelID: ch.ID, TopicID: topicID, Data: appended})
	}
	return appended.ID
}

func int64Arg(args map[string]any, key string) int64 {
	if raw, ok := args[key].(float64); ok && raw > 0 {
		return int64(raw)
	}
	return 0
}

func (e *Engine) acquireLocalCompute(ctx context.Context) (func(), error) {
	if e.localSem == nil {
		return func() {}, nil
	}
	select {
	case e.localSem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() { <-e.localSem })
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) getTranscriber() AudioTranscriber {
	e.cfgMu.RLock()
	tr := e.transcriber
	e.cfgMu.RUnlock()
	if tr != nil {
		return tr
	}
	return NewLocalWhisperTranscriber()
}

func extractFileIDsFromPayload(payload map[string]any) []string {
	return extractFileIDsFromPayloadKey(payload, "file_ids")
}

func extractFileIDsFromPayloadKey(payload map[string]any, key string) []string {
	raw, ok := payload[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

func (e *Engine) autoTranscribeAttachments(ctx context.Context, cfg Config, ch Channel, payload map[string]any, userText string) string {
	tcfg := normalizeTranscribeConfig(cfg.Transcribe)
	if !tcfg.Enabled || (tcfg.AutoTranscribe != nil && !*tcfg.AutoTranscribe) {
		return userText
	}
	fileIDs := extractFileIDsFromPayload(payload)
	if len(fileIDs) == 0 {
		return userText
	}
	tr := e.getTranscriber()
	var sections []string
	for _, id := range fileIDs {
		f, err := e.store.GetFile(id)
		if err != nil || f == nil || !IsAudioFile(f.Name, f.MimeType) {
			continue
		}
		release, acqErr := e.acquireLocalCompute(ctx)
		if acqErr != nil {
			sections = append(sections, fmt.Sprintf("[Audio transcription unavailable for %s: %v]", f.Name, acqErr))
			continue
		}
		text, tErr := e.transcribeWithTelemetry(ctx, tr, tcfg, f.StoragePath, "transcribe.attachment")
		release()
		if tErr != nil {
			sections = append(sections, fmt.Sprintf("[Audio transcription unavailable for %s: %v]", f.Name, tErr))
			continue
		}
		if strings.TrimSpace(text) == "" {
			sections = append(sections, fmt.Sprintf("[Voice transcript (%s): (empty/silence)]", f.Name))
			continue
		}
		sections = append(sections, fmt.Sprintf("[Voice transcript (%s)]:\n%s", f.Name, strings.TrimSpace(text)))
	}
	if len(sections) == 0 {
		return userText
	}
	joined := strings.Join(sections, "\n\n")
	updated := joined
	if trimmed := strings.TrimSpace(userText); trimmed != "" && trimmed != "Please inspect the attached file(s)." {
		updated = trimmed + "\n\n" + joined
	}
	if rawID, ok := payload["message_id"].(float64); ok && rawID > 0 {
		msgID := int64(rawID)
		if err := e.store.UpdateMessageContent(msgID, updated); err == nil {
			e.publishEvent(StreamEvent{
				Type:      "message.updated",
				ChannelID: ch.ID,
				Data: map[string]any{
					"id":         msgID,
					"channel_id": ch.ID,
					"content":    updated,
				},
			})
		}
	}
	return updated
}

func (e *Engine) loadTurnTail(ch Channel, source string, opts turnOptions, excludeMsgIDs map[int64]bool) ([]Message, bool, error) {
	if opts.Visibility == WorkerVisibilitySilent && strings.TrimSpace(opts.TopicID) == "" {
		return nil, false, nil
	}
	limit := 40
	if isBackgroundTurnSource(source) {
		limit = 12
	}
	tail, err := e.store.ListTopicContextMessages(ch.ID, ch.ContextEpoch, opts.TopicID, limit)
	if err != nil {
		return nil, false, err
	}
	if opts.RetryReplaceMsgID <= 0 && len(excludeMsgIDs) == 0 && opts.UserMessageID <= 0 {
		e.refreshBriefingSeedTailMessages(tail)
		return tail, false, nil
	}
	filtered := make([]Message, 0, len(tail))
	for _, m := range tail {
		if opts.RetryReplaceMsgID > 0 && m.ID >= opts.RetryReplaceMsgID {
			continue
		}
		if excludeMsgIDs[m.ID] {
			continue
		}
		if opts.UserMessageID > 0 && m.Role == "user" && m.ID > opts.UserMessageID {
			continue
		}
		filtered = append(filtered, m)
	}
	filtered, queuedBehindReply := reorderQueuedTailMessage(filtered, opts.UserMessageID)
	e.refreshBriefingSeedTailMessages(filtered)
	return filtered, queuedBehindReply, nil
}

func (e *Engine) refreshBriefingSeedTailMessages(msgs []Message) {
	if e == nil || e.store == nil || len(msgs) == 0 {
		return
	}
	cache := make(map[string]*BriefingItem)
	for i := range msgs {
		if !strings.EqualFold(strings.TrimSpace(msgs[i].Source), "briefing_seed") {
			continue
		}
		bid := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(msgs[i].ExternalID), "briefing:"))
		if idx := strings.IndexByte(bid, ':'); idx > 0 {
			bid = bid[:idx]
		}
		if bid == "" && strings.TrimSpace(msgs[i].TopicID) != "" {
			if links, err := e.store.ListLinkedBriefingsForTopics([]string{msgs[i].TopicID}); err == nil {
				if list := links[msgs[i].TopicID]; len(list) > 0 {
					bid = strings.TrimSpace(list[0].BriefingID)
				}
			}
		}
		if bid == "" {
			continue
		}
		live, seen := cache[bid]
		if !seen {
			if fetched, err := e.store.GetBriefingItem(bid); err == nil {
				live = fetched
			}
			cache[bid] = live
		}
		if live != nil {
			msgs[i].Content = buildBriefingSeedMessage(live)
		}
	}
}

func reorderQueuedTailMessage(msgs []Message, userMsgID int64) ([]Message, bool) {
	if userMsgID <= 0 {
		return msgs, false
	}
	targetIdx := -1
	for i := range msgs {
		if msgs[i].ID == userMsgID && msgs[i].Role == "user" {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return msgs, false
	}
	hasNewerAssistant := false
	for j := targetIdx + 1; j < len(msgs); j++ {
		if msgs[j].Role == "assistant" {
			hasNewerAssistant = true
			break
		}
	}
	if !hasNewerAssistant {
		return msgs, false
	}
	target := msgs[targetIdx]
	reordered := make([]Message, 0, len(msgs))
	reordered = append(reordered, msgs[:targetIdx]...)
	reordered = append(reordered, msgs[targetIdx+1:]...)
	reordered = append(reordered, target)
	return reordered, true
}

func appendBoundedText(cur, addition string, maxBytes int) string {
	if addition == "" {
		return cur
	}
	return truncateText(cur+addition, maxBytes)
}

func (e *Engine) resolveTurnGrantCounts(chID string, route turnRoute, opts turnOptions) (int, int) {
	grantForMeta := route.UsedGrant
	if grantForMeta == nil && opts.TrackGrant {
		grantForMeta = e.ActiveTopicFrontierGrant(chID, opts.TopicID)
	}
	if grantForMeta == nil {
		return 0, 0
	}
	return grantForMeta.TurnsUsed + 1, grantForMeta.MaxTurns
}

func appendContextLine(base, addition string) string {
	if addition == "" {
		return base
	}
	if base == "" {
		return addition
	}
	return base + "\n" + addition
}

func (e *Engine) buildTurnContextBlock(ch Channel, source string, opts turnOptions) string {
	clientCtxLine := appendContextLine(
		e.buildTurnClientContextLine(source, opts),
		e.buildTurnTopicContextLine(ch, opts.TopicID),
	)
	if opts.TopicID != "" && e.store != nil {
		if top, tErr := e.store.GetTopic(opts.TopicID); tErr == nil && top != nil {
			if top.ContinuedFromTopicID != "" {
				if pred, pErr := e.store.GetTopic(top.ContinuedFromTopicID); pErr == nil && pred != nil {
					predSummary := cmp.Or(strings.TrimSpace(pred.ClosingSummary), strings.TrimSpace(pred.Summary), pred.Title)
					clientCtxLine = appendContextLine(clientCtxLine, fmt.Sprintf(
						`[Continued from closed topic %q ($%s, closed %s): %s]`,
						pred.Title, pred.Slug, cmp.Or(pred.ClosedAt, pred.UpdatedAt), predSummary,
					))
				}
			}
			if len(top.ActiveSessions) > 0 {
				clientCtxLine = appendContextLine(clientCtxLine, "[Active Fleet sessions bound to this topic: "+strings.Join(top.ActiveSessions, ", ")+"]")
			}
		}
	}
	if opts.SandboxMode == "force" {
		clientCtxLine = appendContextLine(clientCtxLine, "[Sandbox mode: FORCE — use `sandbox_exec` / `sandbox_*` tools to analyze files, perform calculations, or verify outputs.]")
	}
	if opts.QueuedBehindReply {
		clientCtxLine = appendContextLine(clientCtxLine, "[Timing note: The user sent this message while your previous reply was still generating. Treat it as an adjustment or follow-up to that in-progress turn — NOT as confirmation or approval of any new question posed at the end of your previous reply.]")
	}
	return clientCtxLine
}

func (e *Engine) prepareTurnMessages(
	ctx context.Context,
	cfg Config,
	ch Channel,
	tail []Message,
	source, userText string,
	opts turnOptions,
) []ChatMessage {
	refContext := e.buildReferencedTopicsContext(ch, opts.ReferencedTopicIDs)
	refContext = appendBriefingSeedRefContext(refContext, e.store, opts.InboxPayload)
	clientCtxLine := e.buildTurnContextBlock(ch, source, opts)
	hasEphemeralUser := strings.TrimSpace(opts.EphemeralUserPrompt) != ""
	disableHostTools := opts.DisableHostTools || isBackgroundTurnSource(source)
	msgs := e.buildPromptMessagesForTurn(ctx, ch, tail, cfg.Models.Aliases, refContext, clientCtxLine, source, opts.ProactiveDecision, opts.SandboxMode, hasEphemeralUser, disableHostTools)
	if opts.RetryReplaceMsgID > 0 && (len(msgs) <= 1 || msgs[len(msgs)-1].Role != "user") && strings.TrimSpace(userText) != "" {
		retryTxt := userText
		if clientCtxLine != "" {
			retryTxt += "\n" + clientCtxLine
		}
		if !hasEphemeralUser {
			if memBlock := e.buildTurnMemoryBlock(ctx, userText); memBlock != "" {
				retryTxt += "\n" + memBlock
			}
		}
		msgs = append(msgs, ChatMessage{Role: "user", Content: retryTxt})
	}
	if hasEphemeralUser {
		ephem := opts.EphemeralUserPrompt
		if clientCtxLine != "" {
			ephem += "\n" + clientCtxLine
		}
		if memBlock := e.buildTurnMemoryBlock(ctx, opts.EphemeralUserPrompt); memBlock != "" {
			ephem += "\n" + memBlock
		}
		msgs = append(msgs, ChatMessage{Role: "user", Content: ephem})
	}
	if ar := opts.EphemeralToolResult; ar != nil {
		msgs = append(msgs,
			ChatMessage{
				Role: "assistant",
				ToolCalls: []ToolCall{{
					ID:   ar.CallID,
					Type: "function",
					Function: ToolCallFunction{
						Name:      ar.ToolName,
						Arguments: cmp.Or(ar.ArgsJSON, "{}"),
					},
				}},
			},
			ChatMessage{
				Role:       "tool",
				ToolCallID: ar.CallID,
				Content:    ar.Content,
			},
		)
	}
	return msgs
}
