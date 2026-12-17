package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

func splitDiscordContent(text string, maxLen int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if maxLen <= 0 {
		maxLen = 1900
	}
	var chunks []string
	for len(text) > maxLen {
		cut := strings.LastIndex(text[:maxLen], "\n")
		if cut < maxLen/2 {
			cut = strings.LastIndex(text[:maxLen], " ")
		}
		if cut < maxLen/2 {
			cut = maxLen
		}
		chunks = append(chunks, strings.TrimSpace(text[:cut]))
		text = strings.TrimSpace(text[cut:])
	}
	if text != "" {
		chunks = append(chunks, text)
	}
	return chunks
}

func formatDiscordValue(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case bool, int, int64, float64:
		return fmt.Sprint(x)
	case []string:
		return strings.Join(x, ", ")
	case []any:
		parts := make([]string, 0, len(x))
		for _, it := range x {
			if s := formatDiscordValue(it); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return truncateText(string(b), 200)
	}
}

func formatDiscordKeyValue(dataMap map[string]any) string {
	if len(dataMap) == 0 {
		return ""
	}
	keys := make([]string, 0, len(dataMap))
	for k := range dataMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var lines []string
	for _, k := range keys {
		val := formatDiscordValue(dataMap[k])
		if val == "" {
			continue
		}
		lines = append(lines, fmt.Sprintf("**%s:** %s", k, val))
	}
	return strings.Join(lines, "\n")
}

func formatWidgetListLines(raw any, format func(map[string]any) string) string {
	items, ok := raw.([]any)
	if !ok {
		return ""
	}
	var rows []string
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			if row := strings.TrimSpace(format(m)); row != "" {
				rows = append(rows, row)
			}
		}
	}
	return strings.Join(rows, "\n")
}

func formatWidgetEmbedDescription(w WidgetPayload, dataMap map[string]any) string {
	switch w.Kind {
	case "markdown":
		if s, ok := w.Data.(string); ok {
			return s
		}
		if dataMap != nil {
			return cmp.Or(formatDiscordValue(dataMap["markdown"]), formatDiscordValue(dataMap["content"]), formatDiscordValue(dataMap["text"]))
		}
	case "key_value":
		return formatDiscordKeyValue(dataMap)
	case "choices":
		if raw, ok := dataMap["choices"].([]any); ok {
			var opts []string
			for _, it := range raw {
				if m, ok := it.(map[string]any); ok {
					if lbl := cmp.Or(formatDiscordValue(m["label"]), formatDiscordValue(m["value"])); lbl != "" {
						opts = append(opts, lbl)
					}
				} else if s := formatDiscordValue(it); s != "" {
					opts = append(opts, s)
				}
			}
			if len(opts) > 0 {
				return "Choices: " + strings.Join(opts, " · ")
			}
		}
	case "agents":
		return formatWidgetListLines(dataMap["agents"], func(m map[string]any) string {
			name := cmp.Or(formatDiscordValue(m["name"]), formatDiscordValue(m["session_id"]), "agent")
			dev := cmp.Or(formatDiscordValue(m["device"]), "?")
			st := cmp.Or(formatDiscordValue(m["state"]), "unknown")
			return fmt.Sprintf("`%s` (%s) — %s", name, dev, st)
		})
	case "agenda":
		return formatWidgetListLines(dataMap["items"], func(m map[string]any) string {
			tm := formatDiscordValue(m["time"])
			title := formatDiscordValue(m["title"])
			if tm == "" {
				return title
			}
			return fmt.Sprintf("`%s` %s", tm, title)
		})
	case "location_opt_in":
		reason := cmp.Or(strArg(dataMap, "reason"), "Enable approximate location sharing for maps, local search, and flights.")
		return reason + "\n\nReply with `/loc <city or neighborhood>` to set an approximate location from Discord, or tap 📍 in Fleet Console."
	}
	return ""
}

