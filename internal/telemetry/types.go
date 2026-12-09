// Package telemetry captures and aggregates inference call metrics, profiling, and operational health.
package telemetry

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net"
	"strings"
	"unicode/utf8"
)

// InferenceCall records a single LLM, decision, embedding, or TTS inference request.
type InferenceCall struct {
	ID               int64   `json:"id,omitempty"`
	Source           string  `json:"source"`
	CreatedAt        string  `json:"created_at"`
	Lane             string  `json:"lane"`
	Module           string  `json:"module"`
	Stream           string  `json:"stream"`
	CallKind         string  `json:"call_kind"`
	Provider         string  `json:"provider"`
	UpstreamProvider string  `json:"upstream_provider,omitempty"`
	Model            string  `json:"model"`
	ChannelID        string  `json:"channel_id,omitempty"`
	TopicID          string  `json:"topic_id,omitempty"`
	RoundNum         int     `json:"round_num,omitempty"`
	IsLocal          bool    `json:"is_local"`
	IsFallback       bool    `json:"is_fallback,omitempty"`
	Status           string  `json:"status"`
	HTTPStatus       int     `json:"http_status,omitempty"`
	FinishReason     string  `json:"finish_reason,omitempty"`
	ErrorText        string  `json:"error_text,omitempty"`
	DurationMS       int64   `json:"duration_ms"`
	TTFTMS           int64   `json:"ttft_ms,omitempty"`
	PromptTokens     int     `json:"prompt_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	ReasoningTokens  int     `json:"reasoning_tokens,omitempty"`
	CostUSD          float64 `json:"cost_usd"`
}

// InferenceMeta tags a context with logical caller metadata for inference profiling.
type InferenceMeta struct {
	Lane       string
	Module     string
	Stream     string
	ChannelID  string
	TopicID    string
	RoundNum   int
	IsFallback bool
}

type inferenceMetaCtxKey struct{}

// WithInferenceMeta returns a derived context tagged with inference profiling metadata.
func WithInferenceMeta(ctx context.Context, meta InferenceMeta) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, inferenceMetaCtxKey{}, meta)
}

// InferenceMetaFromContext extracts attached inference metadata from ctx if present.
func InferenceMetaFromContext(ctx context.Context) (InferenceMeta, bool) {
	if ctx == nil {
		return InferenceMeta{}, false
	}
	meta, ok := ctx.Value(inferenceMetaCtxKey{}).(InferenceMeta)
	return meta, ok
}

// ClassifyErrorStatus maps an HTTP/network/context error to "timeout", "canceled", or "error".
func ClassifyErrorStatus(ctx context.Context, err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timeout"
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return "canceled"
	}
	return "error"
}

// InferProviderName normalizes a logical provider label from URL, locality, and explicit provider string.
func InferProviderName(baseURL string, isLocal bool, explicit string) string {
	lowExp := strings.ToLower(strings.TrimSpace(explicit))
	lowURL := strings.ToLower(strings.TrimSpace(baseURL))
	switch {
	case lowExp == "ollama" || strings.Contains(lowURL, ":11434"):
		return "ollama"
	case isLocal || lowExp == "local":
		return "local"
	case lowExp == "openrouter" || strings.Contains(lowURL, "openrouter.ai"):
		return "openrouter"
	case lowExp == "openai" || strings.Contains(lowURL, "api.openai.com"):
		return "openai"
	case lowExp != "":
		return lowExp
	case lowURL != "":
		return "custom"
	default:
		return "openrouter"
	}
}

// TruncateError trims whitespace and truncates an error string to at most maxRunes runes.
func TruncateError(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(clean) <= maxRunes {
		return clean
	}
	runes := []rune(clean)
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

// QuickSummary holds lightweight 24h rollup metrics for /v1/overview and assistant summary checks.
type QuickSummary struct {
	Calls             int     `json:"calls_24h"`
	CostUSD           float64 `json:"cost_24h_usd"`
	ForegroundCostUSD float64 `json:"fg_cost_24h_usd"`
	BackgroundCostUSD float64 `json:"bg_cost_24h_usd"`
	ErrorCount        int     `json:"error_count_24h"`
	TimeoutCount      int     `json:"timeout_count_24h"`
	AvgDurationMS     int64   `json:"avg_duration_24h_ms"`
	ErrorRatePct      float64 `json:"error_rate_24h_pct"`
}

// MergeQuickSummaries combines two QuickSummary rollups with weighted average latency and error rate.
func MergeQuickSummaries(a, b QuickSummary) QuickSummary {
	totalCalls := a.Calls + b.Calls
	totalErrs := a.ErrorCount + b.ErrorCount
	var avgDur int64
	var errPct float64
	if totalCalls > 0 {
		weightedMS := a.AvgDurationMS*int64(a.Calls) + b.AvgDurationMS*int64(b.Calls)
		avgDur = weightedMS / int64(totalCalls)
		errPct = roundPct(float64(totalErrs) * 100 / float64(totalCalls))
	}
	return QuickSummary{
		Calls:             totalCalls,
		CostUSD:           roundUSD(a.CostUSD + b.CostUSD),
		ForegroundCostUSD: roundUSD(a.ForegroundCostUSD + b.ForegroundCostUSD),
		BackgroundCostUSD: roundUSD(a.BackgroundCostUSD + b.BackgroundCostUSD),
		ErrorCount:        totalErrs,
		TimeoutCount:      a.TimeoutCount + b.TimeoutCount,
		AvgDurationMS:     avgDur,
		ErrorRatePct:      errPct,
	}
}

func roundUSD(v float64) float64 {
	return math.Round(v*1e6) / 1e6
}

func roundPct(v float64) float64 {
	return math.Round(v*100) / 100
}

func normalizeLane(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "foreground", "fg":
		return "foreground"
	case "probe", "probes":
		return "probe"
	default:
		return "background"
	}
}

func normalizeStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ok":
		return "ok"
	case "timeout":
		return "timeout"
	case "canceled", "cancelled":
		return "canceled"
	default:
		return "error"
	}
}

func sanitizeCallRecord(rec InferenceCall) InferenceCall {
	rec.Source = cmp.Or(strings.TrimSpace(rec.Source), "assistant")
	rec.Lane = normalizeLane(rec.Lane)
	rec.Module = cmp.Or(strings.TrimSpace(rec.Module), "unknown")
	rec.Stream = cmp.Or(strings.TrimSpace(rec.Stream), rec.Module+".call")
	rec.CallKind = cmp.Or(strings.TrimSpace(rec.CallKind), "complete_text")
	rec.Provider = cmp.Or(strings.TrimSpace(rec.Provider), "openrouter")
	rec.Model = cmp.Or(strings.TrimSpace(rec.Model), "unknown")
	rec.Status = normalizeStatus(rec.Status)
	rec.ErrorText = TruncateError(rec.ErrorText, 280)
	if rec.DurationMS < 0 {
		rec.DurationMS = 0
	}
	if rec.TTFTMS < 0 {
		rec.TTFTMS = 0
	}
	if rec.CostUSD < 0 {
		rec.CostUSD = 0
	}
	return rec
}
