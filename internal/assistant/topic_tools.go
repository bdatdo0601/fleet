package assistant

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type topicReassignedError struct {
	FromTopicID string
	ToTopicID   string
	ToChannelID string
	Reason      string
}

func (e *topicReassignedError) Error() string {
	return fmt.Sprintf("reassigned request to #%s (%s): %s", e.ToChannelID, e.ToTopicID, e.Reason)
}

func (e *Engine) buildTurnTopicContextLine(ch Channel, topicID string) string {
	if e == nil || e.store == nil || ch.ID == "events" {
		return ""
	}
	var lines []string
	if cleanTop := strings.TrimSpace(topicID); cleanTop != "" {
		if cur, err := e.store.GetTopic(cleanTop); err == nil && cur != nil {
			msgCount, _ := e.store.CountTopicDialogMessages(cur.ChannelID, cur.ID)
			lines = append(lines, fmt.Sprintf(
				`[Current topic: $%s (id=%s, channel=#%s, title=%q, messages=%d)]`,
				cur.Slug, cur.ID, cur.ChannelID, cur.Title, msgCount,
			))
		}
	}
	allOpen, err := e.store.ListOngoingTopicsAllChannels(30)
	if err == nil && len(allOpen) > 0 {
		byCh := make(map[string]int)
		needsByCh := make(map[string]int)
		var chOrder []string
		totalSiblings := 0
		for _, t := range allOpen {
			if t.ID == topicID {
				continue
			}
			totalSiblings++
			if _, seen := byCh[t.ChannelID]; !seen {
				chOrder = append(chOrder, t.ChannelID)
			}
			byCh[t.ChannelID]++
			if t.NeedsUser {
				needsByCh[t.ChannelID]++
			}
		}
		if totalSiblings > 0 {
			var parts []string
			for _, c := range chOrder {
				if n := needsByCh[c]; n > 0 {
					parts = append(parts, fmt.Sprintf("#%s: %d (%d needs_user)", c, byCh[c], n))
				} else {
					parts = append(parts, fmt.Sprintf("#%s: %d", c, byCh[c]))
				}
			}
			lines = append(lines, fmt.Sprintf(
				`[Open topic board: %d other open (%s) — Use topic_list/topic_read to inspect across channels, topic_reassign if misrouted, or topic_merge to consolidate.]`,
				totalSiblings, strings.Join(parts, ", "),
			))
		}
	}
	return strings.Join(lines, "\n")
}

func (e *Engine) dispatchTopicTool(ctx context.Context, name string, args map[string]any, tctx *toolExecContext) (any, error) {
	switch name {
	case "topic_list":
		return e.execTopicListTool(args)
	case "topic_read":
		return e.execTopicReadTool(args, tctx)
	case "topic_merge":
		return e.execTopicMergeTool(ctx, args, tctx)
	case "topic_reassign":
		return e.execTopicReassignTool(args, tctx)
	case "topic_update":
		return e.execTopicUpdateTool(ctx, args, tctx)
	case "topic_resolve":
		return e.execTopicResolveTool(ctx, args, tctx)
	default:
		return nil, newErr(fmt.Sprintf("unknown topic tool %q", name), 400)
	}
}

