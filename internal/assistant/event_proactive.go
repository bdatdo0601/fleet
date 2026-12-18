package assistant

import (
	"cmp"
	"fmt"
	"strings"
	"time"
)

const metaKeyDigestLastSlot = "events_digest_last_slot"

func normalizeGitHubEventType(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(clean, "bigboi.github.") {
		return strings.TrimPrefix(clean, "bigboi.")
	}
	return clean
}

func muteSubjectMatches(subj, ruleSubj string) bool {
	if prefix, hasWildcard := strings.CutSuffix(ruleSubj, "*"); hasWildcard {
		return strings.HasPrefix(subj, prefix)
	}
	return subj == ruleSubj
}

func (e *Engine) buildCandidateTopicViews(topics []Topic) (map[string]Topic, []map[string]any) {
	if len(topics) == 0 {
		return nil, nil
	}
	candMap := make(map[string]Topic, len(topics))
	topicList := make([]map[string]any, 0, len(topics))
	for _, t := range topics {
		candMap[t.ID] = t
		msgs, _ := e.store.ListMessagesByTopic(t.ChannelID, t.ID, 4)
		var recent []map[string]string
		for _, m := range msgs {
			if m.Role != "user" && m.Role != "assistant" {
				continue
			}
			txt := truncateText(strings.Join(strings.Fields(formatMessageContentForLLM(m)), " "), 160)
			if txt == "" {
				continue
			}
			recent = append(recent, map[string]string{"role": m.Role, "text": txt})
		}
		if len(recent) > 3 {
			recent = recent[len(recent)-3:]
		}
		cleanSummary := stripUntrustedEventFence(t.Summary)
		entry := map[string]any{
			"id":         t.ID,
			"channel_id": t.ChannelID,
			"slug":       t.Slug,
			"status":     t.Status,
			"title":      t.Title,
			"summary":    truncateText(cmp.Or(cleanSummary, t.Title), 180),
			"needs_user": t.NeedsUser,
			"updated_at": t.UpdatedAt,
		}
		if gk := strings.TrimSpace(t.GroupKey); gk != "" {
			entry["group_key"] = gk
		}
		if len(t.ActiveSessions) > 0 {
			entry["active_sessions"] = t.ActiveSessions
		}
		if len(recent) > 0 {
			entry["recent_turns"] = recent
		}
		topicList = append(topicList, entry)
	}
	return candMap, topicList
}

func (e *Engine) loadCandidateTriageTopics(limit int, sinceISO string) (map[string]Topic, []map[string]any) {
	if e == nil || e.store == nil {
		return nil, nil
	}
	topics, err := e.store.ListRecentTriageCandidateTopics(sinceISO, limit)
	if err != nil || len(topics) == 0 {
		return nil, nil
	}
	return e.buildCandidateTopicViews(topics)
}

func resolveEventsTimezone(tz string) *time.Location {
	clean := strings.TrimSpace(tz)
	switch {
	case clean == "" || strings.EqualFold(clean, "Local"):
		return time.Local
	case strings.EqualFold(clean, "UTC"):
		return time.UTC
	default:
		if loc, err := time.LoadLocation(clean); err == nil {
			return loc
		}
		return time.Local
	}
}

func dueDigestSlot(cfg EventsConfig, now time.Time, lastSlot string) (string, bool) {
	tCfg := normalizeEventTriageConfig(cfg.Triage)
	if len(tCfg.ScheduledFlushTimes) == 0 {
		return "", false
	}
	localNow := now.In(resolveEventsTimezone(cfg.Timezone))
	curMin := localNow.Hour()*60 + localNow.Minute()
	dayPrefix := localNow.Format("2006-01-02") + "@"
	bestMin := -1
	bestSlot := ""
	for _, raw := range tCfg.ScheduledFlushTimes {
		m, ok := parseHHMM(raw)
		if !ok || m > curMin {
			continue
		}
		if m >= bestMin {
			bestMin = m
			bestSlot = dayPrefix + fmt.Sprintf("%02d:%02d", m/60, m%60)
		}
	}
	if bestSlot == "" || bestSlot <= lastSlot {
		return "", false
	}
	return bestSlot, true
}

func containsAffirmativePhrase(low, phrase string) bool {
	offset := 0
	for {
		idx := strings.Index(low[offset:], phrase)
		if idx < 0 {
			return false
		}
		abs := offset + idx
		prefix := low[:abs]
		negated := false
		for _, neg := range []string{"no ", "no user ", "not ", "without "} {
			if strings.HasSuffix(prefix, neg) {
				negated = true
				break
			}
		}
		if !negated {
			return true
		}
		offset = abs + len(phrase)
	}
}

func isBriefingTurnActionable(content string, widgets []WidgetPayload) bool {
	if hasActionableChoiceWidgets(widgets) {
		return true
	}
	low := strings.ToLower(content)
	return containsAffirmativePhrase(low, "needs your attention") ||
		containsAffirmativePhrase(low, "needs your reply") ||
		containsAffirmativePhrase(low, "action needed")
}
