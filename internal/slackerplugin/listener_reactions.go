package slackerplugin

import (
	"cmp"
	"context"
	"fmt"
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
	if msg.AuthorName == "" && msg.Message.User != "" {
		msg.AuthorName = h.resolver.ResolveUserName(ctx, rt, msg.Message.User, msg.Message.Username)
	} else if msg.Message.User != "" && msg.AuthorName != "" && h.store != nil {
		_ = h.store.UpsertSlackUser(CachedSlackUser{
			Account:     acctID,
			UserID:      msg.Message.User,
			DisplayName: msg.AuthorName,
		})
	}
	msg.Message.Text = h.resolver.ResolveTextMentions(ctx, rt, msg.Message.Text)
	if msg.Parent != nil {
		msg.Parent.Text = h.resolver.ResolveTextMentions(ctx, rt, msg.Parent.Text)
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
	chURL := ChannelURL(rt.AccountMeta, chID)
	permalink := MessagePermalink(rt.AccountMeta, chID, msgTS, "")
	dedupeID := cmp.Or(p.EventID, fmt.Sprintf("%s:%s:%s:%s", p.Event.User, chID, msgTS, emoji))
	chDisplay := FormatChannelDisplay(chName, chType, chID)
	actorLabel := cmp.Or(actorName, p.Event.User)
	_, err := h.store.AppendEvent(events.Event{
		Type:      "slack.reaction_unmapped",
		Severity:  "info",
		Source:    "slack:socket:" + acctID,
		Actor:     actorLabel,
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, chID, msgTS),
		DedupeKey: fmt.Sprintf("slack-sm:%s:unmapped:%s", acctID, dedupeID),
		Title:     fmt.Sprintf("Unmapped Slack reaction :%s: from %s in %s (%s)", emoji, actorLabel, chDisplay, acctID),
		Summary:   fmt.Sprintf("%s reacted with :%s: in %s (%s), which has no channel/emoji spawn rule.", actorLabel, emoji, chDisplay, reason),
		URL:       cmp.Or(permalink, chURL),
		Payload: map[string]any{
			"account":         acctID,
			"channel_id":      chID,
			"channel_name":    chName,
			"channel_url":     chURL,
			"permalink":       permalink,
			"ts":              msgTS,
			"reaction":        emoji,
			"user_id":         p.Event.User,
			"user_name":       actorName,
			"channel_mapped":  hasChannel,
			"emoji_mapped":    hasEmoji,
			"unmapped_reason": reason,
			"conversation": map[string]any{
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
				"signal":       "reaction_unmapped",
				"is_self":      true,
				"reaction":     emoji,
				"unmapped":     true,
				"mute_scope":   fmt.Sprintf("slack:%s:%s:*", acctID, chID),
				"read_tool":    ReadToolName,
				"send_tool":    SendToolName,
			},
		},
	})
	return err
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
	chURL := ChannelURL(rt.AccountMeta, chID)
	permalink := MessagePermalink(rt.AccountMeta, chID, msgTS, "")
	dedupeID := cmp.Or(p.EventID, fmt.Sprintf("%s:%s:%s:%s", p.Event.User, chID, msgTS, emoji))
	chDisplay := FormatChannelDisplay(chName, chType, chID)
	actorLabel := cmp.Or(actorName, p.Event.User)
	_, err := h.store.AppendEvent(events.Event{
		Type:      "slack.reaction",
		Severity:  "info",
		Source:    "slack:socket:" + acctID,
		Actor:     actorLabel,
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, chID, msgTS),
		DedupeKey: fmt.Sprintf("slack-sm:%s:react:%s", acctID, dedupeID),
		Title:     fmt.Sprintf("Slack reaction :%s: from %s in %s (%s)", emoji, actorLabel, chDisplay, acctID),
		Summary:   fmt.Sprintf("%s added :%s: reaction on %s:%s", actorLabel, emoji, chDisplay, msgTS),
		URL:       cmp.Or(permalink, chURL),
		Payload: map[string]any{
			"account":       acctID,
			"team_id":       rt.TeamID,
			"team_name":     rt.TeamName,
			"channel_id":    chID,
			"channel_name":  chName,
			"channel_url":   chURL,
			"permalink":     permalink,
			"ts":            msgTS,
			"reaction":      emoji,
			"user_id":       p.Event.User,
			"user_name":     actorName,
			"self":          isAuthorizedOwner,
			"is_resolution": true,
			"tracked":       isTracked,
			"conversation": map[string]any{
				"provider":      "slack",
				"account":       acctID,
				"channel_id":    chID,
				"channel_name":  chName,
				"channel_url":   chURL,
				"permalink":     permalink,
				"user_id":       p.Event.User,
				"user_name":     actorName,
				"thread_id":     msgTS,
				"root_id":       msgTS,
				"message_id":    msgTS,
				"signal":        "reaction",
				"is_self":       isAuthorizedOwner,
				"is_resolution": true,
				"reaction":      emoji,
				"mute_scope":    fmt.Sprintf("slack:%s:%s:*", acctID, chID),
				"read_tool":     ReadToolName,
				"send_tool":     SendToolName,
			},
		},
	})
	return err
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
