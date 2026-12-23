package server

import (
	"net/http"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/toolplane"
)

func registerToolPlaneAdminRoutes(
	mux *http.ServeMux,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerToolPlaneAdminPackRoutes(mux, tp, route)
	registerToolPlaneAdminAuthRoutes(mux, tp, route)
	registerToolPlaneAdminPolicyRoutes(mux, tp, route)
}

func registerToolPlaneAdminPackRoutes(
	mux *http.ServeMux,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/tools/admin/packs", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, map[string]any{"packs": tp.ListAllPacks()})
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/admin/packs", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Manifest toolplane.BundleManifest `json:"manifest"`
			Files    map[string]string        `json:"files"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		rawFiles := make(map[string][]byte, len(req.Files))
		for k, v := range req.Files {
			rawFiles[k] = []byte(v)
		}
		pk, err := tp.DeployBundlePack(req.Manifest.Slug, req.Manifest, rawFiles)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, pk)
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/admin/packs/{slug}/rollback", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Version string `json:"version"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		pk, err := tp.RollbackBundlePack(r.PathValue("slug"), req.Version)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, pk)
		return nil
	}))
	mux.HandleFunc("GET /v1/tools/admin/packs/{slug}/versions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		vers, err := tp.Store().ListPackVersions(r.PathValue("slug"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"versions": vers})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/tools/admin/packs/{slug}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := tp.DeletePack(r.Context(), r.PathValue("slug")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
}

func registerToolPlaneAdminAuthRoutes(
	mux *http.ServeMux,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	// Providers & Accounts
	mux.HandleFunc("GET /v1/tools/admin/providers", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		items, err := tp.Store().ListProviders()
		if err != nil {
			return err
		}
		if items == nil {
			items = []toolplane.Provider{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"providers": items})
		return nil
	}))
	mux.HandleFunc("PUT /v1/tools/admin/providers", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req toolplane.Provider
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		saved, err := tp.Store().SaveProvider(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, saved)
		return nil
	}))
	mux.HandleFunc("GET /v1/tools/admin/accounts", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		items, err := tp.Store().ListAccounts()
		if err != nil {
			return err
		}
		if items == nil {
			items = []toolplane.Account{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"accounts": items})
		return nil
	}))
	mux.HandleFunc("PUT /v1/tools/admin/accounts", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req toolplane.Account
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		saved, err := tp.Store().SaveAccount(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, saved)
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/admin/accounts/{id}/health", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		acc, err := tp.CheckAccountHealth(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, acc)
		return nil
	}))
	mux.HandleFunc("DELETE /v1/tools/admin/accounts/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := tp.Store().DeleteAccount(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))

	// Grants
	mux.HandleFunc("GET /v1/tools/admin/grants", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		items, err := tp.Store().ListGrants()
		if err != nil {
			return err
		}
		if items == nil {
			items = []toolplane.SessionGrant{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"grants": items})
		return nil
	}))
	mux.HandleFunc("PUT /v1/tools/admin/grants", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req toolplane.SessionGrant
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		saved, err := tp.Store().UpsertGrant(req)
		if err != nil {
			return err
		}
		_ = tp.ReloadCatalog(r.Context())
		writeJSON(w, http.StatusOK, saved)
		return nil
	}))
	mux.HandleFunc("DELETE /v1/tools/admin/grants/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := tp.Store().DeleteGrant(r.PathValue("id")); err != nil {
			return err
		}
		_ = tp.ReloadCatalog(r.Context())
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))

	// Cedar policies, Jev guard, Access Simulator
}

func registerToolPlaneAdminPolicyRoutes(
	mux *http.ServeMux,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/tools/admin/policies", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		items, err := tp.Store().ListPolicies()
		if err != nil {
			return err
		}
		if items == nil {
			items = []toolplane.PolicyRule{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"policies": items, "floor": toolplane.DefaultCedarFloor})
		return nil
	}))
	mux.HandleFunc("PUT /v1/tools/admin/policies", route(true, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req toolplane.PolicyRule
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := toolplane.ValidateCedar(req.Cedar); err != nil {
			return err
		}
		req.Source = "admin"
		req.CreatedBy = c.Name
		saved, err := tp.Store().UpsertPolicy(req)
		if err != nil {
			return err
		}
		if err := tp.ReloadCatalog(r.Context()); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, saved)
		return nil
	}))
	mux.HandleFunc("DELETE /v1/tools/admin/policies/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := tp.Store().DeletePolicy(r.PathValue("id")); err != nil {
			return err
		}
		_ = tp.ReloadCatalog(r.Context())
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("GET /v1/tools/admin/jev", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, tp.Store().LoadJevConfig())
		return nil
	}))
	mux.HandleFunc("PUT /v1/tools/admin/jev", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req toolplane.JevConfig
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.Model == "" {
			req.Model = toolplane.DefaultJevConfig().Model
		}
		if err := tp.Store().SaveJevConfig(req); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, req)
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/admin/simulate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Principal    toolplane.Principal `json:"principal"`
			ToolID       string              `json:"tool_id"`
			Args         map[string]any      `json:"args"`
			TargetDevice map[string]any      `json:"target_device"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.ToolID == "" {
			return &core.FleetError{Msg: "tool_id is required", Status: http.StatusBadRequest}
		}
		writeJSON(w, http.StatusOK, tp.Simulate(req.Principal, req.ToolID, req.Args, req.TargetDevice))
		return nil
	}))
	mux.HandleFunc("POST /v1/tools/admin/migrate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		res, err := tp.MigrateLegacyState(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
}
