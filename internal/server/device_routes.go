package server

import (
	"context"
	"net/http"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerDeviceRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bundleFn NodeBundleFunc,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/devices", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		devs, err := fleet.List()
		if err != nil {
			return err
		}
		caID, err := fleet.CAID()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"devices": devs, "ca_id": caID})
		return nil
	}))
	mux.HandleFunc("POST /v1/approve", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req core.ApproveOpts
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := fleet.Approve(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/revoke", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Name string `json:"name"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := fleet.Revoke(req.Name); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/set-group", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Name       string `json:"name"`
			Group      string `json:"group"`
			Passphrase string `json:"passphrase"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := fleet.SetGroup(req.Name, req.Group, req.Passphrase)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/set-profile", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Name    string `json:"name"`
			Profile string `json:"profile"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		dev, err := fleet.SetProfile(req.Name, req.Profile)
		if err != nil {
			return err
		}
		go pushNodeSync(context.Background(), fleet, bundleFn, dev.Name)
		writeJSON(w, http.StatusOK, map[string]any{
			"name":    dev.Name,
			"profile": dev.Profile,
			"group":   dev.Grp,
			"kind":    dev.Kind,
			"tags":    dev.Tags,
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/set-tags", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Name string   `json:"name"`
			Tags []string `json:"tags"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		dev, err := fleet.SetTags(req.Name, req.Tags)
		if err != nil {
			return err
		}
		go pushNodeSync(context.Background(), fleet, bundleFn, dev.Name)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"name": dev.Name,
			"tags": dev.Tags,
		})
		return nil
	}))
}
