package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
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
	archiveBackoffs = []time.Duration{4 * time.Hour, 12 * time.Hour, 24 * time.Hour}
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
	if len(joined) <= 52 {
		return joined
	}
	cut := joined[:52]
	if idx := strings.LastIndex(cut, " "); idx > 20 {
		cut = cut[:idx]
	}
	return strings.TrimSpace(cut) + "…"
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

func resolveTopicByToken(topics []Topic, token string) *Topic {
	clean := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(token, "$")))
	if clean == "" {
		return nil
	}
	for i := range topics {
		if strings.EqualFold(topics[i].Slug, clean) {
			return &topics[i]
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
		return match
	}
	return nil
}

type parsedTopicInput struct {
	TargetTopic   *Topic
	ReferencedIDs []string
	ForceNew      bool
	CleanedText   string
}

func parseTopicInput(text string, topics []Topic, aliases map[string]string) parsedTopicInput {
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
				if matched := resolveTopicByToken(topics, cand); matched != nil {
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
			t := resolveTopicByToken(topics, m[1])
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
			line := fmt.Sprintf("- %s: %s\n", m.Role, truncateText(strings.Join(strings.Fields(m.Content), " "), 260))
			if b.Len()+len(line) > totalBudget {
				break
			}
			b.WriteString(line)
		}
	}
	return strings.TrimSpace(b.String())
}

func (e *Engine) classifyTurnWithTopics(
	ctx context.Context,
	cfg Config,
	ch Channel,
	cleanText string,
	ongoing []Topic,
	wantsFrontierCheck bool,
) (topicID string, pFrontier *float64) {
	if len(ongoing) == 0 {
		return "", nil
	}
	candidates := ongoing
	if len(candidates) > 8 {
		candidates = candidates[:8]
	}

	pendingByTopic := e.store.PendingApprovalsByTopic(ch.ID)
	criteria := make(map[string]string, len(candidates)+1)
	criteria["new_topic"] = "Start a brand new topic unrelated to any of the ongoing topics below"
	topicSummaryList := make([]map[string]any, 0, len(candidates))
	candSet := make(map[string]Topic, len(candidates))
	for _, t := range candidates {
		candSet[t.ID] = t
		snippet := cmp.Or(t.Summary, t.Title)
		criteria[t.ID] = fmt.Sprintf("%s ($%s): %s", t.Title, t.Slug, truncateText(snippet, 160))
		topicSummaryList = append(topicSummaryList, map[string]any{
			"id":               t.ID,
			"slug":             t.Slug,
			"title":            t.Title,
			"updated_at":       t.UpdatedAt,
			"needs_user_reply": pendingByTopic[t.ID] > 0,
			"summary":          truncateText(snippet, 180),
		})
	}

	questions := []DecisionQuestion{{
		ID:           "target_topic",
		Type:         "choice",
		Instructions: "Does this user message continue one of the ongoing topics in this channel, or start a new topic?",
		Criteria:     criteria,
	}}
	if wantsFrontierCheck {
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

	state := map[string]any{
		"input":          cleanText,
		"user_message":   cleanText,
		"channel":        ch.ID,
		"ongoing_topics": topicSummaryList,
	}

	recencyFallback := func() string {
		if ts, ok := parseMessageTime(candidates[0].UpdatedAt); ok && time.Since(ts) <= 10*time.Minute {
			return candidates[0].ID
		}
		return ""
	}

	if normalizeRoutingConfig(cfg.Routing).Mode == RoutingModeOff || strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.Models.Decision) == "" {
		return recencyFallback(), nil
	}

	ans, err := e.llm.DecideState(ctx, cfg, state, questions)
	if err != nil {
		return recencyFallback(), nil
	}
	if nf, ok := ans["needs_frontier"]; ok {
		p := nf.Prob("true")
		pFrontier = &p
	} else if tAns, hasTier := ans["tier"]; hasTier {
		p := tAns.Prob("frontier")
		pFrontier = &p
	}

	if tt, ok := ans["target_topic"]; ok && strings.TrimSpace(tt.Value) != "" {
		chosen := strings.TrimSpace(tt.Value)
		if chosen == "new_topic" {
			return "", pFrontier
		}
		if cand, exists := candSet[chosen]; exists {
			prob := tt.Prob(chosen)
			thresh := normalizeTopicsConfig(cfg.Topics).SmartContinueProb
			if len(strings.TrimSpace(cleanText)) <= 40 && pendingByTopic[cand.ID] > 0 {
				thresh = min(thresh, 0.40)
			}
			if prob >= thresh {
				return cand.ID, pFrontier
			}
			return "", pFrontier
		}
	}

	// Compatibility with single-topic Decisions mocks returning `same_topic`.
	if st, ok := ans["same_topic"]; ok {
		if st.Prob("true") >= DefaultSameTopicProb {
			return candidates[0].ID, pFrontier
		}
		return "", pFrontier
	}

	return recencyFallback(), pFrontier
}