func (e *Engine) execTopicListTool(args map[string]any) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	chFilter := cmp.Or(strings.ToLower(strings.TrimSpace(strArg(args, "channel"))), "all")
	statusFilter := cmp.Or(strings.ToLower(strings.TrimSpace(strArg(args, "status"))), TopicStatusOngoing)
	includeArchived := statusFilter != TopicStatusOngoing
	_, hasNeedsUser := args["needs_user"]
	wantNeedsUser := boolArg(args, "needs_user")
	query := strings.ToLower(strings.TrimSpace(strArg(args, "query")))
	limit := min(max(intArg(args, "limit", 25), 1), 50)

	var views []TopicView
	var err error
	if chFilter == "all" || chFilter == "*" {
		views, err = e.ListAllTopics(includeArchived)
	} else {
		views, err = e.ListChannelTopics(chFilter, includeArchived)
	}
	if err != nil {
		return nil, err
	}

	items := make([]map[string]any, 0, min(len(views), limit))
	for _, tv := range views {
		if statusFilter != "all" && tv.Status != statusFilter {
			continue
		}
		if hasNeedsUser && tv.NeedsUser != wantNeedsUser {
			continue
		}
		if query != "" {
			hay := strings.ToLower(tv.Title + " " + tv.Slug + " " + tv.Summary + " " + tv.ChannelID + " " + tv.LastPreview)
			if !strings.Contains(hay, query) {
				continue
			}
		}
		items = append(items, map[string]any{
			"id":                tv.ID,
			"channel_id":        tv.ChannelID,
			"slug":              tv.Slug,
			"title":             tv.Title,
			"status":            tv.Status,
			"attention_state":   tv.AttentionState,
			"needs_user":        tv.NeedsUser,
			"pinned":            tv.Pinned,
			"summary":           truncateText(tv.Summary, 160),
			"last_preview":      truncateText(tv.LastPreview, 160),
			"message_count":     tv.MessageCount,
			"pending_approvals": tv.PendingApprovals,
			"active_sessions":   tv.ActiveSessions,
			"updated_at":        tv.UpdatedAt,
		})
		if len(items) >= limit {
			break
		}
	}
	return map[string]any{"count": len(items), "topics": items}, nil
}

func (e *Engine) execTopicReadTool(args map[string]any, tctx *toolExecContext) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	ref := strings.TrimSpace(strArg(args, "topic_id"))
	if ref == "" && tctx != nil {
		ref = strings.TrimSpace(tctx.TopicID)
	}
	if ref == "" {
		return nil, newErr("topic_id is required", 400)
	}
	top, err := e.store.FindTopicByRefAnyChannel(ref)
	if err != nil {
		return nil, err
	}
	limit := min(max(intArg(args, "limit", 12), 1), 30)
	msgs, err := e.store.ListMessagesByTopic(top.ChannelID, top.ID, limit)
	if err != nil {
		return nil, err
	}
	formattedMsgs := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		formattedMsgs = append(formattedMsgs, map[string]any{
			"id":         m.ID,
			"role":       m.Role,
			"source":     m.Source,
			"content":    truncateText(m.Content, 500),
			"created_at": m.CreatedAt,
		})
	}
	bindings, _ := e.store.ListTopicBindings(top.ID)
	pending := e.store.PendingApprovalsByTopic(top.ChannelID)
	timers := e.store.ActiveTimersByTopic(top.ChannelID)
	return map[string]any{
		"topic":             top,
		"messages":          formattedMsgs,
		"bindings":          bindings,
		"pending_approvals": pending[top.ID],
		"active_timers":     timers[top.ID],
	}, nil
}

func (e *Engine) snapshotAbsorbedTopic(src Topic) map[string]any {
	msgs, _ := e.store.ListMessagesByTopic(src.ChannelID, src.ID, 6)
	var recent []map[string]any
	for _, m := range msgs {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		recent = append(recent, map[string]any{
			"role":       m.Role,
			"content":    truncateText(m.Content, 300),
			"created_at": m.CreatedAt,
		})
	}
	if len(recent) > 4 {
		recent = recent[len(recent)-4:]
	}
	bindings, _ := e.store.ListTopicBindings(src.ID)
	return map[string]any{
		"topic_id":        src.ID,
		"channel_id":      src.ChannelID,
		"slug":            src.Slug,
		"title":           src.Title,
		"active_sessions": src.ActiveSessions,
		"bindings":        bindings,
		"recent_messages": recent,
	}
}

