package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

// CreateChannelTopic manually creates a new ongoing topic in channelID.
func (e *Engine) CreateChannelTopic(channelID, title, model string) (Topic, error) {
	return e.CreateChannelTopicWithOptions(channelID, title, model, false)
}

// CreateChannelTopicWithOptions creates a new ongoing topic with optional immutable incognito mode.
func (e *Engine) CreateChannelTopicWithOptions(channelID, title, model string, incognito bool) (Topic, error) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	if cleanCh == "events" {
		return Topic{}, newErr("#events is read-only and does not support topics", http.StatusBadRequest)
	}
	ch, err := e.store.GetChannel(cleanCh)
	if err != nil {
		return Topic{}, err
	}
	cleanTitle := cmp.Or(strings.TrimSpace(title), "New Topic")
	top, err := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        cleanTitle,
		Model:        sanitizeChatModelOverride(model, e.Config().Models.Aliases),
		Status:       TopicStatusOngoing,
		Incognito:    incognito,
		TitleRefined: strings.TrimSpace(title) != "",
		TitleLocked:  strings.TrimSpace(title) != "",
	})
	if err != nil {
		return Topic{}, err
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: top.ID, Data: top})
	return top, nil
}

// UpdateChannelTopic updates title, status (ongoing/archived/done), or pinned state of a topic.
// Transitioning to archived/done revokes any topic FrontierGrant and flushes topic-scoped Observer memory.
func (e *Engine) UpdateChannelTopic(ctx context.Context, topicID string, patch TopicPatch) (Topic, error) {
	return e.updateChannelTopicInternal(ctx, topicID, patch, "")
}

// ReopenChannelTopic explicitly transitions a closed (done/archived) topic back to ongoing.
func (e *Engine) ReopenChannelTopic(_ context.Context, topicID string) (Topic, error) {
	if e == nil || e.store == nil {
		return Topic{}, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	reopened, err := e.store.ReopenTopic(topicID)
	if err != nil {
		return Topic{}, err
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: reopened.ChannelID, TopicID: reopened.ID, Data: reopened})
	if activeBriefIDs, bErr := e.store.ListActiveBriefingIDsForTopic(reopened.ID); bErr == nil && len(activeBriefIDs) > 0 {
		for _, bid := range activeBriefIDs {
			_, _ = e.store.UpdateBriefingFromTriage(bid, BriefingUpdatePatch{
				ChannelID:  reopened.ChannelID,
				State:      BriefingStateInvestigating,
				LiveStatus: fmt.Sprintf("Reopened thread $%s", reopened.Slug),
			}, "", "")
		}
		e.publishEvent(StreamEvent{Type: "briefing_updated", ChannelID: reopened.ChannelID, TopicID: reopened.ID, Data: map[string]any{"action": "topic_reopened", "topic_id": reopened.ID}})
	}
	e.appendSystemChannelNotice("events", "topic_op:reopen", fmt.Sprintf("[INFO] `topic.reopened` — #%s `$%s` (%s)", reopened.ChannelID, reopened.Slug, reopened.Title))
	return reopened, nil
}

func (e *Engine) updateChannelTopicInternal(ctx context.Context, topicID string, patch TopicPatch, skipDiscordExternalID string) (Topic, error) {
	return e.updateChannelTopicWithSync(ctx, topicID, patch, skipDiscordExternalID, false, true)
}

