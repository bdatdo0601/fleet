package assistant

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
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
	Incognito     bool
	CleanedText   string
}

func parseIncognitoCommand(text string) (bool, string) {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) < 11 {
		return false, text
	}
	first, rest, hasRest := strings.Cut(trimmed, " ")
	if !hasRest || !strings.EqualFold(first, "/incognito") {
		return false, text
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return false, text
	}
	return true, rest
}

func parseTopicInputWithAliases(text string, topics []Topic, slugAliases, aliases map[string]string) parsedTopicInput {
	res := parsedTopicInput{CleanedText: strings.TrimSpace(text)}
	// Strip /new <prompt> or /incognito <prompt> if present after leading model/auto-approve directives.
	_, _, afterDir := parseTurnDirectives(res.CleanedText, aliases)
	if incog, incogRest := parseIncognitoCommand(afterDir); incog {
		res.ForceNew = true
		res.Incognito = true
		if idx := strings.Index(strings.ToLower(res.CleanedText), "/incognito "); idx >= 0 {
			res.CleanedText = strings.TrimSpace(strings.TrimRight(res.CleanedText[:idx], " \t") + " " + strings.TrimLeft(res.CleanedText[idx+len("/incognito "):], " \t"))
		} else {
			res.CleanedText = incogRest
		}
		afterDir = incogRest
	}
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

func (e *Engine) bindTopicSession(topicID string, refs ...string) {
	cleanTopic := strings.TrimSpace(topicID)
	if cleanTopic == "" || e == nil || e.store == nil {
		return
	}
	chosen := ""
	for _, r := range refs {
		if c := strings.TrimSpace(r); c != "" {
			chosen = c
			break
		}
	}
	if chosen == "" {
		return
	}
	_ = e.AttachSessionToTopic(chosen, cleanTopic, "bind", false)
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
	topicIDs := make([]string, 0, len(topics))
	for _, t := range topics {
		topicIDs = append(topicIDs, t.ID)
	}
	briefingsByTopic, _ := e.store.ListLinkedBriefingsForTopics(topicIDs)
	ownersList, _ := e.store.ListSessionOwnersByIDs(SessionOwnerKindTopic, topicIDs)
	sessionsByTopic := make(map[string][]AttachedSessionSummary)
	for _, o := range ownersList {
		sessionsByTopic[o.OwnerID] = append(sessionsByTopic[o.OwnerID], AttachedSessionSummary{
			SessionID:     o.SessionID,
			OwnerKind:     o.OwnerKind,
			OwnerID:       o.OwnerID,
			Source:        "direct",
			ExplicitWatch: o.ExplicitWatch,
			AttachedBy:    o.AttachedBy,
			UpdatedAt:     o.UpdatedAt,
		})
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
			LinkedBriefings:  briefingsByTopic[t.ID],
			AttachedSessions: sessionsByTopic[t.ID],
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
