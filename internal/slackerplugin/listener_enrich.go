package slackerplugin

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

type slackEventEnrichment struct {
	UserName        string
	ChannelName     string
	ChannelType     string
	ChannelURL      string
	Permalink       string
	ResolvedText    string
	ResolvedRequest string
}

func (h *ListenerHub) resolveEventChannelDisplay(ctx context.Context, rt AccountRuntime, chMap ChannelMapping, channelID, rawChType, userID, userName string, isSelf bool) (chName, chType string) {
	chName = chMap.ChannelName
	chType = strings.ToLower(strings.TrimSpace(rawChType))
	if chName != "" {
		return chName, chType
	}
	if chType == "im" && !isSelf && userName != "" && userName != userID {
		return userName, chType
	}
	chInfo := h.resolver.ResolveChannel(ctx, rt, channelID, chType)
	return chInfo.Name, cmp.Or(chType, chInfo.ChannelType)
}

func (h *ListenerHub) enrichDeletedMessageEvent(ctx context.Context, rt AccountRuntime, chMap ChannelMapping, isMapped, isDM bool, acctID string, p eventsAPIPayload) (slackEventEnrichment, bool) {
	deletedTS := cmp.Or(strings.TrimSpace(p.Event.DeletedTS), strings.TrimSpace(p.Event.PreviousMessage.TS))
	threadTS := strings.TrimSpace(p.Event.PreviousMessage.ThreadTS)
	if deletedTS == "" || p.Event.Channel == "" {
		return slackEventEnrichment{}, false
	}
	isTracked := h.tracked.Matches(acctID, p.Event.Channel, threadTS, deletedTS)
	if !isTracked && !isDM && !isMapped {
		return slackEventEnrichment{}, false
	}
	uid := cmp.Or(p.Event.User, p.Event.PreviousMessage.User)
	fallbackAuthor := slackMessageFallbackAuthor(p.Event.PreviousMessage.Username, p.Event.PreviousMessage.BotProfile)
	userName := h.resolver.ResolveUserName(ctx, rt, uid, fallbackAuthor)
	chName, chType := h.resolveEventChannelDisplay(ctx, rt, chMap, p.Event.Channel, p.Event.ChannelType, uid, userName, false)
	prevText := renderSlackParts(p.Event.PreviousMessage.Text, p.Event.PreviousMessage.Blocks, p.Event.PreviousMessage.Attachments)
	return slackEventEnrichment{
		UserName:     userName,
		ChannelName:  chName,
		ChannelType:  chType,
		ChannelURL:   ChannelURL(rt.AccountMeta, p.Event.Channel),
		Permalink:    MessagePermalink(rt.AccountMeta, p.Event.Channel, deletedTS, threadTS),
		ResolvedText: h.resolver.ResolveTextMentions(ctx, rt, prevText),
	}, true
}

