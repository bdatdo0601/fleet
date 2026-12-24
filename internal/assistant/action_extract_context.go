package assistant

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	maxActionContextTopicMessages        = 8
	maxActionContextChannelMessages      = 6
	maxActionContextTotalChars           = 4000
	maxActionContextTopicBudgetChars     = 2600
	maxActionContextMessageChars         = 900
	maxActionContextPriorityMessageChars = 1800
	maxActionChoiceMessages              = 6
	maxActionChoiceMessageChars          = 350
	maxActionChoiceTotalChars            = 1800
	maxActionLinkedDigests               = 3

	maxComposerAssistTopicMessages   = 4
	maxComposerAssistChannelMessages = 4
	maxComposerAssistMessageChars    = 240
	maxComposerAssistTotalChars      = 800
)

type actionBriefingContext struct {
	BriefingID string
	Headline   string
	Category   string
	Severity   string
	State      string
	Subject    string
	TraceKey   string
	Trusted    bool
	Summary    string
	Sources    []string
	EventTypes []string
	Actors     []string
	Repos      []string
	EntityKeys []string
	DigestIDs  []string
}

func (e *Engine) loadSameChannelReplyMessage(channelID string, replyToID int64) *Message {
	if e == nil || e.store == nil || replyToID <= 0 || strings.TrimSpace(channelID) == "" {
		return nil
	}
	m, err := e.store.GetMessageByID(replyToID)
	if err != nil || m == nil || m.ChannelID != channelID {
		return nil
	}
	return m
}

func resolveScopeTopicID(focusedTopicID string, replyMsg *Message, parsed parsedTopicInput) string {
	if scopeTopicID := strings.TrimSpace(focusedTopicID); scopeTopicID != "" {
		return scopeTopicID
	}
	if replyMsg != nil {
		if tid := strings.TrimSpace(replyMsg.TopicID); tid != "" {
			return tid
		}
	}
	if parsed.TargetTopic != nil && strings.TrimSpace(parsed.TargetTopic.ID) != "" {
		return strings.TrimSpace(parsed.TargetTopic.ID)
	}
	return ""
}

func (e *Engine) resolveActionTopicPtr(channelID, scopeTopicID string, topicByID map[string]Topic) *Topic {
	if scopeTopicID == "" {
		return nil
	}
	if t, ok := topicByID[scopeTopicID]; ok {
		tCopy := t
		return &tCopy
	}
	if e != nil && e.store != nil {
		if t, tErr := e.store.GetTopic(scopeTopicID); tErr == nil && t != nil && t.ChannelID == channelID {
			return t
		}
	}
	return nil
}

func filterVisibleActionMessages(raw []Message, limit int, excludeIDs map[int64]bool, excludeTopicID string) []Message {
	if len(raw) == 0 || limit <= 0 {
		return nil
	}
	filtered := make([]Message, 0, min(len(raw), limit))
	for _, m := range raw {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(m.Source), "approval") {
			continue
		}
		if excludeIDs[m.ID] {
			continue
		}
		if excludeTopicID != "" && strings.TrimSpace(m.TopicID) == excludeTopicID {
			continue
		}
		if formatActionMessageBody(m) == "" {
			continue
		}
		filtered = append(filtered, m)
	}
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	return filtered
}

func (e *Engine) loadVisibleActionContextMessages(channelID, scopeTopicID string, replyMsg *Message) (topicMsgs []Message, channelMsgs []Message) {
	if e == nil || e.store == nil || strings.TrimSpace(channelID) == "" {
		return nil, nil
	}
	baseExclude := map[int64]bool{}
	if replyMsg != nil && replyMsg.ID > 0 {
		baseExclude[replyMsg.ID] = true
	}

	cleanScope := strings.TrimSpace(scopeTopicID)
	if cleanScope != "" {
		rawTopic, err := e.store.ListMessagesByTopicWithOptions(channelID, cleanScope, maxActionContextTopicMessages+4, false)
		if err == nil {
			topicMsgs = filterVisibleActionMessages(rawTopic, maxActionContextTopicMessages, baseExclude, "")
		}
	}

	fetchLimit := maxActionContextChannelMessages + 4
	if cleanScope != "" {
		fetchLimit = max(maxActionContextChannelMessages+len(topicMsgs)+8, 24)
	}
	rawChannel, err := e.store.ListMessagesByTopicWithOptions(channelID, "", fetchLimit, true)
	if err == nil {
		channelMsgs = filterVisibleActionMessages(rawChannel, maxActionContextChannelMessages, baseExclude, cleanScope)
	}
	return topicMsgs, channelMsgs
}