func (e *Engine) updateChannelTopicWithSync(ctx context.Context, topicID string, patch TopicPatch, skipDiscordExternalID string, skipBriefingSync, allowCreateBriefing bool) (Topic, error) {
	before, err := e.store.GetTopic(topicID)
	if err != nil {
		return Topic{}, err
	}
	if patch.Title != nil && strings.TrimSpace(*patch.Title) != "" && patch.TitleLocked != nil && *patch.TitleLocked && patch.Slug == nil {
		derivedSlug := makeTopicSlugBase(*patch.Title)
		patch.Slug = &derivedSlug
	}
	updated, err := e.store.UpdateTopic(topicID, patch)
	if err != nil {
		return Topic{}, err
	}
	if before.Status == TopicStatusOngoing && updated.Status != TopicStatusOngoing {
		_ = e.store.DeleteTopicFrontierGrant(updated.ChannelID, updated.ID)
		_ = e.RevokeAuthGrant(updated.ChannelID, updated.ID, "", "topic_closed")
		if n, _ := e.store.DeleteTimersForTopic(updated.ID); n > 0 {
			e.publishEvent(StreamEvent{
				Type:      "timers_updated",
				ChannelID: updated.ChannelID,
				TopicID:   updated.ID,
				Data:      map[string]any{"action": "deleted", "topic_id": updated.ID},
			})
		}
		if cancelled, cErr := e.store.CancelPendingTopicApprovals(updated.ChannelID, updated.ID, "topic closed"); cErr == nil {
			e.cancelPendingApprovals(cancelled, "topic closed")
		}
		e.clearActiveMCPServers(updated.ChannelID, updated.ID)
		if len(updated.ActiveMCPServers) > 0 {
			empty := []string{}
			if cleared, cErr := e.store.UpdateTopic(updated.ID, TopicPatch{ActiveMCPServers: &empty}); cErr == nil {
				updated = cleared
			}
		}
		reason := "Topic resolved"
		if updated.Status == TopicStatusArchived {
			reason = "Topic archived"
		}
		e.ResolveOpenWidgetActionsForTopic(ctx, updated.ID, uidsl.WidgetActionStatusResolved, reason, "topic", skipDiscordExternalID)
		e.emitTopicBindingsClosed(updated.ID)
		e.DemoteTopicSessionsOnClose(ctx, updated.ID, allowCreateBriefing)
		if !skipBriefingSync {
			e.syncBriefingsOnTopicClosed(ctx, updated.ID, updated.Status)
		}
		e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: updated.ChannelID, TopicID: updated.ID})
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: updated.ChannelID, TopicID: updated.ID, Data: map[string]any{"reason": "topic_closed", "topic_id": updated.ID}})
		e.enqueueTopicExtractionAsync(updated.ChannelID, updated.ID, ExtractionTriggerTopicClose)
	} else if before.NeedsUser && !updated.NeedsUser {
		e.ResolveOpenWidgetActionsForTopic(ctx, updated.ID, uidsl.WidgetActionStatusResolved, "Resolved", "pipeline", skipDiscordExternalID)
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: updated.ChannelID, TopicID: updated.ID, Data: updated})
	return updated, nil
}

func (e *Engine) resolveTopiclessFastPathPair(msg *Message) (root, fastPathMsg *Message) {
	if msg == nil {
		return nil, nil
	}
	root = msg
	if msg.TopicID == "" && msg.Source == "fastpath" {
		fastPathMsg = msg
		if msg.ReplyToID > 0 {
			if parent, err := e.store.GetMessageByID(msg.ReplyToID); err == nil && parent != nil && parent.ChannelID == msg.ChannelID && parent.TopicID == "" {
				root = parent
			}
		}
		return root, fastPathMsg
	}
	if msg.TopicID == "" && msg.Role == "user" {
		if child, err := e.store.FindFastPathChildMessage(msg.ID); err == nil && child != nil && child.ChannelID == msg.ChannelID {
			fastPathMsg = child
		}
	}
	return root, fastPathMsg
}

func (e *Engine) attachDirectActionToTopic(dest Topic, fastPathMsg Message) {
	meta, ok := extractDirectActionMeta(fastPathMsg.Widgets)
	if !ok {
		return
	}
	e.bindTopicSession(dest.ID, meta.SessionID, meta.WatchTarget)
	if meta.WatchOnEscalate && meta.WatchTarget != "" && e.deps != nil {
		e.registerSpawnTopicWatch(e.Config(), dest.ChannelID, dest.ID, meta.WatchTarget)
	}
}

