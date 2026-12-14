package memory

import (
	"cmp"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// RecordInferenceCall normalizes one memory curator or embedding inference event and forwards it to the observability hose.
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
	module := cmp.Or(strings.TrimSpace(rec.Module), "memory")
	stream := cmp.Or(strings.TrimSpace(rec.Stream), module+".call")
	callKind := cmp.Or(strings.TrimSpace(rec.CallKind), "complete_text")
	provider := cmp.Or(strings.TrimSpace(rec.Provider), "openrouter")
	model := cmp.Or(strings.TrimSpace(rec.Model), "unknown")
	status := cmp.Or(strings.TrimSpace(rec.Status), "ok")
	errText := telemetry.TruncateError(rec.ErrorText, 280)

	observability.DefaultHose(observability.StateDirFromDBPath(s.Path)).RecordInferenceCall(telemetry.InferenceCall{
		Source:           cmp.Or(strings.TrimSpace(rec.Source), "memory"),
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
	})
	return nil
}

type curatorUsage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	Cost             float64 `json:"cost"`
	CostDetails      *struct {
		UpstreamInferenceCost float64 `json:"upstream_inference_cost"`
	} `json:"cost_details"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (u *curatorUsage) effectiveCost() float64 {
	if u == nil {
		return 0
	}
	if u.Cost > 0 {
		return u.Cost
	}
	if u.CostDetails != nil && u.CostDetails.UpstreamInferenceCost > 0 {
		return u.CostDetails.UpstreamInferenceCost
	}
	return 0
}
