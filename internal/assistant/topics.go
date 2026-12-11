package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

var (
	dollarTokenRE   = regexp.MustCompile(`(?:^|\s)\$([a-z][a-z0-9-]*)`)
	fencedCodeRE    = regexp.MustCompile("(?s)```.*?```")
	inlineCodeRE    = regexp.MustCompile("`[^`]*`")
	topicStopWords  = map[string]bool{"a": true, "an": true, "the": true, "to": true, "for": true, "of": true, "in": true, "on": true, "at": true, "is": true, "are": true, "please": true, "can": true, "you": true, "me": true, "my": true, "this": true, "that": true, "it": true, "with": true, "and": true, "or": true, "hi": true, "hey": true}
	archiveBackoffs = []time.Duration{1 * time.Hour, 4 * time.Hour, 12 * time.Hour}
)

func sanitizeSlug(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return ""
	}
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlphaNum {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return ""
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "t-" + out
	}
	return trimSlugPrefix(out, 32)
}

func trimSlugPrefix(s string, maxLen int) string {
	if len(s) <= maxLen {
		return strings.TrimRight(s, "-")
	}
	return strings.TrimRight(s[:maxLen], "-")
}

func makeTopicSlugBase(title string) string {
	cleaned := sanitizeSlug(title)
	if cleaned == "" {
		return "topic"
	}
	parts := strings.Split(cleaned, "-")
	var kept []string
	for _, p := range parts {
		if p == "" || (topicStopWords[p] && len(parts) > 2) {
			continue
		}
		kept = append(kept, p)
		if len(kept) >= 4 {
			break
		}
	}
	if len(kept) == 0 {
		kept = parts[:min(4, len(parts))]
	}
	return cmp.Or(sanitizeSlug(strings.Join(kept, "-")), "topic")
}

const (
	maxInitialTopicTitleRunes = 36
	maxRefinedTopicTitleRunes = 40
)

func trimRunesAtWord(s string, maxRunes, minSpaceIdx int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	cut := string(runes[:maxRunes])
	if idx := strings.LastIndex(cut, " "); idx > minSpaceIdx {
		cut = cut[:idx]
	}
	return strings.TrimSpace(cut)
}

func makeInitialTopicTitle(prompt string, aliases map[string]string) string {
	_, _, stripped := parseTurnDirectives(prompt, aliases)
	if _, rest := parseNewTopicCommand(stripped); rest != "" {
		stripped = rest
	}
	fields := strings.Fields(strings.TrimSpace(stripped))
	if len(fields) == 0 {
		return "New Topic"
	}
	if strings.HasPrefix(fields[0], "$") && len(fields) > 1 {
		fields = fields[1:]
	}
	joined := strings.Join(fields, " ")
	if len([]rune(joined)) <= maxInitialTopicTitleRunes {
		return joined
	}
	cut := trimRunesAtWord(joined, maxInitialTopicTitleRunes, 14)
	trimmed := strings.TrimSpace(strings.TrimRight(cut, ".,:;!?-"))
	if trimmed == "" {
		trimmed = cut
	}
	return trimmed + "…"
}

func parseNewTopicCommand(text string) (bool, string) {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) < 5 {
		return false, text
	}
	first, rest, hasRest := strings.Cut(trimmed, " ")
	if !hasRest || !strings.EqualFold(first, "/new") {
		return false, text
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return false, text
	}
	return true, rest
}

func maskCodeSpans(text string) string {
	masked := fencedCodeRE.ReplaceAllStringFunc(text, func(s string) string {
		return strings.Repeat(" ", len(s))
	})
	return inlineCodeRE.ReplaceAllStringFunc(masked, func(s string) string {
		return strings.Repeat(" ", len(s))
	})
}

func resolveTopicByTokenWithAliases(topics []Topic, slugAliases map[string]string, token string) *Topic {
	clean := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(token, "$")))
	if clean == "" {
		return nil
	}
	for i := range topics {
		if strings.EqualFold(topics[i].Slug, clean) {
			return &topics[i]
		}
	}
	if len(slugAliases) > 0 {
		if targetID := slugAliases[clean]; targetID != "" {
			for i := range topics {
				if topics[i].ID == targetID {
					return &topics[i]
				}
			}
		}
	}
	if len(clean) >= 3 {
		var match *Topic
		for i := range topics {
			if strings.HasPrefix(strings.ToLower(topics[i].Slug), clean) {
				if match != nil {
					return nil
				}
				match = &topics[i]
			}
		}
		if match != nil {
			return match
		}
		for alias, tid := range slugAliases {
			if strings.HasPrefix(strings.ToLower(alias), clean) {
				for i := range topics {
					if topics[i].ID == tid {
						if match != nil && match.ID != topics[i].ID {
							return nil
						}
						match = &topics[i]
					}
				}
			}
		}
		return match
	}
	return nil
}

func parseMergeCommand(text string) (sourceToks []string, targetTok string, ok bool) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) < 2 || !strings.EqualFold(fields[0], "/merge") {
		return nil, "", false
	}
	if len(fields) == 2 {
		return nil, fields[1], true
	}
	return fields[1 : len(fields)-1], fields[len(fields)-1], true
}

type parsedTopicInput struct {
	TargetTopic   *Topic
	ReferencedIDs []string
	ForceNew      bool
	CleanedText   string
}

