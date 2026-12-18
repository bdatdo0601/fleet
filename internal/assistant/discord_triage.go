package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
)

func (e *Engine) handleDiscordTriageInteraction(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction, rest string) {
	parts := strings.SplitN(rest, ":", 2)
	if len(parts) != 2 {
		return
	}
	rawAction, digestID := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	execAction := rawAction
	if rawAction == "open" {
		execAction = "open_thread"
	}
	res, err := e.ExecuteDigestAction(ctx, digestID, execAction, "", "", 0, 0)
	if err != nil {
		e.warnErr("discord triage error reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Triage action failed: " + err.Error(), "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	var updatedMsg *Message
	if item, ok := res["item"].(BriefingItem); ok && item.BriefingMessageID > 0 {
		updatedMsg, _ = e.store.GetMessageByID(item.BriefingMessageID)
	}
	if updatedMsg != nil {
		deepLink := buildFleetMessageDeepLink(cfg.FleetBaseURL, updatedMsg.ChannelID, "", updatedMsg.ID)
		rows := buildDiscordTriageBriefingRows(*updatedMsg, deepLink)
		e.warnErr("discord triage update reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 7,
			"data": map[string]any{"components": rows},
		}), "interaction_id", inter.ID, "digest_id", digestID)
		return
	}
	e.warnErr("discord triage ack reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 4,
		"data": map[string]any{"content": fmt.Sprintf("Updated briefing item (%s).", execAction), "flags": 64},
	}), "interaction_id", inter.ID, "digest_id", digestID)
}

func messageHasTriageBriefingWidget(widgets []WidgetPayload) bool {
	for _, w := range widgets {
		if w.Kind == "triage_briefing" {
			return true
		}
	}
	return false
}

func buildDiscordTriageBriefingRowsFromMaps(items []map[string]any, deepLink string) []map[string]any {
	var rows []map[string]any
	for idx, entry := range items {
		if len(rows) >= 4 {
			break
		}
		if row, ok := buildDiscordTriageBriefingRow(idx, entry); ok {
			rows = append(rows, row)
		}
	}
	if deepLink != "" {
		rows = append(rows, buildDiscordActionRow([]map[string]any{buildDiscordLinkButton(deepLink)})...)
	}
	return rows
}

func buildDiscordTriageBriefingRows(msg Message, deepLink string) []map[string]any {
	for _, w := range msg.Widgets {
		if w.Kind != "triage_briefing" {
			continue
		}
		dataMap, ok := w.Data.(map[string]any)
		if !ok {
			continue
		}
		return buildDiscordTriageBriefingRowsFromMaps(extractTriageBriefingItems(dataMap), deepLink)
	}
	return buildDiscordTriageBriefingRowsFromMaps(nil, deepLink)
}

func buildDiscordTriageBriefingRow(idx int, raw any) (map[string]any, bool) {
	entry, ok := raw.(map[string]any)
	if !ok {
		return nil, false
	}
	did := strings.TrimSpace(strVal(entry["digest_id"]))
	if did == "" {
		return nil, false
	}
	prefix := fmt.Sprintf("#%d ", idx+1)
	status := strings.ToLower(cmp.Or(strings.TrimSpace(strVal(entry["status"])), "open"))
	if status == "open" {
		return map[string]any{
			"type": 1,
			"components": []map[string]any{
				{"type": 2, "style": 1, "label": prefix + "Open thread", "custom_id": "triage:open:" + did},
				{"type": 2, "style": 2, "label": prefix + "Investigate", "custom_id": "triage:investigate:" + did},
				{"type": 2, "style": 3, "label": prefix + "Done", "custom_id": "triage:done:" + did},
			},
		}, true
	}
	lbl := prefix + strings.ToUpper(status[:1]) + status[1:]
	if slug := strings.TrimSpace(strVal(entry["topic_slug"])); slug != "" {
		lbl += " $" + slug
	}
	return map[string]any{
		"type": 1,
		"components": []map[string]any{
			{"type": 2, "style": 2, "label": truncateText("✓ "+lbl, 80), "custom_id": "triage_noop:" + did, "disabled": true},
		},
	}, true
}

func (e *Engine) syncSingleDiscordWidgetRef(ctx context.Context, cfg Config, tok string, api *discordAPI, msgByID map[int64]Message, ref ExternalMessageRef, cleanSkip string) {
	if cleanSkip != "" && ref.ExternalID == cleanSkip {
		return
	}
	msg, ok := msgByID[ref.MessageID]
	if !ok {
		return
	}
	if !ref.HasComponents && !hasActionableChoiceWidgets(msg.Widgets) && !messageHasTriageBriefingWidget(msg.Widgets) {
		return
	}
	discChID := cmp.Or(strings.TrimSpace(ref.ExternalChannelID), strings.TrimSpace(cfg.Discord.Channels[ref.ChannelID]))
	if discChID == "" {
		return
	}
	deepLink := buildFleetMessageDeepLink(cfg.Discord.FleetBaseURL, msg.ChannelID, msg.TopicID, msg.ID)
	rows := buildResolvedDiscordChoiceRows(msg, deepLink)
	if editErr := api.EditMessage(ctx, tok, discChID, ref.ExternalID, map[string]any{"components": rows}); editErr != nil && !isDiscordNotFoundErr(editErr) {
		e.warnErr("discord widget action sync edit failed", editErr, "message_id", msg.ID, "discord_message_id", ref.ExternalID)
	}
}

func extractTriageBriefingItems(dataMap map[string]any) []map[string]any {
	rawItems, ok := dataMap["items"].([]any)
	if !ok || len(rawItems) == 0 {
		return nil
	}
	items := make([]map[string]any, 0, len(rawItems))
	for _, entry := range rawItems {
		if m, ok := entry.(map[string]any); ok {
			items = append(items, m)
		}
	}
	return items
}
