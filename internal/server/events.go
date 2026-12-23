package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// EventWithDecision decorates an Event with its latest assistant filter/triage/HITL decision.
type EventWithDecision struct {
	events.Event
	Decision *assistant.EventDecision `json:"decision,omitempty"`
}

func registerEventRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/events", route(false, handleListEvents(fleet, bridge)))
	mux.HandleFunc("POST /v1/events", route(false, handlePublishEvent(fleet)))
	mux.HandleFunc("GET /v1/events/stream", route(false, handleEventSSE(fleet, bridge)))
	mux.HandleFunc("GET /v1/events/schema", route(false, handleGetEventSchema()))
	mux.HandleFunc("GET /v1/events/consumers/{name}", route(true, handleGetEventConsumerCursor(fleet)))
	mux.HandleFunc("PUT /v1/events/consumers/{name}", route(true, handleSetEventConsumerCursor(fleet)))
	mux.HandleFunc("GET /v1/events/dead", route(true, handleListDeadEvents(fleet)))
	mux.HandleFunc("POST /v1/events/dead/{id}/replay", route(true, handleReplayDeadEvent(fleet)))
	mux.HandleFunc("POST /v1/events/dead/{id}/discard", route(true, handleDiscardDeadEvent(fleet)))
}

func handleListEvents(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if fleet.Events == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		q := r.URL.Query()
		var afterID, beforeID int64
		if raw := cmp.Or(q.Get("after_id"), q.Get("since_id")); raw != "" {
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
				afterID = n
			}
		}
		if raw := q.Get("before_id"); raw != "" {
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
				beforeID = n
			}
		}
		srcFilter := strings.TrimSpace(q.Get("source"))
		if !core.IsAdmin(c) {
			srcFilter = "device:" + c.Name
		}
		list, hasMore, err := fleet.Events.ListPage(events.Filter{
			TypePrefix: strings.TrimSpace(q.Get("type")),
			Kind:       strings.TrimSpace(q.Get("kind")),
			Severity:   strings.TrimSpace(q.Get("severity")),
			Visibility: strings.TrimSpace(q.Get("visibility")),
			Source:     srcFilter,
			Subject:    strings.TrimSpace(q.Get("subject")),
			SinceID:    afterID,
			BeforeID:   beforeID,
			OrderAsc:   strings.EqualFold(strings.TrimSpace(q.Get("order")), "asc"),
			Limit:      queryInt(r, "limit"),
		})
		if err != nil {
			return err
		}
		if list == nil {
			list = []events.Event{}
		}
		var decisions map[int64]assistant.EventDecision
		var evalTrust func(events.Event) *events.EventTrustStamp
		if core.IsAdmin(c) {
			evalTrust = newAdminEventTrustEvaluator(fleet, bridge)
			if bridge != nil && len(list) > 0 {
				ids := make([]int64, len(list))
				for i, ev := range list {
					ids[i] = ev.ID
				}
				decisions = bridge.LatestEventDecisions(r.Context(), ids)
			}
		}
		out := make([]EventWithDecision, len(list))
		for i, ev := range list {
			item := EventWithDecision{Event: ev}
			if evalTrust != nil {
				item.Trust = evalTrust(ev)
			}
			if dec, ok := decisions[ev.ID]; ok {
				cp := dec
				item.Decision = &cp
			}
			out[i] = item
		}
		resp := map[string]any{
			"events":   out,
			"has_more": hasMore,
		}
		if hasMore && afterID == 0 && len(list) > 0 {
			resp["next_before_id"] = list[len(list)-1].ID
		}
		writeJSON(w, http.StatusOK, resp)
		return nil
	}
}

