package assistant

import (
	"cmp"
	"strings"
)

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
		if chID := strings.TrimSpace(b.ChannelID); chID != "" {
			if strings.EqualFold(strings.TrimSpace(b.ChannelType), "im") || strings.HasPrefix(strings.ToUpper(chID), "D") {
				return "Slack · DM"
			}
			return "Slack · " + chID
		}
	}
	return ""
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
