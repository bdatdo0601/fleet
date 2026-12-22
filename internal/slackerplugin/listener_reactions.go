package slackerplugin

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/events"
)

func resolveReactionSpawnRule(chMap ChannelMapping, hasChannel bool, emMap EmojiMapping, hasEmoji bool, emoji string) (harness, backend, policy string) {
	if !hasChannel || !chMap.Enabled {
		return "", "", ""
	}
	if hasEmoji {
		return emMap.Harness, cmp.Or(emMap.Backend, chMap.Backend), cmp.Or(emMap.Policy, EffectiveChannelPolicy(chMap))
	}
	if chMap.Harness != "" && (len(chMap.ReactionEmojis) == 0 || slices.Contains(chMap.ReactionEmojis, emoji)) {
		return chMap.Harness, chMap.Backend, EffectiveChannelPolicy(chMap)
	}
	return "", "", ""
}

func (h *ListenerHub) emitReactionSpawn(
	ctx context.Context,
	rt AccountRuntime,
	p eventsAPIPayload,
	chMap ChannelMapping,
	emMap EmojiMapping,
	acctID, chID, msgTS, emoji, harness, backend, policy string,
) (bool, error) {
	if rt.Tokens.UserToken == "" {
		return true, fmt.Errorf("account %q missing user_token for FetchMessage", acctID)
	}
	msg, err := h.slack.FetchMessage(ctx, rt.Tokens.UserToken, chID, msgTS)
	if err != nil {
		return false, err
	}
	actorName := h.resolver.ResolveUserName(ctx, rt, p.Event.User, "")
	if msg.ChannelName == "" {
		chInfo := h.resolver.ResolveChannel(ctx, rt, chID, "")
		msg.ChannelName = cmp.Or(chMap.ChannelName, chInfo.Name)
	} else if h.store != nil {
		_ = h.store.UpsertSlackChannel(CachedSlackChannel{
			Account:   acctID,
			ChannelID: chID,
			Name:      msg.ChannelName,
		})
	}
	fallbackAuthor := slackMessageFallbackAuthor(msg.Message.Username, msg.Message.BotProfile)
	if msg.AuthorName == "" {
		msg.AuthorName = h.resolver.ResolveUserName(ctx, rt, msg.Message.User, fallbackAuthor)
	} else if msg.Message.User != "" && msg.AuthorName != "" && h.store != nil {
		_ = h.store.UpsertSlackUser(CachedSlackUser{
			Account:     acctID,
			UserID:      msg.Message.User,
			DisplayName: msg.AuthorName,
		})
	}
	msg.Message.Text = h.resolver.ResolveTextMentions(ctx, rt, msg.Message.RenderedText())
	msg.Message.Attachments = nil
	msg.Message.Blocks = nil
	if msg.Parent != nil {
		msg.Parent.Text = h.resolver.ResolveTextMentions(ctx, rt, msg.Parent.RenderedText())
		msg.Parent.Attachments = nil
		msg.Parent.Blocks = nil
	}
	msg.Permalink = cmp.Or(msg.Permalink, MessagePermalink(rt.AccountMeta, chID, msgTS, msg.Message.ThreadTS))
	chURL := ChannelURL(rt.AccountMeta, chID)
	chName := cmp.Or(msg.ChannelName, chMap.ChannelName)
	chDisplay := FormatChannelDisplay(chName, "", chID)

	rawEventID := cmp.Or(p.EventID, fmt.Sprintf("%s:%s:%s:%s", p.Event.User, chID, msgTS, emoji))
	dedupeID := rawEventID
	if acctID != DefaultAccountID {
		dedupeID = acctID + ":" + rawEventID
	}
	rev := ReactionEvent{
		EventID:   dedupeID,
		User:      p.Event.User,
		Reaction:  emoji,
		ChannelID: chID,
		MessageTS: msgTS,
	}
	spawnEv := events.Event{
		Type:      "plugin.action.spawn",
		Severity:  "info",
		Source:    "plugin:" + PluginName,
		Actor:     cmp.Or(actorName, p.Event.User),
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, chID, msgTS),
		DedupeKey: dedupeID,
		Title:     fmt.Sprintf("Slack reaction :%s: spawn in %s", emoji, chDisplay),
		URL:       cmp.Or(msg.Permalink, chURL),
		Links:     BuildSlackEventLinks(rt.AccountMeta, chID, chDisplay, msgTS, msg.Message.ThreadTS, msg.Permalink),
		Payload: map[string]any{
			"scope":       "plugin:" + PluginName,
			"dedupe_key":  dedupeID,
			"message_key": fmt.Sprintf("slack:%s:%s:%s", acctID, chID, msgTS),
			"harness":     harness,
			"backend":     backend,
			"name":        DeterministicSessionName(acctID, chID, msgTS),
			"devices":     EffectiveChannelDevices(chMap),
			"strategy":    chMap.Strategy,
			"policy":      policy,
			"repo_path":   chMap.RepoPath,
			"use_tmux":    chMap.UseTmux,
			"prompt":      FormatTaskPrompt(acctID, rev, msg, chMap, emMap),
			"meta": map[string]string{
				"account":      acctID,
				"team_id":      rt.TeamID,
				"channel_id":   chID,
				"channel_name": chName,
				"channel_url":  chURL,
				"message_ts":   msgTS,
				"thread_ts":    msg.Message.ThreadTS,
				"reaction":     emoji,
				"user_id":      p.Event.User,
				"user_name":    actorName,
				"permalink":    msg.Permalink,
			},
		},
	}
	if _, err := h.store.AppendEvent(spawnEv); err != nil {
		return false, err
	}
	return true, nil
}

