package server

import (
	"context"
	"net/http"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func (s *AssistantRPCServer) registerTelemetryRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	registerRPC(mux, s, auth, "/rpc/v1/telemetry/inference", "", nil, func(_ context.Context, rec telemetry.InferenceCall) (map[string]bool, error) {
		if s.opts.Fleet == nil {
			return nil, &core.FleetError{Msg: "fleet unavailable", Status: http.StatusServiceUnavailable}
		}
		observability.DefaultHose(s.opts.Fleet.Root).RecordInferenceCall(rec)
		return map[string]bool{"ok": true}, nil
	})
}