func widgetToDiscordEmbed(w WidgetPayload, hasChoiceButtons bool) (map[string]any, bool) {
	switch w.Kind {
	case "tool_steps", "reasoning", "frontier_retry", "files", "sandbox_run":
		return nil, false
	case "html":
		title := truncateText(cmp.Or(strings.TrimSpace(w.Title), "Interactive Widget"), 120)
		desc := truncateText(cmp.Or(strings.TrimSpace(w.Summary), "Interactive widget — open in Fleet Console to view and interact."), 1500)
		return map[string]any{
			"title":       title,
			"description": desc,
			"color":       0x0284c7,
		}, true
	case "a2ui":
		title := truncateText(cmp.Or(strings.TrimSpace(w.Title), "Interactive View"), 120)
		dataMap, _ := w.Data.(map[string]any)
		_, hasInputs := uidsl.ExtractA2UIActionButtons(dataMap)
		desc := strings.TrimSpace(w.Summary)
		if desc == "" {
			desc = uidsl.SummarizeA2UISurface(dataMap)
		}
		if hasInputs {
			note := "Interactive view — open in Fleet Console to view and interact."
			if desc != "" {
				desc += "\n\n" + note
			} else {
				desc = note
			}
		} else if desc == "" {
			desc = "Interactive view — open in Fleet Console to view and interact."
		}
		return map[string]any{
			"title":       title,
			"description": truncateText(desc, 1500),
			"color":       0x0284c7,
		}, true
	case "choices":
		if hasChoiceButtons {
			return nil, true
		}
	}
	title := truncateText(cmp.Or(strings.TrimSpace(w.Title), strings.ToUpper(w.Kind)), 120)
	dataMap, _ := w.Data.(map[string]any)
	if w.Kind == "mcp_oauth" {
		return map[string]any{
			"title":       title,
			"description": truncateText(mcpOAuthEmbedDesc(dataMap), 1500),
			"color":       0x0284c7,
		}, true
	}
	desc := formatWidgetEmbedDescription(w, dataMap)
	if strings.TrimSpace(desc) == "" {
		return nil, false
	}
	return map[string]any{
		"title":       title,
		"description": truncateText(strings.TrimSpace(desc), 1500),
		"color":       0x0284c7,
	}, true
}

func mcpOAuthEmbedDesc(dataMap map[string]any) string {
	srvName := fmt.Sprint(cmp.Or(dataMap["server"], "mcp"))
	provider := fmt.Sprint(cmp.Or(dataMap["provider"], "oauth2"))
	status := "Not connected"
	if auth, _ := dataMap["authorized"].(bool); auth {
		status = "Authorized"
	}
	lines := []string{
		fmt.Sprintf("**Server:** `%s` (%s)", srvName, provider),
		fmt.Sprintf("**Status:** %s", status),
	}
	if scopes := stringListFromAny(dataMap["scopes"]); len(scopes) > 0 {
		lines = append(lines, fmt.Sprintf("**Scopes:** %s", strings.Join(scopes, ", ")))
	}
	if cliCmd := fmt.Sprint(cmp.Or(dataMap["cli_command"], "")); cliCmd != "" {
		lines = append(lines, fmt.Sprintf("**CLI:** `%s`", cliCmd))
	}
	return strings.Join(lines, "\n")
}

func stringListFromAny(v any) []string {
	switch raw := v.(type) {
	case []string:
		return raw
	case []any:
		out := make([]string, 0, len(raw))
		for _, it := range raw {
			out = append(out, fmt.Sprint(it))
		}
		return out
	default:
		return nil
	}
}

func widgetsToDiscordEmbeds(widgets []WidgetPayload, hasChoiceButtons bool) ([]map[string]any, bool) {
	var embeds []map[string]any
	hasRichUI := false
	for _, w := range widgets {
		emb, rich := widgetToDiscordEmbed(w, hasChoiceButtons)
		if rich {
			hasRichUI = true
		}
		if emb != nil && len(embeds) < 5 {
			embeds = append(embeds, emb)
		}
	}
	return embeds, hasRichUI
}