func (h *ListenerHub) appendSlackReactionEvent(
	rt AccountRuntime,
	p eventsAPIPayload,
	evType, signalName, dedupeKind, acctID, chID, chName, msgTS, emoji, actorName, title, summary string,
	extraPayload, extraConv map[string]any,
) error {
	chURL := ChannelURL(rt.AccountMeta, chID)
	permalink := MessagePermalink(rt.AccountMeta, chID, msgTS, "")
	dedupeID := cmp.Or(p.EventID, fmt.Sprintf("%s:%s:%s:%s", p.Event.User, chID, msgTS, emoji))
	actorLabel := cmp.Or(actorName, p.Event.User)
	conv := map[string]any{
		"provider":     "slack",
		"account":      acctID,
		"channel_id":   chID,
		"channel_name": chName,
		"channel_url":  chURL,
		"permalink":    permalink,
		"user_id":      p.Event.User,
		"user_name":    actorName,
		"thread_id":    msgTS,
		"root_id":      msgTS,
		"message_id":   msgTS,
		"signal":       signalName,
		"is_self":      extraConv["is_self"],
		"reaction":     emoji,
		"mute_scope":   fmt.Sprintf("slack:%s:%s:*", acctID, chID),
		"read_tool":    ReadToolName,
		"send_tool":    SendToolName,
	}
	maps.Copy(conv, extraConv)
	payload := map[string]any{
		"account":      acctID,
		"team_id":      rt.TeamID,
		"team_name":    rt.TeamName,
		"channel_id":   chID,
		"channel_name": chName,
		"channel_url":  chURL,
		"permalink":    permalink,
		"ts":           msgTS,
		"reaction":     emoji,
		"user_id":      p.Event.User,
		"user_name":    actorName,
		"conversation": conv,
	}
	maps.Copy(payload, extraPayload)
	_, err := h.store.AppendEvent(events.Event{
		Type:      evType,
		Severity:  "info",
		Source:    "slack:socket:" + acctID,
		Actor:     actorLabel,
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, chID, msgTS),
		DedupeKey: fmt.Sprintf("slack-sm:%s:%s:%s", acctID, dedupeKind, dedupeID),
		Title:     title,
		Summary:   summary,
		URL:       cmp.Or(permalink, chURL),
		Payload:   payload,
	})
	return err
}