func handlePublishEvent(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if fleet.Events == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			SchemaVersion string              `json:"schema_version"`
			Type          string              `json:"type"`
			Kind          string              `json:"kind"`
			Severity      string              `json:"severity"`
			Source        string              `json:"source"`
			Actor         string              `json:"actor"`
			Subject       string              `json:"subject"`
			ChannelHint   string              `json:"channel_hint"`
			DedupeKey     string              `json:"dedupe_key"`
			Title         string              `json:"title"`
			Summary       string              `json:"summary"`
			URL           string              `json:"url"`
			Links         []events.EventLink  `json:"links"`
			Tags          []string            `json:"tags"`
			Visibility    string              `json:"visibility"`
			OccurredAt    string              `json:"occurred_at"`
			Entity        *events.EventEntity `json:"entity"`
			Payload       map[string]any      `json:"payload"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		title := strings.TrimSpace(req.Title)
		summary := strings.TrimSpace(req.Summary)
		if title == "" && summary == "" {
			return &core.FleetError{Msg: "title or summary is required", Status: http.StatusBadRequest}
		}
		evType := cmp.Or(strings.TrimSpace(req.Type), "external.event")
		sev := events.NormalizeSeverity(req.Severity)
		src := cmp.Or(strings.TrimSpace(req.Source), "device:"+c.Name)
		actor := cmp.Or(strings.TrimSpace(req.Actor), c.Name)
		chHint := strings.TrimSpace(req.ChannelHint)
		if !core.IsAdmin(c) {
			if !strings.HasPrefix(strings.ToLower(evType), "external.") {
				return &core.FleetError{Msg: "managed devices may only publish external.* events", Status: http.StatusForbidden}
			}
			if sev == "critical" {
				return &core.FleetError{Msg: "managed devices cannot publish critical events", Status: http.StatusForbidden}
			}
			evType = strings.ToLower(evType)
			src = "device:" + c.Name
			actor = c.Name
			chHint = ""
			req.Links = events.StripAppURLs(req.Links)
			if req.Payload != nil {
				delete(req.Payload, "origin_plugin")
				delete(req.Payload, "stream_source")
				delete(req.Payload, "pull_plugin")
				delete(req.Payload, "conversation")
				delete(req.Payload, "origin_trusted")
			}
		}
		ev, created, err := fleet.Events.Publish(events.Event{
			SchemaVersion: strings.TrimSpace(req.SchemaVersion),
			Type:          evType,
			Kind:          strings.TrimSpace(req.Kind),
			Severity:      sev,
			Source:        src,
			Actor:         actor,
			Subject:       strings.TrimSpace(req.Subject),
			ChannelHint:   chHint,
			DedupeKey:     strings.TrimSpace(req.DedupeKey),
			Title:         cmp.Or(title, summary),
			Summary:       summary,
			URL:           strings.TrimSpace(req.URL),
			Links:         req.Links,
			Tags:          req.Tags,
			Visibility:    strings.TrimSpace(req.Visibility),
			OccurredAt:    strings.TrimSpace(req.OccurredAt),
			Entity:        req.Entity,
			Payload:       req.Payload,
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": ev, "created": created})
		return nil
	}
}

func newAdminEventTrustEvaluator(fleet *core.Fleet, bridge *AssistantBridge) func(events.Event) *events.EventTrustStamp {
	pctx := resolvePermissionContext(fleet, bridge)
	pol, err := readOwnerPolicy(pctx.policyDir)
	if err != nil {
		pol = assistant.DefaultOwnerPolicy()
	}
	var trustedFn func(string) bool
	if fleet != nil {
		trustedFn = fleet.IsTrustedAdminDevice
	}
	return func(ev events.Event) *events.EventTrustStamp {
		trusted, src := assistant.EvaluateEventTrust(pol.EventTrust, ev, trustedFn)
		verdict := events.TrustVerdictUntrusted
		if trusted {
			verdict = events.TrustVerdictTrusted
		}
		return &events.EventTrustStamp{
			Verdict: verdict,
			Source:  src,
		}
	}
}

func serveEventSSEWithTrust(
	w http.ResponseWriter,
	r *http.Request,
	c *registry.Device,
	sub <-chan events.Event,
	keepaliveInterval time.Duration,
	liveTrustFn func(events.Event) *events.EventTrustStamp,
) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return &core.FleetError{Msg: "streaming unsupported", Status: http.StatusInternalServerError}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if _, err := fmt.Fprintf(w, "event: ready\ndata: {}\n\n"); err != nil {
		return nil
	}
	flusher.Flush()

	keepalive := time.NewTicker(keepaliveInterval)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-keepalive.C:
			if _, err := fmt.Fprintf(w, ": keepalive\n\n"); err != nil {
				return nil
			}
			flusher.Flush()
		case ev, open := <-sub:
			if !open {
				return nil
			}
			if !core.IsAdmin(c) && ev.Source != "device:"+c.Name {
				continue
			}
			if core.IsAdmin(c) && liveTrustFn != nil {
				ev.Trust = liveTrustFn(ev)
			}
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if ev.ID > 0 {
				if _, err := fmt.Fprintf(w, "id: %d\n", ev.ID); err != nil {
					return nil
				}
			}
			if _, err := fmt.Fprintf(w, "event: event\ndata: %s\n\n", b); err != nil {
				return nil
			}
			flusher.Flush()
		}
	}
}

func handleEventSSE(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if fleet.Events == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		sub := fleet.Events.Subscribe()
		defer fleet.Events.Unsubscribe(sub)
		return serveEventSSEWithTrust(w, r, c, sub, 25*time.Second, func(ev events.Event) *events.EventTrustStamp {
			return newAdminEventTrustEvaluator(fleet, bridge)(ev)
		})
	}
}

func handleGetEventSchema() func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(events.EventSchemaJSON())
		return nil
	}
}

func handleListDeadEvents(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet.Events == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		q := r.URL.Query()
		var beforeID int64
		if raw := strings.TrimSpace(q.Get("before_id")); raw != "" {
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
				beforeID = n
			}
		}
		limit := queryInt(r, "limit")
		if limit <= 0 || limit > 200 {
			limit = 50
		}
		list, err := fleet.Events.ListDeadEvents(events.DeadEventFilter{
			Status:   strings.TrimSpace(q.Get("status")),
			Stage:    strings.TrimSpace(q.Get("stage")),
			Consumer: strings.TrimSpace(q.Get("consumer")),
			BeforeID: beforeID,
			Limit:    limit + 1,
		})
		if err != nil {
			return err
		}
		hasMore := len(list) > limit
		if hasMore {
			list = list[:limit]
		}
		resp := map[string]any{
			"dead_events": list,
			"has_more":    hasMore,
		}
		if hasMore && len(list) > 0 {
			resp["next_before_id"] = list[len(list)-1].ID
		}
		writeJSON(w, http.StatusOK, resp)
		return nil
	}
}

func handleReplayDeadEvent(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet.Events == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || id <= 0 {
			return &core.FleetError{Msg: "invalid dead event id", Status: http.StatusBadRequest}
		}
		var req struct {
			Note string `json:"note"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		row, err := fleet.Events.GetDeadEvent(id)
		if err != nil {
			return err
		}
		if row == nil {
			return &core.FleetError{Msg: "dead event not found", Status: http.StatusNotFound}
		}
		ev := events.Event{
			Type:      cmp.Or(strings.TrimSpace(row.EventType), "external.replayed"),
			Severity:  "info",
			Source:    cmp.Or(strings.TrimSpace(row.Source), "dlq_replay"),
			Subject:   fmt.Sprintf("dlq:%d", row.ID),
			Title:     cmp.Or(strings.TrimSpace(row.EventType), "Replayed dead event"),
			Summary:   fmt.Sprintf("Replayed dead_event #%d (%s)", row.ID, row.ErrorCode),
			DedupeKey: fmt.Sprintf("dlq-replay:%d:%d", row.ID, time.Now().UTC().UnixNano()),
		}
		if row.RawEventID > 0 {
			if found, lErr := fleet.Events.List(events.Filter{ID: row.RawEventID, Limit: 1}); lErr == nil && len(found) > 0 {
				ev = found[0]
				ev.ID = 0
				ev.CreatedAt = ""
				ev.DedupeKey = fmt.Sprintf("dlq-replay:%d:%d", row.ID, time.Now().UTC().UnixNano())
			}
		} else if strings.TrimSpace(row.RawPayloadJSON) != "" {
			var parsed events.Event
			if json.Unmarshal([]byte(row.RawPayloadJSON), &parsed) == nil && (parsed.Type != "" || parsed.Title != "" || len(parsed.Payload) > 0) {
				ev = parsed
				ev.ID = 0
				ev.CreatedAt = ""
				ev.Trust = nil
				rawType := strings.ToLower(strings.TrimSpace(cmp.Or(ev.Type, row.EventType)))
				if !strings.HasPrefix(rawType, "external.") {
					rawType = "external.replayed"
				}
				ev.Type = rawType
				ev.Source = "dlq_replay:" + cmp.Or(strings.TrimSpace(row.Source), "unknown")
				ev.Title = cmp.Or(ev.Title, row.EventType, "Replayed dead event")
				ev.Links = events.StripAppURLs(ev.Links)
				if ev.Payload != nil {
					delete(ev.Payload, "origin_trusted")
					delete(ev.Payload, "origin_plugin")
					delete(ev.Payload, "stream_source")
					delete(ev.Payload, "pull_plugin")
					delete(ev.Payload, "conversation")
				}
				ev.DedupeKey = fmt.Sprintf("dlq-replay:%d:%d", row.ID, time.Now().UTC().UnixNano())
			} else {
				var rawMap map[string]any
				_ = json.Unmarshal([]byte(row.RawPayloadJSON), &rawMap)
				if rawMap != nil {
					delete(rawMap, "origin_trusted")
					delete(rawMap, "origin_plugin")
					delete(rawMap, "stream_source")
					delete(rawMap, "pull_plugin")
					delete(rawMap, "conversation")
					ev.Payload = rawMap
				}
			}
		}
		if norm, nErr := events.ValidateEventNormalized(ev); nErr == nil {
			ev = norm
		}
		pubEv, _, pubErr := fleet.Events.Publish(ev)
		if pubErr != nil {
			return pubErr
		}
		updated, err := fleet.Events.MarkDeadEventStatus(row.ID, events.DeadEventStatusReplayed, cmp.Or(strings.TrimSpace(req.Note), "Replayed onto event bus"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"dead_event":     updated,
			"replayed_event": pubEv,
		})
		return nil
	}
}