func parseTopicInputWithAliases(text string, topics []Topic, slugAliases, aliases map[string]string) parsedTopicInput {
	res := parsedTopicInput{CleanedText: strings.TrimSpace(text)}
	// Strip /new <prompt> if present after leading model/auto-approve directives.
	_, _, afterDir := parseTurnDirectives(res.CleanedText, aliases)
	if forceNew, newRest := parseNewTopicCommand(afterDir); forceNew {
		res.ForceNew = true
		// Preserve leading /directives if any, replacing `/new ` before newRest.
		if idx := strings.Index(strings.ToLower(res.CleanedText), "/new "); idx >= 0 {
			res.CleanedText = strings.TrimSpace(strings.TrimRight(res.CleanedText[:idx], " \t") + " " + strings.TrimLeft(res.CleanedText[idx+5:], " \t"))
		} else {
			res.CleanedText = newRest
		}
	}

	// Check leading $slug (outside /directives) to route directly into a topic.
	if !res.ForceNew && len(topics) > 0 {
		trimmedAfterDir := strings.TrimSpace(afterDir)
		if strings.HasPrefix(trimmedAfterDir, "$") {
			tok, rest, _ := strings.Cut(trimmedAfterDir, " ")
			if cand := strings.TrimPrefix(tok, "$"); len(cand) > 0 && cand[0] >= 'a' && cand[0] <= 'z' {
				if matched := resolveTopicByTokenWithAliases(topics, slugAliases, cand); matched != nil {
					res.TargetTopic = matched
					if strings.TrimSpace(rest) != "" {
						if idx := strings.Index(res.CleanedText, tok); idx >= 0 {
							res.CleanedText = strings.TrimSpace(strings.TrimRight(res.CleanedText[:idx], " \t") + " " + strings.TrimLeft(res.CleanedText[idx+len(tok):], " \t"))
						}
					}
				}
			}
		}
	}

	// Find any mid-message $slug references (outside code blocks) for cross-topic context.
	if len(topics) > 0 {
		masked := maskCodeSpans(res.CleanedText)
		matches := dollarTokenRE.FindAllStringSubmatch(masked, -1)
		seen := make(map[string]struct{})
		for _, m := range matches {
			if len(m) < 2 {
				continue
			}
			t := resolveTopicByTokenWithAliases(topics, slugAliases, m[1])
			if t == nil {
				continue
			}
			if res.TargetTopic != nil && t.ID == res.TargetTopic.ID {
				continue
			}
			if _, ok := seen[t.ID]; ok {
				continue
			}
			seen[t.ID] = struct{}{}
			res.ReferencedIDs = append(res.ReferencedIDs, t.ID)
			if len(res.ReferencedIDs) >= 3 {
				break
			}
		}
	}
	return res
}

func (e *Engine) buildReferencedTopicsContext(ch Channel, refIDs []string) string {
	if len(refIDs) == 0 {
		return ""
	}
	var b strings.Builder
	totalBudget := 3600
	for _, tid := range refIDs {
		t, err := e.store.GetTopic(tid)
		if err != nil || t == nil || t.ChannelID != ch.ID {
			continue
		}
		msgs, err := e.store.ListMessagesByTopic(ch.ID, tid, 6)
		if err != nil {
			continue
		}
		header := fmt.Sprintf("### Referenced topic: %s ($%s, status=%s)\n", t.Title, t.Slug, t.Status)
		if b.Len()+len(header) > totalBudget {
			break
		}
		b.WriteString(header)
		for _, m := range msgs {
			if m.Role != "user" && m.Role != "assistant" {
				continue
			}
			line := fmt.Sprintf("- %s: %s\n", m.Role, truncateText(strings.Join(strings.Fields(formatMessageContentForLLM(m)), " "), 260))
			if b.Len()+len(line) > totalBudget {
				break
			}
			b.WriteString(line)
		}
	}
	return strings.TrimSpace(b.String())
}

type topicClassificationResult struct {
	TopicID            string
	ReferencedTopicIDs []string
	IsCompoundSplit    bool
	FrontierProb       *float64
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
	wantsFrontier, allowCompound bool,
) (map[string]any, []DecisionQuestion, map[string]Topic, map[string]topicCandidateMeta) {
	now := time.Now().UTC()
	pendingByTopic := e.store.PendingApprovalsByTopic(ch.ID)
	criteria := make(map[string]string, len(candidates)+1)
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

	questions := []DecisionQuestion{{
		ID:           "target_topic",
		Type:         "choice",
		Instructions: "Which ongoing topic does this user message belong to? Prefer continuing an ongoing topic (especially the most recent topic or one where the assistant asked a question) unless there is a clear shift to an unrelated subject.",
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
		"input":                    cleanText,
		"user_message":             cleanText,
		"channel":                  ch.ID,
		"current_time":             now.Format(time.RFC3339),
		"most_recent_topic_id":     candidates[0].ID,
		"most_recent_idle_seconds": metaMap[candidates[0].ID].IdleSeconds,
		"ongoing_topics":           topicSummaryList,
	}
	return state, questions, candSet, metaMap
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

func (e *Engine) classifyTurnWithTopics(
	ctx context.Context,
	cfg Config,
	ch Channel,
	cleanText string,
	ongoing []Topic,
	wantsFrontierCheck, allowCompoundSplit bool,
) topicClassificationResult {
	if len(ongoing) == 0 {
		return topicClassificationResult{}
	}
	candidates := sortTopicsByUpdatedDesc(ongoing)
	if len(candidates) > 8 {
		candidates = candidates[:8]
	}

	recencyFallback := func() string {
		if ts, ok := parseMessageTime(candidates[0].UpdatedAt); ok && time.Since(ts) <= 10*time.Minute {
			return candidates[0].ID
		}
		return ""
	}

	if normalizeRoutingConfig(cfg.Routing).Mode == RoutingModeOff || strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.Models.Decision) == "" {
		return topicClassificationResult{TopicID: recencyFallback()}
	}

	canCompound := allowCompoundSplit && len(strings.TrimSpace(cleanText)) >= 24 && canRunObserver(cfg)
	state, questions, candSet, metaMap := e.buildTopicClassificationInputs(ch, cleanText, candidates, wantsFrontierCheck, canCompound)
	cCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:      "foreground",
		Module:    "topics",
		Stream:    "topics.classify",
		ChannelID: ch.ID,
	})
	ans, err := e.llm.DecideState(cCtx, cfg, state, questions)
	if err != nil {
		return topicClassificationResult{TopicID: recencyFallback()}
	}

	var res topicClassificationResult
	if nf, ok := ans["needs_frontier"]; ok {
		p := nf.Prob("true")
		res.FrontierProb = &p
	} else if tAns, hasTier := ans["tier"]; hasTier {
		p := tAns.Prob("frontier")
		res.FrontierProb = &p
	}
	if comp, ok := ans["is_compound_multi_topic"]; ok {
		res.IsCompoundSplit = comp.Prob("true") >= 0.78
	}

	if tt, ok := ans["target_topic"]; ok && strings.TrimSpace(tt.Value) != "" {
		chosen := strings.TrimSpace(tt.Value)
		res.TopicID = selectTargetTopicFromDecision(tt, candSet, cleanText, candidates[0], metaMap, normalizeTopicsConfig(cfg.Topics).SmartContinueProb)
		if chosen == res.TopicID || res.TopicID != "" || chosen == "new_topic" {
			if res.TopicID != "" {
				res.ReferencedTopicIDs = collectAutoSecondaryRefs(tt, res.TopicID, candSet)
			}
			return res
		}
	}

	// Compatibility with single-topic Decisions mocks returning `same_topic`.
	if st, ok := ans["same_topic"]; ok {
		if st.Prob("true") >= DefaultSameTopicProb {
			res.TopicID = candidates[0].ID
		}
		return res
	}

	res.TopicID = recencyFallback()
	return res
}