func (h *ListenerHub) emitUnmappedReaction(
	ctx context.Context,
	rt AccountRuntime,
	p eventsAPIPayload,
	chMap ChannelMapping,
	hasChannel, hasEmoji bool,
	acctID, chID, msgTS, emoji string,
) error {
	reason := "channel_not_mapped"
	if hasChannel {
		reason = "emoji_not_mapped"
	}
	actorName := h.resolver.ResolveUserName(ctx, rt, p.Event.User, "")
	chName := chMap.ChannelName
	chType := ""
	if chName == "" {
		chInfo := h.resolver.ResolveChannel(ctx, rt, chID, "")
		chName = chInfo.Name
		chType = chInfo.ChannelType
	}
	chDisplay := FormatChannelDisplay(chName, chType, chID)
	actorLabel := cmp.Or(actorName, p.Event.User)
	return h.appendSlackReactionEvent(
		rt, p,
		"slack.reaction_unmapped", "reaction_unmapped", "unmapped",
		acctID, chID, chName, msgTS, emoji, actorName,
		fmt.Sprintf("Unmapped Slack reaction :%s: from %s in %s (%s)", emoji, actorLabel, chDisplay, acctID),
		fmt.Sprintf("%s reacted with :%s: in %s (%s), which has no channel/emoji spawn rule.", actorLabel, emoji, chDisplay, reason),
		map[string]any{
			"channel_mapped":  hasChannel,
			"emoji_mapped":    hasEmoji,
			"unmapped_reason": reason,
		},
		map[string]any{
			"is_self":  true,
			"unmapped": true,
		},
	)
}

func (h *ListenerHub) emitResolutionReaction(
	ctx context.Context,
	rt AccountRuntime,
	p eventsAPIPayload,
	chMap ChannelMapping,
	hasChannel, isAuthorizedOwner bool,
	acctID, chID, msgTS, emoji string,
) error {
	isTracked := h.tracked.Matches(acctID, chID, "", msgTS)
	if !isTracked && !hasChannel {
		return nil
	}
	actorName := h.resolver.ResolveUserName(ctx, rt, p.Event.User, "")
	chName := chMap.ChannelName
	chType := ""
	if chName == "" {
		chInfo := h.resolver.ResolveChannel(ctx, rt, chID, "")
		chName = chInfo.Name
		chType = chInfo.ChannelType
	}
	chDisplay := FormatChannelDisplay(chName, chType, chID)
	actorLabel := cmp.Or(actorName, p.Event.User)
	return h.appendSlackReactionEvent(
		rt, p,
		"slack.reaction", "reaction", "react",
		acctID, chID, chName, msgTS, emoji, actorName,
		fmt.Sprintf("Slack reaction :%s: from %s in %s (%s)", emoji, actorLabel, chDisplay, acctID),
		fmt.Sprintf("%s added :%s: reaction on %s:%s", actorLabel, emoji, chDisplay, msgTS),
		map[string]any{
			"self":          isAuthorizedOwner,
			"is_resolution": true,
			"tracked":       isTracked,
		},
		map[string]any{
			"is_self":       isAuthorizedOwner,
			"is_resolution": true,
		},
	)
}

func (h *ListenerHub) handleReactionAdded(ctx context.Context, rt AccountRuntime, p eventsAPIPayload) (bool, error) {
	if p.Event.Item.Type != "message" {
		return true, nil
	}
	acctID := cmp.Or(rt.ID, DefaultAccountID)
	chID := strings.TrimSpace(p.Event.Item.Channel)
	msgTS := strings.TrimSpace(p.Event.Item.TS)
	emoji := NormalizeEmoji(p.Event.Reaction)
	if chID == "" || msgTS == "" || emoji == "" {
		return true, nil
	}

	chMap, hasChannel, err := h.store.FindChannel(acctID, chID)
	if err != nil {
		return false, err
	}
	emMap, hasEmoji, err := h.store.FindEmoji(emoji)
	if err != nil {
		return false, err
	}

	isAuthorizedOwner := rt.AuthorizedUserID != "" && p.Event.User == rt.AuthorizedUserID
	if isAuthorizedOwner {
		harness, backend, policy := resolveReactionSpawnRule(chMap, hasChannel, emMap, hasEmoji, emoji)
		if harness != "" {
			if ack, sErr := h.emitReactionSpawn(ctx, rt, p, chMap, emMap, acctID, chID, msgTS, emoji, harness, backend, policy); sErr != nil || !ack {
				return ack, sErr
			}
		} else if !isResolutionEmoji(emoji) {
			if uErr := h.emitUnmappedReaction(ctx, rt, p, chMap, hasChannel, hasEmoji, acctID, chID, msgTS, emoji); uErr != nil {
				return false, uErr
			}
		}
	}

	if isResolutionEmoji(emoji) {
		if rErr := h.emitResolutionReaction(ctx, rt, p, chMap, hasChannel, isAuthorizedOwner, acctID, chID, msgTS, emoji); rErr != nil {
			return false, rErr
		}
	}
	return true, nil
}
