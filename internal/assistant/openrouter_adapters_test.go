package assistant

import (
	"github.com/bdatdo0601/fleet/internal/assistant/openrouter"
)

func buildDecisionsRequestBody(cfg Config, state map[string]any, questions []DecisionQuestion) map[string]any {
	return openrouter.BuildDecisionsRequestBody(toOpenRouterConfig(cfg), state, questions)
}