func (e *Engine) isStarted() bool {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	return e.cancel != nil && !e.stopped
}

func (e *Engine) maybeRefineTopicTitle(ctx context.Context, cfg Config, ch Channel, topicID, userText, assistantText string) {
	if !e.isStarted() || strings.TrimSpace(topicID) == "" || !canRunObserver(cfg) || strings.TrimSpace(userText) == "" {
		return
	}
	_, _, cleanUser := parseTurnDirectives(userText, cfg.Models.Aliases)
	trimmedClean := strings.TrimSpace(cleanUser)
	if trimmedClean == "" || (len(trimmedClean) <= 52 && !strings.Contains(trimmedClean, "\n")) {
		return
	}
	top, err := e.store.GetTopic(topicID)
	if err != nil || top == nil || top.TitleRefined {
		return
	}
	e.spawnBG(ctx, 15*time.Second, func(tCtx context.Context) {
		sys := "Generate a concise 2-5 word title for this chat topic. Return only the plain title without quotes, punctuation at the end, or markdown."
		prompt := fmt.Sprintf("User: %s\nAssistant: %s", truncateText(cleanUser, 400), truncateText(assistantText, 300))
		raw, err := e.llm.CompleteText(tCtx, cfg, cmp.Or(cfg.Models.Fast, concreteDefaultChat(cfg)), sys, prompt, 24)
		if err != nil {
			return
		}
		cleaned := strings.Trim(strings.Join(strings.Fields(raw), " "), "\"'`.,:;-")
		if cleaned == "" || len(cleaned) > 64 {
			if len(cleaned) > 64 {
				cleaned = strings.TrimSpace(cleaned[:64])
			} else {
				return
			}
		}
		refined := true
		newSlug := makeTopicSlugBase(cleaned)
		if _, uErr := e.store.UpdateTopic(topicID, TopicPatch{
			Title:        &cleaned,
			Slug:         &newSlug,
			TitleRefined: &refined,
		}); uErr == nil {
			e.publishEvent(StreamEvent{
				Type:      "topics_updated",
				ChannelID: ch.ID,
				TopicID:   topicID,
			})
		}
	})
}

func topicMatchesWatch(t Topic, preview string, w AgentWatchInfo) bool {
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

// ListChannelTopics returns enriched TopicViews for channelID ordered by attention state and recency.
func (e *Engine) ListChannelTopics(channelID string, includeArchived bool) ([]TopicView, error) {
	cleanCh := cmp.Or(strings.TrimSpace(channelID), "general")
	ch, err := e.store.GetChannel(cleanCh)
	if err != nil {
		return nil, err
	}
	topics, err := e.store.ListTopics(ch.ID, ch.ContextEpoch, includeArchived)
	if err != nil {
		return nil, err
	}
	pendingMap := e.store.PendingApprovalsByTopic(ch.ID)
	queuedMap := e.store.CountQueuedInboxByTopic(ch.ID)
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
			ActiveRun:        runByTopic[t.ID],
			MessageCount:     msgCounts[t.ID],
			LastPreview:      prev,
		}
		switch {
		case t.Status == TopicStatusArchived || t.Status == TopicStatusDone:
			tv.AttentionState = t.Status
		case tv.PendingApprovals > 0:
			tv.AttentionState = "needs_user"
		case tv.ActiveRun != nil:
			tv.AttentionState = "running"
		case tv.QueuedCount > 0:
			tv.AttentionState = "queued"
		default:
			tv.AttentionState = "open"
			for _, w := range watches {
				if topicMatchesWatch(t, prev, w) || len(topics) == 1 {
					tv.AttentionState = "waiting_agent"
					break
				}
			}
		}
		out = append(out, tv)
	}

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
		return cmp.Compare(b.UpdatedAt, a.UpdatedAt)
	})
	return out, nil
}