func (h *ListenerHub) enrichMessageEvent(ctx context.Context, rt AccountRuntime, chMap ChannelMapping, isMapped bool, p eventsAPIPayload) (slackEventEnrichment, bool) {
	acct := rt.AccountMeta
	if isExternalSlackTeam(acct, p) {
		return slackEventEnrichment{}, false
	}
	acctID := cmp.Or(acct.ID, DefaultAccountID)
	isDM := p.Event.ChannelType == "im" || p.Event.ChannelType == "mpim"

	if p.Event.Subtype == "message_deleted" {
		return h.enrichDeletedMessageEvent(ctx, rt, chMap, isMapped, isDM, acctID, p)
	}
	if isIgnoredSlackSocketMessage(acct, isMapped, p) {
		return slackEventEnrichment{}, false
	}
	text := renderSlackParts(p.Event.Text, p.Event.Blocks, p.Event.Attachments)
	isBotMention := p.Event.Type == "app_mention" || (acct.BotUserID != "" && strings.Contains(text, "<@"+acct.BotUserID+">"))
	isMention := isBotMention || (acct.AuthorizedUserID != "" && strings.Contains(text, "<@"+acct.AuthorizedUserID+">"))
	isTracked := h.tracked.Matches(acctID, p.Event.Channel, p.Event.ThreadTS, p.Event.TS)
	isSelf := acct.AuthorizedUserID != "" && p.Event.User == acct.AuthorizedUserID
	if isSelf && !isBotMention && !acct.AllowSelfEvents && !isTracked {
		return slackEventEnrichment{}, false
	}
	evType, _, _, _, ok := classifySlackSocketMessage(isSelf, isBotMention, isMention, isDM, isMapped, isTracked)
	if !ok {
		return slackEventEnrichment{}, false
	}

	fallbackAuthor := slackMessageFallbackAuthor(p.Event.Username, p.Event.BotProfile)
	userName := h.resolver.ResolveUserName(ctx, rt, p.Event.User, fallbackAuthor)
	if p.Event.ChannelType == "im" && !isSelf && p.Event.User != "" && userName != "" && userName != p.Event.User {
		h.resolver.RememberDMChannel(acctID, p.Event.Channel, p.Event.User, userName)
	}
	chName, chType := h.resolveEventChannelDisplay(ctx, rt, chMap, p.Event.Channel, p.Event.ChannelType, p.Event.User, userName, isSelf)
	resolvedReq := ""
	if evType == "slack.delegation" {
		resolvedReq = h.resolver.ResolveTextMentions(ctx, rt, cmp.Or(stripSlackBotMention(text, acct.BotUserID), text))
	}
	return slackEventEnrichment{
		UserName:        userName,
		ChannelName:     chName,
		ChannelType:     chType,
		ChannelURL:      ChannelURL(acct, p.Event.Channel),
		Permalink:       MessagePermalink(acct, p.Event.Channel, p.Event.TS, p.Event.ThreadTS),
		ResolvedText:    h.resolver.ResolveTextMentions(ctx, rt, text),
		ResolvedRequest: resolvedReq,
	}, true
}

func buildSlackDeletedEvent(
	acct AccountMeta,
	chMap ChannelMapping,
	isMapped, isDM bool,
	p eventsAPIPayload,
	tracked *trackedContextSet,
	enrich slackEventEnrichment,
) (events.Event, bool) {
	acctID := cmp.Or(acct.ID, DefaultAccountID)
	deletedTS := cmp.Or(strings.TrimSpace(p.Event.DeletedTS), strings.TrimSpace(p.Event.PreviousMessage.TS))
	threadTS := strings.TrimSpace(p.Event.PreviousMessage.ThreadTS)
	if deletedTS == "" || p.Event.Channel == "" {
		return events.Event{}, false
	}
	isTracked := tracked.Matches(acctID, p.Event.Channel, threadTS, deletedTS)
	if !isTracked && !isDM && !isMapped {
		return events.Event{}, false
	}
	threadOrTS := cmp.Or(threadTS, deletedTS)
	dedupeID := cmp.Or(p.EventID, p.Event.Channel+":"+deletedTS)
	uid := cmp.Or(p.Event.User, p.Event.PreviousMessage.User)
	chName := cmp.Or(enrich.ChannelName, chMap.ChannelName)
	chType := cmp.Or(enrich.ChannelType, strings.ToLower(strings.TrimSpace(p.Event.ChannelType)))
	chDisplay := FormatChannelDisplay(chName, chType, p.Event.Channel)
	chURL := cmp.Or(enrich.ChannelURL, ChannelURL(acct, p.Event.Channel))
	permalink := cmp.Or(enrich.Permalink, MessagePermalink(acct, p.Event.Channel, deletedTS, threadTS))
	summaryText := cmp.Or(enrich.ResolvedText, renderSlackParts(p.Event.PreviousMessage.Text, p.Event.PreviousMessage.Blocks, p.Event.PreviousMessage.Attachments))
	return events.Event{
		Type:      "slack.message_deleted",
		Severity:  "info",
		Source:    "slack:socket:" + acctID,
		Actor:     cmp.Or(enrich.UserName, uid, slackMessageFallbackAuthor(p.Event.PreviousMessage.Username, p.Event.PreviousMessage.BotProfile)),
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, p.Event.Channel, threadOrTS),
		DedupeKey: fmt.Sprintf("slack-sm:%s:del:%s", acctID, dedupeID),
		Title:     fmt.Sprintf("Slack message deleted in %s (%s)", chDisplay, acctID),
		Summary:   truncateSlackSummary(summaryText, 280),
		URL:       cmp.Or(permalink, chURL),
		Payload: map[string]any{
			"account":      acctID,
			"team_id":      acct.TeamID,
			"team_name":    acct.TeamName,
			"channel_id":   p.Event.Channel,
			"channel_name": chName,
			"channel_type": p.Event.ChannelType,
			"channel_url":  chURL,
			"permalink":    permalink,
			"user_id":      uid,
			"user_name":    enrich.UserName,
			"deleted_ts":   deletedTS,
			"ts":           deletedTS,
			"thread_ts":    threadTS,
			"tracked":      isTracked,
			"conversation": map[string]any{
				"provider":     "slack",
				"account":      acctID,
				"channel_id":   p.Event.Channel,
				"channel_name": chName,
				"channel_type": p.Event.ChannelType,
				"channel_url":  chURL,
				"permalink":    permalink,
				"user_id":      uid,
				"user_name":    enrich.UserName,
				"thread_id":    threadTS,
				"root_id":      threadOrTS,
				"message_id":   deletedTS,
				"signal":       "message_deleted",
				"is_dm":        isDM,
				"mute_scope":   fmt.Sprintf("slack:%s:%s:*", acctID, p.Event.Channel),
				"read_tool":    ReadToolName,
				"send_tool":    SendToolName,
			},
		},
	}, true
}

