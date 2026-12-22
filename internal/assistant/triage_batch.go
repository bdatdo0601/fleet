package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	triageMaxLLMBatchSize   = 8
	triageMaxSplitDepth     = 2
	triageMinBatchMaxTokens = 4096
	triageMaxBatchMaxTokens = 8192
)

func triageMaxTokensForBatch(n int) int {
	return min(max(2400+n*500, triageMinBatchMaxTokens), triageMaxBatchMaxTokens)
}

func triageModelMaxTokens(cfg Config, model string) int {
	maxOut := ModelContextWindow(cfg, model)
	if cfg.LocalLLM.Enabled && strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "local/") {
		local := normalizeLocalLLMConfig(cfg.LocalLLM)
		if local.NumCtx > 0 && (maxOut <= 0 || local.NumCtx < maxOut) {
			maxOut = local.NumCtx
		}
	}
	return maxOut
}

func triageBatchMaxTokens(cfg Config, model string, n int) int {
	budget := triageMaxTokensForBatch(n)
	if modelMax := triageModelMaxTokens(cfg, model); modelMax > 0 && budget > modelMax {
		return modelMax
	}
	return budget
}

func isSplittableStage2Error(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "returned truncated content") ||
		strings.Contains(msg, "returned empty content") ||
		strings.Contains(msg, "invalid json")
}

func (e *Engine) evaluateStage2TriageBatch(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	queue []stage2LLMRequestPacket,
	candTopics []map[string]any,
	activeBoard []BriefingItem,
	lessons []string,
	userCtx map[string]any,
	sourceStats []SourceSignalStats,
	now time.Time,
) ([]resolvedTriageCard, error) {
	if e.llm == nil || (strings.TrimSpace(cfg.APIKey) == "" && !cfg.LocalLLM.Enabled) {
		// Deterministic safe fallback when LLM is not configured (e.g. unit tests without fake/live LLM).
		out := make([]resolvedTriageCard, 0, len(queue))
		for _, item := range queue {
			out = append(out, buildDeterministicFallbackDecision(item, tCfg))
		}
		return out, nil
	}

	packetViews := make([]map[string]any, 0, len(queue))
	byID := make(map[string]stage2LLMRequestPacket, len(queue))
	for _, item := range queue {
		updatedItem, view := e.buildStage2PacketView(ctx, cfg, tCfg, item, now, sourceStats)
		byID[updatedItem.Packet.ID] = updatedItem
		packetViews = append(packetViews, view)
	}

	reqBody := map[string]any{
		"now":                formatTimerUTC(now.UTC()),
		"quiet_hours_active": inQuietHours(cfg.Events, now),
		"packets":            packetViews,
		"active_briefings":   buildActiveBriefingPromptViews(activeBoard),
		"candidate_topics":   candTopics,
	}
	if len(lessons) > 0 {
		reqBody["grouping_lessons"] = lessons
	}
	if len(userCtx) > 0 {
		reqBody["user_context"] = userCtx
	}
	userBytes, _ := json.Marshal(reqBody)
	sysPrompt := BuildTriageSystemPrompt(cfg, tCfg)
	model := resolveTriageModel(cfg, tCfg)
	maxTokens := triageBatchMaxTokens(cfg, model, len(queue))

	callCtx, cancel := context.WithTimeout(ctx, triageDecisionTimeout)
	defer cancel()
	sCtx := telemetry.WithInferenceMeta(callCtx, telemetry.InferenceMeta{
		Lane:   "background",
		Module: "triage",
		Stream: "triage.decision",
	})
	respText, err := e.invokeStage2BatchLLM(sCtx, cfg, tCfg, model, sysPrompt, string(userBytes), maxTokens)
	if err != nil {
		return nil, err
	}

	rawJSON := extractJSONObject(respText)
	if rawJSON == "" {
		if strings.Contains(respText, "{") {
			return nil, errors.New("triage LLM returned invalid JSON (unclosed object)")
		}
		return nil, errors.New("triage LLM returned non-JSON response")
	}
	var parsed struct {
		Decisions       []triageDecisionItem   `json:"decisions"`
		RuleSuggestions []TriageRuleSuggestion `json:"rule_suggestions"`
	}
	if uErr := json.Unmarshal([]byte(rawJSON), &parsed); uErr != nil {
		return nil, fmt.Errorf("triage LLM returned invalid JSON: %w", uErr)
	}

	if tCfg.SuggestRules != nil && *tCfg.SuggestRules && e.store != nil {
		for _, sug := range parsed.RuleSuggestions {
			_, _ = e.store.CreateTriageRuleSuggestion(sug)
		}
	}

	decByID := make(map[string]triageDecisionItem, len(parsed.Decisions))
	for _, d := range parsed.Decisions {
		did := strings.TrimSpace(d.DigestID)
		if did == "" {
			continue
		}
		d.ActorType = ActorTypeLLM
		d.ActorID = model
		decByID[did] = d
	}

	out := make([]resolvedTriageCard, 0, len(queue))
	for _, rawItem := range queue {
		item := byID[rawItem.Packet.ID]
		dec, ok := decByID[item.Packet.ID]
		if !ok {
			card := buildDeterministicFallbackDecision(item, tCfg)
			out = append(out, card)
			continue
		}
		enforceStage2Constraints(&dec, item, tCfg)
		out = append(out, resolvedTriageCard{
			Packet:       item.Packet,
			Decision:     dec,
			ActiveBrief:  item.ActiveBrief,
			Correlation:  item.Correlation,
			Channel:      cmp.Or(item.Constraints.ForceChannel, dec.Channel, item.Packet.SuggestedChannel, "general"),
			MatchedTopic: dec.MatchedTopicID,
		})
	}
	return out, nil
}

