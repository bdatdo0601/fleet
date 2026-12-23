package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

func buildDiscordReplyBody(content string, widgets []WidgetPayload, hasChoiceButtons bool) (string, []map[string]any, bool) {
	embeds, hasRichUI := widgetsToDiscordEmbeds(widgets, hasChoiceButtons)
	return strings.TrimSpace(content), embeds, hasRichUI
}

func resolveDiscordTargetChannelID(cfg DiscordConfig, fleetCh string, fallbackGeneral bool) string {
	if id := strings.TrimSpace(cfg.Channels[fleetCh]); id != "" {
		return id
	}
	if fallbackGeneral {
		return strings.TrimSpace(cfg.Channels["general"])
	}
	return ""
}

func (e *Engine) sendDiscordReplyChunk(ctx context.Context, api *discordAPI, tok, discChannelID, deepLink string, payload map[string]any, attachments []discordUploadFile) (string, error) {
	if len(attachments) == 0 {
		return api.CreateMessage(ctx, tok, discChannelID, payload)
	}
	msgID, err := api.CreateMessageWithFiles(ctx, tok, discChannelID, payload, attachments)
	if err != nil {
		return api.CreateMessage(ctx, tok, discChannelID, buildDiscordAttachmentFallbackPayload(payload, attachments, deepLink))
	}
	return msgID, nil
}

func (e *Engine) activeTopicSlug(channelID, topicID string) string {
	if topicID == "" {
		return ""
	}
	chObj, err := e.store.GetChannel(channelID)
	if err != nil {
		return ""
	}
	ongoing, err := e.store.ListTopics(channelID, chObj.ContextEpoch, false)
	if err != nil || len(ongoing) <= 1 {
		return ""
	}
	for _, t := range ongoing {
		if t.ID == topicID && t.Slug != "" {
			return t.Slug
		}
	}
	return ""
}

// replyTurnToDiscord sends assistant replies exclusively for turns that originated in Discord.
func (e *Engine) replyTurnToDiscord(ctx context.Context, cfg Config, ch Channel, opts turnOptions, assistantMsgID int64, content string, widgets []WidgetPayload) {
	if !cfg.Discord.Enabled || (opts.TriggerSource != "discord" && !opts.ReplyToDiscord) || ch.ID == "events" {
		return
	}
	discChannelID := resolveDiscordTargetChannelID(cfg.Discord, ch.ID, false)
	if discChannelID == "" {
		return
	}
	tok, err := e.resolveDiscordBotToken(ctx, cfg.Discord)
	if err != nil {
		return
	}
	topicSlug := e.activeTopicSlug(ch.ID, opts.TopicID)
	deepLink := buildFleetMessageDeepLink(cfg.Discord.FleetBaseURL, ch.ID, opts.TopicID, assistantMsgID)
	e.deliverAssistantReply(ctx, tok, ch.ID, opts, assistantMsgID, discChannelID, deepLink, topicSlug, content, widgets)
}

func shouldIncludeDiscordDismiss(opts turnOptions) bool {
	if opts.TopicResolvedInTurn || strings.TrimSpace(opts.TopicID) == "" {
		return false
	}
	switch opts.TriggerSource {
	case "event_batch":
		return opts.ProactiveDecision == "suggest" || opts.ProactiveDecision == "escalate"
	case "event_digest", "agent_watch", "agent_handoff", "conversation_delegation", "timer":
		return true
	case "event":
		return opts.EventType == "agent.transition"
	default:
		return false
	}
}

func (e *Engine) deliverAssistantReply(ctx context.Context, tok, fleetChID string, opts turnOptions, assistantMsgID int64, discChannelID, deepLink, topicSlug, content string, widgets []WidgetPayload) {
	choiceBtns := extractDiscordChoiceButtons(assistantMsgID, widgets)
	bodyText, embeds, hasRichUI := buildDiscordReplyBody(content, widgets, len(choiceBtns) > 0)
	attachments, skippedFiles := e.collectDiscordFiles(widgets)
	var out strings.Builder
	out.WriteString(bodyText)
	if len(skippedFiles) > 0 {
		fmt.Fprintf(&out, "\n\n*File(s) available in Fleet Console (%s)*", strings.Join(skippedFiles, ", "))
	}
	var subtext []string
	if topicSlug != "" {
		subtext = append(subtext, "$"+topicSlug)
	}
	if len(subtext) > 0 {
		out.WriteString("\n-# " + strings.Join(subtext, " · "))
	}
	includeDismiss := shouldIncludeDiscordDismiss(opts)
	includeMute := includeDismiss && e.hasTopicMuteSpec(opts.TopicID)
	includeLink := (hasRichUI || len(skippedFiles) > 0 || includeDismiss) && deepLink != ""
	components := buildDiscordMessageRows(choiceBtns, opts.TopicID, includeDismiss, includeMute, includeLink, deepLink)
	chunks := splitDiscordContent(out.String(), 1900)
	if len(chunks) == 0 && (len(embeds) > 0 || len(attachments) > 0 || len(components) > 0) {
		chunks = []string{""}
	}
	e.deliverDiscordReplyChunks(ctx, tok, fleetChID, opts.TopicID, assistantMsgID, discChannelID, deepLink, opts.ReplyToExternalID, chunks, embeds, components, attachments)
}

