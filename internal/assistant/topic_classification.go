package assistant

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

type topicClassificationResult struct {
	TopicID                 string
	MatchedBriefingDigestID string
	ReferencedTopicIDs      []string
	IsCompoundSplit         bool
	FrontierProb            *float64
}

type topicCandidateMeta struct {
	IdleSeconds     int
	AskedQuestion   bool
	PendingApproval bool
}

func sortTopicsByUpdatedDesc(topics []Topic) []Topic {
	out := append([]Topic(nil), topics...)
	slices.SortStableFunc(out, func(a, b Topic) int {
		return cmp.Compare(b.UpdatedAt, a.UpdatedAt)
	})
	return out
}

func formatRelativeIdle(secs int) string {
	if secs < 60 {
		return fmt.Sprintf("%ds ago", max(secs, 0))
	}
	if secs < 3600 {
		return fmt.Sprintf("%dm ago", secs/60)
	}
	return fmt.Sprintf("%dh ago", secs/3600)
}

func assistantMessageEndsWithQuestion(msgs []Message) bool {
	for _, m := range slices.Backward(msgs) {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		if m.Role != "assistant" {
			return false
		}
		trimmed := strings.TrimSpace(m.Content)
		if trimmed == "" {
			return false
		}
		if strings.HasSuffix(trimmed, "?") {
			return true
		}
		lines := strings.Split(trimmed, "\n")
		for _, line := range slices.Backward(lines) {
			line := strings.TrimSpace(line)
			if line != "" {
				return strings.Contains(line, "?")
			}
		}
		return false
	}
	return false
}

func formatTopicSnapshot(t Topic, msgs []Message, pendingCount int, now time.Time, idx int) (string, map[string]any, topicCandidateMeta) {
	maxTurns := 2
	if idx < 4 {
		maxTurns = 3
	}
	var filtered []Message
	for _, m := range msgs {
		if m.Role == "user" || m.Role == "assistant" {
			filtered = append(filtered, m)
		}
	}
	if len(filtered) > maxTurns {
		filtered = filtered[len(filtered)-maxTurns:]
	}

	recentTurns := make([]map[string]string, 0, len(filtered))
	var excerptParts []string
	for _, m := range filtered {
		txt := truncateText(strings.Join(strings.Fields(formatMessageContentForLLM(m)), " "), 220)
		recentTurns = append(recentTurns, map[string]string{"role": m.Role, "text": txt})
		roleTag := "U"
		if m.Role == "assistant" {
			roleTag = "A"
		}
		excerptParts = append(excerptParts, fmt.Sprintf("%s: %s", roleTag, truncateText(txt, 110)))
	}

	idleSecs := 3600
	if ts, ok := parseMessageTime(t.UpdatedAt); ok {
		idleSecs = max(int(now.Sub(ts.UTC()).Seconds()), 0)
	}
	askedQuestion := assistantMessageEndsWithQuestion(filtered)
	meta := topicCandidateMeta{
		IdleSeconds:     idleSecs,
		AskedQuestion:   askedQuestion,
		PendingApproval: pendingCount > 0,
	}

	snippet := cmp.Or(strings.Join(excerptParts, " | "), t.Summary, t.Title)
	flags := formatRelativeIdle(idleSecs)
	if idx == 0 {
		flags = "most recent, " + flags
	}
	if askedQuestion {
		flags += ", assistant asked question"
	}
	if pendingCount > 0 {
		flags += ", pending approval"
	}
	criterion := fmt.Sprintf("%s ($%s, %s): %s", t.Title, t.Slug, flags, truncateText(snippet, 240))
	stateObj := map[string]any{
		"id":                       t.ID,
		"slug":                     t.Slug,
		"title":                    t.Title,
		"updated_at":               t.UpdatedAt,
		"idle_seconds":             idleSecs,
		"is_most_recent":           idx == 0,
		"assistant_asked_question": askedQuestion,
		"needs_user_reply":         pendingCount > 0 || t.NeedsUser || askedQuestion,
		"summary":                  truncateText(cmp.Or(t.Summary, t.Title), 180),
		"recent_turns":             recentTurns,
	}
	if len(t.ActiveSessions) > 0 {
		stateObj["active_sessions"] = t.ActiveSessions
	}
	return criterion, stateObj, meta
}