// CreateChannelTopic manually creates a new ongoing topic in channelID.
func (e *Engine) CreateChannelTopic(channelID, title string) (Topic, error) {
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
		Status:       TopicStatusOngoing,
		TitleRefined: strings.TrimSpace(title) != "",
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
	before, err := e.store.GetTopic(topicID)
	if err != nil {
		return Topic{}, err
	}
	updated, err := e.store.UpdateTopic(topicID, patch)
	if err != nil {
		return Topic{}, err
	}
	if before.Status == TopicStatusOngoing && updated.Status != TopicStatusOngoing {
		_ = e.store.DeleteTopicFrontierGrant(updated.ChannelID, updated.ID)
		e.publishEvent(StreamEvent{Type: "grant_updated", ChannelID: updated.ChannelID, TopicID: updated.ID})
		e.flushObserverForTopicAsync(ctx, updated.ChannelID, updated.ID)
	}
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: updated.ChannelID, TopicID: updated.ID, Data: updated})
	return updated, nil
}

// ReassignMessageTopic moves a message (and its linked reply) to targetTopicID, or splits it into a brand-new topic.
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
		if got.ChannelID != ch.ID {
			return Topic{}, newErr(fmt.Sprintf("topic %q belongs to #%s", got.ID, got.ChannelID), http.StatusBadRequest)
		}
		_ = e.store.TouchTopic(got.ID, "", true)
		got.Status = TopicStatusOngoing
		dest = *got
	}
	if err := e.store.MoveMessageToTopic(msg.ID, dest.ID); err != nil {
		return Topic{}, err
	}
	e.publishEvent(StreamEvent{Type: "message_updated", ChannelID: ch.ID, TopicID: dest.ID, Data: map[string]any{"id": msg.ID, "topic_id": dest.ID}})
	e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: ch.ID, TopicID: dest.ID, Data: dest})
	return dest, nil
}

func (e *Engine) maybeScheduleTopicAutoArchive(ctx context.Context, cfg Config, now time.Time) {
	tcfg := normalizeTopicsConfig(cfg.Topics)
	if tcfg.AutoArchiveMinutes == nil || *tcfg.AutoArchiveMinutes <= 0 {
		return
	}
	e.archiveMu.Lock()
	if e.archiveRun {
		e.archiveMu.Unlock()
		return
	}
	e.archiveRun = true
	e.archiveMu.Unlock()

	e.spawnBG(ctx, 30*time.Second, func(aCtx context.Context) {
		defer func() {
			e.archiveMu.Lock()
			e.archiveRun = false
			e.archiveMu.Unlock()
		}()
		e.runTopicAutoArchivePass(aCtx, cfg, now)
	})
}

func (e *Engine) isTopicBlockedForArchive(t Topic) bool {
	if e.ActiveRunForTopic(t.ChannelID, t.ID) != nil {
		return true
	}
	if queued := e.store.CountQueuedInboxByTopic(t.ChannelID); queued[t.ID] > 0 {
		return true
	}
	if pending := e.store.PendingApprovalsByTopic(t.ChannelID); pending[t.ID] > 0 {
		return true
	}
	if e.deps != nil {
		if watches, wErr := e.deps.ListWatches(t.ChannelID); wErr == nil {
			for _, w := range watches {
				if topicMatchesWatch(t, t.Summary, w) {
					return true
				}
			}
		}
	}
	return false
}

