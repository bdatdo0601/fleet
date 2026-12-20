package server

import (
	"cmp"
	"net/http"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantRuntimeV2Routes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerAssistantGoalRoutes(mux, eng, route)
	registerAssistantDiscoveryRoutes(mux, eng, route)
	registerAssistantRoleRoutes(mux, eng, route)
}

func registerAssistantGoalRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/goals", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		goals, err := eng.Store().ListGoals(r.URL.Query().Get("state"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"goals": goals})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/goals", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.Goal
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		g, err := eng.Store().CreateGoal(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"goal": g})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/goals/{id}/control", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Action     string  `json:"action"`
			AddTokens  int     `json:"add_tokens"`
			AddCostUSD float64 `json:"add_cost_usd"`
			AddRuns    int     `json:"add_runs"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		g, err := eng.ControlGoal(r.Context(), r.PathValue("id"), req.Action, req.AddTokens, req.AddCostUSD, req.AddRuns)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"goal": g})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/goals/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.Store().DeleteGoal(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
}

func registerAssistantDiscoveryRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/discovery/plans", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		plans, err := eng.Store().ListDiscoveryPlans()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"plans": plans})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/discovery/plans", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.DiscoveryPlan
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.Mode == "" {
			req.Mode = "read_only"
		}
		p, err := eng.Store().CreateDiscoveryPlan(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"plan": p})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/discovery/plans/{id}/control", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Action       string   `json:"action"`
			AllowedTools []string `json:"allowed_tools"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		p, err := eng.Store().GetDiscoveryPlan(r.PathValue("id"))
		if err != nil {
			return err
		}
		switch req.Action {
		case "enable":
			p.Enabled = true
		case "disable":
			p.Enabled = false
		case "update_tools":
			p.AllowedTools = req.AllowedTools
		default:
			return &core.FleetError{Msg: "invalid action (use enable, disable, or update_tools)", Status: http.StatusBadRequest}
		}
		saved, err := eng.Store().UpdateDiscoveryPlan(*p)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"plan": saved})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/discovery/plans/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.Store().DeleteDiscoveryPlan(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/discovery/runs", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		runs, err := eng.Store().ListDiscoveryRuns(r.URL.Query().Get("plan_id"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/discovery/runs/{id}/feedback", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Feedback string `json:"feedback"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		run, err := eng.RecordDiscoveryFeedback(r.PathValue("id"), req.Feedback)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"run": run})
		return nil
	}))
}

func registerAssistantRoleRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/roles", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		roles, err := eng.ListAgentRoles(r.URL.Query().Get("repo"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"roles": roles})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/roles/{slug}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		role, err := eng.ResolveAgentRole(r.PathValue("slug"), r.URL.Query().Get("repo"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"role": role})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/roles/{slug}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Content string `json:"content"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		role, err := eng.SaveVaultAgentRole(r.PathValue("slug"), cmp.Or(req.Content, ""))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"role": role})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/roles/{slug}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.DeleteVaultAgentRole(r.PathValue("slug")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
}
