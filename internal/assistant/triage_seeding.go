package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func (e *Engine) loadBriefingDigestCandidates(ch Channel, replyToID int64) []DigestItem {
	if e == nil || e.store == nil || ch.ID == "events" {
		return nil
	}
	var raw []DigestItem
	if replyToID > 0 {
		if msg, err := e.store.GetMessageByID(replyToID); err == nil && msg != nil && msg.Source == "triage" && msg.TopicID == "" {
			raw, _ = e.store.ListDigestItemsByBriefingMessage(replyToID)
		}
	}
	if len(raw) == 0 && replyToID == 0 {
		since := time.Now().UTC().Add(-6 * time.Hour).Format(time.RFC3339)
		raw, _ = e.store.ListRecentBriefingDigestItems(ch.ID, since, 12)
	}
	if len(raw) == 0 {
		return nil
	}
	var out []DigestItem
	for _, it := range raw {
		if it.Status == DigestStatusHandled || it.Status == DigestStatusNoise {
			continue
		}
		if it.EscalatedTopicID != "" {
			if top, err := e.store.GetTopic(it.EscalatedTopicID); err == nil && top != nil && top.Status == TopicStatusOngoing {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

func buildBriefingClassificationEntries(briefingItems []DigestItem, criteria map[string]string) (map[string]DigestItem, []map[string]any) {
	briefingMap := make(map[string]DigestItem, len(briefingItems))
	briefingSummaryList := make([]map[string]any, 0, len(briefingItems))
	for _, it := range briefingItems {
		vKey := "triage:" + it.ID
		briefingMap[vKey] = it
		criteria[vKey] = fmt.Sprintf("[Briefing item] %s (%s): %s", it.Title, it.Category, truncateText(cmp.Or(it.Summary, it.Title), 180))
		briefingSummaryList = append(briefingSummaryList, map[string]any{
			"id":       vKey,
			"category": it.Category,
			"title":    it.Title,
			"summary":  truncateText(it.Summary, 180),
			"subject":  it.Subject,
		})
	}
	return briefingMap, briefingSummaryList
}

func resolveDirectBriefingChoice(tt DecisionAnswer, briefingMap map[string]DigestItem) string {
	chosen := strings.TrimSpace(tt.Value)
	if it, isBriefing := briefingMap[chosen]; isBriefing {
		if tt.Prob(chosen) >= 0.35 || tt.Prob(chosen) >= tt.Prob("new_topic") {
			return it.ID
		}
	}
	return ""
}

func bestBriefingCandidateID(tt DecisionAnswer, briefingMap map[string]DigestItem) string {
	bestKey := ""
	bestProb := 0.0
	for k := range briefingMap {
		if p := tt.Prob(k); p > bestProb {
			bestProb = p
			bestKey = k
		}
	}
	if bestKey != "" && bestProb >= 0.55 && bestProb >= tt.Prob("new_topic") {
		return briefingMap[bestKey].ID
	}
	return ""
}

func interpretTopicClassifierAnswers(
	ans map[string]DecisionAnswer,
	cleanText string,
	candidates []Topic,
	candSet map[string]Topic,
	briefingMap map[string]DigestItem,
	metaMap map[string]topicCandidateMeta,
	smartContinueProb float64,
) (topicClassificationResult, bool) {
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
		return interpretTargetTopicAnswer(res, tt, cleanText, candidates, candSet, briefingMap, metaMap, smartContinueProb)
	}
	if st, ok := ans["same_topic"]; ok && len(candidates) > 0 {
		if st.Prob("true") >= DefaultSameTopicProb {
			res.TopicID = candidates[0].ID
		}
		return res, true
	}
	return res, false
}

func interpretTargetTopicAnswer(
	res topicClassificationResult,
	tt DecisionAnswer,
	cleanText string,
	candidates []Topic,
	candSet map[string]Topic,
	briefingMap map[string]DigestItem,
	metaMap map[string]topicCandidateMeta,
	smartContinueProb float64,
) (topicClassificationResult, bool) {
	chosen := strings.TrimSpace(tt.Value)
	if did := resolveDirectBriefingChoice(tt, briefingMap); did != "" {
		res.MatchedBriefingDigestID = did
		return res, true
	}
	if len(candidates) > 0 {
		res.TopicID = selectTargetTopicFromDecision(tt, candSet, cleanText, candidates[0], metaMap, smartContinueProb)
	}
	if res.TopicID == "" && chosen == "new_topic" && len(briefingMap) > 0 {
		if did := bestBriefingCandidateID(tt, briefingMap); did != "" {
			res.MatchedBriefingDigestID = did
			return res, true
		}
	}
	if chosen == res.TopicID || res.TopicID != "" || chosen == "new_topic" {
		if res.TopicID != "" {
			res.ReferencedTopicIDs = collectAutoSecondaryRefs(tt, res.TopicID, candSet)
		}
		return res, true
	}
	return res, false
}

func (e *Engine) createTopicForMatchedBriefing(
	ch Channel,
	cfg Config,
	ev InboxEvent,
	userText, cleanText string,
	briefingItems []DigestItem,
	digestID string,
	payload map[string]any,
) (Topic, bool) {
	for i := range briefingItems {
		if briefingItems[i].ID != digestID {
			continue
		}
		matchedItem := briefingItems[i]
		created, err := e.store.CreateTopic(Topic{
			ChannelID:    ch.ID,
			ContextEpoch: ch.ContextEpoch,
			Title:        makeInitialTopicTitle(cmp.Or(matchedItem.Title, userText), cfg.Models.Aliases),
			Summary:      truncateText(cmp.Or(matchedItem.Summary, cleanText), 160),
			Model:        strings.TrimSpace(ev.ModelOverride),
			Status:       TopicStatusOngoing,
		})
		if err != nil {
			return Topic{}, false
		}
		e.attachDigestBindings(created.ID, &matchedItem)
		if payload != nil {
			payload["triage_seed_digest_id"] = matchedItem.ID
			payload["trigger_source"] = "digest_briefing_reply"
			payload["trigger_actor"] = ActorTypeUser
			payload["trigger_digest_id"] = matchedItem.ID
			var evIDs []int64
			if rawRows, rErr := e.store.ListDigestRawEvents(matchedItem.ID); rErr == nil && len(rawRows) > 0 {
				evIDs = make([]int64, 0, len(rawRows))
				for _, rr := range rawRows {
					if rr.RawEventID > 0 {
						evIDs = append(evIDs, rr.RawEventID)
					}
				}
			} else if len(matchedItem.EventIDs) > 0 {
				evIDs = matchedItem.EventIDs
			}
			if len(evIDs) > 0 {
				payload["trigger_event_ids"] = evIDs
			}
			if !matchedItem.IsTrusted() {
				setPayloadEventTrust(payload, false, matchedItem.EffectiveUntrustedEvents())
			}
		}
		_, _ = e.store.UpdateDigestItemTriage(matchedItem.ID, TriageDigestUpdate{
			Status:             DigestStatusInvestigating,
			SuggestedChannel:   ch.ID,
			EscalatedChannel:   ch.ID,
			EscalatedTopicID:   created.ID,
			TriageNote:         "Opened from briefing reply",
			ReviewedEventCount: matchedItem.EventCount,
			ReadSource:         "briefing_reply",
			DispositionReason:  "user_briefing_reply",
			NowISO:             formatTimerUTC(time.Now().UTC()),
		})
		_ = e.store.LinkBriefingTopic(matchedItem.ID, created.ID)
		e.updateBriefingWidgetItemState(matchedItem.BriefingMessageID, matchedItem.ID, "opened", ch.ID, created.ID, created.Slug, "")
		return created, true
	}
	return Topic{}, false
}

func appendBriefingSeedRefContext(refContext string, store *Store, payload map[string]any) string {
	seedID := strArg(payload, "triage_seed_digest_id")
	if seedID == "" || store == nil {
		return refContext
	}
	seedItem, err := store.GetDigestItem(seedID)
	if err != nil || seedItem == nil {
		return refContext
	}
	seedBlock := "### Matched Briefing Item Context\n" + buildDigestSeedMessage(seedItem)
	if refContext != "" {
		return refContext + "\n\n" + seedBlock
	}
	return seedBlock
}

func (e *Engine) splitCompoundPrompt(ctx context.Context, cfg Config, userText string, ongoing []Topic, briefingItems []DigestItem) ([]compoundSplitPart, error) {
	model := cmp.Or(cfg.Models.Fast, concreteDefaultChat(cfg))
	if strings.TrimSpace(model) == "" {
		return nil, errSplitDispatched
	}
	candRows := make([]map[string]string, 0, len(ongoing)+len(briefingItems))
	validIDs := make(map[string]bool, len(ongoing)+len(briefingItems))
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
	for _, it := range briefingItems {
		vKey := "triage:" + it.ID
		validIDs[vKey] = true
		candRows = append(candRows, map[string]string{
			"id":      vKey,
			"title":   it.Title,
			"summary": truncateText(cmp.Or(it.Summary, it.Title), 140),
		})
	}
	candJSON, _ := json.Marshal(candRows)
	sys := "Split a multi-topic user message into 2 to 3 focused sub-prompts ONLY when it contains genuinely distinct requests on different topics. " +
		"Never split a single project checklist or related questions into multiple parts. " +
		"Respond ONLY with valid JSON: {\"parts\":[{\"topic_id\":\"<existing id, triage:<id>, or new_topic>\",\"title\":\"<short 2-5 word title if new_topic or triage>\",\"text\":\"<standalone sub-prompt preserving user intent>\"}]}"
	prompt := fmt.Sprintf("Ongoing topics and recent briefing items: %s\n\nUser message:\n%s", string(candJSON), userText)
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

type compoundResolvedPart struct {
	topic        Topic
	text         string
	briefingItem *DigestItem
}

func (e *Engine) resolveCompoundSplitParts(
	cfg Config,
	ch Channel,
	ev InboxEvent,
	parts []compoundSplitPart,
	ongoing []Topic,
	briefingItems []DigestItem,
) []compoundResolvedPart {
	candByID := make(map[string]Topic, len(ongoing))
	for _, t := range ongoing {
		candByID[t.ID] = t
	}
	briefingByKey := make(map[string]DigestItem, len(briefingItems))
	for _, it := range briefingItems {
		briefingByKey["triage:"+it.ID] = it
	}
	var resolved []compoundResolvedPart
	seenExisting := make(map[string]int)
	for _, p := range parts {
		if p.TopicID != "new_topic" {
			if idx, dup := seenExisting[p.TopicID]; dup {
				resolved[idx].text += "\n\n" + p.Text
				continue
			}
			if top, ok := candByID[p.TopicID]; ok {
				seenExisting[top.ID] = len(resolved)
				resolved = append(resolved, compoundResolvedPart{topic: top, text: p.Text})
				continue
			}
			if it, ok := briefingByKey[p.TopicID]; ok {
				if created, err := e.createCompoundTopic(ch, ev, cmp.Or(p.Title, makeInitialTopicTitle(it.Title, cfg.Models.Aliases)), cmp.Or(it.Summary, p.Text), p.Title != ""); err == nil {
					itCopy := it
					seenExisting[p.TopicID] = len(resolved)
					resolved = append(resolved, compoundResolvedPart{topic: created, text: p.Text, briefingItem: &itCopy})
					continue
				}
			}
		}
		title := cmp.Or(p.Title, makeInitialTopicTitle(p.Text, cfg.Models.Aliases))
		if created, err := e.createCompoundTopic(ch, ev, title, p.Text, p.Title != ""); err == nil {
			resolved = append(resolved, compoundResolvedPart{topic: created, text: p.Text})
		}
	}
	return resolved
}

func (e *Engine) createCompoundTopic(ch Channel, ev InboxEvent, title, summary string, refined bool) (Topic, error) {
	return e.store.CreateTopic(Topic{
		ChannelID:     ch.ID,
		ContextEpoch:  ch.ContextEpoch,
		Title:         title,
		Summary:       truncateText(summary, 160),
		Model:         strings.TrimSpace(ev.ModelOverride),
		Status:        TopicStatusOngoing,
		TitleRefined:  refined,
		TitleMsgCount: 2,
	})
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
	briefingItems []DigestItem,
) bool {
	parts, err := e.splitCompoundPrompt(ctx, cfg, userText, ongoing, briefingItems)
	if err != nil || len(parts) < 2 {
		return false
	}
	resolved := e.resolveCompoundSplitParts(cfg, ch, ev, parts, ongoing, briefingItems)
	if len(resolved) < 2 {
		return false
	}

	parentMsg, _ := e.store.GetMessageByID(msgID)
	trigSource := cmp.Or(strArg(payload, "source"), ev.Source)
	extID := strArg(payload, "external_id")
	fileIDs := extractFileIDsFromPayload(payload)
	autoApprove, _ := payload["auto_approve"].(bool)
	nowISO := formatTimerUTC(time.Now().UTC())

	widgetParts := make([]map[string]any, 0, len(resolved))
	for _, rp := range resolved {
		if wp, ok := e.enqueueCompoundSplitChild(ch, ev, msgID, trigSource, extID, fileIDs, autoApprove, nowISO, rp); ok {
			widgetParts = append(widgetParts, wp)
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

func (e *Engine) enqueueCompoundSplitChild(
	ch Channel,
	ev InboxEvent,
	msgID int64,
	trigSource, extID string,
	fileIDs []string,
	autoApprove bool,
	nowISO string,
	rp compoundResolvedPart,
) (map[string]any, bool) {
	if rp.briefingItem != nil {
		_ = e.seedDigestContextOnTopic(ch, rp.topic.ID, rp.briefingItem)
		_, _ = e.store.UpdateDigestItemTriage(rp.briefingItem.ID, TriageDigestUpdate{
			Status:             DigestStatusInvestigating,
			SuggestedChannel:   ch.ID,
			EscalatedChannel:   ch.ID,
			EscalatedTopicID:   rp.topic.ID,
			TriageNote:         "Opened from briefing reply",
			ReviewedEventCount: rp.briefingItem.EventCount,
			ReadSource:         "reply_split",
			DispositionReason:  "user_briefing_reply",
			NowISO:             nowISO,
		})
		_ = e.store.LinkBriefingTopic(rp.briefingItem.ID, rp.topic.ID)
		e.updateBriefingWidgetItemState(rp.briefingItem.BriefingMessageID, rp.briefingItem.ID, "opened", ch.ID, rp.topic.ID, rp.topic.Slug, "")
	}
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
		return nil, false
	}
	childPayload := map[string]any{
		"message_id":  childMsg.ID,
		"reply_to_id": msgID,
		"content":     rp.text,
		"source":      trigSource,
	}
	if rp.briefingItem != nil && !rp.briefingItem.IsTrusted() {
		setPayloadEventTrust(childPayload, false, rp.briefingItem.EffectiveUntrustedEvents())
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
	if _, _, qErr := e.store.EnqueueInboxTopic(ch.ID, rp.topic.ID, "chat", "", childPayload, ev.ModelOverride); qErr != nil {
		return nil, false
	}
	return map[string]any{
		"topic_id": rp.topic.ID,
		"slug":     rp.topic.Slug,
		"title":    rp.topic.Title,
		"text":     truncateText(rp.text, 120),
	}, true
}