func (e *Engine) buildTopicClassificationInputs(
	ch Channel,
	cleanText string,
	candidates []Topic,
	briefingItems []BriefingItem,
	wantsFrontier, allowCompound bool,
) (map[string]any, []DecisionQuestion, map[string]Topic, map[string]BriefingItem, map[string]topicCandidateMeta) {
	now := time.Now().UTC()
	pendingByTopic := e.store.PendingApprovalsByTopic(ch.ID)
	criteria := make(map[string]string, len(candidates)+len(briefingItems)+1)
	criteria["new_topic"] = "Start a brand new topic if this begins an unrelated subject or a new coding/agent task targeting a different repo or goal (not a follow-up, short reply, or clarification to any ongoing topic)"
	topicSummaryList := make([]map[string]any, 0, len(candidates))
	candSet := make(map[string]Topic, len(candidates))
	metaMap := make(map[string]topicCandidateMeta, len(candidates))

	for i, t := range candidates {
		candSet[t.ID] = t
		msgs, _ := e.store.ListMessagesByTopic(ch.ID, t.ID, 6)
		crit, stateObj, meta := formatTopicSnapshot(t, msgs, pendingByTopic[t.ID], now, i)
		criteria[t.ID] = crit
		topicSummaryList = append(topicSummaryList, stateObj)
		metaMap[t.ID] = meta
	}

	briefingMap, briefingSummaryList := buildBriefingClassificationEntries(briefingItems, criteria)

	questions := []DecisionQuestion{{
		ID:           "target_topic",
		Type:         "choice",
		Instructions: "Which ongoing topic or recent briefing item does this user message belong to? Prefer continuing an ongoing topic when relevant, or pick a matching triage:<id> briefing item when replying to a surfaced briefing alert; otherwise pick new_topic.",
		Criteria:     criteria,
	}}
	if wantsFrontier {
		questions = append(questions, DecisionQuestion{
			ID:   "needs_frontier",
			Type: "noul",
			Instructions: "Does this turn require a frontier reasoning model (complex architecture, subtle debugging, multi-step planning, deep trade-off analysis) " +
				"rather than a fast balanced assistant model (routine questions, status checks, simple edits, summarization)?",
			Criteria: map[string]string{
				"true":  "Requires deep reasoning, complex planning, architecture design, or subtle analysis",
				"false": "Routine chat, lookups, greetings, simple tool calls, or straightforward summarization",
			},
		})
	}
	if allowCompound {
		questions = append(questions, DecisionQuestion{
			ID:   "is_compound_multi_topic",
			Type: "noul",
			Instructions: "Does this single message contain 2 or more genuinely independent requests/questions belonging to DIFFERENT topics that should be split and executed as separate topics? " +
				"Do NOT mark true for multiple items/checklists belonging to one topic or for one task merely referencing another topic.",
			Criteria: map[string]string{
				"true":  "Contains 2+ independent requests spanning different topics (e.g. 'fix TLS certs AND check my Tokyo flight')",
				"false": "Single topic, multi-item checklist for one project, or a single request referencing another topic's context",
			},
		})
	}

	state := map[string]any{
		"input":          cleanText,
		"user_message":   cleanText,
		"channel":        ch.ID,
		"current_time":   now.Format(time.RFC3339),
		"ongoing_topics": topicSummaryList,
	}
	if len(candidates) > 0 {
		state["most_recent_topic_id"] = candidates[0].ID
		state["most_recent_idle_seconds"] = metaMap[candidates[0].ID].IdleSeconds
	}
	if len(briefingSummaryList) > 0 {
		state["briefing_items"] = briefingSummaryList
	}
	return state, questions, candSet, briefingMap, metaMap
}

func bestTopicCandidate(tt DecisionAnswer, candSet map[string]Topic) (string, float64) {
	bestID := ""
	bestProb := 0.0
	for id := range candSet {
		if p := tt.Prob(id); p > bestProb {
			bestProb = p
			bestID = id
		}
	}
	return bestID, bestProb
}

func handleNewTopicDecision(pNew float64, bestID string, bestProb float64, mostRecentID string, shortFollowUp, recentInteractive bool) string {
	newThresh := 0.65
	if shortFollowUp && recentInteractive {
		newThresh = 0.80
	}
	if pNew >= newThresh && (bestID == "" || pNew-bestProb >= 0.15) {
		return ""
	}
	if bestID != "" && bestProb >= 0.25 {
		return bestID
	}
	if shortFollowUp && recentInteractive {
		return mostRecentID
	}
	return ""
}

func selectTargetTopicFromDecision(
	tt DecisionAnswer,
	candSet map[string]Topic,
	cleanText string,
	mostRecent Topic,
	metaMap map[string]topicCandidateMeta,
	smartContinueProb float64,
) string {
	chosen := strings.TrimSpace(tt.Value)
	pNew := tt.Prob("new_topic")
	bestID, bestProb := bestTopicCandidate(tt, candSet)

	shortFollowUp := len([]rune(strings.TrimSpace(cleanText))) <= 48 && len(strings.Fields(cleanText)) <= 10
	recentMeta := metaMap[mostRecent.ID]
	recentInteractive := recentMeta.IdleSeconds <= 300 || recentMeta.AskedQuestion || recentMeta.PendingApproval

	if chosen == "new_topic" {
		return handleNewTopicDecision(pNew, bestID, bestProb, mostRecent.ID, shortFollowUp, recentInteractive)
	}

	cand, exists := candSet[chosen]
	if !exists {
		return ""
	}
	prob := tt.Prob(chosen)
	cMeta := metaMap[cand.ID]
	interactiveCand := cMeta.AskedQuestion || cMeta.PendingApproval || (cand.ID == mostRecent.ID && cMeta.IdleSeconds <= 300)
	effThresh := min(smartContinueProb, 0.35)
	if shortFollowUp && interactiveCand {
		effThresh = min(effThresh, 0.25)
	}
	if prob >= effThresh || (prob > 0 && prob >= pNew) {
		return cand.ID
	}
	return ""
}

func collectAutoSecondaryRefs(tt DecisionAnswer, primaryID string, candSet map[string]Topic) []string {
	if len(tt.Probabilities) == 0 {
		return nil
	}
	type scored struct {
		id   string
		prob float64
	}
	var refs []scored
	for id, p := range tt.Probabilities {
		if id == "" || id == "new_topic" || id == primaryID {
			continue
		}
		if _, ok := candSet[id]; !ok || p < 0.22 {
			continue
		}
		refs = append(refs, scored{id: id, prob: p})
	}
	slices.SortFunc(refs, func(a, b scored) int {
		return cmp.Compare(b.prob, a.prob)
	})
	if len(refs) > 2 {
		refs = refs[:2]
	}
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.id)
	}
	return out
}
