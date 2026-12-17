package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func (e *Engine) handleDiscordSlashCommand(ctx context.Context, tok, fleetCh, discChannelID, content string, replyParent *Message) bool {
	trimmed := strings.TrimSpace(content)
	if strings.EqualFold(trimmed, "/new") || strings.EqualFold(trimmed, "/reset") {
		if ch, err := e.resetChannelInternal(ctx, fleetCh, false, "discord"); err == nil {
			msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, buildContextClearedDiscordPayload(ch, "discord", false))
			e.warnErr("discord context cleared reply failed", pErr, "channel_id", fleetCh)
			if pErr == nil && msgID != "" {
				e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(ch.ID, discChannelID, msgID), "channel_id", ch.ID)
			}
		}
		return true
	}
	if strings.EqualFold(trimmed, "/topics") {
		e.handleDiscordTopicsCmd(ctx, tok, fleetCh, discChannelID)
		return true
	}
	if strings.EqualFold(trimmed, "/done") || strings.HasPrefix(strings.ToLower(trimmed), "/done ") {
		arg := strings.TrimSpace(trimmed[5:])
		e.handleDiscordDoneCmd(ctx, tok, fleetCh, discChannelID, arg)
		return true
	}
	if srcToks, dstTok, isMerge := parseMergeCommand(trimmed); isMerge {
		e.handleDiscordMergeCmd(ctx, tok, fleetCh, discChannelID, srcToks, dstTok, replyParent)
		return true
	}
	if action, scope, matched := parseDiscordAutoApproveCmd(content); matched {
		e.handleDiscordAutoApproveCmd(ctx, tok, fleetCh, discChannelID, action, scope)
		return true
	}
	if slot, value, matched := parseDiscordModelCmd(content); matched {
		e.handleDiscordModelCmd(ctx, tok, fleetCh, discChannelID, slot, value)
		return true
	}
	if arg, isLoc := parseDiscordLocationCmd(trimmed); isLoc {
		e.handleDiscordLocationCmd(ctx, tok, fleetCh, discChannelID, arg)
		return true
	}
	return false
}

func parseDiscordLocationCmd(trimmed string) (string, bool) {
	lower := strings.ToLower(trimmed)
	switch {
	case lower == "/loc" || lower == "/location":
		return "", true
	case strings.HasPrefix(lower, "/loc "):
		return strings.TrimSpace(trimmed[5:]), true
	case strings.HasPrefix(lower, "/location "):
		return strings.TrimSpace(trimmed[10:]), true
	default:
		return "", false
	}
}

