package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func mapPluginConfigErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, plugins.ErrConfigNotDeclared) {
		return &core.FleetError{Msg: err.Error(), Status: http.StatusNotFound}
	}
	if errors.Is(err, plugins.ErrSchemaValidation) {
		return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
	}
	return mapPluginErr(err)
}

func unwrapPluginConfigPayload(raw map[string]any, schema map[string]any) (map[string]any, error) {
	if raw == nil {
		return nil, &core.FleetError{Msg: "request body must be a JSON object", Status: http.StatusBadRequest}
	}
	if len(raw) == 1 {
		if inner, ok := raw["config"].(map[string]any); ok {
			props, _ := schema["properties"].(map[string]any)
			if _, hasConfigProp := props["config"]; !hasConfigProp {
				return inner, nil
			}
		}
	}
	return raw, nil
}

func publishPluginConfigUpdatedEvent(fleet *core.Fleet, inst plugins.InstalledPlugin, updatedAt string) {
	if fleet == nil || fleet.Events == nil {
		return
	}
	_, _, _ = fleet.Events.Publish(events.Event{
		Type:      fmt.Sprintf("plugin.%s.config.updated", inst.Manifest.Name),
		Severity:  "info",
		Source:    "fleet",
		Subject:   "plugin/" + inst.Manifest.Name + "/config",
		DedupeKey: fmt.Sprintf("plugin-config:%s:%d", inst.Manifest.Name, time.Now().UTC().UnixNano()),
		Title:     fmt.Sprintf("Updated %s plugin config", inst.Manifest.Name),
		Payload: map[string]any{
			"plugin":     inst.Manifest.Name,
			"updated_at": updatedAt,
		},
	})
}

func (m *pluginManager) handleGetConfig(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	inst, err := plugins.LoadOne(m.fleet.Root, r.PathValue("name"))
	if err != nil {
		return mapPluginErr(err)
	}
	state, err := plugins.LoadPluginConfig(m.fleet.Root, inst)
	if err != nil {
		return mapPluginConfigErr(err)
	}
	writeJSON(w, http.StatusOK, state)
	return nil
}

func (m *pluginManager) handlePutConfig(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	inst, err := plugins.LoadOne(m.fleet.Root, r.PathValue("name"))
	if err != nil {
		return mapPluginErr(err)
	}
	curState, err := plugins.LoadPluginConfig(m.fleet.Root, inst)
	if err != nil {
		return mapPluginConfigErr(err)
	}
	var raw map[string]any
	if err := readJSONBody(w, r, &raw); err != nil {
		return err
	}
	payload, err := unwrapPluginConfigPayload(raw, curState.Schema)
	if err != nil {
		return err
	}
	saved, err := plugins.SavePluginConfig(m.fleet.Root, inst, payload)
	if err != nil {
		return mapPluginConfigErr(err)
	}
	publishPluginConfigUpdatedEvent(m.fleet, inst, saved.UpdatedAt)
	reloaded, reloadErr := plugins.NotifyPluginConfigReload(r.Context(), inst, saved, nil)
	resp := map[string]any{
		"plugin":     saved.Plugin,
		"config":     saved.Config,
		"updated_at": saved.UpdatedAt,
		"reloaded":   reloaded,
	}
	if strings.TrimSpace(reloadErr) != "" {
		resp["reload_error"] = reloadErr
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}
