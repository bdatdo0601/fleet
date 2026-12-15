package assistant

import (
	"cmp"
	"strings"
)

func parseSlackChannelTokenFromTitle(title string) (token string, isDM bool) {
	clean := strings.TrimSpace(title)
	if idx := strings.Index(strings.ToLower(clean), " in #"); idx >= 0 {
		rest := clean[idx+5:]
		for i, r := range rest {
			if r == ' ' || r == '(' || r == ')' || r == ':' || r == ',' {
				rest = rest[:i]
				break
			}
		}
		if name := strings.Trim(strings.TrimSpace(rest), "#.,:"); name != "" {
			return name, false
		}
	}
	if idx := strings.Index(strings.ToLower(clean), " in @"); idx >= 0 {
		rest := strings.TrimSpace(clean[idx+5:])
		if paren := strings.Index(rest, "("); paren > 0 {
			rest = strings.TrimSpace(rest[:paren])
		}
		if name := strings.Trim(rest, "@.,:"); name != "" {
			return name, true
		}
	}
	return "", false
}

func formatSlackChannelDisplayName(chName, chType string) string {
	name := strings.TrimPrefix(strings.TrimSpace(chName), "#")
	if name == "" {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(chType), "im") || strings.EqualFold(strings.TrimSpace(chType), "mpim") {
		return "Slack · DM " + name
	}
	return "Slack · #" + name
}

func findSlackBindingDisplay(it DigestItem) string {
	for _, b := range it.Bindings {
		if !strings.EqualFold(strings.TrimSpace(b.Provider), "slack") {
			continue
		}
		if disp := formatSlackChannelDisplayName(b.ChannelName, b.ChannelType); disp != "" {
			return disp
		}
		if tok, isDM := parseSlackChannelTokenFromTitle(it.Title); tok != "" {
			if isDM {
				return "Slack · DM " + tok
			}
			return "Slack · #" + tok
		}
		if chID := strings.TrimSpace(b.ChannelID); chID != "" {
			if strings.EqualFold(strings.TrimSpace(b.ChannelType), "im") || strings.HasPrefix(strings.ToUpper(chID), "D") {
				return "Slack · DM"
			}
			return "Slack · " + chID
		}
	}
	if tok, isDM := parseSlackChannelTokenFromTitle(it.Title); tok != "" {
		if isDM {
			return "Slack · DM " + tok
		}
		return "Slack · #" + tok
	}
	return ""
}

func slackSubjectChannelTuple(subject string) (acct, chID string, ok bool) {
	low := strings.ToLower(strings.TrimSpace(subject))
	if !strings.HasPrefix(low, "slack:") {
		return "", "", false
	}
	parts := strings.Split(low, ":")
	if len(parts) < 3 || strings.TrimSpace(parts[2]) == "" {
		return "", "", false
	}
	return cmp.Or(strings.TrimSpace(parts[1]), "default"), strings.TrimSpace(parts[2]), true
}

func canonicalConvChannelKey(raw string) (string, bool) {
	low := strings.ToLower(strings.TrimSpace(raw))
	if !strings.HasPrefix(low, "conv:") {
		return "", false
	}
	parts := strings.Split(low, ":")
	if len(parts) < 4 {
		return "", false
	}
	return strings.Join(parts[:4], ":"), true
}

func normalizeBriefingBoardGroupKey(rawKey string, it DigestItem) string {
	lowKey := strings.ToLower(strings.TrimSpace(rawKey))
	lowTitle := strings.ToLower(strings.TrimSpace(it.Title))
	if lowKey == "inbox_review" || strings.Contains(lowTitle, "inbox item needs review") {
		return "inbox_review"
	}
	if canon, ok := canonicalConvChannelKey(lowKey); ok {
		return canon
	}
	for _, b := range it.Bindings {
		if strings.EqualFold(strings.TrimSpace(b.Provider), "slack") && strings.TrimSpace(b.ChannelID) != "" {
			acct := cmp.Or(strings.ToLower(strings.TrimSpace(b.Account)), "default")
			return "conv:slack:" + acct + ":" + strings.ToLower(strings.TrimSpace(b.ChannelID))
		}
	}
	if acct, chID, ok := slackSubjectChannelTuple(it.Subject); ok {
		return "conv:slack:" + acct + ":" + chID
	}
	if lowKey == "" || lowKey == "slack" || lowKey == "other" || lowKey == "general" {
		if tok, _ := parseSlackChannelTokenFromTitle(it.Title); tok != "" {
			return "conv:slack:name:" + strings.ToLower(tok)
		}
	}
	return lowKey
}

