package server

import (
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantHITLRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/channels/{id}/auth-grant", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			TopicID string `json:"topic_id"`
			Domain  string `json:"domain"`
			Mode    string `json:"mode"`
			Purpose string `json:"purpose"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		grant, err := eng.GrantAuth(r.PathValue("id"), req.TopicID, req.Domain, req.Mode, req.Purpose, "", "web")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "grant": grant})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/channels/{id}/auth-grant", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.RevokeAuthGrant(r.PathValue("id"), r.URL.Query().Get("topic_id"), r.URL.Query().Get("domain"), "revoked"); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/hitl", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		cfg := eng.ConfigView()
		ch := strings.TrimSpace(r.URL.Query().Get("channel"))
		out := map[string]any{
			"hitl":                 cfg.HITL,
			"auto_approve":         cfg.AutoApprove,
			"discord_auto_approve": cfg.Discord.AutoApprove,
		}
		if ch != "" {
			out["active_grants"] = eng.ListActiveAuthGrants(ch)
		}
		writeJSON(w, http.StatusOK, out)
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/hitl", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var patch map[string]any
		if err := readJSONBody(w, r, &patch); err != nil {
			return err
		}
		view, changes, err := eng.PatchConfig(r.Context(), map[string]any{"hitl": patch}, false)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"hitl": view.HITL, "changes": changes})
		return nil
	}))
}

func registerAssistantRoutingRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerAssistantHITLRoutes(mux, eng, route)
	mux.HandleFunc("POST /v1/assistant/channels/{id}/retry-frontier", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ReplaceMessageID int64  `json:"replace_message_id"`
			Prompt           string `json:"prompt"`
			GrantTopic       bool   `json:"grant_topic"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ev, err := eng.RetryWithFrontier(r.PathValue("id"), req.ReplaceMessageID, req.Prompt, req.GrantTopic)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"event": ev})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/channels/{id}/grant", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.RevokeTopicFrontierGrant(r.PathValue("id"), r.URL.Query().Get("topic_id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/presence", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Visible   bool   `json:"visible"`
			Active    *bool  `json:"active"`
			Route     string `json:"route"`
			ChannelID string `json:"channel_id"`
			TopicID   string `json:"topic_id"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		active := req.Visible
		if req.Active != nil {
			active = *req.Active
		}
		eng.RecordWebPresenceDetail(req.Visible, active, req.Route, req.ChannelID, req.TopicID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/receipts", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.ReadReceiptInput
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		recorded, err := eng.RecordReadReceipt(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "recorded": recorded})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/receipts", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		list, err := eng.ListReadReceipts(r.URL.Query().Get("channel"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"receipts": list})
		return nil
	}))
}

func handleListApprovals(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		activeOnly := q.Get("active_only") == "1" || strings.EqualFold(q.Get("active_only"), "true")
		list, err := eng.Store().ListApprovalsFiltered(q.Get("status"), q.Get("channel"), activeOnly, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"approvals": list})
		return nil
	}
}