func (e *Engine) execTopicMergeTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	if tctx != nil && tctx.UntrustedEvent {
		return nil, newErr("topic_merge is disabled during untrusted external event turns", 403)
	}
	rawSources := strSliceArg(args, "source_topic_ids")
	if len(rawSources) == 0 {
		return nil, newErr("source_topic_ids must contain at least one topic id or slug", 400)
	}
	targetRef := strings.TrimSpace(strArg(args, "target_topic_id"))
	if targetRef == "" && tctx != nil {
		targetRef = strings.TrimSpace(tctx.TopicID)
	}
	if targetRef == "" {
		return nil, newErr("target_topic_id is required when no active topic is bound", 400)
	}
	dst, err := e.store.FindTopicByRefAnyChannel(targetRef)
	if err != nil {
		return nil, err
	}

	seen := map[string]bool{dst.ID: true}
	var srcIDs []string
	var absorbed []map[string]any
	for _, ref := range rawSources {
		src, sErr := e.store.FindTopicByRefAnyChannel(ref)
		if sErr != nil {
			return nil, sErr
		}
		if seen[src.ID] {
			continue
		}
		seen[src.ID] = true
		srcIDs = append(srcIDs, src.ID)
		absorbed = append(absorbed, e.snapshotAbsorbedTopic(*src))
	}
	if len(srcIDs) == 0 {
		return nil, newErr("source_topic_ids contained no distinct topics from target_topic_id", 400)
	}

	merged, _, err := e.MergeTopicsBatch(ctx, srcIDs, dst.ID, strArg(args, "title"))
	if err != nil {
		return nil, err
	}
	if tctx != nil && tctx.ReboundTopic != nil {
		if slices.Contains(srcIDs, tctx.TopicID) || (tctx.TopicID == merged.ID && tctx.ChannelID != merged.ChannelID) {
			cp := merged
			*tctx.ReboundTopic = &cp
		}
	}
	return map[string]any{
		"topic":        merged,
		"merged_count": len(absorbed),
		"absorbed":     absorbed,
		"reason":       strings.TrimSpace(strArg(args, "reason")),
	}, nil
}

func buildReassignedInboxPayload(src map[string]any, msgID int64, reassignCount int, fromTopicID, reason string) map[string]any {
	next := make(map[string]any)
	for _, key := range []string{"message_id", "reply_to_id", "content", "prompt", "file_ids", "auto_approve", "sandbox_mode", "source", "external_id", "client_context"} {
		if v, ok := src[key]; ok {
			next[key] = v
		}
	}
	if msgID > 0 {
		next["message_id"] = msgID
	}
	next["reassign_count"] = reassignCount
	next["reassigned_from"] = fromTopicID
	next["reassign_reason"] = reason
	if next["content"] == nil && next["prompt"] == nil {
		next["content"] = ""
	}
	return next
}

func (e *Engine) resolveReassignDestination(args map[string]any, tctx *toolExecContext, msgContent string) (Topic, error) {
	if boolArg(args, "new_topic") {
		targetCh := normalizeChannelIDValue(cmp.Or(strArg(args, "channel_id"), tctx.ChannelID, "general"))
		if targetCh == "" || targetCh == "events" {
			return Topic{}, newErr("target channel_id must be a writable channel", 400)
		}
		ch, err := e.store.GetChannel(targetCh)
		if err != nil {
			return Topic{}, err
		}
		title := strings.TrimSpace(strArg(args, "title"))
		if title == "" {
			title = makeInitialTopicTitle(msgContent, e.Config().Models.Aliases)
		}
		return e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        title,
			Summary:      truncateText(msgContent, 160),
			Status:       TopicStatusOngoing,
			TitleRefined: strings.TrimSpace(strArg(args, "title")) != "",
			TitleLocked:  strings.TrimSpace(strArg(args, "title")) != "",
		})
	}
	ref := strings.TrimSpace(strArg(args, "target_topic_id"))
	if ref == "" {
		return Topic{}, newErr("target_topic_id or new_topic=true is required", 400)
	}
	got, err := e.store.FindTopicByRefAnyChannel(ref)
	if err != nil {
		return Topic{}, err
	}
	if got.Status != TopicStatusOngoing {
		return Topic{}, newErr(fmt.Sprintf("target topic %q is %s; cannot reassign into a closed topic", got.ID, got.Status), 409)
	}
	return *got, nil
}