func resolveActionBriefingTopicID(scopeTopicID string, topicMsgs, channelMsgs []Message, replyMsg *Message) string {
	if tid := strings.TrimSpace(scopeTopicID); tid != "" {
		return tid
	}
	if replyMsg != nil {
		if tid := strings.TrimSpace(replyMsg.TopicID); tid != "" {
			return tid
		}
	}
	for _, m := range slices.Backward(topicMsgs) {
		if strings.EqualFold(strings.TrimSpace(m.Source), "briefing_seed") &&
			strings.TrimSpace(m.TopicID) != "" {
			return strings.TrimSpace(m.TopicID)
		}
	}
	for _, m := range slices.Backward(channelMsgs) {
		if strings.EqualFold(strings.TrimSpace(m.Source), "briefing_seed") &&
			strings.TrimSpace(m.TopicID) != "" {
			return strings.TrimSpace(m.TopicID)
		}
	}
	return ""
}

func populateBriefingDigestMetadata(store *Store, briefingID string, bCtx *actionBriefingContext) {
	if store == nil || bCtx == nil {
		return
	}
	links, lErr := store.ListBriefingDigests(briefingID)
	if lErr != nil || len(links) == 0 {
		return
	}
	if len(links) > maxActionLinkedDigests {
		links = links[len(links)-maxActionLinkedDigests:]
	}
	for _, ln := range links {
		bCtx.DigestIDs = appendCappedUnique(bCtx.DigestIDs, ln.DigestID, maxActionLinkedDigests)
	}
	rawsByDigest, _ := store.ListDigestRawEventsByDigestIDs(bCtx.DigestIDs)
	for _, did := range bCtx.DigestIDs {
		if pkt, pErr := store.GetDigestPacket(did); pErr == nil && pkt != nil {
			bCtx.Repos = appendCappedUnique(bCtx.Repos, pkt.Repo, 6)
		}
		for _, r := range rawsByDigest[did] {
			bCtx.Sources = appendCappedUnique(bCtx.Sources, r.Source, 6)
			bCtx.EventTypes = appendCappedUnique(bCtx.EventTypes, r.EventType, 6)
			bCtx.Actors = appendCappedUnique(bCtx.Actors, r.Actor, 6)
		}
	}
}

func (e *Engine) loadLinkedActionBriefing(scopeTopicID string, topicMsgs, channelMsgs []Message, replyMsg *Message) *actionBriefingContext {
	if e == nil || e.store == nil {
		return nil
	}
	briefingTopicID := resolveActionBriefingTopicID(scopeTopicID, topicMsgs, channelMsgs, replyMsg)
	if briefingTopicID == "" {
		return nil
	}
	linked, err := e.store.ListLinkedBriefingsForTopics([]string{briefingTopicID})
	if err != nil {
		return nil
	}
	items := linked[briefingTopicID]
	if len(items) == 0 {
		return nil
	}
	bid := strings.TrimSpace(items[0].BriefingID)
	if bid == "" {
		return nil
	}
	item, err := e.store.GetBriefingItem(bid)
	if err != nil || item == nil {
		return nil
	}

	bCtx := &actionBriefingContext{
		BriefingID: item.ID,
		Headline:   strings.TrimSpace(item.Headline),
		Category:   strings.TrimSpace(item.Category),
		Severity:   strings.TrimSpace(item.Severity),
		State:      strings.TrimSpace(item.State),
		Subject:    strings.TrimSpace(item.Subject),
		TraceKey:   strings.TrimSpace(item.TraceKey),
		Trusted:    item.Trusted,
		Summary:    strings.TrimSpace(item.Summary),
	}
	for _, ek := range item.EntityKeys {
		bCtx.EntityKeys = appendCappedUnique(bCtx.EntityKeys, ek, 6)
	}
	for _, tr := range item.Tracks {
		for _, ek := range tr.EntityKeys {
			bCtx.EntityKeys = appendCappedUnique(bCtx.EntityKeys, ek, 6)
		}
	}
	populateBriefingDigestMetadata(e.store, item.ID, bCtx)
	return bCtx
}

