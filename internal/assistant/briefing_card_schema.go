package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const cardPolishTimeout = 10 * time.Second

// applyBriefingCardDraft merges structured card JSON fields onto dec and sanitizes all display text.
func applyBriefingCardDraft(dec *triageDecisionItem) {
	if dec == nil {
		return
	}
	if dec.Card != nil {
		c := dec.Card
		if strings.TrimSpace(dec.Headline) == "" && strings.TrimSpace(c.Headline) != "" {
			dec.Headline = c.Headline
		}
		if strings.TrimSpace(dec.Summary) == "" && strings.TrimSpace(c.Summary) != "" {
			dec.Summary = c.Summary
		}
		if strings.TrimSpace(dec.LiveStatus) == "" && strings.TrimSpace(c.StatusPill) != "" {
			dec.LiveStatus = c.StatusPill
		}
		if strings.TrimSpace(dec.SuggestedAction) == "" && strings.TrimSpace(c.NextStep) != "" {
			dec.SuggestedAction = c.NextStep
		}
		if len(dec.Facts) == 0 && len(c.KeyPoints) > 0 {
			dec.Facts = c.KeyPoints
		}
		if len(dec.OpenLoops) == 0 && len(c.OpenLoops) > 0 {
			dec.OpenLoops = c.OpenLoops
		}
		if strings.TrimSpace(dec.WatchCondition) == "" && strings.TrimSpace(c.WatchCondition) != "" {
			dec.WatchCondition = c.WatchCondition
		}
	}
}

func cleanedInlineRuneCount(raw string) int {
	if strings.TrimSpace(raw) == "" {
		return 0
	}
	return utf8.RuneCountInString(cleanBriefingInline(strings.ReplaceAll(raw, "\n", " ")))
}

func cardPolishFields(dec triageDecisionItem, pkt DigestPacket, existing *BriefingItem) map[string]ExtractionFieldSpec {
	fields := make(map[string]ExtractionFieldSpec)
	if hasLeakedLLMReasoning(dec.Headline) {
		fields["headline"] = ExtractionFieldSpec{
			Type:         "text",
			Instructions: "Single crisp headline <=90 chars, no trailing period, no URLs or source prefixes.",
		}
	}
	missingSummaryNeedsSynthesis := strings.TrimSpace(dec.Summary) == "" &&
		pkt.EventCount >= 2 &&
		(existing == nil || strings.TrimSpace(existing.Summary) == "") &&
		(strings.TrimSpace(pkt.Summary) != "" || len(dec.Facts) > 0)
	if hasLeakedLLMReasoning(dec.Summary) ||
		utf8.RuneCountInString(cleanBriefingSummaryText(dec.Summary)) > maxBriefingSummaryRunes ||
		missingSummaryNeedsSynthesis {
		fields["summary"] = ExtractionFieldSpec{
			Type:         "text",
			Instructions: "1-2 concise sentences summarizing overall state and context, <=300 chars, no URLs.",
		}
	}
	if hasLeakedLLMReasoning(dec.LiveStatus) || cleanedInlineRuneCount(dec.LiveStatus) > maxBriefingLiveStatusRunes {
		fields["status_pill"] = ExtractionFieldSpec{
			Type:         "text",
			Instructions: "Short 2-5 word live status label <=40 chars.",
		}
	}
	if hasLeakedLLMReasoning(dec.SuggestedAction) {
		fields["next_step"] = ExtractionFieldSpec{
			Type:         "text",
			Instructions: "One concrete next action or pending wait <=140 chars, null if none.",
		}
	}
	if hasLeakedLLMReasoning(dec.WatchCondition) || cleanedInlineRuneCount(dec.WatchCondition) > maxBriefingWatchConditionRunes {
		fields["watch_condition"] = ExtractionFieldSpec{
			Type:         "text",
			Instructions: "Single short trigger condition <=100 chars when watching for a reply/change, null if none or meta-instructions.",
		}
	}
	return fields
}

