package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

func buildMirrorDiscordBody(content string, widgets []WidgetPayload, hasChoiceButtons bool) (string, []map[string]any, bool) {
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

func shouldSendPingByTriggerSourceCore(cfg DiscordConfig, eventsCfg EventsConfig, opts turnOptions, content string, widgets []WidgetPayload, webViewing bool, now time.Time, ignoreQuiet bool) bool {
	quietNow := !ignoreQuiet && inQuietHours(eventsCfg, now)
	switch opts.TriggerSource {
	case "web", "chat", "":
		if opts.TurnStartedAt.IsZero() || webViewing {
			return false
		}
		minDur := time.Duration(max(cfg.AsyncPingMinSeconds, 1)) * time.Second
		return now.Sub(opts.TurnStartedAt) >= minDur
	case "agent_watch", "agent_handoff", "conversation_delegation", "timer":
		return true
	case "event":
		return opts.EventType == "agent.transition" && !quietNow
	case "event_batch":
		if opts.ProactiveDecision == "escalate" {
			return true
		}
		return opts.ProactiveDecision == "suggest" && !quietNow
	case "event_digest":
		if eventsCfg.Proactive.DigestPing != nil && *eventsCfg.Proactive.DigestPing {
			return true
		}
		return isBriefingTurnActionable(content, widgets) && !quietNow
	default:
		return false
	}
}

func shouldSendDiscordPingForTurnCore(cfg DiscordConfig, eventsCfg EventsConfig, opts turnOptions, content string, widgets []WidgetPayload, webViewing bool, now time.Time, ignoreQuiet bool) bool {
	if opts.TopicResolvedInTurn || opts.TriggerSource == "discord" || opts.ProactiveDecision == "quiet_prep" {
		return false
	}
	if opts.NotifyOnDone || opts.CriticalSystemAlert {
		return true
	}
	return shouldSendPingByTriggerSourceCore(cfg, eventsCfg, opts, content, widgets, webViewing, now, ignoreQuiet)
}

func (e *Engine) sendDiscordMirrorChunk(ctx context.Context, api *discordAPI, tok, discChannelID, deepLink string, payload map[string]any, attachments []discordUploadFile) (string, error) {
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

func (e *Engine) mirrorWebUserPrompt(ctx context.Context, tok, fleetChID, discChannelID string, opts turnOptions) {
	if opts.TriggerSource != "web" && opts.TriggerSource != "chat" {
		return
	}
	userText := strings.TrimSpace(opts.TriggerUserText)
	if userText == "" {
		return
	}
	singleLine := strings.Join(strings.Fields(userText), " ")
	payload := map[string]any{
		"content": "> **You:** " + truncateText(singleLine, 400),
		"flags":   discordFlagSuppressNotifications,
	}
	msgID, err := e.discordClient().CreateMessage(ctx, tok, discChannelID, payload)
	if err != nil {
		e.log().Warn("discord mirror web user prompt failed", "channel_id", fleetChID, "err", err)
		return
	}
	if msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetChID, discChannelID, msgID), "channel_id", fleetChID)
		if opts.UserMessageID > 0 {
			e.warnErr("record external message ref failed", e.store.RecordExternalMessageRef("discord", msgID, opts.UserMessageID, fleetChID, opts.TopicID), "channel_id", fleetChID)
		}
	}
}

func (e *Engine) deferQuietHoursTurnPing(channelID string, assistantMsgID int64, content string, _ turnOptions, dec discordDeliveryDecision) {
	if e == nil || e.store == nil || !dec.DeferredByQuietHours {
		return
	}
	if assistantMsgID > 0 && e.IsMessageRead(channelID, assistantMsgID) {
		return
	}
	priority := "normal"
	if dec.Urgent {
		priority = "urgent"
	}
	title := cmp.Or(extractNotificationHeadline(content), "#"+channelID+" update")
	body := truncateText(strings.TrimSpace(content), 300)
	if item, err := e.store.AddOutboxWithOptions(OutboxInput{
		ChannelID:     channelID,
		Priority:      priority,
		Title:         title,
		Body:          body,
		Actionable:    true,
		TimeSensitive: dec.Urgent,
	}); err == nil {
		e.publishEvent(StreamEvent{Type: "outbox", ChannelID: channelID, Data: item})
		e.logOutboxDeferredOnce(item)
	}
}