func (e *Engine) isStarted() bool {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	return e.cancel != nil && !e.stopped
}

func shouldRefineTopicTitle(top *Topic, msgCount int, force bool) bool {
	if top == nil || top.TitleLocked || msgCount < 1 || (!force && msgCount < 2) {
		return false
	}
	if force {
		return true
	}
	if top.TitleMsgCount == 0 && !top.TitleRefined {
		return true
	}
	if top.TitleMsgCount < 4 && msgCount >= 4 {
		return true
	}
	if top.TitleMsgCount < 10 && msgCount >= 10 {
		return true
	}
	if top.TitleMsgCount < 20 && msgCount >= 20 {
		return true
	}
	return msgCount >= 32 && msgCount-top.TitleMsgCount >= 12
}

func formatTopicTitleTranscript(msgs []Message) string {
	var dialog []Message
	var silentOnly []Message
	for _, m := range msgs {
		if (m.Role == "user" || m.Role == "assistant") && strings.TrimSpace(m.Content) != "" {
			if isUntrustedSilentNoteSource(m.Source) {
				silentOnly = append(silentOnly, m)
			} else {
				dialog = append(dialog, m)
			}
		}
	}
	if len(dialog) == 0 {
		dialog = silentOnly
	}
	if len(dialog) > 8 {
		dialog = append(append([]Message(nil), dialog[:2]...), dialog[len(dialog)-6:]...)
	}
	var b strings.Builder
	for i, m := range dialog {
		if i == 2 && len(dialog) > 8 {
			b.WriteString("...\n")
		}
		role := "User"
		if m.Role == "assistant" {
			role = "Assistant"
		}
		text := truncateText(strings.Join(strings.Fields(stripUntrustedEventFence(m.Content)), " "), 220)
		fmt.Fprintf(&b, "%s: %s\n", role, text)
	}
	return strings.TrimSpace(b.String())
}

const (
	topicTitleRefineMaxTokens    = 1024
	topicTitleRefineTimeout      = 25 * time.Second
	topicTitleRefineErrorBackoff = 5 * time.Minute
)

func buildTopicTitlePromptFromTranscript(top Topic, transcript string, force bool) (sys, prompt string) {
	if !top.TitleRefined && top.TitleMsgCount == 0 && !force {
		sys = "Generate a concise, specific 2-4 word title (under 36 characters) summarizing this conversation topic. Avoid generic filler like 'Quick Question' or 'Help With'. Reply ONLY with the plain title (no quotes, markdown, or trailing punctuation)."
		prompt = transcript
		return sys, prompt
	}
	sys = "Review the current topic title against the conversation excerpt. If the current title still accurately captures the full topic and is concise (2-4 words, under 36 characters), reply ONLY with KEEP. Otherwise reply ONLY with a better, concise 2-4 word title under 36 characters (no quotes, markdown, or trailing punctuation)."
	prompt = fmt.Sprintf("Current title: %s\n\nConversation:\n%s", top.Title, transcript)
	return sys, prompt
}

func cleanRefinedTopicTitle(raw string) (title string, keep bool) {
	firstLine := ""
	for line := range strings.SplitSeq(raw, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			firstLine = trimmed
			break
		}
	}
	cleaned := strings.Trim(strings.Join(strings.Fields(firstLine), " "), "\"'`.,:;-")
	if cleaned == "" || strings.EqualFold(cleaned, "KEEP") || strings.HasPrefix(cleaned, "{") || strings.HasPrefix(cleaned, "[") {
		return "", true
	}
	if len([]rune(cleaned)) > maxRefinedTopicTitleRunes {
		cleaned = strings.TrimRight(trimRunesAtWord(cleaned, maxRefinedTopicTitleRunes, 16), "\"'`.,:;- ")
	}
	return cleaned, cleaned == ""
}

func (e *Engine) tryStartTitleRefine(topicID string, force bool) bool {
	e.titleMu.Lock()
	defer e.titleMu.Unlock()
	if e.titleRefining == nil {
		e.titleRefining = make(map[string]bool)
	}
	if e.titleRefining[topicID] {
		return false
	}
	if !force && e.titleRefineErrAt != nil {
		if failedAt, ok := e.titleRefineErrAt[topicID]; ok && e.nowUTC().Sub(failedAt) < topicTitleRefineErrorBackoff {
			return false
		}
	}
	e.titleRefining[topicID] = true
	return true
}

func (e *Engine) finishTitleRefine(topicID string, failed bool) {
	e.titleMu.Lock()
	delete(e.titleRefining, topicID)
	if failed {
		if e.titleRefineErrAt == nil {
			e.titleRefineErrAt = make(map[string]time.Time)
		}
		e.titleRefineErrAt[topicID] = e.nowUTC()
	} else if e.titleRefineErrAt != nil {
		delete(e.titleRefineErrAt, topicID)
	}
	e.titleMu.Unlock()
}

