package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

func (e *Engine) handleDiscordInteraction(ctx context.Context, tok string, cfg DiscordConfig, inter discordInteraction) {
	if inter.Type != 3 {
		return
	}
	actorID := inter.User.ID
	if actorID == "" && inter.Member != nil {
		actorID = inter.Member.User.ID
	}
	api := e.discordClient()
	if actorID == "" || actorID != cfg.AuthorizedUserID {
		e.warnErr("discord unauthorized interaction reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Unauthorized Discord user.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	if e.dispatchDiscordCustomID(ctx, tok, cfg, api, inter) {
		return
	}
	if cfg.AllowApprovals != nil && !*cfg.AllowApprovals {
		e.warnErr("discord disabled approvals reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Discord approvals are disabled; decide in Fleet Console.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	if rest, ok := strings.CutPrefix(inter.Data.CustomID, "fleet_apr:"); ok {
		e.handleDiscordApprovalInteraction(ctx, tok, cfg, api, inter, rest)
	}
}

func (e *Engine) dispatchDiscordCustomID(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction) bool {
	switch {
	case strings.HasPrefix(inter.Data.CustomID, "fleet_choice:"):
		e.handleDiscordChoiceInteraction(ctx, tok, cfg, api, inter, strings.TrimPrefix(inter.Data.CustomID, "fleet_choice:"))
		return true
	case strings.HasPrefix(inter.Data.CustomID, "fleet_dismiss:"):
		e.handleDiscordDismissInteraction(ctx, tok, cfg, api, inter, strings.TrimPrefix(inter.Data.CustomID, "fleet_dismiss:"))
		return true
	case strings.HasPrefix(inter.Data.CustomID, "fleet_snooze:"):
		e.handleDiscordTopicActionInteraction(ctx, tok, cfg, api, inter, strings.TrimPrefix(inter.Data.CustomID, "fleet_snooze:"), "snooze", 4, "Snoozed 4h")
		return true
	case strings.HasPrefix(inter.Data.CustomID, "fleet_mute:"):
		e.handleDiscordTopicActionInteraction(ctx, tok, cfg, api, inter, strings.TrimPrefix(inter.Data.CustomID, "fleet_mute:"), "mute", 0, "Muted")
		return true
	case strings.HasPrefix(inter.Data.CustomID, "triage:"):
		e.handleDiscordTriageInteraction(ctx, tok, cfg, api, inter, strings.TrimPrefix(inter.Data.CustomID, "triage:"))
		return true
	default:
		return false
	}
}

func (e *Engine) handleDiscordApprovalInteraction(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction, rest string) {
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) < 2 {
		return
	}
	action, aprID := parts[0], parts[1]
	choice := ""
	if len(parts) == 3 {
		choice = parts[2]
	}
	if (action != "approve" && action != "deny") || aprID == "" {
		return
	}
	if action == "approve" {
		if existing, gErr := e.store.GetApproval(aprID); gErr == nil && existing != nil && isWebOnlyApprovalRiskLevel(existing.RiskLevel) {
			_ = api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
				"type": 4,
				"data": map[string]any{
					"content": fmt.Sprintf("%s approvals must be confirmed in Fleet Console or CLI (`fleet assistant approve %s`).", existing.ToolName, existing.ID),
					"flags":   64,
				},
			})
			return
		}
	}
	note := "decided via Discord"
	if choice != "" {
		note = fmt.Sprintf("decided via Discord (%s)", choice)
	}
	apr, err := e.DecideApprovalWithScope(aprID, action == "approve", choice, note)
	if err != nil {
		existing, gErr := e.store.GetApproval(aprID)
		if gErr != nil || existing == nil {
			e.warnErr("discord approval lookup error reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
				"type": 4,
				"data": map[string]any{"content": "Approval lookup failed: " + err.Error(), "flags": 64},
			}), "interaction_id", inter.ID)
			return
		}
		apr = *existing
	}
	deepLink := buildFleetMessageDeepLink(cfg.FleetBaseURL, apr.ChannelID, apr.TopicID, apr.MessageID)
	e.warnErr("discord approval interaction reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": buildDecidedApprovalDiscordPayload(apr, deepLink),
	}), "interaction_id", inter.ID, "approval_id", apr.ID)
}