func isGenericSlackBriefTitle(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	for _, p := range []string{
		"slack message in ",
		"slack mention in ",
		"slack dm in ",
		"unmapped slack reaction ",
	} {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

func isGenericOrRawGroupLabel(label string) bool {
	low := strings.ToLower(strings.TrimSpace(label))
	return low == "" || low == "updates" || low == "other" || low == "slack" || low == "general"
}

func firstSentenceOrClause(text string) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if clean == "" {
		return ""
	}
	for _, sep := range []string{". ", "! ", "? "} {
		if idx := strings.Index(clean, sep); idx > 0 && idx <= 120 {
			return strings.TrimSpace(clean[:idx+1])
		}
	}
	return clean
}

func deriveBriefLineFallback(it DigestItem, groupLabel string) string {
	cleanBrief := strings.Join(strings.Fields(strings.TrimSpace(it.BriefingLine)), " ")
	if cleanBrief != "" && !isGenericSlackBriefTitle(cleanBrief) && !strings.HasPrefix(strings.ToLower(cleanBrief), "inbox item needs review") {
		return truncateText(cleanBrief, 140)
	}
	title := strings.Join(strings.Fields(strings.TrimSpace(it.Title)), " ")
	summary := strings.Join(strings.Fields(strings.TrimSpace(it.Summary)), " ")
	lowTitle := strings.ToLower(title)
	if strings.HasPrefix(lowTitle, "inbox item needs review:") {
		name := strings.TrimSpace(title[len("inbox item needs review:"):])
		hint := strings.TrimSpace(strings.TrimPrefix(summary, "Reason:"))
		if name != "" && hint != "" {
			return truncateText(name+" — "+hint, 130)
		}
		if name != "" {
			return truncateText(name, 130)
		}
	}
	if isGenericSlackBriefTitle(title) && summary != "" {
		return truncateText(firstSentenceOrClause(summary), 130)
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(groupLabel)), "slack") && strings.HasPrefix(lowTitle, "slack:") {
		if trimmed := strings.TrimSpace(title[len("slack:"):]); trimmed != "" {
			return truncateText(trimmed, 130)
		}
	}
	return truncateText(cmp.Or(title, firstSentenceOrClause(summary), it.ID), 130)
}

func formatBriefingGroupLabel(groupKey string, it DigestItem) string {
	lowTitle := strings.ToLower(strings.TrimSpace(it.Title))
	if groupKey == "inbox_review" || strings.Contains(lowTitle, "inbox item needs review") {
		return "Inbox Review"
	}
	if repo := strings.TrimSpace(it.Repo); repo != "" {
		if _, short, ok := strings.Cut(repo, "/"); ok && short != "" {
			return short
		}
		return repo
	}
	if slackDisp := findSlackBindingDisplay(it); slackDisp != "" {
		return slackDisp
	}
	if label := formatConvOrSessionGroupLabel(groupKey); label != "" {
		return label
	}
	return formatCategoryGroupLabel(it.Category, lowTitle)
}

func formatConvOrSessionGroupLabel(groupKey string) string {
	if strings.HasPrefix(groupKey, "conv:") {
		parts := strings.Split(groupKey, ":")
		if len(parts) >= 2 && parts[1] != "" {
			switch parts[1] {
			case "imessage":
				return "iMessage"
			case "slack":
				return "Slack"
			case "signal":
				return "Signal"
			case "discord":
				return "Discord"
			}
		}
	}
	if strings.HasPrefix(groupKey, "session:") {
		return "Agent Sessions"
	}
	return ""
}

var categoryGroupLabelMap = map[string]string{
	"github":   "GitHub",
	"slack":    "Slack",
	"signal":   "Signal",
	"imessage": "iMessage",
	"email":    "Email",
	"gmail":    "Email",
	"inbox":    "Inbox Review",
	"agent":    "Agent Sessions",
	"infra":    "Infra",
	"cron":     "Scheduled Jobs",
	"job":      "Scheduled Jobs",
}

func formatCategoryGroupLabel(cat, lowTitle string) string {
	if label, ok := categoryGroupLabelMap[strings.ToLower(strings.TrimSpace(cat))]; ok {
		return label
	}
	if strings.Contains(lowTitle, "slack") {
		return "Slack"
	}
	return "Updates"
}

func deriveBriefingGroupMeta(it DigestItem, dec triageDecisionItem) (groupKey, groupLabel, urgency string) {
	lowTitle := strings.ToLower(strings.TrimSpace(it.Title))
	defaultCat := strings.ToLower(strings.TrimSpace(it.Category))
	if strings.Contains(lowTitle, "inbox item needs review") {
		defaultCat = "inbox_review"
	} else if (defaultCat == "" || defaultCat == "other") && strings.Contains(lowTitle, "slack") {
		defaultCat = "slack"
	}
	groupKey = cmp.Or(normalizeLLMGroupKey(dec.GroupKey), deriveDeterministicGroupKey(it), defaultCat, "other")
	if strings.Contains(lowTitle, "inbox item needs review") {
		groupKey = "inbox_review"
	}
	groupLabel = formatBriefingGroupLabel(groupKey, it)
	sev := strings.ToLower(strings.TrimSpace(it.Severity))
	rawUrg := strings.ToLower(strings.TrimSpace(dec.Urgency))
	switch {
	case sev == "critical" || sev == "error" || sev == "warn" || rawUrg == "action":
		urgency = "action"
	case rawUrg == "fyi":
		urgency = "fyi"
	default:
		urgency = "fyi"
	}
	return groupKey, groupLabel, urgency
}