func (e *Engine) maybeRefineTopicTitle(ctx context.Context, cfg Config, ch Channel, topicID string, force bool) {
	if !e.isStarted() || strings.TrimSpace(topicID) == "" || !canRunObserver(cfg) {
		return
	}
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil || top.TitleLocked {
		return
	}
	msgCount, err := e.store.CountTopicDialogMessages(ch.ID, topicID)
	if err != nil || !shouldRefineTopicTitle(top, msgCount, force) {
		return
	}
	if !e.tryStartTitleRefine(topicID, force) {
		return
	}
	snapshot := *top
	e.spawnBG(ctx, topicTitleRefineTimeout, func(tCtx context.Context) {
		failed := false
		defer func() {
			e.finishTitleRefine(topicID, failed)
		}()
		msgs, mErr := e.store.ListMessagesByTopic(ch.ID, topicID, 30)
		if mErr != nil || len(msgs) == 0 {
			return
		}
		transcript := formatTopicTitleTranscript(msgs)
		if transcript == "" {
			return
		}
		sys, prompt := buildTopicTitlePromptFromTranscript(snapshot, transcript, force)
		rCtx := telemetry.WithInferenceMeta(tCtx, telemetry.InferenceMeta{
			Lane:      "background",
			Module:    "topics",
			Stream:    "topics.title_refine",
			ChannelID: ch.ID,
			TopicID:   topicID,
		})
		raw, cErr := e.llm.CompleteText(rCtx, cfg, cmp.Or(cfg.Models.Fast, concreteDefaultChat(cfg)), sys, prompt, topicTitleRefineMaxTokens)
		if cErr != nil {
			failed = true
			return
		}
		cleaned, keep := cleanRefinedTopicTitle(raw)
		refined := true
		patch := TopicPatch{
			TitleRefined:  &refined,
			TitleMsgCount: &msgCount,
		}
		changedTitle := false
		if !keep && !strings.EqualFold(cleaned, snapshot.Title) {
			newSlug := makeTopicSlugBase(cleaned)
			patch.Title = &cleaned
			patch.Slug = &newSlug
			changedTitle = true
		}
		if _, uErr := e.store.UpdateTopic(topicID, patch); uErr == nil && changedTitle {
			e.publishEvent(StreamEvent{
				Type:      "topics_updated",
				ChannelID: ch.ID,
				TopicID:   topicID,
			})
		}
	})
}

func (e *Engine) bindTopicSession(topicID string, refs ...string) {
	cleanTopic := strings.TrimSpace(topicID)
	if cleanTopic == "" || e.store == nil {
		return
	}
	var add []string
	for _, r := range refs {
		if c := strings.TrimSpace(r); c != "" {
			add = append(add, c)
		}
	}
	if len(add) == 0 {
		return
	}
	top, err := e.store.GetTopic(cleanTopic)
	if err != nil {
		return
	}
	merged := normalizeSessionRefs(append(append([]string(nil), top.ActiveSessions...), add...))
	if slices.Equal(merged, top.ActiveSessions) {
		return
	}
	_, _ = e.store.UpdateTopic(cleanTopic, TopicPatch{ActiveSessions: &merged})
}

func topicMatchesWatch(t Topic, preview string, w AgentWatchInfo) bool {
	if strings.TrimSpace(w.TopicID) != "" {
		return strings.TrimSpace(w.TopicID) == t.ID
	}
	var targets []string
	for _, cand := range []string{w.TargetSession, w.TargetName} {
		if c := strings.ToLower(strings.TrimSpace(cand)); c != "" {
			targets = append(targets, c)
		}
	}
	if w.TargetDevice != "" && w.TargetName != "" {
		targets = append(targets, strings.ToLower(strings.TrimSpace(w.TargetDevice)+"/"+strings.TrimSpace(w.TargetName)))
	}
	for _, bound := range t.ActiveSessions {
		b := strings.ToLower(strings.TrimSpace(bound))
		if b == "" {
			continue
		}
		if slices.Contains(targets, b) {
			return true
		}
	}
	hay := strings.ToLower(t.Title + " " + t.Summary + " " + preview)
	for _, needle := range []string{w.TargetName, w.TargetSession} {
		n := strings.ToLower(strings.TrimSpace(needle))
		if n != "" && strings.Contains(hay, n) {
			return true
		}
	}
	return false
}

func attentionRank(state string) int {
	switch state {
	case "needs_user":
		return 0
	case "running":
		return 1
	case "queued":
		return 2
	case "waiting_agent":
		return 3
	case "open":
		return 4
	case TopicStatusArchived:
		return 5
	default:
		return 6
	}
}

