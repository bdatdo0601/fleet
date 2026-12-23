package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// UserMessageOptions configures optional topic, reply, attachment, and directive overrides when enqueueing a user message.
type UserMessageOptions struct {
	ModelOverride           string
	FileIDs                 []string
	AutoApprove             bool
	SandboxMode             string
	DeliveryMode            string
	TopicID                 string
	ReplyToID               int64
	ForceNewTopic           bool
	Incognito               bool
	BriefingDigestID        string
	SplitCompound           bool
	ReferencedTopicIDs      []string
	PrecomputedFrontierProb *float64
	Source                  string
	ExternalID              string
	ClientContext           *ClientContext
	WidgetAction            *WidgetActionSelection
	SkipDiscordExternalID   string
	TriggerSource           string
	TriggerActor            string
	TriggerDigestID         string
	TriggerEventIDs         []int64
	UntrustedEvent          bool
	UntrustedEventSet       bool
	UntrustedEvents         []UntrustedEventRef
}

// CancelInboxItem cancels a single queued inbox wakeup item and broadcasts queue updates.
func (e *Engine) CancelInboxItem(id int64, reason string) (InboxEvent, bool, error) {
	if e == nil || e.store == nil {
		return InboxEvent{}, false, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	item, cancelled, err := e.store.CancelInboxItem(id, cmp.Or(strings.TrimSpace(reason), "cancelled by user"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return InboxEvent{}, false, newErr("inbox item not found", http.StatusNotFound)
		}
		return InboxEvent{}, false, err
	}
	if cancelled {
		e.publishEvent(StreamEvent{
			Type:      "inbox_updated",
			ChannelID: item.ChannelID,
			TopicID:   item.TopicID,
			Data:      map[string]any{"action": "cancelled", "id": id, "status": "cancelled"},
		})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: item.ChannelID, TopicID: item.TopicID})
	}
	return item, cancelled, nil
}

// EnqueueUserMessageWithTopic stores a user message with explicit topic, reply, or new-topic options.
func (e *Engine) EnqueueUserMessageWithTopic(channelID, content string, opts UserMessageOptions) (Message, InboxEvent, error) {
	if strings.TrimSpace(opts.Source) == "" {
		opts.Source = "web"
	}
	msg, ev, _, err := e.enqueueMessageInternal(channelID, content, opts)
	return msg, ev, err
}

func (e *Engine) buildAttachmentWidgets(channelID string, cleanIDs []string, content string) ([]WidgetPayload, string, error) {
	if len(cleanIDs) == 0 {
		return nil, content, nil
	}
	entries := make([]any, 0, len(cleanIDs))
	for _, id := range cleanIDs {
		f, fErr := e.store.GetFile(id)
		if fErr != nil {
			return nil, content, fErr
		}
		if f.ChannelID != channelID {
			return nil, content, newErr(fmt.Sprintf("file %q belongs to channel #%s", id, f.ChannelID), http.StatusBadRequest)
		}
		entries = append(entries, fileWidgetEntry(*f))
	}
	widgets := []WidgetPayload{{
		Kind: "files",
		Data: map[string]any{"files": entries},
	}}
	if content == "" {
		content = "Please inspect the attached file(s)."
	}
	return widgets, content, nil
}

func (e *Engine) createContinuationTopic(ch Channel, pred Topic, content, modelOverride string) (Topic, error) {
	aliases := e.Config().Models.Aliases
	titleSrc := cmp.Or(strings.TrimSpace(content), pred.Title)
	summarySrc := cmp.Or(strings.TrimSpace(content), pred.ClosingSummary, pred.Summary, pred.Title)
	created, err := e.store.CreateTopic(Topic{
		ChannelID:            ch.ID,
		ContextEpoch:         ch.ContextEpoch,
		Title:                makeInitialTopicTitle(titleSrc, aliases),
		Summary:              truncateText(summarySrc, 160),
		Model:                sanitizeChatModelOverride(modelOverride, aliases),
		Origin:               "user",
		ContinuedFromTopicID: pred.ID,
		Incognito:            pred.Incognito,
		Status:               TopicStatusOngoing,
	})
	if err != nil {
		return Topic{}, err
	}
	if activeBriefIDs, bErr := e.store.ListActiveBriefingIDsForTopic(pred.ID); bErr == nil && len(activeBriefIDs) > 0 {
		for _, bid := range activeBriefIDs {
			_ = e.store.LinkBriefingTopic(bid, created.ID)
		}
		e.publishEvent(StreamEvent{Type: "briefing_updated", ChannelID: ch.ID, TopicID: created.ID, Data: map[string]any{"action": "topic_continued", "topic_id": created.ID}})
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: created.ID, Data: created})
	return created, nil
}