func (e *Engine) deliverDiscordReplyChunks(ctx context.Context, tok, fleetChID, topicID string, assistantMsgID int64, discChannelID, deepLink, replyTo string, chunks []string, embeds, components []map[string]any, attachments []discordUploadFile) {
	api := e.discordClient()
	for i, chunk := range chunks {
		payload := map[string]any{"content": chunk}
		if i == 0 && replyTo != "" {
			payload["message_reference"] = map[string]string{"message_id": replyTo}
		}
		var chunkAtts []discordUploadFile
		hasComponents := false
		if i == len(chunks)-1 {
			if len(embeds) > 0 {
				payload["embeds"] = embeds
			}
			if len(components) > 0 {
				payload["components"] = components
				hasComponents = true
			}
			chunkAtts = attachments
		}
		msgID, pErr := e.sendDiscordReplyChunk(ctx, api, tok, discChannelID, deepLink, payload, chunkAtts)
		if pErr != nil {
			e.log().Warn("discord reply chunk delivery failed", "channel_id", fleetChID, "chunk", i, "err", pErr)
			continue
		}
		if msgID != "" {
			e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetChID, discChannelID, msgID), "channel_id", fleetChID)
			if assistantMsgID > 0 {
				e.warnErr("record external message ref failed", e.store.RecordExternalMessageRefWithMeta(ExternalMessageRef{
					Source:            "discord",
					ExternalID:        msgID,
					ExternalChannelID: discChannelID,
					MessageID:         assistantMsgID,
					ChannelID:         fleetChID,
					TopicID:           topicID,
					HasComponents:     hasComponents,
				}), "channel_id", fleetChID)
			}
		}
	}
}

func (e *Engine) syncDiscordWidgetActionsAsync(ctx context.Context, msgs []Message, skipExternalID string) {
	if e == nil || e.store == nil || len(msgs) == 0 {
		return
	}
	copied := slices.Clone(msgs)
	e.spawnBG(ctx, 15*time.Second, func(bgCtx context.Context) {
		e.syncDiscordWidgetActions(bgCtx, copied, skipExternalID)
	})
}

func (e *Engine) syncDiscordWidgetActions(ctx context.Context, msgs []Message, skipExternalID string) {
	if e == nil || e.store == nil || len(msgs) == 0 {
		return
	}
	cfg := e.Config()
	if !cfg.Discord.Enabled {
		return
	}
	msgByID := make(map[int64]Message, len(msgs))
	msgIDs := make([]int64, 0, len(msgs))
	for _, m := range msgs {
		if m.ID <= 0 {
			continue
		}
		if _, seen := msgByID[m.ID]; !seen {
			msgByID[m.ID] = m
			msgIDs = append(msgIDs, m.ID)
		}
	}
	if len(msgIDs) == 0 {
		return
	}
	refs, err := e.store.ListExternalMessageRefsByMessageIDs("discord", msgIDs)
	if err != nil || len(refs) == 0 {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := e.resolveDiscordBotToken(reqCtx, cfg.Discord)
	if err != nil || tok == "" {
		return
	}
	api := e.discordClient()
	cleanSkip := strings.TrimSpace(skipExternalID)
	for _, ref := range refs {
		e.syncSingleDiscordWidgetRef(reqCtx, cfg, tok, api, msgByID, ref, cleanSkip)
	}
}

func (e *Engine) sendApprovalToDiscord(ctx context.Context, cfg Config, ch Channel, apr Approval) bool {
	if !cfg.Discord.Enabled {
		return false
	}
	discChannelID := resolveDiscordTargetChannelID(cfg.Discord, ch.ID, true)
	if discChannelID == "" || (cfg.Discord.AllowApprovals != nil && !*cfg.Discord.AllowApprovals) {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := e.resolveDiscordBotToken(reqCtx, cfg.Discord)
	if err != nil {
		return false
	}
	deepLink := buildFleetMessageDeepLink(cfg.Discord.FleetBaseURL, ch.ID, apr.TopicID, apr.MessageID)
	payload := buildApprovalDiscordPayload(apr, deepLink)
	msgID, err := e.discordClient().CreateMessage(reqCtx, tok, discChannelID, payload)
	if err != nil {
		e.log().Warn("discord approval delivery failed", "channel_id", ch.ID, "approval_id", apr.ID, "err", err)
		return false
	}
	if msgID != "" && discChannelID == cfg.Discord.Channels[ch.ID] {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(ch.ID, discChannelID, msgID), "channel_id", ch.ID)
	}
	return true
}
