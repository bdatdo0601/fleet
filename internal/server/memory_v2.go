package server

import (
	"cmp"
	"net/http"
	"strconv"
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
	mux.HandleFunc("POST /v1/memory/unsuppress", route(false, handleMemorySuppress(fleet, false)))
	mux.HandleFunc("POST /v1/memory/bulk", route(false, handleMemoryBulk(fleet)))
	mux.HandleFunc("GET /v1/memory/evidence", route(false, handleMemoryListEvidence(fleet)))
	mux.HandleFunc("POST /v1/memory/evidence", route(false, handleMemoryAddEvidence(fleet)))
	mux.HandleFunc("GET /v1/memory/graph", route(false, handleMemoryGraph(fleet)))
	mux.HandleFunc("POST /v1/memory/edges", route(false, handleMemoryAddEdge(fleet)))
	mux.HandleFunc("DELETE /v1/memory/edges/{id}", route(true, handleMemoryDeleteEdge(fleet)))
	mux.HandleFunc("POST /v1/memory/contradictions/{id}/resolve", route(true, handleMemoryResolveContradiction(fleet)))
	mux.HandleFunc("POST /v1/memory/feedback", route(false, handleMemoryFeedback(fleet)))
	mux.HandleFunc("GET /v1/memory/observations", route(false, handleMemoryListObservations(fleet)))
	mux.HandleFunc("POST /v1/memory/observations", route(false, handleMemoryAddObservation(fleet)))
	mux.HandleFunc("GET /v1/memory/jobs", route(true, handleMemoryListJobs(fleet)))
	mux.HandleFunc("POST /v1/memory/jobs/retry", route(true, handleMemoryRetryJobs(fleet)))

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
		if err := checkManagedMemoryScope(c, req.Scope); err != nil {
			return err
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
		for _, it := range req.Items {
			if err := checkManagedMemoryScope(c, it.Scope); err != nil {
				return err
			}
		}
		if strings.TrimSpace(req.TargetScope) != "" {
			if err := checkManagedMemoryScope(c, req.TargetScope); err != nil {
				return err
			}
		}
		res, err := fleet.Memory.BulkAction(req.Items, req.Action, req.TargetScope, req.Reason, cmp.Or(c.Name, "human"))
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
		if err := checkManagedMemoryScope(c, q.Get("scope")); err != nil {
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
		if err := checkManagedMemoryScope(c, req.Scope); err != nil {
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

func handleMemoryGraph(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if err := checkManagedMemoryScope(c, q.Get("scope")); err != nil {
			return err
		}
		if err := checkManagedMemoryScope(c, q.Get("center_scope")); err != nil {
			return err
		}
		sub, err := fleet.Memory.GetSubgraph(memory.GraphFilter{
			Scope:          q.Get("scope"),
			Kind:           q.Get("kind"),
			Rel:            q.Get("rel"),
			IncludeDormant: queryBool(r, "include_dormant") || q.Get("include_dormant") == "",
			CenterScope:    q.Get("center_scope"),
			CenterKey:      q.Get("center_key"),
			MaxHops:        queryInt(r, "max_hops"),
			Limit:          queryInt(r, "limit"),
		})
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			nodes := make([]memory.Item, 0, len(sub.Nodes))
			for _, n := range sub.Nodes {
				if !isForbiddenManagedMemoryScope(c, n.Scope) {
					nodes = append(nodes, n)
				}
			}
			edges := make([]memory.EdgeView, 0, len(sub.Edges))
			for _, e := range sub.Edges {
				if !isForbiddenManagedMemoryScope(c, e.SrcScope) && !isForbiddenManagedMemoryScope(c, e.DstScope) {
					edges = append(edges, e)
				}
			}
			sub.Nodes = nodes
			sub.Edges = edges
		}
		writeJSON(w, http.StatusOK, sub)
		return nil
	}
}

func handleMemoryAddEdge(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			SrcScope  string  `json:"src_scope"`
			SrcKey    string  `json:"src_key"`
			Rel       string  `json:"rel"`
			DstScope  string  `json:"dst_scope"`
			DstKey    string  `json:"dst_key"`
			Weight    float64 `json:"weight"`
			Reason    string  `json:"reason"`
			SessionID string  `json:"session_id"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := checkManagedMemoryScope(c, req.SrcScope); err != nil {
			return err
		}
		if err := checkManagedMemoryScope(c, req.DstScope); err != nil {
			return err
		}
		ev, err := fleet.Memory.AddEdge(req.SrcScope, req.SrcKey, req.Rel, req.DstScope, req.DstKey, req.Weight, req.Reason, cmp.Or(c.Name, "fleet"), req.SessionID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"edge": ev})
		return nil
	}
}

func handleMemoryDeleteEdge(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			return &memory.MemoryError{Msg: "invalid edge id", Status: http.StatusBadRequest}
		}
		if err := fleet.Memory.DeleteEdge(id); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

func handleMemoryResolveContradiction(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			return &memory.MemoryError{Msg: "invalid contradiction edge id", Status: http.StatusBadRequest}
		}
		var req struct {
			Resolution string `json:"resolution"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := fleet.Memory.ResolveContradiction(id, req.Resolution, cmp.Or(c.Name, "human")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

func handleMemoryFeedback(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req memory.UsageParams
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := checkManagedMemoryScope(c, req.Scope); err != nil {
			return err
		}
		item, err := fleet.Memory.RecordUsage(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"memory": item})
		return nil
	}
}

func handleMemoryListObservations(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if err := checkManagedMemoryScope(c, q.Get("scope")); err != nil {
			return err
		}
		scopes := splitNonEmptyCSV(q.Get("scopes"))
		for _, sc := range scopes {
			if err := checkManagedMemoryScope(c, sc); err != nil {
				return err
			}
		}
		var unrefPtr *bool
		if raw := strings.TrimSpace(q.Get("unreflected")); raw != "" {
			v := queryBool(r, "unreflected")
			unrefPtr = &v
		}
		obs, err := fleet.Memory.ListObservations(memory.ObservationFilter{
			Scope:       q.Get("scope"),
			Scopes:      scopes,
			SourceKind:  q.Get("source_kind"),
			SourceID:    q.Get("source_id"),
			Unreflected: unrefPtr,
			Query:       q.Get("q"),
			Limit:       queryInt(r, "limit"),
		})
		if err != nil {
			return err
		}
		scopeStats, _ := fleet.Memory.UnreflectedScopes()
		if !core.IsAdmin(c) {
			filteredObs := make([]memory.Observation, 0, len(obs))
			for _, o := range obs {
				if !isForbiddenManagedMemoryScope(c, o.Scope) {
					filteredObs = append(filteredObs, o)
				}
			}
			obs = filteredObs
			filteredStats := make([]memory.ScopeObservationStats, 0, len(scopeStats))
			for _, st := range scopeStats {
				if !isForbiddenManagedMemoryScope(c, st.Scope) {
					filteredStats = append(filteredStats, st)
				}
			}
			scopeStats = filteredStats
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"observations": obs,
			"unreflected":  scopeStats,
		})
		return nil
	}
}

func handleMemoryAddObservation(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req memory.ObservationParams
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := checkManagedMemoryScope(c, req.Scope); err != nil {
			return err
		}
		obs, inserted, err := fleet.Memory.AddObservation(req)
		if err != nil {
			return err
		}
		if inserted && fleet.Reflector != nil {
			fleet.Reflector.Notify()
		}
		writeJSON(w, http.StatusOK, map[string]any{"observation": obs, "inserted": inserted})
		return nil
	}
}

func handleMemoryListJobs(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		jobs, err := fleet.Memory.ListJobs(r.URL.Query().Get("status"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
		return nil
	}
}

func handleMemoryRetryJobs(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		n, err := fleet.Memory.RetryFailedJobs()
		if err != nil {
			return err
		}
		if n > 0 && fleet.Reflector != nil {
			fleet.Reflector.Notify()
		}
		writeJSON(w, http.StatusOK, map[string]any{"retried": n})
		return nil
	}
}
