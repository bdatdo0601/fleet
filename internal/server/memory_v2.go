package server

import (
	"cmp"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerMemoryV2Routes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/memory/suppress", route(false, handleMemorySuppress(fleet, true)))
	mux.HandleFunc("POST /v1/memory/unsuppress", route(true, handleMemorySuppress(fleet, false)))
	mux.HandleFunc("POST /v1/memory/bulk", route(true, handleMemoryBulk(fleet)))
	mux.HandleFunc("GET /v1/memory/evidence", route(false, handleMemoryListEvidence(fleet)))
	mux.HandleFunc("POST /v1/memory/evidence", route(false, handleMemoryAddEvidence(fleet)))
	mux.HandleFunc("GET /v1/memory/policy", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		pol, err := fleet.Memory.GetPolicy()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, pol)
		return nil
	}))
	mux.HandleFunc("PUT /v1/memory/policy", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req memory.Policy
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		pol, err := fleet.Memory.SetPolicy(req.Enabled, req.AgentReadEnabled)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, pol)
		return nil
	}))
}

func handleMemorySuppress(fleet *core.Fleet, suppress bool) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Scope            string `json:"scope"`
			Key              string `json:"key"`
			ExpectedRevision *int   `json:"expected_revision"`
			Reason           string `json:"reason"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			if err := checkManagedMemoryScope(c, req.Scope, false); err != nil {
				return err
			}
			if detail, gErr := fleet.Memory.Get(req.Scope, req.Key, false); gErr == nil && detail.Item.IsProtectedFromUntrusted() {
				return &memory.MemoryError{Msg: "only admin devices can suppress locked, human-authored, or tier=always memories", Status: http.StatusForbidden}
			}
		}
		actor := cmp.Or(c.Name, "human")
		var (
			item memory.Item
			err  error
		)
		if suppress {
			item, err = fleet.Memory.Suppress(req.Scope, req.Key, req.ExpectedRevision, req.Reason, actor)
		} else {
			item, err = fleet.Memory.Unsuppress(req.Scope, req.Key, req.ExpectedRevision, req.Reason, actor)
		}
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"memory": item})
		return nil
	}
}

func handleMemoryBulk(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Items       []memory.ScopeKey `json:"items"`
			Action      string            `json:"action"`
			TargetScope string            `json:"target_scope"`
			Reason      string            `json:"reason"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := fleet.Memory.BulkAction(req.Items, req.Action, req.TargetScope, req.Reason, cmp.Or(c.Name, "admin"))
		if err != nil {
			return err
		}
		if res.Succeeded > 0 && strings.EqualFold(strings.TrimSpace(req.Action), "move_scope") && fleet.Embedder != nil {
			fleet.Embedder.Notify()
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}
}

func handleMemoryListEvidence(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if err := checkManagedMemoryScope(c, q.Get("scope"), true); err != nil {
			return err
		}
		ev, err := fleet.Memory.ListEvidence(q.Get("scope"), q.Get("key"), queryInt(r, "revision"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"evidence": ev})
		return nil
	}
}

func handleMemoryAddEvidence(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Scope string `json:"scope"`
			Key   string `json:"key"`
			memory.AddEvidenceParams
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := checkManagedMemoryScope(c, req.Scope, false); err != nil {
			return err
		}
		ev, err := fleet.Memory.AddEvidence(req.Scope, req.Key, req.AddEvidenceParams)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"evidence": ev})
		return nil
	}
}
