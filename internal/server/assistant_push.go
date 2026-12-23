package server

import (
	"cmp"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantPushRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/push/vapid-public-key", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		pub, err := eng.EnsureVAPIDPublicKey()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]string{"public_key": pub})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/push/subscriptions", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		pub, err := eng.EnsureVAPIDPublicKey()
		if err != nil {
			return err
		}
		subs, err := eng.ListPushSubscriptions()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":          eng.Config().Notifications.Enabled,
			"vapid_public_key": pub,
			"subscriptions":    subs,
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/push/subscriptions", route(true, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			Endpoint string `json:"endpoint"`
			Keys     struct {
				P256DH string `json:"p256dh"`
				Auth   string `json:"auth"`
			} `json:"keys"`
			P256DH string `json:"p256dh"`
			Auth   string `json:"auth"`
			Label  string `json:"label"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		p256dh := cmp.Or(strings.TrimSpace(req.Keys.P256DH), strings.TrimSpace(req.P256DH))
		auth := cmp.Or(strings.TrimSpace(req.Keys.Auth), strings.TrimSpace(req.Auth))
		deviceName := ""
		if caller != nil {
			deviceName = caller.Name
		}
		sub, err := eng.RegisterPushSubscription(req.Endpoint, p256dh, auth, req.Label, r.UserAgent(), deviceName)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, map[string]any{"subscription": sub})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/push/subscriptions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		endpoint := strings.TrimSpace(r.URL.Query().Get("endpoint"))
		if endpoint == "" && r.ContentLength != 0 {
			var req struct {
				Endpoint string `json:"endpoint"`
			}
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
			endpoint = strings.TrimSpace(req.Endpoint)
		}
		if endpoint == "" {
			return &core.FleetError{Msg: "endpoint is required", Status: http.StatusBadRequest}
		}
		if err := eng.DeletePushSubscriptionByEndpoint(endpoint); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/push/subscriptions/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.DeletePushSubscriptionByID(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
}
