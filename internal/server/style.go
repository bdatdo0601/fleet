package server

import (
	"net/http"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/styleguide"
)

func styleGuidePayload(content string) map[string]any {
	return map[string]any{
		"path":    styleguide.VaultRelPath,
		"content": content,
		"sha256":  styleguide.SHA256Hex(content),
		"bytes":   len(content),
	}
}

func registerStyleRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/style-guide", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		if fleet.Assistant == nil {
			return &core.FleetError{Msg: "assistant vault unavailable", Status: http.StatusServiceUnavailable}
		}
		v, err := fleet.Assistant.Vault()
		if err != nil {
			return err
		}
		content, err := v.ReadFile(styleguide.VaultRelPath)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, styleGuidePayload(content))
		return nil
	}))

	mux.HandleFunc("PUT /v1/style-guide", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet.Assistant == nil {
			return &core.FleetError{Msg: "assistant vault unavailable", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Content string `json:"content"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		norm, err := styleguide.Normalize(req.Content)
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		v, err := fleet.Assistant.Vault()
		if err != nil {
			return err
		}
		if _, err := v.WriteFile(styleguide.VaultRelPath, norm); err != nil {
			return err
		}
		v.MaybeGitCommit(fleet.Assistant.Config().GitAutoCommit, "style: update "+styleguide.VaultRelPath)
		writeJSON(w, http.StatusOK, styleGuidePayload(norm))
		return nil
	}))
}