func (e *Engine) handleDiscordLocationCmd(ctx context.Context, tok, fleetCh, discChannelID, arg string) {
	var msg string
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "", "status":
		res := e.ResolveUserLocation(nil)
		if res.Available && res.Location != nil {
			msg = fmt.Sprintf("📍 **Location (%s):** %s\nTimezone: `%s` (%s)", res.Status, formatLocationSummary(res), res.Timezone, res.LocalTime)
		} else {
			msg = fmt.Sprintf("📍 **Location:** %s (not enabled)\nTip: `/loc <city or lat,lng>` to set, or `/loc clear` to remove.", res.Status)
		}
		if len(res.HomeAirports) > 0 {
			msg += "\nHome airports: `" + strings.Join(res.HomeAirports, ", ") + "`"
		}
	case "clear", "off":
		res, err := e.ClearUserLocation()
		switch {
		case err != nil:
			msg = "Failed to clear location: " + err.Error()
		case res.Status == "home_default":
			msg = fmt.Sprintf("📍 Cleared live/cached location (falling back to home default: %s).", formatLocationSummary(res))
		default:
			msg = "📍 Location sharing cleared."
		}
	default:
		loc, err := ParseLocationString(arg)
		if err != nil {
			msg = "Invalid location: " + err.Error()
		} else {
			loc.Source = "discord_manual"
			loc.Device = "discord"
			res, sErr := e.SetUserLocation(ctx, loc)
			if sErr != nil {
				msg = "Failed to save location: " + sErr.Error()
			} else {
				msg = fmt.Sprintf("📍 Location set: **%s**", formatLocationSummary(res))
			}
		}
	}
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": msg})
	e.warnErr("discord /loc reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func (e *Engine) handleDiscordTopicsCmd(ctx context.Context, tok, fleetCh, discChannelID string) {
	topics, err := e.ListChannelTopics(fleetCh, false)
	if err != nil {
		return
	}
	var msg string
	if len(topics) == 0 {
		msg = fmt.Sprintf("No ongoing topics in `#%s`.", fleetCh)
	} else {
		var b strings.Builder
		fmt.Fprintf(&b, "**Ongoing topics in `#%s` (%d):**\n", fleetCh, len(topics))
		for _, t := range topics {
			fmt.Fprintf(&b, "- `$%s` — %s *(state: %s)*\n", t.Slug, t.Title, t.AttentionState)
		}
		b.WriteString("Tip: start with `$slug` to continue a topic, `/new <prompt>` for a fresh one, `/done $slug` to close, or `/merge $src $dst` to combine.")
		msg = b.String()
	}
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": msg})
	e.warnErr("discord /topics reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func (e *Engine) handleDiscordDoneCmd(ctx context.Context, tok, fleetCh, discChannelID, arg string) {
	ch, err := e.store.GetChannel(fleetCh)
	if err != nil {
		return
	}
	topics, err := e.store.ListTopics(ch.ID, ch.ContextEpoch, false)
	if err != nil || len(topics) == 0 {
		_, cErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": fmt.Sprintf("No ongoing topics in `#%s`.", fleetCh)})
		e.warnErr("discord /done empty reply failed", cErr, "channel_id", fleetCh)
		return
	}
	aliases := e.store.ListTopicAliases(ch.ID, ch.ContextEpoch)
	var target *Topic
	if clean := strings.TrimSpace(arg); clean != "" {
		target = resolveTopicByTokenWithAliases(topics, aliases, clean)
	} else {
		target = &topics[0]
	}
	if target == nil {
		_, cErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": fmt.Sprintf("Topic %q not found in `#%s`.", arg, fleetCh)})
		e.warnErr("discord /done not-found reply failed", cErr, "channel_id", fleetCh)
		return
	}
	done := TopicStatusDone
	if updated, uErr := e.UpdateChannelTopic(ctx, target.ID, TopicPatch{Status: &done}); uErr == nil {
		msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{
			"content": fmt.Sprintf("Marked `$%s` (%s) as done.", updated.Slug, updated.Title),
		})
		e.warnErr("discord /done reply failed", pErr, "channel_id", fleetCh)
		if pErr == nil && msgID != "" {
			e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
		}
	}
}

func (e *Engine) resolveDiscordTopicToken(fleetCh string, topics []Topic, aliases map[string]string, tok string) *Topic {
	if top := resolveTopicByTokenWithAliases(topics, aliases, tok); top != nil {
		return top
	}
	if top, err := e.store.FindTopicByRefAnyChannel(tok); err == nil && top != nil {
		return top
	}
	_ = fleetCh
	return nil
}

func (e *Engine) handleDiscordMergeCmd(ctx context.Context, tok, fleetCh, discChannelID string, srcToks []string, dstTok string, replyParent *Message) {
	ch, err := e.store.GetChannel(fleetCh)
	if err != nil {
		return
	}
	topics, _ := e.store.ListTopics(ch.ID, ch.ContextEpoch, true)
	aliases := e.store.ListTopicAliases(ch.ID, ch.ContextEpoch)
	var srcIDs []string
	for _, sTok := range srcToks {
		if s := e.resolveDiscordTopicToken(fleetCh, topics, aliases, sTok); s != nil {
			srcIDs = append(srcIDs, s.ID)
		}
	}
	if len(srcIDs) == 0 && len(srcToks) == 0 && replyParent != nil && replyParent.TopicID != "" {
		srcIDs = append(srcIDs, replyParent.TopicID)
	}
	dst := e.resolveDiscordTopicToken(fleetCh, topics, aliases, dstTok)
	var outMsg string
	if len(srcIDs) == 0 || dst == nil {
		outMsg = "Usage: `/merge $source [$source2 ...] $target` (or reply to a topic message with `/merge $target`)."
	} else if merged, mergedSources, mErr := e.MergeTopicsBatch(ctx, srcIDs, dst.ID, ""); mErr != nil {
		outMsg = fmt.Sprintf("Merge failed: %v", mErr)
	} else {
		slugs := make([]string, 0, len(mergedSources))
		for _, ms := range mergedSources {
			slugs = append(slugs, "`$"+ms.Slug+"`")
		}
		outMsg = fmt.Sprintf("Merged %s into `**$%s**` (%s).", strings.Join(slugs, ", "), merged.Slug, merged.Title)
	}
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, map[string]any{"content": outMsg})
	e.warnErr("discord /merge reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func parseDiscordAutoApproveCmd(content string) (action, scope string, matched bool) {
	fields := strings.Fields(strings.TrimSpace(content))
	if len(fields) == 0 || !isAutoApproveDirective(strings.ToLower(strings.TrimPrefix(fields[0], "/"))) || !strings.HasPrefix(fields[0], "/") {
		return "", "", false
	}
	rest := fields[1:]
	switch len(rest) {
	case 0:
		return "status", "all", true
	case 1:
		switch strings.ToLower(rest[0]) {
		case "status":
			return "status", "all", true
		case "on", "true", "enable":
			return "on", "global", true
		case "off", "false", "disable":
			return "off", "all", true
		case "discord":
			return "status", "discord", true
		}
	case 2:
		if strings.ToLower(rest[0]) == "discord" {
			switch strings.ToLower(rest[1]) {
			case "status":
				return "status", "discord", true
			case "on", "true", "enable":
				return "on", "discord", true
			case "off", "false", "disable":
				return "off", "discord", true
			}
		}
	}
	return "", "", false
}

