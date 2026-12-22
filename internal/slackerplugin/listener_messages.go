package slackerplugin

import (
	"cmp"
	"context"
	"fmt"
	"strings"
)

func (h *ListenerHub) handleMessageEvent(ctx context.Context, rt AccountRuntime, p eventsAPIPayload) (bool, error) {
	acctID := cmp.Or(rt.ID, DefaultAccountID)
	chMap, isMapped, err := h.store.FindChannel(acctID, p.Event.Channel)
	if err != nil {
		return false, err
	}
	enrich, shouldBuild := h.enrichMessageEvent(ctx, rt, chMap, isMapped, p)
	if !shouldBuild {
		return true, nil
	}
	ev, ok := buildSlackSocketEvent(rt.AccountMeta, chMap, isMapped, p, h.tracked, enrich)
	if !ok {
		return true, nil
	}
	if _, err := h.store.AppendEvent(ev); err != nil {
		return false, err
	}
	if h.tracked != nil && (ev.Type == "slack.dm" || ev.Type == "slack.mention" || ev.Type == "slack.message" || ev.Type == "slack.delegation") {
		h.tracked.AddLocal(TrackedContext{
			Account:     acctID,
			ChannelID:   p.Event.Channel,
			ChannelType: p.Event.ChannelType,
			ThreadTS:    p.Event.ThreadTS,
			RootTS:      p.Event.TS,
		})
	}
	return true, nil
}

func isExternalSlackTeam(acct AccountMeta, p eventsAPIPayload) bool {
	if acct.TeamID == "" {
		return false
	}
	for _, tid := range []string{p.TeamID, p.Event.Team, p.Event.SourceTeam, p.Event.UserTeam} {
		if tid != "" && tid != acct.TeamID {
			return true
		}
	}
	return false
}

func hasSlackBroadcastMention(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "<!here") || strings.Contains(low, "<!channel") || strings.Contains(low, "<!everyone")
}

func stripSlackBotMention(text, botUserID string) string {
	trimmed := strings.TrimSpace(text)
	if botUserID == "" || trimmed == "" {
		return trimmed
	}
	prefix := "<@" + botUserID
	var out strings.Builder
	rest := trimmed
	for {
		idx := strings.Index(rest, prefix)
		if idx < 0 {
			out.WriteString(rest)
			break
		}
		afterPrefix := rest[idx+len(prefix):]
		if len(afterPrefix) == 0 || (afterPrefix[0] != '>' && afterPrefix[0] != '|') {
			out.WriteString(rest[:idx+len(prefix)])
			rest = afterPrefix
			continue
		}
		_, after, ok := strings.Cut(afterPrefix, ">")
		if !ok {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:idx])
		rest = after
	}
	return strings.TrimSpace(strings.Join(strings.Fields(out.String()), " "))
}

func classifySlackSocketMessage(isSelf, isBotMention, isMention, isDM, isMapped, isTracked bool) (evType, signal, sev, kindLabel string, ok bool) {
	switch {
	case isSelf && isBotMention:
		return "slack.delegation", "delegation", "warn", "bot delegation", true
	case isSelf && (isMention || isDM || isMapped || isTracked):
		return "slack.self", "self", "info", "self-message", true
	case isMention:
		return "slack.mention", "mention", "warn", "mention", true
	case isDM:
		return "slack.dm", "dm", "warn", "DM", true
	case isMapped:
		return "slack.message", "message", "info", "message", true
	case isTracked:
		return "slack.reply", "reply", "info", "reply", true
	default:
		return "", "", "", "", false
	}
}

func isIgnoredSlackSocketMessage(acct AccountMeta, isMapped bool, p eventsAPIPayload) bool {
	if acct.BotUserID != "" && p.Event.User == acct.BotUserID {
		return true
	}
	isBotMsg := p.Event.BotID != "" || p.Event.Subtype == "bot_message"
	switch p.Event.Subtype {
	case "", "file_share":
	case "bot_message":
		if !isMapped {
			return true
		}
	default:
		return true
	}
	if isBotMsg && !isMapped {
		return true
	}
	hasBody := renderSlackParts(p.Event.Text, p.Event.Blocks, p.Event.Attachments) != ""
	return (!hasBody && len(p.Event.Files) == 0) || p.Event.Channel == ""
}

func slackSocketEventDedupeKey(acctID, evType string, isBotMention bool, p eventsAPIPayload) string {
	if p.Event.TS != "" {
		switch {
		case evType == "slack.delegation":
			return fmt.Sprintf("slack-sm:%s:deleg:%s:%s", acctID, p.Event.Channel, p.Event.TS)
		case isBotMention:
			return fmt.Sprintf("slack-sm:%s:bot:%s:%s", acctID, p.Event.Channel, p.Event.TS)
		}
	}
	dedupeID := cmp.Or(p.EventID, p.Event.Channel+":"+p.Event.TS)
	return fmt.Sprintf("slack-sm:%s:%s", acctID, dedupeID)
}

func truncateSlackSummary(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-1]) + "…"
}
