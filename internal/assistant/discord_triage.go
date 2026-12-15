package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"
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
	if item, ok := res["item"].(DigestItem); ok && item.BriefingMessageID > 0 {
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

func buildDiscordTriageBriefingRows(msg Message, deepLink string) []map[string]any {
	var rows []map[string]any
	for _, w := range msg.Widgets {
		if w.Kind != "triage_briefing" {
			continue
		}
		dataMap, ok := w.Data.(map[string]any)
		if !ok {
			continue
		}
		rawItems, ok := dataMap["items"].([]any)
		if !ok {
			continue
		}
		for idx, raw := range rawItems {
			if len(rows) >= 4 {
				break
			}
			row, ok := buildDiscordTriageBriefingRow(idx, raw)
			if ok {
				rows = append(rows, row)
			}
		}
		break
	}
	if deepLink != "" {
		rows = append(rows, buildDiscordActionRow([]map[string]any{buildDiscordLinkButton(deepLink)})...)
	}
	return rows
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

func (e *Engine) resolveTriageBriefingDeliveryWithGate(
	ctx context.Context,
	cfg Config,
	channelID, mode, title, preview string,
	hasUrgent bool,
	now time.Time,
) (NotificationDecision, string, string) {
	pol := effectiveChannelAlertPolicy(cfg.Events.Alerting, channelID)
	quietNow := inQuietHours(cfg.Events, now)
	digestPing := cfg.Events.Proactive.DigestPing != nil && *cfg.Events.Proactive.DigestPing
	isBriefingSilent := mode == "briefing" && !digestPing && !hasUrgent
	viewingTarget, activeOther := e.resolveTurnPresenceState(now, channelID, "", e.IsWebUserViewing(now))
	var turnAlert *TurnAlertOverride
	actorType := ActorTypePolicy
	actorID := "flowchart"
	if !isBriefingSilent && shouldRunUnifiedNotifyGate(cfg, pol, "event_digest", "", false, hasUrgent) && (title != "" || preview != "") {
		gate := e.evaluateNotificationGateWithJev(ctx, pol, notificationGateInput{
			Kind:          NotifyKindTurn,
			ChannelID:     channelID,
			ChannelNotes:  pol.Notes,
			TriggerSource: "event_digest",
			Title:         title,
			Preview:       preview,
			Actionable:    true,
			TimeSensitive: hasUrgent,
			QuietHours:    quietNow,
			WebViewing:    viewingTarget,
		}, now)
		if gate.Choice != "" {
			turnAlert = mapSystem1ChoiceToTurnAlert(gate.Choice, gate.Reason)
			actorType = gate.ActorType
			actorID = gate.ActorID
		}
	}
	dec := evaluateNotificationFlowchart(NotificationEvalInput{
		Kind:             NotifyKindTurn,
		ChannelID:        channelID,
		TriggerSource:    "event_digest",
		Actionable:       !isBriefingSilent,
		TimeSensitive:    hasUrgent,
		Urgent:           hasUrgent,
		FYI:              isBriefingSilent,
		TurnStaticAllow:  !isBriefingSilent && mode != "briefing",
		TurnAlert:        turnAlert,
		HasDiscordCh:     true,
		MirrorAllowed:    true,
		WebViewingTarget: viewingTarget,
		WebActiveOther:   activeOther,
		QuietHours:       quietNow,
		ChannelPolicy:    pol,
		Now:              now,
		BaseReason:       "triage_briefing",
	}, cfg.Discord.AuthorizedUserID)
	return dec, actorType, actorID
}

func (e *Engine) mirrorTriageBriefingToDiscordWithDecision(ctx context.Context, cfg Config, msg Message, dec NotificationDecision) (mirrored bool, loud bool) {
	if e == nil || e.store == nil || msg.ID <= 0 {
		return false, false
	}
	if dec.Action == NotifyActionDrop {
		return false, false
	}
	silent := dec.Silent
	loud = !silent
	if !cfg.Discord.Enabled {
		return false, loud
	}
	discChID := resolveDiscordTargetChannelID(cfg.Discord, msg.ChannelID, true)
	if discChID == "" {
		return false, loud
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := e.resolveDiscordBotToken(reqCtx, cfg.Discord)
	if err != nil || tok == "" {
		return false, loud
	}
	deepLink := buildFleetMessageDeepLink(cfg.Discord.FleetBaseURL, msg.ChannelID, "", msg.ID)
	rows := buildDiscordTriageBriefingRows(msg, deepLink)
	chunks := splitDiscordContent(msg.Content, 1900)
	if len(chunks) == 0 {
		chunks = []string{"Triage Briefing"}
	}
	e.deliverDiscordMirrorChunks(reqCtx, tok, msg.ChannelID, "", msg.ID, discChID, deepLink, "", chunks, nil, rows, nil, silent)
	return true, loud
}

func (e *Engine) syncMergedTriageBriefingToDiscordWithDecision(ctx context.Context, cfg Config, msg Message, dec NotificationDecision) (mirrored bool, loud bool) {
	if e == nil || e.store == nil || msg.ID <= 0 {
		return false, false
	}
	refs, err := e.store.ListExternalMessageRefsByMessageIDs("discord", []int64{msg.ID})
	if err != nil || len(refs) == 0 {
		return e.mirrorTriageBriefingToDiscordWithDecision(ctx, cfg, msg, dec)
	}
	if !cfg.Discord.Enabled {
		return false, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := e.resolveDiscordBotToken(reqCtx, cfg.Discord)
	if err != nil || tok == "" {
		return false, false
	}
	api := e.discordClient()
	deepLink := buildFleetMessageDeepLink(cfg.Discord.FleetBaseURL, msg.ChannelID, "", msg.ID)
	rows := buildDiscordTriageBriefingRows(msg, deepLink)
	chunks := splitDiscordContent(msg.Content, 1900)
	if len(chunks) == 0 {
		chunks = []string{"Triage Briefing"}
	}
	targetRef := refs[len(refs)-1]
	discChID := cmp.Or(strings.TrimSpace(targetRef.ExternalChannelID), resolveDiscordTargetChannelID(cfg.Discord, msg.ChannelID, true))
	if discChID == "" {
		return false, false
	}
	bodyText := chunks[0]
	if len(chunks) > 1 {
		bodyText = truncateText(msg.Content, 1900)
	}
	if editErr := api.EditMessage(reqCtx, tok, discChID, targetRef.ExternalID, map[string]any{
		"content":    bodyText,
		"components": rows,
	}); editErr != nil {
		if isDiscordNotFoundErr(editErr) {
			return e.mirrorTriageBriefingToDiscordWithDecision(ctx, cfg, msg, dec)
		}
		e.warnErr("discord merged triage briefing edit failed", editErr, "message_id", msg.ID, "discord_message_id", targetRef.ExternalID)
		return false, false
	}
	return true, false
}
