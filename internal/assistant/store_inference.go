package assistant

import (
	"cmp"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// SetInferenceTelemetrySink overrides the default local observability hose for inference call telemetry.
func (s *Store) SetInferenceTelemetrySink(fn func(telemetry.InferenceCall)) {
	if s == nil {
		return
	}
	s.telemetrySinkMu.Lock()
	s.telemetrySink = fn
	s.telemetrySinkMu.Unlock()
}

// RecordInferenceCall normalizes one LLM/decision/embedding/TTS inference event and forwards it to the observability hose or configured RPC sink.
func (s *Store) RecordInferenceCall(rec telemetry.InferenceCall) error {
	if s == nil {
		return nil
	}
	createdAt := strings.TrimSpace(rec.CreatedAt)
	if createdAt == "" {
		createdAt = time.Now().UTC().Format(time.RFC3339Nano)
	} else if parsed, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		createdAt = parsed.UTC().Format(time.RFC3339Nano)
	}
	lane := cmp.Or(strings.TrimSpace(rec.Lane), "background")
	module := cmp.Or(strings.TrimSpace(rec.Module), "assistant")
	stream := cmp.Or(strings.TrimSpace(rec.Stream), module+".call")
	callKind := cmp.Or(strings.TrimSpace(rec.CallKind), "complete_text")
	provider := cmp.Or(strings.TrimSpace(rec.Provider), "openrouter")
	model := cmp.Or(strings.TrimSpace(rec.Model), "unknown")
	status := cmp.Or(strings.TrimSpace(rec.Status), "ok")
	errText := telemetry.TruncateError(rec.ErrorText, 280)

	normalized := telemetry.InferenceCall{
		Source:           cmp.Or(strings.TrimSpace(rec.Source), "assistant"),
		CreatedAt:        createdAt,
		Lane:             lane,
		Module:           module,
		Stream:           stream,
		CallKind:         callKind,
		Provider:         provider,
		UpstreamProvider: strings.TrimSpace(rec.UpstreamProvider),
		Model:            model,
		ChannelID:        strings.TrimSpace(rec.ChannelID),
		TopicID:          strings.TrimSpace(rec.TopicID),
		RoundNum:         rec.RoundNum,
		IsLocal:          rec.IsLocal,
		IsFallback:       rec.IsFallback,
		Status:           status,
		HTTPStatus:       rec.HTTPStatus,
		FinishReason:     strings.TrimSpace(rec.FinishReason),
		ErrorText:        errText,
		DurationMS:       max(rec.DurationMS, 0),
		TTFTMS:           max(rec.TTFTMS, 0),
		PromptTokens:     max(rec.PromptTokens, 0),
		CachedTokens:     max(rec.CachedTokens, 0),
		CompletionTokens: max(rec.CompletionTokens, 0),
		ReasoningTokens:  max(rec.ReasoningTokens, 0),
		CostUSD:          max(rec.CostUSD, 0.0),
	}

	s.telemetrySinkMu.RLock()
	sink := s.telemetrySink
	s.telemetrySinkMu.RUnlock()
	if sink != nil {
		sink(normalized)
		return nil
	}
	observability.DefaultHose(observability.StateDirFromDBPath(s.Path)).RecordInferenceCall(normalized)
	return nil
}