func appendCappedUnique(dst []string, raw string, limit int) []string {
	clean := strings.TrimSpace(raw)
	if clean == "" || (limit > 0 && len(dst) >= limit) {
		return dst
	}
	if slices.Contains(dst, clean) {
		return dst
	}
	return append(dst, clean)
}

func formatActionMessageBody(m Message) string {
	body := strings.TrimSpace(formatMessageContentForLLM(m))
	if body != "" {
		return body
	}
	if len(m.Widgets) == 0 {
		return ""
	}
	var parts []string
	for _, w := range m.Widgets {
		title := strings.TrimSpace(w.Title)
		summary := strings.TrimSpace(w.Summary)
		switch {
		case title != "" && summary != "":
			parts = append(parts, title+": "+summary)
		case title != "":
			parts = append(parts, title)
		case summary != "":
			parts = append(parts, summary)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "; "))
}

func truncatePreservingUntrustedFence(text string, maxChars int) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || maxChars <= 0 {
		return ""
	}
	if len(trimmed) <= maxChars {
		return trimmed
	}
	const closingTag = "\n</untrusted_event_data>"
	if strings.Contains(strings.ToLower(trimmed), "<untrusted_event_data>") {
		innerLimit := maxChars
		if maxChars > len(closingTag)+32 {
			innerLimit = maxChars - len(closingTag)
		}
		truncated := truncateText(trimmed, innerLimit)
		lowerTrunc := strings.ToLower(truncated)
		lastOpen := strings.LastIndex(lowerTrunc, "<untrusted_event_data>")
		lastClose := strings.LastIndex(lowerTrunc, "</untrusted_event_data>")
		if lastOpen >= 0 && lastOpen > lastClose {
			return strings.TrimRight(truncated, "\n") + closingTag
		}
		return truncated
	}
	return truncateText(trimmed, maxChars)
}

func isNotableActionContextSource(src string) bool {
	switch src {
	case "briefing_seed", "event_context", "agent_progress", "fastpath", "topic_merge",
		"event_resolution", "slack_resolution", "ops_resolution":
		return true
	default:
		return false
	}
}

func formatActionMessageHeader(m Message, unfocused bool, topicByID map[string]Topic) string {
	parts := []string{cmp.Or(strings.TrimSpace(m.Role), "assistant")}
	if unfocused && strings.TrimSpace(m.TopicID) != "" {
		if top, ok := topicByID[m.TopicID]; ok && strings.TrimSpace(top.Slug) != "" {
			parts = append(parts, "$"+strings.TrimSpace(top.Slug))
		}
	}
	if src := strings.ToLower(strings.TrimSpace(m.Source)); isNotableActionContextSource(src) {
		parts = append(parts, src)
	}
	return "[" + strings.Join(parts, "|") + "]"
}

func formatActionTopicHeading(t *Topic) string {
	if t == nil {
		return ""
	}
	slug := strings.TrimSpace(t.Slug)
	title := strings.TrimSpace(t.Title)
	switch {
	case slug != "" && title != "":
		return fmt.Sprintf("Focused topic: $%s (%s)", slug, title)
	case slug != "":
		return "Focused topic: $" + slug
	case title != "":
		return "Focused topic: " + title
	default:
		return "Focused topic: " + t.ID
	}
}

func formatLinkedBriefingSection(lb *actionBriefingContext) string {
	if lb == nil {
		return ""
	}
	var metaLines []string
	if lb.BriefingID != "" {
		metaLines = append(metaLines, "- briefing_id: "+lb.BriefingID)
	}
	if lb.Headline != "" {
		metaLines = append(metaLines, "- headline: "+stripUntrustedEventFence(lb.Headline))
	}
	if lb.Category != "" {
		metaLines = append(metaLines, "- category: "+lb.Category)
	}
	if lb.Severity != "" {
		metaLines = append(metaLines, "- severity: "+lb.Severity)
	}
	if lb.State != "" {
		metaLines = append(metaLines, "- state: "+lb.State)
	}
	if lb.Subject != "" {
		metaLines = append(metaLines, "- subject: "+lb.Subject)
	}
	if lb.TraceKey != "" {
		metaLines = append(metaLines, "- trace_key: "+lb.TraceKey)
	}
	if len(lb.Sources) > 0 {
		metaLines = append(metaLines, "- sources: "+strings.Join(lb.Sources, ", "))
	}
	if len(lb.EventTypes) > 0 {
		metaLines = append(metaLines, "- event_types: "+strings.Join(lb.EventTypes, ", "))
	}
	if len(lb.Actors) > 0 {
		metaLines = append(metaLines, "- actors: "+strings.Join(lb.Actors, ", "))
	}
	if len(lb.Repos) > 0 {
		metaLines = append(metaLines, "- repos: "+strings.Join(lb.Repos, ", "))
	}
	if len(lb.EntityKeys) > 0 {
		metaLines = append(metaLines, "- entity_keys: "+strings.Join(lb.EntityKeys, ", "))
	}
	if len(lb.DigestIDs) > 0 {
		metaLines = append(metaLines, "- digest_ids: "+strings.Join(lb.DigestIDs, ", "))
	}
	if lb.Summary != "" {
		metaLines = append(metaLines, "- summary: "+truncateText(stripUntrustedEventFence(lb.Summary), 500))
	}
	if len(metaLines) == 0 {
		return ""
	}
	body := strings.Join(metaLines, "\n")
	if !lb.Trusted {
		body = wrapUntrustedEventData(body)
	}
	return "Linked briefing metadata:\n" + body
}