func (e *Engine) replyDiscordChoiceExpired(ctx context.Context, tok string, api *discordAPI, inter discordInteraction, msgID int64) {
	e.warnErr("discord choice expired reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": map[string]any{
			"components": buildDiscordActionRow([]map[string]any{{
				"type":      2,
				"style":     2,
				"label":     "⏱ Expired",
				"custom_id": fmt.Sprintf("fleet_noop:%d:expired", msgID),
				"disabled":  true,
			}}),
		},
	}), "interaction_id", inter.ID)
}

func (e *Engine) replyDiscordChoiceEnqueueErr(ctx context.Context, tok string, api *discordAPI, inter discordInteraction, msgID int64, deepLink string, qErr error) {
	var aErr *AssistantError
	if errors.As(qErr, &aErr) && aErr.HTTPStatus() == http.StatusConflict {
		if latest, gErr := e.store.GetMessageByID(msgID); gErr == nil && latest != nil {
			e.warnErr("discord choice conflict update reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
				"type": 7,
				"data": map[string]any{"components": buildResolvedDiscordChoiceRows(*latest, deepLink)},
			}), "interaction_id", inter.ID)
			return
		}
	}
	e.warnErr("discord choice enqueue error reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 4,
		"data": map[string]any{"content": "Failed to send choice: " + qErr.Error(), "flags": 64},
	}), "interaction_id", inter.ID)
}

func (e *Engine) handleDiscordChoiceInteraction(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction, rest string) {
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) != 3 {
		return
	}
	msgID, err1 := strconv.ParseInt(parts[0], 10, 64)
	wIdx, err2 := strconv.Atoi(parts[1])
	cIdx, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || msgID <= 0 || wIdx < 0 || cIdx < 0 {
		return
	}
	var interMsgID string
	if inter.Message != nil {
		interMsgID = strings.TrimSpace(inter.Message.ID)
	}
	msg, err := e.store.GetMessageByID(msgID)
	if err != nil || msg == nil || wIdx >= len(msg.Widgets) {
		e.replyDiscordChoiceExpired(ctx, tok, api, inter, msgID)
		return
	}
	label, value, ok := lookupWidgetChoice(msg.Widgets[wIdx], cIdx)
	if !ok {
		e.warnErr("discord choice missing reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Choice option not found.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	if containsAutoApproveSlashDirective(value) {
		e.warnErr("discord blocked choice reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Blocked privileged directive in choice.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	deepLink := buildFleetMessageDeepLink(cfg.FleetBaseURL, msg.ChannelID, msg.TopicID, msg.ID)
	idxCopy := cIdx
	_, _, inserted, qErr := e.enqueueMessageWithContext(ctx, msg.ChannelID, value, UserMessageOptions{
		Source:                "discord",
		ExternalID:            "choice:" + inter.ID,
		ReplyToID:             msg.ID,
		SkipDiscordExternalID: interMsgID,
		WidgetAction: &WidgetActionSelection{
			MessageID:   msg.ID,
			WidgetIndex: wIdx,
			Label:       label,
			ChoiceIndex: &idxCopy,
		},
	})
	if qErr != nil {
		e.replyDiscordChoiceEnqueueErr(ctx, tok, api, inter, msgID, deepLink, qErr)
		return
	}
	updatedMsg := *msg
	if latest, gErr := e.store.GetMessageByID(msgID); gErr == nil && latest != nil {
		updatedMsg = *latest
	}
	e.warnErr("discord choice update reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": map[string]any{"components": buildResolvedDiscordChoiceRows(updatedMsg, deepLink)},
	}), "interaction_id", inter.ID)
	if inserted {
		if discID := cfg.Channels[msg.ChannelID]; discID != "" {
			e.spawnBG(ctx, 5*time.Second, func(tCtx context.Context) {
				api.TriggerTyping(tCtx, tok, discID)
			})
		}
	}
}

func (e *Engine) handleDiscordDismissInteraction(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction, topicID string) {
	topicID = strings.TrimSpace(topicID)
	if topicID == "" {
		return
	}
	var interMsgID string
	if inter.Message != nil {
		interMsgID = strings.TrimSpace(inter.Message.ID)
	}
	done := TopicStatusDone
	updated, err := e.updateChannelTopicInternal(ctx, topicID, TopicPatch{Status: &done}, interMsgID)
	if err != nil {
		e.warnErr("discord dismiss error reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Item already dismissed or not found.", "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	deepLink := buildFleetMessageDeepLink(cfg.FleetBaseURL, updated.ChannelID, updated.ID, 0)
	e.warnErr("discord dismiss reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": buildDismissedTopicDiscordPayload(inter.Message, updated, deepLink),
	}), "interaction_id", inter.ID, "topic_id", updated.ID)
}

