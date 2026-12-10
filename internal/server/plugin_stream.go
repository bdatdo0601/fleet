package server

import (
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerPluginStreamRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/plugins/{name}/event-stream", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return handleGetPluginEventStream(w, r, fleet)
	}))
	mux.HandleFunc("PUT /v1/plugins/{name}/event-stream", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return handlePutPluginEventStream(w, r, fleet)
	}))
	mux.HandleFunc("DELETE /v1/plugins/{name}/event-stream", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return handleDeletePluginEventStream(w, r, fleet)
	}))
	mux.HandleFunc("POST /v1/plugins/{name}/event-stream/preview", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return handlePreviewPluginEventStream(w, r, fleet)
	}))
	mux.HandleFunc("POST /v1/plugins/{name}/event-stream/replay", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return handleReplayPluginEventStream(w, r, fleet)
	}))
}

func loadStreamPlugin(fleet *core.Fleet, rawName string) (plugins.InstalledPlugin, error) {
	inst, err := plugins.LoadOne(fleet.Root, rawName)
	if err != nil {
		if strings.Contains(err.Error(), "invalid plugin name") {
			return plugins.InstalledPlugin{}, &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		if strings.Contains(err.Error(), "is not installed") {
			return plugins.InstalledPlugin{}, &core.FleetError{Msg: err.Error(), Status: http.StatusNotFound}
		}
		return plugins.InstalledPlugin{}, err
	}
	return inst, nil
}

func handleGetPluginEventStream(w http.ResponseWriter, r *http.Request, fleet *core.Fleet) error {
	inst, err := loadStreamPlugin(fleet, r.PathValue("name"))
	if err != nil {
		return err
	}
	cfg, hasOverride, err := fleet.PluginWebhooks.EffectivePluginStreamConfig(inst)
	if err != nil {
		return err
	}
	items, err := fleet.Events.ListPluginStreamItems(inst.Manifest.Name)
	if err != nil {
		return err
	}
	categories, _ := fleet.Events.ObservedEventCategories(100)
	if categories == nil {
		categories = []events.ObservedEventCategory{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin":              inst.Manifest.Name,
		"config":              cfg,
		"has_override":        hasOverride,
		"observed_categories": categories,
		"items":               items,
	})
	return nil
}

func handlePutPluginEventStream(w http.ResponseWriter, r *http.Request, fleet *core.Fleet) error {
	inst, err := loadStreamPlugin(fleet, r.PathValue("name"))
	if err != nil {
		return err
	}
	var cfg events.PluginStreamConfig
	if err := readJSONBody(w, r, &cfg); err != nil {
		return err
	}
	compiled, err := events.CompilePluginStream(cfg)
	if err != nil {
		return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
	}
	norm := compiled.Config()
	if err := fleet.Events.SetPluginStreamConfig(inst.Manifest.Name, norm); err != nil {
		return err
	}
	resp := map[string]any{
		"plugin":       inst.Manifest.Name,
		"config":       norm,
		"has_override": true,
	}
	if r.URL.Query().Get("replay") == "true" {
		summary, rErr := fleet.PluginWebhooks.ReplayPluginStream(r.Context(), inst.Manifest.Name, &norm)
		if rErr != nil {
			return rErr
		}
		resp["replay"] = summary
		resp["items"] = summary.Items
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

func handleDeletePluginEventStream(w http.ResponseWriter, r *http.Request, fleet *core.Fleet) error {
	inst, err := loadStreamPlugin(fleet, r.PathValue("name"))
	if err != nil {
		return err
	}
	if err := fleet.Events.DeletePluginStreamConfig(inst.Manifest.Name); err != nil {
		return err
	}
	cfg, hasOverride, err := fleet.PluginWebhooks.EffectivePluginStreamConfig(inst)
	if err != nil {
		return err
	}
	resp := map[string]any{
		"plugin":       inst.Manifest.Name,
		"config":       cfg,
		"has_override": hasOverride,
	}
	if r.URL.Query().Get("replay") == "true" {
		summary, rErr := fleet.PluginWebhooks.ReplayPluginStream(r.Context(), inst.Manifest.Name, cfg)
		if rErr != nil {
			return rErr
		}
		resp["replay"] = summary
		resp["items"] = summary.Items
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

func handlePreviewPluginEventStream(w http.ResponseWriter, r *http.Request, fleet *core.Fleet) error {
	inst, err := loadStreamPlugin(fleet, r.PathValue("name"))
	if err != nil {
		return err
	}
	var cfg events.PluginStreamConfig
	if err := readJSONBody(w, r, &cfg); err != nil {
		return err
	}
	summary, err := fleet.PluginWebhooks.PreviewPluginStream(inst.Manifest.Name, cfg)
	if err != nil {
		return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
	}
	writeJSON(w, http.StatusOK, summary)
	return nil
}

func handleReplayPluginEventStream(w http.ResponseWriter, r *http.Request, fleet *core.Fleet) error {
	inst, err := loadStreamPlugin(fleet, r.PathValue("name"))
	if err != nil {
		return err
	}
	summary, err := fleet.PluginWebhooks.ReplayPluginStream(r.Context(), inst.Manifest.Name, nil)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, summary)
	return nil
}