func sortTopicViews(out []TopicView) {
	slices.SortStableFunc(out, func(a, b TopicView) int {
		if c := cmp.Compare(attentionRank(a.AttentionState), attentionRank(b.AttentionState)); c != 0 {
			return c
		}
		if a.Pinned != b.Pinned {
			if a.Pinned {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(b.UpdatedAt, a.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ChannelID, b.ChannelID); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

func (e *Engine) listTopicsForChannel(ch Channel, includeArchived bool) ([]TopicView, error) {
	topics, err := e.store.ListTopics(ch.ID, ch.ContextEpoch, includeArchived)
	if err != nil {
		return nil, err
	}
	pendingMap := e.store.PendingApprovalsByTopic(ch.ID)
	queuedMap := e.store.CountQueuedInboxByTopic(ch.ID)
	timerMap := e.store.ActiveTimersByTopic(ch.ID)
	msgCounts, previews := e.store.TopicMessageStats(ch.ID, ch.ContextEpoch)
	runs := e.ActiveRunsForChannel(ch.ID)
	runByTopic := make(map[string]*ActiveRun, len(runs))
	for i := range runs {
		if runs[i].TopicID != "" {
			cp := runs[i]
			runByTopic[cp.TopicID] = &cp
		}
	}
	var watches []AgentWatchInfo
	if e.deps != nil {
		watches, _ = e.deps.ListWatches(ch.ID)
	}

	out := make([]TopicView, 0, len(topics))
	for _, t := range topics {
		prev := previews[t.ID]
		if prev == "" {
			prev = t.Summary
		}
		tv := TopicView{
			Topic:            t,
			PendingApprovals: pendingMap[t.ID],
			QueuedCount:      queuedMap[t.ID],
			ActiveTimers:     timerMap[t.ID],
			ActiveRun:        runByTopic[t.ID],
			MessageCount:     msgCounts[t.ID],
			LastPreview:      prev,
		}
		switch {
		case t.Status == TopicStatusArchived || t.Status == TopicStatusDone:
			tv.AttentionState = t.Status
		case tv.PendingApprovals > 0 || t.NeedsUser:
			tv.AttentionState = "needs_user"
		case tv.ActiveRun != nil:
			tv.AttentionState = "running"
		case tv.QueuedCount > 0:
			tv.AttentionState = "queued"
		default:
			tv.AttentionState = "open"
			for _, w := range watches {
				if topicMatchesWatch(t, prev, w) || (w.TopicID == "" && len(topics) == 1) {
					tv.AttentionState = "waiting_agent"
					break
				}
			}
		}
		out = append(out, tv)
	}
	return out, nil
}

// ListChannelTopics returns enriched TopicViews for channelID ordered by attention state and recency.
func (e *Engine) ListChannelTopics(channelID string, includeArchived bool) ([]TopicView, error) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	ch, err := e.store.GetChannel(cleanCh)
	if err != nil {
		return nil, err
	}
	out, err := e.listTopicsForChannel(*ch, includeArchived)
	if err != nil {
		return nil, err
	}
	sortTopicViews(out)
	return out, nil
}

// ListAllTopics returns enriched TopicViews across all writable channels ordered by attention state and recency.
func (e *Engine) ListAllTopics(includeArchived bool) ([]TopicView, error) {
	channels, err := e.store.ListChannels()
	if err != nil {
		return nil, err
	}
	var out []TopicView
	for _, ch := range channels {
		if ch.ID == "events" {
			continue
		}
		items, err := e.listTopicsForChannel(ch, includeArchived)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	sortTopicViews(out)
	return out, nil
}

// CreateChannelTopic manually creates a new ongoing topic in channelID.
func (e *Engine) CreateChannelTopic(channelID, title, model string) (Topic, error) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	if cleanCh == "events" {
		return Topic{}, newErr("#events is read-only and does not support topics", http.StatusBadRequest)
	}
	ch, err := e.store.GetChannel(cleanCh)
	if err != nil {
		return Topic{}, err
	}
	cleanTitle := cmp.Or(strings.TrimSpace(title), "New Topic")
	top, err := e.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        cleanTitle,
		Model:        strings.TrimSpace(model),
		Status:       TopicStatusOngoing,
		TitleRefined: strings.TrimSpace(title) != "",
		TitleLocked:  strings.TrimSpace(title) != "",
	})
	if err != nil {
		return Topic{}, err
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: top.ID, Data: top})
	return top, nil
}

// UpdateChannelTopic updates title, status (ongoing/archived/done), or pinned state of a topic.
// Transitioning to archived/done revokes any topic FrontierGrant and flushes topic-scoped Observer memory.
func (e *Engine) UpdateChannelTopic(ctx context.Context, topicID string, patch TopicPatch) (Topic, error) {
	return e.updateChannelTopicInternal(ctx, topicID, patch, "")
}

func (e *Engine) updateChannelTopicInternal(ctx context.Context, topicID string, patch TopicPatch, skipDiscordExternalID string) (Topic, error) {
	before, err := e.store.GetTopic(topicID)
	if err != nil {
		return Topic{}, err
	}
	if patch.Title != nil && strings.TrimSpace(*patch.Title) != "" && patch.TitleLocked != nil && *patch.TitleLocked && patch.Slug == nil {
		derivedSlug := makeTopicSlugBase(*patch.Title)
		patch.Slug = &derivedSlug
	}
	updated, err := e.store.UpdateTopic(topicID, patch)
	if err != nil {
		return Topic{}, err
	}
	if before.Status == TopicStatusOngoing && updated.Status != TopicStatusOngoing {
		_ = e.store.DeleteTopicFrontierGrant(updated.ChannelID, updated.ID)
		_ = e.RevokeAuthGrant(updated.ChannelID, updated.ID, "", "topic_closed")
		if n, _ := e.store.DeleteTimersForTopic(updated.ID); n > 0 {
			e.publishEvent(StreamEvent{
				Type:      "timers_updated",
				ChannelID: updated.ChannelID,
				TopicID:   updated.ID,
				Data:      map[string]any{"action": "deleted", "topic_id": updated.ID},
			})
		}
		if n, _ := e.store.RetireTopicNotifyJobs(updated.ID, "Bound topic closed"); n > 0 {
			e.publishNotifyJobsUpdated("completed", nil)
		}
		if cancelled, cErr := e.store.CancelPendingTopicApprovals(updated.ChannelID, updated.ID, "topic closed"); cErr == nil {
			e.cancelPendingApprovals(cancelled, "topic closed")
		}
		e.clearActiveMCPServers(updated.ChannelID, updated.ID)
		if len(updated.ActiveMCPServers) > 0 {
			empty := []string{}
			if cleared, cErr := e.store.UpdateTopic(updated.ID, TopicPatch{ActiveMCPServers: &empty}); cErr == nil {
				updated = cleared
			}
		}
		reason := "Topic resolved"
		if updated.Status == TopicStatusArchived {
			reason = "Topic archived"
		}
		e.ResolveOpenWidgetActionsForTopic(ctx, updated.ID, uidsl.WidgetActionStatusResolved, reason, "topic", skipDiscordExternalID)
		e.emitTopicBindingsClosed(updated.ID)
		e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: updated.ChannelID, TopicID: updated.ID})
		e.flushObserverForTopicAsync(ctx, updated.ChannelID, updated.ID)
	} else if before.NeedsUser && !updated.NeedsUser {
		e.ResolveOpenWidgetActionsForTopic(ctx, updated.ID, uidsl.WidgetActionStatusResolved, "Resolved", "pipeline", skipDiscordExternalID)
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: updated.ChannelID, TopicID: updated.ID, Data: updated})
	return updated, nil
}