func (e *Engine) resolveEnqueueTopic(ch *Channel, content string, opts UserMessageOptions) (string, string, []string, error) {
	if ch.ID == "events" {
		return "", content, nil, nil
	}
	allTopics, _ := e.store.ListTopics(ch.ID, ch.ContextEpoch, true)
	slugAliases := e.store.ListTopicAliases(ch.ID, ch.ContextEpoch)
	parsed := parseTopicInputWithAliases(content, allTopics, slugAliases, e.Config().Models.Aliases)
	content = parsed.CleanedText
	referencedIDs := mergeTopicRefIDs(parsed.ReferencedIDs, opts.ReferencedTopicIDs)
	replyToID := opts.ReplyToID

	switch {
	case strings.TrimSpace(opts.TopicID) != "":
		top, err := e.store.GetTopic(opts.TopicID)
		if err != nil {
			return "", content, referencedIDs, err
		}
		if top.ChannelID != ch.ID {
			return "", content, referencedIDs, newErr(fmt.Sprintf("topic %q belongs to #%s", top.ID, top.ChannelID), http.StatusBadRequest)
		}
		if top.Status != TopicStatusOngoing {
			cont, cErr := e.createContinuationTopic(*ch, *top, content, opts.ModelOverride)
			if cErr != nil {
				return "", content, referencedIDs, cErr
			}
			return cont.ID, content, referencedIDs, nil
		}
		e.warnErr("touch topic failed", e.store.TouchTopic(top.ID, ""), "topic_id", top.ID)
		return top.ID, content, referencedIDs, nil
	case strings.TrimSpace(opts.BriefingDigestID) != "" || opts.SplitCompound:
		return "", content, referencedIDs, nil
	case replyToID > 0:
		tid, rErr := e.resolveReplyEnqueueTopic(ch, content, replyToID, opts)
		return tid, content, referencedIDs, rErr
	case parsed.TargetTopic != nil:
		if parsed.TargetTopic.Status != TopicStatusOngoing {
			cont, cErr := e.createContinuationTopic(*ch, *parsed.TargetTopic, content, opts.ModelOverride)
			if cErr != nil {
				return "", content, referencedIDs, cErr
			}
			return cont.ID, content, referencedIDs, nil
		}
		e.warnErr("touch parsed target topic failed", e.store.TouchTopic(parsed.TargetTopic.ID, ""), "topic_id", parsed.TargetTopic.ID)
		return parsed.TargetTopic.ID, content, referencedIDs, nil
	case opts.ForceNewTopic || parsed.ForceNew || opts.Incognito || parsed.Incognito:
		aliases := e.Config().Models.Aliases
		created, err := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        makeInitialTopicTitle(content, aliases),
			Summary:      truncateText(content, 160),
			Model:        sanitizeChatModelOverride(opts.ModelOverride, aliases),
			Incognito:    opts.Incognito || parsed.Incognito,
			Status:       TopicStatusOngoing,
		})
		if err != nil {
			return "", content, referencedIDs, err
		}
		return created.ID, content, referencedIDs, nil
	default:
		return "", content, referencedIDs, nil
	}
}

func (e *Engine) resolveReplyEnqueueTopic(ch *Channel, content string, replyToID int64, opts UserMessageOptions) (string, error) {
	parent, err := e.store.GetMessageByID(replyToID)
	if err != nil {
		return "", err
	}
	if parent.ChannelID != ch.ID {
		return "", newErr(fmt.Sprintf("reply target message %d belongs to #%s", replyToID, parent.ChannelID), http.StatusBadRequest)
	}
	if parent.TopicID != "" {
		if pTop, pErr := e.store.GetTopic(parent.TopicID); pErr == nil && pTop != nil && pTop.Status != TopicStatusOngoing {
			cont, cErr := e.createContinuationTopic(*ch, *pTop, content, opts.ModelOverride)
			if cErr != nil {
				return "", cErr
			}
			return cont.ID, nil
		}
		e.warnErr("touch parent topic failed", e.store.TouchTopic(parent.TopicID, ""), "topic_id", parent.TopicID)
		return parent.TopicID, nil
	}
	root, fastPathMsg := e.resolveTopiclessFastPathPair(parent)
	aliases := e.Config().Models.Aliases
	created, cErr := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        makeInitialTopicTitle(root.Content, aliases),
		Summary:      truncateText(root.Content, 160),
		Model:        sanitizeChatModelOverride(opts.ModelOverride, aliases),
		Status:       TopicStatusOngoing,
	})
	if cErr != nil {
		return "", cErr
	}
	var fpID int64
	if fastPathMsg != nil {
		fpID = fastPathMsg.ID
	}
	for _, id := range distinctPositiveMessageIDs(parent.ID, root.ID, fpID) {
		e.warnErr("set parent message topic failed", e.store.SetMessageTopic(id, created.ID), "message_id", id, "topic_id", created.ID)
		e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: ch.ID, TopicID: created.ID, Data: map[string]any{"id": id, "topic_id": created.ID}})
	}
	if fastPathMsg != nil {
		e.attachDirectActionToTopic(created, *fastPathMsg)
	}
	return created.ID, nil
}

func normalizeSandboxMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return "", nil
	case "force", "off":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", newErr(fmt.Sprintf("invalid sandbox_mode %q (expected auto, force, or off)", raw), http.StatusBadRequest)
	}
}

func (e *Engine) applyWidgetActionOnEnqueue(ctx context.Context, opts *UserMessageOptions, source string) error {
	if opts == nil || opts.WidgetAction == nil || opts.WidgetAction.MessageID <= 0 {
		return nil
	}
	if opts.ReplyToID <= 0 {
		opts.ReplyToID = opts.WidgetAction.MessageID
	}
	_, err := e.ResolveWidgetActionBySelection(ctx, *opts.WidgetAction, source, opts.SkipDiscordExternalID)
	return err
}

func (e *Engine) supersedeWidgetActionsOnEnqueue(ctx context.Context, channelID, topicID string, sel *WidgetActionSelection, msgID int64, source string) {
	var excludeWidgetMsgID int64
	if sel != nil {
		excludeWidgetMsgID = sel.MessageID
	}
	e.SupersedeOpenWidgetActionsOnReply(ctx, channelID, topicID, excludeWidgetMsgID, msgID, source)
}

func (e *Engine) enqueueMessageInternal(channelID, content string, opts UserMessageOptions) (Message, InboxEvent, bool, error) {
	return e.enqueueMessageWithContext(context.Background(), channelID, content, opts)
}

func (e *Engine) enqueueMessageWithContext(ctx context.Context, channelID, content string, opts UserMessageOptions) (Message, InboxEvent, bool, error) {
	channelID = cmp.Or(strings.TrimSpace(channelID), "general")
	content = strings.TrimSpace(content)
	sandboxMode, sbErr := normalizeSandboxMode(opts.SandboxMode)
	if sbErr != nil {
		return Message{}, InboxEvent{}, false, sbErr
	}
	deliveryMode, dmErr := normalizeDeliveryMode(opts.DeliveryMode)
	if dmErr != nil {
		return Message{}, InboxEvent{}, false, dmErr
	}
	source := cmp.Or(strings.TrimSpace(opts.Source), "web")
	externalID := strings.TrimSpace(opts.ExternalID)
	cleanIDs := normalizeStringListOrdered(opts.FileIDs)
	if content == "" && len(cleanIDs) == 0 {
		return Message{}, InboxEvent{}, false, newErr("message content is required", http.StatusBadRequest)
	}
	if externalID != "" && e.store.HasExternalMessage(source, externalID) {
		return Message{}, InboxEvent{}, false, nil
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	widgets, content, err := e.buildAttachmentWidgets(channelID, cleanIDs, content)
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}

	if opts.WidgetAction != nil && containsAutoApproveSlashDirective(content) {
		return Message{}, InboxEvent{}, false, newErr("widget actions cannot invoke auto-approve directives", http.StatusForbidden)
	}
	if err := e.applyWidgetActionOnEnqueue(ctx, &opts, source); err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	replyToID := opts.ReplyToID
	topicID, content, referencedIDs, err := e.resolveEnqueueTopic(ch, content, opts)
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}

	msg, err := e.store.AppendMessage(Message{
		ChannelID:    channelID,
		ContextEpoch: ch.ContextEpoch,
		TopicID:      topicID,
		ReplyToID:    replyToID,
		Role:         "user",
		Content:      content,
		Widgets:      widgets,
		Source:       source,
		ExternalID:   externalID,
	})
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	e.supersedeWidgetActionsOnEnqueue(ctx, channelID, topicID, opts.WidgetAction, msg.ID, source)
	if err := e.attachMessageFiles(channelID, topicID, msg.ID, cleanIDs); err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	if topicID != "" {
		e.warnErr("touch topic failed on enqueue", e.store.TouchTopic(topicID, truncateText(content, 160)), "topic_id", topicID)
		e.clearTopicNeedsUser(topicID)
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: channelID, TopicID: topicID})
	}
	e.publishEvent(StreamEvent{Type: "message.created", ChannelID: channelID, TopicID: topicID, Data: msg})
	e.recordImplicitEnqueueReadReceipt(channelID, topicID, source, replyToID, msg.ID)
	if topicID != "" {
		e.warnErr("cancel pending topic approvals failed", e.store.CancelPendingTopicApprovalsByTool(channelID, topicID, FrontierEscalationTool), "channel_id", channelID, "topic_id", topicID)
	} else {
		e.warnErr("cancel pending channel approvals failed", e.store.CancelPendingTopicApprovalsByTool(channelID, "", FrontierEscalationTool), "channel_id", channelID)
	}

	dedupe := ""
	if externalID != "" {
		dedupe = source + ":" + externalID
	}
	payload := e.buildEnqueueInboxPayload(msg.ID, content, source, externalID, sandboxMode, deliveryMode, replyToID, cleanIDs, referencedIDs, opts)
	ev, _, err := e.store.EnqueueInboxTopic(channelID, topicID, "chat", dedupe, payload, opts.ModelOverride)
	if err != nil {
		return Message{}, InboxEvent{}, false, err
	}
	e.notify()
	return msg, ev, true, nil
}

