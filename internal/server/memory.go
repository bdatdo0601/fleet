package server

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func queryBool(r *http.Request, key string) bool {
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	return v == "1" || v == "true" || v == "yes"
}

func queryInt(r *http.Request, key string) int {
	n, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get(key)))
	if err != nil {
		return 0
	}
	return n
}

func splitNonEmptyCSV(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func isForbiddenManagedMemoryScope(c *registry.Device, rawScope string) bool {
	if core.IsAdmin(c) {
		return false
	}
	norm, err := memory.NormalizeScope(strings.TrimSpace(rawScope))
	if err != nil {
		return false
	}
	if norm == "assistant" || strings.HasPrefix(norm, "channel:") {
		return true
	}
	if dev, ok := strings.CutPrefix(norm, "device:"); ok {
		return c == nil || !strings.EqualFold(dev, strings.TrimSpace(c.Name))
	}
	return false
}

func checkManagedMemoryScope(c *registry.Device, rawScope string) error {
	if isForbiddenManagedMemoryScope(c, rawScope) {
		return &memory.MemoryError{Msg: "only admin devices can access restricted memory scopes", Status: http.StatusForbidden}
	}
	return nil
}

func isManagedAssistantScope(c *registry.Device, rawScope string) bool {
	return isForbiddenManagedMemoryScope(c, rawScope)
}

func checkManagedAssistantScope(c *registry.Device, rawScope string) error {
	return checkManagedMemoryScope(c, rawScope)
}

func registerMemoryRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/memory", route(false, handleMemorySearch(fleet)))
	mux.HandleFunc("GET /v1/memory/context", route(false, handleMemoryContext(fleet)))
	mux.HandleFunc("GET /v1/memory/item", route(false, handleMemoryGetItem(fleet)))
	mux.HandleFunc("POST /v1/memory", route(false, handleMemoryUpsert(fleet)))
	mux.HandleFunc("DELETE /v1/memory/item", route(false, handleMemoryDelete(fleet)))
	mux.HandleFunc("POST /v1/memory/sync", route(false, handleMemorySync(fleet)))
	mux.HandleFunc("GET /v1/memory/scopes", route(false, func(w http.ResponseWriter, _ *http.Request, c *registry.Device) error {
		scopes, err := fleet.Memory.ListScopes()
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			filtered := make([]string, 0, len(scopes))
			for _, sc := range scopes {
				if isManagedAssistantScope(c, sc) {
					continue
				}
				filtered = append(filtered, sc)
			}
			scopes = filtered
		}
		writeJSON(w, http.StatusOK, map[string]any{"scopes": scopes})
		return nil
	}))

	registerMemoryHistoryRoutes(mux, fleet, route)
	registerMemoryReflectorRoutes(mux, fleet, route)
	registerMemoryEmbedRoutes(mux, fleet, route)
	registerMemoryV2Routes(mux, fleet, route)
}

func handleMemorySearch(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if err := checkManagedAssistantScope(c, q.Get("scope")); err != nil {
			return err
		}
		scopes := splitNonEmptyCSV(q.Get("scopes"))
		for _, sc := range scopes {
			if err := checkManagedAssistantScope(c, sc); err != nil {
				return err
			}
		}
		items, err := fleet.Memory.Search(memory.SearchFilter{
			Query:             q.Get("q"),
			Scope:             q.Get("scope"),
			Scopes:            scopes,
			Kind:              q.Get("kind"),
			Status:            q.Get("status"),
			PinnedOnly:        queryBool(r, "pinned"),
			IncludeDormant:    queryBool(r, "include_dormant"),
			IncludeArchived:   queryBool(r, "include_archived"),
			IncludeSuppressed: queryBool(r, "include_suppressed"),
			IncludeGraphHops:  queryBool(r, "graph_hops") || strings.TrimSpace(q.Get("q")) != "",
			MaxHops:           queryInt(r, "max_hops"),
			Limit:             queryInt(r, "limit"),
		})
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			filtered := make([]memory.Item, 0, len(items))
			for _, it := range items {
				if isManagedAssistantScope(c, it.Scope) {
					continue
				}
				filtered = append(filtered, it)
			}
			items = filtered
		}
		writeJSON(w, http.StatusOK, map[string]any{"memories": items})
		return nil
	}
}