// ReassignMessageTopic moves a message (and its linked reply) to targetTopicID (same or cross-channel), or splits it into a brand-new topic.
func (e *Engine) ReassignMessageTopic(msgID int64, targetTopicID string, split bool) (Topic, error) {
	msg, err := e.store.GetMessageByID(msgID)
	if err != nil {
		return Topic{}, err
	}
	ch, err := e.store.GetChannel(msg.ChannelID)
	if err != nil {
		return Topic{}, err
	}
	var dest Topic
	if split || strings.TrimSpace(targetTopicID) == "" {
		created, cErr := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        makeInitialTopicTitle(msg.Content, e.Config().Models.Aliases),
			Summary:      truncateText(msg.Content, 160),
			Status:       TopicStatusOngoing,
		})
		if cErr != nil {
			return Topic{}, cErr
		}
		dest = created
	} else {
		got, gErr := e.store.GetTopic(targetTopicID)
		if gErr != nil {
			return Topic{}, gErr
		}
		_ = e.store.TouchTopic(got.ID, "", true)
		got.Status = TopicStatusOngoing
		dest = *got
	}
	if err := e.store.MoveMessageToTopic(msg.ID, dest.ID); err != nil {
		return Topic{}, err
	}
	e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: dest.ChannelID, TopicID: dest.ID, Data: map[string]any{"id": msg.ID, "topic_id": dest.ID}})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: dest.ChannelID, TopicID: dest.ID, Data: dest})
	if dest.ChannelID != msg.ChannelID {
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: msg.ChannelID, TopicID: msg.TopicID})
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: msg.ChannelID, TopicID: msg.TopicID})
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: dest.ChannelID, TopicID: dest.ID})
	}
	e.appendSystemChannelNotice("events", "topic_op:reassign", fmt.Sprintf("[INFO] `topic.reassigned` — msg #%d moved to #%s `$%s` (%s)", msg.ID, dest.ChannelID, dest.Slug, dest.Title))
	e.recordTopicCurationFeedback("reassign", dest.ChannelID, dest.Title, truncateText(msg.Content, 100))
	return dest, nil
}

// MoveTopicToChannel moves topicID (and all linked messages, runs, timers, notify jobs, and bindings) to targetChannelID.
func (e *Engine) MoveTopicToChannel(ctx context.Context, topicID, targetChannelID string) (Topic, error) {
	_ = ctx
	before, err := e.store.GetTopic(topicID)
	if err != nil {
		return Topic{}, err
	}
	targetCh := normalizeChannelIDValue(targetChannelID)
	if targetCh == "" || targetCh == "events" {
		return Topic{}, newErr("target channel_id must be a writable channel", http.StatusBadRequest)
	}
	if before.ChannelID == targetCh {
		return *before, nil
	}
	updated, err := e.store.MoveTopicChannel(before.ID, targetCh)
	if err != nil {
		return Topic{}, err
	}
	oldKey := runKey(before.ChannelID, before.ID)
	newKey := runKey(updated.ChannelID, updated.ID)

	var movedRun ActiveRun
	var hasMovedRun bool
	e.runMu.Lock()
	if cur, ok := e.activeRuns[oldKey]; ok {
		delete(e.activeRuns, oldKey)
		cur.ChannelID = updated.ChannelID
		cur.TopicID = updated.ID
		cur.TopicTitle = updated.Title
		e.activeRuns[newKey] = cur
		movedRun = cloneActiveRun(cur.ActiveRun)
		hasMovedRun = true
	}
	e.runMu.Unlock()

	e.activeMCPMu.Lock()
	if oldSet := e.activeMCP[oldKey]; len(oldSet) > 0 {
		e.activeMCP[newKey] = oldSet
	}
	delete(e.activeMCP, oldKey)
	e.activeMCPMu.Unlock()

	if hasMovedRun {
		e.publishEvent(StreamEvent{
			Type:      "run.updated",
			RunID:     cmp.Or(movedRun.RunID, newKey),
			ChannelID: updated.ChannelID,
			TopicID:   updated.ID,
			Data:      movedRun,
		})
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: before.ChannelID, TopicID: before.ID})
	e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: before.ChannelID, TopicID: before.ID})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: updated.ChannelID, TopicID: updated.ID, Data: updated})
	e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: updated.ChannelID, TopicID: updated.ID})
	e.appendSystemChannelNotice("events", "topic_op:move", fmt.Sprintf("[INFO] `topic.moved` — `$%s` (%s) moved `#%s` -> `#%s`", updated.Slug, updated.Title, before.ChannelID, updated.ChannelID))
	e.notify()
	return updated, nil
}

// MergeTopicsBatch atomically merges one or more source topics (across any channels) into targetID,
// appends a merge receipt in the destination topic, broadcasts SSE updates, and records one-way audit/feedback sinks.
func (e *Engine) MergeTopicsBatch(ctx context.Context, sourceIDs []string, targetID, newTitle string) (Topic, []Topic, error) {
	dstID := strings.TrimSpace(targetID)
	if dstID == "" {
		return Topic{}, nil, newErr("target_topic_id is required", http.StatusBadRequest)
	}
	dst, err := e.store.GetTopic(dstID)
	if err != nil {
		return Topic{}, nil, err
	}

	seen := map[string]bool{dst.ID: true}
	var sources []Topic
	for _, rawID := range sourceIDs {
		clean := strings.TrimSpace(rawID)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		src, sErr := e.store.GetTopic(clean)
		if sErr != nil {
			return Topic{}, nil, sErr
		}
		sources = append(sources, *src)
	}
	if len(sources) == 0 {
		return Topic{}, nil, newErr("at least one distinct source topic is required", http.StatusBadRequest)
	}

	dstKey := runKey(dst.ChannelID, dst.ID)
	e.runMu.Lock()
	activeCount := 0
	if _, dstRunning := e.activeRuns[dstKey]; dstRunning {
		activeCount++
	}
	for _, src := range sources {
		if _, srcRunning := e.activeRuns[runKey(src.ChannelID, src.ID)]; srcRunning {
			activeCount++
		}
	}
	e.runMu.Unlock()
	if activeCount > 1 {
		return Topic{}, nil, newErr("multiple topics currently have active runs; wait or stop one before merging", http.StatusConflict)
	}

	affectedChannels := map[string]bool{dst.ChannelID: true}
	mergedSources := make([]Topic, 0, len(sources))
	curDst := *dst
	for _, src := range sources {
		affectedChannels[src.ChannelID] = true
		srcKey := runKey(src.ChannelID, src.ID)
		nextDst, mErr := e.store.MergeTopics(src.ID, curDst.ID)
		if mErr != nil {
			return Topic{}, nil, mErr
		}
		curDst = nextDst
		mergedSources = append(mergedSources, src)
		e.rekeyActiveTopicRuntime(srcKey, dstKey, curDst)
	}

	cleanTitle := strings.TrimSpace(newTitle)
	if cleanTitle != "" && !strings.EqualFold(cleanTitle, curDst.Title) {
		locked := true
		slug := makeTopicSlugBase(cleanTitle)
		if updated, uErr := e.store.UpdateTopic(curDst.ID, TopicPatch{Title: &cleanTitle, Slug: &slug, TitleLocked: &locked}); uErr == nil {
			curDst = updated
		}
	}

	e.appendMergeReceiptMessage(curDst, mergedSources)
	for chID := range affectedChannels {
		e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: chID, TopicID: curDst.ID, Data: curDst})
		e.publishEvent(StreamEvent{Type: "messages.invalidate", ChannelID: chID, TopicID: curDst.ID})
	}
	srcSummary := summarizeMergedTopicSlugs(mergedSources)
	e.appendSystemChannelNotice("events", "topic_op:merge", fmt.Sprintf("[INFO] `topic.merged` — merged %s into #%s `$%s` (%s)", srcSummary, curDst.ChannelID, curDst.Slug, curDst.Title))
	e.recordTopicCurationFeedback("merge", curDst.ChannelID, curDst.Title, srcSummary)
	if cleanTitle == "" {
		e.maybeRefineTopicTitle(ctx, e.Config(), Channel{ID: curDst.ChannelID, ContextEpoch: curDst.ContextEpoch}, curDst.ID, true)
	}
	e.notify()
	return curDst, mergedSources, nil
}

