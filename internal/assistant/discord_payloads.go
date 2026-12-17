package assistant

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const discordNotificationHeadlineMaxLen = 95

func extractNotificationHeadline(text string) string {
	maxLen := discordNotificationHeadlineMaxLen
	var fallback string
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		clean := strings.TrimSpace(line)
		if clean == "" {
			continue
		}
		if fallback == "" {
			fallback = clean
		}
		if strings.HasPrefix(clean, ">") {
			continue
		}
		clean = stripLeadingHeadlineMarkdown(clean)
		if clean != "" {
			return truncateText(strings.Join(strings.Fields(clean), " "), maxLen)
		}
	}
	if fallback != "" {
		return truncateText(strings.Join(strings.Fields(stripLeadingHeadlineMarkdown(fallback)), " "), maxLen)
	}
	return ""
}

func stripLeadingHeadlineMarkdown(s string) string {
	cur := strings.TrimSpace(s)
	for cur != "" {
		switch {
		case strings.HasPrefix(cur, "#"):
			cur = strings.TrimSpace(strings.TrimLeft(cur, "#"))
		case strings.HasPrefix(cur, ">"):
			cur = strings.TrimSpace(strings.TrimPrefix(cur, ">"))
		case strings.HasPrefix(cur, "- ") || strings.HasPrefix(cur, "* "):
			cur = strings.TrimSpace(cur[2:])
		default:
			cur = strings.Trim(cur, "*_`")
			return strings.TrimSpace(cur)
		}
	}
	return ""
}