func (e *Engine) handleDiscordTopicActionInteraction(ctx context.Context, tok string, cfg DiscordConfig, api *discordAPI, inter discordInteraction, topicID, action string, hours int, label string) {
	topicID = strings.TrimSpace(topicID)
	if topicID == "" {
		return
	}
	var interMsgID string
	if inter.Message != nil {
		interMsgID = strings.TrimSpace(inter.Message.ID)
	}
	res, err := e.actOnAttentionTopicWithSkip(ctx, topicID, action, hours, interMsgID)
	if err != nil {
		e.warnErr("discord topic action error reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
			"type": 4,
			"data": map[string]any{"content": "Item not found or action failed: " + err.Error(), "flags": 64},
		}), "interaction_id", inter.ID)
		return
	}
	top, _ := res["topic"].(Topic)
	if top.ID == "" {
		if fetched, gErr := e.store.GetTopic(topicID); gErr == nil && fetched != nil {
			top = *fetched
		}
	}
	deepLink := buildFleetMessageDeepLink(cfg.FleetBaseURL, top.ChannelID, cmp.Or(top.ID, topicID), 0)
	e.warnErr("discord topic action reply failed", api.RespondInteraction(ctx, tok, inter.ID, inter.Token, map[string]any{
		"type": 7,
		"data": buildClosedTopicDiscordPayload(inter.Message, top, deepLink, label),
	}), "interaction_id", inter.ID, "topic_id", topicID)
}

func buildDismissedTopicDiscordPayload(orig *discordInteractionMessage, top Topic, deepLink string) map[string]any {
	return buildClosedTopicDiscordPayload(orig, top, deepLink, "Dismissed")
}

func buildClosedTopicDiscordPayload(orig *discordInteractionMessage, top Topic, deepLink, statusLabel string) map[string]any {
	out := map[string]any{
		"components": []any{},
	}
	if deepLink != "" {
		out["components"] = buildDiscordActionRow([]map[string]any{buildDiscordLinkButton(deepLink)})
	}
	var content string
	var embeds []map[string]any
	if orig != nil {
		content = strings.TrimSpace(orig.Content)
		if len(orig.Embeds) > 0 {
			embeds = make([]map[string]any, 0, len(orig.Embeds))
			for _, emb := range orig.Embeds {
				cp := maps.Clone(emb)
				if cp == nil {
					cp = make(map[string]any)
				}
				cp["color"] = 0x64748b
				cp["footer"] = map[string]string{"text": statusLabel + " · #" + top.ChannelID}
				embeds = append(embeds, cp)
			}
		}
	}
	if len(embeds) > 0 {
		out["embeds"] = embeds
		if content != "" {
			out["content"] = content
		}
		return out
	}
	if content == "" {
		content = cmp.Or(top.Title, top.Slug, "Item")
	}
	suffix := "_(" + statusLabel + ")_"
	if !strings.Contains(content, suffix) {
		content += " " + suffix
	}
	out["content"] = truncateText(content, 1950)
	return out
}

func lookupWidgetChoice(w WidgetPayload, idx int) (label, value string, ok bool) {
	if idx < 0 {
		return "", "", false
	}
	if w.Kind == "a2ui" {
		dataMap, _ := w.Data.(map[string]any)
		btns, hasInputs := uidsl.ExtractA2UIActionButtons(dataMap)
		if hasInputs || len(btns) > 4 || idx >= len(btns) {
			return "", "", false
		}
		return btns[idx].Label, btns[idx].Prompt, btns[idx].Prompt != ""
	}
	if w.Kind != "choices" {
		return "", "", false
	}
	dataMap, _ := w.Data.(map[string]any)
	raw, _ := dataMap["choices"].([]any)
	if idx >= len(raw) {
		return "", "", false
	}
	switch item := raw[idx].(type) {
	case map[string]any:
		lbl := strings.TrimSpace(strVal(item["label"]))
		val := strings.TrimSpace(strVal(item["value"]))
		lbl = cmp.Or(lbl, val)
		val = cmp.Or(val, lbl)
		return lbl, val, val != ""
	default:
		s := strings.TrimSpace(fmt.Sprint(item))
		return s, s, s != ""
	}
}
