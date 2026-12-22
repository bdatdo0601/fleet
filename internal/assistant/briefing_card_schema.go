package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const cardPolishTimeout = 2500 * time.Millisecond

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

func decisionNeedsCardPolish(dec triageDecisionItem, pkt DigestPacket) bool {
	if hasLeakedLLMReasoning(dec.WatchCondition) ||
		hasLeakedLLMReasoning(dec.Summary) ||
		hasLeakedLLMReasoning(dec.LiveStatus) ||
		hasLeakedLLMReasoning(dec.SuggestedAction) ||
		hasLeakedLLMReasoning(dec.Headline) {
		return true
	}
	if len([]rune(dec.WatchCondition)) > maxBriefingWatchConditionRunes ||
		len([]rune(dec.Summary)) > maxBriefingSummaryRunes ||
		len([]rune(dec.LiveStatus)) > maxBriefingLiveStatusRunes {
		return true
	}
	if strings.TrimSpace(dec.Summary) == "" && pkt.EventCount >= 2 {
		return true
	}
	return false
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
	if !decisionNeedsCardPolish(*dec, pkt) {
		return
	}
	rawWatch := dec.WatchCondition
	if hasLeakedLLMReasoning(rawWatch) {
		rawWatch = polishBriefingWatchCondition(rawWatch)
	}
	stateMap := map[string]any{
		"headline":         truncateText(cmp.Or(dec.Headline, pkt.Title), 200),
		"summary":          truncateText(cmp.Or(dec.Summary, pkt.Summary), 600),
		"status_pill":      truncateText(dec.LiveStatus, 120),
		"next_step":        truncateText(dec.SuggestedAction, 240),
		"watch_condition":  truncateText(rawWatch, 240),
		"facts":            dec.Facts,
		"event_title":      truncateText(pkt.Title, 160),
		"event_summary":    truncateText(pkt.Summary, 400),
		"previous_summary": "",
	}
	if existing != nil {
		stateMap["previous_summary"] = truncateText(existing.Summary, 360)
	}
	stateBytes, err := json.Marshal(stateMap)
	if err != nil {
		return
	}
	fields := map[string]ExtractionFieldSpec{
		"headline": {
			Type:         "text",
			Instructions: "Single crisp headline <=90 chars, no trailing period, no URLs or source prefixes.",
		},
		"summary": {
			Type:         "text",
			Instructions: "1-2 concise sentences summarizing overall state and context, <=300 chars, no URLs.",
		},
		"status_pill": {
			Type:         "text",
			Instructions: "Short 2-5 word live status label <=40 chars.",
		},
		"next_step": {
			Type:         "text",
			Instructions: "One concrete next action or pending wait <=140 chars, null if none.",
		},
		"watch_condition": {
			Type:         "text",
			Instructions: "Single short trigger condition <=100 chars when watching for a reply/change, null if none or meta-instructions.",
		},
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
	if v := cleanExtractedText(answers, "headline"); v != "" {
		dec.Headline = polishBriefingHeadline(v)
	}
	if v := cleanExtractedText(answers, "summary"); v != "" {
		dec.Summary = polishBriefingSummary(v, dec.Headline)
	}
	if v := cleanExtractedText(answers, "status_pill"); v != "" {
		dec.LiveStatus = polishBriefingLiveStatus(v)
	}
	if v := cleanExtractedText(answers, "next_step"); v != "" {
		dec.SuggestedAction = polishBriefingSuggestedAction(v)
	}
	if v := cleanExtractedText(answers, "watch_condition"); v != "" {
		dec.WatchCondition = polishBriefingWatchCondition(v)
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