func distinctPositiveMessageIDs(ids ...int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// ReassignMessageTopic moves a message (and its linked reply) to targetTopicID (same or cross-channel), or splits it into a brand-new topic.
func (e *Engine) ReassignMessageTopic(msgID int64, targetTopicID string, split bool) (Topic, error) {
	msg, err := e.store.GetMessageByID(msgID)
	if err != nil {
		return Topic{}, err
	}
	ch, err := e.store.GetChannel(msg.ChannelID)
	if err != nil {
		return Topic{}, err
	}
	root, fastPathMsg := e.resolveTopiclessFastPathPair(msg)
	var dest Topic
	if split || strings.TrimSpace(targetTopicID) == "" {
		created, cErr := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        makeInitialTopicTitle(root.Content, e.Config().Models.Aliases),
			Summary:      truncateText(root.Content, 160),
			Status:       TopicStatusOngoing,
		})
		if cErr != nil {
			return Topic{}, cErr
		}
		dest = created
	} else {
		got, gErr := e.store.GetTopic(targetTopicID)
		if gErr != nil {
			return Topic{}, gErr
		}
		if got.Status != TopicStatusOngoing {
			return Topic{}, newErr(fmt.Sprintf("target topic %q is %s; reopen it or create a new topic", got.ID, got.Status), http.StatusConflict)
		}
		_ = e.store.TouchTopic(got.ID, "")
		dest = *got
	}
	if err := e.store.MoveMessageToTopic(root.ID, dest.ID); err != nil {
		return Topic{}, err
	}
	var fpID int64
	if fastPathMsg != nil {
		fpID = fastPathMsg.ID
		if fastPathMsg.ID != root.ID && fastPathMsg.ReplyToID != root.ID {
			if err := e.store.SetMessageTopic(fastPathMsg.ID, dest.ID); err != nil {
				return Topic{}, err
			}
		}
		e.attachDirectActionToTopic(dest, *fastPathMsg)
		if refreshed, rErr := e.store.GetTopic(dest.ID); rErr == nil && refreshed != nil {
			dest = *refreshed
		}
	}
	for _, updatedID := range distinctPositiveMessageIDs(root.ID, msg.ID, fpID) {
		e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: dest.ChannelID, TopicID: dest.ID, Data: map[string]any{"id": updatedID, "topic_id": dest.ID}})
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: dest.ChannelID, TopicID: dest.ID, Data: dest})
	if dest.ChannelID != msg.ChannelID {
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: msg.ChannelID, TopicID: msg.TopicID})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: msg.ChannelID, TopicID: msg.TopicID})
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: dest.ChannelID, TopicID: dest.ID})
	}
	e.appendSystemChannelNotice("events", "topic_op:reassign", fmt.Sprintf("[INFO] `topic.reassigned` — msg #%d moved to #%s `$%s` (%s)", msg.ID, dest.ChannelID, dest.Slug, dest.Title))
	return dest, nil
}