type discordWidgetChoiceEntry struct {
	WIdx     int
	CIdx     int
	Label    string
	CustomID string
}

func extractDiscordWidgetChoiceEntries(msgID int64, widgets []WidgetPayload) []discordWidgetChoiceEntry {
	if msgID <= 0 {
		return nil
	}
	var entries []discordWidgetChoiceEntry
	for wIdx, w := range widgets {
		switch w.Kind {
		case "choices":
			dataMap, _ := w.Data.(map[string]any)
			raw, _ := dataMap["choices"].([]any)
			for cIdx := range raw {
				if len(entries) >= 4 {
					return entries
				}
				label, _, ok := lookupWidgetChoice(w, cIdx)
				if !ok {
					continue
				}
				entries = append(entries, discordWidgetChoiceEntry{
					WIdx:     wIdx,
					CIdx:     cIdx,
					Label:    label,
					CustomID: fmt.Sprintf("fleet_choice:%d:%d:%d", msgID, wIdx, cIdx),
				})
			}
		case "a2ui":
			dataMap, _ := w.Data.(map[string]any)
			btns, hasInputs := uidsl.ExtractA2UIActionButtons(dataMap)
			if hasInputs || len(btns) == 0 || len(btns) > 4 {
				continue
			}
			for cIdx, b := range btns {
				if len(entries) >= 4 {
					return entries
				}
				entries = append(entries, discordWidgetChoiceEntry{
					WIdx:     wIdx,
					CIdx:     cIdx,
					Label:    b.Label,
					CustomID: fmt.Sprintf("fleet_choice:%d:%d:%d", msgID, wIdx, cIdx),
				})
			}
		}
	}
	return entries
}

func extractDiscordChoiceButtons(msgID int64, widgets []WidgetPayload) []map[string]any {
	entries := extractDiscordWidgetChoiceEntries(msgID, widgets)
	if len(entries) == 0 {
		return nil
	}
	buttons := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		buttons = append(buttons, map[string]any{
			"type":      2,
			"style":     1,
			"label":     truncateText(entry.Label, 80),
			"custom_id": entry.CustomID,
		})
	}
	return buttons
}

func discordChoiceIsSelected(st *uidsl.WidgetActionState, cIdx int, label string) bool {
	if st == nil || st.Status != uidsl.WidgetActionStatusSelected {
		return false
	}
	if st.SelectedIndex != nil {
		return *st.SelectedIndex == cIdx
	}
	return strings.TrimSpace(st.SelectedLabel) != "" &&
		strings.EqualFold(strings.TrimSpace(st.SelectedLabel), strings.TrimSpace(label))
}

func summarizeDiscordWidgetActionStatus(widgets []WidgetPayload) (status, label string) {
	var fallback *uidsl.WidgetActionState
	for i := range widgets {
		st := widgets[i].ActionState
		if st == nil || st.Status == "" || st.Status == uidsl.WidgetActionStatusOpen {
			continue
		}
		if st.Status == uidsl.WidgetActionStatusSelected {
			if lbl := strings.TrimSpace(st.SelectedLabel); lbl != "" {
				return uidsl.WidgetActionStatusSelected, truncateText("✓ Selected: "+lbl, 80)
			}
			return uidsl.WidgetActionStatusSelected, "✓ Selected"
		}
		if fallback == nil {
			fallback = st
		}
	}
	if fallback == nil {
		return uidsl.WidgetActionStatusExpired, "⏱ Expired"
	}
	switch fallback.Status {
	case uidsl.WidgetActionStatusResolved:
		reason := strings.TrimSpace(fallback.Reason)
		if reason == "" {
			reason = "Topic resolved"
		}
		return uidsl.WidgetActionStatusResolved, truncateText("✓ "+reason, 80)
	case uidsl.WidgetActionStatusSuperseded:
		return uidsl.WidgetActionStatusSuperseded, "Superseded"
	default:
		return uidsl.WidgetActionStatusExpired, "⏱ Expired"
	}
}

