package assistant

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant/openrouter"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func flattenPromptParts(msgs []ChatMessage) []ChatMessage {
	return openrouter.FlattenPromptParts(msgs)
}

func openRouterSessionID(ctx context.Context) string {
	return openrouter.SessionID(ctx)
}

func applyOpenRouterSessionID(body map[string]any, targetBaseURL string, isLocal bool, sessionID string) {
	openrouter.ApplySessionID(body, targetBaseURL, isLocal, sessionID)
}

func buildChatRequestBody(cfg Config, targetBaseURL, model string, msgs []ChatMessage, tools []ToolSpec, stream bool, maxTokens int, isLocal bool) map[string]any {
	return openrouter.BuildChatRequestBody(toOpenRouterConfig(cfg), targetBaseURL, model, msgs, tools, stream, maxTokens, isLocal)
}

func readChatSSEWithIdleTimeout(r io.Reader, idleTimeout time.Duration, onDelta func(string), onReasoning ...func(string)) (ChatTurnResult, openrouter.SSEStreamMeta, error) {
	return openrouter.ReadChatSSEWithIdleTimeout(r, idleTimeout, onDelta, onReasoning...)
}

func parseCompleteTextResponse(respBytes []byte, effModel string, rec *telemetry.InferenceCall) (string, error) {
	return openrouter.ParseCompleteTextResponse(respBytes, effModel, rec)
}

func buildDecisionsRequestBody(cfg Config, state map[string]any, questions []DecisionQuestion) map[string]any {
	return openrouter.BuildDecisionsRequestBody(toOpenRouterConfig(cfg), state, questions)
}

func parseDecisionProbabilities(raw json.RawMessage) map[string]float64 {
	return openrouter.ParseDecisionProbabilities(raw)
}