// MoveTopicToChannel moves topicID (and all linked messages, runs, timers, notify jobs, and bindings) to targetChannelID.
func (e *Engine) MoveTopicToChannel(ctx context.Context, topicID, targetChannelID string) (Topic, error) {
	_ = ctx
	before, err := e.store.GetTopic(topicID)
	if err != nil {
		return Topic{}, err
	}
	targetCh := normalizeChannelIDValue(targetChannelID)
	if targetCh == "" || targetCh == "events" {
		return Topic{}, newErr("target channel_id must be a writable channel", http.StatusBadRequest)
	}
	if before.ChannelID == targetCh {
		return *before, nil
	}
	updated, err := e.store.MoveTopicChannel(before.ID, targetCh)
	if err != nil {
		return Topic{}, err
	}
	oldKey := runKey(before.ChannelID, before.ID)
	newKey := runKey(updated.ChannelID, updated.ID)

	var movedRun ActiveRun
	var hasMovedRun bool
	e.runMu.Lock()
	if cur, ok := e.activeRuns[oldKey]; ok {
		delete(e.activeRuns, oldKey)
		cur.ChannelID = updated.ChannelID
		cur.TopicID = updated.ID
		cur.TopicTitle = updated.Title
		e.activeRuns[newKey] = cur
		movedRun = cloneActiveRun(cur.ActiveRun)
		hasMovedRun = true
	}
	e.runMu.Unlock()

	e.activeMCPMu.Lock()
	if oldSet := e.activeMCP[oldKey]; len(oldSet) > 0 {
		e.activeMCP[newKey] = oldSet
	}
	delete(e.activeMCP, oldKey)
	e.activeMCPMu.Unlock()

	if hasMovedRun {
		e.publishEvent(StreamEvent{
			Type:      "run.updated",
			RunID:     cmp.Or(movedRun.RunID, newKey),
			ChannelID: updated.ChannelID,
			TopicID:   updated.ID,
			Data:      movedRun,
		})
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: before.ChannelID, TopicID: before.ID})
	e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: before.ChannelID, TopicID: before.ID})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: updated.ChannelID, TopicID: updated.ID, Data: updated})
	e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: updated.ChannelID, TopicID: updated.ID})
	e.appendSystemChannelNotice("events", "topic_op:move", fmt.Sprintf("[INFO] `topic.moved` — `$%s` (%s) moved `#%s` -> `#%s`", updated.Slug, updated.Title, before.ChannelID, updated.ChannelID))
	e.notify()
	return updated, nil
}

// MergeTopicsBatch atomically merges one or more source topics (across any channels) into targetID,
// appends a merge receipt in the destination topic, broadcasts SSE updates, and records one-way audit/feedback sinks.
func (e *Engine) MergeTopicsBatch(ctx context.Context, sourceIDs []string, targetID, newTitle string) (Topic, []Topic, error) {
	dstID := strings.TrimSpace(targetID)
	if dstID == "" {
		return Topic{}, nil, newErr("target_topic_id is required", http.StatusBadRequest)
	}
	dst, err := e.store.GetTopic(dstID)
	if err != nil {
		return Topic{}, nil, err
	}

	seen := map[string]bool{dst.ID: true}
	var sources []Topic
	for _, rawID := range sourceIDs {
		clean := strings.TrimSpace(rawID)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		src, sErr := e.store.GetTopic(clean)
		if sErr != nil {
			return Topic{}, nil, sErr
		}
		sources = append(sources, *src)
	}
	if len(sources) == 0 {
		return Topic{}, nil, newErr("at least one distinct source topic is required", http.StatusBadRequest)
	}

	dstKey := runKey(dst.ChannelID, dst.ID)
	e.runMu.Lock()
	activeCount := 0
	if _, dstRunning := e.activeRuns[dstKey]; dstRunning {
		activeCount++
	}
	for _, src := range sources {
		if _, srcRunning := e.activeRuns[runKey(src.ChannelID, src.ID)]; srcRunning {
			activeCount++
		}
	}
	e.runMu.Unlock()
	if activeCount > 1 {
		return Topic{}, nil, newErr("multiple topics currently have active runs; wait or stop one before merging", http.StatusConflict)
	}

	affectedChannels := map[string]bool{dst.ChannelID: true}
	mergedSources := make([]Topic, 0, len(sources))
	curDst := *dst
	for _, src := range sources {
		affectedChannels[src.ChannelID] = true
		srcKey := runKey(src.ChannelID, src.ID)
		nextDst, mErr := e.store.MergeTopics(src.ID, curDst.ID)
		if mErr != nil {
			return Topic{}, nil, mErr
		}
		curDst = nextDst
		mergedSources = append(mergedSources, src)
		e.rekeyActiveTopicRuntime(srcKey, dstKey, curDst)
	}

	cleanTitle := strings.TrimSpace(newTitle)
	if cleanTitle != "" && !strings.EqualFold(cleanTitle, curDst.Title) {
		locked := true
		slug := makeTopicSlugBase(cleanTitle)
		if updated, uErr := e.store.UpdateTopic(curDst.ID, TopicPatch{Title: &cleanTitle, Slug: &slug, TitleLocked: &locked}); uErr == nil {
			curDst = updated
		}
	}

	e.appendMergeReceiptMessage(curDst, mergedSources)
	for chID := range affectedChannels {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: chID, TopicID: curDst.ID, Data: curDst})
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: chID, TopicID: curDst.ID})
	}
	srcSummary := summarizeMergedTopicSlugs(mergedSources)
	e.appendSystemChannelNotice("events", "topic_op:merge", fmt.Sprintf("[INFO] `topic.merged` — merged %s into #%s `$%s` (%s)", srcSummary, curDst.ChannelID, curDst.Slug, curDst.Title))
	if cleanTitle == "" {
		e.maybeRefineTopicTitle(ctx, e.Config(), Channel{ID: curDst.ChannelID, ContextEpoch: curDst.ContextEpoch}, curDst.ID, true)
	}
	e.notify()
	return curDst, mergedSources, nil
}

