package assistant

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/openrouter"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// ToolSpec defines an OpenAI-compatible function tool schema.
type ToolSpec = openrouter.ToolSpec

// ToolFunctionSpec describes the function name, description, and JSON Schema parameters.
type ToolFunctionSpec = openrouter.ToolFunctionSpec

// ToolCall represents one assistant tool invocation.
type ToolCall = openrouter.ToolCall

// ToolCallFunction holds tool name and JSON arguments string.
type ToolCallFunction = openrouter.ToolCallFunction

// PromptPart allows attaching Anthropic/OpenRouter cache_control breakpoints to prefix blocks.
type PromptPart = openrouter.PromptPart

// ImageURLPart references an inline or remote image in OpenAI/OpenRouter multimodal content parts.
type ImageURLPart = openrouter.ImageURLPart

// ContentPart represents a multimodal text or image block inside a ChatMessage.
type ContentPart = openrouter.ContentPart

// ChatMessage represents a message sent to OpenRouter /chat/completions.
type ChatMessage = openrouter.ChatMessage

// StreamUsage captures token and cost metrics returned by OpenRouter.
type StreamUsage = openrouter.StreamUsage

// ChatTurnResult is the completed result of one streaming chat completion call.
type ChatTurnResult = openrouter.ChatTurnResult

// DecisionQuestion specifies one typed question for OpenRouter's Decisions API.
type DecisionQuestion = openrouter.DecisionQuestion

// DecisionAnswer captures the returned top choice and probabilities.
type DecisionAnswer = openrouter.DecisionAnswer

// ExtractionFieldSpec specifies one typed field for OpenRouter's Extractions API (Clairic).
type ExtractionFieldSpec = openrouter.ExtractionFieldSpec

// ExtractionAnswer captures a typed extracted field value, null probability, confidence, and source span.
type ExtractionAnswer = openrouter.ExtractionAnswer

const (
	minCompleteTextMaxTokens      = openrouter.MinCompleteTextMaxTokens
	maxCompleteTextLengthRetryCap = openrouter.MaxCompleteTextLengthRetryCap
	defaultExtractionTimeout      = 6 * time.Second
)

func toOpenRouterConfig(cfg Config) openrouter.Config {
	local := normalizeLocalLLMConfig(cfg.LocalLLM)
	routing := normalizeRoutingConfig(cfg.Routing)
	decisionTimeout := time.Duration(routing.DecisionTimeoutMS) * time.Millisecond
	return openrouter.Config{
		APIKey:            cfg.APIKey,
		BaseURL:           cfg.BaseURL,
		DefaultChatModel:  concreteDefaultChat(cfg),
		DecisionModel:     cfg.Models.Decision,
		DecisionTimeout:   decisionTimeout,
		ExtractionModel:   cfg.Models.Extraction,
		ExtractionTimeout: max(decisionTimeout, defaultExtractionTimeout),
		ZDR:               cfg.ZDR,
		DataCollection:    cfg.DataCollection,
		LocalLLM: openrouter.LocalLLMConfig{
			Enabled:   local.Enabled,
			BaseURL:   local.BaseURL,
			Model:     local.Model,
			KeepAlive: local.KeepAlive,
			NumCtx:    local.NumCtx,
		},
	}
}

type openRouterClient struct {
	inner          *openrouter.Client
	streamHTTP     *http.Client
	acquireLocal   func(context.Context) (func(), error)
	onCall         func(telemetry.InferenceCall)
	retryBaseDelay time.Duration
	sseIdleTimeout time.Duration
}

func newOpenRouterClient() *openRouterClient {
	return &openRouterClient{inner: openrouter.NewClient()}
}

func (c *openRouterClient) client() *openrouter.Client {
	base := c.inner
	if base == nil {
		base = openrouter.NewClient()
	}
	cli := *base
	if c.streamHTTP != nil {
		cli.StreamHTTP = c.streamHTTP
	}
	if c.acquireLocal != nil {
		cli.AcquireLocal = c.acquireLocal
	}
	if c.onCall != nil {
		cli.OnCall = c.onCall
	}
	if c.retryBaseDelay > 0 {
		cli.RetryBaseDelay = c.retryBaseDelay
	}
	if c.sseIdleTimeout > 0 {
		cli.SSEIdleTimeout = c.sseIdleTimeout
	}
	return &cli
}

func (c *openRouterClient) StreamChat(
	ctx context.Context,
	cfg Config,
	model string,
	msgs []ChatMessage,
	tools []ToolSpec,
	onDelta func(string),
	onReasoning ...func(string),
) (ChatTurnResult, error) {
	return c.client().StreamChat(ctx, toOpenRouterConfig(cfg), model, msgs, tools, onDelta, onReasoning...)
}

func (c *openRouterClient) CompleteText(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	return c.client().CompleteText(ctx, toOpenRouterConfig(cfg), model, sysPrompt, userPrompt, maxTokens)
}

func (c *openRouterClient) CompleteTextStrict(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int) (string, error) {
	return c.client().CompleteTextStrict(ctx, toOpenRouterConfig(cfg), model, sysPrompt, userPrompt, maxTokens)
}

func (c *openRouterClient) completeTriageJSON(ctx context.Context, cfg Config, model, sysPrompt, userPrompt string, maxTokens int, schemaName string, jsonSchema map[string]any) (string, error) {
	target := toOpenRouterConfig(cfg)
	// DeepSeek Flash can use the entire completion for reasoning even at
	// low effort. Reserve the full response for routes and briefing cards.
	if strings.HasPrefix(strings.ToLower(model), "deepseek/deepseek-v4.1-flash") {
		target.ReasoningEffort = "none"
	}
	return c.client().CompleteTextJSONSchema(ctx, target, model, sysPrompt, userPrompt, maxTokens, schemaName, jsonSchema)
}

func (c *openRouterClient) Decide(ctx context.Context, cfg Config, input string, questions []DecisionQuestion) (map[string]DecisionAnswer, error) {
	return c.client().Decide(ctx, toOpenRouterConfig(cfg), input, questions)
}

func (c *openRouterClient) DecideState(ctx context.Context, cfg Config, state map[string]any, questions []DecisionQuestion) (map[string]DecisionAnswer, error) {
	return c.client().DecideState(ctx, toOpenRouterConfig(cfg), state, questions)
}

func (c *openRouterClient) ExtractFields(ctx context.Context, cfg Config, state any, fields map[string]ExtractionFieldSpec) (map[string]ExtractionAnswer, error) {
	return c.client().ExtractFields(ctx, toOpenRouterConfig(cfg), state, fields)
}