func (e *Engine) rekeyActiveTopicRuntime(srcKey, dstKey string, merged Topic) {
	var movedRun ActiveRun
	var hasMovedRun bool
	e.runMu.Lock()
	if cur, ok := e.activeRuns[srcKey]; ok {
		if _, busy := e.activeRuns[dstKey]; !busy {
			delete(e.activeRuns, srcKey)
			cur.ChannelID = merged.ChannelID
			cur.TopicID = merged.ID
			cur.TopicTitle = merged.Title
			e.activeRuns[dstKey] = cur
			movedRun = cloneActiveRun(cur.ActiveRun)
			hasMovedRun = true
		}
	}
	e.runMu.Unlock()
	if hasMovedRun {
		e.publishEvent(StreamEvent{
			Type:      "run.updated",
			RunID:     cmp.Or(movedRun.RunID, dstKey),
			ChannelID: merged.ChannelID,
			TopicID:   merged.ID,
			Data:      movedRun,
		})
	}

	e.activeMCPMu.Lock()
	if srcSet := e.activeMCP[srcKey]; len(srcSet) > 0 {
		dstSet := e.activeMCP[dstKey]
		if dstSet == nil {
			dstSet = make(map[string]bool, len(srcSet))
			e.activeMCP[dstKey] = dstSet
		}
		for srv := range srcSet {
			dstSet[srv] = true
		}
	}
	delete(e.activeMCP, srcKey)
	e.activeMCPMu.Unlock()
}

func summarizeMergedTopicSlugs(sources []Topic) string {
	parts := make([]string, 0, len(sources))
	for _, s := range sources {
		parts = append(parts, fmt.Sprintf("#%s/$%s", s.ChannelID, s.Slug))
	}
	return strings.Join(parts, ", ")
}

func (e *Engine) appendMergeReceiptMessage(dst Topic, sources []Topic) {
	if e == nil || e.store == nil || len(sources) == 0 {
		return
	}
	srcWidgets := make([]map[string]any, 0, len(sources))
	labels := make([]string, 0, len(sources))
	for _, s := range sources {
		labels = append(labels, fmt.Sprintf("$%s", s.Slug))
		srcWidgets = append(srcWidgets, map[string]any{
			"topic_id":   s.ID,
			"channel_id": s.ChannelID,
			"slug":       s.Slug,
			"title":      s.Title,
		})
	}
	_, _ = e.store.AppendMessage(Message{
		ChannelID:    dst.ChannelID,
		ContextEpoch: dst.ContextEpoch,
		TopicID:      dst.ID,
		Role:         "assistant",
		Content:      fmt.Sprintf("Merged %d topic(s): %s", len(sources), strings.Join(labels, ", ")),
		Source:       "topic_merge",
		Observed:     true,
		Widgets: []WidgetPayload{{
			Kind: "topic_merge",
			Data: map[string]any{"sources": srcWidgets},
		}},
	})
}

type compoundSplitPart struct {
	TopicID string `json:"topic_id"`
	Title   string `json:"title"`
	Text    string `json:"text"`
}

func extractJSONObjectText(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "```") {
		if idx := strings.Index(trimmed, "\n"); idx >= 0 {
			trimmed = trimmed[idx+1:]
		}
		if end := strings.LastIndex(trimmed, "```"); end >= 0 {
			trimmed = trimmed[:end]
		}
	}
	trimmed = strings.TrimSpace(trimmed)
	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		return trimmed[start : end+1]
	}
	return trimmed
}

func (e *Engine) splitCompoundPrompt(ctx context.Context, cfg Config, userText string, ongoing []Topic) ([]compoundSplitPart, error) {
	model := cmp.Or(cfg.Models.Fast, concreteDefaultChat(cfg))
	if strings.TrimSpace(model) == "" {
		return nil, errSplitDispatched
	}
	candRows := make([]map[string]string, 0, len(ongoing))
	validIDs := make(map[string]bool, len(ongoing))
	for i, t := range sortTopicsByUpdatedDesc(ongoing) {
		if i >= 8 {
			break
		}
		validIDs[t.ID] = true
		candRows = append(candRows, map[string]string{
			"id":      t.ID,
			"slug":    t.Slug,
			"title":   t.Title,
			"summary": truncateText(t.Summary, 140),
		})
	}
	candJSON, _ := json.Marshal(candRows)
	sys := "Split a multi-topic user message into 2 to 3 focused sub-prompts ONLY when it contains genuinely distinct requests on different topics. " +
		"Never split a single project checklist or related questions into multiple parts. " +
		"Respond ONLY with valid JSON: {\"parts\":[{\"topic_id\":\"<existing id or new_topic>\",\"title\":\"<short 2-5 word title if new_topic>\",\"text\":\"<standalone sub-prompt preserving user intent>\"}]}"
	prompt := fmt.Sprintf("Ongoing topics: %s\n\nUser message:\n%s", string(candJSON), userText)
	sCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
		Lane:   "foreground",
		Module: "topics",
		Stream: "topics.compound_split",
	})
	raw, err := e.llm.CompleteText(sCtx, cfg, model, sys, prompt, 360)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Parts []compoundSplitPart `json:"parts"`
	}
	if err := json.Unmarshal([]byte(extractJSONObjectText(raw)), &parsed); err != nil {
		return nil, err
	}
	var cleaned []compoundSplitPart
	for _, p := range parsed.Parts {
		txt := strings.TrimSpace(p.Text)
		if txt == "" {
			continue
		}
		tid := strings.TrimSpace(p.TopicID)
		if tid != "new_topic" && !validIDs[tid] {
			tid = "new_topic"
		}
		cleaned = append(cleaned, compoundSplitPart{
			TopicID: tid,
			Title:   strings.TrimSpace(p.Title),
			Text:    txt,
		})
		if len(cleaned) >= 3 {
			break
		}
	}
	if len(cleaned) < 2 {
		return nil, fmt.Errorf("fewer than 2 parts extracted")
	}
	return cleaned, nil
}

