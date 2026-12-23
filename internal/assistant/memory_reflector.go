package assistant

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// ReflectorChat resolves the live assistant roles and credentials inside the
// assistant daemon. The owner only receives model metadata and completion text.
func (e *Engine) ReflectorChat(ctx context.Context, req memory.ReflectorRequest) (memory.ReflectorResponse, error) {
	var out memory.ReflectorResponse
	cfg := e.Config()
	if req.Action != memory.ReflectorInfo {
		var err error
		cfg, err = e.resolveRuntimeConfig(ctx)
		if err != nil {
			return out, err
		}
	}
	model, err := resolveModelSlotInput(cmp.Or(cfg.Models.Reflector, DefaultReflectorModel), cfg.Models.Aliases, false)
	if err != nil {
		return out, newErr("models.reflector: "+err.Error(), http.StatusBadRequest)
	}
	observer := cmp.Or(strings.TrimSpace(cfg.Models.Observer), strings.TrimSpace(cfg.Models.Fast), concreteDefaultChat(cfg))
	lane, limit := "background", 2048
	switch req.Action {
	case memory.ReflectorInfo:
		out.ReflectorModels = memory.ReflectorModels{
			Configured:     cfg.APIKey != "" || cfg.APIKeyOPRef != "",
			Provider:       "openrouter",
			BaseURL:        cfg.BaseURL,
			Model:          model,
			ObserverModel:  observer,
			APIKeyHint:     memory.MaskAPIKey(cfg.APIKey),
			ZDR:            cfg.ZDR,
			DataCollection: cfg.DataCollection,
		}
		return out, nil
	case memory.ReflectorProbe:
		lane, limit = "probe", 32
	case memory.ReflectorObserve:
		model, limit = observer, 1024
	case memory.ReflectorReflect:
	default:
		return out, newErr("unknown memory reflector action", http.StatusBadRequest)
	}
	target := toOpenRouterConfig(cfg)
	target.LocalLLM.Enabled = false
	if strings.HasPrefix(strings.ToLower(model), "deepseek/deepseek-v4.1-flash") {
		target.ReasoningEffort = "none"
	}
	ctx = telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{Lane: lane, Module: "memory_reflector", Stream: "memory_reflector." + req.Action})
	client := e.llm.client()
	client.OnCall = func(call telemetry.InferenceCall) {
		call.Source = "memory"
		e.recordInferenceCall(call)
	}
	out.Content, err = client.CompleteTextJSON(ctx, target, model, req.System, req.User, limit)
	return out, err
}
