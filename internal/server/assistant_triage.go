package server

import (
	"net/http"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantTriageAndRuleRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/digest/{id}/action", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Action      string `json:"action"`
			ChannelID   string `json:"channel_id"`
			Note        string `json:"note"`
			MessageID   int64  `json:"message_id"`
			SnoozeHours int    `json:"snooze_hours"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.ExecuteDigestAction(r.Context(), r.PathValue("id"), req.Action, req.ChannelID, req.Note, req.MessageID, req.SnoozeHours)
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
}