func (e *Engine) execTopicReassignTool(args map[string]any, tctx *toolExecContext) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	if tctx == nil {
		return nil, newErr("tool execution context unavailable", 400)
	}
	if tctx.UntrustedEvent {
		return nil, newErr("topic_reassign is disabled during untrusted external event turns", 403)
	}
	if tctx.Source != "chat" || tctx.UserMessageID <= 0 {
		return nil, newErr("topic_reassign is only available on interactive chat user messages", 400)
	}
	if tctx.ReassignCount >= 1 {
		return nil, newErr("this user message was already reassigned once; answer directly or ask the user", 400)
	}
	if tctx.HasSideEffects != nil && tctx.HasSideEffects.Load() {
		return nil, newErr("cannot reassign topic after side-effecting tools have already executed in this turn", 409)
	}
	reason := cmp.Or(strings.TrimSpace(strArg(args, "reason")), "misrouted topic")
	msg, err := e.store.GetMessageByID(tctx.UserMessageID)
	if err != nil {
		return nil, err
	}
	dest, err := e.resolveReassignDestination(args, tctx, msg.Content)
	if err != nil {
		return nil, err
	}
	if dest.ID == tctx.TopicID {
		return nil, newErr("request is already in the target topic", 400)
	}

	if err := e.store.MoveMessageToTopic(msg.ID, dest.ID); err != nil {
		return nil, err
	}
	if tctx.TopicID != "" {
		_, _ = e.store.DeleteEmptyTopic(tctx.TopicID)
	}
	_ = e.store.TouchTopic(dest.ID, "")

	srcPayload := maps.Clone(tctx.InboxPayload)
	if srcPayload == nil {
		srcPayload = map[string]any{"content": msg.Content}
	}
	nextPayload := buildReassignedInboxPayload(srcPayload, msg.ID, tctx.ReassignCount+1, tctx.TopicID, reason)
	dedupe := fmt.Sprintf("reassign:%d:%s", msg.ID, dest.ID)
	if _, _, qErr := e.store.EnqueueInboxTopic(dest.ChannelID, dest.ID, "chat", dedupe, nextPayload, ""); qErr != nil {
		return nil, qErr
	}

	e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: dest.ChannelID, TopicID: dest.ID, Data: map[string]any{"id": msg.ID, "topic_id": dest.ID}})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: dest.ChannelID, TopicID: dest.ID, Data: dest})
	if dest.ChannelID != tctx.ChannelID {
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: tctx.ChannelID, TopicID: tctx.TopicID})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: tctx.ChannelID, TopicID: tctx.TopicID})
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: dest.ChannelID, TopicID: dest.ID})
	}
	e.appendSystemChannelNotice("events", "topic_op:reassign", fmt.Sprintf("[INFO] `topic.reassigned` — msg #%d rerouted to #%s `$%s` (%s): %s", msg.ID, dest.ChannelID, dest.Slug, dest.Title, reason))
	e.notify()

	return nil, &topicReassignedError{
		FromTopicID: tctx.TopicID,
		ToTopicID:   dest.ID,
		ToChannelID: dest.ChannelID,
		Reason:      reason,
	}
}

