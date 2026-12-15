package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantTriageAndRuleRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/digest/{id}/action", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Action        string `json:"action"`
			ChannelID     string `json:"channel_id"`
			Note          string `json:"note"`
			MessageID     int64  `json:"message_id"`
			Hours         *int   `json:"hours"`
			SnoozeHours   int    `json:"snooze_hours"`
			Scope         string `json:"scope"`
			WaitFor       string `json:"wait_for"`
			OnTimeout     string `json:"on_timeout"`
			ForceNewTopic bool   `json:"force_new_topic"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		hours := req.SnoozeHours
		if req.Hours != nil {
			hours = *req.Hours
		}
		res, err := eng.ExecuteDigestActionWithOptions(r.Context(), r.PathValue("id"), assistant.DigestActionOptions{
			Action:        req.Action,
			ChannelID:     req.ChannelID,
			Note:          req.Note,
			MessageID:     req.MessageID,
			Hours:         hours,
			Scope:         req.Scope,
			WaitFor:       req.WaitFor,
			OnTimeout:     req.OnTimeout,
			ForceNewTopic: req.ForceNewTopic,
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/events/rules/test", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			MatchQuery string `json:"match_query"`
			Limit      int    `json:"limit"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.TestIngressRule(req.MatchQuery, req.Limit)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/triage/run", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Mode string `json:"mode"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		st := eng.RunTriageSweep(r.Context(), time.Now(), assistant.TriageSweepOptions{
			Mode:  req.Mode,
			Force: true,
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/triage/status", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, eng.GetTriageStatus())
		return nil
	}))
	registerAssistantBriefingRoutes(mux, eng, route)
	mux.HandleFunc("GET /v1/assistant/stream-prefs", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		content, err := eng.GetStreamPreferences()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"content": content})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/stream-prefs", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Content string `json:"content"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		saved, err := eng.SaveStreamPreferences(req.Content)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "content": saved})
		return nil
	}))
	registerAssistantEventTraceRoutes(mux, eng, route)
}

func registerAssistantBriefingRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/briefing", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		board, err := eng.GetLiveBriefingBoard(time.Now().UTC())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, board)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/briefing/clear", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Scope    string `json:"scope"`
			GroupKey string `json:"group_key"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		cleared, board, err := eng.ClearLiveBriefingBoard(req.Scope, req.GroupKey)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": cleared, "board": board})
		return nil
	}))
}

func registerAssistantEventTraceRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/events/decisions", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var ids []int64
		for part := range strings.SplitSeq(r.URL.Query().Get("raw_event_ids"), ",") {
			if n, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && n > 0 {
				ids = append(ids, n)
			}
		}
		decs, err := eng.LatestEventDecisionsByRawIDs(ids)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"decisions": decs})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/events/{id}/trace", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || id <= 0 {
			return &core.FleetError{Msg: "invalid event id", Status: http.StatusBadRequest}
		}
		rep, err := eng.TraceRawEvent(id)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, rep)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/digest/{id}/trace", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rep, err := eng.TraceDigest(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, rep)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/approvals/{id}/trace", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rep, err := eng.TraceApproval(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, rep)
		return nil
	}))
}