func buildSlackSocketEvent(
	acct AccountMeta,
	chMap ChannelMapping,
	isMapped bool,
	p eventsAPIPayload,
	tracked *trackedContextSet,
	enrich slackEventEnrichment,
) (events.Event, bool) {
	if isExternalSlackTeam(acct, p) {
		return events.Event{}, false
	}
	acctID := cmp.Or(acct.ID, DefaultAccountID)
	isDM := p.Event.ChannelType == "im" || p.Event.ChannelType == "mpim"

	if p.Event.Subtype == "message_deleted" {
		return buildSlackDeletedEvent(acct, chMap, isMapped, isDM, p, tracked, enrich)
	}
	if isIgnoredSlackSocketMessage(acct, isMapped, p) {
		return events.Event{}, false
	}

	text := renderSlackParts(p.Event.Text, p.Event.Blocks, p.Event.Attachments)
	isBotMsg := p.Event.BotID != "" || p.Event.Subtype == "bot_message"
	isBotMention := p.Event.Type == "app_mention" || (acct.BotUserID != "" && strings.Contains(text, "<@"+acct.BotUserID+">"))
	isUserMention := acct.AuthorizedUserID != "" && strings.Contains(text, "<@"+acct.AuthorizedUserID+">")
	isMention := isBotMention || isUserMention

	isTracked := tracked.Matches(acctID, p.Event.Channel, p.Event.ThreadTS, p.Event.TS)
	isSelf := acct.AuthorizedUserID != "" && p.Event.User == acct.AuthorizedUserID
	if isSelf && !isBotMention && !acct.AllowSelfEvents && !isTracked {
		return events.Event{}, false
	}

	evType, signal, sev, kindLabel, ok := classifySlackSocketMessage(isSelf, isBotMention, isMention, isDM, isMapped, isTracked)
	if !ok {
		return events.Event{}, false
	}

	threadOrTS := cmp.Or(p.Event.ThreadTS, p.Event.TS)
	chName := cmp.Or(enrich.ChannelName, chMap.ChannelName)
	chType := cmp.Or(enrich.ChannelType, strings.ToLower(strings.TrimSpace(p.Event.ChannelType)))
	chDisplay := FormatChannelDisplay(chName, chType, p.Event.Channel)
	chURL := cmp.Or(enrich.ChannelURL, ChannelURL(acct, p.Event.Channel))
	permalink := cmp.Or(enrich.Permalink, MessagePermalink(acct, p.Event.Channel, p.Event.TS, p.Event.ThreadTS))
	displayText := cmp.Or(enrich.ResolvedText, text)
	isBroadcast := hasSlackBroadcastMention(text)

	fallbackAuthor := slackMessageFallbackAuthor(p.Event.Username, p.Event.BotProfile)
	actorLabel := cmp.Or(enrich.UserName, fallbackAuthor)
	title := socketMessageTitle(kindLabel, chDisplay, acctID, actorLabel, isDM)

	payload := map[string]any{
		"account":         acctID,
		"team_id":         acct.TeamID,
		"team_name":       acct.TeamName,
		"channel_id":      p.Event.Channel,
		"channel_name":    chName,
		"channel_type":    p.Event.ChannelType,
		"channel_url":     chURL,
		"permalink":       permalink,
		"user_id":         p.Event.User,
		"user_name":       enrich.UserName,
		"self":            isSelf,
		"ts":              p.Event.TS,
		"thread_ts":       p.Event.ThreadTS,
		"reply_thread_ts": threadOrTS,
		"event_type":      p.Event.Type,
		"tracked":         isTracked,
		"direct_mention":  isMention,
		"bot_mention":     isBotMention,
		"is_broadcast":    isBroadcast,
		"conversation": map[string]any{
			"provider":              "slack",
			"account":               acctID,
			"channel_id":            p.Event.Channel,
			"channel_name":          chName,
			"channel_type":          p.Event.ChannelType,
			"channel_url":           chURL,
			"permalink":             permalink,
			"user_id":               p.Event.User,
			"user_name":             enrich.UserName,
			"thread_id":             p.Event.ThreadTS,
			"root_id":               threadOrTS,
			"message_id":            p.Event.TS,
			"signal":                signal,
			"is_self":               isSelf,
			"is_mention":            isMention,
			"is_dm":                 isDM,
			"is_delegation":         evType == "slack.delegation",
			"authorized_delegation": isSelf && isBotMention,
			"is_broadcast":          isBroadcast,
			"is_bot":                isBotMsg,
			"mute_scope":            fmt.Sprintf("slack:%s:%s:*", acctID, p.Event.Channel),
			"read_tool":             ReadToolName,
			"send_tool":             SendToolName,
		},
	}
	displayText, hasBody := populateSocketBodyPayload(payload, p, displayText, evType, text, acct, enrich)
	if !hasBody {
		return events.Event{}, false
	}
	return events.Event{
		Type:      evType,
		Severity:  sev,
		Source:    "slack:socket:" + acctID,
		Actor:     cmp.Or(actorLabel, p.Event.User),
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, p.Event.Channel, threadOrTS),
		DedupeKey: slackSocketEventDedupeKey(acctID, evType, isBotMention, p),
		Title:     title,
		Summary:   truncateSlackSummary(displayText, 280),
		URL:       cmp.Or(permalink, chURL),
		Payload:   payload,
	}, true
}