func (e *Engine) invokeStage2BatchLLM(sCtx context.Context, cfg Config, tCfg EventTriageConfig, model, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	if tCfg.StructuredOutput == nil || *tCfg.StructuredOutput {
		schema := Stage2TriageJSONSchema(tCfg.SuggestRules != nil && *tCfg.SuggestRules)
		return e.llm.CompleteTextJSONSchema(sCtx, cfg, model, sysPrompt, userPrompt, maxTokens, "fleet_triage_decisions", schema)
	}
	return e.llm.CompleteTextStrict(sCtx, cfg, model, sysPrompt, userPrompt, maxTokens)
}

func (e *Engine) evaluateStage2WithSplitRetry(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	batch []stage2LLMRequestPacket,
	candTopics []map[string]any,
	activeBoard []BriefingItem,
	lessons []string,
	userCtx map[string]any,
	sourceStats []SourceSignalStats,
	now time.Time,
	depth int,
) ([]resolvedTriageCard, error) {
	cards, err := e.evaluateStage2TriageBatch(ctx, cfg, tCfg, batch, candTopics, activeBoard, lessons, userCtx, sourceStats, now)
	if err == nil {
		return cards, nil
	}
	if depth >= triageMaxSplitDepth || len(batch) <= 1 || !isSplittableStage2Error(err) {
		return nil, err
	}
	mid := len(batch) / 2
	leftCards, leftErr := e.evaluateStage2WithSplitRetry(ctx, cfg, tCfg, batch[:mid], candTopics, activeBoard, lessons, userCtx, sourceStats, now, depth+1)
	if leftErr != nil {
		return nil, leftErr
	}
	rightCards, rightErr := e.evaluateStage2WithSplitRetry(ctx, cfg, tCfg, batch[mid:], candTopics, activeBoard, lessons, userCtx, sourceStats, now, depth+1)
	if rightErr != nil {
		return nil, rightErr
	}
	combined := make([]resolvedTriageCard, 0, len(leftCards)+len(rightCards))
	combined = append(combined, leftCards...)
	combined = append(combined, rightCards...)
	return combined, nil
}

func (e *Engine) runStage2TriageBatches(
	ctx context.Context,
	cfg Config,
	tCfg EventTriageConfig,
	stage2Queue []stage2LLMRequestPacket,
	candMap map[string]Topic,
	candTopics []map[string]any,
	mode string,
	force bool,
	now time.Time,
	notifyByChannel map[string]*triageChannelNotifySummary,
	sweepKeyToBriefing map[string]string,
	sweepBundleToBriefing map[string]string,
	st *TriageStatus,
) (int, error) {
	reviewed := 0
	var lastErr error
	for start := 0; start < len(stage2Queue); start += triageMaxLLMBatchSize {
		end := min(start+triageMaxLLMBatchSize, len(stage2Queue))
		chunk := slices.Clone(stage2Queue[start:end])

		activeBoard, _ := e.store.ListLiveBriefingItems("")
		e.hydrateBriefingAttachedSessions(activeBoard)
		corrRules, _ := e.store.ListCorrelationRules()
		lessons, _ := e.store.ListRecentGroupingLessons(6)
		userCtx := e.buildTriageUserContext()
		var sourceStats []SourceSignalStats
		if e.store != nil {
			sourceStats, _ = e.store.ComputeSourceSignalStats(defaultPrecisionWindowDays)
		}

		e.enrichStage2QueueWithCorrelation(ctx, cfg, tCfg, chunk, activeBoard, corrRules, lessons)
		cards, err := e.evaluateStage2WithSplitRetry(ctx, cfg, tCfg, chunk, candTopics, activeBoard, lessons, userCtx, sourceStats, now, 0)
		if err != nil {
			lastErr = err
			st.LastError = err.Error()
			// Requeue all unreviewed packets back to collecting/deferred and fail fast so backoff arms immediately.
			remaining := make([]stage2LLMRequestPacket, 0, len(stage2Queue)-start)
			remaining = append(remaining, chunk...)
			if end < len(stage2Queue) {
				tail := slices.Clone(stage2Queue[end:])
				e.enrichStage2QueueWithCorrelation(ctx, cfg, tCfg, tail, activeBoard, corrRules, lessons)
				remaining = append(remaining, tail...)
			}
			e.handleStage2TriageFailure(ctx, remaining, mode, err, now)
			break
		}
		if len(cards) > 0 {
			e.executeTriageCardsBatch(ctx, cfg, tCfg, cards, candMap, mode, force, now, notifyByChannel, sweepKeyToBriefing, sweepBundleToBriefing, st)
			reviewed += len(cards)
		}
	}
	return reviewed, lastErr
}
