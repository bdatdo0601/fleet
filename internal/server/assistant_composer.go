package server

import (
	"net/http"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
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
	registerAssistantComposerActionRoutes(mux, eng, route)
}

func registerAssistantComposerActionRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/composer/actions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		actions, err := eng.ListComposerActions(r.Context())
		if err != nil {
			return err
		}
		decisionModel, extractionModel := eng.ComposerActionModelInfo(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{
			"actions":          actions,
			"decision_model":   decisionModel,
			"extraction_model": extractionModel,
		})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/composer/actions/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		act, err := eng.GetComposerAction(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"action": act})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/composer/actions/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var body map[string]any
		if err := readJSONBody(w, r, &body); err != nil {
			return err
		}
		saved, err := eng.SaveComposerAction(r.Context(), r.PathValue("id"), body)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"action": saved})
		return nil
	}))
	mux.HandleFunc("PATCH /v1/assistant/composer/actions/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.Enabled == nil {
			return &core.FleetError{Msg: "enabled boolean is required", Status: http.StatusBadRequest}
		}
		updated, err := eng.SetComposerActionEnabled(r.Context(), r.PathValue("id"), *req.Enabled)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"action": updated})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/composer/actions/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.DeleteComposerAction(r.Context(), r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/composer/actions/{id}/test", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.ActionTestRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.TestComposerAction(r.Context(), r.PathValue("id"), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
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