func handleDiscardDeadEvent(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet.Events == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || id <= 0 {
			return &core.FleetError{Msg: "invalid dead event id", Status: http.StatusBadRequest}
		}
		var req struct {
			Note string `json:"note"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		updated, err := fleet.Events.MarkDeadEventStatus(id, events.DeadEventStatusDiscarded, cmp.Or(strings.TrimSpace(req.Note), "Discarded"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dead_event": updated})
		return nil
	}
}

func handleGetEventConsumerCursor(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet.Events == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		name := strings.TrimSpace(r.PathValue("name"))
		if name == "" {
			return &core.FleetError{Msg: "consumer name is required", Status: http.StatusBadRequest}
		}
		cur, found, err := fleet.Events.GetConsumerCursor(name)
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"consumer":      name,
			"last_event_id": cur,
			"found":         found,
		})
		return nil
	}
}

func handleSetEventConsumerCursor(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet.Events == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		name := strings.TrimSpace(r.PathValue("name"))
		if name == "" {
			return &core.FleetError{Msg: "consumer name is required", Status: http.StatusBadRequest}
		}
		var req struct {
			LastEventID int64 `json:"last_event_id"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.LastEventID < 0 {
			return &core.FleetError{Msg: "last_event_id must be >= 0", Status: http.StatusBadRequest}
		}
		if err := fleet.Events.SetConsumerCursor(name, req.LastEventID); err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		cur, _, _ := fleet.Events.GetConsumerCursor(name)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"consumer":      name,
			"last_event_id": cur,
		})
		return nil
	}
}