func (e *Engine) buildEnqueueInboxPayload(
	msgID int64,
	content, source, externalID, sandboxMode, deliveryMode string,
	replyToID int64,
	fileIDs, referencedIDs []string,
	opts UserMessageOptions,
) map[string]any {
	payload := map[string]any{
		"message_id": msgID,
		"content":    content,
		"source":     source,
	}
	if externalID != "" {
		payload["external_id"] = externalID
	}
	if len(fileIDs) > 0 {
		payload["file_ids"] = fileIDs
	}
	if opts.AutoApprove {
		payload["auto_approve"] = true
	}
	if sandboxMode != "" {
		payload["sandbox_mode"] = sandboxMode
	}
	if deliveryMode != "" {
		payload["delivery_mode"] = deliveryMode
	}
	if replyToID > 0 {
		payload["reply_to_id"] = replyToID
	}
	if len(referencedIDs) > 0 {
		payload["referenced_topic_ids"] = referencedIDs
	}
	if strings.TrimSpace(opts.BriefingDigestID) != "" {
		payload["briefing_digest_id"] = strings.TrimSpace(opts.BriefingDigestID)
	}
	if opts.SplitCompound {
		payload["split_compound"] = true
	}
	if opts.PrecomputedFrontierProb != nil {
		payload["precomputed_frontier_prob"] = *opts.PrecomputedFrontierProb
	}
	if strings.TrimSpace(opts.TriggerSource) != "" {
		payload["trigger_source"] = strings.TrimSpace(opts.TriggerSource)
	}
	if strings.TrimSpace(opts.TriggerActor) != "" {
		payload["trigger_actor"] = strings.TrimSpace(opts.TriggerActor)
	}
	if strings.TrimSpace(opts.TriggerDigestID) != "" {
		payload["trigger_digest_id"] = strings.TrimSpace(opts.TriggerDigestID)
	}
	if len(opts.TriggerEventIDs) > 0 {
		payload["trigger_event_ids"] = opts.TriggerEventIDs
	}
	if opts.UntrustedEventSet && !opts.UntrustedEvent {
		setPayloadEventTrust(payload, false, nil)
	} else if opts.UntrustedEvent || len(opts.UntrustedEvents) > 0 {
		setPayloadEventTrust(payload, false, opts.UntrustedEvents)
	}
	if cc := e.sanitizeClientContextForPayload(opts.ClientContext); cc != nil {
		payload["client_context"] = cc
	}
	return payload
}

func (e *Engine) attachMessageFiles(channelID, topicID string, msgID int64, fileIDs []string) error {
	if err := e.store.AttachFilesToMessage(channelID, msgID, fileIDs); err != nil {
		return err
	}
	if topicID != "" && len(fileIDs) > 0 {
		_ = e.store.AssignSandboxFilesTopicByFileIDs(channelID, fileIDs, topicID)
	}
	return nil
}

func normalizeStringListOrdered(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	var out []string
	for _, raw := range items {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}
