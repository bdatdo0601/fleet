package server

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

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

func checkManagedMemoryScope(c *registry.Device, rawScope string, allowGlobal bool) error {
	if core.IsAdmin(c) {
		return nil
	}
	trimmed := strings.TrimSpace(rawScope)
	if trimmed == "" {
		return nil
	}
	norm, err := memory.NormalizeScope(trimmed)
	if err != nil {
		return err
	}
	if !allowGlobal && norm == "global" {
		return &memory.MemoryError{Msg: "only admin devices can modify global memories", Status: http.StatusForbidden}
	}
	if strings.HasPrefix(norm, "device:") && norm != "device:"+c.Name {
		return &memory.MemoryError{Msg: "cannot access another device's memory scope", Status: http.StatusForbidden}
	}
	return nil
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
				if strings.HasPrefix(sc, "device:") && sc != "device:"+c.Name {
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
	registerMemoryProposalRoutes(mux, fleet, route)
	registerMemoryCuratorRoutes(mux, fleet, route)
	registerMemoryEmbedRoutes(mux, fleet, route)
	registerMemoryV2Routes(mux, fleet, route)
}

func handleMemorySearch(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if err := checkManagedMemoryScope(c, q.Get("scope"), true); err != nil {
			return err
		}
		scopes := splitNonEmptyCSV(q.Get("scopes"))
		for _, sc := range scopes {
			if err := checkManagedMemoryScope(c, sc, true); err != nil {
				return err
			}
		}
		includeSuppressed := core.IsAdmin(c) && queryBool(r, "include_suppressed")
		if strings.EqualFold(strings.TrimSpace(q.Get("status")), "suppressed") && !core.IsAdmin(c) {
			writeJSON(w, http.StatusOK, map[string]any{"memories": []memory.Item{}})
			return nil
		}
		items, err := fleet.Memory.Search(memory.SearchFilter{
			Query:             q.Get("q"),
			Scope:             q.Get("scope"),
			Scopes:            scopes,
			Kind:              q.Get("kind"),
			Tier:              q.Get("tier"),
			Status:            q.Get("status"),
			IncludeArchived:   queryBool(r, "include_archived"),
			IncludeSuppressed: includeSuppressed,
			Limit:             queryInt(r, "limit"),
		})
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			filtered := make([]memory.Item, 0, len(items))
			for _, it := range items {
				if strings.HasPrefix(it.Scope, "device:") && it.Scope != "device:"+c.Name {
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
			ctxRes, err := fleet.Memory.RenderAssistantContext(q.Get("channel"))
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, ctxRes)
			return nil
		}
		dev := c.Name
		if core.IsAdmin(c) {
			dev = cmp.Or(q.Get("device"), c.Name)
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
		if err := checkManagedMemoryScope(c, q.Get("scope"), true); err != nil {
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
		if !core.IsAdmin(c) {
			if err := checkManagedMemoryScope(c, req.Scope, false); err != nil {
				return err
			}
			if strings.EqualFold(strings.TrimSpace(req.Tier), "always") {
				return &memory.MemoryError{Msg: "only admin devices can set tier=always", Status: http.StatusForbidden}
			}
			if req.Locked != nil {
				return &memory.MemoryError{Msg: "only admin devices can change memory lock state", Status: http.StatusForbidden}
			}
			if strings.EqualFold(strings.TrimSpace(req.Source), "human") {
				return &memory.MemoryError{Msg: "only admin devices can set source=human", Status: http.StatusForbidden}
			}
			req.Device = c.Name
			req.EnqueueCurate = nil
			req.GuardProtected = true
		} else {
			req.Device = cmp.Or(req.Device, c.Name)
		}
		res, err := fleet.Memory.Upsert(req)
		if err != nil {
			return err
		}
		if res.Queued && fleet.Curator != nil {
			fleet.Curator.Notify()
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
		if !core.IsAdmin(c) {
			for i := range req.Items {
				it := &req.Items[i]
				if err := checkManagedMemoryScope(c, it.Scope, true); err != nil {
					return err
				}
				if strings.TrimSpace(it.Scope) != "" {
					if norm, err := memory.NormalizeScope(it.Scope); err == nil && norm == "global" {
						it.Scope = "device:" + c.Name
					}
				}
				if strings.EqualFold(strings.TrimSpace(it.Tier), "always") {
					return &memory.MemoryError{Msg: "only admin devices can sync tier=always", Status: http.StatusForbidden}
				}
				if it.Locked != nil {
					return &memory.MemoryError{Msg: "only admin devices can set locked in sync", Status: http.StatusForbidden}
				}
				src := strings.ToLower(strings.TrimSpace(it.Source))
				switch src {
				case "", "claude_backup":
					it.Source = "claude_backup"
				case "codex_backup":
					it.Source = "codex_backup"
				default:
					return &memory.MemoryError{Msg: "managed sync only accepts claude_backup or codex_backup sources", Status: http.StatusForbidden}
				}
				it.Device = c.Name
				it.EnqueueCurate = nil
				it.GuardProtected = true
			}
		}
		res, err := fleet.Memory.SyncBatch(c.Name, req.Items)
		if err != nil {
			return err
		}
		if res.AnyQueued && fleet.Curator != nil {
			fleet.Curator.Notify()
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
		if !core.IsAdmin(c) {
			if hard {
				return &memory.MemoryError{Msg: "only admin devices can hard-delete memories", Status: http.StatusForbidden}
			}
			if err := checkManagedMemoryScope(c, scope, false); err != nil {
				return err
			}
			if detail, gErr := fleet.Memory.Get(scope, key, false); gErr == nil && detail.Item.IsProtectedFromUntrusted() {
				return &memory.MemoryError{Msg: "only admin devices can delete locked, human-authored, or tier=always memories", Status: http.StatusForbidden}
			}
		}
		if err := fleet.Memory.Delete(scope, key, hard, c.Name, harness, sessionID, reason); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

func parseProposalDecision(raw string) (bool, error) {
	dec := strings.ToLower(strings.TrimSpace(raw))
	switch dec {
	case "approve", "approved":
		return true, nil
	case "reject", "rejected":
		return false, nil
	default:
		return false, &memory.MemoryError{Msg: "decision must be approve or reject", Status: http.StatusBadRequest}
	}
}

func registerMemoryHistoryRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/memory/history", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		if err := checkManagedMemoryScope(c, q.Get("scope"), true); err != nil {
			return err
		}
		revs, err := fleet.Memory.History(q.Get("scope"), q.Get("key"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			filtered := make([]memory.Revision, 0, len(revs))
			for _, rv := range revs {
				if strings.HasPrefix(rv.Scope, "device:") && rv.Scope != "device:"+c.Name {
					continue
				}
				filtered = append(filtered, rv)
			}
			revs = filtered
		}
		writeJSON(w, http.StatusOK, map[string]any{"revisions": revs})
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/revert", route(true, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Scope    string `json:"scope"`
			Key      string `json:"key"`
			Revision int    `json:"revision"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		item, err := fleet.Memory.Revert(req.Scope, req.Key, req.Revision, c.Name)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"memory": item})
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/promote", route(true, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			FromScope string `json:"from_scope"`
			FromKey   string `json:"from_key"`
			ToScope   string `json:"to_scope"`
			ToKey     string `json:"to_key"`
			Tier      string `json:"tier"`
			Summary   string `json:"summary"`
			Lock      bool   `json:"lock"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		item, err := fleet.Memory.Promote(req.FromScope, req.FromKey, req.ToScope, req.ToKey, req.Tier, req.Summary, c.Name, req.Lock)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"memory": item})
		return nil
	}))
}

