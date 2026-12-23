package server

import (
	"context"
	"net/http"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const reflectorChatPath = "/internal/v1/memory/reflector"

func (b *AssistantBridge) reflectorChat(ctx context.Context, req memory.ReflectorRequest) (memory.ReflectorResponse, error) {
	var out memory.ReflectorResponse
	err := b.doJSON(ctx, http.MethodPost, reflectorChatPath, req, &out)
	return out, err
}

func internalReflectorHandler(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req memory.ReflectorRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		out, err := eng.ReflectorChat(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, out)
		return nil
	}
}