func (e *Engine) mirrorTurnToDiscord(ctx context.Context, cfg Config, ch Channel, opts turnOptions, assistantMsgID int64, content string, widgets []WidgetPayload) bool {
	if !cfg.Discord.Enabled || ch.ID == "events" {
		return false
	}
	now := time.Now()
	discChannelID := resolveDiscordTargetChannelID(cfg.Discord, ch.ID, false)
	dec := e.resolveTurnDiscordDelivery(ctx, cfg, ch, opts, content, widgets, e.IsWebUserViewing(now), now)
	mirrorAllowed := dec.Mirror && discChannelID != ""
	e.deferQuietHoursTurnPing(ch.ID, assistantMsgID, content, opts, dec)
	if !mirrorAllowed {
		return false
	}
	e.suppressTurnPingIfRead(ctx, cfg, ch.ID, opts, assistantMsgID, mirrorAllowed, &dec)
	tok, err := e.resolveDiscordBotToken(ctx, cfg.Discord)
	if err != nil {
		return false
	}
	topicSlug := e.activeTopicSlug(ch.ID, opts.TopicID)
	deepLink := buildFleetMessageDeepLink(cfg.Discord.FleetBaseURL, ch.ID, opts.TopicID, assistantMsgID)
	e.mirrorWebUserPrompt(ctx, tok, ch.ID, discChannelID, opts)
	mirrorMention := dec.MentionUser && !dec.SilentMirror
	e.deliverAssistantMirror(ctx, tok, ch.ID, opts, assistantMsgID, discChannelID, deepLink, topicSlug, content, widgets, dec.SilentMirror, mirrorMention)
	return !dec.SilentMirror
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

func (e *Engine) deliverAssistantMirror(ctx context.Context, tok, fleetChID string, opts turnOptions, assistantMsgID int64, discChannelID, deepLink, topicSlug, content string, widgets []WidgetPayload, silent, mentionUser bool) {
	choiceBtns := extractDiscordChoiceButtons(assistantMsgID, widgets)
	bodyText, embeds, hasRichUI := buildMirrorDiscordBody(content, widgets, len(choiceBtns) > 0)
	attachments, skippedFiles := e.collectDiscordFiles(widgets)
	var out strings.Builder
	if mentionUser {
		if uid := strings.TrimSpace(e.Config().Discord.AuthorizedUserID); uid != "" {
			out.WriteString("<@" + uid + "> ")
		}
	}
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
	includeLink := (!silent || hasRichUI || len(skippedFiles) > 0 || includeDismiss) && deepLink != ""
	components := buildDiscordMessageRows(choiceBtns, opts.TopicID, includeDismiss, includeMute, includeLink, deepLink)
	chunks := splitDiscordContent(out.String(), 1900)
	if len(chunks) == 0 && (len(embeds) > 0 || len(attachments) > 0 || len(components) > 0) {
		chunks = []string{""}
	}
	e.deliverDiscordMirrorChunks(ctx, tok, fleetChID, opts.TopicID, assistantMsgID, discChannelID, deepLink, opts.ReplyToExternalID, chunks, embeds, components, attachments, silent)
}

func (e *Engine) deliverDiscordMirrorChunks(ctx context.Context, tok, fleetChID, topicID string, assistantMsgID int64, discChannelID, deepLink, replyTo string, chunks []string, embeds, components []map[string]any, attachments []discordUploadFile, silent bool) {
	api := e.discordClient()
	for i, chunk := range chunks {
		payload := map[string]any{"content": chunk}
		if silent || i > 0 {
			payload["flags"] = discordFlagSuppressNotifications
		}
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
		msgID, pErr := e.sendDiscordMirrorChunk(ctx, api, tok, discChannelID, deepLink, payload, chunkAtts)
		if pErr != nil {
			e.log().Warn("discord mirror chunk delivery failed", "channel_id", fleetChID, "chunk", i, "err", pErr)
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

func (e *Engine) sendApprovalToDiscord(ctx context.Context, cfg Config, ch Channel, apr Approval, silent, mentionUser bool) bool {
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
	if silent {
		payload["flags"] = discordFlagSuppressNotifications
	} else if mentionUser {
		if uid := strings.TrimSpace(cfg.Discord.AuthorizedUserID); uid != "" {
			cur, _ := payload["content"].(string)
			payload["content"] = truncateText("<@"+uid+"> "+cur, 1950)
		}
	}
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

func buildOutboxDiscordPayload(item OutboxItem, deepLink string, silent, mentionUser bool, authorizedUserID string) map[string]any {
	title := cmp.Or(strings.TrimSpace(item.Title), "Assistant Notification")
	body := truncateText(strings.TrimSpace(item.Body), 1500)
	headline := extractNotificationHeadline(title + " — " + body)
	if mentionUser && !silent {
		if uid := strings.TrimSpace(authorizedUserID); uid != "" {
			headline = truncateText("<@"+uid+"> "+headline, 1950)
		}
	}
	payload := map[string]any{
		"content": headline,
		"embeds": []map[string]any{{
			"title":       truncateText(title, 120),
			"description": body,
			"url":         deepLink,
			"color":       discordEmbedColor(Notification{Category: "outbox", Priority: item.Priority}),
			"fields": []map[string]any{
				{"name": "Channel", "value": "#" + item.ChannelID, "inline": true},
				{"name": "Priority", "value": cmp.Or(item.Priority, "normal"), "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · Proactive alert"},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
	}
	if silent {
		payload["flags"] = discordFlagSuppressNotifications
	}
	if deepLink != "" {
		payload["components"] = buildDiscordActionRow([]map[string]any{buildDiscordLinkButton(deepLink)})
	}
	return payload
}

func (e *Engine) sendOutboxToDiscord(ctx context.Context, cfg Config, item OutboxItem, dec NotificationDecision) bool {
	if !cfg.Discord.Enabled || item.ChannelID == "events" || !dec.PostToDiscord {
		return false
	}
	discChannelID := resolveDiscordTargetChannelID(cfg.Discord, item.ChannelID, true)
	if discChannelID == "" {
		return false
	}
	tok, err := e.resolveDiscordBotToken(ctx, cfg.Discord)
	if err != nil {
		return false
	}
	deepLink := buildFleetDeepLink(cfg.Discord.FleetBaseURL, item.ChannelID)
	payload := buildOutboxDiscordPayload(item, deepLink, dec.Silent, dec.MentionUser, cfg.Discord.AuthorizedUserID)
	msgID, err := e.discordClient().CreateMessage(ctx, tok, discChannelID, payload)
	if err != nil {
		e.log().Warn("discord outbox delivery failed", "channel_id", item.ChannelID, "outbox_id", item.ID, "err", err)
		return false
	}
	if msgID != "" && discChannelID == cfg.Discord.Channels[item.ChannelID] {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(item.ChannelID, discChannelID, msgID), "channel_id", item.ChannelID)
	}
	return true
}