func (e *Engine) scheduleArchiveRetry(t Topic, nowUTC time.Time, delay time.Duration, bumpCount bool) {
	nextAt := nowUTC.Add(delay).Format(time.RFC3339)
	cnt := t.ArchiveCheckCount
	if bumpCount {
		cnt++
	}
	_, _ = e.store.UpdateTopic(t.ID, TopicPatch{
		ArchiveCheckCount:  &cnt,
		NextArchiveCheckAt: &nextAt,
	})
}

func (e *Engine) runTopicAutoArchivePass(ctx context.Context, cfg Config, now time.Time) {
	tcfg := normalizeTopicsConfig(cfg.Topics)
	if tcfg.AutoArchiveMinutes == nil || *tcfg.AutoArchiveMinutes <= 0 {
		return
	}
	nowUTC := now.UTC()
	nowISO := nowUTC.Format(time.RFC3339)
	idleCutoffISO := nowUTC.Add(-time.Duration(*tcfg.AutoArchiveMinutes) * time.Minute).Format(time.RFC3339)
	cands, err := e.store.FindAutoArchiveCandidates(nowISO, idleCutoffISO, 5)
	if err != nil || len(cands) == 0 {
		return
	}

	canDecide := strings.TrimSpace(cfg.APIKey) != "" && strings.TrimSpace(cfg.Models.Decision) != ""
	for _, t := range cands {
		if ctx.Err() != nil {
			return
		}
		if e.isTopicBlockedForArchive(t) {
			continue
		}
		if !canDecide {
			e.scheduleArchiveRetry(t, nowUTC, time.Hour, false)
			continue
		}
		e.evaluateTopicArchiveCandidate(ctx, cfg, nowUTC, nowISO, tcfg, t)
	}
}

func (e *Engine) evaluateTopicArchiveCandidate(ctx context.Context, cfg Config, nowUTC time.Time, nowISO string, tcfg TopicsConfig, t Topic) {
	msgs, _ := e.store.ListMessagesByTopic(t.ChannelID, t.ID, 6)
	recent := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == "user" || m.Role == "assistant" {
			recent = append(recent, m.Role+": "+truncateText(m.Content, 240))
		}
	}
	idleMins := *tcfg.AutoArchiveMinutes
	if ts, ok := parseMessageTime(t.UpdatedAt); ok {
		idleMins = max(int(nowUTC.Sub(ts.UTC()).Minutes()), 1)
	}
	ans, dErr := e.llm.DecideState(ctx, cfg, map[string]any{
		"topic_title":     t.Title,
		"topic_slug":      t.Slug,
		"idle_minutes":    idleMins,
		"recent_messages": recent,
	}, []DecisionQuestion{{
		ID:           "should_archive",
		Type:         "noul",
		Instructions: "Has this conversation topic reached a natural stopping point or conclusion so it can be cleanly archived out of the active topics list?",
		Criteria: map[string]string{
			"true":  "Concluded Q&A, finished task, or user acknowledged completion",
			"false": "Ongoing multi-step project, open thread, or waiting on user follow-up",
		},
	}})
	if dErr != nil {
		e.scheduleArchiveRetry(t, nowUTC, time.Hour, false)
		return
	}
	if ans["should_archive"].Prob("true") >= tcfg.AutoArchiveProb {
		archived := TopicStatusArchived
		closed := nowISO
		if _, uErr := e.store.UpdateTopic(t.ID, TopicPatch{Status: &archived, ClosedAt: &closed}); uErr == nil {
			_ = e.store.DeleteTopicFrontierGrant(t.ChannelID, t.ID)
			e.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: t.ChannelID, TopicID: t.ID})
			e.flushObserverForTopicAsync(ctx, t.ChannelID, t.ID)
		}
		return
	}
	idx := min(t.ArchiveCheckCount, len(archiveBackoffs)-1)
	e.scheduleArchiveRetry(t, nowUTC, archiveBackoffs[idx], true)
}
