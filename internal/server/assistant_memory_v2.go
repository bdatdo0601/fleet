package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantMemoryV2Routes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/memory/extract", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Limit int `json:"limit"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			_ = readJSONBody(w, r, &req)
		}
		processed, err := eng.RunMemoryExtractor(r.Context(), req.Limit)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"processed": processed,
			"pending":   eng.Store().CountPendingMemoryExtractions(),
		})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/memory/extractions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		jobs, err := eng.Store().ListMemoryExtractions(r.URL.Query().Get("status"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"extractions": jobs,
			"pending":     eng.Store().CountPendingMemoryExtractions(),
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/memory/extractions/{id}/status", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			return &core.FleetError{Msg: "invalid extraction id", Status: http.StatusBadRequest}
		}
		var req struct {
			Status string `json:"status"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := eng.Store().SetMemoryExtractionStatus(id, req.Status); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "status": req.Status})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/memory/migrate-legacy", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		extracted, err := eng.RunLegacyMemoryCutover(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "extracted": extracted})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/compactions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rows, err := eng.Store().ListCompactions(r.URL.Query().Get("topic_id"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"compactions": rows})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/topics/{id}/compact", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		comp, err := eng.CompactTopicNow(r.Context(), r.PathValue("id"), assistant.CompactionOriginManual)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"compaction": comp})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/compactions/{id}/discard", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.Store().DiscardCompactionCandidate(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/recall", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		if strings.EqualFold(q.Get("mode"), "context") {
			anchorID, _ := strconv.ParseInt(q.Get("anchor_msg_id"), 10, 64)
			throughID, _ := strconv.ParseInt(q.Get("through_msg_id"), 10, 64)
			res, err := eng.Store().RecallContext(q.Get("topic_id"), "", anchorID, throughID, queryInt(r, "before"), queryInt(r, "after"))
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, res)
			return nil
		}
		throughID, _ := strconv.ParseInt(q.Get("through_msg_id"), 10, 64)
		includeArchived := q.Get("include_archived") != "0"
		res, err := eng.Store().RecallSearch(q.Get("q"), q.Get("channel"), q.Get("topic_id"), "", includeArchived, throughID, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
}
