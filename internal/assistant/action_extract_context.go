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
	maxActionContextMessageChars         = 900
	maxActionContextPriorityMessageChars = 1800
	maxActionChoiceMessages              = 6
	maxActionChoiceMessageChars          = 350
	maxActionChoiceTotalChars            = 1800
	maxActionLinkedDigests               = 3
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

func (e *Engine) loadVisibleActionMessages(channelID, scopeTopicID string, replyMsg *Message) []Message {
	if e == nil || e.store == nil || strings.TrimSpace(channelID) == "" {
		return nil
	}
	limit := maxActionContextChannelMessages
	excludeClosed := true
	if strings.TrimSpace(scopeTopicID) != "" {
		limit = maxActionContextTopicMessages
		excludeClosed = false
	}
	raw, err := e.store.ListMessagesByTopicWithOptions(channelID, scopeTopicID, limit+4, excludeClosed)
	if err != nil || len(raw) == 0 {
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
		if replyMsg != nil && replyMsg.ID > 0 && m.ID == replyMsg.ID {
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

func resolveActionBriefingTopicID(scopeTopicID string, recentMessages []Message, replyMsg *Message) string {
	if tid := strings.TrimSpace(scopeTopicID); tid != "" {
		return tid
	}
	if replyMsg != nil {
		if tid := strings.TrimSpace(replyMsg.TopicID); tid != "" {
			return tid
		}
	}
	for _, recentMessage := range slices.Backward(recentMessages) {
		if strings.EqualFold(strings.TrimSpace(recentMessage.Source), "briefing_seed") &&
			strings.TrimSpace(recentMessage.TopicID) != "" {
			return strings.TrimSpace(recentMessage.TopicID)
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

func (e *Engine) loadLinkedActionBriefing(scopeTopicID string, recentMessages []Message, replyMsg *Message) *actionBriefingContext {
	if e == nil || e.store == nil {
		return nil
	}
	briefingTopicID := resolveActionBriefingTopicID(scopeTopicID, recentMessages, replyMsg)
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

func buildActionExtractionState(actx actionExtractContext) string {
	if len(actx.RecentMessages) == 0 && actx.ReplyToMessage == nil && actx.LinkedBriefing == nil {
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

	unfocused := strings.TrimSpace(actx.FocusedTopicID) == ""
	if len(actx.RecentMessages) > 0 {
		selectedRev := make([]string, 0, len(actx.RecentMessages))
		usedChars := 0
		for _, m := range slices.Backward(actx.RecentMessages) {
			bodyLimit := maxActionContextMessageChars
			if strings.EqualFold(strings.TrimSpace(m.Source), "briefing_seed") {
				bodyLimit = maxActionContextPriorityMessageChars
			}
			body := truncatePreservingUntrustedFence(formatActionMessageBody(m), bodyLimit)
			if body == "" {
				continue
			}
			header := formatActionMessageHeader(m, unfocused, actx.TopicByID)
			sep := ": "
			if strings.Contains(body, "\n") {
				sep = ":\n"
			}
			entry := header + sep + body
			if len(selectedRev) > 0 && usedChars+len(entry)+1 > maxActionContextTotalChars {
				break
			}
			selectedRev = append(selectedRev, entry)
			usedChars += len(entry) + 1
		}
		if len(selectedRev) > 0 {
			slices.Reverse(selectedRev)
			msgLines := make([]string, 0, len(selectedRev)+1)
			msgLines = append(msgLines, "Recent visible chat messages (oldest to newest; context from the visible chat stream):")
			msgLines = append(msgLines, selectedRev...)
			sections = append(sections, strings.Join(msgLines, "\n"))
		}
	}

	if briefSec := formatLinkedBriefingSection(actx.LinkedBriefing); briefSec != "" {
		sections = append(sections, briefSec)
	}

	if actx.ReplyToMessage != nil {
		if replyBody := truncatePreservingUntrustedFence(formatActionMessageBody(*actx.ReplyToMessage), maxActionContextPriorityMessageChars); replyBody != "" {
			header := formatActionMessageHeader(*actx.ReplyToMessage, unfocused, actx.TopicByID)
			sep := ": "
			if strings.Contains(replyBody, "\n") {
				sep = ":\n"
			}
			sections = append(sections, "Replied-to message (the user is directly replying to this message):\n"+header+sep+replyBody)
		}
	}

	sections = append(sections, "Current user message (prioritize explicit values in this message; use the visible chat messages and linked briefing context above to resolve references or fill omitted form fields):\n"+actx.CleanText)
	return strings.Join(sections, "\n\n")
}

func buildChoiceRecentMessages(actx actionExtractContext) []map[string]string {
	if len(actx.RecentMessages) == 0 {
		return nil
	}
	msgs := actx.RecentMessages
	if len(msgs) > maxActionChoiceMessages {
		msgs = msgs[len(msgs)-maxActionChoiceMessages:]
	}
	unfocused := strings.TrimSpace(actx.FocusedTopicID) == ""
	selectedRev := make([]map[string]string, 0, len(msgs))
	usedChars := 0
	for _, m := range slices.Backward(msgs) {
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
			"content": body,
		}
		if unfocused && strings.TrimSpace(m.TopicID) != "" {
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