func handleMemoryContext(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if strings.EqualFold(strings.TrimSpace(q.Get("mode")), "assistant") {
			if !core.IsAdmin(c) {
				return &memory.MemoryError{Msg: "only admin devices can read assistant memory context", Status: http.StatusForbidden}
			}
			ctxRes, err := fleet.Memory.RenderAssistantContext(q.Get("channel"))
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, ctxRes)
			return nil
		}
		dev := cmp.Or(q.Get("device"), c.Name)
		if !core.IsAdmin(c) {
			dev = c.Name
		}
		ctxRes, err := fleet.Memory.RenderContext(q.Get("repo"), dev)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, ctxRes)
		return nil
	}
}

func handleMemoryGetItem(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if err := checkManagedAssistantScope(c, q.Get("scope")); err != nil {
			return err
		}
		detail, err := fleet.Memory.Get(q.Get("scope"), q.Get("key"), queryBool(r, "history"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, detail)
		return nil
	}
}

func handleMemoryUpsert(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req memory.UpsertParams
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := checkManagedMemoryScope(c, req.Scope); err != nil {
			return err
		}
		req.Device = cmp.Or(req.Device, c.Name)
		if !core.IsAdmin(c) {
			req.Device = c.Name
		}
		res, err := fleet.Memory.Upsert(req)
		if err != nil {
			return err
		}
		if (res.Action == "created" || res.Action == "updated") && fleet.Embedder != nil {
			fleet.Embedder.Notify()
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}
}

func handleMemorySync(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Items []memory.UpsertParams `json:"items"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		for _, it := range req.Items {
			if err := checkManagedMemoryScope(c, it.Scope); err != nil {
				return err
			}
		}
		res, err := fleet.Memory.SyncBatch(c.Name, req.Items)
		if err != nil {
			return err
		}
		if (res.Created > 0 || res.Updated > 0) && fleet.Embedder != nil {
			fleet.Embedder.Notify()
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}
}

func handleMemoryDelete(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		scope := q.Get("scope")
		key := q.Get("key")
		hard := queryBool(r, "hard")
		harness := q.Get("harness")
		sessionID := q.Get("session_id")
		reason := q.Get("reason")
		if scope == "" && key == "" && r.ContentLength != 0 {
			var body struct {
				Scope     string `json:"scope"`
				Key       string `json:"key"`
				Hard      bool   `json:"hard"`
				Harness   string `json:"harness"`
				SessionID string `json:"session_id"`
				Reason    string `json:"reason"`
			}
			if err := readJSONBody(w, r, &body); err != nil {
				return err
			}
			scope, key, hard = body.Scope, body.Key, body.Hard
			harness, sessionID, reason = body.Harness, body.SessionID, body.Reason
		}
		if err := checkManagedMemoryScope(c, scope); err != nil {
			return err
		}
		if hard && !core.IsAdmin(c) {
			return &memory.MemoryError{Msg: "only admin devices can hard-delete memories", Status: http.StatusForbidden}
		}
		if err := fleet.Memory.Delete(scope, key, hard, c.Name, harness, sessionID, reason); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

func registerMemoryHistoryRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	historyHandler := func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if err := checkManagedAssistantScope(c, q.Get("scope")); err != nil {
			return err
		}
		revs, err := fleet.Memory.History(q.Get("scope"), q.Get("key"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			filtered := make([]memory.Revision, 0, len(revs))
			for _, rv := range revs {
				if isManagedAssistantScope(c, rv.Scope) {
					continue
				}
				filtered = append(filtered, rv)
			}
			revs = filtered
		}
		writeJSON(w, http.StatusOK, map[string]any{"revisions": revs})
		return nil
	}
	mux.HandleFunc("GET /v1/memory/history", route(false, historyHandler))
	mux.HandleFunc("GET /v1/memory/activity", route(false, historyHandler))

	mux.HandleFunc("POST /v1/memory/revert", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Scope    string `json:"scope"`
			Key      string `json:"key"`
			Revision int    `json:"revision"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := checkManagedMemoryScope(c, req.Scope); err != nil {
			return err
		}
		item, err := fleet.Memory.Revert(req.Scope, req.Key, req.Revision, c.Name)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"memory": item})
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/pin", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Scope  string `json:"scope"`
			Key    string `json:"key"`
			Pinned bool   `json:"pinned"`
			Reason string `json:"reason"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := checkManagedAssistantScope(c, req.Scope); err != nil {
			return err
		}
		item, err := fleet.Memory.SetPinned(req.Scope, req.Key, req.Pinned, c.Name, req.Reason)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"memory": item})
		return nil
	}))
}

func handleMemoryServiceConfig[Cfg any, St any](
	available func() bool,
	unavailableMsg string,
	disable func() (St, error),
	configure func(context.Context, Cfg, bool) (St, error),
) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if !available() {
			return &memory.MemoryError{Msg: unavailableMsg, Status: http.StatusServiceUnavailable}
		}
		var raw json.RawMessage
		if err := readJSONBody(w, r, &raw); err != nil {
			return err
		}
		var meta struct {
			Disable bool  `json:"disable"`
			Test    *bool `json:"test"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil {
			return &core.FleetError{Msg: "invalid JSON", Status: http.StatusBadRequest}
		}
		if meta.Disable {
			st, err := disable()
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, st)
			return nil
		}
		var cfg Cfg
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return &core.FleetError{Msg: "invalid JSON", Status: http.StatusBadRequest}
		}
		st, err := configure(r.Context(), cfg, optBoolDefaultTrue(meta.Test))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, st)
		return nil
	}
}

func registerMemoryReflectorRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/memory/reflector", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var st memory.ReflectorStatus
		if fleet.Reflector != nil {
			st = fleet.Reflector.Status(r.Context())
		}
		writeJSON(w, http.StatusOK, st)
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/reflector", route(true, handleMemoryServiceConfig(
		func() bool { return fleet.Reflector != nil },
		"memory reflector unavailable",
		func() (memory.ReflectorStatus, error) { return fleet.Reflector.Disable() },
		func(ctx context.Context, cfg memory.ReflectorConfig, test bool) (memory.ReflectorStatus, error) {
			return fleet.Reflector.Configure(ctx, cfg, test)
		},
	)))

	mux.HandleFunc("POST /v1/memory/reflect", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if fleet.Reflector == nil {
			return &memory.MemoryError{Msg: "memory reflector unavailable", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Scope string `json:"scope"`
			Force *bool  `json:"force"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		if !core.IsAdmin(c) {
			if strings.TrimSpace(req.Scope) == "" {
				return &memory.MemoryError{Msg: "managed devices must specify an allowed scope to reflect", Status: http.StatusForbidden}
			}
			if err := checkManagedMemoryScope(c, req.Scope); err != nil {
				return err
			}
		}
		force := true
		if req.Force != nil {
			force = *req.Force
		}
		reps, err := fleet.Reflector.ReflectPending(r.Context(), req.Scope, force)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"reports": reps,
			"status":  fleet.Reflector.Status(r.Context()),
		})
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/observe", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Limit int `json:"limit"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			_ = readJSONBody(w, r, &req)
		}
		observed, err := fleet.ObserveRecentCodingSessions(r.Context(), req.Limit)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"observed": observed})
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/decay", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		rep, err := fleet.Memory.RunDecaySweep(time.Now().UTC())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, rep)
		return nil
	}))

	mux.HandleFunc("GET /v1/memory/decay/config", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		cfg, err := fleet.Memory.GetDecayConfig()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, cfg)
		return nil
	}))

	mux.HandleFunc("PUT /v1/memory/decay/config", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var cfg memory.DecayConfig
		if err := readJSONBody(w, r, &cfg); err != nil {
			return err
		}
		saved, err := fleet.Memory.SetDecayConfig(cfg)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, saved)
		return nil
	}))
}

func registerMemoryEmbedRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/memory/embed", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		var st memory.EmbedStatus
		if fleet.Embedder != nil {
			st = fleet.Embedder.Status()
		}
		writeJSON(w, http.StatusOK, st)
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/embed", route(true, handleMemoryServiceConfig(
		func() bool { return fleet.Embedder != nil },
		"memory embedder unavailable",
		func() (memory.EmbedStatus, error) { return fleet.Embedder.Disable() },
		func(ctx context.Context, cfg memory.EmbedConfig, test bool) (memory.EmbedStatus, error) {
			return fleet.Embedder.Configure(ctx, cfg, test)
		},
	)))

	mux.HandleFunc("POST /v1/memory/embed/backfill", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet.Embedder == nil {
			return &memory.MemoryError{Msg: "memory embedder unavailable", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Limit int `json:"limit"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		embedded, err := fleet.Embedder.BackfillNow(r.Context(), req.Limit)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"embedded": embedded,
			"status":   fleet.Embedder.Status(),
		})
		return nil
	}))
}