func proposalVisibleToCaller(fleet *core.Fleet, c *registry.Device, prop memory.Proposal) bool {
	if core.IsAdmin(c) {
		return true
	}
	if strings.HasPrefix(prop.TargetScope, "device:") && prop.TargetScope != "device:"+c.Name {
		return false
	}
	if prop.SourceMemoryID > 0 {
		if src, err := fleet.Memory.GetByID(prop.SourceMemoryID); err == nil && src != nil {
			if strings.HasPrefix(src.Scope, "device:") && src.Scope != "device:"+c.Name {
				return false
			}
		}
	}
	return true
}

func registerMemoryProposalRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/memory/proposals", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if idStr := strings.TrimSpace(r.URL.Query().Get("id")); idStr != "" {
			id, err := strconv.ParseInt(idStr, 10, 64)
			if err != nil || id <= 0 {
				return &memory.MemoryError{Msg: "invalid proposal id", Status: http.StatusBadRequest}
			}
			prop, err := fleet.Memory.GetProposal(id)
			if err != nil {
				return err
			}
			if !proposalVisibleToCaller(fleet, c, prop) {
				return &memory.MemoryError{Msg: "cannot access another device's memory proposal", Status: http.StatusForbidden}
			}
			writeJSON(w, http.StatusOK, map[string]any{"proposal": prop})
			return nil
		}
		q := r.URL.Query()
		props, err := fleet.Memory.ListProposals(q.Get("status"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			filtered := make([]memory.Proposal, 0, len(props))
			for _, prop := range props {
				if proposalVisibleToCaller(fleet, c, prop) {
					filtered = append(filtered, prop)
				}
			}
			props = filtered
		}
		writeJSON(w, http.StatusOK, map[string]any{"proposals": props})
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/proposals/resolve", route(true, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			ID       int64  `json:"id"`
			Decision string `json:"decision"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		approve, err := parseProposalDecision(req.Decision)
		if err != nil {
			return err
		}
		prop, item, err := fleet.Memory.ResolveProposal(req.ID, approve, c.Name)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"proposal": prop, "memory": item})
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/proposals/batch", route(true, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			IDs        []int64 `json:"ids"`
			AllPending bool    `json:"all_pending"`
			Decision   string  `json:"decision"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		approve, err := parseProposalDecision(req.Decision)
		if err != nil {
			return err
		}
		ids := req.IDs
		if req.AllPending {
			pending, lErr := fleet.Memory.ListProposals("pending", 200)
			if lErr != nil {
				return lErr
			}
			ids = make([]int64, 0, len(pending))
			for _, p := range pending {
				ids = append(ids, p.ID)
			}
		} else if len(ids) == 0 {
			return &memory.MemoryError{Msg: "ids or all_pending is required", Status: http.StatusBadRequest}
		}

		type resolvedItem struct {
			Proposal memory.Proposal `json:"proposal"`
			Memory   *memory.Item    `json:"memory,omitempty"`
		}
		resolved := make([]resolvedItem, 0, len(ids))
		for _, id := range ids {
			prop, item, rErr := fleet.Memory.ResolveProposal(id, approve, c.Name)
			if rErr != nil {
				return rErr
			}
			resolved = append(resolved, resolvedItem{Proposal: prop, Memory: item})
		}
		writeJSON(w, http.StatusOK, map[string]any{"resolved": resolved, "count": len(resolved)})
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

func registerMemoryCuratorRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/memory/curator", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		var st memory.CuratorStatus
		if fleet.Curator != nil {
			st = fleet.Curator.Status()
		}
		writeJSON(w, http.StatusOK, st)
		return nil
	}))

	mux.HandleFunc("POST /v1/memory/curator", route(true, handleMemoryServiceConfig(
		func() bool { return fleet.Curator != nil },
		"memory curator unavailable",
		func() (memory.CuratorStatus, error) { return fleet.Curator.Disable() },
		func(ctx context.Context, cfg memory.CuratorConfig, test bool) (memory.CuratorStatus, error) {
			return fleet.Curator.Configure(ctx, cfg, test)
		},
	)))

	mux.HandleFunc("POST /v1/memory/curator/run", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet.Curator == nil {
			return &memory.MemoryError{Msg: "memory curator unavailable", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Limit      int  `json:"limit"`
			DryRun     bool `json:"dry_run"`
			IncludeAll bool `json:"include_all"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		reps, err := fleet.Curator.RunPending(r.Context(), req.Limit, req.DryRun, req.IncludeAll)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"reports": reps,
			"status":  fleet.Curator.Status(),
		})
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