func populateSocketBodyPayload(
	payload map[string]any,
	p eventsAPIPayload,
	displayText, evType, rawText string,
	acct AccountMeta,
	enrich slackEventEnrichment,
) (string, bool) {
	if files := fileReferences(p.Event.Files); len(files) > 0 {
		payload["attachments"] = files
		displayText = cmp.Or(displayText, "Shared a file: "+files[0].Name)
	} else if displayText == "" {
		return "", false
	}
	if len(p.Event.Attachments) > 0 {
		payload["slack_attachments"] = p.Event.Attachments
	}
	if displayText != "" {
		payload["text"] = truncateSlackSummary(displayText, 4000)
	}
	if evType == "slack.delegation" {
		reqText := cmp.Or(enrich.ResolvedRequest, stripSlackBotMention(rawText, acct.BotUserID), displayText)
		payload["request"] = truncateSlackSummary(reqText, 4000)
		if acct.BotUserID != "" {
			payload["bot_user_id"] = acct.BotUserID
		}
	}
	return displayText, true
}

func socketMessageTitle(kindLabel, chDisplay, acctID, user string, isDM bool) string {
	if user == "" {
		return fmt.Sprintf("Slack %s in %s (%s)", kindLabel, chDisplay, acctID)
	}
	if isDM {
		return fmt.Sprintf("Slack %s from %s (%s)", kindLabel, user, acctID)
	}
	return fmt.Sprintf("Slack %s from %s in %s (%s)", kindLabel, user, chDisplay, acctID)
}
