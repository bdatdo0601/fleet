// Package telemetry captures and aggregates inference call metrics, profiling, and operational health.
package telemetry

import (
	"context"
	"errors"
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
