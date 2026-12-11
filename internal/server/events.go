package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerEventRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/events", route(false, handleListEvents(fleet)))
	mux.HandleFunc("POST /v1/events", route(false, handlePublishEvent(fleet)))
	mux.HandleFunc("GET /v1/events/stream", route(false, handleEventSSE(fleet)))
}

func handleListEvents(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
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
			Severity:   strings.TrimSpace(q.Get("severity")),
			Source:     srcFilter,
			Subject:    strings.TrimSpace(q.Get("subject")),
			SinceID:    afterID,
			BeforeID:   beforeID,
			Limit:      queryInt(r, "limit"),
		})
		if err != nil {
			return err
		}
		if list == nil {
			list = []events.Event{}
		}
		resp := map[string]any{
			"events":   list,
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
			Type        string         `json:"type"`
			Severity    string         `json:"severity"`
			Source      string         `json:"source"`
			Actor       string         `json:"actor"`
			Subject     string         `json:"subject"`
			ChannelHint string         `json:"channel_hint"`
			DedupeKey   string         `json:"dedupe_key"`
			Title       string         `json:"title"`
			Summary     string         `json:"summary"`
			Payload     map[string]any `json:"payload"`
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
			if req.Payload != nil {
				delete(req.Payload, "origin_plugin")
			}
		}
		ev, created, err := fleet.Events.Publish(events.Event{
			Type:        evType,
			Severity:    sev,
			Source:      src,
			Actor:       actor,
			Subject:     strings.TrimSpace(req.Subject),
			ChannelHint: chHint,
			DedupeKey:   strings.TrimSpace(req.DedupeKey),
			Title:       cmp.Or(title, summary),
			Summary:     summary,
			Payload:     req.Payload,
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": ev, "created": created})
		return nil
	}
}

func serveEventSSE(
	w http.ResponseWriter,
	r *http.Request,
	c *registry.Device,
	sub <-chan events.Event,
	keepaliveInterval time.Duration,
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
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: event\ndata: %s\n\n", b); err != nil {
				return nil
			}
			flusher.Flush()
		}
	}
}

func handleEventSSE(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		if fleet.Events == nil {
			return &core.FleetError{Msg: "event bus unavailable", Status: http.StatusServiceUnavailable}
		}
		sub := fleet.Events.Subscribe()
		defer fleet.Events.Unsubscribe(sub)
		return serveEventSSE(w, r, c, sub, 25*time.Second)
	}
}
