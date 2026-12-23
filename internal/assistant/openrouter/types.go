package openrouter

import (
	"cmp"
	"net/http"
	"strings"
	"time"
)

const (
	// MinCompleteTextMaxTokens clamps CompleteText max_tokens so reasoning models have room to respond.
	MinCompleteTextMaxTokens = 256
	// MaxCompleteTextLengthRetryCap caps automatic max_tokens doubling on finish_reason=length.
	MaxCompleteTextLengthRetryCap = 16384

	defaultDecisionTimeout   = 2000 * time.Millisecond
	defaultExtractionTimeout = 6000 * time.Millisecond
	defaultLocalLLMURL       = "http://127.0.0.1:11434/v1"
	defaultLocalLLMModel     = "qwen3:8b"
	defaultLocalLLMKeepAlive = "2m"
	defaultLocalLLMNumCtx    = 16384
)

// Error is an OpenRouter client error carrying an HTTP status code.
type Error struct {
	Msg    string
	Status int
}

func (e *Error) Error() string { return e.Msg }

// HTTPStatus returns the HTTP status code associated with this error.
func (e *Error) HTTPStatus() int { return cmp.Or(e.Status, http.StatusBadRequest) }

func newErr(msg string, status int) *Error {
	return &Error{Msg: msg, Status: cmp.Or(status, http.StatusBadRequest)}
}

// LocalLLMConfig holds normalized local OpenAI-compatible/Ollama runtime parameters.
type LocalLLMConfig struct {
	Enabled   bool
	BaseURL   string
	Model     string
	KeepAlive string
	NumCtx    int
}

// Config holds the target endpoint, credentials, and provider routing options for OpenRouter requests.
type Config struct {
	APIKey            string
	BaseURL           string
	DefaultChatModel  string
	ReasoningEffort   string // Optional override for non-streaming completions.
	DecisionModel     string
	DecisionTimeout   time.Duration
	ExtractionModel   string
	ExtractionTimeout time.Duration
	ZDR               bool
	DataCollection    string
	LocalLLM          LocalLLMConfig
}

// ToolSpec defines an OpenAI-compatible function tool schema.
type ToolSpec struct {
	Type     string           `json:"type"`
	Function ToolFunctionSpec `json:"function"`
}

// ToolFunctionSpec describes the function name, description, and JSON Schema parameters.
type ToolFunctionSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ToolCall represents one assistant tool invocation.
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction holds tool name and JSON arguments string.
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// PromptPart allows attaching Anthropic/OpenRouter cache_control breakpoints to prefix blocks.
type PromptPart struct {
	Type         string         `json:"type"`
	Text         string         `json:"text"`
	CacheControl map[string]any `json:"cache_control,omitempty"`
}

// ImageURLPart references an inline or remote image in OpenAI/OpenRouter multimodal content parts.
type ImageURLPart struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// ContentPart represents a multimodal text or image block inside a ChatMessage.
type ContentPart struct {
	Type         string         `json:"type"`
	Text         string         `json:"text,omitempty"`
	ImageURL     *ImageURLPart  `json:"image_url,omitempty"`
	CacheControl map[string]any `json:"cache_control,omitempty"`
}

// ChatMessage represents a message sent to OpenRouter /chat/completions.
type ChatMessage struct {
	Role       string     `json:"role"`
	Content    any        `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// StreamUsage captures token and cost metrics returned by OpenRouter.
type StreamUsage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

// ChatTurnResult is the completed result of one streaming chat completion call.
type ChatTurnResult struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        StreamUsage
}

// DecisionQuestion specifies one typed question for OpenRouter's Decisions API.
type DecisionQuestion struct {
	ID           string   `json:"id"`
	Type         string   `json:"type"` // "noul", "choice", "score"
	Instructions string   `json:"instructions,omitempty"`
	Prompt       string   `json:"prompt,omitempty"`
	Criteria     any      `json:"criteria,omitempty"`
	Options      []string `json:"options,omitempty"`
}

// DecisionAnswer captures the returned top choice and probabilities.
type DecisionAnswer struct {
	ID            string             `json:"id"`
	Value         string             `json:"value"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
}

// Prob returns the probability for key (case-insensitive), falling back to Confidence when Value matches.
func (a DecisionAnswer) Prob(key string) float64 {
	if len(a.Probabilities) > 0 {
		if p, ok := a.Probabilities[key]; ok {
			return p
		}
		for k, p := range a.Probabilities {
			if strings.EqualFold(k, key) {
				return p
			}
		}
	}
	if strings.EqualFold(strings.TrimSpace(a.Value), strings.TrimSpace(key)) {
		if a.Confidence > 0 {
			return a.Confidence
		}
		return 1.0
	}
	return 0
}

// ExtractionFieldSpec specifies one typed field for OpenRouter's Extractions API (Clairic).
type ExtractionFieldSpec struct {
	Type          string  `json:"type"` // text|number|date|time|datetime|duration|list|estimate|forecast
	Instructions  string  `json:"instructions,omitempty"`
	Items         string  `json:"items,omitempty"`
	Unit          string  `json:"unit,omitempty"`
	Decimals      int     `json:"decimals,omitempty"`
	NullThreshold float64 `json:"null_threshold,omitempty"`
}

// ExtractionAnswer captures a typed extracted field value, null probability, confidence, and source span.
type ExtractionAnswer struct {
	Field      string  `json:"field"`
	Type       string  `json:"type,omitempty"`
	Value      any     `json:"value,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	PNull      float64 `json:"p_null,omitempty"`
	Span       []int   `json:"span,omitempty"`
}