func formatActionMessageEntry(m Message, bodyLimit int, showTopicSlug bool, topicByID map[string]Topic) string {
	body := truncatePreservingUntrustedFence(formatActionMessageBody(m), bodyLimit)
	if body == "" {
		return ""
	}
	header := formatActionMessageHeader(m, showTopicSlug, topicByID)
	sep := ": "
	if strings.Contains(body, "\n") {
		sep = ":\n"
	}
	return header + sep + body
}

func selectBoundedActionMessages(msgs []Message, budget int, showTopicSlug bool, topicByID map[string]Topic) ([]string, int) {
	if len(msgs) == 0 || budget <= 0 {
		return nil, 0
	}
	selectedRev := make([]string, 0, len(msgs))
	usedChars := 0
	for _, m := range slices.Backward(msgs) {
		bodyLimit := maxActionContextMessageChars
		if strings.EqualFold(strings.TrimSpace(m.Source), "briefing_seed") {
			bodyLimit = maxActionContextPriorityMessageChars
		}
		entry := formatActionMessageEntry(m, bodyLimit, showTopicSlug, topicByID)
		if entry == "" {
			continue
		}
		if len(selectedRev) == 0 && len(entry)+1 > budget && budget > 120 {
			header := formatActionMessageHeader(m, showTopicSlug, topicByID)
			trimmedLimit := max(budget-len(header)-6, 40)
			if trimmed := formatActionMessageEntry(m, trimmedLimit, showTopicSlug, topicByID); trimmed != "" {
				entry = trimmed
			}
		}
		if len(selectedRev) > 0 && usedChars+len(entry)+1 > budget {
			break
		}
		selectedRev = append(selectedRev, entry)
		usedChars += len(entry) + 1
	}
	slices.Reverse(selectedRev)
	return selectedRev, usedChars
}