func buildCardPolishState(dec triageDecisionItem, pkt DigestPacket, existing *BriefingItem) map[string]any {
	stateMap := make(map[string]any)
	setIfNonEmpty := func(key, val string, maxLen int) {
		if trimmed := strings.TrimSpace(val); trimmed != "" {
			stateMap[key] = truncateText(trimmed, maxLen)
		}
	}
	cleanForState := func(raw string) string {
		if hasLeakedLLMReasoning(raw) {
			return stripLeakedLLMReasoning(raw)
		}
		return raw
	}
	rawWatch := dec.WatchCondition
	if hasLeakedLLMReasoning(rawWatch) {
		rawWatch = polishBriefingWatchCondition(rawWatch)
	}
	setIfNonEmpty("headline", cmp.Or(cleanForState(dec.Headline), pkt.Title), 200)
	setIfNonEmpty("summary", cmp.Or(cleanForState(dec.Summary), pkt.Summary), 600)
	setIfNonEmpty("status_pill", cleanForState(dec.LiveStatus), 120)
	setIfNonEmpty("next_step", cleanForState(dec.SuggestedAction), 240)
	setIfNonEmpty("watch_condition", rawWatch, 240)
	if len(dec.Facts) > 0 {
		limit := min(len(dec.Facts), maxBriefingNewFacts)
		facts := make([]string, 0, limit)
		for _, f := range dec.Facts[:limit] {
			if trimmed := strings.TrimSpace(f); trimmed != "" {
				facts = append(facts, truncateText(trimmed, maxBriefingFactRunes))
			}
		}
		if len(facts) > 0 {
			stateMap["facts"] = facts
		}
	}
	setIfNonEmpty("event_title", pkt.Title, 160)
	setIfNonEmpty("event_summary", pkt.Summary, 400)
	if existing != nil {
		setIfNonEmpty("previous_summary", existing.Summary, 360)
	}
	return stateMap
}

// polishBriefingCardWithClairic normalizes messy, overlong, or reasoning-leaked card text using
// OpenRouter's Extractions API (Clairic) when configured. Fails open silently on any error.
func (e *Engine) polishBriefingCardWithClairic(
	ctx context.Context,
	cfg Config,
	pkt DigestPacket,
	existing *BriefingItem,
	dec *triageDecisionItem,
) {
	if e == nil || e.llm == nil || dec == nil {
		return
	}
	extModel := strings.TrimSpace(cfg.Models.Extraction)
	if extModel == "" || strings.EqualFold(extModel, "off") || strings.TrimSpace(cfg.APIKey) == "" {
		return
	}
	fields := cardPolishFields(*dec, pkt, existing)
	if len(fields) == 0 {
		return
	}
	stateBytes, err := json.Marshal(buildCardPolishState(*dec, pkt, existing))
	if err != nil {
		return
	}
	eCtx, cancel := context.WithTimeout(ctx, cardPolishTimeout)
	defer cancel()
	eCtx = telemetry.WithInferenceMeta(eCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "triage",
		Stream: "triage.card_polish",
	})
	answers, err := e.llm.ExtractFields(eCtx, cfg, string(stateBytes), fields)
	if err != nil {
		return
	}
	if _, ok := fields["headline"]; ok {
		if v := cleanExtractedText(answers, "headline"); v != "" {
			dec.Headline = polishBriefingHeadline(v)
		}
	}
	if _, ok := fields["summary"]; ok {
		if v := cleanExtractedText(answers, "summary"); v != "" {
			dec.Summary = polishBriefingSummary(v, dec.Headline)
		}
	}
	if _, ok := fields["status_pill"]; ok {
		if v := cleanExtractedText(answers, "status_pill"); v != "" {
			dec.LiveStatus = polishBriefingLiveStatus(v)
		}
	}
	if _, ok := fields["next_step"]; ok {
		if v := cleanExtractedText(answers, "next_step"); v != "" {
			dec.SuggestedAction = polishBriefingSuggestedAction(v)
		}
	}
	if _, ok := fields["watch_condition"]; ok {
		if v := cleanExtractedText(answers, "watch_condition"); v != "" {
			dec.WatchCondition = polishBriefingWatchCondition(v)
		}
	}
}

func cleanExtractedText(answers map[string]ExtractionAnswer, field string) string {
	ans, ok := answers[field]
	if !ok || ans.Value == nil || ans.PNull >= 0.6 {
		return ""
	}
	s, ok := ans.Value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func sanitizePreparedCardFields(dec *triageDecisionItem) {
	if dec == nil {
		return
	}
	applyBriefingCardDraft(dec)
	dec.Headline = polishBriefingHeadline(dec.Headline)
	dec.Summary = polishBriefingSummary(dec.Summary, dec.Headline)
	dec.LiveStatus = polishBriefingLiveStatus(dec.LiveStatus)
	dec.SuggestedAction = polishBriefingSuggestedAction(dec.SuggestedAction)
	dec.PriorityReason = polishBriefingPriorityReason(dec.PriorityReason)
	dec.WatchCondition = polishBriefingWatchCondition(dec.WatchCondition)
}