func buildResolvedDiscordChoiceRows(msg Message, deepLink string) []map[string]any {
	if messageHasTriageBriefingWidget(msg.Widgets) {
		return buildDiscordTriageBriefingRows(msg, deepLink)
	}
	entries := extractDiscordWidgetChoiceEntries(msg.ID, msg.Widgets)
	var rows []map[string]any
	if len(entries) > 0 {
		btns := make([]map[string]any, 0, len(entries))
		for _, entry := range entries {
			style := 2
			btnLabel := entry.Label
			if entry.WIdx >= 0 && entry.WIdx < len(msg.Widgets) && discordChoiceIsSelected(msg.Widgets[entry.WIdx].ActionState, entry.CIdx, entry.Label) {
				style = 3
				btnLabel = "✓ " + entry.Label
			}
			btns = append(btns, map[string]any{
				"type":      2,
				"style":     style,
				"label":     truncateText(btnLabel, 80),
				"custom_id": entry.CustomID,
				"disabled":  true,
			})
		}
		rows = append(rows, buildDiscordActionRow(btns)...)
	}
	summaryStatus, statusLabel := summarizeDiscordWidgetActionStatus(msg.Widgets)
	controls := []map[string]any{{
		"type":      2,
		"style":     2,
		"label":     statusLabel,
		"custom_id": fmt.Sprintf("fleet_noop:%d:%s", msg.ID, summaryStatus),
		"disabled":  true,
	}}
	if deepLink != "" {
		controls = append(controls, buildDiscordLinkButton(deepLink))
	}
	rows = append(rows, buildDiscordActionRow(controls)...)
	return rows
}

func buildDiscordLinkButton(deepLink string) map[string]any {
	return map[string]any{
		"type":  2,
		"style": 5,
		"label": "Open in Fleet",
		"url":   deepLink,
	}
}

func buildDiscordDismissButton(topicID string) map[string]any {
	return map[string]any{
		"type":      2,
		"style":     2,
		"label":     "Dismiss",
		"custom_id": "fleet_dismiss:" + topicID,
	}
}

func buildDiscordSnoozeButton(topicID string) map[string]any {
	return map[string]any{
		"type":      2,
		"style":     2,
		"label":     "Snooze 4h",
		"custom_id": "fleet_snooze:" + topicID,
	}
}

func buildDiscordMuteButton(topicID string) map[string]any {
	return map[string]any{
		"type":      2,
		"style":     2,
		"label":     "Mute",
		"custom_id": "fleet_mute:" + topicID,
	}
}

func buildDiscordActionRow(buttons []map[string]any) []map[string]any {
	if len(buttons) == 0 {
		return nil
	}
	if len(buttons) > 5 {
		buttons = buttons[:5]
	}
	return []map[string]any{{
		"type":       1,
		"components": buttons,
	}}
}

func buildDiscordMessageRows(choiceBtns []map[string]any, topicID string, includeDismiss, includeMuteControls, includeLink bool, deepLink string) []map[string]any {
	var rows []map[string]any
	if len(choiceBtns) > 0 {
		row1 := slices.Clone(choiceBtns)
		if len(row1) > 4 {
			row1 = row1[:4]
		}
		if !includeDismiss && includeLink && deepLink != "" && len(row1) < 5 {
			row1 = append(row1, buildDiscordLinkButton(deepLink))
			includeLink = false
		}
		rows = append(rows, buildDiscordActionRow(row1)...)
	}
	var controls []map[string]any
	cleanTopicID := strings.TrimSpace(topicID)
	if includeDismiss && cleanTopicID != "" {
		controls = append(controls, buildDiscordDismissButton(cleanTopicID))
		if includeMuteControls {
			controls = append(controls, buildDiscordSnoozeButton(cleanTopicID), buildDiscordMuteButton(cleanTopicID))
		}
	}
	if includeLink && deepLink != "" {
		controls = append(controls, buildDiscordLinkButton(deepLink))
	}
	if len(controls) > 0 {
		rows = append(rows, buildDiscordActionRow(controls)...)
	}
	return rows
}