func boolOnOff(v bool) string {
	if v {
		return "ON (HITL bypassed)"
	}
	return "OFF (HITL required)"
}

func buildAutoApproveDiscordPayload(chID, action, scope string, view ConfigView) map[string]any {
	title := "🛡️ Auto-Approve Status"
	color := 0x0284c7
	desc := "Current Human-in-the-Loop (HITL) bypass settings."
	switch action {
	case "on":
		title = "⚡ Auto-Approve Enabled"
		color = 0xf59e0b
		if scope == "discord" {
			desc = "Discord turns now **bypass HITL approvals** automatically (Web Console turns keep existing policy)."
		} else {
			desc = "All assistant turns (Web & Discord) now **bypass HITL tool and frontier escalation approvals** automatically."
		}
	case "off":
		title = "🛡️ Auto-Approve Disabled"
		color = 0x22c55e
		if scope == "discord" {
			desc = "Discord auto-approve disabled; Discord turns follow global policy."
		} else {
			desc = "Global and Discord auto-approve disabled; sensitive tools and frontier escalations require HITL approval."
		}
	}
	desc += "\n\nCommands: `/auto-approve on|off|status`, `/auto-approve discord on|off`, or prefix a message with `/auto-approve <prompt>` (alias `/yolo`) for a single turn."
	return map[string]any{
		"embeds": []map[string]any{{
			"title":       title,
			"description": desc,
			"color":       color,
			"fields": []map[string]any{
				{"name": "Global Auto-Approve", "value": boolOnOff(view.AutoApprove), "inline": true},
				{"name": "Discord Auto-Approve", "value": boolOnOff(view.Discord.AutoApprove), "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · #" + chID},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
	}
}

func (e *Engine) handleDiscordAutoApproveCmd(ctx context.Context, tok, fleetCh, discChannelID, action, scope string) {
	var view ConfigView
	var err error
	switch action {
	case "on":
		val := true
		if scope == "discord" {
			view, err = e.SetAutoApprove(nil, &val)
		} else {
			view, err = e.SetAutoApprove(&val, nil)
		}
	case "off":
		val := false
		if scope == "discord" {
			view, err = e.SetAutoApprove(nil, &val)
		} else {
			view, err = e.SetAutoApprove(&val, &val)
		}
	default:
		view = e.ConfigView()
	}
	if err != nil {
		return
	}
	payload := buildAutoApproveDiscordPayload(fleetCh, action, scope, view)
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, payload)
	e.warnErr("discord auto-approve reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func parseDiscordModelCmd(content string) (slot, value string, matched bool) {
	fields := strings.Fields(strings.TrimSpace(content))
	if len(fields) == 0 || !strings.EqualFold(fields[0], "/model") {
		return "", "", false
	}
	rest := fields[1:]
	switch len(rest) {
	case 0:
		return "status", "", true
	case 1:
		if strings.EqualFold(rest[0], "status") || strings.EqualFold(rest[0], "list") {
			return "status", "", true
		}
		return "default_chat", rest[0], true
	case 2:
		slotName := strings.ToLower(strings.TrimSpace(rest[0]))
		switch slotName {
		case "default", "chat", "default_chat":
			return "default_chat", rest[1], true
		case "fast", "frontier", "observer", "reflector", "decision":
			return slotName, rest[1], true
		case "routing", "routing_mode":
			return "routing_mode", rest[1], true
		}
	}
	return "", "", false
}

func buildModelUpdateForSlot(slot, value string) ModelUpdate {
	switch slot {
	case "default_chat":
		return ModelUpdate{DefaultChat: &value}
	case "fast":
		return ModelUpdate{Fast: &value}
	case "frontier":
		return ModelUpdate{Frontier: &value}
	case "observer":
		return ModelUpdate{Observer: &value}
	case "reflector":
		return ModelUpdate{Reflector: &value}
	case "ui":
		return ModelUpdate{UI: &value}
	case "decision":
		return ModelUpdate{Decision: &value}
	case "routing_mode":
		return ModelUpdate{RoutingMode: &value}
	default:
		return ModelUpdate{}
	}
}

func buildModelDiscordPayload(chID, title, desc string, color int, view ConfigView) map[string]any {
	return map[string]any{
		"embeds": []map[string]any{{
			"title":       title,
			"description": desc + "\n\nCommands: `/model` (status), `/model <alias|slug>` (switch default chat model), or `/model <fast|frontier|observer|reflector|decision|routing> <value>`.",
			"color":       color,
			"fields": []map[string]any{
				{"name": "Default Chat", "value": "`" + view.Models.DefaultChat + "`", "inline": true},
				{"name": "Fast", "value": "`" + view.Models.Fast + "`", "inline": true},
				{"name": "Frontier (Routing)", "value": fmt.Sprintf("`%s` (`%s`)", view.Models.Frontier, view.Routing.Mode), "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · #" + chID},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
	}
}

func (e *Engine) handleDiscordModelCmd(ctx context.Context, tok, fleetCh, discChannelID, slot, value string) {
	var payload map[string]any
	if slot == "status" {
		view := e.ConfigView()
		payload = buildModelDiscordPayload(fleetCh, "Assistant Models", "Current persistent model slots in `assistant.json`.", 0x3B82F6, view)
	} else {
		view, err := e.UpdateModels(ctx, buildModelUpdateForSlot(slot, value), true)
		if err != nil {
			payload = buildModelDiscordPayload(fleetCh, "Model Switch Failed", fmt.Sprintf("Could not update `%s` to `%s`: %v", slot, value, err), 0xEF4444, e.ConfigView())
		} else {
			payload = buildModelDiscordPayload(fleetCh, "Assistant Model Updated", fmt.Sprintf("Updated `%s` in `assistant.json`.", slot), 0x22C55E, view)
		}
	}
	msgID, pErr := e.discordClient().CreateMessage(ctx, tok, discChannelID, payload)
	e.warnErr("discord /model reply failed", pErr, "channel_id", fleetCh)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(fleetCh, discChannelID, msgID), "channel_id", fleetCh)
	}
}

func buildContextClearedDiscordPayload(ch Channel, origin string, clearHistory bool) map[string]any {
	var desc string
	switch {
	case origin == "discord":
		desc = "Conversation context was cleared in **Discord**. Messages above this note are no longer part of active context.\n\n*Discord history and long-term memory are preserved.*"
	case clearHistory:
		desc = "Conversation context and Fleet Console thread were cleared in **Fleet Console**. Messages above this note are no longer part of active context.\n\n*Discord history and long-term memory are preserved.*"
	default:
		desc = "Conversation context was cleared in **Fleet Console**. Messages above this note are no longer part of active context.\n\n*Discord history and long-term memory are preserved.*"
	}
	return map[string]any{
		"flags": discordFlagSuppressNotifications,
		"embeds": []map[string]any{{
			"title":       "🧹 Context Cleared — New Conversation",
			"description": desc,
			"color":       0x8b5cf6,
			"footer":      map[string]string{"text": fmt.Sprintf("Fleet Assistant · #%s · Context #%d", ch.ID, ch.ContextEpoch)},
			"timestamp":   time.Now().UTC().Format(time.RFC3339),
		}},
	}
}

func (e *Engine) postDiscordContextCleared(ctx context.Context, cfg Config, ch Channel, origin string, clearHistory bool) {
	if !cfg.Discord.Enabled {
		return
	}
	discChannelID := cfg.Discord.Channels[ch.ID]
	if discChannelID == "" {
		return
	}
	postCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := e.resolveDiscordBotToken(postCtx, cfg.Discord)
	if err != nil {
		return
	}
	payload := buildContextClearedDiscordPayload(ch, origin, clearHistory)
	msgID, pErr := e.discordClient().CreateMessage(postCtx, tok, discChannelID, payload)
	e.warnErr("discord context cleared delivery failed", pErr, "channel_id", ch.ID)
	if pErr == nil && msgID != "" {
		e.warnErr("set discord cursor failed", e.store.SetDiscordCursor(ch.ID, discChannelID, msgID), "channel_id", ch.ID)
	}
}
