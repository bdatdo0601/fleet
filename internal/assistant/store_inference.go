package assistant

import (
	"cmp"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const (
	inferenceRetentionDays = 30
	inferenceMaxRows       = 100000
	inferencePruneEvery    = 500
)

// RecordInferenceCall persists one LLM/decision/embedding/TTS inference call into assistant_inference_calls.
func (s *Store) RecordInferenceCall(rec telemetry.InferenceCall) error {
	if s == nil {
		return nil
	}
	createdAt := strings.TrimSpace(rec.CreatedAt)
	if createdAt == "" {
		createdAt = time.Now().UTC().Format(time.RFC3339)
	} else if parsed, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		createdAt = parsed.UTC().Format(time.RFC3339)
	}
	lane := cmp.Or(strings.TrimSpace(rec.Lane), "background")
	module := cmp.Or(strings.TrimSpace(rec.Module), "assistant")
	stream := cmp.Or(strings.TrimSpace(rec.Stream), module+".call")
	callKind := cmp.Or(strings.TrimSpace(rec.CallKind), "complete_text")
	provider := cmp.Or(strings.TrimSpace(rec.Provider), "openrouter")
	model := cmp.Or(strings.TrimSpace(rec.Model), "unknown")
	status := cmp.Or(strings.TrimSpace(rec.Status), "ok")
	errText := telemetry.TruncateError(rec.ErrorText, 280)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("assistant store closed")
	}
	_, err := s.db.Exec(
		`INSERT INTO assistant_inference_calls (
			created_at, lane, module, stream, call_kind, provider, upstream_provider,
			model, channel_id, topic_id, round_num, is_local, is_fallback,
			status, http_status, finish_reason, error_text,
			duration_ms, ttft_ms, prompt_tokens, cached_tokens, completion_tokens, reasoning_tokens, cost_usd
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		createdAt, lane, module, stream, callKind, provider, strings.TrimSpace(rec.UpstreamProvider),
		model, strings.TrimSpace(rec.ChannelID), strings.TrimSpace(rec.TopicID), rec.RoundNum, boolToInt(rec.IsLocal), boolToInt(rec.IsFallback),
		status, rec.HTTPStatus, strings.TrimSpace(rec.FinishReason), errText,
		max(rec.DurationMS, 0), max(rec.TTFTMS, 0), max(rec.PromptTokens, 0), max(rec.CachedTokens, 0), max(rec.CompletionTokens, 0), max(rec.ReasoningTokens, 0), max(rec.CostUSD, 0.0),
	)
	if err != nil {
		return err
	}
	if s.inferenceInserts.Add(1)%inferencePruneEvery == 0 {
		cutoff := time.Now().UTC().Add(-inferenceRetentionDays * 24 * time.Hour).Format(time.RFC3339)
		_, _ = s.db.Exec(`DELETE FROM assistant_inference_calls WHERE created_at < ?`, cutoff)
		_, _ = s.db.Exec(
			`DELETE FROM assistant_inference_calls WHERE id NOT IN (SELECT id FROM assistant_inference_calls ORDER BY id DESC LIMIT ?)`,
			inferenceMaxRows,
		)
	}
	observability.DefaultHose(observability.StateDirFromDBPath(s.Path)).RecordInferenceCall(telemetry.InferenceCall{
		CreatedAt:        createdAt,
		Lane:             lane,
		Module:           module,
		Stream:           stream,
		CallKind:         callKind,
		Provider:         provider,
		Model:            model,
		Status:           status,
		ErrorText:        errText,
		DurationMS:       max(rec.DurationMS, 0),
		TTFTMS:           max(rec.TTFTMS, 0),
		PromptTokens:     max(rec.PromptTokens, 0),
		CachedTokens:     max(rec.CachedTokens, 0),
		CompletionTokens: max(rec.CompletionTokens, 0),
		ReasoningTokens:  max(rec.ReasoningTokens, 0),
		CostUSD:          max(rec.CostUSD, 0.0),
	})
	return nil
}

// ListInferenceCallsSince returns up to limit assistant inference calls at or after sinceISO, plus whether results were truncated.
func (s *Store) ListInferenceCallsSince(sinceISO string, limit int) ([]telemetry.InferenceCall, bool, error) {
	if s == nil {
		return nil, false, nil
	}
	if limit <= 0 {
		limit = 50000
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, false, errors.New("assistant store closed")
	}
	rows, err := s.db.Query(
		`SELECT id, created_at, lane, module, stream, call_kind, provider, upstream_provider,
		        model, channel_id, topic_id, round_num, is_local, is_fallback,
		        status, http_status, finish_reason, error_text,
		        duration_ms, ttft_ms, prompt_tokens, cached_tokens, completion_tokens, reasoning_tokens, cost_usd
		 FROM assistant_inference_calls
		 WHERE created_at >= ?
		 ORDER BY created_at DESC, id DESC
		 LIMIT ?`,
		sinceISO, limit+1,
	)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]telemetry.InferenceCall, 0)
	for rows.Next() {
		var item telemetry.InferenceCall
		var isLocalInt, isFallbackInt int
		if sErr := rows.Scan(
			&item.ID, &item.CreatedAt, &item.Lane, &item.Module, &item.Stream, &item.CallKind, &item.Provider, &item.UpstreamProvider,
			&item.Model, &item.ChannelID, &item.TopicID, &item.RoundNum, &isLocalInt, &isFallbackInt,
			&item.Status, &item.HTTPStatus, &item.FinishReason, &item.ErrorText,
			&item.DurationMS, &item.TTFTMS, &item.PromptTokens, &item.CachedTokens, &item.CompletionTokens, &item.ReasoningTokens, &item.CostUSD,
		); sErr != nil {
			return nil, false, sErr
		}
		item.Source = "assistant"
		item.IsLocal = isLocalInt != 0
		item.IsFallback = isFallbackInt != 0
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	truncated := false
	if len(out) > limit {
		truncated = true
		out = out[:limit]
	}
	return out, truncated, nil
}

// InferenceSummary24h computes a lightweight 24-hour inference rollup from assistant_inference_calls.
func (s *Store) InferenceSummary24h() (telemetry.QuickSummary, error) {
	if s == nil {
		return telemetry.QuickSummary{}, nil
	}
	since := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return telemetry.QuickSummary{}, errors.New("assistant store closed")
	}
	var out telemetry.QuickSummary
	var avgDur float64
	err := s.db.QueryRow(
		`SELECT
			COUNT(*),
			COALESCE(SUM(cost_usd), 0),
			COALESCE(SUM(CASE WHEN lane = 'foreground' THEN cost_usd ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN lane = 'background' THEN cost_usd ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status IN ('error', 'timeout') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'timeout' THEN 1 ELSE 0 END), 0),
			COALESCE(AVG(duration_ms), 0)
		 FROM assistant_inference_calls
		 WHERE created_at >= ?`,
		since,
	).Scan(&out.Calls, &out.CostUSD, &out.ForegroundCostUSD, &out.BackgroundCostUSD, &out.ErrorCount, &out.TimeoutCount, &avgDur)
	if err != nil {
		return telemetry.QuickSummary{}, err
	}
	out.AvgDurationMS = int64(math.Round(avgDur))
	if out.Calls > 0 {
		out.ErrorRatePct = math.Round(float64(out.ErrorCount)*10000/float64(out.Calls)) / 100
	}
	return out, nil
}