func (e *Engine) execTopicUpdateTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	if tctx != nil && tctx.UntrustedEvent {
		return nil, newErr("topic_update is disabled during untrusted external event turns", 403)
	}
	ref := strings.TrimSpace(strArg(args, "topic_id"))
	if ref == "" && tctx != nil {
		ref = strings.TrimSpace(tctx.TopicID)
	}
	if ref == "" {
		return nil, newErr("topic_id is required when no active topic is bound", 400)
	}
	target, err := e.store.FindTopicByRefAnyChannel(ref)
	if err != nil {
		return nil, err
	}
	cur := *target
	if rawCh := strings.TrimSpace(strArg(args, "channel_id")); rawCh != "" {
		targetCh := normalizeChannelIDValue(rawCh)
		if targetCh != cur.ChannelID {
			moved, mErr := e.MoveTopicToChannel(ctx, cur.ID, targetCh)
			if mErr != nil {
				return nil, mErr
			}
			cur = moved
		}
	}
	var patch TopicPatch
	hasPatch := false
	if title := strings.TrimSpace(strArg(args, "title")); title != "" {
		locked := true
		patch.Title = &title
		patch.TitleLocked = &locked
		hasPatch = true
	}
	if _, hasPinned := args["pinned"]; hasPinned {
		p := boolArg(args, "pinned")
		patch.Pinned = &p
		hasPatch = true
	}
	if hasPatch {
		updated, uErr := e.UpdateChannelTopic(ctx, cur.ID, patch)
		if uErr != nil {
			return nil, uErr
		}
		cur = updated
	}
	if tctx != nil && tctx.ReboundTopic != nil && cur.ID == tctx.TopicID && cur.ChannelID != tctx.ChannelID {
		cp := cur
		*tctx.ReboundTopic = &cp
	}
	return map[string]any{"topic": cur}, nil
}

func (e *Engine) execTopicResolveTool(ctx context.Context, args map[string]any, tctx *toolExecContext) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", 503)
	}
	var activeTopicID string
	var resolvedPtr *bool
	if tctx != nil {
		activeTopicID = strings.TrimSpace(tctx.TopicID)
		resolvedPtr = tctx.TopicResolved
	}
	status := strings.ToLower(strings.TrimSpace(strArg(args, "status")))
	if status == "" {
		status = TopicStatusDone
	}
	if status != TopicStatusDone && status != TopicStatusArchived && status != TopicStatusOngoing {
		return nil, newErr("status must be done, archived, or ongoing", 400)
	}
	reason := strings.TrimSpace(strArg(args, "reason"))

	refs := strSliceArg(args, "topic_ids")
	if single := strings.TrimSpace(strArg(args, "topic_id")); single != "" {
		refs = append(refs, single)
	}
	if len(refs) == 0 {
		if activeTopicID == "" {
			return nil, newErr("topic_id or topic_ids is required when no active topic is bound", 400)
		}
		refs = []string{activeTopicID}
	}

	seen := make(map[string]bool, len(refs))
	results := make([]map[string]any, 0, len(refs))
	for _, ref := range refs {
		top, err := e.store.FindTopicByRefAnyChannel(ref)
		if err != nil {
			return nil, err
		}
		if seen[top.ID] {
			continue
		}
		seen[top.ID] = true
		patch := TopicPatch{Status: &status}
		if status == TopicStatusOngoing {
			needsUser := false
			if _, has := args["needs_user"]; has {
				needsUser = boolArg(args, "needs_user")
			}
			patch.NeedsUser = &needsUser
		}
		updated, uErr := e.UpdateChannelTopic(ctx, top.ID, patch)
		if uErr != nil {
			return nil, uErr
		}
		if updated.ID == activeTopicID && resolvedPtr != nil && (updated.Status != TopicStatusOngoing || !updated.NeedsUser) {
			*resolvedPtr = true
		}
		results = append(results, map[string]any{
			"topic_id":   updated.ID,
			"channel_id": updated.ChannelID,
			"slug":       updated.Slug,
			"status":     updated.Status,
			"needs_user": updated.NeedsUser,
		})
	}
	if len(results) == 1 {
		out := maps.Clone(results[0])
		out["reason"] = reason
		return out, nil
	}
	return map[string]any{
		"resolved_count": len(results),
		"topics":         results,
		"reason":         reason,
	}, nil
}