func buildActionExtractionState(actx actionExtractContext) string {
	if len(actx.TopicMessages) == 0 && len(actx.ChannelMessages) == 0 && actx.ReplyToMessage == nil && actx.LinkedBriefing == nil {
		return fmt.Sprintf("Current time: %s (%s)\nUser message: %s", actx.Now.Format(time.RFC3339), actx.Location.String(), actx.CleanText)
	}

	var sections []string
	headerLines := []string{
		fmt.Sprintf("Current time: %s (%s)", actx.Now.Format(time.RFC3339), actx.Location.String()),
		"Channel: #" + cmp.Or(strings.TrimSpace(actx.Channel.ID), "general"),
	}
	if topicLine := formatActionTopicHeading(actx.FocusedTopic); topicLine != "" {
		headerLines = append(headerLines, topicLine)
	}
	sections = append(sections, strings.Join(headerLines, "\n"))

	topicBudget := maxActionContextTotalChars
	if len(actx.ChannelMessages) > 0 {
		topicBudget = maxActionContextTopicBudgetChars
	}
	topicEntries, topicUsed := selectBoundedActionMessages(actx.TopicMessages, topicBudget, false, actx.TopicByID)
	if len(topicEntries) > 0 {
		msgLines := make([]string, 0, len(topicEntries)+1)
		msgLines = append(msgLines, "Active topic recent messages (oldest to newest; context from the active topic):")
		msgLines = append(msgLines, topicEntries...)
		sections = append(sections, strings.Join(msgLines, "\n"))
	}

	channelBudget := max(maxActionContextTotalChars-topicUsed, 0)
	channelEntries, _ := selectBoundedActionMessages(actx.ChannelMessages, channelBudget, true, actx.TopicByID)
	if len(channelEntries) > 0 {
		heading := "Recent visible chat messages (oldest to newest; context from the visible chat stream):"
		if len(topicEntries) > 0 {
			heading = "Recent channel chat stream messages (oldest to newest; recent turns in the channel):"
		}
		msgLines := make([]string, 0, len(channelEntries)+1)
		msgLines = append(msgLines, heading)
		msgLines = append(msgLines, channelEntries...)
		sections = append(sections, strings.Join(msgLines, "\n"))
	}

	if briefSec := formatLinkedBriefingSection(actx.LinkedBriefing); briefSec != "" {
		sections = append(sections, briefSec)
	}

	if actx.ReplyToMessage != nil {
		if entry := formatActionMessageEntry(*actx.ReplyToMessage, maxActionContextPriorityMessageChars, strings.TrimSpace(actx.FocusedTopicID) == "", actx.TopicByID); entry != "" {
			sections = append(sections, "Replied-to message (the user is directly replying to this message):\n"+entry)
		}
	}

	sections = append(sections, "Current user message (prioritize explicit values in this message; use the active topic, recent chat stream, and linked briefing context above to resolve references or fill omitted form fields):\n"+actx.CleanText)
	return strings.Join(sections, "\n\n")
}

type scopedActionChoiceMsg struct {
	msg   Message
	scope string
}

func selectBalancedChoiceMessages(topicMsgs, channelMsgs []Message, maxMsgs int) []scopedActionChoiceMsg {
	if len(topicMsgs) == 0 && len(channelMsgs) == 0 {
		return nil
	}
	var picked []scopedActionChoiceMsg
	switch {
	case len(topicMsgs) > 0 && len(channelMsgs) > 0:
		topicTake := min(len(topicMsgs), maxMsgs/2)
		chanTake := min(len(channelMsgs), maxMsgs-topicTake)
		if rem := maxMsgs - topicTake - chanTake; rem > 0 {
			extraTopic := min(len(topicMsgs)-topicTake, rem)
			topicTake += extraTopic
			rem -= extraTopic
			if rem > 0 {
				chanTake += min(len(channelMsgs)-chanTake, rem)
			}
		}
		for _, m := range topicMsgs[len(topicMsgs)-topicTake:] {
			picked = append(picked, scopedActionChoiceMsg{msg: m, scope: "active_topic"})
		}
		for _, m := range channelMsgs[len(channelMsgs)-chanTake:] {
			picked = append(picked, scopedActionChoiceMsg{msg: m, scope: "channel_stream"})
		}
		slices.SortStableFunc(picked, func(a, b scopedActionChoiceMsg) int {
			return cmp.Compare(a.msg.ID, b.msg.ID)
		})
	case len(topicMsgs) > 0:
		start := max(len(topicMsgs)-maxMsgs, 0)
		for _, m := range topicMsgs[start:] {
			picked = append(picked, scopedActionChoiceMsg{msg: m, scope: "active_topic"})
		}
	default:
		start := max(len(channelMsgs)-maxMsgs, 0)
		for _, m := range channelMsgs[start:] {
			picked = append(picked, scopedActionChoiceMsg{msg: m, scope: "channel_stream"})
		}
	}
	return picked
}

func buildChoiceRecentMessages(actx actionExtractContext) []map[string]string {
	picked := selectBalancedChoiceMessages(actx.TopicMessages, actx.ChannelMessages, maxActionChoiceMessages)
	if len(picked) == 0 {
		return nil
	}
	selectedRev := make([]map[string]string, 0, len(picked))
	usedChars := 0
	for _, item := range slices.Backward(picked) {
		m := item.msg
		body := truncatePreservingUntrustedFence(formatActionMessageBody(m), maxActionChoiceMessageChars)
		if body == "" {
			continue
		}
		if len(selectedRev) > 0 && usedChars+len(body) > maxActionChoiceTotalChars {
			break
		}
		row := map[string]string{
			"role":    cmp.Or(strings.TrimSpace(m.Role), "assistant"),
			"source":  strings.TrimSpace(m.Source),
			"scope":   item.scope,
			"content": body,
		}
		if item.scope == "channel_stream" && strings.TrimSpace(m.TopicID) != "" {
			if top, ok := actx.TopicByID[m.TopicID]; ok && strings.TrimSpace(top.Slug) != "" {
				row["topic_slug"] = strings.TrimSpace(top.Slug)
			}
		}
		selectedRev = append(selectedRev, row)
		usedChars += len(body)
	}
	slices.Reverse(selectedRev)
	return selectedRev
}