func buildElicitationApprovalDiscordPayload(apr Approval, deepLink string) map[string]any {
	var ch MCPElicitationChallenge
	_ = json.Unmarshal([]byte(apr.ArgsJSON), &ch)
	var descParts []string
	if t := strings.TrimSpace(cmp.Or(ch.Title, apr.Summary)); t != "" {
		descParts = append(descParts, "**"+t+"**")
	}
	if m := strings.TrimSpace(ch.Message); m != "" {
		descParts = append(descParts, m)
	}
	desc := truncateText(strings.Join(descParts, "\n\n"), 1800)
	buttons := make([]map[string]any, 0, min(len(ch.Options), 5))
	for _, opt := range ch.Options {
		if len(buttons) >= 5 {
			break
		}
		isDeny := strings.HasPrefix(strings.ToUpper(strings.TrimSpace(opt.Value)), "DENY_")
		action, style := "approve", 1
		if isDeny {
			action, style = "deny", 4
		} else if len(buttons) == 0 || strings.EqualFold(opt.Value, "ALLOW_ONCE") {
			style = 3
		}
		customID := "fleet_apr:" + action + ":" + apr.ID
		if opt.Value != "" && len(customID)+1+len(opt.Value) <= 100 {
			customID += ":" + opt.Value
		}
		buttons = append(buttons, map[string]any{
			"type":      2,
			"style":     style,
			"label":     truncateText(cmp.Or(strings.TrimSpace(opt.Label), opt.Value), 80),
			"custom_id": customID,
		})
	}
	if len(buttons) == 0 {
		buttons = []map[string]any{
			{"type": 2, "style": 3, "label": "Allow once", "custom_id": "fleet_apr:approve:" + apr.ID + ":ALLOW_ONCE"},
			{"type": 2, "style": 4, "label": "Don't allow", "custom_id": "fleet_apr:deny:" + apr.ID + ":DENY_ONCE"},
		}
	}
	rows := buildDiscordActionRow(buttons)
	if deepLink != "" {
		rows = append(rows, map[string]any{
			"type":       1,
			"components": []map[string]any{buildDiscordLinkButton(deepLink)},
		})
	}
	toolLabel := cmp.Or(ch.FullToolName, apr.ToolName)
	headline := extractNotificationHeadline(fmt.Sprintf("Confirm %s — %s", toolLabel, cmp.Or(ch.Title, apr.Summary)))
	return map[string]any{
		"content": headline,
		"embeds": []map[string]any{{
			"title":       truncateText("MCP confirmation: "+toolLabel, 120),
			"description": desc,
			"color":       0x0ea5e9,
			"fields": []map[string]any{
				{"name": "Channel", "value": "#" + apr.ChannelID, "inline": true},
				{"name": "Server", "value": cmp.Or(ch.ServerName, apr.ServerName, "mcp"), "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · ID " + apr.ID},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
		"components": rows,
	}
}

func buildApprovalDiscordPayload(apr Approval, deepLink string) map[string]any {
	if apr.ToolName == MCPElicitationApprovalTool {
		return buildElicitationApprovalDiscordPayload(apr, deepLink)
	}
	desc := truncateText(strings.TrimSpace(apr.Summary), 350)
	fields := []map[string]any{
		{"name": "Channel", "value": "#" + apr.ChannelID, "inline": true},
		{"name": "Risk", "value": cmp.Or(apr.RiskLevel, "write"), "inline": true},
	}
	fields = appendUntrustedEventDiscordField(fields, apr)
	var buttons []map[string]any
	switch {
	case isWebOnlyApprovalRiskLevel(apr.RiskLevel):
		buttons = []map[string]any{
			{"type": 2, "style": 4, "label": "Deny", "custom_id": "fleet_apr:deny:" + apr.ID},
		}
	case apr.RiskLevel == "hitl_policy":
		buttons = []map[string]any{
			{"type": 2, "style": 3, "label": "Confirm", "custom_id": "fleet_apr:approve:" + apr.ID + ":" + HostExecScopeOnce},
			{"type": 2, "style": 4, "label": "Deny", "custom_id": "fleet_apr:deny:" + apr.ID},
		}
	case apr.UntrustedTurn || isOnceOnlyRiskLevel(apr.RiskLevel):
		buttons = []map[string]any{
			{"type": 2, "style": 3, "label": "Approve (once)", "custom_id": "fleet_apr:approve:" + apr.ID + ":" + HostExecScopeOnce},
			{"type": 2, "style": 4, "label": "Deny", "custom_id": "fleet_apr:deny:" + apr.ID},
		}
	default:
		domLabel := cmp.Or(apr.Domain, hitlDomainForRisk(apr.RiskLevel), "domain")
		scopeBtn := map[string]any{"type": 2, "style": 1, "label": fmt.Sprintf("Allow %s (session)", domLabel), "custom_id": "fleet_apr:approve:" + apr.ID + ":" + AuthGrantModeSession}
		if apr.TopicID != "" {
			scopeBtn = map[string]any{"type": 2, "style": 1, "label": fmt.Sprintf("Allow %s (topic)", domLabel), "custom_id": "fleet_apr:approve:" + apr.ID + ":" + AuthGrantModeTopic}
		}
		buttons = []map[string]any{
			{"type": 2, "style": 3, "label": "Approve", "custom_id": "fleet_apr:approve:" + apr.ID + ":" + HostExecScopeOnce},
			{"type": 2, "style": 1, "label": fmt.Sprintf("Allow %s (30m)", domLabel), "custom_id": "fleet_apr:approve:" + apr.ID + ":" + AuthGrantModeTTL30m},
			scopeBtn,
			{"type": 2, "style": 4, "label": "Deny", "custom_id": "fleet_apr:deny:" + apr.ID},
		}
	}
	if apr.ToolName == "host_exec" {
		if meta, ok := extractHostExecApprovalMeta(apr.ArgsJSON); ok {
			perm := "read-only"
			if meta.Writable {
				perm = "writable"
			}
			fields = append(fields, map[string]any{"name": "Scope", "value": fmt.Sprintf("%s · %s · %s", cmp.Or(meta.Tier, "tier1"), perm, cmp.Or(meta.Mount, meta.WorkDir, "default")), "inline": true})
			if meta.Purpose != "" {
				fields = append(fields, map[string]any{"name": "Purpose", "value": truncateText(meta.Purpose, 200), "inline": false})
			}
			if meta.CommandPreview != "" {
				fields = append(fields, map[string]any{"name": "Command", "value": "`" + truncateText(meta.CommandPreview, 180) + "`", "inline": false})
			}
		}
	}
	if deepLink != "" {
		buttons = append(buttons, buildDiscordLinkButton(deepLink))
	}
	headline := extractNotificationHeadline(fmt.Sprintf("Approve %s — %s", apr.ToolName, apr.Summary))
	return map[string]any{
		"content": headline,
		"embeds": []map[string]any{{
			"title":       truncateText("Approval needed: "+apr.ToolName, 120),
			"description": desc,
			"color":       0xef4444,
			"fields":      fields,
			"footer":      map[string]string{"text": "Fleet Assistant · ID " + apr.ID},
			"timestamp":   time.Now().UTC().Format(time.RFC3339),
		}},
		"components": buildDiscordActionRow(buttons),
	}
}

func buildDecidedApprovalDiscordPayload(apr Approval, deepLink string) map[string]any {
	approved := apr.Status == "approved" || apr.Status == "executed"
	prefix := "❌ Denied: "
	color := 0x64748b
	if approved {
		prefix = "✅ Approved: "
		color = 0x22c55e
	}
	desc := truncateText(strings.TrimSpace(apr.Summary), 350)
	if apr.DecisionNote != "" {
		desc += "\n\n*" + truncateText(apr.DecisionNote, 120) + "*"
	}
	var rows []map[string]any
	if deepLink != "" {
		rows = buildDiscordActionRow([]map[string]any{buildDiscordLinkButton(deepLink)})
	}
	out := map[string]any{
		"content": extractNotificationHeadline(prefix + apr.ToolName),
		"embeds": []map[string]any{{
			"title":       truncateText(prefix+apr.ToolName, 120),
			"description": desc,
			"color":       color,
			"fields": []map[string]any{
				{"name": "Channel", "value": "#" + apr.ChannelID, "inline": true},
				{"name": "Status", "value": apr.Status, "inline": true},
			},
			"footer":    map[string]string{"text": "Fleet Assistant · ID " + apr.ID},
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}},
		"components": []any{},
	}
	if len(rows) > 0 {
		out["components"] = rows
	}
	return out
}
