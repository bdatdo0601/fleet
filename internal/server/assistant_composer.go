package server

import (
	"net/http"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantComposerRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/sessions/activity", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.SessionActivityRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.SummarizeSessionActivity(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/composer/assist", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.ComposerAssistRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.ComposerAssist(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/composer/fastpath", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.ComposerFastPathRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.ExecuteComposerFastPath(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/composer/actions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		actions, err := eng.ListComposerActions(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"actions": actions})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/composer/actions/prepare", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.ActionPrepareRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.PrepareComposerAction(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/composer/actions/execute", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.ActionExecuteRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.ExecuteComposerAction(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
}