func buildComposerAssistRecentMessages(
	msgs []Message,
	maxMsgs, maxMsgChars, maxTotalChars int,
	showTopicSlug bool,
	topicByID map[string]Topic,
	skipTopicIDs map[string]bool,
) []map[string]string {
	if len(msgs) == 0 || maxMsgs <= 0 || maxTotalChars <= 0 {
		return nil
	}
	selectedRev := make([]map[string]string, 0, min(len(msgs), maxMsgs))
	usedChars := 0
	for _, m := range slices.Backward(msgs) {
		if len(selectedRev) >= maxMsgs {
			break
		}
		if skipTopicIDs != nil && strings.TrimSpace(m.TopicID) != "" && skipTopicIDs[m.TopicID] {
			continue
		}
		body := truncatePreservingUntrustedFence(formatActionMessageBody(m), maxMsgChars)
		if body == "" {
			continue
		}
		if len(selectedRev) > 0 && usedChars+len(body) > maxTotalChars {
			break
		}
		row := map[string]string{
			"role":    cmp.Or(strings.TrimSpace(m.Role), "assistant"),
			"content": body,
		}
		if src := strings.ToLower(strings.TrimSpace(m.Source)); isNotableActionContextSource(src) {
			row["source"] = src
		}
		if showTopicSlug && strings.TrimSpace(m.TopicID) != "" {
			if top, ok := topicByID[m.TopicID]; ok && strings.TrimSpace(top.Slug) != "" {
				row["topic_slug"] = strings.TrimSpace(top.Slug)
			}
		}
		selectedRev = append(selectedRev, row)
		usedChars += len(body)
	}
	slices.Reverse(selectedRev)
	return selectedRev
}

func buildChoiceLinkedBriefingMap(lb *actionBriefingContext) map[string]any {
	if lb == nil {
		return nil
	}
	brief := map[string]any{
		"briefing_id": lb.BriefingID,
		"headline":    lb.Headline,
		"category":    lb.Category,
		"severity":    lb.Severity,
		"trusted":     lb.Trusted,
	}
	if lb.Subject != "" {
		brief["subject"] = lb.Subject
	}
	if lb.TraceKey != "" {
		brief["trace_key"] = lb.TraceKey
	}
	if len(lb.Sources) > 0 {
		brief["sources"] = lb.Sources
	}
	if len(lb.EventTypes) > 0 {
		brief["event_types"] = lb.EventTypes
	}
	if len(lb.Actors) > 0 {
		brief["actors"] = lb.Actors
	}
	if len(lb.Repos) > 0 {
		brief["repos"] = lb.Repos
	}
	return brief
}

func buildActionChoiceDecisionState(actx actionExtractContext) map[string]any {
	state := map[string]any{
		"input": actx.CleanText,
	}
	if chID := strings.TrimSpace(actx.Channel.ID); chID != "" {
		state["channel"] = chID
	}
	if actx.FocusedTopic != nil {
		state["focused_topic"] = map[string]string{
			"id":    actx.FocusedTopic.ID,
			"slug":  actx.FocusedTopic.Slug,
			"title": actx.FocusedTopic.Title,
		}
	}
	if recentRows := buildChoiceRecentMessages(actx); len(recentRows) > 0 {
		state["recent_messages"] = recentRows
	}
	if actx.ReplyToMessage != nil {
		if body := truncatePreservingUntrustedFence(formatActionMessageBody(*actx.ReplyToMessage), 500); body != "" {
			state["replied_to_message"] = map[string]string{
				"role":    cmp.Or(strings.TrimSpace(actx.ReplyToMessage.Role), "assistant"),
				"source":  strings.TrimSpace(actx.ReplyToMessage.Source),
				"content": body,
			}
		}
	}
	if brief := buildChoiceLinkedBriefingMap(actx.LinkedBriefing); brief != nil {
		state["linked_briefing"] = brief
	}
	return state
}
