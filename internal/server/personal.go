package server

import (
	"cmp"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func requirePersonalCaller(eng *assistant.Engine, c *registry.Device) error {
	if !core.IsPersonalDevice(c) {
		return &core.FleetError{Msg: "personal profile required; device is configured as work", Status: http.StatusForbidden}
	}
	if eng == nil {
		return &core.FleetError{Msg: "assistant is unavailable", Status: http.StatusServiceUnavailable}
	}
	return nil
}

func registerPersonalRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/fleet/mcp/tools", route(false, handleFleetMCPTools(eng)))
	mux.HandleFunc("POST /v1/fleet/mcp/call", route(false, handleFleetMCPCall(eng)))

	mux.HandleFunc("GET /v1/personal/vault/search", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if err := requirePersonalCaller(eng, c); err != nil {
			return err
		}
		q := r.URL.Query()
		res, err := eng.PersonalVaultSearch(r.Context(), cmp.Or(q.Get("q"), q.Get("query")), q.Get("vault"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("GET /v1/personal/vault/read", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if err := requirePersonalCaller(eng, c); err != nil {
			return err
		}
		q := r.URL.Query()
		res, err := eng.PersonalVaultRead(q.Get("vault"), q.Get("path"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/personal/vault/capture", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if err := requirePersonalCaller(eng, c); err != nil {
			return err
		}
		var req struct {
			Vault   string `json:"vault"`
			Path    string `json:"path"`
			Content string `json:"content"`
			Append  bool   `json:"append"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.PersonalVaultCapture(r.Context(), req.Vault, req.Path, req.Content, req.Append)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	registerPersonalLocationRoutes(mux, eng, route)
}

func registerPersonalLocationRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/personal/location", route(false, func(w http.ResponseWriter, _ *http.Request, c *registry.Device) error {
		if err := requirePersonalCaller(eng, c); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, eng.ResolveUserLocation(nil))
		return nil
	}))

	mux.HandleFunc("POST /v1/personal/location", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if err := requirePersonalCaller(eng, c); err != nil {
			return err
		}
		var req assistant.UserLocation
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.Device == "" && c != nil {
			req.Device = c.Name
		}
		req.Source = cmp.Or(strings.TrimSpace(req.Source), "personal_api")
		res, err := eng.SetUserLocation(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "resolved": res})
		return nil
	}))

	mux.HandleFunc("DELETE /v1/personal/location", route(false, func(w http.ResponseWriter, _ *http.Request, c *registry.Device) error {
		if err := requirePersonalCaller(eng, c); err != nil {
			return err
		}
		res, err := eng.ClearUserLocation()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "resolved": res})
		return nil
	}))
}

func handleFleetMCPTools(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if eng == nil {
			return &core.FleetError{Msg: "assistant is unavailable", Status: http.StatusServiceUnavailable}
		}
		var tags []string
		if c != nil {
			tags = c.Tags
		}
		list := eng.ListFleetMCPTools(r.Context(), tags, core.IsPersonalDevice(c))
		type toolDTO struct {
			FullName        string         `json:"full_name"`
			ServerName      string         `json:"server_name"`
			RemoteName      string         `json:"remote_name"`
			Description     string         `json:"description"`
			InputSchema     map[string]any `json:"input_schema,omitempty"`
			RequireApproval bool           `json:"require_approval"`
		}
		out := make([]toolDTO, 0, len(list))
		for _, t := range list {
			out = append(out, toolDTO{
				FullName:        t.FullName,
				ServerName:      t.ServerName,
				RemoteName:      t.RemoteName,
				Description:     t.Description,
				InputSchema:     t.InputSchema,
				RequireApproval: t.RequireApproval,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"tools": out})
		return nil
	}
}

func handleFleetMCPCall(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if eng == nil {
			return &core.FleetError{Msg: "assistant is unavailable", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Tool      string         `json:"tool"`
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		fullName := cmp.Or(req.Tool, req.Name)
		if fullName == "" {
			return &core.FleetError{Msg: "tool name is required", Status: http.StatusBadRequest}
		}
		callerName := ""
		var tags []string
		ctx := r.Context()
		if c != nil {
			callerName = c.Name
			tags = c.Tags
			ctx = assistant.WithFleetCaller(ctx, assistant.FleetCaller{
				Name:    c.Name,
				Group:   c.Grp,
				Kind:    c.Kind,
				Profile: c.Profile,
				Tags:    c.Tags,
			})
		}
		res, err := eng.CallFleetMCPTool(ctx, callerName, tags, core.IsPersonalDevice(c), fullName, req.Arguments)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": res})
		return nil
	}
}