func (e *Engine) dispatchCompoundSplit(
	ctx context.Context,
	cfg Config,
	ch Channel,
	ev InboxEvent,
	payload map[string]any,
	userText string,
	msgID int64,
	ongoing []Topic,
) bool {
	parts, err := e.splitCompoundPrompt(ctx, cfg, userText, ongoing)
	if err != nil || len(parts) < 2 {
		return false
	}

	parentMsg, _ := e.store.GetMessageByID(msgID)
	candByID := make(map[string]Topic, len(ongoing))
	for _, t := range ongoing {
		candByID[t.ID] = t
	}

	type resolvedPart struct {
		topic Topic
		text  string
	}
	var resolved []resolvedPart
	seenExisting := make(map[string]int)
	for _, p := range parts {
		if p.TopicID != "new_topic" {
			if idx, dup := seenExisting[p.TopicID]; dup {
				resolved[idx].text += "\n\n" + p.Text
				continue
			}
			if top, ok := candByID[p.TopicID]; ok {
				seenExisting[top.ID] = len(resolved)
				resolved = append(resolved, resolvedPart{topic: top, text: p.Text})
				continue
			}
		}
		title := cmp.Or(p.Title, makeInitialTopicTitle(p.Text, cfg.Models.Aliases))
		created, cErr := e.store.CreateTopic(Topic{
			ChannelID:     ch.ID,
			ContextEpoch:  ch.ContextEpoch,
			Title:         title,
			Summary:       truncateText(p.Text, 160),
			Model:         strings.TrimSpace(ev.ModelOverride),
			Status:        TopicStatusOngoing,
			TitleRefined:  p.Title != "",
			TitleMsgCount: 2,
		})
		if cErr != nil {
			continue
		}
		resolved = append(resolved, resolvedPart{topic: created, text: p.Text})
	}
	if len(resolved) < 2 {
		return false
	}

	trigSource := cmp.Or(strArg(payload, "source"), ev.Source)
	extID := strArg(payload, "external_id")
	fileIDs := extractFileIDsFromPayload(payload)
	autoApprove, _ := payload["auto_approve"].(bool)

	widgetParts := make([]map[string]any, 0, len(resolved))
	for _, rp := range resolved {
		_ = e.store.TouchTopic(rp.topic.ID, truncateText(rp.text, 160), true)
		childMsg, mErr := e.store.AppendMessage(Message{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			TopicID:      rp.topic.ID,
			ReplyToID:    msgID,
			Role:         "user",
			Content:      rp.text,
			Source:       "split",
		})
		if mErr != nil {
			continue
		}
		childPayload := map[string]any{
			"message_id":  childMsg.ID,
			"reply_to_id": msgID,
			"content":     rp.text,
			"source":      trigSource,
		}
		if extID != "" {
			childPayload["external_id"] = extID
		}
		if len(fileIDs) > 0 {
			childPayload["file_ids"] = fileIDs
		}
		if autoApprove {
			childPayload["auto_approve"] = true
		}
		if _, _, qErr := e.store.EnqueueInboxTopic(ch.ID, rp.topic.ID, "chat", "", childPayload, ev.ModelOverride); qErr == nil {
			widgetParts = append(widgetParts, map[string]any{
				"topic_id": rp.topic.ID,
				"slug":     rp.topic.Slug,
				"title":    rp.topic.Title,
				"text":     truncateText(rp.text, 120),
			})
		}
	}
	if len(widgetParts) == 0 {
		return false
	}

	if parentMsg != nil {
		widgets := append([]WidgetPayload(nil), parentMsg.Widgets...)
		widgets = append(widgets, WidgetPayload{
			Kind: "topic_split",
			Data: map[string]any{"parts": widgetParts},
		})
		_ = e.store.UpdateMessageWidgets(msgID, widgets)
	}
	e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: ch.ID, Data: map[string]any{"id": msgID, "topic_id": ""}})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID})
	e.notify()
	return true
}

func (e *Engine) attachTopicRefsWidget(channelID string, msgID int64, refIDs []string) {
	if msgID <= 0 || len(refIDs) == 0 {
		return
	}
	msg, err := e.store.GetMessageByID(msgID)
	if err != nil || msg == nil {
		return
	}
	var refs []map[string]any
	for _, tid := range refIDs {
		t, tErr := e.store.GetTopic(tid)
		if tErr != nil || t == nil || t.ChannelID != channelID {
			continue
		}
		refs = append(refs, map[string]any{
			"topic_id": t.ID,
			"slug":     t.Slug,
			"title":    t.Title,
		})
	}
	if len(refs) == 0 {
		return
	}
	var widgets []WidgetPayload
	for _, w := range msg.Widgets {
		if w.Kind != "topic_refs" {
			widgets = append(widgets, w)
		}
	}
	widgets = append(widgets, WidgetPayload{
		Kind: "topic_refs",
		Data: map[string]any{"refs": refs},
	})
	if err := e.store.UpdateMessageWidgets(msgID, widgets); err == nil {
		e.publishEvent(StreamEvent{Type: "message.updated", ChannelID: channelID, TopicID: msg.TopicID, Data: map[string]any{"id": msgID, "topic_id": msg.TopicID}})
	}
}
