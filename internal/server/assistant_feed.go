package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantActionRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/approvals", route(true, handleListApprovals(eng)))
	mux.HandleFunc("POST /v1/assistant/approvals/{id}/decide", route(true, decideApprovalHTTPHandler(eng, false)))
	registerAssistantScheduleRoutes(mux, eng, route)
	mux.HandleFunc("GET /v1/assistant/outbox", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		items, err := eng.Store().ListOutbox(queryInt(r, "limit"), queryBool(r, "undelivered"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/outbox/{id}/ack", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			return &core.FleetError{Msg: "invalid outbox id", Status: http.StatusBadRequest}
		}
		if err := eng.Store().MarkOutboxDelivered(id); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	registerAssistantFeedRoutes(mux, eng, route)
}

func registerAssistantScheduleRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/timers", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		list, err := eng.Store().ListTimers()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"timers": list})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/timers", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.Timer
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Prompt) == "" {
			return &core.FleetError{Msg: "name and prompt are required", Status: http.StatusBadRequest}
		}
		req.Enabled = true
		tmr, err := eng.UpsertTimer(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"timer": tmr})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/timers/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.DeleteTimer(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("PATCH /v1/assistant/timers/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var patch assistant.TimerPatch
		if err := readJSONBody(w, r, &patch); err != nil {
			return err
		}
		tmr, err := eng.UpdateTimer(r.PathValue("id"), patch)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"timer": tmr})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/schedules", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		sv, err := eng.ListSchedules(queryBool(r, "include_inactive"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, sv)
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/watches/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		deleted, err := eng.DeleteWatch(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
		return nil
	}))
}

func registerAssistantFeedRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/delegations", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		watches, err := eng.ListDelegations()
		if err != nil {
			return err
		}
		if watches == nil {
			watches = []assistant.AgentWatchInfo{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"delegations": watches, "watches": watches})
		return nil
	}))
	registerAssistantInboxRoutes(mux, eng, route)
	mux.HandleFunc("POST /v1/assistant/pull-sources/{name}/trigger", route(true, handleTriggerPullSource(eng)))
	mux.HandleFunc("GET /v1/assistant/attention", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		feed, err := eng.BuildAttentionFeed(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, feed)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/attention/sessions/{id}/ack", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			StateChangedAt string `json:"state_changed_at"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		if err := eng.AckAttentionSession(r.PathValue("id"), req.StateChangedAt); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/attention/sessions/{id}/investigate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		res, err := eng.InvestigateAttentionSession(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/attention/topics/{id}/action", route(true, handleAttentionTopicAction(eng)))
	mux.HandleFunc("DELETE /v1/assistant/mutes/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		removed, total, err := eng.RemoveEventMute(r.PathValue("id"), "", "", "")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed, "total": total})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/notifications/test", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.TestNotification(r.Context()); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/events/{id}/escalate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		eventID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || eventID <= 0 {
			return &core.FleetError{Msg: "invalid event id", Status: http.StatusBadRequest}
		}
		var req struct {
			ChannelID string `json:"channel_id"`
			Note      string `json:"note"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		res, err := eng.EscalateBusEvent(r.Context(), eventID, req.ChannelID, req.Note)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	registerAssistantDigestRoutes(mux, eng, route)
	registerAssistantTriageAndRuleRoutes(mux, eng, route)
}

func handleTriggerPullSource(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		st, err := eng.TriggerPullSource(r.Context(), r.PathValue("name"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"pull": st,
		})
		return nil
	}
}

func registerAssistantDigestRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/digest", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		page, err := eng.ListDigestItemsPage(assistant.DigestListOptions{
			Status:   q.Get("status"),
			Category: q.Get("category"),
			Channel:  q.Get("channel"),
			Before:   q.Get("before"),
			Limit:    queryInt(r, "limit"),
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, page)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/read-all", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		marked, err := eng.MarkAllDigestItemsRead("web")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "marked": marked})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/read", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		item, err := eng.MarkDigestItemRead(r.PathValue("id"), "web")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/unread", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		item, err := eng.MarkDigestItemUnread(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/mute", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Hours int    `json:"hours"`
			Scope string `json:"scope"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		res, err := eng.MuteDigestItemWithScope(r.PathValue("id"), req.Hours, req.Scope)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/dismiss", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		item, err := eng.DismissDigestItem(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/escalate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ChannelID string `json:"channel_id"`
			Note      string `json:"note"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.EscalateDigestItem(r.Context(), r.PathValue("id"), req.ChannelID, req.Note)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
}

func handleAttentionTopicAction(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Action string `json:"action"`
			Hours  int    `json:"hours"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if strings.TrimSpace(req.Action) == "" {
			return &core.FleetError{Msg: "action is required", Status: http.StatusBadRequest}
		}
		res, err := eng.ActOnAttentionTopic(r.Context(), r.PathValue("id"), req.Action, req.Hours)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}
}

func parseInboxPathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		return 0, &core.FleetError{Msg: "invalid inbox id", Status: http.StatusBadRequest}
	}
	return id, nil
}

func registerAssistantInboxRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/inbox", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		limit := 50
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			if v, err := strconv.Atoi(raw); err == nil && v > 0 {
				limit = v
			}
		}
		items, err := eng.Store().ListInbox(r.URL.Query().Get("status"), limit)
		if err != nil {
			return err
		}
		views := eng.Store().BuildInboxQueueItemViews(items)
		writeJSON(w, http.StatusOK, map[string]any{
			"items":   views,
			"counts":  eng.Store().InboxStatusCounts(),
			"workers": eng.WorkerPoolState(),
		})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/inbox/{id}/run", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := parseInboxPathID(r)
		if err != nil {
			return err
		}
		detail, err := eng.InspectInboxWorkerRun(id)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, detail)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/inbox/{id}/escalate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := parseInboxPathID(r)
		if err != nil {
			return err
		}
		var req struct {
			ChannelID string `json:"channel_id"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		res, err := eng.EscalateInboxRunToChat(r.Context(), id, req.ChannelID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/inbox/{id}/cancel", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := parseInboxPathID(r)
		if err != nil {
			return err
		}
		var req struct {
			Reason string `json:"reason"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		item, cancelled, err := eng.CancelInboxItem(id, req.Reason)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": cancelled, "item": item})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/inbox/{id}/retry", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := parseInboxPathID(r)
		if err != nil {
			return err
		}
		item, err := eng.RetryInboxItem(id)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/inbox/{id}/stop", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := parseInboxPathID(r)
		if err != nil {
			return err
		}
		run, stopped, err := eng.StopRunningInboxItem(id)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stopped": stopped, "run": run})
		return nil
	}))
}