func (e *Engine) rekeyActiveTopicRuntime(srcKey, dstKey string, merged Topic) {
	var movedRun ActiveRun
	var hasMovedRun bool
	e.runMu.Lock()
	if cur, ok := e.activeRuns[srcKey]; ok {
		if _, busy := e.activeRuns[dstKey]; !busy {
			delete(e.activeRuns, srcKey)
			cur.ChannelID = merged.ChannelID
			cur.TopicID = merged.ID
			cur.TopicTitle = merged.Title
			e.activeRuns[dstKey] = cur
			movedRun = cloneActiveRun(cur.ActiveRun)
			hasMovedRun = true
		}
	}
	e.runMu.Unlock()
	if hasMovedRun {
		e.publishEvent(StreamEvent{
			Type:      "run.updated",
			RunID:     cmp.Or(movedRun.RunID, dstKey),
			ChannelID: merged.ChannelID,
			TopicID:   merged.ID,
			Data:      movedRun,
		})
	}

	e.activeMCPMu.Lock()
	if srcSet := e.activeMCP[srcKey]; len(srcSet) > 0 {
		dstSet := e.activeMCP[dstKey]
		if dstSet == nil {
			dstSet = make(map[string]bool, len(srcSet))
			e.activeMCP[dstKey] = dstSet
		}
		for srv := range srcSet {
			dstSet[srv] = true
		}
	}
	delete(e.activeMCP, srcKey)
	e.activeMCPMu.Unlock()
}

func summarizeMergedTopicSlugs(sources []Topic) string {
	parts := make([]string, 0, len(sources))
	for _, s := range sources {
		parts = append(parts, fmt.Sprintf("#%s/$%s", s.ChannelID, s.Slug))
	}
	return strings.Join(parts, ", ")
}

func (e *Engine) appendMergeReceiptMessage(dst Topic, sources []Topic) {
	if e == nil || e.store == nil || len(sources) == 0 {
		return
	}
	srcWidgets := make([]map[string]any, 0, len(sources))
	labels := make([]string, 0, len(sources))
	for _, s := range sources {
		labels = append(labels, fmt.Sprintf("$%s", s.Slug))
		srcWidgets = append(srcWidgets, map[string]any{
			"topic_id":   s.ID,
			"channel_id": s.ChannelID,
			"slug":       s.Slug,
			"title":      s.Title,
		})
	}
	_, _ = e.store.AppendMessage(Message{
		ChannelID:    dst.ChannelID,
		ContextEpoch: dst.ContextEpoch,
		TopicID:      dst.ID,
		Role:         "assistant",
		Content:      fmt.Sprintf("Merged %d topic(s): %s", len(sources), strings.Join(labels, ", ")),
		Source:       "topic_merge",
		Observed:     true,
		Widgets: []WidgetPayload{{
			Kind: "topic_merge",
			Data: map[string]any{"sources": srcWidgets},
		}},
	})
}
